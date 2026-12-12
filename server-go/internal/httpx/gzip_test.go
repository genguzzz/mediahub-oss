package httpx

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func serve(h http.HandlerFunc, hdr map[string]string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/x", nil)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	Gzip(h).ServeHTTP(rec, req)
	return rec
}

func TestGzipJSON(t *testing.T) {
	big := map[string]any{"items": strings.Repeat("影库 abc ", 500)}
	h := func(w http.ResponseWriter, r *http.Request) { Write(w, 200, big) }
	rec := serve(h, map[string]string{"Accept-Encoding": "br, gzip"})
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("Vary") != "Accept-Encoding" {
		t.Fatalf("not compressed: %v", rec.Header())
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(zr)
	if !bytes.Contains(b, []byte("影库 abc")) {
		t.Fatalf("body %q", b[:40])
	}
	// no gzip asked, small answer, error status: as they are
	if rec := serve(h, nil); rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("compressed without Accept-Encoding")
	}
	small := serve(func(w http.ResponseWriter, r *http.Request) { Write(w, 404, map[string]string{"error": "没有"}) }, map[string]string{"Accept-Encoding": "gzip"})
	if small.Code != 404 || small.Header().Get("Content-Encoding") != "" || !strings.Contains(small.Body.String(), "没有") {
		t.Fatalf("small: %d %v %q", small.Code, small.Header(), small.Body)
	}
	if rec := serve(h, map[string]string{"Accept-Encoding": "gzip;q=0"}); rec.Header().Get("Content-Encoding") != "" {
		t.Fatal("gzip;q=0 compressed")
	}
}

func TestGzipSkips(t *testing.T) {
	data := bytes.Repeat([]byte("a"), 4000)
	for name, h := range map[string]http.HandlerFunc{
		"sse": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "text/event-stream")
			w.Write(data)
			w.(http.Flusher).Flush()
		},
		"image": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "image/jpeg")
			w.Write(data)
		},
		"encoded": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("content-type", "text/javascript")
			w.Header().Set("content-encoding", "gzip")
			w.Write(data)
		},
	} {
		rec := serve(h, map[string]string{"Accept-Encoding": "gzip"})
		if name != "encoded" && rec.Header().Get("Content-Encoding") != "" || rec.Body.Len() != len(data) {
			t.Fatalf("%s: %v %d", name, rec.Header(), rec.Body.Len())
		}
	}
}
