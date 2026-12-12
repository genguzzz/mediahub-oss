package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// Retarget moves a task that landed under the wrong work (or waits in 待识别) to another work (the plugin's
// /retarget): its 115 folder or file moves into the new work's folder, the strm pointing at it are removed (and
// the old folders when nothing else is left in them), the task takes the new folder and work, and the next round
// builds the strm and tells Emby. dryRun only plans. → {ok, from, dir, name, removed}.
func (p *Pipeline) Retarget(ctx context.Context, h string, m *tmdb.Media, season *int, dryRun bool) (map[string]any, error) {
	t := p.Get(h)
	if t == nil {
		return nil, errors.New("任务不存在")
	}
	if t.Status == "downloading" || t.Status == "buffer" {
		return nil, errors.New("还在下载，等下载完再改")
	}
	dir, meta := p.Plan(ctx, m, season)
	old, name := t.Dir, t.Name
	if dir == old {
		return nil, errors.New("已经在这个作品的目录里")
	}
	if dryRun {
		return map[string]any{"ok": true, "dryRun": true, "from": old, "dir": dir, "name": name}, nil
	}
	if name == "" {
		return nil, errors.New("不知道这个任务在 115 上的文件名")
	}
	if _, err := p.CheckDir(dir); err != nil {
		return nil, err
	}
	p.d.OL.RefreshPath(ctx, old, 0)
	if e, _ := p.d.OL.GetEntry(ctx, old+"/"+name); e == nil {
		alt := policy.Replace(`[\\/:*?"<>|]`, name, "_") // 115 saves : ? etc. as _
		if e2, _ := p.d.OL.GetEntry(ctx, old+"/"+alt); alt == name || e2 == nil {
			return nil, fmt.Errorf("115 上找不到 %s/%s", old, name)
		}
		name = alt
	}
	if _, err := p.d.C115.MkdirP(ctx, strings.TrimPrefix(dir, "/115")); err != nil {
		return nil, fmt.Errorf("115 建目录失败：%v", err)
	}
	p.d.OL.RefreshPath(ctx, dir, 0)
	if err := p.d.OL.Move(ctx, old, dir, []string{name}); err != nil {
		return nil, fmt.Errorf("移动失败：%v", err)
	}
	// old strm: only the ones pointing at this task's files (other tasks' strm in the same folder stay)
	var removed []string
	for _, rel := range t.Strm {
		stub := rel
		if !strings.HasPrefix(stub, "/") {
			stub = p.libOL + "/" + rel
		}
		if !strings.HasPrefix(p.d.OL.RemoteOfStrm(ctx, stub), old+"/"+name) {
			continue
		}
		folder, base := split(stub)
		stem := strings.TrimSuffix(base, ".strm")
		list, err := p.d.OL.List(ctx, folder, true)
		if err != nil {
			p.Event(h, "manual", "改作品：读取旧 strm 目录失败："+err.Error(), "warn")
			continue
		}
		var names []string
		for _, e := range list {
			if strings.HasPrefix(e.Name, stem+".") {
				names = append(names, e.Name)
			}
		}
		if err := p.d.OL.Remove(ctx, folder, names); err != nil {
			p.Event(h, "manual", "改作品：删旧 strm 失败："+err.Error(), "warn")
			continue
		}
		removed = append(removed, stub)
	}
	// the old folders go when no other task uses them and nothing is left in them
	others := false
	for k, x := range p.Load() {
		others = others || (k != h && x.Dir == old && x.Status != "cancelled")
	}
	if !others {
		if l, err := p.d.OL.List(ctx, old, true); err == nil && len(l) == 0 {
			d, n := split(old)
			_ = p.d.OL.Remove(ctx, d, []string{n})
		}
		lib := p.libOL + "/" + strings.TrimPrefix(old, p.root+"/")
		if l, err := p.d.OL.List(ctx, lib, true); err == nil {
			strm := false
			for _, e := range l {
				strm = strm || strings.HasSuffix(strings.ToLower(e.Name), ".strm")
			}
			if !strm {
				d, n := split(lib)
				_ = p.d.OL.Remove(ctx, d, []string{n})
			}
		}
	}
	p.Mutate(h, func(cur *Task) bool {
		keep := Meta{}
		for _, k := range []string{"pick", "sub_id", "episodes"} {
			if v, ok := cur.Meta[k]; ok {
				keep[k] = v
			}
		}
		for k, v := range keep {
			meta[k] = v
		}
		cur.Dir, cur.Meta, cur.Status, cur.Strm = dir, meta, "uploaded", nil
		cur.Emby, cur.Done, cur.IdentityWarn, cur.StrmErrors, cur.EmptyRounds, cur.Warned = 0, 0, "", 0, 0, 0
		delete(cur.TS, "strm")
		delete(cur.TS, "strm_start")
		delete(cur.TS, "emby")
		cur.APITS = float64(time.Now().UnixNano()) / 1e9
		return true
	})
	p.Event(h, "manual", fmt.Sprintf("改为另一部作品：%s → %s，删旧 strm %d 个", old, dir, len(removed)), "warn")
	p.Kick()
	return map[string]any{"ok": true, "from": old, "dir": dir, "name": name, "removed": removed}, nil
}
