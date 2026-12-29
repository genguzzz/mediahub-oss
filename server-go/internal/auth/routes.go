package auth

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/sso"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

// Register adds /v1/auth/*, /v1/invites/* and the Emby user admin routes. Admin-only routes need no check here:
// Check lets a non-admin session through only to UserAllowed paths.
func (s *Service) Register(mux *http.ServeMux) {
	h := func(pattern string, fn httpx.Handler) { mux.HandleFunc(pattern, httpx.JSON(fn)) }
	h("POST /v1/auth/login", s.login)
	h("POST /v1/auth/register", s.register)
	h("GET /v1/auth/ways", func(http.ResponseWriter, *http.Request) (any, error) { return map[string]bool{"local": !s.closed}, nil })
	single := s.sso()
	if !s.cfg.LocalLogin {
		if s.closed = single.Enabled(); !s.closed {
			log().Error("LOCAL_LOGIN=off is ignored: single sign-on is not set up")
		}
	}
	mux.Handle(sso.Path, single)
	mux.Handle(sso.Path+"/", single)
	h("POST /v1/auth/logout", s.logout)
	h("GET /v1/auth/me", s.me)
	h("PUT /v1/auth/prefs", s.putPrefs)

	h("GET /v1/invites", s.listInvites)
	h("POST /v1/invites", s.createInvite)
	h("POST /v1/invites/{id}/revoke", s.revokeInvite)
	h("DELETE /v1/invites/{id}", s.deleteInvite)

	h("POST /v1/embyadmin/users", s.createUser)
	h("DELETE /v1/embyadmin/users/{id}", s.deleteUser)
	h("POST /v1/embyadmin/users/{id}/password", s.resetPassword)
	h("POST /v1/embyadmin/users/{id}/disabled", s.setDisabled)
}

// sso signs one Emby account in through an OpenID Connect provider, off unless configured. Everything here acts with a
// user's own Emby token, so the account's password is still needed, by the server only.
func (s *Service) sso() *sso.Handler {
	enter := func(w http.ResponseWriter, r *http.Request, asBearer bool) (any, error) {
		return s.signIn(w, r, s.cfg.SSOEmbyUser, s.cfg.SSOEmbyPass, asBearer)
	}
	h, err := sso.New(s.cfg.SSO, sso.Options{
		SignIn:       func(w http.ResponseWriter, r *http.Request) error { _, err := enter(w, r, false); return err },
		AppToken:     func(r *http.Request) (any, error) { return enter(nil, r, true) },
		AppRedirects: []string{"mediahub://sso"},
	})
	if err != nil {
		log().Error("single sign-on stays off", "err", err)
	}
	return h
}

// errClosed: only single sign-on opens sessions.
var errClosed = httpx.Errf(403, "仅支持统一登录")

type credentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Code     string `json:"code"`
	Bearer   bool   `json:"bearer"` // native shell: answer the token instead of setting the cookie
}

func (s *Service) login(w http.ResponseWriter, r *http.Request) (any, error) {
	if s.closed {
		return nil, errClosed
	}
	var b credentials
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	b.Username = strings.TrimSpace(b.Username)
	if b.Username == "" || b.Password == "" || len(b.Username) > 128 || len(b.Password) > 256 {
		return nil, httpx.BadRequest("请填写用户名和密码")
	}
	if !b.Bearer && !sameOrigin(r) {
		return nil, httpx.Errf(403, "请求来源不对")
	}
	now := s.now()
	userKey := "login-user:" + strings.ToLower(b.Username)
	if err := s.limit.hit("login-ip:"+s.clientIP(r), 20, 10*time.Minute, now); err != nil {
		return nil, err
	}
	if err := s.limit.hit(userKey, 8, 10*time.Minute, now); err != nil {
		return nil, err
	}
	out, err := s.signIn(w, r, b.Username, b.Password, b.Bearer)
	if err == nil {
		s.limit.clear(userKey)
	}
	return out, err
}

// signIn authenticates against Emby and opens a session.
func (s *Service) signIn(w http.ResponseWriter, r *http.Request, name, password string, asBearer bool) (any, error) {
	device := "mediahub-web-" + randToken(9)
	a, err := s.em.Authenticate(r.Context(), name, password, device)
	if err != nil {
		var ue *httpx.UpstreamError
		if errors.As(err, &ue) && (ue.Status == 401 || ue.Status == 403 || ue.Status == 400 || ue.Status == 404) {
			log().Info("login refused", "user", name, "status", ue.Status)
			return nil, httpx.BadRequest("用户名或密码不正确，或者账号已被禁用")
		}
		var he *httpx.Error
		if errors.As(err, &he) {
			return nil, err
		}
		log().Warn("login: Emby unreachable", "err", err)
		return nil, httpx.Errf(502, "未能连接 Emby，请稍后再试")
	}
	if a.User.Policy.IsDisabled {
		_ = s.em.Logout(context.WithoutCancel(r.Context()), a.Token)
		return nil, httpx.BadRequest("用户名或密码不正确，或者账号已被禁用")
	}
	tok := tokenPrefix + randToken(32)
	now := s.now().Unix()
	ss := &Session{UserID: a.User.ID, Name: a.User.Name, EmbyToken: a.Token, Admin: s.cfg.IsAdmin(a.User.ID, a.User.Policy.IsAdministrator), Device: device,
		Created: now, Seen: now, Checked: now}
	if err := s.st.Put(sessionColl, hashToken(tok), ss); err != nil {
		return nil, err
	}
	s.pruneExpired()
	log().Info("login", "user", ss.Name, "admin", ss.Admin, "bearer", asBearer)
	out := map[string]any{"user": s.userView(ss)}
	if asBearer {
		out["token"] = tok
	} else {
		s.setCookie(w, tok, int(s.ttl().Seconds()))
	}
	return out, nil
}

func (s *Service) setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true,
		Secure: !s.cfg.CookieInsecure, SameSite: http.SameSiteStrictMode})
}

// pruneExpired drops sessions unused for longer than SESSION_DAYS (run on each sign-in; a handful of rows).
func (s *Service) pruneExpired() {
	all, err := store.List[Session](s.st, sessionColl)
	if err != nil {
		log().Warn("session prune failed", "err", err)
		return
	}
	for id, ss := range all {
		if s.now().Sub(time.Unix(ss.Seen, 0)) > s.ttl() {
			_ = s.st.Delete(sessionColl, id)
		}
	}
}

func (s *Service) userView(ss *Session) map[string]any {
	var p Prefs
	_ = s.st.Get(PrefsColl, ss.UserID, &p)
	return map[string]any{"id": ss.UserID, "name": ss.Name, "admin": ss.Admin, "kind": "emby", "adult": p.Adult}
}

func (s *Service) logout(w http.ResponseWriter, r *http.Request) (any, error) {
	p := From(r.Context())
	if p == nil || p.Session == nil {
		return map[string]any{"ok": true}, nil // APP_TOKEN: nothing to end on the server
	}
	_ = s.st.Delete(sessionColl, p.id)
	if err := s.em.Logout(r.Context(), p.Session.EmbyToken); err != nil {
		log().Warn("logout: Emby token not revoked", "user", p.Session.Name, "err", err)
	}
	if p.Cookie {
		s.setCookie(w, "", -1)
	}
	log().Info("logout", "user", p.Session.Name)
	return map[string]any{"ok": true}, nil
}

func (s *Service) me(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	p := From(r.Context())
	if p == nil {
		return nil, httpx.Errf(401, "unauthorized")
	}
	if p.App {
		return map[string]any{"user": map[string]any{"id": s.em.UserID(), "name": "访问令牌", "admin": true, "kind": "app"}}, nil
	}
	return map[string]any{"user": s.userView(p.Session)}, nil
}

func (s *Service) putPrefs(w http.ResponseWriter, r *http.Request) (any, error) {
	p := From(r.Context())
	if p == nil || p.Session == nil {
		return nil, httpx.BadRequest("访问令牌登录时，偏好保存在本设备")
	}
	var b Prefs
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	if err := s.st.Put(PrefsColl, p.Session.UserID, &b); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "prefs": b}, nil
}

// AdultAllowed: a session user sees adult content only with their own 成人内容 setting on. APP_TOKEN requests
// keep deciding with the adult query parameter, as before.
func AdultAllowed(ctx context.Context, st *store.Store) bool {
	p := From(ctx)
	if p == nil || p.Session == nil {
		return true
	}
	var pr Prefs
	_ = st.Get(PrefsColl, p.Session.UserID, &pr)
	return pr.Adult
}

// endSessions removes every session of one Emby user (deleted, disabled, password reset). revoke also asks
// Emby to drop each token (not needed when the user itself is deleted). keep spares one session (the caller's).
func (s *Service) endSessions(ctx context.Context, uid string, revoke bool, keep string) int {
	all, err := store.List[Session](s.st, sessionColl)
	if err != nil {
		log().Warn("end sessions: list failed", "err", err)
		return 0
	}
	n := 0
	for id, ss := range all {
		if ss.UserID != uid || id == keep {
			continue
		}
		_ = s.st.Delete(sessionColl, id)
		n++
		if revoke {
			if err := s.em.Logout(ctx, ss.EmbyToken); err != nil {
				log().Warn("end sessions: Emby token not revoked", "user", ss.Name, "err", err)
			}
		}
	}
	return n
}

// ---------- validation ----------

func validName(n string) error {
	l := utf8.RuneCountInString(n)
	if l < 2 || l > 32 {
		return httpx.BadRequest("用户名需要 2–32 个字符")
	}
	for _, c := range n {
		ok := c == '_' || c == '-' || c == '.' || c == '@' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c > 0x2E7F && c < 0xA000
		if !ok {
			return httpx.BadRequest("用户名只能用字母、数字、汉字和 _ - . @")
		}
	}
	return nil
}

func validPassword(p string) error {
	l := utf8.RuneCountInString(p)
	if l < 6 || l > 128 {
		return httpx.BadRequest("密码需要 6–128 个字符")
	}
	return nil
}

// selfID is the Emby user acting: the session's, or the server's app user for APP_TOKEN.
func (s *Service) selfID(ctx context.Context) string {
	if id := emby.IdentityFrom(ctx); id != nil {
		return id.UserID
	}
	return s.em.UserID()
}
