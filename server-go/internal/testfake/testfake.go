// Package testfake: in-process fakes of the services the server talks to (Prowlarr, sukebei, TMDb, 115, OpenList,
// qBittorrent, Bangumi, the Telegram Bot API), for tests only. They share one file tree: 115 is mounted in OpenList at /115, so a
// finished 115 offline task or a qBittorrent download shows up in OpenList the way it does in a real deployment.
// No test needs MoviePilot or the network.
package testfake

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Release is one Prowlarr search result.
type Release struct {
	Title    string
	Hash     string
	Size     float64
	Seeders  int
	Indexer  string
	Category int
}

// Offline is one 115 offline task.
type Offline struct {
	Hash, URL, Dir, Name string
	Status               int // 0 running, 2 done, -1 failed
	Percent              float64
}

// Torrent is one qBittorrent torrent.
type Torrent struct {
	Hash, Name, SavePath, Category string
	Progress                       float64
	Files                          map[string][]byte // name inside the torrent → content
	Deleted                        bool
}

// World holds every fake and the shared file tree.
type World struct {
	mu sync.Mutex

	Prowlarr, Sukebei, TMDb, OpenList, QB, Cloud, Bangumi, Telegram *httptest.Server

	Sent []TelegramMessage // Bot API sendMessage calls

	Releases []Release
	Suke     map[string][]Release // sukebei category (1_1 anime, 2_2 real) → releases
	SukeQ    []string             // sukebei queries in order
	Queries  []string             // Prowlarr queries in order
	TV       map[int]map[string]any
	Movies   map[int]map[string]any
	Episodes map[string][]map[string]any // "id:season" → episodes
	Search   map[string][]map[string]any // TMDb /search/tv query → results
	Calendar []map[string]any            // Bangumi /calendar items (one weekday)

	Files    map[string][]byte // OpenList path → content
	Dirs     map[string]bool
	Offline  map[string]*Offline
	Torrents map[string]*Torrent
	BufferOL string // where qB's save path shows in OpenList

	dirByCid map[string]string
	nextCid  int
}

var btih = regexp.MustCompile(`(?i)btih:([0-9a-f]{40})`)

// New starts every fake.
func New() *World {
	w := &World{TV: map[int]map[string]any{}, Movies: map[int]map[string]any{}, Episodes: map[string][]map[string]any{},
		Search: map[string][]map[string]any{}, Files: map[string][]byte{}, Dirs: map[string]bool{"/": true, "/115": true},
		Offline: map[string]*Offline{}, Torrents: map[string]*Torrent{}, BufferOL: "/buffer", dirByCid: map[string]string{"0": ""}, nextCid: 100}
	w.Prowlarr = httptest.NewServer(http.HandlerFunc(w.prowlarr))
	w.Sukebei = httptest.NewServer(http.HandlerFunc(w.sukebei))
	w.TMDb = httptest.NewServer(http.HandlerFunc(w.tmdb))
	w.OpenList = httptest.NewServer(http.HandlerFunc(w.openlist))
	w.QB = httptest.NewServer(http.HandlerFunc(w.qb))
	w.Cloud = httptest.NewServer(http.HandlerFunc(w.cloud115))
	w.Telegram = httptest.NewServer(http.HandlerFunc(w.telegram))
	w.Bangumi = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		defer w.mu.Unlock()
		writeJSON(rw, []map[string]any{{"weekday": map[string]any{"id": 1}, "items": w.Calendar}})
	}))
	return w
}

func (w *World) Close() {
	for _, s := range []*httptest.Server{w.Prowlarr, w.Sukebei, w.TMDb, w.OpenList, w.QB, w.Cloud, w.Bangumi, w.Telegram} {
		s.Close()
	}
}

// TelegramMessage is one sendMessage call to the fake Bot API (token = the path's bot<token>).
type TelegramMessage struct {
	Token, Chat, Text string
}

// TelegramToken is the only token the fake Bot API accepts.
const TelegramToken = "123:fake"

func (w *World) telegram(rw http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/bot"), "/", 2)
	if len(parts) != 2 || parts[0] != TelegramToken {
		rw.WriteHeader(401)
		writeJSON(rw, map[string]any{"ok": false, "description": "Unauthorized"})
		return
	}
	switch parts[1] {
	case "getMe":
		writeJSON(rw, map[string]any{"ok": true, "result": map[string]any{"id": 123, "is_bot": true}})
	case "sendMessage":
		var b struct {
			Chat any    `json:"chat_id"`
			Text string `json:"text"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		w.mu.Lock()
		w.Sent = append(w.Sent, TelegramMessage{Token: parts[0], Chat: fmt.Sprint(b.Chat), Text: b.Text})
		w.mu.Unlock()
		writeJSON(rw, map[string]any{"ok": true, "result": map[string]any{"message_id": len(w.Sent)}})
	default:
		rw.WriteHeader(404)
	}
}

// Messages: the texts sent to the fake Bot API so far.
func (w *World) Messages() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, m := range w.Sent {
		out = append(out, m.Text)
	}
	return out
}

// Client115 is an HTTP client that sends the 115 hosts (webapi.115.com, 115.com) to the fake.
func (w *World) Client115() *http.Client {
	u, _ := url.Parse(w.Cloud.URL)
	return &http.Client{Transport: rewrite{u}}
}

type rewrite struct{ to *url.URL }

func (r rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	q := req.Clone(req.Context())
	q.URL.Scheme, q.URL.Host = r.to.Scheme, r.to.Host
	q.Host = r.to.Host
	q.Header.Set("X-Orig-Host", req.URL.Host)
	return http.DefaultTransport.RoundTrip(q)
}

func writeJSON(rw http.ResponseWriter, v any) {
	rw.Header().Set("content-type", "application/json")
	_ = json.NewEncoder(rw).Encode(v)
}

// ---------- file tree ----------

func (w *World) mkdirAll(p string) {
	p = path.Clean(p)
	for p != "/" && p != "." {
		w.Dirs[p] = true
		p = path.Dir(p)
	}
}

// Put writes a file into the tree (parents created).
func (w *World) Put(p string, data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.put(p, data)
}

func (w *World) put(p string, data []byte) {
	w.mkdirAll(path.Dir(p))
	w.Files[path.Clean(p)] = data
}

// File reads a file of the tree.
func (w *World) File(p string) ([]byte, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	b, ok := w.Files[p]
	return b, ok
}

// List returns the files under dir (recursive), sorted.
func (w *World) List(dir string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for p := range w.Files {
		if strings.HasPrefix(p, dir+"/") {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

type entry struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	IsDir    bool   `json:"is_dir"`
	Modified string `json:"modified"`
	Sign     string `json:"sign"`
}

func (w *World) entry(p string) *entry {
	p = path.Clean(p)
	if b, ok := w.Files[p]; ok {
		return &entry{Name: path.Base(p), Size: int64(len(b)), Sign: "s"}
	}
	if w.Dirs[p] {
		return &entry{Name: path.Base(p), IsDir: true}
	}
	return nil
}

func (w *World) children(dir string) []entry {
	dir = path.Clean(dir)
	seen := map[string]bool{}
	var out []entry
	add := func(p string) {
		if path.Dir(p) == dir && !seen[p] {
			seen[p] = true
			out = append(out, *w.entry(p))
		}
	}
	for p := range w.Files {
		add(p)
	}
	for p := range w.Dirs {
		if p != dir {
			add(p)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// ---------- OpenList ----------

func (w *World) openlist(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	ok := func(data any) { writeJSON(rw, map[string]any{"code": 200, "message": "success", "data": data}) }
	fail := func(msg string) { writeJSON(rw, map[string]any{"code": 500, "message": msg}) }
	if strings.HasPrefix(r.URL.Path, "/d/") {
		p, _ := url.PathUnescape(strings.TrimPrefix(r.URL.Path, "/d"))
		b, found := w.Files[path.Clean(p)]
		if !found {
			http.NotFound(rw, r)
			return
		}
		http.ServeContent(rw, r, path.Base(p), time.Time{}, bytes.NewReader(b))
		return
	}
	if r.URL.Path == "/api/auth/login" {
		ok(map[string]any{"token": "tok"})
		return
	}
	if r.Header.Get("Authorization") != "tok" {
		writeJSON(rw, map[string]any{"code": 401, "message": "token is invalidated"})
		return
	}
	if strings.HasPrefix(r.URL.Path, "/api/task/") {
		ok([]any{})
		return
	}
	if r.URL.Path == "/api/fs/put" {
		p, _ := url.PathUnescape(r.Header.Get("File-Path"))
		b, _ := io.ReadAll(r.Body)
		w.put(p, b)
		ok(nil)
		return
	}
	var b struct {
		Path   string   `json:"path"`
		SrcDir string   `json:"src_dir"`
		DstDir string   `json:"dst_dir"`
		Dir    string   `json:"dir"`
		Names  []string `json:"names"`
		Name   string   `json:"name"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	switch r.URL.Path {
	case "/api/fs/get":
		if e := w.entry(b.Path); e != nil {
			ok(e)
		} else {
			fail("object not found")
		}
	case "/api/fs/list":
		if !w.Dirs[path.Clean(b.Path)] {
			fail("object not found")
			return
		}
		ok(map[string]any{"content": w.children(b.Path), "total": 0})
	case "/api/fs/mkdir":
		w.mkdirAll(b.Path)
		ok(nil)
	case "/api/fs/copy", "/api/fs/move":
		for _, n := range b.Names {
			src := path.Join(b.SrcDir, n)
			for p, data := range w.Files {
				if p == src || strings.HasPrefix(p, src+"/") {
					w.put(path.Join(b.DstDir, n)+strings.TrimPrefix(p, src), data)
					if r.URL.Path == "/api/fs/move" {
						delete(w.Files, p)
					}
				}
			}
		}
		ok(nil)
	case "/api/fs/rename":
		src := path.Clean(b.Path)
		dst := path.Join(path.Dir(src), b.Name)
		for p, data := range w.Files {
			if p == src || strings.HasPrefix(p, src+"/") {
				w.put(dst+strings.TrimPrefix(p, src), data)
				delete(w.Files, p)
			}
		}
		ok(nil)
	case "/api/fs/remove":
		for _, n := range b.Names {
			t := path.Join(b.Dir, n)
			for p := range w.Files {
				if p == t || strings.HasPrefix(p, t+"/") {
					delete(w.Files, p)
				}
			}
			delete(w.Dirs, t)
		}
		ok(nil)
	default:
		fail("unknown " + r.URL.Path)
	}
}

// ---------- 115 ----------

func (w *World) cloud115(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = r.ParseForm()
	host := r.Header.Get("X-Orig-Host")
	ac := r.URL.Query().Get("ac")
	switch {
	case host == "webapi.115.com" && r.URL.Path == "/files/getid":
		p := r.URL.Query().Get("path")
		id := "0"
		for cid, d := range w.dirByCid {
			if d == p && cid != "0" {
				id = cid
			}
		}
		writeJSON(rw, map[string]any{"state": true, "id": id})
	case host == "webapi.115.com" && r.URL.Path == "/files/add":
		parent := w.dirByCid[r.PostForm.Get("pid")]
		w.nextCid++
		cid := strconv.Itoa(w.nextCid)
		w.dirByCid[cid] = parent + "/" + r.PostForm.Get("cname")
		w.mkdirAll("/115" + w.dirByCid[cid])
		writeJSON(rw, map[string]any{"state": true, "cid": cid})
	case host == "webapi.115.com" && r.URL.Path == "/files/index_info":
		writeJSON(rw, map[string]any{"state": true, "data": map[string]any{"space_info": map[string]any{
			"all_total": map[string]any{"size": 1e12}, "all_use": map[string]any{"size": 1e11}, "all_remain": map[string]any{"size": 9e11}}}})
	case ac == "space":
		writeJSON(rw, map[string]any{"state": true, "sign": "sig", "time": 1})
	case ac == "add_task_url":
		u := r.PostForm.Get("url")
		m := btih.FindStringSubmatch(u)
		if m == nil || r.PostForm.Get("sign") != "sig" {
			writeJSON(rw, map[string]any{"state": false, "error_msg": "bad request"})
			return
		}
		h := strings.ToLower(m[1])
		w.Offline[h] = &Offline{Hash: h, URL: u, Dir: "/115" + w.dirByCid[r.PostForm.Get("wp_path_id")]}
		writeJSON(rw, map[string]any{"state": true, "info_hash": h})
	case ac == "task_lists":
		var tasks []map[string]any
		for _, t := range w.Offline {
			tasks = append(tasks, map[string]any{"info_hash": t.Hash, "name": t.Name, "size": 1e9, "percentDone": t.Percent, "status": t.Status})
		}
		writeJSON(rw, map[string]any{"state": true, "tasks": tasks, "page_count": 1})
	case ac == "task_del":
		delete(w.Offline, strings.ToLower(r.PostForm.Get("hash[0]")))
		writeJSON(rw, map[string]any{"state": true})
	default:
		writeJSON(rw, map[string]any{"state": false, "error_msg": "unknown " + host + r.URL.String()})
	}
}

// Finish115 completes an offline task: its files appear in its folder under name.
func (w *World) Finish115(hash, name string, files map[string][]byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.Offline[hash]
	t.Status, t.Percent, t.Name = 2, 100, name
	for n, b := range files {
		w.put(t.Dir+"/"+name+"/"+n, b)
	}
}

// ---------- qBittorrent ----------

func (w *World) qb(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = r.ParseForm()
	switch r.URL.Path {
	case "/api/v2/auth/login":
		http.SetCookie(rw, &http.Cookie{Name: "SID", Value: "x", Path: "/"})
		_, _ = rw.Write([]byte("Ok."))
	case "/api/v2/torrents/add":
		m := btih.FindStringSubmatch(r.PostForm.Get("urls"))
		if m == nil {
			rw.WriteHeader(415)
			return
		}
		h := strings.ToLower(m[1])
		w.Torrents[h] = &Torrent{Hash: h, SavePath: r.PostForm.Get("savepath"), Category: r.PostForm.Get("category")}
	case "/api/v2/torrents/info":
		var out []map[string]any
		for _, t := range w.Torrents {
			if t.Deleted || (r.Form.Get("category") != "" && t.Category != r.Form.Get("category")) {
				continue
			}
			size := 0
			for _, b := range t.Files {
				size += len(b)
			}
			out = append(out, map[string]any{"hash": t.Hash, "name": t.Name, "size": size, "total_size": size, "progress": t.Progress, "state": "uploading"})
		}
		writeJSON(rw, out)
	case "/api/v2/torrents/files":
		t := w.Torrents[r.Form.Get("hash")]
		out := []map[string]any{}
		if t != nil {
			for n, b := range t.Files {
				out = append(out, map[string]any{"name": t.Name + "/" + n, "size": len(b), "progress": t.Progress, "priority": 1})
			}
		}
		writeJSON(rw, out)
	case "/api/v2/torrents/delete":
		if t := w.Torrents[r.PostForm.Get("hashes")]; t != nil {
			t.Deleted = true
		}
	}
}

// FinishQB completes a qB download: its files appear under BufferOL/<hash>/<name>/ in OpenList.
func (w *World) FinishQB(hash, name string, files map[string][]byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	t := w.Torrents[hash]
	t.Name, t.Progress, t.Files = name, 1, files
	for n, b := range files {
		w.put(w.BufferOL+"/"+hash+"/"+name+"/"+n, b)
	}
}

// ---------- Prowlarr ----------

func (w *World) prowlarr(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.Header.Get("X-Api-Key") != "key" {
		rw.WriteHeader(401)
		return
	}
	switch r.URL.Path {
	case "/api/v1/indexer":
		writeJSON(rw, []map[string]any{{"id": 1, "name": "Fake", "enable": true, "protocol": "torrent", "definitionName": "fake",
			"capabilities": map[string]any{"categories": []map[string]any{{"id": 2000, "name": "Movies"}, {"id": 5000, "name": "TV"}}}}})
	case "/api/v1/indexerstatus":
		writeJSON(rw, []any{})
	case "/api/v1/system/status":
		writeJSON(rw, map[string]any{"version": "fake"})
	case "/api/v1/search":
		q := r.URL.Query().Get("query")
		w.Queries = append(w.Queries, q)
		out := []map[string]any{}
		for _, x := range w.Releases {
			if q != "" && !strings.Contains(strings.ToLower(x.Title), strings.ToLower(strings.Fields(q)[0])) {
				continue
			}
			out = append(out, map[string]any{"title": x.Title, "size": x.Size, "seeders": x.Seeders, "leechers": 1, "indexer": "Fake",
				"infoHash": x.Hash, "protocol": "torrent", "guid": "https://fake.example/" + x.Hash, "publishDate": "2026-12-01T00:00:00Z",
				"categories": []map[string]any{{"id": x.Category}}})
		}
		writeJSON(rw, out)
	default:
		rw.WriteHeader(404)
	}
}

// ---------- sukebei ----------

// sukebei: the RSS search (?page=rss&c=<cat>&q=<words>): releases of the category whose title holds every word.
func (w *World) sukebei(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	q := r.URL.Query()
	w.SukeQ = append(w.SukeQ, q.Get("q"))
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?><rss xmlns:nyaa="https://sukebei.nyaa.si/xmlns/nyaa" version="2.0"><channel>`)
next:
	for _, x := range w.Suke[q.Get("c")] {
		for _, word := range strings.Fields(strings.ToLower(q.Get("q"))) {
			if !strings.Contains(strings.ToLower(x.Title), word) {
				continue next
			}
		}
		fmt.Fprintf(&b, "<item><title><![CDATA[%s]]></title><pubDate>Mon, 01 Dec 2026 00:00:00 -0000</pubDate><nyaa:seeders>%d</nyaa:seeders>"+
			"<nyaa:infoHash>%s</nyaa:infoHash><nyaa:size>%.1f MiB</nyaa:size></item>", x.Title, x.Seeders, x.Hash, x.Size/(1<<20))
	}
	b.WriteString("</channel></rss>")
	rw.Header().Set("Content-Type", "application/xml")
	_, _ = io.WriteString(rw, b.String())
}

// AddSukebei adds a sukebei release to a category (1_1 anime, 2_2 real).
func (w *World) AddSukebei(cat string, r Release) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.Suke == nil {
		w.Suke = map[string][]Release{}
	}
	w.Suke[cat] = append(w.Suke[cat], r)
}

// ---------- TMDb ----------

var tmdbPath = regexp.MustCompile(`^/(tv|movie)/(\d+)(?:/season/(\d+))?$`)

func (w *World) tmdb(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if strings.HasPrefix(r.URL.Path, "/search/") {
		writeJSON(rw, map[string]any{"page": 1, "total_pages": 1, "results": w.Search[r.URL.Query().Get("query")]})
		return
	}
	m := tmdbPath.FindStringSubmatch(r.URL.Path)
	if m == nil {
		rw.WriteHeader(404)
		return
	}
	id, _ := strconv.Atoi(m[2])
	if m[3] != "" {
		eps, ok := w.Episodes[m[2]+":"+m[3]]
		if !ok {
			rw.WriteHeader(404)
			return
		}
		writeJSON(rw, map[string]any{"episodes": eps})
		return
	}
	src := w.TV
	if m[1] == "movie" {
		src = w.Movies
	}
	d, ok := src[id]
	if !ok {
		rw.WriteHeader(404)
		return
	}
	writeJSON(rw, d)
}

// AddTV registers a TV work with seasons (number → episodes) and episode air dates (one per day from first).
func (w *World) AddTV(id int, name, original, first string, seasons map[int]int, genres ...int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var ss []map[string]any
	var nums []int
	for n := range seasons {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	day, _ := time.Parse("2006-01-02", first)
	for _, n := range nums {
		ss = append(ss, map[string]any{"season_number": n, "episode_count": seasons[n], "air_date": day.Format("2006-01-02"), "name": fmt.Sprintf("第 %d 季", n)})
		var eps []map[string]any
		for e := 1; e <= seasons[n]; e++ {
			eps = append(eps, map[string]any{"episode_number": e, "air_date": day.Format("2006-01-02"), "name": fmt.Sprintf("第 %d 集", e)})
			day = day.AddDate(0, 0, 7)
		}
		w.Episodes[fmt.Sprintf("%d:%d", id, n)] = eps
	}
	var gs []map[string]any
	for _, g := range genres {
		gs = append(gs, map[string]any{"id": g, "name": "g"})
	}
	w.TV[id] = map[string]any{"id": id, "name": name, "original_name": original, "first_air_date": first, "seasons": ss, "genres": gs,
		"original_language": "en", "origin_country": []string{"US"}, "episode_run_time": []int{45}}
	w.Search[name] = append(w.Search[name], map[string]any{"id": id, "name": name, "original_name": original, "first_air_date": first})
	if original != "" && original != name {
		w.Search[original] = append(w.Search[original], map[string]any{"id": id, "name": name, "original_name": original, "first_air_date": first})
	}
}

// AddMovie registers a movie.
func (w *World) AddMovie(id int, title, original, release string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.Movies[id] = map[string]any{"id": id, "title": title, "original_title": original, "release_date": release, "runtime": 120,
		"original_language": "en", "genres": []map[string]any{{"id": 18, "name": "剧情"}}}
}

// AddRelease adds a Prowlarr result.
func (w *World) AddRelease(r Release) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if r.Seeders == 0 {
		r.Seeders = 50
	}
	if r.Category == 0 {
		r.Category = 5000
	}
	w.Releases = append(w.Releases, r)
}

// Prowlarr queries so far.
func (w *World) ProwlarrQueries() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.Queries...)
}

// OfflineTask returns a 115 offline task by hash.
func (w *World) OfflineTask(h string) *Offline {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.Offline[h]; t != nil {
		c := *t
		return &c
	}
	return nil
}

// Torrent returns a qB torrent by hash.
func (w *World) Torrent(h string) *Torrent {
	w.mu.Lock()
	defer w.mu.Unlock()
	if t := w.Torrents[h]; t != nil {
		c := *t
		return &c
	}
	return nil
}
