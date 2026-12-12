// Package embyfake is an in-memory Emby for tests: users with passwords and policies, access tokens per sign-in,
// the user admin calls, one item with per-user resume positions, and playback progress reports.
package embyfake

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
)

type User struct {
	ID, Name, Password string
	Policy             map[string]any
	Positions          map[string]int64 // item id → resume ticks
}

type Fake struct {
	*httptest.Server
	Key string

	mu     sync.Mutex
	Users  map[string]*User
	Tokens map[string]string // access token → user id
	Calls  []string          // "METHOD /path as=<user id|admin>"
	seq    int
}

func New(key string) *Fake {
	f := &Fake{Key: key, Users: map[string]*User{}, Tokens: map[string]string{}}
	f.Server = httptest.NewServer(http.HandlerFunc(f.serve))
	return f
}

// AddUser adds a user and returns its id.
func (f *Fake) AddUser(name, password string, admin bool) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addUser(name, password, admin)
}

func (f *Fake) addUser(name, password string, admin bool) string {
	f.seq++
	id := fmt.Sprintf("u%d", f.seq)
	f.Users[id] = &User{ID: id, Name: name, Password: password, Positions: map[string]int64{},
		Policy: map[string]any{"IsAdministrator": admin, "IsDisabled": false, "EnableAllFolders": true, "EnabledFolders": []any{}}}
	return id
}

func (f *Fake) User(id string) *User {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Users[id]
}

func (f *Fake) CallLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.Calls...)
}

func (f *Fake) TokenCount(uid string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, u := range f.Tokens {
		if u == uid {
			n++
		}
	}
	return n
}

func userJSON(u *User) map[string]any {
	return map[string]any{"Id": u.ID, "Name": u.Name, "Policy": u.Policy}
}

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (f *Fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/emby")
	tok := r.Header.Get("X-Emby-Token")
	if tok == "" {
		tok = r.URL.Query().Get("api_key")
	}
	admin := tok != "" && tok == f.Key
	caller := f.Tokens[tok]
	if u := f.Users[caller]; u != nil && u.Policy["IsAdministrator"] == true {
		admin = true
	}
	as := caller
	if tok == f.Key {
		as = "admin"
	}
	f.Calls = append(f.Calls, r.Method+" "+p+" as="+as)
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	seg := strings.Split(strings.Trim(p, "/"), "/")

	if r.Method == "POST" && p == "/Users/AuthenticateByName" {
		if !strings.Contains(r.Header.Get("X-Emby-Authorization"), "DeviceId=") {
			write(w, 400, nil)
			return
		}
		for _, u := range f.Users {
			if strings.EqualFold(u.Name, fmt.Sprint(body["Username"])) && u.Password == fmt.Sprint(body["Pw"]) && u.Policy["IsDisabled"] != true {
				b := make([]byte, 12)
				_, _ = rand.Read(b)
				t := hex.EncodeToString(b)
				f.Tokens[t] = u.ID
				write(w, 200, map[string]any{"AccessToken": t, "User": userJSON(u)})
				return
			}
		}
		write(w, 401, nil)
		return
	}
	if !admin && caller == "" {
		write(w, 401, nil)
		return
	}
	switch {
	case r.Method == "POST" && p == "/Sessions/Logout":
		delete(f.Tokens, tok)
		write(w, 204, nil)
	case r.Method == "GET" && p == "/Users" && admin:
		out := []any{}
		for _, u := range f.Users {
			out = append(out, userJSON(u))
		}
		write(w, 200, out)
	case r.Method == "POST" && p == "/Users/New" && admin:
		name := fmt.Sprint(body["Name"])
		for _, u := range f.Users {
			if strings.EqualFold(u.Name, name) {
				write(w, 400, map[string]any{"error": "exists"})
				return
			}
		}
		id := f.addUser(name, "", false)
		write(w, 200, userJSON(f.Users[id]))
	case r.Method == "GET" && p == "/Library/VirtualFolders" && admin:
		write(w, 200, []any{})
	case r.Method == "GET" && p == "/System/Info" && admin:
		write(w, 200, map[string]any{"ServerName": "fake", "Version": "4.8"})
	case r.Method == "GET" && p == "/Library/SelectableMediaFolders" && admin:
		write(w, 200, []any{map[string]any{"Id": "1", "Guid": "g-movies", "Name": "电影"}, map[string]any{"Id": "2", "Guid": "g-av", "Name": "AV"}})
	case len(seg) >= 2 && seg[0] == "Users":
		u := f.Users[seg[1]]
		if u == nil {
			write(w, 404, nil)
			return
		}
		if !admin && caller != u.ID {
			write(w, 403, nil)
			return
		}
		f.userRoute(w, r, u, seg[2:], body, admin)
	default:
		write(w, 404, nil)
	}
}

func (f *Fake) userRoute(w http.ResponseWriter, r *http.Request, u *User, rest []string, body map[string]any, admin bool) {
	switch {
	case len(rest) == 0 && r.Method == "GET":
		write(w, 200, userJSON(u))
	case len(rest) == 0 && r.Method == "DELETE" && admin:
		delete(f.Users, u.ID)
		for t, id := range f.Tokens {
			if id == u.ID {
				delete(f.Tokens, t)
			}
		}
		write(w, 204, nil)
	case len(rest) == 1 && rest[0] == "Password" && r.Method == "POST" && admin:
		if body["ResetPassword"] == true {
			u.Password = ""
		} else {
			u.Password = fmt.Sprint(body["NewPw"])
		}
		write(w, 204, nil)
	case len(rest) == 1 && rest[0] == "Policy" && r.Method == "POST" && admin:
		u.Policy = body
		write(w, 204, nil)
	case len(rest) == 1 && rest[0] == "Views" && r.Method == "GET":
		write(w, 200, map[string]any{"Items": []any{}})
	case len(rest) == 2 && rest[0] == "Items" && r.Method == "GET":
		write(w, 200, map[string]any{"Id": rest[1], "Name": "条目 " + rest[1], "Type": "Movie",
			"UserData": map[string]any{"PlaybackPositionTicks": u.Positions[rest[1]]}})
	case len(rest) >= 2 && rest[0] == "PlayingItems":
		n, _ := strconv.ParseInt(r.URL.Query().Get("PositionTicks"), 10, 64)
		u.Positions[rest[1]] = n
		write(w, 204, nil)
	default:
		write(w, 404, nil)
	}
}
