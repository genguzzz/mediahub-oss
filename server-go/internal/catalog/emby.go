package catalog

// The AV library in Emby as a catalog (MDC scraped 番号, actresses, genres, release dates), and Emby as a stream
// provider for both kinds: a work that is already in the library plays from there.

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// embyGetter is the slice of the Emby client the catalog uses (emby.Client, or a fake in tests).
type embyGetter interface {
	Get(ctx context.Context, p string, q url.Values, out any) error
}

type embyPerson struct {
	ID   string `json:"Id"`
	Name string `json:"Name"`
	Type string `json:"Type"`
}

type embyItem struct {
	ID                string                  `json:"Id"`
	Name              string                  `json:"Name"`
	Type              string                  `json:"Type"`
	OriginalTitle     string                  `json:"OriginalTitle"`
	Overview          string                  `json:"Overview"`
	PremiereDate      *string                 `json:"PremiereDate"`
	DateCreated       *string                 `json:"DateCreated"`
	CommunityRating   *float64                `json:"CommunityRating"`
	Genres            []string                `json:"Genres"`
	People            []embyPerson            `json:"People"`
	Studios           []struct{ Name string } `json:"Studios"`
	ImageTags         map[string]string       `json:"ImageTags"`
	BackdropImageTags []string                `json:"BackdropImageTags"`
	IndexNumber       *int                    `json:"IndexNumber"`
	RunTimeTicks      int64                   `json:"RunTimeTicks"`
}

type embyFolder struct {
	Name   string `json:"Name"`
	ItemID string `json:"ItemId"`
}

func embyCall(em embyGetter, p string, q url.Values, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return em.Get(ctx, p, q, out)
}

func libraryID(em embyGetter, name string) (string, error) {
	var views []embyFolder
	if err := embyCall(em, "/Library/VirtualFolders", nil, &views); err != nil {
		return "", err
	}
	for _, v := range views {
		if v.Name == name {
			return v.ItemID, nil
		}
	}
	return "", nil
}

var noiseGenres = map[string]bool{"单体作品": true, "高画质": true, "独占配信": true, "DMM独家": true, "4K": true}

func embyPoster(i *embyItem) *string {
	if tag := i.ImageTags["Primary"]; tag != "" {
		return sp(fmt.Sprintf("/v1/img/emby/%s?type=Primary&w=400&tag=%s", i.ID, tag))
	}
	return nil
}

func day(s *string) *string {
	if s == nil {
		return nil
	}
	v := *s
	if len(v) > 10 {
		v = v[:10]
	}
	return &v
}

func undef(s *string) string {
	if s == nil {
		return "undefined"
	}
	return *s
}

type embyAV struct {
	em      embyGetter
	libName string
	mu      sync.Mutex
	at      time.Time
	items   []embyItem
}

func (c *embyAV) all() ([]embyItem, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items != nil && time.Since(c.at) < 5*time.Minute {
		return c.items, nil
	}
	parent, err := libraryID(c.em, c.libName)
	if err != nil {
		return nil, err
	}
	if parent == "" {
		return []embyItem{}, nil
	}
	var r struct{ Items []embyItem }
	err = embyCall(c.em, "/Items", url.Values{
		"Recursive": {"true"}, "ParentId": {parent}, "IncludeItemTypes": {"Movie"}, "Limit": {"5000"}, "SortBy": {"DateCreated"}, "SortOrder": {"Descending"},
		"Fields":           {"People,Genres,CommunityRating,PremiereDate,DateCreated,Studios,Overview,OriginalTitle,ProductionYear"},
		"EnableImageTypes": {"Primary,Backdrop,Thumb"},
	}, &r)
	if err != nil {
		return nil, err
	}
	if r.Items == nil {
		r.Items = []embyItem{}
	}
	c.items, c.at = r.Items, time.Now()
	return c.items, nil
}

func clearEmbyCache(c *embyAV) {
	c.mu.Lock()
	c.items = nil
	c.mu.Unlock()
}

func actors(i *embyItem) []embyPerson {
	var out []embyPerson
	for _, p := range i.People {
		if p.Type == "Actor" {
			out = append(out, p)
		}
	}
	return out
}

var colon = regexp.MustCompile(`[:：]`)

// genres: MDC puts studio, label, series code and the actresses into Genres as well; keep the real genres.
func genres(i *embyItem) []string {
	names := map[string]bool{}
	for _, p := range actors(i) {
		names[p.Name] = true
	}
	code := ""
	if m := avCode.FindStringSubmatch(i.Name); m != nil {
		code = strings.ToUpper(strings.SplitN(m[1], "-", 2)[0])
	}
	out := []string{}
	for _, g := range i.Genres {
		if !names[g] && !colon.MatchString(g) && strings.ToUpper(g) != code && !noiseGenres[g] {
			out = append(out, g)
		}
	}
	return out
}

func embyCard(i *embyItem) Item {
	code, title := "", i.Name
	if m := avCode.FindStringSubmatch(i.Name); m != nil {
		code, title = strings.ToUpper(m[1]), i.Name[len(m[0]):]
	}
	people := []Ref{}
	var names []string
	for _, p := range actors(i) {
		people = append(people, Ref{ID: p.ID, Name: p.Name})
		names = append(names, p.Name)
	}
	var sub []string
	if code != "" {
		sub = append(sub, code)
	}
	if s := strings.Join(names[:min(2, len(names))], "、"); s != "" {
		sub = append(sub, s)
	}
	it := Item{
		ID: i.ID, Code: code, Title: firstNonEmpty(title, code), Subtitle: strings.Join(sub, " · "),
		Poster: embyPoster(i), Rating: i.CommunityRating, Date: day(i.PremiereDate), Added: day(i.DateCreated),
		People: people, Blurb: runesFrom(spaceRe.ReplaceAllString(i.Overview, " "), 140),
	}
	if len(i.BackdropImageTags) > 0 && i.BackdropImageTags[0] != "" {
		it.Landscape = sp(fmt.Sprintf("/v1/img/emby/%s?type=Backdrop&w=800&tag=%s", i.ID, i.BackdropImageTags[0]))
	}
	g := genres(i)
	it.Tags = g[:min(6, len(g))]
	return it
}

func embySort(l []embyItem, by string) {
	rating := func(i *embyItem) float64 {
		if i.CommunityRating == nil {
			return 0
		}
		return *i.CommunityRating
	}
	var less func(a, b int) bool
	switch by {
	case "released":
		less = func(a, b int) bool { return undef(l[a].PremiereDate) > undef(l[b].PremiereDate) }
	case "rating":
		less = func(a, b int) bool { return rating(&l[a]) > rating(&l[b]) }
	case "code":
		less = func(a, b int) bool { return strings.ToLower(l[a].Name) < strings.ToLower(l[b].Name) }
	default: // added
		less = func(a, b int) bool { return undef(l[a].DateCreated) > undef(l[b].DateCreated) }
	}
	sort.SliceStable(l, less)
}

func (c *embyAV) persons(by string) ([]Person, error) {
	all, err := c.all()
	if err != nil {
		return nil, err
	}
	m := map[string]*Person{}
	var order []string
	for k := range all {
		i := &all[k]
		for _, a := range actors(i) {
			p := m[a.ID]
			if p == nil {
				zero := 0
				p = &Person{ID: a.ID, Name: a.Name, Count: &zero}
				m[a.ID] = p
				order = append(order, a.ID)
			}
			*p.Count++
			if d := day(i.PremiereDate); d != nil && (p.Latest == nil || *d > *p.Latest) {
				p.Latest = d
				if ps := embyPoster(i); ps != nil { // no actress photos in the library: use her newest cover
					p.Poster = ps
				}
			}
			if p.Poster == nil {
				p.Poster = embyPoster(i)
			}
		}
	}
	list := make([]Person, 0, len(order))
	for _, id := range order {
		list = append(list, *m[id])
	}
	switch by {
	case "name":
		col := collate.New(language.Chinese)
		sort.SliceStable(list, func(a, b int) bool { return col.CompareString(list[a].Name, list[b].Name) < 0 })
	case "recent":
		sort.SliceStable(list, func(a, b int) bool { return undef(list[a].Latest) > undef(list[b].Latest) })
	default:
		sort.SliceStable(list, func(a, b int) bool {
			if *list[a].Count != *list[b].Count {
				return *list[a].Count > *list[b].Count
			}
			return undef(list[a].Latest) > undef(list[b].Latest)
		})
	}
	return list, nil
}

// findCode: library check on a JavDB/Jable detail, from the in-memory AV index (5-min cache).
func (c *embyAV) findCode(code string) (*embyItem, error) {
	all, err := c.all()
	if err != nil {
		return nil, err
	}
	code = strings.ToUpper(code)
	for k := range all {
		if strings.HasPrefix(strings.ToUpper(all[k].Name), code) {
			return &all[k], nil
		}
	}
	return nil, nil
}

func (c *embyAV) provider() *Provider {
	return &Provider{
		ID: "emby-av", Name: "媒体库 AV", Kind: AV, Note: "Emby AV 库（MDC 刮削的番号、女优、类别）",
		Sorts:            []Sort{{"added", "入库"}, {"released", "发行"}, {"rating", "评分"}, {"code", "番号"}},
		PersonIndexSorts: []Sort{{"count", "作品数"}, {"recent", "最近发行"}, {"name", "名字"}},
		TagFilter:        true,
		Home: func() ([]HomeRow, error) {
			items, err := c.all()
			if err != nil {
				return nil, err
			}
			top := func(by string) []Item {
				l := append([]embyItem(nil), items...)
				embySort(l, by)
				out := []Item{}
				for k := range l[:min(20, len(l))] {
					out = append(out, embyCard(&l[k]))
				}
				return out
			}
			rows := []HomeRow{
				{ID: "added", Title: "最近入库", Query: map[string]string{"sort": "added"}, Items: top("added")},
				{ID: "released", Title: "最新发行", Query: map[string]string{"sort": "released"}, Items: top("released")},
			}
			for k := range items {
				if items[k].CommunityRating != nil && *items[k].CommunityRating != 0 {
					rows = append(rows, HomeRow{ID: "rating", Title: "评分最高", Query: map[string]string{"sort": "rating"}, Items: top("rating")})
					break
				}
			}
			return rows, nil
		},
		List: func(q ListQuery) (Page[Item], error) {
			items, err := c.all()
			if err != nil {
				return Page[Item]{}, err
			}
			needle := strings.ToLower(strings.TrimSpace(q.Q))
			var hits []embyItem
			for k := range items {
				i := &items[k]
				if q.Tag != "" && !contains(genres(i), q.Tag) {
					continue
				}
				as := actors(i)
				if q.Person != "" {
					ok := false
					for _, p := range as {
						ok = ok || p.ID == q.Person
					}
					if !ok {
						continue
					}
				}
				if needle != "" {
					ok := strings.Contains(strings.ToLower(i.Name), needle)
					for _, p := range as {
						ok = ok || strings.Contains(strings.ToLower(p.Name), needle)
					}
					if !ok {
						continue
					}
				}
				if q.Since != "" && undef(i.PremiereDate) < q.Since {
					continue
				}
				hits = append(hits, *i)
			}
			embySort(hits, q.Sort)
			start := (q.Page - 1) * q.Size
			out := []Item{}
			for k := start; k < start+q.Size && k < len(hits); k++ {
				out = append(out, embyCard(&hits[k]))
			}
			return Page[Item]{Items: out, Total: len(hits), Page: q.Page, HasMore: start+q.Size < len(hits)}, nil
		},
		Item: func(id string) (*Detail, error) {
			items, err := c.all()
			if err != nil {
				return nil, err
			}
			var i *embyItem
			for k := range items {
				if items[k].ID == id {
					i = &items[k]
					break
				}
			}
			if i == nil {
				return nil, nil
			}
			card := embyCard(i)
			card.Tags = genres(i)
			director, studio := "", ""
			for _, p := range i.People {
				if p.Type == "Director" {
					director = p.Name
					break
				}
			}
			if len(i.Studios) > 0 {
				studio = i.Studios[0].Name
			}
			minutes := ""
			if m := int64(jsRound(float64(i.RunTimeTicks) / 600_000_000)); i.RunTimeTicks > 0 && m > 0 {
				minutes = fmt.Sprintf("%d 分钟", m)
			}
			orig := ""
			if i.OriginalTitle != "" && i.OriginalTitle != i.Name {
				orig = i.OriginalTitle
			}
			return &Detail{
				Item: card, Overview: i.Overview, OriginalTitle: orig, Brand: studio,
				Facts: facts(Fact{"番号", card.Code}, Fact{"发行", derefOr(card.Date)}, Fact{"片商", studio}, Fact{"导演", director},
					Fact{"时长", minutes}, Fact{"入库", derefOr(card.Added)}),
				Episodes: []Item{}, Keyword: firstNonEmpty(card.Code, card.Title),
			}, nil
		},
		Tags: func() ([]TagCount, error) {
			items, err := c.all()
			if err != nil {
				return nil, err
			}
			count := map[string]int{}
			var order []string
			for k := range items {
				for _, g := range genres(&items[k]) {
					if _, ok := count[g]; !ok {
						order = append(order, g)
					}
					count[g]++
				}
			}
			sort.SliceStable(order, func(a, b int) bool { return count[order[a]] > count[order[b]] })
			out := []TagCount{}
			for _, g := range order {
				out = append(out, TagCount{Name: g, Count: count[g]})
			}
			return out, nil
		},
		Persons: func(by string, page int) (Page[Person], error) {
			all, err := c.persons(by)
			if err != nil {
				return Page[Person]{}, err
			}
			items := all
			if page != 1 {
				items = []Person{}
			}
			return Page[Person]{Items: items, Total: len(all), Page: page}, nil
		},
	}
}

// hentaiLibrary: the 里番 library, series named in Chinese with the Japanese title as OriginalTitle. Each series is
// known by both; names need 3+ characters (Latin-only 5+, e.g. not "OVA") so short ones don't match unrelated titles.
type hentaiLibrary struct {
	em     embyGetter
	mu     sync.Mutex
	at     time.Time
	series []libSeries
}

type libSeries struct {
	id    string
	norms []string
}

var latinOnly = regexp.MustCompile(`^[0-9a-z]+$`)

func (h *hentaiLibrary) load() ([]libSeries, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.series != nil && time.Since(h.at) < 5*time.Minute {
		return h.series, nil
	}
	lib, err := libraryID(h.em, "里番")
	if err != nil {
		return nil, err
	}
	var r struct{ Items []embyItem }
	if lib != "" {
		if err := embyCall(h.em, "/Items", url.Values{"Recursive": {"true"}, "ParentId": {lib}, "IncludeItemTypes": {"Series"}, "Limit": {"5000"},
			"Fields": {"OriginalTitle"}}, &r); err != nil {
			return nil, err
		}
	}
	series := []libSeries{}
	for _, i := range r.Items {
		cands := []string{normTitle(i.OriginalTitle), normTitle(i.Name)}
		if cands[1] == cands[0] {
			cands = cands[:1]
		}
		var norms []string
		for k, n := range cands {
			chars := len([]rune(n))
			if k == 0 && i.OriginalTitle != "" {
				if chars >= 2 {
					norms = append(norms, n)
				}
			} else if (latinOnly.MatchString(n) && chars >= 5) || (!latinOnly.MatchString(n) && chars >= 3) {
				norms = append(norms, n)
			}
		}
		if len(norms) > 0 {
			series = append(series, libSeries{i.ID, norms})
		}
	}
	h.series, h.at = series, time.Now()
	return series, nil
}

// matcher: titles is every known title of a work, normalized (normTitle) and joined by "|"; the longest library
// title contained in it wins ("寝取られた爆乳妻たち2" beats "寝取られた爆乳妻たち").
func (h *hentaiLibrary) matcher() (func(titles string) string, error) {
	series, err := h.load()
	if err != nil {
		return nil, err
	}
	return func(titles string) string {
		best, bestLen := "", -1
		for _, s := range series {
			for _, n := range s.norms {
				if strings.Contains(titles, n) && len([]rune(n)) > bestLen {
					best, bestLen = s.id, len([]rune(n))
				}
			}
		}
		return best
	}, nil
}

var trailingNum = regexp.MustCompile(`(\d+)$`)

// embyStreams: works already in Emby play from Emby: AV by 番号 in the AV library, 里番 by title + part.
func embyStreams(em embyGetter, userID func() string, hentai *hentaiLibrary, av *embyAV) *StreamProvider {
	return &StreamProvider{
		ID: "emby", Name: "Emby 媒体库", Kinds: []Kind{AV, Hentai},
		Find: func(item *Detail, kind Kind) ([]StreamSource, error) {
			if kind == AV {
				if item.Code == "" {
					return []StreamSource{}, nil
				}
				i, err := av.findCode(item.Code)
				if err != nil || i == nil {
					return []StreamSource{}, err
				}
				return []StreamSource{{Provider: "emby", Label: "Emby 媒体库", Note: "原画直连", EmbyID: i.ID}}, nil
			}
			match, err := hentai.matcher()
			if err != nil {
				return nil, err
			}
			aliases := item.Aliases
			if aliases == "" {
				aliases = normTitle(item.Title)
			}
			seriesID := match(aliases)
			if seriesID == "" {
				return []StreamSource{}, nil
			}
			part := 1
			if m := trailingNum.FindStringSubmatch(item.Title); m != nil {
				part, _ = strconv.Atoi(m[1])
			}
			q := url.Values{}
			if uid := userID(); uid != "" {
				q.Set("UserId", uid)
			}
			var r struct{ Items []embyItem }
			if err := embyCall(em, "/Shows/"+seriesID+"/Episodes", q, &r); err != nil {
				return nil, err
			}
			var ep *embyItem
			if len(r.Items) == 1 {
				ep = &r.Items[0]
			} else {
				for k := range r.Items {
					if r.Items[k].IndexNumber != nil && *r.Items[k].IndexNumber == part {
						ep = &r.Items[k]
						break
					}
				}
			}
			if ep == nil {
				return []StreamSource{{Provider: "emby", Label: "Emby 媒体库", Note: "库里有这部，没有这一集", EmbyID: seriesID, EmbyFolder: true}}, nil
			}
			note := "已入库"
			if len(r.Items) > 1 {
				n := part
				if ep.IndexNumber != nil {
					n = *ep.IndexNumber
				}
				note = fmt.Sprintf("第 %d 集", n)
			}
			return []StreamSource{{Provider: "emby", Label: "Emby 媒体库", Note: note, EmbyID: ep.ID}}, nil
		},
	}
}
