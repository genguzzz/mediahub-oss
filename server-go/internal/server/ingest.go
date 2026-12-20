package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/genguzzz/mediahub-oss/server-go/internal/adult"
	"github.com/genguzzz/mediahub-oss/server-go/internal/auth"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/images"
	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/search"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

func hashParam(r *http.Request) (string, error) {
	h := r.PathValue("hash")
	if !hashRx.MatchString(h) {
		return "", httpx.BadRequest("")
	}
	return h, nil
}

func optBody(r *http.Request, v any) error {
	if r.ContentLength == 0 {
		return nil
	}
	return httpx.Body(r, v)
}

// ---------- sources & search ----------

func (s *S) sources(ctx context.Context) map[string]any {
	out := []map[string]any{}
	for _, id := range indexer.SortedDirect() {
		d := indexer.DirectByID(id)
		out = append(out, map[string]any{"id": d.ID, "name": d.Name, "kind": d.Kind, "note": d.Note, "lang": d.Lang, "privacy": "public",
			"tags": orStrs(d.Tags), "desc": d.Desc, "paged": d.Paged, "enabled": true, "langName": indexer.LangName(d.Lang),
			"privacyName": "公开", "url": "", "definition": ""})
	}
	if s.Prow.Configured() {
		ix, err := s.Prow.Indexers(ctx)
		if err != nil {
			slog.Warn("prowlarr indexers failed", "mod", "server", "err", err)
		}
		down := map[int]string{}
		for _, st := range s.Prow.Statuses(ctx) {
			down[st.IndexerID] = st.DisabledTill
		}
		for _, i := range ix {
			if i.Protocol != "torrent" {
				continue
			}
			excluded := false
			for _, x := range s.Cfg.ExcludeIndexers {
				excluded = excluded || x == i.ID
			}
			row := map[string]any{"id": fmt.Sprintf("prowlarr:%d", i.ID), "pid": i.ID, "name": i.Name, "kind": "prowlarr",
				"enabled": i.Enable && !excluded, "prowlarrEnabled": i.Enable, "excluded": excluded, "downTill": down[i.ID],
				"note": indexer.PrivacyName(i.Privacy)}
			for k, v := range indexer.IndexerMeta(i) {
				row[k] = v
			}
			out = append(out, row)
		}
	}
	return map[string]any{"sources": out}
}

func orStrs(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

type searchBody struct {
	TmdbID   int      `json:"tmdbid"`
	Type     string   `json:"type"`
	Season   *int     `json:"season"`
	Keyword  string   `json:"keyword"`
	Keywords []string `json:"keywords"`
	Sources  []string `json:"sources"`
	Budget   float64  `json:"budget"`
	Force    bool     `json:"force"`
}

func (b searchBody) params() search.Params {
	kws := b.Keywords
	if b.Keyword != "" {
		kws = append([]string{b.Keyword}, kws...)
	}
	mode := "smart"
	if len(kws) > 0 || b.TmdbID == 0 {
		mode = "raw"
	}
	if mode == "raw" && len(b.Sources) == 0 {
		b.Sources = indexer.DefaultDirect
		b.Sources = append(append([]string{}, b.Sources...), "prowlarr")
	}
	return search.Params{Mode: mode, TmdbID: b.TmdbID, Type: map[bool]string{true: "movie", false: "tv"}[b.Type == "movie"],
		Season: b.Season, Keywords: kws, Sources: b.Sources, Force: b.Force}
}

func budget(v float64) time.Duration {
	if v < 3 {
		v = 40
	}
	return time.Duration(min(v, 120) * float64(time.Second))
}

func (s *S) registerSearch(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/sources", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return cache.Remember("sources", time.Minute, func() (map[string]any, error) { return s.sources(r.Context()), nil })
	}))
	mux.HandleFunc("GET /v1/prowlarr/catalog", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if !s.Prow.Configured() {
			return map[string]any{"ok": false, "error": "没有配置 Prowlarr"}, nil
		}
		return cache.Remember("prowlarr:catalog", 30*time.Minute, func() (map[string]any, error) { return s.Prow.Catalog(r.Context()) })
	}))
	mux.HandleFunc("POST /v1/prowlarr", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Action     string `json:"action"`
			Definition string `json:"definition"`
			ID         int    `json:"id"`
			Enable     bool   `json:"enable"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if !s.Prow.Configured() {
			return map[string]any{"ok": false, "error": "没有配置 Prowlarr"}, nil
		}
		var res map[string]any
		switch b.Action {
		case "add":
			res = s.Prow.Add(r.Context(), b.Definition)
		case "update":
			res = s.Prow.SetEnable(r.Context(), b.ID, b.Enable)
		case "delete":
			res = s.Prow.Delete(r.Context(), b.ID)
		default:
			return nil, httpx.BadRequest("")
		}
		cache.Forget("sources")
		cache.Forget("prowlarr:catalog")
		slog.Info("prowlarr indexer", "mod", "server", "action", b.Action, "id", b.ID, "def", b.Definition, "ok", res["ok"])
		return res, nil
	}))

	mux.HandleFunc("POST /v1/search", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b searchBody
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if b.TmdbID == 0 && b.Keyword == "" && len(b.Keywords) == 0 {
			return nil, httpx.Errf(400, "需要作品或关键词")
		}
		jid, _, err := s.Search.Start(b.params())
		if err != nil {
			return nil, httpx.Errf(400, "%v", err)
		}
		return s.Search.Collect(r.Context(), jid, budget(b.Budget), true), nil
	}))
	mux.HandleFunc("POST /v1/search/continue", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Job    string  `json:"job"`
			Next   bool    `json:"next"`
			Budget float64 `json:"budget"`
		}
		if err := httpx.Body(r, &b); err != nil || b.Job == "" {
			return nil, httpx.BadRequest("")
		}
		if b.Next {
			if res, _ := s.Search.More(b.Job); res["ok"] == false {
				return res, nil
			}
		}
		return s.Search.Collect(r.Context(), b.Job, budget(b.Budget), false), nil
	}))
	mux.HandleFunc("POST /v1/search/stream/more", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Job string `json:"job"`
		}
		if err := httpx.Body(r, &b); err != nil || b.Job == "" {
			return nil, httpx.BadRequest("")
		}
		return s.Search.More(b.Job)
	}))
	mux.HandleFunc("GET /v1/search/stream", j(s.searchStream))
}

const streamMax = 10 * time.Minute

func (s *S) searchStream(w http.ResponseWriter, r *http.Request) (any, error) {
	q := r.URL.Query()
	p := search.Params{Mode: q.Get("mode"), Type: q.Get("type"), Keywords: q["kw"], Sources: q["src"], Force: q.Get("force") == "1" || q.Get("force") == "true"}
	if p.Mode == "" {
		p.Mode = "smart"
	}
	if p.Type != "movie" {
		p.Type = "tv"
	}
	if v := q.Get("tmdbid"); v != "" {
		p.TmdbID, _ = strconv.Atoi(v)
	}
	if v := q.Get("season"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return nil, httpx.BadRequest("")
		}
		p.Season = &n
	}
	if (p.Mode == "raw" && (len(p.Keywords) == 0 || len(p.Sources) == 0)) || (p.Mode != "raw" && p.TmdbID == 0) {
		return nil, httpx.Errf(400, "智能搜索需要作品；按来源搜索需要关键词和来源")
	}
	jid, reused, err := s.Search.Start(p)
	if err != nil {
		return nil, httpx.Errf(502, "%v", err)
	}
	fl, _ := w.(http.Flusher)
	w.Header().Set("content-type", "text/event-stream; charset=utf-8")
	w.Header().Set("cache-control", "no-cache")
	w.Header().Set("x-accel-buffering", "no")
	w.WriteHeader(200)
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if fl != nil {
			fl.Flush()
		}
	}
	t0 := time.Now()
	defer func() {
		if s.Search.Leave(jid) {
			slog.Info("search stream closed, job cancelled", "mod", "search", "job", jid, "ms", time.Since(t0).Milliseconds())
		}
	}()
	send(map[string]any{"type": "job", "job": jid, "reused": reused})
	v, rv := -1, -1
	var last time.Time
	ctx := r.Context()
	for ctx.Err() == nil && time.Since(t0) < streamMax {
		if gap := 300*time.Millisecond - time.Since(last); gap > 0 {
			select {
			case <-time.After(gap):
			case <-ctx.Done():
				return httpx.Raw{}, nil
			}
		}
		res := s.Search.Poll(ctx, jid, v, rv, 20*time.Second)
		if res["ok"] != true {
			send(map[string]any{"type": "error", "error": res["error"]})
			break
		}
		if nv := res["v"].(int); nv != v {
			v = nv
			if _, has := res["results"]; has {
				rv = res["rv"].(int)
			}
			ev := map[string]any{"type": "update"}
			for k, x := range res {
				ev[k] = x
			}
			if m, ok := ev["media"].(map[string]any); ok {
				mm := map[string]any{}
				for k, x := range m {
					mm[k] = x
				}
				if pp, ok := mm["poster"].(*string); ok {
					mm["poster"] = images.TMDBPath(deref(pp), "")
				}
				ev["media"] = mm
			}
			send(ev)
			last = time.Now()
		} else if ctx.Err() == nil {
			fmt.Fprint(w, ": ping\n\n")
			if fl != nil {
				fl.Flush()
			}
		}
	}
	return httpx.Raw{}, nil
}

// ---------- ingest ----------

func (s *S) ingest(ctx context.Context, magnet, title string, tmdbid int, kind string, season *int, dry bool) (map[string]any, error) {
	m, err := s.TMDb.Detail(ctx, kind, tmdbid)
	if err != nil {
		return map[string]any{"ok": false, "error": "识别失败：" + err.Error()}, nil
	}
	if kind == "movie" {
		season = nil
	}
	dir, meta := s.Pipe.Plan(ctx, m, season)
	meta["pick"] = map[string]any{"by": "manual", "at": time.Now().Unix(), "title": title}
	if eps := indexer.ParseTitle(title).Episodes; len(eps) > 0 && kind == "tv" {
		meta["episodes"] = eps
	}
	warnings := []string{}
	if kind == "movie" {
		ns := []string{m.Title, m.OriginalTitle, m.EnTitle}
		if why := policy.YearConflict(title, m.Year, ns); why != "" {
			warnings = append(warnings, why+"，可能不是这部作品")
		}
	}
	if dry {
		return map[string]any{"ok": true, "dry_run": true, "dir": dir, "meta": meta, "warnings": warnings}, nil
	}
	h, err := s.Pipe.Submit(ctx, magnet, dir, title, meta)
	if err != nil {
		return map[string]any{"ok": false, "hash": h, "dir": dir, "error": err.Error()}, nil
	}
	return map[string]any{"ok": true, "hash": h, "dir": dir, "error": nil, "warnings": warnings}, nil
}

// autoJob: 自动入库 (one or several works): search each, submit the policy's picks; airing seasons get a subscription.
type autoJob struct {
	mu      sync.Mutex
	ID      string           `json:"job"`
	Done    bool             `json:"done"`
	Total   int              `json:"total"`
	Results []map[string]any `json:"results"`
	Started int64            `json:"started"`
}

var autoJobs sync.Map

var autoJobID = regexp.MustCompile(`^[0-9a-f]{8}$`) // a job id (Node: 400 for anything else)

func (s *S) runAuto(job *autoJob, items []autoWork) {
	ctx := context.Background()
	for _, w := range items {
		seasons := []*int{nil}
		if w.Type == "tv" {
			seasons = nil
			list := w.Seasons
			if len(list) == 0 {
				if m, err := s.TMDb.Detail(ctx, "tv", w.TmdbID); err == nil {
					for _, sn := range m.Seasons {
						if sn.SeasonNumber > 0 {
							list = append(list, sn.SeasonNumber)
						}
					}
				}
			}
			for _, n := range list {
				n := n
				seasons = append(seasons, &n)
			}
		}
		for _, sn := range seasons {
			res := s.autoOne(ctx, w, sn)
			job.mu.Lock()
			job.Results = append(job.Results, res)
			job.mu.Unlock()
		}
	}
	job.mu.Lock()
	job.Done = true
	job.mu.Unlock()
}

type autoWork struct {
	TmdbID  int    `json:"tmdbid"`
	Type    string `json:"type"`
	Seasons []int  `json:"seasons"`
}

func (s *S) autoOne(ctx context.Context, w autoWork, season *int) map[string]any {
	out := map[string]any{"tmdbid": w.TmdbID, "type": w.Type, "season": season}
	m, err := s.TMDb.Detail(ctx, w.Type, w.TmdbID)
	if err != nil {
		out["ok"], out["error"] = false, "识别失败："+err.Error()
		return out
	}
	out["title"] = m.Title
	if w.Type == "tv" && season != nil {
		aired := s.TMDb.Aired(ctx, w.TmdbID, *season)
		total := m.SeasonEpisodes()[*season]
		if total > 0 && len(aired) < total || m.Status == "Returning Series" && *season == maxSeason(m.Seasons) {
			res, err := s.Subs.Create(ctx, w.TmdbID, "tv", m.Title, m.Year, season, 1)
			out["ok"], out["action"] = err == nil, "subscribe"
			if err != nil {
				out["error"] = err.Error()
			} else {
				out["subscription"] = res["id"]
			}
			return out
		}
	}
	jid, _, err := s.Search.Start(search.Params{Mode: "smart", TmdbID: w.TmdbID, Type: w.Type, Season: season})
	if err != nil {
		out["ok"], out["error"] = false, err.Error()
		return out
	}
	s.Search.Collect(ctx, jid, 90*time.Second, true)
	items, _, _ := s.Search.Results(jid)
	black := s.Pipe.Blacklist()
	var hashes []string
	for _, it := range items {
		if !it.Recommended || black[it.ID] != nil || s.Pipe.Get(it.ID) != nil {
			continue
		}
		pick := map[string]any{"by": "auto", "at": time.Now().Unix(), "title": it.Title, "candidates": len(items)}
		if it.Score != nil {
			pick["score"], pick["why"] = *it.Score, it.Why
		}
		eps := make([]any, 0, len(it.Episodes))
		for _, e := range it.Episodes {
			eps = append(eps, e)
		}
		h, _, err := s.Pipe.SubmitFor(ctx, m, season, it.Magnet, it.Title, pipeline.Meta{"pick": pick, "episodes": eps})
		if err != nil {
			out["error"] = err.Error()
			continue
		}
		hashes = append(hashes, h)
		if w.Type == "movie" {
			break
		}
	}
	out["ok"], out["action"], out["hashes"] = len(hashes) > 0, "ingest", hashes
	if len(hashes) == 0 && out["error"] == nil {
		out["error"] = "没有符合选片策略的资源"
	}
	return out
}

func maxSeason(xs []tmdb.Season) int {
	m := 0
	for _, s := range xs {
		m = max(m, s.SeasonNumber)
	}
	return m
}

func (s *S) registerPipeline(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/ingest", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Kind   string `json:"kind"`
			Magnet string `json:"magnet"`
			Title  string `json:"title"`
			TmdbID int    `json:"tmdbid"`
			Type   string `json:"type"`
			Season *int   `json:"season"`
			DryRun bool   `json:"dryRun"`
		}
		if err := httpx.Body(r, &b); err != nil || !strings.HasPrefix(b.Magnet, "magnet:") {
			return nil, httpx.BadRequest("")
		}
		if b.Kind == "av" || b.Kind == "hentai" {
			if !auth.AdultAllowed(r.Context(), s.St) {
				return nil, httpx.Errf(403, "成人内容未开启")
			}
			if err := s.Pipe.Ready(); err != nil {
				return map[string]any{"ok": false, "error": err.Error()}, nil
			}
			if b.Kind == "hentai" {
				out := s.Hentai.Submit(r.Context(), b.Magnet, b.Title, 0)
				slog.Info("ingest", "mod", "server", "kind", "hentai", "ok", out["ok"])
				return out, nil
			}
			res := s.AV.Add(r.Context(), []string{b.Magnet}, b.DryRun, false)
			return avResult(res), nil
		}
		if b.TmdbID == 0 {
			return nil, httpx.Errf(400, "影视入库需要先选定作品")
		}
		out, err := s.ingest(r.Context(), b.Magnet, b.Title, b.TmdbID, map[bool]string{true: "movie", false: "tv"}[b.Type == "movie"], b.Season, b.DryRun)
		slog.Info("ingest", "mod", "server", "tmdbid", b.TmdbID, "season", b.Season, "dry", b.DryRun, "ok", out["ok"])
		return out, err
	}))
	mux.HandleFunc("POST /v1/ingest/auto", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Items []autoWork `json:"items"`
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
		if err := s.Pipe.Ready(); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		buf := make([]byte, 4)
		_, _ = rand.Read(buf)
		job := &autoJob{ID: hex.EncodeToString(buf), Total: len(items), Results: []map[string]any{}, Started: time.Now().Unix()}
		autoJobs.Store(job.ID, job)
		go s.runAuto(job, items)
		slog.Info("ingest auto", "mod", "server", "count", len(items), "job", job.ID)
		return map[string]any{"ok": true, "job": job.ID}, nil
	}))
	mux.HandleFunc("GET /v1/ingest/auto/{job}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id := r.PathValue("job")
		if !autoJobID.MatchString(id) {
			return nil, httpx.BadRequest("")
		}
		v, ok := autoJobs.Load(id)
		if !ok {
			return map[string]any{"ok": false, "error": "作业不存在"}, nil
		}
		job := v.(*autoJob)
		job.mu.Lock()
		defer job.mu.Unlock()
		return map[string]any{"ok": true, "job": job.ID, "done": job.Done, "total": job.Total, "results": job.Results, "started": job.Started}, nil
	}))

	mux.HandleFunc("GET /v1/pipeline", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		limit, err := httpx.Query(r).Int("limit", 60, 1, 300)
		if err != nil {
			return nil, err
		}
		out := s.Pipe.List(r.Context(), limit, true)
		if auth.AdultAllowed(r.Context(), s.St) {
			out["adult"] = s.AV.Rows(r.Context()) // inbox files no task knows (AV tasks are ordinary rows)
		}
		return out, nil
	}))
	mux.HandleFunc("POST /v1/pipeline/run", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		s.Pipe.Kick()
		return map[string]any{"ok": true}, nil
	}))
	mux.HandleFunc("POST /v1/pipeline/remove", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Hashes []string `json:"hashes"`
		}
		if err := httpx.Body(r, &b); err != nil || len(b.Hashes) == 0 || len(b.Hashes) > 200 {
			return nil, httpx.BadRequest("")
		}
		return s.Pipe.Remove(b.Hashes), nil
	}))
	mux.HandleFunc("POST /v1/pipeline/{hash}/retry", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hashParam(r)
		if err != nil {
			return nil, err
		}
		var b struct {
			Mode string `json:"mode"`
		}
		if err := optBody(r, &b); err != nil {
			return nil, err
		}
		if b.Mode == "" {
			b.Mode = "strm"
		}
		if !contains([]string{"strm", "buffer", "offline"}, b.Mode) {
			return nil, httpx.BadRequest("")
		}
		return s.Pipe.Retry(r.Context(), h, b.Mode), nil
	}))
	mux.HandleFunc("POST /v1/pipeline/{hash}/cancel", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hashParam(r)
		if err != nil {
			return nil, err
		}
		return s.Pipe.Cancel(r.Context(), []string{h}), nil
	}))
	mux.HandleFunc("POST /v1/pipeline/{hash}/delete", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hashParam(r)
		if err != nil {
			return nil, err
		}
		var b struct {
			Files bool `json:"files"`
		}
		if err := optBody(r, &b); err != nil {
			return nil, err
		}
		return s.Pipe.Delete(r.Context(), h, b.Files), nil
	}))
	mux.HandleFunc("GET /v1/pipeline/{hash}/events", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hashParam(r)
		if err != nil {
			return nil, err
		}
		return s.Pipe.TaskEvents(h), nil
	}))
	mux.HandleFunc("GET /v1/pipeline/{hash}/files", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hashParam(r)
		if err != nil {
			return nil, err
		}
		return s.Pipe.Files(r.Context(), h), nil
	}))
	mux.HandleFunc("GET /v1/pipeline/{hash}/candidates", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hashParam(r)
		if err != nil {
			return nil, err
		}
		return s.candidates(r.Context(), h), nil
	}))
	mux.HandleFunc("POST /v1/pipeline/{hash}/reselect", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hashParam(r)
		if err != nil {
			return nil, err
		}
		var b struct {
			Magnet string `json:"magnet"`
			Title  string `json:"title"`
			Buffer bool   `json:"buffer"`
		}
		if err := httpx.Body(r, &b); err != nil || !strings.HasPrefix(b.Magnet, "magnet:") {
			return nil, httpx.BadRequest("")
		}
		res, err := s.Pipe.Reselect(r.Context(), h, b.Magnet, b.Title, b.Buffer)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		slog.Info("reselect", "mod", "server", "hash", h[:8], "next", res["hash"], "buffer", b.Buffer)
		return res, nil
	}))
	// A task landed under the wrong work: move its 115 files to another work's folder and rebuild the strm.
	mux.HandleFunc("POST /v1/pipeline/{hash}/retarget", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hashParam(r)
		if err != nil {
			return nil, err
		}
		var b struct {
			TmdbID int    `json:"tmdbid"`
			Type   string `json:"type"`
			Season *int   `json:"season"`
			DryRun bool   `json:"dryRun"`
		}
		if err := httpx.Body(r, &b); err != nil || b.TmdbID <= 0 || (b.Type != "movie" && b.Type != "tv") || (b.Season != nil && *b.Season < 0) {
			return nil, httpx.BadRequest("")
		}
		m, err := s.TMDb.Detail(r.Context(), b.Type, b.TmdbID)
		if err != nil {
			return map[string]any{"ok": false, "error": "TMDb 识别失败：" + err.Error()}, nil
		}
		res, err := s.Pipe.Retarget(r.Context(), h, m, b.Season, b.DryRun)
		slog.Info("retarget", "mod", "server", "hash", h[:8], "tmdbid", b.TmdbID, "dry", b.DryRun, "err", err)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		return res, nil
	}))
	mux.HandleFunc("GET /v1/blacklist", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.Pipe.BlacklistView(), nil }))
	mux.HandleFunc("POST /v1/blacklist/remove", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Hashes []string `json:"hashes"`
		}
		if err := httpx.Body(r, &b); err != nil || len(b.Hashes) == 0 {
			return nil, httpx.BadRequest("")
		}
		n := 0
		bl := s.Pipe.Blacklist()
		for _, h := range b.Hashes {
			if bl[strings.ToLower(h)] != nil {
				s.Pipe.BlacklistDrop(h)
				n++
			}
		}
		return map[string]any{"ok": true, "removed": n}, nil
	}))
	// AV: 番号 / magnets (sukebei picks the release for a 番号), MDC inbox entries no task knows, retry of MDC failures
	mux.HandleFunc("POST /v1/av/add", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Items  []string `json:"items"`
			DryRun bool     `json:"dryRun"`
			Force  bool     `json:"force"`
		}
		if err := httpx.Body(r, &b); err != nil || len(b.Items) == 0 || len(b.Items) > 50 {
			return nil, httpx.BadRequest("")
		}
		if err := s.Pipe.Ready(); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		return avResult(s.AV.Add(r.Context(), b.Items, b.DryRun, b.Force)), nil
	}))
	mux.HandleFunc("POST /v1/av/cancel", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Key   string `json:"key"`
			Files bool   `json:"files"`
		}
		if err := httpx.Body(r, &b); err != nil || b.Key == "" || len(b.Key) > 400 {
			return nil, httpx.BadRequest("")
		}
		return s.AV.Cancel(r.Context(), b.Key, b.Files), nil
	}))
	mux.HandleFunc("POST /v1/av/retry", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Name string `json:"name"`
		}
		_ = httpx.Body(r, &b)
		if !s.AV.Configured() {
			return map[string]any{"ok": false, "error": "未配置 MDC：设置 MDC_URL"}, nil
		}
		n, err := s.AV.Retry(r.Context(), b.Name)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		slog.Info("av retry", "mod", "server", "name", b.Name, "requeued", n)
		return map[string]any{"ok": true, "requeued": n}, nil
	}))
	// 里番: follow list, its jobs, naming the Bangumi subject of a task, importing the plugin's state
	mux.HandleFunc("GET /v1/hentai", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return s.Hentai.Status(), nil
	}))
	mux.HandleFunc("POST /v1/hentai/follow", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Titles []string `json:"titles"`
			Search *bool    `json:"search"`
		}
		if err := httpx.Body(r, &b); err != nil || len(b.Titles) == 0 || len(b.Titles) > 100 {
			return nil, httpx.BadRequest("")
		}
		added := s.Hentai.Follow(b.Titles)
		out := map[string]any{"ok": true, "added": added}
		if b.Search == nil || *b.Search {
			rep, err := s.Hentai.Search(r.Context(), true, b.Titles)
			out["report"] = rep
			if err != nil {
				out["error"] = err.Error()
			}
		}
		return out, nil
	}))
	mux.HandleFunc("POST /v1/hentai/run", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			RSS    bool `json:"rss"`
			Search bool `json:"search"`
		}
		_ = httpx.Body(r, &b)
		out := map[string]any{"ok": true}
		if b.RSS {
			n, err := s.Hentai.RSS(r.Context(), true)
			out["rss"] = n
			if err != nil {
				out["ok"], out["error"] = false, err.Error()
			}
		}
		if b.Search {
			rep, err := s.Hentai.Search(r.Context(), true, nil)
			out["report"] = rep
			if err != nil {
				out["ok"], out["error"] = false, err.Error()
			}
		}
		return out, nil
	}))
	mux.HandleFunc("POST /v1/pipeline/{hash}/bangumi", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h := r.PathValue("hash")
		var b struct {
			ID int `json:"id"`
		}
		if err := httpx.Body(r, &b); err != nil || b.ID <= 0 || !hashRx.MatchString(h) {
			return nil, httpx.BadRequest("")
		}
		out := s.Hentai.SetBangumi(r.Context(), h, b.ID)
		slog.Info("hentai bangumi set", "mod", "server", "task", h[:8], "id", b.ID, "ok", out["ok"])
		return out, nil
	}))
	mux.HandleFunc("POST /v1/hentai/import", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Downloaded map[string]*adult.Series `json:"downloaded"`
			Catalog    []adult.CatalogEntry     `json:"catalog"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, httpx.BadRequest("")
		}
		n, m := s.Hentai.Import(b.Downloaded, b.Catalog)
		return map[string]any{"ok": true, "series": n, "catalog": m}, nil
	}))
}

// avResult: one submit result list → ok when anything went through, else the reasons.
func avResult(res []map[string]any) map[string]any {
	ok := false
	var why []string
	for _, r := range res {
		if r["ok"] == true {
			ok = true
		}
		if e, _ := r["error"].(string); e != "" {
			who, _ := r["code"].(string)
			if who == "" {
				who, _ = r["item"].(string)
			}
			why = append(why, who+"："+e)
		}
	}
	out := map[string]any{"ok": ok, "results": res}
	if !ok {
		out["error"] = strings.Join(why, "；")
		if len(why) == 0 {
			out["error"] = "没有可提交的条目"
		}
	}
	return out
}

// candidates: other releases for the same work / season / episodes, scored; current and blacklisted marked.
func (s *S) candidates(ctx context.Context, h string) map[string]any {
	t := s.Pipe.Get(h)
	if t == nil {
		return map[string]any{"ok": false, "error": "任务不存在"}
	}
	tmdbid, ok := t.Meta.Int("tmdbid")
	if !ok {
		return map[string]any{"ok": false, "error": "这个任务没有 TMDb 作品信息，请用发现页搜索后提交"}
	}
	kind := map[bool]string{true: "movie", false: "tv"}[t.Meta.Str("type") == "电影"]
	var season *int
	if v, ok := t.Meta.Int("merged_season"); ok {
		season = &v
	} else if v, ok := t.Meta.Int("season"); ok {
		season = &v
	}
	jid, _, err := s.Search.Start(search.Params{Mode: "smart", TmdbID: tmdbid, Type: kind, Season: season})
	if err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	snap := s.Search.Collect(ctx, jid, 60*time.Second, true)
	items, _, _ := s.Search.Results(jid)
	eps := t.Meta.Ints("episodes")
	if len(eps) == 0 && kind == "tv" {
		eps = indexer.ParseTitle(first(t.Name, t.Title)).Episodes
	}
	want := map[int]bool{}
	for _, e := range eps {
		want[e] = true
	}
	bl := s.Pipe.Blacklist()
	rows := []map[string]any{}
	for _, it := range items {
		if kind == "tv" && len(want) > 0 && len(it.Episodes) > 0 {
			hit := false
			for _, e := range it.Episodes {
				hit = hit || want[e]
			}
			if !hit {
				continue
			}
		}
		b, _ := json.Marshal(it)
		var row map[string]any
		_ = json.Unmarshal(b, &row)
		row["current"] = it.ID == h
		row["blacklisted"] = nil
		if e := bl[it.ID]; e != nil {
			row["blacklisted"] = e.Reason
		}
		rows = append(rows, row)
		if len(rows) >= 40 {
			break
		}
	}
	if eps == nil {
		eps = []int{}
	}
	return map[string]any{"ok": true, "task": map[string]any{"hash": h, "title": t.Meta.Str("title"), "season": season, "episodes": eps, "name": t.Name},
		"elapsed": snap["elapsed"], "results": rows}
}

func first(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// ---------- subscriptions ----------

func (s *S) registerSubs(mux *http.ServeMux) {
	s.Subs.PosterURL = func(p *string) *string { return images.PosterPath(deref(p)) }
	mux.HandleFunc("GET /v1/subscriptions", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		out := []map[string]any{}
		for _, x := range s.Subs.List() {
			v := x.View()
			v["poster"] = images.PosterPath(deref(x.Poster))
			out = append(out, v)
		}
		return map[string]any{"items": out}, nil
	}))
	mux.HandleFunc("POST /v1/subscriptions", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			TmdbID       int    `json:"tmdbid"`
			Type         string `json:"type"`
			Title        string `json:"title"`
			Year         string `json:"year"`
			Season       *int   `json:"season"`
			StartEpisode int    `json:"startEpisode"`
		}
		if err := httpx.Body(r, &b); err != nil || b.TmdbID <= 0 || (b.Type != "movie" && b.Type != "tv") || b.Title == "" {
			return nil, httpx.BadRequest("")
		}
		res, err := s.Subs.Create(r.Context(), b.TmdbID, b.Type, b.Title, b.Year, b.Season, b.StartEpisode)
		if err != nil {
			return map[string]any{"ok": false, "message": err.Error(), "id": nil}, nil
		}
		return res, nil
	}))
	// What the background subscription jobs did last: the RSS check and the auto-subscribe helper.
	mux.HandleFunc("GET /v1/subscriptions/status", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]any{
			"search": map[string]any{"everyMin": s.Cfg.SubscribeEvery},
			"rss":    map[string]any{"everyMin": s.Cfg.RSSEvery, "last": s.Subs.RSSLast()},
			"auto": map[string]any{"source": s.Cfg.AutoSubscribe, "enabled": s.Cfg.AutoSubscribe != "", "maxTotal": s.Cfg.SubMaxTotal,
				"block": s.Cfg.SubBlock, "last": s.Subs.AutoLast()},
		}, nil
	}))
	mux.HandleFunc("POST /v1/subscriptions/rss/run", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		go s.Subs.RSSOnce(context.Background())
		return map[string]any{"ok": true, "message": "已开始检查 RSS，结果见订阅状态"}, nil
	}))
	mux.HandleFunc("POST /v1/subscriptions/auto/run", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if s.Cfg.AutoSubscribe == "" {
			return map[string]any{"ok": false, "message": "自动订阅没有开启（设置 AUTO_SUBSCRIBE=bangumi）"}, nil
		}
		go s.Subs.AutoRun(context.Background())
		return map[string]any{"ok": true, "message": "已开始自动订阅，结果见订阅状态"}, nil
	}))
	mux.HandleFunc("DELETE /v1/subscriptions/{id}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathInt(r, "id")
		if err != nil {
			return nil, err
		}
		return s.Subs.Delete(id), nil
	}))
	mux.HandleFunc("GET /v1/subscriptions/{id}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathInt(r, "id")
		if err != nil {
			return nil, err
		}
		return s.Subs.Detail(r.Context(), id), nil
	}))
	mux.HandleFunc("POST /v1/subscriptions/{id}/search", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathInt(r, "id")
		if err != nil {
			return nil, err
		}
		if s.Subs.Get(id) == nil {
			return map[string]any{"ok": false, "message": "订阅不存在"}, nil
		}
		go func() {
			if n, err := s.Subs.SearchNow(context.Background(), id); err != nil {
				slog.Warn("subscription search failed", "mod", "subscribe", "id", id, "err", err)
			} else {
				slog.Info("subscription searched", "mod", "subscribe", "id", id, "submitted", n)
			}
		}()
		return map[string]any{"ok": true, "message": "已开始搜索"}, nil
	}))
	// History: what was submitted (newest first), from the task records.
	mux.HandleFunc("GET /v1/history", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		page, err := httpx.Query(r).Int("page", 1, 1, 1000)
		if err != nil {
			return nil, err
		}
		tasks := s.Pipe.Load()
		hs := make([]string, 0, len(tasks))
		for h := range tasks {
			hs = append(hs, h)
		}
		sort.Slice(hs, func(a, b int) bool { return tasks[hs[a]].Added > tasks[hs[b]].Added })
		out := []map[string]any{}
		for i := (page - 1) * 30; i < len(hs) && i < page*30; i++ {
			t := tasks[hs[i]]
			var tmdbid any
			if v, ok := t.Meta.Int("tmdbid"); ok {
				tmdbid = v
			}
			se := ""
			if v, ok := t.Meta.Int("season"); ok {
				se = fmt.Sprintf("S%02d", v)
			}
			out = append(out, map[string]any{"id": i + 1, "title": t.Meta.Str("title"), "year": t.Meta.Str("year"), "type": kindOf(t.Meta.Str("type")),
				"se": se, "poster": nil, "torrent": first(t.Name, t.Title), "site": "", "date": time.Unix(t.Added, 0).Format("2006-01-02 15:04:05"),
				"by": Meta(t.Meta).pickBy(), "hash": hs[i], "path": t.Dir, "source": "themoviedb", "sourceId": t.Meta.Str("tmdbid"), "tmdbid": tmdbid})
		}
		return map[string]any{"items": out}, nil
	}))
}

type Meta pipeline.Meta

func (m Meta) pickBy() string {
	if p, ok := m["pick"].(map[string]any); ok {
		if b, ok := p["by"].(string); ok {
			return b
		}
	}
	return ""
}

// ---------- overview, health, stats ----------

func (s *S) overview(ctx context.Context) map[string]any {
	errs := []string{}
	pl := s.Pipe.List(ctx, 40, false)
	down, waiting, failed := 0, 0, 0
	for _, t := range pl["tasks"].([]map[string]any) {
		st := t["status"]
		switch {
		case st == "downloading" || st == "buffer":
			down++
		case st == "uploaded" || (st == "done" && t["emby"] == nil):
			waiting++
		}
		if t["failed"] == true {
			failed++
		}
	}
	out := map[string]any{"pipeline": map[string]any{"downloading": down, "waiting": waiting, "failed": failed, "av": len(s.AV.Rows(ctx))},
		"qb": nil, "emby": nil, "subscriptions": len(s.Subs.List())}
	if s.QB.Configured() {
		if q, err := s.qbSummary(ctx); err == nil {
			out["qb"] = q
		} else {
			errs = append(errs, err.Error())
		}
	}
	if s.Emby.Configured() {
		if a, err := s.embyActivity(ctx); err == nil {
			out["emby"] = map[string]any{"running": a["running"]}
		} else {
			errs = append(errs, err.Error())
		}
	}
	out["errors"] = errs
	return out
}

var (
	healthMu      sync.Mutex
	healthCache   map[string]any
	healthRunning bool
	statsMu       sync.Mutex
	statsCache    map[string]any
	statsRunning  bool
)

const healthEvery = 6 * time.Hour

func (s *S) statsDir() string { return filepath.Join(s.Cfg.DataDir, "stats") }

// runHealth: the read-only scan (概览 → 需要处理).
func (s *S) runHealth(ctx context.Context) map[string]any {
	healthMu.Lock()
	if healthRunning {
		healthMu.Unlock()
		return healthCache
	}
	healthRunning = true
	healthMu.Unlock()
	defer func() { healthMu.Lock(); healthRunning = false; healthMu.Unlock() }()
	nowT := time.Now().Unix()
	checks := []map[string]any{}
	errs := []string{}
	add := func(key, title string, items []map[string]any, sev, hint string) {
		n := len(items)
		if items == nil {
			items = []map[string]any{}
		}
		if len(items) > 50 {
			items = items[:50]
		}
		checks = append(checks, map[string]any{"key": key, "title": title, "severity": sev, "count": n, "hint": hint, "items": items})
	}
	tasks := s.Pipe.Load()
	row := func(h string, t *pipeline.Task, detail string) map[string]any {
		title := t.Meta.Str("title")
		if title == "" {
			title = t.Dir[strings.LastIndex(t.Dir, "/")+1:]
		}
		return map[string]any{"id": h, "title": title, "detail": detail, "task": h}
	}
	var unconf, stalled, failedRows []map[string]any
	for h, t := range tasks {
		if t.Status == "done" && t.Emby <= 0 && (t.Emby < 0 || nowT-t.Done > 1800) {
			d := fmt.Sprintf("已等 %d 分钟", (nowT-t.Done)/60)
			if t.Emby < 0 {
				d = "Emby 未能刮削"
			}
			unconf = append(unconf, row(h, t, d))
		}
		if t.Status == "downloading" && t.Stalled != 0 {
			stalled = append(stalled, row(h, t, t.Name))
		}
		if contains([]string{"too-big", "dead", "no-video", "strm-failed", "needs-id"}, t.Status) && nowT-t.Added < 14*86400 {
			failedRows = append(failedRows, row(h, t, t.Status))
		}
	}
	add("unconfirmed", "入库后还没刮削确认", unconf, "warn", "点「核对」立即按 Emby 现状确认；还不行就在任务详情里重新生成 strm")
	add("stalled", "下载不动", stalled, "warn", "在任务详情里改用 NAS 缓冲或换资源")
	add("failed", "失败的任务", failedRows, "error", "近 14 天；在任务详情里换资源或重试")
	if at := s.Pipe.RoundAt; at != 0 && nowT-at > 15*60 {
		add("stuck", "下载跟踪卡住", []map[string]any{{"id": "track", "title": fmt.Sprintf("一轮跟踪已运行 %d 分钟", (nowT-at)/60), "detail": ""}}, "error", "卡住期间下载完成的任务都不会继续；看服务端日志，必要时重启")
	}
	// subscription jobs: feeds that failed in the last RSS check, and an auto-subscribe run that failed
	var subJobs []map[string]any
	if l := s.Subs.RSSLast(); l != nil {
		for i, e := range l.Errors {
			subJobs = append(subJobs, map[string]any{"id": fmt.Sprintf("rss-%d", i), "title": "RSS 检查", "detail": e})
		}
	}
	if a := s.Subs.AutoLast(); a != nil && a.Error != "" && s.Cfg.AutoSubscribe != "" {
		subJobs = append(subJobs, map[string]any{"id": "auto", "title": "自动订阅", "detail": a.Error})
	}
	// AV / 里番
	var mdcRows []map[string]any
	for h, t := range tasks {
		if t.Meta.Str("kind") == "av" && t.Status == "scrape-failed" {
			mdcRows = append(mdcRows, row(h, t, t.FailReason))
		}
	}
	add("mdc_failed", "AV 刮削失败", mdcRows, "error", "在任务详情里点「重新刮削」；番号认错时先在 MDC 网页里改名")
	var inboxRows []map[string]any
	for _, e := range s.AV.Orphans(ctx) {
		inboxRows = append(inboxRows, map[string]any{"id": e.Name, "title": e.Name, "detail": "在 MDC 收件箱里，没有任务管它（接手前留下的）"})
	}
	add("av_inbox", "AV 收件箱里没人管的文件", inboxRows, "warn", "入库页 AV 行点「重新刮削」交给 MDC，或移除")
	if bad, err := s.Hentai.Unidentified(ctx); err != nil {
		errs = append(errs, "里番库："+err.Error())
	} else {
		add("hentai_ids", "里番没按 Bangumi ID 识别", bad, "warn", "点「识别」按目录名里的 bangumiid 识别")
	}
	add("subscribe_jobs", "订阅后台出错", subJobs, "warn", "看订阅页的状态和服务端日志（mod=subscribe）；Prowlarr 索引器出错在 Prowlarr 里处理")
	if s.Emby.Configured() {
		var miss []map[string]any
		for start := 0; start < 40000; start += 2000 {
			var r struct {
				Items []struct {
					Id, Name, Path string
					ImageTags      map[string]string
				}
			}
			if err := s.Emby.Get(ctx, "/Items", map[string][]string{"Recursive": {"true"}, "IncludeItemTypes": {"Movie,Series"}, "Fields": {"Path"},
				"StartIndex": {strconv.Itoa(start)}, "Limit": {"2000"}}, &r); err != nil {
				errs = append(errs, "Emby："+err.Error())
				break
			}
			for _, it := range r.Items {
				if it.ImageTags["Primary"] == "" {
					lib := strings.SplitN(strings.TrimPrefix(it.Path, strings.TrimRight(s.Cfg.EmbyLibRoot, "/")+"/"), "/", 2)[0]
					miss = append(miss, map[string]any{"id": it.Id, "title": it.Name, "detail": lib, "emby": it.Id})
				}
			}
			if len(r.Items) < 2000 {
				break
			}
		}
		add("no_poster", "缺海报", miss, "info", "在 Emby 详情里「识别」或长按反馈")
	}
	// strm that clients cannot open: Emby's stored stream URL (what go-emby2openlist redirects the client to)
	// pointing at an internal address, e.g. after OPENLIST_PUBLIC was left at the container name
	var unplayable []map[string]any
	if why := s.Cfg.OpenListPublicProblem(); why != "" {
		unplayable = append(unplayable, map[string]any{"id": "config", "title": "配置", "detail": why})
	}
	if s.Emby.Configured() {
		byWhy := map[string]int{}
		for start := 0; start < 100000; start += 2000 {
			var r struct {
				Items []struct {
					Id, Name, SeriesName, SeriesId string
					MediaSources                   []struct{ Path string }
				}
			}
			if err := s.Emby.Get(ctx, "/Items", map[string][]string{"Recursive": {"true"}, "IncludeItemTypes": {"Movie,Episode,Video"}, "Fields": {"MediaSources"},
				"EnableImages": {"false"}, "StartIndex": {strconv.Itoa(start)}, "Limit": {"2000"}}, &r); err != nil {
				errs = append(errs, "Emby："+err.Error())
				break
			}
			for _, it := range r.Items {
				if len(it.MediaSources) == 0 || !strings.HasPrefix(it.MediaSources[0].Path, "http") {
					continue
				}
				why := config.InternalURL(it.MediaSources[0].Path)
				if why == "" {
					continue
				}
				// one row per series: a season of bad strm is one problem
				id, title := it.Id, it.Name
				if it.SeriesId != "" {
					id, title = it.SeriesId, it.SeriesName
				}
				if byWhy[id]++; byWhy[id] == 1 {
					unplayable = append(unplayable, map[string]any{"id": id, "title": title, "detail": "strm 地址" + why, "emby": id})
				}
			}
			if len(r.Items) < 2000 {
				break
			}
		}
	}
	add("strm_internal", "strm 地址客户端打不开", unplayable, "error", "Emby 里能看到但 iPhone 和 Emby 客户端都播不了；改好 OPENLIST_PUBLIC 后重新生成这些条目的 strm，再在 Emby 里刷新")
	total := 0
	for _, c := range checks {
		if c["severity"] != "info" {
			total += c["count"].(int)
		}
	}
	h := map[string]any{"ok": true, "at": nowT, "checks": checks, "errors": errs, "total": total}
	healthMu.Lock()
	healthCache = h
	healthMu.Unlock()
	_ = os.MkdirAll(s.statsDir(), 0o755)
	if b, err := json.Marshal(h); err == nil {
		_ = os.WriteFile(filepath.Join(s.statsDir(), "health.json"), b, 0o644)
	}
	return h
}

func (s *S) healthLoop(ctx context.Context) {
	if b, err := os.ReadFile(filepath.Join(s.statsDir(), "health.json")); err == nil {
		var h map[string]any
		if json.Unmarshal(b, &h) == nil {
			healthMu.Lock()
			healthCache = h
			healthMu.Unlock()
		}
	}
	if b, err := os.ReadFile(filepath.Join(s.statsDir(), "latest.json")); err == nil {
		var st map[string]any
		if json.Unmarshal(b, &st) == nil {
			statsMu.Lock()
			statsCache = st
			statsMu.Unlock()
		}
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(time.Minute):
	}
	t := time.NewTicker(healthEvery)
	defer t.Stop()
	for {
		s.runHealth(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func healthAt() int64 {
	healthMu.Lock()
	defer healthMu.Unlock()
	if healthCache == nil {
		return 0
	}
	switch v := healthCache["at"].(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	}
	return 0
}

func (s *S) refreshStats(ctx context.Context) map[string]any {
	statsMu.Lock()
	if statsRunning {
		c := statsCache
		statsMu.Unlock()
		return c
	}
	statsRunning = true
	statsMu.Unlock()
	defer func() { statsMu.Lock(); statsRunning = false; statsMu.Unlock() }()
	out := map[string]any{"ok": true, "at": time.Now().Unix(), "errors": []string{}, "libraries": []any{}, "storage": map[string]any{}, "ingest": map[string]any{}}
	errs := []string{}
	if s.Emby.Configured() {
		libs, err := s.embyLibStats(ctx)
		if err != nil {
			errs = append(errs, "Emby："+err.Error())
		} else {
			out["libraries"] = libs
		}
	}
	storage := map[string]any{}
	if s.C115.Configured() {
		if sp, err := s.C115.Space(ctx); err == nil {
			storage["c115"] = sp
		} else {
			errs = append(errs, "115："+err.Error())
		}
	}
	if s.QB.Configured() {
		var md struct {
			ServerState map[string]any `json:"server_state"`
		}
		if err := s.QB.Get(ctx, "/api/v2/sync/maindata", map[string][]string{"rid": {"0"}}, &md); err == nil {
			storage["nas"] = map[string]any{"free": md.ServerState["free_space_on_disk"], "dl": md.ServerState["dl_info_speed"], "up": md.ServerState["up_info_speed"]}
		} else {
			errs = append(errs, "qBittorrent："+err.Error())
		}
	}
	out["storage"] = storage
	by := map[string]map[string]int{}
	week := 0
	for _, t := range s.Pipe.Load() {
		cat := t.Meta.Str("kind")
		if cat == "" {
			cat = "media"
		}
		grp := "failed"
		switch t.Status {
		case "downloading", "buffer", "uploaded", "scraping":
			grp = "active"
		case "done":
			grp = "done"
			if t.Done > time.Now().Unix()-7*86400 {
				week++
			}
		case "cancelled", "superseded":
			grp = "ended"
		}
		if by[cat] == nil {
			by[cat] = map[string]int{}
		}
		by[cat][grp]++
	}
	out["ingest"] = map[string]any{"byKind": by, "done7d": week, "blacklisted": len(s.Pipe.Blacklist())}
	out["errors"] = errs
	statsMu.Lock()
	statsCache = out
	statsMu.Unlock()
	_ = os.MkdirAll(s.statsDir(), 0o755)
	if b, err := json.Marshal(out); err == nil {
		_ = os.WriteFile(filepath.Join(s.statsDir(), "latest.json"), b, 0o644)
		day := time.Now().UTC().Format("2006-01-02")
		days, _ := os.ReadFile(filepath.Join(s.statsDir(), "days.jsonl"))
		if !strings.Contains(string(days), `"day":"`+day+`"`) {
			line := map[string]any{"day": day}
			for k, v := range out {
				line[k] = v
			}
			if lb, err := json.Marshal(line); err == nil {
				if f, err := os.OpenFile(filepath.Join(s.statsDir(), "days.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
					_, _ = f.Write(append(lb, '\n'))
					f.Close()
				}
			}
		}
	}
	return out
}

func (s *S) embyLibStats(ctx context.Context) ([]map[string]any, error) {
	folders, err := s.Emby.VirtualFolders(ctx)
	if err != nil {
		return nil, err
	}
	since := time.Now().Add(-7 * 24 * time.Hour).UTC().Format("2006-01-02T15:04:05Z")
	count := func(q map[string][]string) int {
		q["Recursive"], q["Limit"] = []string{"true"}, []string{"0"}
		var r struct{ TotalRecordCount int }
		_ = s.Emby.Get(ctx, "/Items", q, &r)
		return r.TotalRecordCount
	}
	out := []map[string]any{}
	for _, f := range folders {
		ctype := f.CollectionType
		if ctype == "" {
			ctype = "mixed"
		}
		lid := f.ItemID
		movies := count(map[string][]string{"ParentId": {lid}, "IncludeItemTypes": {"Movie"}})
		series := count(map[string][]string{"ParentId": {lid}, "IncludeItemTypes": {"Series"}})
		eps := 0
		if series > 0 {
			eps = count(map[string][]string{"ParentId": {lid}, "IncludeItemTypes": {"Episode"}})
		}
		vids := 0
		if ctype == "homevideos" || ctype == "mixed" {
			vids = count(map[string][]string{"ParentId": {lid}, "IncludeItemTypes": {"Video"}})
		}
		new7 := count(map[string][]string{"ParentId": {lid}, "IncludeItemTypes": {"Movie,Episode,Video"}, "MinDateCreated": {since}})
		withImg := count(map[string][]string{"ParentId": {lid}, "IncludeItemTypes": {"Movie,Series"}, "ImageTypes": {"Primary"}})
		out = append(out, map[string]any{"id": lid, "name": f.Name, "type": ctype, "movies": movies, "series": series, "episodes": eps,
			"videos": vids, "new7d": new7, "noPoster": max(0, movies+series-withImg), "adult": f.Name == "AV" || f.Name == "里番"})
	}
	return out, nil
}

func (s *S) registerOverview(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/overview", j(func(w http.ResponseWriter, r *http.Request) (any, error) { return s.overview(r.Context()), nil }))
	mux.HandleFunc("GET /v1/health", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		stale := time.Now().Unix()-healthAt() >= 600
		healthMu.Lock()
		h, running := healthCache, healthRunning
		healthMu.Unlock()
		if stale && !running {
			go s.runHealth(context.Background())
		}
		if h == nil {
			return map[string]any{"ok": false, "error": "正在检查，稍后刷新"}, nil
		}
		out := map[string]any{}
		for k, v := range h {
			out[k] = v
		}
		out["refreshing"] = stale || running
		return out, nil
	}))
	mux.HandleFunc("POST /v1/health/run", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if h := s.runHealth(r.Context()); h != nil {
			return h, nil
		}
		return map[string]any{"ok": false, "error": "检查失败"}, nil
	}))
	mux.HandleFunc("POST /v1/health/fix", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct{ Key, ID string }
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		var res map[string]any
		switch b.Key {
		case "unconfirmed":
			n := s.Pipe.ConfirmWaiting(r.Context(), nil, b.ID)
			res = map[string]any{"ok": n > 0, "confirmed": n}
			if n == 0 {
				res["error"] = "Emby 里还没刮削好，请在任务详情里重新生成 strm"
			}
		case "hentai_ids":
			res = map[string]any{"ok": s.Hentai.FixByID(r.Context(), b.ID)}
			if res["ok"] != true {
				res["error"] = "目录名里没有 bangumiid，或 Emby 的 Bangumi 插件按这个 ID 找不到"
			}
		case "no_poster":
			if err := s.Emby.RefreshItem(r.Context(), b.ID, true); err != nil {
				res = map[string]any{"ok": false, "error": err.Error()}
			} else {
				res = map[string]any{"ok": true}
			}
		default:
			res = map[string]any{"ok": false, "error": "这一项不能自动处理"}
		}
		slog.Info("health fix", "mod", "server", "key", b.Key, "id", b.ID, "ok", res["ok"])
		if res["ok"] == true {
			go s.runHealth(context.Background())
		}
		return res, nil
	}))
	mux.HandleFunc("GET /v1/stats", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		refresh := httpx.Query(r).Str("refresh", "0") == "1"
		statsMu.Lock()
		c := statsCache
		statsMu.Unlock()
		var at int64
		if c != nil {
			switch v := c["at"].(type) {
			case int64:
				at = v
			case float64:
				at = int64(v)
			}
		}
		due := time.Now().Unix()-at >= 600
		if c == nil || (refresh && due) {
			if out := s.refreshStats(r.Context()); out != nil {
				return out, nil
			}
			return map[string]any{"ok": false, "error": "统计还没准备好"}, nil
		}
		if due {
			go s.refreshStats(context.Background())
		}
		out := map[string]any{}
		for k, v := range c {
			out[k] = v
		}
		out["refreshing"], out["nextRefresh"] = due, at+600
		return out, nil
	}))
	mux.HandleFunc("GET /v1/stats/days", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		b, _ := os.ReadFile(filepath.Join(s.statsDir(), "days.jsonl"))
		days := []json.RawMessage{}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(l) != "" {
				days = append(days, json.RawMessage(l))
			}
		}
		if len(days) > 90 {
			days = days[len(days)-90:]
		}
		return map[string]any{"days": days}, nil
	}))
}
