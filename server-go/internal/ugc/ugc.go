// Package ugc: video search on Bilibili and YouTube (talks, reviews, explainers, clips, trailers), creators and
// their latest uploads, live rooms, and a YouTube video's comments and captions. Port of server/src/ugc.ts.
//
// Bilibili: its web search API with a visitor cookie (buvid3). YouTube: the InnerTube API the youtube.com web
// client calls (its public web key); captions through the Android client's player answer. Everything goes out per
// egress (sources `bilibili` / `youtube`: direct unless SOURCE_PROXY names an exit). The base URLs are fields so
// tests can point them at fakes.
package ugc

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// ytKey is the key youtube.com's own web client sends (public).
const ytKey = "AIzaSyAO_FJ2SlqU8Q4STEHLGCilw_Y9_11qcW8"

type Client struct {
	BiliAPI  string // https://api.bilibili.com
	BiliLive string // https://api.live.bilibili.com
	YouTube  string // https://www.youtube.com
	cookie   string
}

func New() *Client {
	return &Client{BiliAPI: "https://api.bilibili.com", BiliLive: "https://api.live.bilibili.com", YouTube: "https://www.youtube.com", cookie: visitorCookie()}
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func visitorCookie() string {
	return fmt.Sprintf("buvid3=%sinfoc; b_nut=%d; _uuid=%s", randHex(18), time.Now().Unix(), randHex(16))
}

// ---------- shapes (ugc.ts Video / Creator / LiveRoom / Comment / Transcript) ----------

type Video struct {
	Site      string  `json:"site"`
	ID        string  `json:"id"` // BV id / YouTube video id
	Title     string  `json:"title"`
	Author    string  `json:"author"`
	Cover     *string `json:"cover"`
	Duration  string  `json:"duration"` // "12:34", "" for live
	Views     *int64  `json:"views"`
	Published string  `json:"published"` // "2025-03-02" (Bilibili) or YouTube's own text ("3 年前")
	URL       string  `json:"url"`
}

type LiveRoom struct {
	RoomID string  `json:"roomId"`
	Live   bool    `json:"live"`
	Title  string  `json:"title"`
	Online *int64  `json:"online"`
	Area   string  `json:"area"`
	Cover  *string `json:"cover"`
	Uname  string  `json:"uname"`
	UID    string  `json:"uid"`
	Since  string  `json:"since"`
	URL    string  `json:"url"`
}

// Creator is an UP 主 or a YouTube channel. Live is set for Bilibili only (its live room, or null).
type Creator struct {
	Site      string  `json:"site"`
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Followers *int64  `json:"followers"`
	Videos    *int64  `json:"videos"`
	Avatar    *string `json:"avatar"`
	Sign      string  `json:"sign"`
	URL       string  `json:"url"`
	Live      any     `json:"live,omitempty"` // *LiveRoom (null when the UP 主 has no room); absent for YouTube
}

type Comment struct {
	Author    string `json:"author"`
	Text      string `json:"text"`
	Likes     string `json:"likes"`
	Replies   int    `json:"replies"`
	Published string `json:"published"`
}

type Cue struct {
	Start, End float64
	Text       string
}

type Transcript struct {
	Title     string
	Author    string
	LengthSec int
	Lang      string
	Langs     []string
	Cues      []Cue
}

// ---------- helpers ----------

var (
	tagRx      = regexp.MustCompile(`<[^>]+>`)
	entities   = strings.NewReplacer("&quot;", `"`, "&amp;", "&", "&lt;", "<", "&gt;", ">", "&#39;", "'")
	durShortRx = regexp.MustCompile(`^(\d+):(\d)$`)
	viewsRx    = regexp.MustCompile(`(?i)([\d.,]+)\s*(万|亿|[KMB])?`)
)

// strip drops HTML tags (Bilibili wraps hits in <em>) and the common entities.
func strip(s string) string {
	return strings.TrimSpace(entities.Replace(tagRx.ReplaceAllString(s, "")))
}

func runes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func https(v any) *string {
	s := str(v)
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, "//") {
		s = "https:" + s
	} else if strings.HasPrefix(s, "http:") {
		s = "https:" + s[5:]
	}
	return &s
}

// str is JS String(x ?? ""): numbers without a trailing ".0".
func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(x)
	}
	return fmt.Sprint(v)
}

// num is JS Number(x) (NaN → ok=false).
func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case string:
		t := strings.TrimSpace(x)
		if t == "" {
			return 0, true
		}
		f, err := strconv.ParseFloat(t, 64)
		return f, err == nil
	case nil:
		return 0, true
	}
	return 0, false
}

// orNull is JS Number(x) || null.
func orNull(v any) *int64 {
	f, ok := num(v)
	if !ok || f == 0 {
		return nil
	}
	n := int64(f)
	return &n
}

func ptr(s string) *string { return &s }

// dig walks maps (string keys) and arrays (int keys); nil when a step is missing.
func dig(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[k]
		case int:
			a, ok := v.([]any)
			if !ok {
				return nil
			}
			if k < 0 {
				k += len(a)
			}
			if k < 0 || k >= len(a) {
				return nil
			}
			v = a[k]
		}
	}
	return v
}

func arr(v any) []any {
	a, _ := v.([]any)
	return a
}

func obj(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// text reads YouTube's {simpleText} / {runs: [{text}]}.
func text(v any) string {
	m := obj(v)
	if m == nil {
		return ""
	}
	if s, ok := m["simpleText"].(string); ok {
		return s
	}
	var b strings.Builder
	for _, r := range arr(m["runs"]) {
		b.WriteString(str(dig(r, "text")))
	}
	return b.String()
}

// ytViews reads a count as YouTube writes it ("12万次观看", "1.2M views", "3,456").
func ytViews(t string) *int64 {
	m := viewsRx.FindStringSubmatch(strings.ReplaceAll(t, ",", ""))
	if m == nil {
		return nil
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return nil
	}
	mul := map[string]float64{"万": 1e4, "亿": 1e8, "k": 1e3, "m": 1e6, "b": 1e9}[strings.ToLower(m[2])]
	if mul == 0 {
		mul = 1
	}
	v := int64(math.Round(n * mul))
	return &v
}

func date(sec any, n int) string {
	f, ok := num(sec)
	if !ok || f == 0 {
		return ""
	}
	return time.Unix(int64(f), 0).UTC().Format("2006-01-02T15:04:05")[:n]
}

// get sends one request through the source's exit and returns the status and body.
func get(ctx context.Context, src egress.Source, method, u string, headers map[string]string, body any, timeout time.Duration) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	t0 := time.Now()
	res, err := egress.Client(src, true).Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s 无响应：%v", req.URL.Host, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if ms := time.Since(t0); ms > 5*time.Second {
		slog.Info("slow upstream", "mod", "ugc", "host", req.URL.Host, "path", req.URL.Path, "ms", ms.Milliseconds())
	}
	if err != nil {
		return res.StatusCode, nil, fmt.Errorf("%s 读取失败：%v", req.URL.Host, err)
	}
	return res.StatusCode, data, nil
}

func upstream(format string, a ...any) error {
	return &httpx.UpstreamError{Status: 502, Msg: fmt.Sprintf(format, a...)}
}

// ---------- Bilibili ----------

var bOrder = map[string]string{"relevance": "", "latest": "pubdate", "views": "click", "favorites": "stow", "danmaku": "dm"}
var bDuration = map[string]int{"short": 1, "medium": 2, "long": 4} // <10, 10–30, >60 min
var sinceDays = map[string]int{"today": 1, "week": 7, "month": 31}

type biliAnswer struct {
	Code    *int   `json:"code"`
	Message string `json:"message"`
	Data    struct {
		Result []map[string]any `json:"result"`
	} `json:"data"`
}

// biliSearch calls x/web-interface/search/type. A non-zero code is an error carrying the site's message.
func (c *Client) biliSearch(ctx context.Context, what string, q url.Values) ([]map[string]any, error) {
	st, body, err := get(ctx, egress.Bilibili, "GET", c.BiliAPI+"/x/web-interface/search/type?"+q.Encode(),
		map[string]string{"user-agent": ua, "referer": "https://www.bilibili.com/", "cookie": c.cookie}, nil, 15*time.Second)
	if err != nil {
		return nil, upstream("%s失败：%v", what, err)
	}
	var d biliAnswer
	_ = json.Unmarshal(body, &d)
	if d.Code == nil || *d.Code != 0 {
		why := d.Message
		if why == "" && d.Code != nil {
			why = strconv.Itoa(*d.Code)
		}
		if why == "" {
			why = strconv.Itoa(st)
		}
		return nil, upstream("%s失败：%s", what, why)
	}
	return d.Data.Result, nil
}

func biliVideo(x map[string]any) Video {
	var views *int64
	if f, ok := x["play"].(float64); ok {
		n := int64(f)
		views = &n
	} else {
		views = orNull(x["play"])
	}
	return Video{Site: "bilibili", ID: str(x["bvid"]), Title: strip(str(x["title"])), Author: str(x["author"]), Cover: https(x["pic"]),
		Duration: durShortRx.ReplaceAllString(str(x["duration"]), "${1}:0$2"), Views: views, Published: date(x["pubdate"], 10),
		URL: "https://www.bilibili.com/video/" + str(x["bvid"])}
}

func (c *Client) bilibili(ctx context.Context, q, sort, filter string) ([]Video, error) {
	v := url.Values{"search_type": {"video"}, "keyword": {q}, "page": {"1"}}
	if o := bOrder[sort]; o != "" {
		v.Set("order", o)
	}
	if d := bDuration[filter]; d > 0 {
		v.Set("duration", strconv.Itoa(d))
	}
	if days := sinceDays[filter]; days > 0 {
		now := time.Now().Unix()
		v.Set("pubtime_begin_s", strconv.FormatInt(now-int64(days)*86400, 10))
		v.Set("pubtime_end_s", strconv.FormatInt(now, 10))
	}
	rows, err := c.biliSearch(ctx, "B站搜索", v)
	if err != nil {
		return nil, err
	}
	out := []Video{}
	for _, x := range rows {
		if str(x["bvid"]) != "" {
			out = append(out, biliVideo(x))
		}
	}
	return out, nil
}

// BilibiliLiveSearch: live rooms by keyword (streamer, game, topic), on-air rooms first, then most watched.
func (c *Client) BilibiliLiveSearch(ctx context.Context, q string) ([]LiveRoom, error) {
	rows, err := c.biliSearch(ctx, "B站直播搜索", url.Values{"search_type": {"live_room"}, "keyword": {q}})
	if err != nil {
		return nil, err
	}
	out := []LiveRoom{}
	for _, x := range rows {
		live, _ := num(x["live_status"])
		cover := https(x["cover"])
		if cover == nil {
			cover = https(x["user_cover"])
		}
		since := str(x["live_time"]) // a date text; 0 / "" when not live
		if since == "0" {
			since = ""
		}
		out = append(out, LiveRoom{RoomID: str(x["roomid"]), Live: live == 1, Title: strip(str(x["title"])), Online: orNull(x["online"]),
			Area: strip(str(x["cate_name"])), Cover: cover, Uname: strip(str(x["uname"])), UID: str(x["uid"]), Since: since,
			URL: "https://live.bilibili.com/" + str(x["roomid"])})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Live != out[j].Live {
			return out[i].Live
		}
		return val(out[i].Online) > val(out[j].Online)
	})
	return out, nil
}

func val(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// BilibiliLiveStatus: the live state of UP 主 by uid (room, on air or not, title, viewers).
func (c *Client) BilibiliLiveStatus(ctx context.Context, uids []string) (map[string]LiveRoom, error) {
	out := map[string]LiveRoom{}
	if len(uids) == 0 {
		return out, nil
	}
	parts := make([]string, len(uids))
	for i, u := range uids {
		parts[i] = "uids[]=" + url.QueryEscape(u)
	}
	st, body, err := get(ctx, egress.Bilibili, "GET", c.BiliLive+"/room/v1/Room/get_status_info_by_uids?"+strings.Join(parts, "&"),
		map[string]string{"user-agent": ua}, nil, 15*time.Second)
	if err != nil {
		return nil, upstream("B站直播状态读取失败：%v", err)
	}
	var d struct {
		Code    *int                      `json:"code"`
		Message string                    `json:"message"`
		Data    map[string]map[string]any `json:"data"`
	}
	_ = json.Unmarshal(body, &d)
	if d.Code == nil || *d.Code != 0 {
		why := d.Message
		if why == "" && d.Code != nil {
			why = strconv.Itoa(*d.Code)
		}
		if why == "" {
			why = strconv.Itoa(st)
		}
		return nil, upstream("B站直播状态读取失败：%s", why)
	}
	for uid, v := range d.Data {
		live, _ := num(v["live_status"])
		cover := https(v["cover_from_user"])
		if cover == nil {
			cover = https(v["keyframe"])
		}
		out[uid] = LiveRoom{RoomID: str(v["room_id"]), Live: live == 1, Title: strip(str(v["title"])), Online: orNull(v["online"]),
			Area: str(v["area_v2_name"]), Cover: cover, Uname: str(v["uname"]), UID: uid, Since: date(v["live_time"], 16),
			URL: "https://live.bilibili.com/" + str(v["room_id"])}
	}
	return out, nil
}

// BilibiliUsers: UP 主 by name (at most 8), each with their live room.
func (c *Client) BilibiliUsers(ctx context.Context, q string) ([]Creator, error) {
	rows, err := c.biliSearch(ctx, "B站用户搜索", url.Values{"search_type": {"bili_user"}, "keyword": {q}})
	if err != nil {
		return nil, err
	}
	out := []Creator{}
	for _, u := range rows {
		if len(out) == 8 {
			break
		}
		name := strip(str(u["uname"]))
		var live *LiveRoom
		if room := orNull(u["room_id"]); room != nil {
			on, _ := num(u["is_live"])
			live = &LiveRoom{RoomID: str(u["room_id"]), Live: on == 1, Uname: name, UID: str(u["mid"]), URL: "https://live.bilibili.com/" + str(u["room_id"])}
		}
		out = append(out, Creator{Site: "bilibili", ID: str(u["mid"]), Name: name, Followers: orNull(u["fans"]), Videos: orNull(u["videos"]),
			Avatar: https(u["upic"]), Sign: runes(strip(str(u["usign"])), 80), URL: "https://space.bilibili.com/" + str(u["mid"]), Live: live})
	}
	return out, nil
}

// BilibiliUploads: an UP 主's recent uploads. Bilibili refuses its per-account listings (space videos, archives)
// to datacenter addresses, and the search API is the one that serves us: the newest-first pages and the most
// relevant pages for their name, kept to their own videos (mid), newest first. Recent uploads, not a complete feed.
func (c *Client) BilibiliUploads(ctx context.Context, mid, name string) ([]Video, error) {
	queries := []struct {
		order string
		page  int
	}{{"pubdate", 1}, {"pubdate", 2}, {"pubdate", 3}, {"", 1}, {"", 2}}
	pages := make([][]map[string]any, len(queries))
	var wg sync.WaitGroup
	for i, q := range queries {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := url.Values{"search_type": {"video"}, "keyword": {name}, "page": {strconv.Itoa(q.page)}}
			if q.order != "" {
				v.Set("order", q.order)
			}
			rows, err := c.biliSearch(ctx, "B站搜索", v)
			if err != nil {
				slog.Warn("bilibili uploads page failed", "mod", "ugc", "mid", mid, "order", q.order, "page", q.page, "err", err)
				return
			}
			for _, x := range rows {
				if str(x["mid"]) == mid && str(x["bvid"]) != "" {
					pages[i] = append(pages[i], x)
				}
			}
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	out := []Video{}
	for _, p := range pages {
		for _, x := range p {
			id := str(x["bvid"])
			if seen[id] {
				continue
			}
			seen[id] = true
			v := biliVideo(x)
			v.Views = orNull(x["play"])
			out = append(out, v)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Published > out[j].Published })
	if len(out) > 20 {
		out = out[:20]
	}
	return out, nil
}

// ---------- YouTube ----------

var ytSort = map[string]string{"latest": "CAI=", "views": "CAM="}

// ytFilter: the "sp" of youtube.com's search filter menu; a filter replaces the sort.
var ytFilter = map[string]string{"today": "EgIIAg==", "week": "EgIIAw==", "month": "EgIIBA==", "short": "EgIYAQ==", "medium": "EgIYAw==",
	"long": "EgIYAg==", "live": "EgJAAQ==", "channels": "EgIQAg=="}

var ytWeb = map[string]any{"clientName": "WEB", "clientVersion": "2.20250101.00.00", "hl": "zh-CN", "gl": "US"}

// innertube posts to /youtubei/v1/<endpoint>. what names the call in errors.
func (c *Client) innertube(ctx context.Context, what, endpoint string, body map[string]any, client map[string]any, agent string, web bool) (map[string]any, error) {
	if client == nil {
		client = ytWeb
	}
	if agent == "" {
		agent = ua
	}
	body["context"] = map[string]any{"client": client}
	h := map[string]string{"content-type": "application/json", "user-agent": agent}
	if web {
		h["x-youtube-client-name"], h["x-youtube-client-version"] = "1", "2.20250101.00.00"
	}
	st, data, err := get(ctx, egress.YouTube, "POST", c.YouTube+"/youtubei/v1/"+endpoint+"?key="+ytKey+"&prettyPrint=false", h, body, 20*time.Second)
	if err != nil {
		return nil, upstream("%s失败：%v", what, err)
	}
	if st < 200 || st >= 300 {
		return nil, upstream("%s失败：HTTP %d", what, st)
	}
	var d map[string]any
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, upstream("%s失败：返回的不是 JSON", what)
	}
	return d, nil
}

// ytResults: the search answer's renderers of one kind ("videoRenderer", "channelRenderer").
func ytResults(d map[string]any, kind string) []map[string]any {
	var out []map[string]any
	for _, sec := range arr(dig(d, "contents", "twoColumnSearchResultsRenderer", "primaryContents", "sectionListRenderer", "contents")) {
		for _, it := range arr(dig(sec, "itemSectionRenderer", "contents")) {
			if r := obj(dig(it, kind)); r != nil {
				out = append(out, r)
			}
		}
	}
	return out
}

func (c *Client) ytSearch(ctx context.Context, what, q, params string) ([]map[string]any, error) {
	body := map[string]any{"query": q}
	if params != "" {
		body["params"] = params
	}
	d, err := c.innertube(ctx, what, "search", body, nil, "", true)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, v := range ytResults(d, "videoRenderer") {
		if str(v["videoId"]) != "" {
			out = append(out, v)
		}
	}
	return out, nil
}

func ytThumb(id string) *string { return ptr("https://i.ytimg.com/vi/" + id + "/mqdefault.jpg") }

func (c *Client) youtube(ctx context.Context, q, sort, filter string) ([]Video, error) {
	params := ytSort[sort]
	if filter != "" {
		params = ytFilter[filter]
	}
	list, err := c.ytSearch(ctx, "YouTube 搜索", q, params)
	if err != nil {
		return nil, err
	}
	out := []Video{}
	for _, v := range list {
		id := str(v["videoId"])
		views := text(v["viewCountText"])
		if views == "" {
			views = text(v["shortViewCountText"])
		}
		author := text(v["ownerText"])
		if author == "" {
			author = text(v["longBylineText"])
		}
		var n *int64
		if views != "" {
			n = ytViews(views)
		}
		out = append(out, Video{Site: "youtube", ID: id, Title: text(v["title"]), Author: author, Cover: ytThumb(id), Duration: text(v["lengthText"]),
			Views: n, Published: text(v["publishedTimeText"]), URL: "https://www.youtube.com/watch?v=" + id})
	}
	return out, nil
}

// SearchVideos: one site's videos for q (sort: relevance / latest / views / favorites / danmaku; filter: short /
// medium / long / today / week / month). Failures are 502 with the site's message.
func (c *Client) SearchVideos(ctx context.Context, site, q, sort, filter string) ([]Video, error) {
	t0 := time.Now()
	var list []Video
	var err error
	if site == "bilibili" {
		list, err = c.bilibili(ctx, q, sort, filter)
	} else {
		list, err = c.youtube(ctx, q, sort, filter)
	}
	if err != nil {
		slog.Warn("video search failed", "mod", "ugc", "site", site, "ms", time.Since(t0).Milliseconds(), "err", err)
		return nil, err
	}
	slog.Info("video search", "mod", "ugc", "site", site, "n", len(list), "ms", time.Since(t0).Milliseconds())
	return list, nil
}

var subscriberRx = regexp.MustCompile(`(?i)订阅|subscriber`)

// YouTubeChannels: channels by name (at most 8).
func (c *Client) YouTubeChannels(ctx context.Context, q string) ([]Creator, error) {
	d, err := c.innertube(ctx, "YouTube 频道搜索", "search", map[string]any{"query": q, "params": ytFilter["channels"]}, nil, "", true)
	if err != nil {
		return nil, err
	}
	out := []Creator{}
	for _, ch := range ytResults(d, "channelRenderer") {
		id := str(ch["channelId"])
		if id == "" {
			continue
		}
		// YouTube puts the @handle in subscriberCountText and the subscriber count in videoCountText on new layouts
		a, b := text(ch["subscriberCountText"]), text(ch["videoCountText"])
		subs := a
		if subscriberRx.MatchString(b) {
			subs = b
		}
		var avatar *string
		if u := str(dig(ch, "thumbnail", "thumbnails", -1, "url")); u != "" {
			if strings.HasPrefix(u, "//") {
				u = "https://" + u[2:]
			}
			avatar = &u
		}
		out = append(out, Creator{Site: "youtube", ID: id, Name: text(ch["title"]), Followers: ytViews(subs), Avatar: avatar,
			Sign: runes(text(ch["descriptionSnippet"]), 80), URL: "https://www.youtube.com/channel/" + id})
	}
	if len(out) > 8 {
		out = out[:8]
	}
	return out, nil
}

var (
	channelRx  = regexp.MustCompile(`^UC[\w-]{22}$`)
	uploadsFor = regexp.MustCompile(`^来自[“"](.+)[”"]的上传内容$`)
	badgeRx    = regexp.MustCompile(`"text":"(\d{1,2}(?::\d{2}){1,2})"`)
	viewWordRx = regexp.MustCompile(`(?i)观看|view`)
	agoRx      = regexp.MustCompile(`前|ago|天|小时|月|年`)
	videoTypRx = regexp.MustCompile(`VIDEO`)
	dotSepRx   = regexp.MustCompile(`\s*•\s*`)
)

// sortedKeys keeps walks deterministic (Go maps have no order; YouTube's lists are arrays, which keep theirs).
func sortedKeys(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// YouTubeUploads: a channel's latest uploads (its uploads playlist UU…, through InnerTube browse), at most 30.
func (c *Client) YouTubeUploads(ctx context.Context, channelID string) ([]Video, error) {
	if !channelRx.MatchString(channelID) {
		return nil, httpx.Errf(400, "YouTube 频道 id 不对")
	}
	d, err := c.innertube(ctx, "YouTube 频道视频读取", "browse", map[string]any{"browseId": "VLUU" + channelID[2:]}, nil, "", true)
	if err != nil {
		return nil, err
	}
	author := ""
	if t, ok := dig(d, "header", "pageHeaderRenderer", "pageTitle").(string); ok && t != "" {
		author = t
	} else if t, ok := dig(d, "metadata", "playlistMetadataRenderer", "title").(string); ok {
		author = t
	}
	author = uploadsFor.ReplaceAllString(strings.TrimPrefix(author, "Uploads from "), "$1")
	out := []Video{}
	var walk func(o any)
	walk = func(o any) {
		switch x := o.(type) {
		case []any:
			for _, e := range x {
				walk(e)
			}
			return
		case map[string]any:
			if l := obj(x["lockupViewModel"]); l != nil && str(l["contentId"]) != "" {
				ct := "VIDEO"
				if s, ok := l["contentType"].(string); ok {
					ct = s
				}
				if videoTypRx.MatchString(ct) {
					out = append(out, lockupVideo(l, author))
					return
				}
			}
			if v := obj(x["playlistVideoRenderer"]); v != nil && str(v["videoId"]) != "" {
				id := str(v["videoId"])
				var info strings.Builder // "12万次观看 • 3天前"
				for _, r := range arr(dig(v, "videoInfo", "runs")) {
					info.WriteString(str(dig(r, "text")))
				}
				parts := dotSepRx.Split(info.String(), -1)
				var views *int64
				if parts[0] != "" {
					views = ytViews(parts[0])
				}
				when := ""
				if len(parts) > 1 {
					when = parts[1]
				}
				by := text(v["shortBylineText"])
				if by == "" {
					by = author
				}
				out = append(out, Video{Site: "youtube", ID: id, Title: text(v["title"]), Author: by, Cover: ytThumb(id), Duration: text(v["lengthText"]),
					Views: views, Published: when, URL: "https://www.youtube.com/watch?v=" + id})
				return
			}
			for _, k := range sortedKeys(x) {
				walk(x[k])
			}
		}
	}
	walk(d["contents"])
	if len(out) > 30 {
		out = out[:30]
	}
	return out, nil
}

// lockupVideo reads the new layout: title in lockupMetadataViewModel, "12万次观看 · 3天前" in its metadata rows,
// the duration as a badge on the thumbnail.
func lockupVideo(l map[string]any, author string) Video {
	id := str(l["contentId"])
	md := obj(dig(l, "metadata", "lockupMetadataViewModel"))
	var parts []string
	var collect func(x any)
	collect = func(x any) {
		switch y := x.(type) {
		case []any:
			for _, e := range y {
				collect(e)
			}
		case map[string]any:
			if s, ok := y["content"].(string); ok {
				parts = append(parts, s)
			}
			for _, k := range sortedKeys(y) {
				if k != "content" {
					collect(y[k])
				}
			}
		}
	}
	collect(md["metadata"])
	img, _ := json.Marshal(l["contentImage"])
	badge := ""
	if m := badgeRx.FindSubmatch(img); m != nil {
		badge = string(m[1])
	}
	views := ""
	for _, p := range parts {
		if viewWordRx.MatchString(p) {
			views = p
			break
		}
	}
	when := ""
	for _, p := range parts {
		if agoRx.MatchString(p) && p != views {
			when = p
			break
		}
	}
	var n *int64
	if views != "" {
		n = ytViews(views)
	}
	return Video{Site: "youtube", ID: id, Title: str(dig(md, "title", "content")), Author: uploadsFor.ReplaceAllString(author, "$1"), Cover: ytThumb(id),
		Duration: badge, Views: n, Published: when, URL: "https://www.youtube.com/watch?v=" + id}
}

// YouTubeLive: streams live now for a keyword (the search's Live filter), most watched first.
func (c *Client) YouTubeLive(ctx context.Context, q string) ([]LiveRoom, error) {
	list, err := c.ytSearch(ctx, "YouTube 搜索", q, ytFilter["live"])
	if err != nil {
		return nil, err
	}
	out := []LiveRoom{}
	for _, v := range list {
		id := str(v["videoId"])
		watching := text(v["viewCountText"])
		if watching == "" {
			watching = text(v["shortViewCountText"])
		}
		var online *int64
		if watching != "" {
			online = ytViews(watching)
		}
		uname := text(v["ownerText"])
		if uname == "" {
			uname = text(v["longBylineText"])
		}
		out = append(out, LiveRoom{RoomID: id, Live: true, Title: text(v["title"]), Online: online, Cover: ytThumb(id), Uname: uname,
			URL: "https://www.youtube.com/watch?v=" + id})
	}
	sort.SliceStable(out, func(i, j int) bool { return val(out[i].Online) > val(out[j].Online) })
	return out, nil
}

func token(it any) string {
	return str(dig(it, "continuationItemRenderer", "continuationEndpoint", "continuationCommand", "token"))
}

// YouTubeComments: a video's top comments (the comment panel's pages as the web page loads them, at most 5).
func (c *Client) YouTubeComments(ctx context.Context, videoID string, max int) ([]Comment, error) {
	d, err := c.innertube(ctx, "YouTube 请求", "next", map[string]any{"videoId": videoID}, nil, "", false)
	if err != nil {
		return nil, err
	}
	tok := ""
	for _, p := range arr(d["engagementPanels"]) {
		e := obj(dig(p, "engagementPanelSectionListRenderer"))
		if !strings.Contains(strings.ToLower(str(e["panelIdentifier"])), "comment") {
			continue
		}
		for _, sec := range arr(dig(e, "content", "sectionListRenderer", "contents")) {
			for _, it := range arr(dig(sec, "itemSectionRenderer", "contents")) {
				if tok == "" {
					tok = token(it)
				}
			}
		}
	}
	if tok == "" {
		return nil, httpx.Errf(404, "这个视频没有评论区（或评论已关闭）")
	}
	out := []Comment{}
	for page := 0; tok != "" && len(out) < max && page < 5; page++ {
		cd, err := c.innertube(ctx, "YouTube 请求", "next", map[string]any{"continuation": tok}, nil, "", false)
		if err != nil {
			return nil, err
		}
		tok = ""
		for _, m := range arr(dig(cd, "frameworkUpdates", "entityBatchUpdate", "mutations")) {
			p := obj(dig(m, "payload", "commentEntityPayload"))
			if p == nil {
				continue
			}
			replies, _ := num(dig(p, "toolbar", "replyCount"))
			out = append(out, Comment{Author: str(dig(p, "author", "displayName")), Text: runes(str(dig(p, "properties", "content", "content")), 500),
				Likes: strings.TrimSpace(str(dig(p, "toolbar", "likeCountNotliked"))), Replies: int(replies), Published: str(dig(p, "properties", "publishedTime"))})
		}
		for _, ep := range arr(cd["onResponseReceivedEndpoints"]) {
			items := arr(dig(ep, "reloadContinuationItemsCommand", "continuationItems"))
			if items == nil {
				items = arr(dig(ep, "appendContinuationItemsAction", "continuationItems"))
			}
			for _, it := range items {
				if t := token(it); t != "" {
					tok = t
				}
			}
		}
	}
	if len(out) > max {
		out = out[:max]
	}
	return out, nil
}

var (
	cueRx   = regexp.MustCompile(`<p t="(\d+)"(?: d="(\d+)")?[^>]*>([\s\S]*?)</p>`)
	sOpenRx = regexp.MustCompile(`<s[^>]*>`)
	spaceRx = regexp.MustCompile(`\s+`)
	android = map[string]any{"clientName": "ANDROID", "clientVersion": "20.10.38", "androidSdkVersion": 34, "hl": "en", "gl": "US"}
)

// YouTubeTranscript: a video's captions (uploaded or auto), in the wanted language when there is one (zh also
// matches zh-Hans / zh-CN …; uploaded before auto-generated; else the first track).
func (c *Client) YouTubeTranscript(ctx context.Context, videoID, lang string) (*Transcript, error) {
	p, err := c.innertube(ctx, "YouTube 请求", "player", map[string]any{"videoId": videoID}, android, "com.google.android.youtube/20.10.38 (Linux; Android 14)", false)
	if err != nil {
		return nil, err
	}
	if st := str(dig(p, "playabilityStatus", "status")); st != "" && st != "OK" {
		why := str(dig(p, "playabilityStatus", "reason"))
		if why == "" {
			why = st
		}
		return nil, upstream("YouTube：%s", why)
	}
	type track struct{ lang, url, kind string }
	var tracks []track
	for _, t := range arr(dig(p, "captions", "playerCaptionsTracklistRenderer", "captionTracks")) {
		tracks = append(tracks, track{str(dig(t, "languageCode")), str(dig(t, "baseUrl")), str(dig(t, "kind"))})
	}
	if len(tracks) == 0 {
		return nil, httpx.Errf(404, "这个视频没有字幕")
	}
	var want []track
	for _, t := range tracks {
		if strings.HasPrefix(strings.ToLower(t.lang), strings.ToLower(lang)) {
			want = append(want, t)
		}
	}
	pick := func(list []track) *track {
		for i := range list {
			if list[i].kind != "asr" {
				return &list[i]
			}
		}
		return nil
	}
	t := pick(want)
	if t == nil && len(want) > 0 {
		t = &want[0]
	}
	if t == nil {
		t = pick(tracks)
	}
	if t == nil {
		t = &tracks[0]
	}
	u := t.url
	if strings.HasPrefix(u, "/") {
		u = c.YouTube + u
	}
	st, xml, err := get(ctx, egress.YouTube, "GET", u, map[string]string{"user-agent": ua, "referer": "https://www.youtube.com/"}, nil, 15*time.Second)
	if err != nil {
		return nil, upstream("YouTube 字幕读取失败：%v", err)
	}
	if st < 200 || st >= 300 {
		return nil, upstream("YouTube 字幕读取失败：HTTP %d", st)
	}
	cues := []Cue{}
	for _, m := range cueRx.FindAllStringSubmatch(string(xml), -1) {
		body := spaceRx.ReplaceAllString(strip(strings.ReplaceAll(sOpenRx.ReplaceAllString(m[3], ""), "</s>", "")), " ")
		if body == "" {
			continue
		}
		start, _ := strconv.ParseFloat(m[1], 64)
		dur, _ := strconv.ParseFloat(m[2], 64)
		cues = append(cues, Cue{Start: start / 1000, End: (start + dur) / 1000, Text: body})
	}
	langs := []string{}
	seen := map[string]bool{}
	for _, x := range tracks {
		if !seen[x.lang] {
			seen[x.lang] = true
			langs = append(langs, x.lang)
		}
	}
	vd := obj(p["videoDetails"])
	length, _ := num(vd["lengthSeconds"])
	return &Transcript{Title: str(vd["title"]), Author: str(vd["author"]), LengthSec: int(length), Lang: t.lang, Langs: langs, Cues: cues}, nil
}
