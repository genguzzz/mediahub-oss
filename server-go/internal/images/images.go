// Package images: poster/backdrop cache on disk (port of server/src/images.ts). Emby images come from Emby with
// the server's key; TMDb and outside images are fetched here so the phone never has to reach those hosts.
// Cache file: CACHE_DIR/<sha1[:2]>/<sha1(key)> holding "<content-type>\n<body>" (same as the TS server).
package images

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

var log = slog.With("mod", "images")

const (
	day        = 24 * time.Hour
	slow       = 4 * time.Second
	largeBytes = 1_500_000
	maxBytes   = 30 << 20
)

type img struct {
	body []byte
	typ  string
}

// ---------- repeat suppression (log.ts once) ----------

var (
	seenMu sync.Mutex
	seen   = map[string]*seenEntry{}
)

type seenEntry struct {
	at time.Time
	n  int
}

// once returns the number of suppressed repeats, or -1 when key was logged within 10 minutes.
func once(key string) int {
	seenMu.Lock()
	defer seenMu.Unlock()
	now := time.Now()
	if s := seen[key]; s != nil && now.Sub(s.at) < 10*time.Minute {
		s.n++
		return -1
	}
	skipped := 0
	if s := seen[key]; s != nil {
		skipped = s.n
	}
	seen[key] = &seenEntry{at: now}
	if len(seen) > 2000 {
		for k, v := range seen {
			if now.Sub(v.at) > 10*time.Minute {
				delete(seen, k)
			}
		}
	}
	return skipped
}

// ---------- egress (SOURCE_PROXY, minimal; full egress lives in catalog) ----------

type egress struct {
	mu      sync.Mutex
	proxies map[string]string
	clients map[string]*http.Client
}

func newEgress(sourceProxy, indexProxy string) *egress {
	e := &egress{proxies: map[string]string{}, clients: map[string]*http.Client{}}
	for _, part := range strings.FieldsFunc(sourceProxy, func(r rune) bool { return r == ';' || r == '\n' }) {
		if i := strings.Index(part, "="); i > 0 {
			e.proxies[strings.ToLower(strings.TrimSpace(part[:i]))] = strings.TrimSpace(part[i+1:])
		}
	}
	if _, ok := e.proxies["javdb"]; !ok && indexProxy != "" {
		e.proxies["javdb"] = indexProxy
	}
	return e
}

// client returns the HTTP client for a source: direct, http(s) CONNECT proxy or socks5 (net/http supports all).
func (e *egress) client(source string) *http.Client {
	p := e.proxies[source]
	if p == "direct" {
		p = ""
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if c := e.clients[p]; c != nil {
		return c
	}
	tr := &http.Transport{MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 20 * time.Second}
	if p != "" {
		u, err := url.Parse(strings.Replace(p, "socks5h://", "socks5://", 1))
		if err != nil {
			log.Warn("bad SOURCE_PROXY entry, going direct", "source", source)
		} else {
			tr.Proxy = http.ProxyURL(u)
		}
	}
	c := &http.Client{Transport: tr}
	e.clients[p] = c
	return c
}

// ---------- fetching and caching ----------

type service struct {
	cacheDir string
	tmdbBase string
	em       *emby.Client
	eg       *egress

	mu       sync.Mutex
	inflight map[string]*call
}

type call struct {
	done chan struct{}
	got  *img
}

func where(raw string) (string, string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", trunc(raw, 120)
	}
	return u.Hostname(), trunc(u.Path, 120)
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// fetchImage gets one upstream image; failures are logged (once per 10 min per URL) and not cached.
func (s *service) fetchImage(ctx context.Context, kind, source, raw string, headers map[string]string) *img {
	t0 := time.Now()
	host, p := where(raw)
	fail := func(attrs ...any) *img {
		if n := once(kind + ":" + raw); n >= 0 {
			log.Warn("image upstream failed", append([]any{"kind", kind, "host", host, "path", p, "ms", time.Since(t0).Milliseconds(), "repeats", n}, attrs...)...)
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if err != nil {
		return fail("err", err.Error())
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := s.eg.client(source).Do(req)
	if err != nil {
		return fail("err", err.Error())
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode > 299 {
		return fail("status", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBytes))
	if err != nil {
		return fail("err", err.Error())
	}
	typ := res.Header.Get("content-type")
	if typ == "" {
		typ = "image/jpeg"
	}
	ms := time.Since(t0).Milliseconds()
	if len(body) == 0 || !strings.HasPrefix(typ, "image/") {
		log.Warn("image upstream returned no image", "kind", kind, "host", host, "path", p, "type", typ, "bytes", len(body), "ms", ms)
		return nil
	}
	if time.Since(t0) > slow {
		log.Info("image upstream slow", "kind", kind, "host", host, "path", p, "bytes", len(body), "ms", ms)
	}
	if len(body) > largeBytes {
		log.Info("image upstream large", "kind", kind, "host", host, "path", p, "bytes", len(body))
	}
	return &img{body: body, typ: typ}
}

func (s *service) cacheFile(key string) string {
	sum := sha1.Sum([]byte(key))
	name := hex.EncodeToString(sum[:])
	return filepath.Join(s.cacheDir, name[:2], name)
}

// cached serves key from disk when younger than maxAge, else runs fetch once for concurrent callers and stores the result.
func (s *service) cached(key string, maxAge time.Duration, fetch func(context.Context) *img) *img {
	file := s.cacheFile(key)
	if st, err := os.Stat(file); err == nil && time.Since(st.ModTime()) < maxAge {
		if buf, err := os.ReadFile(file); err == nil {
			if i := bytes.IndexByte(buf, '\n'); i >= 0 {
				return &img{typ: string(buf[:i]), body: buf[i+1:]}
			}
		}
	}
	s.mu.Lock()
	c := s.inflight[key]
	if c == nil {
		c = &call{done: make(chan struct{})}
		s.inflight[key] = c
		s.mu.Unlock()
		// Detached from the request so a client hanging up does not cancel the shared fetch.
		c.got = fetch(context.Background())
		if c.got != nil && len(c.got.body) > 0 {
			if err := s.write(file, c.got); err != nil {
				log.Warn("image cache write failed", "err", err.Error())
			}
		}
		s.mu.Lock()
		delete(s.inflight, key)
		s.mu.Unlock()
		close(c.done)
	} else {
		s.mu.Unlock()
		<-c.done
	}
	return c.got
}

func (s *service) write(file string, got *img) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", file, os.Getpid())
	data := make([]byte, 0, len(got.typ)+1+len(got.body))
	data = append(append(append(data, got.typ...), '\n'), got.body...)
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

func (s *service) embyImage(id, typ string, w int, tag string) *img {
	// With a tag the image is immutable; without one refresh daily.
	maxAge := day
	if tag != "" {
		maxAge = 30 * day
	}
	return s.cached(fmt.Sprintf("emby:%s:%s:%d:%s", id, typ, w, tag), maxAge, func(ctx context.Context) *img {
		if s.em == nil || !s.em.Configured() {
			return nil
		}
		t0 := time.Now()
		q := url.Values{"maxWidth": {strconv.Itoa(w)}, "quality": {"85"}}
		if tag != "" {
			q.Set("tag", tag)
		}
		body, ct, err := s.em.Raw(ctx, "/Items/"+id+"/Images/"+typ, q)
		if err != nil || len(body) == 0 {
			if n := once("emby:" + id + ":" + typ); n >= 0 {
				msg := "empty body"
				if err != nil {
					msg = err.Error()
				}
				log.Warn("image upstream failed", "kind", "emby", "id", id, "type", typ, "ms", time.Since(t0).Milliseconds(), "err", msg)
			}
			return nil
		}
		if ct == "" {
			ct = "image/jpeg"
		}
		return &img{body: body, typ: ct}
	})
}

func (s *service) tmdbImage(size, file string) *img {
	u := s.tmdbBase + "/" + size + "/" + file
	return s.cached("tmdb:"+size+":"+file, 90*day, func(ctx context.Context) *img {
		return s.fetchImage(ctx, "tmdb", "tmdb", u, nil)
	})
}

// sourceOf maps an image host to its source, for its egress.
func sourceOf(host string) string {
	switch {
	case strings.HasSuffix(host, "jdbstatic.com"):
		return "javdb"
	case strings.HasSuffix(host, "hanime-cdn.com"):
		return "hanime"
	case strings.HasSuffix(host, "jable.tv"):
		return "jable"
	case strings.HasSuffix(host, "doubanio.com"):
		return "douban"
	case strings.HasSuffix(host, "bgm.tv"):
		return "bangumi"
	}
	return "tmdb"
}

func (s *service) extImage(raw string) *img {
	u, ok := normURL(raw)
	if !ok {
		return nil
	}
	host := u.Hostname()
	if !extHosts.MatchString(host) {
		if once("ext-host:"+host) >= 0 {
			log.Warn("image host not allowed", "host", host)
		}
		return nil
	}
	source := sourceOf(host)
	str := u.String()
	headers := map[string]string{"user-agent": "Mozilla/5.0"}
	switch source {
	case "douban":
		headers["referer"] = "https://movie.douban.com/"
	case "hanime":
		headers["referer"] = "https://hanime.tv/"
	case "javdb":
		headers["referer"] = "https://javdb.com/"
	}
	return s.cached("ext:"+str, 30*day, func(ctx context.Context) *img {
		return s.fetchImage(ctx, "ext-"+source, source, str, headers)
	})
}

// ---------- routes ----------

var (
	wordRe    = regexp.MustCompile(`^\w+$`)
	tagRe     = regexp.MustCompile(`^\w*$`)
	tmdbFileR = regexp.MustCompile(`^[A-Za-z0-9_-]+\.(jpg|jpeg|png|webp)$`)
	embyTypes = map[string]bool{"Primary": true, "Backdrop": true, "Thumb": true, "Logo": true}
	tmdbSizes = map[string]bool{"w185": true, "w342": true, "w500": true, "w780": true, "original": true}
)

func send(w http.ResponseWriter, got *img, cacheControl string) {
	if got == nil {
		w.WriteHeader(404)
		return
	}
	w.Header().Set("content-type", got.typ)
	w.Header().Set("cache-control", cacheControl)
	w.Header().Set("content-length", strconv.Itoa(len(got.body)))
	w.WriteHeader(200)
	_, _ = w.Write(got.body)
}

// Register adds this package's routes.
func Register(mux *http.ServeMux, cfg *config.Config, em *emby.Client) {
	s := &service{cacheDir: cfg.CacheDir, tmdbBase: strings.TrimRight(cfg.TMDBImageURL, "/"), em: em,
		eg: newEgress(cfg.SourceProxy, cfg.IndexProxy), inflight: map[string]*call{}}
	if s.tmdbBase == "" {
		s.tmdbBase = "https://image.tmdb.org/t/p"
	}
	register(mux, s)
}

func register(mux *http.ServeMux, s *service) {
	mux.HandleFunc("GET /v1/img/emby/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		q := httpx.Query(r)
		typ := q.Str("type", "Primary")
		tag := q.Get("tag")
		width, err := q.Int("w", 400, 40, 1600)
		if err != nil || !wordRe.MatchString(id) || !embyTypes[typ] || !tagRe.MatchString(tag) {
			httpx.WriteError(w, r, httpx.BadRequest(""))
			return
		}
		width = (width + 99) / 100 * 100
		cc := "private, max-age=604800"
		if tag != "" {
			cc = "private, max-age=31536000, immutable" // the tag changes with the image
		}
		send(w, s.embyImage(id, typ, width, tag), cc)
	})

	mux.HandleFunc("GET /v1/img/ext", func(w http.ResponseWriter, r *http.Request) {
		u := r.URL.Query().Get("u")
		if _, ok := normURL(u); !ok || len(u) > 500 {
			httpx.WriteError(w, r, httpx.BadRequest(""))
			return
		}
		send(w, s.extImage(u), "private, max-age=2592000")
	})

	mux.HandleFunc("GET /v1/img/tmdb/{size}/{file}", func(w http.ResponseWriter, r *http.Request) {
		size, file := r.PathValue("size"), r.PathValue("file")
		if !tmdbSizes[size] || !tmdbFileR.MatchString(file) {
			httpx.WriteError(w, r, httpx.BadRequest(""))
			return
		}
		send(w, s.tmdbImage(size, file), "private, max-age=31536000, immutable") // TMDb file names change with the image
	})
}
