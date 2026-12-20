// Package autosubs: 自动补中文字幕 after an ingest (port of the plugin's pipeline.autosubs + subs.py). When a
// task's strm are written, each new episode without a Chinese subtitle — no .chs/.cht/.zh file next to the strm
// and no Chinese subtitle stream in the video (ffprobe on one episode per release folder) — is looked up in
// sub_share (anime only: github.com/foxofice/sub_share, via internal/subsearch). The first two episodes are checked
// against the audio (voice activity vs. dialogue lines, cross-correlated over ±10 s); a median offset above 0.3 s
// shifts every file. Files are written next to the strm as <name>.chs.<ext>; Emby picks them up as external
// subtitles. One task at a time in the background (ffmpeg reads up to 10 minutes of audio); the result is a task
// event in step "subs" and a 「🈶」 notification, failures included. Nothing retries.
package autosubs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subsearch"
)

type Deps struct {
	OL   *clients.OpenList
	Subs *subsearch.Client
	Pipe *pipeline.Pipeline
	Root string // 115 media root (/115/Emby): the library is the folder below it
	// Probe: does the video at url carry a Chinese subtitle stream? (nil, err) = could not tell.
	Probe func(ctx context.Context, url string) (bool, error)
	// Offset: the subtitle's best offset in seconds against the video's audio; ok=false = could not tell.
	Offset func(ctx context.Context, url string, sub []byte) (float64, bool)
}

type job struct {
	h    string
	t    pipeline.Task
	made []string
}

type AutoSubs struct {
	d Deps
	q chan job
}

// New starts the worker; Queue hands it a task. Probe / Offset default to ffprobe / ffmpeg.
func New(ctx context.Context, d Deps) *AutoSubs {
	if d.Probe == nil {
		d.Probe = FFProbeCN
	}
	if d.Offset == nil {
		d.Offset = FFOffset
	}
	a := &AutoSubs{d: d, q: make(chan job, 200)}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case j := <-a.q:
				a.handle(ctx, j)
			}
		}
	}()
	return a
}

// Queue: the strm of task h were just written (pipeline.OnStrm). Never blocks.
func (a *AutoSubs) Queue(h string, t *pipeline.Task, made []string) {
	if len(made) == 0 {
		return
	}
	select {
	case a.q <- job{h: h, t: *t, made: append([]string(nil), made...)}:
	default:
		slog.Warn("autosubs queue full, task skipped", "mod", "autosubs", "hash", h[:min(8, len(h))])
	}
}

func (a *AutoSubs) handle(ctx context.Context, j job) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("autosubs panic", "mod", "autosubs", "err", r)
		}
	}()
	a.d.Pipe.Event(j.h, "subs", "开始检查字幕", "info")
	cctx, cancel := context.WithTimeout(ctx, 40*time.Minute)
	note := a.Run(cctx, &j.t, j.made)
	cancel()
	if note == "" {
		a.d.Pipe.Event(j.h, "subs", "字幕检查完成，不需要补", "info")
		return
	}
	a.d.Pipe.Event(j.h, "subs", note, "info")
	a.d.Pipe.Notify("🈶 "+pipeline.Label(j.t.Dir), note)
}

var (
	epStrm = regexp.MustCompile(`S(\d+)E(\d+)\.strm$`)
	cnSub  = regexp.MustCompile(`\.(chs|cht|zh)\.`)
)

// Run checks one task's new strm and writes the subtitles it finds → the sentence for the event and the
// notification ("" = nothing was missing).
func (a *AutoSubs) Run(ctx context.Context, t *pipeline.Task, made []string) string {
	need := map[int]string{} // episode → stub
	remoteOf := map[string]string{}
	probed := map[string]*bool{} // one episode per release folder: a release has Chinese subtitles in all or none
	var probeErr error
	for _, stub := range made {
		m := epStrm.FindStringSubmatch(stub)
		i := strings.LastIndex(stub, "/")
		d, stem := stub[:i], strings.TrimSuffix(stub[i+1:], ".strm")
		list, err := a.d.OL.List(ctx, d, false)
		if err != nil {
			slog.Warn("autosubs: list failed", "mod", "autosubs", "dir", d, "err", err)
			continue
		}
		has := false
		for _, e := range list {
			if strings.HasPrefix(e.Name, stem+".") && cnSub.MatchString(e.Name) {
				has = true
			}
		}
		if has {
			continue
		}
		remote := a.d.OL.RemoteOfStrm(ctx, stub)
		if remote == "" {
			continue
		}
		rdir := remote[:strings.LastIndex(remote, "/")]
		if _, ok := probed[rdir]; !ok {
			var res *bool
			if u, err := a.d.OL.SignURL(ctx, remote, false); err == nil {
				if cn, err := a.d.Probe(ctx, u); err == nil {
					res = &cn
				} else {
					probeErr = err
				}
			} else {
				probeErr = err
			}
			probed[rdir] = res
		}
		if cn := probed[rdir]; cn != nil && !*cn {
			ep := 1
			if m != nil {
				ep, _ = strconv.Atoi(m[2])
			}
			need[ep] = stub
			remoteOf[stub] = remote
		}
	}
	if len(need) == 0 {
		if probeErr != nil {
			slog.Warn("autosubs: probe failed", "mod", "autosubs", "err", probeErr)
			return "没能检查有没有中文字幕：" + probeErr.Error()
		}
		return ""
	}
	parts := strings.Split(t.Dir, "/")
	base := len(strings.Split(strings.TrimRight(a.d.Root, "/"), "/"))
	lib := ""
	if len(parts) > base {
		lib = parts[base]
	}
	if lib != "动漫" {
		return fmt.Sprintf("%d 集没有中文字幕（非动画，sub_share 不覆盖）", len(need))
	}
	season := t.Meta.IntOr("season", 0)
	if season == 0 {
		if m := regexp.MustCompile(`/Season (\d+)$`).FindStringSubmatch(t.Dir); m != nil {
			season, _ = strconv.Atoi(m[1])
		}
	}
	season = max(season, 1)
	year := t.Meta.IntOr("season_year", 0)
	if year == 0 {
		year = t.Meta.IntOr("year", 0)
	}
	if year == 0 {
		return fmt.Sprintf("%d 集没有中文字幕，不知道首播年份，没法在 sub_share 里找", len(need))
	}
	var names []string
	for _, k := range []string{"title", "original_title", "short_title"} {
		if v := t.Meta.Str(k); v != "" {
			names = append(names, v)
		}
	}
	eps := make([]int, 0, len(need))
	for e := range need {
		eps = append(eps, e)
	}
	sort.Ints(eps)
	work, files, err := a.d.Subs.SubShareFor(ctx, names, year, season, eps)
	if err != nil {
		return fmt.Sprintf("%d 集没有中文字幕，自动补字幕出错：%v", len(need), err)
	}
	if work == "" {
		return fmt.Sprintf("%d 集没有中文字幕，sub_share 没找到这部", len(need))
	}
	if len(files) == 0 {
		return fmt.Sprintf("%d 集没有中文字幕，sub_share「%s」里没有对应集", len(need), work)
	}
	got := make([]int, 0, len(files))
	for e := range files {
		got = append(got, e)
	}
	sort.Ints(got)
	data := map[int][]byte{}
	var offs []float64
	for i, ep := range got {
		b, _, err := a.d.Subs.Fetch(ctx, files[ep])
		if err != nil {
			return fmt.Sprintf("%d 集没有中文字幕，下载 sub_share 字幕失败：%v", len(need), err)
		}
		data[ep] = b
		if i < 2 { // check the first two only and correct all by the median
			if u, err := a.d.OL.SignURL(ctx, remoteOf[need[ep]], false); err == nil {
				if o, ok := a.d.Offset(ctx, u, b); ok {
					offs = append(offs, o)
				}
			}
		}
	}
	off := 0.0
	if len(offs) > 0 {
		sort.Float64s(offs)
		off = offs[len(offs)/2]
	}
	written := 0
	for _, ep := range got {
		b := data[ep]
		src := files[ep]
		ext := strings.ToLower(src[strings.LastIndex(src, ".")+1:])
		if math.Abs(off) > 0.3 && (ext == "ass" || ext == "ssa") {
			b = Shift(b, off)
		}
		dst := strings.TrimSuffix(need[ep], ".strm") + ".chs." + ext
		if err := a.d.OL.Put(ctx, dst, b); err != nil {
			slog.Warn("autosubs: write failed", "mod", "autosubs", "file", dst, "err", err)
			continue
		}
		written++
	}
	how := fmt.Sprintf("时间轴偏差 %+.1fs", off)
	if math.Abs(off) > 0.3 {
		how = fmt.Sprintf("时间轴已平移 %+.1fs", off)
	}
	return fmt.Sprintf("自动补中文字幕 %d/%d 集（sub_share「%s」，%s）", written, len(need), work, how)
}

// ---------- ffprobe / ffmpeg ----------

var cnTitle = regexp.MustCompile(`(?i)简|繁|中|chs|cht|gb|big5`)

// FFProbeCN: a subtitle stream tagged Chinese (language chi/zho/… or a title with 简/繁/中).
func FFProbeCN(ctx context.Context, url string) (bool, error) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(cctx, "ffprobe", "-v", "error", "-select_streams", "s", "-show_entries",
		"stream_tags=language,title", "-of", "json", url).Output()
	if err != nil {
		return false, fmt.Errorf("ffprobe 失败：%v", err)
	}
	return HasCNStream(out), nil
}

// HasCNStream reads ffprobe's JSON.
func HasCNStream(js []byte) bool {
	var r struct {
		Streams []struct {
			Tags map[string]string `json:"tags"`
		} `json:"streams"`
	}
	if json.Unmarshal(js, &r) != nil {
		return false
	}
	for _, s := range r.Streams {
		switch strings.ToLower(s.Tags["language"]) {
		case "chi", "zho", "chs", "cht", "zh":
			return true
		}
		if cnTitle.MatchString(s.Tags["title"]) {
			return true
		}
	}
	return false
}

// FFOffset decodes up to 10 minutes of audio (8 kHz mono, voice band) and compares it with the dialogue lines.
func FFOffset(ctx context.Context, url string, sub []byte) (float64, bool) {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	var buf bytes.Buffer
	cmd := exec.CommandContext(cctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-t", "600", "-i", url,
		"-vn", "-ac", "1", "-ar", "8000", "-af", "highpass=f=300,lowpass=f=3000", "-f", "s16le", "pipe:1")
	cmd.Stdout = &buf
	if err := cmd.Run(); err != nil {
		slog.Warn("autosubs: ffmpeg failed", "mod", "autosubs", "err", err)
		return 0, false
	}
	b := buf.Bytes()
	pcm := make([]float64, len(b)/2)
	for i := range pcm {
		pcm[i] = float64(int16(uint16(b[2*i]) | uint16(b[2*i+1])<<8))
	}
	return Offset(pcm, sub)
}

var skipStyle = regexp.MustCompile(`(?i)^(op|ed|lrc|song|title|staff|comment)`)

func assTime(x string) (float64, bool) {
	p := strings.Split(strings.TrimSpace(x), ":")
	if len(p) != 3 {
		return 0, false
	}
	h, e1 := strconv.Atoi(p[0])
	m, e2 := strconv.Atoi(p[1])
	s, e3 := strconv.ParseFloat(p[2], 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, false
	}
	return float64(h*3600+m*60) + s, true
}

// Offset: 8 kHz PCM vs. the subtitle's Dialogue lines in 0.1 s frames; voice = frames above the 55th percentile
// of log energy; the shift in [-10 s, 10 s] with the highest correlation (positive = the subtitle is early).
func Offset(pcm []float64, sub []byte) (float64, bool) {
	n := len(pcm) / 800
	if n < 600 {
		return 0, false
	}
	e := make([]float64, n)
	for i := 0; i < n; i++ {
		sum := 0.0
		for _, x := range pcm[i*800 : (i+1)*800] {
			sum += x * x
		}
		e[i] = math.Log1p(math.Sqrt(sum / 800))
	}
	th := percentile(e, 55)
	v := make([]float64, n)
	for i, x := range e {
		if x > th {
			v[i] = 1
		}
	}
	s := make([]float64, n)
	any := false
	text := strings.TrimPrefix(string(sub), "\uFEFF")
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "Dialogue") {
			continue
		}
		p := strings.SplitN(line, ",", 10)
		if len(p) < 10 || skipStyle.MatchString(p[3]) {
			continue
		}
		a, ok1 := assTime(p[1])
		b, ok2 := assTime(p[2])
		if !ok1 || !ok2 {
			continue
		}
		for k := max(int(a*10), 0); k < min(int(b*10), n); k++ {
			s[k] = 1
			any = true
		}
	}
	if !any {
		return 0, false
	}
	center(v)
	center(s)
	best, bestK := math.Inf(-1), 0
	for k := -100; k <= 100; k++ {
		sum := 0.0
		for i := max(0, k); i < n+min(0, k); i++ {
			sum += v[i] * s[i-k]
		}
		if sum > best {
			best, bestK = sum, k
		}
	}
	return float64(bestK) / 10, true
}

func center(x []float64) {
	m := 0.0
	for _, v := range x {
		m += v
	}
	m /= float64(len(x))
	for i := range x {
		x[i] -= m
	}
}

// percentile with linear interpolation (numpy's default).
func percentile(x []float64, q float64) float64 {
	s := append([]float64(nil), x...)
	sort.Float64s(s)
	pos := q / 100 * float64(len(s)-1)
	lo := int(math.Floor(pos))
	hi := min(lo+1, len(s)-1)
	return s[lo] + (s[hi]-s[lo])*(pos-float64(lo))
}

// Shift moves every Dialogue line by secs (ASS / SSA), keeping a UTF-8 BOM.
func Shift(sub []byte, secs float64) []byte {
	f := func(x string) string {
		v, ok := assTime(x)
		if !ok {
			return x
		}
		v = math.Max(0, v+secs)
		return fmt.Sprintf("%d:%02d:%05.2f", int(v)/3600, int(v)%3600/60, math.Mod(v, 60))
	}
	text := strings.TrimPrefix(string(sub), "\uFEFF")
	lines := strings.SplitAfter(text, "\n")
	for i, line := range lines {
		if strings.HasPrefix(line, "Dialogue:") {
			p := strings.SplitN(line, ",", 4)
			if len(p) == 4 {
				p[1], p[2] = f(p[1]), f(p[2])
				lines[i] = strings.Join(p, ",")
			}
		}
	}
	return append([]byte("\uFEFF"), strings.Join(lines, "")...)
}
