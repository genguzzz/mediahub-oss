package pipeline

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
)

// Root / LibOL: the 115 media root and the library root inside OpenList.
func (p *Pipeline) Root() string  { return p.root }
func (p *Pipeline) LibOL() string { return p.libOL }

// EmbyPath: a library path (OpenList) as Emby sees it.
func (p *Pipeline) EmbyPath(libOLPath string) string { return p.embyPath(libOLPath) }

// taskVideos: the video files the task downloaded, biggest first. AV downloads land in the shared 下载 folder, so
// the task's own file or folder (its 115 name) must be found: not seeing it is an error for this round (OpenList's
// 115 cache, a hiccup), never "no video" — that would blacklist a good release.
func (p *Pipeline) taskVideos(ctx context.Context, t *Task) ([]clients.WalkItem, error) {
	d := t.Dir
	p.d.OL.RefreshPath(ctx, d, 0)
	_, _ = p.d.OL.List(ctx, d, true) // RefreshPath refreshes up to d's parent; a new folder sits in d's own cache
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
	var files []clients.WalkItem
	if scope == "" {
		w, err := p.d.OL.Walk(ctx, d)
		if err != nil {
			return nil, err
		}
		files = w
	} else {
		hit, _ := p.d.OL.GetEntry(ctx, d+"/"+scope)
		if hit == nil {
			if alt := policy.Replace(`[\\/:*?"<>|]`, scope, "_"); alt != scope {
				if h2, _ := p.d.OL.GetEntry(ctx, d+"/"+alt); h2 != nil {
					hit, scope = h2, alt
				}
			}
		}
		if hit == nil {
			return nil, fmt.Errorf("OpenList 里还看不到下载的 %s", cut(scope, 60))
		}
		if hit.IsDir {
			w, err := p.d.OL.Walk(ctx, d+"/"+scope)
			if err != nil {
				return nil, err
			}
			files = w
		} else {
			files = []clients.WalkItem{{Path: d + "/" + scope, Entry: *hit}}
		}
	}
	var vids []clients.WalkItem
	for _, f := range files {
		if hasExt(f.Path, videoExt) {
			vids = append(vids, f)
		}
	}
	sort.SliceStable(vids, func(a, b int) bool { return vids[a].Size > vids[b].Size })
	return vids, nil
}

// finishKind: finishOne for a kind with its own steps.
func (p *Pipeline) finishKind(ctx context.Context, h string, t *Task, k Kind) {
	strmErr := func(err error) {
		t.StrmErrors++
		p.Event(h, "strm", fmt.Sprintf("生成 strm 出错（第 %d 次）：%v", t.StrmErrors, err), "warn")
		if t.StrmErrors >= strmMaxErr {
			t.Status = "strm-failed"
			t.mark("failed")
		}
	}
	vids, err := p.taskVideos(ctx, t)
	if err != nil {
		strmErr(err)
		return
	}
	before := t.Status
	made, kept, err := k.Finish(ctx, h, t, vids)
	if err != nil {
		strmErr(err)
		return
	}
	if t.Status != before {
		return // the kind decided (e.g. needs-id: the work could not be identified)
	}
	if len(made) == 0 && kept == 0 && t.Buffer == nil && t.EmptyRounds < 6 {
		t.EmptyRounds++ // 115 may list the folder a little after finishing
		return
	}
	switch {
	case len(made) > 0:
		t.Status = "done"
		p.BlacklistDrop(h)
	case kept > 0:
		t.Status = "superseded"
	default:
		t.Status = "no-video"
		p.failed(h, t, "no-video", "没有可入库的视频")
	}
	if t.Done == 0 {
		t.Done = now()
	}
	for _, m := range made {
		t.Strm = append(t.Strm, strings.TrimPrefix(m, p.libOL+"/"))
	}
}

// Adopt records a task that did not start with a submit (an AV file found in MDC's inbox).
func (p *Pipeline) Adopt(h string, t *Task, why string) {
	p.touchAPI(t)
	_ = p.d.St.Put(coll, h, t)
	p.Event(h, "select", why, "info")
	p.Kick()
}
