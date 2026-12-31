package ai

// A turn runs detached from the HTTP request (10-minute cap, at most two at a time) as one agentd query: the
// conversation is the Agent SDK session (Chat.SessionID, stored as soon as a message names it and resumed every
// turn), so a stopped or failed turn keeps its context. Its events are buffered and fanned out as Server-Sent
// Events (`data: <json>`, `: ping` every 15 s); /stream replays the running turn from its start; /stop cancels it
// (agentd stops the turn when the request closes); a question left unanswered by a restart shows as `interrupted`
// and `retry` asks it again. Stream events map to the app's events; tool inputs come from assistant messages,
// results from user messages, usage and cost from the result.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	agentd "github.com/genguzzz/agentd/clients/go"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const (
	maxRuns     = 2
	turnTimeout = 10 * time.Minute
	toolPrefix  = "mcp__mediahub__"
)

func randID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ---------- runs and their event buffers ----------

// Run is one turn's event log; any number of SSE clients follow it from the start.
type Run struct {
	cancel context.CancelFunc
	mu     sync.Mutex
	events []json.RawMessage
	done   bool
	wake   map[chan struct{}]struct{}
}

func (r *Run) emit(ev map[string]any) {
	b, _ := json.Marshal(ev)
	r.mu.Lock()
	r.events = append(r.events, b)
	r.notify()
	r.mu.Unlock()
}

func (r *Run) notify() {
	for ch := range r.wake {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (r *Run) finish() {
	r.mu.Lock()
	r.done = true
	r.notify()
	r.mu.Unlock()
}

// serveSSE writes a run's events from its start until it ends (done / error) or the client leaves; a nil run answers
// one `idle` event. The run goes on when the connection drops.
func serveSSE(w http.ResponseWriter, req *http.Request, r *Run) {
	h := w.Header()
	h.Set("content-type", "text/event-stream; charset=utf-8")
	h.Set("cache-control", "no-cache")
	h.Set("x-accel-buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	flush := func() {
		if flusher != nil {
			flusher.Flush()
		}
	}
	if r == nil {
		io.WriteString(w, "data: {\"type\":\"idle\"}\n\n")
		flush()
		return
	}
	ch := make(chan struct{}, 1)
	r.mu.Lock()
	if r.wake == nil {
		r.wake = map[chan struct{}]struct{}{}
	}
	r.wake[ch] = struct{}{}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.wake, ch)
		r.mu.Unlock()
	}()
	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	next := 0
	for {
		r.mu.Lock()
		batch := r.events[next:]
		next = len(r.events)
		done := r.done
		r.mu.Unlock()
		for _, ev := range batch {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", ev); err != nil {
				return
			}
		}
		if len(batch) > 0 {
			flush()
		}
		if done {
			return
		}
		select {
		case <-ch:
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flush()
		case <-req.Context().Done():
			return
		}
	}
}

func (s *Service) running(id int) *Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.runs[id]
}

func (s *Service) stop(id int) bool {
	if r := s.running(id); r != nil {
		r.cancel()
		return true
	}
	return false
}

// ---------- POST /v1/ai/chat ----------

type ask struct {
	ChatID    int     `json:"chatId"`
	Message   string  `json:"message"`
	Retry     bool    `json:"retry"`
	Voice     bool    `json:"voice"`
	Model     *string `json:"model"`
	Adult     bool    `json:"adult"`
	Screen    string  `json:"screen"`
	Effort    string  `json:"effort"`
	WebSearch *bool   `json:"webSearch"`
}

func (s *Service) postChat(w http.ResponseWriter, r *http.Request) {
	var a ask
	err := httpx.Body(r, &a)
	if err == nil && (a.ChatID < 0 || utf16Len(a.Message) > 4000 || a.Model != nil && utf16Len(*a.Model) > 80 || utf16Len(a.Screen) > 300 || a.Effort != "" && !isEffort(normEffort(a.Effort))) {
		err = httpx.BadRequest("")
	}
	var run *Run
	if err == nil {
		run, err = s.start(a)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	serveSSE(w, r, run)
}

// start begins a turn and returns its run at once; the answer streams to serveSSE.
func (s *Service) start(a ask) (*Run, error) {
	question := strings.TrimSpace(a.Message)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.runs) >= maxRuns {
		return nil, httpx.Errf(409, "已经有两个问题在回答，稍等")
	}
	var c *Chat
	if a.ChatID > 0 {
		if c = s.chats[a.ChatID]; c == nil {
			return nil, httpx.Errf(404, "没有这个对话")
		}
		if s.runs[c.ID] != nil {
			return nil, httpx.Errf(409, "这个对话还在回答")
		}
	}
	if !a.Retry && question == "" {
		return nil, httpx.Errf(400, "问题是空的")
	}
	now := time.Now().UnixMilli()
	if c == nil {
		title := []rune(a.Message)
		c = &Chat{ID: s.nextChatID(), Created: now, Updated: now, Title: string(title[:min(len(title), 40)]), Msgs: []Message{}, Refs: map[string]*Resource{}}
	}
	c.mu.Lock()
	if a.Retry {
		n := len(c.Msgs)
		for n > 0 && c.Msgs[n-1].Role == "assistant" {
			n--
		}
		if n == 0 {
			c.mu.Unlock()
			return nil, httpx.Errf(400, "没有可以重试的问题")
		}
		c.Msgs = c.Msgs[:n]
		question = c.Msgs[n-1].Content
	} else {
		c.Msgs = append(c.Msgs, Message{ID: len(c.Msgs) + 1, TS: now, Role: "user", Content: question, Steps: []Step{}})
	}
	c.Updated = now
	c.mu.Unlock()
	s.chats[c.ID] = c
	ctx, cancel := context.WithTimeout(context.Background(), turnTimeout)
	run := &Run{cancel: cancel}
	s.runs[c.ID] = run
	run.emit(map[string]any{"type": "chat", "chatId": c.ID})
	// speech-recognised questions are marked for the model only (the chat shows what was said)
	forModel := question
	if a.Voice {
		forModel = "[语音输入，可能有同音/近音错字] " + question
	}
	go func() {
		defer func() {
			if v := recover(); v != nil {
				log().Error("ai turn panicked", "chat", c.ID, "panic", v)
				run.emit(map[string]any{"type": "error", "error": "内部错误"})
			}
			cancel()
			s.mu.Lock()
			if s.runs[c.ID] == run {
				delete(s.runs, c.ID)
			}
			s.mu.Unlock()
			run.finish()
		}()
		s.saveChat(c)
		s.turn(ctx, c, forModel, a, run)
	}()
	return run, nil
}

// earlier: chats made before the Agent SDK have no session; their last exchanges go into the first question once.
func earlier(c *Chat) string {
	msgs := c.Msgs[:max(0, len(c.Msgs)-1)]
	msgs = msgs[max(0, len(msgs)-8):]
	var lines []string
	for _, m := range msgs {
		who := "你"
		if m.Role == "user" {
			who = "主人"
		}
		t := []rune(plain(m))
		lines = append(lines, who+"："+string(t[:min(len(t), 600)]))
	}
	if len(lines) == 0 {
		return ""
	}
	return "<earlier_in_this_chat>\n" + strings.Join(lines, "\n") + "\n</earlier_in_this_chat>\n\n"
}

// ---------- one turn ----------

type sdkBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

type sdkMessage struct {
	Type      string  `json:"type"`
	Subtype   string  `json:"subtype"`
	SessionID string  `json:"session_id"`
	Model     string  `json:"model"` // init: the version agentd picked
	Parent    *string `json:"parent_tool_use_id"`
	Event     *struct {
		Type         string    `json:"type"`
		Index        int       `json:"index"`
		ContentBlock *sdkBlock `json:"content_block"`
		Delta        *struct {
			Type     string `json:"type"`
			Text     string `json:"text"`
			Thinking string `json:"thinking"`
		} `json:"delta"`
	} `json:"event"`
	Message *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	IsError bool `json:"is_error"`
	Usage   *struct {
		Input      int `json:"input_tokens"`
		Output     int `json:"output_tokens"`
		CacheWrite int `json:"cache_creation_input_tokens"`
		CacheRead  int `json:"cache_read_input_tokens"`
		Server     *struct {
			WebSearch int `json:"web_search_requests"`
		} `json:"server_tool_use"`
	} `json:"usage"`
	TotalCost *float64 `json:"total_cost_usd"`
	Errors    []string `json:"errors"`
	Result    any      `json:"result"`
}

func resultText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	json.Unmarshal(raw, &blocks)
	var b strings.Builder
	for _, x := range blocks {
		if x.Type == "text" {
			b.WriteString(x.Text)
		}
	}
	return b.String()
}

func isWeb(name string) bool { return name == "WebSearch" || name == "WebFetch" }

func webLabel(name string, input json.RawMessage) string {
	var a struct {
		Query string `json:"query"`
		URL   string `json:"url"`
	}
	json.Unmarshal(input, &a)
	if name == "WebFetch" {
		host := a.URL
		if i := strings.Index(host, "://"); i >= 0 {
			host = host[i+3:]
			host = strings.TrimPrefix(strings.SplitN(strings.SplitN(host, "/", 2)[0], ":", 2)[0], "www.")
		}
		if host == "" {
			return "读取网页"
		}
		return "读取网页 " + host
	}
	if a.Query == "" {
		return "联网搜索"
	}
	return "联网搜索「" + string([]rune(a.Query)[:min(len([]rune(a.Query)), 24)]) + "」"
}

func stepLabel(name string, input json.RawMessage) string {
	if isWeb(name) {
		return webLabel(name, input)
	}
	return labelOf(name, input)
}

func (s *Service) turn(ctx context.Context, c *Chat, question string, a ask, run *Run) {
	t0 := time.Now()
	id := c.ID
	ev := run.emit
	var steps []*Step
	var text strings.Builder
	e := s.effective()
	model := e.Model
	if a.Model != nil && offered(*a.Model) != "" {
		model = offered(*a.Model)
	}
	effort := e.Effort
	if a.Effort != "" {
		effort = normEffort(a.Effort)
	}
	web := e.WebSearch
	if a.WebSearch != nil {
		web = *a.WebSearch
	}

	// cards the answer lists (```cards refs): from this chat's tool results, else looked up once; sent as `card`
	// events while the block streams, stored on the answer. cardsCtx ends with the turn (under shownMu, so a lookup
	// finishing later sends nothing after done / error)
	var shownMu sync.Mutex
	shown := map[string]*Card{}
	var lookups sync.WaitGroup
	cardsCtx, stopCards := context.WithCancel(ctx)
	defer stopCards()
	showCards := func() {
		if !strings.Contains(text.String(), "```cards") {
			return
		}
		for _, ref := range refsIn(text.String()) {
			shownMu.Lock()
			_, seen := shown[ref]
			if !seen {
				shown[ref] = nil
			}
			shownMu.Unlock()
			if seen {
				continue
			}
			c.mu.Lock()
			have, ok := c.Cards.get(ref)
			c.mu.Unlock()
			if ok {
				card := have
				shownMu.Lock()
				shown[ref] = &card
				shownMu.Unlock()
				ev(map[string]any{"type": "card", "ref": ref, "card": card})
				continue
			}
			lookups.Add(1)
			go func(ref string) {
				defer lookups.Done()
				lc, cancel := context.WithTimeout(cardsCtx, 8*time.Second)
				defer cancel()
				card := s.lookupCard(lc, ref, a.Adult)
				shownMu.Lock()
				defer shownMu.Unlock()
				if cardsCtx.Err() != nil {
					return
				}
				shown[ref] = card
				ev(map[string]any{"type": "card", "ref": ref, "card": card})
			}(ref)
		}
	}
	var usage Usage
	var sdkCost *float64
	findTool := func(tid string) *Step {
		for _, st := range steps {
			if st.T == "tool" && st.ID == tid {
				return st
			}
		}
		return nil
	}
	finish := func(errMsg string) {
		shownMu.Lock()
		stopCards()
		shownMu.Unlock()
		s.finishTurn(c, run, text.String(), steps, shown, &shownMu, errMsg, model, usage, sdkCost, t0)
	}
	fail := func(err error) {
		msg := err.Error()
		stopped := ctx.Err() != nil
		if stopped {
			msg = "已停止"
		} else {
			log().Warn("ai turn failed", "chat", id, "err", msg)
		}
		no := false
		for _, st := range steps {
			if st.T == "tool" && st.OK == nil {
				st.OK = &no
			}
		}
		finish(msg)
	}

	if s.cfg.AgentdToken == "" {
		fail(&httpx.Error{Status: 503, Code: "ai_not_configured", Msg: "服务端没有配置 AGENTD_TOKEN：AI 由 agentd 统一提供"})
		return
	}
	tt := &turnTools{svc: s, chat: c, adult: a.Adult, run: run,
		saved: func(text string, replaces int) {
			m := map[string]any{"type": "memory", "text": text}
			if replaces > 0 {
				m["replaces"] = replaces
			}
			ev(m)
		}}
	// memory: the core profile always; archival memories relevant to this question (and the chat's title)
	profile, err := s.mem.profile()
	if err != nil {
		fail(err)
		return
	}
	recalled, err := s.mem.recall(c.Title+" "+question, 6)
	if err != nil {
		fail(err)
		return
	}
	c.mu.Lock()
	session := c.SessionID
	past := ""
	if session == "" {
		past = earlier(c)
	}
	c.mu.Unlock()
	prompt := "<turn_context>\n" + turnContext(time.Now(), profile, recalled, s.recentTitles(id, 6), a.Screen) + "\n</turn_context>\n\n" + past + question

	token := s.mcp.Open(tt.mcpTools())
	defer s.mcp.Close(token)
	webTools := []string{}
	if web {
		webTools = []string{"WebSearch", "WebFetch"}
	}
	req := agentd.Request{
		Prompt: prompt, Label: "mediahub", Model: model,
		// the stable prompt (changes only with 隐藏内容): rendered every request, not frozen into the session
		SystemPrompt: map[string]any{"type": "custom", "prompt": stablePrompt(a.Adult), "snapshot": false},
		Tools:        webTools, // built-in tools: only web search / fetch
		AllowedTools: append([]string{toolPrefix + "*"}, webTools...),
		MCPServers:   map[string]agentd.MCPServer{"mediahub": {Type: "http", URL: s.MCPBase + token}},
		MaxTurns:     30, IncludePartialMessages: true, Resume: session,
	}
	req.Thinking = map[string]any{"type": "adaptive", "display": "summarized"}
	req.Effort = effort
	stream, err := s.agent.Query(ctx, req)
	if err != nil {
		var ae *agentd.Error
		if errors.As(err, &ae) && ae.Status == 0 && strings.HasPrefix(ae.Message, "agentd unreachable") && ctx.Err() == nil {
			err = fmt.Errorf("连不上 agentd（%s）", strings.TrimPrefix(ae.Message, "agentd unreachable: "))
		}
		fail(err)
		return
	}
	defer stream.Close()

	// a content block's step, by its index in the current API message (reset at each message_start)
	blockStep := map[int]*Step{}
	thinkStart := map[int]time.Time{}
	for {
		m, err := stream.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			fail(err)
			return
		}
		var sm sdkMessage
		if json.Unmarshal(m.Raw, &sm) != nil {
			continue
		}
		if sm.Type == "system" && sm.Model != "" {
			model = sm.Model
		}
		if sm.SessionID != "" {
			c.mu.Lock()
			changed := sm.SessionID != c.SessionID
			c.SessionID = sm.SessionID
			c.mu.Unlock()
			if changed {
				s.saveChat(c)
			}
		}
		if sm.Parent != nil && *sm.Parent != "" {
			continue
		}
		switch sm.Type {
		case "stream_event":
			e := sm.Event
			if e == nil {
				continue
			}
			switch e.Type {
			case "message_start":
				blockStep = map[int]*Step{}
				thinkStart = map[int]time.Time{}
			case "content_block_start":
				b := e.ContentBlock
				if b == nil {
					continue
				}
				switch b.Type {
				case "thinking":
					st := &Step{T: "think"}
					steps = append(steps, st)
					blockStep[e.Index] = st
					thinkStart[e.Index] = time.Now()
					ev(map[string]any{"type": "think_start"})
				case "text":
					// a text block right after another continues it (web search answers split at each citation)
					if n := len(steps); n > 0 && steps[n-1].T == "text" {
						blockStep[e.Index] = steps[n-1]
					} else {
						st := &Step{T: "text"}
						steps = append(steps, st)
						blockStep[e.Index] = st
						ev(map[string]any{"type": "text_start"})
					}
				case "tool_use", "server_tool_use":
					name := strings.TrimPrefix(b.Name, toolPrefix)
					st := &Step{T: "tool", ID: b.ID, Name: name, Label: stepLabel(name, nil)}
					steps = append(steps, st)
					blockStep[e.Index] = st
					ev(map[string]any{"type": "tool", "id": b.ID, "name": name, "label": st.Label})
				}
			case "content_block_delta":
				st := blockStep[e.Index]
				if e.Delta == nil || st == nil {
					continue
				}
				if e.Delta.Type == "thinking_delta" && st.T == "think" {
					st.V += e.Delta.Thinking
					ev(map[string]any{"type": "think", "delta": e.Delta.Thinking})
				} else if e.Delta.Type == "text_delta" && st.T == "text" {
					st.V += e.Delta.Text
					text.WriteString(e.Delta.Text)
					ev(map[string]any{"type": "text", "delta": e.Delta.Text})
					if strings.ContainsAny(e.Delta.Text, "\n`") {
						showCards()
					}
				}
			case "content_block_stop":
				if st := blockStep[e.Index]; st != nil && st.T == "think" {
					st.MS = time.Since(thinkStart[e.Index]).Milliseconds()
					ev(map[string]any{"type": "think_end", "ms": st.MS})
				}
			}
		case "assistant":
			// complete tool inputs: label them
			if sm.Message == nil {
				continue
			}
			var blocks []sdkBlock
			json.Unmarshal(sm.Message.Content, &blocks)
			for _, b := range blocks {
				if b.Type != "tool_use" {
					continue
				}
				name := strings.TrimPrefix(b.Name, toolPrefix)
				input := string(b.Input)
				if input == "" {
					input = "{}"
				}
				label := stepLabel(name, b.Input)
				st := findTool(b.ID)
				if st == nil {
					st = &Step{T: "tool", ID: b.ID, Name: name}
					steps = append(steps, st)
				}
				st.Label, st.Input = label, input
				ev(map[string]any{"type": "tool_input", "id": b.ID, "input": input, "label": label})
			}
		case "user":
			if sm.Message == nil {
				continue
			}
			var blocks []sdkBlock
			if json.Unmarshal(sm.Message.Content, &blocks) != nil {
				continue
			}
			for _, b := range blocks {
				if b.Type != "tool_result" {
					continue
				}
				ok := !b.IsError
				full := resultText(b.Content)
				out := full
				if r := []rune(out); len(r) > 3000 {
					out = string(r[:3000]) + "…"
				}
				st := findTool(b.ToolUseID)
				if st != nil {
					st.OK, st.Output = &ok, out
				}
				ev(map[string]any{"type": "tool_done", "id": b.ToolUseID, "ok": ok, "output": out})
				if st != nil {
					log().Info("ai tool", "chat", id, "tool", st.Name, "ok", ok, "len", len(full))
				}
			}
		case "result":
			if u := sm.Usage; u != nil {
				usage = Usage{Input: u.Input, Output: u.Output, CacheWrite: u.CacheWrite, CacheRead: u.CacheRead}
				if u.Server != nil {
					usage.Searches = u.Server.WebSearch
				}
			}
			sdkCost = sm.TotalCost
			if sm.Subtype != "success" || sm.IsError {
				detail := strings.Join(sm.Errors, "; ")
				if detail == "" && sm.Result != nil {
					detail = str(sm.Result)
				}
				switch {
				case sm.Subtype == "error_max_turns":
					detail = "步骤太多，没做完"
				case detail == "":
					detail = "模型调用失败（" + sm.Subtype + "）"
				}
				fail(errors.New(detail))
				return
			}
		}
	}
	if ctx.Err() != nil {
		fail(ctx.Err())
		return
	}
	yes := true
	for _, st := range steps {
		if st.T == "tool" && st.OK == nil {
			st.OK = &yes
		}
	}
	showCards()
	waited := make(chan struct{})
	go func() { lookups.Wait(); close(waited) }()
	select {
	case <-waited:
	case <-time.After(8 * time.Second):
	}
	finish("")
}

// finishTurn stores the answer (or the error with what was said so far) and sends done / error.
func (s *Service) finishTurn(c *Chat, run *Run, text string, steps []*Step, shown map[string]*Card, mu *sync.Mutex, errMsg, model string, u Usage, sdkCost *float64, t0 time.Time) {
	latency := time.Since(t0).Milliseconds()
	m := Message{Role: "assistant", TS: time.Now().UnixMilli(), Content: text, Error: errMsg, LatencyMS: latency, Steps: []Step{}, Usage: &u}
	for _, st := range steps {
		if st.T != "text" || st.V != "" {
			m.Steps = append(m.Steps, *st)
		}
	}
	mu.Lock()
	if len(shown) > 0 {
		m.Cards = map[string]*Card{}
		for k, v := range shown {
			m.Cards[k] = v
		}
	}
	mu.Unlock()
	if sdkCost != nil {
		v := round4(*sdkCost)
		m.CostUSD = &v
	} else if cost, ok := costOf(model, u); ok {
		v := round4(cost)
		m.CostUSD = &v
	}
	c.mu.Lock()
	m.ID = len(c.Msgs) + 1
	c.Msgs = append(c.Msgs, m)
	c.Updated = time.Now().UnixMilli()
	c.mu.Unlock()
	s.saveChat(c)
	if errMsg != "" {
		run.emit(map[string]any{"type": "error", "error": errMsg})
		return
	}
	cost := 0.0
	if m.CostUSD != nil {
		cost = *m.CostUSD
	}
	run.emit(map[string]any{"type": "done", "text": text, "cost": cost, "usage": u, "latencyMs": latency})
	log().Info("ai turn done", "chat", c.ID, "ms", latency, "steps", len(m.Steps), "model", model, "input", u.Input, "output", u.Output,
		"cacheWrite", u.CacheWrite, "cacheRead", u.CacheRead, "searches", u.Searches, "cost", cost)
}
