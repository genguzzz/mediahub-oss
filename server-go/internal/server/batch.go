package server

// 自动入库 / 批量入库 (port of the plugin's batch.py; POST /v1/ingest/auto, GET /v1/ingest/auto/{job}). One job
// handles one or more works; per season:
//   - complete in Emby (every aired episode there) → skipped, unless replace;
//   - mode subscribe, or mode auto and the season is airing → a subscription (its first search downloads what has
//     aired, so the batch does not download the same episodes a second time);
//   - otherwise the same progressive search the app uses, then the selection policy with the batch's full context
//     (season names and counts, the merged-season cour starts from TMDb air dates, sibling works, the season's
//     year, the other seasons of this run), keeping only picks that add episodes Emby does not have;
//   - dry_run reports the picks without submitting.
// The job answers in the plugin's shape ({status, results: [{item, media, seasons: [{season, action, chosen,
// top, missing}]}]}), which the app and the web UI read. When it ends the owner gets the 「📋 批量入库完成」
// summary.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/search"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

type autoWork struct {
	TmdbID  int    `json:"tmdbid"`
	Type    string `json:"type"`
	Seasons []int  `json:"seasons"`
}

type seasonRec struct {
	Season     *int             `json:"season"`
	Aired      int              `json:"aired"`
	Have       int              `json:"have"`
	Action     string           `json:"action"`
	Candidates int              `json:"candidates"`
	Chosen     []map[string]any `json:"chosen"`
	Top        []string         `json:"top"`
	Missing    []int            `json:"missing"`
	Starts     map[int]int      `json:"season_starts,omitempty"`
	Hashes     []string         `json:"hashes,omitempty"`
	TSearch    float64          `json:"t_search,omitempty"`
}

type workRec struct {
	Item     autoWork     `json:"item"`
	Media    string       `json:"media,omitempty"`
	Siblings []string     `json:"siblings,omitempty"`
	Seasons  []*seasonRec `json:"seasons"`
	Error    string       `json:"error,omitempty"`
	TTotal   float64      `json:"t_total"`
}

// autoJob is one batch run.
type autoJob struct {
	mu       sync.Mutex
	ID       string     `json:"id"`
	Status   string     `json:"status"` // running / done
	Mode     string     `json:"mode"`
	DryRun   bool       `json:"dry_run"`
	Replace  bool       `json:"replace"`
	Started  int64      `json:"started"`
	Finished int64      `json:"finished,omitempty"`
	Elapsed  int64      `json:"elapsed,omitempty"`
	Current  string     `json:"current"`
	Results  []*workRec `json:"results"`
}

// autoJobs: job id → *autoJob, kept for the app to read the result; finished jobs older than a day are dropped
// when the next job starts.
var autoJobs sync.Map

func pruneAutoJobs(before int64) {
	autoJobs.Range(func(k, v any) bool {
		j := v.(*autoJob)
		j.mu.Lock()
		old := j.Status == "done" && j.Finished < before
		j.mu.Unlock()
		if old {
			autoJobs.Delete(k)
		}
		return true
	})
}

// view copies the records under the lock (the workers keep writing them while the answer is encoded); their
// slices and maps are only ever replaced, never changed in place, so a shallow copy of each record is enough.
func (j *autoJob) view() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	results := make([]workRec, len(j.Results))
	for i, r := range j.Results {
		results[i] = *r
		results[i].Seasons = make([]*seasonRec, len(r.Seasons))
		for k, sr := range r.Seasons {
			c := *sr
			results[i].Seasons[k] = &c
		}
	}
	return map[string]any{"ok": true, "id": j.ID, "job": j.ID, "status": j.Status, "done": j.Status == "done", "mode": j.Mode,
		"dry_run": j.DryRun, "replace": j.Replace, "started": j.Started, "finished": j.Finished, "elapsed": j.Elapsed,
		"current": j.Current, "total": len(results), "results": results}
}

func (s *S) registerBatch(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/ingest/auto", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Items   []autoWork `json:"items"`
			Mode    string     `json:"mode"`
			Replace bool       `json:"replace"`
			DryRun  bool       `json:"dry_run"`
			autoWork
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		items := b.Items
		if len(items) == 0 && b.TmdbID != 0 {
			items = []autoWork{b.autoWork}
		}
		if len(items) == 0 || len(items) > 20 {
			return nil, httpx.BadRequest("")
		}
		for _, it := range items {
			if it.TmdbID <= 0 || (it.Type != "movie" && it.Type != "tv") {
				return nil, httpx.BadRequest("")
			}
		}
		if b.Mode == "" {
			b.Mode = "auto"
		}
		if b.Mode != "auto" && b.Mode != "download" && b.Mode != "subscribe" {
			return nil, httpx.BadRequest("mode 只能是 auto / download / subscribe")
		}
		if err := s.Pipe.Ready(); err != nil && b.Mode != "subscribe" && !b.DryRun {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		buf := make([]byte, 4)
		_, _ = rand.Read(buf)
		job := &autoJob{ID: hex.EncodeToString(buf), Status: "running", Mode: b.Mode, DryRun: b.DryRun, Replace: b.Replace,
			Started: time.Now().Unix(), Results: []*workRec{}}
		for _, it := range items {
			job.Results = append(job.Results, &workRec{Item: it, Seasons: []*seasonRec{}})
		}
		pruneAutoJobs(time.Now().Add(-24 * time.Hour).Unix())
		autoJobs.Store(job.ID, job)
		go s.runBatch(job)
		slog.Info("ingest auto", "mod", "server", "count", len(items), "job", job.ID, "mode", b.Mode, "dry", b.DryRun)
		return map[string]any{"ok": true, "job": job.ID}, nil
	}))
	mux.HandleFunc("GET /v1/ingest/auto/{job}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id := r.PathValue("job")
		if !autoJobID.MatchString(id) {
			return nil, httpx.BadRequest("") // Node answered 400 for anything that is not a job id
		}
		v, ok := autoJobs.Load(id)
		if !ok {
			return map[string]any{"ok": false, "error": "作业不存在"}, nil
		}
		return v.(*autoJob).view(), nil
	}))
}

var autoJobID = regexp.MustCompile(`^[0-9a-f]{8}$`)

func (s *S) runBatch(job *autoJob) {
	ctx := context.Background()
	sem := make(chan struct{}, 3) // a few works at once; each search fans out to every indexer already
	var wg sync.WaitGroup
	for _, rec := range job.Results {
		wg.Add(1)
		sem <- struct{}{}
		go func(rec *workRec) {
			defer func() { <-sem; wg.Done() }()
			t0 := time.Now()
			defer func() {
				if r := recover(); r != nil {
					slog.Error("batch work panic", "mod", "server", "err", r)
					job.mu.Lock()
					rec.Error = fmt.Sprint(r)
					job.mu.Unlock()
				}
				job.mu.Lock()
				rec.TTotal = float64(time.Since(t0).Milliseconds()/100) / 10
				job.mu.Unlock()
			}()
			s.batchWork(ctx, job, rec)
		}(rec)
	}
	wg.Wait()
	job.mu.Lock()
	job.Status, job.Finished = "done", time.Now().Unix()
	job.Elapsed = job.Finished - job.Started
	job.Current = ""
	var lines []string
	for _, r := range job.Results {
		name := r.Media
		if name == "" {
			name = fmt.Sprintf("TMDb %d", r.Item.TmdbID)
		}
		var acts []string
		for _, x := range r.Seasons {
			p := ""
			if x.Season != nil {
				p = fmt.Sprintf("S%d ", *x.Season)
			}
			acts = append(acts, p+x.Action)
		}
		line := strings.Join(acts, "；")
		if r.Error != "" {
			line = r.Error
		}
		lines = append(lines, "• "+name+"："+line)
	}
	n, el, dry := len(job.Results), job.Elapsed, job.DryRun
	job.mu.Unlock()
	if !dry {
		s.Notify.Send(fmt.Sprintf("📋 批量入库完成（%d 部，用时 %d 分 %d 秒）", n, el/60, el%60), cutRunes(strings.Join(lines, "\n"), 3500))
	}
	slog.Info("ingest auto done", "mod", "server", "job", job.ID, "works", n, "sec", el)
}

func cutRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func (s *S) batchWork(ctx context.Context, job *autoJob, rec *workRec) {
	w := rec.Item
	m, err := s.TMDb.Detail(ctx, w.Type, w.TmdbID)
	if err != nil {
		job.mu.Lock()
		rec.Error = "识别失败：" + err.Error()
		job.mu.Unlock()
		return
	}
	movie := w.Type == "movie"
	sibs := s.siblings(ctx, m)
	job.mu.Lock()
	rec.Media = fmt.Sprintf("%s (%s) TMDb %d", m.Title, m.Year, m.TmdbID)
	rec.Siblings = sibs
	job.mu.Unlock()
	var seasons []*int
	if movie {
		seasons = []*int{nil}
	} else {
		list := w.Seasons
		if len(list) == 0 {
			for _, sn := range m.Seasons {
				if sn.SeasonNumber > 0 {
					list = append(list, sn.SeasonNumber)
				}
			}
		}
		sort.Ints(list)
		for _, n := range list {
			n := n
			seasons = append(seasons, &n)
		}
	}
	// the seasons this run downloads (not complete yet): a multi-season pack covering only those is not marked down;
	// a season whose Emby state cannot be read is not downloaded (batchSeason reports it)
	var todo []int
	if !movie {
		for _, sn := range seasons {
			have, err := s.have(ctx, m, *sn)
			if err == nil && (job.Replace || len(have) < max(1, len(s.TMDb.Aired(ctx, m.TmdbID, *sn)))) {
				todo = append(todo, *sn)
			}
		}
	}
	for _, sn := range seasons {
		job.mu.Lock()
		job.Current = m.Title + tern(sn != nil, fmt.Sprintf(" S%d", derefInt(sn)), "")
		sr := &seasonRec{Season: sn, Chosen: []map[string]any{}, Top: []string{}, Missing: []int{}}
		rec.Seasons = append(rec.Seasons, sr)
		job.mu.Unlock()
		s.batchSeason(ctx, job, m, sn, sr, sibs, todo)
	}
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func tern[T any](c bool, a, b T) T {
	if c {
		return a
	}
	return b
}

// airing: future episodes, or the last one within 14 days of a show not marked ended (batch _airing).
func (s *S) airing(ctx context.Context, m *tmdb.Media, season int) bool {
	eps, err := s.TMDb.SeasonEpisodes(ctx, m.TmdbID, season)
	if err != nil {
		return false
	}
	last := ""
	for _, e := range eps {
		if e.AirDate > last {
			last = e.AirDate
		}
	}
	if last == "" {
		return false
	}
	today := time.Now().Format("2006-01-02")
	if last > today {
		return true
	}
	d, err := time.Parse("2006-01-02", last)
	return err == nil && time.Since(d) <= 14*24*time.Hour && m.Status != "Ended" && m.Status != "Canceled"
}

func (s *S) batchSeason(ctx context.Context, job *autoJob, m *tmdb.Media, sn *int, sr *seasonRec, sibs []string, todo []int) {
	movie := m.Kind() == "movie"
	set := func(fn func()) { job.mu.Lock(); fn(); job.mu.Unlock() }
	have, err := s.have(ctx, m, derefInt(sn))
	if err != nil {
		set(func() { sr.Action = err.Error() + "，没有下载" })
		return
	}
	var want []int
	airing := false
	if !movie {
		want = s.TMDb.Aired(ctx, m.TmdbID, *sn)
		airing = s.airing(ctx, m, *sn)
	}
	nHave := 0
	for _, e := range want {
		if have[e] {
			nHave++
		}
	}
	if movie {
		nHave = len(have)
	}
	set(func() { sr.Aired, sr.Have = len(want), nHave })
	subscribe := func() string {
		// any subscription of this season counts, whatever its start (the auto-subscribe helper starts a merged
		// cour at 13)
		if sn != nil {
			if ex := s.Subs.Subscribed(m.TmdbID, *sn); ex != nil {
				return fmt.Sprintf("已有订阅 #%d", ex.ID)
			}
		}
		if job.DryRun {
			return "将订阅（在播）"
		}
		res, err := s.Subs.Create(ctx, m.TmdbID, m.Kind(), m.Title, m.Year, sn, 1)
		if err != nil {
			return "订阅失败：" + err.Error()
		}
		if ex, _ := res["existing"].(bool); ex {
			return fmt.Sprintf("已有订阅 #%v", res["id"])
		}
		return fmt.Sprintf("已订阅 #%v（在播），订阅会下载已播出的集", res["id"])
	}
	complete := (movie && nHave > 0) || (!movie && len(want) > 0 && nHave >= len(want))
	if !job.Replace && complete {
		act := "已齐，跳过"
		if airing && job.Mode != "download" {
			act += "；" + subscribe()
		}
		set(func() { sr.Action = act })
		return
	}
	if job.Mode == "subscribe" || (job.Mode == "auto" && airing) {
		act := subscribe()
		set(func() { sr.Action = act })
		return
	}
	t0 := time.Now()
	jid, _, err := s.Search.Start(search.Params{Mode: "smart", TmdbID: m.TmdbID, Type: m.Kind(), Season: sn})
	if err != nil {
		set(func() { sr.Action = "搜索失败：" + err.Error() })
		return
	}
	s.Search.Collect(ctx, jid, 90*time.Second, true)
	items, _, _ := s.Search.Results(jid)
	set(func() { sr.TSearch = float64(time.Since(t0).Milliseconds()/100) / 10 })
	black := s.Pipe.Blacklist()
	var cands []policy.Cand
	var pool []*search.Item
	for _, it := range items {
		if it.Excluded != nil || black[it.ID] != nil || s.Pipe.Get(it.ID) != nil {
			continue
		}
		cands = append(cands, policy.Cand{Idx: len(pool), Title: it.Title, Size: it.Size, Seeders: it.Seeders, Episodes: append([]int(nil), it.Episodes...)})
		pool = append(pool, it)
	}
	in := policy.PickInput{Kind: m.Kind(), EpMinutes: m.RuntimeMinutes(), Siblings: sibs, WantSeasons: todo,
		Names: append([]string{m.Title, m.OriginalTitle, m.EnTitle}, m.Names...)}
	if len(in.Names) > 15 {
		in.Names = in.Names[:15]
	}
	merged := 0
	if movie {
		in.MovieYear = m.Year
	} else {
		in.WantEps, in.Season, in.SeasonCount = want, *sn, m.SeasonEpisodes()
		in.SeasonNames = map[int]string{}
		for _, x := range m.Seasons {
			in.SeasonNames[x.SeasonNumber] = x.Name
			if x.SeasonNumber == *sn && len(x.AirDate) >= 4 {
				fmt.Sscan(x.AirDate[:4], &in.SeasonYear)
			}
		}
		if m.MergedSeason() == *sn {
			merged = *sn
			in.SeasonStarts = s.TMDb.CourStarts(ctx, m.TmdbID, *sn)
			set(func() { sr.Starts = in.SeasonStarts })
		}
	}
	res := policy.Pick(cands, s.Policy(), in)
	// single episodes only fill what Emby lacks; a pack is taken when it adds something (or replace upgrades)
	var chosen []policy.Cand
	for _, c := range res.Chosen {
		if movie {
			chosen = append(chosen, c)
			continue
		}
		eps := c.Episodes
		pack := len(eps) == 0 || len(eps) >= 6
		if len(eps) == 0 {
			eps = want
		}
		adds := false
		for _, e := range eps {
			if !have[e] {
				adds = true
			}
		}
		if (pack && (job.Replace || adds)) || (!pack && adds) {
			chosen = append(chosen, c)
		}
	}
	top := []string{}
	for i, c := range res.Ranked {
		if i >= 6 {
			break
		}
		top = append(top, fmt.Sprintf("%6.1f %5.1fG %s", c.Score, c.Size/1e9, cutRunes(c.Title, 90)))
	}
	view := []map[string]any{}
	for _, c := range chosen {
		v := map[string]any{"title": c.Title, "score": c.Score, "why": c.Why, "size_gb": float64(int(c.Size/1e8)) / 10, "ep_offset": c.EpOffset}
		if len(c.SeasonStarts) > 0 {
			v["season_starts"] = c.SeasonStarts
		}
		view = append(view, v)
	}
	missing := res.Missing
	if missing == nil {
		missing = []int{}
	}
	set(func() { sr.Candidates, sr.Chosen, sr.Top, sr.Missing = len(cands), view, top, missing })
	if len(chosen) == 0 {
		set(func() { sr.Action = "没有符合策略的资源" })
		return
	}
	if job.DryRun {
		set(func() { sr.Action = "dry-run" })
		return
	}
	ok := 0
	var hashes []string
	var errs []string
	for _, c := range chosen {
		it := pool[c.Idx]
		pick := map[string]any{"by": "auto", "at": time.Now().Unix(), "title": it.Title, "site": it.Source, "candidates": len(cands), "score": c.Score, "why": c.Why}
		extra := pipeline.Meta{"pick": pick}
		if !movie {
			extra["episodes"] = toAnyInts(c.Episodes)
			// the folder is season s's (PlanWith); only a pick mapped into a merged season forces the season for
			// every file, since its files say 「S3」 (the plugin forced it for every pick, which also switched off
			// the absolute-number conversion of later seasons)
			if merged > 0 {
				extra["merged_season"] = merged
			}
			if merged > 0 && c.EpOffset > 0 {
				extra["ep_offset"] = c.EpOffset
			}
			if merged > 0 && len(c.SeasonStarts) > 0 {
				ss := map[string]any{}
				for k, v := range c.SeasonStarts {
					ss[fmt.Sprint(k)] = v
				}
				extra["season_starts"] = ss
			}
			if merged > 0 && (c.EpOffset > 0 || len(c.SeasonStarts) > 0) && len(c.Episodes) > 0 {
				mx := c.Episodes[0]
				for _, e := range c.Episodes {
					mx = max(mx, e)
				}
				extra["ep_max"] = mx
			}
		}
		h, _, err := s.Pipe.SubmitFor(ctx, m, sn, it.Magnet, it.Title, extra)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		ok++
		hashes = append(hashes, h)
	}
	act := fmt.Sprintf("已提交 %d/%d 个下载", ok, len(chosen))
	if len(errs) > 0 {
		act += "（" + cutRunes(errs[0], 80) + "）"
	}
	set(func() { sr.Action, sr.Hashes = act, hashes })
}

func toAnyInts(xs []int) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = x
	}
	return out
}

// siblings: names of other works found under the work's short name that are not ours (remakes, sequels, films
// of the same name), for policy.Pick to drop their releases (batch _siblings).
func (s *S) siblings(ctx context.Context, m *tmdb.Media) []string {
	short := policy.Split(`\s*[～~:：\-－—（(]\s*`, m.Title)[0]
	if strings.TrimSpace(short) == "" {
		return nil
	}
	hits, err := s.TMDb.Search(ctx, short, 1)
	if err != nil {
		slog.Warn("sibling search failed", "mod", "server", "title", short, "err", err)
		return nil
	}
	var ours []string
	for _, n := range append([]string{m.Title, m.OriginalTitle, m.EnTitle}, m.Names...) {
		if k := policy.Norm(n); k != "" {
			ours = append(ours, k)
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, h := range hits {
		if h.TmdbID == m.TmdbID {
			continue
		}
		for _, n := range []string{h.Title, h.OriginalTitle, h.EnTitle} {
			k := policy.Norm(n)
			if len([]rune(k)) < 5 || seen[n] {
				continue
			}
			inside := false
			for _, o := range ours {
				if strings.Contains(o, k) {
					inside = true
				}
			}
			if !inside {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	if len(out) > 12 {
		out = out[:12]
	}
	return out
}
