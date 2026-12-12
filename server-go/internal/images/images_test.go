package images

import (
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
)

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

func TestPaths(t *testing.T) {
	cases := []struct{ got, want string }{
		{str(TMDBPath("/abc.jpg", "")), "https://image.tmdb.org/t/p/w342/abc.jpg"},
		{str(TMDBPath("https://image.tmdb.org/t/p/original/x_Y-1.png", "w780")), "https://image.tmdb.org/t/p/w780/x_Y-1.png"},
		{str(TMDBPath("/abc.gif", "")), "<nil>"},
		{str(TMDBPath("", "")), "<nil>"},
		{str(PosterPath("/p.jpg")), "https://image.tmdb.org/t/p/w342/p.jpg"},
		{str(PosterPath("http://img1.doubanio.com/view/photo/p1.jpg")), "https://img1.doubanio.com/view/photo/p1.jpg"},
		{str(PosterPath("https://lain.bgm.tv/pic/cover/l/ab/cd.jpg")), "https://lain.bgm.tv/r/400/pic/cover/l/ab/cd.jpg"},
		{str(PosterPath("https://hanime-cdn.com/images/a b.jpg")), "/v1/img/ext?u=https%3A%2F%2Fhanime-cdn.com%2Fimages%2Fa%2520b.jpg"},
		{str(PosterPath("https://example.com/x.jpg")), "<nil>"},
	}
	for i, c := range cases {
		if c.got != c.want {
			t.Errorf("%d: got %q want %q", i, c.got, c.want)
		}
	}
}

func TestTMDBRouteAndCache(t *testing.T) {
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/w342/abc.jpg" {
			w.WriteHeader(404)
			return
		}
		w.Header().Set("content-type", "image/jpeg")
		w.Write([]byte("JPEG"))
	}))
	defer up.Close()
	dir := t.TempDir()
	s := &service{cacheDir: dir, tmdbBase: up.URL, eg: newEgress("tmdb=direct", ""), inflight: map[string]*call{}}
	mux := http.NewServeMux()
	register(mux, s)

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/v1/img/tmdb/w342/abc.jpg", nil))
		if rec.Code != 200 || rec.Body.String() != "JPEG" || rec.Header().Get("cache-control") != "private, max-age=31536000, immutable" || rec.Header().Get("content-type") != "image/jpeg" {
			t.Fatalf("got %d %q %v", rec.Code, rec.Body, rec.Header())
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits %d, want 1 (second from cache)", hits.Load())
	}
	b, err := os.ReadFile(s.cacheFile("tmdb:w342:abc.jpg"))
	if err != nil || string(b) != "image/jpeg\nJPEG" {
		t.Fatalf("cache file %q %v", b, err)
	}

	for p, code := range map[string]int{"/v1/img/tmdb/w342/missing.jpg": 404, "/v1/img/tmdb/w999/abc.jpg": 400, "/v1/img/tmdb/w342/a.gif": 400,
		"/v1/img/ext?u=https://example.com/a.jpg": 404, "/v1/img/ext?u=nope": 400, "/v1/img/emby/abc?w=20": 400, "/v1/img/emby/abc?type=Banner": 400} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", p, nil))
		if rec.Code != code {
			t.Errorf("%s: %d want %d", p, rec.Code, code)
		}
	}
}
