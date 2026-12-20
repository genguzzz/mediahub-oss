package adult

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
)

// MDC sees the AV library as /media: the inbox /media/download and the scraped tree /media/library are the
// library's AV/download and AV/library folders (one directory, mounted into both).
const (
	mdcInbox = "/media/download/"
	mdcLib   = "/media/library/"
	// a job MDC has not listed this long after we sent it was not received: send it again
	mdcGrace = 120
	// MDC usually scrapes in seconds; past this the row turns red with 重新刮削
	mdcSlow = 30 * 60
)

// AV: AV ingest. MDC cannot notify, so its task list is read on every pipeline round while an AV task waits for it.
type AV struct {
	p    *pipeline.Pipeline
	ol   *clients.OpenList
	c115 *clients.Cloud115
	emby *emby.Client
	mdc  string
	http *http.Client
	mu   sync.Mutex // one MDC round at a time; organising moves files

	inboxMu sync.Mutex
	inboxAt time.Time
	inbox   []clients.Entry
}

func NewAV(p *pipeline.Pipeline, ol *clients.OpenList, c115 *clients.Cloud115, em *emby.Client, mdcURL string) *AV {
	a := &AV{p: p, ol: ol, c115: c115, emby: em, mdc: strings.TrimRight(mdcURL, "/"), http: &http.Client{Timeout: 60 * time.Second}}
	p.SetKind("av", a)
	p.OnRound(a.Round)
	return a
}

func (a *AV) Configured() bool { return a.mdc != "" }

func (a *AV) inboxOL() string              { return a.p.LibOL() + "/AV/download" }
func (a *AV) libOL() string                { return a.p.LibOL() + "/AV/library" }
func (a *AV) dlRoot() string               { return a.p.Root() + "/下载" }
func (a *AV) avRoot() string               { return a.p.Root() + "/AV" }
func (a *AV) embyLib() string              { return a.p.EmbyPath(a.libOL()) }
func (a *AV) Folder(*pipeline.Task) string { return "" } // confirmed by MDC's result, not by an Emby push

// Confirm: AV is confirmed by Round (MDC's result), never by Emby's push.
func (a *AV) Confirm(context.Context, string, *pipeline.Task) (int64, string) { return 0, "" }

// Finish: the biggest video becomes <番号>.strm in MDC's inbox; Round hands it to MDC.
func (a *AV) Finish(ctx context.Context, h string, t *pipeline.Task, vids []clients.WalkItem) ([]string, int, error) {
	if s := t.Meta.Str("strm"); s != "" { // written in an earlier round
		return []string{a.inboxOL() + "/" + s}, 0, nil
	}
	var ok []clients.WalkItem
	for _, v := range vids {
		if !Rejected(v.Path, true) {
			ok = append(ok, v)
		}
	}
	if len(ok) == 0 {
		return nil, 0, nil
	}
	floor := min(minAV, 0.5*float64(ok[0].Size))
	if float64(ok[0].Size) < floor {
		return nil, 0, nil
	}
	remote := ok[0].Path
	base := remote[strings.LastIndex(remote, "/")+1:]
	if i := strings.LastIndex(base, "."); i > 0 {
		base = base[:i]
	}
	code := t.Meta.Str("code")
	if code == "" {
		code = AVCode(base)
	}
	name := policy.Replace(`^.*@`, base, "")
	if code != "" {
		name = code + tern(policy.Match(cnSub, base), "-C", "")
	}
	stub := a.inboxOL() + "/" + name + ".strm"
	// another file with the same 番号 waiting in the inbox: keep both
	for i := 1; ; i++ {
		e, _ := a.ol.GetEntry(ctx, stub)
		if e == nil || a.ol.RemoteOfStrm(ctx, stub) == remote {
			break
		}
		stub = fmt.Sprintf("%s/%s-%d.strm", a.inboxOL(), name, i)
	}
	if err := a.p.WriteStrm(ctx, stub, remote); err != nil {
		return nil, 0, err
	}
	t.Meta["code"], t.Meta["strm"], t.Meta["remote"], t.Meta["mdc"] = code, stub[len(a.inboxOL())+1:], remote, "new"
	t.Meta["strm_at"] = time.Now().Unix()
	a.p.Event(h, "strm", "已写入 MDC 收件箱 "+stub[len(a.inboxOL())+1:]+"，等待 MDC 刮削", "info")
	return []string{stub}, 0, nil
}

// ---------- MDC ----------

func (a *AV) call(ctx context.Context, method, p string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(ctx, method, a.mdc+p, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := a.http.Do(req)
	if err != nil {
		return fmt.Errorf("MDC %s：%w", p, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode != 200 {
		return fmt.Errorf("MDC %s：%d %s", p, res.StatusCode, cutS(string(b), 80))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func cutS(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// scrape: MDC's manual job (what its web page's 手动任务 sends) for these inbox files.
func (a *AV) scrape(ctx context.Context, names []string) error {
	var paths []string
	for _, n := range names {
		paths = append(paths, mdcInbox+n)
	}
	return a.call(ctx, "POST", "/api/manual-jobs", map[string]any{"pathes": paths, "target_folder": strings.TrimSuffix(mdcLib, "/"),
		"link_mode": 0, "delete_empty_parent_after_move": false, "ts_id": fmt.Sprint(time.Now().UnixMilli()), "copy_config_from": nil}, nil)
}

type mdcTask struct {
	ID        int     `json:"id"`
	Source    string  `json:"source_path"`
	Target    string  `json:"target_path"`
	Status    int     `json:"status"` // 2 done, -1 failed
	Error     *string `json:"error_message"`
	CreatedAt string  `json:"created_at"`
	Number    string  `json:"number"`
	Actors    string  `json:"actors"`
	Title     string  `json:"title"`
	OrigTitle string  `json:"original_title"`
}

func (a *AV) tasks(ctx context.Context) (map[string]mdcTask, error) {
	var r struct{ Data []mdcTask }
	if err := a.call(ctx, "GET", "/api/tasks?page=1&page_size=200", nil, &r); err != nil {
		return nil, err
	}
	latest := map[string]mdcTask{}
	for _, t := range r.Data {
		if t.ID > latest[t.Source].ID {
			latest[t.Source] = t
		}
	}
	return latest, nil
}

// Round: send new inbox files to MDC, then act on MDC's results. Runs after every pipeline round with work.
func (a *AV) Round(ctx context.Context) {
	if !a.Configured() {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now().Unix()
	waiting := map[string]*pipeline.Task{}
	for h, t := range a.p.Load() {
		if t.Meta.Str("kind") == "av" && t.Status == "done" && t.Emby == 0 && t.Meta.Str("strm") != "" {
			waiting[h] = t
		}
	}
	if len(waiting) == 0 {
		return
	}
	// 1. new ones (and those MDC lost): only files really in the inbox — MDC refuses a whole batch for one missing
	//    path (JUR-748 once blocked every AV this way)
	var todo []string
	byName := map[string]string{}
	for h, t := range waiting {
		job, _ := t.Meta.Int("mdc_job")
		if t.Meta.Str("mdc") == "new" && now-int64(job) > 60 {
			todo = append(todo, t.Meta.Str("strm"))
			byName[t.Meta.Str("strm")] = h
		}
	}
	if len(todo) > 0 {
		inbox := map[string]bool{}
		es, err := a.ol.List(ctx, a.inboxOL(), true)
		if err != nil {
			slog.Warn("AV inbox list failed", "mod", "av", "err", err)
			return
		}
		for _, e := range es {
			inbox[e.Name] = true
		}
		var send []string
		for _, n := range todo {
			if inbox[n] {
				send = append(send, n)
				continue
			}
			h := byName[n]
			a.fail(h, "MDC 收件箱里没有这个 strm（可能已整理、改名或被删）")
		}
		if len(send) > 0 {
			err := a.scrape(ctx, send)
			for _, n := range send {
				h := byName[n]
				a.p.Mutate(h, func(t *pipeline.Task) bool {
					t.Meta["mdc_job"] = now
					if err != nil {
						t.Meta["mdc_err"] = cutS("提交 MDC 失败："+err.Error(), 200)
					} else {
						t.Meta["mdc"], t.Meta["mdc_err"] = "scraping", ""
					}
					return true
				})
				if err == nil {
					a.p.Event(h, "emby", "已交给 MDC 刮削", "info")
				}
			}
			if err != nil {
				slog.Warn("AV submit to MDC failed", "mod", "av", "files", len(send), "err", err)
			}
		}
	}
	// 2. MDC's results
	scraping := false
	for h := range waiting {
		if t := a.p.Get(h); t != nil && t.Meta.Str("mdc") == "scraping" {
			scraping = true
		}
	}
	if !scraping {
		return
	}
	latest, err := a.tasks(ctx)
	if err != nil {
		slog.Warn("MDC task list failed", "mod", "av", "err", err)
		return
	}
	for h := range waiting {
		t := a.p.Get(h)
		if t == nil || t.Meta.Str("mdc") != "scraping" {
			continue
		}
		job, _ := t.Meta.Int("mdc_job")
		at, _ := t.Meta.Int("strm_at")
		mt, ok := latest[mdcInbox+t.Meta.Str("strm")]
		// an older job for the same file name does not count: only jobs created after the strm was written
		if !ok || mdcTime(mt.CreatedAt) < int64(at)-120 {
			if now-int64(job) > mdcGrace {
				a.p.Mutate(h, func(t *pipeline.Task) bool { t.Meta["mdc"] = "new"; return true })
				a.p.Event(h, "emby", "MDC 的任务表里没有这个文件，重新提交", "warn")
			}
			continue
		}
		switch {
		case mt.Status == 2 && mt.Target != "":
			if err := a.organise(ctx, h, t, mt); err != nil {
				a.p.Event(h, "emby", "整理失败（下一轮再试）："+err.Error(), "warn")
				slog.Warn("AV organise failed", "mod", "av", "strm", t.Meta.Str("strm"), "err", err)
			}
		case mt.Status == -1:
			msg := "MDC 刮削失败"
			if mt.Error != nil {
				msg += "：" + *mt.Error
			}
			a.fail(h, msg)
		case now-int64(job) > mdcSlow && t.Meta.Str("mdc_slow") == "":
			a.p.Mutate(h, func(t *pipeline.Task) bool { t.Meta["mdc_slow"] = "1"; return true })
			a.p.Event(h, "emby", "提交 MDC 超过 30 分钟还没有结果：看 MDC 网页，或点「重新刮削」", "error")
		}
	}
}

func mdcTime(s string) int64 {
	for _, f := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(f, s); err == nil {
			return t.Unix()
		}
	}
	return 0
}

// fail: the scrape step failed (shown red with 重新刮削; MDC's own page may fix the name first).
func (a *AV) fail(h, msg string) {
	a.p.Mutate(h, func(t *pipeline.Task) bool {
		t.Status, t.Meta["mdc"], t.Meta["mdc_err"] = "scrape-failed", "failed", cutS(msg, 200)
		t.FailReason = cutS(msg, 200)
		return true
	})
	a.p.Event(h, "emby", msg, "error")
	slog.Warn("AV scrape failed", "mod", "av", "task", h[:8], "why", msg)
	name := h[:8]
	if t := a.p.Get(h); t != nil {
		name = first(t.Meta.Str("code"), t.Name, t.Title, name)
	}
	a.p.Notify("⚠️ AV 刮削失败", name+"："+msg+"（改名后点「重新刮削」，或在 MDC 网页手动处理）")
}

// organise: MDC moved the strm to /media/library/<演员>/<番号>/<番号>.strm → the 115 file moves to
// <root>/AV/<演员>/<番号>/ and the strm is rewritten to point there.
func (a *AV) organise(ctx context.Context, h string, t *pipeline.Task, mt mdcTask) error {
	rel := strings.TrimPrefix(mt.Target, mdcLib)
	i := strings.LastIndex(rel, "/")
	if i <= 0 {
		return fmt.Errorf("MDC 的目标路径看不懂：%s", mt.Target)
	}
	relDir, stem := rel[:i], strings.TrimSuffix(rel[i+1:], ".strm")
	remote := t.Meta.Str("remote")
	if remote == "" {
		remote = a.ol.RemoteOfStrm(ctx, a.libOL()+"/"+rel)
	}
	if remote == "" {
		return fmt.Errorf("不知道 115 上的原片在哪")
	}
	ext := remote[strings.LastIndex(remote, "."):]
	srcDir, srcName := remote[:strings.LastIndex(remote, "/")], remote[strings.LastIndex(remote, "/")+1:]
	dstDir := a.avRoot() + "/" + relDir
	newName := stem + ext
	newRemote := dstDir + "/" + newName
	if e, _ := a.ol.GetEntry(ctx, newRemote); e == nil { // not moved yet (an earlier round may have got this far)
		if _, err := a.c115.MkdirP(ctx, strings.TrimPrefix(dstDir, "/115")); err != nil {
			return err
		}
		a.ol.RefreshPath(ctx, dstDir, 0)
		if srcName != newName {
			if err := a.ol.Rename(ctx, remote, newName); err != nil {
				return fmt.Errorf("改名：%w", err)
			}
		}
		if err := a.ol.Move(ctx, srcDir, dstDir, []string{newName}); err != nil {
			return fmt.Errorf("移动：%w", err)
		}
		a.ol.RefreshPath(ctx, newRemote, 0)
	}
	stub := a.libOL() + "/" + rel
	if err := a.p.WriteStrm(ctx, stub, newRemote); err != nil {
		return err
	}
	// MDC organises with hard links: the inbox keeps a copy, which would be scraped again every round
	if n := t.Meta.Str("strm"); n != "" {
		if e, _ := a.ol.GetEntry(ctx, a.inboxOL()+"/"+n); e != nil {
			if err := a.ol.Remove(ctx, a.inboxOL(), []string{n}); err != nil {
				slog.Warn("AV inbox cleanup failed", "mod", "av", "strm", n, "err", err)
			}
		}
	}
	if srcDir != a.dlRoot() && strings.HasPrefix(srcDir, a.dlRoot()+"/") { // the torrent's folder: drop it once only extras are left
		if rest, err := a.ol.Walk(ctx, srcDir); err == nil {
			small := true
			for _, f := range rest {
				small = small && float64(f.Size) < minAV
			}
			if small {
				parent, folder := srcDir[:strings.LastIndex(srcDir, "/")], srcDir[strings.LastIndex(srcDir, "/")+1:]
				if err := a.ol.Remove(ctx, parent, []string{folder}); err != nil {
					slog.Warn("AV torrent folder cleanup failed", "mod", "av", "err", err)
				}
			}
		}
	}
	if a.emby.Configured() {
		if err := a.emby.Updated(ctx, []string{a.embyLib() + "/" + relDir}); err != nil {
			slog.Warn("emby notify failed", "mod", "av", "err", err)
		}
	}
	at := time.Now().Unix()
	a.p.Mutate(h, func(t *pipeline.Task) bool {
		t.Meta["mdc"], t.Meta["target"], t.Meta["remote"] = "done", "AV/library/"+rel, newRemote
		if mt.Actors != "" {
			t.Meta["actors"] = mt.Actors
		}
		if mt.Title != "" {
			t.Meta["av_title"] = mt.Title
		}
		t.Strm = []string{"AV/library/" + rel}
		t.Emby = at
		if t.TS == nil {
			t.TS = map[string]int64{}
		}
		if _, ok := t.TS["emby"]; !ok {
			t.TS["emby"] = at
		}
		return true
	})
	a.p.Event(h, "emby", "MDC 刮削完成，已整理到 AV/"+relDir, "info")
	a.p.Notify("🔞 AV 入库", first(t.Meta.Str("code"), t.Name)+" → AV/"+relDir)
	slog.Info("AV ingested", "mod", "av", "code", t.Meta.Str("code"), "dir", relDir)
	return nil
}

// ---------- adding ----------

// avKey: how pick ranks a sukebei 真人 release of a 番号: FHD ≤ 9 GB > 720p / MP4 > others, Chinese subtitles
// next, then seeders. ok=false: one pick never takes (another 番号, excluded, no seeders, Reducing Mosaic, < 0.8 GB).
func avKey(r indexer.Row, code string) ([3]int, bool) {
	gb := r.Size / 1e9
	if len(indexer.Btih(r.Magnet)) != 40 || AVCode(r.Title) != code || policy.Match(avReject, r.Title) || r.Seeders < 1 ||
		strings.Contains(r.Title, "Reducing Mosaic") || gb < 0.8 {
		return [3]int{}, false
	}
	rank := 1
	if policy.Match(`(?i)FHD|1080`, r.Title) && gb <= 9 {
		rank = 3
	} else if policy.Match(`(?i)720p|MP4`, r.Title) {
		rank = 2
	}
	return [3]int{rank, tern(policy.Match(cnSub, r.Title), 1, 0), r.Seeders}, true
}

// AVCandidates: the sukebei releases of a 番号 that pick would take, best first (pick takes the first; 换资源 lists
// them all).
func AVCandidates(ctx context.Context, code string) ([]Cand, error) {
	rows, err := indexer.Sukebei(ctx, code, catReal)
	if err != nil {
		return nil, err
	}
	type ranked struct {
		c Cand
		k [3]int
	}
	var rs []ranked
	for _, r := range rows {
		if k, ok := avKey(r, code); ok {
			rs = append(rs, ranked{Cand{Row: r, Tags: tern(k[1] == 1, []string{"中文字幕"}, nil)}, k})
		}
	}
	sort.SliceStable(rs, func(a, b int) bool {
		x, y := rs[a].k, rs[b].k
		return x[0] > y[0] || (x[0] == y[0] && (x[1] > y[1] || (x[1] == y[1] && x[2] > y[2])))
	})
	out := make([]Cand, len(rs))
	for i, r := range rs {
		out[i] = r.c
	}
	if len(out) > 0 {
		out[0].Best = true
	}
	return out, nil
}

// pick: the best sukebei 真人 release for a 番号 (nil: none acceptable).
func (a *AV) pick(ctx context.Context, code string) (*indexer.Row, error) {
	cs, err := AVCandidates(ctx, code)
	if err != nil || len(cs) == 0 {
		return nil, err
	}
	return &cs[0].Row, nil
}

// have: 番号 already in Emby's AV library, waiting in the inbox, or in a running AV task.
func (a *AV) have(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	if a.emby.Configured() {
		if vf, err := a.emby.VirtualFolders(ctx); err == nil {
			for _, f := range vf {
				if f.Name != "AV" {
					continue
				}
				r, err := a.emby.Items(ctx, url.Values{"ParentId": {f.ItemID}, "Recursive": {"true"}, "IncludeItemTypes": {"Movie"}, "Fields": {"Path"}})
				if err == nil {
					for _, it := range r.Items {
						if c := AVCode(it.Path[strings.LastIndex(it.Path, "/")+1:]); c != "" {
							out[c] = true
						}
					}
				}
			}
		}
	}
	for _, e := range a.Inbox(ctx, false) {
		if c := AVCode(e.Name); c != "" {
			out[c] = true
		}
	}
	for _, t := range a.p.Load() {
		if t.Meta.Str("kind") == "av" && t.Meta.Str("code") != "" && !contains([]string{"cancelled", "dead", "no-video", "too-big"}, t.Status) {
			out[t.Meta.Str("code")] = true
		}
	}
	return out
}

func contains(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// Add: 番号, info hashes or magnets → 115 offline into <root>/下载 (sukebei picks the release for a 番号).
func (a *AV) Add(ctx context.Context, items []string, dry, force bool) []map[string]any {
	var have map[string]bool
	if !force {
		have = a.have(ctx)
	}
	var out []map[string]any
	for _, raw := range items {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		r := map[string]any{"item": raw}
		link, code, title := "", "", ""
		switch {
		case strings.HasPrefix(raw, "magnet:"):
			link = raw
		case policy.Match(`^[0-9a-fA-F]{40}$`, raw):
			link = Magnet(strings.ToLower(raw))
		default:
			if code = AVCode(raw); code == "" {
				out = append(out, map[string]any{"item": raw, "ok": false, "error": "认不出番号"})
				continue
			}
			r["code"] = code
			if have[code] {
				out = append(out, map[string]any{"item": raw, "ok": false, "code": code, "error": "已有或已提交"})
				continue
			}
			pk, err := a.pick(ctx, code)
			if err != nil {
				out = append(out, map[string]any{"item": raw, "ok": false, "code": code, "error": err.Error()})
				continue
			}
			if pk == nil {
				out = append(out, map[string]any{"item": raw, "ok": false, "code": code, "error": "sukebei 没有合适的资源"})
				continue
			}
			link, title = pk.Magnet, pk.Title
			r["title"], r["size_gb"], r["seeders"] = pk.Title, float64(int(pk.Size/1e8))/10, pk.Seeders
		}
		if code == "" {
			code = AVCode(policy.Replace(`(?i)^.*?[?&]dn=`, link, ""))
		}
		r["code"] = code
		if dry {
			r["ok"], r["dry_run"] = true, true
			out = append(out, r)
			continue
		}
		by := tern(title != "", "auto", "manual")
		meta := pipeline.Meta{"kind": "av", "code": code, "title": tern(code != "", code, "AV"),
			"pick": map[string]any{"by": by, "at": time.Now().Unix(), "title": cutS(tern(title != "", title, tern(code != "", code, raw)), 200)}}
		h, err := a.p.Submit(ctx, link, a.dlRoot(), tern(title != "", title, tern(code != "", code, cutS(raw, 80))), meta)
		r["ok"], r["hash"] = err == nil, h
		if err != nil {
			r["error"] = err.Error()
		}
		slog.Info("AV submit", "mod", "av", "code", code, "ok", err == nil, "err", err)
		out = append(out, r)
	}
	return out
}

// ---------- inbox, retry, cancel ----------

// Inbox: the strm in MDC's inbox (cached a minute; fresh = list now).
func (a *AV) Inbox(ctx context.Context, fresh bool) []clients.Entry {
	a.inboxMu.Lock()
	defer a.inboxMu.Unlock()
	if !fresh && time.Since(a.inboxAt) < time.Minute {
		return a.inbox
	}
	es, err := a.ol.List(ctx, a.inboxOL(), fresh)
	if err != nil {
		slog.Warn("AV inbox list failed", "mod", "av", "err", err)
		return a.inbox
	}
	var out []clients.Entry
	for _, e := range es {
		if !e.IsDir && strings.HasSuffix(e.Name, ".strm") {
			out = append(out, e)
		}
	}
	a.inbox, a.inboxAt = out, time.Now()
	return out
}

// Orphans: inbox strm no task knows (written outside this server, e.g. before it took over, or left by a crash).
// They are listed (入库页, 健康检查) and handed to MDC only when asked: a background sweep could race whoever
// wrote them.
func (a *AV) Orphans(ctx context.Context) []clients.Entry {
	known := map[string]bool{}
	for _, t := range a.p.Load() {
		if t.Meta.Str("kind") == "av" {
			known[t.Meta.Str("strm")] = true
		}
	}
	var out []clients.Entry
	for _, e := range a.Inbox(ctx, false) {
		// another writer (the old plugin while both run) hands its files to MDC within minutes: an hour in the
		// inbox means nobody will
		if at := mdcTime(e.Modified); !known[e.Name] && (at == 0 || time.Now().Unix()-at > 3600) {
			out = append(out, e)
		}
	}
	return out
}

// orphanKey: a stable task id for an adopted inbox file (task ids are 40 hex characters).
func orphanKey(name string) string {
	s := sha1.Sum([]byte("av-inbox:" + name))
	return hex.EncodeToString(s[:])
}

// Retry: name = an inbox strm (an orphan becomes a task; a failed task is sent again); "" = every failed AV task.
func (a *AV) Retry(ctx context.Context, name string) (int, error) {
	n := 0
	for h, t := range a.p.Load() {
		if t.Meta.Str("kind") != "av" || t.Meta.Str("strm") == "" || (name != "" && t.Meta.Str("strm") != name) {
			continue
		}
		if name == "" && t.Status != "scrape-failed" {
			continue
		}
		a.p.Mutate(h, func(t *pipeline.Task) bool {
			t.Status, t.Emby, t.FailReason = "done", 0, ""
			t.Meta["mdc"], t.Meta["mdc_err"], t.Meta["mdc_job"], t.Meta["mdc_slow"], t.Meta["strm_at"] = "new", "", 0, "", time.Now().Unix()
			return true
		})
		a.p.Event(h, "emby", "重新交给 MDC 刮削", "info")
		n++
	}
	if n == 0 && name != "" {
		for _, e := range a.Inbox(ctx, true) {
			if e.Name != name {
				continue
			}
			remote := a.ol.RemoteOfStrm(ctx, a.inboxOL()+"/"+name)
			if remote == "" {
				return 0, fmt.Errorf("%s 里的地址看不懂，找不到 115 上的原片", name)
			}
			code := AVCode(name)
			at := time.Now().Unix()
			h := orphanKey(name)
			a.p.Adopt(h, &pipeline.Task{Dir: a.dlRoot(), Title: tern(code != "", code, name), Added: at, Status: "done", Done: at,
				Name: remote[strings.LastIndex(remote, "/")+1:], Strm: []string{"AV/download/" + name},
				Meta: pipeline.Meta{"kind": "av", "code": code, "title": tern(code != "", code, "AV"), "strm": name, "remote": remote,
					"mdc": "new", "strm_at": at, "pick": map[string]any{"by": "inbox", "at": at, "title": name}},
				TS: map[string]int64{"select": at, "submitted": at, "download": at, "strm_start": at, "strm": at}},
				"收件箱里已有的 "+name+"（不是本服务写的），交给 MDC 刮削")
			n = 1
		}
		if n == 0 {
			return 0, fmt.Errorf("MDC 收件箱里没有 %s", name)
		}
	}
	if n > 0 {
		go a.Round(context.WithoutCancel(ctx))
	}
	return n, nil
}

// Cancel: key "inbox:<name>" drops an orphan from the inbox (files: its 115 file in 下载 too).
// AV tasks are cancelled and deleted like any task (/v1/pipeline/{hash}/…).
func (a *AV) Cancel(ctx context.Context, key string, files bool) map[string]any {
	name, ok := strings.CutPrefix(key, "inbox:")
	if !ok || name == "" || strings.Contains(name, "/") {
		return map[string]any{"ok": false, "error": "没有找到这条 AV 记录（任务请在任务详情里取消或删除）"}
	}
	stub := a.inboxOL() + "/" + name
	remote := a.ol.RemoteOfStrm(ctx, stub)
	if err := a.ol.Remove(ctx, a.inboxOL(), []string{name}); err != nil {
		return map[string]any{"ok": false, "error": err.Error()}
	}
	out := map[string]any{"ok": true, "removed": []string{name}, "files": []string{}}
	if files && strings.HasPrefix(remote, a.dlRoot()+"/") {
		d, n := remote[:strings.LastIndex(remote, "/")], remote[strings.LastIndex(remote, "/")+1:]
		if err := a.ol.Remove(ctx, d, []string{n}); err != nil {
			out["warn"] = "删 115 文件失败：" + err.Error()
		} else {
			out["files"] = []string{remote}
		}
	}
	a.Inbox(ctx, true)
	slog.Info("AV inbox entry removed", "mod", "av", "name", name, "files", files)
	return out
}

// Rows: the orphans as the app's AV rows (入库页), with 重新刮削 / 移除.
func (a *AV) Rows(ctx context.Context) []map[string]any {
	out := []map[string]any{}
	for _, e := range a.Orphans(ctx) {
		code := AVCode(e.Name)
		out = append(out, map[string]any{"kind": "av", "key": "inbox:" + e.Name, "code": tern(code != "", code, e.Name), "strm": e.Name,
			"name": e.Name, "stage": "在 MDC 收件箱里，没交给 MDC", "step": "scrape", "failed": true, "at": mdcTime(e.Modified),
			"error": "不是本服务写的 strm（接手前留下的）：点「重新刮削」交给 MDC，或移除"})
	}
	return out
}
