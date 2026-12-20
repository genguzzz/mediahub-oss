package ai

// Cards in the assistant's answers. Tools stamp a `card` ref ("tv:1396", "person:287", "emby:11304", "bili:BV1…",
// "task:<hash>", …) on every result that has a page or a link, and register what the card shows (image, title,
// subtitle, where it goes) from the raw route data. The model only lists refs in a ```cards block; the server sends
// each referenced card's data as a `card` event while the block streams and stores it on the answer. So a new kind
// of card is a builder here (+ a `card` field in its tool): the prompt's one rule doesn't grow, the model never
// copies image paths, and a card can't point at an id no tool returned (refs it never saw are looked up once, or
// dropped).

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strings"
)

// Card is what the app draws. Shape: poster (2:3), avatar (round), wide (16:9), row (list line).
type Card struct {
	Shape string `json:"shape"`
	Title string `json:"title"`
	Sub   string `json:"sub,omitempty"`
	Image string `json:"image,omitempty"` // absolute URL, or a backend path the app loads with its token (/v1/img/…)
	Link  string `json:"link,omitempty"`  // in-app path (/media/tv/1396) or a web URL
	App   string `json:"app,omitempty"`   // the site's app URL scheme, tried first
	Badge *Badge `json:"badge,omitempty"`
	// a work not in the library: 入库 on the card, 全部入库 on the block
	Ingest *Ingest `json:"ingest,omitempty"`
	// an Emby item: the long-press sheet (played / favourite / cast)
	EmbyID string `json:"embyId,omitempty"`
}

type Badge struct {
	Text string `json:"text"`
	Tone string `json:"tone"` // success | primary | live | warn | bilibili | youtube
}

type Ingest struct {
	Type   string `json:"type"`
	TMDBID int64  `json:"tmdbid"`
}

type raw = map[string]any

// ---------- helpers on decoded JSON ----------

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		if x == math.Trunc(x) && math.Abs(x) < 1e15 {
			return fmt.Sprint(int64(x))
		}
		return fmt.Sprint(x)
	case json.Number:
		return x.String()
	case bool:
		return fmt.Sprint(x)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func num(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		var f float64
		if _, err := fmt.Sscan(x, &f); err == nil {
			return f
		}
	}
	return 0
}

// truthy is JavaScript's truthiness for decoded JSON.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	}
	return true
}

func obj(v any) raw   { m, _ := v.(map[string]any); return m }
func arr(v any) []any { l, _ := v.([]any); return l }

func objs(v any) []raw {
	var out []raw
	for _, x := range arr(v) {
		if m := obj(x); m != nil {
			out = append(out, m)
		}
	}
	return out
}

// first is the first truthy value (JavaScript's a ?? b / a || b over route fields).
func first(vs ...any) any {
	for _, v := range vs {
		if truthy(v) {
			return v
		}
	}
	return nil
}

func join(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, " · ")
}

var httpRe = regexp.MustCompile(`^https?://`)

func tmdbImg(p any, size string) string {
	s, _ := p.(string)
	if s == "" {
		return ""
	}
	if httpRe.MatchString(s) {
		return s
	}
	return "https://image.tmdb.org/t/p/" + size + "/" + s[strings.LastIndex(s, "/")+1:]
}

func scheme(u any) string {
	s, _ := u.(string)
	if s == "" {
		return ""
	}
	if httpRe.MatchString(s) {
		return s
	}
	return "https://" + strings.TrimLeft(s, "/")
}

func count(v any) string {
	if v == nil {
		return ""
	}
	n := num(v)
	switch {
	case n >= 1e8:
		return fmt.Sprintf("%.1f亿", n/1e8)
	case n >= 1e4:
		return fmt.Sprintf("%.1f万", n/1e4)
	}
	return str(v)
}

var deptNames = map[string]string{"Acting": "演员", "Directing": "导演", "Writing": "编剧", "Production": "制片"}
var typeNames = map[string]string{"Movie": "电影", "Series": "剧集", "Episode": "单集", "Video": "视频"}
var statusNames = map[string]string{"done": "已完成", "failed": "失败", "downloading": "下载中", "running": "进行中", "waiting": "等待中"}

func named(m map[string]string, v any, keep bool) string {
	s, _ := v.(string)
	if n, ok := m[s]; ok {
		return n
	}
	if keep {
		return s
	}
	return ""
}

// ---------- builders: raw route data → ref, card ----------

func buildWork(m raw) (string, *Card) {
	typ := str(m["type"])
	if typ != "movie" && typ != "tv" {
		return "", nil
	}
	id := int64(num(first(m["tmdbid"], m["tmdb_id"])))
	if id <= 0 {
		return "", nil
	}
	sub := "剧集"
	if typ == "movie" {
		sub = "电影"
	}
	c := &Card{Shape: "poster", Title: str(first(m["title"], m["name"])), Sub: join(str(m["year"]), sub),
		Image: tmdbImg(m["poster"], "w342"), Link: fmt.Sprintf("/media/%s/%d", typ, id)}
	var lib *bool
	if v, ok := m["inLibrary"]; ok {
		b := truthy(v)
		lib = &b
	} else if v, ok := m["library"]; ok {
		b := truthy(v)
		lib = &b
	}
	if lib != nil && *lib {
		c.Badge = &Badge{"已入库", "success"}
	} else if lib != nil {
		c.Ingest = &Ingest{typ, id}
	}
	return fmt.Sprintf("%s:%d", typ, id), c
}

func buildPerson(p raw) (string, *Card) {
	id := int64(num(first(p["id"], p["personId"])))
	name := str(p["name"])
	if id <= 0 || name == "" {
		return "", nil
	}
	sub := str(first(p["role"], p["character"]))
	if sub == "" {
		sub = named(deptNames, p["dept"], true)
	}
	return fmt.Sprintf("person:%d", id), &Card{Shape: "avatar", Title: name, Sub: sub, Image: tmdbImg(p["photo"], "w185"), Link: fmt.Sprintf("/person/%d", id)}
}

func buildEmby(i raw) (string, *Card) {
	id := str(i["id"])
	if id == "" {
		return "", nil
	}
	ep := str(i["type"]) == "Episode"
	var img string
	if im := obj(i["image"]); im != nil && str(im["id"]) != "" {
		img = "/v1/img/emby/" + str(im["id"]) + "?type=Primary&w=400"
		if t := str(im["tag"]); t != "" {
			img += "&tag=" + t
		}
	} else {
		src := id
		if ep && str(i["seriesId"]) != "" {
			src = str(i["seriesId"])
		}
		img = "/v1/img/emby/" + src + "?type=Primary&w=400"
	}
	c := &Card{Shape: "poster", Image: img, Link: "/emby/" + id, EmbyID: id, Badge: &Badge{"库内", "success"}}
	if ep {
		c.Title = str(first(i["series"], i["name"]))
		season, episode := "?", "?"
		if i["season"] != nil {
			season = str(i["season"])
		}
		if i["episode"] != nil {
			episode = str(i["episode"])
		}
		c.Sub = "S" + season + "E" + episode
		if n := str(i["name"]); n != "" {
			c.Sub += " " + n
		}
	} else {
		c.Title = str(i["name"])
		c.Sub = join(str(i["year"]), named(typeNames, i["type"], false))
	}
	return "emby:" + id, c
}

func buildVideo(v raw) (string, *Card) {
	site := str(v["site"])
	if site != "bilibili" && site != "youtube" {
		return "", nil
	}
	live := truthy(v["live"])
	id := str(first(v["roomId"], v["id"]))
	if id == "" {
		return "", nil
	}
	bili := site == "bilibili"
	prefix := "yt"
	if bili {
		prefix = "bili"
	}
	if live {
		prefix += "live"
	}
	c := &Card{Shape: "wide", Title: str(v["title"])}
	switch {
	case bili && live:
		c.Link, c.App = "https://live.bilibili.com/"+id, "bilibili://live/"+id
	case bili:
		c.Link, c.App = "https://www.bilibili.com/video/"+id, "bilibili://video/"+id
	default:
		c.Link, c.App = "https://www.youtube.com/watch?v="+id, "youtube://www.youtube.com/watch?v="+id
	}
	if bili {
		c.Image = scheme(v["cover"])
	} else {
		c.Image = "https://i.ytimg.com/vi/" + id + "/mqdefault.jpg"
	}
	if live {
		online := ""
		if v["online"] != nil {
			online = "人气 " + count(v["online"])
		}
		c.Sub = join(str(first(v["uname"], v["author"])), online, str(v["area"]))
		c.Badge = &Badge{"直播中", "live"}
	} else {
		views := ""
		if v["views"] != nil {
			views = count(v["views"]) + "播放"
		}
		c.Sub = join(str(v["author"]), str(v["duration"]), views, str(v["published"]))
		if bili {
			c.Badge = &Badge{"B站", "bilibili"}
		} else {
			c.Badge = &Badge{"YouTube", "youtube"}
		}
	}
	return prefix + ":" + id, c
}

func buildCreator(cr raw, site string) (string, *Card) {
	id, name := str(cr["id"]), str(cr["name"])
	if id == "" || name == "" {
		return "", nil
	}
	bili := site == "bilibili"
	fans := ""
	if cr["followers"] != nil {
		fans = count(cr["followers"]) + "粉丝"
	}
	c := &Card{Shape: "avatar", Title: name, Image: scheme(cr["avatar"]), Link: str(cr["url"])}
	if bili {
		c.Sub = join(fans, "B站")
		if c.Link == "" {
			c.Link = "https://space.bilibili.com/" + id
		}
		c.App = "bilibili://space/" + id
		return "up:" + id, c
	}
	c.Sub = join(fans, "YouTube")
	if c.Link == "" {
		c.Link = "https://www.youtube.com/channel/" + id
	}
	return "ytc:" + id, c
}

var hashRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

func buildTask(t raw) (string, *Card) {
	hash := str(t["hash"])
	if !hashRe.MatchString(hash) {
		return "", nil
	}
	pct := ""
	if t["percent"] != nil && str(t["status"]) != "done" {
		pct = fmt.Sprintf("%d%%", int(math.Round(num(t["percent"]))))
	}
	c := &Card{Shape: "row", Title: str(first(t["title"], t["name"], hash[:8])), Sub: join(named(statusNames, t["status"], true), pct, str(t["stage"])), Link: "/task/" + hash}
	if truthy(t["failed"]) || str(t["status"]) == "failed" {
		c.Badge = &Badge{"失败", "warn"}
	}
	return "task:" + hash, c
}

func buildSub(s raw) (string, *Card) {
	id := str(s["id"])
	if id == "" || id == "0" {
		return "", nil
	}
	title := str(s["title"])
	if truthy(s["season"]) {
		title += " 第" + str(s["season"]) + "季"
	}
	state := map[string]string{"R": "追更中", "P": "待定", "S": "暂停"}[str(s["state"])]
	if state == "" {
		state = str(s["state"])
	}
	lack := ""
	if s["lack"] != nil && truthy(s["total"]) {
		lack = "缺 " + str(s["lack"]) + "/" + str(s["total"]) + " 集"
	}
	return "sub:" + id, &Card{Shape: "row", Title: title, Image: scheme(s["poster"]), Sub: join(state, lack), Link: "/subscription/" + id}
}

func buildCatalog(provider string, i raw) (string, *Card) {
	id := str(i["id"])
	if id == "" {
		return "", nil
	}
	title := str(i["title"])
	if title == "" {
		title = id
	}
	return "cat:" + provider + ":" + id, &Card{Shape: "poster", Title: title, Sub: join(str(i["date"]), provider), Image: str(i["poster"]),
		Link: "/catalog/" + provider + "/" + url.PathEscape(id)}
}

// ---------- the per-chat store ----------

const maxCards = 400

// CardStore is a chat's registered cards, oldest first. It is stored as a JSON object whose key order is the
// insertion order (as the Node server wrote it), so the oldest are dropped first.
type CardStore struct {
	keys  []string
	cards map[string]Card
}

func (s *CardStore) put(ref string, c Card) string {
	if s.cards == nil {
		s.cards = map[string]Card{}
	}
	if _, ok := s.cards[ref]; ok {
		for i, k := range s.keys {
			if k == ref {
				s.keys = append(s.keys[:i], s.keys[i+1:]...)
				break
			}
		}
	}
	s.cards[ref] = c
	s.keys = append(s.keys, ref)
	for len(s.keys) > maxCards {
		delete(s.cards, s.keys[0])
		s.keys = s.keys[1:]
	}
	return ref
}

func (s *CardStore) get(ref string) (Card, bool) {
	c, ok := s.cards[ref]
	return c, ok
}

func (s CardStore) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range s.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		vb, err := json.Marshal(s.cards[k])
		if err != nil {
			return nil, err
		}
		b.Write(kb)
		b.WriteByte(':')
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

func (s *CardStore) UnmarshalJSON(data []byte) error {
	s.keys, s.cards = nil, map[string]Card{}
	if string(data) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return err
	}
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		k, _ := t.(string)
		var c Card
		if err := dec.Decode(&c); err != nil {
			return err
		}
		if _, dup := s.cards[k]; !dup {
			s.keys = append(s.keys, k)
		}
		s.cards[k] = c
	}
	return nil
}

// ---------- refs in an answer ----------

var cardsBlockRe = regexp.MustCompile("```cards[ \\t]*\\n([\\s\\S]*?)(?:```|$)")
var cardRefRe = regexp.MustCompile(`^\s*[-*]?\s*([a-z]+:[^\s|｜]+)`)

// refsIn lists the refs of the ```cards blocks of a (possibly still streaming) answer: one per line, "ref | note".
func refsIn(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range cardsBlockRe.FindAllStringSubmatch(text, -1) {
		lines := strings.Split(m[1], "\n")
		if !strings.HasSuffix(m[0], "```") {
			lines = lines[:len(lines)-1] // the last line of an open block may still be streaming
		}
		for _, l := range lines {
			if r := cardRefRe.FindStringSubmatch(l); r != nil && !seen[r[1]] {
				seen[r[1]] = true
				out = append(out, r[1])
			}
		}
	}
	return out
}

var (
	digitsRe = regexp.MustCompile(`^\d+$`)
	wordRe   = regexp.MustCompile(`^\w+$`)
	adultRe  = regexp.MustCompile(`/(AV|里番)/`)
)

// lookupCard builds the card of a ref no tool registered in this chat (an older answer's, or one the model formed
// itself); nil when it can't be found.
func (s *Service) lookupCard(ctx context.Context, ref string, adult bool) *Card {
	kind, id, ok := strings.Cut(ref, ":")
	if !ok || id == "" {
		return nil
	}
	get := func(path string) raw {
		var r raw
		if _, err := s.call(ctx, "GET", path, nil, &r); err != nil {
			log().Warn("card lookup failed", "ref", ref, "path", path, "err", err)
			return nil
		}
		return r
	}
	switch {
	case (kind == "movie" || kind == "tv") && digitsRe.MatchString(id):
		r := get("/v1/media/" + kind + "/" + id)
		m := obj(r["media"])
		if m == nil {
			return nil
		}
		w := raw{}
		for k, v := range m {
			w[k] = v
		}
		w["type"], w["tmdbid"], w["inLibrary"] = kind, num(id), truthy(r["library"])
		_, c := buildWork(w)
		return c
	case kind == "person" && digitsRe.MatchString(id):
		r := get("/v1/tmdb/person/" + id)
		if str(r["name"]) == "" {
			return nil
		}
		_, c := buildPerson(raw{"id": num(id), "name": r["name"], "photo": r["photo"], "dept": r["dept"]})
		return c
	case kind == "emby" && wordRe.MatchString(id):
		it := obj(get("/v1/emby/item/" + id)["item"])
		if it == nil || !adult && adultRe.MatchString(str(it["path"])) {
			return nil
		}
		_, c := buildEmby(it)
		return c
	case kind == "sub" && digitsRe.MatchString(id):
		for _, x := range objs(get("/v1/subscriptions")["items"]) {
			if str(x["id"]) == id {
				_, c := buildSub(x)
				return c
			}
		}
	case kind == "task" && hashRe.MatchString(id):
		return &Card{Shape: "row", Title: "入库任务", Sub: id[:8], Link: "/task/" + id}
	}
	return nil
}
