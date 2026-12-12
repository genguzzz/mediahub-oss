package web

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
)

// The remux routes register only where ffmpeg exists; register them with a stand-in so a pattern clash (which
// panics at startup) shows up here rather than on the server.
func TestRemuxRoutesRegister(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/embyadmin/stream/{id}/link", func(http.ResponseWriter, *http.Request) {})
	registerRemux(mux, &config.Config{}, nil, func(context.Context, string, string, string) (string, int64, error) { return "", 0, nil })
	for _, p := range []string{"GET /v1/remux/open/123", "GET /v1/remux/play/abc", "GET /v1/remux/sub/123", "POST /v1/remux/sub/123/at", "GET /v1/remux/sub/123/font/0"} {
		method, path, _ := strings.Cut(p, " ")
		r, _ := http.NewRequest(method, path, nil)
		if _, pat := mux.Handler(r); pat == "" {
			t.Errorf("%s: no route", p)
		}
	}
}

func TestParseRange(t *testing.T) {
	for _, c := range []struct {
		h        string
		from, to int64
	}{
		{"", 0, 99}, {"bytes=0-", 0, 99}, {"bytes=10-19", 10, 19}, {"bytes=90-500", 90, 99},
		{"bytes=100-", -1, 0}, {"bytes=-5", -1, 0}, {"bytes=x-", -1, 0},
	} {
		if f, to := parseRange(c.h, 100); f != c.from || (f >= 0 && to != c.to) {
			t.Errorf("%q: got %d-%d, want %d-%d", c.h, f, to, c.from, c.to)
		}
	}
}
