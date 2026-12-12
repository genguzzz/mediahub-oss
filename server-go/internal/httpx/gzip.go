package httpx

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

// Gzip compresses text answers (JSON, HTML, CSS, JavaScript, SVG, plain text) of 1 KB or more for clients that
// take gzip, whatever proxy is in front (the home rows: 49 KB → 22 KB). Left as
// they are: answers already encoded (the prebuilt asset gzips), ranges, event streams (search SSE, flushed as
// they go), media and images. A response that is already being streamed (Flush before 1 KB) is not held back.
func Gzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "HEAD" || r.Header.Get("Range") != "" || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		defer gw.finish()
		next.ServeHTTP(gw, r)
	})
}

func acceptsGzip(ae string) bool {
	for _, p := range strings.Split(ae, ",") {
		name, q, _ := strings.Cut(strings.TrimSpace(p), ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") && strings.ReplaceAll(strings.TrimSpace(q), " ", "") != "q=0" {
			return true
		}
	}
	return false
}

const gzipMin = 1024

var gzPool = sync.Pool{New: func() any { z, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression); return z }}

func compressible(ct string) bool {
	ct = strings.ToLower(ct)
	return strings.HasPrefix(ct, "application/json") || strings.HasPrefix(ct, "text/html") || strings.HasPrefix(ct, "text/css") ||
		strings.HasPrefix(ct, "text/plain") || strings.HasPrefix(ct, "text/javascript") || strings.HasPrefix(ct, "application/javascript") ||
		strings.HasPrefix(ct, "image/svg+xml")
}

// gzipWriter decides at the first write: pass through, or hold up to gzipMin bytes and then compress.
type gzipWriter struct {
	http.ResponseWriter
	status  int
	decided bool
	pass    bool
	buf     bytes.Buffer
	zw      *gzip.Writer
}

func (g *gzipWriter) WriteHeader(s int) {
	if g.status == 0 {
		g.status = s
	}
	if !g.decided {
		h := g.Header()
		if s < 200 || s == 204 || s == 304 || s == 206 || h.Get("Content-Encoding") != "" || !compressible(h.Get("Content-Type")) {
			g.passThrough()
		}
	}
}

func (g *gzipWriter) passThrough() {
	g.decided, g.pass = true, true
	if g.status == 0 {
		g.status = 200
	}
	g.ResponseWriter.WriteHeader(g.status)
	if g.buf.Len() > 0 {
		_, _ = g.ResponseWriter.Write(g.buf.Bytes())
		g.buf.Reset()
	}
}

func (g *gzipWriter) startGzip() {
	g.decided = true
	h := g.Header()
	h.Del("Content-Length")
	h.Set("Content-Encoding", "gzip")
	h.Add("Vary", "Accept-Encoding")
	if g.status == 0 {
		g.status = 200
	}
	g.ResponseWriter.WriteHeader(g.status)
	g.zw = gzPool.Get().(*gzip.Writer)
	g.zw.Reset(g.ResponseWriter)
	_, _ = g.zw.Write(g.buf.Bytes())
	g.buf.Reset()
}

func (g *gzipWriter) Write(b []byte) (int, error) {
	if g.status == 0 {
		if g.Header().Get("Content-Type") == "" {
			g.Header().Set("Content-Type", http.DetectContentType(b))
		}
		g.WriteHeader(200)
	}
	if g.pass {
		return g.ResponseWriter.Write(b)
	}
	if g.zw != nil {
		return g.zw.Write(b)
	}
	g.buf.Write(b)
	if g.buf.Len() >= gzipMin {
		g.startGzip()
	}
	return len(b), nil
}

// Flush sends what there is: a streamed text answer (SSE is passed through already) is compressed from here on
// only if it had reached gzipMin, otherwise it goes out as is.
func (g *gzipWriter) Flush() {
	if !g.decided {
		g.passThrough()
	}
	if g.zw != nil {
		_ = g.zw.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipWriter) finish() {
	switch {
	case g.zw != nil:
		_ = g.zw.Close()
		g.zw.Reset(nil)
		gzPool.Put(g.zw)
	case !g.decided && g.status != 0:
		g.passThrough() // under gzipMin: sent as is
	}
}
