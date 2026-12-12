package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subsearch"
)

// Online subtitles (internal/subsearch: 迅雷, 射手网 with ASSRT_TOKEN, sub_share from GitHub) and reading any
// subtitle as timed lines. Same paths and shapes as the Node server (server.ts "/v1/subs/*"), which the iOS
// player and the web player both use.
func (s *S) registerOnlineSubs(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/subs/search", j(s.subsSearch))
	mux.HandleFunc("GET /v1/subs/files", j(s.subsPackFiles))
	mux.HandleFunc("GET /v1/subs/read", j(s.subsRead))
}

var animeDir = regexp.MustCompile(`(?i)/(动漫|动画|番剧|anime)/`)
var animeGenre = regexp.MustCompile(`(?i)动画|Animation|Anime`)

// subsSearch: GET /v1/subs/search?q&embyId&season&episode → {query, names, runtimeSec, season, episode, results,
// errors}. With an Emby id the names (series or film, its original title), season / episode, runtime, year and the
// anime flag come from the item; q (when given) is searched first.
func (s *S) subsSearch(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	text := strings.TrimSpace(q.Get("q"))
	embyID := q.Get("embyId")
	if runeLen(text) > 200 || embyID != "" && !idRx.MatchString(embyID) {
		return nil, httpx.BadRequest("")
	}
	season, err := q.OptInt("season")
	if err != nil {
		return nil, err
	}
	episode, err := q.OptInt("episode")
	if err != nil {
		return nil, err
	}
	if season != nil && *season < 0 || episode != nil && *episode < 0 {
		return nil, httpx.BadRequest("")
	}
	query := subsearch.Query{Season: season, Episode: episode}
	if text != "" {
		query.Names = []string{text}
	}
	if embyID != "" {
		if err := s.fillSubQuery(r.Context(), embyID, &query); err != nil {
			return nil, err
		}
	}
	if len(query.Names) == 0 {
		return nil, httpx.Errf(400, "需要 q 或 embyId")
	}
	key, _ := json.Marshal(query)
	type answer struct {
		Query   string             `json:"query"`
		Names   []string           `json:"names"`      // every name searched (the web player shows the original title)
		Runtime int                `json:"runtimeSec"` // 0 = unknown
		Season  *int               `json:"season"`
		Episode *int               `json:"episode"`
		Results []subsearch.Result `json:"results"`
		Errors  map[string]string  `json:"errors"`
	}
	ck := "subsearch:" + string(key)
	a, err := cache.Remember(ck, time.Hour, func() (answer, error) {
		// the search outlives the request that started it (others may wait on the same key)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 90*time.Second)
		defer cancel()
		res, errs := s.Online.Search(ctx, query)
		slog.Info("online subtitles searched", "mod", "subs", "query", query.Names[0], "results", len(res), "failed", len(errs))
		return answer{query.Names[0], query.Names, query.RuntimeSec, query.Season, query.Episode, res, errs}, nil
	})
	if len(a.Errors) > 0 {
		cache.Forget(ck) // a source that failed is asked again next time
	}
	return a, err
}

func (s *S) fillSubQuery(ctx context.Context, id string, q *subsearch.Query) error {
	it, err := s.embyFull(ctx, id)
	if err != nil {
		return err
	}
	var own []string
	genres := append([]string{}, it.Genres...)
	year := it.ProductionYear
	if it.Type == "Episode" {
		own = append(own, it.SeriesName)
		if it.SeriesID != "" {
			if series, err := s.embyFull(ctx, it.SeriesID); err != nil {
				slog.Warn("series of an episode not read", "mod", "subs", "id", it.SeriesID, "err", err)
			} else {
				own = []string{series.Name, it.SeriesName, series.OriginalTitle}
				genres = append(genres, series.Genres...)
				if series.ProductionYear > 0 {
					year = series.ProductionYear
				}
			}
		}
		if q.Season == nil {
			q.Season = it.ParentIndexNumber
		}
		if q.Episode == nil {
			q.Episode = it.IndexNumber
		}
	} else {
		own = []string{it.Name, it.OriginalTitle}
	}
	seen := map[string]bool{}
	for _, n := range q.Names {
		seen[n] = true
	}
	for _, n := range own {
		if n = strings.TrimSpace(n); n != "" && !seen[n] {
			seen[n] = true
			q.Names = append(q.Names, n)
		}
	}
	if it.RunTimeTicks > 0 {
		q.RuntimeSec = int(it.RunTimeTicks / 10_000_000)
	}
	q.Year = year
	q.Anime = animeDir.MatchString(it.Path)
	for _, g := range genres {
		if animeGenre.MatchString(g) {
			q.Anime = true
		}
	}
	return nil
}

var assrtPack = regexp.MustCompile(`^assrt:\d+$`)

// subsPackFiles: GET /v1/subs/files?source=assrt:<id> → {files: [{source, name, size}]}.
func (s *S) subsPackFiles(w http.ResponseWriter, r *http.Request) (any, error) {
	src := r.URL.Query().Get("source")
	if !assrtPack.MatchString(src) {
		return nil, httpx.BadRequest("")
	}
	files, err := s.Online.Files(r.Context(), src)
	if err != nil {
		return nil, err
	}
	return map[string]any{"files": files}, nil
}

// onlineSubFile serves an online source for /v1/subs/file, as UTF-8 (many Chinese .srt are GBK).
func (s *S) onlineSubFile(w http.ResponseWriter, r *http.Request, source string) (any, error) {
	body, name, err := s.Online.Fetch(r.Context(), source)
	if err != nil {
		slog.Warn("online subtitle not read", "mod", "subs", "source", lastRunes(source, 120), "err", err)
		return nil, err
	}
	ext := strings.ToLower(name[strings.LastIndex(name, ".")+1:])
	mime := subMime[ext]
	if mime == "" {
		mime = "text/plain"
	}
	w.Header().Set("content-type", mime+"; charset=utf-8")
	w.Header().Set("cache-control", "private, max-age=3600")
	w.WriteHeader(200)
	_, _ = w.Write(decodeSubtitle(body))
	return httpx.Raw{}, nil
}

// subtitleBytes: an online source, or a file in 115 / the library (its OpenList path).
func (s *S) subtitleBytes(ctx context.Context, p string) ([]byte, error) {
	if subsearch.IsOnline(p) {
		b, _, err := s.Online.Fetch(ctx, p)
		return b, err
	}
	inside := strings.HasPrefix(p, s.Cfg.MediaRoot+"/") || strings.HasPrefix(p, s.Cfg.LibOLRoot+"/")
	if !inside || strings.Contains(p, "..") || !isSubtitle(p) || !textSub(p) {
		return nil, httpx.Errf(404, "读不到这个字幕文件")
	}
	e, err := s.OL.GetEntry(ctx, p)
	if err != nil {
		return nil, err
	}
	if e == nil {
		return nil, httpx.Errf(404, "读不到这个字幕文件")
	}
	if e.Size > 20<<20 {
		return nil, httpx.Errf(413, "字幕文件太大")
	}
	return s.OL.Read(ctx, p, "")
}

func textSub(p string) bool {
	_, ok := subMime[strings.ToLower(p[strings.LastIndex(p, ".")+1:])]
	return ok
}

// subsRead: GET /v1/subs/read?path&q&from&limit&around → lines matching q (with the lines around each hit), or
// lines from a time. path = a file path from /subtitles or an online source.
func (s *S) subsRead(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	p := q.Get("path")
	words := q.Get("q")
	if p == "" || runeLen(p) > 2000 || runeLen(words) > 200 {
		return nil, httpx.BadRequest("")
	}
	from := 0.0
	if v := q.Get("from"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || f < 0 {
			return nil, httpx.BadRequest("")
		}
		from = f
	}
	limit, err := q.Int("limit", 40, 1, 200)
	if err != nil {
		return nil, err
	}
	around, err := q.Int("around", 1, 0, 5)
	if err != nil {
		return nil, err
	}
	cues, err := cache.Remember("subtext:"+p, 6*time.Hour, func() ([]subsearch.Cue, error) {
		b, err := s.subtitleBytes(r.Context(), p)
		if err != nil {
			return nil, err
		}
		return subsearch.ParseCues(string(decodeSubtitle(b))), nil
	})
	if err != nil {
		return nil, err
	}
	return subsearch.SearchCues(cues, words, from, limit, around), nil
}
