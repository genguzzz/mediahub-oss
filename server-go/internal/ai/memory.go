package ai

// The assistant's memory: lightweight, local, fast recall (no vector store).
//   profile  — core memory, always in the turn context: the owner's stable taste and rules (≤ 12 short items).
//   fact / event / watching / plan — archival memory: searched, never dumped. Each turn the entries most relevant
//              to the question are recalled into <recalled>; memory_search digs further.
// After Letta/MemGPT (core vs archival), mem0 (update instead of duplicating) and Claude's memory tool (check before
// writing, edit by id). Scoring: character-bigram overlap (works for Chinese without a tokenizer) + tag hits +
// recency + use. Stored in DATA_DIR/ai/memory.json (the Node server's file); an old notes.json becomes profile
// entries on first load.

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

var memoryKinds = []string{"profile", "fact", "event", "watching", "plan"}

const (
	maxMemories = 400
	maxProfile  = 12
)

// Memory is one entry; times are Unix milliseconds (as in the Node file).
type Memory struct {
	ID      int      `json:"id"`
	Kind    string   `json:"kind"`
	Text    string   `json:"text"`
	Tags    []string `json:"tags"`
	Created int64    `json:"created"`
	Updated int64    `json:"updated"`
	Used    int64    `json:"used"`
	Hits    int      `json:"hits"`
	By      string   `json:"by"` // ai | owner
}

func validKind(k string) bool {
	for _, x := range memoryKinds {
		if x == k {
			return true
		}
	}
	return false
}

type memStore struct {
	dir    string
	mu     sync.Mutex // the list and its file: writes are serialized
	list   []*Memory
	loaded bool
}

func (s *memStore) file() string { return filepath.Join(s.dir, "memory.json") }

// load reads the file once (caller holds mu).
func (s *memStore) load() error {
	if s.loaded {
		return nil
	}
	b, err := os.ReadFile(s.file())
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &s.list); err != nil {
			return fmt.Errorf("memory.json unreadable: %w", err)
		}
	case errors.Is(err, os.ErrNotExist):
		var old []struct {
			ID   int    `json:"id"`
			TS   int64  `json:"ts"`
			Text string `json:"text"`
			By   string `json:"by"`
		}
		if b, err := os.ReadFile(filepath.Join(s.dir, "notes.json")); err == nil {
			json.Unmarshal(b, &old)
		}
		for _, n := range old {
			s.list = append(s.list, &Memory{ID: n.ID, Kind: "profile", Text: n.Text, Tags: []string{}, Created: n.TS, Updated: n.TS, By: n.By})
		}
		if len(old) > 0 {
			log().Info("notes migrated to memory", "n", len(old))
			if err := s.write(); err != nil {
				return err
			}
		}
	default:
		return err
	}
	for _, m := range s.list {
		if m.Tags == nil {
			m.Tags = []string{}
		}
	}
	s.loaded = true
	return nil
}

// write saves the list atomically (caller holds mu).
func (s *memStore) write() error {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return err
	}
	list := s.list
	if list == nil {
		list = []*Memory{}
	}
	data, _ := json.MarshalIndent(list, "", " ")
	tmp := fmt.Sprintf("%s.%d.tmp", s.file(), os.Getpid())
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.file()); err != nil {
		return err
	}
	return nil
}

func (s *memStore) persist() {
	if err := s.write(); err != nil {
		log().Error("memory save failed", "err", err)
	}
}

// ---------- scoring ----------

var latinWord = regexp.MustCompile(`^[a-z0-9]+$`)

func grams(s string) map[string]bool {
	s = strings.ToLower(norm.NFKC.String(s))
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) }) {
		if latinWord.MatchString(w) {
			out[w] = true // latin words whole
		} else {
			rs := []rune(w)
			for i := 0; i+1 < len(rs); i++ {
				out[string(rs[i:i+2])] = true // CJK: bigrams
			}
		}
		if len([]rune(w)) == 1 {
			out[w] = true
		}
	}
	return out
}

func overlap(q, d map[string]bool) float64 {
	if len(q) == 0 || len(d) == 0 {
		return 0
	}
	n := 0
	for g := range q {
		if d[g] {
			n++
		}
	}
	return float64(n) / math.Sqrt(float64(len(q)*len(d)))
}

func similar(a, b string) float64 { return overlap(grams(a), grams(b)) }

// rel (text overlap + tag hit) decides whether a memory matches; recency and use only order the matches — they
// must not lift an unrelated memory over the threshold.
func score(m *Memory, q map[string]bool, qText string, now int64) (rel, rank float64) {
	rel = overlap(q, grams(m.Text+" "+strings.Join(m.Tags, " ")))
	low := strings.ToLower(norm.NFKC.String(qText))
	for _, t := range m.Tags {
		if t != "" && strings.Contains(low, strings.ToLower(norm.NFKC.String(t))) {
			rel += 0.35
			break
		}
	}
	age := float64(now-m.Updated) / 86400_000
	rank = rel + 0.15*math.Exp(-age/60) + math.Min(0.1, float64(m.Hits)*0.01)
	return
}

// ---------- API used by the chat, the tools and /v1/ai/notes ----------

func (s *memStore) profile() ([]Memory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	var out []Memory
	for _, m := range s.list {
		if m.Kind == "profile" {
			out = append(out, *m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// recall: the archival memories most relevant to a question (for the turn's context); their use is counted.
func (s *memStore) recall(query string, n int) ([]Memory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	q := grams(query)
	now := time.Now().UnixMilli()
	type hit struct {
		m    *Memory
		rank float64
	}
	var ranked []hit
	for _, m := range s.list {
		if m.Kind == "profile" {
			continue
		}
		if rel, rank := score(m, q, query, now); rel > 0.15 {
			ranked = append(ranked, hit{m, rank})
		}
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].rank > ranked[j].rank })
	if len(ranked) > n {
		ranked = ranked[:n]
	}
	out := make([]Memory, 0, len(ranked))
	for _, h := range ranked {
		h.m.Hits++
		h.m.Used = now
		out = append(out, *h.m)
	}
	if len(ranked) > 0 {
		s.persist()
	}
	return out, nil
}

type scored struct {
	Memory
	Score float64
}

func (s *memStore) search(query, kind string, limit int) ([]scored, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	q := grams(query)
	now := time.Now().UnixMilli()
	var out []scored
	for _, m := range s.list {
		if kind != "" && m.Kind != kind {
			continue
		}
		rel, rank := score(m, q, query, now)
		if strings.TrimSpace(query) != "" && rel <= 0.1 {
			continue
		}
		out = append(out, scored{*m, math.Round(rank*100) / 100})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Updated > out[j].Updated
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// save adds a memory; a near-duplicate of the same kind (or `replaces`) is updated instead. action: added | updated.
func (s *memStore) save(text, kind string, tags []string, replaces int, by string) (*Memory, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, "", err
	}
	text = strings.TrimSpace(text)
	if r := []rune(text); len(r) > 300 {
		text = string(r[:300])
	}
	clean := []string{}
	seen := map[string]bool{}
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t != "" && !seen[t] && len(clean) < 6 {
			seen[t] = true
			clean = append(clean, t)
		}
	}
	now := time.Now().UnixMilli()
	var hit *Memory
	if replaces > 0 {
		for _, m := range s.list {
			if m.ID == replaces {
				hit = m
			}
		}
	}
	if hit == nil {
		for _, m := range s.list {
			if m.Kind == kind && similar(m.Text, text) >= 0.72 {
				hit = m
				break
			}
		}
	}
	if hit != nil {
		hit.Text, hit.Kind, hit.Updated, hit.By = text, kind, now, by
		if len(clean) > 0 {
			hit.Tags = clean
		}
		s.persist()
		c := *hit
		return &c, "updated", nil
	}
	if kind == "profile" {
		n := 0
		for _, m := range s.list {
			if m.Kind == "profile" {
				n++
			}
		}
		if n >= maxProfile {
			return nil, "", fmt.Errorf("核心画像已有 %d 条：合并或用 replaces 替换一条，或存成 fact", maxProfile)
		}
	}
	id := 0
	for _, m := range s.list {
		id = max(id, m.ID)
	}
	m := &Memory{ID: id + 1, Kind: kind, Text: text, Tags: clean, Created: now, Updated: now, By: by}
	s.list = append(s.list, m)
	// over the cap: drop the least useful archival memories (never recalled, then oldest)
	if len(s.list) > maxMemories {
		var arch []*Memory
		for _, x := range s.list {
			if x.Kind != "profile" {
				arch = append(arch, x)
			}
		}
		sort.SliceStable(arch, func(i, j int) bool {
			if arch[i].Hits != arch[j].Hits {
				return arch[i].Hits < arch[j].Hits
			}
			return arch[i].Updated < arch[j].Updated
		})
		drop := map[int]bool{}
		for _, x := range arch[:min(len(arch), len(s.list)-maxMemories)] {
			drop[x.ID] = true
		}
		kept := s.list[:0]
		for _, x := range s.list {
			if !drop[x.ID] {
				kept = append(kept, x)
			}
		}
		s.list = kept
	}
	s.persist()
	c := *m
	return &c, "added", nil
}

func (s *memStore) forget(id int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return false, err
	}
	for i, m := range s.list {
		if m.ID == id {
			s.list = append(s.list[:i], s.list[i+1:]...)
			s.persist()
			return true, nil
		}
	}
	return false, nil
}

// all: every memory, profile first, then newest first.
func (s *memStore) all() ([]Memory, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	out := make([]Memory, 0, len(s.list))
	for _, m := range s.list {
		out = append(out, *m)
	}
	sort.SliceStable(out, func(i, j int) bool {
		pi, pj := out[i].Kind == "profile", out[j].Kind == "profile"
		if pi != pj {
			return pi
		}
		return out[i].Updated > out[j].Updated
	})
	return out, nil
}

// memLine is a memory as the turn context shows it.
func memLine(m Memory) string {
	s := fmt.Sprintf("[%d", m.ID)
	if m.Kind != "profile" {
		s += " " + m.Kind
	}
	s += "] " + m.Text
	if len(m.Tags) > 0 {
		s += "  #" + strings.Join(m.Tags, " #")
	}
	return s
}
