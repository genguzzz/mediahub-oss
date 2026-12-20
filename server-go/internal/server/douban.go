package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/douban"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/images"
)

var doubanID = regexp.MustCompile(`^\d{4,10}$`)

// doubanSection: one page (30) of a Douban 发现 list, as the Node server's recBrief: Douban's own title, year,
// poster and score, source "douban" + its id, tmdbid null (the app resolves on open). An entry without a poster
// takes the poster (and id) of the TMDb work it resolves to.
func (s *S) doubanSection(ctx context.Context, d section, page int) ([]map[string]any, error) {
	q := url.Values{}
	for k, v := range d.query {
		q.Set(k, v)
	}
	list, err := s.Douban.List(ctx, d.path, q, (page-1)*30, 30)
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, len(list))
	var wg sync.WaitGroup
	for i, m := range list {
		vote := 0.0
		if m.Rating != nil {
			vote = *m.Rating
		}
		x := map[string]any{"type": m.Type, "tmdbid": nil, "title": m.Title, "year": m.Year, "originalTitle": m.OriginalTitle,
			"poster": images.PosterPath(m.Poster), "backdrop": nil, "overview": m.Overview, "vote": vote, "source": "douban", "sourceId": m.ID}
		out[i] = x
		if m.Poster != "" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			hit, err := s.resolveTMDb(ctx, m.Title, m.Year, m.Type)
			if err != nil {
				slog.Warn("discover poster resolve failed", "mod", "server", "title", m.Title, "err", err)
			}
			if hit != nil {
				x["tmdbid"], x["poster"] = hit.TmdbID, images.PosterPath(deref(hit.PosterPath))
			}
		}()
	}
	wg.Wait()
	return out, nil
}

// doubanRelated: GET /v1/douban/related?id&type → {items}: Douban's "喜欢这部的人也喜欢" (at most 15), each
// resolved to its TMDb work (MediaBrief + doubanRating + library). A work TMDb does not know keeps Douban's
// title, year, poster and score with tmdbid null. Shape of server.ts "/v1/douban/related".
func (s *S) doubanRelated(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	id := q.Get("id")
	if !doubanID.MatchString(id) {
		return nil, httpx.BadRequest("")
	}
	kind, err := oneOf(q, "type", "movie", "movie", "tv")
	if err != nil {
		return nil, err
	}
	ctx := context.WithoutCancel(r.Context()) // cached: outlives the request that started it
	list, err := cache.Remember("dbrel:"+id+":"+kind, 6*time.Hour, func() ([]douban.Rec, error) { return s.Douban.Related(ctx, id, kind) })
	if err != nil {
		return nil, err
	}
	if len(list) > 15 {
		list = list[:15]
	}
	items := make([]map[string]any, len(list))
	var wg sync.WaitGroup
	for i, m := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var rating any
			if m.Rating != nil {
				rating = *m.Rating
			}
			hit, err := s.resolveTMDb(r.Context(), m.Title, m.Year, m.Type)
			if err != nil {
				slog.Warn("douban related: TMDb resolve failed", "mod", "server", "title", m.Title, "err", err)
			}
			if hit != nil {
				x := brief(hit)
				x["doubanRating"] = rating
				items[i] = x
				return
			}
			vote := 0.0
			if m.Rating != nil {
				vote = *m.Rating
			}
			items[i] = map[string]any{"type": m.Type, "tmdbid": nil, "title": m.Title, "year": m.Year, "originalTitle": "",
				"poster": images.PosterPath(m.Poster), "backdrop": nil, "overview": "", "vote": vote, "doubanRating": rating}
		}()
	}
	wg.Wait()
	return map[string]any{"items": s.withLib(r.Context(), items)}, nil
}
