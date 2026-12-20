// Package pipeline: the ingest pipeline (port of the Prowlarr115 plugin's pipeline.py). One task per info hash:
// submit → 115 offline (or NAS buffer: qBittorrent downloads, each finished file is copied to 115 through OpenList)
// → strm files in the library (OpenList /d links) → Emby refresh → confirmation by Emby's LibraryChanged push
// (or given up after 3 h). 115 cannot notify, so its progress is polled every round; everything else is pushed or
// asked directly. Failures set a task state and an event and stay visible; nothing retries silently except the
// bounded strm retries (5) the plugin had.
package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/notify"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

const coll = "tasks"

type Deps struct {
	Cfg    *config.Config
	St     *store.Store
	Emby   *emby.Client
	OL     *clients.OpenList
	C115   *clients.Cloud115
	QB     *clients.QBit
	Policy func() *policy.Policy
	// Notify: the owner's notification channel (nil = log only); the same events the plugin posted.
	Notify *notify.Notifier
	// OnFail / OnOK: a task failed for good (blacklisted already) / ingested; the subscription manager hooks in.
	OnFail func(h string, t *Task, reason string)
}

// Kind: the ingest and scrape steps of a kind other than 影视 (AV, 里番); everything else is the shared pipeline.
type Kind interface {
	// Finish: the task's video files on 115 are ready (vids: every video under the task's folder, biggest first).
	// → the strm written (OpenList paths) and how many were already in the library. Nothing made, nothing kept and
	// no error = not usable; a kind that needs a decision first (identification) sets t.Status itself.
	Finish(ctx context.Context, h string, t *Task, vids []clients.WalkItem) (made []string, kept int, err error)
	// Confirm: is the work scraped (Emby, or MDC for AV)? → when, and a summary; 0 = not yet.
	Confirm(ctx context.Context, h string, t *Task) (int64, string)
	// Folder: the work's folder as Emby sees it, to match Emby's pushes ("" = confirmed another way).
	Folder(t *Task) string
}

type Pipeline struct {
	kinds    map[string]Kind
	subs     func(h string, t *Task, made []string) // after strm were made (自动补字幕); nil = off
	rounds   []func(ctx context.Context)
	d        Deps
	root     string
	libOL    string
	mu       sync.Mutex // serialises task writes (store.Mutate has its own lock; this guards read-modify of rounds)
	submitMu sync.Mutex
	dirMu    sync.Map // dir → *sync.Mutex
	kick     chan struct{}
	running  sync.Mutex
	RoundAt  int64 // a round in progress since (0 = idle)
	warned   sync.Map
	c115     struct {
		sync.Mutex
		at   time.Time
		data map[string]clients.OfflineTask
	}
}

func New(d Deps) *Pipeline {
	return &Pipeline{d: d, root: strings.TrimRight(d.Cfg.MediaRoot, "/"), libOL: strings.TrimRight(d.Cfg.LibOLRoot, "/"), kick: make(chan struct{}, 1)}
}

// SetKind: kind ("av", "hentai") → its steps.
func (p *Pipeline) SetKind(kind string, k Kind) {
	if p.kinds == nil {
		p.kinds = map[string]Kind{}
	}
	p.kinds[kind] = k
}

// OnRound: fn runs after every pipeline round that had work (AV: hand new strm to MDC, read MDC's results).
func (p *Pipeline) OnRound(fn func(ctx context.Context)) { p.rounds = append(p.rounds, fn) }

// OnStrm: fn runs after a 影视 task's strm were written (it must not block: the auto-subtitle step queues work).
func (p *Pipeline) OnStrm(fn func(h string, t *Task, made []string)) { p.subs = fn }

func (p *Pipeline) SetOnFail(fn func(h string, t *Task, reason string)) { p.d.OnFail = fn }

// Ready: what ingest needs (115 + OpenList); the reason when not.
func (p *Pipeline) Ready() error {
	switch {
	case !p.d.C115.Configured():
		return errors.New("没有配置 115（COOKIE_115），不能入库")
	case !p.d.OL.Configured():
		return errors.New("没有配置 OpenList，不能生成 strm")
	}
	return nil
}

// ---------- storage ----------

func (p *Pipeline) Load() map[string]*Task {
	all, err := store.List[Task](p.d.St, coll)
	if err != nil {
		slog.Error("load tasks", "mod", "pipeline", "err", err)
		return map[string]*Task{}
	}
	return all
}

func (p *Pipeline) Get(h string) *Task {
	var t Task
	if p.d.St.Get(coll, h, &t) != nil {
		return nil
	}
	return &t
}

// Mutate changes one stored task (fn returns false to leave it).
func (p *Pipeline) Mutate(h string, fn func(t *Task) bool) bool {
	changed := false
	_ = store.Mutate[Task](p.d.St, coll, h, func(t *Task, ok bool) bool {
		if !ok {
			return false
		}
		changed = fn(t)
		return changed
	})
	return changed
}

// persist writes a task a round worked on, unless the API changed it meanwhile (cancel / retry win).
func (p *Pipeline) persist(h string, t *Task) {
	_ = store.Mutate[Task](p.d.St, coll, h, func(cur *Task, ok bool) bool {
		if !ok {
			return false
		}
		if cur.Status == "cancelled" && t.Status != "cancelled" {
			return false
		}
		if cur.APITS > t.APITS {
			return false
		}
		*cur = *t
		return true
	})
}

func (p *Pipeline) Event(h, step, msg, level string) {
	if level == "" {
		level = "info"
	}
	p.d.St.AddEvent(h, step, level, msg)
	lv := slog.LevelInfo
	if level == "warn" {
		lv = slog.LevelWarn
	} else if level == "error" {
		lv = slog.LevelError
	}
	slog.Log(context.Background(), lv, msg, "mod", "pipeline", "hash", short(h), "step", step)
}

// Notify posts a notification to the owner (the plugin's self.notify through MoviePilot's channel).
func (p *Pipeline) Notify(title, text string) { p.d.Notify.Send(title, text) }

// SetNotifier sets the notification channel (the server wires it once).
func (p *Pipeline) SetNotifier(n *notify.Notifier) { p.d.Notify = n }

func short(h string) string {
	if len(h) > 8 {
		return h[:8]
	}
	return h
}

func (p *Pipeline) dirLock(d string) *sync.Mutex {
	m, _ := p.dirMu.LoadOrStore(d, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// ---------- blacklist ----------

type BlackEntry struct {
	At     int64  `json:"at"`
	Reason string `json:"reason"`
	Title  string `json:"title"`
	Dir    string `json:"dir"`
}

func (p *Pipeline) Blacklist() map[string]*BlackEntry {
	all, _ := store.List[BlackEntry](p.d.St, "blacklist")
	return all
}

func (p *Pipeline) BlacklistAdd(h, reason string, t *Task) {
	if h == "" {
		return
	}
	e := BlackEntry{At: now(), Reason: cut(reason, 120)}
	if t != nil {
		e.Title, e.Dir = cut(first(t.Name, t.Title), 200), t.Dir
	}
	_ = p.d.St.Put("blacklist", strings.ToLower(h), e)
	all := p.Blacklist()
	if len(all) > maxBlacklist {
		keys := make([]string, 0, len(all))
		for k := range all {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(a, b int) bool { return all[keys[a]].At < all[keys[b]].At })
		for _, k := range keys[:len(all)-maxBlacklist] {
			_ = p.d.St.Delete("blacklist", k)
		}
	}
}

func (p *Pipeline) BlacklistDrop(h string) { _ = p.d.St.Delete("blacklist", strings.ToLower(h)) }

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

func first(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// failed: the release itself is unusable (too big / dead / no video): state + blacklist.
func (p *Pipeline) failed(h string, t *Task, status, reason string) {
	t.Status = status
	t.mark("failed")
	t.TS["failed"] = now()
	t.FailReason = cut(reason, 200)
	p.BlacklistAdd(h, reason, t)
	if p.d.OnFail != nil {
		p.d.OnFail(h, t, reason)
	}
}

// ---------- submit ----------

// CheckDir: the 115 folder must be inside the media root's libraries.
func (p *Pipeline) CheckDir(d string) (string, error) {
	d = strings.TrimRight(d, "/")
	parts := strings.Split(d, "/")
	base := len(strings.Split(p.root, "/"))
	ok := strings.HasPrefix(d, p.root+"/") && len(parts) > base
	if ok {
		lib := parts[base]
		allowed := lib == "待识别" || lib == "里番" || lib == "下载"
		for _, l := range libs {
			allowed = allowed || l == lib
		}
		ok = allowed && (len(parts) >= base+2 || lib == "下载")
		for _, x := range parts {
			if x == ".." {
				ok = false
			}
		}
	}
	if !ok {
		return "", fmt.Errorf("目录不在允许范围：%s", d)
	}
	return d, nil
}

// Submit sends a magnet to 115 offline (falling back to the NAS buffer) → (hash, error).
func (p *Pipeline) Submit(ctx context.Context, magnet, dir, title string, meta Meta) (string, error) {
	if err := p.Ready(); err != nil {
		return "", err
	}
	d, err := p.CheckDir(dir)
	if err != nil {
		return "", err
	}
	u := indexer.WithTrackers(magnet)
	h := indexer.Btih(u)
	if h == "" {
		return "", errors.New("只支持磁力链接")
	}
	if meta == nil {
		meta = Meta{}
	}
	if meta.Map("pick") == nil {
		meta["pick"] = map[string]any{"by": "manual", "at": now(), "title": cut(title, 200)}
	}
	t := &Task{Dir: d, Title: title, URL: u, Added: now(), Status: "downloading", Meta: meta, TS: map[string]int64{"submitted": now()}}
	ok, why := false, ""
	p.submitMu.Lock()
	for _, wait := range []int{0, 3, 6, 12} {
		time.Sleep(time.Duration(max(wait, 1)) * time.Second)
		cid, err := p.d.C115.MkdirP(ctx, strings.TrimPrefix(d, "/115"))
		if err != nil {
			ok, why = false, err.Error()
		} else {
			ok, why = p.d.C115.OfflineAdd(ctx, u, cid)
		}
		if ok || (!strings.Contains(why, "无响应") && !strings.Contains(why, "非 JSON")) {
			break
		}
	}
	p.submitMu.Unlock()
	if !ok {
		if err := p.bufferStart(ctx, h, t, "115 离线提交失败："+why); err != nil {
			why = why + "；NAS 缓冲也失败：" + err.Error()
		} else {
			ok = true
		}
	}
	if ok {
		pk := t.Meta.Map("pick")
		at, _ := Meta(pk).Int("at")
		t.TS["select"] = int64(max(at, 1))
		t.APITS = float64(time.Now().UnixNano()) / 1e9
		_ = p.d.St.Put(coll, h, t)
		how := map[string]string{"subscription": "订阅自动选中", "auto": "自动入库选中", "manual": "手动选择", "reselect": "手动换资源"}[Meta(pk).Str("by")]
		if how == "" {
			how = Meta(pk).Str("by")
		}
		if sc := Meta(pk).Str("score"); sc != "" {
			how += "，评分 " + sc
		}
		p.Event(h, "select", how, "info")
		p.Event(h, "submit", "提交到 "+d+tern(title != "", "（"+cut(title, 120)+"）", ""), "info")
		// MoviePilot's own 「资源下载」 message, which the owner got for every download the plugin took over; a
		// batch pick (by auto) is left to the batch's one 「📋 批量入库完成」 summary, so a big batch stays under
		// Telegram's ~20 messages a minute for a group
		what := Label(d)
		if k := meta.Str("kind"); k == "av" || k == "hentai" {
			what = tern(k == "av", "AV ", "里番 ") + first(meta.Str("code"), meta.Str("series"), meta.Str("title"), cut(title, 60))
		}
		if Meta(pk).Str("by") != "auto" {
			p.Notify("⬇️ 开始下载 "+what, how+tern(title != "", "："+cut(title, 120), ""))
		}
		p.Kick()
		return h, nil
	}
	p.Event(h, "submit", "提交到 "+d+" 失败："+why, "error")
	return h, errors.New(why)
}

func tern[T any](c bool, a, b T) T {
	if c {
		return a
	}
	return b
}

// ---------- NAS buffer ----------

func (p *Pipeline) bufferStart(ctx context.Context, h string, t *Task, reason string) error {
	if !p.d.QB.Configured() || p.d.Cfg.BufferLocal == "" || p.d.Cfg.BufferOL == "" {
		return errors.New("没有配置 NAS qBittorrent 缓冲（QB_URL / BUFFER_LOCAL / BUFFER_OL），无法缓冲")
	}
	_, _ = p.d.QB.Post(ctx, "/api/v2/torrents/createCategory", url.Values{"category": {bufferCat}, "savePath": {p.d.Cfg.BufferLocal}})
	link := t.URL
	if link == "" {
		link = "magnet:?xt=urn:btih:" + h
	}
	code, err := p.d.QB.Post(ctx, "/api/v2/torrents/add", url.Values{"urls": {indexer.WithTrackers(link)}, "category": {bufferCat},
		"savepath": {p.d.Cfg.BufferLocal + "/" + h}, "sequentialDownload": {"true"}, "firstLastPiecePrio": {"true"}, "autoTMM": {"false"}})
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("qBittorrent 添加失败 HTTP %d", code)
	}
	prev := map[string]int64{}
	if t.Buffer != nil && t.Buffer.Uploaded != nil {
		prev = t.Buffer.Uploaded
	}
	t.mark("buffer")
	t.Status = "buffer"
	t.Buffer = &Buffer{Since: now(), Reason: reason, Uploaded: prev, Uploading: map[string]int64{}}
	p.Event(h, "buffer", "改用 NAS 缓冲："+reason, "warn")
	p.Notify("⚠️ "+Label(t.Dir), reason+"，改用 NAS 缓冲下载（下完一个文件传一个到 115）")
	return nil
}

// BufferStart switches a stored task to the NAS buffer (manual).
func (p *Pipeline) BufferStart(ctx context.Context, h, reason string) error {
	t := p.Get(h)
	if t == nil {
		return errors.New("任务不存在")
	}
	if err := p.bufferStart(ctx, h, t, reason); err != nil {
		return err
	}
	t.APITS = float64(time.Now().UnixNano()) / 1e9
	return p.d.St.Put(coll, h, t)
}

type qbTorrent struct {
	Hash      string  `json:"hash"`
	Name      string  `json:"name"`
	Size      float64 `json:"size"`
	TotalSize float64 `json:"total_size"`
	Progress  float64 `json:"progress"`
	State     string  `json:"state"`
	DLSpeed   float64 `json:"dlspeed"`
	ETA       int64   `json:"eta"`
}

type qbFile struct {
	Name     string  `json:"name"`
	Size     float64 `json:"size"`
	Progress float64 `json:"progress"`
	Priority int     `json:"priority"`
}

func (p *Pipeline) samplesMatch(ctx context.Context, local, remote string, size float64) bool {
	n := int64(size)
	type rg struct{ o, n int64 }
	offs := []rg{{0, n}}
	if n > 3*chunk {
		offs = []rg{{0, chunk}, {n / 2, chunk}, {n - chunk, chunk}}
	}
	for _, o := range offs {
		r := fmt.Sprintf("bytes=%d-%d", o.o, o.o+o.n-1)
		a, err1 := p.d.OL.Read(ctx, local, r)
		b, err2 := p.d.OL.Read(ctx, remote, r)
		if err1 != nil || err2 != nil || !bytes.Equal(a, b) {
			return false
		}
	}
	return true
}

func (p *Pipeline) bufferMax() float64 {
	if p.d.Cfg.BufferMaxGB > 0 {
		return p.d.Cfg.BufferMaxGB * 1e9
	}
	return 200e9
}

// bufferOne advances one buffered task → (all copied to 115, bytes in flight).
func (p *Pipeline) bufferOne(ctx context.Context, h string, t *Task, q *qbTorrent, busy string, inflight float64) (bool, float64) {
	b := t.Buffer
	if q == nil {
		if now()-b.Since > 600 {
			if err := p.bufferStart(ctx, h, t, "qB 任务丢失，重新添加"); err != nil {
				p.Event(h, "buffer", "qB 任务丢失，重新添加失败："+err.Error(), "error")
			}
		}
		return false, inflight
	}
	size := q.TotalSize
	if size == 0 {
		size = q.Size
	}
	t.Percent, t.Name = float64(int(q.Progress*100+0.5)), q.Name
	del := url.Values{"hashes": {h}, "deleteFiles": {"true"}}
	if size > p.bufferMax() {
		_, _ = p.d.QB.Post(ctx, "/api/v2/torrents/delete", del)
		p.failed(h, t, "too-big", fmt.Sprintf("种子 %.1fG 超过 NAS 缓冲上限", size/1e9))
		p.Event(h, "buffer", fmt.Sprintf("NAS 缓冲上限 %.0fG，种子 %.1fG 太大，已放弃", p.bufferMax()/1e9, size/1e9), "error")
		p.Notify("❌ "+Label(t.Dir), fmt.Sprintf("NAS 缓冲上限 %.0fG，种子 %.1fG 太大，已放弃", p.bufferMax()/1e9, size/1e9))
		return false, inflight
	}
	if q.Progress == 0 && now()-b.Since > deadAfter {
		_, _ = p.d.QB.Post(ctx, "/api/v2/torrents/delete", del)
		p.failed(h, t, "dead", "115 和 NAS 缓冲都下不动")
		p.Event(h, "buffer", "115 和 NAS 缓冲都下载不动（24 小时 0%），判定死种，请换资源", "error")
		p.Notify("❌ "+Label(t.Dir), "115 和 NAS 缓冲都下载不动（24 小时 0%），判定死种，请换资源")
		return false, inflight
	}
	if q.Progress < 1 {
		if inflight+size > p.bufferMax() && inflight > 0 {
			p.d.QB.Pause(ctx, h, true)
			return false, inflight
		}
		st := strings.ToLower(q.State)
		if strings.HasPrefix(st, "paused") || strings.HasPrefix(st, "stopped") {
			p.d.QB.Pause(ctx, h, false)
		}
		inflight += size
	}
	var files []qbFile
	_ = p.d.QB.Get(ctx, "/api/v2/torrents/files", url.Values{"hash": {h}}, &files)
	var wanted []qbFile
	for _, f := range files {
		if f.Priority > 0 {
			wanted = append(wanted, f)
		}
	}
	for _, f := range wanted {
		if _, done := b.Uploaded[f.Name]; f.Progress < 1 || done {
			continue
		}
		local := p.d.Cfg.BufferOL + "/" + h + "/" + f.Name
		remote := t.Dir + "/" + f.Name
		ldir, lname := split(local)
		rdir, rname := split(remote)
		since, up := b.Uploading[f.Name]
		if !up {
			p.d.OL.RefreshPath(ctx, ldir, 2)
			if e, _ := p.d.OL.GetEntry(ctx, local); e == nil {
				continue
			}
			p.d.OL.RefreshPath(ctx, rdir, 0)
			it, _ := p.d.OL.GetEntry(ctx, remote)
			if it != nil && float64(it.Size) == f.Size && p.samplesMatch(ctx, local, remote, f.Size) {
				b.Uploaded[f.Name] = now()
				continue
			}
			if it != nil {
				_ = p.d.OL.Remove(ctx, rdir, []string{rname})
			}
			_ = p.d.OL.Mkdir(ctx, rdir)
			if err := p.d.OL.Copy(ctx, ldir, rdir, []string{lname}); err != nil {
				p.Event(h, "buffer", "复制到 115 失败："+err.Error(), "warn")
				continue
			}
			b.Uploading[f.Name] = now()
			slog.Info("buffer upload", "mod", "pipeline", "file", cut(remote, 80), "gb", f.Size/1e9)
			continue
		}
		if strings.Contains(busy, lname) {
			continue
		}
		p.d.OL.RefreshPath(ctx, rdir, 0)
		it, _ := p.d.OL.GetEntry(ctx, remote)
		if it != nil && float64(it.Size) == f.Size && p.samplesMatch(ctx, local, remote, f.Size) {
			b.Uploaded[f.Name] = now()
			delete(b.Uploading, f.Name)
		} else if now()-since > uploadTO || (it == nil && now()-since > 600) {
			delete(b.Uploading, f.Name)
		}
	}
	if q.Progress >= 1 && len(wanted) > 0 {
		all := true
		for _, f := range wanted {
			if _, ok := b.Uploaded[f.Name]; !ok {
				all = false
			}
		}
		if all {
			_, _ = p.d.QB.Post(ctx, "/api/v2/torrents/delete", del)
			t.Status = "uploaded"
			p.Event(h, "buffer", "缓冲全部传到 115，已删 NAS 上的文件", "info")
			return true, inflight
		}
	}
	return false, inflight
}

func (p *Pipeline) bufferRun(ctx context.Context, tasks map[string]*Task) []string {
	var hs []string
	for h, t := range tasks {
		if t.Status == "buffer" && t.Buffer != nil {
			hs = append(hs, h)
		}
	}
	if len(hs) == 0 || !p.d.QB.Configured() {
		return nil
	}
	var list []qbTorrent
	if err := p.d.QB.Get(ctx, "/api/v2/torrents/info", url.Values{"category": {bufferCat}}, &list); err != nil {
		slog.Warn("qb list failed", "mod", "pipeline", "err", err)
		return nil
	}
	byHash := map[string]*qbTorrent{}
	for i := range list {
		byHash[list[i].Hash] = &list[i]
	}
	busy := strings.Join(p.d.OL.CopyUndone(ctx), " ")
	sort.Slice(hs, func(a, b int) bool { return tasks[hs[a]].Buffer.Since < tasks[hs[b]].Buffer.Since })
	inflight := 0.0
	for _, h := range hs {
		done := false
		done, inflight = p.bufferOne(ctx, h, tasks[h], byHash[h], busy, inflight)
		if done {
			tasks[h].mark("uploaded")
		}
	}
	return hs
}

// ---------- the tracking round ----------

func (p *Pipeline) Kick() {
	select {
	case p.kick <- struct{}{}:
	default:
	}
}

// Loop runs a round every 2 minutes (115 cannot notify) and whenever kicked.
func (p *Pipeline) Loop(ctx context.Context) {
	tick := time.NewTicker(2 * time.Minute)
	defer tick.Stop()
	time.Sleep(5 * time.Second)
	for {
		p.Run(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-p.kick:
		}
	}
}

// Run one round now (skipped if one is running).
func (p *Pipeline) Run(ctx context.Context) {
	if !p.running.TryLock() {
		return
	}
	defer p.running.Unlock()
	p.RoundAt = now()
	defer func() { p.RoundAt = 0 }()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("pipeline round panic", "mod", "pipeline", "err", r)
		}
	}()
	tasks := p.Load()
	active := 0
	pending := map[string]*Task{}
	for h, t := range tasks {
		switch {
		case t.Status == "downloading":
			pending[h] = t
			active++
		case t.Status == "buffer" || t.Status == "uploaded" || (t.Status == "done" && t.Emby == 0):
			active++
		}
	}
	if active == 0 {
		return
	}
	var tl map[string]clients.OfflineTask
	if len(pending) > 0 {
		var err error
		want := make([]string, 0, len(pending))
		for h := range pending {
			want = append(want, h)
		}
		if tl, err = p.Offline(ctx, 2, true, want...); err != nil {
			slog.Warn("读取 115 离线列表失败，本轮跳过 115 进度", "mod", "pipeline", "err", err)
			pending = map[string]*Task{}
		}
	}
	var ready []string
	for h, t := range pending {
		info, ok := tl[h]
		var ip *clients.OfflineTask
		if ok {
			ip = &info
		}
		p.advanceOffline(ctx, h, t, ip, now()-t.Added, &ready)
	}
	buffered := p.bufferRun(ctx, tasks)
	for h, t := range tasks {
		if t.Status == "uploaded" {
			ready = append(ready, h)
		}
	}
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for _, h := range ready {
		wg.Add(1)
		sem <- struct{}{}
		go func(h string) {
			defer func() { <-sem; wg.Done() }()
			p.finishTraced(ctx, h, tasks[h])
			p.persist(h, tasks[h])
		}(h)
	}
	wg.Wait()
	for h := range pending {
		p.persist(h, tasks[h])
	}
	for _, h := range buffered {
		p.persist(h, tasks[h])
	}
	for _, fn := range p.rounds {
		fn(ctx)
	}
	tasks = p.Load()
	for h, t := range tasks {
		if k := p.kinds[t.kind()]; k != nil && k.Folder(t) == "" {
			continue // confirmed by its own round (AV: MDC), which reports its own failures
		}
		if t.Status == "done" && t.Emby == 0 && now()-max(t.Done, t.Added) > embyGiveUp {
			t.Emby = -now()
			p.Event(h, "emby", "入库 3 小时 Emby 还没刮削（没收到 Emby 推送），请重新生成 strm 并刮削", "error")
			p.Notify("⚠️ "+Label(t.Dir), "入库 3 小时 Emby 还没刮削，请在影库 App 任务详情里处理")
			p.persist(h, t)
		}
	}
}

// Offline: the 115 offline list (cached 10 s), read deep enough to hold every wanted hash that 115 has.
func (p *Pipeline) Offline(ctx context.Context, pages int, cached bool, want ...string) (map[string]clients.OfflineTask, error) {
	p.c115.Lock()
	defer p.c115.Unlock()
	if cached && time.Since(p.c115.at) < 10*time.Second && p.c115.data != nil {
		hit := true
		for _, h := range want {
			if _, ok := p.c115.data[h]; !ok {
				hit = false
			}
		}
		if hit {
			return p.c115.data, nil
		}
	}
	data, err := p.d.C115.Tasks(ctx, pages, want...)
	if err != nil {
		return nil, err
	}
	p.c115.at, p.c115.data = time.Now(), data
	return data, nil
}

func (p *Pipeline) warnOnce(h, key string) bool {
	_, seen := p.warned.LoadOrStore(h+":"+key, true)
	return !seen
}

func (p *Pipeline) offlineTimeout(ctx context.Context, h string, t *Task, info *clients.OfflineTask, age int64) bool {
	if info != nil && info.Size > 0 {
		t.Size = info.Size
	}
	limit := offlineLimit(t.Size)
	if age <= limit {
		return false
	}
	why := fmt.Sprintf("115 离线列表里 %s都找不到这个任务", fmtLimit(limit))
	if info != nil {
		why = fmt.Sprintf("115 离线 %s没下完（%d%%）", fmtLimit(limit), int(t.Percent))
		_ = p.d.C115.TaskDel(ctx, h)
	}
	if err := p.bufferStart(ctx, h, t, why); err != nil {
		why = why + "，改用 NAS 缓冲也失败：" + err.Error()
		p.Event(h, "offline", why, "error")
		p.Notify("❌ "+Label(t.Dir), why)
		p.failed(h, t, "dead", why)
	}
	return true
}

func (p *Pipeline) advanceOffline(ctx context.Context, h string, t *Task, info *clients.OfflineTask, age int64, ready *[]string) {
	if info == nil {
		if p.offlineTimeout(ctx, h, t, nil, age) {
			return
		}
		if p.warnOnce(h, "missing") {
			p.Event(h, "offline", "115 离线列表里暂时找不到", "warn")
		}
		if age > stallHint && t.Stalled == 0 {
			t.Stalled = now()
		}
		return
	}
	old := int(t.Percent)
	t.Percent, t.Name = info.PercentDone, info.Name
	nw := int(t.Percent)
	if nw/25 > old/25 || (nw > 0 && old == 0) {
		msg := fmt.Sprintf("115 离线进度 %d%%", nw)
		if info.Size > 0 && old == 0 {
			msg += fmt.Sprintf("，共 %.1f GB", info.Size/gb)
		}
		p.Event(h, "offline", msg, "info")
	}
	switch {
	case info.Status == -1:
		_ = p.d.C115.TaskDel(ctx, h)
		if err := p.bufferStart(ctx, h, t, "115 离线失败"); err != nil {
			p.failed(h, t, "dead", "115 离线失败，改用 NAS 缓冲也失败："+err.Error())
			p.Notify("❌ "+Label(t.Dir), "115 离线失败，改用 NAS 缓冲也失败："+err.Error())
		}
	case info.Status != 2:
		if p.offlineTimeout(ctx, h, t, info, age) {
			return
		}
		if t.Percent > 0 {
			t.Stalled = 0
		} else if age > stallHint && t.Stalled == 0 {
			t.Stalled = now()
			why := tern(info.Size == 0, "还没拿到种子信息", "没有进度")
			p.Event(h, "offline", fmt.Sprintf("115 离线 %d 分钟仍是 0%%（%s）", age/60, why), "warn")
		}
	default:
		if _, ok := t.TS["offline"]; !ok {
			t.mark("offline")
			p.Event(h, "offline", "115 离线下载完成"+tern(info.Name != "", "："+info.Name, ""), "info")
		}
		*ready = append(*ready, h)
	}
}

func (p *Pipeline) finishTraced(ctx context.Context, h string, t *Task) {
	before := t.Status
	if _, ok := t.TS["strm_start"]; !ok {
		t.mark("strm_start")
		p.Event(h, "strm", "开始生成 strm", "info")
	}
	p.finishOne(ctx, h, t)
	if t.Status != before {
		t.mark("strm")
		res := map[string]string{"done": "完成", "superseded": "库里已有同一集的其他版本，没替换", "no-video": "没认出可入库的视频",
			"strm-failed": "连续出错，已停止重试", "needs-id": "等待指定作品"}[t.Status]
		if res == "" {
			res = t.Status
		}
		msg := "生成 strm " + res
		if n := len(t.Strm); n > 0 {
			msg += fmt.Sprintf("，共 %d 个", n)
		}
		p.Event(h, "strm", msg, tern(t.Status == "done", "info", "warn"))
	}
}

type strmResult struct {
	made             []string
	replaced, linked int
	kept, nvid       int
	zero             []string
}

func (p *Pipeline) finishOne(ctx context.Context, h string, t *Task) {
	if strings.Contains(t.Dir+"/", "/待识别/") {
		if t.Status != "needs-id" {
			t.Status, t.Done = "needs-id", now()
			_, last := split(t.Dir)
			p.Notify("❓ "+last, "已下载到 115「待识别」，没有对应的 TMDb 条目，不会入库。请在影库 App 任务详情里「改为另一部」选定作品")
		}
		return
	}
	if k := p.kinds[t.kind()]; k != nil {
		p.finishKind(ctx, h, t, k)
		return
	}
	scope := t.Name
	if t.Buffer != nil {
		tops := map[string]bool{}
		for n := range t.Buffer.Uploaded {
			tops[strings.SplitN(n, "/", 2)[0]] = true
		}
		if len(tops) == 1 {
			for k := range tops {
				scope = k
			}
		}
	}
	lk := p.dirLock(t.Dir)
	lk.Lock()
	res, err := p.makeStrms(ctx, t.Dir, t.Meta, scope)
	lk.Unlock()
	if err != nil {
		t.StrmErrors++
		p.Event(h, "strm", fmt.Sprintf("生成 strm 出错（第 %d 次）：%v", t.StrmErrors, err), "warn")
		if t.StrmErrors >= strmMaxErr {
			t.Status = "strm-failed"
			t.mark("failed")
			p.Notify("❌ "+Label(t.Dir), fmt.Sprintf("生成 strm 连续失败 %d 次，已停止重试：%v", t.StrmErrors, err))
		}
		return
	}
	how := tern(t.Buffer != nil, "NAS 缓冲上传", "115 离线")
	if len(res.made) == 0 && res.linked == 0 && res.kept == 0 && res.nvid == 0 && t.Buffer == nil && t.EmptyRounds < 6 {
		t.EmptyRounds++ // 115 may list the folder a little after finishing
		return
	}
	switch {
	case len(res.made) > 0 || res.linked > 0:
		t.Status = "done"
		p.BlacklistDrop(h)
	case res.kept > 0:
		t.Status = "superseded"
	default:
		t.Status = "no-video"
		p.failed(h, t, "no-video", "没有可入库的视频")
	}
	if t.Done == 0 {
		t.Done = now()
	}
	for _, m := range res.made {
		t.Strm = append(t.Strm, strings.TrimPrefix(m, p.libOL+"/"))
	}
	if len(res.made) == 0 {
		if res.linked == 0 && res.kept == 0 && t.Warned == 0 {
			t.Warned = now()
			p.Event(h, "strm", how+"完成，但没认出可入库的视频（集数解析失败？）", "warn")
			p.Notify("⚠️ "+Label(t.Dir), how+"完成，但没认出可入库的视频（集数解析失败？）")
		}
		return
	}
	roots := map[string]bool{}
	for _, m := range res.made {
		if i := strings.LastIndex(m, "/Season "); i > 0 {
			roots[m[:i]] = true
		} else {
			d, _ := split(m)
			roots[d] = true
		}
	}
	var paths []string
	for r := range roots {
		paths = append(paths, p.embyPath(r))
	}
	sort.Strings(paths)
	if p.d.Emby.Configured() {
		typ := tern(t.Meta.Str("type") == "电影", "Movie", "Series")
		pid := t.Meta.Str("tmdbid")
		how2 := p.d.Emby.Nudge(ctx, paths, tern(pid != "", "Tmdb", ""), pid, typ)
		p.Event(h, "emby", tern(how2 == "refresh", "已让 Emby 刷新这一部", "已通知 Emby 扫描新目录"), "info")
	}
	msg := fmt.Sprintf("%s完成，入库 %d 个文件", how, len(res.made))
	if res.replaced > 0 {
		msg += fmt.Sprintf("（替换旧版本 %d 个）", res.replaced)
	}
	if len(res.zero) > 0 {
		msg += fmt.Sprintf("；另有 %d 个第 0 集/超范围的集没入库，需要手动对应特别篇", len(res.zero))
	}
	p.Event(h, "strm", msg+"，等待 Emby 刮削", "info")
	p.Notify("📦 "+Label(t.Dir), msg+"，等待 Emby 刮削…")
	if p.subs != nil {
		p.subs(h, t, res.made)
	}
}

func (p *Pipeline) embyPath(libOLPath string) string {
	return strings.TrimRight(p.d.Cfg.EmbyLibRoot, "/") + strings.TrimPrefix(libOLPath, p.libOL)
}

// EmbyFolder: the task's work folder as Emby sees it.
func (p *Pipeline) EmbyFolder(t *Task) (string, error) {
	parts := strings.Split(t.Dir, "/")
	base := len(strings.Split(p.root, "/"))
	if len(parts) < base+2 {
		return "", errors.New("目录太短")
	}
	return p.embyPath(p.libOL + "/" + parts[base] + "/" + parts[base+1]), nil
}

// ---------- Emby confirmation ----------

// OnEmbyItems: Emby pushed LibraryChanged for these items → confirm the waiting tasks under their folders.
func (p *Pipeline) OnEmbyItems(ctx context.Context, ids []string) {
	if len(ids) == 0 {
		return
	}
	r, err := p.d.Emby.Items(ctx, url.Values{"Ids": {strings.Join(ids, ",")}, "Fields": {"Path,ProviderIds"}})
	if err != nil {
		slog.Warn("emby push lookup failed", "mod", "pipeline", "err", err)
		return
	}
	var paths []string
	for _, it := range r.Items {
		paths = append(paths, it.Path)
	}
	n := p.ConfirmWaiting(ctx, paths, "")
	slog.Info("emby push", "mod", "pipeline", "items", len(ids), "confirmed", n)
}

// ConfirmWaiting checks the tasks waiting for Emby (paths nil = all of them; only = one hash). → confirmed count.
func (p *Pipeline) ConfirmWaiting(ctx context.Context, paths []string, only string) int {
	n := 0
	for h, t := range p.Load() {
		if t.Status != "done" || t.Emby > 0 || (only != "" && h != only) {
			continue
		}
		k := p.kinds[t.kind()]
		var folder string
		var err error
		if k != nil {
			if folder = k.Folder(t); folder == "" {
				continue
			}
		} else if folder, err = p.EmbyFolder(t); err != nil {
			continue
		}
		if paths != nil {
			hit := false
			for _, x := range paths {
				hit = hit || strings.HasPrefix(x, folder)
			}
			if !hit {
				continue
			}
		}
		var at int64
		var warn, msg string
		if k != nil {
			at, msg = k.Confirm(ctx, h, t)
		} else {
			at, warn, msg = p.embyCheck(ctx, h, t)
		}
		if at > 0 {
			p.Mutate(h, func(cur *Task) bool {
				cur.Emby = at
				if warn != "" {
					cur.IdentityWarn = warn
				}
				cur.mark("emby")
				return true
			})
			p.Event(h, "emby", fmt.Sprintf("Emby 已刮削：%s，距提交 %s", msg, dur(at-t.Added)), "info")
			if k == nil {
				p.Notify("✅ "+Label(t.Dir), "Emby 已刮削："+msg)
			}
			n++
		}
	}
	return n
}

func dur(sec int64) string {
	switch {
	case sec < 60:
		return fmt.Sprintf("%d 秒", sec)
	case sec < 3600:
		return fmt.Sprintf("%d 分钟", sec/60)
	default:
		return fmt.Sprintf("%.1f 小时", float64(sec)/3600)
	}
}

type embyHit struct {
	ID             string            `json:"Id"`
	Name           string            `json:"Name"`
	Path           string            `json:"Path"`
	ProductionYear int               `json:"ProductionYear"`
	ProviderIds    map[string]string `json:"ProviderIds"`
	ImageTags      map[string]string `json:"ImageTags"`
}

// embyCheck → (confirmed at, identity warning, summary).
func (p *Pipeline) embyCheck(ctx context.Context, h string, t *Task) (int64, string, string) {
	parts := strings.Split(t.Dir, "/")
	base := len(strings.Split(p.root, "/"))
	lib, folder := parts[base], parts[base+1]
	want := p.embyPath(p.libOL + "/" + lib + "/" + folder)
	title := policy.Replace(`\s*(\(\d{4}\))?\s*(\[tmdbid=\d+\])?$`, folder, "")
	fid := ""
	if m := policy.Find(`\[tmdbid=(\d+)\]`, folder); m != nil {
		fid = m[1]
	} else {
		fid = t.Meta.Str("tmdbid")
	}
	typ := tern(lib == "电影", "Movie", "Series")
	get := func(q url.Values) []embyHit {
		q.Set("Recursive", "true")
		q.Set("IncludeItemTypes", typ)
		q.Set("Fields", "Path,ProviderIds,ProductionYear")
		var r struct{ Items []embyHit }
		if err := p.d.Emby.Get(ctx, "/Items", q, &r); err != nil {
			slog.Warn("emby check failed", "mod", "pipeline", "err", err)
		}
		return r.Items
	}
	under := func(xs []embyHit) []embyHit {
		var out []embyHit
		for _, x := range xs {
			if strings.HasPrefix(x.Path, want) {
				out = append(out, x)
			}
		}
		return out
	}
	var items []embyHit
	if fid != "" {
		all := get(url.Values{"AnyProviderIdEquals": {"Tmdb." + fid}})
		items = under(all)
		if len(items) == 0 {
			for _, x := range all {
				if x.ProviderIds["Tmdb"] == fid {
					items = append(items, x)
				}
			}
		}
	}
	if len(items) == 0 {
		items = under(get(url.Values{"SearchTerm": {title}}))
	}
	if len(items) == 0 {
		return 0, "", ""
	}
	it := items[0]
	if it.ProviderIds["Tmdb"] == "" || it.ImageTags["Primary"] == "" {
		return 0, "", ""
	}
	warn := ""
	if m := policy.Find(`\[tmdbid=(\d+)\]`, folder); m != nil && it.ProviderIds["Tmdb"] != m[1] {
		warn = fmt.Sprintf("Emby 认成了 TMDb %s（目录是 %s）", it.ProviderIds["Tmdb"], m[1])
	} else if lib == "电影" {
		if why := policy.YearConflict(first(t.Name, t.Title), fmt.Sprint(it.ProductionYear), []string{it.Name, folder}); why != "" {
			warn = fmt.Sprintf("%s：Emby 刮成了「%s」(%d)", why, it.Name, it.ProductionYear)
		}
	}
	if warn != "" {
		p.Event(h, "emby", "可能认错："+warn, "error")
		p.Notify("⚠️ 可能认错 "+Label(t.Dir), warn+"。不对的话在影库 App 任务详情里「改为另一部」")
	}
	return now(), warn, fmt.Sprintf("%s (%d) TMDb %s", it.Name, it.ProductionYear, it.ProviderIds["Tmdb"])
}
