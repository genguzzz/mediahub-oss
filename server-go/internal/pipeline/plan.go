package pipeline

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// IsAnime: TMDb animation genre (16) → the 动漫 library.
func IsAnime(m *tmdb.Media) bool {
	for _, g := range m.Genres {
		if g.ID == 16 {
			return true
		}
	}
	return false
}

// ---------- overrides (plugin /override) ----------

const overrideColl = "overrides"

func overrideKey(tmdbid int, season *int) string {
	if season == nil {
		return strconv.Itoa(tmdbid) + "|"
	}
	return fmt.Sprintf("%d|%d", tmdbid, *season)
}

// Overrides: every stored work + season override (merged_season, ep_offset, merge_into …), key "tmdbid|season".
func (p *Pipeline) Overrides() map[string]Meta {
	all, _ := store.List[Meta](p.d.St, overrideColl)
	out := map[string]Meta{}
	for k, v := range all {
		out[k] = *v
	}
	return out
}

// SetOverride stores extra ingest parameters for the next downloads of a work's season (the plugin's /override:
// Mikan lists 「死神 千年血战篇-祸进谭」 as its own S1, TMDb has it as BLEACH S2 episodes 41-50 →
// {merged_season: 2, ep_offset: 40}). Empty extra deletes it.
func (p *Pipeline) SetOverride(tmdbid int, season *int, extra Meta) error {
	k := overrideKey(tmdbid, season)
	if len(extra) == 0 {
		return p.d.St.Delete(overrideColl, k)
	}
	return p.d.St.Put(overrideColl, k, extra)
}

func (p *Pipeline) override(tmdbid int, season *int) Meta {
	var m Meta
	if p.d.St.Get(overrideColl, overrideKey(tmdbid, season), &m) != nil {
		return nil
	}
	return m
}

// SetTaskMeta changes a submitted task's ingest parameters (the plugin's /task_meta: wrong season or numbering;
// retry the strm step afterwards). A nil value deletes the key. → the task's meta.
func (p *Pipeline) SetTaskMeta(h string, patch map[string]any) (Meta, bool) {
	var out Meta
	ok := p.Mutate(h, func(t *Task) bool {
		if t.Meta == nil {
			t.Meta = Meta{}
		}
		for k, v := range patch {
			if v == nil {
				delete(t.Meta, k)
			} else {
				t.Meta[k] = v
			}
		}
		t.APITS = apiNow()
		out = t.Meta
		return true
	})
	return out, ok
}

// ---------- plan ----------

// Plan: work + season → (115 folder, task meta). A work already in Emby (same TMDb id, even in a folder without
// [tmdbid]) keeps its folder, so one show never splits in two.
func (p *Pipeline) Plan(ctx context.Context, m *tmdb.Media, season *int) (string, Meta) {
	return p.PlanWith(ctx, m, season, nil)
}

// PlanWith is Plan with the release's own parameters (hash overrides in the plugin: a batch / subscription pick
// already knows the merged season, ep_offset, season_starts, ep_max). Port of the plugin's _plan:
//   - a stored override for the work + season (SetOverride) applies; merge_into ("动漫/<folder>") puts a sequel
//     into the earlier work's folder;
//   - merged_season (from the release, the override or a TMDb season of ≥ 30 episodes): a release's 「S3」 that
//     TMDb has inside the merged season goes into that season's folder, its numbers converted by ep_offset /
//     season_starts when the strm are written;
//   - season ≥ 2 outside a merged season: abs_offset (episodes of the earlier seasons) and ep_count, so absolute
//     numbers (「第二季 [27]」) become season numbers when the strm are written.
func (p *Pipeline) PlanWith(ctx context.Context, m *tmdb.Media, season *int, extra Meta) (string, Meta) {
	name := Safe(m.Title)
	if name == "" {
		name = Safe(m.OriginalTitle)
	}
	if name == "" {
		name = "未知"
	}
	folder := name
	if m.Year != "" {
		folder += " (" + m.Year + ")"
	}
	folder += fmt.Sprintf(" [tmdbid=%d]", m.TmdbID)
	movie := m.Kind() == "movie"
	lib := tern(movie, "电影", tern(IsAnime(m), "动漫", "剧集"))
	if l, f := p.folderByTMDb(ctx, m.TmdbID, movie); f != "" {
		lib, folder = l, f
	}
	var ov Meta
	if movie {
		ov = p.override(m.TmdbID, nil)
	} else {
		ov = p.override(m.TmdbID, season)
	}
	if mi := ov.Str("merge_into"); strings.Contains(mi, "/") {
		parts := strings.SplitN(mi, "/", 2)
		lib, folder = parts[0], parts[1]
	}
	path := p.root + "/" + lib + "/" + folder
	meta := Meta{"title": m.Title, "original_title": m.OriginalTitle, "short_title": policy.Split(`\s*[～~:：\-－—]\s*`, m.Title)[0],
		"year": m.Year, "tmdbid": m.TmdbID, "type": tern(movie, "电影", "电视剧"), "season": nil}
	if !movie {
		counts := m.SeasonEpisodes()
		s := 1
		if season != nil {
			s = *season
		}
		forced, hasForced := extra.Int("merged_season")
		if !hasForced {
			forced, hasForced = ov.Int("merged_season")
		}
		merged := m.MergedSeason()
		if hasForced {
			merged = forced
		}
		if merged > 0 && (hasForced || counts[s] == 0) {
			s = merged // the release group's 「S3」 inside TMDb's merged season
		}
		path += fmt.Sprintf("/Season %d", s)
		meta["season"] = s
		if n := counts[s]; n > 0 {
			meta["ep_count"] = n
		}
		for _, x := range m.Seasons {
			if x.SeasonNumber == s && len(x.AirDate) >= 4 {
				meta["season_year"] = x.AirDate[:4]
			}
		}
		if s >= 2 && merged == 0 && counts[s] > 0 {
			prev := 0
			for k, n := range counts {
				if k > 0 && k < s {
					prev += n
				}
			}
			if prev > 0 {
				meta["abs_offset"] = prev
			}
		}
		if s != deref(season) {
			for k, v := range p.override(m.TmdbID, &s) {
				meta[k] = v
			}
		}
	}
	for k, v := range ov {
		if k != "merge_into" {
			meta[k] = v
		}
	}
	for k, v := range extra {
		meta[k] = v
	}
	return path, meta
}

func deref(p *int) int {
	if p == nil {
		return 1
	}
	return *p
}

// folderByTMDb: (library, folder) of the work in Emby, or "".
func (p *Pipeline) folderByTMDb(ctx context.Context, id int, movie bool) (string, string) {
	if !p.d.Emby.Configured() || id == 0 {
		return "", ""
	}
	var r struct {
		Items []struct {
			Path        string
			ProviderIds map[string]string
		}
	}
	err := p.d.Emby.Get(ctx, "/Items", url.Values{"Recursive": {"true"}, "IncludeItemTypes": {tern(movie, "Movie", "Series")},
		"AnyProviderIdEquals": {fmt.Sprintf("Tmdb.%d", id)}, "Fields": {"Path,ProviderIds"}}, &r)
	if err != nil {
		return "", ""
	}
	root := strings.TrimRight(p.d.Cfg.EmbyLibRoot, "/") + "/"
	for _, it := range r.Items {
		if it.ProviderIds["Tmdb"] != fmt.Sprint(id) || !strings.HasPrefix(it.Path, root) {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(it.Path, root), "/")
		if len(parts) < 2 {
			continue
		}
		for _, l := range libs {
			if parts[0] == l {
				return parts[0], parts[1]
			}
		}
	}
	return "", ""
}

// SubmitFor plans the folder for the work and submits a release into it; extra meta (episodes, pick, sub_id,
// merged_season, ep_offset, season_starts, ep_max) shapes the plan and is merged over it. → (hash, 115 folder, error).
func (p *Pipeline) SubmitFor(ctx context.Context, m *tmdb.Media, season *int, magnet, title string, extra Meta) (string, string, error) {
	dir, meta := p.PlanWith(ctx, m, season, extra)
	h, err := p.Submit(ctx, magnet, dir, title, meta)
	return h, dir, err
}

// SortedOverrides: every stored override as {tmdbid, season, extra} (strings from the "tmdbid|season" key; season
// "" when none was given), sorted by that key.
func (p *Pipeline) SortedOverrides() []map[string]any {
	all := p.Overrides()
	keys := make([]string, 0, len(all))
	for k := range all {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		id, s, _ := strings.Cut(k, "|")
		out = append(out, map[string]any{"tmdbid": id, "season": s, "extra": all[k]})
	}
	return out
}
