package ai

// The assistant's tools. Each one calls this server's own /v1 routes in-process (Service.call: an internal request
// through the mux, as APP_TOKEN would), so it reuses their validation, caching, library lookups and errors; outputs
// are slimmed before the model sees them. Tiers:
//   read   — search, details, 发现, people, Emby library and watch history, tasks, subscriptions, health, resource
//            search (Prowlarr + direct sources); AV / 里番 catalogs only when 隐藏内容 is on.
//   write  — ingest a resource the assistant found (by its short ref, never a raw magnet), auto-ingest, subscribe,
//            retry a task, refresh one Emby item. Each is a normal user action in the app.
//   never  — nothing that deletes, cancels, stops a service, changes configuration or reads credentials (e.g.
//            /v1/emby/account) is reachable: only the routes listed here are, and app_api refuses those paths and
//            asks for confirmed=true before anything destructive.
// Every tool's input is checked against its JSON Schema (schema.go) before it runs.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	gopath "path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/agentd/clients/go/mcp"
	"golang.org/x/text/unicode/norm"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

type toolError struct{ msg string }

func (e *toolError) Error() string { return e.msg }

func tErr(format string, a ...any) error { return &toolError{fmt.Sprintf(format, a...)} }

// call sends an internal request to one of our /v1 routes and decodes the JSON answer into out. A path the mux
// doesn't have (the model guessed one) returns the API list's nearest lines, so it can correct itself.
func (s *Service) call(ctx context.Context, method, path string, body any, out any) (int, error) {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequestWithContext(ctx, method, path, rd)
	if err != nil {
		return 0, tErr("路径不对：%s", path)
	}
	req.RemoteAddr = "127.0.0.1:0"
	req.Header.Set("x-request-id", "ai-tool")
	if body != nil {
		req.Header.Set("content-type", "application/json")
	}
	req = httpx.WithRequestID(req, "ai-tool")
	if _, pattern := s.api.Handler(req); pattern == "" || pattern == "/" {
		return 404, &toolError{routeHint(method, path)}
	}
	w := httptest.NewRecorder()
	s.api.ServeHTTP(w, req)
	data := w.Body.Bytes()
	if w.Code >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		json.Unmarshal(data, &e)
		if e.Error == "" || e.Error == "Not Found" {
			if w.Code == 405 {
				return w.Code, &toolError{routeHint(method, path)}
			}
			e.Error = fmt.Sprintf("HTTP %d", w.Code)
		}
		return w.Code, &toolError{e.Error}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return w.Code, tErr("接口返回的不是 JSON")
		}
	}
	return w.Code, nil
}

var apiLineRe = regexp.MustCompile(`^- (GET|POST|PUT|DELETE) /v1/`)

func routeHint(method, path string) string {
	var lines []string
	for _, l := range strings.Split(readKnowledge("api"), "\n") {
		if apiLineRe.MatchString(l) {
			lines = append(lines, l)
		}
	}
	p := strings.SplitN(path, "?", 2)[0]
	segs := strings.Split(strings.Trim(p, "/"), "/")
	if len(segs) > 0 {
		segs = segs[1:]
	}
	type sc struct {
		n float64
		l string
	}
	var near []sc
	for _, l := range lines {
		n := 0.0
		for _, s := range segs {
			if s != "" && strings.Contains(l, "/"+s) {
				n++
			}
		}
		if strings.HasPrefix(l, "- "+method+" ") {
			n += 0.5
		}
		if n >= 1 {
			near = append(near, sc{n, l})
		}
	}
	sort.SliceStable(near, func(i, j int) bool { return near[i].n > near[j].n })
	msg := "没有这个接口：" + method + " " + p + "。不要猜路径，只用接口清单（read_knowledge topic=api）里的。"
	if len(near) == 0 {
		return msg + "全部：\n" + strings.Join(lines, "\n")
	}
	var top []string
	for _, x := range near[:min(8, len(near))] {
		top = append(top, x.l)
	}
	return msg + "相近的：\n" + strings.Join(top, "\n")
}

// turnTools is one turn's tool context: the chat (refs, cards), 隐藏内容, the run (phone events).
type turnTools struct {
	svc   *Service
	chat  *Chat
	adult bool
	run   *Run
	saved func(text string, replaces int) // a memory was written (the app shows it)
}

func (t *turnTools) get(ctx context.Context, path string) (raw, error) {
	var r raw
	_, err := t.svc.call(ctx, "GET", path, nil, &r)
	return r, err
}

func (t *turnTools) send(ctx context.Context, method, path string, body any) (raw, error) {
	var r raw
	_, err := t.svc.call(ctx, method, path, body, &r)
	return r, err
}

func (t *turnTools) card(ref string, c *Card) any {
	if c == nil || ref == "" {
		return nil
	}
	t.chat.mu.Lock()
	defer t.chat.mu.Unlock()
	return t.chat.Cards.put(ref, *c)
}

// qs builds a query string; nil and "" values are left out.
func qs(kv ...any) string {
	v := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] == nil {
			continue
		}
		s := str(kv[i+1])
		if s == "" {
			continue
		}
		v.Set(kv[i].(string), s)
	}
	if len(v) == 0 {
		return ""
	}
	return "?" + v.Encode()
}

func cut(v any, n int) string {
	s, _ := v.(string)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// set adds k to m when v is truthy (JavaScript's `...(v ? {k: v} : {})`).
func set(m raw, k string, v any) {
	if truthy(v) {
		m[k] = v
	}
}

func round1(f float64) float64 { return math.Round(f*10) / 10 }

// work is a TMDb-ish work as the model sees it; `card` is its ref for a ```cards block.
func (t *turnTools) work(m raw, overview int) raw {
	if m == nil {
		return nil
	}
	out := raw{"card": t.card(buildWork(m)), "type": m["type"], "tmdbid": first(m["tmdbid"], m["tmdb_id"]), "title": str(first(m["title"], m["name"])), "year": str(m["year"])}
	if o := str(m["originalTitle"]); o != "" && o != str(m["title"]) {
		out["original"] = o
	}
	if v := num(m["vote"]); v != 0 {
		out["rating"] = round1(v)
	}
	if overview > 0 && truthy(m["overview"]) {
		out["overview"] = cut(m["overview"], overview)
	}
	if v, ok := m["library"]; ok { // known only where the route looked it up
		out["inLibrary"] = truthy(v)
	}
	if roles := arr(m["roles"]); len(roles) > 0 {
		out["roles"] = roles[:min(3, len(roles))]
	}
	return out
}

func (t *turnTools) works(v any, n, overview int) []raw {
	out := []raw{}
	for _, m := range objs(v) {
		if len(out) >= n {
			break
		}
		out = append(out, t.work(m, overview))
	}
	return out
}

// liveSlim is a live room (Bilibili room / YouTube stream) as the model sees it.
func (t *turnTools) liveSlim(l raw, site string) raw {
	out := raw{"site": site, "live": truthy(l["live"]), "roomId": l["roomId"]}
	if truthy(l["live"]) {
		v := raw{"site": site, "live": true}
		for k, x := range l {
			v[k] = x
		}
		v["site"], v["live"] = site, true
		out["card"] = t.card(buildVideo(v))
	}
	set(out, "title", cut(l["title"], 60))
	set(out, "uname", l["uname"])
	set(out, "area", l["area"])
	if l["online"] != nil {
		out["online"] = l["online"]
	}
	set(out, "since", l["since"])
	return out
}

// localTime is the prompt's clock (zone), so 昨天 / 今晚 line up.
func localTime(iso string) string {
	tm, err := time.Parse(time.RFC3339Nano, iso)
	if err != nil {
		return iso
	}
	return tm.In(zone()).Format("2006/01/02 15:04")
}

func (t *turnTools) embyItem(i raw) raw {
	out := raw{"card": t.card(buildEmby(i)), "embyId": i["id"], "name": i["name"], "type": i["type"]}
	if i["year"] != nil {
		out["year"] = i["year"]
	}
	if truthy(i["series"]) {
		out["series"], out["season"], out["episode"] = i["series"], i["season"], i["episode"]
	}
	if truthy(i["tmdbid"]) {
		if n := num(i["tmdbid"]); n != 0 {
			out["tmdbid"] = n
		} else {
			out["tmdbid"] = i["tmdbid"]
		}
	}
	if a := str(i["added"]); a != "" {
		out["added"] = a[:min(10, len(a))]
	}
	if p := str(i["played"]); p != "" {
		out["played"] = localTime(p)
	}
	set(out, "plays", i["plays"])
	if i["progress"] != nil {
		out["progress"] = i["progress"]
	}
	if f, ok := i["finished"].(bool); ok && !f {
		out["finished"] = false
	}
	return out
}

func (t *turnTools) embyItems(v any) []raw {
	out := []raw{}
	for _, i := range objs(v) {
		out = append(out, t.embyItem(i))
	}
	return out
}

// resourceList is a search answer as the model sees it. Each resource gets a ref (r1, r2…) the model passes to
// ingest_resource; a resource already listed in this chat keeps its ref across find_resources / more_resources.
func (t *turnTools) resourceList(r raw) raw {
	c := t.chat
	c.mu.Lock()
	byMagnet := map[string]string{}
	for ref, x := range c.Refs {
		byMagnet[x.Magnet] = ref
	}
	list := []raw{}
	for _, x := range objs(r["results"]) {
		if len(list) >= 30 {
			break
		}
		magnet := str(x["magnet"])
		ref, ok := byMagnet[magnet]
		if !ok {
			ref = fmt.Sprintf("r%d", len(c.Refs)+1)
			season := x["season"]
			if season == nil {
				season = r["season"]
			}
			c.Refs[ref] = &Resource{Title: str(x["title"]), Magnet: magnet, Size: x["size"], Seeders: x["seeders"], Source: x["source"], Kind: str(x["kind"]), Media: r["media"], Season: season}
			byMagnet[magnet] = ref
		}
		row := raw{"ref": ref, "title": cut(x["title"], 120), "sizeGB": round1(num(x["size"]) / 1e9), "seeders": x["seeders"], "source": first(x["indexer"], x["source"])}
		for _, k := range []string{"res", "codec", "group", "se", "excluded"} {
			set(row, k, x[k])
		}
		if x["score"] != nil {
			row["score"] = x["score"]
		}
		list = append(list, row)
	}
	c.mu.Unlock()
	var sources []string
	for _, tk := range objs(r["tasks"]) {
		if len(sources) >= 30 {
			break
		}
		sources = append(sources, str(tk["name"])+":"+str(tk["state"]))
	}
	out := raw{"job": r["job"], "busy": truthy(r["busy"]), "more": truthy(r["more"]), "total": len(arr(r["results"])), "elapsed": r["elapsed"],
		"media": r["media"], "season": r["season"], "library": r["library"], "sources": sources, "results": list}
	set(out, "notice", r["notice"])
	set(out, "error", r["error"])
	return out
}

func slice(v any, n int) []any {
	l := arr(v)
	return l[:min(n, len(l))]
}

func sites(site string) []string {
	if site != "" && site != "both" {
		return []string{site}
	}
	return []string{"bilibili", "youtube"}
}

// parallel runs fn for each site at once and keeps the order.
func parallel(list []string, fn func(site string) any) []any {
	out := make([]any, len(list))
	var wg sync.WaitGroup
	for i, s := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[i] = fn(s)
		}()
	}
	wg.Wait()
	return out
}

func normName(s string) string {
	s = strings.ToLower(norm.NFKC.String(s))
	return strings.Map(func(r rune) rune {
		if r == ' ' || r == '\t' || r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, s)
}

var punctRe = regexp.MustCompile(`[\s\p{P}\p{S}]+`)

func normTitle(s string) string {
	return punctRe.ReplaceAllString(strings.ToLower(norm.NFKC.String(s)), "")
}

func clock(n float64) string {
	x := int(n)
	return fmt.Sprintf("%d:%02d:%02d", x/3600, x%3600/60, x%60)
}

// ---------- the registry ----------

// args is a tool call's input (decoded JSON).
type args map[string]any

func (a args) s(k string) string  { return str(a[k]) }
func (a args) n(k string) float64 { return num(a[k]) }
func (a args) has(k string) bool  { return a[k] != nil }
func (a args) or(k string, def any) any {
	if a[k] != nil {
		return a[k]
	}
	return def
}

type tool struct {
	name   string
	tier   string // read | write | memory
	adult  bool   // only when 隐藏内容 is on
	desc   string
	schema P
	label  func(a args) string
	run    func(ctx context.Context, t *turnTools, a args) (any, error)
}

var typeEnum = P{"type": "string", "enum": []string{"movie", "tv"}}
var embyID = P{"type": "string", "pattern": `^\w+$`}
var siteEnum = P{"type": "string", "enum": []string{"bilibili", "youtube", "both"}}
var providerEnum = P{"type": "string", "enum": []string{"javdb", "jable", "hanime", "emby-av"}}

func intRange(lo, hi int) P { return P{"type": "integer", "minimum": lo, "maximum": hi} }

var posInt = P{"type": "integer", "minimum": 1}

func strMax(n int) P { return P{"type": "string", "maxLength": n} }

var nonEmpty = P{"type": "string", "minLength": 1}

// apiBlocked: not for the assistant — server settings and secrets, its own chats, logs, binary streams, and the Go
// server's sign-in, invites and Emby user / server administration (web UI only).
// /v1/hentai/import replaces the 里番 state wholesale (the one-time migration's route).
var apiBlocked = regexp.MustCompile(`^/v1/(ai|emby/account|javdb/session|logs|events|img|stream|subs/file|config|auth|invites|embyadmin|remux|hentai/import)(/|$)`)

// settingWrite: changes the selection policy (or resets it), a work's stored override, or a task's ingest
// parameters — only after the owner agreed (confirmed=true).
var settingWrite = regexp.MustCompile(`^/v1/(policy|overrides|pipeline/[^/]+/meta)$`)

// subsInstallRe: a subtitle install; its "url:" source would make the server fetch any address the model was
// given (a page's injected text included), so the assistant installs only found or library files.
var subsInstallRe = regexp.MustCompile(`^/v1/emby/item/\w+/subtitles/install$`)

func urlSubtitle(source any) error {
	if strings.HasPrefix(strings.TrimSpace(str(source)), "url:") {
		return tErr("助手不能用 url: 链接装字幕：用 subtitles 的 search / files 找到的字幕，或主人在 App 里装")
	}
	return nil
}

var adultPath = regexp.MustCompile(`^/v1/(catalog|av)(/|$)`)
var destructiveRe = regexp.MustCompile(`/(delete|cancel|remove)$`)
var embyDeleteRe = regexp.MustCompile(`^/v1/emby/item/\w+/delete$`)

var tools []tool

func toolByName(name string) *tool {
	for i := range tools {
		if tools[i].name == name {
			return &tools[i]
		}
	}
	return nil
}

// labelOf is a step's label. At a tool's start its input hasn't streamed yet: parts built from missing fields
// ("搜索「」", "查看作品 ") are dropped, so it reads "搜索" until the input arrives.
func labelOf(name string, input json.RawMessage) string {
	d := toolByName(name)
	if d == nil {
		return name
	}
	var a args
	json.Unmarshal(input, &a)
	if a == nil {
		a = args{}
	}
	s := strings.ReplaceAll(d.label(a), "「」", "")
	s = strings.TrimSpace(strings.Join(strings.Fields(s), " "))
	if s == "" {
		return name
	}
	return s
}

// mcpTools are this turn's tools for its MCP endpoint (names reach the model as mcp__mediahub__<name>).
func (t *turnTools) mcpTools() []mcp.Tool {
	var out []mcp.Tool
	for i := range tools {
		d := &tools[i]
		if d.adult && !t.adult {
			continue
		}
		out = append(out, mcp.Tool{Name: d.name, Description: d.desc, InputSchema: d.schema,
			Handler: func(ctx context.Context, in json.RawMessage) (string, bool) { return t.runTool(ctx, d, in) }})
	}
	return out
}

func (t *turnTools) runTool(ctx context.Context, d *tool, in json.RawMessage) (string, bool) {
	var a args
	if err := json.Unmarshal(in, &a); err != nil || a == nil {
		return "参数不对：不是 JSON 对象", true
	}
	if problems := validate(d.schema, map[string]any(a), ""); len(problems) > 0 {
		return "参数不对：" + strings.Join(problems, "; "), true
	}
	v, err := d.run(ctx, t, a)
	if err != nil {
		return err.Error(), true
	}
	return truncate(mustJSON(v)), false
}

func mustJSON(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.Encode(v)
	return strings.TrimRight(b.String(), "\n")
}

func truncate(s string) string {
	if r := []rune(s); len(r) > 12000 {
		return string(r[:12000]) + "…（已截断）"
	}
	return s
}

func init() {
	tools = []tool{
		{name: "search_media", tier: "read",
			desc:   "按一个片名/人名搜索影视（TMDb），返回候选作品（type、tmdbid、年份、评分、简介、是否已入库 inLibrary）和人物（personId）。用于不确定是哪部、要看候选时；已知一串片名用 lookup_titles 一次查完。模糊描述先 WebSearch 找到片名。",
			schema: obj_(P{"query": with(nonEmpty, "description", "片名或人名"), "page": intRange(1, 5)}, "query"),
			label:  func(a args) string { return "搜索「" + a.s("query") + "」" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/media/search"+qs("q", a["query"], "page", a["page"]))
				if err != nil {
					return nil, err
				}
				people := []raw{}
				for _, p := range objs(r["people"]) {
					if len(people) >= 5 {
						break
					}
					row := raw{"card": t.card(buildPerson(p)), "personId": p["id"], "name": p["name"]}
					set(row, "dept", p["dept"])
					people = append(people, row)
				}
				return raw{"works": t.works(r["items"], 15, 90), "people": people}, nil
			}},
		{name: "lookup_titles", tier: "read",
			desc: "批量把一组片名（可带年份、类型）对上 TMDb 作品，一次返回每部的 tmdbid、海报、评分和是否已入库（inLibrary）。列推荐清单、核对一批片子『库里有没有』时用它，一次最多 20 部；不要逐部调用 search_media 或 library_search。",
			schema: obj_(P{"items": P{"type": "array", "minItems": 1, "maxItems": 20,
				"items": obj_(P{"title": nonEmpty, "year": P{"type": "string"}, "type": typeEnum}, "title")}}, "items"),
			label: func(a args) string { return fmt.Sprintf("批量查 %s 部", lenStr(a["items"])) },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				var items []raw
				for _, i := range objs(a["items"]) {
					items = append(items, raw{"title": i["title"], "year": str(i["year"]), "type": i["type"]})
				}
				r, err := t.send(ctx, "POST", "/v1/media/lookup", raw{"items": items})
				if err != nil {
					return nil, err
				}
				out := []raw{}
				for _, m := range objs(r["items"]) {
					if !truthy(m["tmdbid"]) {
						out = append(out, raw{"query": m["query"], "notFound": true})
						continue
					}
					w := t.work(m, 0)
					w["query"] = m["query"]
					out = append(out, w)
				}
				return out, nil
			}},
		{name: "douban_related", tier: "read",
			desc:   "豆瓣『喜欢这部的人也喜欢』：给豆瓣条目 id（从 WebSearch 搜『片名 豆瓣』的 movie.douban.com/subject/<id> 链接里拿），返回相似作品，已对上 TMDb（tmdbid、海报、豆瓣评分、是否已入库）。主人提到豆瓣、或想要华语口碑向推荐时优先用。",
			schema: obj_(P{"doubanId": P{"type": "string", "pattern": `^\d{4,10}$`}, "type": typeEnum}, "doubanId", "type"),
			label:  func(a args) string { return "读豆瓣相似推荐" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/douban/related"+qs("id", a["doubanId"], "type", a["type"]))
				if err != nil {
					return nil, err
				}
				out := []raw{}
				for _, m := range objs(r["items"]) {
					w := t.work(m, 40)
					set(w, "douban", m["doubanRating"])
					out = append(out, w)
				}
				return out, nil
			}},
		{name: "media_detail", tier: "read",
			desc:   "一部作品的详情：简介、类型、演职员、季集、库里已有哪些集、是否已订阅、关键词/公司/电视网 id（可用于 tmdb_discover）。",
			schema: obj_(P{"type": typeEnum, "tmdbid": posInt}, "type", "tmdbid"),
			label:  func(a args) string { return "查看作品 " + a.s("tmdbid") },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, fmt.Sprintf("/v1/media/%s/%d", a.s("type"), int64(a.n("tmdbid"))))
				if err != nil {
					return nil, err
				}
				m := obj(r["media"])
				if m == nil {
					m = raw{}
				}
				out := t.work(m, 400)
				genreIDs := []string{}
				for _, g := range objs(m["genreList"]) {
					genreIDs = append(genreIDs, str(g["id"])+":"+str(g["name"]))
				}
				people := []raw{}
				for _, p := range objs(m["people"]) {
					if len(people) >= 12 {
						break
					}
					row := raw{"card": t.card(buildPerson(p)), "personId": p["id"], "name": p["name"]}
					set(row, "role", p["role"])
					people = append(people, row)
				}
				seasons := []raw{}
				for _, s := range objs(r["seasons"]) {
					have := s["have"]
					if have == nil && s["library"] != nil {
						have = float64(len(arr(s["library"])))
					}
					seasons = append(seasons, raw{"season": s["season"], "name": s["name"], "episodes": first(s["episodes"], s["episode_count"]), "have": have, "air": first(s["air"], s["air_date"])})
				}
				lib := raw{"inLibrary": false}
				if l := obj(r["library"]); l != nil || truthy(r["library"]) {
					lib = raw{"inLibrary": true}
					if h, ok := l["have"]; ok {
						lib["have"] = h
					}
				}
				for k, v := range (raw{"genres": m["genres"], "genreIds": genreIDs, "networks": m["networks"], "companies": m["companies"], "date": m["date"],
					"status": m["status"], "runtime": m["runtime"], "seasonsCount": m["seasons"], "episodesCount": m["episodes"], "country": m["country"],
					"tagline": m["tagline"], "people": people, "seasons": seasons, "library": lib, "subscription": first(r["subscription"], r["subscriptions"])}) {
					out[k] = v
				}
				return out, nil
			}},
		{name: "related_media", tier: "read",
			desc:   "与某部作品相关：TMDb 推荐、所属系列（合集）、关键词。适合『类似的片』推荐。",
			schema: obj_(P{"type": typeEnum, "tmdbid": posInt}, "type", "tmdbid"),
			label:  func(a args) string { return "找相关作品" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, fmt.Sprintf("/v1/media/%s/%d/related", a.s("type"), int64(a.n("tmdbid"))))
				if err != nil {
					return nil, err
				}
				var coll any
				if c := obj(r["collection"]); c != nil {
					coll = raw{"name": c["name"], "parts": t.works(c["parts"], 1000, 0)}
				}
				return raw{"recommendations": t.works(r["recommendations"], 15, 60), "collection": coll, "keywords": slice(r["keywords"], 15)}, nil
			}},
		{name: "discover", tier: "read",
			desc:   "发现页榜单。不带 section 返回所有榜单（id、标题，例如 TMDb 热门、豆瓣 Top250、豆瓣热门剧集、正在热映、Bangumi 新番）；带 section 返回该榜单的作品。",
			schema: obj_(P{"section": P{"type": "string"}, "page": intRange(1, 10)}),
			label: func(a args) string {
				if a.s("section") != "" {
					return "读榜单 " + a.s("section")
				}
				return "列出发现榜单"
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				if a.s("section") == "" {
					r, err := t.get(ctx, "/v1/discover")
					return r["sections"], err
				}
				r, err := t.get(ctx, "/v1/discover/"+url.PathEscape(a.s("section"))+qs("page", a["page"]))
				if err != nil {
					return nil, err
				}
				return raw{"title": r["title"], "items": t.works(r["items"], 30, 50)}, nil
			}},
		{name: "tmdb_discover", tier: "read",
			desc: "按条件发现 TMDb 作品：类型 id（genres，逗号分隔）、电视网 id、公司 id、关键词 id（这些 id 从 media_detail / related_media 拿），排序。用于『某公司/某电视网/某类型/某关键词的片』。",
			schema: obj_(P{"type": typeEnum, "genres": P{"type": "string"}, "networks": P{"type": "string"}, "companies": P{"type": "string"}, "keywords": P{"type": "string"},
				"sort": P{"type": "string", "enum": []string{"popularity.desc", "vote_average.desc", "primary_release_date.desc", "first_air_date.desc"}}, "page": intRange(1, 10)}, "type"),
			label: func(a args) string { return "按条件发现作品" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/tmdb/discover"+qs("type", a["type"], "with_genres", a["genres"], "with_networks", a["networks"], "with_companies", a["companies"],
					"with_keywords", a["keywords"], "sort_by", a["sort"], "page", a["page"]))
				if err != nil {
					return nil, err
				}
				return t.works(r["items"], 25, 50), nil
			}},
		{name: "person_works", tier: "read",
			desc:   "某个演员/导演：资料（生日、出生地、别名、简介）和作品年表（新的在前，带角色、是否已入库）。personId 来自 search_media 或 media_detail。介绍一个人、找他演过什么时用。",
			schema: obj_(P{"personId": posInt}, "personId"),
			label:  func(a args) string { return "读人物资料和作品" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, fmt.Sprintf("/v1/tmdb/person/%d", int64(a.n("personId"))))
				if err != nil {
					return nil, err
				}
				pc := raw{}
				for k, v := range r {
					pc[k] = v
				}
				pc["id"] = a["personId"]
				person := raw{"card": t.card(buildPerson(pc)), "name": r["name"]}
				if len(arr(r["aka"])) > 0 {
					person["aka"] = r["aka"]
				}
				for _, k := range []string{"dept", "birthday", "deathday", "place"} {
					set(person, k, r[k])
				}
				set(person, "bio", cut(r["bio"], 700))
				works := []raw{}
				for _, w := range objs(r["works"]) {
					if len(works) >= 40 {
						break
					}
					if !truthy(w["minor"]) {
						works = append(works, t.work(w, 0))
					}
				}
				return raw{"person": person, "works": works}, nil
			}},
		{name: "library_search", tier: "read",
			desc:   "在 Emby 媒体库里按名字找条目（返回 embyId、类型、年份、tmdbid），用于要 embyId（刷新条目）或库里有、TMDb 对不上的片。判断有没有入库不需要它：search_media / lookup_titles / douban_related 的 inLibrary 已经给出。",
			schema: obj_(P{"query": nonEmpty, "limit": intRange(1, 40)}, "query"),
			label:  func(a args) string { return "在媒体库找「" + a.s("query") + "」" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/emby/items"+qs("q", a["query"], "limit", a.or("limit", 20.0), "noAdult", t.noAdult()))
				if err != nil {
					return nil, err
				}
				return t.embyItems(r["items"]), nil
			}},
		{name: "cast_to_tv", tier: "write",
			desc:   "把媒体库（Emby）里的一部电影或某一集投到电视（DLNA，由手机 App 在本地网络里投）。给 embyId（电影或某一集），或给 title（剧名/片名）+ 剧集的 season、episode。默认投到上次用过的电视，tv 可指定电视名字（模糊匹配）；resume=true（默认）从上次看到的位置接着放，false 从头。先确认库里有（没入库的不能投）；『下一集 / 接着看』先用 watch_history kind=resume 找到那一集。返回投到了哪台电视，失败时有原因和找到的电视列表。",
			schema: obj_(P{"embyId": embyID, "title": strMax(200), "season": intRange(0, 100), "episode": intRange(0, 5000), "tv": strMax(100), "resume": P{"type": "boolean"}}),
			label: func(a args) string {
				s := "投屏"
				if a.s("title") != "" {
					s += "「" + a.s("title") + "」"
				}
				if a.has("season") && a.has("episode") {
					s += fmt.Sprintf(" S%sE%s", a.s("season"), a.s("episode"))
				}
				return s
			},
			run: runCast},
		{name: "tv_control", tier: "write",
			desc: "控制正在 DLNA 投屏的电视（由手机 App 在本地网络里操作，默认上次投屏用的电视，tv 可指定名字）：status 看现在放什么、播到哪、音量；play / pause / stop；seek 跳到 seconds 秒（绝对位置）；forward / back 快进 / 快退 seconds 秒（默认 30）；volume 设音量 level（0–100），volume_up / volume_down 调 step（默认 5）。每次都返回操作后的状态（state、position、duration、title、volume）。『快进 5 分钟』= forward 300；『跳到 1 小时 20 分』= seek 4800。换片 / 换集用 cast_to_tv。",
			schema: obj_(P{"action": P{"type": "string", "enum": []string{"status", "play", "pause", "stop", "seek", "forward", "back", "volume", "volume_up", "volume_down"}},
				"seconds": P{"type": "number", "minimum": 0, "maximum": 86400}, "level": intRange(0, 100), "step": intRange(1, 50), "tv": strMax(100)}, "action"),
			label: func(a args) string {
				if l, ok := map[string]string{"status": "看电视在放什么", "play": "电视继续播放", "pause": "电视暂停", "stop": "电视停止播放", "seek": "电视跳转进度", "forward": "电视快进",
					"back": "电视快退", "volume": "调电视音量", "volume_up": "电视音量调大", "volume_down": "电视音量调小"}[a.s("action")]; ok {
					return l
				}
				return "控制电视"
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				if a.s("action") == "seek" && !a.has("seconds") {
					return nil, tErr("seek 要给 seconds（跳到第几秒）")
				}
				if a.s("action") == "volume" && !a.has("level") {
					return nil, tErr("volume 要给 level（0–100）")
				}
				r := t.svc.phone(ctx, t.run, "tv", map[string]any{"action": a["action"], "seconds": a["seconds"], "level": a["level"], "step": a["step"], "tv": a["tv"]})
				if pos, ok := r["position"].(float64); ok {
					dur := "?"
					if d, ok := r["duration"].(float64); ok && d != 0 {
						dur = clock(d)
					}
					r["at"] = clock(pos) + " / " + dur
				}
				return r, nil
			}},
		{name: "subtitles", tier: "write",
			desc: "字幕：查、读、装。按台词/剧情找片段的位置（『跳到直升机撒钱那段』）：search 找这部的字幕（结果已按合适程度排好：对得上集数 match=episode、时长 match=duration 的在前）→ 直接拿文件的 source（射手网的字幕包 pack=true 要先 files 列出里面的文件，挑对应 SxxExx 的）→ read 带 q（台词里可能出现的词，空格分隔多个，任一命中；多试几组同义词）拿到时间 → tv_control seek 跳过去。action：list（embyId）条目已有的字幕：内封轨（只能列，读不了）和外挂文件（path）；search（embyId 或 q=片名，可加 season/episode）同时搜多个在线字幕源：迅雷（直接是字幕文件，带语言和时长）、射手网（字幕包）、sub_share（开源动画字幕库）；files（source=assrt:<id>）字幕包里的文件，每个 source=assrt:<id>/<n>；read（path = list 的文件路径或在线文件的 source）读台词和时间：给 q 返回命中行和前后各一句，不给 q 从 from 秒读 limit 行；install（embyId + source）装上：target=library 写在 strm 旁边 Emby 直接认（默认），115 写在网盘视频旁边；ASS 默认按音轨校准时间轴（要几分钟）。读在线字幕不用先装。",
			schema: obj_(P{"action": P{"type": "string", "enum": []string{"list", "search", "files", "read", "install"}}, "embyId": embyID, "q": strMax(200),
				"source": strMax(2000), "path": strMax(2000), "from": P{"type": "number", "minimum": 0}, "limit": intRange(1, 200),
				"target": P{"type": "string", "enum": []string{"library", "115"}}, "lang": P{"type": "string", "pattern": `^[a-z]{2,6}$`}, "align": P{"type": "boolean"}}, "action"),
			label: func(a args) string {
				if a.s("action") == "read" && a.s("q") != "" {
					return "在字幕里找「" + a.s("q") + "」"
				}
				return map[string]string{"list": "看有哪些字幕", "search": "在线找字幕", "files": "看字幕包里的文件", "read": "读字幕台词", "install": "安装字幕"}[a.s("action")]
			},
			run: runSubtitles},
		{name: "app_api", tier: "write",
			desc: "调用影库服务端自己的 API（App 能做的事都在这里：Emby 条目全部元数据和文件（strm 指向、码率、音轨字幕轨）、入库任务的查看重试换源取消、115 离线和网盘、qBittorrent、统计、健康检查和修复、订阅、黑名单、索引器……）。路径只能用 read_knowledge topic=api 清单里的（没读过先读），不要猜。GET 随便读；POST/PUT/DELETE 只在主人要求时做。删除、取消、移除类操作（会删文件或丢任务）必须先跟主人说清楚影响、得到明确同意后，带 confirmed=true 再调；改选片策略（/v1/policy）、分季覆盖（/v1/overrides）、任务入库参数（/v1/pipeline/<hash>/meta）也一样；Emby 删除先 dryRun 看计划。method + path（以 /v1/ 开头，可带 ?查询参数）+ body。",
			schema: obj_(P{"method": P{"type": "string", "enum": []string{"GET", "POST", "PUT", "DELETE"}}, "path": P{"type": "string", "pattern": `^/v1/[^\s#]*$`, "maxLength": 600},
				"body": P{"type": "object"}, "confirmed": P{"type": "boolean"}}, "method", "path"),
			label: func(a args) string {
				p := strings.SplitN(a.s("path"), "?", 2)[0]
				if a.s("method") == "GET" {
					return "读取 " + p
				}
				return "执行 " + a.s("method") + " " + p
			},
			run: runAppAPI},
		{name: "library_latest", tier: "read",
			desc:   "Emby 最近入库的电影和剧集。",
			schema: obj_(P{"limit": intRange(1, 50)}),
			label:  func(a args) string { return "看最近入库" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/emby/latest"+qs("limit", a.or("limit", 20.0)))
				if err != nil {
					return nil, err
				}
				return t.embyItems(r["items"]), nil
			}},
		{name: "watch_history", tier: "read",
			desc:   "主人在 Emby 的观看记录，按最后播放时间倒序：recent（默认，看完的和看了一部分的都有，带 played 日期、finished、进度 %）、played（只看完的）、resume（只看到一半的，『接着看』）。只记录在这台 Emby 上的播放；在别的播放器看的不会有。",
			schema: obj_(P{"kind": P{"type": "string", "enum": []string{"recent", "played", "resume"}}, "limit": intRange(1, 60)}),
			label: func(a args) string {
				if a.s("kind") == "resume" {
					return "看在看的"
				}
				return "读观看记录"
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				var adult any
				if t.adult {
					adult = 1.0
				}
				r, err := t.get(ctx, "/v1/emby/played"+qs("kind", a.or("kind", "recent"), "limit", a.or("limit", 30.0), "adult", adult))
				if err != nil {
					return nil, err
				}
				return t.embyItems(r["items"]), nil
			}},
		{name: "tasks", tier: "read",
			desc:   "入库任务（下载/115 离线/生成 strm/刮削）及状态、进度、卡在哪一步。",
			schema: obj_(P{"limit": intRange(1, 60)}),
			label:  func(a args) string { return "查看入库任务" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/pipeline"+qs("limit", a.or("limit", 20.0)))
				if err != nil {
					return nil, err
				}
				list := r["tasks"]
				if list == nil {
					list = r["items"]
				}
				out := []raw{}
				for _, tk := range objs(list) {
					row := raw{"card": t.card(buildTask(tk)), "hash": tk["hash"], "title": first(tk["title"], tk["name"]), "name": cut(tk["name"], 80), "status": tk["status"],
						"stage": tk["stage"], "percent": tk["percent"], "category": tk["category"]}
					if ad := num(tk["added"]); ad != 0 {
						row["added"] = time.Unix(int64(ad), 0).UTC().Format("2006-01-02T15:04")
					}
					for _, st := range objs(tk["steps"]) {
						if str(st["state"]) == "active" {
							set(row, "last", cut(st["last"], 100))
							break
						}
					}
					set(row, "failed", tk["failed"])
					out = append(out, row)
				}
				return out, nil
			}},
		{name: "subscriptions", tier: "read",
			desc:   "订阅列表（追更中的剧/想看的电影）：状态、缺几集、谁建的（by：用户名或自动订阅）、最近一次搜索/更新时间。『这部怎么来的』先看它和 GET /v1/subscriptions/{id}、/v1/history。",
			schema: obj_(P{}),
			label:  func(a args) string { return "查看订阅" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/subscriptions")
				if err != nil {
					return nil, err
				}
				out := []raw{}
				for _, s := range objs(r["items"]) {
					row := raw{"card": t.card(buildSub(s))}
					for _, k := range []string{"id", "title", "year", "type", "tmdbid", "season", "state", "total", "lack"} {
						row[k] = s[k]
					}
					set(row, "by", s["by"])
					set(row, "lastUpdate", s["lastUpdate"])
					out = append(out, row)
				}
				return out, nil
			}},
		{name: "health", tier: "read",
			desc:   "系统健康检查结果（需要处理的问题）和服务连通状态。只读。",
			schema: obj_(P{}),
			label:  func(a args) string { return "看健康检查" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/health")
				if err != nil {
					return nil, err
				}
				checks := []raw{}
				for _, f := range objs(r["checks"]) {
					if len(checks) >= 30 {
						break
					}
					checks = append(checks, raw{"key": f["key"], "title": f["title"], "severity": f["severity"], "count": f["count"], "hint": cut(f["hint"], 80)})
				}
				return raw{"at": r["at"], "total": r["total"], "checks": checks, "errors": r["errors"]}, nil
			}},
		{name: "find_resources", tier: "read",
			desc: "搜索可下载的资源，给出按评分排好的资源列表（ref、标题、大小、做种、分辨率、编码、字幕组、季集、评分、被排除的原因、来自哪个索引）。不给 sources = 智能搜索（作品的多个关键词 × 所有启用的索引，按作品对上 TMDb，要 tmdbid+type(+season)）；给 sources（list_sources 里的 id，如 nyaa、mikan、prowlarr:3）= 只搜这些源，配合 keywords 给 1-4 个关键词（中文名、英文名、罗马音、别名）。各来源并发搜，等全部返回或 budget 秒（默认 40）就给结果；busy=true 表示还有来源没回来、more=true 表示还能翻页，都可以用 more_resources 接着要。入库时把 ref 交给 ingest_resource。",
			schema: obj_(P{"tmdbid": posInt, "type": typeEnum, "season": P{"type": "integer", "minimum": 0}, "keyword": strMax(200),
				"keywords": P{"type": "array", "maxItems": 4, "items": P{"type": "string", "minLength": 1, "maxLength": 200}},
				"sources":  P{"type": "array", "maxItems": 20, "items": strMax(40)}, "budget": P{"type": "number", "minimum": 5, "maximum": 90}}),
			label: func(a args) string {
				s := "搜资源"
				if k := first(a["keyword"], firstOf(a["keywords"])); k != nil {
					s += "「" + str(k) + "」"
				}
				if n := len(arr(a["sources"])); n > 0 {
					s += fmt.Sprintf("（%d 个源）", n)
				}
				return s
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				if !a.has("tmdbid") && a.s("keyword") == "" && len(arr(a["keywords"])) == 0 {
					return nil, tErr("需要 tmdbid 或 keyword / keywords")
				}
				r, err := t.send(ctx, "POST", "/v1/search", raw{"tmdbid": a["tmdbid"], "type": a.or("type", "tv"), "season": a["season"], "keyword": a["keyword"],
					"keywords": a["keywords"], "sources": a["sources"], "budget": a.or("budget", 40.0)})
				if err != nil {
					return nil, err
				}
				if ok, has := r["ok"].(bool); has && !ok {
					return nil, &toolError{str(first(r["error"], "搜索失败"))}
				}
				return t.resourceList(r), nil
			}},
		{name: "more_resources", tier: "read",
			desc:   "接着 find_resources 的一次搜索（给它返回的 job）：next=false 等还没回来的来源（busy=true 时用）；next=true 给还能翻页的来源取下一页（more=true 时用）。返回合并后重新排好的完整列表，已经给过的资源 ref 不变。budget 秒内没回来的先返回。",
			schema: obj_(P{"job": P{"type": "string", "minLength": 1, "maxLength": 80}, "next": P{"type": "boolean"}, "budget": P{"type": "number", "minimum": 5, "maximum": 90}}, "job"),
			label: func(a args) string {
				if a["next"] == true {
					return "取下一页资源"
				}
				return "等剩下的来源"
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.send(ctx, "POST", "/v1/search/continue", raw{"job": a["job"], "next": a["next"] == true, "budget": a.or("budget", 40.0)})
				if err != nil {
					return nil, err
				}
				if ok, has := r["ok"].(bool); has && !ok {
					return nil, &toolError{str(first(r["error"], "搜索已过期，请重新 find_resources"))}
				}
				return t.resourceList(r), nil
			}},
		{name: "community_reviews", tier: "read",
			desc: "大家怎么评价一部作品（不只看分数）。豆瓣：星级分布、看过/在看/想看人数、热门短评（每条带评论者给的星级和有用数）、最有用的长评摘要——按 title + year + type 找（剧集可给 season，豆瓣每季单独一个条目），或直接给 doubanId。TMDb：用户影评（多为英文，带 10 分制评分），需要 tmdbid。能给的都给，两边并行；比较几部时并行调用。推荐前用它确认口碑、适合什么人、有什么争议；引用评论是观众原话，别改写成事实，英文影评用中文概括。",
			schema: obj_(P{"title": strMax(200), "year": strMax(8), "type": typeEnum, "season": intRange(1, 50), "tmdbid": posInt,
				"doubanId": P{"type": "string", "pattern": `^\d{4,10}$`}, "limit": intRange(3, 20)}),
			label: func(a args) string {
				return "看「" + str(first(a["title"], a["doubanId"], a["tmdbid"])) + "」的口碑"
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/reviews"+qs("title", a["title"], "year", a["year"], "type", a["type"], "season", a["season"], "tmdbid", a["tmdbid"], "doubanId", a["doubanId"]))
				if err != nil {
					return nil, err
				}
				if d := obj(r["douban"]); d != nil {
					d["comments"] = slice(d["comments"], int(num(a.or("limit", 12.0))))
				}
				return r, nil
			}},
		{name: "video_search", tier: "read",
			desc: "搜 B 站 / YouTube 视频（解说、影评、剪辑、预告、访谈、教程等 UGC）。site = bilibili | youtube | both（默认 both，两边并行）；sort = relevance | latest | views；filter 按时长或时间筛（short 短视频 | medium | long 长视频 | today | week | month，给了 filter 就不按 sort 排）。返回 site、id、标题、UP 主/频道、时长、播放量、发布时间。",
			schema: obj_(P{"query": P{"type": "string", "minLength": 1, "maxLength": 100}, "site": siteEnum, "sort": P{"type": "string", "enum": []string{"relevance", "latest", "views"}},
				"filter": P{"type": "string", "enum": []string{"short", "medium", "long", "today", "week", "month"}}, "limit": intRange(1, 20)}, "query"),
			label: func(a args) string { return "搜视频「" + a.s("query") + "」" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				list := sites(a.s("site"))
				n := perSite(a, list)
				var out []any
				for _, got := range parallel(list, func(site string) any {
					r, err := t.get(ctx, "/v1/ugc/search"+qs("site", site, "q", a["query"], "sort", a["sort"], "filter", a["filter"]))
					if err != nil {
						return []any{raw{"site": site, "error": err.Error()}}
					}
					var vids []any
					for _, v := range objs(r["items"]) {
						if len(vids) >= n {
							break
						}
						vids = append(vids, t.video(v, str(v["author"])))
					}
					return vids
				}) {
					out = append(out, got.([]any)...)
				}
				return orEmpty(out), nil
			}},
		{name: "list_sources", tier: "read",
			desc:   "所有资源搜索源：直连源（Nyaa、AnimeTosho、Mikan…）和 Prowlarr 索引器（id 形如 prowlarr:3），每个的语言、标签（动漫/影视/中文/外文…）、简介、是否启用。按来源搜索、或判断该开哪个索引前先看它。",
			schema: obj_(P{}),
			label:  func(a args) string { return "看资源搜索源" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/sources")
				if err != nil {
					return nil, err
				}
				out := []raw{}
				for _, x := range objs(r["sources"]) {
					if !t.adult && (str(x["kind"]) == "adult" || hasTag(x, "成人")) {
						continue
					}
					row := raw{"id": x["id"], "name": x["name"], "kind": x["kind"], "lang": x["lang"], "tags": x["tags"], "enabled": x["enabled"], "privacy": x["privacy"]}
					set(row, "note", cut(x["note"], 40))
					set(row, "desc", cut(x["desc"], 70))
					out = append(out, row)
				}
				return out, nil
			}},
		{name: "browse_indexers", tier: "read",
			desc: "Prowlarr 可添加的公开索引器目录（几百个）：按 query（名字/简介关键词）、lang（zh/en/ja/ru…）、tag（动漫/影视/中文…）筛选，返回 definition（添加用）、语言、标签、简介、是否已添加（addedId）。主人想加新索引、或现有源搜不到某类资源时用。",
			schema: obj_(P{"query": strMax(60), "lang": strMax(8), "tag": strMax(20),
				"addableOnly": P{"type": "boolean", "description": "只看公开、可直接添加的（默认 true；私有 PT 站需要账号，不能在这里加）"}, "limit": intRange(1, 40)}),
			label: func(a args) string {
				if a.s("query") != "" {
					return "查可添加的索引「" + a.s("query") + "」"
				}
				return "查可添加的索引"
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/prowlarr/catalog")
				if err != nil {
					return nil, err
				}
				q := strings.ToLower(a.s("query"))
				all := a["addableOnly"] == false
				var items []raw
				for _, x := range objs(r["items"]) {
					if !t.adult && hasTag(x, "成人") || !all && !truthy(x["addable"]) || a.s("lang") != "" && str(x["lang"]) != a.s("lang") || a.s("tag") != "" && !hasTag(x, a.s("tag")) {
						continue
					}
					if q != "" && !strings.Contains(strings.ToLower(str(x["name"])+" "+str(x["desc"])+" "+str(x["definition"])), q) {
						continue
					}
					items = append(items, x)
				}
				out := raw{"total": len(items)}
				if !all {
					out["note"] = "只列公开可添加的；addableOnly=false 看全部（含私有 PT）"
				}
				list := []raw{}
				for _, x := range items[:min(len(items), int(num(a.or("limit", 20.0))))] {
					row := raw{"name": x["name"], "definition": x["definition"], "lang": x["lang"], "tags": x["tags"], "privacy": x["privacy"], "addable": x["addable"], "desc": cut(x["desc"], 80)}
					if x["addedId"] != nil {
						row["addedId"] = x["addedId"]
					}
					list = append(list, row)
				}
				out["items"] = list
				return out, nil
			}},
		{name: "manage_indexer", tier: "write",
			desc:   "管理 Prowlarr 索引器：add（按 browse_indexers 的 definition 添加一个公开索引器）、enable / disable（按 list_sources 里的 prowlarr:<id> 启用或停用）。只在主人要求时做；不能删除索引器（删除在 App 设置 → 索引源）。改完后可以用 find_resources 指定这个源试搜。",
			schema: obj_(P{"action": P{"type": "string", "enum": []string{"add", "enable", "disable"}}, "definition": strMax(80), "id": P{"type": "string", "pattern": `^prowlarr:\d+$`}}, "action"),
			label: func(a args) string {
				switch a.s("action") {
				case "add":
					return "添加索引 " + a.s("definition")
				case "enable":
					return "启用索引 " + a.s("id")
				}
				return "停用索引 " + a.s("id")
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				if a.s("action") == "add" {
					if a.s("definition") == "" {
						return nil, tErr("add 需要 definition（来自 browse_indexers）")
					}
					return t.send(ctx, "POST", "/v1/prowlarr", raw{"action": "add", "definition": a["definition"]})
				}
				if a.s("id") == "" {
					return nil, tErr("enable / disable 需要 id（prowlarr:<数字>，来自 list_sources）")
				}
				return t.send(ctx, "POST", "/v1/prowlarr", raw{"action": "update", "id": num(strings.TrimPrefix(a.s("id"), "prowlarr:")), "enable": a.s("action") == "enable"})
			}},
		{name: "find_creators", tier: "read",
			desc:   "按名字找 UP 主 / YouTube 频道（可能有多个同名、子账号、粉丝号）：返回 id、名字、粉丝数、投稿数、签名；B 站还带直播间和是否正在直播。主人问『有没有某某的号』『某某在不在直播』或 creator_videos 选错账号时用。",
			schema: obj_(P{"name": P{"type": "string", "minLength": 1, "maxLength": 60}, "site": siteEnum}, "name"),
			label:  func(a args) string { return "找 UP 主「" + a.s("name") + "」" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				return parallel(sites(a.s("site")), func(site string) any {
					r, err := t.get(ctx, "/v1/ugc/creators"+qs("site", site, "q", a["name"]))
					if err != nil {
						return raw{"site": site, "error": err.Error()}
					}
					who := objs(r["items"])
					live := raw{}
					if site == "bilibili" && len(who) > 0 {
						var ids []string
						for _, w := range who[:min(8, len(who))] {
							ids = append(ids, str(w["id"]))
						}
						if lr, err := t.get(ctx, "/v1/ugc/live"+qs("uids", strings.Join(ids, ","))); err == nil {
							live = obj(lr["status"])
						} else {
							log().Info("ai tool: live status failed", "err", err)
						}
					}
					accounts := []raw{}
					for _, w := range who {
						row := raw{"card": t.card(buildCreator(w, site)), "id": w["id"], "name": w["name"]}
						for _, k := range []string{"followers", "videos"} {
							if w[k] != nil {
								row[k] = w[k]
							}
						}
						set(row, "sign", w["sign"])
						if l := obj(live[str(w["id"])]); l != nil {
							row["live"] = t.liveSlim(l, "bilibili")
						}
						accounts = append(accounts, row)
					}
					return raw{"site": site, "accounts": accounts}
				}), nil
			}},
		{name: "live_search", tier: "read",
			desc:   "搜正在直播的（主播名、游戏、赛事、话题，如『英雄联盟』『LPL』『vtuber』）：site = bilibili（B 站直播间）| youtube（YouTube 正在直播的视频）| both（默认，两边并行）。返回 site、roomId（B 站房间号 / YouTube 视频 id）、标题、主播、分区、在线人数，人多的在前。",
			schema: obj_(P{"query": P{"type": "string", "minLength": 1, "maxLength": 60}, "site": siteEnum, "limit": intRange(1, 20)}, "query"),
			label:  func(a args) string { return "搜直播「" + a.s("query") + "」" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				list := sites(a.s("site"))
				n := perSite(a, list)
				var out []any
				for _, got := range parallel(list, func(site string) any {
					r, err := t.get(ctx, "/v1/ugc/live"+qs("q", a["query"], "site", site))
					if err != nil {
						return []any{raw{"site": site, "error": err.Error()}}
					}
					var rows []any
					for _, l := range objs(r["items"]) {
						if len(rows) >= n {
							break
						}
						rows = append(rows, t.liveSlim(l, site))
					}
					return rows
				}) {
					out = append(out, got.([]any)...)
				}
				return orEmpty(out), nil
			}},
		{name: "video_content", tier: "read",
			desc: "一个 YouTube 视频的内容：action=comments 热门评论（作者、内容、点赞、回复数）；transcript 字幕（上传的或自动生成的，lang 默认 zh，没有就用视频自带的语言；给 q 按台词找位置，返回命中行的时间和前后句；不给 q 从 from 秒开始读 limit 行）——总结视频讲了什么、找『他什么时候说到 X』、看观众怎么评价时用。id = YouTube 视频 id（video_search / creator_videos 给的）。",
			schema: obj_(P{"action": P{"type": "string", "enum": []string{"comments", "transcript"}}, "id": P{"type": "string", "pattern": `^[\w-]{6,20}$`}, "q": strMax(200),
				"from": P{"type": "number", "minimum": 0}, "limit": intRange(1, 300), "lang": P{"type": "string", "pattern": `^[\w-]{2,10}$`}}, "action", "id"),
			label: func(a args) string {
				switch {
				case a.s("action") == "comments":
					return "看 YouTube 评论"
				case a.s("q") != "":
					return "在视频字幕里找「" + a.s("q") + "」"
				}
				return "读 YouTube 字幕"
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				if a.s("action") == "comments" {
					r, err := t.get(ctx, "/v1/ugc/comments"+qs("id", a["id"], "limit", a.or("limit", 30.0)))
					return r["items"], err
				}
				return t.get(ctx, "/v1/ugc/transcript"+qs("id", a["id"], "lang", a["lang"], "q", a["q"], "from", a["from"], "limit", a["limit"]))
			}},
		{name: "creator_videos", tier: "read",
			desc:   "某个 UP 主 / YouTube 频道 / 创作者（如『影视飓风』『老番茄』『MKBHD』）的账号和最新投稿：先按名字找账号（取名字最匹配、粉丝最多的），再拉它的最新视频，按时间倒序。site = bilibili | youtube | both（默认 both）。问『某某最近更新了什么』『看看某某的新视频』时用它，不要用 video_search 按关键词搜。B 站结果来自搜索、只有近期投稿；YouTube 是完整的最新列表。",
			schema: obj_(P{"name": P{"type": "string", "minLength": 1, "maxLength": 60}, "site": siteEnum, "limit": intRange(1, 20)}, "name"),
			label:  func(a args) string { return "看「" + a.s("name") + "」的最新视频" },
			run:    runCreatorVideos},
		{name: "catalog_list", tier: "read", adult: true,
			desc:   "成人目录（只在隐藏内容开启时可用）：provider = javdb | jable | hanime | emby-av；可按 sort、tag、q（关键词）、page 列出作品。",
			schema: obj_(P{"provider": providerEnum, "sort": P{"type": "string"}, "tag": P{"type": "string"}, "q": P{"type": "string"}, "page": intRange(1, 10)}, "provider"),
			label:  func(a args) string { return "看 " + a.s("provider") + " 目录" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				p := a.s("provider")
				r, err := t.get(ctx, "/v1/catalog/"+p+"/list"+qs("sort", a["sort"], "tag", a["tag"], "q", a["q"], "page", a["page"]))
				if err != nil {
					return nil, err
				}
				out := []raw{}
				for _, i := range objs(r["items"]) {
					if len(out) >= 30 {
						break
					}
					out = append(out, raw{"card": t.card(buildCatalog(p, i)), "id": i["id"], "title": cut(i["title"], 80), "date": i["date"], "rating": i["rating"], "tags": slice(i["tags"], 5)})
				}
				return out, nil
			}},
		{name: "catalog_item", tier: "read", adult: true,
			desc:   "成人目录里一部作品的详情（番号、演员、标签、简介、在线播放源）。",
			schema: obj_(P{"provider": providerEnum, "id": nonEmpty}, "provider", "id"),
			label:  func(a args) string { return "看成人作品详情" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				r, err := t.get(ctx, "/v1/catalog/"+a.s("provider")+"/item/"+url.PathEscape(a.s("id")))
				if err != nil {
					return nil, err
				}
				return raw{"id": r["id"], "title": r["title"], "original": r["originalTitle"], "date": r["date"], "rating": r["rating"], "tags": r["tags"],
					"overview": cut(r["overview"], 300), "facts": r["facts"], "keyword": r["keyword"]}, nil
			}},
		{name: "ingest_resource", tier: "write",
			desc:   "把 find_resources 找到的某个资源（ref）提交入库（115 离线 → strm → 刮削，进度在入库任务里）。只在主人明确要求入库/下载时调用。",
			schema: obj_(P{"ref": P{"type": "string", "pattern": `^r\d+$`}}, "ref"),
			label:  func(a args) string { return "提交入库 " + a.s("ref") },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				t.chat.mu.Lock()
				x := t.chat.Refs[a.s("ref")]
				t.chat.mu.Unlock()
				if x == nil {
					return nil, tErr("没有资源 %s：先用 find_resources 搜索", a.s("ref"))
				}
				if !strings.HasPrefix(x.Magnet, "magnet:") {
					return nil, tErr("这个资源没有磁力链接，不能直接入库")
				}
				kind := "media"
				if x.Kind == "adult" {
					kind = x.AdultKind
					if kind == "" {
						kind = "av"
					}
				}
				if kind != "media" && !t.adult {
					return nil, tErr("隐藏内容未开启")
				}
				body := raw{"kind": kind, "magnet": x.Magnet, "title": x.Title}
				if m := obj(x.Media); m != nil {
					body["tmdbid"], body["type"] = m["tmdbid"], m["type"]
				}
				if x.Season != nil {
					body["season"] = x.Season
				}
				r, err := t.send(ctx, "POST", "/v1/ingest", body)
				if err != nil {
					return nil, err
				}
				ok := true
				if v, has := r["ok"].(bool); has {
					ok = v
				}
				var note any
				for _, k := range []string{"note", "message", "error"} {
					if r[k] != nil {
						note = r[k]
						break
					}
				}
				return raw{"ok": ok, "note": note, "title": x.Title}, nil
			}},
		{name: "auto_ingest", tier: "write",
			desc: "让系统按选片策略自动挑资源，把一部或多部作品入库（一次最多 20 部，可给每部指定季）。主人说『帮我下/入库这几部』而没指定具体资源时用，多部一次提交，不要逐部调用。已在库里的不要提交。",
			schema: obj_(P{"items": P{"type": "array", "minItems": 1, "maxItems": 20, "items": obj_(P{"type": typeEnum, "tmdbid": posInt,
				"seasons": P{"type": "array", "maxItems": 30, "items": P{"type": "integer", "minimum": 0}}}, "type", "tmdbid")}}, "items"),
			label: func(a args) string { return fmt.Sprintf("自动入库 %s 部", lenStr(a["items"])) },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				return t.send(ctx, "POST", "/v1/ingest/auto", raw{"items": a["items"]})
			}},
		{name: "subscribe", tier: "write",
			desc:   "订阅一部剧的某一季（追更新集）或一部电影（上线后自动下载）。剧集必须给 season：先用 media_detail 看 seasons，选主人说的那季（『第二季』= season 2；没说就是正在播或即将播出的最新一季）。已经全部在库里的季订阅了会立刻结束，没有意义。主人明确要求订阅/追更/出新集提醒时用；季不确定先问。",
			schema: obj_(P{"type": typeEnum, "tmdbid": posInt, "title": nonEmpty, "year": P{"type": "string"}, "season": P{"type": "integer", "minimum": 0}}, "type", "tmdbid", "title"),
			label:  func(a args) string { return "订阅「" + a.s("title") + "」" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				if a.s("type") != "movie" && !a.has("season") {
					return nil, tErr("参数不对：season 剧集订阅要给 season")
				}
				return t.send(ctx, "POST", "/v1/subscriptions", raw{"tmdbid": a["tmdbid"], "type": a["type"], "title": a["title"], "year": a.s("year"), "season": a["season"]})
			}},
		{name: "retry_task", tier: "write",
			desc:   "重试一个入库任务（hash 来自 tasks）。mode：strm=重新生成 strm（默认），offline=重新提交 115 离线，buffer=改用 NAS 缓冲。",
			schema: obj_(P{"hash": P{"type": "string", "pattern": `^[0-9a-f]{40}$`}, "mode": P{"type": "string", "enum": []string{"strm", "offline", "buffer"}}}, "hash"),
			label:  func(a args) string { return "重试任务" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				return t.send(ctx, "POST", "/v1/pipeline/"+a.s("hash")+"/retry", raw{"mode": a.or("mode", "strm")})
			}},
		{name: "refresh_library_item", tier: "write",
			desc:   "让 Emby 重新刮削一个条目（embyId 来自 library_search）。用于海报/信息不对。",
			schema: obj_(P{"embyId": embyID}, "embyId"),
			label:  func(a args) string { return "刷新媒体库条目" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				return t.send(ctx, "POST", "/v1/emby/item/"+a.s("embyId")+"/refresh", raw{})
			}},
		{name: "read_knowledge", tier: "read",
			desc:   "读一篇平台知识（主题见系统提示里的 knowledge 索引）。问到系统怎么运作、某个状态什么意思、去哪操作、为什么没入库时先读对应主题，再结合工具看真实状态。",
			schema: obj_(P{"topic": P{"type": "string", "enum": topicKeys()}}, "topic"),
			label:  func(a args) string { return "查平台知识 " + a.s("topic") },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				if a.s("topic") == "adult" && !t.adult {
					return nil, tErr("隐藏内容未开启")
				}
				return readKnowledge(a.s("topic")), nil
			}},
		{name: "platform_status", tier: "read",
			desc:   "这套部署当前的实况：有哪些媒体库及数量（电影/剧集/集数、近 7 天新增）、115 和 NAS 空间、入库任务数（下载中/失败）、订阅数、qBittorrent、需要处理的健康问题数。回答『我库里有多少』『现在在下什么』『系统正常吗』时用。",
			schema: obj_(P{}),
			label:  func(a args) string { return "看系统实况" },
			run:    runPlatformStatus},
		{name: "list_chats", tier: "read",
			desc:   "主人和你的对话：按关键词（片名、话题，空格分开任一命中）搜标题和问答内容，返回对话 id、标题、时间、命中的片段（当前对话标 current）；都没命中时给最近的对话。主人说『上次』『之前问过』『你推荐过的那几部』时先用它，再用 read_chat 看全文。",
			schema: obj_(P{"query": P{"type": "string"}, "limit": intRange(1, 30)}),
			label: func(a args) string {
				if a.s("query") != "" {
					return "翻以前的对话「" + a.s("query") + "」"
				}
				return "翻以前的对话"
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				return t.svc.searchChats(a.s("query"), int(num(a.or("limit", 10.0))), t.chat.ID), nil
			}},
		{name: "read_chat", tier: "read",
			desc:   "读一次以前对话的问答原文（id 来自 list_chats；当前对话不用读，已在上下文里）。",
			schema: obj_(P{"id": posInt, "maxChars": intRange(500, 12000)}, "id"),
			label:  func(a args) string { return "读以前的对话" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				return t.svc.readChat(int(a.n("id")), int(num(a.or("maxChars", 6000.0))))
			}},
		{name: "memory_save", tier: "memory",
			desc: "写一条记忆（一句话，自包含，写清主语和具体对象）。kind：profile = 核心画像，每次对话都带（稳定的口味和规则：喜欢/讨厌的类型、画质字幕要求，最多 12 条，宁可合并）；fact = 关于主人的事实；watching = 在追/在看/想看的；event = 发生过的事（入库了什么、某次推荐和反馈）；plan = 待办和约定（『下周提醒我…』『等第二季出了再下』）。tags 给 1-4 个检索词（片名、人名、类型）。同类相近的记忆会自动更新而不是重复；要改某条就给 replaces=id。",
			schema: obj_(P{"text": P{"type": "string", "minLength": 4, "maxLength": 300}, "kind": P{"type": "string", "enum": memoryKinds},
				"tags": P{"type": "array", "maxItems": 4, "items": strMax(30)}, "replaces": posInt}, "text", "kind"),
			label: func(a args) string {
				if a.s("kind") == "profile" {
					return "更新口味画像"
				}
				return "记一笔"
			},
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				var tags []string
				for _, x := range arr(a["tags"]) {
					tags = append(tags, str(x))
				}
				m, action, err := t.svc.mem.save(a.s("text"), a.s("kind"), tags, int(a.n("replaces")), "ai")
				if err != nil {
					return nil, err
				}
				replaces := 0
				if action == "updated" {
					replaces = m.ID
				}
				t.saved(m.Text, replaces)
				return raw{"id": m.ID, "action": action}, nil
			}},
		{name: "memory_search", tier: "read",
			desc:   "搜记忆（按关键词，可限定 kind）。系统提示里只带了核心画像和与本问题最相关的几条；问到『我以前说过…』『我在追什么』『上次那个约定』或要更多背景时搜它。写入前也可先搜，避免重复。",
			schema: obj_(P{"query": strMax(100), "kind": P{"type": "string", "enum": memoryKinds}, "limit": intRange(1, 30)}, "query"),
			label:  func(a args) string { return "翻记忆「" + a.s("query") + "」" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				list, err := t.svc.mem.search(a.s("query"), a.s("kind"), int(num(a.or("limit", 10.0))))
				if err != nil {
					return nil, err
				}
				out := []raw{}
				for _, m := range list {
					row := raw{"id": m.ID, "kind": m.Kind, "text": m.Text, "updated": time.UnixMilli(m.Updated).UTC().Format("2006-01-02"), "score": m.Score}
					if len(m.Tags) > 0 {
						row["tags"] = m.Tags
					}
					out = append(out, row)
				}
				return out, nil
			}},
		{name: "memory_forget", tier: "memory",
			desc:   "删除一条记忆（id 来自 memory_search 或系统提示）。只在主人要求忘掉、或记忆已明显过时/错误时用。",
			schema: obj_(P{"id": posInt}, "id"),
			label:  func(a args) string { return "删掉一条记忆" },
			run: func(ctx context.Context, t *turnTools, a args) (any, error) {
				ok, err := t.svc.mem.forget(int(a.n("id")))
				return raw{"ok": ok}, err
			}},
	}
}

func lenStr(v any) string {
	if l := arr(v); l != nil {
		return fmt.Sprint(len(l))
	}
	return ""
}

func firstOf(v any) any {
	if l := arr(v); len(l) > 0 {
		return l[0]
	}
	return nil
}

func hasTag(x raw, tag string) bool {
	for _, t := range arr(x["tags"]) {
		if str(t) == tag {
			return true
		}
	}
	return false
}

func orEmpty(l []any) []any {
	if l == nil {
		return []any{}
	}
	return l
}

func perSite(a args, list []string) int {
	if a.has("limit") {
		return int(a.n("limit"))
	}
	if len(list) > 1 {
		return 6
	}
	return 10
}

func (t *turnTools) noAdult() any {
	if t.adult {
		return nil
	}
	return 1.0
}

func (t *turnTools) video(v raw, author string) raw {
	vc := raw{}
	for k, x := range v {
		vc[k] = x
	}
	vc["author"] = author
	row := raw{"card": t.card(buildVideo(vc)), "site": v["site"], "id": v["id"], "title": cut(v["title"], 70), "author": author}
	set(row, "duration", v["duration"])
	if v["views"] != nil {
		row["views"] = v["views"]
	}
	set(row, "published", v["published"])
	return row
}

// ---------- the longer tools ----------

func runCast(ctx context.Context, t *turnTools, a args) (any, error) {
	var target, series raw
	switch {
	case a.s("embyId") != "":
		r, err := t.get(ctx, "/v1/emby/item/"+a.s("embyId"))
		if err != nil {
			return nil, err
		}
		if it := obj(r["item"]); str(it["type"]) == "Series" {
			series = r
		} else {
			target = it
		}
	case a.s("title") != "":
		r, err := t.get(ctx, "/v1/emby/items"+qs("q", a["title"], "limit", 20.0, "noAdult", t.noAdult()))
		if err != nil {
			return nil, err
		}
		wantSeries := a.has("episode")
		var pool []raw
		for _, i := range objs(r["items"]) {
			if !wantSeries || str(i["type"]) == "Series" {
				pool = append(pool, i)
			}
		}
		var pick raw
		for _, i := range pool {
			if normTitle(str(i["name"])) == normTitle(a.s("title")) {
				pick = i
				break
			}
		}
		if pick == nil && len(pool) > 0 {
			pick = pool[0]
		}
		if pick == nil {
			suffix := ""
			if wantSeries {
				suffix = "这部剧"
			}
			return nil, tErr("媒体库里没有「%s」%s", a.s("title"), suffix)
		}
		if str(pick["type"]) == "Series" {
			if series, err = t.get(ctx, "/v1/emby/item/"+str(pick["id"])); err != nil {
				return nil, err
			}
		} else {
			target = pick
		}
	default:
		return nil, tErr("需要 embyId，或 title（剧集再加 season、episode）")
	}
	if series != nil {
		item := obj(series["item"])
		if !a.has("episode") {
			return nil, tErr("「%s」是剧集：要给 season 和 episode（接着看先查 watch_history kind=resume）", str(item["name"]))
		}
		seasons := objs(series["seasons"])
		want := 1.0
		if a.has("season") {
			want = a.n("season")
		}
		var season raw
		for _, s := range seasons {
			if num(s["season"]) == want {
				season = s
				break
			}
		}
		if season == nil && !a.has("season") && len(seasons) == 1 {
			season = seasons[0]
		}
		var ep raw
		for _, e := range objs(season["episodes"]) {
			if num(e["episode"]) == a.n("episode") {
				ep = e
				break
			}
		}
		if ep == nil {
			var have []string
			for _, s := range seasons {
				have = append(have, fmt.Sprintf("第%s季 %d 集", str(s["season"]), len(arr(s["episodes"]))))
			}
			h := strings.Join(have, "；")
			if h == "" {
				h = "没有分集"
			}
			return nil, tErr("库里没有第 %s 季第 %s 集。库里有：%s", str(want), a.s("episode"), h)
		}
		target = raw{}
		for k, v := range ep {
			target[k] = v
		}
		target["series"] = item["name"]
	}
	where := str(first(obj(series["item"])["path"], target["path"]))
	if !t.adult && adultRe.MatchString(where) {
		return nil, tErr("隐藏内容未开启")
	}
	title := str(target["name"])
	if truthy(target["series"]) {
		title = fmt.Sprintf("%s 第%s季第%s集", str(target["series"]), str(target["season"]), str(target["episode"]))
		if n := str(target["name"]); n != "" {
			title += " " + n
		}
	}
	r := t.svc.phone(ctx, t.run, "cast", map[string]any{"embyId": target["id"], "title": title, "resume": a.or("resume", true), "tv": a["tv"]})
	r["item"] = raw{"embyId": target["id"], "title": title}
	return r, nil
}

func runSubtitles(ctx context.Context, t *turnTools, a args) (any, error) {
	need := func(k string, v any) error {
		if v == nil || str(v) == "" {
			return tErr("%s 要给 %s", a.s("action"), k)
		}
		return nil
	}
	switch a.s("action") {
	case "read":
		p := first(a["path"], a["source"])
		if err := need("path", p); err != nil {
			return nil, err
		}
		return t.get(ctx, "/v1/subs/read"+qs("path", p, "q", a["q"], "from", a["from"], "limit", a["limit"]))
	case "search":
		if a.s("embyId") == "" {
			if err := need("embyId 或 q", a["q"]); err != nil {
				return nil, err
			}
		}
		r, err := t.get(ctx, "/v1/subs/search"+qs("embyId", a["embyId"], "q", a["q"]))
		if err != nil {
			return nil, err
		}
		r["results"] = slice(r["results"], 15)
		return r, nil
	case "files":
		if err := need("source", a["source"]); err != nil {
			return nil, err
		}
		return t.get(ctx, "/v1/subs/files"+qs("source", a["source"]))
	case "list":
		if err := need("embyId", a["embyId"]); err != nil {
			return nil, err
		}
		return t.get(ctx, "/v1/emby/item/"+a.s("embyId")+"/subtitles")
	}
	if err := need("embyId", a["embyId"]); err != nil {
		return nil, err
	}
	if err := need("source", a["source"]); err != nil {
		return nil, err
	}
	if err := urlSubtitle(a["source"]); err != nil {
		return nil, err
	}
	return t.send(ctx, "POST", "/v1/emby/item/"+a.s("embyId")+"/subtitles/install", raw{"source": a["source"], "target": a["target"], "lang": a["lang"], "align": a["align"]})
}

func runAppAPI(ctx context.Context, t *turnTools, a args) (any, error) {
	method, path := a.s("method"), a.s("path")
	// checked on the decoded path the mux routes by (no %-encoded or ../ way around the list)
	u, err := url.Parse(path)
	if err != nil {
		return nil, tErr("路径不对：%s", path)
	}
	p := u.Path
	if apiBlocked.MatchString(p) || strings.Contains(p, "..") || gopath.Clean(p) != p {
		return nil, tErr("这个接口助手不能用（设置、凭据、日志或二进制内容）")
	}
	if !t.adult && adultPath.MatchString(p) {
		return nil, tErr("隐藏内容未开启")
	}
	body := obj(a["body"])
	confirmed := a["confirmed"] == true
	destructive := method == "DELETE" || destructiveRe.MatchString(p) || p == "/v1/qb/action" && str(body["action"]) == "delete"
	if destructive && !confirmed {
		return nil, tErr("这是删除/取消类操作：先向主人说明会发生什么，得到明确同意后带 confirmed=true 再调")
	}
	if method != "GET" && settingWrite.MatchString(p) && !confirmed {
		return nil, tErr("这会改动选片策略、作品的分季覆盖或任务的入库参数：先向主人说明改什么，得到明确同意后带 confirmed=true 再调")
	}
	if subsInstallRe.MatchString(p) {
		if err := urlSubtitle(body["source"]); err != nil {
			return nil, err
		}
	}
	if embyDeleteRe.MatchString(p) && !confirmed {
		b := raw{}
		for k, v := range body {
			b[k] = v
		}
		b["dryRun"] = true
		body = b
	}
	var send any
	if method != "GET" {
		if body == nil {
			body = raw{}
		}
		send = body
	}
	var out any
	if _, err := t.svc.call(ctx, method, path, send, &out); err != nil {
		return nil, err
	}
	if text := mustJSON(out); len([]rune(text)) > 12000 {
		return raw{"truncated": true, "note": "结果太长，只给了前 12000 字：用查询参数缩小范围（limit、filter、具体 id）", "head": string([]rune(text)[:12000])}, nil
	}
	return out, nil
}

func runCreatorVideos(ctx context.Context, t *turnTools, a args) (any, error) {
	name := a.s("name")
	return parallel(sites(a.s("site")), func(site string) any {
		r, err := t.get(ctx, "/v1/ugc/creators"+qs("site", site, "q", name))
		if err != nil {
			return raw{"site": site, "error": err.Error()}
		}
		who := objs(r["items"])
		if len(who) == 0 {
			return raw{"site": site, "error": "没找到这个账号"}
		}
		// the account whose name contains the query, most followers first; else the top search hit
		sorted := append([]raw(nil), who...)
		match := func(w raw) bool { return strings.Contains(normName(str(w["name"])), normName(name)) }
		sort.SliceStable(sorted, func(i, j int) bool {
			if mi, mj := match(sorted[i]), match(sorted[j]); mi != mj {
				return mi
			}
			return num(sorted[i]["followers"]) > num(sorted[j]["followers"])
		})
		pick := sorted[0]
		var vids []raw
		var liveNow raw
		var wg sync.WaitGroup
		var vErr error
		wg.Add(1)
		go func() {
			defer wg.Done()
			var ur raw
			if ur, vErr = t.get(ctx, "/v1/ugc/uploads"+qs("site", site, "id", pick["id"], "name", pick["name"])); vErr == nil {
				vids = objs(ur["items"])
			}
		}()
		if site == "bilibili" {
			if lr, err := t.get(ctx, "/v1/ugc/live"+qs("uids", pick["id"])); err == nil {
				liveNow = obj(obj(lr["status"])[str(pick["id"])])
			}
		}
		wg.Wait()
		if vErr != nil {
			return raw{"site": site, "error": vErr.Error()}
		}
		account := raw{"card": t.card(buildCreator(pick, site)), "id": pick["id"], "name": pick["name"], "url": pick["url"]}
		for _, k := range []string{"followers", "videos"} {
			if pick[k] != nil {
				account[k] = pick[k]
			}
		}
		others := []string{}
		for _, w := range who {
			if str(w["id"]) == str(pick["id"]) || len(others) >= 3 {
				continue
			}
			f := "?"
			if w["followers"] != nil {
				f = str(w["followers"])
			}
			others = append(others, str(w["name"])+"（"+f+" 粉）")
		}
		latest := []raw{}
		lim := 10
		if a.has("limit") {
			lim = int(a.n("limit"))
		}
		for _, v := range vids {
			if len(latest) >= lim {
				break
			}
			latest = append(latest, t.video(v, str(first(v["author"], pick["name"]))))
		}
		out := raw{"site": site, "account": account, "others": others, "latest": latest}
		if liveNow != nil {
			out["live"] = t.liveSlim(liveNow, "bilibili")
		}
		return out
	}), nil
}

func runPlatformStatus(ctx context.Context, t *turnTools, a args) (any, error) {
	var ov, st, he raw
	var ovErr, stErr, heErr error
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); ov, ovErr = t.get(ctx, "/v1/overview") }()
	go func() { defer wg.Done(); st, stErr = t.get(ctx, "/v1/stats") }()
	go func() { defer wg.Done(); he, heErr = t.get(ctx, "/v1/health") }()
	wg.Wait()
	if ovErr != nil {
		ov = raw{"error": ovErr.Error()}
	}
	if stErr != nil {
		st = raw{"error": stErr.Error()}
	}
	gb := func(v any) any {
		if f, ok := v.(float64); ok {
			return math.Round(f / 1e9)
		}
		return nil
	}
	libs := []raw{}
	for _, l := range objs(st["libraries"]) {
		if !t.adult && truthy(l["adult"]) {
			continue
		}
		row := raw{"name": l["name"]}
		for _, k := range []string{"movies", "series", "episodes", "videos", "new7d"} {
			set(row, k, l[k])
		}
		libs = append(libs, row)
	}
	out := raw{"libraries": libs, "pipeline": ov["pipeline"], "subscriptions": ov["subscriptions"], "qbittorrent": ov["qb"]}
	if s := obj(st["storage"]); s != nil {
		out["storage"] = raw{"c115UsedGB": gb(obj(s["c115"])["used"]), "c115FreeGB": gb(obj(s["c115"])["remain"]), "nasFreeGB": gb(obj(s["nas"])["free"])}
	}
	if heErr == nil && he != nil {
		problems := []string{}
		for _, c := range objs(he["checks"]) {
			if truthy(c["count"]) && str(c["severity"]) != "info" {
				problems = append(problems, fmt.Sprintf("%s（%s）", str(c["title"]), str(c["count"])))
			}
		}
		out["health"] = raw{"problems": problems}
	}
	errs := append(arr(ov["errors"]), arr(st["errors"])...)
	if ovErr != nil {
		errs = append(errs, ovErr.Error())
	}
	if stErr != nil {
		errs = append(errs, stErr.Error())
	}
	out["errors"] = orEmpty(errs[:min(5, len(errs))])
	return out, nil
}
