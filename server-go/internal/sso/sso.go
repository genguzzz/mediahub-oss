// Package sso is an optional second way to sign the owner in: through an OpenID Connect provider such as Pocket ID.
// It is off unless configured. The site keeps its own session: after the provider has vouched for the one identity
// named in the configuration, Options.SignIn opens the session the site opens after a password.
//
// This file is the same in every project that uses it; change it in all of them.
package sso

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	Path         = "/api/auth/sso" // GET: whether it is offered
	PathStart    = Path + "/start"
	PathCallback = Path + "/callback" // to be registered at the provider, with the site's origin in front
	PathApp      = Path + "/app"      // POST: an app trades its code for a token

	flowCookie  = "sso_flow"
	flowTTL     = 10 * time.Minute
	codeTTL     = 2 * time.Minute
	freshWithin = 5 * time.Minute
)

// Config comes from the environment (FromEnv). Without issuer, client, secret and owner nothing is offered.
type Config struct {
	Issuer, ClientID, ClientSecret string
	Owner                          string // subject of the only identity that may sign in
	Name                           string // on the button
	Fresh                          bool   // every sign-in needs the passkey again, a session at the provider is not enough
}

// FromEnv reads <prefix>SSO_ISSUER, _CLIENT_ID, _CLIENT_SECRET, _OWNER, _NAME and _FRESH (1 = on).
func FromEnv(getenv func(string) string, prefix string) Config {
	v := func(k string) string { return strings.TrimSpace(getenv(prefix + "SSO_" + k)) }
	return Config{Issuer: v("ISSUER"), ClientID: v("CLIENT_ID"), ClientSecret: v("CLIENT_SECRET"), Owner: v("OWNER"), Name: v("NAME"), Fresh: v("FRESH") == "1"}
}

type Options struct {
	// SignIn opens the site's session for the owner and sets its cookie. It writes nothing else.
	SignIn func(w http.ResponseWriter, r *http.Request) error
	// AppToken makes what an app gets instead of a cookie; AppRedirects are the addresses it may be sent back to
	// (myapp://sso). Both or neither.
	AppToken     func(r *http.Request) (any, error)
	AppRedirects []string
	Home         string // where a signed-in browser goes; default /
	Login        string // where a failed one can go; default Home
}

// errNotPasskey: the session at the provider was begun without a passkey (a login code). The provider goes on reporting
// that even after the passkey was asked for again, so the owner has to sign out there first.
var errNotPasskey = errors.New("the session at the provider was not begun with a passkey")

type Handler struct {
	c    Config
	o    Options
	box  cipher.AEAD
	http *http.Client

	mu    sync.Mutex
	prov  *oidc.Provider
	until time.Time
	codes map[string]appCode
}

type appCode struct {
	challenge string
	until     time.Time
}

// New returns a handler that offers nothing when the configuration is empty, and an error when it is half done.
func New(c Config, o Options) (*Handler, error) {
	h := &Handler{o: o, http: &http.Client{Timeout: 10 * time.Second}, codes: map[string]appCode{}}
	if h.o.Home == "" {
		h.o.Home = "/"
	}
	if h.o.Login == "" {
		h.o.Login = h.o.Home
	}
	if c.Issuer == "" && c.ClientID == "" && c.ClientSecret == "" {
		return h, nil
	}
	if c.Issuer == "" || c.ClientID == "" || c.ClientSecret == "" || c.Owner == "" {
		return h, errors.New("sso: issuer, client id, client secret and owner are needed together")
	}
	u, err := url.Parse(c.Issuer)
	if err != nil || u.Host == "" || u.Scheme != "https" && !local(u.Hostname()) {
		return h, errors.New("sso: the issuer must be an https address")
	}
	key := sha256.Sum256([]byte("sso flow\x00" + c.ClientSecret))
	blk, err := aes.NewCipher(key[:])
	if err != nil {
		return h, err
	}
	if h.box, err = cipher.NewGCM(blk); err != nil {
		return h, err
	}
	h.c = c
	return h, nil
}

func local(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func (h *Handler) Enabled() bool { return h != nil && h.c.Issuer != "" }

// ServeHTTP answers everything under Path.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == Path:
		answer(w, 200, map[string]any{"enabled": h.Enabled(), "name": h.c.Name, "app": h.Enabled() && h.o.AppToken != nil})
	case !h.Enabled():
		answer(w, 404, map[string]string{"error": "未启用统一登录"})
	case r.Method == http.MethodGet && r.URL.Path == PathStart:
		h.start(w, r)
	case r.Method == http.MethodGet && r.URL.Path == PathCallback:
		h.callback(w, r)
	case r.Method == http.MethodPost && r.URL.Path == PathApp && h.o.AppToken != nil:
		h.app(w, r)
	default:
		answer(w, 404, map[string]string{"error": "not found"})
	}
}

// ---------- to the provider and back ----------

// flow is what the browser carries, sealed, while the owner is at the provider.
type flow struct {
	State, Nonce, Verifier, Redirect string
	Until                            int64
	App, Challenge, AppState         string `json:",omitempty"`
}

func (h *Handler) start(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := flow{State: random(), Nonce: random(), Verifier: oauth2.GenerateVerifier(), Redirect: origin(r) + PathCallback, Until: time.Now().Add(flowTTL).Unix()}
	if app := q.Get("app"); app != "" {
		if h.o.AppToken == nil || !slices.Contains(h.o.AppRedirects, app) || len(q.Get("challenge")) != 43 || len(q.Get("state")) > 200 {
			h.page(w, 400, "应用的登录请求无效。")
			return
		}
		f.App, f.Challenge, f.AppState = app, q.Get("challenge"), q.Get("state")
	}
	p, err := h.provider()
	if err != nil {
		slog.Warn("sso: provider not reachable", "err", err)
		h.page(w, 502, "无法连接登录服务，请使用其他方式登录。")
		return
	}
	opts := []oauth2.AuthCodeOption{oidc.Nonce(f.Nonce), oauth2.S256ChallengeOption(f.Verifier)}
	if h.c.Fresh {
		opts = append(opts, oauth2.SetAuthURLParam("prompt", "login"), oauth2.SetAuthURLParam("max_age", "0"))
	}
	raw, _ := json.Marshal(f)
	nonce := make([]byte, h.box.NonceSize())
	rand.Read(nonce)
	h.cookie(w, r, base64.RawURLEncoding.EncodeToString(h.box.Seal(nonce, nonce, raw, nil)), int(flowTTL.Seconds()))
	http.Redirect(w, r, h.oauth(p, f.Redirect).AuthCodeURL(f.State, opts...), http.StatusSeeOther)
}

func (h *Handler) callback(w http.ResponseWriter, r *http.Request) {
	f, ok := h.flow(r)
	h.cookie(w, r, "", -1)
	q := r.URL.Query()
	if !ok || subtle.ConstantTimeCompare([]byte(f.State), []byte(q.Get("state"))) != 1 {
		h.page(w, 400, "登录超时，或并非在当前浏览器中发起，请重试。")
		return
	}
	if q.Get("error") != "" {
		h.page(w, 403, "已在登录服务中取消登录。")
		return
	}
	sub, err := h.identity(r.Context(), f, q)
	if errors.Is(err, errNotPasskey) {
		slog.Warn("sso: sign-in failed", "err", err)
		var d struct {
			End string `json:"end_session_endpoint"`
		}
		if p, err := h.provider(); err == nil {
			p.Claims(&d)
		}
		h.html(w, 401, "", `<h1>需要通行密钥</h1><p>登录服务中的当前会话并非由通行密钥登录。请先退出登录服务，再使用通行密钥登录。</p><p><a href="`+html.EscapeString(d.End)+`">退出登录服务</a> <a href="`+PathStart+`">重新登录</a></p>`)
		return
	}
	if err != nil {
		slog.Warn("sso: sign-in failed", "err", err)
		h.page(w, 401, "统一登录未通过验证，请重试。")
		return
	}
	if subtle.ConstantTimeCompare([]byte(sub), []byte(h.c.Owner)) != 1 {
		slog.Warn("sso: identity is not the owner", "sub", sub)
		h.page(w, 403, "该身份无权登录此站点。")
		return
	}
	if f.App != "" {
		code := random()
		h.mu.Lock()
		for k, c := range h.codes {
			if time.Now().After(c.until) {
				delete(h.codes, k)
			}
		}
		h.codes[code] = appCode{f.Challenge, time.Now().Add(codeTTL)}
		h.mu.Unlock()
		http.Redirect(w, r, f.App+"?"+url.Values{"code": {code}, "state": {f.AppState}}.Encode(), http.StatusSeeOther)
		return
	}
	if err := h.o.SignIn(w, r); err != nil {
		slog.Error("sso: session not opened", "err", err)
		h.page(w, 500, "登录未完成，请重试。")
		return
	}
	// Not a redirect: the browser would still count it as coming from the provider and leave Strict cookies out.
	h.html(w, 200, `<meta http-equiv="refresh" content="0;url=`+html.EscapeString(h.o.Home)+`">`, `<p>正在进入。</p><p><a href="`+html.EscapeString(h.o.Home)+`">继续</a></p>`)
}

func (h *Handler) identity(ctx context.Context, f flow, q url.Values) (string, error) {
	if iss := q.Get("iss"); iss != "" && iss != h.c.Issuer {
		return "", errors.New("answer of another issuer")
	}
	p, err := h.provider()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(ctx, h.http), 15*time.Second)
	defer cancel()
	tok, err := h.oauth(p, f.Redirect).Exchange(ctx, q.Get("code"), oauth2.VerifierOption(f.Verifier))
	if err != nil {
		var re *oauth2.RetrieveError
		if errors.As(err, &re) { // its own text repeats the whole answer
			return "", fmt.Errorf("code refused: %q", re.ErrorCode)
		}
		return "", err
	}
	raw, _ := tok.Extra("id_token").(string)
	id, err := p.Verifier(&oidc.Config{ClientID: h.c.ClientID}).Verify(ctx, raw)
	if err != nil {
		return "", err
	}
	if id.Subject == "" || subtle.ConstantTimeCompare([]byte(id.Nonce), []byte(f.Nonce)) != 1 {
		return "", errors.New("the ID token does not belong to this sign-in")
	}
	if h.c.Fresh {
		var c struct {
			At  int64    `json:"auth_time"`
			AMR []string `json:"amr"`
		}
		if err := id.Claims(&c); err != nil {
			return "", err
		}
		if time.Since(time.Unix(c.At, 0)) > freshWithin {
			return "", fmt.Errorf("no fresh sign-in (auth_time %d)", c.At)
		}
		if !slices.Contains(c.AMR, "phr") {
			return "", errNotPasskey
		}
	}
	return id.Subject, nil
}

// app trades the code an app was sent back with for its token. The code works once, and only with the verifier whose
// SHA-256 the app gave when it started, so another app that catches the address cannot use it.
func (h *Handler) app(w http.ResponseWriter, r *http.Request) {
	var b struct{ Code, Verifier string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&b) != nil {
		answer(w, 400, map[string]string{"error": "请求无效"})
		return
	}
	h.mu.Lock()
	c, ok := h.codes[b.Code]
	delete(h.codes, b.Code)
	h.mu.Unlock()
	sum := sha256.Sum256([]byte(b.Verifier))
	if !ok || time.Now().After(c.until) || subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(c.challenge)) != 1 {
		answer(w, 401, map[string]string{"error": "登录已过期，请重试"})
		return
	}
	v, err := h.o.AppToken(r)
	if err != nil {
		slog.Error("sso: no token for the app", "err", err)
		answer(w, 500, map[string]string{"error": "登录未完成，请重试"})
		return
	}
	answer(w, 200, v)
}

// ---------- parts ----------

func (h *Handler) provider() (*oidc.Provider, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.prov != nil && time.Now().Before(h.until) {
		return h.prov, nil
	}
	// kept for fetching keys later, so not a request's context
	p, err := oidc.NewProvider(oidc.ClientContext(context.Background(), h.http), h.c.Issuer)
	if err != nil {
		if h.prov != nil {
			return h.prov, nil // what is known still holds
		}
		return nil, err
	}
	h.prov, h.until = p, time.Now().Add(time.Hour)
	return p, nil
}

func (h *Handler) oauth(p *oidc.Provider, redirect string) *oauth2.Config {
	return &oauth2.Config{ClientID: h.c.ClientID, ClientSecret: h.c.ClientSecret, Endpoint: p.Endpoint(), RedirectURL: redirect, Scopes: []string{oidc.ScopeOpenID}}
}

func (h *Handler) flow(r *http.Request) (f flow, ok bool) {
	c, err := r.Cookie(flowCookie)
	if err != nil {
		return f, false
	}
	b, err := base64.RawURLEncoding.DecodeString(c.Value)
	if n := h.box.NonceSize(); err == nil && len(b) > n {
		b, err = h.box.Open(nil, b[:n], b[n:], nil)
	} else {
		return f, false
	}
	return f, err == nil && json.Unmarshal(b, &f) == nil && f.State != "" && time.Now().Unix() < f.Until
}

// cookie is Lax: the way back from the provider is cross-site.
func (h *Handler) cookie(w http.ResponseWriter, r *http.Request, v string, age int) {
	http.SetCookie(w, &http.Cookie{Name: flowCookie, Value: v, Path: Path, MaxAge: age, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: strings.HasPrefix(origin(r), "https:")})
}

// origin is the address the browser uses. The provider only accepts registered ones.
func origin(r *http.Request) string {
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

func random() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func answer(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (h *Handler) page(w http.ResponseWriter, code int, text string) {
	h.html(w, code, "", `<h1>未能登录</h1><p>`+html.EscapeString(text)+`</p><p><a href="`+PathStart+`">重新登录</a> <a href="`+html.EscapeString(h.o.Login)+`">返回</a></p>`)
}

func (h *Handler) html(w http.ResponseWriter, code int, head, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!doctype html><html lang="zh-CN"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>统一登录</title>%s<style>:root{color-scheme:light dark}body{font:16px/1.7 system-ui,sans-serif;max-width:26em;margin:20vh auto 0;padding:0 24px}h1{font-size:22px}a{margin-right:1.2em}</style>%s</html>`, head, body)
}
