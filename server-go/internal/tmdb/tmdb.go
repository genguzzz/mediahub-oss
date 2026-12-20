// Package tmdb: the TMDb v3 API (what MoviePilot's /media routes and the plugin's tmdb.py gave the server).
// Media is shaped like MoviePilot's MediaInfo JSON (type 电影/电视剧, tmdb_id, names…) so the /v1 handlers
// port from server.ts line by line. TMDB_API_KEY may be a v3 key or a v4 read token.
package tmdb

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

type Client struct {
	Base, Key, Lang string
}

func New(base, key, lang string) *Client { return &Client{Base: base, Key: key, Lang: lang} }

func (c *Client) Configured() bool { return c.Key != "" }

// Get calls a TMDb path with query params (language added unless given).
func (c *Client) Get(ctx context.Context, p string, q url.Values, out any) error {
	if c.Key == "" {
		return httpx.Errf(503, "没有配置 TMDb（TMDB_API_KEY）")
	}
	if q == nil {
		q = url.Values{}
	}
	if q.Get("language") == "" {
		q.Set("language", c.Lang)
	}
	headers := map[string]string{"accept": "application/json"}
	if len(c.Key) > 40 {
		headers["authorization"] = "Bearer " + c.Key
	} else {
		q.Set("api_key", c.Key)
	}
	err := httpx.GetJSON(ctx, c.Base+p+"?"+q.Encode(), headers, 30*time.Second, out)
	if ue, ok := err.(*httpx.UpstreamError); ok && ue.Status == 404 {
		return httpx.Errf(404, "TMDb 里没有这个条目")
	}
	return err
}

// ---------- shapes ----------

type Genre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type Person struct {
	ID           int     `json:"id"`
	Name         string  `json:"name"`
	OriginalName string  `json:"original_name,omitempty"`
	Character    string  `json:"character,omitempty"`
	Job          string  `json:"job,omitempty"`
	Department   string  `json:"department,omitempty"`
	ProfilePath  *string `json:"profile_path"`
	Order        int     `json:"order,omitempty"`
}

type Season struct {
	SeasonNumber int     `json:"season_number"`
	Name         string  `json:"name"`
	EpisodeCount int     `json:"episode_count"`
	AirDate      string  `json:"air_date"`
	PosterPath   *string `json:"poster_path"`
	Overview     string  `json:"overview"`
}

// Media is a work (movie or tv) in MoviePilot's field names.
type Media struct {
	Type           string   `json:"type"` // 电影 / 电视剧
	TmdbID         int      `json:"tmdb_id"`
	Title          string   `json:"title"`
	OriginalTitle  string   `json:"original_title"`
	Year           string   `json:"year"`
	PosterPath     *string  `json:"poster_path"`
	BackdropPath   *string  `json:"backdrop_path"`
	Overview       string   `json:"overview"`
	VoteAverage    float64  `json:"vote_average"`
	VoteCount      int      `json:"vote_count"`
	Genres         []Genre  `json:"genres"`
	Status         string   `json:"status"`
	NumSeasons     *int     `json:"number_of_seasons"`
	NumEpisodes    *int     `json:"number_of_episodes"`
	ReleaseDate    string   `json:"release_date"`
	FirstAirDate   string   `json:"first_air_date"`
	LastAirDate    string   `json:"last_air_date"`
	OriginCountry  []string `json:"origin_country"`
	Names          []string `json:"names"`
	EnTitle        string   `json:"en_title"`
	HkTitle        string   `json:"hk_title"`
	TwTitle        string   `json:"tw_title"`
	OriginalLang   string   `json:"original_language"`
	ImdbID         string   `json:"imdb_id"`
	Tagline        string   `json:"tagline"`
	Actors         []Person `json:"actors"`
	Directors      []Person `json:"directors"`
	CreatedBy      []Person `json:"created_by"`
	Networks       []Genre  `json:"networks"`
	Companies      []Genre  `json:"production_companies"`
	Runtime        *int     `json:"runtime"`
	EpisodeRunTime []int    `json:"episode_run_time"`
	Seasons        []Season `json:"seasons"`
	Popularity     float64  `json:"popularity"`
	CollectionID   int      `json:"-"`
	Collection     *struct {
		ID         int     `json:"id"`
		Name       string  `json:"name"`
		PosterPath *string `json:"poster_path"`
	} `json:"-"`
	Keywords []Genre `json:"-"`
}

func (m *Media) Kind() string {
	if m.Type == "电影" {
		return "movie"
	}
	return "tv"
}

// RuntimeMinutes per episode (tv) or whole (movie); 0 when unknown.
func (m *Media) RuntimeMinutes() float64 {
	best := 0
	for _, x := range m.EpisodeRunTime {
		if x > 0 && (best == 0 || x < best) {
			best = x
		}
	}
	if best > 0 {
		return float64(best)
	}
	if m.Runtime != nil {
		return float64(*m.Runtime)
	}
	return 0
}

// CrewRole: the crew jobs kept in Directors and how the detail page names them.
var CrewRole = map[string]string{"Director": "导演", "Series Director": "导演", "Writer": "编剧", "Editor": "剪辑", "Producer": "制片"}

// SeasonEpisodes: season → episode count (season 0 excluded).
func (m *Media) SeasonEpisodes() map[int]int {
	out := map[int]int{}
	for _, s := range m.Seasons {
		if s.SeasonNumber > 0 {
			out[s.SeasonNumber] = s.EpisodeCount
		}
	}
	return out
}

// raw TMDb list/detail entry
type raw struct {
	ID               int      `json:"id"`
	MediaType        string   `json:"media_type"`
	Title            string   `json:"title"`
	Name             string   `json:"name"`
	OriginalTitle    string   `json:"original_title"`
	OriginalName     string   `json:"original_name"`
	PosterPath       *string  `json:"poster_path"`
	BackdropPath     *string  `json:"backdrop_path"`
	ProfilePath      *string  `json:"profile_path"`
	Overview         string   `json:"overview"`
	VoteAverage      float64  `json:"vote_average"`
	VoteCount        int      `json:"vote_count"`
	ReleaseDate      string   `json:"release_date"`
	FirstAirDate     string   `json:"first_air_date"`
	GenreIDs         []int    `json:"genre_ids"`
	OriginCountry    []string `json:"origin_country"`
	OriginalLanguage string   `json:"original_language"`
	Popularity       float64  `json:"popularity"`
	KnownForDept     string   `json:"known_for_department"`
	Character        string   `json:"character"`
	Job              string   `json:"job"`
	Department       string   `json:"department"`
	EpisodeCount     int      `json:"episode_count"`
}

func (r raw) kind(def string) string {
	if r.MediaType == "movie" || r.MediaType == "tv" {
		return r.MediaType
	}
	if def != "" {
		return def
	}
	if r.Title != "" {
		return "movie"
	}
	return "tv"
}

func (r raw) media(kind string) Media {
	k := r.kind(kind)
	m := Media{TmdbID: r.ID, PosterPath: r.PosterPath, BackdropPath: r.BackdropPath, Overview: r.Overview,
		VoteAverage: r.VoteAverage, VoteCount: r.VoteCount, OriginCountry: r.OriginCountry, OriginalLang: r.OriginalLanguage, Popularity: r.Popularity}
	for _, g := range r.GenreIDs {
		m.Genres = append(m.Genres, Genre{ID: g, Name: genreName(g)})
	}
	if k == "movie" {
		m.Type, m.Title, m.OriginalTitle, m.ReleaseDate = "电影", r.Title, r.OriginalTitle, r.ReleaseDate
		m.Year = yearOf(r.ReleaseDate)
	} else {
		m.Type, m.Title, m.OriginalTitle, m.FirstAirDate = "电视剧", r.Name, r.OriginalName, r.FirstAirDate
		m.Year = yearOf(r.FirstAirDate)
	}
	return m
}

func yearOf(d string) string {
	if len(d) >= 4 {
		return d[:4]
	}
	return ""
}

var genres = map[int]string{28: "动作", 12: "冒险", 16: "动画", 35: "喜剧", 80: "犯罪", 99: "纪录", 18: "剧情", 10751: "家庭", 14: "奇幻", 36: "历史",
	27: "恐怖", 10402: "音乐", 9648: "悬疑", 10749: "爱情", 878: "科幻", 10770: "电视电影", 53: "惊悚", 10752: "战争", 37: "西部",
	10759: "动作冒险", 10762: "儿童", 10763: "新闻", 10764: "真人秀", 10765: "科幻奇幻", 10766: "肥皂剧", 10767: "脱口秀", 10768: "战争政治"}

func genreName(id int) string { return genres[id] }

type page struct {
	Results      []raw `json:"results"`
	TotalPages   int   `json:"total_pages"`
	TotalResults int   `json:"total_results"`
}

// ---------- calls ----------

// Search works (movie + tv) — MP's /media/search?type=media.
func (c *Client) Search(ctx context.Context, q string, pg int) ([]Media, error) {
	return cache.Remember(fmt.Sprintf("tmdb:search:%s:%d", q, pg), 30*time.Minute, func() ([]Media, error) {
		var p page
		if err := c.Get(ctx, "/search/multi", url.Values{"query": {q}, "page": {strconv.Itoa(pg)}, "include_adult": {"false"}}, &p); err != nil {
			return nil, err
		}
		out := []Media{}
		for _, r := range p.Results {
			if r.MediaType == "movie" || r.MediaType == "tv" {
				out = append(out, r.media(""))
			}
		}
		return out, nil
	})
}

// SearchKind searches one type only.
func (c *Client) SearchKind(ctx context.Context, q, kind, year string) ([]Media, error) {
	return cache.Remember(fmt.Sprintf("tmdb:searchk:%s:%s:%s", kind, q, year), 30*time.Minute, func() ([]Media, error) {
		v := url.Values{"query": {q}}
		if year != "" {
			if kind == "movie" {
				v.Set("year", year)
			} else {
				v.Set("first_air_date_year", year)
			}
		}
		var p page
		if err := c.Get(ctx, "/search/"+kind, v, &p); err != nil {
			return nil, err
		}
		out := []Media{}
		for _, r := range p.Results {
			out = append(out, r.media(kind))
		}
		return out, nil
	})
}

type PersonHit struct {
	ID           int     `json:"id"`
	Name         string  `json:"name"`
	OriginalName string  `json:"original_name"`
	ProfilePath  *string `json:"profile_path"`
	Dept         string  `json:"known_for_department"`
	Popularity   float64 `json:"popularity"`
}

func (c *Client) SearchPerson(ctx context.Context, q string) ([]PersonHit, error) {
	return cache.Remember("tmdb:person-search:"+q, 30*time.Minute, func() ([]PersonHit, error) {
		var p struct{ Results []PersonHit }
		err := c.Get(ctx, "/search/person", url.Values{"query": {q}}, &p)
		return p.Results, err
	})
}

type detailRaw struct {
	raw
	Genres              []Genre `json:"genres"`
	Status              string  `json:"status"`
	NumberOfSeasons     *int    `json:"number_of_seasons"`
	NumberOfEpisodes    *int    `json:"number_of_episodes"`
	LastAirDate         string  `json:"last_air_date"`
	ImdbID              string  `json:"imdb_id"`
	Tagline             string  `json:"tagline"`
	Runtime             *int    `json:"runtime"`
	EpisodeRunTime      []int   `json:"episode_run_time"`
	Networks            []Genre `json:"networks"`
	ProductionCompanies []Genre `json:"production_companies"`
	ProductionCountries []struct {
		Iso string `json:"iso_3166_1"`
	} `json:"production_countries"`
	Seasons   []Season `json:"seasons"`
	CreatedBy []Person `json:"created_by"`
	BelongsTo *struct {
		ID         int     `json:"id"`
		Name       string  `json:"name"`
		PosterPath *string `json:"poster_path"`
	} `json:"belongs_to_collection"`
	Credits struct {
		Cast []Person `json:"cast"`
		Crew []Person `json:"crew"`
	} `json:"credits"`
	AlternativeTitles struct {
		Titles []struct {
			Title string `json:"title"`
			Iso   string `json:"iso_3166_1"`
		} `json:"titles"`
		Results []struct {
			Title string `json:"title"`
			Iso   string `json:"iso_3166_1"`
		} `json:"results"`
	} `json:"alternative_titles"`
	Translations struct {
		Translations []struct {
			Iso639  string `json:"iso_639_1"`
			Iso3166 string `json:"iso_3166_1"`
			Data    struct {
				Title string `json:"title"`
				Name  string `json:"name"`
			} `json:"data"`
		} `json:"translations"`
	} `json:"translations"`
	ExternalIDs struct {
		ImdbID string `json:"imdb_id"`
	} `json:"external_ids"`
	Keywords struct {
		Keywords []Genre `json:"keywords"`
		Results  []Genre `json:"results"`
	} `json:"keywords"`
}

// Detail of one work with credits, names (alternative titles + translations), seasons, keywords, collection.
func (c *Client) Detail(ctx context.Context, kind string, id int) (*Media, error) {
	return cache.Remember(fmt.Sprintf("tmdb:detail:%s:%d", kind, id), 30*time.Minute, func() (*Media, error) {
		var d detailRaw
		err := c.Get(ctx, fmt.Sprintf("/%s/%d", kind, id), url.Values{
			"append_to_response": {"credits,alternative_titles,translations,external_ids,keywords"},
		}, &d)
		if err != nil {
			return nil, err
		}
		m := d.raw.media(kind)
		m.Genres = d.Genres
		m.Status, m.NumSeasons, m.NumEpisodes, m.LastAirDate = d.Status, d.NumberOfSeasons, d.NumberOfEpisodes, d.LastAirDate
		m.ImdbID = d.ImdbID
		if m.ImdbID == "" {
			m.ImdbID = d.ExternalIDs.ImdbID
		}
		m.Tagline, m.Runtime, m.EpisodeRunTime = d.Tagline, d.Runtime, d.EpisodeRunTime
		m.Networks, m.Companies, m.Seasons, m.CreatedBy = d.Networks, d.ProductionCompanies, d.Seasons, d.CreatedBy
		if len(m.OriginCountry) == 0 {
			for _, pc := range d.ProductionCountries {
				m.OriginCountry = append(m.OriginCountry, pc.Iso)
			}
		}
		m.Actors = d.Credits.Cast
		// MoviePilot's directors (the Node server's 主创 list): Director / Writer / Editor / Producer from the show's
		// credits — a series' credits rarely name a "Director" (that is per episode) — plus anime's Series Director
		for _, p := range d.Credits.Crew {
			if CrewRole[p.Job] != "" {
				m.Directors = append(m.Directors, p)
			}
		}
		if d.BelongsTo != nil && d.BelongsTo.ID != 0 {
			m.Collection = d.BelongsTo
		}
		m.Keywords = append(d.Keywords.Keywords, d.Keywords.Results...)
		seen := map[string]bool{strings.ToLower(m.Title): true}
		add := func(s string) {
			s = strings.TrimSpace(s)
			if s != "" && !seen[strings.ToLower(s)] {
				seen[strings.ToLower(s)] = true
				m.Names = append(m.Names, s)
			}
		}
		add(m.OriginalTitle)
		for _, t := range d.Translations.Translations {
			name := t.Data.Title + t.Data.Name
			switch {
			case t.Iso639 == "en" && m.EnTitle == "" && name != "":
				m.EnTitle = name
			case t.Iso639 == "zh" && t.Iso3166 == "HK" && name != "":
				m.HkTitle = name
			case t.Iso639 == "zh" && t.Iso3166 == "TW" && name != "":
				m.TwTitle = name
			}
			add(name)
		}
		for _, t := range append(d.AlternativeTitles.Titles, d.AlternativeTitles.Results...) {
			add(t.Title)
		}
		return &m, nil
	})
}

// Seasons of a tv work (with episode counts).
func (c *Client) Seasons(ctx context.Context, id int) ([]Season, error) {
	m, err := c.Detail(ctx, "tv", id)
	if err != nil {
		return nil, err
	}
	return m.Seasons, nil
}

type Episode struct {
	EpisodeNumber int    `json:"episode_number"`
	AirDate       string `json:"air_date"`
	Name          string `json:"name"`
}

// MergedSeason: the one regular season with ≥ 30 episodes, where TMDb merged several cours that release groups
// publish as 「第二季」「第三季」 (文豪野犬 S1 = 60 集); 0 = none (plugin _merged_season).
func (m *Media) MergedSeason() int {
	var big []int
	for s, n := range m.SeasonEpisodes() {
		if n >= 30 {
			big = append(big, s)
		}
	}
	if len(big) == 1 {
		return big[0]
	}
	return 0
}

// CourStarts: where each release-group season starts inside a merged TMDb season — a gap of more than 45 days
// between two episodes' air dates starts the next one (文豪野犬 → {1:1, 2:13, 3:25, 4:37, 5:50}; batch _cour_starts).
func (c *Client) CourStarts(ctx context.Context, id, season int) map[int]int {
	eps, err := c.SeasonEpisodes(ctx, id, season)
	if err != nil {
		return nil
	}
	out, k := map[int]int{1: 1}, 1
	var prev time.Time
	for _, e := range eps {
		d, err := time.Parse("2006-01-02", e.AirDate)
		if err != nil {
			continue
		}
		if !prev.IsZero() && d.Sub(prev) > 45*24*time.Hour {
			k++
			out[k] = e.EpisodeNumber
		}
		prev = d
	}
	return out
}

// SeasonEpisodes lists the episodes of one season (air dates for 未播 / 缺).
func (c *Client) SeasonEpisodes(ctx context.Context, id, season int) ([]Episode, error) {
	return cache.Remember(fmt.Sprintf("tmdb:season:%d:%d", id, season), 6*time.Hour, func() ([]Episode, error) {
		var r struct{ Episodes []Episode }
		err := c.Get(ctx, fmt.Sprintf("/tv/%d/season/%d", id, season), nil, &r)
		return r.Episodes, err
	})
}

// Aired episode numbers of a season (air date ≤ today).
func (c *Client) Aired(ctx context.Context, id, season int) []int {
	eps, err := c.SeasonEpisodes(ctx, id, season)
	if err != nil {
		return nil
	}
	today := time.Now().Format("2006-01-02")
	var out []int
	for _, e := range eps {
		if e.AirDate != "" && e.AirDate <= today {
			out = append(out, e.EpisodeNumber)
		}
	}
	return out
}

// Brief is a TMDb list entry in the backend's TmdbBrief shape (poster = raw TMDb path; the server maps it).
type Brief struct {
	TmdbID        int     `json:"tmdbid"`
	Type          string  `json:"type"`
	Title         string  `json:"title"`
	OriginalTitle string  `json:"originalTitle"`
	Year          string  `json:"year"`
	Date          string  `json:"date"`
	Poster        *string `json:"poster"`
	Vote          float64 `json:"vote"`
	Votes         int     `json:"votes"`
	Overview      string  `json:"overview"`
}

func (r raw) brief(kind string) Brief {
	k := r.kind(kind)
	date := r.ReleaseDate
	if date == "" {
		date = r.FirstAirDate
	}
	title, orig := r.Title, r.OriginalTitle
	if k == "tv" {
		title, orig = r.Name, r.OriginalName
	}
	return Brief{TmdbID: r.ID, Type: k, Title: title, OriginalTitle: orig, Year: yearOf(date), Date: date, Poster: r.PosterPath,
		Vote: float64(int(r.VoteAverage*10+0.5)) / 10, Votes: r.VoteCount, Overview: r.Overview}
}

// List calls a list endpoint (trending, popular, discover, recommendations…) and returns Media.
func (c *Client) List(ctx context.Context, p string, q url.Values, kind string) ([]Media, error) {
	key := "tmdb:list:" + p + "?" + q.Encode()
	return cache.Remember(key, 30*time.Minute, func() ([]Media, error) {
		var pg page
		if err := c.Get(ctx, p, q, &pg); err != nil {
			return nil, err
		}
		out := []Media{}
		for _, r := range pg.Results {
			if r.MediaType == "person" {
				continue
			}
			out = append(out, r.media(kind))
		}
		return out, nil
	})
}

// Discover returns TmdbBrief rows for /v1/tmdb/discover.
func (c *Client) Discover(ctx context.Context, kind string, q url.Values) ([]Brief, error) {
	return cache.Remember("tmdb:disc:"+kind+"?"+q.Encode(), 30*time.Minute, func() ([]Brief, error) {
		var pg page
		if err := c.Get(ctx, "/discover/"+kind, q, &pg); err != nil {
			return nil, err
		}
		out := []Brief{}
		for _, r := range pg.Results {
			out = append(out, r.brief(kind))
		}
		return out, nil
	})
}

type PersonWork struct {
	Brief
	Roles    []string `json:"roles"`
	Dept     []string `json:"dept"`
	Episodes int      `json:"episodes"`
	Minor    bool     `json:"minor"`
}

type PersonDetail struct {
	ID       int          `json:"id"`
	Name     string       `json:"name"`
	Aka      []string     `json:"aka"`
	Birthday string       `json:"birthday"`
	Deathday string       `json:"deathday"`
	Place    string       `json:"place"`
	Dept     string       `json:"dept"`
	Bio      string       `json:"bio"`
	Photo    *string      `json:"photo"`
	Imdb     string       `json:"imdb"`
	Works    []PersonWork `json:"works"`
}

// PersonFull: profile + whole filmography (tmdb.py person()).
func (c *Client) PersonFull(ctx context.Context, id int) (*PersonDetail, error) {
	return cache.Remember(fmt.Sprintf("tmdb:person:%d", id), 6*time.Hour, func() (*PersonDetail, error) {
		var d struct {
			Name, Birthday, Deathday, Biography string
			AlsoKnownAs                         []string                   `json:"also_known_as"`
			Place                               string                     `json:"place_of_birth"`
			Dept                                string                     `json:"known_for_department"`
			ProfilePath                         *string                    `json:"profile_path"`
			ImdbID                              string                     `json:"imdb_id"`
			Credits                             struct{ Cast, Crew []raw } `json:"combined_credits"`
		}
		if err := c.Get(ctx, fmt.Sprintf("/person/%d", id), url.Values{"append_to_response": {"combined_credits"}}, &d); err != nil {
			return nil, err
		}
		type key struct {
			k  string
			id int
		}
		works := map[key]*PersonWork{}
		var order []key
		depts := map[key]map[string]bool{}
		self := []string{"self", "himself", "herself", "本人", "自己"}
		for role, rows := range map[string][]raw{"cast": d.Credits.Cast, "crew": d.Credits.Crew} {
			for _, x := range rows {
				k := key{x.kind(""), x.ID}
				w := works[k]
				if w == nil {
					w = &PersonWork{Brief: x.brief(k.k), Roles: []string{}, Minor: true}
					works[k], depts[k] = w, map[string]bool{}
					order = append(order, k)
				}
				if role == "cast" {
					ch := strings.TrimSpace(x.Character)
					if ch != "" && !contains(w.Roles, ch) {
						w.Roles = append(w.Roles, ch)
					}
					depts[k]["Acting"] = true
					if x.EpisodeCount > w.Episodes {
						w.Episodes = x.EpisodeCount
					}
					talk := false
					for _, g := range x.GenreIDs {
						if g == 99 || g == 10763 || g == 10767 {
							talk = true
						}
					}
					isSelf := false
					for _, s := range self {
						if strings.HasPrefix(strings.ToLower(ch), s) {
							isSelf = true
						}
					}
					if !isSelf && !talk {
						w.Minor = false
					}
				} else {
					if x.Job != "Thanks" && x.Job != "Special Thanks" {
						w.Minor = false
					}
					if x.Job != "" && !contains(w.Roles, x.Job) {
						w.Roles = append(w.Roles, x.Job)
					}
					dep := x.Department
					if dep == "" {
						dep = "Crew"
					}
					depts[k][dep] = true
				}
			}
		}
		out := &PersonDetail{ID: id, Name: d.Name, Aka: first(d.AlsoKnownAs, 6), Birthday: d.Birthday, Deathday: d.Deathday, Place: d.Place,
			Dept: d.Dept, Bio: d.Biography, Photo: d.ProfilePath, Imdb: d.ImdbID, Works: []PersonWork{}}
		for _, k := range order {
			w := works[k]
			for dp := range depts[k] {
				w.Dept = append(w.Dept, dp)
			}
			sort.Strings(w.Dept)
			out.Works = append(out.Works, *w)
		}
		sort.SliceStable(out.Works, func(i, j int) bool { return dateKey(out.Works[i].Date) > dateKey(out.Works[j].Date) })
		return out, nil
	})
}

func dateKey(d string) string {
	if d == "" {
		return "9999"
	}
	return d
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

func first(xs []string, n int) []string {
	if xs == nil {
		return []string{}
	}
	if len(xs) > n {
		return xs[:n]
	}
	return xs
}

// Collection parts, oldest first.
func (c *Client) Collection(ctx context.Context, id int) ([]Brief, error) {
	return cache.Remember(fmt.Sprintf("tmdb:col:%d", id), 6*time.Hour, func() ([]Brief, error) {
		var r struct{ Parts []raw }
		if err := c.Get(ctx, fmt.Sprintf("/collection/%d", id), nil, &r); err != nil {
			return nil, err
		}
		out := []Brief{}
		for _, p := range r.Parts {
			out = append(out, p.brief("movie"))
		}
		sort.SliceStable(out, func(i, j int) bool { return dateKey(out[i].Date) < dateKey(out[j].Date) })
		return out, nil
	})
}

type Review struct {
	Author string   `json:"author"`
	Rating *float64 `json:"rating"`
	Date   string   `json:"date"`
	Lang   string   `json:"lang"`
	Text   string   `json:"text"`
	URL    string   `json:"url"`
}

// Reviews in English and Chinese, newest first.
func (c *Client) Reviews(ctx context.Context, kind string, id int) (int, []Review, error) {
	type res struct {
		Total int
		List  []Review
	}
	r, err := cache.Remember(fmt.Sprintf("tmdb:rev:%s:%d", kind, id), 6*time.Hour, func() (res, error) {
		var out res
		seen := map[string]bool{}
		for _, lang := range []string{"en-US", "zh-CN"} {
			var p struct {
				TotalResults int `json:"total_results"`
				Results      []struct {
					Author        string
					Content       string
					URL           string
					CreatedAt     string `json:"created_at"`
					UpdatedAt     string `json:"updated_at"`
					AuthorDetails struct {
						Username string
						Rating   *float64
					} `json:"author_details"`
				}
			}
			if err := c.Get(ctx, fmt.Sprintf("/%s/%d/reviews", kind, id), url.Values{"language": {lang}}, &p); err != nil {
				return out, err
			}
			out.Total += p.TotalResults
			for _, x := range p.Results {
				if seen[x.URL] {
					continue
				}
				seen[x.URL] = true
				text := strings.Join(strings.Fields(x.Content), " ")
				if r := []rune(text); len(r) > 600 {
					text = string(r[:600]) + "…"
				}
				d := x.UpdatedAt
				if d == "" {
					d = x.CreatedAt
				}
				if len(d) > 10 {
					d = d[:10]
				}
				a := x.Author
				if a == "" {
					a = x.AuthorDetails.Username
				}
				out.List = append(out.List, Review{Author: a, Rating: x.AuthorDetails.Rating, Date: d, Lang: lang[:2], Text: text, URL: x.URL})
			}
		}
		sort.SliceStable(out.List, func(i, j int) bool { return out.List[i].Date > out.List[j].Date })
		if len(out.List) > 8 {
			out.List = out.List[:8]
		}
		return out, nil
	})
	return r.Total, r.List, err
}
