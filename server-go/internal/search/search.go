// Package search: progressive resource search (hub.py 渐进搜索). A search is a set of (source, keyword) pairs —
// smart mode: the work's keywords × Prowlarr indexers, or for an animated series only the anime direct sources
// (one pass covers every season; hub._stream_setup's plan.direct), raw mode: given keywords × picked sources. Each pair pages on its own; results merge as each answers and are scored
// by the selection policy. Identical searches share one job (reused 10 min unless force); the last viewer
// leaving cancels it. Poll blocks until the version changes (the SSE route pushes each change).
package search

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

const (
	roundDeadline = 45 * time.Second
	reuseFor      = 10 * time.Minute
)

var animeDefs = map[string]bool{"mikan": true, "nekobt": true, "acgrip": true, "bangumi-moe": true, "anibt": true}

// Item is one result (the app's Resource).
type Item struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Size        float64  `json:"size"`
	Seeders     int      `json:"seeders"`
	Peers       int      `json:"peers"`
	Magnet      string   `json:"magnet"`
	Source      string   `json:"source"`
	Kind        string   `json:"kind"`
	Indexer     string   `json:"indexer"`
	Pubdate     string   `json:"pubdate"`
	Page        string   `json:"page"`
	Group       string   `json:"group"`
	Res         string   `json:"res"`
	Codec       string   `json:"codec"`
	Rtype       string   `json:"rtype"`
	Effect      string   `json:"effect"`
	Season      *int     `json:"season"`
	Episodes    []int    `json:"episodes"`
	SE          string   `json:"se"`
	Score       *float64 `json:"score"`
	Why         []string `json:"why"`
	Excluded    *string  `json:"excluded"`
	Recommended bool     `json:"recommended"`
	Have        int      `json:"have"`
	Tags        []string `json:"tags"`
	// EpOffset / SeasonStarts: how a release group's 「第N季」 maps into TMDb's merged season (episodes above are
	// already in TMDb numbering); the submit carries them into the task so the strm get the same numbers.
	EpOffset       int         `json:"epOffset,omitempty"`
	SeasonStarts   map[int]int `json:"seasonStarts,omitempty"`
	MergedEpisodes []int       `json:"mergedEpisodes,omitempty"` // Episodes in the merged season's numbering
}

// LibEpisodes: the episodes in library (TMDb) numbering.
func (it *Item) LibEpisodes() []int {
	if len(it.MergedEpisodes) > 0 {
		return it.MergedEpisodes
	}
	return it.Episodes
}

// IngestMeta: the task meta a pick of this item needs beyond the work (merged season numbering, the episodes in
// TMDb numbering, the highest episode of a pack).
func (it *Item) IngestMeta(season *int, mergedSeason int) map[string]any {
	out := map[string]any{}
	if season == nil || mergedSeason == 0 || *season != mergedSeason {
		return out
	}
	if it.EpOffset > 0 || len(it.SeasonStarts) > 0 {
		out["merged_season"] = mergedSeason
		if it.EpOffset > 0 {
			out["ep_offset"] = it.EpOffset
		}
		if len(it.SeasonStarts) > 0 {
			ss := map[string]any{}
			for k, v := range it.SeasonStarts {
				ss[strconv.Itoa(k)] = v
			}
			out["season_starts"] = ss
		}
		if eps := it.LibEpisodes(); len(eps) > 0 {
			out["ep_max"] = slices.Max(eps)
		}
	}
	return out
}

// NewItem builds a result from a source row ("" id when it has no hash).
func NewItem(r indexer.Row, source, kind string) *Item {
	mg := r.Magnet
	if strings.HasPrefix(mg, "magnet:") {
		mg = indexer.HexMagnet(mg, r.Title)
	}
	h := indexer.Btih(mg)
	if h == "" {
		return nil
	}
	m := indexer.ParseTitle(r.Title)
	eps := m.Episodes
	if eps == nil {
		eps = []int{}
	}
	return &Item{ID: h, Title: r.Title, Size: r.Size, Seeders: r.Seeders, Peers: r.Peers, Magnet: mg, Source: source, Kind: kind,
		Indexer: r.Indexer, Pubdate: r.Pub, Page: r.Page, Group: m.Group, Res: m.Res, Codec: m.Codec, Rtype: m.Type, Effect: m.Effect,
		Season: m.Season, Episodes: eps, SE: m.SE, Why: []string{}, Tags: []string{}}
}

// Deps are what a search needs from the rest of the server.
type Deps struct {
	Prowlarr *indexer.Prowlarr
	TMDb     *tmdb.Client
	Policy   func() *policy.Policy
	// Have: episodes of the season already in Emby (tv), or {1} for a movie in the library.
	Have  func(ctx context.Context, m *tmdb.Media, season int) (map[int]bool, error)
	Adult func() bool
}

type pair struct {
	Name, Kind, Q, Ref string
	IID                int
	Page, Raw, Kept    int
	State              string
	MS                 *int64
	Err                *string
}

type Job struct {
	mu        sync.Mutex
	ID, Key   string
	raw       bool
	tmdbid    int
	kind      string
	season    *int
	keywords  []string
	sources   []string
	t0        time.Time     // when the current busy stretch (setup + first round, or a More round) started
	spent     time.Duration // searching time of the finished stretches: elapsed is the search's own duration, not the job's age
	touched   time.Time
	v, rv     int
	busy      bool
	round     int
	listeners int
	cancelled bool
	changed   chan struct{}
	cancel    context.CancelFunc
	media     *tmdb.Media
	queries   []string
	err       *string
	notes     []string
	items     []*Item
	seen      map[string]bool
	rawSeen   map[string]bool
	pairs     []*pair
	have      map[int]bool
	aired     []int
	starts    map[int]int // cour starts inside a merged TMDb season (nil = not merged)
}

// merged: the job's season is a merged TMDb season (several release-group seasons in one).
func (j *Job) merged() bool {
	return j.kind == "tv" && j.media != nil && j.season != nil && j.media.MergedSeason() == *j.season
}

type Engine struct {
	d    Deps
	mu   sync.Mutex
	jobs map[string]*Job
}

func New(d Deps) *Engine { return &Engine{d: d, jobs: map[string]*Job{}} }

// Params of a search.
type Params struct {
	Mode     string   `json:"mode"`
	TmdbID   int      `json:"tmdbid"`
	Type     string   `json:"type"`
	Season   *int     `json:"season"`
	Keywords []string `json:"keywords"`
	Sources  []string `json:"sources"`
	Force    bool     `json:"force"`
}

// Start starts or joins a search → (job id, reused).
func (e *Engine) Start(p Params) (string, bool, error) {
	raw := p.Mode == "raw"
	kind := "tv"
	if p.Type == "movie" {
		kind = "movie"
	}
	var season *int
	if kind == "tv" && p.Season != nil {
		s := *p.Season
		season = &s
	}
	var kws []string
	seen := map[string]bool{}
	for _, k := range p.Keywords {
		k = strings.TrimSpace(k)
		if k != "" && !seen[k] && len(kws) < 4 {
			seen[k] = true
			kws = append(kws, k)
		}
	}
	srcSet := map[string]bool{}
	for _, s := range p.Sources {
		if s != "" {
			srcSet[s] = true
		}
	}
	var srcs []string
	for s := range srcSet {
		srcs = append(srcs, s)
	}
	sort.Strings(srcs)
	if raw && (len(kws) == 0 || len(srcs) == 0) {
		return "", false, fmt.Errorf("按来源搜索需要关键词和来源")
	}
	if !raw && p.TmdbID == 0 {
		return "", false, fmt.Errorf("缺少 tmdbid")
	}
	sk := "None"
	if season != nil {
		sk = fmt.Sprint(*season)
	}
	key := fmt.Sprintf("%s:%d:%s", kind, p.TmdbID, sk)
	if raw {
		key = fmt.Sprintf("raw:%s:%d:%s:%s:%s", kind, p.TmdbID, sk, strings.Join(kws, "|"), strings.Join(srcs, ","))
	}
	sum := sha1.Sum([]byte(key))
	jid := hex.EncodeToString(sum[:])[:16]
	now := time.Now()
	e.mu.Lock()
	defer e.mu.Unlock()
	for k, j := range e.jobs {
		j.mu.Lock()
		stale := !j.busy && j.listeners == 0 && now.Sub(j.touched) > reuseFor
		j.mu.Unlock()
		if stale {
			delete(e.jobs, k)
		}
	}
	if j, ok := e.jobs[jid]; ok {
		j.mu.Lock()
		if !j.cancelled && (j.busy || !p.Force) {
			j.listeners++
			j.touched = now
			j.mu.Unlock()
			return jid, true, nil
		}
		j.mu.Unlock()
	}
	j := &Job{ID: jid, Key: key, raw: raw, tmdbid: p.TmdbID, kind: kind, season: season, keywords: kws, sources: srcs, t0: now, touched: now,
		busy: true, listeners: 1, changed: make(chan struct{}), seen: map[string]bool{}, rawSeen: map[string]bool{}, have: map[int]bool{}}
	ctx, cancel := context.WithCancel(context.Background())
	j.cancel = cancel
	e.jobs[jid] = j
	go e.run(ctx, j)
	return jid, false, nil
}

// elapsed: seconds the search itself has taken (a reused finished job reports its search time, not its age).
func (j *Job) elapsed() float64 {
	d := j.spent
	if j.busy {
		d += time.Since(j.t0)
	}
	return float64(int(d.Seconds()*10)) / 10
}

func (j *Job) bump() {
	j.v++
	close(j.changed)
	j.changed = make(chan struct{})
}

func (e *Engine) get(id string) *Job {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.jobs[id]
}

// More asks the pairs that can page for their next page.
func (e *Engine) More(id string) (map[string]any, error) {
	j := e.get(id)
	if j == nil {
		return map[string]any{"ok": false, "error": "搜索已过期，请重新搜索"}, nil
	}
	j.mu.Lock()
	if j.cancelled {
		j.mu.Unlock()
		return map[string]any{"ok": false, "error": "搜索已过期，请重新搜索"}, nil
	}
	if j.busy {
		j.mu.Unlock()
		return map[string]any{"ok": true, "started": 0, "busy": true}, nil
	}
	var todo []*pair
	for _, p := range j.pairs {
		if p.State == "more" {
			todo = append(todo, p)
		}
	}
	if len(todo) > 0 {
		j.busy, j.touched, j.t0 = true, time.Now(), time.Now()
	}
	j.mu.Unlock()
	if len(todo) > 0 {
		ctx, cancel := context.WithCancel(context.Background())
		j.mu.Lock()
		j.cancel = cancel
		j.mu.Unlock()
		go e.round(ctx, j, todo)
	}
	return map[string]any{"ok": true, "started": len(todo), "busy": len(todo) > 0}, nil
}

// Leave: one viewer left; the last one leaving a busy job cancels it.
func (e *Engine) Leave(id string) bool {
	j := e.get(id)
	if j == nil {
		return false
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.listeners = max(0, j.listeners-1)
	j.touched = time.Now()
	stop := j.listeners == 0 && j.busy
	if stop {
		j.cancelled = true
		if j.cancel != nil {
			j.cancel()
		}
	}
	return stop
}

func (e *Engine) run(ctx context.Context, j *Job) {
	if err := e.setup(ctx, j); err != nil {
		j.mu.Lock()
		s := err.Error()
		if len(s) > 200 {
			s = s[:200]
		}
		j.err, j.busy, j.spent = &s, false, j.spent+time.Since(j.t0)
		j.bump()
		j.mu.Unlock()
		return
	}
	j.mu.Lock()
	todo := append([]*pair(nil), j.pairs...)
	j.mu.Unlock()
	e.round(ctx, j, todo)
}

// animeDirect: an animated series is searched on the anime direct sources only, not through Prowlarr (the
// plugin's _anime_direct): they carry the fansub releases in seconds, while the general indexers add slow,
// off-topic ones (E-Hentai) and push a candidates search past the app's timeout.
func animeDirect(kind string, m *tmdb.Media) bool {
	if kind != "tv" {
		return false
	}
	for _, g := range m.Genres {
		if g.ID == 16 {
			return true
		}
	}
	return false
}

func (e *Engine) setup(ctx context.Context, j *Job) error {
	if j.tmdbid != 0 {
		m, err := e.d.TMDb.Detail(ctx, j.kind, j.tmdbid)
		if err != nil {
			return fmt.Errorf("TMDb 识别失败：%v", err)
		}
		j.mu.Lock()
		j.media = m
		if j.kind == "tv" && (j.season == nil || *j.season == 0) && j.season == nil {
			s := 1
			for _, x := range m.Seasons {
				if x.SeasonNumber > 0 {
					s = x.SeasonNumber
					break
				}
			}
			j.season = &s
		}
		j.mu.Unlock()
		season := 0
		if j.season != nil {
			season = *j.season
		}
		if e.d.Have != nil {
			// an Emby error (logged by Have) only leaves the 「已有」 counts empty; the results are still shown
			h, _ := e.d.Have(ctx, m, season)
			j.mu.Lock()
			j.have = h
			j.mu.Unlock()
		}
		if j.kind == "tv" {
			a := e.d.TMDb.Aired(ctx, j.tmdbid, season)
			var st map[int]int
			if j.media != nil && j.media.MergedSeason() == season {
				st = e.d.TMDb.CourStarts(ctx, j.tmdbid, season)
			}
			j.mu.Lock()
			j.aired, j.starts = a, st
			j.mu.Unlock()
		}
	}
	var pairs []*pair
	if !j.raw {
		m := j.media
		seasons := []int{}
		if j.season != nil {
			seasons = []int{*j.season}
		}
		qs := policy.Queries(policy.Target{Keyword: m.Title, Title: m.Title, OriginalTitle: m.OriginalTitle, EnTitle: m.EnTitle, Year: m.Year, Names: m.Names, Seasons: seasons}, 10)
		j.queries = qs
		if animeDirect(j.kind, m) {
			pairs = append(pairs, &pair{Name: "直连 Nyaa / Mikan", Kind: "anime", State: "queued"})
		} else if e.d.Prowlarr.Configured() {
			ids, names, note := e.d.Prowlarr.Usable(ctx, nil)
			if note != "" {
				j.notes = append(j.notes, note)
			}
			ix, _ := e.d.Prowlarr.Indexers(ctx)
			want := map[int]bool{5000: true, 8000: true}
			if j.kind == "movie" {
				want = map[int]bool{2000: true, 8000: true}
			}
			ok := map[int]bool{}
			for _, id := range ids {
				ok[id] = true
			}
			var use []int
			for _, i := range ix {
				if !ok[i.ID] {
					continue
				}
				cats := map[int]bool{}
				match := false
				for _, c := range i.Capabilities.Categories {
					if c.ID < 100000 {
						cats[c.ID/1000*1000] = true
						if want[c.ID/1000*1000] {
							match = true
						}
					}
				}
				if (len(cats) > 0 && !match) || animeDefs[strings.ToLower(i.DefinitionName)] {
					continue
				}
				use = append(use, i.ID)
			}
			for _, q := range qs {
				for _, id := range use {
					pairs = append(pairs, &pair{Name: names[id], Kind: "prowlarr", Q: q, IID: id, State: "queued"})
				}
			}
		} else {
			j.notes = append(j.notes, "没有配置 Prowlarr，只搜了直连源")
			for _, q := range qs[:min(2, len(qs))] {
				for _, id := range indexer.DefaultDirect {
					d := indexer.DirectByID(id)
					pairs = append(pairs, &pair{Name: d.Name, Kind: "direct", Q: q, Ref: d.ID, State: "queued"})
				}
			}
		}
	} else {
		var asked []int
		all := false
		var directs []*indexer.DirectSource
		for _, s := range j.sources {
			switch {
			case s == "prowlarr":
				all = true
			case strings.HasPrefix(s, "prowlarr:"):
				var n int
				if _, err := fmt.Sscan(s[9:], &n); err == nil {
					asked = append(asked, n)
				}
			default:
				if d := indexer.DirectByID(s); d != nil && (!d.Adult || e.d.Adult == nil || e.d.Adult()) {
					directs = append(directs, d)
				}
			}
		}
		var ixs []int
		names := map[int]string{}
		if (all || len(asked) > 0) && e.d.Prowlarr.Configured() {
			var note string
			if all {
				asked = nil
			}
			ixs, names, note = e.d.Prowlarr.Usable(ctx, asked)
			if note != "" {
				j.notes = append(j.notes, note)
			}
		} else if all || len(asked) > 0 {
			j.notes = append(j.notes, "没有配置 Prowlarr，跳过了索引器")
		}
		for _, q := range j.keywords {
			for _, id := range ixs {
				n := names[id]
				if n == "" {
					n = fmt.Sprintf("索引器 %d", id)
				}
				pairs = append(pairs, &pair{Name: n, Kind: "prowlarr", Q: q, IID: id, State: "queued"})
			}
			for _, d := range directs {
				pairs = append(pairs, &pair{Name: d.Name, Kind: "direct", Q: q, Ref: d.ID, State: "queued"})
			}
		}
	}
	j.mu.Lock()
	j.pairs = pairs
	j.mu.Unlock()
	return nil
}

// fetch the next page of one pair → rows, raw count, pageable.
func (e *Engine) fetch(ctx context.Context, j *Job, p *pair) ([]indexer.Row, int, bool, error) {
	switch p.Kind {
	case "anime":
		m := j.media
		var latin, zh []string
		for _, n := range append([]string{m.EnTitle, m.OriginalTitle}, m.Names...) {
			if n != "" && policy.Match(`^[\x20-\x7e]+$`, n) || policy.Match(`[\x{3040}-\x{30ff}]`, n) {
				latin = append(latin, n)
			}
		}
		for _, n := range []string{m.Title, m.TwTitle} {
			if n != "" {
				zh = append(zh, n)
			}
		}
		if len(latin) > 4 {
			latin = latin[:4]
		}
		rows := indexer.AnimeSearch(ctx, latin, zh, 2)
		return rows, len(rows), false, nil
	case "direct":
		d := indexer.DirectByID(p.Ref)
		rows, err := d.Fetch(ctx, p.Q, p.Page+1)
		return rows, len(rows), d.Paged, err
	default:
		rows, raw, err := e.d.Prowlarr.Search(ctx, p.Q, p.IID, p.Page*100, roundDeadline)
		return rows, raw, true, err
	}
}

func rowKey(r indexer.Row) string {
	if r.Magnet != "" {
		return r.Magnet
	}
	return r.Title
}

// identity: does a release title belong to the work (smart mode)? Any of the work's names (normalised) in it.
// For a series the short head before 「：」 counts too (seasons and arcs hang their subtitle there); for a movie it
// does not — the head is the franchise (「Dune: Part Three」 → every Dune release), and a TV episode release
// (S01E03) is never the movie.
func identity(m *tmdb.Media, title string) bool {
	movie := m.Kind() == "movie"
	if movie && policy.Match(`(?i)\bS\d{1,2}\s*E\d{1,3}\b`, title) {
		return false
	}
	t := policy.Norm(title)
	for _, n := range append([]string{m.Title, m.OriginalTitle, m.EnTitle, m.TwTitle, m.HkTitle}, m.Names...) {
		k := policy.Norm(n)
		if len([]rune(k)) >= 2 && strings.Contains(t, k) {
			return true
		}
		if movie {
			continue
		}
		if h := policy.Norm(policy.Split(`\s*[～~:：\-－—]\s*`, n)[0]); len([]rune(h)) >= 3 && strings.Contains(t, h) {
			return true
		}
	}
	return false
}

// releaseSeasons: the seasons a release title names, S02E05 included (TitleSeasons leaves that form to the
// episode parser), then a digit right after the work's name (「上低音号2」).
func releaseSeasons(title string, names []string) []int {
	ss := policy.TitleSeasons(title)
	for _, m := range policy.FindAll(`(?i)\bS(\d{1,2})\s*E\d`, title) {
		n, _ := strconv.Atoi(m[1])
		if !slices.Contains(ss, n) {
			ss = append(ss, n)
		}
	}
	if len(ss) == 0 {
		if n := policy.NameSeason(title, names); n != 0 {
			ss = []int{n}
		}
	}
	return ss
}

// seasonFits is MoviePilot's season match the plugin's smart search ran every result through
// (TorrentHelper.match_season_episodes): a release naming no season is season 1, so a 「[01-13 合集]」 of the
// first season is not offered for the second. A multi-season pack counts when it holds the season (the policy
// marks the extra seasons down).
func seasonFits(title string, season int, names []string) bool {
	ss := releaseSeasons(title, names)
	if len(ss) == 0 {
		ss = []int{1}
	}
	return slices.Contains(ss, season)
}

// absEpToken: where a single episode number sits in a release title (the plugin's _EP_TOKEN), {n} = the number.
var absEpToken = []string{`(?<=\[)0*{n}(?=(?:v\d)?\])`, `(?<=\s-\s)0*{n}(?=(?:v\d)?(?:\s|\[|\(|\.|$))`, `(?<=第)0*{n}(?=[集话話])`, `(?<=[Ee])0*{n}(?!\d)`}

// relabelAbs rewrites an absolute episode number into this season's (the plugin's _target_filter + _relabel_abs):
// 「[LoliHouse] 杀手旅店 - 24」 for season 2 after a 13-episode season 1 → 「… - 11 … S02」, so the season match
// and the library counts see S2E11. Only a single episode above this season's count that fits right after the
// earlier seasons is rewritten.
func relabelAbs(title string, season int, counts map[int]int) string {
	n := counts[season]
	prev := 0
	for k, v := range counts {
		if k > 0 && k < season {
			prev += v
		}
	}
	eps := indexer.ParseTitle(title).Episodes
	if season < 2 || n == 0 || prev == 0 || len(eps) != 1 {
		return title
	}
	if ss := releaseSeasons(title, nil); len(ss) > 1 || (len(ss) == 1 && ss[0] != season) {
		return title
	}
	ep := eps[0]
	if ep <= n || ep-prev < 1 || ep-prev > n {
		return title
	}
	for _, tok := range absEpToken {
		rx := policy.Rx(strings.ReplaceAll(tok, "{n}", strconv.Itoa(ep)))
		if rx == nil {
			continue
		}
		if m, _ := rx.FindStringMatch(title); m != nil {
			rs := []rune(title) // regexp2 indexes runes
			t := string(rs[:m.Index]) + fmt.Sprintf("%02d", ep-prev) + string(rs[m.Index+m.Length:])
			if !policy.Match(`(?i)\bS\d{1,2}(?:E\d+)?\b|season\s*\d|第.{1,2}季|\d+(?:st|nd|rd|th)\s*season`, t) {
				t = fmt.Sprintf("%s S%02d", t, season)
			}
			return t
		}
	}
	return title
}

func (e *Engine) absorb(j *Job, rows []indexer.Row, p *pair) int {
	src, kind := "prowlarr", "prowlarr"
	if p.Kind == "direct" {
		d := indexer.DirectByID(p.Ref)
		src, kind = d.ID, d.Kind
	} else if p.Kind == "anime" {
		kind = "direct"
	}
	var fresh []*Item
	for _, r := range rows {
		if !j.raw {
			if !identity(j.media, r.Title) {
				continue
			}
			if j.kind == "tv" && j.season != nil && *j.season > 0 && !j.merged() {
				r.Title = relabelAbs(r.Title, *j.season, j.media.SeasonEpisodes())
				if !seasonFits(r.Title, *j.season, j.media.Names) {
					continue
				}
			}
		}
		source := r.Site
		if source == "" {
			source = r.Indexer
		}
		if source == "" {
			source = src
		}
		it := NewItem(r, source, kind)
		if it == nil || j.seen[it.ID] {
			continue
		}
		j.seen[it.ID] = true
		fresh = append(fresh, it)
	}
	if len(fresh) == 0 {
		return 0
	}
	j.items = append(j.items, fresh...)
	e.rank(j)
	j.rv++
	return len(fresh)
}

// rank scores every item, marks the policy's picks as recommended and sorts (hub._rank / _score).
func (e *Engine) rank(j *Job) {
	pol := e.d.Policy()
	m := j.media
	mins := 0.0
	if m != nil {
		mins = m.RuntimeMinutes()
	}
	for _, it := range j.items {
		f := policy.Feat(it.Title, it.Size, it.Seeders, it.Episodes, pol)
		sc, why, ok := policy.Score(f, j.kind, pol, len(j.aired), mins)
		it.Score, it.Excluded, it.Recommended = nil, nil, false
		if !ok {
			x := strings.Join(why, "；")
			if x == "" {
				x = "被策略排除"
			}
			it.Excluded = &x
			it.Why = []string{}
		} else {
			v := float64(int(sc*10+0.5*sign(sc))) / 10
			it.Score, it.Why = &v, why
		}
		it.Tags = f.Tags()
		if it.Res == "" {
			it.Res = f.Res
		}
	}
	if m != nil && len(j.items) > 0 {
		names := append([]string{m.Title, m.OriginalTitle, m.EnTitle}, m.Names...)
		if len(names) > 15 {
			names = names[:15]
		}
		if j.kind == "movie" {
			for _, it := range j.items {
				if why := policy.YearConflict(it.Title, m.Year, names); why != "" && it.Excluded == nil {
					w := why
					it.Excluded, it.Score = &w, nil
				}
			}
		}
		cands := make([]policy.Cand, 0, len(j.items))
		for i, it := range j.items {
			cands = append(cands, policy.Cand{Idx: i, Title: it.Title, Size: it.Size, Seeders: it.Seeders, Episodes: append([]int(nil), it.Episodes...)})
		}
		in := policy.PickInput{Kind: j.kind, Names: names, EpMinutes: mins}
		if j.kind == "tv" {
			in.WantEps = j.aired
			if j.season != nil {
				in.Season = *j.season
				in.SeasonCount = m.SeasonEpisodes()
				in.SeasonNames = map[int]string{}
				for _, s := range m.Seasons {
					in.SeasonNames[s.SeasonNumber] = s.Name
					if s.SeasonNumber == *j.season && len(s.AirDate) >= 4 {
						in.SeasonYear, _ = strconv.Atoi(s.AirDate[:4])
					}
				}
				in.SeasonStarts = j.starts
			}
		} else {
			in.MovieYear = m.Year
		}
		for _, it := range j.items {
			it.EpOffset, it.SeasonStarts, it.MergedEpisodes = 0, nil, nil
		}
		for _, c := range policy.Pick(cands, pol, in).Chosen {
			it := j.items[c.Idx]
			it.Recommended = true
			if j.merged() && (c.EpOffset > 0 || len(c.SeasonStarts) > 0) {
				it.EpOffset, it.SeasonStarts, it.MergedEpisodes = c.EpOffset, c.SeasonStarts, c.Episodes
			}
		}
	}
	for _, it := range j.items {
		it.Have = 0
		if j.kind == "tv" {
			for _, ep := range it.LibEpisodes() {
				if j.have[ep] {
					it.Have++
				}
			}
		} else if len(j.have) > 0 {
			it.Have = 1
		}
	}
	sort.SliceStable(j.items, func(a, b int) bool {
		x, y := j.items[a], j.items[b]
		if (x.Excluded != nil) != (y.Excluded != nil) {
			return x.Excluded == nil
		}
		sx, sy := 0.0, 0.0
		if x.Score != nil {
			sx = *x.Score
		}
		if y.Score != nil {
			sy = *y.Score
		}
		if sx != sy {
			return sx > sy
		}
		return x.Seeders > y.Seeders
	})
}

func sign(x float64) float64 {
	if x < 0 {
		return -1
	}
	return 1
}

func (e *Engine) round(ctx context.Context, j *Job, todo []*pair) {
	j.mu.Lock()
	j.round++
	for _, p := range todo {
		p.State = "running"
	}
	j.bump()
	j.mu.Unlock()
	t0 := time.Now()
	rctx, cancel := context.WithTimeout(ctx, roundDeadline)
	defer cancel()
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8) // Prowlarr fans out to the site; keep the NAS calm
	for _, p := range todo {
		wg.Add(1)
		go func(p *pair) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-rctx.Done():
				return
			}
			defer func() { <-sem }()
			rows, raw, pageable, err := e.fetch(rctx, j, p)
			ms := time.Since(t0).Milliseconds()
			j.mu.Lock()
			defer j.mu.Unlock()
			if rctx.Err() != nil {
				return
			}
			if err != nil {
				s := err.Error()
				if len(s) > 160 {
					s = s[:160]
				}
				p.State, p.Err, p.MS = "error", &s, &ms
				j.bump()
				return
			}
			p.Page++
			p.Raw += raw
			var fresh []indexer.Row
			for _, r := range rows {
				if !j.rawSeen[rowKey(r)] {
					fresh = append(fresh, r)
				}
			}
			for _, r := range rows {
				j.rawSeen[rowKey(r)] = true
			}
			if raw > 0 && len(fresh) > 0 && pageable {
				p.State = "more"
			} else {
				p.State = "end"
			}
			if len(fresh) > 0 {
				p.Kept += e.absorb(j, fresh, p)
			}
			p.MS = &ms
			j.bump()
		}(p)
	}
	wg.Wait()
	end := "timeout"
	if ctx.Err() != nil {
		end = "cancelled"
	}
	j.mu.Lock()
	var bad []string
	for _, p := range todo {
		if p.State == "running" {
			p.State = end
		}
		if (p.State == "timeout" || p.State == "error") && len(bad) < 3 {
			bad = append(bad, fmt.Sprintf("%s「%s」%s", p.Name, p.Q, p.State))
		}
	}
	j.busy, j.touched, j.spent = false, time.Now(), j.spent+time.Since(j.t0)
	j.bump()
	n := len(j.items)
	j.mu.Unlock()
	slog.Info("search round", "mod", "search", "key", j.Key, "round", j.round, "pairs", len(todo), "ms", time.Since(t0).Milliseconds(), "items", n, "bad", strings.Join(bad, "；"))
}

var rankOrder = map[string]int{"running": 0, "queued": 0, "more": 1, "timeout": 2, "error": 3, "cancelled": 4, "end": 5}

// Poll returns the job state; wait>0 blocks until the version moves past v (≤ 25 s). Results only when they
// changed since rv.
func (e *Engine) Poll(ctx context.Context, id string, v, rv int, wait time.Duration) map[string]any {
	j := e.get(id)
	if j == nil {
		return map[string]any{"ok": false, "error": "搜索已过期，请重新搜索"}
	}
	j.mu.Lock()
	if wait > 0 && v == j.v {
		ch := j.changed
		j.mu.Unlock()
		select {
		case <-ch:
		case <-time.After(min(wait, 25*time.Second)):
		case <-ctx.Done():
		}
		j.mu.Lock()
	}
	defer j.mu.Unlock()
	j.touched = time.Now()
	type task struct {
		Name  string  `json:"name"`
		State string  `json:"state"`
		Pages int     `json:"pages"`
		Raw   int     `json:"raw"`
		Kept  int     `json:"kept"`
		MS    *int64  `json:"ms"`
		Error *string `json:"error"`
	}
	per := map[string]*task{}
	var order []string
	more := false
	for _, p := range j.pairs {
		t := per[p.Name]
		if t == nil {
			t = &task{Name: p.Name, State: p.State}
			per[p.Name] = t
			order = append(order, p.Name)
		}
		if rankOrder[p.State] < rankOrder[t.State] {
			t.State = p.State
		}
		t.Pages = max(t.Pages, p.Page)
		t.Raw += p.Raw
		t.Kept += p.Kept
		if p.MS != nil && (t.MS == nil || *p.MS > *t.MS) {
			t.MS = p.MS
		}
		if t.Error == nil {
			t.Error = p.Err
		}
		if p.State == "more" {
			more = true
		}
	}
	tasks := make([]*task, 0, len(order))
	for _, n := range order {
		tasks = append(tasks, per[n])
	}
	sort.SliceStable(tasks, func(a, b int) bool {
		if rankOrder[tasks[a].State] != rankOrder[tasks[b].State] {
			return rankOrder[tasks[a].State] < rankOrder[tasks[b].State]
		}
		return tasks[a].Name < tasks[b].Name
	})
	var notice any
	if len(j.notes) > 0 {
		notice = strings.Join(j.notes, "；")
	}
	out := map[string]any{"ok": true, "job": id, "v": j.v, "rv": j.rv, "busy": j.busy, "round": j.round, "cancelled": j.cancelled,
		"more": more, "elapsed": j.elapsed(), "error": j.err, "notice": notice, "tasks": tasks}
	if v == j.v || (rv == j.rv && j.rv > 0) {
		return out
	}
	mode := "smart"
	if j.raw {
		mode = "raw"
	}
	items := append([]*Item{}, j.items...)
	groups, sources := map[string]int{}, map[string]int{}
	for _, it := range items {
		if it.Group != "" {
			groups[it.Group]++
		}
		sources[it.Source]++
	}
	facet := func(m map[string]int) [][2]any {
		out := [][2]any{}
		for _, k := range indexer.SortedKeys(m) {
			out = append(out, [2]any{k, m[k]})
		}
		return out
	}
	out["mode"], out["season"], out["keywords"], out["results"] = mode, j.season, j.keywords, items
	out["groups"], out["sources"] = facet(groups), facet(sources)
	if j.media != nil {
		m := j.media
		have := []int{}
		for e := range j.have {
			have = append(have, e)
		}
		sort.Ints(have)
		seasons := map[string]int{}
		for _, s := range m.Seasons {
			seasons[fmt.Sprint(s.SeasonNumber)] = s.EpisodeCount
		}
		aired := j.aired
		if aired == nil {
			aired = []int{}
		}
		out["media"] = map[string]any{"tmdbid": m.TmdbID, "title": m.Title, "year": m.Year, "type": m.Kind(), "original_title": m.OriginalTitle,
			"poster": m.PosterPath, "seasons": seasons}
		out["library"] = map[string]any{"have": have, "aired": aired}
	} else {
		out["media"], out["library"] = nil, nil
	}
	return out
}

// Collect waits until the round finishes or budget passes, then returns the full snapshot (one-shot search).
func (e *Engine) Collect(ctx context.Context, id string, budget time.Duration, leave bool) map[string]any {
	end := time.Now().Add(max(3*time.Second, min(budget, 120*time.Second)))
	v := -1
	defer func() {
		if leave {
			if j := e.get(id); j != nil {
				j.mu.Lock()
				j.listeners = max(0, j.listeners-1)
				j.mu.Unlock()
			}
		}
	}()
	for {
		r := e.Poll(ctx, id, v, -1, max(100*time.Millisecond, time.Until(end)))
		if ok, _ := r["ok"].(bool); !ok {
			return r
		}
		busy, _ := r["busy"].(bool)
		round, _ := r["round"].(int)
		if (!busy && round >= 1) || time.Now().After(end) || ctx.Err() != nil {
			break
		}
		v, _ = r["v"].(int)
	}
	return e.Poll(ctx, id, -1, -1, 0)
}

// Results returns a copy of the current items (candidates for reselect / auto ingest).
func (e *Engine) Results(id string) ([]*Item, *tmdb.Media, []int) {
	j := e.get(id)
	if j == nil {
		return nil, nil, nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]*Item{}, j.items...), j.media, j.aired
}

// SourceOf: where a release (by hash) was found in a recent search ("" = not in one); a manual pick records it
// for 下载记录.
func (e *Engine) SourceOf(hash string) string {
	if hash == "" {
		return ""
	}
	e.mu.Lock()
	jobs := make([]*Job, 0, len(e.jobs))
	for _, j := range e.jobs {
		jobs = append(jobs, j)
	}
	e.mu.Unlock()
	for _, j := range jobs {
		j.mu.Lock()
		for _, it := range j.items {
			if it.ID == hash {
				j.mu.Unlock()
				return it.Source
			}
		}
		j.mu.Unlock()
	}
	return ""
}
