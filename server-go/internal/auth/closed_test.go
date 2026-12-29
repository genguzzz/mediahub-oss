package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// LOCAL_LOGIN=off: people get in through single sign-on only; the access token and the public answer still work.
func TestLocalLoginOff(t *testing.T) {
	e := setup(t)
	do := func(method, path, body, token string) int {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Origin", "http://"+r.Host)
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		return w.Code
	}
	const good = `{"username":"boss","password":"boss-pass","bearer":true}`
	if c := do("POST", "/v1/auth/login", good, ""); c != http.StatusOK {
		t.Fatalf("open: %d", c)
	}
	e.svc.closed = true
	for path, body := range map[string]string{"/v1/auth/login": good, "/v1/auth/register": `{"username":"new","password":"new-pass","code":"X"}`} {
		if c := do("POST", path, body, ""); c != http.StatusForbidden {
			t.Errorf("%s: %d", path, c)
		}
	}
	if c := do("GET", "/v1/auth/ways", "", ""); c != http.StatusOK {
		t.Errorf("ways: %d", c)
	}
	if c := do("GET", "/v1/emby/home", "", appToken); c != http.StatusOK {
		t.Errorf("access token: %d", c)
	}
}
