package egress

// Cloudflare clearance for proxied sources (port of ProxiedRaw / renewClearance in server/src/catalog/http.ts).
// A clearance only works from the IP and user agent that solved it, so it is solved by the source's own
// FlareSolverr (SOURCE_FLARESOLVERR) through the source's proxy, kept in $DATA_DIR/cf-clearance.json and sent
// (cf_clearance + that browser's user agent) with every request of the source to the host it was solved on,
// next to the caller's cookies. A new challenge drops it and solves again, once per request.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

type clr struct {
	UA     string `json:"ua"`
	Cookie string `json:"cookie"`
	At     int64  `json:"at"`
	Host   string `json:"host"`
}

var (
	clrMu   sync.Mutex
	clrs    map[string]*clr
	solving = map[Source]*solveRun{}
	cfPage  = regexp.MustCompile(`<title>Just a moment|Attention Required! \| Cloudflare|cf-chl-|challenge-platform`)
)

type solveRun struct {
	done chan struct{}
	err  error
}

func clrFile() string {
	mu.Lock()
	defer mu.Unlock()
	ensure()
	return filepath.Join(dataDir, "cf-clearance.json")
}

// clrLoad: callers hold clrMu.
func clrLoad() map[string]*clr {
	if clrs == nil {
		clrs = map[string]*clr{}
		if b, err := os.ReadFile(clrFile()); err == nil {
			_ = json.Unmarshal(b, &clrs)
			if clrs == nil {
				clrs = map[string]*clr{}
			}
		}
	}
	return clrs
}

func clrSave() {
	f := clrFile()
	_ = os.MkdirAll(filepath.Dir(f), 0o755)
	b, _ := json.Marshal(clrs)
	if err := os.WriteFile(f, b, 0o600); err != nil {
		slog.Warn("cf clearance not saved", "mod", "catalog-http", "err", err)
	}
}

func kept(s Source) *clr {
	clrMu.Lock()
	defer clrMu.Unlock()
	if c := clrLoad()[string(s)]; c != nil {
		cp := *c
		return &cp
	}
	return nil
}

// RenewClearance solves the challenge for a source through its FlareSolverr and proxy; concurrent callers share one solve.
func RenewClearance(s Source, rawURL string) error {
	clrMu.Lock()
	if r := solving[s]; r != nil {
		clrMu.Unlock()
		<-r.done
		return r.err
	}
	r := &solveRun{done: make(chan struct{})}
	solving[s] = r
	clrMu.Unlock()
	t0 := time.Now()
	r.err = solve(s, rawURL)
	if r.err != nil {
		slog.Warn("page failed", "mod", "catalog-http", "via", "cf-solve", "url", short(rawURL), "ms", time.Since(t0).Milliseconds(), "err", r.err)
	} else if time.Since(t0) > 8*time.Second {
		slog.Info("page slow", "mod", "catalog-http", "via", "cf-solve", "url", short(rawURL), "ms", time.Since(t0).Milliseconds())
	}
	clrMu.Lock()
	delete(solving, s)
	clrMu.Unlock()
	close(r.done)
	return r.err
}

func solve(s Source, rawURL string) error {
	solver := SolverOf(s)
	if solver == "" {
		return fmt.Errorf("%s 被 Cloudflare 拦截，没有配置 SOURCE_FLARESOLVERR", s)
	}
	body := map[string]any{"cmd": "request.get", "url": rawURL, "maxTimeout": 60000}
	if p := regexp.MustCompile(`(?i)^socks5h:`).ReplaceAllString(ProxyOf(s), "socks5:"); p != "" {
		body["proxy"] = map[string]string{"url": p}
	}
	b, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", solver, bytes.NewReader(b))
	req.Header.Set("content-type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var d struct {
		Status   string  `json:"status"`
		Message  *string `json:"message"`
		Solution *struct {
			UserAgent string `json:"userAgent"`
			Cookies   []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"cookies"`
		} `json:"solution"`
	}
	if err := json.NewDecoder(res.Body).Decode(&d); err != nil {
		return err
	}
	var cf string
	found := false
	if d.Solution != nil {
		for _, c := range d.Solution.Cookies {
			if c.Name == "cf_clearance" {
				cf, found = c.Value, true
				break
			}
		}
	}
	if d.Status != "ok" || !found || d.Solution.UserAgent == "" {
		msg := "没拿到 cf_clearance"
		if d.Message != nil {
			msg = *d.Message
		}
		return fmt.Errorf("Cloudflare 验证没过：%s", msg)
	}
	u, _ := url.Parse(rawURL)
	clrMu.Lock()
	clrLoad()[string(s)] = &clr{UA: d.Solution.UserAgent, Cookie: "cf_clearance=" + cf, At: time.Now().UnixMilli(), Host: u.Host}
	clrSave()
	clrMu.Unlock()
	slog.Info("cloudflare clearance renewed", "mod", "catalog-http", "source", string(s))
	return nil
}

// Hanime1's Cloudflare refuses Go's/Node's HTTP client by its TLS fingerprint even with a valid clearance
// (403 「Attention Required」), but serves curl: its requests go through a curl child process (no shell).
var curlSources = map[Source]bool{Hanime1: true}

// Init: request options for ProxiedRaw.
type Init struct {
	Method string
	Body   *string
	Manual bool // don't follow redirects
}

func curlFetch(rawURL string, h map[string]string, init Init, proxy string) (*http.Response, error) {
	method := init.Method
	if method == "" {
		method = "GET"
	}
	args := []string{"-sS", "-i", "--compressed", "--max-time", "25", "-X", method}
	if !init.Manual {
		args = append(args, "-L")
	}
	if proxy != "" {
		args = append(args, "-x", regexp.MustCompile(`(?i)^socks5:`).ReplaceAllString(proxy, "socks5h:"))
	}
	for k, v := range h {
		args = append(args, "-H", k+": "+v)
	}
	if init.Body != nil {
		args = append(args, "--data-binary", *init.Body)
	}
	args = append(args, "--", rawURL)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "curl", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("curl: %v %s", err, strings.TrimSpace(errb.String()))
	}
	// -i puts every header block (proxy CONNECT, redirects, final) before the body: keep the last one
	body := out.Bytes()
	head := ""
	for bytes.HasPrefix(body, []byte("HTTP/")) {
		end := bytes.Index(body, []byte("\r\n\r\n"))
		if end < 0 {
			break
		}
		head = string(body[:end])
		body = body[end+4:]
	}
	lines := strings.Split(head, "\r\n")
	status := 502
	if f := strings.Fields(lines[0]); len(f) > 1 {
		if n, err := strconv.Atoi(f[1]); err == nil && n > 0 {
			status = n
		}
	}
	hs := http.Header{}
	for _, l := range lines[1:] {
		if i := strings.Index(l, ":"); i > 0 {
			hs.Add(strings.TrimSpace(l[:i]), strings.TrimSpace(l[i+1:]))
		}
	}
	hs.Del("content-encoding") // curl already decoded the body
	hs.Del("content-length")
	req, _ := http.NewRequest(method, rawURL, nil)
	return &http.Response{StatusCode: status, Status: strconv.Itoa(status), Header: hs, Body: io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)), Request: req}, nil
}

// cancelBody cancels the request context when the body is closed (the deadline covers reading it).
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancelBody) Close() error { err := b.ReadCloser.Close(); b.cancel(); return err }

func goFetch(rawURL string, h map[string]string, init Init, s Source) (*http.Response, error) {
	method := init.Method
	if method == "" {
		method = "GET"
	}
	var rd io.Reader
	if init.Body != nil {
		rd = strings.NewReader(*init.Body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	req, err := http.NewRequestWithContext(ctx, method, rawURL, rd)
	if err != nil {
		cancel()
		return nil, err
	}
	for k, v := range h {
		req.Header.Set(k, v)
	}
	res, err := Client(s, !init.Manual).Do(req)
	if err != nil {
		cancel()
		return nil, err
	}
	res.Body = cancelBody{res.Body, cancel}
	return res, nil
}

// ProxiedRaw sends one request of a source through its exit, with its kept Cloudflare clearance; a challenge is
// solved once and the request retried. headers use lower-case names and replace the defaults of the same name.
// The caller closes the body.
func ProxiedRaw(rawURL string, headers map[string]string, init Init, s Source) (*http.Response, error) {
	if s == "" {
		s = Javdb
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		c := kept(s)
		if c != nil && c.Host != u.Host { // only for the host it was solved on (not the image CDN)
			c = nil
		}
		h := map[string]string{"user-agent": UA, "accept-language": "zh-CN,zh;q=0.9"}
		for k, v := range headers {
			h[strings.ToLower(k)] = v
		}
		if c != nil {
			h["user-agent"] = c.UA // the clearance only holds with the browser that solved it
			parts := []string{c.Cookie}
			if v := headers["cookie"]; v != "" {
				parts = append(parts, v)
			}
			h["cookie"] = strings.Join(parts, "; ")
		}
		var res *http.Response
		if curlSources[s] {
			res, err = curlFetch(rawURL, h, init, ProxyOf(s))
		} else {
			res, err = goFetch(rawURL, h, init, s)
		}
		if err != nil {
			return nil, err
		}
		if (res.StatusCode != 403 && res.StatusCode != 503) || res.Header.Get("server") != "cloudflare" {
			return res, nil
		}
		// JavDB marks its challenge with cf-mitigated; Hanime1 answers with an 「Attention Required」 page instead
		if res.Header.Get("cf-mitigated") == "challenge" {
			res.Body.Close()
		} else {
			b, rerr := io.ReadAll(res.Body)
			res.Body.Close()
			if rerr != nil {
				return nil, rerr
			}
			if !cfPage.Match(b) {
				res.Body = io.NopCloser(bytes.NewReader(b))
				return res, nil
			}
		}
		if c != nil {
			clrMu.Lock()
			delete(clrLoad(), string(s))
			clrSave()
			clrMu.Unlock()
		}
		if attempt > 0 {
			return nil, fmt.Errorf("%s 刚过的 Cloudflare 验证不被接受", s)
		}
		if err := RenewClearance(s, rawURL); err != nil {
			return nil, err
		}
	}
}

func short(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	if len(u) > 160 {
		u = u[:160]
	}
	return u
}
