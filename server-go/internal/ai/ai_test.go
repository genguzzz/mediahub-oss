package ai

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
)

// fakeAgentd answers POST /v1/query like agentd (README "API"): NDJSON with agentd_turn, the SDK's messages and
// agentd_end. A turn whose prompt contains "STOP" blocks until the client closes the request (stop). Any other turn
// calls the app's MCP endpoint like the CLI does (initialize, tools/list, tools/call search_media), reports the
// tool use and result, then streams an answer with a ```cards block.
type fakeAgentd struct {
	t       *testing.T
	mu      sync.Mutex
	reqs    []map[string]any
	toolOut string
	tools   []string
	closed  chan struct{}
}

func (f *fakeAgentd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer tenant-token" {
		w.WriteHeader(401)
		io.WriteString(w, `{"error":"unauthorized"}`)
		return
	}
	if r.Method != "POST" || r.URL.Path != "/v1/query" {
		w.WriteHeader(404)
		return
	}
	var req map[string]any
	json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	f.reqs = append(f.reqs, req)
	f.mu.Unlock()
	w.Header().Set("content-type", "application/x-ndjson; charset=utf-8")
	w.WriteHeader(200)
	fl := w.(http.Flusher)
	line := func(v any) {
		b, _ := json.Marshal(v)
		w.Write(append(b, '\n'))
		fl.Flush()
	}
	session := "sess-1"
	if s, _ := req["resume"].(string); s != "" {
		session = s
	}
	line(map[string]any{"type": "agentd_turn", "id": "turn-1"})
	line(map[string]any{"type": "system", "subtype": "init", "session_id": session})
	// the SDK's own messages carry fields agentd_error also uses, with other types (a string status here)
	line(map[string]any{"type": "system", "subtype": "status", "status": "requesting", "session_id": session})
	prompt, _ := req["prompt"].(string)
	if strings.Contains(prompt, "STOP") {
		ev := func(e map[string]any) {
			line(map[string]any{"type": "stream_event", "session_id": session, "parent_tool_use_id": nil, "event": e})
		}
		ev(map[string]any{"type": "message_start"})
		ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		ev(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "正在想"}})
		<-r.Context().Done() // closing the request stops the turn
		close(f.closed)
		return
	}
	url := req["mcpServers"].(map[string]any)["mediahub"].(map[string]any)["url"].(string)
	rpc := func(method string, params any) map[string]any {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		res, err := http.Post(url, "application/json", bytes.NewReader(b))
		if err != nil {
			f.t.Errorf("mcp %s: %v", method, err)
			return nil
		}
		defer res.Body.Close()
		var out map[string]any
		json.NewDecoder(res.Body).Decode(&out)
		return out
	}
	rpc("initialize", map[string]any{"protocolVersion": "2025-06-18"})
	var names []string
	for _, x := range rpc("tools/list", map[string]any{})["result"].(map[string]any)["tools"].([]any) {
		names = append(names, x.(map[string]any)["name"].(string))
	}
	input := map[string]any{"query": "黑客帝国"}
	call := rpc("tools/call", map[string]any{"name": "search_media", "arguments": input})["result"].(map[string]any)
	text := call["content"].([]any)[0].(map[string]any)["text"].(string)
	f.mu.Lock()
	f.tools, f.toolOut = names, text
	f.mu.Unlock()

	ev := func(e map[string]any) {
		line(map[string]any{"type": "stream_event", "session_id": session, "parent_tool_use_id": nil, "event": e})
	}
	ev(map[string]any{"type": "message_start"})
	ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "tu1", "name": "mcp__mediahub__search_media", "input": map[string]any{}}})
	ev(map[string]any{"type": "content_block_stop", "index": 0})
	line(map[string]any{"type": "assistant", "session_id": session, "parent_tool_use_id": nil,
		"message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "tu1", "name": "mcp__mediahub__search_media", "input": input}}}})
	line(map[string]any{"type": "user", "session_id": session, "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu1", "is_error": call["isError"], "content": call["content"]}}}})
	ev(map[string]any{"type": "message_start"})
	ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	for _, d := range []string{"这部值得看：\n", "```cards\nmovie:603 | 经典\n", "```\n"} {
		ev(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": d}})
	}
	ev(map[string]any{"type": "content_block_stop", "index": 0})
	line(map[string]any{"type": "result", "subtype": "success", "is_error": false, "session_id": session, "total_cost_usd": 0.0123,
		"usage": map[string]any{"input_tokens": 100, "output_tokens": 50, "cache_creation_input_tokens": 10, "cache_read_input_tokens": 1000}})
	line(map[string]any{"type": "system", "subtype": "task_notification", "status": "completed", "session_id": session})
	line(map[string]any{"type": "agentd_end"})
}

func (f *fakeAgentd) last() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reqs[len(f.reqs)-1]
}

type rig struct {
	srv   *httptest.Server
	svc   *Service
	agent *fakeAgentd
}

func newRig(t *testing.T) *rig {
	agent := &fakeAgentd{t: t, closed: make(chan struct{})}
	ag := httptest.NewServer(agent)
	t.Cleanup(ag.Close)
	mux := http.NewServeMux()
	// the server's own route the tool calls in-process
	mux.HandleFunc("GET /v1/media/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("q") != "黑客帝国" {
			t.Errorf("search q = %q", r.URL.Query().Get("q"))
		}
		io.WriteString(w, `{"items":[{"type":"movie","tmdbid":603,"title":"黑客帝国","year":"1999","poster":"/m.jpg","vote":8.24,"overview":"一个程序员发现世界是假的","library":false}],"people":[]}`)
	})
	cfg := &config.Config{DataDir: t.TempDir(), Port: "0", AgentdURL: ag.URL, AgentdToken: "tenant-token", AIWebSearch: true}
	svc := New(cfg, mux)
	svc.Register(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	svc.MCPBase = srv.URL + mcpPrefix
	return &rig{srv: srv, svc: svc, agent: agent}
}

// events posts a question and reads the SSE stream to its end.
func (r *rig) chat(t *testing.T, body string) []map[string]any {
	res, err := http.Post(r.srv.URL+"/v1/ai/chat", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("content-type"), "text/event-stream") {
		b, _ := io.ReadAll(res.Body)
		t.Fatalf("chat: %d %s", res.StatusCode, b)
	}
	return readSSE(t, res.Body)
}

func readSSE(t *testing.T, body io.Reader) []map[string]any {
	var out []map[string]any
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		l, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(l), &ev); err != nil {
			t.Fatalf("bad event %q", l)
		}
		out = append(out, ev)
	}
	return out
}

func find(evs []map[string]any, typ string) map[string]any {
	for _, e := range evs {
		if e["type"] == typ {
			return e
		}
	}
	return nil
}

func getJSON(t *testing.T, url string, out any) int {
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	json.NewDecoder(res.Body).Decode(out)
	return res.StatusCode
}

func TestTurnStreamsToolAndCard(t *testing.T) {
	r := newRig(t)
	evs := r.chat(t, `{"message":"推荐一部科幻片","adult":false,"screen":"/media/movie/603"}`)
	var types []string
	for _, e := range evs {
		types = append(types, e["type"].(string))
	}
	want := []string{"chat", "tool", "tool_input", "tool_done", "text_start", "text", "text", "card", "text", "done"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", types, want)
	}
	if id := evs[0]["chatId"]; id != 1.0 {
		t.Fatalf("chatId = %v", id)
	}
	tool := find(evs, "tool")
	if tool["id"] != "tu1" || tool["name"] != "search_media" || tool["label"] != "搜索" {
		t.Fatalf("tool event = %v", tool)
	}
	if in := find(evs, "tool_input"); in["label"] != "搜索「黑客帝国」" || in["input"] != `{"query":"黑客帝国"}` {
		t.Fatalf("tool_input = %v", in)
	}
	done := find(evs, "tool_done")
	if done["ok"] != true || !strings.Contains(done["output"].(string), `"card":"movie:603"`) {
		t.Fatalf("tool_done = %v", done)
	}
	card := find(evs, "card")
	c := card["card"].(map[string]any)
	if card["ref"] != "movie:603" || c["title"] != "黑客帝国" || c["shape"] != "poster" || c["link"] != "/media/movie/603" ||
		c["image"] != "https://image.tmdb.org/t/p/w342/m.jpg" || c["ingest"].(map[string]any)["tmdbid"] != 603.0 {
		t.Fatalf("card = %v", card)
	}
	end := find(evs, "done")
	if end["cost"] != 0.0123 || !strings.Contains(end["text"].(string), "```cards") || end["usage"].(map[string]any)["cacheRead"] != 1000.0 {
		t.Fatalf("done = %v", end)
	}

	// what agentd was asked
	req := r.agent.last()
	if req["label"] != "mediahub" || req["resume"] != nil || req["maxTurns"] != 30.0 || req["includePartialMessages"] != true || req["effort"] != "medium" {
		t.Fatalf("query options = %v", req)
	}
	if sp := req["systemPrompt"].(map[string]any); sp["type"] != "custom" || sp["snapshot"] != false || !strings.Contains(sp["prompt"].(string), "Adult content is off") {
		t.Fatalf("systemPrompt = %v", sp)
	}
	if p := req["prompt"].(string); !strings.HasPrefix(p, "<turn_context>\nNow: ") || !strings.Contains(p, "<screen>The owner opened you from: /media/movie/603</screen>") || !strings.HasSuffix(p, "推荐一部科幻片") {
		t.Fatalf("prompt = %q", p)
	}
	if tl := req["tools"].([]any); len(tl) != 2 || tl[0] != "WebSearch" {
		t.Fatalf("tools = %v", tl)
	}
	for _, n := range r.agent.tools {
		if n == "catalog_list" {
			t.Fatal("adult tool offered with 隐藏内容 off")
		}
	}
	if len(r.agent.tools) < 30 {
		t.Fatalf("tools/list = %v", r.agent.tools)
	}

	// stored as the app reads it back
	var chat struct {
		Running     bool
		Interrupted bool
		Messages    []map[string]any
	}
	if code := getJSON(t, r.srv.URL+"/v1/ai/chats/1", &chat); code != 200 || chat.Running || chat.Interrupted || len(chat.Messages) != 2 {
		t.Fatalf("chat = %d %+v", code, chat)
	}
	a := chat.Messages[1]
	steps := a["steps"].([]any)
	st := steps[0].(map[string]any)
	if a["role"] != "assistant" || a["costUsd"] != 0.0123 || st["t"] != "tool" || st["ok"] != true || st["label"] != "搜索「黑客帝国」" || steps[1].(map[string]any)["t"] != "text" {
		t.Fatalf("answer = %v", a)
	}
	if a["cards"].(map[string]any)["movie:603"] == nil {
		t.Fatalf("answer cards = %v", a["cards"])
	}
	var list []map[string]any
	getJSON(t, r.srv.URL+"/v1/ai/chats", &list)
	if len(list) != 1 || list[0]["title"] != "推荐一部科幻片" || list[0]["costUsd"] != 0.0123 || list[0]["running"] != false {
		t.Fatalf("chats = %v", list)
	}
	// nothing runs now: /stream answers idle
	res, _ := http.Get(r.srv.URL + "/v1/ai/chats/1/stream")
	if evs := readSSE(t, res.Body); len(evs) != 1 || evs[0]["type"] != "idle" {
		t.Fatalf("stream = %v", evs)
	}
	res.Body.Close()
}

func TestResumeExistingChat(t *testing.T) {
	r := newRig(t)
	r.chat(t, `{"message":"第一问"}`)
	evs := r.chat(t, `{"chatId":1,"message":"接着说","model":"claude-sonnet-5","effort":"off","webSearch":false}`)
	if find(evs, "done") == nil || find(evs, "chat")["chatId"] != 1.0 {
		t.Fatalf("second turn = %v", evs)
	}
	req := r.agent.last()
	if req["resume"] != "sess-1" || req["model"] != defaultModel || req["effort"] != "low" || req["thinking"].(map[string]any)["type"] != "adaptive" || len(req["tools"].([]any)) != 0 {
		t.Fatalf("resume options = %v", req)
	}
	if p := req["prompt"].(string); strings.Contains(p, "<earlier_in_this_chat>") || !strings.Contains(p, "<recent_conversations>\n(none)") {
		t.Fatalf("prompt = %q", p)
	}
	// the resource refs and cards of the chat survive a reload from disk
	svc := New(r.svc.cfg, http.NewServeMux())
	c := svc.chat(1)
	if c == nil || c.SessionID != "sess-1" || len(c.Msgs) != 4 {
		t.Fatalf("reloaded chat = %+v", c)
	}
	if _, ok := c.Cards.get("movie:603"); !ok {
		t.Fatal("card store not saved")
	}
	// retry replaces the last answer
	r.chat(t, `{"chatId":1,"retry":true}`)
	if c := r.svc.chat(1); len(c.Msgs) != 4 || c.Msgs[2].Content != "接着说" {
		t.Fatalf("after retry = %+v", c.Msgs)
	}
	// a running chat refuses a second question; an unknown chat is 404
	res, _ := http.Post(r.srv.URL+"/v1/ai/chat", "application/json", strings.NewReader(`{"chatId":9,"message":"x"}`))
	if res.StatusCode != 404 {
		t.Fatalf("unknown chat = %d", res.StatusCode)
	}
	// a deleted chat's id is not handed out again, also after a reload
	r.svc.removeChat(1)
	if id := find(r.chat(t, `{"message":"新的","effort":"off","webSearch":false}`), "chat")["chatId"]; id != 2.0 {
		t.Fatalf("new chat after delete = %v", id)
	}
	r.svc.removeChat(2)
	if svc := New(r.svc.cfg, http.NewServeMux()); svc.nextChatID() != 3 {
		t.Fatal("chat_seq not kept across a reload")
	}
}

func TestStop(t *testing.T) {
	r := newRig(t)
	res, err := http.Post(r.srv.URL+"/v1/ai/chat", "application/json", strings.NewReader(`{"message":"STOP 这个"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	got := make(chan []map[string]any)
	go func() { got <- readSSE(t, res.Body) }()
	// wait until the turn is under way
	deadline := time.Now().Add(5 * time.Second)
	for r.svc.running(1) == nil || len(r.agent.reqs) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("turn did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	var chat map[string]any
	getJSON(t, r.srv.URL+"/v1/ai/chats/1", &chat)
	if chat["running"] != true {
		t.Fatalf("chat while running = %v", chat)
	}
	// a second question on the running chat is refused
	busy, _ := http.Post(r.srv.URL+"/v1/ai/chat", "application/json", strings.NewReader(`{"chatId":1,"message":"再问"}`))
	if busy.StatusCode != 409 {
		t.Fatalf("busy = %d", busy.StatusCode)
	}
	var stop map[string]bool
	sres, _ := http.Post(r.srv.URL+"/v1/ai/chats/1/stop", "application/json", nil)
	json.NewDecoder(sres.Body).Decode(&stop)
	if !stop["ok"] {
		t.Fatal("stop = false")
	}
	evs := <-got
	last := evs[len(evs)-1]
	if last["type"] != "error" || last["error"] != "已停止" || find(evs, "text")["delta"] != "正在想" {
		t.Fatalf("events = %v", evs)
	}
	select {
	case <-r.agent.closed: // agentd saw the request close
	case <-time.After(5 * time.Second):
		t.Fatal("agentd request not closed")
	}
	c := r.svc.chat(1)
	if m := c.Msgs[len(c.Msgs)-1]; m.Error != "已停止" || m.Content != "正在想" {
		t.Fatalf("stored answer = %+v", m)
	}
}

func TestNotConfigured(t *testing.T) {
	r := newRig(t)
	r.svc.cfg.AgentdToken = ""
	evs := r.chat(t, `{"message":"你好"}`)
	if e := evs[len(evs)-1]; e["type"] != "error" || !strings.Contains(e["error"].(string), "AGENTD_TOKEN") {
		t.Fatalf("events = %v", evs)
	}
}

func TestNotesCRUD(t *testing.T) {
	r := newRig(t)
	post := func(body string) (int, map[string]any) {
		res, err := http.Post(r.srv.URL+"/v1/ai/notes", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var m map[string]any
		json.NewDecoder(res.Body).Decode(&m)
		return res.StatusCode, m
	}
	if code, _ := post(`{"text":""}`); code != 400 {
		t.Fatalf("empty note = %d", code)
	}
	code, m := post(`{"text":"不要硬字幕，只要软字幕"}`)
	if code != 200 || m["id"] != 1.0 || m["kind"] != "profile" || m["by"] != "owner" {
		t.Fatalf("add = %d %v", code, m)
	}
	post(`{"text":"喜欢慢节奏的日剧"}`)
	// a near-duplicate updates the entry instead of adding one
	if _, m := post(`{"text":"不要硬字幕，只要软字幕。"}`); m["id"] != 1.0 {
		t.Fatalf("duplicate = %v", m)
	}
	var list []map[string]any
	getJSON(t, r.srv.URL+"/v1/ai/notes", &list)
	if len(list) != 2 || list[0]["text"] == nil || list[0]["ts"] == nil || list[0]["kind"] != "profile" {
		t.Fatalf("list = %v", list)
	}
	req, _ := http.NewRequest("DELETE", r.srv.URL+"/v1/ai/notes/1", nil)
	res, _ := http.DefaultClient.Do(req)
	var ok map[string]bool
	json.NewDecoder(res.Body).Decode(&ok)
	if !ok["ok"] {
		t.Fatal("delete")
	}
	getJSON(t, r.srv.URL+"/v1/ai/notes", &list)
	if len(list) != 1 || list[0]["id"] != 2.0 {
		t.Fatalf("after delete = %v", list)
	}
	// the profile is in the next turn's context
	r.chat(t, `{"message":"推荐"}`)
	if p := r.agent.last()["prompt"].(string); !strings.Contains(p, "<profile>\n[2] 喜欢慢节奏的日剧\n</profile>") {
		t.Fatalf("prompt = %q", p)
	}
}

func TestSettingsAndOptions(t *testing.T) {
	r := newRig(t)
	put := func(body string) int {
		req, _ := http.NewRequest("PUT", r.srv.URL+"/v1/ai/settings", strings.NewReader(body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if put(`{"apiKey":"sk-x"}`) != 400 {
		t.Fatal("a key must be refused")
	}
	if put(`{"model":"opus","effort":"high","webSearch":false}`) != 200 {
		t.Fatal("put")
	}
	var o map[string]any
	getJSON(t, r.srv.URL+"/v1/ai/options", &o)
	if o["defaults"].(map[string]any)["model"] != "opus" || o["efforts"].([]any)[0].(map[string]any)["hint"] != "不指定，用服务器的设置（现在是高）" ||
		o["webSearch"].(map[string]any)["default"] != false {
		t.Fatalf("options = %v", o)
	}
	if put(`{"model":"","effort":null}`) != 200 {
		t.Fatal("clear")
	}
	e := r.svc.effective()
	if e.Model != defaultModel || e.Effort != defaultEffort || e.WebSearch {
		t.Fatalf("effective = %+v", e)
	}
}

func TestAppAPIRefusesDeleteAndSettings(t *testing.T) {
	r := newRig(t)
	tt := &turnTools{svc: r.svc, chat: &Chat{Refs: map[string]*Resource{}}}
	d := toolByName("app_api")
	for _, in := range []string{`{"method":"GET","path":"/v1/ai/chats"}`, `{"method":"GET","path":"/v1/emby/account"}`,
		`{"method":"POST","path":"/v1/pipeline/abc/delete"}`, `{"method":"DELETE","path":"/v1/subscriptions/3"}`, `{"method":"GET","path":"/v1/../admin"}`,
		`{"method":"GET","path":"/v1/%61i/chats"}`, `{"method":"POST","path":"/v1/embyadmin/users/1/password"}`, `{"method":"POST","path":"/v1/invites"}`,
		`{"method":"POST","path":"/v1/policy","body":{"reset":true}}`, `{"method":"POST","path":"/v1/overrides","body":{"tmdbid":1}}`,
		`{"method":"POST","path":"/v1/pipeline/abc/meta","body":{"meta":{"ep_offset":12}}}`, `{"method":"POST","path":"/v1/hentai/import","body":{}}`,
		`{"method":"POST","path":"/v1/emby/item/12/subtitles/install","body":{"source":"url:http://169.254.169.254/x.ass"}}`} {
		if out, isErr := tt.runTool(t.Context(), d, json.RawMessage(in)); !isErr {
			t.Fatalf("%s allowed: %s", in, out)
		}
	}
	if out, isErr := tt.runTool(t.Context(), toolByName("subtitles"), json.RawMessage(`{"action":"install","embyId":"12","source":"url:http://10.0.0.1/a.ass"}`)); !isErr || !strings.Contains(out, "url:") {
		t.Fatalf("url: install allowed: %s", out)
	}
	// a guessed path gets the API list's nearest lines
	out, isErr := tt.runTool(t.Context(), d, json.RawMessage(`{"method":"GET","path":"/v1/pipeline/tasks/list"}`))
	if !isErr || !strings.Contains(out, "没有这个接口") || !strings.Contains(out, "/v1/pipeline") {
		t.Fatalf("hint = %s", out)
	}
	// schema checks reach the model as 参数不对
	out, isErr = tt.runTool(t.Context(), toolByName("refresh_library_item"), json.RawMessage(`{"embyId":"../x"}`))
	if !isErr || !strings.HasPrefix(out, "参数不对") {
		t.Fatalf("bad id = %s", out)
	}
}

func TestRefsAndLabels(t *testing.T) {
	refs := refsIn("看看：\n```cards\ntv:1396 | 化学老师\n- person:17419\nmovie:6")
	if strings.Join(refs, ",") != "tv:1396,person:17419" {
		t.Fatalf("refs = %v", refs)
	}
	if l := labelOf("media_detail", nil); l != "查看作品" {
		t.Fatalf("label = %q", l)
	}
	if l := labelOf("cast_to_tv", json.RawMessage(`{"title":"绝命毒师","season":1,"episode":2}`)); l != "投屏「绝命毒师」 S1E2" {
		t.Fatalf("label = %q", l)
	}
	var cs CardStore
	cs.put("a:1", Card{Title: "A"})
	cs.put("b:2", Card{Title: "B"})
	cs.put("a:1", Card{Title: "A2"})
	b, _ := json.Marshal(cs)
	if string(b) != `{"b:2":{"shape":"","title":"B"},"a:1":{"shape":"","title":"A2"}}` {
		t.Fatalf("store = %s", b)
	}
	var back CardStore
	json.Unmarshal(b, &back)
	if strings.Join(back.keys, ",") != "b:2,a:1" {
		t.Fatalf("order = %v", back.keys)
	}
}
