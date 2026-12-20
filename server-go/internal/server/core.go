package server

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/images"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
	"golang.org/x/text/unicode/norm"
)

// ---------- helpers ----------

var spamTitle = regexp.MustCompile(`(?i)https?://|www\.|[a-z0-9-]+\.(?:com|net|org|cc|top|xyz|vip|me|tv|club|info|co|io|app|site|online|live|fun|cn|hk|tw)\b`)

// cleanTitle: a title carrying a URL / domain (vandalised TMDb translation) falls back to the original title.
func cleanTitle(title, original string) string {
	t := strings.TrimSpace(title)
	if t != "" && spamTitle.MatchString(norm.NFKC.String(t)) {
		return strings.TrimSpace(original)
	}
	return t
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func kindOf(t string) string {
	if t == "电影" || t == "movie" {
		return "movie"
	}
	return "tv"
}

// brief is the app's MediaBrief.
func brief(m *tmdb.Media) map[string]any {
	title := cleanTitle(m.Title, m.OriginalTitle)
	if title == "" {
		title = m.OriginalTitle
	}
	var id any
	if m.TmdbID != 0 {
		id = m.TmdbID
	}
	return map[string]any{"type": m.Kind(), "tmdbid": id, "title": title, "year": m.Year, "originalTitle": m.OriginalTitle,
		"poster": images.TMDBPath(deref(m.PosterPath), ""), "backdrop": images.TMDBPath(deref(m.BackdropPath), "w780"),
		"overview": m.Overview, "vote": m.VoteAverage}
}

func tmdbItem(b tmdb.Brief) map[string]any {
	title := cleanTitle(b.Title, b.OriginalTitle)
	if title == "" {
		title = b.OriginalTitle
	}
	return map[string]any{"tmdbid": b.TmdbID, "type": b.Type, "title": title, "originalTitle": b.OriginalTitle, "year": b.Year,
		"date": b.Date, "poster": images.TMDBPath(deref(b.Poster), ""), "vote": b.Vote, "votes": b.Votes, "overview": b.Overview,
		"source": "themoviedb", "sourceId": strconv.Itoa(b.TmdbID)}
}

type libHit struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Lib   string `json:"lib"`
	Count *int   `json:"count"`
}

// libraryOf: which of these works are in Emby → {"tv:123": hit}.
func (s *S) libraryOf(ctx context.Context, items []map[string]any) map[string]libHit {
	out := map[string]libHit{}
	if !s.Emby.Configured() {
		return out
	}
	want := map[string][]string{"Movie": {}, "Series": {}}
	for _, it := range items {
		id, _ := it["tmdbid"].(int)
		if id == 0 {
			continue
		}
		typ := "Series"
		if it["type"] == "movie" {
			typ = "Movie"
		}
		want[typ] = append(want[typ], strconv.Itoa(id))
	}
	root := strings.TrimRight(s.Cfg.EmbyLibRoot, "/") + "/"
	for typ, ids := range want {
		for i := 0; i < len(ids); i += 40 {
			chunk := ids[i:min(i+40, len(ids))]
			var anyOf []string
			for _, x := range chunk {
				anyOf = append(anyOf, "Tmdb."+x)
			}
			var r struct {
				Items []struct {
					Id, Name, Path string
					ProviderIds    map[string]string
					ChildCount     *int
				}
			}
			err := s.Emby.Get(ctx, "/Items", url.Values{"Recursive": {"true"}, "IncludeItemTypes": {typ}, "Fields": {"Path,ProviderIds,ChildCount"},
				"AnyProviderIdEquals": {strings.Join(anyOf, ",")}}, &r)
			if err != nil {
				slog.Warn("library lookup failed", "mod", "server", "err", err)
				continue
			}
			for _, e := range r.Items {
				tid := e.ProviderIds["Tmdb"]
				if !contains(chunk, tid) {
					continue
				}
				lib := strings.SplitN(strings.TrimPrefix(e.Path, root), "/", 2)[0]
				k := "tv:" + tid
				if typ == "Movie" {
					k = "movie:" + tid
				}
				out[k] = libHit{ID: e.Id, Name: e.Name, Lib: lib, Count: e.ChildCount}
			}
		}
	}
	return out
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func (s *S) withLib(ctx context.Context, items []map[string]any) []map[string]any {
	lib := s.libraryOf(ctx, items)
	for _, it := range items {
		id, _ := it["tmdbid"].(int)
		if h, ok := lib[fmt.Sprintf("%v:%d", it["type"], id)]; ok && id != 0 {
			it["library"] = h
		} else {
			it["library"] = nil
		}
	}
	return items
}

// have: episodes of a season in Emby (tv), or {1:true} when the movie is there. An Emby error is logged and
// returned: an empty map would read as "nothing there" and re-download whole seasons.
func (s *S) have(ctx context.Context, m *tmdb.Media, season int) (map[int]bool, error) {
	out := map[int]bool{}
	if !s.Emby.Configured() || m == nil {
		return out, nil
	}
	typ := "Series"
	if m.Kind() == "movie" {
		typ = "Movie"
	}
	it, err := s.Emby.FindByProvider(ctx, "Tmdb", strconv.Itoa(m.TmdbID), typ)
	if err != nil {
		slog.Warn("emby lookup failed", "mod", "server", "tmdbid", m.TmdbID, "type", typ, "err", err)
		return nil, fmt.Errorf("未能读取 Emby：%w", err)
	}
	if it == nil {
		return out, nil
	}
	if typ == "Movie" {
		out[1] = true
		return out, nil
	}
	var r struct {
		Items []struct {
			IndexNumber, IndexNumberEnd *int
			ParentIndexNumber           *int
		}
	}
	if err := s.Emby.Get(ctx, "/Shows/"+it.ID+"/Episodes", url.Values{"Season": {strconv.Itoa(season)}}, &r); err != nil {
		slog.Warn("emby episodes failed", "mod", "server", "tmdbid", m.TmdbID, "season", season, "err", err)
		return nil, fmt.Errorf("未能读取 Emby：%w", err)
	}
	for _, e := range r.Items {
		if e.IndexNumber == nil {
			continue
		}
		end := *e.IndexNumber
		if e.IndexNumberEnd != nil {
			end = *e.IndexNumberEnd
		}
		for x := *e.IndexNumber; x <= end; x++ {
			out[x] = true
		}
	}
	return out, nil
}

// libraryItem: /hub/library/item — {ok, found, id, name, path, lib, added, seasons:{"1":[1,2]}, numbering}.
func (s *S) libraryItem(ctx context.Context, tmdbid int, kind string) map[string]any {
	if !s.Emby.Configured() {
		return map[string]any{"ok": false, "error": "没有配置 Emby"}
	}
	typ := map[bool]string{true: "Movie", false: "Series"}[kind == "movie"]
	var r struct {
		Items []struct {
			Id, Name, Path, DateCreated string
			ProviderIds                 map[string]string
		}
	}
	if err := s.Emby.Get(ctx, "/Items", url.Values{"Recursive": {"true"}, "IncludeItemTypes": {typ}, "AnyProviderIdEquals": {fmt.Sprintf("Tmdb.%d", tmdbid)},
		"Fields": {"Path,ProviderIds,DateCreated"}}, &r); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	for _, e := range r.Items {
		if e.ProviderIds["Tmdb"] != strconv.Itoa(tmdbid) {
			continue
		}
		root := strings.TrimRight(s.Cfg.EmbyLibRoot, "/") + "/"
		out := map[string]any{"ok": true, "found": true, "id": e.Id, "name": e.Name, "path": e.Path,
			"lib": strings.SplitN(strings.TrimPrefix(e.Path, root), "/", 2)[0], "added": e.DateCreated, "seasons": map[string][]int{}}
		if typ == "Series" {
			var eps struct {
				Items []struct{ IndexNumber, ParentIndexNumber *int }
			}
			_ = s.Emby.Get(ctx, "/Shows/"+e.Id+"/Episodes", url.Values{"Fields": {"Path"}}, &eps)
			seasons := map[string][]int{}
			for _, x := range eps.Items {
				if x.IndexNumber == nil {
					continue
				}
				sn := 0
				if x.ParentIndexNumber != nil {
					sn = *x.ParentIndexNumber
				}
				k := strconv.Itoa(sn)
				seasons[k] = append(seasons[k], *x.IndexNumber)
			}
			out["seasons"] = seasons
			out["numbering"] = "tmdb"
		}
		return out
	}
	return map[string]any{"ok": true, "found": false}
}

// searchNames: search keywords for a work, region language first (server.ts searchNames).
func searchNames(m *tmdb.Media) []map[string]string {
	countryLang := map[string]string{"CN": "zh", "TW": "zh", "HK": "zh", "MO": "zh", "SG": "zh", "JP": "ja", "KR": "ko",
		"US": "en", "GB": "en", "CA": "en", "AU": "en", "NZ": "en", "IE": "en"}
	olang := strings.ReplaceAll(strings.ToLower(m.OriginalLang), "cn", "zh")
	anime := false
	for _, g := range m.Genres {
		anime = anime || g.ID == 16 || g.Name == "动画"
	}
	region := ""
	for _, c := range m.OriginCountry {
		if l := countryLang[c]; l != "" {
			region = l
			break
		}
	}
	if region == "" {
		region = olang
		if region == "" {
			region = map[bool]string{true: "ja", false: "zh"}[anime]
		}
	}
	kana := regexp.MustCompile(`[\x{3040}-\x{30ff}]`)
	hangul := regexp.MustCompile(`[\x{ac00}-\x{d7af}]`)
	latin := regexp.MustCompile(`^[\x20-\x7e\x{00c0}-\x{024f}\x{2018}\x{2019}]+$`)
	romaji := regexp.MustCompile(`(?i)\b(no|wa|ga|wo)\b|[āōūēī]|ou\b`)
	ascii := regexp.MustCompile(`^[\x20-\x7e]+$`)
	pick := func(lang string, list ...string) []map[string]string {
		var out []map[string]string
		for _, t := range list {
			out = append(out, map[string]string{"text": t, "lang": lang})
		}
		return out
	}
	filter := func(rx *regexp.Regexp, n int) []string {
		var out []string
		for _, x := range m.Names {
			if rx.MatchString(x) && len(out) < n {
				out = append(out, x)
			}
		}
		return out
	}
	by := map[string][]map[string]string{"zh": pick("zh", m.Title, m.TwTitle, m.HkTitle)}
	ja := []string{}
	if olang == "ja" {
		ja = append(ja, m.OriginalTitle)
	} else {
		ja = append(ja, filter(kana, 1)...)
	}
	by["ja"] = pick("ja", ja...)
	ko := []string{}
	if olang == "ko" {
		ko = append(ko, m.OriginalTitle)
	} else {
		ko = append(ko, filter(hangul, 1)...)
	}
	by["ko"] = pick("ko", ko...)
	en := []string{m.EnTitle}
	if olang == "en" {
		en = append(en, m.OriginalTitle)
	}
	by["en"] = pick("en", en...)
	if region == "ja" {
		var rs []string
		for _, n := range m.Names {
			if latin.MatchString(n) && n != m.EnTitle && romaji.MatchString(n) {
				rs = append(rs, n)
			}
		}
		sort.SliceStable(rs, func(a, b int) bool { return ascii.MatchString(rs[a]) && !ascii.MatchString(rs[b]) })
		if len(rs) > 2 {
			rs = rs[:2]
		}
		by["romaji"] = pick("romaji", rs...)
	}
	main4 := map[string]bool{"zh": true, "ja": true, "en": true, "ko": true}
	if m.OriginalTitle != "" && !main4[olang] {
		by["original"] = pick("original", m.OriginalTitle)
	}
	has := func(k string) bool {
		for _, n := range by[k] {
			if strings.TrimSpace(n["text"]) != "" {
				return true
			}
		}
		return false
	}
	lead := "zh"
	if _, ok := by[region]; ok && has(region) {
		lead = region
	} else if !main4[region] && has("original") {
		lead = "original"
	}
	order := []string{lead}
	if lead == "ja" {
		order = append(order, "romaji")
	}
	order = append(order, "zh", "en", "ja", "romaji", "ko", "original")
	seenK, seen := map[string]bool{}, map[string]bool{}
	out := []map[string]string{}
	for _, k := range order {
		if seenK[k] {
			continue
		}
		seenK[k] = true
		for _, n := range by[k] {
			key := strings.ToLower(strings.TrimSpace(n["text"]))
			if key == "" || seen[key] || len(out) >= 8 {
				continue
			}
			seen[key] = true
			out = append(out, n)
		}
	}
	return out
}

func people(d *tmdb.Media) []map[string]any {
	seen := map[int]bool{}
	out := []map[string]any{}
	add := func(p tmdb.Person, role, kind string) {
		if p.ID == 0 || seen[p.ID] {
			return
		}
		seen[p.ID] = true
		name := p.Name
		if name == "" {
			name = p.OriginalName
		}
		out = append(out, map[string]any{"id": p.ID, "name": name, "role": role, "kind": kind, "photo": images.TMDBPath(deref(p.ProfilePath), "w185")})
	}
	for i, p := range d.Actors {
		if i < 30 {
			add(p, p.Character, "cast")
		}
	}
	for _, p := range d.CreatedBy {
		add(p, "主创", "crew")
	}
	for i, p := range d.Directors {
		if i < 4 {
			add(p, tmdb.CrewRole[p.Job], "crew") // Node labelled all four 导演; an editor is shown as 剪辑
		}
	}
	return out
}

func pathInt(r *http.Request, k string) (int, error) {
	n, err := strconv.Atoi(r.PathValue(k))
	if err != nil || n <= 0 {
		return 0, httpx.BadRequest("")
	}
	return n, nil
}

func names(xs []tmdb.Genre) []string {
	out := []string{}
	for _, g := range xs {
		out = append(out, g.Name)
	}
	return out
}

// ---------- media ----------

func (s *S) registerMedia(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/media/search", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := httpx.Query(r)
		term := q.Str("q", "")
		if term == "" {
			return nil, httpx.BadRequest("")
		}
		page, err := q.Int("page", 1, 1, 50)
		if err != nil {
			return nil, err
		}
		list, err := s.TMDb.Search(r.Context(), term, page)
		if err != nil {
			return nil, err
		}
		items := []map[string]any{}
		for i := range list {
			if list[i].TmdbID != 0 {
				items = append(items, brief(&list[i]))
			}
		}
		ppl := []map[string]any{}
		if page == 1 {
			hits, _ := s.TMDb.SearchPerson(r.Context(), term)
			sort.SliceStable(hits, func(a, b int) bool { return hits[a].Popularity > hits[b].Popularity })
			for _, p := range hits {
				if p.Popularity < 0.5 || len(ppl) >= 10 {
					continue
				}
				orig := ""
				if p.OriginalName != p.Name {
					orig = p.OriginalName
				}
				ppl = append(ppl, map[string]any{"id": p.ID, "name": p.Name, "original": orig, "photo": images.TMDBPath(deref(p.ProfilePath), "w185"), "dept": p.Dept})
			}
		}
		return map[string]any{"items": s.withLib(r.Context(), items), "people": ppl}, nil
	}))

	mux.HandleFunc("GET /v1/media/{type}/{id}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		kind := kindOf(r.PathValue("type"))
		id, err := pathInt(r, "id")
		if err != nil {
			return nil, err
		}
		d, err := s.TMDb.Detail(r.Context(), kind, id)
		if err != nil {
			return nil, err
		}
		m := brief(d)
		comps := []map[string]any{}
		for i, c := range d.Companies {
			if i < 6 {
				comps = append(comps, map[string]any{"id": c.ID, "name": c.Name})
			}
		}
		nets := []map[string]any{}
		for _, n := range d.Networks {
			nets = append(nets, map[string]any{"id": n.ID, "name": n.Name})
		}
		date := d.ReleaseDate
		if date == "" {
			date = d.FirstAirDate
		}
		country := d.OriginCountry
		if country == nil {
			country = []string{}
		}
		genreList := d.Genres
		if genreList == nil {
			genreList = []tmdb.Genre{}
		}
		for k, v := range map[string]any{"genres": names(d.Genres), "genreList": genreList, "networks": nets, "companies": comps,
			"people": people(d), "imdb": d.ImdbID, "tagline": d.Tagline, "runtime": d.Runtime, "votes": d.VoteCount, "status": d.Status,
			"seasons": d.NumSeasons, "episodes": d.NumEpisodes, "date": date, "lastAir": d.LastAirDate, "country": country, "names": searchNames(d)} {
			m[k] = v
		}
		seasons := []map[string]any{}
		if kind == "tv" {
			for _, sn := range d.Seasons {
				name := sn.Name
				if name == "" {
					name = fmt.Sprintf("第 %d 季", sn.SeasonNumber)
				}
				seasons = append(seasons, map[string]any{"season": sn.SeasonNumber, "name": name, "episodes": sn.EpisodeCount,
					"airDate": sn.AirDate, "poster": images.TMDBPath(deref(sn.PosterPath), "")})
			}
		}
		lib := s.libraryItem(r.Context(), id, kind)
		subs := s.Subs.ForWork(id, kind)
		return map[string]any{"media": m, "seasons": seasons, "library": lib, "subscriptions": subs}, nil
	}))

	mux.HandleFunc("GET /v1/media/{type}/{id}/related", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		kind := kindOf(r.PathValue("type"))
		id, err := pathInt(r, "id")
		if err != nil {
			return nil, err
		}
		recs := []map[string]any{}
		if list, err := s.TMDb.List(r.Context(), fmt.Sprintf("/%s/%d/recommendations", kind, id), url.Values{}, kind); err == nil {
			for i := range list {
				b := brief(&list[i])
				b["poster"] = images.PosterPath(deref(list[i].PosterPath))
				b["source"], b["sourceId"] = "themoviedb", strconv.Itoa(list[i].TmdbID)
				recs = append(recs, b)
			}
		}
		out := map[string]any{"recommendations": s.withLib(r.Context(), recs), "keywords": []any{}, "collection": nil}
		if d, err := s.TMDb.Detail(r.Context(), kind, id); err == nil {
			kw := []map[string]any{}
			for _, k := range d.Keywords {
				kw = append(kw, map[string]any{"id": k.ID, "name": k.Name})
			}
			out["keywords"] = kw
			if c := d.Collection; c != nil {
				parts, _ := s.TMDb.Collection(r.Context(), c.ID)
				ps := []map[string]any{}
				for _, p := range parts {
					ps = append(ps, tmdbItem(p))
				}
				out["collection"] = map[string]any{"id": c.ID, "name": c.Name, "poster": images.TMDBPath(deref(c.PosterPath), ""), "parts": s.withLib(r.Context(), ps)}
			}
		}
		return out, nil
	}))

	mux.HandleFunc("GET /v1/media/resolve", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := httpx.Query(r)
		m, err := s.resolveTMDb(r.Context(), q.Str("title", ""), q.Str("year", ""), kindOf(q.Str("type", "tv")))
		if err != nil {
			return nil, err
		}
		if m == nil {
			return nil, httpx.Errf(404, "TMDb 里没找到对应条目")
		}
		return map[string]any{"tmdbid": m.TmdbID, "type": m.Kind(), "title": m.Title}, nil
	}))

	mux.HandleFunc("POST /v1/media/lookup", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Items []struct{ Title, Year, Type string } `json:"items"`
		}
		if err := httpx.Body(r, &b); err != nil || len(b.Items) == 0 || len(b.Items) > 20 {
			return nil, httpx.BadRequest("")
		}
		out := make([]map[string]any, len(b.Items))
		var wg sync.WaitGroup
		for i, it := range b.Items {
			wg.Add(1)
			go func(i int, title, year, typ string) {
				defer wg.Done()
				kinds := []string{"movie", "tv"}
				if typ != "" {
					kinds = []string{kindOf(typ)}
				}
				for _, k := range kinds {
					if m, _ := s.resolveTMDb(r.Context(), title, year, k); m != nil {
						x := brief(m)
						x["query"] = title
						out[i] = x
						return
					}
				}
				out[i] = map[string]any{"query": title, "type": map[bool]string{true: kindOf(typ), false: "movie"}[typ != ""], "tmdbid": nil, "title": title,
					"year": year, "originalTitle": "", "poster": nil, "backdrop": nil, "overview": "", "vote": 0}
			}(i, it.Title, it.Year, it.Type)
		}
		wg.Wait()
		return map[string]any{"items": s.withLib(r.Context(), out)}, nil
	}))

	mux.HandleFunc("GET /v1/tmdb/person/{id}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathInt(r, "id")
		if err != nil {
			return nil, err
		}
		p, err := s.TMDb.PersonFull(r.Context(), id)
		if err != nil {
			return nil, httpx.Errf(502, "TMDb 人物读取失败：%v", err)
		}
		works := []map[string]any{}
		for _, w := range p.Works {
			x := tmdbItem(w.Brief)
			x["roles"], x["dept"], x["episodes"], x["minor"] = w.Roles, w.Dept, w.Episodes, w.Minor
			works = append(works, x)
		}
		return map[string]any{"ok": true, "id": p.ID, "name": p.Name, "aka": p.Aka, "birthday": p.Birthday, "deathday": p.Deathday,
			"place": p.Place, "dept": p.Dept, "bio": p.Bio, "photo": images.TMDBPath(deref(p.Photo), "w500"), "imdb": p.Imdb,
			"works": s.withLib(r.Context(), works)}, nil
	}))

	mux.HandleFunc("GET /v1/tmdb/discover", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := httpx.Query(r)
		kind := map[bool]string{true: "movie", false: "tv"}[q.Str("type", "tv") == "movie"]
		page, err := q.Int("page", 1, 1, 20)
		if err != nil {
			return nil, err
		}
		v := url.Values{"page": {strconv.Itoa(page)}}
		for _, k := range []string{"with_genres", "with_networks", "with_companies", "with_keywords"} {
			if x := q.Str(k, ""); x != "" {
				if len(x) > 40 {
					return nil, httpx.BadRequest("")
				}
				v.Set(k, x)
			}
		}
		sortBy := q.Str("sort_by", "popularity.desc")
		if !contains([]string{"popularity.desc", "vote_average.desc", "primary_release_date.desc", "first_air_date.desc"}, sortBy) {
			return nil, httpx.BadRequest("")
		}
		v.Set("sort_by", sortBy)
		today := time.Now().Format("2006-01-02")
		switch sortBy {
		case "vote_average.desc":
			v.Set("vote_count.gte", map[bool]string{true: "500", false: "200"}[kind == "movie"])
		case "primary_release_date.desc":
			v.Set("primary_release_date.lte", today)
			v.Set("vote_count.gte", "5")
		case "first_air_date.desc":
			v.Set("first_air_date.lte", today)
			v.Set("vote_count.gte", "5")
		}
		list, err := s.TMDb.Discover(r.Context(), kind, v)
		if err != nil {
			return nil, httpx.Errf(502, "TMDb 发现失败：%v", err)
		}
		items := []map[string]any{}
		for _, b := range list {
			items = append(items, tmdbItem(b))
		}
		return map[string]any{"items": s.withLib(r.Context(), items)}, nil
	}))

	// Reviews: the TMDb part (Douban reviews are phase 2).
	mux.HandleFunc("GET /v1/reviews", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := httpx.Query(r)
		id, _ := q.OptInt("tmdbid")
		out := map[string]any{"douban": nil, "doubanError": "Go 版服务端暂不支持豆瓣评论", "tmdb": nil}
		if id == nil {
			if q.Str("title", "") == "" && q.Str("doubanId", "") == "" {
				return nil, httpx.Errf(400, "需要 title、doubanId 或 tmdbid")
			}
			return out, nil
		}
		total, list, err := s.TMDb.Reviews(r.Context(), map[bool]string{true: "movie", false: "tv"}[q.Str("type", "movie") == "movie"], *id)
		if err != nil {
			out["tmdbError"] = "TMDb 影评读取失败：" + err.Error()
		} else {
			out["tmdb"] = map[string]any{"total": total, "reviews": list}
		}
		return out, nil
	}))

	mux.HandleFunc("GET /v1/discover", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		out := []map[string]any{}
		for _, id := range discoverOrder {
			d := discover[id]
			group := "tmdb"
			if d.douban {
				group = "douban"
			}
			out = append(out, map[string]any{"id": id, "title": d.title, "group": group, "ranked": d.ranked})
		}
		return map[string]any{"sections": out}, nil
	}))

	// fill the Bangumi calendar once at start, so the first visitor to 本季新番 does not wait 20 s for api.bgm.tv
	go func() {
		if _, err := bangumiDays(); err != nil {
			slog.Warn("bangumi calendar: first load failed", "mod", "server", "err", err)
		}
	}()
	mux.HandleFunc("GET /v1/discover/{id}", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id := r.PathValue("id")
		d, ok := discover[id]
		if !ok {
			return nil, httpx.Errf(404, "没有这个榜单")
		}
		page, err := httpx.Query(r).Int("page", 1, 1, 20)
		if err != nil {
			return nil, err
		}
		if d.max > 0 && page > d.max {
			return map[string]any{"title": d.title, "ranked": d.ranked, "items": []any{}}, nil
		}
		items, err := cache.Remember(fmt.Sprintf("disc:%s:%d", id, page), 30*time.Minute, func() ([]map[string]any, error) {
			if id == "bangumi" {
				return s.bangumiCalendar(r.Context())
			}
			if d.douban {
				return s.doubanSection(context.WithoutCancel(r.Context()), d, page)
			}
			v := url.Values{"page": {strconv.Itoa(page)}}
			for k, x := range d.query {
				v.Set(k, x)
			}
			list, err := s.TMDb.List(r.Context(), d.path, v, d.kind)
			if err != nil {
				return nil, err
			}
			out := []map[string]any{}
			for i := range list {
				if list[i].TmdbID == 0 {
					continue
				}
				b := brief(&list[i])
				b["poster"] = images.PosterPath(deref(list[i].PosterPath))
				b["source"], b["sourceId"] = "themoviedb", strconv.Itoa(list[i].TmdbID)
				out = append(out, b)
			}
			return out, nil
		})
		if err != nil {
			return nil, err
		}
		cp := make([]map[string]any, len(items))
		for i, it := range items {
			x := map[string]any{}
			for k, v := range it {
				x[k] = v
			}
			cp[i] = x
		}
		return map[string]any{"title": d.title, "ranked": d.ranked, "items": s.withLib(r.Context(), cp)}, nil
	}))
}

type section struct {
	path, title, kind string
	query             map[string]string
	ranked            bool
	max               int
	douban            bool // a Douban list (group "douban" in 发现); path is the rexxar list
}

var discoverOrder = []string{"trending", "bangumi", "tvs", "movies", "top_movies", "top_tvs", "top_anime",
	"douban_top250", "douban_weekly_cn", "douban_weekly_global", "douban_top_movies", "douban_tv", "douban_movie", "douban_anime", "douban_showing"}

var discover = map[string]section{
	"trending":   {path: "/trending/all/week", title: "本周趋势"},
	"bangumi":    {title: "本季新番", max: 1},
	"tvs":        {path: "/discover/tv", title: "热门剧集", kind: "tv", query: map[string]string{"sort_by": "popularity.desc"}},
	"movies":     {path: "/discover/movie", title: "热门电影", kind: "movie", query: map[string]string{"sort_by": "popularity.desc"}},
	"top_movies": {path: "/discover/movie", title: "高分电影", kind: "movie", ranked: true, query: map[string]string{"sort_by": "vote_average.desc", "vote_count.gte": "3000"}},
	"top_tvs":    {path: "/discover/tv", title: "高分剧集", kind: "tv", ranked: true, query: map[string]string{"sort_by": "vote_average.desc", "vote_count.gte": "1500"}},
	"top_anime":  {path: "/discover/tv", title: "高分动画", kind: "tv", ranked: true, query: map[string]string{"with_genres": "16", "sort_by": "vote_average.desc", "vote_count.gte": "500"}},
	// Douban: the lists MoviePilot's /recommend/douban_* read, asked of rexxar directly (Top250 = 9 pages of 30)
	"douban_top250":        {douban: true, path: "subject_collection/movie_top250/items", title: "豆瓣电影 Top250", ranked: true, max: 9},
	"douban_weekly_cn":     {douban: true, path: "subject_collection/tv_chinese_best_weekly/items", title: "华语口碑剧集榜", ranked: true, max: 1},
	"douban_weekly_global": {douban: true, path: "subject_collection/tv_global_best_weekly/items", title: "全球口碑剧集榜", ranked: true, max: 1},
	"douban_top_movies":    {douban: true, path: "movie/recommend", title: "豆瓣高分电影", ranked: true, query: map[string]string{"sort": "S"}},
	"douban_tv":            {douban: true, path: "subject_collection/tv_hot/items", title: "热门剧集"},
	"douban_movie":         {douban: true, path: "subject_collection/movie_hot_gaia/items", title: "热门电影"},
	"douban_anime":         {douban: true, path: "subject_collection/tv_animation/items", title: "热门动画"},
	"douban_showing":       {douban: true, path: "subject_collection/movie_showing/items", title: "正在上映"},
}

// bgmDay is one weekday of Bangumi's airing calendar.
type bgmDay struct {
	Items []struct {
		ID      int    `json:"id"`
		Name    string `json:"name"`
		NameCN  string `json:"name_cn"`
		AirDate string `json:"air_date"`
		Summary string `json:"summary"`
		Images  *struct {
			Large string `json:"large"`
		} `json:"images"`
		Rating *struct {
			Score float64 `json:"score"`
		} `json:"rating"`
	} `json:"items"`
}

// Bangumi's calendar changes at most once a day, but api.bgm.tv answers this server in 15–25 s and now and then
// with a 502. So the last calendar that loaded is kept and served at once; when it is over 6 h old a refresh runs
// in the background (60 s allowed, not tied to the visitor's request), and a failed refresh is logged and leaves
// the old copy in place. Only the very first load waits for Bangumi.
var bgmCal struct {
	sync.Mutex
	days       []bgmDay
	at         time.Time
	refreshing bool
}

// fetchBangumiCalendar is a variable for tests.
var fetchBangumiCalendar = func() ([]bgmDay, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var days []bgmDay
	err := httpx.GetJSON(ctx, "https://api.bgm.tv/calendar", map[string]string{"User-Agent": "mediahub-server/1.0"}, 60*time.Second, &days) // httpx logs a slow answer
	return days, err
}

func bangumiDays() ([]bgmDay, error) {
	bgmCal.Lock()
	days, at := bgmCal.days, bgmCal.at
	if days != nil && time.Since(at) > 6*time.Hour && !bgmCal.refreshing {
		bgmCal.refreshing = true
		go func() {
			d, err := fetchBangumiCalendar()
			bgmCal.Lock()
			defer bgmCal.Unlock()
			bgmCal.refreshing = false
			if err != nil {
				slog.Warn("bangumi calendar refresh failed, keeping the previous one", "mod", "server", "age", time.Since(bgmCal.at).Round(time.Minute).String(), "err", err)
				return
			}
			bgmCal.days, bgmCal.at = d, time.Now()
		}()
	}
	bgmCal.Unlock()
	if days != nil {
		return days, nil
	}
	d, err := fetchBangumiCalendar()
	if err != nil {
		return nil, err
	}
	bgmCal.Lock()
	bgmCal.days, bgmCal.at = d, time.Now()
	bgmCal.Unlock()
	return d, nil
}

// bangumiCalendar: this season's 番 from Bangumi's calendar, each resolved to its TMDb work.
func (s *S) bangumiCalendar(ctx context.Context) ([]map[string]any, error) {
	days, err := bangumiDays()
	if err != nil {
		return nil, err
	}
	type row struct {
		i int
		m map[string]any
	}
	var rows []map[string]any
	for _, d := range days {
		for _, it := range d.Items {
			title := it.NameCN
			if title == "" {
				title = it.Name
			}
			year := ""
			if len(it.AirDate) >= 4 {
				year = it.AirDate[:4]
			}
			var poster *string
			if it.Images != nil && it.Images.Large != "" {
				poster = images.ExtURL(it.Images.Large)
			}
			vote := 0.0
			if it.Rating != nil {
				vote = it.Rating.Score
			}
			rows = append(rows, map[string]any{"type": "tv", "tmdbid": nil, "title": title, "year": year, "originalTitle": it.Name,
				"poster": poster, "backdrop": nil, "overview": it.Summary, "vote": vote, "source": "bangumi", "sourceId": strconv.Itoa(it.ID)})
		}
	}
	sem := make(chan struct{}, 6)
	var wg sync.WaitGroup
	for _, r := range rows {
		wg.Add(1)
		go func(r map[string]any) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			m, _ := s.resolveTMDb(ctx, r["title"].(string), r["year"].(string), "tv")
			if m == nil {
				m, _ = s.resolveTMDb(ctx, r["originalTitle"].(string), r["year"].(string), "tv")
			}
			if m != nil {
				r["tmdbid"] = m.TmdbID
				if r["poster"] == nil {
					r["poster"] = images.PosterPath(deref(m.PosterPath))
				}
			}
		}(r)
	}
	wg.Wait()
	return rows, nil
}

var normRx = regexp.MustCompile(`[\s\p{P}\p{S}]+`)

func normT(t string) string { return normRx.ReplaceAllString(strings.ToLower(norm.NFKC.String(t)), "") }

// resolveTMDb: a title (+ year, type) → the TMDb work; exact title wins over rank (cached a week). The lookup is
// shared with concurrent callers through the cache, so it does not end with the request that started it.
func (s *S) resolveTMDb(ctx context.Context, title, year, kind string) (*tmdb.Media, error) {
	if title == "" {
		return nil, nil
	}
	ctx = context.WithoutCancel(ctx)
	return cache.Remember(fmt.Sprintf("resolve:%s:%s:%s", kind, title, year), 7*24*time.Hour, func() (*tmdb.Media, error) {
		list, err := s.TMDb.SearchKind(ctx, title, kind, "")
		if err != nil {
			return nil, err
		}
		y, _ := strconv.Atoi(year)
		near := func(m *tmdb.Media) bool {
			my, _ := strconv.Atoi(m.Year)
			return y == 0 || (my-y <= 1 && y-my <= 1)
		}
		exact := func(m *tmdb.Media) bool {
			return normT(m.Title) == normT(title) || normT(m.OriginalTitle) == normT(title)
		}
		for _, f := range []func(*tmdb.Media) bool{func(m *tmdb.Media) bool { return exact(m) && near(m) }, exact, near} {
			for i := range list {
				if f(&list[i]) {
					return &list[i], nil
				}
			}
		}
		if len(list) > 0 {
			return &list[0], nil
		}
		return nil, nil
	})
}
