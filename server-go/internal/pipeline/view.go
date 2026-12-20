package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
)

// Step is one of the six steps the app shows per task.
type Step struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	State  string `json:"state"`
	Start  *int64 `json:"start"`
	End    *int64 `json:"end"`
	Events int    `json:"events"`
	Last   string `json:"last"`
	Warn   bool   `json:"warn"`
}

var stepEvents = map[string][]string{"select": {"select"}, "submit": {"submit"}, "download": {"offline", "buffer"},
	"strm": {"strm", "subs"}, "scrape": {"emby"}, "finish": {"manual"}}

var pickBy = map[string]string{"subscription": "订阅更新", "auto": "自动入库", "manual": "手动入库", "reselect": "手动换资源",
	"rss": "RSS 追更", "catalog": "追更目录", "inbox": "收件箱接手"}

// PickLabel: how a task's release was chosen (meta.pick.by), as the app shows it ("" when unknown).
func PickLabel(m Meta) string { return pickBy[Meta(m.Map("pick")).Str("by")] }

func ptr(v int64) *int64 {
	if v == 0 {
		return nil
	}
	return &v
}

func orV(xs ...int64) int64 {
	for _, x := range xs {
		if x != 0 {
			return x
		}
	}
	return 0
}

func (t *Task) times() [6][2]int64 {
	ts := t.TS
	sub := orV(ts["submitted"], t.Added)
	dlEnd := ts["offline"]
	if t.Buffer != nil {
		dlEnd = ts["uploaded"]
	}
	dlEnd = orV(dlEnd, ts["strm_start"], tern(t.Status == "done", t.Done, 0))
	strmStart := orV(ts["strm_start"], dlEnd)
	strmEnd := orV(ts["strm"], t.Done)
	scrapeEnd := orV(ts["emby"], tern(t.Emby > 0, t.Emby, 0))
	pk, _ := Meta(t.Meta.Map("pick")).Int("at")
	sel := orV(ts["select"], int64(pk), sub)
	return [6][2]int64{{sel, sel}, {sub, sub}, {sub, dlEnd}, {strmStart, tern(strmStart != 0, strmEnd, 0)},
		{strmEnd, tern(strmEnd != 0, scrapeEnd, 0)}, {scrapeEnd, scrapeEnd}}
}

// Steps → (stage text, steps, failed).
func Steps(t *Task) (string, []Step, bool) {
	st := t.Status
	via := tern(t.Buffer != nil, "NAS 缓冲", "115 离线")
	keys := []string{"select", "submit", "download", "strm", "scrape", "finish"}
	labels := []string{"搜索选片", "提交", via, "生成 strm", "Emby 刮削", "完成"}
	av := t.kind() == "av"
	if av {
		labels[3], labels[4] = "写入 MDC 收件箱", "MDC 刮削"
	}
	pos, hasPos := map[string]int{"downloading": 2, "buffer": 2, "uploaded": 3, "scraping": 4, "done": tern(t.Emby > 0, 6, 4)}[st]
	if !hasPos && st == "done" {
		pos, hasPos = tern(t.Emby > 0, 6, 4), true
	}
	_, hasOff := t.TS["offline"]
	dlDone := st == "downloading" && hasOff
	if dlDone {
		pos = 3
	}
	errAt, hasErr := map[string]int{"too-big": 2, "dead": 2, "no-video": 3, "strm-failed": 3, "needs-id": 3, "scrape-failed": 4}[st]
	if st == "done" && t.Emby < 0 {
		errAt, hasErr = 4, true
	}
	times := t.times()
	steps := make([]Step, 0, 6)
	for i, k := range keys {
		var state string
		switch {
		case st == "superseded" || st == "cancelled":
			state = tern(i <= 1, "done", "skipped")
		case hasErr:
			state = tern(i < errAt, "done", tern(i == errAt, "error", "pending"))
		default:
			state = tern(i < pos, "done", tern(i == pos, "active", "pending"))
		}
		s, e := times[i][0], times[i][1]
		switch state {
		case "pending", "skipped":
			s, e = 0, 0
		case "active":
			e = 0
		case "error":
			e = orV(t.TS["failed"], e, tern(t.Emby < 0, -t.Emby, 0), t.Done)
		}
		steps = append(steps, Step{Key: k, Label: labels[i], State: state, Start: ptr(s), End: ptr(e)})
	}
	stage := map[string]string{"downloading": via + "下载中", "buffer": "NAS 缓冲下载，逐个上传 115", "uploaded": "等待生成 strm",
		"strm-failed": "生成 strm 连续失败，已停止重试", "needs-id": "没有 TMDb 条目，请选择作品后入库", "too-big": "种子太大，已放弃",
		"dead": "下载失败", "no-video": "没认出可入库的视频", "superseded": "库里已有其他版本", "cancelled": "已取消",
		"scrape-failed": "MDC 刮削失败"}[st]
	if st == "needs-id" && t.kind() == "hentai" {
		stage = "Bangumi 上没找到这部，请指定 Bangumi ID"
	}
	if stage == "" {
		stage = st
	}
	if dlDone {
		stage = "生成 strm 中"
	}
	if hasErr && t.FailReason != "" && (st == "dead" || st == "too-big" || st == "no-video" || st == "scrape-failed") {
		stage += "：" + t.FailReason
	}
	if st == "done" {
		stage = tern(t.Emby > 0, "已入库", tern(t.Emby < 0, "Emby 未能刮削，需手动识别", "已生成 strm，等待 Emby 刮削"))
		if av && t.Emby == 0 {
			stage = tern(t.Meta.Str("mdc") == "scraping", "MDC 刮削中", "已写入 MDC 收件箱，等待交给 MDC")
			if e := t.Meta.Str("mdc_err"); e != "" {
				stage = e
			}
		}
		if t.IdentityWarn != "" {
			stage = "可能认错：" + t.IdentityWarn
		}
	}
	return stage, steps, hasErr
}

func eventGroups(steps []Step) map[string]string {
	g := map[string]string{}
	for k, es := range stepEvents {
		for _, e := range es {
			g[e] = k
		}
	}
	for _, s := range steps {
		if s.State == "error" {
			g["manual"] = s.Key
			break
		}
	}
	return g
}

func active(t *Task) bool {
	switch t.Status {
	case "downloading", "buffer", "uploaded", "scraping":
		return true
	}
	return t.Status == "done" && t.Emby == 0
}

// List is GET /v1/pipeline: active tasks + the latest `limit`, with live 115 / qB progress.
func (p *Pipeline) List(ctx context.Context, limit int, live bool) map[string]any {
	tasks := p.Load()
	hs := make([]string, 0, len(tasks))
	for h := range tasks {
		hs = append(hs, h)
	}
	sort.Slice(hs, func(a, b int) bool { return tasks[hs[a]].Added > tasks[hs[b]].Added })
	var keep []string
	in := map[string]bool{}
	for _, h := range hs {
		if active(tasks[h]) {
			keep, in[h] = append(keep, h), true
		}
	}
	for i, h := range hs {
		if i < limit && !in[h] {
			keep = append(keep, h)
		}
	}
	var c115 map[string]clients.OfflineTask
	qbt := map[string]qbTorrent{}
	if live {
		dl, buf := false, false
		for _, h := range keep {
			dl = dl || tasks[h].Status == "downloading"
			buf = buf || tasks[h].Status == "buffer"
		}
		if dl && p.d.C115.Configured() {
			var err error
			if c115, err = p.Offline(ctx, 2, true); err != nil {
				slog.Warn("pipeline list: 115 list failed", "mod", "pipeline", "err", err)
			}
		}
		if buf && p.d.QB.Configured() {
			var list []qbTorrent
			if err := p.d.QB.Get(ctx, "/api/v2/torrents/info", url.Values{"category": {bufferCat}}, &list); err == nil {
				for _, q := range list {
					qbt[q.Hash] = q
				}
			}
		}
	}
	out := make([]map[string]any, 0, len(keep))
	for _, h := range keep {
		t := tasks[h]
		stage, steps, failed := Steps(t)
		_, hasOff := t.TS["offline"]
		dlDone := t.Status == "downloading" && hasOff
		group := eventGroups(steps)
		evs := p.d.St.Events(h)
		for i := range steps {
			var mine []int
			for j, e := range evs {
				g := group[e.Step]
				if g == "" {
					g = "finish"
				}
				if g == steps[i].Key {
					mine = append(mine, j)
				}
			}
			steps[i].Events = len(mine)
			if len(mine) > 0 {
				steps[i].Last = cut(evs[mine[len(mine)-1]].Msg, 120)
			}
			for _, j := range mine {
				if evs[j].Level == "warn" || evs[j].Level == "error" {
					steps[i].Warn = true
				}
			}
		}
		m := t.Meta
		// meta.episodes is in library (TMDb) numbering already: subscriptions and merged-season picks convert
		// before submitting (the plugin stored the release's own numbers and added ep_offset here)
		eps := append([]int{}, m.Ints("episodes")...)
		sort.Ints(eps)
		title := m.Str("title")
		if title == "" {
			parts := strings.Split(t.Dir, "/")
			if strings.Contains(t.Dir, "/Season ") && len(parts) > 1 {
				title = parts[len(parts)-2]
			} else {
				title = parts[len(parts)-1]
			}
		}
		typ := tern(m.Str("type") == "电影" || strings.Contains(t.Dir, "/电影/"), "movie", "tv")
		var season any
		if v, ok := m.Int("merged_season"); ok {
			season = v
		} else if v, ok := m.Int("season"); ok {
			season = v
		}
		var tmdbid, subID, year any
		if v, ok := m.Int("tmdbid"); ok {
			tmdbid = v
		}
		if v, ok := m.Int("sub_id"); ok {
			subID = v
		}
		if y := m.Str("year"); y != "" {
			year = y
		}
		var stalled, bufferAt any
		if t.Status == "downloading" && !dlDone {
			if t.Stalled != 0 {
				stalled = t.Stalled
			}
			if t.Buffer == nil {
				bufferAt = t.Added + offlineLimit(t.Size)
			}
		}
		row := map[string]any{"hash": h, "kind": "media", "status": t.Status, "stage": stage, "steps": steps, "failed": failed,
			"dir": t.Dir, "name": first(t.Name, t.Title), "added": t.Added, "done": nz(t.Done), "emby": nz(t.Emby),
			"identityWarn": t.IdentityWarn, "percent": t.Percent, "strm": len(t.Strm), "stalled": stalled, "bufferAt": bufferAt,
			"episodes": eps, "subId": subID, "source": pickBy[Meta(m.Map("pick")).Str("by")], "title": title, "year": year,
			"tmdbid": tmdbid, "season": season, "type": typ, "category": tern(m.Str("kind") != "", m.Str("kind"), "media")}
		if info, ok := c115[h]; ok {
			row["percent"], row["size"], row["rate"], row["peers"] = info.PercentDone, info.Size, info.Rate, info.Peers
			if info.Name != "" {
				row["name"] = info.Name
			}
		}
		if q, ok := qbt[h]; ok {
			row["percent"] = float64(int(q.Progress*1000+0.5)) / 10
			row["size"], row["rate"], row["eta"] = orF(q.TotalSize, q.Size), q.DLSpeed, q.ETA
			if q.Name != "" {
				row["name"] = q.Name
			}
		}
		if b := t.Buffer; b != nil {
			var up []string
			for k := range b.Uploading {
				if len(up) < 5 {
					up = append(up, k)
				}
			}
			row["buffer"] = map[string]any{"reason": b.Reason, "since": b.Since, "uploaded": len(b.Uploaded), "uploading": orEmpty(up)}
		}
		out = append(out, row)
	}
	return map[string]any{"ok": true, "tasks": out, "adult": []any{}, "ts": time.Now().Unix()}
}

func nz(v int64) any {
	if v == 0 {
		return nil
	}
	return v
}

func orF(a, b float64) float64 {
	if a != 0 {
		return a
	}
	return b
}

func orEmpty(xs []string) []string {
	if xs == nil {
		return []string{}
	}
	return xs
}

// TaskEvents: {events:[{at, step, group, level, msg}], ts}.
func (p *Pipeline) TaskEvents(h string) map[string]any {
	t := p.Get(h)
	var steps []Step
	if t != nil {
		_, steps, _ = Steps(t)
	}
	g := eventGroups(steps)
	out := []map[string]any{}
	for _, e := range p.d.St.Events(h) {
		grp := g[e.Step]
		if grp == "" {
			grp = "finish"
		}
		out = append(out, map[string]any{"at": e.At, "step": e.Step, "group": grp, "level": e.Level, "msg": e.Msg})
	}
	ts := map[string]int64{}
	if t != nil && t.TS != nil {
		ts = t.TS
	}
	return map[string]any{"ok": true, "hash": h, "events": out, "ts": ts}
}

// Files: per-file progress while buffering, the 115 offline state while downloading, the videos once done.
func (p *Pipeline) Files(ctx context.Context, h string) map[string]any {
	t := p.Get(h)
	if t == nil {
		return map[string]any{"ok": false, "error": "任务不存在"}
	}
	out := map[string]any{"ok": true, "status": t.Status, "files": []any{}, "offline": nil, "note": ""}
	switch {
	case t.Status == "buffer" && p.d.QB.Configured():
		var fs []qbFile
		if err := p.d.QB.Get(ctx, "/api/v2/torrents/files", url.Values{"hash": {h}}, &fs); err != nil {
			out["note"] = "读取 qB 失败：" + err.Error()
			break
		}
		files := []map[string]any{}
		for i, f := range fs {
			if i >= 300 {
				break
			}
			_, up := t.Buffer.Uploaded[f.Name]
			files = append(files, map[string]any{"name": f.Name, "size": f.Size, "progress": float64(int(f.Progress*1000+0.5)) / 10, "uploaded": up})
		}
		out["files"] = files
		var qs []map[string]any
		if p.d.QB.Get(ctx, "/api/v2/torrents/info", url.Values{"hashes": {h}}, &qs) == nil && len(qs) > 0 {
			q := qs[0]
			out["qb"] = map[string]any{"state": q["state"], "seeds": q["num_seeds"], "peers": q["num_leechs"], "swarmSeeds": q["num_complete"],
				"rate": q["dlspeed"], "eta": q["eta"]}
		}
	case t.Status == "downloading":
		tl, err := p.Offline(ctx, 2, true, h)
		if err != nil {
			out["note"] = "读取 115 离线列表失败：" + err.Error()
			break
		}
		if info, ok := tl[h]; ok {
			out["offline"] = map[string]any{"status": info.Status, "percent": info.PercentDone, "size": info.Size, "peers": info.Peers,
				"rate": info.Rate, "added": info.AddTime, "updated": info.LastUpdate}
			if info.Size == 0 {
				out["note"] = "115 还没拿到种子信息（文件列表、大小都没有）：多半是 115 离线服务器连不上这个种子的做种者"
			}
		} else {
			out["note"] = "115 离线列表里暂时找不到这个任务"
		}
	case (t.Status == "done" || t.Status == "uploaded") && t.Name != "":
		base := t.Dir + "/" + t.Name
		if e, _ := p.d.OL.GetEntry(ctx, base); e == nil {
			return out
		}
		w, err := p.d.OL.Walk(ctx, base)
		if err != nil {
			out["note"] = "列 115 目录失败：" + err.Error()
			break
		}
		files := []map[string]any{}
		for _, f := range w {
			if hasExt(f.Path, videoExt) && len(files) < 300 {
				files = append(files, map[string]any{"name": f.Path[len(t.Dir)+1:], "size": f.Size, "progress": 100.0})
			}
		}
		out["files"] = files
	}
	return out
}

func (p *Pipeline) touchAPI(t *Task) { t.APITS = float64(time.Now().UnixNano()) / 1e9 }

// Cancel: delete the 115 task and what it downloaded, drop the buffer, mark cancelled.
func (p *Pipeline) Cancel(ctx context.Context, hashes []string) map[string]any {
	var names []string
	var tl map[string]clients.OfflineTask
	if p.d.C115.Configured() {
		tl, _ = p.d.C115.Tasks(ctx, 5)
	}
	for _, h := range hashes {
		h = strings.ToLower(h)
		t := p.Get(h)
		if t == nil {
			continue
		}
		nm := first(t.Name, tl[h].Name)
		if p.d.C115.Configured() {
			_ = p.d.C115.TaskDel(ctx, h)
		}
		if p.d.QB.Configured() && t.Buffer != nil {
			_, _ = p.d.QB.Post(ctx, "/api/v2/torrents/delete", url.Values{"hashes": {h}, "deleteFiles": {"true"}})
		}
		if nm != "" {
			p.d.OL.RefreshPath(ctx, t.Dir, 0)
			if e, _ := p.d.OL.GetEntry(ctx, t.Dir+"/"+nm); e != nil {
				if err := p.d.OL.Remove(ctx, t.Dir, []string{nm}); err != nil {
					slog.Warn("cancel: remove failed", "mod", "pipeline", "name", nm, "err", err)
				}
			}
		}
		p.Mutate(h, func(c *Task) bool { c.Status = "cancelled"; p.touchAPI(c); return true })
		p.Event(h, "manual", "已取消：删除 115 离线任务和已下载的文件", "warn")
		names = append(names, first(nm, h))
	}
	return map[string]any{"ok": true, "cancelled": len(names), "names": orEmpty(names)}
}

// Retry: strm = regenerate; buffer = switch to the NAS buffer; offline = resubmit to 115.
func (p *Pipeline) Retry(ctx context.Context, h, mode string) map[string]any {
	t := p.Get(h)
	if t == nil {
		return map[string]any{"ok": false, "error": "任务不存在或流水线未就绪"}
	}
	note := "已在后台推进"
	switch mode {
	case "buffer":
		if err := p.bufferStart(ctx, h, t, "手动改用 NAS 缓冲"); err != nil {
			return map[string]any{"ok": false, "error": err.Error()}
		}
	case "offline":
		_ = p.d.C115.TaskDel(ctx, h)
		cid, err := p.d.C115.MkdirP(ctx, strings.TrimPrefix(t.Dir, "/115"))
		ok, why := false, ""
		if err != nil {
			why = err.Error()
		} else {
			ok, why = p.d.C115.OfflineAdd(ctx, indexer.WithTrackers(first(t.URL, "magnet:?xt=urn:btih:"+h)), cid)
		}
		if !ok {
			return map[string]any{"ok": false, "error": "115 离线提交失败：" + why}
		}
		if p.d.QB.Configured() && t.Buffer != nil {
			_, _ = p.d.QB.Post(ctx, "/api/v2/torrents/delete", url.Values{"hashes": {h}, "deleteFiles": {"true"}})
		}
		t.Buffer = nil
		t.Status, t.Added, t.Percent = "downloading", now(), 0
		note = "已重新提交 115 离线"
	default:
		mode = "strm"
		t.Status, t.Emby, t.Done, t.IdentityWarn = "uploaded", 0, 0, ""
	}
	t.StrmErrors, t.EmptyRounds, t.Warned, t.FailReason, t.Stalled = 0, 0, 0, "", 0
	redo := []string{"strm_start", "strm", "emby", "failed"}
	if mode != "strm" {
		redo = append(redo, "offline", "uploaded")
	}
	for _, k := range redo {
		delete(t.TS, k)
	}
	p.touchAPI(t)
	_ = p.d.St.Put(coll, h, t)
	p.Event(h, "manual", "手动"+map[string]string{"strm": "重新生成 strm", "buffer": "改用 NAS 缓冲", "offline": "重新提交 115 离线"}[mode], "info")
	p.Kick()
	return map[string]any{"ok": true, "status": t.Status, "note": note}
}

// Remove drops ended task records (active ones stay).
func (p *Pipeline) Remove(hashes []string) map[string]any {
	gone, kept := []string{}, []string{}
	for _, h := range hashes {
		h = strings.ToLower(h)
		t := p.Get(h)
		if t == nil {
			continue
		}
		if t.Status == "downloading" || t.Status == "buffer" || (t.Status == "uploaded" && t.Emby == 0) {
			kept = append(kept, h)
			continue
		}
		_ = p.d.St.Delete(coll, h)
		p.d.St.DeleteEvents(h)
		gone = append(gone, h)
	}
	return map[string]any{"ok": true, "removed": gone, "active": kept}
}

// Delete one task (stops it); files=true also removes its 115 files, strm and subtitles. Not blacklisted.
func (p *Pipeline) Delete(ctx context.Context, h string, files bool) map[string]any {
	t := p.Get(h)
	if t == nil {
		return map[string]any{"ok": false, "error": "任务不存在"}
	}
	removed, errs := []string{}, []string{}
	rm := func(path string) {
		if e, _ := p.d.OL.GetEntry(ctx, path); e != nil {
			d, n := split(path)
			if err := p.d.OL.Remove(ctx, d, []string{n}); err != nil {
				errs = append(errs, cut(path, 60)+"："+err.Error())
			} else {
				removed = append(removed, path)
			}
		}
	}
	if p.d.C115.Configured() {
		_ = p.d.C115.TaskDel(ctx, h)
	}
	if p.d.QB.Configured() && (t.Buffer != nil || t.Status == "buffer") {
		if _, err := p.d.QB.Post(ctx, "/api/v2/torrents/delete", url.Values{"hashes": {h}, "deleteFiles": {"true"}}); err != nil {
			errs = append(errs, "qB："+err.Error())
		}
	}
	if files {
		for _, rel := range t.Strm {
			stub := p.libOL + "/" + rel
			if e, _ := p.d.OL.GetEntry(ctx, stub); e != nil {
				if remote := p.d.OL.RemoteOfStrm(ctx, stub); remote != "" && strings.HasPrefix(remote, p.root+"/") {
					rm(remote)
				}
			}
			d, n := split(stub)
			stem := strings.TrimSuffix(n, ".strm")
			if list, err := p.d.OL.List(ctx, d, false); err == nil {
				for _, e := range list {
					if strings.HasPrefix(e.Name, stem+".") && hasExt(e.Name, subExt) {
						rm(d + "/" + e.Name)
					}
				}
			}
			rm(stub)
		}
		if t.Name != "" {
			rm(t.Dir + "/" + t.Name)
		}
		if t.kind() == "av" { // MDC's folder (NFO, images) and the 115 folder it was moved to; or the inbox strm
			if tg := t.Meta.Str("target"); strings.HasPrefix(tg, "AV/library/") && strings.Count(tg, "/") >= 4 {
				d, _ := split(tg)
				rm(p.libOL + "/" + d)
				rm(p.root + "/AV/" + strings.TrimPrefix(d, "AV/library/"))
			} else if n := t.Meta.Str("strm"); n != "" {
				rm(p.libOL + "/AV/download/" + n)
			}
		}
	}
	_ = p.d.St.Delete(coll, h)
	p.d.St.DeleteEvents(h)
	out := map[string]any{"ok": len(errs) == 0, "removed": removed, "errors": errs}
	if len(errs) > 0 {
		out["error"] = strings.Join(errs, "；")
	}
	return out
}

// Reselect: cancel + blacklist the old release, submit the new one into the same folder with the same meta.
func (p *Pipeline) Reselect(ctx context.Context, h, magnet, title string, buffer bool) (map[string]any, error) {
	t := p.Get(h)
	if t == nil {
		return nil, errors.New("任务不存在")
	}
	nh := indexer.Btih(magnet)
	switch {
	case nh == "":
		return nil, errors.New("只支持磁力链接")
	case nh == h:
		return nil, errors.New("选的就是当前资源")
	}
	if t.Status == "downloading" || t.Status == "buffer" {
		p.Cancel(ctx, []string{h})
	}
	p.BlacklistAdd(h, "手动换资源", t)
	p.BlacklistDrop(nh)
	meta := Meta{}
	for k, v := range t.Meta {
		meta[k] = v
	}
	meta["replaced_from"] = h
	meta["pick"] = map[string]any{"by": "reselect", "at": now(), "title": cut(title, 300)}
	nh, err := p.Submit(ctx, magnet, t.Dir, cut(title, 300), meta)
	if err != nil {
		return nil, err
	}
	p.Event(h, "manual", fmt.Sprintf("已换成另一个资源：%s（%s）", cut(title, 120), short(nh)), "warn")
	p.Event(nh, "submit", fmt.Sprintf("由 %s 换来（%s）", short(h), cut(first(t.Name, t.Title), 100)), "info")
	out := map[string]any{"ok": true, "hash": nh}
	if buffer {
		if r := p.Retry(ctx, nh, "buffer"); r["ok"] == false {
			out["warning"] = r["error"]
		}
	}
	return out, nil
}

// BlacklistView: {items:[{hash, at, reason, title, dir}]} newest first.
func (p *Pipeline) BlacklistView() map[string]any {
	all := p.Blacklist()
	items := []map[string]any{}
	for h, e := range all {
		items = append(items, map[string]any{"hash": h, "at": e.At, "reason": e.Reason, "title": e.Title, "dir": e.Dir})
	}
	sort.Slice(items, func(a, b int) bool { return items[a]["at"].(int64) > items[b]["at"].(int64) })
	if len(items) > 300 {
		items = items[:300]
	}
	return map[string]any{"ok": true, "items": items}
}
