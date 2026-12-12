package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
)

func TestHLSProxy(t *testing.T) {
	cfg := &config.Config{AppToken: t.Name(), EmbyAPIKey: t.Name() + "Upstream"}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != cfg.EmbyAPIKey || r.Header.Get("Authorization") != "" || r.URL.Query().Has("token") {
			t.Error("unexpected upstream credentials")
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		fmt.Fprintf(w, "#EXTM3U\n#EXT-X-MAP:URI=\"init.mp4\"\nmain.m3u8?api_key=%s\nsegment.ts\n//external/clip.ts\n/other\n", cfg.EmbyAPIKey)
	}))
	defer upstream.Close()
	cfg.EmbyPlayURL = upstream.URL
	proxy := embyProxy(cfg)
	req := httptest.NewRequest("GET", "/emby/Videos/1/master.m3u8?token="+cfg.AppToken, nil)
	rec := httptest.NewRecorder()
	proxy.ServeHTTP(rec, req)
	b := rec.Body.String()
	if rec.Code != 200 || strings.Contains(b, cfg.EmbyAPIKey) || strings.Count(b, "token="+cfg.AppToken) != 3 || !strings.Contains(b, "//external/clip.ts\n/other\n") || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("HLS proxy failed to scope credentials")
	}
	for _, path := range []string{"/emby/Users", "/emby/Videos/1/stream"} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest("GET", path, nil)
		req.AddCookie(&http.Cookie{Name: "mh_token", Value: cfg.AppToken})
		proxy.ServeHTTP(rec, req)
		if rec.Code < 400 {
			t.Error("unexpected access")
		}
	}
}
