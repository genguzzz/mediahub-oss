// Package clients: OpenList (115 browsing, strm and subtitle writes into the library), the 115 web API (offline
// download, folders, space) and qBittorrent (NAS buffer). Ported from plugin/prowlarr115/clients.py.
package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const UA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/138.0.0.0 Safari/537.36"

// ---------- OpenList ----------

type OpenList struct {
	URL, User, Pass, Public string
	mu                      sync.Mutex
	token                   string
}

type Entry struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	IsDir    bool   `json:"is_dir"`
	Modified string `json:"modified"`
	Sign     string `json:"sign"`
}

func NewOpenList(u, user, pass, public string) *OpenList {
	return &OpenList{URL: strings.TrimRight(u, "/"), User: user, Pass: pass, Public: strings.TrimRight(public, "/")}
}

func (o *OpenList) Configured() bool { return o.URL != "" && o.Pass != "" }

func (o *OpenList) login(ctx context.Context) (string, error) {
	var r struct {
		Code    int
		Message string
		Data    struct{ Token string }
	}
	if err := httpx.SendJSON(ctx, "POST", o.URL+"/api/auth/login", nil, map[string]string{"username": o.User, "password": o.Pass}, 30*time.Second, &r); err != nil {
		return "", fmt.Errorf("OpenList 登录失败：%v", err)
	}
	if r.Code != 200 {
		return "", fmt.Errorf("OpenList 登录失败：%s", r.Message)
	}
	o.mu.Lock()
	o.token = r.Data.Token
	o.mu.Unlock()
	return r.Data.Token, nil
}

func (o *OpenList) tok(ctx context.Context) (string, error) {
	o.mu.Lock()
	t := o.token
	o.mu.Unlock()
	if t != "" {
		return t, nil
	}
	return o.login(ctx)
}

// Call POSTs /api/... and returns data; re-logs in once on 401.
func (o *OpenList) Call(ctx context.Context, p string, body any, out any) error {
	if !o.Configured() {
		return httpx.Errf(503, "没有配置 OpenList（OPENLIST_URL / OPENLIST_PASS）")
	}
	for attempt := 0; attempt < 2; attempt++ {
		t, err := o.tok(ctx)
		if err != nil {
			return err
		}
		var r struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if body == nil {
			body = map[string]any{}
		}
		if err := httpx.SendJSON(ctx, "POST", o.URL+p, map[string]string{"Authorization": t}, body, 120*time.Second, &r); err != nil {
			return fmt.Errorf("OpenList %s: %v", p, err)
		}
		if r.Code == 401 && attempt == 0 {
			o.mu.Lock()
			o.token = ""
			o.mu.Unlock()
			continue
		}
		if r.Code != 200 {
			return fmt.Errorf("OpenList %s: %d %s", p, r.Code, r.Message)
		}
		if out != nil && len(r.Data) > 0 && string(r.Data) != "null" {
			return json.Unmarshal(r.Data, out)
		}
		return nil
	}
	return fmt.Errorf("OpenList %s: 登录失效", p)
}

// GetEntry returns info for a path; nil when it does not exist.
func (o *OpenList) GetEntry(ctx context.Context, p string) (*Entry, error) {
	var e Entry
	err := o.Call(ctx, "/api/fs/get", map[string]any{"path": p}, &e)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "not found") {
			return nil, nil
		}
		return nil, err
	}
	return &e, nil
}

func (o *OpenList) List(ctx context.Context, p string, refresh bool) ([]Entry, error) {
	var r struct{ Content []Entry }
	err := o.Call(ctx, "/api/fs/list", map[string]any{"path": p, "refresh": refresh, "per_page": 0}, &r)
	return r.Content, err
}

// RefreshPath refreshes each folder level from depth base (a new folder is "object not found" until its parent's
// cache is refreshed).
func (o *OpenList) RefreshPath(ctx context.Context, p string, base int) {
	parts := strings.Split(strings.TrimRight(p, "/"), "/")
	for k := base + 1; k <= len(parts); k++ {
		if _, err := o.List(ctx, strings.Join(parts[:k-1], "/"), true); err != nil {
			return
		}
	}
}

type WalkItem struct {
	Path string
	Entry
}

func (o *OpenList) Walk(ctx context.Context, p string) ([]WalkItem, error) {
	list, err := o.List(ctx, p, true)
	if err != nil {
		return nil, err
	}
	var out []WalkItem
	for _, e := range list {
		full := p + "/" + e.Name
		if e.IsDir {
			sub, err := o.Walk(ctx, full)
			if err != nil {
				return nil, err
			}
			out = append(out, sub...)
		} else {
			out = append(out, WalkItem{full, e})
		}
	}
	return out, nil
}

func (o *OpenList) Mkdir(ctx context.Context, p string) error {
	return o.Call(ctx, "/api/fs/mkdir", map[string]any{"path": p}, nil)
}
func (o *OpenList) Move(ctx context.Context, src, dst string, names []string) error {
	return o.Call(ctx, "/api/fs/move", map[string]any{"src_dir": src, "dst_dir": dst, "names": names}, nil)
}
func (o *OpenList) Rename(ctx context.Context, p, name string) error {
	return o.Call(ctx, "/api/fs/rename", map[string]any{"path": p, "name": name}, nil)
}
func (o *OpenList) Copy(ctx context.Context, src, dst string, names []string) error {
	return o.Call(ctx, "/api/fs/copy", map[string]any{"src_dir": src, "dst_dir": dst, "names": names}, nil)
}

// CopyUndone lists the names of the copy tasks still running (each task name mentions the file).
func (o *OpenList) CopyUndone(ctx context.Context) []string {
	ts, err := o.Tasks(ctx, "copy", false)
	if err != nil {
		return nil
	}
	var out []string
	for _, t := range ts {
		if n, ok := t["name"].(string); ok {
			out = append(out, n)
		}
	}
	return out
}

func (o *OpenList) Remove(ctx context.Context, dir string, names []string) error {
	return o.Call(ctx, "/api/fs/remove", map[string]any{"dir": dir, "names": names}, nil)
}

// Put writes a file (library = OpenList local storage).
func (o *OpenList) Put(ctx context.Context, p string, content []byte) error {
	for attempt := 0; attempt < 2; attempt++ {
		t, err := o.tok(ctx)
		if err != nil {
			return err
		}
		req, _ := http.NewRequest("PUT", o.URL+"/api/fs/put", bytes.NewReader(content))
		req.Header.Set("Authorization", t)
		req.Header.Set("File-Path", url.PathEscape(p))
		req.Header.Set("As-Task", "false")
		req.Header.Set("content-type", "application/octet-stream")
		var r struct {
			Code    int
			Message string
		}
		if err := httpx.Do(ctx, nil, req, time.Duration(60+len(content)/50_000)*time.Second, &r); err != nil {
			return fmt.Errorf("OpenList put %s: %v", p, err)
		}
		if r.Code == 401 && attempt == 0 {
			o.mu.Lock()
			o.token = ""
			o.mu.Unlock()
			continue
		}
		if r.Code != 200 {
			return fmt.Errorf("OpenList put %s: %s", p, r.Message)
		}
		return nil
	}
	return nil
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// SignURL is the /d link (with sign): public=true for strm (Emby / go-emby2openlist read it), false for ourselves.
func (o *OpenList) SignURL(ctx context.Context, p string, public bool) (string, error) {
	e, err := o.GetEntry(ctx, p)
	if err != nil {
		return "", err
	}
	base := o.URL
	if public {
		base = o.Public
	}
	u := base + "/d" + escapePath(p)
	if e != nil && e.Sign != "" {
		u += "?sign=" + e.Sign
	}
	return u, nil
}

// Read a file (optionally a byte range).
func (o *OpenList) Read(ctx context.Context, p string, rng string) ([]byte, error) {
	u, err := o.SignURL(ctx, p, false)
	if err != nil {
		return nil, err
	}
	req, _ := http.NewRequest("GET", u, nil)
	req.Header.Set("User-Agent", UA)
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	var b []byte
	if err := httpx.Do(ctx, nil, req, 120*time.Second, &b); err != nil {
		return nil, fmt.Errorf("读取失败 %s: %v", p, err)
	}
	return b, nil
}

var strmRx = regexp.MustCompile(`^https?://[^/]+/d(/[^?]+)`)

// RemoteOfStrm reads a strm and returns the OpenList path it points at.
func (o *OpenList) RemoteOfStrm(ctx context.Context, stub string) string {
	b, err := o.Read(ctx, stub, "")
	if err != nil {
		return ""
	}
	m := strmRx.FindStringSubmatch(strings.TrimSpace(string(b)))
	if m == nil {
		return ""
	}
	p, _ := url.PathUnescape(m[1])
	return p
}

// Tasks lists OpenList task groups (copy / upload / offline_download / offline_download_transfer).
func (o *OpenList) Tasks(ctx context.Context, kind string, done bool) ([]map[string]any, error) {
	t, err := o.tok(ctx)
	if err != nil {
		return nil, err
	}
	which := "undone"
	if done {
		which = "done"
	}
	var r struct {
		Code int
		Data []map[string]any
	}
	err = httpx.GetJSON(ctx, o.URL+"/api/task/"+kind+"/"+which, map[string]string{"Authorization": t}, 30*time.Second, &r)
	return r.Data, err
}

// ---------- 115 ----------

type Cloud115 struct {
	Cookie string
	client *http.Client
	mu     sync.Mutex // serial submits: 115 answers 无响应 to bursts
}

func NewCloud115(cookie, proxyURL string) *Cloud115 {
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, TLSHandshakeTimeout: 30 * time.Second, ResponseHeaderTimeout: 60 * time.Second}
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil {
			if strings.HasPrefix(u.Scheme, "socks5") {
				if d, err := proxy.FromURL(u, proxy.Direct); err == nil {
					if cd, ok := d.(proxy.ContextDialer); ok {
						tr.DialContext = cd.DialContext
					}
					tr.Proxy = nil
				}
			} else {
				tr.Proxy = http.ProxyURL(u)
			}
		}
	}
	return &Cloud115{Cookie: strings.TrimSpace(cookie), client: &http.Client{Transport: tr}}
}

func (c *Cloud115) Configured() bool { return c.Cookie != "" }

// SetHTTPClient replaces the HTTP client (tests route the 115 hosts to a local fake).
func (c *Cloud115) SetHTTPClient(h *http.Client) { c.client = h }

// 90 s hard deadline per call: through a SOCKS tunnel a TLS handshake can hang with no timeout in effect.
func (c *Cloud115) req(ctx context.Context, u string, form url.Values) (map[string]any, error) {
	if !c.Configured() {
		return nil, httpx.Errf(503, "没有配置 115（COOKIE_115）")
	}
	method, var_body := "GET", io.Reader(nil)
	if form != nil {
		method, var_body = "POST", strings.NewReader(form.Encode())
	}
	req, _ := http.NewRequest(method, u, var_body)
	req.Header.Set("Cookie", c.Cookie)
	req.Header.Set("User-Agent", UA)
	if form != nil {
		req.Header.Set("content-type", "application/x-www-form-urlencoded")
	}
	var b []byte
	if err := httpx.Do(ctx, c.client, req, 90*time.Second, &b); err != nil {
		return nil, fmt.Errorf("115 请求失败：%v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		s := string(b)
		if len(s) > 80 {
			s = s[:80]
		}
		return nil, fmt.Errorf("115 返回非 JSON（cookie 失效？）：%s", s)
	}
	return out, nil
}

func num(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		var f float64
		fmt.Sscan(x, &f)
		return f
	case json.Number:
		f, _ := x.Float64()
		return f
	}
	return 0
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return fmt.Sprintf("%.0f", x)
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

// Space returns {total, used, remain} bytes.
func (c *Cloud115) Space(ctx context.Context) (map[string]int64, error) {
	d, err := c.req(ctx, "https://webapi.115.com/files/index_info", nil)
	if err != nil {
		return nil, err
	}
	data, _ := d["data"].(map[string]any)
	si, _ := data["space_info"].(map[string]any)
	if si == nil {
		return nil, fmt.Errorf("115 空间信息格式不对")
	}
	size := func(k string) int64 {
		m, _ := si[k].(map[string]any)
		return int64(num(m["size"]))
	}
	return map[string]int64{"total": size("all_total"), "used": size("all_use"), "remain": size("all_remain")}, nil
}

// MkdirP creates each level and returns the last cid. path is inside 115 (no /115 prefix).
func (c *Cloud115) MkdirP(ctx context.Context, p string) (string, error) {
	cid, cur := "0", ""
	for _, part := range strings.Split(strings.Trim(p, "/"), "/") {
		cur += "/" + part
		r, err := c.req(ctx, "https://webapi.115.com/files/getid?path="+url.QueryEscape(cur), nil)
		if err != nil {
			return "", err
		}
		got := str(r["id"])
		if got == "0" || got == "" {
			r, err := c.req(ctx, "https://webapi.115.com/files/add", url.Values{"pid": {cid}, "cname": {part}})
			if err != nil {
				return "", err
			}
			got = str(r["cid"])
		}
		cid = got
	}
	return cid, nil
}

var uidRx = regexp.MustCompile(`UID=(\d+)`)

func (c *Cloud115) sign(ctx context.Context) (url.Values, error) {
	sp, err := c.req(ctx, "https://115.com/?ct=offline&ac=space", nil)
	if err != nil {
		return nil, err
	}
	uid := ""
	if m := uidRx.FindStringSubmatch(c.Cookie); m != nil {
		uid = m[1]
	}
	return url.Values{"uid": {uid}, "sign": {str(sp["sign"])}, "time": {str(sp["time"])}}, nil
}

// OfflineAdd submits a magnet into folder cid; errcode 10008 (already exists) counts as success.
func (c *Cloud115) OfflineAdd(ctx context.Context, link, cid string) (bool, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, err := c.sign(ctx)
	if err != nil {
		return false, err.Error()
	}
	s.Set("url", link)
	s.Set("wp_path_id", cid)
	r, err := c.req(ctx, "https://115.com/web/lixian/?ct=lixian&ac=add_task_url", s)
	if err != nil {
		return false, err.Error()
	}
	ok, _ := r["state"].(bool)
	if num(r["errcode"]) == 10008 {
		ok = true
	}
	return ok, str(r["error_msg"])
}

// OfflineTask is one 115 offline task.
type OfflineTask struct {
	InfoHash    string  `json:"info_hash"`
	Name        string  `json:"name"`
	Size        float64 `json:"size"`
	PercentDone float64 `json:"percentDone"`
	Status      int     `json:"status"` // 0/1 running, 2 done, -1 failed
	Rate        float64 `json:"rateDownload"`
	Peers       int     `json:"peers"`
	AddTime     int64   `json:"add_time"`
	LastUpdate  int64   `json:"last_update"`
	FileID      string  `json:"file_id"`
	Path        string  `json:"wp_path_id"`
}

// tasksMaxPages caps how far Tasks pages looking for wanted hashes.
const tasksMaxPages = 30

// Tasks returns {info_hash: task} over the first pages, and further while a wanted hash is still missing. 115 answers
// a hash it already has with 「任务已存在」 and leaves the task where it was first added (the list runs newest
// first), so a re-submitted old release can sit well past the first pages.
func (c *Cloud115) Tasks(ctx context.Context, pages int, want ...string) (map[string]OfflineTask, error) {
	s, err := c.sign(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]OfflineTask{}
	missing := func() bool {
		for _, h := range want {
			if _, ok := out[strings.ToLower(h)]; !ok {
				return true
			}
		}
		return false
	}
	for page := 1; page <= tasksMaxPages && (page <= pages || missing()); page++ {
		f := url.Values{}
		for k, v := range s {
			f[k] = v
		}
		f.Set("page", fmt.Sprint(page))
		r, err := c.req(ctx, "https://115.com/web/lixian/?ct=lixian&ac=task_lists", f)
		if err != nil {
			return nil, err
		}
		list, _ := r["tasks"].([]any)
		for _, x := range list {
			t, _ := x.(map[string]any)
			if t == nil {
				continue
			}
			ot := OfflineTask{InfoHash: strings.ToLower(str(t["info_hash"])), Name: str(t["name"]), Size: num(t["size"]),
				PercentDone: num(t["percentDone"]), Status: int(num(t["status"])), Rate: num(t["rateDownload"]), Peers: int(num(t["peers"])),
				AddTime: int64(num(t["add_time"])), LastUpdate: int64(num(t["last_update"])), FileID: str(t["file_id"]), Path: str(t["wp_path_id"])}
			out[ot.InfoHash] = ot
		}
		if float64(page) >= max(1, num(r["page_count"])) {
			break
		}
	}
	return out, nil
}

func (c *Cloud115) TaskDel(ctx context.Context, hash string) error {
	s, err := c.sign(ctx)
	if err != nil {
		return err
	}
	s.Set("hash[0]", hash)
	_, err = c.req(ctx, "https://115.com/web/lixian/?ct=lixian&ac=task_del", s)
	return err
}

// ---------- qBittorrent ----------

type QBit struct {
	URL, User, Pass string
	mu              sync.Mutex
	client          *http.Client
}

func NewQBit(u, user, pass string) *QBit {
	return &QBit{URL: strings.TrimRight(u, "/"), User: user, Pass: pass}
}

func (q *QBit) Configured() bool { return q.URL != "" }

func (q *QBit) session(ctx context.Context) (*http.Client, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.client != nil {
		return q.client, nil
	}
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar, Timeout: 60 * time.Second}
	req, _ := http.NewRequestWithContext(ctx, "POST", q.URL+"/api/v2/auth/login", strings.NewReader(url.Values{"username": {q.User}, "password": {q.Pass}}.Encode()))
	req.Header.Set("content-type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", q.URL)
	res, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("qBittorrent 登录失败：%v", err)
	}
	res.Body.Close()
	q.client = c
	return c, nil
}

func (q *QBit) do(ctx context.Context, method, p string, form url.Values) (*http.Response, error) {
	if !q.Configured() {
		return nil, httpx.Errf(503, "没有配置 qBittorrent（QB_URL）")
	}
	for attempt := 0; attempt < 2; attempt++ {
		c, err := q.session(ctx)
		if err != nil {
			return nil, err
		}
		var req *http.Request
		if method == "GET" {
			req, _ = http.NewRequestWithContext(ctx, "GET", q.URL+p+"?"+form.Encode(), nil)
		} else {
			req, _ = http.NewRequestWithContext(ctx, "POST", q.URL+p, strings.NewReader(form.Encode()))
			req.Header.Set("content-type", "application/x-www-form-urlencoded")
		}
		req.Header.Set("Referer", q.URL)
		res, err := c.Do(req)
		if err != nil {
			return nil, err
		}
		if res.StatusCode == 403 && attempt == 0 {
			res.Body.Close()
			q.mu.Lock()
			q.client = nil
			q.mu.Unlock()
			continue
		}
		return res, nil
	}
	return nil, fmt.Errorf("qBittorrent 登录失效")
}

func (q *QBit) Get(ctx context.Context, p string, params url.Values, out any) error {
	res, err := q.do(ctx, "GET", p, params)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return json.NewDecoder(res.Body).Decode(out)
}

func (q *QBit) Post(ctx context.Context, p string, form url.Values) (int, error) {
	res, err := q.do(ctx, "POST", p, form)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	return res.StatusCode, nil
}

// Pause / resume: qB 5.x stop/start, 4.x pause/resume.
func (q *QBit) Pause(ctx context.Context, hashes string, pause bool) {
	names := []string{"start", "resume"}
	if pause {
		names = []string{"stop", "pause"}
	}
	for _, n := range names {
		if code, _ := q.Post(ctx, "/api/v2/torrents/"+n, url.Values{"hashes": {hashes}}); code == 200 {
			return
		}
	}
	slog.Warn("qb pause/resume failed", "mod", "qb", "pause", pause)
}
