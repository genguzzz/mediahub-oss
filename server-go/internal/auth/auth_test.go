package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby/embyfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

type env struct {
	t     *testing.T
	fake  *embyfake.Fake
	svc   *Service
	h     http.Handler
	admin string // admin user id
	clock time.Time
}

const appToken = "app-token-for-tests"

func setup(t *testing.T) *env {
	fake := embyfake.New("emby-admin-key")
	t.Cleanup(fake.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{AppToken: appToken, SessionDays: 30}
	e := &env{t: t, fake: fake, clock: time.Unix(1_800_000_000, 0)}
	e.svc = New(cfg, st, emby.New(fake.URL, fake.Key, "", "", ""))
	e.svc.now = func() time.Time { return e.clock }
	mux := http.NewServeMux()
	e.svc.Register(mux)
	mux.HandleFunc("GET /v1/emby/home", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{}`)) })
	e.h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r, ok := e.svc.Check(w, r); ok {
			mux.ServeHTTP(w, r)
		}
	})
	e.admin = fake.AddUser("boss", "boss-pass", true)
	return e
}

type resp struct {
	code   int
	body   map[string]any
	cookie *http.Cookie
}

func (e *env) do(method, path, body string, mod func(*http.Request)) resp {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Host = "media.example.com"
	if mod != nil {
		mod(req)
	}
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	out := resp{code: rec.Code}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	for _, c := range rec.Result().Cookies() {
		if c.Name == CookieName {
			out.cookie = c
		}
	}
	return out
}

func withCookie(c *http.Cookie) func(*http.Request) {
	return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value}) }
}

func bearerOf(tok string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+tok) }
}

func (e *env) login(name, pass string) *http.Cookie {
	e.t.Helper()
	r := e.do("POST", "/v1/auth/login", `{"username":"`+name+`","password":"`+pass+`"}`, nil)
	if r.code != 200 || r.cookie == nil {
		e.t.Fatalf("login %s: %d %v", name, r.code, r.body)
	}
	return r.cookie
}

func errOf(r resp) string { s, _ := r.body["error"].(string); return s }

func TestLoginCookieAndBearer(t *testing.T) {
	e := setup(t)
	c := e.login("boss", "boss-pass")
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || !strings.HasPrefix(c.Value, tokenPrefix) {
		t.Errorf("cookie flags: %+v", c)
	}
	me := e.do("GET", "/v1/auth/me", "", withCookie(c))
	u, _ := me.body["user"].(map[string]any)
	if me.code != 200 || u["name"] != "boss" || u["admin"] != true {
		t.Errorf("me: %d %v", me.code, me.body)
	}
	if strings.Contains(me.body["user"].(map[string]any)["id"].(string), "token") {
		t.Error("unexpected")
	}
	// The store holds a hash, never the session token itself.
	all, _ := store.List[Session](e.svc.st, sessionColl)
	if _, raw := all[c.Value]; raw || len(all) != 1 {
		t.Error("session must be stored by hash")
	}

	b := e.do("POST", "/v1/auth/login", `{"username":"BOSS","password":"boss-pass","bearer":true}`, func(r *http.Request) { r.Header.Set("Origin", "capacitor://localhost") })
	tok, _ := b.body["token"].(string)
	if b.code != 200 || b.cookie != nil || !strings.HasPrefix(tok, tokenPrefix) {
		t.Fatalf("bearer login: %d %v", b.code, b.body)
	}
	if r := e.do("GET", "/v1/auth/me", "", bearerOf(tok)); r.code != 200 {
		t.Errorf("bearer me: %d", r.code)
	}
	if r := e.do("GET", "/v1/auth/me", "", bearerOf("mhs_unknown")); r.code != 401 {
		t.Errorf("unknown token: %d", r.code)
	}
	if r := e.do("GET", "/v1/auth/me", "", bearerOf(appToken)); r.code != 200 || r.body["user"].(map[string]any)["kind"] != "app" {
		t.Errorf("app token me: %d %v", r.code, r.body)
	}
}

func TestBadPasswordAndRateLimit(t *testing.T) {
	e := setup(t)
	r := e.do("POST", "/v1/auth/login", `{"username":"boss","password":"wrong"}`, nil)
	if r.code != 400 || r.cookie != nil || !strings.Contains(errOf(r), "用户名或密码不正确") {
		t.Fatalf("bad password: %d %v", r.code, r.body)
	}
	for i := 0; i < 10; i++ {
		r = e.do("POST", "/v1/auth/login", `{"username":"boss","password":"wrong"}`, nil)
	}
	if r.code != 429 {
		t.Errorf("rate limit: %d %v", r.code, r.body)
	}
	// A cross-site form cannot sign a browser in.
	r = e.do("POST", "/v1/auth/login", `{"username":"x","password":"y"}`, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") })
	if r.code != 403 {
		t.Errorf("cross-site login: %d", r.code)
	}
}

func (e *env) invite(c *http.Cookie, body string) map[string]any {
	e.t.Helper()
	r := e.do("POST", "/v1/invites", body, withCookie(c))
	if r.code != 200 {
		e.t.Fatalf("create invite: %d %v", r.code, r.body)
	}
	return r.body["invite"].(map[string]any)
}

func (e *env) register(code, name string) resp {
	return e.do("POST", "/v1/auth/register", `{"code":"`+code+`","username":"`+name+`","password":"secret-1"}`, nil)
}

func TestRegisterWithInvites(t *testing.T) {
	e := setup(t)
	admin := e.login("boss", "boss-pass")
	iv := e.invite(admin, `{"uses":1,"days":7,"note":"给朋友"}`)
	code := iv["code"].(string)

	r := e.register(strings.ToLower(strings.ReplaceAll(code, "-", "")), "friend") // case and dash do not matter
	if r.code != 200 || r.cookie == nil {
		t.Fatalf("register: %d %v", r.code, r.body)
	}
	if u := r.body["user"].(map[string]any); u["name"] != "friend" || u["admin"] != false {
		t.Errorf("new user: %v", u)
	}
	var nu *embyfake.User
	for _, u := range e.fake.Users {
		if u.Name == "friend" {
			nu = u
		}
	}
	if nu == nil || nu.Password != "secret-1" || nu.Policy["IsAdministrator"] != false || nu.Policy["EnableAllFolders"] != false ||
		!slices.Equal(anyStrings(nu.Policy["EnabledFolders"]), []string{"g-movies"}) {
		t.Fatalf("emby user: %+v", nu)
	}
	list := e.do("GET", "/v1/invites", "", withCookie(admin))
	got := list.body["invites"].([]any)[0].(map[string]any)
	uses := got["uses"].([]any)
	if got["state"] != "used" || len(uses) != 1 || uses[0].(map[string]any)["name"] != "friend" {
		t.Errorf("invite after use: %v", got)
	}

	if r := e.register(code, "second"); r.code != 400 || !strings.Contains(errOf(r), "已用完") {
		t.Errorf("used invite: %d %v", r.code, r.body)
	}
	if r := e.register("WRONG-CODE1", "third"); r.code != 400 || !strings.Contains(errOf(r), "不正确") {
		t.Errorf("wrong code: %d %v", r.code, r.body)
	}

	multi := e.invite(admin, `{"uses":3,"days":1}`)
	if r := e.register(multi["code"].(string), "friend"); r.code != 409 || !strings.Contains(errOf(r), "已被使用") {
		t.Errorf("taken name: %d %v", r.code, r.body)
	}
	if r := e.register(multi["code"].(string), "a/b"); r.code != 400 {
		t.Errorf("bad name: %d", r.code)
	}
	e.clock = e.clock.Add(25 * time.Hour)
	if r := e.register(multi["code"].(string), "late"); r.code != 400 || !strings.Contains(errOf(r), "已过期") {
		t.Errorf("expired invite: %d %v", r.code, r.body)
	}

	rv := e.invite(admin, `{"uses":5}`)
	if r := e.do("POST", "/v1/invites/"+rv["id"].(string)+"/revoke", "", withCookie(admin)); r.code != 200 {
		t.Fatalf("revoke: %d", r.code)
	}
	if r := e.register(rv["code"].(string), "revoked"); r.code != 400 || !strings.Contains(errOf(r), "已被撤销") {
		t.Errorf("revoked invite: %d %v", r.code, r.body)
	}
}

func anyStrings(v any) []string {
	var out []string
	switch x := v.(type) {
	case []any:
		for _, s := range x {
			out = append(out, s.(string))
		}
	case []string:
		out = x
	}
	return out
}

func TestAdminOnlyAndCSRF(t *testing.T) {
	e := setup(t)
	e.fake.AddUser("viewer", "viewer-pass", false)
	user := e.login("viewer", "viewer-pass")
	admin := e.login("boss", "boss-pass")
	for _, path := range []string{"/v1/invites", "/v1/pipeline", "/v1/embyadmin/users", "/v1/health", "/v1/config"} {
		if r := e.do("GET", path, "", withCookie(user)); r.code != 403 {
			t.Errorf("user %s: %d", path, r.code)
		}
	}
	if r := e.do("GET", "/v1/emby/home", "", withCookie(user)); r.code != 200 {
		t.Errorf("user home: %d", r.code)
	}
	if r := e.do("GET", "/v1/invites", "", withCookie(admin)); r.code != 200 {
		t.Errorf("admin invites: %d", r.code)
	}
	if r := e.do("GET", "/v1/invites", "", bearerOf(appToken)); r.code != 200 {
		t.Errorf("app token invites: %d", r.code)
	}
	if r := e.do("POST", "/v1/invites", `{}`, func(r *http.Request) {
		withCookie(admin)(r)
		r.Header.Set("Origin", "https://evil.example")
	}); r.code != 403 {
		t.Errorf("cross-site cookie POST: %d", r.code)
	}
	// Emby makes the user an admin: the next check (after a few minutes) follows.
	for _, u := range e.fake.Users {
		if u.Name == "viewer" {
			u.Policy["IsAdministrator"] = true
		}
	}
	e.clock = e.clock.Add(recheckEvery + time.Second)
	if r := e.do("GET", "/v1/invites", "", withCookie(user)); r.code != 200 {
		t.Errorf("promoted user: %d", r.code)
	}
}

func TestLogout(t *testing.T) {
	e := setup(t)
	c := e.login("boss", "boss-pass")
	other := e.login("boss", "boss-pass")
	if n := e.fake.TokenCount(e.admin); n != 2 {
		t.Fatalf("tokens: %d", n)
	}
	r := e.do("POST", "/v1/auth/logout", "", withCookie(c))
	if r.code != 200 || r.cookie == nil || r.cookie.MaxAge >= 0 {
		t.Fatalf("logout: %d %+v", r.code, r.cookie)
	}
	if r := e.do("GET", "/v1/auth/me", "", withCookie(c)); r.code != 401 {
		t.Errorf("after logout: %d", r.code)
	}
	if n := e.fake.TokenCount(e.admin); n != 1 {
		t.Errorf("Emby token not revoked: %d left", n)
	}
	if r := e.do("GET", "/v1/auth/me", "", withCookie(other)); r.code != 200 {
		t.Errorf("other session ended too: %d", r.code)
	}
}

func TestDeleteUser(t *testing.T) {
	e := setup(t)
	vid := e.fake.AddUser("viewer", "viewer-pass", false)
	user := e.login("viewer", "viewer-pass")
	admin := e.login("boss", "boss-pass")
	if r := e.do("PUT", "/v1/auth/prefs", `{"adult":true}`, withCookie(user)); r.code != 200 {
		t.Fatalf("prefs: %d", r.code)
	}
	if r := e.do("DELETE", "/v1/embyadmin/users/"+vid, "", withCookie(user)); r.code != 403 {
		t.Errorf("user deletes: %d", r.code)
	}
	if r := e.do("DELETE", "/v1/embyadmin/users/"+e.admin, "", withCookie(admin)); r.code != 400 || !strings.Contains(errOf(r), "自己") {
		t.Errorf("delete self: %d %v", r.code, r.body)
	}
	if r := e.do("DELETE", "/v1/embyadmin/users/"+e.admin, "", bearerOf(appToken)); r.code != 400 || !strings.Contains(errOf(r), "最后一个管理员") {
		t.Errorf("delete last admin: %d %v", r.code, r.body)
	}
	r := e.do("DELETE", "/v1/embyadmin/users/"+vid, "", withCookie(admin))
	if r.code != 200 || r.body["sessions"] != float64(1) {
		t.Fatalf("delete: %d %v", r.code, r.body)
	}
	if e.fake.User(vid) != nil {
		t.Error("Emby user not deleted")
	}
	if r := e.do("GET", "/v1/emby/home", "", withCookie(user)); r.code != 401 {
		t.Errorf("deleted user still signed in: %d", r.code)
	}
	var p Prefs
	if e.svc.st.Get(PrefsColl, vid, &p) == nil {
		t.Error("prefs left behind")
	}
}

func TestDisableAndResetEndSessions(t *testing.T) {
	e := setup(t)
	vid := e.fake.AddUser("viewer", "viewer-pass", false)
	admin := e.login("boss", "boss-pass")
	user := e.login("viewer", "viewer-pass")
	if r := e.do("POST", "/v1/embyadmin/users/"+vid+"/password", `{"password":"new-pass-1"}`, withCookie(admin)); r.code != 200 {
		t.Fatalf("reset: %d %v", r.code, r.body)
	}
	if r := e.do("GET", "/v1/auth/me", "", withCookie(user)); r.code != 401 {
		t.Errorf("session after reset: %d", r.code)
	}
	user = e.login("viewer", "new-pass-1")
	if r := e.do("POST", "/v1/embyadmin/users/"+vid+"/disabled", `{"disabled":true}`, withCookie(admin)); r.code != 200 {
		t.Fatalf("disable: %d %v", r.code, r.body)
	}
	if r := e.do("GET", "/v1/auth/me", "", withCookie(user)); r.code != 401 {
		t.Errorf("session after disable: %d", r.code)
	}
	if r := e.do("POST", "/v1/auth/login", `{"username":"viewer","password":"new-pass-1"}`, nil); r.code != 400 {
		t.Errorf("disabled login: %d", r.code)
	}
	if r := e.do("POST", "/v1/embyadmin/users", `{"username":"made","password":"made-pass"}`, withCookie(admin)); r.code != 200 {
		t.Errorf("create: %d %v", r.code, r.body)
	}
	e.login("made", "made-pass")
}
