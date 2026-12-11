package catalog

// A logged-in JavDB session for the parts JavDB keeps behind an account (the 無碼 section, its rankings and detail
// pages). The owner logs in once from the app (Settings → JavDB 账号): the backend fetches the login form and its
// picture captcha through the source's exit, the app shows the captcha, the owner types it, the backend posts the
// form with "remember me". Only the session cookies are kept ($DATA_DIR/javdb-session.json, mode 600); the password
// is not stored. When JavDB redirects to /login again the session is marked expired.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const javdbBase = "https://javdb.com"

type jar map[string]string

type savedSession struct {
	Cookies jar    `json:"cookies"`
	User    string `json:"user"`
	Since   int64  `json:"since"`
	Expired int64  `json:"expired,omitempty"`
}

var (
	sessMu     sync.Mutex
	saved      *savedSession
	sessLoaded bool
	pending    = map[string]pendingLogin{}
	dataDir    = "./data"
)

type pendingLogin struct {
	at      time.Time
	cookies jar
	token   string
}

func sessFile() string { return filepath.Join(dataDir, "javdb-session.json") }

// sessLoad: callers hold sessMu.
func sessLoad() {
	if sessLoaded {
		return
	}
	sessLoaded = true
	if b, err := os.ReadFile(sessFile()); err == nil {
		var s *savedSession
		if json.Unmarshal(b, &s) == nil {
			saved = s
		}
	}
}

func sessSave() {
	_ = os.MkdirAll(dataDir, 0o755)
	b, _ := json.Marshal(saved)
	if err := os.WriteFile(sessFile(), b, 0o600); err != nil {
		slog.Warn("javdb session not saved", "mod", "javdb-session", "err", err)
	}
}

func cookieHeader(j jar) string {
	keys := make([]string, 0, len(j))
	for k := range j {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = k + "=" + j[k]
	}
	return strings.Join(parts, "; ")
}

func absorb(j jar, res *http.Response) {
	for _, c := range res.Header.Values("Set-Cookie") {
		pair, _, _ := strings.Cut(c, ";")
		if i := strings.Index(pair, "="); i > 0 {
			j[strings.TrimSpace(pair[:i])] = strings.TrimSpace(pair[i+1:])
		}
	}
}

// javdbCookie is the cookie header for JavDB page requests, or "" without a live session.
func javdbCookie() string {
	sessMu.Lock()
	defer sessMu.Unlock()
	sessLoad()
	if saved != nil && saved.Expired == 0 {
		return cookieHeader(saved.Cookies)
	}
	return ""
}

// javdbExpired: JavDB sent a logged-in request to /login, the session is gone.
func javdbExpired() {
	sessMu.Lock()
	defer sessMu.Unlock()
	sessLoad()
	if saved == nil || saved.Expired != 0 {
		return
	}
	saved.Expired = time.Now().UnixMilli()
	slog.Warn("javdb session expired", "mod", "javdb-session", "since", saved.Since)
	sessSave()
}

// JavdbStatus is the session state (also for health checks).
func JavdbStatus() map[string]any {
	sessMu.Lock()
	defer sessMu.Unlock()
	sessLoad()
	if saved == nil {
		return map[string]any{"loggedIn": false, "user": "", "since": nil, "expired": nil}
	}
	var expired any
	if saved.Expired != 0 {
		expired = saved.Expired
	}
	return map[string]any{"loggedIn": saved.Expired == 0, "user": saved.User, "since": saved.Since, "expired": expired}
}

var loginToken = regexp.MustCompile(`<form action="/user_sessions"[\s\S]*?name="authenticity_token" value="([^"]+)"`)

// javdbLoginStart: a fresh login form; returns its captcha image for the owner to read.
func javdbLoginStart() (map[string]string, error) {
	j := jar{}
	page, err := egress.ProxiedRaw(javdbBase+"/login", nil, egress.Init{}, egress.Javdb)
	if err != nil {
		return nil, err
	}
	absorb(j, page)
	b, _ := io.ReadAll(page.Body)
	page.Body.Close()
	token := group(loginToken, string(b), 1)
	if token == "" {
		return nil, httpx.Errf(502, "没有拿到 JavDB 登录表单")
	}
	img, err := egress.ProxiedRaw(fmt.Sprintf("%s/rucaptcha/?t=%d", javdbBase, time.Now().UnixMilli()),
		map[string]string{"cookie": cookieHeader(j), "referer": javdbBase + "/login"}, egress.Init{}, egress.Javdb)
	if err != nil {
		return nil, err
	}
	defer img.Body.Close()
	absorb(j, img)
	if img.StatusCode < 200 || img.StatusCode >= 300 {
		return nil, httpx.Errf(502, "验证码图片 %d", img.StatusCode)
	}
	body, err := io.ReadAll(img.Body)
	if err != nil {
		return nil, err
	}
	rb := make([]byte, 6)
	_, _ = rand.Read(rb)
	id := hex.EncodeToString(rb)
	sessMu.Lock()
	for k, v := range pending {
		if time.Since(v.at) > 10*time.Minute {
			delete(pending, k)
		}
	}
	pending[id] = pendingLogin{time.Now(), j, token}
	sessMu.Unlock()
	ct := img.Header.Get("content-type")
	if ct == "" {
		ct = "image/png"
	}
	return map[string]string{"id": id, "captcha": "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(body)}, nil
}

type loginBody struct {
	ID       string `json:"id"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Captcha  string `json:"captcha"`
}

type loginResult struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

var (
	loginMsg1 = regexp.MustCompile(`<div class="message-body">\s*([^<]+)`)
	loginMsg2 = regexp.MustCompile(`class="(?:notification|flash)[^"]*"[^>]*>\s*([^<]+)`)
	loginPath = regexp.MustCompile(`/login`)
)

// javdbLogin posts the form with the captcha the owner typed.
func javdbLogin(b loginBody) loginResult {
	sessMu.Lock()
	p, ok := pending[b.ID]
	delete(pending, b.ID)
	sessMu.Unlock()
	if !ok {
		return loginResult{Error: "验证码已过期，请刷新验证码"}
	}
	form := url.Values{"authenticity_token": {p.token}, "email": {b.Email}, "password": {b.Password},
		"_rucaptcha": {strings.TrimSpace(b.Captcha)}, "remember": {"1"}, "commit": {"登入"}}.Encode()
	res, err := egress.ProxiedRaw(javdbBase+"/user_sessions", map[string]string{
		"cookie": cookieHeader(p.cookies), "referer": javdbBase + "/login", "origin": javdbBase, "content-type": "application/x-www-form-urlencoded",
	}, egress.Init{Method: "POST", Body: &form, Manual: true}, egress.Javdb)
	if err != nil {
		slog.Warn("javdb login failed", "mod", "javdb-session", "err", err)
		return loginResult{Error: err.Error()}
	}
	defer res.Body.Close()
	absorb(p.cookies, res)
	to := res.Header.Get("location")
	if res.StatusCode >= 300 && res.StatusCode < 400 && !loginPath.MatchString(to) {
		sessMu.Lock()
		saved = &savedSession{Cookies: p.cookies, User: b.Email, Since: time.Now().UnixMilli()}
		sessLoaded = true
		sessSave()
		sessMu.Unlock()
		slog.Info("javdb logged in", "mod", "javdb-session")
		return loginResult{OK: true}
	}
	body, _ := io.ReadAll(res.Body)
	html := string(body)
	msg := strings.TrimSpace(group(loginMsg1, html, 1))
	if msg == "" {
		msg = strings.TrimSpace(group(loginMsg2, html, 1))
	}
	if msg == "" {
		msg = fmt.Sprintf("JavDB 返回 %d", res.StatusCode)
	}
	slog.Warn("javdb login failed", "mod", "javdb-session", "status", res.StatusCode, "msg", msg)
	return loginResult{Error: msg}
}

func javdbLogout() {
	sessMu.Lock()
	defer sessMu.Unlock()
	saved = nil
	sessLoaded = true
	_ = os.WriteFile(sessFile(), []byte("null"), 0o600)
}
