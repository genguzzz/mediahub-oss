// Package web: the built-in web UI. It serves the Vue single-page app built into server-go/web/dist (embedded,
// see web/embed.go) at / and /web/..., the Emby proxy at /emby/... (playback through the gateway, Emby key added
// server-side), and the Emby 管理 API under /v1/embyadmin (admin.go). See README.md in this folder.
package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	webdist "github.com/genguzzz/mediahub-oss/server-go/web"
)

// Register adds this package's routes.
func Register(mux *http.ServeMux, cfg *config.Config, em *emby.Client) {
	var files fs.FS
	if cfg.WebDir != "" {
		files = os.DirFS(cfg.WebDir) // a dist folder on disk (e.g. web/dist after `npm run build`), no Go rebuild
		slog.Info("web ui from disk", "mod", "web", "dir", cfg.WebDir)
	} else {
		files, _ = fs.Sub(webdist.Dist, "dist")
	}
	index := func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(files, "index.html")
		if err != nil {
			http.Error(w, "web ui missing: run npm run build in server-go/web", 500)
			return
		}
		h := w.Header()
		h.Set("content-type", "text/html; charset=utf-8")
		h.Set("cache-control", "no-cache")
		h.Set("x-content-type-options", "nosniff")
		h.Set("referrer-policy", "no-referrer")
		// no-cache revalidates on every start; the ETag makes that a 304 until a new build
		sum := sha256.Sum256(b)
		h.Set("etag", `"`+hex.EncodeToString(sum[:8])+`"`)
		http.ServeContent(w, r, "index.html", time.Time{}, bytes.NewReader(b))
	}
	// dist/index.html plus dist/web/{assets,icon.svg}: /web/... maps to the same path inside dist.
	static := http.FileServer(http.FS(files))
	mux.HandleFunc("GET /{$}", index)
	mux.HandleFunc("GET /web/{$}", index)
	mux.HandleFunc("GET /web/", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		if strings.HasPrefix(r.URL.Path, "/web/assets/") {
			h.Set("cache-control", "public, max-age=31536000, immutable") // file names carry a content hash
		} else {
			h.Set("cache-control", "no-cache")
		}
		if r.URL.Path == "/web/sw.js" {
			h.Set("service-worker-allowed", "/") // the 115 CDN guard controls the whole app (web/public/web/sw.js)
		}
		h.Set("x-content-type-options", "nosniff")
		if gz := gzipped(files, r); gz != nil {
			h.Set("content-encoding", "gzip")
			h.Set("vary", "accept-encoding")
			h.Set("content-type", mime.TypeByExtension(path.Ext(r.URL.Path)))
			_, _ = w.Write(gz)
			return
		}
		static.ServeHTTP(w, r)
	})
	mux.Handle("/emby/", embyProxy(cfg))
	registerAdmin(mux, cfg, em)
}

// ---------- /emby proxy ----------

// Only media reads support query authentication.
func requestToken(r *http.Request) string {
	if a := r.Header.Get("Authorization"); a != "" {
		if t, ok := strings.CutPrefix(a, "Bearer "); ok {
			return t
		}
		return ""
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		return r.URL.Query().Get("token")
	}
	return ""
}

// Native HLS does not inherit query parameters for nested playlists or segments.
// Only propagate credentials to relative references inside the media proxy.
var playlistURI = regexp.MustCompile(`URI="([^"]+)"`)

func playlist(body []byte, base *url.URL, token string) []byte {
	link := func(raw string) string {
		u, err := url.Parse(raw)
		if err != nil || u.IsAbs() || u.Host != "" || strings.Contains(raw, "\\") || !strings.HasPrefix(base.ResolveReference(u).Path, "/emby/Videos/") {
			return raw
		}
		q := u.Query()
		q.Set("token", token)
		u.RawQuery = q.Encode()
		return u.String()
	}
	lines := strings.Split(string(body), "\n")
	for i, l := range lines {
		line := strings.TrimSpace(l)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			lines[i] = playlistURI.ReplaceAllStringFunc(l, func(v string) string { return `URI="` + link(v[5:len(v)-1]) + `"` })
		} else {
			lines[i] = link(line)
		}
	}
	return []byte(strings.Join(lines, "\n"))
}

type linkTokenKey struct{}

var embyQueryAuth = []string{"token", "api_key", "X-Emby-Token", "x-emby-token", "ApiKey"}

func embyProxy(cfg *config.Config) http.Handler {
	target, err := url.Parse(cfg.EmbyPlayURL)
	if err != nil || target.Host == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			httpx.WriteError(w, r, httpx.Errf(503, "没有配置 Emby 播放地址（EMBY_PLAY_URL）"))
		})
	}
	key := cfg.EmbyAPIKey
	keyRx := regexp.MustCompile(`(?i)([?&](?:api_key|X-Emby-Token)=)` + regexp.QuoteMeta(key))
	scrub := func(s string) string {
		if key == "" {
			return s
		}
		s = keyRx.ReplaceAllString(s, "$1")
		return strings.ReplaceAll(s, key, "")
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target) // keeps the /emby/... path; Emby and the gateway both serve under /emby
			pr.Out.URL.Path = strings.TrimRight(target.Path, "/") + pr.In.URL.Path
			pr.Out.URL.RawPath = ""
			q := pr.In.URL.Query()
			for _, k := range embyQueryAuth {
				q.Del(k)
			}
			pr.Out.URL.RawQuery = q.Encode()
			pr.Out.Header.Del("authorization")
			pr.Out.Header.Del("cookie")
			pr.Out.Header.Del("x-emby-authorization")
			pr.Out.Header.Del("referer")
			pr.Out.Header.Del("origin")
			if id := emby.IdentityFrom(pr.In.Context()); id != nil {
				pr.Out.Header.Set("X-Emby-Token", id.Token) // a signed-in user plays with their own Emby token
			} else if key != "" {
				pr.Out.Header.Set("X-Emby-Token", key)
			}
		},
		// No redirect following here: a 302 for /Videos/ goes to the browser (115 CDN direct).
		FlushInterval: -1,
		ModifyResponse: func(res *http.Response) error {
			res.Header.Del("set-cookie")
			res.Header.Del("Access-Control-Allow-Origin")
			res.Header.Del("Access-Control-Allow-Credentials")
			res.Header.Set("Cache-Control", "private, no-store")
			if loc := res.Header.Get("location"); loc != "" {
				loc = scrub(loc)
				if strings.HasPrefix(loc, cfg.EmbyPlayURL+"/emby/") { // the gateway's own /emby address → same origin; its /d/ (OpenList) stays absolute
					loc = strings.TrimPrefix(loc, cfg.EmbyPlayURL)
				}
				res.Header.Set("location", loc)
			}
			ct := strings.ToLower(res.Header.Get("content-type"))
			textual := strings.Contains(ct, "json") || strings.Contains(ct, "mpegurl") || strings.HasPrefix(ct, "text/") || strings.Contains(ct, "xml")
			manifest := strings.Contains(ct, "mpegurl") || strings.HasSuffix(res.Request.URL.Path, ".m3u8")
			if !textual && !manifest {
				return nil
			}
			// Playlists and PlaybackInfo can echo the key (or the user's Emby token) in URLs; drop it before it
			// reaches the browser.
			b, err := io.ReadAll(io.LimitReader(res.Body, (16<<20)+1))
			res.Body.Close()
			if err != nil {
				return err
			}
			if len(b) > 16<<20 {
				return io.ErrShortBuffer
			}
			b = []byte(scrub(string(b)))
			if id := emby.IdentityFrom(res.Request.Context()); id != nil && id.Token != "" {
				b = bytes.ReplaceAll(b, []byte(id.Token), nil)
			}
			// The token this request came with (Bearer or ?token=) goes onto relative links; a cookie session
			// needs none, the browser sends the cookie along.
			if tok, _ := res.Request.Context().Value(linkTokenKey{}).(string); manifest && tok != "" {
				b = playlist(b, res.Request.URL, tok)
			}
			res.Body = io.NopCloser(bytes.NewReader(b))
			res.ContentLength = int64(len(b))
			res.Header.Set("content-length", strconv.Itoa(len(b)))
			res.Header.Del("content-encoding")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			slog.Warn("emby proxy", "mod", "web", "rid", httpx.RequestID(r), "path", r.URL.Path, "err", err)
			httpx.WriteError(w, r, httpx.Errf(502, "Emby 无响应"))
		},
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/emby/Videos/") || !(r.Method == "GET" || r.Method == "HEAD" || r.Method == "DELETE" && r.URL.Path == "/emby/Videos/ActiveEncodings") {
			http.NotFound(w, r)
			return
		}
		// A session (cookie or token) was checked by auth.Check, which put its Emby user in the context;
		// otherwise only APP_TOKEN plays.
		if emby.IdentityFrom(r.Context()) == nil && (cfg.AppToken == "" || subtle.ConstantTimeCompare([]byte(requestToken(r)), []byte(cfg.AppToken)) != 1) {
			httpx.Write(w, 401, map[string]string{"error": "unauthorized"})
			return
		}
		// Ask for identity encoding so text bodies can be scrubbed; video bytes are not compressed anyway.
		r.Header.Set("accept-encoding", "identity")
		rp.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), linkTokenKey{}, requestToken(r))))
	})
}

// gzipped returns the gzip of a hashed script or stylesheet when the client takes gzip (compressed once, kept):
// the app's JavaScript is about a third of its size compressed, which matters on a first visit.
var gzCache sync.Map

func gzipped(files fs.FS, r *http.Request) []byte {
	ext := path.Ext(r.URL.Path)
	if !strings.HasPrefix(r.URL.Path, "/web/assets/") || ext != ".js" && ext != ".css" || !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		return nil
	}
	if b, ok := gzCache.Load(r.URL.Path); ok {
		return b.([]byte)
	}
	raw, err := fs.ReadFile(files, strings.TrimPrefix(r.URL.Path, "/"))
	if err != nil {
		return nil // let the file server answer (404)
	}
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = zw.Write(raw)
	_ = zw.Close()
	gzCache.Store(r.URL.Path, buf.Bytes())
	return buf.Bytes()
}
