// Package auth: web and app sign-in with Emby's own accounts (no user database of our own). A session is an
// opaque random token — an HttpOnly cookie for the browser, a Bearer header for the native shell — mapped in the
// store to the Emby user id and that user's Emby access token. APP_TOKEN stays an admin credential for scripts
// and the iOS app. Registration needs an invite code (invites.go); admins manage Emby users (users.go).
// See internal/web/README.md, "Accounts".
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

// log is read at call time: main sets the JSON handler after package init.
func log() *slog.Logger { return slog.Default().With("mod", "auth") }

const (
	CookieName   = "mh_session"
	sessionColl  = "sessions"  // id = sha256(token): the store never holds a usable session token
	PrefsColl    = "userprefs" // id = Emby user id
	tokenPrefix  = "mhs_"
	recheckEvery = 5 * time.Minute  // how often a session's Emby user is read again (admin, disabled, token revoked)
	touchEvery   = 10 * time.Minute // how often the last-used time is written
)

// Session is one signed-in browser or app.
type Session struct {
	UserID    string `json:"userId"`
	Name      string `json:"name"`
	EmbyToken string `json:"embyToken"`
	Admin     bool   `json:"admin"`
	Device    string `json:"device"` // Emby DeviceId of this session's token
	Created   int64  `json:"created"`
	Seen      int64  `json:"seen"`
	Checked   int64  `json:"checked"`
}

// Prefs are per-user settings kept on the server.
type Prefs struct {
	Adult bool `json:"adult"`
}

// Principal is who a /v1 request is from.
type Principal struct {
	App     bool // APP_TOKEN
	Session *Session
	id      string // session store id
	Cookie  bool   // authenticated by the session cookie (CSRF rules apply)
}

func (p *Principal) Admin() bool { return p != nil && (p.App || p.Session != nil && p.Session.Admin) }

type principalKey struct{}

func From(ctx context.Context) *Principal {
	p, _ := ctx.Value(principalKey{}).(*Principal)
	return p
}

type Service struct {
	cfg    *config.Config
	st     *store.Store
	em     *emby.Client
	closed bool // only single sign-on opens sessions (LOCAL_LOGIN=off)
	limit  *limiter
	regMu  sync.Mutex // one registration at a time: an invite's use count stays exact
	now    func() time.Time
}

func New(cfg *config.Config, st *store.Store, em *emby.Client) *Service {
	return &Service{cfg: cfg, st: st, em: em, limit: newLimiter(), now: time.Now}
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

func randToken(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *Service) ttl() time.Duration {
	d := s.cfg.SessionDays
	if d <= 0 {
		d = 30
	}
	return time.Duration(d) * 24 * time.Hour
}

// ---------- request authentication ----------

// Only what an <img>, <video> or <track> loads may carry the token in the query.
func queryTokenPath(p string) bool {
	return strings.HasPrefix(p, "/v1/img/") || p == "/v1/subs/file" || strings.HasPrefix(p, "/emby/Videos/") || strings.HasPrefix(p, "/v1/remux/play/") || strings.HasPrefix(p, "/v1/remux/sub/")
}

func bearer(r *http.Request) (string, bool) {
	a := r.Header.Get("Authorization")
	if a == "" {
		if (r.Method == "GET" || r.Method == "HEAD") && queryTokenPath(r.URL.Path) {
			if t := r.URL.Query().Get("token"); t != "" {
				return t, true
			}
		}
		return "", false
	}
	t, _ := strings.CutPrefix(a, "Bearer ")
	if t == a {
		t = "" // not a Bearer header: still "a header was sent", so no fallback to the cookie
	}
	return t, true
}

// sameOrigin: the request comes from this site's own page. Browsers send Origin on every cross-origin request
// and on same-origin POSTs; Sec-Fetch-Site where supported. Used for cookie-authenticated changes (CSRF).
func sameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" {
		return false
	}
	o := r.Header.Get("Origin")
	if o == "" {
		return true
	}
	u, err := url.Parse(o)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

func safeMethod(m string) bool { return m == "GET" || m == "HEAD" || m == "OPTIONS" }

func unauthorized(w http.ResponseWriter) {
	httpx.Write(w, 401, map[string]string{"error": "unauthorized"})
}

// Check authenticates a /v1 or /emby request. It answers 401/403 itself and returns false; otherwise it returns
// the request with the principal (and, for sessions, the Emby identity) in its context.
func (s *Service) Check(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/emby/") {
		// The proxy checks APP_TOKEN itself; here a session only attaches its Emby user.
		if pr := s.session(r); pr != nil {
			if pr.Cookie && !safeMethod(r.Method) && !sameOrigin(r) {
				httpx.Write(w, 403, map[string]string{"error": "请求来源不对"})
				return r, false
			}
			return withPrincipal(r, pr), true
		}
		return r, true
	}
	if r.Method == "POST" && (p == "/v1/auth/login" || p == "/v1/auth/register") {
		return r, true // public; rate-limited in the handlers
	}
	if r.Method == "GET" && p == "/v1/auth/ways" {
		return r, true
	}
	tok, hasBearer := bearer(r)
	if hasBearer && s.cfg.AppToken != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.AppToken)) == 1 {
		return r.WithContext(context.WithValue(r.Context(), principalKey{}, &Principal{App: true})), true
	}
	pr := s.session(r)
	if pr == nil {
		unauthorized(w)
		return r, false
	}
	if pr.Cookie && !safeMethod(r.Method) && !sameOrigin(r) {
		log().Warn("refused: cookie request from another origin", "user", pr.Session.Name, "path", p, "origin", r.Header.Get("Origin"))
		httpx.Write(w, 403, map[string]string{"error": "请求来源不对"})
		return r, false
	}
	if !pr.Admin() && !UserAllowed(r.Method, p) {
		log().Info("refused: needs admin", "user", pr.Session.Name, "method", r.Method, "path", p)
		httpx.Write(w, 403, map[string]string{"error": "需要管理员权限"})
		return r, false
	}
	return withPrincipal(r, pr), true
}

func withPrincipal(r *http.Request, pr *Principal) *http.Request {
	ctx := context.WithValue(r.Context(), principalKey{}, pr)
	ss := pr.Session
	ctx = emby.WithIdentity(ctx, &emby.Identity{UserID: ss.UserID, Name: ss.Name, Token: ss.EmbyToken, Admin: ss.Admin})
	return r.WithContext(ctx)
}

// session resolves a session token from the Bearer header (or query on media URLs) or the cookie. An explicit
// Bearer header never falls back to the cookie.
func (s *Service) session(r *http.Request) *Principal {
	tok, hasBearer := bearer(r)
	cookie := false
	if !hasBearer {
		c, err := r.Cookie(CookieName)
		if err != nil {
			return nil
		}
		tok, cookie = c.Value, true
	}
	if !strings.HasPrefix(tok, tokenPrefix) || len(tok) > 100 {
		return nil
	}
	id := hashToken(tok)
	ss, ok := s.load(r.Context(), id)
	if !ok {
		return nil
	}
	return &Principal{Session: ss, id: id, Cookie: cookie}
}

// load reads a session, ends it when expired, and re-reads its Emby user every few minutes: a revoked token, a
// deleted or disabled user ends the session; admin rights follow Emby.
func (s *Service) load(ctx context.Context, id string) (*Session, bool) {
	var ss Session
	if s.st.Get(sessionColl, id, &ss) != nil {
		return nil, false
	}
	now := s.now()
	if now.Sub(time.Unix(ss.Seen, 0)) > s.ttl() {
		_ = s.st.Delete(sessionColl, id)
		log().Info("session expired", "user", ss.Name)
		return nil, false
	}
	dirty := now.Sub(time.Unix(ss.Seen, 0)) > touchEvery
	if now.Sub(time.Unix(ss.Checked, 0)) > recheckEvery {
		u, err := s.em.Me(ctx, ss.UserID, ss.EmbyToken)
		var ue *httpx.UpstreamError
		switch {
		case err == nil && u.Policy.IsDisabled:
			_ = s.st.Delete(sessionColl, id)
			log().Info("session ended: user disabled", "user", ss.Name)
			return nil, false
		case err == nil:
			ss.Admin, ss.Name, ss.Checked, dirty = s.cfg.IsAdmin(u.ID, u.Policy.IsAdministrator), u.Name, now.Unix(), true
		case errors.As(err, &ue) && (ue.Status == 401 || ue.Status == 403 || ue.Status == 404):
			_ = s.st.Delete(sessionColl, id)
			log().Info("session ended: Emby token no longer valid", "user", ss.Name, "status", ue.Status)
			return nil, false
		default:
			// Emby unreachable: keep the session as last checked, try again on the next request.
			log().Warn("session check failed", "user", ss.Name, "err", err)
		}
	}
	if dirty {
		ss.Seen = now.Unix()
		if err := s.st.Put(sessionColl, id, &ss); err != nil {
			log().Warn("session touch failed", "err", err)
		}
	}
	return &ss, true
}

// ---------- user routes allowed without admin ----------

type route struct {
	method string // "" = any
	rx     *regexp.Regexp
}

var userRoutes = []route{
	{"GET", regexp.MustCompile(`^/v1/session$`)},
	{"", regexp.MustCompile(`^/v1/auth/(me|logout|prefs)$`)},
	{"GET", regexp.MustCompile(`^/v1/emby/(home|views|latest|played|items|filters)$`)},
	{"GET", regexp.MustCompile(`^/v1/emby/item/\w+(/related)?$`)},
	{"POST", regexp.MustCompile(`^/v1/emby/item/\w+/state$`)},
	{"GET", regexp.MustCompile(`^/v1/embyadmin/play/\w+(/sources)?$`)},
	{"GET", regexp.MustCompile(`^/v1/embyadmin/stream/\w+/link$`)},
	{"POST", regexp.MustCompile(`^/v1/embyadmin/playing$`)},
	{"GET", regexp.MustCompile(`^/v1/remux/(open|play)/\w+$`)},
	{"GET", regexp.MustCompile(`^/v1/remux/sub/\w+(/font/\d+)?$`)},
	{"POST", regexp.MustCompile(`^/v1/remux/sub/\w+/at$`)},
	{"GET", regexp.MustCompile(`^/v1/subs/(list|file|files|search|read)$`)},
	{"GET", regexp.MustCompile(`^/v1/img/`)},
	{"GET", regexp.MustCompile(`^/v1/(media|tmdb|discover)/`)},
	{"GET", regexp.MustCompile(`^/v1/(discover|reviews)$`)},
}

// UserAllowed: playback and browsing. Everything else under /v1 (ingest, tasks, downloaders, health, settings,
// Emby 管理, invites, users) needs an admin.
func UserAllowed(method, path string) bool {
	if method == "HEAD" {
		method = "GET"
	}
	for _, rt := range userRoutes {
		if (rt.method == "" || rt.method == method) && rt.rx.MatchString(path) {
			return true
		}
	}
	return false
}

// ---------- client IP (rate limits) ----------

func (s *Service) clientIP(r *http.Request) string {
	if s.cfg.TrustProxy {
		if v := r.Header.Get("X-Real-IP"); v != "" {
			return strings.TrimSpace(v)
		}
		if v := r.Header.Get("X-Forwarded-For"); v != "" {
			return strings.TrimSpace(strings.Split(v, ",")[0])
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
