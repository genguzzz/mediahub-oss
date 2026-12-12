package catalog

// 里番 index from hanime.tv's public search database: the site's search runs in the browser over one JSON file
// listing every release (~3.5k) with likes, dislikes, views, release and upload dates, brand and tags. It is
// downloaded when older than 30 min (in the background, serving the copy on disk meanwhile) and sorted / filtered
// locally. Streams on hanime need a signed session, so this provider is index-only.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/imgurl"
)

const (
	hanimeDB      = "https://guest.freeanimehentai.net/api/v11/search_hvs"
	hanimeRefresh = 30 * time.Minute
)

var cacheDir = "./cache"

// PrefetchImage, when set (by the image cache), fills the cache for an outside image URL. hanime pre-fills the
// box art of what the home rows and first list pages show, so the phone never waits on hanime-cdn (1-2 s per image).
var PrefetchImage func(rawURL string)

// Minor-coded settings stay hidden (the only filter; see reject in jable.go).
var hiddenTags = map[string]bool{"school girl": true, "2000-year-old dragon girl": true}

var tagZh = map[string]string{
	"blow job": "口交", "hd": "高清", "big boobs": "巨乳", "censored": "有码", "creampie": "中出", "plot": "剧情", "uncensored": "无码", "facial": "颜射",
	"anal": "肛交", "harem": "后宫", "bondage": "捆绑", "boob job": "乳交", "virgin": "处女", "toys": "道具", "fantasy": "奇幻", "gangbang": "群交",
	"hand job": "手交", "public sex": "野外", "yuri": "百合", "glasses": "眼镜", "monster": "怪物", "incest": "近亲", "x-ray": "透视", "teacher": "教师",
	"vanilla": "纯爱", "ahegao": "阿嘿颜", "tentacle": "触手", "masturbation": "自慰", "cosplay": "角色扮演", "maid": "女仆", "filmed": "偷拍", "ntr": "NTR",
	"swimsuit": "泳装", "bdsm": "SM", "milf": "人妻", "watersports": "放尿", "comedy": "喜剧", "orgy": "乱交", "threesome": "3P", "horror": "恐怖",
	"ugly bastard": "丑男", "dark skin": "黑皮", "pov": "主观视角", "mind break": "恶堕", "lactation": "母乳", "mind control": "催眠", "nurse": "护士",
	"futanari": "扶她", "foot job": "足交", "inflation": "腹胀", "rimjob": "舔肛", "scat": "重口", "pregnant": "怀孕", "3d": "3D", "tsundere": "傲娇",
	"nekomimi": "猫耳", "softcore": "轻口", "trap": "伪娘", "yaoi": "耽美",
}

func zh(t string) string {
	if v, ok := tagZh[t]; ok {
		return v
	}
	return t
}

func fromZh(t string) string {
	for k, v := range tagZh {
		if v == t {
			return k
		}
	}
	return t
}

type hanimeRaw struct {
	ID           any     `json:"id"`
	Name         string  `json:"name"`
	SearchTitles *string `json:"search_titles"`
	Slug         string  `json:"slug"`
	Description  string  `json:"description"`
	Views        any     `json:"views"`
	CoverURL     string  `json:"cover_url"`
	PosterURL    string  `json:"poster_url"`
	Brand        string  `json:"brand"`
	Likes        any     `json:"likes"`
	Dislikes     any     `json:"dislikes"`
	Tags         any     `json:"tags"`
	CreatedAt    *string `json:"created_at"`
	ReleasedAt   *string `json:"released_at"`
}

type hEntry struct {
	id, name, slug, series     string
	part                       int
	jp, titles, norm, overview string
	views, likes, dislikes     float64
	score                      float64
	rating                     *float64
	brand                      string
	tags                       []string
	released, created          *string
	poster, cover              *string
	rawPoster                  string
}

// anyNum is JavaScript's Number(v) for finite values, else 0.
func anyNum(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsInf(f, 0) {
			return 0
		}
		return f
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

func anyStr(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return ""
}

// wilson is the lower bound of the Wilson interval: ranks 950 likes / 50 dislikes above 9 / 0.
func wilson(up, down float64) float64 {
	n := up + down
	if n == 0 {
		return 0
	}
	z, p := 1.96, up/n
	return (p + z*z/(2*n) - z*math.Sqrt((p*(1-p)+z*z/(4*n))/n)) / (1 + z*z/n)
}

var (
	brRe       = regexp.MustCompile(`(?i)<br\s*/?>`)
	pEndRe     = regexp.MustCompile(`(?i)</p>`)
	blankLines = regexp.MustCompile(`\n\s*\n\s*`)
	jpRe       = regexp.MustCompile(`[\x{3040}-\x{30FF}\x{3400}-\x{9FFF}][\x{3000}-\x{30FF}\x{3400}-\x{9FFF}\x{FF00}-\x{FFEF}0-9０-９！？!?〜~・･ 　]*`)
	digitAny   = regexp.MustCompile(`\d|[０-９]`)
	partRe     = regexp.MustCompile(`^(.*?)\s+(\d+)$`)
	tagStrip   = regexp.MustCompile(`[\[\]']`)
)

func strip(html string) string {
	s := brRe.ReplaceAllString(html, "\n")
	s = pEndRe.ReplaceAllString(s, "\n")
	s = tagRe.ReplaceAllString(s, "")
	s = strings.ReplaceAll(s, "&amp;", "&")
	s = strings.ReplaceAll(s, "&quot;", `"`)
	s = strings.ReplaceAll(s, "&#39;", "'")
	return strings.TrimSpace(blankLines.ReplaceAllString(s, "\n\n"))
}

// japanese: the Japanese title hidden in search_titles — the better keyword where releases carry the original name.
func japanese(titles string, part int) string {
	jp := strings.TrimSpace(jpRe.FindString(titles))
	if jp != "" && part != 0 && !digitAny.MatchString(jp) {
		jp = fmt.Sprintf("%s %d", jp, part)
	}
	return jp
}

func hanimeEntry(r hanimeRaw) hEntry {
	var tags []string
	var rawTags []string
	switch t := r.Tags.(type) {
	case []any:
		for _, x := range t {
			rawTags = append(rawTags, anyStr(x))
		}
	default:
		rawTags = strings.Split(tagStrip.ReplaceAllString(anyStr(t), ""), ",")
	}
	for _, t := range rawTags {
		if t = strings.ToLower(strings.TrimSpace(t)); t != "" {
			tags = append(tags, t)
		}
	}
	name := strings.TrimSpace(r.Name)
	series, part := name, 0
	if m := partRe.FindStringSubmatch(name); m != nil {
		series = strings.TrimSpace(m[1])
		part, _ = strconv.Atoi(m[2])
	}
	st := ""
	titles := strings.ToLower(r.Name)
	if r.SearchTitles != nil {
		st = *r.SearchTitles
		titles = strings.ToLower(st)
	}
	likes, dislikes := anyNum(r.Likes), anyNum(r.Dislikes)
	var rating *float64
	if likes+dislikes >= 5 {
		rating = fp(jsRound(likes/(likes+dislikes)*100) / 10)
	}
	date := func(s *string) *string {
		if s == nil {
			return nil
		}
		v := *s
		if len(v) > 10 {
			v = v[:10]
		}
		return &v
	}
	return hEntry{
		id: anyStr(r.ID), name: name, slug: r.Slug, series: series, part: part,
		jp: japanese(st, part), titles: titles, norm: normTitle(r.Name + " " + st), overview: strip(r.Description),
		views: anyNum(r.Views), likes: likes, dislikes: dislikes, score: wilson(likes, dislikes), rating: rating,
		brand: r.Brand, tags: tags, released: date(r.ReleasedAt), created: date(r.CreatedAt),
		// hanime's naming is inverted: cover_url is the 268×394 box art, poster_url the wide key art.
		poster: imgurl.ExtURL(r.CoverURL), cover: imgurl.ExtURL(r.PosterURL), rawPoster: r.CoverURL,
	}
}

type hanimeIndex struct {
	at       time.Time
	items    []hEntry
	bySeries map[string][]hEntry
}

var (
	hanimeMu      sync.Mutex
	hdb           *hanimeIndex
	hanimeLoading chan struct{}
	hanimeLoadErr error
)

func buildIndex(raw []hanimeRaw, at time.Time) *hanimeIndex {
	idx := &hanimeIndex{at: at, bySeries: map[string][]hEntry{}}
	for _, r := range raw {
		if anyStr(r.ID) == "" || anyStr(r.ID) == "0" || r.Name == "" {
			continue
		}
		e := hanimeEntry(r)
		hidden := false
		for _, t := range e.tags {
			if hiddenTags[t] {
				hidden = true
			}
		}
		if !hidden {
			idx.items = append(idx.items, e)
		}
	}
	for _, e := range idx.items {
		idx.bySeries[e.series] = append(idx.bySeries[e.series], e)
	}
	for _, l := range idx.bySeries {
		sort.SliceStable(l, func(a, b int) bool { return l[a].part < l[b].part })
	}
	return idx
}

func hanimeFile() string { return filepath.Join(cacheDir, "catalog", "hanime.json") }

func hanimeDownload() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", hanimeDB, nil)
	req.Header.Set("user-agent", UA)
	req.Header.Set("origin", "https://hanime.tv")
	req.Header.Set("referer", "https://hanime.tv/")
	res, err := egress.Client(egress.Hanime, true).Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("hanime 索引返回 %d", res.StatusCode)
	}
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	var body struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(b, &body); err != nil {
		return err
	}
	var raw []hanimeRaw
	if len(body.Data) > 0 {
		if err := json.Unmarshal(body.Data, &raw); err != nil {
			return err
		}
	}
	if len(raw) < 500 {
		return fmt.Errorf("hanime 索引只有 %d 条", len(raw))
	}
	f := hanimeFile()
	_ = os.MkdirAll(filepath.Dir(f), 0o755)
	if err := os.WriteFile(f+".tmp", body.Data, 0o644); err == nil {
		_ = os.Rename(f+".tmp", f)
	}
	idx := buildIndex(raw, time.Now())
	hanimeMu.Lock()
	hdb = idx
	hanimeMu.Unlock()
	go warmPosters(idx.items)
	return nil
}

func warmPosters(items []hEntry) {
	if PrefetchImage == nil {
		return
	}
	seen := map[string]bool{}
	var queue []string
	year := time.Now().Add(-365 * 24 * time.Hour).Format("2006-01-02")
	var lists [][]hEntry
	for _, k := range []string{"rating", "views", "released", "added", "likes"} {
		l := append([]hEntry(nil), items...)
		sort.SliceStable(l, hanimeSorts[k](l))
		lists = append(lists, l)
	}
	var recent []hEntry
	for _, e := range items {
		if strOrNull(e.released) >= year {
			recent = append(recent, e)
		}
	}
	sort.SliceStable(recent, hanimeSorts["rating"](recent))
	lists = append(lists, recent)
	for _, l := range lists {
		for _, e := range l[:min(120, len(l))] {
			if e.rawPoster != "" && !seen[e.rawPoster] {
				seen[e.rawPoster] = true
				queue = append(queue, e.rawPoster)
			}
		}
	}
	ch := make(chan string)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for u := range ch {
				PrefetchImage(u)
			}
		}()
	}
	for _, u := range queue {
		ch <- u
	}
	close(ch)
	wg.Wait()
}

// hanimeLoad returns the index: from disk on first use (refreshed in the background), downloaded when older than 30 min.
func hanimeLoad() (*hanimeIndex, error) {
	hanimeMu.Lock()
	if hdb == nil {
		if b, err := os.ReadFile(hanimeFile()); err == nil {
			var raw []hanimeRaw
			if json.Unmarshal(b, &raw) == nil {
				hdb = buildIndex(raw, time.Time{}) // from disk: serve it, refresh in the background
				go warmPosters(hdb.items)
			}
		}
	}
	if hdb != nil && time.Since(hdb.at) <= hanimeRefresh {
		d := hdb
		hanimeMu.Unlock()
		return d, nil
	}
	wait := hanimeLoading
	if wait == nil {
		wait = make(chan struct{})
		hanimeLoading = wait
		go func() {
			err := hanimeDownload()
			if err != nil {
				slog.Warn("hanime index refresh failed", "mod", "hanime", "err", err)
			}
			hanimeMu.Lock()
			hanimeLoadErr = err
			hanimeLoading = nil
			hanimeMu.Unlock()
			close(wait)
		}()
	}
	d := hdb
	hanimeMu.Unlock()
	if d != nil {
		return d, nil
	}
	<-wait
	hanimeMu.Lock()
	defer hanimeMu.Unlock()
	if hdb == nil {
		return nil, hanimeLoadErr
	}
	return hdb, nil
}

func strOrNull(s *string) string {
	if s == nil {
		return "null"
	}
	return *s
}

func hanimeCard(e hEntry) Item {
	var sub []string
	if e.brand != "" {
		sub = append(sub, e.brand)
	}
	if e.released != nil && len(*e.released) >= 4 {
		sub = append(sub, (*e.released)[:4])
	}
	tags := []string{}
	for _, t := range e.tags {
		if t != "hd" && len(tags) < 6 {
			tags = append(tags, zh(t))
		}
	}
	return Item{
		ID: e.id, Title: e.name, Subtitle: strings.Join(sub, " · "), Poster: e.poster, PosterAspect: 268.0 / 394, Landscape: orNull(e.cover),
		Rating: e.rating, Votes: ip(int64(e.likes + e.dislikes)), Views: ip(int64(e.views)), Date: e.released, Added: orNull(e.created),
		Blurb: runesFrom(spaceRe.ReplaceAllString(e.overview, " "), 140), Tags: tags,
	}
}

// orNull keeps a nil pointer as an explicit null in the answer for optional fields TS sets to null.
func orNull(s *string) *string { return s }

type sortFn func(l []hEntry) func(a, b int) bool

var hanimeSorts = map[string]sortFn{
	"rating": func(l []hEntry) func(a, b int) bool { return func(a, b int) bool { return l[a].score > l[b].score } },
	"views":  func(l []hEntry) func(a, b int) bool { return func(a, b int) bool { return l[a].views > l[b].views } },
	"released": func(l []hEntry) func(a, b int) bool {
		return func(a, b int) bool { return strOrNull(l[a].released) > strOrNull(l[b].released) }
	},
	"added": func(l []hEntry) func(a, b int) bool {
		return func(a, b int) bool {
			ca, cb := strOrNull(l[a].created), strOrNull(l[b].created)
			if ca != cb {
				return ca > cb
			}
			ia, _ := strconv.ParseFloat(l[a].id, 64)
			ib, _ := strconv.ParseFloat(l[b].id, 64)
			return ia > ib
		}
	},
	"likes": func(l []hEntry) func(a, b int) bool { return func(a, b int) bool { return l[a].likes > l[b].likes } },
}

func sortEntries(l []hEntry, by string) {
	f, ok := hanimeSorts[by]
	if !ok {
		f = hanimeSorts["rating"]
	}
	sort.SliceStable(l, f(l))
}

// hanime has no stills; its video page carries the player's storyboard (one sprite of frames across the episode),
// kept for a week.
var (
	boardMu sync.Mutex
	boards  = map[string]struct {
		at time.Time
		v  *Storyboard
	}{}
	sbURL = regexp.MustCompile(`"storyboard_url":\[0,"(https://[^"]+)"\]`)
)

func storyboardOf(slug string) *Storyboard {
	boardMu.Lock()
	hit, ok := boards[slug]
	boardMu.Unlock()
	if ok && time.Since(hit.at) < 7*24*time.Hour {
		return hit.v
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://hanime.tv/videos/hentai/"+imgurl.EncodeURIComponent(slug), nil)
	req.Header.Set("user-agent", UA)
	res, err := egress.Client(egress.Hanime, true).Do(req)
	var b []byte
	if err == nil {
		b, err = io.ReadAll(res.Body)
		res.Body.Close()
	}
	if err != nil {
		slog.Warn("hanime storyboard failed", "mod", "hanime", "slug", slug, "err", err)
		return nil // not cached: try again next open
	}
	html := strings.ReplaceAll(string(b), "&quot;", `"`)
	n := func(k string) int {
		v, _ := strconv.Atoi(group(regexp.MustCompile(`"`+k+`":\[0,(\d+)\]`), html, 1))
		return v
	}
	var v *Storyboard
	if u := group(sbURL, html, 1); u != "" && n("storyboard_columns") != 0 && n("storyboard_rows") != 0 {
		ext := u
		if p := imgurl.ExtURL(u); p != nil {
			ext = *p
		}
		cnt := n("storyboard_tile_count")
		if cnt == 0 {
			cnt = n("storyboard_columns") * n("storyboard_rows")
		}
		v = &Storyboard{URL: ext, Cols: n("storyboard_columns"), Rows: n("storyboard_rows"), Count: cnt}
	}
	boardMu.Lock()
	if len(boards) > 2000 {
		clear(boards)
	}
	boards[slug] = struct {
		at time.Time
		v  *Storyboard
	}{time.Now(), v}
	boardMu.Unlock()
	return v
}

func hanimeProvider() *Provider {
	return &Provider{
		ID: "hanime", Name: "hanime 索引", Kind: Hentai,
		Note:      "hanime.tv 公开索引，每 6 小时更新；评分 = 赞 / (赞 + 踩)",
		TagFilter: true,
		Sorts:     []Sort{{"rating", "评分"}, {"released", "发售"}, {"added", "上架"}, {"views", "播放"}, {"likes", "点赞"}},
		Home: func() ([]HomeRow, error) {
			d, err := hanimeLoad()
			if err != nil {
				return nil, err
			}
			year := time.Now().Add(-365 * 24 * time.Hour).Format("2006-01-02")
			top := func(by string, keep func(hEntry) bool) []Item {
				var l []hEntry
				for _, e := range d.items {
					if keep == nil || keep(e) {
						l = append(l, e)
					}
				}
				sortEntries(l, by)
				out := []Item{}
				for _, e := range l[:min(20, len(l))] {
					out = append(out, hanimeCard(e))
				}
				return out
			}
			return []HomeRow{
				{ID: "added", Title: "最近上架", Query: map[string]string{"sort": "added"}, Items: top("added", nil)},
				{ID: "recent-top", Title: "近一年好评", Query: map[string]string{"sort": "rating", "since": year},
					Items: top("rating", func(e hEntry) bool { return strOrNull(e.released) >= year })},
				{ID: "rating", Title: "评分最高", Query: map[string]string{"sort": "rating"}, Items: top("rating", nil)},
				{ID: "views", Title: "播放最多", Query: map[string]string{"sort": "views"}, Items: top("views", nil)},
				{ID: "released", Title: "最新发售", Query: map[string]string{"sort": "released"}, Items: top("released", nil)},
			}, nil
		},
		List: func(q ListQuery) (Page[Item], error) {
			d, err := hanimeLoad()
			if err != nil {
				return Page[Item]{}, err
			}
			tag := ""
			if q.Tag != "" {
				tag = fromZh(q.Tag)
			}
			needle := strings.ToLower(strings.TrimSpace(q.Q))
			var hits []hEntry
			for _, e := range d.items {
				if tag != "" && !contains(e.tags, tag) {
					continue
				}
				if needle != "" && !strings.Contains(e.titles, needle) && !strings.Contains(e.jp, needle) {
					continue
				}
				if q.Person != "" && e.brand != q.Person { // brands double as the "person" facet for 里番
					continue
				}
				if q.Since != "" && strOrNull(e.released) < q.Since {
					continue
				}
				hits = append(hits, e)
			}
			sortEntries(hits, q.Sort)
			start := (q.Page - 1) * q.Size
			items := []Item{}
			for i := start; i < start+q.Size && i < len(hits); i++ {
				items = append(items, hanimeCard(hits[i]))
			}
			return Page[Item]{Items: items, Total: len(hits), Page: q.Page, HasMore: start+q.Size < len(hits)}, nil
		},
		Item: func(id string) (*Detail, error) {
			d, err := hanimeLoad()
			if err != nil {
				return nil, err
			}
			var e *hEntry
			for k := range d.items {
				if d.items[k].id == id {
					e = &d.items[k]
					break
				}
			}
			if e == nil {
				return nil, nil
			}
			c := hanimeCard(*e)
			c.Tags = []string{}
			for _, t := range e.tags {
				if t != "hd" {
					c.Tags = append(c.Tags, zh(t))
				}
			}
			eval, views := "", ""
			if e.likes+e.dislikes > 0 {
				eval = fmt.Sprintf("%d 赞 · %d 踩", int64(e.likes), int64(e.dislikes))
			}
			if e.views > 0 {
				views = thousands(int64(e.views))
			}
			eps := []Item{}
			series := d.bySeries[e.series]
			if series == nil {
				series = []hEntry{*e}
			}
			for _, x := range series {
				eps = append(eps, hanimeCard(x))
			}
			return &Detail{
				Item: c, Storyboard: storyboardOf(e.slug), Overview: e.overview, OriginalTitle: e.jp, Brand: e.brand,
				Facts:    facts(Fact{"厂牌", e.brand}, Fact{"发售", derefOr(e.released)}, Fact{"上架", derefOr(e.created)}, Fact{"评价", eval}, Fact{"播放", views}),
				Episodes: eps, Keyword: firstNonEmpty(e.jp, e.name),
				SourceURL: "https://hanime.tv/videos/hentai/" + imgurl.EncodeURIComponent(e.slug), Aliases: e.norm,
			}, nil
		},
		Tags: func() ([]TagCount, error) {
			d, err := hanimeLoad()
			if err != nil {
				return nil, err
			}
			count := map[string]int{}
			var order []string
			for _, e := range d.items {
				for _, t := range e.tags {
					if t == "hd" {
						continue
					}
					if _, ok := count[t]; !ok {
						order = append(order, t)
					}
					count[t]++
				}
			}
			sort.SliceStable(order, func(a, b int) bool { return count[order[a]] > count[order[b]] })
			out := []TagCount{}
			for _, t := range order {
				out = append(out, TagCount{Name: zh(t), Count: count[t]})
			}
			return out, nil
		},
	}
}

func derefOr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// hanimeTitlesOf: all titles of an entry (romaji, English, Japanese), normalised, for matching the 里番 library.
func hanimeTitlesOf(id string) string {
	hanimeMu.Lock()
	defer hanimeMu.Unlock()
	if hdb == nil {
		return ""
	}
	for _, e := range hdb.items {
		if e.id == id {
			return e.norm
		}
	}
	return ""
}

// ---------- title normalisation ----------

var (
	t2sOnce sync.Once
	t2s     map[rune]rune
	keepRe  = regexp.MustCompile(`[^0-9a-z\x{3040}-\x{30ff}\x{3400}-\x{9fff}]`)
)

func toSimplified(s string) string {
	t2sOnce.Do(func() {
		r := []rune(t2sPairs)
		t2s = make(map[rune]rune, len(r)/2)
		for i := 0; i+1 < len(r); i += 2 {
			t2s[r[i]] = r[i+1]
		}
	})
	return strings.Map(func(r rune) rune {
		if v, ok := t2s[r]; ok {
			return v
		}
		return r
	}, s)
}

// normTitle: the 里番 library names series in (Simplified) Chinese with the Japanese title as OriginalTitle; hanime's
// search_titles carries the Japanese title, Hanime1 mostly a Traditional Chinese one. NFKC, Traditional →
// Simplified (character level), dropping punctuation and "THE ANIMATION" lets every side match.
func normTitle(s string) string {
	s = toSimplified(strings.ToLower(norm.NFKC.String(s)))
	s = strings.ReplaceAll(s, "the animation", "")
	return keepRe.ReplaceAllString(s, "")
}

// ToSimplified: Traditional → Simplified Chinese, character by character (里番 ingest compares Bangumi's names).
func ToSimplified(s string) string { return toSimplified(s) }

// HanimeJapanese: a romaji series name (English-subbed 里番 releases) → its Japanese title from hanime's database,
// which Bangumi can search ("" when not known). A release often carries a short name: the start of hanime's
// series name counts.
func HanimeJapanese(name string, normf func(string) string) string {
	idx, err := hanimeLoad()
	if err != nil || idx == nil {
		return ""
	}
	n := normf(name)
	if len([]rune(n)) < 5 {
		return ""
	}
	for _, e := range idx.items {
		jp := strings.TrimSpace(jpRe.FindString(e.titles))
		if jp == "" {
			continue
		}
		sn := normf(e.series)
		if n == sn || (len([]rune(n)) >= 6 && strings.HasPrefix(sn, n)) || (len([]rune(sn)) >= 8 && strings.Contains(n, sn)) {
			return jp
		}
	}
	return ""
}
