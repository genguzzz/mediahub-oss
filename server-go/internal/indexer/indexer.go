// Package indexer: where releases come from — Prowlarr (search, indexer list/status/catalog/add/enable/delete)
// and the direct sources that skip Prowlarr (Nyaa, AnimeTosho, Mikan, 动漫花园, sukebei). Ported from
// plugin/prowlarr115/hub.py (sources, _prowlarr_map, _usable_indexers) and sources.py.
package indexer

import (
	"context"
	"crypto/sha1"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
)

// Row is one release from a source.
type Row struct {
	Title   string
	Size    float64
	Seeders int
	Peers   int
	Magnet  string
	Site    string
	Indexer string
	Pub     string
	Page    string
}

type Prowlarr struct {
	URL, Key string
	Exclude  []int
}

func (p *Prowlarr) Configured() bool { return p.URL != "" && p.Key != "" }

// Call Prowlarr's API; returns status and decodes JSON into out (out may be nil).
func (p *Prowlarr) Call(ctx context.Context, method, path string, body any, timeout time.Duration, out any) (int, error) {
	if !p.Configured() {
		return 0, httpx.Errf(503, "没有配置 Prowlarr（PROWLARR_URL / PROWLARR_API_KEY）")
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = strings.NewReader(string(b))
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, method, p.URL+"/api/v1"+path, rd)
	req.Header.Set("X-Api-Key", p.Key)
	req.Header.Set("Content-Type", "application/json")
	res, err := httpx.Client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("Prowlarr 无响应：%v", err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if out != nil && len(data) > 0 {
		_ = json.Unmarshal(data, out)
	}
	return res.StatusCode, nil
}

// Indexer is Prowlarr's indexer JSON (fields we read; Raw keeps the rest for PUT).
type Indexer struct {
	ID             int      `json:"id"`
	Name           string   `json:"name"`
	Enable         bool     `json:"enable"`
	Protocol       string   `json:"protocol"`
	Privacy        string   `json:"privacy"`
	Language       string   `json:"language"`
	Description    string   `json:"description"`
	DefinitionName string   `json:"definitionName"`
	IndexerUrls    []string `json:"indexerUrls"`
	Capabilities   struct {
		Categories []struct {
			ID            int    `json:"id"`
			Name          string `json:"name"`
			SubCategories []struct {
				ID int `json:"id"`
			} `json:"subCategories"`
		} `json:"categories"`
	} `json:"capabilities"`
}

type IndexerStatus struct {
	IndexerID    int    `json:"indexerId"`
	DisabledTill string `json:"disabledTill"`
}

func (p *Prowlarr) Indexers(ctx context.Context) ([]Indexer, error) {
	var ix []Indexer
	code, err := p.Call(ctx, "GET", "/indexer", nil, 15*time.Second, &ix)
	if err != nil {
		return nil, err
	}
	if code != 200 {
		return nil, fmt.Errorf("Prowlarr 返回 %d", code)
	}
	return ix, nil
}

func (p *Prowlarr) Statuses(ctx context.Context) []IndexerStatus {
	var st []IndexerStatus
	_, _ = p.Call(ctx, "GET", "/indexerstatus", nil, 15*time.Second, &st)
	return st
}

var langName = map[string]string{"zh": "中文", "en": "英文", "ja": "日文", "ru": "俄文", "ko": "韩文", "fr": "法文", "de": "德文", "es": "西班牙文", "pt": "葡萄牙文"}
var privacyName = map[string]string{"public": "公开", "semiPrivate": "半公开（需注册）", "private": "私有（需账号）"}
var animeRx = regexp.MustCompile(`(?i)anime|动画|動畫|番剧|動漫|动漫|bangumi`)

// IndexerMeta: language, privacy, content tags, description, url (hub._indexer_meta).
func IndexerMeta(i Indexer) map[string]any {
	lang := strings.ToLower(strings.Split(i.Language, "-")[0])
	ids := map[int]bool{}
	anime := animeRx.MatchString(i.Description)
	for _, c := range i.Capabilities.Categories {
		ids[c.ID] = true
		if animeRx.MatchString(c.Name) {
			anime = true
		}
		for _, sc := range c.SubCategories {
			ids[sc.ID] = true
		}
	}
	has := func(lo, hi int) bool {
		for id := range ids {
			if id >= lo && id < hi {
				return true
			}
		}
		return false
	}
	var kinds []string
	for _, k := range []struct {
		n  string
		ok bool
	}{{"电影", has(2000, 3000)}, {"剧集", has(5000, 6000)}, {"音乐", has(3000, 4000)}, {"书籍", has(7000, 8000)}, {"游戏软件", has(1000, 2000) || has(4000, 5000)}} {
		if k.ok {
			kinds = append(kinds, k.n)
		}
	}
	tags := []string{}
	if anime {
		tags = append(tags, "动漫")
	}
	if len(kinds) >= 4 {
		tags = append(tags, "综合")
	} else {
		tags = append(tags, kinds...)
	}
	if has(6000, 7000) {
		tags = append(tags, "成人")
	}
	if lang == "zh" {
		tags = append(tags, "中文")
	} else if lang != "" {
		tags = append(tags, "外文")
	}
	u := ""
	if len(i.IndexerUrls) > 0 {
		u = i.IndexerUrls[0]
	}
	ln := langName[lang]
	if ln == "" {
		ln = lang
	}
	return map[string]any{"lang": lang, "langName": ln, "privacy": i.Privacy, "privacyName": privacyName[i.Privacy], "tags": tags,
		"desc": i.Description, "url": u, "definition": i.DefinitionName}
}

func (p *Prowlarr) excluded(id int) bool {
	for _, x := range p.Exclude {
		if x == id {
			return true
		}
	}
	return false
}

// Usable returns the torrent indexer ids Prowlarr will search now among ids (nil = all enabled, not excluded),
// their names, and a note naming the ones paused after failures.
func (p *Prowlarr) Usable(ctx context.Context, ids []int) ([]int, map[int]string, string) {
	ix, err := p.Indexers(ctx)
	if err != nil {
		return ids, map[int]string{}, ""
	}
	st := p.Statuses(ctx)
	names := map[int]string{}
	off := map[int]bool{}
	for _, i := range ix {
		if i.Protocol != "torrent" {
			continue
		}
		names[i.ID] = i.Name
		if !i.Enable {
			off[i.ID] = true
		}
	}
	if ids == nil {
		for _, i := range ix {
			if i.Protocol == "torrent" && i.Enable && !p.excluded(i.ID) {
				ids = append(ids, i.ID)
			}
		}
	}
	paused := map[int]time.Time{}
	now := time.Now()
	for _, s := range st {
		t, err := time.Parse(time.RFC3339, s.DisabledTill)
		if err == nil && t.After(now) {
			paused[s.IndexerID] = t
		}
	}
	var keep, later []int
	for _, id := range ids {
		if _, ok := names[id]; !ok || off[id] {
			continue
		}
		if _, ok := paused[id]; ok {
			later = append(later, id)
			continue
		}
		keep = append(keep, id)
	}
	note := ""
	if len(later) > 0 {
		var n []string
		earliest := paused[later[0]]
		for _, id := range later {
			n = append(n, names[id])
			if paused[id].Before(earliest) {
				earliest = paused[id]
			}
		}
		note = strings.Join(n, "、") + fmt.Sprintf(" 暂停中（Prowlarr 连续失败后暂停，最早 %s 恢复），已跳过", earliest.Local().Format("01-02 15:04"))
	}
	return keep, names, note
}

type prowlarrResult struct {
	Title       string  `json:"title"`
	Size        float64 `json:"size"`
	Seeders     int     `json:"seeders"`
	Leechers    int     `json:"leechers"`
	Indexer     string  `json:"indexer"`
	InfoHash    string  `json:"infoHash"`
	MagnetURL   string  `json:"magnetUrl"`
	DownloadURL string  `json:"downloadUrl"`
	InfoURL     string  `json:"infoUrl"`
	GUID        string  `json:"guid"`
	PublishDate string  `json:"publishDate"`
	Protocol    string  `json:"protocol"`
}

var hex40 = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

// Search one indexer for q, one page (limit 100, offset) → rows with magnets. Returns raw count too.
func (p *Prowlarr) Search(ctx context.Context, q string, indexerID, offset int, timeout time.Duration) ([]Row, int, error) {
	v := url.Values{"query": {q}, "type": {"search"}, "limit": {"100"}, "indexerIds": {strconv.Itoa(indexerID)}}
	if offset > 0 {
		v.Set("offset", strconv.Itoa(offset))
	}
	var res []prowlarrResult
	code, err := p.Call(ctx, "GET", "/search?"+v.Encode(), nil, timeout, &res)
	if err != nil {
		return nil, 0, err
	}
	if code != 200 {
		return nil, 0, fmt.Errorf("Prowlarr 返回 %d", code)
	}
	var out []Row
	var pending []int
	for _, r := range res {
		if r.Protocol != "" && r.Protocol != "torrent" {
			continue
		}
		mg := ""
		if strings.HasPrefix(r.MagnetURL, "magnet:") {
			mg = r.MagnetURL
		}
		if hex40.MatchString(strings.TrimSpace(r.InfoHash)) {
			mg = "magnet:?xt=urn:btih:" + strings.ToLower(strings.TrimSpace(r.InfoHash)) + "&dn=" + url.QueryEscape(r.Title)
		}
		if mg == "" && r.DownloadURL == "" {
			continue
		}
		page := r.InfoURL
		if page == "" {
			page = r.GUID
		}
		site := r.Indexer
		if site == "" {
			site = "Prowlarr"
		}
		row := Row{Title: r.Title, Size: r.Size, Seeders: r.Seeders, Peers: r.Leechers, Magnet: mg, Site: site, Indexer: r.Indexer, Pub: ts(r.PublishDate), Page: page}
		if mg == "" {
			pending = append(pending, len(out))
			row.Page = page
			row.Magnet = "\x00" + r.DownloadURL
		}
		out = append(out, row)
	}
	// .torrent-only sites: read the info hash through Prowlarr (first 40, in parallel, cached)
	if len(pending) > 0 {
		if len(pending) > 40 {
			pending = pending[:40]
		}
		var wg sync.WaitGroup
		sem := make(chan struct{}, 8)
		for _, i := range pending {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if h := p.torrentHash(ctx, out[i].Magnet[1:]); h != "" {
					out[i].Magnet = "magnet:?xt=urn:btih:" + h + "&dn=" + url.QueryEscape(out[i].Title)
				}
			}(i)
		}
		wg.Wait()
		kept := out[:0]
		for _, r := range out {
			if strings.HasPrefix(r.Magnet, "magnet:") {
				kept = append(kept, r)
			}
		}
		out = kept
	}
	return out, len(res), nil
}

func ts(s string) string {
	s = strings.Replace(s, "T", " ", 1)
	if len(s) > 19 {
		s = s[:19]
	}
	return s
}

var hashCache sync.Map

var btihInLoc = regexp.MustCompile(`btih:([0-9a-fA-F]{40}|[A-Z2-7]{32})`)

func (p *Prowlarr) torrentHash(ctx context.Context, dl string) string {
	if v, ok := hashCache.Load(dl); ok {
		return v.(string)
	}
	u, err := url.Parse(dl)
	if err != nil {
		return ""
	}
	base, _ := url.Parse(p.URL)
	u.Scheme, u.Host = base.Scheme, base.Host // Prowlarr writes its own host into downloadUrl
	cl := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	res, err := cl.Do(req)
	if err != nil {
		return ""
	}
	defer res.Body.Close()
	h := ""
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		if m := btihInLoc.FindStringSubmatch(res.Header.Get("Location")); m != nil {
			h = m[1]
			if len(h) == 32 {
				b, _ := base32.StdEncoding.DecodeString(strings.ToUpper(h))
				h = hex.EncodeToString(b)
			}
			h = strings.ToLower(h)
		}
	} else if res.StatusCode == 200 {
		data, _ := io.ReadAll(io.LimitReader(res.Body, 16<<20))
		h = InfoHash(data)
	}
	if h != "" {
		hashCache.Store(dl, h)
	}
	return h
}

// InfoHash of a .torrent file (sha1 of the bencoded info dict).
func InfoHash(data []byte) string {
	if len(data) == 0 || data[0] != 'd' {
		return ""
	}
	var skip func(i int) int
	skip = func(i int) int {
		if i >= len(data) {
			return -1
		}
		switch c := data[i]; {
		case c == 'i':
			j := strings.IndexByte(string(data[i:]), 'e')
			if j < 0 {
				return -1
			}
			return i + j + 1
		case c == 'l' || c == 'd':
			i++
			for i < len(data) && data[i] != 'e' {
				if i = skip(i); i < 0 {
					return -1
				}
			}
			return i + 1
		case c >= '0' && c <= '9':
			j := i
			for j < len(data) && data[j] != ':' {
				j++
			}
			n, err := strconv.Atoi(string(data[i:j]))
			if err != nil {
				return -1
			}
			return j + 1 + n
		}
		return -1
	}
	i := 1
	for i < len(data) && data[i] != 'e' {
		// key
		j := i
		for j < len(data) && data[j] != ':' {
			j++
		}
		n, err := strconv.Atoi(string(data[i:j]))
		if err != nil || j+1+n > len(data) {
			return ""
		}
		key := string(data[j+1 : j+1+n])
		vs := j + 1 + n
		ve := skip(vs)
		if ve < 0 {
			return ""
		}
		if key == "info" {
			s := sha1.Sum(data[vs:ve])
			return hex.EncodeToString(s[:])
		}
		i = ve
	}
	return ""
}

// ---------- direct sources ----------

// DirectSource is a source that skips Prowlarr.
type DirectSource struct {
	ID, Name, Kind, Note, Lang, Desc string
	Tags                             []string
	Paged                            bool
	Adult                            bool
	Fetch                            func(ctx context.Context, q string, page int) ([]Row, error)
}

const ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36"

// direct is the client for the direct sources (INDEX_PROXY when set: Nyaa & co. are often blocked at home).
var direct *http.Client

// SetProxy routes the direct sources through an http(s)/socks5 proxy ("" = direct).
func SetProxy(raw string) {
	if raw == "" {
		direct = nil
		return
	}
	u, err := url.Parse(raw)
	if err != nil {
		slog.Warn("INDEX_PROXY 无效，直连源不走代理", "mod", "indexer", "err", err)
		return
	}
	direct = &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u), ForceAttemptHTTP2: true, MaxIdleConnsPerHost: 4}}
}

func get(ctx context.Context, u string) (string, error) {
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("User-Agent", ua)
	var b []byte
	if err := httpx.Do(ctx, direct, req, 25*time.Second, &b); err != nil {
		return "", err
	}
	return string(b), nil
}

var units = map[string]float64{"B": 1, "KiB": 1024, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40, "KB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12}
var sizeRx = regexp.MustCompile(`\s*([\d.]+)\s*([KMGT]?i?B)`)

func parseSize(t string) float64 {
	m := sizeRx.FindStringSubmatch(t)
	if m == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(m[1], 64)
	return f * units[m[2]]
}

var (
	nyaaRow   = regexp.MustCompile(`(?s)<tr class="(?:default|success|danger)">(.*?)</tr>`)
	nyaaTitle = regexp.MustCompile(`<a href="/view/\d+" title="([^"]+)"`)
	nyaaMag   = regexp.MustCompile(`href="(magnet:\?xt=urn:btih:[^"]+)"`)
	nyaaTd    = regexp.MustCompile(`(?s)<td class="text-center"[^>]*>(.*?)</td>`)
	nyaaTs    = regexp.MustCompile(`data-timestamp="(\d+)"`)
	tagRx     = regexp.MustCompile(`<[^>]+>`)
	nonDigit  = regexp.MustCompile(`\D`)
)

var nyaaSem = make(chan struct{}, 2)

// Nyaa web search, one page of 75 (sort: seeders / size / id); at most 2 at a time, backs off on 429/empty.
func Nyaa(ctx context.Context, q, sort string, page int) ([]Row, error) {
	u := fmt.Sprintf("https://nyaa.si/?f=0&c=1_0&q=%s&s=%s&o=desc&p=%d", url.QueryEscape(q), sort, page)
	var lastErr error
	for _, wait := range []time.Duration{0, 1500 * time.Millisecond, 3 * time.Second} {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		nyaaSem <- struct{}{}
		body, err := get(ctx, u)
		<-nyaaSem
		if err != nil {
			lastErr = err
			continue
		}
		var out []Row
		for _, row := range nyaaRow.FindAllStringSubmatch(body, -1) {
			r := row[1]
			t, mg, tds := nyaaTitle.FindStringSubmatch(r), nyaaMag.FindStringSubmatch(r), nyaaTd.FindAllStringSubmatch(r, -1)
			if t == nil || mg == nil || len(tds) < 5 {
				continue
			}
			sd, _ := strconv.Atoi(nonDigit.ReplaceAllString(tds[3][1], ""))
			pr, _ := strconv.Atoi(nonDigit.ReplaceAllString(tds[4][1], ""))
			pub := ""
			if m := nyaaTs.FindStringSubmatch(r); m != nil {
				n, _ := strconv.ParseInt(m[1], 10, 64)
				pub = time.Unix(n, 0).Format("2006-01-02 15:04:05")
			}
			out = append(out, Row{Title: html.UnescapeString(t[1]), Magnet: html.UnescapeString(mg[1]), Size: parseSize(tagRx.ReplaceAllString(tds[1][1], "")),
				Seeders: sd, Peers: pr, Pub: pub, Site: "Nyaa"})
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	return nil, lastErr
}

// AnimeTosho JSON (mirror of Nyaa/AniDex/TokyoTosho, 75 per page). order "" = newest, "size-d" = biggest first.
func AnimeTosho(ctx context.Context, q, order string, page int) ([]Row, error) {
	u := fmt.Sprintf("https://feed.animetosho.xyz/json?q=%s&page=%d", url.QueryEscape(q), page)
	if order != "" {
		u += "&order=" + order
	}
	body, err := get(ctx, u)
	if err != nil {
		return nil, err
	}
	var list []struct {
		Title     string  `json:"title"`
		InfoHash  string  `json:"info_hash"`
		Magnet    string  `json:"magnet_uri"`
		TotalSize float64 `json:"total_size"`
		Seeders   int     `json:"seeders"`
		Leechers  int     `json:"leechers"`
		Timestamp int64   `json:"timestamp"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		return nil, fmt.Errorf("AnimeTosho 返回的不是 JSON")
	}
	var out []Row
	for _, r := range list {
		if r.InfoHash == "" {
			continue
		}
		mg := r.Magnet
		if mg == "" {
			mg = "magnet:?xt=urn:btih:" + r.InfoHash + "&dn=" + url.QueryEscape(r.Title)
		}
		pub := ""
		if r.Timestamp > 0 {
			pub = time.Unix(r.Timestamp, 0).Format("2006-01-02 15:04:05")
		}
		out = append(out, Row{Title: r.Title, Magnet: mg, Size: r.TotalSize, Seeders: r.Seeders, Peers: r.Leechers, Pub: pub, Site: "AnimeTosho"})
	}
	return out, nil
}

type rssItem struct {
	Title     string `xml:"title"`
	Link      string `xml:"link"`
	PubDate   string `xml:"pubDate"`
	Enclosure struct {
		URL    string `xml:"url,attr"`
		Length string `xml:"length,attr"`
	} `xml:"enclosure"`
	Torrent struct {
		ContentLength string `xml:"contentLength"`
		PubDate       string `xml:"pubDate"`
	} `xml:"torrent"`
	InfoHash string `xml:"infoHash"`
	Seeders  string `xml:"seeders"`
	Size     string `xml:"size"`
}

func rss(body string) []rssItem {
	var doc struct {
		Items []rssItem `xml:"channel>item"`
	}
	_ = xml.Unmarshal([]byte(body), &doc)
	return doc.Items
}

var mikanHash = regexp.MustCompile(`/Download/\d+/([0-9a-f]{40})\.torrent`)

// Mikan search RSS (Chinese fansub releases; hash in the torrent link).
func Mikan(ctx context.Context, q string) ([]Row, error) {
	body, err := get(ctx, "https://mikanani.me/RSS/Search?searchstr="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var out []Row
	for _, it := range rss(body) {
		m := mikanHash.FindStringSubmatch(it.Enclosure.URL + " " + it.Link)
		if m == nil {
			continue
		}
		title := strings.TrimSpace(html.UnescapeString(it.Title))
		size, _ := strconv.ParseFloat(it.Torrent.ContentLength, 64)
		pub := it.Torrent.PubDate
		if len(pub) > 19 {
			pub = pub[:19]
		}
		out = append(out, Row{Title: title, Magnet: "magnet:?xt=urn:btih:" + m[1] + "&dn=" + url.QueryEscape(title), Size: size, Seeders: 1,
			Pub: strings.Replace(pub, "T", " ", 1), Site: "Mikan"})
	}
	return out, nil
}

// Dmhy search RSS (magnet in the enclosure, no size).
func Dmhy(ctx context.Context, q string) ([]Row, error) {
	body, err := get(ctx, "https://share.dmhy.org/topics/rss/rss.xml?keyword="+url.QueryEscape(q))
	if err != nil {
		return nil, err
	}
	var out []Row
	for i, it := range rss(body) {
		if i >= 150 || !strings.HasPrefix(it.Enclosure.URL, "magnet:") {
			continue
		}
		title := strings.TrimSpace(html.UnescapeString(it.Title))
		out = append(out, Row{Title: title, Magnet: HexMagnet(html.UnescapeString(it.Enclosure.URL), title), Seeders: 1, Pub: strings.TrimSpace(it.PubDate), Site: "dmhy"})
	}
	return out, nil
}

// sukebeiSem: one sukebei request at a time (it rate-limits hard); waiting for it honours the caller's deadline.
var sukebeiSem = make(chan struct{}, 1)

// SukebeiURL is sukebei's base URL (tests point it at a fake).
var SukebeiURL = "https://sukebei.nyaa.si"

// Sukebei RSS (cat 1_1 anime, 2_2 real); serial with backoff, gives up when ctx ends.
func Sukebei(ctx context.Context, q, cat string) ([]Row, error) {
	select {
	case sukebeiSem <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("sukebei：%v", ctx.Err())
	}
	defer func() { <-sukebeiSem }()
	u := SukebeiURL + "/?page=rss&f=0&c=" + cat
	if q != "" {
		u += "&q=" + url.QueryEscape(q)
	}
	var body string
	var err error
	for _, wait := range []time.Duration{1200 * time.Millisecond, 5 * time.Second, 15 * time.Second} {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("sukebei：%v", ctx.Err())
		case <-time.After(wait):
		}
		if body, err = get(ctx, u); err == nil {
			break
		}
	}
	if err != nil {
		return nil, fmt.Errorf("sukebei：%v", err)
	}
	var out []Row
	for _, it := range rss(body) {
		h := strings.ToLower(it.InfoHash)
		if len(h) != 40 {
			continue
		}
		sd, _ := strconv.Atoi(it.Seeders)
		out = append(out, Row{Title: it.Title, Magnet: "magnet:?xt=urn:btih:" + h + "&dn=" + url.QueryEscape(it.Title), Size: parseSize(it.Size), Seeders: sd, Pub: it.PubDate, Site: "sukebei"})
	}
	return out, nil
}

// Direct is the registry of direct sources (sources.py DIRECT_SOURCES), in display order.
var Direct = []*DirectSource{
	{ID: "nyaa", Name: "Nyaa", Kind: "direct", Note: "番剧，按做种数", Lang: "en", Tags: []string{"动漫", "外文"}, Paged: true,
		Desc:  "东亚媒体为主的公开站，番剧最全（含生肉、英字、合集），英文名/罗马音搜得最准",
		Fetch: func(ctx context.Context, q string, page int) ([]Row, error) { return Nyaa(ctx, q, "seeders", page) }},
	{ID: "animetosho", Name: "AnimeTosho", Kind: "direct", Note: "Nyaa/AniDex 镜像，合集在前", Lang: "en", Tags: []string{"动漫", "外文"}, Paged: true,
		Desc: "Nyaa、AniDex、TokyoTosho 的镜像，可按大小排序，老番 BD 合集不会被新单集挤掉",
		Fetch: func(ctx context.Context, q string, page int) ([]Row, error) {
			a, err := AnimeTosho(ctx, q, "size-d", page)
			if page == 1 {
				b, err2 := AnimeTosho(ctx, q, "", page)
				if err == nil || err2 == nil {
					return append(a, b...), nil
				}
			}
			return a, err
		}},
	{ID: "mikan", Name: "Mikan", Kind: "direct", Note: "中文字幕组，用中文名搜", Lang: "zh", Tags: []string{"动漫", "中文"},
		Desc: "蜜柑计划：中文字幕组的周更和合集，用中文名搜", Fetch: func(ctx context.Context, q string, _ int) ([]Row, error) { return Mikan(ctx, q) }},
	{ID: "dmhy", Name: "动漫花园", Kind: "direct", Note: "中文字幕组最全，用中文名搜", Lang: "zh", Tags: []string{"动漫", "中文"},
		Desc: "share.dmhy.org：国内字幕组发布最全（周更、合集、BDRip），用中文名搜；RSS 不带体积", Fetch: func(ctx context.Context, q string, _ int) ([]Row, error) { return Dmhy(ctx, q) }},
	{ID: "sukebei-av", Name: "sukebei 真人", Kind: "adult", Note: "AV 番号", Lang: "ja", Tags: []string{"成人"}, Adult: true, Desc: "sukebei.nyaa 真人分类，按番号搜",
		Fetch: func(ctx context.Context, q string, _ int) ([]Row, error) { return Sukebei(ctx, q, "2_2") }},
	{ID: "sukebei-anime", Name: "sukebei 动画", Kind: "adult", Note: "里番", Lang: "ja", Tags: []string{"成人", "动漫"}, Adult: true, Desc: "sukebei.nyaa 动画分类，里番",
		Fetch: func(ctx context.Context, q string, _ int) ([]Row, error) { return Sukebei(ctx, q, "1_1") }},
}

func DirectByID(id string) *DirectSource {
	for _, d := range Direct {
		if d.ID == id {
			return d
		}
	}
	return nil
}

// DefaultDirect: searched when only keywords are given.
var DefaultDirect = []string{"nyaa", "animetosho", "mikan"}

// AnimeSearch: every candidate for one anime (sources.anime_search): AnimeTosho by size (pages) + newest + a
// batch query, Nyaa by seeders, Mikan by the Chinese names; deduplicated by hash.
func AnimeSearch(ctx context.Context, latinJP, zh []string, pages int) []Row {
	var names []string
	seen := map[string]bool{}
	for _, n := range append(latinJP, zh...) {
		if len([]rune(n)) >= 2 && !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	type job func() ([]Row, error)
	var jobs []job
	if len(names) > 0 {
		var parts []string
		for i, n := range names {
			if i >= 6 {
				break
			}
			parts = append(parts, "("+n+")")
		}
		q := strings.Join(parts, "|")
		for p := 1; p <= pages; p++ {
			p := p
			jobs = append(jobs, func() ([]Row, error) { return AnimeTosho(ctx, q, "size-d", p) })
		}
		jobs = append(jobs, func() ([]Row, error) { return AnimeTosho(ctx, q, "", 1) },
			func() ([]Row, error) {
				return AnimeTosho(ctx, "("+q+") (batch|bd|bdrip|complete|fin|全集|合集)", "", 1)
			},
			func() ([]Row, error) { return Nyaa(ctx, q, "seeders", 1) })
	}
	zseen := map[string]bool{}
	for _, n := range zh {
		if len(zseen) >= 2 || zseen[n] {
			continue
		}
		zseen[n] = true
		n := n
		jobs = append(jobs, func() ([]Row, error) { return Mikan(ctx, n) })
	}
	res := make([][]Row, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		wg.Add(1)
		go func(i int, j job) {
			defer wg.Done()
			r, err := j()
			if err != nil {
				slog.Info("anime source failed", "mod", "indexer", "err", err)
			}
			res[i] = r
		}(i, j)
	}
	wg.Wait()
	var out []Row
	hs := map[string]bool{}
	for _, b := range res {
		for _, r := range b {
			r.Magnet = HexMagnet(r.Magnet, r.Title)
			h := Btih(r.Magnet)
			if h != "" && !hs[h] {
				hs[h] = true
				out = append(out, r)
			}
		}
	}
	return out
}

// SortedKeys helper for stable output.
func SortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
	return keys
}

// keep policy imported for callers that use indexer + policy together
var _ = policy.Norm

// ---------- latest releases (the RSS check of subscriptions) ----------

// Latest reads the newest releases of every usable Prowlarr indexer (a search without a query is the indexer's
// RSS feed) and, with anime, AnimeTosho's newest page (it mirrors Nyaa). Each source fails on its own: the rows
// that came back and one error line per failed source.
func Latest(ctx context.Context, p *Prowlarr, anime bool) ([]Row, []string) {
	var (
		mu   sync.Mutex
		rows []Row
		errs []string
		wg   sync.WaitGroup
	)
	add := func(rs []Row, err error, name string) {
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			errs = append(errs, name+"："+err.Error())
			return
		}
		rows = append(rows, rs...)
	}
	if p != nil && p.Configured() {
		ids, names, _ := p.Usable(ctx, nil)
		sem := make(chan struct{}, 4)
		for _, id := range ids {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				rs, _, err := p.Search(ctx, "", id, 0, 45*time.Second)
				add(rs, err, "Prowlarr "+names[id])
			}(id)
		}
	}
	if anime {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rs, err := AnimeTosho(ctx, "", "", 1)
			add(rs, err, "AnimeTosho")
		}()
	}
	wg.Wait()
	return rows, errs
}
