package catalog

// Hanime1.me: a 里番 index (mostly Chinese-subtitled) and an online source. Lists are its genre / keyword searches
// (40 cards a page); a watch page has the Chinese and Japanese titles, the plot, tags (each a keyword search), views,
// date, studio, the series' episodes and plain <source> MP4 links (time-limited, not tied to an IP — the phone plays
// them directly). The site refuses datacenter addresses, so it needs an exit for `hanime1` in SOURCE_PROXY; without
// one the index is not offered. Its stream plays its own works and, matched by Japanese title and episode, hanime works.

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/imgurl"
)

const h1Base = "https://hanime1.me"

func hanime1Enabled() bool { return egress.ProxyOf(egress.Hanime1) != "" }

var h1Sort = map[string]string{
	"week": "本週排行", "day": "本日排行", "month": "本月排行", "new": "最新上市", "upload": "最新上傳", "views": "觀看次數", "likes": "讚好比例",
}

// The same request a plain HTTP client sends to the site, which it serves.
var h1Headers = map[string]string{
	"user-agent":      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36",
	"accept":          "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
	"accept-language": "zh-TW,zh;q=0.9,en;q=0.8,ja;q=0.7",
	"referer":         h1Base + "/",
}

var h1NormRe = regexp.MustCompile(`[\s\p{P}\p{S}_]+`)

func h1Norm(s string) string {
	return h1NormRe.ReplaceAllString(strings.ToLower(norm.NFKC.String(s)), "")
}

var (
	epHash  = regexp.MustCompile(`[#＃]\s*(\d{1,3})`)
	epTrail = regexp.MustCompile(`(\d{1,3})\s*(?:\[[^\]]*\]\s*)*$`)
)

// epOf: episode number in a title ("＃6", "#6", or a trailing number before [tags]); none = 1.
func epOf(t string) int {
	m := epHash.FindStringSubmatch(t)
	if m == nil {
		m = epTrail.FindStringSubmatch(strings.TrimSpace(t))
	}
	if m == nil {
		return 1
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func h1Page(path string) (string, error) { return proxied(h1Base+path, "", egress.Hanime1, h1Headers) }

var (
	h1Href    = regexp.MustCompile(`href="https://hanime1\.me/watch\?v=(\d+)"[^>]*>`)
	h1Img     = regexp.MustCompile(`<img[^>]*src="(https://vdownload\.hembed\.com/image/(cover|thumbnail)/[^"]+)"`)
	h1Title1  = regexp.MustCompile(`class="home-rows-videos-title"[^>]*>([\s\S]*?)</div>`)
	h1Title2  = regexp.MustCompile(`<div class="title">([\s\S]*?)</div>`)
	h1Likes   = regexp.MustCompile(`thumb_up</i>\s*(\d+)%`)
	h1NextRel = regexp.MustCompile(`rel="next"`)
)

// h1Anchors yields (id, inner HTML) for each watch link whose </a> follows within 1600 characters — the TS
// /href=…>([\s\S]{0,1600}?)<\/a>/g scan (RE2 caps repeats at 1000, so it is done by hand).
func h1Anchors(html string) [][2]string {
	var out [][2]string
	pos := 0
	for pos < len(html) {
		loc := h1Href.FindStringSubmatchIndex(html[pos:])
		if loc == nil {
			break
		}
		start, end := pos+loc[0], pos+loc[1]
		id := html[pos+loc[2] : pos+loc[3]]
		rest := html[end:]
		limit := len(runesFrom(rest, 1600))
		if i := strings.Index(rest[:min(len(rest), limit+4)], "</a>"); i >= 0 && i <= limit {
			out = append(out, [2]string{id, rest[:i]})
			pos = end + i + 4
		} else {
			_, w := utf8.DecodeRuneInString(html[start:])
			pos = start + w
		}
	}
	return out
}

// h1Cards: genre lists use portrait covers, keyword searches landscape thumbnails.
func h1Cards(html string) []Item {
	out := []Item{}
	seen := map[string]bool{}
	for _, a := range h1Anchors(html) {
		id, h := a[0], a[1]
		if seen[id] {
			continue
		}
		img := h1Img.FindStringSubmatch(h)
		t := group(h1Title1, h, 1)
		if !h1Title1.MatchString(h) {
			t = group(h1Title2, h, 1)
		}
		title := text(t)
		if img == nil || title == "" {
			continue
		}
		seen[id] = true
		it := Item{ID: id, Title: title, Poster: sp(decode(img[1])), Tags: []string{}}
		if img[2] == "thumbnail" {
			it.PosterAspect = 16.0 / 9
		}
		if m := h1Likes.FindStringSubmatch(h); m != nil {
			n, _ := strconv.ParseFloat(m[1], 64)
			it.Rating = fp(jsRound(n) / 10)
		}
		out = append(out, it)
	}
	return out
}

// Tag name → its search link from watch pages ("/search?tags[]=後宮&genre=裏番", "/search?query=…").
var (
	h1TagMu    sync.Mutex
	h1TagLinks = map[string]string{}
)

func h1List(q ListQuery) (Page[Item], error) {
	link := ""
	if q.Tag != "" {
		h1TagMu.Lock()
		link = h1TagLinks[q.Tag]
		h1TagMu.Unlock()
	}
	var params orderedParams
	if link != "" {
		if _, qs, ok := strings.Cut(link, "?"); ok {
			params = parseParams(qs)
		}
	}
	// A tag not seen on a watch page yet is searched as a keyword (what the site's own keyword tags are).
	if link == "" && (q.Q != "" || q.Tag != "") {
		params.set("query", firstNonEmpty(q.Q, q.Tag))
	} else if link == "" {
		params.set("genre", "裏番")
	}
	s, ok := h1Sort[q.Sort]
	if !ok {
		s = h1Sort["week"]
	}
	params.set("sort", s)
	if q.Page > 1 {
		params.set("page", strconv.Itoa(q.Page))
	}
	html, err := h1Page("/search?" + params.String())
	if err != nil {
		return Page[Item]{}, err
	}
	return Page[Item]{Items: h1Cards(html), Page: q.Page, HasMore: h1NextRel.MatchString(html)}, nil
}

type h1Source struct {
	uri  string
	size int
}

type h1Watch struct {
	detail  Detail
	sources []h1Source
}

func h1WatchPage(id string) (*h1Watch, error) {
	html, err := h1Page("/watch?v=" + imgurl.EncodeURIComponent(id))
	if err != nil || html == "" {
		return nil, err
	}
	w := parseWatch(html, id)
	return &w, nil
}

var (
	h1JP       = regexp.MustCompile(`<h3 id="shareBtn-title"[^>]*>([\s\S]*?)</h3>`)
	h1Caption  = regexp.MustCompile(`<div class="video-caption-text[^"]*"[^>]*>([\s\S]*?)</div>`)
	h1CN       = regexp.MustCompile(`>([^<>]{2,80})</div>\s*$`)
	h1OgImage  = regexp.MustCompile(`<meta property="og:image" content="([^"]+)"`)
	h1Meta     = regexp.MustCompile(`觀看次數：([^&<]+)&nbsp;&nbsp;(\d{4}-\d{2}-\d{2})`)
	h1Studio1  = regexp.MustCompile(`<img[^>]*class="[^"]*video-user-avatar[^"]*"[^>]*alt="([^"]*)"`)
	h1Studio2  = regexp.MustCompile(`alt="([^"]+)">\s*<img style="position: absolute`)
	h1Tag      = regexp.MustCompile(`<div class="single-video-tag"[^>]*><a[^>]*href="(/search\?[^"]*)"[^>]*>([\s\S]*?)</a>`)
	h1TagHash  = regexp.MustCompile(`^#\s*`)
	h1TagCount = regexp.MustCompile(`\s*\(\d+\)$`)
	h1Episode  = regexp.MustCompile(`data-href="https://hanime1\.me/watch\?v=(\d+)"[\s\S]*?<img class="main-thumb" src="([^"]+)"[\s\S]*?<h4 class="video-title">\s*<a[^>]*>([\s\S]*?)</a>`)
	h1SourceRe = regexp.MustCompile(`<source\b([^>]*)>`)
	h1Src      = regexp.MustCompile(`src="([^"]*)"`)
	h1Size     = regexp.MustCompile(`size="([^"]*)"`)
)

func parseWatch(html, id string) h1Watch {
	jp := text(group(h1JP, html, 1))
	capLoc := h1Caption.FindStringSubmatchIndex(html)
	capIdx, caption := 0, ""
	if capLoc != nil {
		capIdx, caption = capLoc[0], html[capLoc[2]:capLoc[3]]
	}
	cn := firstNonEmpty(text(group(h1CN, lastRunes(html[:capIdx], 400), 1)), jp)
	thumb := decode(group(h1OgImage, html, 1))
	meta := h1Meta.FindStringSubmatch(html)
	studio := text(firstNonEmpty(group(h1Studio1, html, 1), group(h1Studio2, html, 1)))
	if h1Studio1.MatchString(html) {
		studio = text(group(h1Studio1, html, 1))
	}
	// Tags: keyword ones (artist, circle: ?query=…) and genre ones (?tags[]=…&genre=裏番, with a count).
	tags := []string{}
	h1TagMu.Lock()
	for _, m := range h1Tag.FindAllStringSubmatch(html, -1) {
		name := strings.TrimSpace(h1TagCount.ReplaceAllString(h1TagHash.ReplaceAllString(text(m[2]), ""), ""))
		if name != "" {
			h1TagLinks[name] = decode(m[1])
			if !contains(tags, name) {
				tags = append(tags, name)
			}
		}
	}
	h1TagMu.Unlock()
	episodes := []Item{}
	if pl := strings.Index(html, "playlist-scroll"); pl >= 0 {
		seen := map[string]bool{} // the page has a desktop and a mobile playlist
		for _, m := range h1Episode.FindAllStringSubmatch(html[pl:], -1) {
			if seen[m[1]] {
				continue
			}
			seen[m[1]] = true
			episodes = append(episodes, Item{ID: m[1], Title: text(m[3]), Poster: sp(decode(m[2])), PosterAspect: 16.0 / 9, Tags: []string{}})
		}
	}
	var sources []h1Source
	best := 0
	for _, m := range h1SourceRe.FindAllStringSubmatch(html, -1) {
		u := decode(group(h1Src, m[1], 1))
		size, _ := strconv.Atoi(group(h1Size, m[1], 1))
		if strings.HasPrefix(u, "https://") && strings.Contains(u, ".mp4") {
			sources = append(sources, h1Source{u, size})
			best = max(best, size)
		}
	}
	original := ""
	if jp != cn {
		original = jp
	}
	views, date, quality := "", "", ""
	if meta != nil {
		views, date = strings.TrimSpace(meta[1]), meta[2]
	}
	if best > 0 {
		quality = fmt.Sprintf("%dp", best)
	}
	return h1Watch{
		sources: sources,
		detail: Detail{
			Item: Item{ID: id, Title: cn, Poster: sp("https://vdownload.hembed.com/image/cover/" + id + ".jpg"), Landscape: spOrNil(thumb),
				Date: spOrNil(date), Tags: tags},
			OriginalTitle: original, Aliases: normTitle(cn) + "|" + normTitle(jp),
			Overview: text(caption),
			Facts:    facts(Fact{"厂牌", studio}, Fact{"上架", date}, Fact{"播放", views}, Fact{"画质", quality}),
			Episodes: episodes, Keyword: firstNonEmpty(jp, cn), Refs: map[string]string{"hanime1": id},
			SourceURL: h1Base + "/watch?v=" + id, SourceName: "Hanime1",
		},
	}
}

var digitsID = regexp.MustCompile(`^\d{1,9}$`)

func hanime1Provider() *Provider {
	return &Provider{
		ID: "hanime1", Name: "Hanime1", Kind: Hentai,
		Note: "hanime1.me 里番（多为中文字幕；需在 SOURCE_PROXY 给 hanime1 配出口）",
		Sorts: []Sort{{"week", "本周排行"}, {"new", "最新上市"}, {"day", "今日排行"}, {"month", "本月排行"}, {"views", "播放最多"},
			{"likes", "好评率"}, {"upload", "最新上传"}},
		TagFilter: true, // a tag is a keyword search on the site
		Home: func() ([]HomeRow, error) {
			return homeRows([][2]string{{"week", "本周排行"}, {"new", "最新上市"}, {"likes", "好评率最高"}}, 40, 20, h1List), nil
		},
		List: h1List,
		Item: func(id string) (*Detail, error) {
			if !digitsID.MatchString(id) {
				return nil, nil
			}
			w, err := h1WatchPage(id)
			if err != nil || w == nil {
				return nil, err
			}
			return &w.detail, nil
		},
		Tags: func() ([]TagCount, error) { return []TagCount{}, nil },
	}
}

var (
	zhSub  = regexp.MustCompile(`中文字幕|中字`)
	jpPart = regexp.MustCompile(`^(.*?)[\s　]*(\d{1,3})$`)
)

func hanime1Streams() *StreamProvider {
	one := func(id string, w *h1Watch) StreamSource {
		best := 0
		for _, s := range w.sources {
			best = max(best, s.size)
		}
		var note []string
		if zhSub.MatchString(firstNonEmpty(w.detail.OriginalTitle, w.detail.Title)) {
			note = append(note, "中文字幕")
		}
		if best > 0 {
			note = append(note, fmt.Sprintf("%dp MP4", best))
		} else {
			note = append(note, "MP4")
		}
		return StreamSource{Provider: "hanime1", Label: "Hanime1 在线", Note: strings.Join(note, " · "), Ref: id}
	}
	return &StreamProvider{
		ID: "hanime1", Name: "Hanime1", Kinds: []Kind{Hentai}, Slow: true,
		Find: func(item *Detail, _ Kind) ([]StreamSource, error) {
			if own := item.Refs["hanime1"]; own != "" {
				w, err := h1WatchPage(own)
				if err != nil || w == nil || len(w.sources) == 0 {
					return []StreamSource{}, nil
				}
				return []StreamSource{one(own, w)}, nil
			}
			// A hanime (hanime.tv) work: search by the Japanese title and confirm the episode on each candidate's
			// watch page; Chinese-subtitled ones first.
			jp := strings.TrimSpace(item.OriginalTitle)
			if jp == "" {
				return []StreamSource{}, nil
			}
			base, ep := jp, 1
			if m := jpPart.FindStringSubmatch(jp); m != nil {
				base = m[1]
				ep, _ = strconv.Atoi(m[2])
			}
			base = strings.TrimSpace(base)
			if utf8.RuneCountInString(h1Norm(base)) < 2 {
				return []StreamSource{}, nil
			}
			pg, err := h1List(ListQuery{Q: base, Sort: "views", Page: 1, Size: 40})
			if err != nil {
				return nil, err
			}
			var cands []Item
			for _, c := range pg.Items {
				if epOf(c.Title) == ep && len(cands) < 4 {
					cands = append(cands, c)
				}
			}
			found := make([]*StreamSource, len(cands))
			var wg sync.WaitGroup
			for i, c := range cands {
				wg.Add(1)
				go func() {
					defer wg.Done()
					w, err := h1WatchPage(c.ID)
					if err != nil || w == nil {
						return
					}
					jt := firstNonEmpty(w.detail.OriginalTitle, w.detail.Title)
					if len(w.sources) > 0 && strings.Contains(h1Norm(jt), h1Norm(base)) && epOf(jt) == ep {
						s := one(c.ID, w)
						found[i] = &s
					}
				}()
			}
			wg.Wait()
			out := []StreamSource{}
			for _, s := range found {
				if s != nil {
					out = append(out, *s)
				}
			}
			sort.SliceStable(out, func(a, b int) bool {
				return strings.HasPrefix(out[a].Note, "中文字幕") && !strings.HasPrefix(out[b].Note, "中文字幕")
			})
			return out, nil
		},
		// The MP4 link expires: read the watch page again right before playing.
		Resolve: func(ref string) (*Resolved, error) {
			if !digitsID.MatchString(ref) {
				return nil, errors.New("播放源参数不对")
			}
			w, err := h1WatchPage(ref)
			if err != nil {
				return nil, err
			}
			if w == nil || len(w.sources) == 0 {
				return nil, errors.New("Hanime1 页面里没有播放地址")
			}
			best := w.sources[0]
			for _, s := range w.sources[1:] {
				if s.size > best.size {
					best = s
				}
			}
			return &Resolved{URI: best.uri, Headers: map[string]string{"Referer": h1Base + "/", "User-Agent": UA},
				Title: firstNonEmpty(w.detail.OriginalTitle, w.detail.Title), Poster: w.detail.Landscape}, nil
		},
	}
}
