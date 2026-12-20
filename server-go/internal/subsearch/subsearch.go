// Package subsearch: online subtitles from several sources behind one search (the players' 在线字幕 and
// /v1/subs/read). Port of server/src/subsearch.ts + assrt.ts; sub_share is read from GitHub directly (it used to
// go through the MoviePilot plugin).
//
//	xunlei    迅雷's subtitle index: no key, name search, direct srt/ass files with language and duration
//	assrt     射手网(伪) assrt.net: ASSRT_TOKEN (optional), results are packs listed with Files
//	sub_share the open Chinese anime archive github.com/foxofice/sub_share, by work + episode (anime only)
//
// A result's source names one file ("xunlei:<cid>.<ext>", "assrt:<id>/<n>", "sub_share:<repo path>") or, for an
// assrt pack, the pack ("assrt:<id>", pack=true). Fetch reads a file from any of them.
package subsearch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
)

// Result is one subtitle file or pack; the JSON shape of the Node server's SubResult.
type Result struct {
	Source      string  `json:"source"`
	Provider    string  `json:"provider"` // xunlei | assrt | sub_share
	Name        string  `json:"name"`
	Lang        string  `json:"lang"`
	Format      string  `json:"format"`
	Pack        bool    `json:"pack,omitempty"`
	Release     *string `json:"release,omitempty"` // assrt packs only; present there even when "" (as Node)
	DurationSec int     `json:"durationSec,omitempty"`
	Match       string  `json:"match,omitempty"` // episode | duration
}

// Query: names best first (the Chinese name, then original / English), season / episode for an episode, the
// runtime to match durations, and the first-air year + anime flag sub_share needs.
type Query struct {
	Names      []string
	Season     *int
	Episode    *int
	RuntimeSec int
	Year       int
	Anime      bool
}

// Client talks to the three sources. The base URLs are fields so tests can point them at fakes.
type Client struct {
	HTTP        *http.Client
	AssrtToken  string
	XunleiAPI   string // search endpoint
	XunleiFiles string // file host: <base>/<cid[0:2]>/<cid[2:4]>/<cid>.<ext>
	AssrtAPI    string
	GitHubAPI   string // the sub_share repo in the GitHub API
	GitHubRaw   string // raw files of the sub_share repo, ending in /

	mu    sync.Mutex
	memo  map[string]memoEntry // sub_share year folders and trees (GitHub allows 60 anonymous calls an hour)
	files map[string]memoEntry // assrt pack file lists (links are short-lived)
}

type memoEntry struct {
	at time.Time
	v  any
}

func New(assrtToken string) *Client {
	return &Client{
		AssrtToken:  strings.TrimSpace(assrtToken),
		XunleiAPI:   "https://api-shoulei-ssl.xunlei.com/oracle/subtitle",
		XunleiFiles: "https://subtitle.v.geilijiasu.com",
		AssrtAPI:    "https://api.assrt.net/v1",
		GitHubAPI:   "https://api.github.com/repos/foxofice/sub_share",
		GitHubRaw:   "https://raw.githubusercontent.com/foxofice/sub_share/master/",
	}
}

// AssrtEnabled: 射手网 is searched only with a token.
func (c *Client) AssrtEnabled() bool { return c.AssrtToken != "" }

var log = slog.With("mod", "subs")

// ---------- HTTP ----------

// get reads url into out (JSON) or returns the bytes (out == nil). Transport errors never carry the URL (assrt's
// has the token in its query).
func (c *Client) get(ctx context.Context, rawURL string, headers map[string]string, timeout time.Duration, limit int64, out any) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("user-agent", "mediahub")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	hc := c.HTTP
	if hc == nil {
		hc = httpx.Client
	}
	t0 := time.Now()
	res, err := hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, &httpx.UpstreamError{Status: 502, Msg: fmt.Sprintf("%s 无响应：%v", req.URL.Host, err)}
	}
	defer res.Body.Close()
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if ms := time.Since(t0); ms > 5*time.Second {
		log.Info("slow upstream", "host", req.URL.Host, "path", req.URL.Path, "ms", ms.Milliseconds())
	}
	if err != nil {
		return nil, &httpx.UpstreamError{Status: 502, Msg: fmt.Sprintf("%s 读取失败", req.URL.Host)}
	}
	if int64(len(data)) > limit {
		return nil, httpx.Errf(413, "字幕文件太大")
	}
	if res.StatusCode >= 300 {
		st := res.StatusCode
		if st < 400 {
			st = 502
		}
		return nil, &httpx.UpstreamError{Status: st, Msg: fmt.Sprintf("%s 返回 %d", req.URL.Host, res.StatusCode)}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return nil, &httpx.UpstreamError{Status: 502, Msg: fmt.Sprintf("%s 返回的不是 JSON", req.URL.Host)}
		}
	}
	return data, nil
}

func (c *Client) remember(key string, ttl time.Duration, fn func() (any, error)) (any, error) {
	c.mu.Lock()
	if c.memo == nil {
		c.memo = map[string]memoEntry{}
	}
	if e, ok := c.memo[key]; ok && time.Since(e.at) < ttl {
		c.mu.Unlock()
		return e.v, nil
	}
	c.mu.Unlock()
	v, err := fn()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.memo[key] = memoEntry{time.Now(), v}
	c.mu.Unlock()
	return v, nil
}

// ---------- search ----------

func sxe(season, episode *int) string {
	if season == nil || episode == nil {
		return ""
	}
	return fmt.Sprintf("S%02dE%02d", *season, *episode)
}

var (
	cidRx    = regexp.MustCompile(`^[0-9A-Fa-f]{40}$`)
	textExts = map[string]bool{"srt": true, "ass": true, "ssa": true, "vtt": true}
	seasonRx = regexp.MustCompile(`(?i)S\d{2}`)
	twoLang  = regexp.MustCompile(`双语|英.*简|简.*英`)
	simpRx   = regexp.MustCompile(`(?i)简|chs|sc`)
	tradRx   = regexp.MustCompile(`(?i)繁|cht|tc`)
	subExtRx = regexp.MustCompile(`(?i)\.(ass|ssa|srt|vtt)$`)
)

func langRank(l string) int {
	switch {
	case twoLang.MatchString(l):
		return 3
	case simpRx.MatchString(l):
		return 2
	case tradRx.MatchString(l):
		return 1
	}
	return 0
}

func (c *Client) xunlei(ctx context.Context, q Query) ([]Result, error) {
	ep := sxe(q.Season, q.Episode)
	out := []Result{}
	names := q.Names
	if len(names) > 2 {
		names = names[:2]
	}
	// the Chinese name first, then the next one (often English / original) when the first finds little
	for _, name := range names {
		term := name
		if ep != "" {
			term += " " + ep
		}
		var d struct {
			Data []struct {
				Cid        string   `json:"cid"`
				Ext        string   `json:"ext"`
				Name       string   `json:"name"`
				SimpleName string   `json:"simple_name"`
				Duration   float64  `json:"duration"`
				Languages  []string `json:"languages"`
			} `json:"data"`
		}
		if _, err := c.get(ctx, c.XunleiAPI+"?name="+url.QueryEscape(term), nil, 15*time.Second, 8<<20, &d); err != nil {
			if len(out) > 0 {
				break
			}
			return nil, err
		}
		for _, x := range d.Data {
			ext := strings.ToLower(x.Ext)
			if !cidRx.MatchString(x.Cid) || !textExts[ext] {
				continue
			}
			n := x.Name
			if n == "" {
				n = x.SimpleName
			}
			if n == "" {
				n = x.Cid
			}
			out = append(out, Result{Source: "xunlei:" + x.Cid + "." + ext, Provider: "xunlei", Name: n,
				Lang: strings.Join(x.Languages, "/"), Format: ext, DurationSec: int(x.Duration/1000 + 0.5)})
		}
		if len(out) >= 5 {
			break
		}
	}
	return out, nil
}

// Search asks every source in parallel; one failing doesn't stop the others (its message is in errors).
// Best first: the episode, a matching duration, 简 / 双语; at most 40.
func (c *Client) Search(ctx context.Context, q Query) ([]Result, map[string]string) {
	type one struct {
		name string
		list []Result
		err  error
	}
	runs := []struct {
		name string
		fn   func() ([]Result, error)
	}{
		{"xunlei", func() ([]Result, error) { return c.xunlei(ctx, q) }},
		{"sub_share", func() ([]Result, error) { return c.subShare(ctx, q) }},
	}
	if c.AssrtEnabled() {
		runs = append(runs, struct {
			name string
			fn   func() ([]Result, error)
		}{"assrt", func() ([]Result, error) { return c.assrt(ctx, q) }})
	}
	ch := make(chan one, len(runs))
	for _, r := range runs {
		go func() {
			l, err := r.fn()
			ch <- one{r.name, l, err}
		}()
	}
	errs := map[string]string{}
	all := []Result{}
	for range runs {
		o := <-ch
		if o.err != nil {
			errs[o.name] = o.err.Error()
			log.Warn("subtitle source failed", "provider", o.name, "err", o.err)
			continue
		}
		all = append(all, o.list...)
	}
	epRe := episodeRx(q.Season, q.Episode)
	for i := range all {
		r := &all[i]
		if epRe != nil && !r.Pack && (r.Provider == "sub_share" || epRe.MatchString(r.Name+" "+deref(r.Release))) {
			r.Match = "episode"
		} else if q.RuntimeSec > 0 && r.DurationSec > 0 && abs(r.DurationSec-q.RuntimeSec) < int(float64(q.RuntimeSec)*0.02) {
			r.Match = "duration"
		}
	}
	score := func(r Result) int {
		s := langRank(r.Lang) * 2
		switch r.Match {
		case "episode":
			s += 20
		case "duration":
			s += 10
		}
		if r.Pack {
			s--
		}
		if r.Provider == "sub_share" {
			s += 3
		}
		return s
	}
	// a stable order between runs: sources answer in any order
	order := map[string]int{"xunlei": 0, "assrt": 1, "sub_share": 2}
	sort.SliceStable(all, func(a, b int) bool { return order[all[a].Provider] < order[all[b].Provider] })
	sort.SliceStable(all, func(a, b int) bool { return score(all[a]) > score(all[b]) })
	if len(all) > 40 {
		all = all[:40]
	}
	return all, errs
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// episodeRx: the episode as release names write it: S02E03, 2x03, ＃3, 第3集, [03], " 03 ", E03 (a bare number
// needs two digits).
func episodeRx(season, episode *int) *regexp.Regexp {
	if episode == nil {
		return nil
	}
	n := *episode
	two := fmt.Sprintf("%02d", n)
	var parts []string
	if ep := sxe(season, episode); ep != "" {
		parts = append(parts, ep, fmt.Sprintf(`\b%dx%s\b`, *season, two))
	}
	parts = append(parts, fmt.Sprintf(`[#＃第]\s*0?%d(?:\D|$)`, n), `\[`+two+`(?:v\d)?\]`, `(?:^|[\s._-])(?:e|ep)?`+two+`(?:v\d)?(?:[\s._\-\[(]|$)`)
	return regexp.MustCompile(`(?i)` + strings.Join(parts, "|"))
}

// IsOnline: a source from Search / Files (not a file path).
func IsOnline(source string) bool {
	return strings.HasPrefix(source, "xunlei:") || strings.HasPrefix(source, "assrt:") || strings.HasPrefix(source, "sub_share:")
}

var xunleiSrc = regexp.MustCompile(`^xunlei:([0-9A-Fa-f]{40})\.(srt|ass|ssa|vtt)$`)

// Fetch reads one online subtitle file (≤ 10 MB); packs are refused.
func (c *Client) Fetch(ctx context.Context, source string) ([]byte, string, error) {
	var u, name string
	switch {
	case strings.HasPrefix(source, "xunlei:"):
		m := xunleiSrc.FindStringSubmatch(source)
		if m == nil {
			return nil, "", httpx.Errf(400, "迅雷字幕 source 格式不对")
		}
		cid, ext := strings.ToUpper(m[1]), strings.ToLower(m[2])
		u = fmt.Sprintf("%s/%s/%s/%s.%s", c.XunleiFiles, cid[:2], cid[2:4], cid, ext)
		name = cid + "." + ext
	case strings.HasPrefix(source, "assrt:"):
		f, err := c.assrtFile(ctx, source)
		if err != nil {
			return nil, "", err
		}
		u, name = f.url, f.Name
	case strings.HasPrefix(source, "sub_share:"):
		p := strings.TrimPrefix(source, "sub_share:")
		if p == "" || strings.Contains(p, "..") || strings.HasPrefix(p, "/") {
			return nil, "", httpx.Errf(400, "sub_share source 格式不对")
		}
		segs := strings.Split(p, "/")
		for i, s := range segs {
			segs[i] = url.PathEscape(s)
		}
		u, name = c.GitHubRaw+strings.Join(segs, "/"), p
	default:
		return nil, "", httpx.Errf(400, "不认识的字幕来源")
	}
	if !subExtRx.MatchString(name) {
		return nil, "", httpx.Errf(400, "这是压缩包或字幕包，不能直接读：先列出里面的字幕文件")
	}
	body, err := c.get(ctx, u, nil, 30*time.Second, 10<<20, nil)
	if err != nil {
		var ue *httpx.UpstreamError
		if errors.As(err, &ue) {
			return nil, "", &httpx.UpstreamError{Status: 502, Msg: "下载字幕失败：" + ue.Msg}
		}
		return nil, "", err
	}
	return body, name, nil
}

// ---------- 射手网 (assrt.net) ----------
// A free account's token, limited to ~20 calls a minute: searches are cached by the route for an hour and pack
// file lists here for 10 minutes. Search → releases; a release's detail lists its files, each with a short-lived
// download link, so files are resolved again when read.

func (c *Client) assrtGet(ctx context.Context, path string, q url.Values, out any) error {
	if !c.AssrtEnabled() {
		return httpx.Errf(503, "没有配置 ASSRT_TOKEN（射手网字幕搜索）")
	}
	q.Set("token", c.AssrtToken)
	var head struct {
		Status *int   `json:"status"`
		Errmsg string `json:"errmsg"`
	}
	data, err := c.get(ctx, c.AssrtAPI+path+"?"+q.Encode(), nil, 20*time.Second, 8<<20, &head)
	if err != nil {
		return err
	}
	// never log the URL: it carries the token
	if head.Status == nil || *head.Status != 0 {
		st := -1
		if head.Status != nil {
			st = *head.Status
		}
		log.Warn("assrt call failed", "path", path, "status", st, "err", head.Errmsg)
		msg := head.Errmsg
		if msg == "" {
			msg = fmt.Sprintf("错误 %d", st)
		}
		return &httpx.UpstreamError{Status: 502, Msg: "射手网：" + msg}
	}
	return json.Unmarshal(data, out)
}

type assrtSub struct {
	ID          any    `json:"id"`
	NativeName  string `json:"native_name"`
	VideoName   string `json:"videoname"`
	Subtype     string `json:"subtype"`
	ReleaseSite string `json:"release_site"`
	UploadTime  string `json:"upload_time"`
	Lang        *struct {
		Desc string `json:"desc"`
	} `json:"lang"`
	Filelist []struct {
		F   string `json:"f"`
		S   string `json:"s"`
		URL string `json:"url"`
	} `json:"filelist"`
	URL      string `json:"url"`
	Filename string `json:"filename"`
	Size     any    `json:"size"`
}

type assrtAnswer struct {
	Sub struct {
		Subs []assrtSub `json:"subs"`
	} `json:"sub"`
}

func idString(v any) string {
	switch x := v.(type) {
	case float64:
		return strconv.FormatInt(int64(x), 10)
	case string:
		return x
	}
	return ""
}

var spaces = regexp.MustCompile(`\s+`)

func (c *Client) assrt(ctx context.Context, q Query) ([]Result, error) {
	if len(q.Names) == 0 {
		return nil, nil
	}
	var d assrtAnswer
	if err := c.assrtGet(ctx, "/sub/search", url.Values{"q": {q.Names[0]}, "cnt": {"15"}, "pos": {"0"}}, &d); err != nil {
		return nil, err
	}
	out := []Result{}
	want := ""
	if q.Season != nil && q.Episode != nil {
		want = fmt.Sprintf("S%02d", *q.Season)
	}
	for _, x := range d.Sub.Subs {
		id := idString(x.ID)
		if id == "" {
			continue
		}
		// for an episode, packs of other seasons are noise
		if want != "" && seasonRx.MatchString(x.VideoName) && !strings.Contains(strings.ToUpper(x.VideoName), want) {
			continue
		}
		lang := ""
		if x.Lang != nil {
			lang = x.Lang.Desc
		}
		out = append(out, Result{Source: "assrt:" + id, Provider: "assrt", Name: strings.TrimSpace(spaces.ReplaceAllString(x.NativeName, " ")),
			Release: &x.VideoName, Lang: lang, Format: x.Subtype, Pack: true})
	}
	return out, nil
}

// File is one file of an assrt pack.
type File struct {
	Source string `json:"source"`
	Name   string `json:"name"`
	Size   string `json:"size"`
	url    string
}

var assrtPackRx = regexp.MustCompile(`^assrt:(\d+)$`)
var assrtFileRx = regexp.MustCompile(`^assrt:(\d+)/(\d+)$`)

// Files lists the subtitle files of an assrt pack ("assrt:<id>"), each "assrt:<id>/<n>".
func (c *Client) Files(ctx context.Context, pack string) ([]File, error) {
	m := assrtPackRx.FindStringSubmatch(pack)
	if m == nil {
		return nil, httpx.Errf(400, "source 要是 assrt:<id>")
	}
	id := m[1]
	c.mu.Lock()
	if c.files == nil {
		c.files = map[string]memoEntry{}
	}
	if e, ok := c.files[id]; ok && time.Since(e.at) < 10*time.Minute {
		c.mu.Unlock()
		return e.v.([]File), nil
	}
	c.mu.Unlock()
	var d assrtAnswer
	if err := c.assrtGet(ctx, "/sub/detail", url.Values{"id": {id}}, &d); err != nil {
		return nil, err
	}
	if len(d.Sub.Subs) == 0 {
		return nil, httpx.Errf(404, "射手网没有这个字幕")
	}
	s := d.Sub.Subs[0]
	files := []File{}
	if len(s.Filelist) == 0 && s.URL != "" {
		// a release with one file has no file list, only the download itself
		name := s.Filename
		if name == "" {
			name = "subtitle"
		}
		files = append(files, File{Source: "assrt:" + id + "/0", Name: name, Size: fmt.Sprint(nz(s.Size)), url: s.URL})
	} else {
		for i, f := range s.Filelist {
			if subExtRx.MatchString(f.F) {
				files = append(files, File{Source: fmt.Sprintf("assrt:%s/%d", id, i+1), Name: f.F, Size: f.S, url: f.URL})
			}
		}
	}
	c.mu.Lock()
	c.files[id] = memoEntry{time.Now(), files}
	c.mu.Unlock()
	return files, nil
}

func nz(v any) any {
	if v == nil {
		return ""
	}
	if f, ok := v.(float64); ok {
		return strconv.FormatInt(int64(f), 10)
	}
	return v
}

func (c *Client) assrtFile(ctx context.Context, source string) (File, error) {
	m := assrtFileRx.FindStringSubmatch(source)
	if m == nil {
		return File{}, httpx.Errf(400, "source 要是 assrt:<id>/<n>（先列出文件）")
	}
	// download links are short-lived: list the pack again when a file is read
	c.mu.Lock()
	delete(c.files, m[1])
	c.mu.Unlock()
	files, err := c.Files(ctx, "assrt:"+m[1])
	if err != nil {
		return File{}, err
	}
	for _, f := range files {
		if f.Source == source {
			return f, nil
		}
	}
	return File{}, httpx.Errf(404, "这个字幕包里没有这个文件")
}
