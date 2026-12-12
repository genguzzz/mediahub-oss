package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/auth"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby/embyfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/web"
)

func testAuth(t *testing.T, cfg *config.Config, em *emby.Client) *auth.Service {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return auth.New(cfg, st, em)
}

func TestWebAuth(t *testing.T) {
	cfg := &config.Config{AppToken: t.Name(), AdminToken: t.Name() + "Admin"}
	handler := middleware(cfg, testAuth(t, cfg, emby.New("", "", "", "", "")), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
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
		{"POST", "/v1/auth/login", "", 200}, // public (the handler checks credentials)
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", tc.auth)
		req.AddCookie(&http.Cookie{Name: "mh_token", Value: cfg.AppToken})
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: cfg.AppToken}) // APP_TOKEN never works as a cookie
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

// Two Emby users each get their own resume position and progress reports, with their own Emby token; APP_TOKEN
// keeps acting as the server's app user; a user cannot reach admin routes; the /emby proxy plays with the
// session user's token.
func TestPerUserRouting(t *testing.T) {
	fake := embyfake.New("emby-admin-key")
	defer fake.Close()
	adminID := fake.AddUser("boss", "boss-pass", true)
	aID := fake.AddUser("alice", "alice-pass", false)
	bID := fake.AddUser("bob", "bob-pass", false)
	fake.User(aID).Positions["42"] = 1000
	fake.User(bID).Positions["42"] = 2000
	fake.User(adminID).Positions["42"] = 3000

	cfg := &config.Config{AppToken: "app-token", AdminToken: "admin-token", EmbyURL: fake.URL, EmbyAPIKey: fake.Key, EmbyPlayURL: fake.URL, SessionDays: 30}
	em := emby.New(fake.URL, fake.Key, "", "", "")
	em.Status.UserID = adminID // the server's app user (normally set when its event listener signs in)
	az := testAuth(t, cfg, em)
	mux := http.NewServeMux()
	az.Register(mux)
	web.Register(mux, cfg, em)
	h := middleware(cfg, az, mux)

	call := func(method, path, body string, mod func(*http.Request)) (int, map[string]any, *httptest.ResponseRecorder) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if mod != nil {
			mod(req)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m, rec
	}
	login := func(name, pass string) func(*http.Request) {
		_, _, rec := call("POST", "/v1/auth/login", `{"username":"`+name+`","password":"`+pass+`"}`, nil)
		for _, c := range rec.Result().Cookies() {
			if c.Name == auth.CookieName {
				return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value}) }
			}
		}
		t.Fatalf("login %s failed: %d %s", name, rec.Code, rec.Body)
		return nil
	}
	alice, bob := login("alice", "alice-pass"), login("bob", "bob-pass")
	app := func(r *http.Request) { r.Header.Set("Authorization", "Bearer app-token") }

	for who, c := range map[string]func(*http.Request){"alice": alice, "bob": bob, "app": app} {
		code, m, _ := call("GET", "/v1/embyadmin/play/42", "", c)
		want := map[string]float64{"alice": 1000, "bob": 2000, "app": 3000}[who]
		if code != 200 || m["position"] != want {
			t.Errorf("%s resume: %d %v", who, code, m)
		}
	}
	if code, _, _ := call("POST", "/v1/embyadmin/playing", `{"event":"progress","itemId":"42","positionTicks":5555}`, alice); code != 200 {
		t.Fatalf("progress: %d", code)
	}
	if fake.User(aID).Positions["42"] != 5555 || fake.User(bID).Positions["42"] != 2000 || fake.User(adminID).Positions["42"] != 3000 {
		t.Error("progress went to the wrong user")
	}
	for _, line := range fake.CallLog() {
		if strings.Contains(line, "/Users/"+aID+"/") && !strings.HasSuffix(line, "as="+aID) {
			t.Errorf("alice's data read with another credential: %s", line)
		}
	}

	if code, _, _ := call("GET", "/v1/embyadmin/users", "", alice); code != 403 {
		t.Errorf("user on admin route: %d", code)
	}
	if code, _, _ := call("GET", "/v1/embyadmin/users", "", app); code != 200 {
		t.Errorf("app token on admin route: %d", code)
	}

	n := len(fake.CallLog())
	call("GET", "/emby/Videos/42/stream", "", alice)
	if log := fake.CallLog(); len(log) != n+1 || log[n] != "GET /Videos/42/stream as="+aID {
		t.Errorf("proxy credential: %v", log[n:])
	}
	if code, _, _ := call("GET", "/emby/Videos/42/stream", "", nil); code != 401 {
		t.Errorf("proxy without auth: %d", code)
	}

	if code, _, _ := call("POST", "/v1/auth/logout", "", alice); code != 200 {
		t.Fatalf("logout: %d", code)
	}
	if code, _, _ := call("GET", "/v1/embyadmin/play/42", "", alice); code != 401 {
		t.Errorf("after logout: %d", code)
	}
	if fake.TokenCount(aID) != 0 {
		t.Error("alice's Emby token was not revoked")
	}
}
