package sso

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

var b64 = base64.RawURLEncoding.EncodeToString

// provider is a small OpenID Connect provider; claims override what its ID token says.
type provider struct {
	*httptest.Server
	nonce, challenge string
	claims           map[string]any
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p, mux := &provider{}, http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		answer(w, 200, map[string]any{"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token", "jwks_uri": p.URL + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		answer(w, 200, map[string]any{"keys": []any{map[string]any{"kty": "RSA", "kid": "k", "alg": "RS256", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if r.Form.Get("code") != "good" || b64(sum[:]) != p.challenge {
			answer(w, 400, map[string]string{"error": "invalid_grant"})
			return
		}
		c := map[string]any{"iss": p.URL, "aud": "site", "sub": "me", "nonce": p.nonce, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "auth_time": time.Now().Unix(), "amr": []string{"phr"}}
		for k, v := range p.claims {
			c[k] = v
		}
		body, _ := json.Marshal(c)
		in := b64([]byte(`{"alg":"RS256","kid":"k"}`)) + "." + b64(body)
		h := sha256.Sum256([]byte(in))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
		answer(w, 200, map[string]any{"access_token": "a", "token_type": "Bearer", "id_token": in + "." + b64(sig)})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func site(t *testing.T, p *provider, fresh bool) *Handler {
	t.Helper()
	h, err := New(Config{Issuer: p.URL, ClientID: "site", ClientSecret: "secret", Owner: "me", Fresh: fresh}, Options{
		SignIn: func(w http.ResponseWriter, r *http.Request) error {
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "1"})
			return nil
		},
		AppToken:     func(*http.Request) (any, error) { return map[string]string{"token": "t"}, nil },
		AppRedirects: []string{"app://sso"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func do(h http.Handler, method, target, body string, cookies ...*http.Cookie) *http.Response {
	r := httptest.NewRequest(method, "https://site.example"+target, strings.NewReader(body))
	for _, c := range cookies {
		r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Result()
}

func cookie(r *http.Response, name string) *http.Cookie {
	for _, c := range r.Cookies() {
		if c.Name == name && c.MaxAge >= 0 {
			return c
		}
	}
	return nil
}

func (p *provider) begin(t *testing.T, h *Handler, more string) (url.Values, url.Values, *http.Cookie) {
	t.Helper()
	r := do(h, "GET", PathStart+more, "")
	u, _ := url.Parse(r.Header.Get("Location"))
	c := cookie(r, flowCookie)
	if r.StatusCode != 303 || u.Path != "/authorize" || c == nil || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("start: %d %v %+v", r.StatusCode, u, c)
	}
	q := u.Query()
	if q.Get("redirect_uri") != "https://site.example"+PathCallback {
		t.Fatalf("redirect %q", q.Get("redirect_uri"))
	}
	p.nonce, p.challenge = q.Get("nonce"), q.Get("code_challenge")
	return q, url.Values{"state": {q.Get("state")}, "code": {"good"}, "iss": {p.URL}}, c
}

func TestOffWithoutConfiguration(t *testing.T) {
	h, err := New(Config{}, Options{})
	if err != nil || h.Enabled() {
		t.Fatal(err)
	}
	if r := do(h, "GET", Path, ""); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	for _, p := range []string{PathStart, PathCallback} {
		if r := do(h, "GET", p, ""); r.StatusCode != 404 {
			t.Fatalf("%s: %d", p, r.StatusCode)
		}
	}
	if _, err := New(Config{Issuer: "https://id.example", ClientID: "x"}, Options{}); err == nil {
		t.Fatal("half a configuration was accepted")
	}
	if _, err := New(Config{Issuer: "http://id.example", ClientID: "x", ClientSecret: "y", Owner: "z"}, Options{}); err == nil {
		t.Fatal("a plain http issuer was accepted")
	}
}

func TestSignIn(t *testing.T) {
	p := newProvider(t)
	h := site(t, p, false)
	auth, q, c := p.begin(t, h, "")
	if auth.Get("prompt") != "" || auth.Get("code_challenge_method") != "S256" {
		t.Fatalf("%v", auth)
	}
	if r := do(h, "GET", PathCallback+"?"+q.Encode(), "", c); r.StatusCode != 200 || cookie(r, "session") == nil {
		t.Fatalf("sign-in: %d", r.StatusCode)
	}

	refused := func(name string, code int, q url.Values, cs ...*http.Cookie) {
		t.Helper()
		if r := do(h, "GET", PathCallback+"?"+q.Encode(), "", cs...); r.StatusCode != code || cookie(r, "session") != nil {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
	_, q, c = p.begin(t, h, "")
	refused("no cookie", 400, q)
	_, _, other := p.begin(t, h, "")
	refused("cookie of another flow", 400, q, other)
	_, q, c = p.begin(t, h, "")
	q.Set("iss", "https://evil.example")
	refused("another issuer", 401, q, c)
	_, q, c = p.begin(t, h, "")
	q.Set("code", "bad")
	refused("bad code", 401, q, c)
	_, q, c = p.begin(t, h, "")
	q.Set("error", "access_denied")
	refused("cancelled", 403, q, c)
	for name, claims := range map[string]map[string]any{"nonce": {"nonce": "x"}, "audience": {"aud": "x"}, "issuer": {"iss": "https://evil.example"}, "expired": {"exp": 1}} {
		_, q, c = p.begin(t, h, "")
		p.claims = claims
		refused(name, 401, q, c)
	}
	_, q, c = p.begin(t, h, "")
	p.claims = map[string]any{"sub": "someone else"}
	refused("someone else", 403, q, c)
}

func TestFresh(t *testing.T) {
	p := newProvider(t)
	h := site(t, p, true)
	for name, x := range map[string]struct {
		claims map[string]any
		code   int
	}{
		"now":          {nil, 200},
		"an hour ago":  {map[string]any{"auth_time": time.Now().Add(-time.Hour).Unix()}, 401},
		"no passkey":   {map[string]any{"amr": []string{"otp"}}, 401},
		"does not say": {map[string]any{"auth_time": nil, "amr": nil}, 401},
	} {
		auth, q, c := p.begin(t, h, "")
		if auth.Get("prompt") != "login" {
			t.Fatalf("%v", auth)
		}
		p.claims = x.claims
		if r := do(h, "GET", PathCallback+"?"+q.Encode(), "", c); r.StatusCode != x.code {
			t.Errorf("%s: %d", name, r.StatusCode)
		}
	}
}

func TestApp(t *testing.T) {
	p := newProvider(t)
	h := site(t, p, false)
	sum := sha256.Sum256([]byte("verifier"))
	more := func(app string) string {
		return "?" + url.Values{"app": {app}, "challenge": {b64(sum[:])}, "state": {"s"}}.Encode()
	}
	if r := do(h, "GET", PathStart+more("evil://sso"), ""); r.StatusCode != 400 {
		t.Fatalf("unknown app: %d", r.StatusCode)
	}
	code := func() string {
		_, q, c := p.begin(t, h, more("app://sso"))
		r := do(h, "GET", PathCallback+"?"+q.Encode(), "", c)
		u, _ := url.Parse(r.Header.Get("Location"))
		if r.StatusCode != 303 || u.Scheme != "app" || u.Query().Get("state") != "s" || cookie(r, "session") != nil {
			t.Fatalf("back to the app: %d %v", r.StatusCode, u)
		}
		return u.Query().Get("code")
	}
	trade := func(code, verifier string) int {
		b, _ := json.Marshal(map[string]string{"code": code, "verifier": verifier})
		return do(h, "POST", PathApp, string(b)).StatusCode
	}
	c := code()
	if trade(c, "verifier") != 200 || trade(c, "verifier") != 401 {
		t.Fatal("a code must work exactly once")
	}
	if c = code(); trade(c, "guess") != 401 || trade(c, "verifier") != 401 {
		t.Fatal("a wrong verifier must use the code up")
	}
}
