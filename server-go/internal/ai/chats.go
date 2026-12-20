package ai

// Chats: DATA_DIR/ai/chats/<id>.json, the Node server's files (messages for the app, the Agent SDK session id —
// the session itself is the SDK's transcript in agentd's home for this tenant —, the chat's resource refs and
// cards). All chats are loaded at start; a chat's file is rewritten after each change.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Step is one part of an answer: text, thinking, or a tool call.
type Step struct {
	T      string `json:"t"` // text | think | tool
	V      string `json:"v,omitempty"`
	MS     int64  `json:"ms,omitempty"`
	ID     string `json:"id,omitempty"`
	Name   string `json:"name,omitempty"`
	Label  string `json:"label,omitempty"`
	Input  string `json:"input"`
	OK     *bool  `json:"ok"`
	Output string `json:"output,omitempty"`
}

// MarshalJSON writes each kind with exactly its fields ({t,v}, {t,v,ms?}, {t,id,name,label,input,ok,output?}).
func (s Step) MarshalJSON() ([]byte, error) {
	switch s.T {
	case "tool":
		m := map[string]any{"t": "tool", "id": s.ID, "name": s.Name, "label": s.Label, "input": s.Input, "ok": s.OK}
		if s.Output != "" {
			m["output"] = s.Output
		}
		return json.Marshal(m)
	case "think":
		m := map[string]any{"t": "think", "v": s.V}
		if s.MS > 0 {
			m["ms"] = s.MS
		}
		return json.Marshal(m)
	}
	return json.Marshal(map[string]any{"t": s.T, "v": s.V})
}

// Message is a stored message (the app's StoredMsg).
type Message struct {
	ID        int              `json:"id"`
	TS        int64            `json:"ts"`
	Role      string           `json:"role"` // user | assistant
	Content   string           `json:"content"`
	Steps     []Step           `json:"steps"`
	LatencyMS int64            `json:"latencyMs,omitempty"`
	Error     string           `json:"error,omitempty"`
	CostUSD   *float64         `json:"costUsd,omitempty"`
	Usage     *Usage           `json:"usage,omitempty"`
	Cards     map[string]*Card `json:"cards,omitempty"`
}

// Resource is a download find_resources listed in this chat, by ref ("r1"…); ingest_resource takes the ref.
type Resource struct {
	Title     string `json:"title"`
	Magnet    string `json:"magnet"`
	Size      any    `json:"size"`
	Seeders   any    `json:"seeders"`
	Source    any    `json:"source"`
	Kind      string `json:"kind"`
	Media     any    `json:"media"`
	Season    any    `json:"season"`
	AdultKind string `json:"adultKind,omitempty"`
}

// Chat is one conversation. mu guards Refs and Cards, which a turn's tools change concurrently.
type Chat struct {
	mu        sync.Mutex
	ID        int                  `json:"id"`
	Created   int64                `json:"created"`
	Updated   int64                `json:"updated"`
	Title     string               `json:"title"`
	Msgs      []Message            `json:"msgs"`
	SessionID string               `json:"sessionId,omitempty"` // the Agent SDK session, resumed each turn
	History   json.RawMessage      `json:"history,omitempty"`   // pre-SDK model history, unused now
	Refs      map[string]*Resource `json:"refs"`
	Cards     CardStore            `json:"cards"`
}

func (s *Service) chatDir() string { return filepath.Join(s.dir, "chats") }

var chatFileRe = regexp.MustCompile(`^\d+\.json$`)

func (s *Service) loadChats() {
	if err := os.MkdirAll(s.chatDir(), 0o755); err != nil {
		log().Error("chat dir", "err", err)
		return
	}
	ents, err := os.ReadDir(s.chatDir())
	if err != nil {
		log().Error("chat dir unreadable", "err", err)
		return
	}
	for _, e := range ents {
		if !chatFileRe.MatchString(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.chatDir(), e.Name()))
		c := &Chat{}
		if err == nil {
			err = json.Unmarshal(b, c)
		}
		if err != nil {
			log().Warn("chat file unreadable", "file", e.Name(), "err", err)
			continue
		}
		if c.Refs == nil {
			c.Refs = map[string]*Resource{}
		}
		s.chats[c.ID] = c
		s.chatSeq = max(s.chatSeq, c.ID)
	}
	if b, err := os.ReadFile(s.seqFile()); err == nil {
		n, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil {
			log().Warn("chat_seq unreadable", "err", err)
		}
		s.chatSeq = max(s.chatSeq, n)
	} else if !os.IsNotExist(err) {
		log().Warn("chat_seq unreadable", "err", err)
	}
}

func (s *Service) seqFile() string { return filepath.Join(s.dir, "chat_seq") }

// nextChatID hands out a new chat id and stores the counter (caller holds s.mu).
func (s *Service) nextChatID() int {
	s.chatSeq++
	if err := os.WriteFile(s.seqFile(), []byte(strconv.Itoa(s.chatSeq)), 0o644); err != nil {
		log().Error("chat_seq save failed", "err", err)
	}
	return s.chatSeq
}

// saveChat writes a chat's file; a chat deleted meanwhile is not written back.
func (s *Service) saveChat(c *Chat) {
	s.mu.Lock()
	live := s.chats[c.ID] == c
	s.mu.Unlock()
	if !live {
		return
	}
	c.mu.Lock()
	data, err := json.Marshal(c)
	c.mu.Unlock()
	if err == nil {
		p := filepath.Join(s.chatDir(), fmt.Sprintf("%d.json", c.ID))
		tmp := p + ".tmp"
		if err = os.WriteFile(tmp, data, 0o644); err == nil {
			err = os.Rename(tmp, p)
		}
	}
	if err != nil {
		log().Error("chat save failed", "id", c.ID, "err", err)
	}
}

func round4(f float64) float64 { return math.Round(f*10000) / 10000 }

func (s *Service) sortedChats() []*Chat {
	s.mu.Lock()
	list := make([]*Chat, 0, len(s.chats))
	for _, c := range s.chats {
		list = append(list, c)
	}
	s.mu.Unlock()
	at := make(map[*Chat]int64, len(list))
	for _, c := range list {
		c.mu.Lock()
		at[c] = c.Updated
		c.mu.Unlock()
	}
	sort.SliceStable(list, func(i, j int) bool { return at[list[i]] > at[list[j]] })
	return list
}

func (s *Service) listChats() []map[string]any {
	out := []map[string]any{}
	for _, c := range s.sortedChats() {
		if len(out) >= 200 {
			break
		}
		running := s.running(c.ID) != nil
		c.mu.Lock()
		cost := 0.0
		for _, m := range c.Msgs {
			if m.CostUSD != nil {
				cost += *m.CostUSD
			}
		}
		row := map[string]any{"id": c.ID, "title": c.Title, "updated": c.Updated, "costUsd": round4(cost), "running": running}
		c.mu.Unlock()
		out = append(out, row)
	}
	return out
}

func (s *Service) chat(id int) *Chat {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chats[id]
}

func (s *Service) getChat(id int) map[string]any {
	c := s.chat(id)
	if c == nil {
		return nil
	}
	running := s.running(id) != nil
	c.mu.Lock()
	defer c.mu.Unlock()
	// a copy: a retry truncates c.Msgs and appends over the same array while the answer is still being encoded
	msgs := append([]Message{}, c.Msgs...)
	return map[string]any{"id": c.ID, "title": c.Title, "running": running,
		"interrupted": !running && len(msgs) > 0 && msgs[len(msgs)-1].Role == "user", "messages": msgs}
}

func (s *Service) removeChat(id int) {
	s.stop(id)
	s.mu.Lock()
	delete(s.chats, id)
	s.mu.Unlock()
	if err := os.Remove(filepath.Join(s.chatDir(), fmt.Sprintf("%d.json", id))); err != nil && !os.IsNotExist(err) {
		log().Error("chat delete failed", "id", id, "err", err)
	}
}

// ---------- past conversations, for the assistant's list_chats / read_chat ----------

var (
	mediaBlockRe = regexp.MustCompile("```media\\s*([\\s\\S]*?)```")
	cardsTextRe  = regexp.MustCompile("```cards\\s*([\\s\\S]*?)```")
)

// Poster-card blocks become their works in order ("[卡片：1.《无双》(movie 531384) 2.…]"), so "上次推荐的第一部" resolves.
func cardsText(js string) string {
	var list []raw
	if json.Unmarshal([]byte(js), &list) != nil {
		return "[卡片]"
	}
	var parts []string
	for i, w := range list {
		parts = append(parts, fmt.Sprintf("%d.《%s》(%s %s %s)", i+1, str(w["title"]), str(w["year"]), str(w["type"]), str(w["tmdbid"])))
	}
	return "[卡片：" + strings.Join(parts, " ") + "]"
}

// plain is a message as text (caller holds the chat's lock).
func plain(m Message) string {
	t := m.Content
	if t == "" {
		var parts []string
		for _, s := range m.Steps {
			if s.T == "text" {
				parts = append(parts, s.V)
			}
		}
		t = strings.Join(parts, "\n")
	}
	t = mediaBlockRe.ReplaceAllStringFunc(t, func(b string) string { return cardsText(mediaBlockRe.FindStringSubmatch(b)[1]) })
	return cardsTextRe.ReplaceAllStringFunc(t, func(b string) string {
		var parts []string
		for i, r := range refsIn(b) {
			title := ""
			if c := m.Cards[r]; c != nil && c.Title != "" {
				title = "《" + c.Title + "》"
			}
			parts = append(parts, fmt.Sprintf("%d.%s(%s)", i+1, title, r))
		}
		return "[卡片：" + strings.Join(parts, " ") + "]"
	})
}

func isoMinute(ms int64) string { return time.UnixMilli(ms).UTC().Format("2006-01-02T15:04") }

var wordSplit = regexp.MustCompile(`[\s,，、]+`)

// searchChats: any of the query's words matches titles and Q&A; no hit → the recent chats, marked, so the model has
// something to go on instead of an empty list. The current chat is listed, marked.
func (s *Service) searchChats(query string, limit, current int) any {
	var words []string
	for _, w := range wordSplit.Split(strings.ToLower(query), -1) {
		if w != "" {
			words = append(words, w)
		}
	}
	row := func(c *Chat, hit string) map[string]any {
		q := 0
		for _, m := range c.Msgs {
			if m.Role == "user" {
				q++
			}
		}
		r := map[string]any{"id": c.ID, "title": c.Title, "updated": isoMinute(c.Updated), "questions": q}
		if c.ID == current {
			r["current"] = true
		}
		if hit != "" {
			r["hit"] = hit
		}
		return r
	}
	list := s.sortedChats()
	out := []map[string]any{}
	for _, c := range list {
		if len(out) >= limit {
			break
		}
		c.mu.Lock()
		if len(words) == 0 {
			out = append(out, row(c, ""))
			c.mu.Unlock()
			continue
		}
		found := false
		title := strings.ToLower(c.Title)
		for _, w := range words {
			if strings.Contains(title, w) {
				found = true
			}
		}
		hit := ""
		for _, m := range c.Msgs {
			t := plain(m)
			low := strings.ToLower(t)
			for _, w := range words {
				i := strings.Index(low, w)
				if i < 0 {
					continue
				}
				// the snippet is taken in characters around the hit
				rs := []rune(t)
				at := len([]rune(low[:i]))
				from, to := max(0, at-40), min(len(rs), at+80)
				who := "答"
				if m.Role == "user" {
					who = "问"
				}
				hit = who + "：…" + strings.Join(strings.Fields(string(rs[from:to])), " ") + "…"
				found = true
				break
			}
			if hit != "" {
				break
			}
		}
		if found {
			out = append(out, row(c, hit))
		}
		c.mu.Unlock()
	}
	if len(out) > 0 || len(words) == 0 {
		return out
	}
	recent := []map[string]any{}
	for _, c := range list[:min(len(list), limit, 8)] {
		c.mu.Lock()
		recent = append(recent, row(c, ""))
		c.mu.Unlock()
	}
	return map[string]any{"noMatch": "对话里没有「" + query + "」。最近的对话：", "recent": recent}
}

func (s *Service) readChat(id, maxChars int) (any, error) {
	c := s.chat(id)
	if c == nil {
		return nil, &toolError{fmt.Sprintf("没有对话 %d", id)}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var parts []string
	for _, m := range c.Msgs {
		who := "助手"
		if m.Role == "user" {
			who = "主人"
		}
		parts = append(parts, who+"："+plain(m))
	}
	text := strings.Join(parts, "\n\n")
	if rs := []rune(text); len(rs) > maxChars {
		text = "…（前面略）\n" + string(rs[len(rs)-maxChars:])
	}
	return map[string]any{"id": c.ID, "title": c.Title, "updated": isoMinute(c.Updated), "text": text}, nil
}

type recentChat struct {
	ID      int
	Title   string
	Updated string
}

// recentTitles: the last few conversations (titles only), so the assistant knows what was talked about lately.
func (s *Service) recentTitles(except, n int) []recentChat {
	var out []recentChat
	for _, c := range s.sortedChats() {
		if len(out) >= n {
			break
		}
		if c.ID == except {
			continue
		}
		c.mu.Lock()
		out = append(out, recentChat{c.ID, c.Title, time.UnixMilli(c.Updated).UTC().Format("2006-01-02")})
		c.mu.Unlock()
	}
	return out
}
