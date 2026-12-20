// mediahub (Go): the 影库 backend in one process — the app API (/v1, /admin, /updates), TMDb, subscriptions,
// indexer search with the selection policy, the 115 / NAS buffer → strm → Emby ingest pipeline, the online
// catalogs, and the built-in web UI (/). See server-go/README.md.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/auth"
	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/migrate"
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
	if why := cfg.OpenListPublicProblem(); why != "" && cfg.OpenListURL != "" {
		// not fatal (browsing and the web player still work), but every strm written now would fail on clients:
		// ingest refuses to write them, and 健康检查 lists it
		slog.Error("config: strm would be unplayable on clients", "why", why)
	}
	cache.Load(cfg.DataDir)
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		slog.Error("store", "err", err)
		os.Exit(1)
	}
	defer st.Close()
	if len(os.Args) == 3 && os.Args[1] == "import-plugin" {
		// one-off: move the MoviePilot plugin's state in (docs/GO_SERVER.md, 怎么切换); the server must be stopped,
		// or its pipeline round would write the same records at the same time
		if c, err := net.DialTimeout("tcp", cfg.Host+":"+cfg.Port, time.Second); err == nil {
			c.Close()
			slog.Error("import-plugin: the server is running on this data; stop it first", "addr", cfg.Host+":"+cfg.Port)
			os.Exit(1)
		}
		os.Exit(importPlugin(st, os.Args[2]))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	em := emby.New(cfg.EmbyURL, cfg.EmbyAPIKey, cfg.EmbyUser, cfg.EmbyPass, cfg.EmbyLibRoot)
	mux := http.NewServeMux()
	az := auth.New(cfg, st, em)
	az.Register(mux)
	server.Register(ctx, mux, cfg, st, em)
	if miss := cfg.Missing(); len(miss) > 0 {
		slog.Warn("not configured (features using them answer 503)", "missing", strings.Join(miss, ", "))
	}

	srv := &http.Server{Addr: cfg.Host + ":" + cfg.Port, Handler: httpx.Gzip(middleware(cfg, az, mux)), ReadHeaderTimeout: 20 * time.Second}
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

func importPlugin(st *store.Store, path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		slog.Error("import-plugin", "err", err)
		return 1
	}
	var d migrate.Dump
	if err := json.Unmarshal(b, &d); err != nil {
		slog.Error("import-plugin: not a dump", "err", err)
		return 1
	}
	r, err := migrate.Plugin(st, &d)
	out, _ := json.MarshalIndent(r, "", "  ")
	os.Stdout.Write(append(out, '\n'))
	if err != nil {
		slog.Error("import-plugin", "err", err)
		return 1
	}
	return 0
}

var ridOK = regexp.MustCompile(`^[\w-]{6,64}$`)

// tokenOK checks ADMIN_TOKEN for /admin (Bearer only).
func tokenOK(r *http.Request, want string) bool {
	h := r.Header.Get("authorization")
	got := strings.TrimPrefix(h, "Bearer ")
	if got == h {
		got = ""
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

func middleware(cfg *config.Config, az *auth.Service, next http.Handler) http.Handler {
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
		// Any origin (as the Node server), never with credentials: a foreign page cannot send the session cookie
		// along (SameSite=Strict, and cookie-authenticated changes must come from this origin — auth.Check).
		// Bearer tokens cover the iOS shell (capacitor://localhost) and the app's web preview build.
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
		if strings.HasPrefix(p, "/admin/") && !tokenOK(r, cfg.AdminToken) {
			httpx.Write(w, 401, map[string]string{"error": "unauthorized"})
			return
		}
		if strings.HasPrefix(p, "/v1/") || strings.HasPrefix(p, "/emby/") {
			var ok bool
			if r, ok = az.Check(w, r); !ok {
				return
			}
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
