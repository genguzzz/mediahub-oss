// Package ai is the 影库 assistant (/v1/ai/*, /admin/ai/settings), ported from the Node server (server/src/ai/*)
// with the same HTTP + SSE contract and the same files under DATA_DIR/ai, so a Node DATA_DIR carries over.
//
// The model runs in agentd, the host's one Claude Agent SDK runtime (shared with 书库 and OKX Helper): agentd
// holds the credential, the residential proxy and the queue; a turn POSTs the query() options and reads the SDK's
// messages back as NDJSON (chat.go). Our tools stay here: each turn gets its own MCP endpoint,
// /internal/mcp/<turn token> on this server, which agentd's CLI calls over HTTP on 127.0.0.1; every tool calls
// this server's own /v1 routes in-process through the mux (tools.go). See docs/AI.md.
package ai

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agentd "github.com/genguzzz/agentd/clients/go"
	"github.com/genguzzz/agentd/clients/go/mcp"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// log is read at call time: main sets the JSON handler after package init.
func log() *slog.Logger { return slog.Default().With("mod", "ai") }

const mcpPrefix = "/internal/mcp/"

// Service is the assistant: settings, memory, chats and their running turns.
type Service struct {
	cfg   *config.Config
	api   *http.ServeMux // the server's own mux: tools call /v1 routes through it
	agent *agentd.Client
	mcp   *mcp.Server
	// MCPBase is the per-turn MCP URL without the token (agentd's CLI calls it on loopback).
	MCPBase string
	dir     string // DATA_DIR/ai

	setMu    sync.Mutex
	settings *stored

	mem *memStore

	mu      sync.Mutex
	chatSeq int // the last chat id handed out (DATA_DIR/ai/chat_seq): a deleted chat's id is never reused
	chats   map[int]*Chat
	runs    map[int]*Run
	phones  map[string]chan PhoneOutcome
}

// New loads the stored settings, memory and chats. api is the mux the routes are registered on.
func New(cfg *config.Config, api *http.ServeMux) *Service {
	dir := filepath.Join(cfg.DataDir, "ai")
	s := &Service{
		cfg: cfg, api: api, dir: dir,
		agent:   &agentd.Client{URL: cfg.AgentdURL, Token: cfg.AgentdToken},
		mcp:     &mcp.Server{Name: "mediahub", Prefix: mcpPrefix},
		MCPBase: "http://127.0.0.1:" + cfg.Port + mcpPrefix,
		mem:     &memStore{dir: dir},
		chats:   map[int]*Chat{}, runs: map[int]*Run{}, phones: map[string]chan PhoneOutcome{},
	}
	s.loadChats()
	return s
}

// Register adds the routes. The app token guards /v1, the admin token /admin (main's middleware); /internal/mcp/
// answers loopback only (no proxy headers), and nginx refuses /internal/ from outside.
func (s *Service) Register(mux *http.ServeMux) {
	j := httpx.JSON
	mux.Handle(mcpPrefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		s.mcp.ServeHTTP(rec, r)
		if rec.code == http.StatusForbidden {
			// agentd reached us from outside loopback (or through a proxy): the assistant's tools fail. The
			// server must share the host's network with agentd (network_mode: host).
			log().Warn("mcp request refused: not loopback", "remote", r.RemoteAddr,
				"proxied", r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("X-Real-IP") != "")
		}
	}))

	mux.HandleFunc("GET /v1/ai/settings", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.status(r.Context()), nil }))
	mux.HandleFunc("GET /admin/ai/settings", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.status(r.Context()), nil }))
	mux.HandleFunc("PUT /v1/ai/settings", j(s.putSettings))
	mux.HandleFunc("PUT /admin/ai/settings", j(s.putSettings))
	// the chat's model menu (both apps render these lists as given)
	mux.HandleFunc("GET /v1/ai/options", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.options(r.Context()), nil }))

	mux.HandleFunc("POST /v1/ai/chat", s.postChat)
	mux.HandleFunc("GET /v1/ai/chats", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.listChats(), nil }))
	mux.HandleFunc("GET /v1/ai/chats/{id}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		c := s.getChat(chatID(r))
		if c == nil {
			return nil, httpx.Errf(404, "没有这个对话")
		}
		return c, nil
	}))
	mux.HandleFunc("GET /v1/ai/chats/{id}/stream", func(w http.ResponseWriter, r *http.Request) { serveSSE(w, r, s.running(chatID(r))) })
	mux.HandleFunc("POST /v1/ai/chats/{id}/stop", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]bool{"ok": s.stop(chatID(r))}, nil
	}))
	mux.HandleFunc("DELETE /v1/ai/chats/{id}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		s.removeChat(chatID(r))
		return map[string]bool{"ok": true}, nil
	}))
	// the app reports how a phone-side request (cast_to_tv, tv_control) went; /cast/ is the older app's path
	mux.HandleFunc("POST /v1/ai/phone/{rid}", j(s.postPhone))
	mux.HandleFunc("POST /v1/ai/cast/{rid}", j(s.postPhone))

	// the app's 偏好与记忆 pane: every memory (profile first); the owner adds profile entries
	mux.HandleFunc("GET /v1/ai/notes", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		list, err := s.mem.all()
		if err != nil {
			return nil, err
		}
		out := make([]map[string]any, 0, len(list))
		for _, m := range list {
			out = append(out, map[string]any{"id": m.ID, "ts": m.Updated, "text": m.Text, "by": m.By, "kind": m.Kind})
		}
		return out, nil
	}))
	mux.HandleFunc("POST /v1/ai/notes", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Text *string `json:"text"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if b.Text == nil || *b.Text == "" || utf16Len(*b.Text) > 300 {
			return nil, httpx.BadRequest("")
		}
		m, _, err := s.mem.save(*b.Text, "profile", nil, 0, "owner")
		if err != nil {
			return nil, httpx.Errf(500, "%s", err.Error())
		}
		return m, nil
	}))
	mux.HandleFunc("DELETE /v1/ai/notes/{id}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, _ := strconv.Atoi(r.PathValue("id"))
		if _, err := s.mem.forget(id); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	}))
}

// chatID is the path's chat id; 0 (no chat) when it is not a number.
func chatID(r *http.Request) int {
	n, err := strconv.Atoi(r.PathValue("id"))
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// utf16Len counts as JavaScript's String.length does (the Node server's limits).
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// ---------- settings: model, thinking effort, web search ----------
//
// Each comes from the environment (AI_MODEL, AI_EFFORT, AI_WEB_SEARCH) or is set from the app / admin, which wins
// and is stored in DATA_DIR/ai/settings.json (mode 600). Clearing a stored value falls back to the environment.
// The credential and the proxy are agentd's: status shows what agentd reports, and a key can't be set here.

type stored struct {
	Model     string `json:"model,omitempty"`
	Effort    string `json:"effort,omitempty"`
	WebSearch *bool  `json:"webSearch,omitempty"`
}

type choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
	Hint  string `json:"hint"`
}

const (
	defaultEffort = "medium"
	defaultModel  = "sonnet"
)

// How hard the model thinks (adaptive thinking's effort). The current models always think, so there is no "off" in the menu.
var efforts = []choice{
	{"low", "低", "想得少，最快最省，适合简单问答"},
	{"medium", "中", "平衡，大多数找片和推荐"},
	{"high", "高", "想得最久，复杂的推荐和排查"},
}

// Named by line: agentd runs the newest version of each (its GET /v1/models), so nothing here changes with a release.
var models = []choice{
	{"sonnet", "Sonnet", "快，日常够用"},
	{"opus", "Opus", "最强，慢一些、更费 token"},
}

// normEffort maps "off", still stored or sent by older clients, to the lowest level.
func normEffort(v string) string {
	if v == "off" {
		return "low"
	}
	return v
}

// offered maps a client's pick to the menu: a line, or a full model id saved from an older menu ("claude-opus-5-5"
// → "opus"); "" when it is neither.
func offered(m string) string {
	for _, x := range models {
		if m == x.Value || strings.HasPrefix(m, "claude-"+x.Value+"-") {
			return x.Value
		}
	}
	return ""
}

// menu is the model list with the versions agentd runs now ("Sonnet 5.6"); plain names when it can't say.
func (s *Service) menu(ctx context.Context) []choice {
	out := slices.Clone(models)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cmp.Or(s.agent.URL, "http://127.0.0.1:8795"), "/")+"/v1/models", nil)
	if err != nil {
		return out
	}
	req.Header.Set("Authorization", "Bearer "+s.agent.Token)
	res, err := (&http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}).Do(req) // loopback: never through a proxy
	if err != nil {
		return out
	}
	defer res.Body.Close()
	var v struct {
		Models []struct{ Line, Name string }
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&v) != nil {
		return out
	}
	for i := range out {
		for _, m := range v.Models {
			if m.Line == out[i].Value && m.Name != "" {
				out[i].Label = m.Name
			}
		}
	}
	return out
}

func isEffort(v string) bool {
	for _, e := range efforts {
		if e.Value == v {
			return true
		}
	}
	return false
}

// Usage is a turn's token use (input, output, cache write / read, web searches).
type Usage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheWrite int `json:"cacheWrite"`
	CacheRead  int `json:"cacheRead"`
	Searches   int `json:"searches"`
}

// USD per million tokens (Anthropic's price list, 2026-12); cacheWrite = 5-minute cache writes. Web search $10 per
// 1,000; web fetch free.
var prices = map[string][4]float64{ // input, output, cacheWrite, cacheRead
	"sonnet": {2, 10, 2.5, 0.1},
	"opus":   {4, 20, 5, 0.2},
}

// costOf prices a turn's usage; false for a model without a known price.
func costOf(model string, u Usage) (float64, bool) {
	p, ok := prices[offered(model)]
	if !ok {
		return 0, false
	}
	return (float64(u.Input)*p[0]+float64(u.Output)*p[1]+float64(u.CacheWrite)*p[2]+float64(u.CacheRead)*p[3])/1e6 + float64(u.Searches)*0.01, true
}

func (s *Service) loadSettings() *stored {
	if s.settings != nil {
		return s.settings
	}
	st := &stored{}
	// a key / endpoint stored before agentd took the credential over is ignored (and dropped at the next write)
	if b, err := os.ReadFile(filepath.Join(s.dir, "settings.json")); err == nil {
		if err := json.Unmarshal(b, st); err != nil {
			log().Warn("settings unreadable", "err", err)
		}
	}
	st.Effort = normEffort(st.Effort)
	if !isEffort(st.Effort) {
		st.Effort = ""
	}
	s.settings = st
	return st
}

type effective struct {
	Model     string
	Effort    string
	WebSearch bool
}

func (s *Service) effective() effective {
	s.setMu.Lock()
	st := *s.loadSettings()
	s.setMu.Unlock()
	e := effective{Model: st.Model, Effort: st.Effort, WebSearch: s.cfg.AIWebSearch}
	if e.Model == "" {
		e.Model = s.cfg.AIModel
	}
	if e.Model == "" {
		e.Model = defaultModel
	}
	if m := offered(e.Model); m != "" {
		e.Model = m // a full id saved from an older menu ("claude-opus-5-5") runs its line's newest version
	}
	if e.Effort == "" {
		e.Effort = defaultEffort
		if isEffort(normEffort(s.cfg.AIEffort)) {
			e.Effort = normEffort(s.cfg.AIEffort)
		}
	}
	if st.WebSearch != nil {
		e.WebSearch = *st.WebSearch
	}
	return e
}

func proxyLabel(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "代理地址无效"
	}
	return u.Scheme + " " + u.Hostname() + ":" + u.Port()
}

// status is what the app / admin see: never the key itself.
func (s *Service) status(ctx context.Context) map[string]any {
	s.setMu.Lock()
	st := *s.loadSettings()
	s.setMu.Unlock()
	e := s.effective()
	var h *agentd.Health
	if s.cfg.AgentdToken != "" {
		var err error
		if h, err = s.agent.Health(ctx); err != nil {
			log().Warn("agentd health failed", "err", err)
			h = nil
		}
	}
	key := "连不上 agentd"
	var keyFrom, proxy any
	if h != nil {
		keyFrom = "agentd"
		if h.Credential.Set {
			kind := "API Key"
			if h.Credential.Kind == "oauth" {
				kind = "订阅"
			}
			key = "agentd 统一管理（" + kind + "，末尾 " + h.Credential.Last4 + "）"
		} else {
			key = "agentd 还没有凭据"
		}
		if h.Proxy != "" {
			proxy = proxyLabel(h.Proxy)
		}
	}
	var modelFrom, effortFrom any
	if st.Model != "" {
		modelFrom = "app"
	} else if s.cfg.AIModel != "" {
		modelFrom = "server"
	}
	if st.Effort != "" {
		effortFrom = "app"
	} else if isEffort(normEffort(s.cfg.AIEffort)) {
		effortFrom = "server"
	}
	return map[string]any{
		"configured": h != nil && h.OK, "apiKey": key, "apiKeyFrom": keyFrom, "baseUrl": "", "baseUrlFrom": nil,
		"model": e.Model, "modelFrom": modelFrom, "effort": e.Effort, "effortFrom": effortFrom, "efforts": efforts,
		"webSearch": e.WebSearch, "proxy": proxy, "models": s.menu(ctx),
	}
}

// putSettings is a partial update; "" clears a stored model and null a stored effort / webSearch.
func (s *Service) putSettings(w http.ResponseWriter, r *http.Request) (any, error) {
	var b map[string]json.RawMessage
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	str := func(k string, max int) (*string, error) {
		raw, ok := b[k]
		if !ok {
			return nil, nil
		}
		var v string
		if json.Unmarshal(raw, &v) != nil || utf16Len(v) > max {
			return nil, httpx.BadRequest("")
		}
		return &v, nil
	}
	key, err := str("apiKey", 400)
	if err != nil {
		return nil, err
	}
	base, err := str("baseUrl", 300)
	if err != nil {
		return nil, err
	}
	model, err := str("model", 80)
	if err != nil {
		return nil, err
	}
	if key != nil && strings.TrimSpace(*key) != "" || base != nil && strings.TrimSpace(*base) != "" {
		return nil, httpx.BadRequest("AI 凭据由 agentd 统一管理，这里不能设置")
	}
	var effort *string // nil = absent; "" = null (clear)
	if raw, ok := b["effort"]; ok {
		v := ""
		if string(raw) != "null" && (json.Unmarshal(raw, &v) != nil || !isEffort(normEffort(v))) {
			return nil, httpx.BadRequest("")
		}
		v = normEffort(v)
		effort = &v
	}
	var web **bool
	if raw, ok := b["webSearch"]; ok {
		var v *bool
		if json.Unmarshal(raw, &v) != nil {
			return nil, httpx.BadRequest("")
		}
		web = &v
	}
	s.setMu.Lock()
	st := *s.loadSettings()
	if model != nil {
		st.Model = strings.TrimSpace(*model)
	}
	if effort != nil {
		st.Effort = *effort
	}
	if web != nil {
		st.WebSearch = *web
	}
	data, _ := json.MarshalIndent(st, "", "  ")
	err = os.MkdirAll(s.dir, 0o755)
	if err == nil {
		err = os.WriteFile(filepath.Join(s.dir, "settings.json"), data, 0o600)
	}
	if err == nil {
		err = os.Chmod(filepath.Join(s.dir, "settings.json"), 0o600)
	}
	if err == nil {
		s.settings = &st
	}
	s.setMu.Unlock()
	if err != nil {
		log().Error("settings save failed", "err", err)
		return nil, err
	}
	return s.status(r.Context()), nil
}

// options is the app's model menu: models, thinking levels (the first, 默认 = "", sends nothing), web search default.
func (s *Service) options(ctx context.Context) map[string]any {
	e := s.effective()
	now := e.Effort
	for _, x := range efforts {
		if x.Value == e.Effort {
			now = x.Label
		}
	}
	list := append([]choice{{"", "默认", "不指定，用服务器的设置（现在是" + now + "）"}}, efforts...)
	return map[string]any{
		"models": s.menu(ctx), "efforts": list,
		"webSearch": map[string]any{"default": e.WebSearch, "hint": "查剧情、新片时搜网页；关掉更省"},
		"defaults":  map[string]any{"model": e.Model, "effort": ""},
	}
}

// ---------- phone round trips ----------
//
// Some tools act on the phone's surroundings (casting, the TV on its network — the server can't reach them): the
// tool sends an event (`cast`, `tv`), the app does it and posts the outcome to /v1/ai/phone/{rid}, and the tool
// waits for it. The event carries `expires`, so a replay of the turn (re-attach) doesn't act again.

// PhoneOutcome is what the app reports: ok, error, and whatever else it sends (TV state).
type PhoneOutcome map[string]any

const phoneWait = 45 * time.Second

func (s *Service) postPhone(w http.ResponseWriter, r *http.Request) (any, error) {
	var b map[string]json.RawMessage
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	var ok bool
	if json.Unmarshal(b["ok"], &ok) != nil {
		return nil, httpx.BadRequest("")
	}
	if raw, has := b["error"]; has {
		var e string
		if json.Unmarshal(raw, &e) != nil || utf16Len(e) > 500 {
			return nil, httpx.BadRequest("")
		}
	}
	out := PhoneOutcome{}
	for k, v := range b {
		var x any
		json.Unmarshal(v, &x)
		out[k] = x
	}
	if data, _ := json.Marshal(out); len(data) > 4000 {
		return nil, httpx.Errf(413, "too large")
	}
	rid := r.PathValue("rid")
	s.mu.Lock()
	ch := s.phones[rid]
	delete(s.phones, rid)
	s.mu.Unlock()
	if ch != nil {
		ch <- out
	}
	return map[string]bool{"ok": ch != nil}, nil
}

// phone sends a cast / tv request to the app (an event on the turn) and waits for its outcome.
func (s *Service) phone(ctx context.Context, run *Run, typ string, req map[string]any) PhoneOutcome {
	rid := randID()
	ch := make(chan PhoneOutcome, 1)
	s.mu.Lock()
	s.phones[rid] = ch
	s.mu.Unlock()
	ev := map[string]any{"type": typ, "rid": rid, "expires": time.Now().Add(phoneWait).UnixMilli()}
	for k, v := range req {
		if v != nil {
			ev[k] = v
		}
	}
	run.emit(ev)
	t := time.NewTimer(phoneWait)
	defer t.Stop()
	select {
	case r := <-ch:
		return r
	case <-t.C:
	case <-ctx.Done():
	}
	s.mu.Lock()
	delete(s.phones, rid)
	s.mu.Unlock()
	return PhoneOutcome{"ok": false, "error": "App 没有回应：要 App 开着（在前台），手机和电视在同一个 Wi-Fi"}
}

// statusWriter remembers the status the MCP server answered with.
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}
