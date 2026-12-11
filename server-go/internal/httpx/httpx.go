// Package httpx: small helpers shared by every route — JSON handlers that return (value, error), errors that
// carry an HTTP status and a machine-readable code (the app acts on `code`), query parsing, and an outbound
// HTTP client with per-call timeouts.
package httpx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Error is returned by handlers: Status picks the HTTP status, Msg is shown to the user (Simplified Chinese), Code
// is optional (e.g. "login_required").
type Error struct {
	Status int
	Msg    string
	Code   string
}

func (e *Error) Error() string { return e.Msg }

func Errf(status int, format string, a ...any) *Error {
	return &Error{Status: status, Msg: fmt.Sprintf(format, a...)}
}

// BadRequest is the answer for a request that fails validation (same text as the Node server: 参数不对).
func BadRequest(why string) *Error {
	if why == "" {
		why = "参数不对"
	}
	return &Error{Status: 400, Msg: why}
}

// Raw marks a handler result that has already been written to the ResponseWriter.
type Raw struct{}

// Handler is a JSON route: return the value to encode, or an error.
type Handler func(w http.ResponseWriter, r *http.Request) (any, error)

// JSON adapts a Handler to http.HandlerFunc.
func JSON(h Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := h(w, r)
		if err != nil {
			WriteError(w, r, err)
			return
		}
		if _, ok := v.(Raw); ok {
			return
		}
		Write(w, 200, v)
	}
}

func Write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("content-type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	status, msg, code := 500, err.Error(), ""
	var he *Error
	var ue *UpstreamError
	if errors.As(err, &he) {
		status, msg, code = he.Status, he.Msg, he.Code
	} else if errors.As(err, &ue) {
		status = ue.Status
	}
	slog.Warn("error", "rid", RequestID(r), "url", r.URL.Path, "err", msg, "status", status, "code", code)
	body := map[string]any{"error": msg}
	if code != "" {
		body["code"] = code
	}
	Write(w, status, body)
}

// ---------- request helpers ----------

type ridKey struct{}

func WithRequestID(r *http.Request, id string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), ridKey{}, id))
}

func RequestID(r *http.Request) string {
	if r == nil {
		return ""
	}
	if v, ok := r.Context().Value(ridKey{}).(string); ok {
		return v
	}
	return ""
}

// Body decodes a JSON body into v; an empty body leaves v as is.
func Body(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return BadRequest("")
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, v); err != nil {
		return BadRequest("")
	}
	return nil
}

// Q reads query values with defaults and bounds.
type Q struct{ url.Values }

func Query(r *http.Request) Q { return Q{r.URL.Query()} }

func (q Q) Str(k, def string) string {
	if v := q.Get(k); v != "" {
		return v
	}
	return def
}

// Int returns the integer value of k clamped to [min, max]; a malformed value is an error.
func (q Q) Int(k string, def, min, max int) (int, error) {
	s := q.Get(k)
	if s == "" {
		return def, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < min || n > max {
		return 0, BadRequest("")
	}
	return n, nil
}

// OptInt returns nil when absent.
func (q Q) OptInt(k string) (*int, error) {
	s := q.Get(k)
	if s == "" {
		return nil, nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return nil, BadRequest("")
	}
	return &n, nil
}

// Bool: "1" / "true" only ("false" is false — the old z.coerce.boolean trap).
func (q Q) Bool(k string) bool {
	v := q.Get(k)
	return v == "1" || v == "true"
}

// ---------- outbound ----------

// UpstreamError: an outside service answered with an error; Status is passed on (502 for no answer).
type UpstreamError struct {
	Status int
	Msg    string
}

func (e *UpstreamError) Error() string { return e.Msg }

// Client is the shared outbound client; per call deadlines come from the context.
var Client = &http.Client{Timeout: 0, Transport: &http.Transport{
	Proxy: http.ProxyFromEnvironment, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second,
	TLSHandshakeTimeout: 20 * time.Second, ResponseHeaderTimeout: 120 * time.Second,
}}

// Do sends req with a timeout and decodes a JSON answer into out (out may be nil). Non-2xx becomes UpstreamError.
func Do(ctx context.Context, c *http.Client, req *http.Request, timeout time.Duration, out any) error {
	if c == nil {
		c = Client
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	t0 := time.Now()
	res, err := c.Do(req.WithContext(ctx))
	if err != nil {
		return &UpstreamError{Status: 502, Msg: fmt.Sprintf("%s 无响应：%v", req.URL.Host, shortErr(err))}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
	if ms := time.Since(t0); ms > 5*time.Second {
		slog.Info("slow upstream", "host", req.URL.Host, "path", req.URL.Path, "ms", ms.Milliseconds())
	}
	if err != nil {
		return &UpstreamError{Status: 502, Msg: fmt.Sprintf("%s 读取失败：%v", req.URL.Host, err)}
	}
	if res.StatusCode >= 300 {
		snippet := strings.TrimSpace(string(data))
		if len(snippet) > 160 {
			snippet = snippet[:160]
		}
		st := res.StatusCode
		if st < 400 {
			st = 502
		}
		return &UpstreamError{Status: st, Msg: fmt.Sprintf("%s 返回 %d %s", req.URL.Host, res.StatusCode, snippet)}
	}
	if out == nil {
		return nil
	}
	if b, ok := out.(*[]byte); ok {
		*b = data
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return &UpstreamError{Status: 502, Msg: fmt.Sprintf("%s 返回的不是 JSON", req.URL.Host)}
	}
	return nil
}

func shortErr(err error) string {
	s := err.Error()
	if i := strings.LastIndex(s, ": "); i > 0 && len(s) > 120 {
		s = s[i+2:]
	}
	return s
}

// GetJSON is a GET with a JSON answer.
func GetJSON(ctx context.Context, rawURL string, headers map[string]string, timeout time.Duration, out any) error {
	req, err := http.NewRequest("GET", rawURL, nil)
	if err != nil {
		return err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return Do(ctx, nil, req, timeout, out)
}

// SendJSON sends a JSON body.
func SendJSON(ctx context.Context, method, rawURL string, headers map[string]string, body any, timeout time.Duration, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, rawURL, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("content-type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return Do(ctx, nil, req, timeout, out)
}
