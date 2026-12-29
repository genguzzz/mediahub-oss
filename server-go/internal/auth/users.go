package auth

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

// Registration with an invite code, and the admin's user management. A web account is the Emby account: creating,
// disabling, resetting and deleting act on Emby, and the server only drops its own sessions and settings for it.

// adultLibs: libraries new accounts do not get unless the template user has them (same names as the server's
// 成人内容 filter).
var adultLibs = []string{"AV", "里番"}

func (s *Service) register(w http.ResponseWriter, r *http.Request) (any, error) {
	if s.closed {
		return nil, errClosed
	}
	var b credentials
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	b.Username, b.Code = strings.TrimSpace(b.Username), strings.TrimSpace(b.Code)
	if b.Code == "" {
		return nil, httpx.BadRequest("请填写邀请码")
	}
	if err := validName(b.Username); err != nil {
		return nil, err
	}
	if err := validPassword(b.Password); err != nil {
		return nil, err
	}
	if !b.Bearer && !sameOrigin(r) {
		return nil, httpx.Errf(403, "请求来源不对")
	}
	if err := s.limit.hit("register-ip:"+s.clientIP(r), 10, time.Hour, s.now()); err != nil {
		return nil, err
	}
	s.regMu.Lock()
	iv, err := s.checkInvite(b.Code)
	if err != nil {
		s.regMu.Unlock()
		log().Info("register refused", "reason", err.Error())
		return nil, err
	}
	u, err := s.newAccount(r.Context(), b.Username, b.Password)
	if err != nil {
		s.regMu.Unlock()
		return nil, err
	}
	err = store.Mutate(s.st, inviteColl, iv.ID, func(v *Invite, exists bool) bool {
		v.Uses = append(v.Uses, InviteUse{UserID: u.ID, Name: u.Name, At: s.now().Unix()})
		return exists
	})
	s.regMu.Unlock()
	if err != nil {
		log().Warn("register: invite use not recorded", "invite", iv.ID, "user", u.Name, "err", err)
	}
	log().Info("registered", "user", u.Name, "invite", iv.ID)
	out, err := s.signIn(w, r, b.Username, b.Password, b.Bearer)
	if err != nil {
		return nil, httpx.Errf(502, "已注册，但未能登录：%s。请稍后用新账号登录", err.Error())
	}
	return out, nil
}

// newAccount creates an Emby user with a password and the template's policy (never an administrator). A step
// that fails removes the half-made user again, so the name stays free.
func (s *Service) newAccount(ctx context.Context, name, password string) (*emby.User, error) {
	if !s.em.Configured() {
		return nil, httpx.Errf(503, "没有配置 Emby（EMBY_URL / EMBY_API_KEY）")
	}
	if u, err := s.em.FindUser(ctx, name); err != nil {
		return nil, upstream("读取 Emby 用户", err)
	} else if u != nil {
		return nil, httpx.Errf(409, "用户名已被使用")
	}
	var tpl map[string]any
	if s.cfg.UserTemplate != "" {
		t, err := s.em.FindUser(ctx, s.cfg.UserTemplate)
		if err != nil {
			return nil, upstream("读取模板用户", err)
		}
		if t == nil {
			log().Warn("EMBY_USER_TEMPLATE not found in Emby")
			return nil, httpx.Errf(500, "找不到模板用户（EMBY_USER_TEMPLATE），请管理员检查设置")
		}
		if tpl, err = s.em.Policy(ctx, t.ID); err != nil {
			return nil, upstream("读取模板用户权限", err)
		}
	}
	u, err := s.em.CreateUser(ctx, name)
	if err != nil {
		var ue *httpx.UpstreamError
		if errors.As(err, &ue) && ue.Status == 400 {
			return nil, httpx.Errf(409, "Emby 不接受这个用户名（可能已被使用）")
		}
		return nil, upstream("创建 Emby 用户", err)
	}
	undo := func(step string, err error) (*emby.User, error) {
		log().Warn("new account: step failed, removing the user", "user", name, "step", step, "err", err)
		if derr := s.em.DeleteUser(context.WithoutCancel(ctx), u.ID); derr != nil {
			log().Error("new account: half-made Emby user left behind", "user", name, "err", derr)
		}
		return nil, upstream(step, err)
	}
	if err := s.em.SetPassword(ctx, u.ID, password); err != nil {
		return undo("设置密码", err)
	}
	pol := tpl
	if pol == nil {
		if pol, err = s.defaultPolicy(ctx, u.ID); err != nil {
			return undo("设置权限", err)
		}
	}
	pol["IsAdministrator"] = false
	pol["IsDisabled"] = false
	if err := s.em.SetPolicy(ctx, u.ID, pol); err != nil {
		return undo("设置权限", err)
	}
	log().Info("account created", "user", u.Name, "template", s.cfg.UserTemplate != "")
	return u, nil
}

// defaultPolicy: Emby's default for the new user, every library except the adult ones, no deleting.
func (s *Service) defaultPolicy(ctx context.Context, uid string) (map[string]any, error) {
	pol, err := s.em.Policy(ctx, uid)
	if err != nil {
		return nil, err
	}
	folders, err := s.em.SelectableFolders(ctx)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, f := range folders {
		adult := false
		for _, a := range adultLibs {
			adult = adult || f.Name == a
		}
		if adult {
			continue
		}
		if f.GUID != "" {
			ids = append(ids, f.GUID)
		} else {
			ids = append(ids, f.ID)
		}
	}
	pol["EnableAllFolders"] = false
	pol["EnabledFolders"] = ids
	pol["EnableContentDeletion"] = false
	return pol, nil
}

func upstream(what string, err error) error {
	var he *httpx.Error
	if errors.As(err, &he) {
		return err
	}
	st := 502
	var ue *httpx.UpstreamError
	if errors.As(err, &ue) {
		st = ue.Status
	}
	return httpx.Errf(st, "未能%s：%s", what, err.Error())
}

// ---------- admin ----------

var uidRx = regexp.MustCompile(`^\w+$`)

func (s *Service) createUser(w http.ResponseWriter, r *http.Request) (any, error) {
	var b credentials
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	b.Username = strings.TrimSpace(b.Username)
	if err := validName(b.Username); err != nil {
		return nil, err
	}
	if err := validPassword(b.Password); err != nil {
		return nil, err
	}
	u, err := s.newAccount(r.Context(), b.Username, b.Password)
	if err != nil {
		return nil, err
	}
	log().Info("user created by admin", "user", u.Name, "by", s.actorName(r))
	return map[string]any{"ok": true, "user": map[string]any{"id": u.ID, "name": u.Name}}, nil
}

// guard: the checks before an admin disables or deletes a user.
func (s *Service) guard(ctx context.Context, id, verb string) (*emby.User, error) {
	if id == s.selfID(ctx) {
		return nil, httpx.BadRequest("不能" + verb + "自己")
	}
	if id == s.em.UserID() {
		return nil, httpx.BadRequest("这是服务端使用的 Emby 用户（EMBY_USER），不能" + verb)
	}
	us, err := s.em.Users(ctx)
	if err != nil {
		return nil, upstream("读取 Emby 用户", err)
	}
	var target *emby.User
	admins := 0
	for i, u := range us {
		if u.ID == id {
			target = &us[i]
		}
		if u.Policy.IsAdministrator && !u.Policy.IsDisabled {
			admins++
		}
	}
	if target == nil {
		return nil, httpx.Errf(404, "Emby 里没有这个用户")
	}
	if target.Policy.IsAdministrator && !target.Policy.IsDisabled && admins <= 1 {
		return nil, httpx.BadRequest("不能" + verb + "最后一个管理员")
	}
	return target, nil
}

// deleteUser deletes the Emby account (with its watch history), then this server's sessions and settings of it.
func (s *Service) deleteUser(w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !uidRx.MatchString(id) {
		return nil, httpx.BadRequest("编号不对")
	}
	u, err := s.guard(r.Context(), id, "删除")
	if err != nil {
		return nil, err
	}
	if err := s.em.DeleteUser(r.Context(), id); err != nil {
		return nil, upstream("删除 Emby 用户", err)
	}
	n := s.endSessions(r.Context(), id, false, "") // Emby drops the user's tokens with the user
	if err := s.st.Delete(PrefsColl, id); err != nil {
		log().Warn("delete user: settings not removed", "user", u.Name, "err", err)
	}
	log().Info("user deleted", "user", u.Name, "sessions", n, "by", s.actorName(r))
	return map[string]any{"ok": true, "sessions": n}, nil
}

func (s *Service) setDisabled(w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !uidRx.MatchString(id) {
		return nil, httpx.BadRequest("编号不对")
	}
	var b struct {
		Disabled bool `json:"disabled"`
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	name := id
	if b.Disabled {
		u, err := s.guard(r.Context(), id, "禁用")
		if err != nil {
			return nil, err
		}
		name = u.Name
	}
	pol, err := s.em.Policy(r.Context(), id)
	if err != nil {
		return nil, upstream("读取用户权限", err)
	}
	pol["IsDisabled"] = b.Disabled
	if err := s.em.SetPolicy(r.Context(), id, pol); err != nil {
		return nil, upstream("保存用户权限", err)
	}
	n := 0
	if b.Disabled {
		n = s.endSessions(r.Context(), id, true, "")
	}
	log().Info("user disabled set", "user", name, "disabled", b.Disabled, "sessions", n, "by", s.actorName(r))
	return map[string]any{"ok": true, "sessions": n}, nil
}

// resetPassword sets a new password and signs the user out everywhere else.
func (s *Service) resetPassword(w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !uidRx.MatchString(id) {
		return nil, httpx.BadRequest("编号不对")
	}
	var b struct {
		Password string `json:"password"`
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	if err := validPassword(b.Password); err != nil {
		return nil, err
	}
	if err := s.em.SetPassword(r.Context(), id, b.Password); err != nil {
		return nil, upstream("重设密码", err)
	}
	keep := ""
	if p := From(r.Context()); p != nil && p.Session != nil {
		keep = p.id
	}
	n := s.endSessions(r.Context(), id, true, keep)
	log().Info("password reset", "user", id, "sessions", n, "by", s.actorName(r))
	return map[string]any{"ok": true, "sessions": n}, nil
}
