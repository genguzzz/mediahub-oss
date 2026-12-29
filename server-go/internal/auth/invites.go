package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

// Invite codes: created by an admin, good for a number of registrations (1 = single use), optionally until a
// date, revocable; each use records who registered with it.

const inviteColl = "invites"

type InviteUse struct {
	UserID string `json:"userId"`
	Name   string `json:"name"`
	At     int64  `json:"at"`
}

type Invite struct {
	ID        string      `json:"id"`
	Code      string      `json:"code"`
	Note      string      `json:"note"`
	MaxUses   int         `json:"maxUses"`
	Uses      []InviteUse `json:"uses"`
	Expires   int64       `json:"expires"` // unix seconds, 0 = never
	Revoked   bool        `json:"revoked"`
	Created   int64       `json:"created"`
	CreatedBy string      `json:"createdBy"`
}

// State: active, used (no uses left), expired, revoked.
func (iv *Invite) State(now time.Time) string {
	switch {
	case iv.Revoked:
		return "revoked"
	case iv.Expires > 0 && now.Unix() >= iv.Expires:
		return "expired"
	case len(iv.Uses) >= iv.MaxUses:
		return "used"
	}
	return "active"
}

// Codes use letters and digits that cannot be misread (no 0/O, 1/I/L), shown as XXXXX-XXXXX.
const codeAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

func newCode() string {
	b := make([]byte, 10)
	_, _ = rand.Read(b)
	out := make([]byte, 0, 11)
	for i, x := range b {
		if i == 5 {
			out = append(out, '-')
		}
		out = append(out, codeAlphabet[int(x)%len(codeAlphabet)])
	}
	return string(out)
}

func normCode(c string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, strings.ToUpper(strings.TrimSpace(c)))
}

// findInvite compares the code with every invite in constant time (no early exit, no lookup by code).
func (s *Service) findInvite(code string) (*Invite, error) {
	all, err := store.List[Invite](s.st, inviteColl)
	if err != nil {
		return nil, err
	}
	want := []byte(normCode(code))
	var hit *Invite
	for _, iv := range all {
		if subtle.ConstantTimeCompare([]byte(normCode(iv.Code)), want) == 1 && len(want) > 0 {
			hit = iv
		}
	}
	return hit, nil
}

// checkInvite: the Chinese reason a code cannot be used, or nil.
func (s *Service) checkInvite(code string) (*Invite, error) {
	iv, err := s.findInvite(code)
	if err != nil {
		return nil, err
	}
	if iv == nil {
		return nil, httpx.BadRequest("邀请码不正确")
	}
	switch iv.State(s.now()) {
	case "revoked":
		return nil, httpx.BadRequest("邀请码已被撤销")
	case "expired":
		return nil, httpx.BadRequest("邀请码已过期")
	case "used":
		return nil, httpx.BadRequest("邀请码已用完")
	}
	return iv, nil
}

func (s *Service) inviteView(iv *Invite) map[string]any {
	uses := iv.Uses
	if uses == nil {
		uses = []InviteUse{}
	}
	return map[string]any{"id": iv.ID, "code": iv.Code, "note": iv.Note, "maxUses": iv.MaxUses, "uses": uses, "expires": iv.Expires,
		"revoked": iv.Revoked, "created": iv.Created, "createdBy": iv.CreatedBy, "state": iv.State(s.now())}
}

func (s *Service) listInvites(w http.ResponseWriter, r *http.Request) (any, error) {
	all, err := store.List[Invite](s.st, inviteColl)
	if err != nil {
		return nil, err
	}
	list := make([]*Invite, 0, len(all))
	for _, iv := range all {
		list = append(list, iv)
	}
	sort.Slice(list, func(a, b int) bool { return list[a].Created > list[b].Created })
	out := make([]map[string]any, 0, len(list))
	for _, iv := range list {
		out = append(out, s.inviteView(iv))
	}
	return map[string]any{"invites": out}, nil
}

func (s *Service) createInvite(w http.ResponseWriter, r *http.Request) (any, error) {
	if s.closed {
		return nil, httpx.BadRequest("当前仅支持统一登录，不能通过邀请码注册")
	}
	var b struct {
		Uses int    `json:"uses"`
		Days int    `json:"days"` // 0 = never expires
		Note string `json:"note"`
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	if b.Uses == 0 {
		b.Uses = 1
	}
	if b.Uses < 1 || b.Uses > 100 {
		return nil, httpx.BadRequest("可用次数需要在 1–100 之间")
	}
	if b.Days < 0 || b.Days > 365 {
		return nil, httpx.BadRequest("有效天数需要在 0–365 之间")
	}
	b.Note = strings.TrimSpace(b.Note)
	if len([]rune(b.Note)) > 60 {
		return nil, httpx.BadRequest("备注最多 60 个字")
	}
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	now := s.now()
	iv := &Invite{ID: hex.EncodeToString(id), Code: newCode(), Note: b.Note, MaxUses: b.Uses, Uses: []InviteUse{}, Created: now.Unix(), CreatedBy: s.actorName(r)}
	if b.Days > 0 {
		iv.Expires = now.Add(time.Duration(b.Days) * 24 * time.Hour).Unix()
	}
	if err := s.st.Put(inviteColl, iv.ID, iv); err != nil {
		return nil, err
	}
	log().Info("invite created", "id", iv.ID, "uses", iv.MaxUses, "days", b.Days, "by", iv.CreatedBy)
	return map[string]any{"invite": s.inviteView(iv)}, nil
}

var inviteIDRx = regexp.MustCompile(`^[0-9a-f]{12}$`)

func (s *Service) revokeInvite(w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !inviteIDRx.MatchString(id) {
		return nil, httpx.BadRequest("编号不对")
	}
	found := false
	err := store.Mutate(s.st, inviteColl, id, func(iv *Invite, exists bool) bool {
		found = exists
		if !exists {
			return false
		}
		iv.Revoked = true
		return true
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, httpx.Errf(404, "没有这个邀请码")
	}
	log().Info("invite revoked", "id", id, "by", s.actorName(r))
	return map[string]any{"ok": true}, nil
}

func (s *Service) deleteInvite(w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !inviteIDRx.MatchString(id) {
		return nil, httpx.BadRequest("编号不对")
	}
	if err := s.st.Delete(inviteColl, id); err != nil {
		return nil, err
	}
	log().Info("invite deleted", "id", id, "by", s.actorName(r))
	return map[string]any{"ok": true}, nil
}

// actorName names who did an admin action in logs and invite records.
func (s *Service) actorName(r *http.Request) string {
	p := From(r.Context())
	if p != nil && p.Session != nil {
		return p.Session.Name
	}
	return "访问令牌"
}
