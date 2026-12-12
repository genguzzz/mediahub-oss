package server

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/auth"
	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// 媒体库 browsing: the paged grid (/v1/emby/items) with Emby's own sorting and filtering, and the values a
// library offers to filter by (/v1/emby/filters). Both run as the signed-in user, so Emby applies their
// library access; adult items and libraries stay hidden unless 成人内容 allows them.

// librarySorts: sort key → Emby SortBy, and whether it ascends by default. Checked against Emby 4.10.
// Random is left out: every page would be a new shuffle.
var librarySorts = map[string]struct {
	by  string
	asc bool
}{
	"added":   {"DateCreated,SortName", false},
	"updated": {"DateLastContentAdded,SortName", false}, // a series moves up when an episode arrives
	"name":    {"SortName", true},
	"year":    {"ProductionYear,PremiereDate,SortName", false},
	"rating":  {"CommunityRating,SortName", false},
	"runtime": {"Runtime,SortName", false},
	"played":  {"DatePlayed,SortName", false},
}

var (
	yearRx   = regexp.MustCompile(`^\d{4}$`)
	decadeRx = regexp.MustCompile(`^\d{3}0s$`)
)

// filterValues reads a repeated name filter (genre, tag): at most 30 values of up to 60 characters. Emby
// separates them with "|" (any of them matches), so a value may not contain one.
func filterValues(q httpx.Q, k string) (string, error) {
	vals := q.Values[k]
	if len(vals) > 30 {
		return "", httpx.BadRequest("")
	}
	for _, v := range vals {
		if v == "" || runeLen(v) > 60 || strings.Contains(v, "|") {
			return "", httpx.BadRequest("")
		}
	}
	return strings.Join(vals, "|"), nil
}

// filterYears turns year=2019 and year=1990s (a decade) into Emby's Years list.
func filterYears(q httpx.Q) (string, error) {
	vals := q.Values["year"]
	if len(vals) > 30 {
		return "", httpx.BadRequest("")
	}
	seen := map[int]bool{}
	var years []int
	add := func(y int) {
		if !seen[y] {
			seen[y] = true
			years = append(years, y)
		}
	}
	for _, v := range vals {
		switch {
		case yearRx.MatchString(v):
			y, _ := strconv.Atoi(v)
			add(y)
		case decadeRx.MatchString(v):
			d, _ := strconv.Atoi(v[:4])
			for y := d; y < d+10; y++ {
				add(y)
			}
		default:
			return "", httpx.BadRequest("")
		}
	}
	sort.Ints(years)
	out := make([]string, len(years))
	for i, y := range years {
		out[i] = strconv.Itoa(y)
	}
	return strings.Join(out, ","), nil
}

// libraryQuery builds the Emby /Items query of /v1/emby/items from its parameters: parent, q, start, limit,
// sort, order (asc|desc), genre*, year* (2019 or 1990s), tag*, rating (minimum community rating 1–9),
// played (1 watched, 0 not), favorites.
func libraryQuery(q httpx.Q, uid string) (url.Values, error) {
	parent, term := q.Get("parent"), q.Get("q")
	if parent != "" && !idRx.MatchString(parent) || runeLen(term) > 100 {
		return nil, httpx.BadRequest("")
	}
	start, err := q.Int("start", 0, 0, math.MaxInt32)
	if err != nil {
		return nil, err
	}
	limit, err := q.Int("limit", 40, 1, 100)
	if err != nil {
		return nil, err
	}
	sortKey := q.Str("sort", "added")
	srt, ok := librarySorts[sortKey]
	if !ok {
		return nil, httpx.BadRequest("")
	}
	asc := srt.asc
	switch q.Get("order") {
	case "":
	case "asc":
		asc = true
	case "desc":
		asc = false
	default:
		return nil, httpx.BadRequest("")
	}
	order := "Descending"
	if asc {
		order = "Ascending"
	}
	genres, err := filterValues(q, "genre")
	if err != nil {
		return nil, err
	}
	tags, err := filterValues(q, "tag")
	if err != nil {
		return nil, err
	}
	years, err := filterYears(q)
	if err != nil {
		return nil, err
	}
	rating, err := q.Int("rating", 0, 1, 9)
	if err != nil {
		return nil, err
	}
	params := qv("Recursive", "true", "ParentId", parent, "SearchTerm", term, "IncludeItemTypes", "Movie,Series",
		"StartIndex", fmt.Sprint(start), "Limit", fmt.Sprint(limit), "SortBy", srt.by, "SortOrder", order, "Fields", embyFields,
		"Genres", genres, "Tags", tags, "Years", years)
	if rating > 0 {
		params.Set("MinCommunityRating", fmt.Sprint(rating))
	}
	var filters []string
	if q.Bool("favorites") {
		filters = append(filters, "IsFavorite")
	}
	switch q.Get("played") {
	case "":
	case "1":
		filters = append(filters, "IsPlayed")
	case "0":
		filters = append(filters, "IsUnplayed")
	default:
		return nil, httpx.BadRequest("")
	}
	if uid != "" {
		params.Set("UserId", uid)
		params.Set("EnableUserData", "true")
	}
	if len(filters) > 0 || sortKey == "played" {
		if uid == "" { // favourites and played state belong to a user
			return nil, httpx.Errf(503, "服务端还没登录 Emby 用户")
		}
		if len(filters) > 0 {
			params.Set("Filters", strings.Join(filters, ","))
		}
	}
	return params, nil
}

func (s *S) embyItems(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	params, err := libraryQuery(q, s.Emby.UID(r.Context()))
	if err != nil {
		return nil, err
	}
	noAdult := q.Get("noAdult") == "1" || !auth.AdultAllowed(r.Context(), s.St)
	res, err := s.Emby.UserItems(r.Context(), params)
	if err != nil {
		return nil, err
	}
	items := []embyBriefT{}
	for _, i := range res.Items {
		if noAdult && s.adultItem(r.Context(), i) {
			continue
		}
		items = append(items, embyBrief(i))
	}
	return map[string]any{"total": res.TotalRecordCount, "items": items}, nil
}

// userViews: the libraries the request's user may see, cached 5 minutes per user.
func (s *S) userViews(ctx context.Context) ([]emby.VirtualFolder, error) {
	key := "emby:views"
	if id := emby.IdentityFrom(ctx); id != nil && !id.Admin {
		key += ":" + id.UserID
	}
	return cache.Remember(key, 5*time.Minute, func() ([]emby.VirtualFolder, error) {
		return s.Emby.UserViews(ctx)
	})
}

type libraryFilters struct {
	Genres []string `json:"genres"`
	Years  []int    `json:"years"` // newest first
	Tags   []string `json:"tags"`
}

// embyFilters: the genres, years and tags of the movies and series in one library (parent) or in all of them,
// from Emby's /Genres, /Years and /Tags as the request's user. Without 成人内容, an adult library has none and
// "all" is the union of the other libraries. Cached 5 minutes per user and library set.
func (s *S) embyFilters(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	parent := q.Get("parent")
	if parent != "" && !idRx.MatchString(parent) {
		return nil, httpx.BadRequest("")
	}
	ctx := r.Context()
	adult := q.Get("noAdult") != "1" && auth.AdultAllowed(ctx, s.St)
	parents := []string{parent}
	if !adult {
		views, err := s.userViews(ctx)
		if err != nil {
			return nil, err
		}
		parents = nil
		for _, v := range views {
			if isAdultLib(v.Name) || (parent != "" && v.ItemID != parent) {
				continue
			}
			parents = append(parents, v.ItemID)
		}
	}
	uid := s.Emby.UID(ctx)
	return cache.Remember(fmt.Sprintf("emby:filters:%s:%q", uid, parents), 5*time.Minute, func() (libraryFilters, error) {
		out := libraryFilters{Genres: []string{}, Years: []int{}, Tags: []string{}}
		genres, tags, years := map[string]bool{}, map[string]bool{}, map[int]bool{}
		for _, p := range parents {
			base := qv("Recursive", "true", "IncludeItemTypes", "Movie,Series", "ParentId", p, "UserId", uid)
			for _, kind := range []string{"Genres", "Years", "Tags"} {
				var res struct{ Items []struct{ Name string } }
				if err := s.Emby.UserGet(ctx, "/"+kind, base, &res); err != nil {
					return out, err
				}
				for _, it := range res.Items {
					switch kind {
					case "Genres":
						if it.Name != "" && !genres[it.Name] {
							genres[it.Name] = true
							out.Genres = append(out.Genres, it.Name)
						}
					case "Tags":
						if it.Name != "" && !tags[it.Name] {
							tags[it.Name] = true
							out.Tags = append(out.Tags, it.Name)
						}
					case "Years":
						if y, err := strconv.Atoi(it.Name); err == nil && !years[y] {
							years[y] = true
							out.Years = append(out.Years, y)
						}
					}
				}
			}
		}
		sort.Sort(sort.Reverse(sort.IntSlice(out.Years)))
		if len(parents) > 1 { // each library's list is already in Emby's order; a union needs one
			sort.Strings(out.Genres)
			sort.Strings(out.Tags)
		}
		return out, nil
	})
}
