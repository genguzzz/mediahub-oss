package catalog

// Page fetchers for web catalogs (port of server/src/catalog/http.ts):
//   - flare(): Jable sits behind a Cloudflare challenge; FlareSolverr (FLARESOLVERR_URL) passes it in a real
//     browser (~8–25 s). Its answer carries the clearance cookie and the browser's user agent; while that holds,
//     pages are plain HTTP requests with it over IPv4 (the clearance is bound to FlareSolverr's IPv4 address).
//     When Cloudflare challenges anyway, the clearance is dropped and the next page goes through FlareSolverr.
//   - proxied(): pages from a source whose exit is configured per source (egress, SOURCE_PROXY), with its
//     Cloudflare clearance (egress.ProxiedRaw).
// Pages are fetched from the site on every request; the cache only enforces a minimum interval per page (requests
// inside it share one fetch) and keeps the last good copy to answer with when a refetch fails.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const UA = egress.UA

// flareURL is FLARESOLVERR_URL; empty = not configured (no default host: the server may run with host networking,
// where a compose service name does not resolve).
var flareURL = ""

// MinInterval per page: plain sites and (costlier, challenged when frequent) pages behind Cloudflare.
var MinInterval = struct{ Plain, Cloudflare time.Duration }{60 * time.Second, 3 * time.Minute}

// RetryWaits between attempts when the site is briefly down (502/503/504, Cloudflare 520–524).
var RetryWaits = []time.Duration{1500 * time.Millisecond, 3 * time.Second}

const keepGood = 24 * time.Hour

type pageEntry struct {
	at   time.Time
	ttl  time.Duration
	done chan struct{}
	val  string
	err  error
}

var (
	pageMu sync.Mutex
	pages  = map[string]*pageEntry{}
	good   = map[string]struct {
		at  time.Time
		val string
	}{}
)

func clearPages() {
	pageMu.Lock()
	pages = map[string]*pageEntry{}
	good = map[string]struct {
		at  time.Time
		val string
	}{}
	pageMu.Unlock()
}

func remember(key string, min time.Duration, fn func() (string, error)) (string, error) {
	pageMu.Lock()
	if e := pages[key]; e != nil && time.Since(e.at) < e.ttl {
		pageMu.Unlock()
		<-e.done
		return e.val, e.err
	}
	e := &pageEntry{at: time.Now(), ttl: min, done: make(chan struct{})}
	pages[key] = e
	if len(pages) > 800 {
		for k, v := range pages {
			if time.Since(v.at) > v.ttl {
				delete(pages, k)
			}
		}
	}
	if len(good) > 1500 {
		for k, v := range good {
			if time.Since(v.at) > keepGood {
				delete(good, k)
			}
		}
	}
	pageMu.Unlock()
	v, err := fn()
	pageMu.Lock()
	if err == nil {
		good[key] = struct {
			at  time.Time
			val string
		}{time.Now(), v}
	} else {
		if pages[key] == e {
			delete(pages, key)
		}
		if g, ok := good[key]; ok && time.Since(g.at) < keepGood && !isLoginRequired(err) {
			slog.Warn("refetch failed, serving the last good copy", "mod", "catalog-http", "key", trunc(key, 160), "err", err,
				"ageMin", int(time.Since(g.at).Minutes()+0.5))
			v, err = g.val, nil
		}
	}
	pageMu.Unlock()
	e.val, e.err = v, err
	close(e.done)
	return v, err
}

// timed logs a page that failed or was slow.
func timed[T any](via, u string, run func() (T, error)) (T, error) {
	t0 := time.Now()
	v, err := run()
	ms := time.Since(t0).Milliseconds()
	where := trunc(strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://"), 160)
	if err != nil {
		slog.Warn("page failed", "mod", "catalog-http", "via", via, "url", where, "ms", ms, "err", err)
	} else if ms > 8000 {
		slog.Info("page slow", "mod", "catalog-http", "via", via, "url", where, "ms", ms)
	}
	return v, err
}

// ---------- FlareSolverr (Jable) ----------

// Two browser sessions: each is a headless Chrome (~0.7 GB, a core while loading).
var (
	slotMu  sync.Mutex
	free    = []string{"mediahub-1", "mediahub-2"}
	created = map[string]bool{}
	waiting []chan string
)

// slot runs fn with a browser session; urgent callers (a work's page someone is looking at) go ahead of list loads.
func slot(fn func(session string) (string, error), urgent bool) (string, error) {
	slotMu.Lock()
	var session string
	if len(free) > 0 {
		session, free = free[0], free[1:]
		slotMu.Unlock()
	} else {
		ch := make(chan string, 1)
		if urgent {
			waiting = append([]chan string{ch}, waiting...)
		} else {
			waiting = append(waiting, ch)
		}
		slotMu.Unlock()
		session = <-ch
	}
	defer func() {
		slotMu.Lock()
		if len(waiting) > 0 {
			next := waiting[0]
			waiting = waiting[1:]
			next <- session
		} else {
			free = append(free, session)
		}
		slotMu.Unlock()
	}()
	return fn(session)
}

type flareAnswer struct {
	Status   string  `json:"status"`
	Message  *string `json:"message"`
	Solution *struct {
		Status    int    `json:"status"`
		Response  string `json:"response"`
		UserAgent string `json:"userAgent"`
		Cookies   []struct {
			Name    string  `json:"name"`
			Value   string  `json:"value"`
			Expires float64 `json:"expires"`
		} `json:"cookies"`
	} `json:"solution"`
}

func flareCall(body map[string]any, timeout time.Duration) (*flareAnswer, error) {
	if flareURL == "" {
		return nil, errors.New("没有配置 FlareSolverr（设置 FLARESOLVERR_URL）")
	}
	b, _ := json.Marshal(body)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", flareURL, bytes.NewReader(b))
	req.Header.Set("content-type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	var d flareAnswer
	if err := json.NewDecoder(res.Body).Decode(&d); err != nil {
		return nil, err
	}
	return &d, nil
}

type jarClearance struct {
	cookie, ua string
	until      time.Time
}

var (
	clrMu     sync.Mutex
	clearance = map[string]jarClearance{}
)

func keepClearance(rawURL string, d *flareAnswer) {
	sol := d.Solution
	var cf *struct {
		Name    string  `json:"name"`
		Value   string  `json:"value"`
		Expires float64 `json:"expires"`
	}
	for k := range sol.Cookies {
		if sol.Cookies[k].Name == "cf_clearance" {
			cf = &sol.Cookies[k]
			break
		}
	}
	if cf == nil || sol.UserAgent == "" {
		return
	}
	until := time.Now().Add(30 * time.Minute)
	if cf.Expires > 0 {
		until = time.UnixMilli(int64(cf.Expires * 1000))
		if max := time.Now().Add(6 * time.Hour); until.After(max) {
			until = max
		}
	}
	parts := make([]string, 0, len(sol.Cookies))
	for _, c := range sol.Cookies {
		parts = append(parts, c.Name+"="+c.Value)
	}
	u, _ := url.Parse(rawURL)
	clrMu.Lock()
	clearance[u.Host] = jarClearance{strings.Join(parts, "; "), sol.UserAgent, until}
	clrMu.Unlock()
}

var challenged = regexp.MustCompile(`<title>Just a moment|cf-chl-`)

// withClearance loads a page with the kept clearance: its text, "" for 404, ok=false when there is none or
// Cloudflare challenged again (the clearance is dropped; the caller goes through FlareSolverr).
func withClearance(rawURL string) (string, bool, error) {
	u, _ := url.Parse(rawURL)
	clrMu.Lock()
	c, ok := clearance[u.Host]
	clrMu.Unlock()
	if !ok || time.Now().After(c.until) {
		return "", false, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	req.Header.Set("user-agent", c.ua)
	req.Header.Set("cookie", c.cookie)
	req.Header.Set("accept-language", "zh-CN,zh;q=0.9")
	req.Header.Set("accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	res, err := egress.IPv4Client().Do(req)
	if err != nil {
		return "", false, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		return "", false, err
	}
	text := string(b)
	if res.StatusCode == 403 || res.StatusCode == 503 || challenged.MatchString(text) {
		clrMu.Lock()
		delete(clearance, u.Host)
		clrMu.Unlock()
		slog.Info("clearance no longer accepted, renewing through FlareSolverr", "mod", "catalog-http", "host", u.Host, "status", res.StatusCode)
		return "", false, nil
	}
	if res.StatusCode == 404 {
		return "", true, nil
	}
	if res.StatusCode >= 300 {
		return "", false, fmt.Errorf("页面返回 %d", res.StatusCode)
	}
	return text, true, nil
}

// flare loads a page behind Cloudflare (Jable). urgent: a work's page someone is looking at.
func flare(rawURL string, urgent bool) (string, error) {
	return remember("flare:"+rawURL, MinInterval.Cloudflare, func() (string, error) {
		type res struct {
			s  string
			ok bool
		}
		fast, _ := timed("cf-clearance", rawURL, func() (res, error) {
			s, ok, err := withClearance(rawURL)
			return res{s, ok}, err
		})
		if fast.ok {
			return fast.s, nil
		}
		return viaBrowser(rawURL, urgent)
	})
}

func viaBrowser(rawURL string, urgent bool) (string, error) {
	return timed("flaresolverr", rawURL, func() (string, error) {
		return slot(func(session string) (string, error) {
			slotMu.Lock()
			has := created[session]
			slotMu.Unlock()
			if !has {
				_, _ = flareCall(map[string]any{"cmd": "sessions.destroy", "session": session}, 75*time.Second)
				if _, err := flareCall(map[string]any{"cmd": "sessions.create", "session": session}, 75*time.Second); err != nil {
					return "", err
				}
				slotMu.Lock()
				created[session] = true
				slotMu.Unlock()
			}
			d, err := flareCall(map[string]any{"cmd": "request.get", "session": session, "url": rawURL, "maxTimeout": 60000}, 75*time.Second)
			if err != nil {
				d = &flareAnswer{Status: "error", Message: sp(err.Error())}
			}
			if d.Status != "ok" || d.Solution == nil {
				slotMu.Lock()
				delete(created, session) // a broken browser session: start a fresh one next time
				slotMu.Unlock()
				msg := "无响应"
				if d.Message != nil {
					msg = *d.Message
				}
				return "", fmt.Errorf("FlareSolverr：%s", msg)
			}
			keepClearance(rawURL, d)
			if d.Solution.Status == 404 {
				return "", nil
			}
			if d.Solution.Status >= 400 {
				return "", fmt.Errorf("页面返回 %d", d.Solution.Status)
			}
			return d.Solution.Response, nil
		}, urgent)
	})
}

// ---------- proxied sources ----------

// LoginRequired: the page needs a logged-in account (the site redirected to its login page). 403, not 401: the app
// reads 401 as its own token being wrong; the code makes it show "去设置登录" instead of 重试.
func LoginRequired(site string) *httpx.Error {
	return &httpx.Error{Status: 403, Msg: site + " 需要登录：设置 → " + site + " 账号", Code: "login_required"}
}

func isLoginRequired(err error) bool {
	var he *httpx.Error
	return errors.As(err, &he) && he.Code == "login_required"
}

var transient = map[int]bool{502: true, 503: true, 504: true, 520: true, 521: true, 522: true, 523: true, 524: true}

// proxied loads a page of a source through its exit. cookie: a logged-in session (JavDB); pages with and without
// it are cached apart. headers: extra request headers the source expects.
func proxied(rawURL, cookie string, source egress.Source, headers map[string]string) (string, error) {
	if source == "" {
		source = egress.Javdb
	}
	key := "proxy:" + rawURL
	if cookie != "" {
		key = "proxy:auth:" + rawURL
	}
	h := map[string]string{}
	for k, v := range headers {
		h[k] = v
	}
	if cookie != "" {
		h["cookie"] = cookie
	}
	return remember(key, MinInterval.Plain, func() (string, error) {
		return timed("proxy", rawURL, func() (string, error) {
			res, err := egress.ProxiedRaw(rawURL, h, egress.Init{}, source)
			if err != nil {
				return "", err
			}
			for _, wait := range RetryWaits {
				if !transient[res.StatusCode] {
					break
				}
				res.Body.Close()
				time.Sleep(wait)
				if res, err = egress.ProxiedRaw(rawURL, h, egress.Init{}, source); err != nil {
					return "", err
				}
			}
			defer res.Body.Close()
			if res.Request != nil && res.Request.URL != nil && res.Request.URL.Path == "/login" {
				return "", LoginRequired("JavDB")
			}
			if res.StatusCode == 404 {
				return "", nil
			}
			if res.StatusCode < 200 || res.StatusCode >= 300 {
				if transient[res.StatusCode] {
					return "", fmt.Errorf("站点暂时不可用（%d），稍后再试", res.StatusCode)
				}
				return "", fmt.Errorf("页面返回 %d", res.StatusCode)
			}
			b, err := io.ReadAll(res.Body)
			if err != nil {
				return "", err
			}
			text := string(b)
			if strings.Contains(text, "Due to copyright restrictions") {
				return "", errors.New("索引站拒绝了当前出口地区")
			}
			return text, nil
		})
	})
}

// ---------- tiny HTML helpers (the pages are server-rendered and stable enough for regexes) ----------

var (
	tagRe   = regexp.MustCompile(`<[^>]+>`)
	spaceRe = regexp.MustCompile(`\s+`)
	numRe   = regexp.MustCompile(`[^\d.]`)
)

// decode replaces the entities these pages use (same set and order as the TS helper).
func decode(s string) string {
	for _, p := range [][2]string{{"&amp;", "&"}, {"&quot;", `"`}, {"&#39;", "'"}, {"&#x27;", "'"}, {"&lt;", "<"}, {"&gt;", ">"}, {"&nbsp;", " "}} {
		s = strings.ReplaceAll(s, p[0], p[1])
	}
	return s
}

// text: HTML → plain text on one line.
func text(html string) string {
	return strings.TrimSpace(spaceRe.ReplaceAllString(decode(tagRe.ReplaceAllString(html, " ")), " "))
}

// chunks splits a list page into the HTML of each item, starting at every match of start (the last runs 4000 characters).
func chunks(html string, start *regexp.Regexp) []string {
	idx := start.FindAllStringIndex(html, -1)
	out := make([]string, 0, len(idx))
	for i, m := range idx {
		if i+1 < len(idx) {
			out = append(out, html[m[0]:idx[i+1][0]])
		} else {
			out = append(out, runesFrom(html[m[0]:], 4000))
		}
	}
	return out
}

// runesFrom returns at most n runes of s.
func runesFrom(s string, n int) string {
	i := 0
	for k := range s {
		if i == n {
			return s[:k]
		}
		i++
	}
	return s
}

// lastRunes returns at most the last n runes of s.
func lastRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

func num(s string) float64 {
	f, err := strconv.ParseFloat(numRe.ReplaceAllString(s, ""), 64)
	if err != nil {
		return 0
	}
	return f
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func group(re *regexp.Regexp, s string, i int) string {
	m := re.FindStringSubmatch(s)
	if m == nil || len(m) <= i {
		return ""
	}
	return m[i]
}

// jsRound rounds like JavaScript's Math.round.
func jsRound(f float64) float64 { return float64(int64(f + 0.5)) }

// thousands formats like toLocaleString("en-US").
func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// orderedParams is URLSearchParams: insertion order kept, set replaces.
type orderedParams [][2]string

func parseParams(q string) orderedParams {
	var p orderedParams
	for _, part := range strings.Split(q, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		k, _ = url.QueryUnescape(k)
		v, _ = url.QueryUnescape(v)
		p = append(p, [2]string{k, v})
	}
	return p
}

func (p *orderedParams) set(k, v string) {
	out := orderedParams{}
	done := false
	for _, kv := range *p {
		if kv[0] == k {
			if !done {
				out = append(out, [2]string{k, v})
				done = true
			}
			continue
		}
		out = append(out, kv)
	}
	if !done {
		out = append(out, [2]string{k, v})
	}
	*p = out
}

func (p orderedParams) String() string {
	parts := make([]string, len(p))
	for i, kv := range p {
		parts[i] = url.QueryEscape(kv[0]) + "=" + url.QueryEscape(kv[1])
	}
	return strings.Join(parts, "&")
}
