package pipeline

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
)

// WriteStrm writes stub (OpenList path in the library) pointing at remote (a 115 path), refusing internal addresses.
func (p *Pipeline) WriteStrm(ctx context.Context, stub, remote string) error {
	return p.writeStrm(ctx, stub, remote)
}

func (p *Pipeline) writeStrm(ctx context.Context, stub, remote string) error {
	u, err := p.d.OL.SignURL(ctx, remote, true)
	if err != nil {
		return err
	}
	// a strm only this host can open plays nowhere else: refuse it (the task fails as strm-failed and says why)
	// rather than write files that look fine in Emby and fail on every client
	if why := config.InternalURL(u); why != "" {
		return fmt.Errorf("strm 地址%s，iPhone 和 Emby 客户端打不开：把 OPENLIST_PUBLIC 改成外部能访问的地址，再重新生成 strm", why)
	}
	return p.d.OL.Put(ctx, stub, []byte(u))
}

// replace: an existing strm points at another file = re-download: delete the old 115 file (unless it belongs to this
// task) and its old external subtitles. true → the stub may be overwritten.
func (p *Pipeline) replace(ctx context.Context, stub, remote string, protect map[string]bool, r *strmResult) bool {
	old := p.d.OL.RemoteOfStrm(ctx, stub)
	if old == "" || old == remote {
		return false
	}
	if strings.HasPrefix(old, p.root+"/") && !protect[old] {
		d, n := split(old)
		if err := p.d.OL.Remove(ctx, d, []string{n}); err != nil {
			slog.Warn("删除旧文件失败", "mod", "pipeline", "file", cut(old, 60), "err", err)
		}
	}
	d, n := split(stub)
	stem := strings.TrimSuffix(n, ".strm")
	if list, err := p.d.OL.List(ctx, d, true); err == nil {
		var olds []string
		for _, e := range list {
			if strings.HasPrefix(e.Name, stem+".") && hasExt(e.Name, subExt) {
				olds = append(olds, e.Name)
			}
		}
		if len(olds) > 0 {
			_ = p.d.OL.Remove(ctx, d, olds)
		}
	}
	r.replaced++
	return true
}

func (p *Pipeline) copySub(ctx context.Context, subRemote, stub string) {
	_, n := split(subRemote)
	ext := strings.ToLower(n[strings.LastIndex(n, "."):])
	dst := strings.TrimSuffix(stub, ".strm") + "." + subLang(n) + ext
	if e, _ := p.d.OL.GetEntry(ctx, dst); e != nil {
		return
	}
	b, err := p.d.OL.Read(ctx, subRemote, "")
	if err == nil {
		err = p.d.OL.Put(ctx, dst, b)
	}
	if err != nil {
		slog.Warn("复制字幕失败", "mod", "pipeline", "file", cut(subRemote, 80), "err", err)
	}
}

// makeStrms creates the library strm for the 115 folder d (OpenList paths). meta.ep_offset shifts episode numbers,
// meta.merged_season puts files into one TMDb season, meta.ep_max / ep_count bound the episodes. scope = the 115
// task name: when the folder holds several releases only that one is handled.
func (p *Pipeline) makeStrms(ctx context.Context, d string, meta Meta, scope string) (*strmResult, error) {
	r := &strmResult{}
	p.d.OL.RefreshPath(ctx, d, 0)
	parts := strings.Split(d, "/")
	base := len(strings.Split(p.root, "/"))
	lib, folder := parts[base], parts[base+1]
	baseTitle := policy.Replace(`\s*\[tmdbid=\d+\]$`, folder, "")
	show := baseTitle
	if i := strings.LastIndex(show, " ("); i > 0 {
		show = show[:i]
	}
	dirSeason := -1
	if m := policy.Find(`/Season (\d+)$`, d); m != nil {
		dirSeason, _ = strconv.Atoi(m[1])
	}
	var files []clients.WalkItem
	if scope != "" {
		hit, _ := p.d.OL.GetEntry(ctx, d+"/"+scope)
		if hit == nil {
			if alt := policy.Replace(`[\\/:*?"<>|]`, scope, "_"); alt != scope {
				if h2, _ := p.d.OL.GetEntry(ctx, d+"/"+alt); h2 != nil {
					hit, scope = h2, alt
				}
			}
		}
		if hit != nil {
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
	}
	if files == nil {
		w, err := p.d.OL.Walk(ctx, d)
		if err != nil {
			return nil, err
		}
		files = w
	}
	var vids []clients.WalkItem
	var subs []string
	for _, f := range files {
		rel := f.Path[len(d)+1:]
		relDir := ""
		if i := strings.LastIndex(rel, "/"); i >= 0 {
			relDir = rel[:i]
		}
		_, name := split(f.Path)
		if hasExt(f.Path, videoExt) && !policy.Match(extraDirRx, "/"+relDir+"/") && !policy.Match(extraTagRx, name) {
			vids = append(vids, f)
		}
		if hasExt(f.Path, subExt) {
			subs = append(subs, f.Path)
		}
	}
	r.nvid = len(vids)
	libFolder := p.libOL + "/" + lib + "/" + folder
	protect := map[string]bool{}
	for _, v := range vids {
		protect[v.Path] = true
	}
	if lib == "电影" {
		var big []clients.WalkItem
		for _, v := range vids {
			if float64(v.Size) >= minMovie {
				big = append(big, v)
			}
		}
		if len(big) == 0 {
			big = vids
		}
		if len(big) == 0 {
			return r, nil
		}
		sort.Slice(big, func(a, b int) bool { return big[a].Size > big[b].Size })
		remote := big[0].Path
		stub := libFolder + "/" + baseTitle + ".strm"
		if err := p.d.OL.Mkdir(ctx, libFolder); err != nil {
			return nil, err
		}
		cur := ""
		if e, _ := p.d.OL.GetEntry(ctx, stub); e != nil {
			cur = p.d.OL.RemoteOfStrm(ctx, stub)
		}
		if cur != "" && cur != remote && meta["replace"] == nil {
			stub = libFolder + "/" + baseTitle + " - " + versionLabel(remote) + ".strm"
		}
		if e, _ := p.d.OL.GetEntry(ctx, stub); e == nil || p.replace(ctx, stub, remote, protect, r) {
			if err := p.writeStrm(ctx, stub, remote); err != nil {
				return nil, err
			}
			r.made = append(r.made, stub)
		} else if p.d.OL.RemoteOfStrm(ctx, stub) == remote {
			r.linked++
		} else {
			r.kept++
		}
		_, rn := split(remote)
		stem := rn
		if i := strings.LastIndex(stem, "."); i > 0 {
			stem = stem[:i]
		}
		for _, s := range subs {
			if _, sn := split(s); strings.HasPrefix(sn, stem) || len(big) == 1 {
				p.copySub(ctx, s, stub)
			}
		}
		return r, nil
	}
	var biggest float64
	for _, v := range vids {
		biggest = max(biggest, float64(v.Size))
	}
	minEp := min(minEpisode, 0.5*biggest)
	if minEp == 0 {
		minEp = minEpisode
	}
	off0 := meta.IntOr("ep_offset", 0)
	epMax := meta.IntOr("ep_max", 0)
	starts := seasonStarts(meta)
	delta := 0
	if off0 > 0 && len(starts) == 0 {
		// the pack already uses the publisher's absolute numbers (VCB 文豪野犬 S3 is [26]-[37]) that do not start
		// where TMDb does (25): shift the whole pack to start at off0+1. A single episode cannot tell a shifted
		// numbering from TMDb's own, so it keeps its number.
		lowest, numbered := -1, map[int]bool{}
		for _, v := range vids {
			if float64(v.Size) < minEp {
				continue
			}
			_, n := split(v.Path)
			if _, e, ok := epOf(n); ok {
				numbered[e] = true
				if lowest < 0 || e < lowest {
					lowest = e
				}
			}
		}
		if len(numbered) > 1 && lowest > off0 {
			delta = lowest - (off0 + 1)
		}
	}
	merged, hasMerged := meta.Int("merged_season")
	metaSeason := meta.IntOr("season", 1)
	nSeason := 0
	if !hasMerged {
		nSeason = meta.IntOr("ep_count", 0)
	}
	absOff := meta.IntOr("abs_offset", 0)
	off := off0
	if len(starts) > 0 {
		off = 0 // season_starts already gave absolute numbers
	}
	sort.Slice(vids, func(a, b int) bool { return vids[a].Size > vids[b].Size })
	madeSet := map[string]bool{}
	for _, v := range vids {
		if float64(v.Size) < minEp {
			continue
		}
		remote := v.Path
		_, name := split(remote)
		s, e, ok := epOf(name)
		if !ok {
			slog.Info("认不出集数，跳过", "mod", "pipeline", "file", cut(remote, 90))
			continue
		}
		if delta > 0 && e > off0 {
			e -= delta
		}
		if len(starts) > 0 && e > 0 && e <= 30 {
			// a multi-season pack going into TMDb's merged season: the season in the file's subfolder or name says
			// where it starts (「S1+S2」 pack, S2 episode 1 → episode 13)
			rel := remote[len(d)+1:]
			if scope != "" {
				if _, rest, ok := strings.Cut(rel, "/"); ok {
					rel = rest
				}
			}
			k := s
			if k <= 0 {
				k = policy.TitleSeason(rel)
			}
			if k <= 0 {
				k = 1
			}
			s = -1
			if st, ok := starts[k]; ok {
				e = st - 1 + e
			}
		}
		season := s
		if season < 0 {
			season = tern(dirSeason < 0, 1, dirSeason)
		}
		if hasMerged {
			season = merged
		}
		if off > 0 && e > 0 && e <= off {
			e += off // TMDb merged the seasons: a season-relative number gets the offset, an absolute one stays
		}
		if absOff > 0 && nSeason > 0 && season == metaSeason && e > nSeason && e-absOff >= 1 && e-absOff <= nSeason {
			e -= absOff // an absolute number (「第二季 [27]」) → the season's number
		}
		if nSeason > 0 && season == metaSeason && e > nSeason+2 {
			slog.Info("集号超出 TMDb 本季集数，不入库", "mod", "pipeline", "ep", e, "count", nSeason, "file", cut(remote, 90))
			r.zero = append(r.zero, remote)
			continue
		}
		if epMax > 0 && e > epMax {
			r.zero = append(r.zero, remote)
			continue
		}
		if e == 0 && season > 0 {
			r.zero = append(r.zero, remote)
			continue
		}
		sdir := fmt.Sprintf("%s/Season %d", libFolder, season)
		stub := fmt.Sprintf("%s/%s S%02dE%02d.strm", sdir, show, season, e)
		if madeSet[stub] {
			continue
		}
		if ex, _ := p.d.OL.GetEntry(ctx, stub); ex != nil && !p.replace(ctx, stub, remote, protect, r) {
			if p.d.OL.RemoteOfStrm(ctx, stub) == remote {
				r.linked++
			} else {
				r.kept++
			}
			continue
		}
		if err := p.d.OL.Mkdir(ctx, sdir); err != nil {
			return nil, err
		}
		if err := p.writeStrm(ctx, stub, remote); err != nil {
			return nil, err
		}
		madeSet[stub] = true
		r.made = append(r.made, stub)
		stem := name
		if i := strings.LastIndex(stem, "."); i > 0 {
			stem = stem[:i]
		}
		for _, sp := range subs {
			if _, sn := split(sp); strings.HasPrefix(sn, stem) {
				p.copySub(ctx, sp, stub)
			}
		}
	}
	return r, nil
}
