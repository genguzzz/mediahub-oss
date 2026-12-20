// Package subscribe: subscriptions (replaces MoviePilot's). A subscription is a TMDb work (and season for TV);
// every SUBSCRIBE_EVERY_MIN minutes, and on demand, it runs the same progressive search the app uses, picks
// releases with the selection policy for the aired episodes not yet in Emby nor submitted, and submits them.
// Release RSS cannot notify, so this is a low-frequency scan; failures of a submitted release blacklist it and
// give its episodes back to the subscription (the pipeline's OnFail).
package subscribe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/search"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

const coll = "subs"

type Deps struct {
	St     *store.Store
	TMDb   *tmdb.Client
	Search *search.Engine
	Pipe   *pipeline.Pipeline
	Have   func(ctx context.Context, m *tmdb.Media, season int) (map[int]bool, error)
	Every  int // minutes between full searches of every running subscription (0 = off)

	// Feed: the newest releases of every source (Prowlarr indexers' RSS, AnimeTosho), for the RSS check.
	Feed     func(ctx context.Context) ([]indexer.Row, []string)
	RSSEvery int // minutes between RSS checks (0 = off)

	// Resolve: a title (+ year, kind) → the TMDb work (the server's resolver; the auto-subscribe helper uses it).
	Resolve func(ctx context.Context, title, year, kind string) (*tmdb.Media, error)
	Auto    AutoConfig
}

// Sub is one subscription.
type Sub struct {
	ID         int     `json:"id"`
	TmdbID     int     `json:"tmdbid"`
	Type       string  `json:"type"` // movie / tv
	Title      string  `json:"title"`
	Year       string  `json:"year"`
	Season     *int    `json:"season"`
	Start      int     `json:"start"` // first episode wanted (1 = whole season)
	Poster     *string `json:"poster"`
	State      string  `json:"state"` // R running, C complete
	Total      int     `json:"total"`
	Lack       *int    `json:"lack"`
	Note       []int   `json:"note"` // episodes (subscription numbering) submitted
	LastSearch string  `json:"lastSearch"`
	LastUpdate string  `json:"lastUpdate"`
	By         string  `json:"by"`
	Created    int64   `json:"created"`
}

// season: a movie has none, whatever the record holds (a subscription carried over from MoviePilot, or converted
// from a Bangumi entry, can keep a season 1).
func (s *Sub) season() *int {
	if s.Type == "movie" {
		return nil
	}
	return s.Season
}

// View is the app's Subscription shape.
func (s *Sub) View() map[string]any {
	var lack any
	if s.Lack != nil {
		lack = *s.Lack
	}
	var total any
	if s.Total > 0 {
		total = s.Total
	}
	var lastSearch, lastUpdate any
	if s.LastSearch != "" {
		lastSearch = s.LastSearch
	}
	if s.LastUpdate != "" {
		lastUpdate = s.LastUpdate
	}
	return map[string]any{"id": s.ID, "title": s.Title, "year": s.Year, "type": s.Type, "season": s.season(), "tmdbid": s.TmdbID,
		"source": "themoviedb", "poster": s.Poster, "state": s.State, "total": total, "lack": lack, "start": s.Start,
		"lastSearch": lastSearch, "lastUpdate": lastUpdate, "by": s.By}
}

type Manager struct {
	d    Deps
	mu   sync.Mutex
	busy sync.Map // sub id → running search
	kick chan struct{}
	rss  rssState
	auto sync.Mutex // one auto-subscribe run at a time
	// PosterURL turns a TMDb poster path into what the app shows (set by the server).
	PosterURL func(p *string) *string
}

func New(d Deps) *Manager {
	m := &Manager{d: d, kick: make(chan struct{}, 1)}
	d.Pipe.SetOnFail(m.onFail)
	return m
}

func (m *Manager) List() []*Sub {
	all, _ := store.List[Sub](m.d.St, coll)
	out := make([]*Sub, 0, len(all))
	for _, s := range all {
		out = append(out, s)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID > out[b].ID })
	return out
}

func (m *Manager) Get(id int) *Sub {
	var s Sub
	if m.d.St.Get(coll, strconv.Itoa(id), &s) != nil {
		return nil
	}
	return &s
}

func (m *Manager) put(s *Sub) { _ = m.d.St.Put(coll, strconv.Itoa(s.ID), s) }

// Create a subscription; the same work (+ season, start) returns the existing one. Its first search starts at once.
func (m *Manager) Create(ctx context.Context, tmdbid int, kind, title, year string, season *int, start int) (map[string]any, error) {
	return m.create(ctx, tmdbid, kind, title, year, season, start, "app", true)
}

func (m *Manager) create(ctx context.Context, tmdbid int, kind, title, year string, season *int, start int, by string, searchNow bool) (map[string]any, error) {
	if kind == "tv" && season == nil {
		one := 1
		season = &one
	}
	if kind == "movie" {
		season = nil
	}
	if start < 1 {
		start = 1
	}
	for _, s := range m.List() {
		if s.TmdbID == tmdbid && s.Type == kind && (kind == "movie" || (s.Season != nil && *s.Season == *season && s.Start == start)) {
			return map[string]any{"ok": true, "existing": true, "message": "已经订阅过了", "id": s.ID}, nil
		}
	}
	md, err := m.d.TMDb.Detail(ctx, kind, tmdbid)
	if err != nil {
		return nil, fmt.Errorf("TMDb 识别失败：%v", err)
	}
	m.mu.Lock()
	var next int
	_ = m.d.St.Get("settings", "sub_seq", &next)
	next++
	_ = m.d.St.Put("settings", "sub_seq", next)
	m.mu.Unlock()
	s := &Sub{ID: next, TmdbID: tmdbid, Type: kind, Title: title, Year: year, Season: season, Start: start, State: "R",
		Created: time.Now().Unix(), By: by, Note: []int{}}
	if s.Title == "" {
		s.Title = md.Title
	}
	if s.Year == "" {
		s.Year = md.Year
	}
	s.Poster = md.PosterPath
	if kind == "tv" {
		s.Total = md.SeasonEpisodes()[*season]
	}
	m.put(s)
	slog.Info("subscription added", "mod", "subscribe", "id", s.ID, "tmdbid", tmdbid, "season", deref(season), "start", start, "by", by)
	if !searchNow {
		return map[string]any{"ok": true, "message": "已订阅", "id": s.ID}, nil
	}
	go func() {
		if n, err := m.SearchNow(context.Background(), s.ID); err != nil {
			slog.Warn("subscription search failed", "mod", "subscribe", "id", s.ID, "err", err)
		} else {
			slog.Info("subscription searched", "mod", "subscribe", "id", s.ID, "submitted", n)
		}
	}()
	return map[string]any{"ok": true, "message": "已订阅，正在搜索", "id": s.ID}, nil
}

// A background search can finish after cancellation. Do not re-create a deleted row.
func (m *Manager) saveExisting(s *Sub) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Get(s.ID) != nil {
		m.put(s)
	}
}

func (m *Manager) Delete(id int) map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Get(id) == nil {
		return map[string]any{"ok": false, "message": "订阅不存在"}
	}
	s := m.Get(id)
	_ = m.d.St.Delete(coll, strconv.Itoa(id))
	m.remember(s, "删除")
	return map[string]any{"ok": true, "message": "已取消订阅"}
}

func (m *Manager) Loop(ctx context.Context) {
	if m.d.Every <= 0 {
		return
	}
	t := time.NewTicker(time.Duration(m.d.Every) * time.Minute)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return
	case <-time.After(3 * time.Minute):
	}
	for {
		for _, s := range m.List() {
			if s.State != "R" {
				continue
			}
			if _, err := m.SearchNow(ctx, s.ID); err != nil {
				slog.Warn("subscription search failed", "mod", "subscribe", "id", s.ID, "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// wanted: aired episodes (TMDb numbering) ≥ start that are neither in Emby nor submitted. An Emby error is
// returned: without the library every aired episode would look missing.
func (m *Manager) wanted(ctx context.Context, s *Sub, md *tmdb.Media) (have map[int]bool, want []int, err error) {
	season := 0
	if s.Season != nil {
		season = *s.Season
	}
	have = map[int]bool{}
	if m.d.Have != nil {
		if have, err = m.d.Have(ctx, md, season); err != nil {
			return nil, nil, err
		}
	}
	if s.Type == "movie" {
		if len(have) == 0 && !contains(s.Note, 1) {
			want = []int{1}
		}
		return have, want, nil
	}
	for _, e := range m.d.TMDb.Aired(ctx, s.TmdbID, season) {
		if e >= s.Start && !have[e] && !contains(s.Note, e) {
			want = append(want, e)
		}
	}
	return have, want, nil
}

func contains(xs []int, x int) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

// SearchNow searches the subscription and submits the picks → number submitted.
func (m *Manager) SearchNow(ctx context.Context, id int) (int, error) {
	if _, running := m.busy.LoadOrStore(id, true); running {
		return 0, errors.New("这个订阅正在搜索")
	}
	defer m.busy.Delete(id)
	s := m.Get(id)
	if s == nil {
		return 0, errors.New("订阅不存在")
	}
	if err := m.d.Pipe.Ready(); err != nil {
		return 0, err
	}
	md, err := m.d.TMDb.Detail(ctx, s.Type, s.TmdbID)
	if err != nil {
		return 0, err
	}
	_, want, err := m.wanted(ctx, s, md)
	if err != nil {
		return 0, err
	}
	stamp := time.Now().Format("2006-01-02 15:04:05")
	defer func() {
		cur := m.Get(id)
		if cur == nil {
			return
		}
		cur.LastSearch = stamp
		have2, want2, err := m.wanted(ctx, cur, md)
		if err != nil {
			m.saveExisting(cur) // Emby unreadable (logged): the 缺 count and state stay as they were
			return
		}
		n := len(want2)
		cur.Lack = &n
		was := cur.State
		if cur.Type == "movie" && len(have2) > 0 {
			cur.State = "C"
		}
		if cur.Type == "tv" && cur.Total > 0 && len(have2) >= cur.Total-cur.Start+1 {
			cur.State = "C"
		}
		m.saveExisting(cur)
		if cur.State == "C" && was != "C" {
			m.remember(cur, "完成")
			slog.Info("subscription complete", "mod", "subscribe", "id", cur.ID, "title", cur.Title)
		}
	}()
	if len(want) == 0 {
		return 0, nil
	}
	jid, _, err := m.d.Search.Start(search.Params{Mode: "smart", TmdbID: s.TmdbID, Type: s.Type, Season: s.Season})
	if err != nil {
		return 0, err
	}
	m.d.Search.Collect(ctx, jid, 90*time.Second, true)
	items, _, _ := m.d.Search.Results(jid)
	black := m.d.Pipe.Blacklist()
	need := map[int]bool{}
	for _, e := range want {
		need[e] = true
	}
	n := 0
	for _, it := range items {
		if !it.Recommended || it.Excluded != nil || black[it.ID] != nil || m.d.Pipe.Get(it.ID) != nil {
			continue
		}
		var eps []int
		courRelative := false
		if s.Type == "tv" {
			for _, e := range it.LibEpisodes() {
				// a subscription starting mid-season (a later cour TMDb merged into one season): an episode below
				// the start is cour-relative (ep_offset shifts the strm too); one at or above it is already in
				// TMDb's numbering and keeps it
				if s.Start > 1 && e < s.Start && it.EpOffset == 0 && len(it.SeasonStarts) == 0 {
					e += s.Start - 1
					courRelative = true
				}
				if need[e] {
					eps = append(eps, e)
				}
			}
			if len(it.LibEpisodes()) == 0 { // a season pack without numbers: everything still wanted
				eps = append(eps, want...)
			}
			if len(eps) == 0 {
				continue
			}
		}
		pick := map[string]any{"by": "subscription", "at": time.Now().Unix(), "title": it.Title, "site": it.Source, "candidates": len(items)}
		if it.Score != nil {
			pick["score"] = *it.Score
			pick["why"] = it.Why
		}
		extra := pipeline.Meta{"sub_id": s.ID, "episodes": toAny(eps), "pick": pick}
		if s.Type == "tv" {
			for k, v := range it.IngestMeta(s.Season, md.MergedSeason()) {
				extra[k] = v // a 「第N季」 release mapped into TMDb's merged season
			}
			if _, ok := extra["ep_offset"]; !ok && s.Start > 1 && (courRelative || len(it.LibEpisodes()) == 0) {
				extra["ep_offset"] = s.Start - 1
			}
		}
		if m.Get(id) == nil {
			return n, nil
		}
		h, _, err := m.d.Pipe.SubmitFor(ctx, md, s.Season, it.Magnet, it.Title, extra)
		if err != nil {
			slog.Warn("subscription submit failed", "mod", "subscribe", "id", s.ID, "title", it.Title, "err", err)
			continue
		}
		n++
		slog.Info("subscription submitted", "mod", "subscribe", "id", s.ID, "hash", h[:8], "eps", eps)
		cur := m.Get(id)
		if cur != nil {
			if s.Type == "movie" {
				cur.Note = append(cur.Note, 1)
			} else {
				cur.Note = append(cur.Note, eps...)
			}
			cur.LastUpdate = time.Now().Format("2006-01-02 15:04:05")
			m.saveExisting(cur)
		}
		for _, e := range eps {
			delete(need, e)
		}
		if s.Type == "movie" || len(need) == 0 {
			break
		}
	}
	return n, nil
}

// onFail: a subscription's release failed → its episodes are wanted again (the release is blacklisted already).
func (m *Manager) onFail(h string, t *pipeline.Task, reason string) {
	id, ok := t.Meta.Int("sub_id")
	if !ok {
		return
	}
	cur := m.Get(id)
	if cur == nil {
		m.d.Pipe.Event(h, "manual", fmt.Sprintf("订阅 %d 已结束，没法把这几集还给订阅，请手动换资源", id), "warn")
		m.d.Pipe.Notify("⚠️ "+pipeline.Label(t.Dir), reason+"，但对应订阅已结束：请在影库 App 任务详情里「换一个资源」")
		return
	}
	drop := map[int]bool{}
	for _, e := range t.Meta.Ints("episodes") {
		drop[e] = true
	}
	if cur.Type == "movie" {
		drop[1] = true
	}
	var keep []int
	for _, e := range cur.Note {
		if !drop[e] {
			keep = append(keep, e)
		}
	}
	cur.Note = keep
	cur.State = "R"
	m.saveExisting(cur)
	slog.Info("subscription episodes released after failure", "mod", "subscribe", "id", id, "hash", h[:8], "reason", reason)
}

func toAny(xs []int) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// Detail: per-episode state of one subscription (SubDetail).
func (m *Manager) Detail(ctx context.Context, id int) map[string]any {
	s := m.Get(id)
	if s == nil {
		return map[string]any{"ok": false, "error": "订阅不存在（可能已结束）"}
	}
	warn := []string{}
	season := 1
	if s.Season != nil {
		season = *s.Season
	}
	sub := map[string]any{"id": s.ID, "name": s.Title, "year": s.Year, "type": s.Type, "season": s.season(), "source": "themoviedb", "mediaId": strconv.Itoa(s.TmdbID),
		"total": s.Total, "lack": s.Lack, "state": s.State, "user": s.By, "lastSearch": s.LastSearch, "lastUpdate": s.LastUpdate, "poster": s.Poster}
	if m.PosterURL != nil {
		sub["poster"] = m.PosterURL(s.Poster)
	}
	md, err := m.d.TMDb.Detail(ctx, s.Type, s.TmdbID)
	have, aired, tmEps := map[int]bool{}, []int{}, 0
	if err != nil {
		warn = append(warn, "识别失败："+err.Error())
	} else if s.Type == "tv" {
		if m.d.Have != nil {
			if h, err := m.d.Have(ctx, md, season); err != nil {
				warn = append(warn, err.Error())
			} else {
				have = h
			}
		}
		aired = m.d.TMDb.Aired(ctx, s.TmdbID, season)
		tmEps = md.SeasonEpisodes()[season]
	}
	tasks := m.d.Pipe.Load()
	type th struct {
		h string
		t *pipeline.Task
	}
	var mine []th
	for h, t := range tasks {
		if sid, ok := t.Meta.Int("sub_id"); ok && sid == s.ID {
			mine = append(mine, th{h, t})
		}
	}
	sort.Slice(mine, func(a, b int) bool { return mine[a].t.Added > mine[b].t.Added })
	total := max(s.Total, tmEps)
	for _, e := range s.Note {
		total = max(total, e)
	}
	eps := []map[string]any{}
	if s.Type == "tv" {
		for e := s.Start; e <= total; e++ {
			row := map[string]any{"ep": e, "tmdbEp": e, "state": "未播", "hash": nil, "detail": ""}
			var hit *th
			for i := range mine {
				if contains(mine[i].t.Meta.Ints("episodes"), e) {
					hit = &mine[i]
					break
				}
			}
			switch {
			case have[e]:
				row["state"] = "已入库"
			case hit != nil:
				t := hit.t
				row["hash"], row["detail"] = hit.h, cutS(first(t.Name, t.Title), 120)
				switch t.Status {
				case "downloading", "buffer":
					row["state"] = map[bool]string{true: "卡住", false: "下载中"}[t.Stalled != 0]
				case "uploaded", "done":
					row["state"] = "入库中"
				case "cancelled", "superseded":
					row["state"] = "已取消"
				default:
					row["state"] = "失败"
				}
			case contains(s.Note, e):
				row["state"] = "已提交"
			case contains(aired, e):
				row["state"] = "缺"
			}
			eps = append(eps, row)
		}
	}
	nAired := 0
	for _, a := range aired {
		if a >= 1 {
			nAired++
		}
	}
	tm := map[string]any{"id": s.TmdbID, "season": season, "offset": 0, "episodes": tmEps, "aired": nAired}
	if s.Type == "movie" {
		// the app reads tmdb as a series' season (「TMDb <id> S<season>」, 查看作品 opens the tv page): a movie has no
		// TMDb season to show, as the Node server's movie subscriptions had none
		tm = map[string]any{"id": nil, "season": nil, "offset": 0, "episodes": 0, "aired": 0}
	}
	return map[string]any{"ok": true, "warnings": warn, "sub": sub, "tmdb": tm, "episodes": eps}
}

func first(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

func cutS(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// Identity: {tmdbid, season} per subscription (for "already subscribed" checks).
func (m *Manager) ForWork(tmdbid int, kind string) []map[string]any {
	out := []map[string]any{}
	for _, s := range m.List() {
		if s.TmdbID == tmdbid && s.Type == kind {
			v := s.View()
			if m.PosterURL != nil {
				v["poster"] = m.PosterURL(s.Poster)
			}
			out = append(out, v)
		}
	}
	return out
}

func deref(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}
