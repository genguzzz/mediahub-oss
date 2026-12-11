package catalog

// Jable.TV: hot lists, latest uploads, the 無碼 category, the actress index and per-actress lists, search; and an
// online stream source: a 番号 maps to /videos/<code>/ (or <code>-c with Chinese subtitles), whose page carries a
// time-limited HLS URL (played by the phone directly). Pages load through FlareSolverr (Cloudflare challenge),
// using KVS's async blocks so a page of a list is one small request.

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/imgurl"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const jableBase = "https://jable.tv"

var (
	avCode = regexp.MustCompile(`(?i)^([A-Z0-9]{2,10}-\d{2,6}[A-Z]?)\s*`)
	// Sponsored entries Jable mixes into category lists ("[廣告] …").
	jableAd = regexp.MustCompile(`^\s*\[(廣告|广告)\]`)
	// Only titles that explicitly describe minors are dropped (owner's call: no other filtering).
	reject  = regexp.MustCompile(`(?i)ロリ|ショタ|幼女|幼[児少稚齢]|小学|中学|JS|JC|未成年|女子校生|女子[●〇]生`)
	cSuffix = regexp.MustCompile(`-c$`)
)

// jableBlock builds a KVS async block URL; params keep their order, lang=jp last.
func jableBlock(path, id string, params [][2]string) string {
	p := orderedParams{{"mode", "async"}, {"function", "get_block"}, {"block_id", id}}
	p = append(p, params...)
	p = append(p, [2]string{"lang", "jp"})
	return jableBase + path + "?" + p.String()
}

var (
	jblSlug    = regexp.MustCompile(`href="https://jable\.tv/videos/([^/"]+)/"`)
	jblTitle   = regexp.MustCompile(`<h6 class="title"><a[^>]*>([^<]*)</a>`)
	jblSub     = regexp.MustCompile(`<p class="sub-title">([\s\S]*?)</p>`)
	jblDataSrc = regexp.MustCompile(`data-src="([^"]+)"`)
	jblLabel   = regexp.MustCompile(`<span class="label">([^<]+)</span>`)
	jblBox     = regexp.MustCompile(`<div class="video-img-box`)
)

func codeSplit(full, slug string) (code, title string) {
	if m := avCode.FindStringSubmatch(full); m != nil {
		return strings.ToUpper(m[1]), full[len(m[0]):]
	}
	return strings.ToUpper(cSuffix.ReplaceAllString(slug, "")), full
}

func jableCard(h string) *Item {
	slug := group(jblSlug, h, 1)
	if slug == "" {
		return nil
	}
	full := strings.TrimSpace(decode(group(jblTitle, h, 1)))
	if reject.MatchString(full) || jableAd.MatchString(full) {
		return nil
	}
	code, title := codeSplit(full, slug)
	parts := strings.Split(group(jblSub, h, 1), "<svg")
	var nums []int64
	for _, part := range parts[1:] {
		nums = append(nums, int64(num(text("<svg"+part))))
	}
	at := func(i int) *int64 {
		if i < len(nums) {
			return ipOrNil(nums[i])
		}
		return nil
	}
	tags := []string{}
	if strings.HasSuffix(slug, "-c") {
		tags = append(tags, "中文字幕")
	}
	return &Item{
		ID: slug, Code: code, Title: title, Poster: imgurl.ExtURL(group(jblDataSrc, h, 1)), PosterAspect: 16.0 / 9,
		Views: at(0), Votes: at(1), Subtitle: group(jblLabel, h, 1), Tags: tags,
	}
}

func jablePage(html string, n, size int) Page[Item] {
	raw := chunks(html, jblBox)
	items := []Item{}
	for _, c := range raw {
		if it := jableCard(c); it != nil {
			items = append(items, *it)
		}
	}
	return Page[Item]{Items: items, Page: n, HasMore: len(raw) >= size}
}

// Tag name → its page ("/tags/<slug>/" or "/categories/<slug>/"), learnt from detail pages.
var (
	jableTagMu    sync.Mutex
	jableTagPages = map[string]string{}
)

var (
	jableHot        = map[string]string{"week": "video_viewed_week", "today": "video_viewed_today", "month": "video_viewed_month", "all": "video_viewed"}
	jablePersonSort = map[string]string{"released": "post_date", "views": "video_viewed", "favs": "most_favourited"}
)

func orDefault(m map[string]string, k, def string) string {
	if v, ok := m[k]; ok {
		return v
	}
	return def
}

func jableList(q ListQuery) (Page[Item], error) {
	var u string
	from := fmt.Sprint(q.Page)
	switch {
	case q.Person != "":
		u = jableBlock("/models/"+imgurl.EncodeURIComponent(q.Person)+"/", "list_videos_common_videos_list",
			[][2]string{{"sort_by", orDefault(jablePersonSort, q.Sort, "post_date")}, {"from", from}})
	case q.Q != "":
		u = jableBlock("/search/"+imgurl.EncodeURIComponent(q.Q)+"/", "list_videos_videos_list_search_result",
			[][2]string{{"q", q.Q}, {"sort_by", "post_date_and_popularity"}, {"from_videos", from}, {"from", from}})
	case q.Tag != "":
		jableTagMu.Lock()
		page, ok := jableTagPages[q.Tag]
		jableTagMu.Unlock()
		if !ok {
			return Page[Item]{}, httpx.Errf(404, "先打开带这个标签的作品，再点标签")
		}
		u = jableBlock(page, "list_videos_common_videos_list", [][2]string{{"sort_by", orDefault(jableHot, q.Sort, "post_date")}, {"from", from}})
	case q.Sort == "latest":
		u = jableBlock("/latest-updates/", "list_videos_latest_videos_list", [][2]string{{"sort_by", "post_date"}, {"from", from}})
	case q.Sort == "uncensored" || q.Sort == "uncensored_hot":
		by := jableHot["month"]
		if q.Sort == "uncensored" {
			by = "post_date"
		}
		u = jableBlock("/categories/uncensored/", "list_videos_common_videos_list", [][2]string{{"sort_by", by}, {"from", from}})
	default:
		u = jableBlock("/hot/", "list_videos_common_videos_list", [][2]string{{"sort_by", orDefault(jableHot, q.Sort, jableHot["week"])}, {"from", from}})
	}
	html, err := flare(u, false)
	if err != nil {
		return Page[Item]{}, err
	}
	return jablePage(html, q.Page, 24), nil
}

type jableVideo struct {
	title, code string
	cover, hls  string
	people      []Ref
	tags        []string
	views       int64
	note        string
}

var (
	jbl404    = regexp.MustCompile(`<title>404`)
	jblViews  = regexp.MustCompile(`<span class="mr-3">([\d ]+)</span>`)
	jblHLS    = regexp.MustCompile(`hlsUrl\s*=\s*'([^']+)'`)
	jblModel  = regexp.MustCompile(`<a class="model" href="https://jable\.tv/models/([^/"]+)/">[\s\S]*?(?:data-original-title|title)="([^"]+)"`)
	jblTags   = regexp.MustCompile(`<h5 class="tags[^"]*">([\s\S]*?)</h5>`)
	jblTagRef = regexp.MustCompile(`href="https://jable\.tv/(tags|categories)/([^/"]+)/"[^>]*>([^<]+)<`)
)

func jableVideoPage(slug string) (*jableVideo, error) {
	html, err := flare(jableBase+"/videos/"+imgurl.EncodeURIComponent(slug)+"/?lang=jp", true)
	if err != nil {
		return nil, err
	}
	if html == "" || jbl404.MatchString(html) {
		return nil, nil
	}
	og := func(p string) string {
		return decode(group(regexp.MustCompile(`<meta property="og:`+p+`" content="([^"]*)"`), html, 1))
	}
	full := og("title")
	code, title := codeSplit(full, slug)
	var views int64
	if m := jblViews.FindStringSubmatch(html); m != nil {
		views = int64(num(m[1]))
	}
	people := []Ref{}
	for _, m := range jblModel.FindAllStringSubmatch(html, -1) {
		people = append(people, Ref{ID: m[1], Name: decode(m[2])})
	}
	// Only the work's own tag block (<h5 class="tags …">); the page also lists every tag in its menus.
	tags := []string{}
	jableTagMu.Lock()
	for _, m := range jblTagRef.FindAllStringSubmatch(group(jblTags, html, 1), -1) {
		name := strings.TrimSpace(decode(m[3]))
		if name != "" {
			jableTagPages[name] = "/" + m[1] + "/" + m[2] + "/"
			tags = append(tags, name)
		}
	}
	jableTagMu.Unlock()
	return &jableVideo{title: title, code: code, cover: og("image"), hls: group(jblHLS, html, 1), people: people, tags: tags, views: views, note: og("description")}, nil
}

var (
	jblModelBox  = regexp.MustCompile(`<div class="horizontal-img-box`)
	jblModelID   = regexp.MustCompile(`href="https://jable\.tv/models/([^/"]+)/"`)
	jblModelName = regexp.MustCompile(`<h6 class="title">([^<]*)</h6>`)
	jblModelCnt  = regexp.MustCompile(`(\d+)\s*本映画`)
)

func jablePersons(sortBy string, n int) (Page[Person], error) {
	by := map[string]string{"hot": "avg_videos_popularity", "count": "total_videos", "recent": "last_content_date", "name": "title"}
	var u string
	// "人气" is the site's own default order of /models/ (the avg-popularity sort favours one-hit names).
	if _, ok := by[sortBy]; sortBy == "hot" || !ok {
		u = jableBase + "/models/"
		if n > 1 {
			u += fmt.Sprintf("%d/", n)
		}
		u += "?lang=jp"
	} else {
		u = jableBlock("/models/", "list_models_models_list", [][2]string{{"sort_by", by[sortBy]}, {"from", fmt.Sprint(n)}})
	}
	html, err := flare(u, false)
	if err != nil {
		return Page[Person]{}, err
	}
	raw := chunks(html, jblModelBox)
	items := []Person{}
	for _, h := range raw {
		id := group(jblModelID, h, 1)
		if id == "" {
			continue
		}
		p := Person{ID: id, Name: strings.TrimSpace(decode(group(jblModelName, h, 1))), Poster: imgurl.ExtURL(group(jdbImg, h, 1))}
		if c := int(num(group(jblModelCnt, h, 1))); c > 0 {
			p.Count = &c
		}
		items = append(items, p)
	}
	return Page[Person]{Items: items, Page: n, HasMore: len(raw) >= 20}, nil
}

func jableProvider() *Provider {
	return &Provider{
		ID: "jable", Name: "Jable", Kind: AV, Note: "Jable 热门与新片（可在线播放）",
		Sorts: []Sort{{"week", "本周热门"}, {"today", "今日热门"}, {"month", "本月热门"}, {"all", "总榜"}, {"latest", "最新上架"},
			{"uncensored", "无码最新"}, {"uncensored_hot", "无码热门"}},
		PersonSorts:      []Sort{{"released", "最新"}, {"views", "播放"}, {"favs", "收藏"}},
		PersonIndexSorts: []Sort{{"hot", "人气"}, {"count", "作品数"}, {"recent", "最近更新"}, {"name", "名字"}},
		TagFilter:        true,
		Home: func() ([]HomeRow, error) {
			return homeRows([][2]string{{"week", "本周热门"}, {"today", "今日热门"}, {"latest", "最新上架"}, {"uncensored", "无码最新"}, {"month", "本月热门"}}, 24, 0, jableList), nil
		},
		List: jableList,
		Item: func(id string) (*Detail, error) {
			v, err := jableVideoPage(id)
			if err != nil || v == nil {
				return nil, err
			}
			names := make([]string, len(v.people))
			for i, p := range v.people {
				names[i] = p.Name
			}
			var introTags []string
			for _, t := range v.tags {
				if t != "中国語字幕" {
					introTags = append(introTags, t)
				}
			}
			viewsFact, subFact := "", ""
			if v.views > 0 {
				viewsFact = thousands(v.views)
			}
			if strings.HasSuffix(id, "-c") {
				subFact = "中文字幕"
			}
			return &Detail{
				Item: Item{ID: id, Code: v.code, Title: v.title, Poster: imgurl.ExtURL(v.cover), PosterAspect: 16.0 / 9, Landscape: imgurl.ExtURL(v.cover),
					Views: ipOrNil(v.views), Tags: v.tags, People: v.people},
				Overview: avIntro(v.title, names, "", 0, introTags),
				Facts:    facts(Fact{"番号", v.code}, Fact{"播放", viewsFact}, Fact{"字幕", subFact}),
				Episodes: []Item{}, Keyword: v.code, Refs: map[string]string{"jable": id},
				SourceURL: jableBase + "/videos/" + imgurl.EncodeURIComponent(id) + "/",
			}, nil
		},
		Tags:    func() ([]TagCount, error) { return []TagCount{}, nil },
		Persons: jablePersons,
	}
}

var refOK = regexp.MustCompile(`^[\w-]{3,60}$`)

func jableStreams() *StreamProvider {
	return &StreamProvider{
		ID: "jable", Name: "Jable", Kinds: []Kind{AV}, Slow: true,
		Find: func(d *Detail, _ Kind) ([]StreamSource, error) {
			code := d.Code
			if code == "" && avCode.MatchString(d.Keyword) {
				code = d.Keyword
			}
			code = strings.ToLower(code)
			base := code
			if r, ok := d.Refs["jable"]; ok {
				base = r
			}
			base = cSuffix.ReplaceAllString(base, "")
			if base == "" {
				return []StreamSource{}, nil
			}
			slugs := []string{base, base + "-c"}
			found := make([]bool, len(slugs))
			var wg sync.WaitGroup
			for i, s := range slugs {
				wg.Add(1)
				go func() {
					defer wg.Done()
					v, err := jableVideoPage(s)
					found[i] = err == nil && v != nil && v.hls != ""
				}()
			}
			wg.Wait()
			var ok []string
			for i, s := range slugs {
				if found[i] {
					ok = append(ok, s)
				}
			}
			sort.SliceStable(ok, func(a, b int) bool { return strings.HasSuffix(ok[a], "-c") && !strings.HasSuffix(ok[b], "-c") })
			out := []StreamSource{}
			for _, s := range ok {
				note := "原版 · HLS"
				if strings.HasSuffix(s, "-c") {
					note = "中文字幕 · HLS"
				}
				out = append(out, StreamSource{Provider: "jable", Label: "Jable 在线", Note: note, Ref: s})
			}
			return out, nil
		},
		Resolve: func(ref string) (*Resolved, error) {
			if !refOK.MatchString(ref) {
				return nil, errors.New("播放源参数不对")
			}
			v, err := jableVideoPage(ref)
			if err != nil {
				return nil, err
			}
			if v == nil || v.hls == "" {
				return nil, errors.New("Jable 页面里没有播放地址")
			}
			return &Resolved{URI: v.hls, Headers: map[string]string{"Referer": jableBase + "/", "Origin": jableBase, "User-Agent": UA},
				Title: v.code + " " + v.title, Poster: imgurl.ExtURL(v.cover)}, nil
		},
	}
}
