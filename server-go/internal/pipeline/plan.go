package pipeline

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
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

// Plan: work + season → (115 folder, task meta). A work already in Emby (same TMDb id, even in a folder without
// [tmdbid]) keeps its folder, so one show never splits in two.
func (p *Pipeline) Plan(ctx context.Context, m *tmdb.Media, season *int) (string, Meta) {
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
	path := p.root + "/" + lib + "/" + folder
	meta := Meta{"title": m.Title, "original_title": m.OriginalTitle, "short_title": policy.Split(`\s*[～~:：\-－—]\s*`, m.Title)[0],
		"year": m.Year, "tmdbid": m.TmdbID, "type": tern(movie, "电影", "电视剧"), "season": nil}
	if !movie {
		s := 1
		if season != nil {
			s = *season
		}
		path += fmt.Sprintf("/Season %d", s)
		meta["season"] = s
		if n := m.SeasonEpisodes()[s]; n > 0 {
			meta["ep_count"] = n
		}
	}
	return path, meta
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

// SubmitFor plans the folder for the work and submits a release into it; extra meta (episodes, pick, sub_id)
// is merged over the planned meta. → (hash, 115 folder, error).
func (p *Pipeline) SubmitFor(ctx context.Context, m *tmdb.Media, season *int, magnet, title string, extra Meta) (string, string, error) {
	dir, meta := p.Plan(ctx, m, season)
	for k, v := range extra {
		meta[k] = v
	}
	h, err := p.Submit(ctx, magnet, dir, title, meta)
	return h, dir, err
}
