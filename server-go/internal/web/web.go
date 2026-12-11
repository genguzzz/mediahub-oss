// Package web: the built-in web UI. It serves the single-page app (plain HTML + JS modules, no build step) at
// / and /web/..., the Emby proxy at /emby/... (playback through the gateway, Emby key added server-side), and the
// Emby 管理 API under /v1/embyadmin (admin.go). See README.md in this folder.
package web

import (
	"bytes"
	"crypto/subtle"
	"embed"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

//go:embed static
var embedded embed.FS

// Register adds this package's routes.
func Register(mux *http.ServeMux, cfg *config.Config, em *emby.Client) {
	var files fs.FS
	if cfg.WebDir != "" {
		files = os.DirFS(cfg.WebDir) // development: edit files without rebuilding
		slog.Info("web ui from disk", "mod", "web", "dir", cfg.WebDir)
	} else {
		files, _ = fs.Sub(embedded, "static")
	}
	static := http.StripPrefix("/web/", http.FileServer(http.FS(files)))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(files, "index.html")
		if err != nil {
			http.Error(w, "web ui missing", 500)
			return
		}
		h := w.Header()
		h.Set("content-type", "text/html; charset=utf-8")
		h.Set("cache-control", "no-cache")
		h.Set("x-content-type-options", "nosniff")
		h.Set("referrer-policy", "same-origin")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /web/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("cache-control", "no-cache") // small files; revalidated by Last-Modified / ETag-less 304
		w.Header().Set("x-content-type-options", "nosniff")
		static.ServeHTTP(w, r)
	})
	mux.Handle("/emby/", embyProxy(cfg))
	registerAdmin(mux, cfg, em)
}

// ---------- /emby proxy ----------

// requestToken reads the app token like the /v1 middleware: bearer header, ?token= or the mh_token cookie.
func requestToken(r *http.Request) string {
	if a := r.Header.Get("authorization"); strings.HasPrefix(a, "Bearer ") {
		return strings.TrimPrefix(a, "Bearer ")
	}
	if t := r.URL.Query().Get("token"); t != "" {
		return t
	}
	if c, err := r.Cookie("mh_token"); err == nil {
		return c.Value
	}
	return ""
}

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
			if key != "" {
				pr.Out.Header.Set("X-Emby-Token", key)
			}
		},
		// No redirect following here: a 302 for /Videos/ goes to the browser (115 CDN direct).
		FlushInterval: -1,
		ModifyResponse: func(res *http.Response) error {
			res.Header.Del("set-cookie")
			if loc := res.Header.Get("location"); loc != "" {
				loc = scrub(loc)
				if strings.HasPrefix(loc, cfg.EmbyPlayURL+"/") { // the gateway's own address → same origin
					loc = strings.TrimPrefix(loc, cfg.EmbyPlayURL)
				}
				res.Header.Set("location", loc)
			}
			ct := strings.ToLower(res.Header.Get("content-type"))
			textual := strings.Contains(ct, "json") || strings.Contains(ct, "mpegurl") || strings.HasPrefix(ct, "text/") || strings.Contains(ct, "xml")
			if key == "" || !textual || res.ContentLength > 16<<20 {
				return nil
			}
			// Playlists and PlaybackInfo can echo the key in URLs; drop it before it reaches the browser.
			b, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
			res.Body.Close()
			if err != nil {
				return err
			}
			b = []byte(scrub(string(b)))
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
		if subtle.ConstantTimeCompare([]byte(requestToken(r)), []byte(cfg.AppToken)) != 1 {
			httpx.Write(w, 401, map[string]string{"error": "unauthorized"})
			return
		}
		// Ask for identity encoding so text bodies can be scrubbed; video bytes are not compressed anyway.
		r.Header.Del("accept-encoding")
		rp.ServeHTTP(w, r)
	})
}
