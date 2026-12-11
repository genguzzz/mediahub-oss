package catalog

// JavDB: 有碼 and 無碼 daily / weekly / monthly rankings with user ratings, latest releases, the actress index
// with avatars, per-actress lists sortable by date / rating / heat, search by 番号. Pages come through the source's
// exit (egress: JavDB refuses some countries). The 無碼 section needs an account (javdb_session.go).

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/imgurl"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// avIntro: JavDB and Jable carry no plot text, so the intro is the full original title (for JAV the premise)
// plus one line built from the facts: cast, studio, length, genres.
func avIntro(title string, people []string, studio string, minutes int, tags []string) string {
	var line []string
	if len(people) > 0 {
		line = append(line, strings.Join(people[:min(4, len(people))], "、")+" 主演")
	}
	if studio != "" {
		line = append(line, studio+" 出品")
	}
	if minutes > 0 {
		line = append(line, fmt.Sprintf("片长 %d 分钟", minutes))
	}
	tagLine := ""
	if len(tags) > 0 {
		tagLine = "类别：" + strings.Join(tags[:min(8, len(tags))], "、") + "。"
	}
	second := ""
	if len(line) > 0 {
		second = strings.Join(line, "，") + "。"
	}
	second += tagLine
	var parts []string
	if t := strings.TrimSpace(title); t != "" {
		parts = append(parts, t)
	}
	if second != "" {
		parts = append(parts, second)
	}
	return strings.Join(parts, "\n\n")
}

var (
	jdbID        = regexp.MustCompile(`href="/v/(\w+)"`)
	jdbStrong    = regexp.MustCompile(`<strong>([^<]+)</strong>`)
	jdbTitle     = regexp.MustCompile(`<div class="video-title">([\s\S]*?)</div>`)
	jdbStrongAny = regexp.MustCompile(`<strong>[^<]*</strong>`)
	jdbScore     = regexp.MustCompile(`([\d.]+)分,\s*由(\d+)人評價`)
	jdbTag       = regexp.MustCompile(`<span class="tag[^"]*">([^<]+)</span>`)
	jdbImg       = regexp.MustCompile(`<img[^>]*src="([^"]+)"`)
	jdbDate      = regexp.MustCompile(`<div class="meta">\s*(\d{4}-\d{2}-\d{2})`)
	jdbItem      = regexp.MustCompile(`<div class="item">`)
	jdbNext      = regexp.MustCompile(`class="pagination-next"`)
)

func scoreOf(m []string) (*float64, *int64) {
	if m == nil {
		return nil, nil
	}
	f, _ := strconv.ParseFloat(m[1], 64)
	n, _ := strconv.ParseInt(m[2], 10, 64)
	return fp(jsRound(f*20) / 10), &n
}

func javdbCard(h string) *Item {
	id := group(jdbID, h, 1)
	if id == "" {
		return nil
	}
	code := strings.TrimSpace(group(jdbStrong, h, 1))
	titleHTML := group(jdbTitle, h, 1)
	if loc := jdbStrongAny.FindStringIndex(titleHTML); loc != nil {
		titleHTML = titleHTML[:loc[0]] + titleHTML[loc[1]:]
	}
	title := text(titleHTML)
	if reject.MatchString(title) {
		return nil
	}
	tags := []string{}
	for _, m := range jdbTag.FindAllStringSubmatch(h, -1) {
		t := strings.TrimSpace(m[1])
		// "可播放" is JavDB's own player; online sources here come from the stream providers.
		if t != "" && t != "可播放" {
			tags = append(tags, strings.ReplaceAll(t, "鏈", "链"))
		}
	}
	rating, votes := scoreOf(jdbScore.FindStringSubmatch(h))
	return &Item{
		ID: id, Code: code, Title: firstNonEmpty(title, code, id),
		Poster: imgurl.ExtURL(group(jdbImg, h, 1)), PosterCrop: "right",
		Rating: rating, Votes: votes, Date: spOrNil(group(jdbDate, h, 1)), Tags: tags,
	}
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

func javdbPage(html string, n int) Page[Item] {
	items := []Item{}
	for _, c := range chunks(html, jdbItem) {
		if it := javdbCard(c); it != nil {
			items = append(items, *it)
		}
	}
	return Page[Item]{Items: items, Page: n, HasMore: jdbNext.MatchString(html)}
}

var javdbLists = map[string]func(p int) string{
	"daily":     func(int) string { return "/rankings/movies?p=daily&t=censored" },
	"weekly":    func(int) string { return "/rankings/movies?p=weekly&t=censored" },
	"monthly":   func(int) string { return "/rankings/movies?p=monthly&t=censored" },
	"latest":    func(p int) string { return fmt.Sprintf("/censored?page=%d", p) },
	"magnet":    func(p int) string { return fmt.Sprintf("/censored?vft=1&vst=2&page=%d", p) },
	"subtitle":  func(p int) string { return fmt.Sprintf("/censored?vft=2&page=%d", p) },
	"u_weekly":  func(int) string { return "/rankings/movies?p=weekly&t=uncensored" },
	"u_monthly": func(int) string { return "/rankings/movies?p=monthly&t=uncensored" },
	"u_latest":  func(p int) string { return fmt.Sprintf("/uncensored?page=%d", p) },
}

var javdbNeedsLogin = map[string]bool{"u_weekly": true, "u_monthly": true, "u_latest": true}

// Tag name → its list page ("/tags?c4=15"), learnt from detail pages. Tag lists need the account.
var (
	javdbTagMu    sync.Mutex
	javdbTagPages = map[string]string{}
)

var returned403 = regexp.MustCompile(`返回 403`)

// javdbGet loads a JavDB page with the logged-in session when there is one; a redirect to /login with a session
// means it expired (marked, then reported).
func javdbGet(path string, needsLogin bool) (string, error) {
	cookie := javdbCookie()
	if needsLogin && cookie == "" {
		return "", LoginRequired("JavDB")
	}
	html, err := proxied(javdbBase+path, cookie, egress.Javdb, nil)
	if err == nil {
		return html, nil
	}
	// 無碼 pages answer a missing/expired session with a redirect to /login (lists, detail) or a bare 403 (rankings).
	denied := isLoginRequired(err) || (needsLogin && returned403.MatchString(err.Error()))
	if denied && cookie != "" {
		javdbExpired()
	}
	if denied {
		return "", LoginRequired("JavDB")
	}
	return "", err
}

var javdbPersonSort = map[string]int{"released": 0, "rating": 1, "hot": 2, "want": 3, "watched": 4}

func javdbList(q ListQuery) (Page[Item], error) {
	var path string
	switch {
	case q.Person != "":
		path = fmt.Sprintf("/actors/%s?sort_type=%d&page=%d", imgurl.EncodeURIComponent(q.Person), javdbPersonSort[q.Sort], q.Page)
	case q.Q != "":
		path = fmt.Sprintf("/search?q=%s&f=all&page=%d", imgurl.EncodeURIComponent(q.Q), q.Page)
	case q.Tag != "":
		javdbTagMu.Lock()
		tp, ok := javdbTagPages[q.Tag]
		javdbTagMu.Unlock()
		if !ok {
			return Page[Item]{}, httpx.Errf(404, "先打开带这个标签的作品，再点标签")
		}
		sep := "?"
		if strings.Contains(tp, "?") {
			sep = "&"
		}
		html, err := javdbGet(fmt.Sprintf("%s%spage=%d", tp, sep, q.Page), true)
		if err != nil {
			return Page[Item]{}, err
		}
		return javdbPage(html, q.Page), nil
	default:
		f, ok := javdbLists[q.Sort]
		if !ok {
			f = javdbLists["weekly"]
		}
		path = f(q.Page)
	}
	ranking := q.Person == "" && q.Q == "" && strings.HasPrefix(path, "/rankings")
	if ranking && q.Page > 1 {
		return Page[Item]{Items: []Item{}, Page: q.Page}, nil
	}
	html, err := javdbGet(path, javdbNeedsLogin[q.Sort])
	if err != nil {
		return Page[Item]{}, err
	}
	r := javdbPage(html, q.Page)
	if ranking {
		r.HasMore, r.Total = false, len(r.Items)
	}
	return r, nil
}

var (
	jdbBlock    = regexp.MustCompile(`<div class="panel-block[^"]*">\s*<strong>([^<:：]+)[:：]?</strong>([\s\S]*?)</div>`)
	jdbActor    = regexp.MustCompile(`<a class="actor-female" href="/actors/(\w+)">([^<]+)</a>`)
	jdbLink     = regexp.MustCompile(`<a\b([^>]*)>([^<]+)</a>`)
	jdbHref     = regexp.MustCompile(`href="([^"]*)"`)
	jdbMagnet   = regexp.MustCompile(`class="magnet-name"`)
	jdbCurTitle = regexp.MustCompile(`<strong class="current-title">([^<]*)</strong>`)
	jdbCover    = regexp.MustCompile(`<img class="video-cover"[^>]*src="([^"]+)"`)
	jdbGallery  = regexp.MustCompile(`<div class="tile-images preview-images">([\s\S]*?)</article>`)
	jdbPreview  = regexp.MustCompile(`<a class="tile-item" href="([^"]+)"[^>]*>\s*<img src="([^"]+)"`)
	jdbDigits   = regexp.MustCompile(`\d+`)
	jdbNoiseTag = regexp.MustCompile(`單體作品|有碼|無碼`)
	wsAll       = regexp.MustCompile(`\s+`)
)

func javdbItem(id string) (*Detail, error) {
	html, err := javdbGet("/v/"+imgurl.EncodeURIComponent(id), false)
	if err != nil {
		return nil, err
	}
	if html == "" {
		return nil, nil
	}
	blocks := map[string]string{}
	for _, m := range jdbBlock.FindAllStringSubmatch(html, -1) {
		blocks[strings.TrimSpace(m[1])] = m[2]
	}
	val := func(k string) string {
		if v, ok := blocks[k]; ok {
			return text(v)
		}
		return ""
	}
	code := wsAll.ReplaceAllString(val("番號"), "")
	rating, votes := scoreOf(jdbScore.FindStringSubmatch(blocks["評分"]))
	scoreM := jdbScore.FindStringSubmatch(blocks["評分"])
	people := []Ref{}
	for _, m := range jdbActor.FindAllStringSubmatch(blocks["演員"], -1) {
		people = append(people, Ref{ID: m[1], Name: strings.TrimSpace(decode(m[2]))})
	}
	tags := []string{}
	javdbTagMu.Lock()
	for _, m := range jdbLink.FindAllStringSubmatch(blocks["類別"], -1) {
		name := strings.TrimSpace(decode(m[2]))
		href := group(jdbHref, m[1], 1)
		if name != "" && strings.HasPrefix(href, "/tags") {
			javdbTagPages[name] = decode(href)
		}
		tags = append(tags, name)
	}
	javdbTagMu.Unlock()
	magnets := len(jdbMagnet.FindAllStringIndex(html, -1))
	title := strings.TrimSpace(decode(group(jdbCurTitle, html, 1)))
	cover := group(jdbCover, html, 1)
	// Samples only: the same "tile-item" markup is used further down for related works.
	gallery := group(jdbGallery, html, 1)
	previews := []Preview{}
	for _, m := range jdbPreview.FindAllStringSubmatch(gallery, -1) {
		full, thumb := imgurl.ExtURL(decode(m[1])), imgurl.ExtURL(decode(m[2]))
		if full != nil && thumb != nil {
			previews = append(previews, Preview{Thumb: *thumb, Full: *full})
		}
	}
	names := make([]string, len(people))
	for i, p := range people {
		names[i] = p.Name
	}
	minutes, _ := strconv.Atoi(group(jdbDigits, val("時長"), 0))
	var introTags []string
	for _, t := range tags {
		if !jdbNoiseTag.MatchString(t) {
			introTags = append(introTags, t)
		}
	}
	scoreFact, magnetFact := "", ""
	if scoreM != nil {
		scoreFact = fmt.Sprintf("%s / 5 · %s 人评价", scoreM[1], scoreM[2])
	}
	if magnets > 0 {
		magnetFact = fmt.Sprintf("%d 个", magnets)
	}
	return &Detail{
		Item: Item{
			ID: id, Code: code, Title: firstNonEmpty(title, code, id),
			Poster: imgurl.ExtURL(cover), PosterCrop: "right", Landscape: imgurl.ExtURL(cover),
			Rating: rating, Votes: votes, Date: spOrNil(val("日期")), Tags: tags, People: people,
		},
		Previews: previews,
		Overview: avIntro(title, names, val("片商"), minutes, introTags),
		Brand:    val("片商"),
		Facts: facts(
			Fact{"番号", code}, Fact{"发行", val("日期")}, Fact{"时长", strings.Replace(val("時長"), "分鍾", "分钟", 1)},
			Fact{"片商", val("片商")}, Fact{"系列", val("系列")}, Fact{"导演", val("導演")}, Fact{"评分", scoreFact}, Fact{"磁链", magnetFact},
		),
		Episodes:  []Item{},
		Keyword:   firstNonEmpty(code, title),
		SourceURL: javdbBase + "/v/" + imgurl.EncodeURIComponent(id),
	}, nil
}

var (
	jdbActorBox = regexp.MustCompile(`<div class="box actor-box">`)
	jdbActorID  = regexp.MustCompile(`href="/actors/(\w+)"`)
	jdbStrongX  = regexp.MustCompile(`<strong>([\s\S]*?)</strong>`)
	jdbAvatar   = regexp.MustCompile(`<img class="avatar" src="([^"]+)"`)
	jdbTitleAt  = regexp.MustCompile(`title="([^"]*)"`)
)

func javdbPersons(sort string, n int) (Page[Person], error) {
	kind := "censored"
	if sort == "uncensored" {
		kind = "uncensored"
	}
	html, err := javdbGet(fmt.Sprintf("/actors/%s?page=%d", kind, n), false)
	if err != nil {
		return Page[Person]{}, err
	}
	items := []Person{}
	for _, h := range chunks(html, jdbActorBox) {
		id := group(jdbActorID, h, 1)
		if id == "" {
			continue
		}
		items = append(items, Person{ID: id, Name: text(group(jdbStrongX, h, 1)), Poster: imgurl.ExtURL(group(jdbAvatar, h, 1)),
			Aliases: sp(decode(group(jdbTitleAt, h, 1)))})
	}
	return Page[Person]{Items: items, Page: n, HasMore: jdbNext.MatchString(html)}, nil
}

func javdbProvider() *Provider {
	p := &Provider{
		ID: "javdb", Name: "JavDB", Kind: AV,
		Note: "JavDB 有码、无码排行与评分（经家宽代理；无码需在设置里登录 JavDB）",
		Sorts: []Sort{{"weekly", "周榜"}, {"daily", "日榜"}, {"monthly", "月榜"}, {"latest", "最新"}, {"magnet", "新磁链"}, {"subtitle", "有字幕"},
			{"u_weekly", "无码周榜"}, {"u_monthly", "无码月榜"}, {"u_latest", "无码最新"}},
		PersonSorts:      []Sort{{"released", "发行"}, {"rating", "评分"}, {"hot", "热度"}, {"want", "想看"}, {"watched", "看过"}},
		PersonIndexSorts: []Sort{{"hot", "有码"}, {"uncensored", "无码"}},
		TagFilter:        true, // tags from detail pages (their list pages are learnt there; need the account)
		List:             javdbList,
		Item:             javdbItem,
		Tags:             func() ([]TagCount, error) { return []TagCount{}, nil },
		Persons:          javdbPersons,
	}
	p.Home = func() ([]HomeRow, error) {
		// 無碼 rows only with a live session (without one they would just be login errors).
		loggedIn := javdbCookie() != ""
		var rows [][2]string
		for _, r := range [][2]string{{"weekly", "周榜"}, {"daily", "日榜"}, {"u_weekly", "无码周榜"}, {"monthly", "月榜"}, {"latest", "最新发行"}, {"u_latest", "无码最新"}} {
			if loggedIn || !javdbNeedsLogin[r[0]] {
				rows = append(rows, r)
			}
		}
		return homeRows(rows, 40, 20, javdbList), nil
	}
	return p
}

// homeRows loads the first page of each sort in parallel; a failed row is empty.
func homeRows(rows [][2]string, size, keep int, list func(ListQuery) (Page[Item], error)) []HomeRow {
	out := make([]HomeRow, len(rows))
	var wg sync.WaitGroup
	for i, r := range rows {
		wg.Add(1)
		go func() {
			defer wg.Done()
			items := []Item{}
			if pg, err := list(ListQuery{Sort: r[0], Page: 1, Size: size}); err == nil {
				items = pg.Items
				if keep > 0 && len(items) > keep {
					items = items[:keep]
				}
			}
			out[i] = HomeRow{ID: r[0], Title: r[1], Query: map[string]string{"sort": r[0]}, Items: items}
		}()
	}
	wg.Wait()
	return out
}
