// mediahub (Go): the 影库 backend in one process — the app API (/v1, /admin, /updates), TMDb, subscriptions,
// indexer search with the selection policy, the 115 / NAS buffer → strm → Emby ingest pipeline, the online
// catalogs, and the built-in web UI (/). See server-go/README.md.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/server"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

func main() {
	level := slog.LevelInfo
	if os.Getenv("LOG_LEVEL") == "debug" {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level})))
	cfg, err := config.Load()
	if err != nil {
		slog.Error("config", "err", err)
		os.Exit(1)
	}
	cache.Load(cfg.DataDir)
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		slog.Error("store", "err", err)
		os.Exit(1)
	}
	defer st.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	em := emby.New(cfg.EmbyURL, cfg.EmbyAPIKey, cfg.EmbyUser, cfg.EmbyPass, cfg.EmbyLibRoot)
	mux := http.NewServeMux()
	server.Register(ctx, mux, cfg, st, em)
	if miss := cfg.Missing(); len(miss) > 0 {
		slog.Warn("not configured (features using them answer 503)", "missing", strings.Join(miss, ", "))
	}

	srv := &http.Server{Addr: cfg.Host + ":" + cfg.Port, Handler: middleware(cfg, mux), ReadHeaderTimeout: 20 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 10*time.Second)
		defer c()
		_ = srv.Shutdown(sctx)
	}()
	slog.Info("listening", "addr", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("listen", "err", err)
		os.Exit(1)
	}
}

var ridOK = regexp.MustCompile(`^[\w-]{6,64}$`)

func tokenOK(r *http.Request, want string) bool {
	auth := r.Header.Get("authorization")
	got := strings.TrimPrefix(auth, "Bearer ")
	if got == auth {
		got = ""
	}
	if auth == "" && (r.Method == "GET" || r.Method == "HEAD") && (strings.HasPrefix(r.URL.Path, "/v1/img/") || strings.HasPrefix(r.URL.Path, "/v1/remux/") || r.URL.Path == "/v1/subs/file") {
		got = r.URL.Query().Get("token")
	}
	return want != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

type recorder struct {
	http.ResponseWriter
	status int
}

func (r *recorder) WriteHeader(s int) { r.status = s; r.ResponseWriter.WriteHeader(s) }
func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func middleware(cfg *config.Config, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rid := r.Header.Get("x-request-id")
		if !ridOK.MatchString(rid) {
			b := make([]byte, 6)
			_, _ = rand.Read(b)
			rid = hex.EncodeToString(b)
		}
		r = httpx.WithRequestID(r, rid)
		h := w.Header()
		h.Set("x-request-id", rid)
		// Any origin (as the Node server): auth is a bearer token, never a cookie, so a foreign page gains nothing.
		// Covers the iOS shell (capacitor://localhost) and the app's web preview build.
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Expose-Headers", "Content-Range, Accept-Ranges, x-request-id, x-cache-epoch, x-cache-max-age, x-config-version")
		if r.Method == "OPTIONS" {
			h.Set("access-control-allow-methods", "GET,HEAD,POST,PUT,DELETE,OPTIONS")
			h.Set("access-control-allow-headers", "authorization,content-type,x-request-id,x-app-version,range")
			h.Set("access-control-max-age", "86400")
			w.WriteHeader(204)
			return
		}
		p := r.URL.Path
		if strings.HasPrefix(p, "/v1/") && !tokenOK(r, cfg.AppToken) || strings.HasPrefix(p, "/admin/") && !tokenOK(r, cfg.AdminToken) {
			httpx.Write(w, 401, map[string]string{"error": "unauthorized"})
			return
		}
		if strings.HasPrefix(p, "/v1/") {
			for k, v := range cache.Headers() {
				h.Set(k, v)
			}
		}
		img := strings.HasPrefix(p, "/v1/img/") || strings.HasPrefix(p, "/emby/") || strings.HasPrefix(p, "/web/") || p == "/"
		if !img {
			slog.Info("req", "rid", rid, "method", r.Method, "url", p, "appVersion", r.Header.Get("x-app-version"))
		}
		t0 := time.Now()
		rec := &recorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		ms := time.Since(t0).Milliseconds()
		if !img {
			slog.Info("res", "rid", rid, "status", rec.status, "ms", ms)
		} else if rec.status >= 400 || ms > 3000 {
			slog.Warn("img res", "rid", rid, "status", rec.status, "ms", ms, "url", p)
		}
	})
}
