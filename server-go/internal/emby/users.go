package emby

// Emby accounts: signing users in (/Users/AuthenticateByName), the identity of a web session carried in the
// request context, user-scoped calls made with that user's own access token, and the admin calls that create,
// change and delete users (EMBY_API_KEY). Tokens go in the X-Emby-Token header, never in a URL, so they cannot
// end up in a logged error.

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// Identity is the Emby user a request acts for (a signed-in web or app session). A request without one acts as
// the server's own app user with the admin key (APP_TOKEN, background jobs).
type Identity struct {
	UserID string
	Name   string
	Token  string // the user's Emby access token
	Admin  bool
}

type identityKey struct{}

func WithIdentity(ctx context.Context, id *Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, id)
}

// IdentityFrom returns the session's Emby user, or nil for APP_TOKEN requests and background work.
func IdentityFrom(ctx context.Context) *Identity {
	id, _ := ctx.Value(identityKey{}).(*Identity)
	return id
}

// UID is the Emby user whose resume positions, played state and favourites a request reads and writes: the
// session's user, else the server's app user ("" when it is not signed in).
func (c *Client) UID(ctx context.Context) string {
	if id := IdentityFrom(ctx); id != nil {
		return id.UserID
	}
	return c.UserID()
}

// userCall: the user's token when the request has an identity, else the admin key in the query.
func (c *Client) userCall(ctx context.Context, method, p string, q url.Values, body any, out any) error {
	if !c.Configured() {
		return httpx.Errf(503, "没有配置 Emby（EMBY_URL / EMBY_API_KEY）")
	}
	id := IdentityFrom(ctx)
	if id == nil {
		if method == "GET" {
			return c.Get(ctx, p, q, out)
		}
		return c.Send(ctx, method, p, q, body, out)
	}
	u := c.URL + "/emby" + p
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	h := map[string]string{"X-Emby-Token": id.Token}
	if method == "GET" {
		return httpx.GetJSON(ctx, u, h, 30*time.Second, out)
	}
	if body == nil && method == "POST" {
		body = map[string]any{}
	}
	return httpx.SendJSON(ctx, method, u, h, body, 120*time.Second, out)
}

// UserGet / UserSend read and change user data (resume, played, favourites, playback reports, browsing) as the
// request's user, so Emby applies that user's own library access.
func (c *Client) UserGet(ctx context.Context, p string, q url.Values, out any) error {
	return c.userCall(ctx, "GET", p, q, nil, out)
}

func (c *Client) UserSend(ctx context.Context, method, p string, q url.Values, body any, out any) error {
	return c.userCall(ctx, method, p, q, body, out)
}

// UserItems is /Items for the request's user: with a session, UserId is set so Emby applies that user's library
// access; without one it is the admin call it always was.
func (c *Client) UserItems(ctx context.Context, q url.Values) (*Items, error) {
	if q == nil {
		q = url.Values{}
	}
	if id := IdentityFrom(ctx); id != nil && q.Get("UserId") == "" {
		q.Set("UserId", id.UserID)
	}
	var r Items
	err := c.UserGet(ctx, "/Items", q, &r)
	return &r, err
}

// UserViews: the libraries the request's user may see. Admins and APP_TOKEN get /Library/VirtualFolders (with
// paths); other users their own /Users/{id}/Views, mapped to the same shape.
func (c *Client) UserViews(ctx context.Context) ([]VirtualFolder, error) {
	id := IdentityFrom(ctx)
	if id == nil || id.Admin {
		return c.VirtualFolders(ctx)
	}
	var r struct {
		Items []struct {
			ID             string `json:"Id"`
			Name           string
			CollectionType string
		}
	}
	if err := c.UserGet(ctx, "/Users/"+id.UserID+"/Views", nil, &r); err != nil {
		return nil, err
	}
	out := make([]VirtualFolder, 0, len(r.Items))
	for _, v := range r.Items {
		out = append(out, VirtualFolder{Name: v.Name, ItemID: v.ID, CollectionType: v.CollectionType})
	}
	return out, nil
}

// ---------- sign-in ----------

// User is the part of an Emby user the server reads.
type User struct {
	ID     string `json:"Id"`
	Name   string
	Policy struct {
		IsAdministrator bool
		IsDisabled      bool
	}
	LastActivityDate string
	LastLoginDate    string
}

// Auth is a successful sign-in.
type Auth struct {
	Token string
	User  User
}

func authHeader(device string) string {
	return fmt.Sprintf(`MediaBrowser Client="MediaHubWeb", Device="mediahub", DeviceId=%q, Version="1.0"`, device)
}

// Authenticate signs a user in. deviceId keeps each session's token separate (Emby replaces the token of a
// device on every sign-in), so logging out on one browser leaves the others signed in.
func (c *Client) Authenticate(ctx context.Context, name, password, deviceID string) (*Auth, error) {
	if c.URL == "" {
		return nil, httpx.Errf(503, "没有配置 Emby（EMBY_URL）")
	}
	var r struct {
		AccessToken string
		User        User
	}
	err := httpx.SendJSON(ctx, "POST", c.URL+"/emby/Users/AuthenticateByName", map[string]string{"x-emby-authorization": authHeader(deviceID)},
		map[string]string{"Username": name, "Pw": password}, 30*time.Second, &r)
	if err != nil {
		return nil, err
	}
	if r.AccessToken == "" || r.User.ID == "" {
		return nil, httpx.Errf(502, "Emby 没有返回登录信息")
	}
	return &Auth{Token: r.AccessToken, User: r.User}, nil
}

// Me reads the token's own user; an Emby 401 means the token was revoked.
func (c *Client) Me(ctx context.Context, uid, token string) (*User, error) {
	var u User
	err := httpx.GetJSON(ctx, c.URL+"/emby/Users/"+url.PathEscape(uid), map[string]string{"X-Emby-Token": token}, 15*time.Second, &u)
	return &u, err
}

// Logout revokes one access token.
func (c *Client) Logout(ctx context.Context, token string) error {
	return httpx.SendJSON(ctx, "POST", c.URL+"/emby/Sessions/Logout", map[string]string{"X-Emby-Token": token}, nil, 15*time.Second, nil)
}

// ---------- user admin (admin key) ----------

func (c *Client) Users(ctx context.Context) ([]User, error) {
	var us []User
	err := c.Get(ctx, "/Users", nil, &us)
	return us, err
}

// FindUser matches an id or (case-insensitively) a name.
func (c *Client) FindUser(ctx context.Context, idOrName string) (*User, error) {
	us, err := c.Users(ctx)
	if err != nil {
		return nil, err
	}
	for i, u := range us {
		if u.ID == idOrName || strings.EqualFold(u.Name, idOrName) {
			return &us[i], nil
		}
	}
	return nil, nil
}

// CreateUser makes an account with no password; SetPassword follows.
func (c *Client) CreateUser(ctx context.Context, name string) (*User, error) {
	var u User
	if err := c.Send(ctx, "POST", "/Users/New", nil, map[string]string{"Name": name}, &u); err != nil {
		return nil, err
	}
	if u.ID == "" {
		return nil, httpx.Errf(502, "Emby 没有返回新用户")
	}
	return &u, nil
}

// SetPassword clears the password, then sets the new one (the admin reset Emby offers).
func (c *Client) SetPassword(ctx context.Context, uid, password string) error {
	p := "/Users/" + uid + "/Password"
	if err := c.Send(ctx, "POST", p, nil, map[string]any{"Id": uid, "ResetPassword": true}, nil); err != nil {
		return err
	}
	return c.Send(ctx, "POST", p, nil, map[string]any{"Id": uid, "CurrentPw": "", "NewPw": password}, nil)
}

func (c *Client) DeleteUser(ctx context.Context, uid string) error {
	return c.Send(ctx, "DELETE", "/Users/"+uid, nil, nil, nil)
}

// Policy reads a user's whole policy (Emby replaces the whole object on write).
func (c *Client) Policy(ctx context.Context, uid string) (map[string]any, error) {
	var u struct{ Policy map[string]any }
	if err := c.Get(ctx, "/Users/"+uid, nil, &u); err != nil {
		return nil, err
	}
	if u.Policy == nil {
		return nil, httpx.Errf(502, "Emby 没有返回用户权限")
	}
	return u.Policy, nil
}

func (c *Client) SetPolicy(ctx context.Context, uid string, pol map[string]any) error {
	return c.Send(ctx, "POST", "/Users/"+uid+"/Policy", nil, pol, nil)
}

// Folder is a library as a user policy names it.
type Folder struct {
	ID   string `json:"Id"`
	GUID string `json:"Guid"`
	Name string
}

func (c *Client) SelectableFolders(ctx context.Context) ([]Folder, error) {
	var fs []Folder
	err := c.Get(ctx, "/Library/SelectableMediaFolders", nil, &fs)
	return fs, err
}
