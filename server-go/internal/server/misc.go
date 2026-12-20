package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// Misc routes: usage events, play stats, uploaded logs, feedback, cache control and the remote app config,
// dependency status, and the phase-2 stubs (AI, UGC, Douban). Files under DATA_DIR keep the Node server's layout
// (server/src/server.ts), so existing data carries over.
func (s *S) registerMisc(mux *http.ServeMux) {
	// ---------- cache control + remote config (cacheControl.ts / appConfig.ts) ----------
	mux.HandleFunc("POST /v1/cache/clear", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return cache.ClearAll("app"), nil }))
	mux.HandleFunc("GET /admin/cache", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return cache.Status(), nil }))
	mux.HandleFunc("POST /admin/cache", j(s.adminCache))
	mux.HandleFunc("GET /v1/config", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return cache.View(), nil }))
	mux.HandleFunc("GET /admin/config", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return cache.View(), nil }))
	mux.HandleFunc("PUT /admin/config", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Set   map[string]any `json:"set"`
			Unset []string       `json:"unset"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if b.Set == nil {
			b.Set = map[string]any{}
		}
		v, err := cache.Update(b.Set, b.Unset)
		if err != nil {
			var pe *fs.PathError
			if errors.As(err, &pe) {
				return nil, err
			}
			return nil, httpx.Errf(400, "%s", err.Error())
		}
		return v, nil
	}))

	mux.HandleFunc("GET /admin/emby/events", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.Emby.StatusCopy(), nil }))
	mux.HandleFunc("GET /admin/egress", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		fl := "unset"
		if s.Cfg.FlareSolverrURL != "" {
			fl = "set"
		}
		return map[string]any{"sources": egress.Summary(), "flaresolverr": fl}, nil
	}))
	mux.HandleFunc("GET /v1/system/status", j(s.systemStatus))

	// ---------- usage events ----------
	mux.HandleFunc("POST /v1/events", j(s.postEvents))
	mux.HandleFunc("GET /admin/events", j(s.adminEvents))
	mux.HandleFunc("GET /admin/playstats", j(s.playStats))

	// ---------- uploaded app logs ----------
	mux.HandleFunc("GET /admin/logs", j(s.adminLogs))
	mux.HandleFunc("GET /admin/logs/{id}", j(s.adminLog))
	mux.HandleFunc("POST /v1/logs", j(s.postLog))

	// ---------- feedback ----------
	mux.HandleFunc("POST /v1/feedback", j(s.postFeedback))
	mux.HandleFunc("GET /v1/feedback", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		st, err := oneOf(httpx.Query(r), "status", "all", "open", "done", "all")
		if err != nil {
			return nil, err
		}
		items := []map[string]any{}
		for _, f := range s.listFeedback() {
			if st == "all" || f["status"] == st {
				items = append(items, f)
			}
		}
		if len(items) > 200 {
			items = items[:200]
		}
		return map[string]any{"items": items}, nil
	}))
	mux.HandleFunc("POST /v1/feedback/{id}", j(s.updateFeedback))
	mux.HandleFunc("GET /admin/feedback", j(s.adminFeedback))

	// ---------- phase 2 ----------
	// The app reads /v1/ai/settings for Settings → AI 助手: answer "not configured" so it shows AI as unavailable.
	aiOff := func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]any{"configured": false, "apiKey": "", "apiKeyFrom": nil, "baseUrl": "", "baseUrlFrom": nil, "proxy": nil}, nil
	}
	mux.HandleFunc("GET /v1/ai/settings", j(aiOff))
	mux.HandleFunc("GET /admin/ai/settings", j(aiOff))
	for _, p := range []string{"PUT /v1/ai/settings", "PUT /admin/ai/settings", "GET /v1/ai/options", "POST /v1/ai/chat", "GET /v1/ai/chats",
		"GET /v1/ai/chats/{id}", "DELETE /v1/ai/chats/{id}", "GET /v1/ai/chats/{id}/stream", "POST /v1/ai/chats/{id}/stop",
		"GET /v1/ai/notes", "POST /v1/ai/notes", "DELETE /v1/ai/notes/{id}", "POST /v1/ai/phone/{rid}"} {
		mux.HandleFunc(p, notYet("AI 助手"))
	}
	for _, p := range []string{"search", "comments", "transcript", "creators", "live", "uploads"} {
		mux.HandleFunc("GET /v1/ugc/"+p, notYet("视频站搜索"))
	}
	mux.HandleFunc("GET /v1/douban/related", notYet("豆瓣相关推荐"))
}

func (s *S) adminCache(w http.ResponseWriter, r *http.Request) (any, error) {
	var b map[string]json.RawMessage
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	clear := false
	if raw, ok := b["clear"]; ok {
		if json.Unmarshal(raw, &clear) != nil {
			return nil, httpx.BadRequest("")
		}
	}
	if raw, ok := b["maxAge"]; ok {
		var v *float64
		if json.Unmarshal(raw, &v) != nil || v != nil && (*v != math.Trunc(*v) || *v < 0 || *v > 30*86400) {
			return nil, httpx.BadRequest("")
		}
		// the freshness cap is the remote config key cacheMaxAgeSec
		var err error
		if v != nil && *v > 0 {
			_, err = cache.Update(map[string]any{"cacheMaxAgeSec": *v}, nil)
		} else {
			_, err = cache.Update(map[string]any{}, []string{"cacheMaxAgeSec"})
		}
		if err != nil {
			return nil, err
		}
	}
	if clear {
		return cache.ClearAll("admin"), nil
	}
	return cache.Status(), nil
}

// ---------- dependency status ----------

type depStatus struct {
	Name  string `json:"name"`
	OK    bool   `json:"ok"`
	MS    *int64 `json:"ms"`
	Error string `json:"error,omitempty"`
}

// systemStatus checks every outside service in parallel (5 s each) for the web UI's health page.
func (s *S) systemStatus(w http.ResponseWriter, r *http.Request) (any, error) {
	type check struct {
		name       string
		configured bool
		keys       string // the env keys that configure it (shown when it is not configured)
		run        func(ctx context.Context) error
	}
	cfg := s.Cfg
	checks := []check{
		{"Emby", s.Emby.Configured(), "EMBY_URL + EMBY_API_KEY", func(ctx context.Context) error {
			return httpx.GetJSON(ctx, strings.TrimRight(cfg.EmbyURL, "/")+"/emby/System/Info/Public", nil, 5*time.Second, nil)
		}},
		{"OpenList", s.OL.Configured(), "OPENLIST_URL + OPENLIST_PASS", func(ctx context.Context) error { _, err := s.OL.List(ctx, "/", false); return err }},
		{"115", s.C115.Configured(), "COOKIE_115", func(ctx context.Context) error { _, err := s.C115.Space(ctx); return err }},
		{"qBittorrent", s.QB.Configured(), "QB_URL（+ QB_USER / QB_PASS）", func(ctx context.Context) error {
			var v map[string]any
			return s.QB.Get(ctx, "/api/v2/transfer/info", url.Values{}, &v)
		}},
		{"Prowlarr", s.Prow.Configured(), "PROWLARR_URL + PROWLARR_API_KEY", func(ctx context.Context) error {
			_, err := s.Prow.Call(ctx, "GET", "/api/v1/system/status", nil, 5*time.Second, nil)
			return err
		}},
		{"TMDb", s.TMDb.Configured(), "TMDB_API_KEY", func(ctx context.Context) error {
			var v map[string]any
			return s.TMDb.Get(ctx, "/configuration", nil, &v)
		}},
		{"FlareSolverr", cfg.FlareSolverrURL != "", "FLARESOLVERR_URL", func(ctx context.Context) error {
			base := strings.TrimSuffix(strings.TrimRight(cfg.FlareSolverrURL, "/"), "/v1")
			var v map[string]any
			return httpx.GetJSON(ctx, base+"/", nil, 5*time.Second, &v)
		}},
		{"通知（Telegram）", s.Notify.Configured(), "NOTIFY_TELEGRAM_TOKEN + NOTIFY_TELEGRAM_CHAT", s.Notify.Check},
	}
	deps := make([]depStatus, len(checks))
	var wg sync.WaitGroup
	for k, c := range checks {
		if !c.configured {
			deps[k] = depStatus{Name: c.name, Error: "未配置：设置 " + c.keys}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
			defer cancel()
			t0 := time.Now()
			err := c.run(ctx)
			ms := time.Since(t0).Milliseconds()
			d := depStatus{Name: c.name, OK: err == nil, MS: &ms}
			if err != nil {
				d.Error = err.Error()
				if ctx.Err() != nil {
					d.Error = "5 秒内没有响应"
				}
				slog.Warn("dependency check failed", "mod", "status", "dep", c.name, "err", d.Error)
			}
			deps[k] = d
		}()
	}
	wg.Wait()
	missing := cfg.Missing()
	if missing == nil {
		missing = []string{}
	}
	return map[string]any{"version": "go-1", "missing": missing, "deps": deps}, nil
}

// ---------- events ----------

func today() string { return time.Now().UTC().Format("2006-01-02") }

func (s *S) eventsFile(day string) string {
	return filepath.Join(s.Cfg.DataDir, "events", day+".jsonl")
}

type eventIn struct {
	E string          `json:"e"`
	T string          `json:"t"`
	S string          `json:"s"`
	P json.RawMessage `json:"p,omitempty"`
	V string          `json:"v"`
}

func (s *S) postEvents(w http.ResponseWriter, r *http.Request) (any, error) {
	var b struct {
		Events *[]eventIn `json:"events"`
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	if b.Events == nil || len(*b.Events) > 500 {
		return nil, httpx.BadRequest("")
	}
	evs := *b.Events
	if len(evs) == 0 {
		return map[string]any{"ok": true}, nil
	}
	v := r.Header.Get("x-app-version")
	if len(v) > 60 {
		v = v[:60]
	}
	var buf bytes.Buffer
	for _, ev := range evs {
		if runeLen(ev.E) > 80 || runeLen(ev.T) > 40 || runeLen(ev.S) > 20 {
			return nil, httpx.BadRequest("")
		}
		if len(ev.P) > 0 && string(ev.P) != "null" {
			var p map[string]any
			if json.Unmarshal(ev.P, &p) != nil || p == nil {
				return nil, httpx.BadRequest("")
			}
			for k, x := range p {
				if runeLen(k) > 40 {
					return nil, httpx.BadRequest("")
				}
				switch y := x.(type) {
				case nil, bool, float64:
				case string:
					if runeLen(y) > 200 {
						return nil, httpx.BadRequest("")
					}
				default:
					return nil, httpx.BadRequest("")
				}
			}
		} else {
			ev.P = nil
		}
		ev.V = v
		line, _ := json.Marshal(ev)
		buf.Write(line)
		buf.WriteByte('\n')
	}
	dir := filepath.Join(s.Cfg.DataDir, "events")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.eventsFile(today()), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Write(buf.Bytes()); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

type event struct {
	E string         `json:"e"`
	T string         `json:"t"`
	V string         `json:"v"`
	P map[string]any `json:"p"`
}

// readEvents decodes one day's events (raw keeps every field for answers that echo them).
func (s *S) readEvents(day string) ([]event, []map[string]any) {
	data, err := os.ReadFile(s.eventsFile(day))
	if err != nil {
		return nil, nil
	}
	var evs []event
	var raws []map[string]any
	for _, l := range strings.Split(string(data), "\n") {
		if l == "" {
			continue
		}
		var e event
		var raw map[string]any
		if json.Unmarshal([]byte(l), &e) != nil || json.Unmarshal([]byte(l), &raw) != nil {
			continue
		}
		evs = append(evs, e)
		raws = append(raws, raw)
	}
	return evs, raws
}

var dayRx = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// A day's events: counts per name, failures, and the latest few (optionally of one name).
func (s *S) adminEvents(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	day := q.Str("day", today())
	if !dayRx.MatchString(day) {
		return nil, httpx.BadRequest("")
	}
	name := q.Get("name")
	evs, raws := s.readEvents(day)
	counts := map[string]map[string]int{}
	latest := []map[string]any{}
	for k, ev := range evs {
		c := counts[ev.E]
		if c == nil {
			c = map[string]int{"n": 0, "failed": 0}
			counts[ev.E] = c
		}
		c["n"]++
		if v, ok := ev.P["ok"]; ok && v == false {
			c["failed"]++
		}
		if name == "" || ev.E == name {
			latest = append(latest, raws[k])
		}
	}
	if len(latest) > 40 {
		latest = latest[len(latest)-40:]
	}
	return map[string]any{"day": day, "total": len(evs), "counts": counts, "latest": latest}, nil
}

type hopStat struct {
	P50 *float64 `json:"p50"`
	P90 *float64 `json:"p90"`
	N   int      `json:"n"`
}

func pct(xs []float64, p float64) *float64 {
	if len(xs) == 0 {
		return nil
	}
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	i := min(len(s)-1, int(math.Floor(p/100*float64(len(s)))))
	v := s[i]
	return &v
}

var playHops = []string{"item", "info", "subs", "plan", "n_sourceOpened", "n_containerOpened", "n_streamsProbed", "n_routed", "n_ready",
	"n_presenting", "frame", "sourceOpen", "firstData", "connect", "openInput", "findStreamInfo", "demuxTotal"}

func summarizePlays(list []event) map[string]any {
	hops := map[string]hopStat{}
	for _, h := range playHops {
		var xs []float64
		for _, e := range list {
			if f, ok := e.P[h].(float64); ok {
				xs = append(xs, f)
			}
		}
		if len(xs) > 0 {
			hops[h] = hopStat{pct(xs, 50), pct(xs, 90), len(xs)}
		}
	}
	return map[string]any{"plays": len(list), "hops": hops}
}

// Playback speed over the last `days` days, from play_timeline events (app lib/playStats.ts).
func (s *S) playStats(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	days, err := q.Int("days", 7, 1, 60)
	if err != nil {
		return nil, err
	}
	version := q.Get("version")
	if runeLen(version) > 60 {
		return nil, httpx.BadRequest("")
	}
	var mine []event
	for i := 0; i < days; i++ {
		day := time.Now().UTC().Add(-time.Duration(i) * 24 * time.Hour).Format("2006-01-02")
		evs, _ := s.readEvents(day)
		for _, e := range evs {
			if version == "" || strings.Contains(e.V, version) {
				mine = append(mine, e)
			}
		}
	}
	var plays []event
	for _, e := range mine {
		if e.E == "play_timeline" && e.P != nil && !truthy(e.P["failed"]) {
			plays = append(plays, e)
		}
	}
	split := func(key func(e event) string) map[string]any {
		groups := map[string][]event{}
		for _, e := range plays {
			k := key(e)
			groups[k] = append(groups[k], e)
		}
		out := map[string]any{}
		for k, list := range groups {
			hops := summarizePlays(list)["hops"].(map[string]hopStat)
			row := map[string]any{"plays": len(list), "frame": nil, "findStreamInfo": nil}
			if h, ok := hops["frame"]; ok {
				row["frame"] = h
			}
			if h, ok := hops["findStreamInfo"]; ok {
				row["findStreamInfo"] = h
			}
			out[k] = row
		}
		return out
	}
	field := func(name string) func(e event) string {
		return func(e event) string {
			v, ok := e.P[name]
			if !ok || v == nil {
				return "?"
			}
			return jsString(v)
		}
	}
	var seeks, legacyMs []float64
	stalls, legacyN := 0, 0
	failed := []map[string]any{}
	for _, e := range mine {
		switch e.E {
		case "play_seek":
			if f, ok := jsNumber(e.P["ms"]); ok {
				seeks = append(seeks, f)
			}
		case "play_stall":
			stalls++
		case "play_timeline":
			if e.P != nil && truthy(e.P["failed"]) {
				failed = append(failed, map[string]any{"t": e.T, "err": e.P["err"]})
			}
		case "play_start":
			legacyN++
			if f, ok := jsNumber(e.P["ms"]); ok {
				legacyMs = append(legacyMs, f)
			}
		}
	}
	if len(failed) > 10 {
		failed = failed[len(failed)-10:]
	}
	frameOf := func(e event) float64 {
		v, ok := e.P["frame"]
		if !ok || v == nil {
			return 0
		}
		f, ok := jsNumber(v)
		if !ok {
			return 0
		}
		return f
	}
	sorted := append([]event(nil), plays...)
	sort.SliceStable(sorted, func(a, b int) bool { return frameOf(sorted[a]) > frameOf(sorted[b]) })
	if len(sorted) > 8 {
		sorted = sorted[:8]
	}
	slowest := make([]map[string]any, 0, len(sorted))
	for _, e := range sorted {
		m := map[string]any{"t": e.T}
		if e.V != "" {
			m["v"] = e.V
		}
		for k, v := range e.P {
			m[k] = v
		}
		slowest = append(slowest, m)
	}
	return map[string]any{
		"days":        days,
		"overall":     summarizePlays(plays),
		"byContainer": split(field("container")),
		"byResume": split(func(e event) string {
			if truthy(e.P["resume"]) {
				return "resume"
			}
			return "start"
		}),
		"byPrewarm": split(func(e event) string {
			if f, ok := jsNumber(e.P["prewarm"]); ok && f > 0 {
				return "prewarmed"
			}
			return "cold"
		}),
		"byNet":   split(field("net")),
		"byKind":  split(field("kind")),
		"seek":    map[string]any{"n": len(seeks), "p50": pct(seeks, 50), "p90": pct(seeks, 90)},
		"stalls":  stalls,
		"failed":  failed,
		"slowest": slowest,
		"legacy":  map[string]any{"n": legacyN, "ms": pct(legacyMs, 50)},
	}, nil
}

// ---------- logs ----------

func (s *S) logsDir() string { return filepath.Join(s.Cfg.DataDir, "logs") }

// Uploaded logs, newest first.
func (s *S) adminLogs(w http.ResponseWriter, r *http.Request) (any, error) {
	entries, _ := os.ReadDir(s.logsDir())
	out := []map[string]any{}
	for _, e := range entries {
		n := e.Name()
		if !strings.HasSuffix(n, ".json") {
			continue
		}
		m := map[string]any{"id": strings.TrimSuffix(n, ".json")}
		if data, err := os.ReadFile(filepath.Join(s.logsDir(), n)); err == nil {
			var meta map[string]any
			if json.Unmarshal(data, &meta) == nil {
				for k, v := range meta {
					m[k] = v
				}
			}
		}
		out = append(out, m)
	}
	at := func(m map[string]any) string { return jsString(m["at"]) }
	sort.SliceStable(out, func(a, b int) bool { return at(out[a]) > at(out[b]) })
	if len(out) > 30 {
		out = out[:30]
	}
	return out, nil
}

var logIDRx = regexp.MustCompile(`^[\w-]{4,40}$`)

// One uploaded log as text; ?grep= keeps matching lines (case-insensitive), ?tail= the last N.
func (s *S) adminLog(w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !logIDRx.MatchString(id) {
		return nil, httpx.BadRequest("")
	}
	q := httpx.Query(r)
	grep := strings.ToLower(q.Get("grep"))
	if runeLen(grep) > 200 {
		return nil, httpx.BadRequest("")
	}
	tail, err := q.Int("tail", 400, 1, 20000)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(filepath.Join(s.logsDir(), id+".log"))
	if err != nil {
		return nil, httpx.Errf(404, "没有这个日志")
	}
	var lines []string
	for _, l := range strings.Split(string(data), "\n") {
		if l != "" && (grep == "" || strings.Contains(strings.ToLower(l), grep)) {
			lines = append(lines, l)
		}
	}
	if len(lines) > tail {
		lines = lines[len(lines)-tail:]
	}
	w.Header().Set("content-type", "text/plain; charset=utf-8")
	w.WriteHeader(200)
	_, _ = w.Write([]byte(strings.Join(lines, "\n") + "\n"))
	return httpx.Raw{}, nil
}

func shortID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func nowISO() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// App logs (Settings → 上传日志).
func (s *S) postLog(w http.ResponseWriter, r *http.Request) (any, error) {
	var b struct {
		Log  *string        `json:"log"`
		Meta map[string]any `json:"meta"`
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	if b.Log == nil || len(*b.Log) > 4_000_000*3 || runeLen(*b.Log) > 4_000_000 {
		return nil, httpx.BadRequest("")
	}
	if b.Meta == nil {
		b.Meta = map[string]any{}
	}
	id := shortID()
	if err := os.MkdirAll(s.logsDir(), 0o755); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(s.logsDir(), id+".log"), []byte(*b.Log), 0o644); err != nil {
		return nil, err
	}
	b.Meta["at"] = nowISO()
	meta, _ := json.Marshal(b.Meta)
	if err := os.WriteFile(filepath.Join(s.logsDir(), id+".json"), meta, 0o644); err != nil {
		return nil, err
	}
	slog.Info("log uploaded", "mod", "logs", "logId", id, "bytes", len(*b.Log))
	return map[string]any{"id": id}, nil
}

// ---------- feedback (long-press → 反馈问题) ----------
// One JSON file per report in $DATA_DIR/feedback: what the user said, which item, and a snapshot of the Emby
// record taken at submit time.

var feedbackKinds = []string{"刮削信息错误", "认错作品", "海报图片未加载", "分季集号错", "资源画质问题", "字幕问题", "音轨问题", "播放失败", "重复条目", "缺集", "其他"}

func (s *S) feedbackDir() string { return filepath.Join(s.Cfg.DataDir, "feedback") }

type feedbackItem struct {
	EmbyID   string `json:"embyId,omitempty"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	Key      string `json:"key,omitempty"`
	Tmdbid   *int64 `json:"tmdbid,omitempty"`
	Type     string `json:"type,omitempty"`
}

type feedbackRec struct {
	ID      string       `json:"id"`
	At      string       `json:"at"`
	Status  string       `json:"status"`
	Kinds   []string     `json:"kinds"`
	Reason  string       `json:"reason"`
	Item    feedbackItem `json:"item"`
	LogID   string       `json:"logId,omitempty"`
	Version string       `json:"version,omitempty"`
	Emby    any          `json:"emby"`
}

func (s *S) postFeedback(w http.ResponseWriter, r *http.Request) (any, error) {
	var b struct {
		Kinds  []string `json:"kinds"`
		Reason string   `json:"reason"`
		Item   *struct {
			EmbyID   string   `json:"embyId"`
			Title    *string  `json:"title"`
			Subtitle string   `json:"subtitle"`
			Key      string   `json:"key"`
			Tmdbid   *float64 `json:"tmdbid"`
			Type     string   `json:"type"`
		} `json:"item"`
		LogID   string `json:"logId"`
		Version string `json:"version"`
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	bad := len(b.Kinds) < 1 || len(b.Kinds) > len(feedbackKinds) || runeLen(b.Reason) > 2000 || b.Item == nil || b.Item.Title == nil ||
		runeLen(*b.Item.Title) > 300 || runeLen(b.Item.EmbyID) > 64 || runeLen(b.Item.Subtitle) > 300 || runeLen(b.Item.Key) > 200 ||
		runeLen(b.Item.Type) > 20 || runeLen(b.LogID) > 16 || runeLen(b.Version) > 40 ||
		b.Item.Tmdbid != nil && *b.Item.Tmdbid != math.Trunc(*b.Item.Tmdbid)
	for _, k := range b.Kinds {
		ok := false
		for _, x := range feedbackKinds {
			ok = ok || k == x
		}
		bad = bad || !ok
	}
	if bad {
		return nil, httpx.BadRequest("")
	}
	rec := feedbackRec{ID: shortID(), At: nowISO(), Status: "open", Kinds: b.Kinds, Reason: b.Reason, LogID: b.LogID, Version: b.Version,
		Item: feedbackItem{EmbyID: b.Item.EmbyID, Title: *b.Item.Title, Subtitle: b.Item.Subtitle, Key: b.Item.Key, Type: b.Item.Type}}
	if b.Item.Tmdbid != nil {
		t := int64(*b.Item.Tmdbid)
		rec.Item.Tmdbid = &t
	}
	if b.Item.EmbyID != "" {
		rec.Emby = s.embySnapshot(r.Context(), b.Item.EmbyID)
	}
	if err := os.MkdirAll(s.feedbackDir(), 0o755); err != nil {
		return nil, err
	}
	if err := writeJSONFile(filepath.Join(s.feedbackDir(), rec.ID+".json"), rec); err != nil {
		return nil, err
	}
	item := b.Item.EmbyID
	if item == "" {
		item = *b.Item.Title
	}
	slog.Info("feedback", "mod", "feedback", "id", rec.ID, "kinds", strings.Join(b.Kinds, ","), "item", item, "logId", b.LogID)
	return map[string]any{"ok": true, "id": rec.ID}, nil
}

func writeJSONFile(p string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return os.WriteFile(p, bytes.TrimRight(buf.Bytes(), "\n"), 0o644)
}

// embySnapshot: the Emby record of a reported item (path, provider ids, images, media streams).
func (s *S) embySnapshot(ctx context.Context, id string) any {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	res, err := s.Emby.Items(ctx, url.Values{"Ids": {id}, "Recursive": {"true"}, "Fields": {"Path,ProviderIds,MediaSources,ProductionYear,Overview"}})
	if err != nil {
		slog.Warn("feedback emby snapshot failed", "mod", "feedback", "id", id, "err", err)
		return map[string]any{"error": err.Error()}
	}
	if len(res.Items) == 0 {
		return nil
	}
	it := res.Items[0]
	images := make([]string, 0, len(it.ImageTags))
	for k := range it.ImageTags {
		images = append(images, k)
	}
	sort.Strings(images)
	providers := it.ProviderIds
	if providers == nil {
		providers = map[string]string{}
	}
	snap := map[string]any{"id": it.ID, "providers": providers, "images": images}
	set := func(k string, v any, present bool) {
		if present {
			snap[k] = v
		}
	}
	set("name", it.Name, it.Name != "")
	set("type", it.Type, it.Type != "")
	set("year", it.ProductionYear, it.ProductionYear != 0)
	set("path", it.Path, it.Path != "")
	set("series", it.SeriesName, it.SeriesName != "")
	set("seriesId", it.SeriesID, it.SeriesID != "")
	set("season", it.ParentIndexNumber, it.ParentIndexNumber != nil)
	set("episode", it.IndexNumber, it.IndexNumber != nil)
	snap["media"] = nil
	if len(it.MediaSources) > 0 {
		src := it.MediaSources[0]
		streams := make([]string, 0, len(src.MediaStreams))
		for _, m := range src.MediaStreams {
			streams = append(streams, streamLine(m))
		}
		media := map[string]any{"streams": streams}
		set2 := func(k string, v any, present bool) {
			if present {
				media[k] = v
			}
		}
		set2("container", src.Container, src.Container != "")
		set2("size", src.Size, src.Size != nil)
		set2("path", src.Path, src.Path != "")
		snap["media"] = media
	}
	return snap
}

func streamLine(m emby.MediaStream) string {
	ext := ""
	if m.IsExternal {
		ext = "external"
	}
	var parts []string
	for _, x := range []string{m.Type, m.Codec, m.Language, ext, m.DisplayTitle} {
		if x != "" {
			parts = append(parts, x)
		}
	}
	return strings.Join(parts, " ")
}

// listFeedback: every report, newest first.
func (s *S) listFeedback() []map[string]any {
	entries, _ := os.ReadDir(s.feedbackDir())
	out := []map[string]any{}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.feedbackDir(), e.Name()))
		if err != nil {
			continue
		}
		var m map[string]any
		if json.Unmarshal(data, &m) != nil {
			slog.Warn("feedback file unreadable", "mod", "feedback", "file", e.Name())
			continue
		}
		out = append(out, m)
	}
	at := func(m map[string]any) string { s, _ := m["at"].(string); return s }
	sort.SliceStable(out, func(a, b int) bool { return at(out[a]) > at(out[b]) })
	return out
}

var feedbackIDRx = regexp.MustCompile(`^[0-9a-f-]{8}$`)

func (s *S) updateFeedback(w http.ResponseWriter, r *http.Request) (any, error) {
	id := r.PathValue("id")
	if !feedbackIDRx.MatchString(id) {
		return nil, httpx.BadRequest("")
	}
	var b struct {
		Status *string `json:"status"`
		Note   *string `json:"note"`
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	if b.Status != nil && *b.Status != "open" && *b.Status != "done" && *b.Status != "wontfix" || b.Note != nil && runeLen(*b.Note) > 2000 {
		return nil, httpx.BadRequest("")
	}
	file := filepath.Join(s.feedbackDir(), id+".json")
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, httpx.Errf(404, "没有这条反馈")
	}
	var rec map[string]any
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, err
	}
	if b.Status != nil {
		rec["status"] = *b.Status
	}
	if b.Note != nil {
		rec["note"] = *b.Note
	}
	rec["updated"] = nowISO()
	if err := writeJSONFile(file, rec); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// Summary for working through the reports: counts per kind / library / status.
func (s *S) adminFeedback(w http.ResponseWriter, r *http.Request) (any, error) {
	all := s.listFeedback()
	byStatus, byKind, byLibrary := map[string]int{}, map[string]int{}, map[string]int{}
	for _, x := range all {
		byStatus[jsString(x["status"])]++
		if ks, ok := x["kinds"].([]any); ok {
			for _, k := range ks {
				byKind[jsString(k)]++
			}
		}
		lib := "?"
		if em, ok := x["emby"].(map[string]any); ok {
			p, _ := em["path"].(string)
			if parts := strings.Split(p, "/"); len(parts) > 3 {
				lib = parts[3]
			}
		}
		byLibrary[lib]++
	}
	return map[string]any{"total": len(all), "byStatus": byStatus, "byKind": byKind, "byLibrary": byLibrary, "items": all}, nil
}
