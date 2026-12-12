package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
)

func TestWebAuth(t *testing.T) {
	cfg := &config.Config{AppToken: t.Name(), AdminToken: t.Name() + "Admin"}
	handler := middleware(cfg, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	for _, tc := range []struct {
		method, path, auth string
		status             int
	}{
		{"GET", "/v1/session", "", 401},
		{"GET", "/v1/session?token=" + cfg.AppToken, "", 401},
		{"GET", "/admin/config?token=" + cfg.AdminToken, "", 401},
		{"GET", "/v1/img/emby/1?token=" + cfg.AppToken, "", 200},
		{"GET", "/v1/img/emby/1?token=" + cfg.AppToken, "Bearer wrong", 401},
		{"POST", "/v1/img/emby/1?token=" + cfg.AppToken, "", 401},
		{"GET", "/v1/session", "Bearer " + cfg.AppToken, 200},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", tc.auth)
		req.AddCookie(&http.Cookie{Name: "mh_token", Value: cfg.AppToken})
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.status {
			t.Errorf("%s %s got %d", tc.method, req.URL.Path, rec.Code)
		}
	}
	for _, origin := range []string{"capacitor://localhost", "null", ""} {
		req := httptest.NewRequest("OPTIONS", "/v1/ingest", nil)
		req.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		allow := rec.Header().Get("Access-Control-Allow-Origin")
		if rec.Code != 204 || allow != "*" {
			t.Errorf("CORS for %q: %d %q", origin, rec.Code, allow)
		}
	}
}
