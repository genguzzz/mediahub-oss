package adult

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/proxy"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog"
	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

const (
	seriesColl  = "hentai"         // one doc per series: library folder, Bangumi identity, episodes
	catalogKey  = "hentai_catalog" // settings doc: the follow list
	bgmRetry    = 86400            // an unidentified series is searched again after a day
	rssEvery    = 30 * 60
	searchEvery = 86400
)

// Bgm: a Bangumi subject.
type Bgm struct {
	ID     int    `json:"id"`
	Name   string `json:"name"`
	NameCN string `json:"name_cn"`
	Date   string `json:"date,omitempty"`
}

type epRec struct {
	Hash  string `json:"hash"`
	Title string `json:"title"`
	Added int64  `json:"added"`
}

// Series: what ingest knows about one 里番 series.
type Series struct {
	Folder   string           `json:"folder"` // 115 folder under <root>/里番
	Lib      string           `json:"lib"`    // library folder under <lib>/里番 (「名 [bangumiid=N]」 once identified)
	Season   int              `json:"season"`
	Bgm      *Bgm             `json:"bgm,omitempty"`
	Aliases  []string         `json:"aliases,omitempty"`
	Episodes map[string]epRec `json:"episodes"`
	Added    int64            `json:"added"`
	BgmTried int64            `json:"bgm_tried,omitempty"`
	Names    []string         `json:"names,omitempty"` // Japanese names from release titles: the strm step only has the romaji series name
}

// CatalogEntry: a followed series (Japanese title best; a Chinese one works).
type CatalogEntry struct {
	Title   string `json:"title"`
	CNTitle string `json:"cn_title,omitempty"`
	Source  string `json:"source,omitempty"`
	Added   int64  `json:"added,omitempty"`
}

type catalogDoc struct {
	Series     []CatalogEntry `json:"series"`
	Updated    int64          `json:"updated,omitempty"`
	LastRSS    int64          `json:"last_rss,omitempty"`
	LastSearch int64          `json:"last_search,omitempty"`
	Seen       []string       `json:"seen,omitempty"` // sukebei hashes already looked at
}

// Hentai: 里番 ingest.
type Hentai struct {
	p        *pipeline.Pipeline
	ol       *clients.OpenList
	emby     *emby.Client
	st       *store.Store
	token    string // BANGUMI_TOKEN (optional): direct API search with Japanese names
	flare    string // FlareSolverr (AniDB sits behind Cloudflare)
	anidbPx  string // AniDB refuses data-centre addresses: a home-line SOCKS proxy (PROXY_115)
	cacheDir string
	Auto     bool // HENTAI_AUTO: follow list + sukebei RSS ingest on their own

	mu      sync.Mutex // series docs: read-modify-write
	libID   string
	anidbMu sync.Mutex
	anidbAt time.Time
	anidb   map[string]string
	http    *http.Client
}

func NewHentai(p *pipeline.Pipeline, ol *clients.OpenList, em *emby.Client, st *store.Store, token, flare, anidbProxy, cacheDir string, auto bool) *Hentai {
	h := &Hentai{p: p, ol: ol, emby: em, st: st, token: token, flare: flare, anidbPx: anidbProxy, cacheDir: cacheDir, Auto: auto,
		http: &http.Client{Timeout: 30 * time.Second}}
	p.SetKind("hentai", h)
	return h
}

func (h *Hentai) libOL() string  { return h.p.LibOL() + "/里番" }
func (h *Hentai) remote() string { return h.p.Root() + "/里番" }

// ---------- state ----------

func (h *Hentai) all() map[string]*Series {
	raw, err := h.st.All(seriesColl)
	out := map[string]*Series{}
	if err != nil {
		slog.Warn("hentai state read failed", "mod", "hentai", "err", err)
		return out
	}
	for k, v := range raw {
		var s Series
		if json.Unmarshal(v, &s) == nil {
			if s.Episodes == nil {
				s.Episodes = map[string]epRec{}
			}
			out[k] = &s
		}
	}
	return out
}

func (h *Hentai) save(key string, s *Series) {
	if err := h.st.Put(seriesColl, key, s); err != nil {
		slog.Warn("hentai state write failed", "mod", "hentai", "series", key, "err", err)
	}
}

func (h *Hentai) catalog() *catalogDoc {
	var c catalogDoc
	_ = h.st.Get("settings", catalogKey, &c)
	return &c
}

func (h *Hentai) saveCatalog(c *catalogDoc) {
	if len(c.Seen) > 4000 {
		c.Seen = c.Seen[len(c.Seen)-4000:]
	}
	if err := h.st.Put("settings", catalogKey, c); err != nil {
		slog.Warn("hentai catalog write failed", "mod", "hentai", "err", err)
	}
}

// find: the series doc whose key or alias normalises to name.
func find(all map[string]*Series, name string) (string, *Series) {
	n := Norm(name)
	for k, s := range all {
		if k == name || Norm(k) == n {
			return k, s
		}
	}
	for k, s := range all {
		for _, a := range s.Aliases {
			if a == name || Norm(a) == n {
				return k, s
			}
		}
	}
	return "", nil
}

// ---------- Bangumi ----------

func (h *Hentai) hentaiLib(ctx context.Context) string {
	if h.libID != "" {
		return h.libID
	}
	vf, err := h.emby.VirtualFolders(ctx)
	if err != nil {
		slog.Warn("emby folders failed", "mod", "hentai", "err", err)
		return ""
	}
	for _, f := range vf {
		if f.Name == "里番" {
			h.libID = f.ItemID
		}
	}
	return h.libID
}

// remoteSearch: Emby's Bangumi plugin (it holds an account that sees NSFW subjects); its results carry only the
// Chinese name.
func (h *Hentai) remoteSearch(ctx context.Context, info map[string]any, itemID string) ([]Bgm, error) {
	if !h.emby.Configured() {
		return nil, nil
	}
	if itemID == "" {
		itemID = h.hentaiLib(ctx)
	}
	var res []struct {
		Name         string
		PremiereDate string
		ProviderIds  map[string]string
	}
	if err := h.emby.Send(ctx, "POST", "/Items/RemoteSearch/Series", nil,
		map[string]any{"SearchInfo": info, "ItemId": itemID, "SearchProviderName": "Bangumi"}, &res); err != nil {
		return nil, err
	}
	var out []Bgm
	for _, r := range res {
		if id, _ := strconv.Atoi(r.ProviderIds["Bangumi"]); id > 0 {
			out = append(out, Bgm{ID: id, Name: r.Name, NameCN: r.Name, Date: cutS(r.PremiereDate, 10)})
		}
	}
	return out, nil
}

func (h *Hentai) getJSON(ctx context.Context, method, u string, body any, hdr map[string]string, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, u, rd)
	req.Header.Set("User-Agent", "mediahub-server/1.0")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := h.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("%s 返回 %d", req.URL.Host, res.StatusCode)
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// bgmPublic: Bangumi's old public search (no token; includes R18 subjects, with Japanese names).
func (h *Hentai) bgmPublic(ctx context.Context, kw string) ([]Bgm, error) {
	var r struct {
		List []Bgm `json:"list"`
	}
	err := h.getJSON(ctx, "GET", "https://api.bgm.tv/search/subject/"+url.PathEscape(kw)+"?type=2&responseGroup=small&max_results=10", nil, nil, &r)
	return r.List, err
}

func (h *Hentai) bgmAPI(ctx context.Context, kw string) ([]Bgm, error) {
	var r struct {
		Data []Bgm `json:"data"`
	}
	err := h.getJSON(ctx, "POST", "https://api.bgm.tv/v0/search/subjects?limit=10", map[string]any{"keyword": kw, "filter": map[string]any{"type": []int{2}}},
		map[string]string{"Authorization": "Bearer " + h.token}, &r)
	return r.Data, err
}

func best(t string, cands []Bgm) *Bgm {
	var top *Bgm
	sc := 0.0
	for i := range cands {
		if s := Score(t, []string{cands[i].Name, cands[i].NameCN}); s > sc {
			top, sc = &cands[i], s
		}
	}
	if sc >= matchMin {
		return top
	}
	return nil
}

// Identify: Bangumi subject for these titles. With BANGUMI_TOKEN the API (Japanese names compared exactly);
// otherwise Emby's Bangumi plugin, then Bangumi's public search. Romaji-only names go through AniDB / hanime to
// their Japanese title first (Bangumi does not know romaji).
func (h *Hentai) Identify(ctx context.Context, titles ...string) *Bgm {
	var jp []string
	for _, t := range titles {
		if t != "" && !policy.Match(kanaKanji, t) {
			if j := h.anidbJP(ctx, t); j != "" {
				jp = append(jp, j)
			} else if j := catalog.HanimeJapanese(t, Norm); j != "" {
				jp = append(jp, j)
			}
		}
	}
	var heads []string // the main title alone: subtitles differ between sites
	for _, j := range jp {
		if hd := policy.Split(`\s*[～~〜:：(（「]\s*|\s+`, j)[0]; len([]rune(hd)) >= 3 {
			heads = append(heads, hd)
		}
	}
	seen := map[string]bool{}
	for _, t := range append(append(jp, heads...), titles...) {
		t = strings.TrimSpace(policy.Replace(`\s*\((?:19|20)\d\d\)\s*$`, t, ""))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		var cands []Bgm
		var err error
		if h.token != "" {
			cands, err = h.bgmAPI(ctx, t)
		} else {
			cands, err = h.remoteSearch(ctx, map[string]any{"Name": t}, "")
		}
		if err != nil {
			slog.Warn("bangumi search failed", "mod", "hentai", "q", cutS(t, 30), "err", err)
		} else if b := best(t, cands); b != nil {
			return b
		}
		if h.token == "" {
			pub, err := h.bgmPublic(ctx, t)
			if err != nil {
				slog.Warn("bangumi public search failed", "mod", "hentai", "q", cutS(t, 30), "err", err)
			} else if b := best(t, pub); b != nil {
				return b
			}
		}
	}
	return nil
}

// Subject: a Bangumi subject by id (public API; R18 subjects through Emby's plugin).
func (h *Hentai) Subject(ctx context.Context, id int) *Bgm {
	var b Bgm
	if err := h.getJSON(ctx, "GET", fmt.Sprintf("https://api.bgm.tv/subject/%d?responseGroup=small", id), nil, nil, &b); err == nil && b.ID == id {
		return &b
	}
	res, err := h.remoteSearch(ctx, map[string]any{"ProviderIds": map[string]string{"Bangumi": strconv.Itoa(id)}}, "")
	if err != nil {
		slog.Warn("bangumi subject via emby failed", "mod", "hentai", "id", id, "err", err)
	}
	for _, r := range res {
		if r.ID == id {
			return &r
		}
	}
	return nil
}

func libName(b *Bgm, fallback string) string {
	if b == nil {
		return Safe(fallback)
	}
	return fmt.Sprintf("%s [bangumiid=%d]", Safe(tern(b.NameCN != "", b.NameCN, b.Name)), b.ID)
}

// ---------- AniDB ----------

// anidbJP: romaji / English → the official Japanese title (AniDB's daily title dump, fetched at most once a day
// through FlareSolverr; AniDB refuses data-centre addresses, so the home-line proxy).
func (h *Hentai) anidbJP(ctx context.Context, name string) string {
	idx := h.anidbIndex(ctx)
	n := Norm(name)
	if len([]rune(n)) < 5 || len(idx) == 0 {
		return ""
	}
	if j := idx[n]; j != "" {
		return j
	}
	if len([]rune(n)) >= 6 {
		hits := map[string]bool{}
		for k, j := range idx {
			if strings.HasPrefix(k, n) {
				hits[j] = true
			}
		}
		if len(hits) == 1 {
			for j := range hits {
				return j
			}
		}
	}
	return ""
}

func (h *Hentai) anidbIndex(ctx context.Context) map[string]string {
	h.anidbMu.Lock()
	defer h.anidbMu.Unlock()
	if h.anidb != nil && time.Since(h.anidbAt) < 24*time.Hour {
		return h.anidb
	}
	f := filepath.Join(h.cacheDir, "anidb-titles.json")
	if st, err := os.Stat(f); err == nil && time.Since(st.ModTime()) < 24*time.Hour {
		if b, err := os.ReadFile(f); err == nil && json.Unmarshal(b, &h.anidb) == nil {
			h.anidbAt = st.ModTime()
			return h.anidb
		}
	}
	if h.flare == "" {
		return h.anidb
	}
	idx, err := h.anidbFetch(ctx)
	if err != nil {
		slog.Warn("AniDB title index update failed", "mod", "hentai", "err", err)
		h.anidbAt = time.Now().Add(-23 * time.Hour) // try again in an hour
		return h.anidb
	}
	h.anidb, h.anidbAt = idx, time.Now()
	if b, err := json.Marshal(idx); err == nil {
		_ = os.MkdirAll(h.cacheDir, 0o755)
		_ = os.WriteFile(f, b, 0o644)
	}
	slog.Info("AniDB title index updated", "mod", "hentai", "names", len(idx))
	return idx
}

func (h *Hentai) anidbFetch(ctx context.Context) (map[string]string, error) {
	fl := h.flare
	if !strings.HasSuffix(fl, "/v1") {
		fl += "/v1"
	}
	body := map[string]any{"cmd": "request.get", "url": "https://anidb.net/", "maxTimeout": 120000}
	if h.anidbPx != "" {
		body["proxy"] = map[string]string{"url": strings.Replace(h.anidbPx, "socks5h://", "socks5://", 1)}
	}
	var sol struct {
		Solution struct {
			UserAgent string `json:"userAgent"`
			Cookies   []struct{ Name, Value string }
		} `json:"solution"`
	}
	cctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	if err := h.getJSON(cctx, "POST", fl, body, nil, &sol); err != nil {
		return nil, fmt.Errorf("FlareSolverr：%w", err)
	}
	var ck []string
	for _, c := range sol.Solution.Cookies {
		ck = append(ck, c.Name+"="+c.Value)
	}
	cl := &http.Client{Timeout: 120 * time.Second}
	if h.anidbPx != "" {
		if u, err := url.Parse(h.anidbPx); err == nil {
			if d, err := proxy.FromURL(u, proxy.Direct); err == nil {
				if cd, ok := d.(proxy.ContextDialer); ok {
					cl.Transport = &http.Transport{DialContext: cd.DialContext}
				}
			}
		}
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", "https://anidb.net/api/anime-titles.xml.gz", nil)
	req.Header.Set("User-Agent", tern(sol.Solution.UserAgent != "", sol.Solution.UserAgent, "Mozilla/5.0"))
	req.Header.Set("Cookie", strings.Join(ck, "; "))
	res, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("AniDB 标题文件返回 %d", res.StatusCode)
	}
	zr, err := gzip.NewReader(res.Body)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Anime []struct {
			Titles []struct {
				Lang string `xml:"http://www.w3.org/XML/1998/namespace lang,attr"`
				Type string `xml:"type,attr"`
				Text string `xml:",chardata"`
			} `xml:"title"`
		} `xml:"anime"`
	}
	if err := xml.NewDecoder(zr).Decode(&doc); err != nil {
		return nil, err
	}
	idx := map[string]string{}
	for _, a := range doc.Anime {
		ja := ""
		for _, t := range a.Titles {
			if t.Lang == "ja" && t.Type == "official" {
				ja = strings.TrimSpace(t.Text)
				break
			}
		}
		if ja == "" {
			for _, t := range a.Titles {
				if t.Lang == "ja" {
					ja = strings.TrimSpace(t.Text)
					break
				}
			}
		}
		if ja == "" {
			continue
		}
		for _, t := range a.Titles {
			if (t.Lang == "x-jat" || t.Lang == "en") && strings.TrimSpace(t.Text) != "" {
				if k := Norm(t.Text); idx[k] == "" {
					idx[k] = ja
				}
			}
		}
	}
	return idx, nil
}

// ---------- series ----------

// entry: the series doc for key, made (and identified) when new. A new name with the Bangumi id of a known series
// becomes that series' alias (a Japanese release name vs a Chinese catalog name).
func (h *Hentai) entry(ctx context.Context, all map[string]*Series, key string, titles ...string) (string, *Series) {
	if k, s := find(all, key); s != nil {
		return k, s
	}
	b := h.Identify(ctx, titles...)
	if b != nil {
		for k, s := range all {
			if s.Bgm != nil && s.Bgm.ID == b.ID {
				s.Aliases = append(s.Aliases, key)
				return k, s
			}
		}
	}
	name := libName(b, key)
	s := &Series{Folder: name, Lib: name, Season: 1, Episodes: map[string]epRec{}, Added: time.Now().Unix(), BgmTried: time.Now().Unix(), Bgm: b}
	all[key] = s
	if b != nil {
		slog.Info("hentai identified", "mod", "hentai", "lib", name, "from", cutS(strings.Join(titles, " | "), 80))
	}
	return key, s
}

// ensureLib: the library folder; an unidentified series is searched again once a day (force = a manual submit,
// search now), and once found its strm move to the new folder (the old one goes to .hentai-relib-backup).
// Japanese names seen in release titles are kept on the series: Bangumi has no romaji names, and later calls
// (the strm step) only know the romaji series name.
func (h *Hentai) ensureLib(ctx context.Context, s *Series, force bool, titles ...string) string {
	if s.Lib == "" {
		s.Lib = s.Folder
	}
	for _, t := range titles {
		if t != "" && policy.Match(kanaKanji, t) && !slices.Contains(s.Names, t) {
			s.Names = append(s.Names, t)
		}
	}
	if s.Bgm != nil || (!force && time.Now().Unix()-s.BgmTried < bgmRetry) {
		return s.Lib
	}
	s.BgmTried = time.Now().Unix()
	b := h.Identify(ctx, append(append([]string(nil), s.Names...), titles...)...)
	if b == nil {
		return s.Lib
	}
	s.Bgm = b
	if nl := libName(b, s.Lib); nl != s.Lib {
		if e, _ := h.ol.GetEntry(ctx, h.libOL()+"/"+s.Lib); e != nil {
			if err := h.moveLib(ctx, s.Lib, nl); err != nil {
				slog.Warn("hentai relib failed", "mod", "hentai", "old", s.Lib, "new", nl, "err", err)
				return s.Lib
			}
		}
		s.Lib = nl
	}
	return s.Lib
}

func (h *Hentai) moveLib(ctx context.Context, old, nl string) error {
	title := policy.Replace(`\s*\[bangumiid=\d+\]$`, nl, "")
	files, err := h.ol.Walk(ctx, h.libOL()+"/"+old)
	if err != nil {
		return err
	}
	for _, f := range files {
		m := policy.Find(`S(\d+)E(\d+)\.strm$`, f.Path)
		if m == nil {
			continue
		}
		sn, _ := strconv.Atoi(m[1])
		dst := fmt.Sprintf("%s/%s/Season %d/%s S%sE%s.strm", h.libOL(), nl, sn, title, m[1], m[2])
		if e, _ := h.ol.GetEntry(ctx, dst); e != nil {
			continue
		}
		b, err := h.ol.Read(ctx, f.Path, "")
		if err != nil {
			return err
		}
		_ = h.ol.Mkdir(ctx, dst[:strings.LastIndex(dst, "/")])
		if err := h.ol.Put(ctx, dst, b); err != nil {
			return err
		}
	}
	backup := h.p.LibOL()[:strings.LastIndex(h.p.LibOL(), "/")] + "/.hentai-relib-backup"
	_ = h.ol.Mkdir(ctx, backup)
	stamped := fmt.Sprintf("%s.%d", old, time.Now().Unix())
	if err := h.ol.Rename(ctx, h.libOL()+"/"+old, stamped); err != nil {
		return err
	}
	slog.Info("hentai folder renamed", "mod", "hentai", "old", old, "new", nl)
	return h.ol.Move(ctx, h.libOL(), backup, []string{stamped})
}

// existing: episodes already in the library folder.
func (h *Hentai) existing(ctx context.Context, lib string) map[int]bool {
	out := map[int]bool{}
	ds, err := h.ol.List(ctx, h.libOL()+"/"+lib, false)
	if err != nil {
		return out
	}
	for _, d := range ds {
		if !d.IsDir || !strings.HasPrefix(d.Name, "Season") {
			continue
		}
		fs, _ := h.ol.List(ctx, h.libOL()+"/"+lib+"/"+d.Name, false)
		for _, f := range fs {
			if m := policy.Find(`E(\d+)\.strm$`, f.Name); m != nil {
				n, _ := strconv.Atoi(m[1])
				out[n] = true
			}
		}
	}
	return out
}

// ---------- pipeline steps ----------

// Finish: identify the series (or wait: needs-id), then one strm per episode in the Bangumi-named folder.
func (h *Hentai) Finish(ctx context.Context, hash string, t *pipeline.Task, vids []clients.WalkItem) ([]string, int, error) {
	var ok []clients.WalkItem
	for _, v := range vids {
		// fansub groups often add a 「前作/」 folder (the previous work, another Bangumi subject)
		if !Rejected(v.Path, false) && !strings.Contains(strings.TrimPrefix(v.Path, t.Dir), "/前作/") {
			ok = append(ok, v)
		}
	}
	if len(ok) == 0 {
		return nil, 0, nil
	}
	floor := min(minHentai, 0.5*float64(ok[0].Size))
	var keep []clients.WalkItem
	for _, v := range ok {
		if float64(v.Size) >= floor {
			keep = append(keep, v)
		}
	}
	vids = keep
	series := first(t.Meta.Str("series"), t.Meta.Str("title"))
	h.mu.Lock()
	defer h.mu.Unlock()
	all := h.all()
	key, s := h.entry(ctx, all, series, series)
	lib := h.ensureLib(ctx, s, false, series)
	h.save(key, s)
	if s.Bgm == nil {
		// a folder named after the release would be guessed by name in Emby: wait for an identification instead
		t.Status, t.Done = "needs-id", time.Now().Unix()
		t.Meta["lib"] = lib
		h.p.Event(hash, "strm", "Bangumi 上找不到「"+series+"」：在任务详情里指定 Bangumi ID 后继续", "warn")
		h.p.Notify("❓ 里番待识别", first(t.Meta.Str("title"), t.Name, series)+"：Bangumi 没找到，请指定作品")
		return nil, 0, nil
	}
	season := max(s.Season, 1)
	have := h.existing(ctx, lib)
	title := strings.TrimSpace(policy.Replace(`\s*\[bangumiid=\d+\]$`, lib, ""))
	if i := strings.LastIndex(title, " ("); i > 0 {
		title = title[:i]
	}
	names := make([]string, len(vids))
	stems := map[string]bool{}
	three := false
	for i, v := range vids {
		names[i] = v.Path[strings.LastIndex(v.Path, "/")+1:]
		stems[strings.TrimSpace(policy.Replace(`\[[^\]]*\]|\.\w+$`, names[i], ""))] = true
		three = three || policy.Match(`中[編篇编]`, names[i])
	}
	// one episode in several subtitle versions (「[720P GB]…」「[720P BIG5]…」): the same name without tags; 简体 first
	same := false
	for st := range stems {
		same = len(stems) == 1 && len([]rune(st)) >= 4
	}
	if same && len(vids) > 1 {
		sort.SliceStable(vids, func(a, b int) bool {
			ga := policy.Match(`(?i)GB|简|CHS|SC`, vids[a].Path[strings.LastIndex(vids[a].Path, "/")+1:])
			gb := policy.Match(`(?i)GB|简|CHS|SC`, vids[b].Path[strings.LastIndex(vids[b].Path, "/")+1:])
			if ga != gb {
				return ga
			}
			return vids[a].Size > vids[b].Size
		})
	}
	metaEp, _ := t.Meta.Int("ep")
	var made []string
	kept := 0
	for _, v := range vids {
		name := v.Path[strings.LastIndex(v.Path, "/")+1:]
		ep := FileEp(name)
		if ep == 0 && metaEp > 0 && (len(vids) == 1 || same) {
			ep = metaEp
		}
		if ep == 0 && (len(vids) == 1 || same) {
			ep = 1
		}
		if ep == 2 && three && policy.Match(`[後后][編篇编]`, name) {
			ep = 3
		}
		if ep > 0 && have[ep] {
			kept++ // the library has this episode: another version, not "no video" (no blacklist)
		}
		if ep == 0 || have[ep] {
			continue
		}
		sdir := fmt.Sprintf("%s/%s/Season %d", h.libOL(), lib, season)
		_ = h.ol.Mkdir(ctx, sdir)
		stub := fmt.Sprintf("%s/%s S%02dE%02d.strm", sdir, title, season, ep)
		if err := h.p.WriteStrm(ctx, stub, v.Path); err != nil {
			return made, kept, err
		}
		have[ep] = true
		made = append(made, stub)
		if _, ok := s.Episodes[strconv.Itoa(ep)]; !ok {
			s.Episodes[strconv.Itoa(ep)] = epRec{Title: cutS(t.Name, 120), Added: time.Now().Unix()}
		}
		slog.Info("hentai strm", "mod", "hentai", "lib", lib, "ep", ep)
	}
	h.save(key, s)
	if len(made) > 0 {
		t.Meta["lib"] = lib
		if h.emby.Configured() {
			how := h.emby.Nudge(ctx, []string{h.p.EmbyPath(h.libOL() + "/" + lib)}, "Bangumi", strconv.Itoa(s.Bgm.ID), "Series")
			h.p.Event(hash, "emby", tern(how == "refresh", "已让 Emby 刷新这一部", "已通知 Emby 扫描新目录")+"，等待 Bangumi 刮削", "info")
		}
		h.p.Notify("🔞 里番入库", fmt.Sprintf("%s：%d 集，等待 Bangumi 刮削", lib, len(made)))
	}
	return made, kept, nil
}

func first(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// Folder: the series folder as Emby sees it.
func (h *Hentai) Folder(t *pipeline.Task) string {
	if lib := t.Meta.Str("lib"); lib != "" {
		return h.p.EmbyPath(h.libOL() + "/" + lib)
	}
	return ""
}

// Confirm: the series item in Emby has its Bangumi id and a poster. A folder whose [bangumiid=N] Emby did not take
// is identified by that id here (Emby pushed the item: the moment to do it).
func (h *Hentai) Confirm(ctx context.Context, hash string, t *pipeline.Task) (int64, string) {
	folder := h.Folder(t)
	if folder == "" || !h.emby.Configured() {
		return 0, ""
	}
	r, err := h.emby.Items(ctx, url.Values{"ParentId": {h.hentaiLib(ctx)}, "Recursive": {"true"}, "IncludeItemTypes": {"Series"}, "Fields": {"Path,ProviderIds"}})
	if err != nil {
		slog.Warn("emby check failed", "mod", "hentai", "err", err)
		return 0, ""
	}
	for _, it := range r.Items {
		if strings.TrimRight(it.Path, "/") != folder {
			continue
		}
		if h.FixItem(ctx, it) {
			h.p.Event(hash, "emby", "Emby 没按目录里的 bangumiid 识别，已按 ID 重新识别", "warn")
			return 0, ""
		}
		if it.ProviderIds["Bangumi"] != "" && it.ImageTags["Primary"] != "" {
			return time.Now().Unix(), fmt.Sprintf("%s Bangumi %s", it.Name, it.ProviderIds["Bangumi"])
		}
	}
	return 0, ""
}

// FixItem: a 里番 series folder says [bangumiid=N] and Emby took another (or none) → identify it by N (what Emby's
// 识别 does). → applied.
func (h *Hentai) FixItem(ctx context.Context, it emby.Item) bool {
	m := policy.Find(`\[bangumiid=(\d+)\]`, it.Path)
	if m == nil || it.ProviderIds["Bangumi"] == m[1] {
		return false
	}
	var res []map[string]any
	if err := h.emby.Send(ctx, "POST", "/Items/RemoteSearch/Series", nil, map[string]any{"SearchInfo": map[string]any{"ProviderIds": map[string]string{"Bangumi": m[1]}},
		"ItemId": it.ID, "SearchProviderName": "Bangumi"}, &res); err != nil {
		slog.Warn("bangumi remote search failed", "mod", "hentai", "id", m[1], "err", err)
		return false
	}
	for _, r := range res {
		ids, _ := r["ProviderIds"].(map[string]any)
		if fmt.Sprint(ids["Bangumi"]) != m[1] {
			continue
		}
		if err := h.emby.Send(ctx, "POST", "/Items/RemoteSearch/Apply/"+it.ID, url.Values{"ReplaceAllImages": {"true"}}, r, nil); err != nil {
			slog.Warn("bangumi apply failed", "mod", "hentai", "id", m[1], "err", err)
			return false
		}
		slog.Info("hentai identified in emby", "mod", "hentai", "bangumi", m[1], "item", it.Name)
		return true
	}
	return false
}

// Unidentified: 里番 series in Emby without the folder's Bangumi id (健康检查).
func (h *Hentai) Unidentified(ctx context.Context) ([]map[string]any, error) {
	if !h.emby.Configured() || h.hentaiLib(ctx) == "" {
		return nil, nil
	}
	r, err := h.emby.Items(ctx, url.Values{"ParentId": {h.hentaiLib(ctx)}, "Recursive": {"true"}, "IncludeItemTypes": {"Series"}, "Fields": {"Path,ProviderIds"}})
	if err != nil {
		return nil, err
	}
	var bad []map[string]any
	for _, it := range r.Items {
		m := policy.Find(`\[bangumiid=(\d+)\]`, it.Path)
		switch {
		case m == nil:
			bad = append(bad, map[string]any{"id": it.ID, "title": it.Name, "detail": "目录没有 bangumiid，未识别", "emby": it.ID})
		case it.ProviderIds["Bangumi"] != m[1]:
			bad = append(bad, map[string]any{"id": it.ID, "title": it.Name, "detail": fmt.Sprintf("目录 bangumiid=%s，Emby 是 %s", m[1], tern(it.ProviderIds["Bangumi"] != "", it.ProviderIds["Bangumi"], "无")),
				"action": "identify"})
		}
	}
	return bad, nil
}

// FixByID: 健康检查's 识别 on one Emby item.
func (h *Hentai) FixByID(ctx context.Context, id string) bool {
	r, err := h.emby.Items(ctx, url.Values{"Ids": {id}, "Fields": {"Path,ProviderIds"}})
	if err != nil || len(r.Items) == 0 {
		return false
	}
	return h.FixItem(ctx, r.Items[0])
}

// ---------- submitting ----------

func (h *Hentai) submit(ctx context.Context, key string, s *Series, link, release, by string, ep int) (string, error) {
	dir := fmt.Sprintf("%s/%s/Season %d", h.remote(), s.Folder, max(s.Season, 1))
	meta := pipeline.Meta{"kind": "hentai", "title": s.Lib, "series": key, "lib": s.Lib,
		"pick": map[string]any{"by": by, "at": time.Now().Unix(), "title": cutS(release, 200)}}
	if ep > 0 {
		meta["ep"] = ep
	}
	return h.p.Submit(ctx, link, dir, release, meta)
}

// releaseSeries: a release title → (series name, episode from the title, other names worth a Bangumi search).
func releaseSeries(title string) (string, int, []string) {
	series, ep := ParseRelease(title)
	clean, alts := SeriesNames(title)
	if series == "" || strings.HasPrefix(series, "[") || len([]rune(series)) > len([]rune(clean)) {
		series = clean
	}
	series, _ = SplitVol(series)
	return series, ep, alts
}

// Submit: a chosen release (a search result or a magnet) ingested under its series. title = the release title or
// the series name.
func (h *Hentai) Submit(ctx context.Context, link, title string, ep int) map[string]any {
	series, rep, alts := releaseSeries(title)
	if series == "" || Rejected(title, false) {
		return map[string]any{"ok": false, "error": "认不出系列名或被排除"}
	}
	h.mu.Lock()
	all := h.all()
	key, s := h.entry(ctx, all, series, append([]string{series}, alts...)...)
	lib := h.ensureLib(ctx, s, true, append(alts, series)...)
	h.save(key, s)
	h.mu.Unlock()
	if ep == 0 {
		ep = FileEp(title)
	}
	if ep == 0 {
		ep = max(rep, 1)
	}
	hash, err := h.submit(ctx, key, s, link, title, "manual", ep)
	out := map[string]any{"ok": err == nil, "hash": hash, "series": key, "lib": lib, "ep": ep, "identified": s.Bgm != nil}
	if err != nil {
		out["error"] = err.Error()
		return out
	}
	h.mu.Lock()
	if cur := h.all()[key]; cur != nil {
		cur.Episodes[strconv.Itoa(ep)] = epRec{Hash: hash, Title: cutS(title, 120), Added: time.Now().Unix()}
		h.save(key, cur)
	}
	h.mu.Unlock()
	slog.Info("hentai submit", "mod", "hentai", "lib", lib, "ep", ep)
	return out
}

// SetBangumi: a person names the Bangumi subject of a task's series (Bangumi could not find it, or found the wrong
// one): the series moves to that folder and its waiting tasks make their strm.
func (h *Hentai) SetBangumi(ctx context.Context, hash string, id int) map[string]any {
	t := h.p.Get(hash)
	if t == nil || t.Meta.Str("kind") != "hentai" {
		return map[string]any{"ok": false, "error": "不是里番任务"}
	}
	b := h.Subject(ctx, id)
	if b == nil {
		return map[string]any{"ok": false, "error": fmt.Sprintf("Bangumi 取不到 %d", id)}
	}
	h.mu.Lock()
	all := h.all()
	series := first(t.Meta.Str("series"), t.Meta.Str("title"))
	key, s := find(all, series)
	if s == nil {
		key, s = series, &Series{Folder: Safe(series), Lib: Safe(series), Season: 1, Episodes: map[string]epRec{}, Added: time.Now().Unix()}
	}
	old := s.Lib
	s.Bgm, s.BgmTried = b, time.Now().Unix()
	nl := libName(b, old)
	if old != "" && old != nl {
		if e, _ := h.ol.GetEntry(ctx, h.libOL()+"/"+old); e != nil {
			if err := h.moveLib(ctx, old, nl); err != nil {
				h.mu.Unlock()
				return map[string]any{"ok": false, "error": "迁移库目录失败：" + err.Error()}
			}
		}
	}
	s.Lib = nl
	h.save(key, s)
	h.mu.Unlock()
	alias := map[string]bool{Norm(series): true, Norm(key): true}
	for _, a := range s.Aliases {
		alias[Norm(a)] = true
	}
	retried := 0
	title := strings.TrimSpace(policy.Replace(`\s*\[bangumiid=\d+\]$`, nl, ""))
	for th, tt := range h.p.Load() {
		if tt.Meta.Str("kind") != "hentai" || !alias[Norm(tt.Meta.Str("series"))] {
			continue
		}
		waiting := tt.Status == "needs-id"
		h.p.Mutate(th, func(c *pipeline.Task) bool {
			c.Meta["lib"], c.Meta["title"] = nl, title
			if waiting {
				c.Status = "uploaded" // ready to finish: the next round makes the strm
			}
			return true
		})
		if waiting {
			h.p.Event(th, "strm", fmt.Sprintf("已指定 Bangumi %d「%s」，重新生成 strm", id, title), "info")
			retried++
		}
	}
	if retried > 0 {
		h.p.Kick()
	}
	if h.emby.Configured() && old != nl {
		_ = h.emby.Updated(ctx, []string{h.p.EmbyPath(h.libOL() + "/" + nl), h.p.EmbyPath(h.libOL() + "/" + old)})
	}
	return map[string]any{"ok": true, "old": old, "lib": nl, "bgm": b, "retried": retried}
}

// ---------- follow list and sukebei (HENTAI_AUTO) ----------

func btihOf(magnet string) string { return strings.ToLower(indexer.Btih(magnet)) }

func (h *Hentai) catalogTitles(all map[string]*Series) map[string]bool {
	out := map[string]bool{}
	for _, c := range h.catalog().Series {
		for _, t := range []string{c.Title, c.CNTitle} {
			if t, _ = SplitVol(t); t != "" {
				out[strings.ToLower(t)] = true
				out[strings.ToLower(strings.TrimSpace(policy.Replace(`(?i)\s*(The Animation|Animation|OVA).*$`, t, "")))] = true
			}
		}
	}
	for k, s := range all {
		out[strings.ToLower(k)], out[strings.ToLower(s.Folder)] = true, true
	}
	delete(out, "")
	return out
}

func inCatalog(series string, titles map[string]bool) bool {
	s := strings.ToLower(strings.TrimSpace(series))
	short := strings.TrimSpace(policy.Replace(`\s*(the animation|animation|ova).*$`, s, ""))
	if titles[s] || titles[short] {
		return true
	}
	for c := range titles {
		if len([]rune(c)) >= 4 && (strings.Contains(s, c) || strings.Contains(c, s)) {
			return true
		}
	}
	return false
}

// RSS: sukebei's Art-Anime feed; only releases of followed series or of known 里番 studios are taken.
func (h *Hentai) RSS(ctx context.Context, force bool) (int, error) {
	c := h.catalog()
	if !force && time.Now().Unix()-c.LastRSS < rssEvery {
		return 0, nil
	}
	rows, err := indexer.Sukebei(ctx, "", catAnime)
	if err != nil {
		return 0, err
	}
	seen := map[string]bool{}
	for _, x := range c.Seen {
		seen[x] = true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	all := h.all()
	titles := h.catalogTitles(all)
	n := 0
	for _, r := range rows {
		hs := btihOf(r.Magnet)
		if hs == "" || seen[hs] {
			continue
		}
		seen[hs] = true
		c.Seen = append(c.Seen, hs)
		if r.Size < minHentai {
			continue
		}
		series, ep := ParseRelease(r.Title)
		if series == "" {
			continue
		}
		clean, alts := SeriesNames(r.Title)
		if strings.HasPrefix(series, "[") || len([]rune(series)) > len([]rune(clean)) {
			series = clean
		}
		series, vol := SplitVol(series)
		if e := FileEp(r.Title); e > 0 {
			ep = e
		} else if vol > 0 {
			ep = vol
		}
		if !inCatalog(series, titles) && !policy.Match(hentaiStudios, r.Title) {
			continue
		}
		key, s := h.entry(ctx, all, series, append([]string{series}, alts...)...)
		lib := h.ensureLib(ctx, s, false, append(alts, series)...)
		if _, ok := s.Episodes[strconv.Itoa(ep)]; ok || h.existing(ctx, lib)[ep] {
			h.save(key, s)
			continue
		}
		hash, err := h.submit(ctx, key, s, Magnet(hs), r.Title, "rss", ep)
		slog.Info("hentai rss", "mod", "hentai", "lib", lib, "ep", ep, "seeders", r.Seeders, "mb", int(r.Size/1e6), "ok", err == nil, "err", err)
		if err == nil {
			s.Episodes[strconv.Itoa(ep)] = epRec{Hash: hash, Title: cutS(r.Title, 120), Added: time.Now().Unix()}
			n++
		}
		h.save(key, s)
	}
	c.LastRSS = time.Now().Unix()
	h.saveCatalog(c)
	return n, nil
}

type rel struct {
	indexer.Row
	ep   int // 0 = a batch
	hash string
	hd   bool
}

// hentaiRel: a sukebei anime row as a release; ok=false: one the catalog search never takes (no hash, < 50 MB,
// no seeders, junk or excluded). A title without an episode number is episode vol (or 1) unless it is a batch.
func hentaiRel(r indexer.Row, vol int) (rel, bool) {
	hs := btihOf(r.Magnet)
	if len(hs) != 40 || r.Size < minHentai || r.Seeders < 1 || policy.Match(junkRx, r.Title) || Rejected(r.Title, false) {
		return rel{}, false
	}
	ep := FileEp(r.Title)
	if ep == 0 {
		ep = tern(policy.Match(`(?i)complete|batch|全話|全集|\d+\s*[-~]\s*\d+`, r.Title), 0, max(vol, 1))
	}
	return rel{Row: r, ep: ep, hash: hs, hd: policy.Match(`(?i)1080|FHD`, r.Title)}, true
}

// better: 1080p > seeders > size.
func (x rel) better(y rel) bool {
	return (x.hd && !y.hd) || (x.hd == y.hd && (x.Seeders > y.Seeders || (x.Seeders == y.Seeders && x.Size > y.Size)))
}

// releases: sukebei anime search → the best release per episode; 0 = a batch.
func releases(ctx context.Context, query string, vol int) ([]rel, error) {
	rows, err := indexer.Sukebei(ctx, query, catAnime)
	if err != nil {
		return nil, err
	}
	best := map[int]rel{}
	for _, r := range rows {
		x, ok := hentaiRel(r, vol)
		if b, seen := best[x.ep]; ok && (!seen || x.better(b)) {
			best[x.ep] = x
		}
	}
	var out []rel
	for _, r := range best {
		out = append(out, r)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ep < out[b].ep })
	return out, nil
}

// HentaiCandidates: every sukebei release of a series the catalog search would take: episode ep first, then
// batches, then other episodes, each group best first; Best = what the search would pick for ep.
func HentaiCandidates(ctx context.Context, series string, ep int) ([]Cand, error) {
	rows, err := indexer.Sukebei(ctx, series, catAnime)
	if err != nil {
		return nil, err
	}
	group := func(x rel) int {
		switch {
		case ep <= 0 || x.ep == ep:
			return 0
		case x.ep == 0:
			return 1
		}
		return 2
	}
	var rs []rel
	for _, r := range rows {
		if x, ok := hentaiRel(r, 0); ok {
			rs = append(rs, x)
		}
	}
	sort.SliceStable(rs, func(a, b int) bool {
		if ga, gb := group(rs[a]), group(rs[b]); ga != gb {
			return ga < gb
		}
		return rs[a].better(rs[b])
	})
	out := make([]Cand, len(rs))
	for i, x := range rs {
		out[i] = Cand{Row: x.Row, Ep: x.ep, Best: i == 0 && group(x) == 0, Tags: tern(x.ep == 0, []string{"合集"}, nil)}
	}
	return out, nil
}

// Search: the follow list searched on sukebei (once a day; series already complete are skipped). only: just these.
func (h *Hentai) Search(ctx context.Context, force bool, only []string) ([]string, error) {
	c := h.catalog()
	if !force && len(only) == 0 && time.Now().Unix()-c.LastSearch < searchEvery {
		return nil, nil
	}
	type group struct {
		jp, cn string
		vols   map[int]bool
		full   []string
	}
	groups := map[string]*group{}
	var order []string
	for _, e := range c.Series {
		jp, v := SplitVol(e.Title)
		cn, v2 := SplitVol(first(e.CNTitle, e.Title))
		g := groups[cn]
		if g == nil {
			g = &group{jp: jp, cn: cn, vols: map[int]bool{}}
			groups[cn] = g
			order = append(order, cn)
		}
		g.full = append(g.full, e.Title)
		if v > 0 || v2 > 0 {
			g.vols[max(v, v2)] = true
		}
	}
	if len(only) > 0 {
		keys := map[string]bool{}
		for _, x := range only {
			keys[Norm(x)] = true
		}
		var keep []string
		for _, k := range order {
			g := groups[k]
			hit := keys[Norm(k)] || keys[Norm(g.jp)]
			for _, f := range g.full {
				hit = hit || keys[Norm(f)]
			}
			if hit {
				keep = append(keep, k)
			}
		}
		order = keep
	}
	seen := map[string]bool{}
	for _, x := range c.Seen {
		seen[x] = true
	}
	var report []string
	h.mu.Lock()
	all := h.all()
	h.mu.Unlock()
	for _, key := range order {
		g := groups[key]
		bad := Rejected(g.cn, false)
		for _, f := range g.full {
			bad = bad || Rejected(f, false)
		}
		if bad {
			continue
		}
		ok, existing := find(all, key)
		if existing != nil && len(only) == 0 && len(g.vols) > 0 {
			have := h.existing(ctx, existing.Lib)
			done := len(have) > 0
			for v := range g.vols {
				done = done && have[v]
			}
			if done {
				continue
			}
		}
		vol := 0
		if len(g.vols) == 1 {
			for v := range g.vols {
				vol = v
			}
		}
		rs, err := releases(ctx, g.jp, vol)
		if err != nil {
			report = append(report, g.cn+"："+err.Error())
			continue
		}
		if len(rs) == 0 {
			report = append(report, g.cn+"：sukebei 没找到")
			continue
		}
		h.mu.Lock()
		all = h.all()
		k, s := ok, existing
		if s == nil {
			k, s = h.entry(ctx, all, key, g.jp, g.cn)
		}
		lib := h.ensureLib(ctx, s, false, g.jp, g.cn)
		h.save(k, s)
		h.mu.Unlock()
		have := h.existing(ctx, lib)
		for _, r := range rs {
			if _, got := s.Episodes[strconv.Itoa(r.ep)]; seen[r.hash] || got || (r.ep > 0 && have[r.ep]) {
				continue
			}
			hash, err := h.submit(ctx, k, s, Magnet(r.hash), r.Title, "catalog", r.ep)
			msg := fmt.Sprintf("%s %s [%dS %dMB]", lib, tern(r.ep > 0, fmt.Sprintf("E%02d", r.ep), "合集"), r.Seeders, int(r.Size/1e6))
			if err != nil {
				msg += " 失败：" + err.Error()
			} else {
				s.Episodes[strconv.Itoa(r.ep)] = epRec{Hash: hash, Title: cutS(r.Title, 120), Added: time.Now().Unix()}
			}
			slog.Info("hentai catalog search", "mod", "hentai", "result", msg)
			report = append(report, msg)
			seen[r.hash] = true
			c.Seen = append(c.Seen, r.hash)
		}
		h.mu.Lock()
		h.save(k, s)
		h.mu.Unlock()
	}
	if len(only) == 0 {
		c.LastSearch = time.Now().Unix()
	}
	cur := h.catalog()
	cur.Seen, cur.LastSearch = c.Seen, max(cur.LastSearch, c.LastSearch)
	h.saveCatalog(cur)
	return report, nil
}

// Follow adds titles to the follow list → the new ones.
func (h *Hentai) Follow(titles []string) []string {
	c := h.catalog()
	have := map[string]bool{}
	for _, e := range c.Series {
		have[e.Title] = true
	}
	var added []string
	for _, raw := range titles {
		t := strings.TrimSpace(regexp.MustCompile(`^\[中字後補\]\s*`).ReplaceAllString(raw, ""))
		if t != "" && !have[t] {
			c.Series = append(c.Series, CatalogEntry{Title: t, Source: "manual", Added: time.Now().Unix()})
			have[t] = true
			added = append(added, t)
		}
	}
	c.Updated = time.Now().Unix()
	h.saveCatalog(c)
	return added
}

// Status: the follow list and what the background jobs last did.
func (h *Hentai) Status() map[string]any {
	c := h.catalog()
	all := h.all()
	eps := 0
	for _, s := range all {
		eps += len(s.Episodes)
	}
	return map[string]any{"auto": h.Auto, "catalog": c.Series, "series": len(all), "episodes": eps, "lastRss": c.LastRSS, "lastSearch": c.LastSearch}
}

// Import: the plugin's state (hentai.downloaded, hentai_catalog.series), so identities and the follow list carry over.
func (h *Hentai) Import(downloaded map[string]*Series, cat []CatalogEntry) (int, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	all := h.all()
	n := 0
	for k, s := range downloaded {
		if s == nil || all[k] != nil {
			continue
		}
		if s.Episodes == nil {
			s.Episodes = map[string]epRec{}
		}
		if s.Lib == "" {
			s.Lib = s.Folder
		}
		h.save(k, s)
		n++
	}
	c := h.catalog()
	have := map[string]bool{}
	for _, e := range c.Series {
		have[e.Title] = true
	}
	m := 0
	for _, e := range cat {
		if e.Title != "" && !have[e.Title] {
			c.Series = append(c.Series, e)
			have[e.Title] = true
			m++
		}
	}
	h.saveCatalog(c)
	return n, m
}

// Loop: HENTAI_AUTO's jobs — sukebei RSS every 30 minutes, the follow list once a day (sukebei cannot notify).
func (h *Hentai) Loop(ctx context.Context) {
	if !h.Auto {
		return
	}
	tick := time.NewTicker(5 * time.Minute)
	defer tick.Stop()
	for {
		if n, err := h.RSS(ctx, false); err != nil {
			slog.Warn("hentai rss failed", "mod", "hentai", "err", err)
		} else if n > 0 {
			slog.Info("hentai rss submitted", "mod", "hentai", "count", n)
		}
		if _, err := h.Search(ctx, false, nil); err != nil {
			slog.Warn("hentai catalog search failed", "mod", "hentai", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
