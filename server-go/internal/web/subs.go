package web

// Embedded subtitles. A subtitle track inside an MKV is spread through the whole file next to the picture, so
// reading it means reading the file. Emby does that from the start to the end before it answers (minutes for
// a film on 115, nothing on screen meanwhile) and, with the browser already reading the file, its second
// read of the same file is refused (115 allows two open reads per file).
//
// Here ffmpeg reads the track through the remux range proxy (head and index from memory, the "sub" lane:
// one CDN read per file) starting where the player is, and the events stream to the player as they are
// read, so the lines on screen arrive within seconds. The rest follows in the background while someone
// watches: after the end of the file, from the start up to where reading began. A seek outside what has
// been read moves the reader there (POST …/at). When the whole track is in, it is kept on disk
// (CACHE_DIR/subs) and later plays answer from there. The MKV's fonts (attachments, usually subsets named
// in the ASS styles) are saved on the first read, from the file's header.
//
// Routes:
//   GET  /v1/remux/sub/{id}?source=&index=&t=   the track as ASS text: header, every event read so far, then
//                                              new events as they are read; ends when the track is complete
//                                              ("; error: …" as the last line when reading failed)
//   POST /v1/remux/sub/{id}/at?source=&index=&t=  the player is now at t (a seek)
//   GET  /v1/remux/sub/{id}/font/{n}?source=     the file's n-th attachment (a font)

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const (
	subLead    = 10.0             // a reader starts this far before the asked time (lines already showing)
	subAhead   = 120.0            // a running reader this close before the asked time is left to get there
	subJobTTL  = 30 * time.Minute // an unfinished track is kept in memory this long without viewers
	subKeep    = 30 * 24 * time.Hour
	maxSubLine = 1 << 20
)

type span struct{ a, b float64 }

type subLine struct {
	start float64
	text  string
}

type subJob struct {
	m          *remuxer
	key, file  string // file = the cdnFile key (item_source)
	id, source string
	rel        int  // the track among the file's subtitle tracks (ffmpeg 0:s:rel)
	convert    bool // not ASS/SSA: ffmpeg converts it to ASS
	fonts      int  // attachments in the file
	mu         sync.Mutex
	header     string
	lines      []subLine
	seen       map[string]bool
	cover      []span // read already (film seconds; +Inf = to the end of the file)
	want       float64
	pass       *subPass
	running    bool
	done       bool
	err        string
	viewers    int
	used       time.Time
	changed    chan struct{}
}

type subPass struct {
	from, front float64
	cancel      context.CancelFunc
}

func (m *remuxer) registerSubs(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/remux/sub/{id}", m.subStream)
	mux.HandleFunc("POST /v1/remux/sub/{id}/at", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := r.URL.Query()
		m.mu.Lock()
		j := m.subs[subKey(r.PathValue("id"), q.Get("source"), q.Get("index"))]
		m.mu.Unlock()
		if j == nil {
			return map[string]bool{"ok": false}, nil // complete (on disk) or never opened: nothing to move
		}
		t, _ := strconv.ParseFloat(q.Get("t"), 64)
		j.at(t)
		return map[string]bool{"ok": true}, nil
	}))
	mux.HandleFunc("GET /v1/remux/sub/{id}/font/{n}", m.subFont)
}

func subKey(id, source, index string) string { return id + "_" + source + "_" + index }

// track checks the item against what the user may see and finds the subtitle stream.
func (m *remuxer) track(r *http.Request, id, source string) (emby.MediaSource, error) {
	if !idRx.MatchString(id) || !idRx.MatchString(source) {
		return emby.MediaSource{}, httpx.Errf(400, "编号不对")
	}
	res, err := m.em.UserItems(r.Context(), url.Values{"Ids": {id}, "Fields": {"MediaSources"}})
	if err != nil || len(res.Items) == 0 {
		return emby.MediaSource{}, httpx.Errf(502, "未能读取条目")
	}
	for _, s := range res.Items[0].MediaSources {
		if s.ID == source {
			return s, nil
		}
	}
	return emby.MediaSource{}, httpx.Errf(404, "没有这个版本")
}

func (m *remuxer) subStream(w http.ResponseWriter, r *http.Request) {
	id, q := r.PathValue("id"), r.URL.Query()
	source, index := q.Get("source"), q.Get("index")
	ms, err := m.track(r, id, source)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	want, _ := strconv.Atoi(index)
	rel, n, codec, fonts := -1, 0, "", 0
	for _, s := range ms.MediaStreams {
		switch {
		case s.Type == "Subtitle" && !s.IsExternal:
			if s.Index == want {
				rel, codec = n, strings.ToLower(s.Codec)
			}
			n++
		case s.Type == "Attachment":
			fonts++
		}
	}
	if rel < 0 {
		httpx.WriteError(w, r, httpx.Errf(404, "没有这条内嵌字幕"))
		return
	}
	if !textSub[codec] {
		httpx.WriteError(w, r, httpx.Errf(415, "这种字幕格式不能提取为文本"))
		return
	}
	t, _ := strconv.ParseFloat(q.Get("t"), 64)
	j := m.subJob(id, source, index, rel, codec, fonts)
	j.mu.Lock()
	j.viewers++
	j.mu.Unlock()
	defer j.leave()
	j.at(t)
	t0 := time.Now()

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	fl, _ := w.(http.Flusher)
	sent, headerSent, first := 0, false, true
	for {
		j.mu.Lock()
		header, lines, done, failed, ch := j.header, j.lines[sent:], j.done, j.err, j.changed
		j.mu.Unlock()
		var b bytes.Buffer
		if !headerSent && header != "" {
			b.WriteString(header)
			headerSent = true
		}
		if headerSent {
			for _, l := range lines {
				b.WriteString(l.text)
				b.WriteByte('\n')
			}
			sent += len(lines)
			if first && len(lines) > 0 {
				first = false
				slog.Info("embedded subtitle: first lines", "mod", "subs", "item", id, "index", index, "ms", time.Since(t0).Milliseconds(), "lines", sent)
			}
		}
		if failed != "" {
			if !headerSent && b.Len() == 0 {
				httpx.WriteError(w, r, httpx.Errf(502, "%s", failed))
				return
			}
			b.WriteString("; error: " + failed + "\n")
		}
		if b.Len() > 0 {
			if _, err := w.Write(b.Bytes()); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		}
		if failed != "" || done && headerSent {
			return
		}
		select {
		case <-ch:
		case <-r.Context().Done():
			return
		}
	}
}

func (m *remuxer) subFont(w http.ResponseWriter, r *http.Request) {
	id, source, n := r.PathValue("id"), r.URL.Query().Get("source"), r.PathValue("n")
	if _, err := strconv.Atoi(n); err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := m.track(r, id, source); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	p := filepath.Join(m.subDir, id+"_"+source+".fonts", n)
	if _, err := os.Stat(p); err != nil {
		http.NotFound(w, r)
		return
	}
	now := time.Now()
	os.Chtimes(filepath.Dir(p), now, now) // kept while used
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Cache-Control", "private, max-age=86400")
	http.ServeFile(w, r, p)
}

var textSub = map[string]bool{"ass": true, "ssa": true, "subrip": true, "srt": true, "webvtt": true, "vtt": true, "mov_text": true, "text": true}

// subJob returns the track's extraction, from memory, from disk (complete) or new.
func (m *remuxer) subJob(id, source, index string, rel int, codec string, fonts int) *subJob {
	key := subKey(id, source, index)
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.subs[key]; j != nil {
		j.used = time.Now()
		return j
	}
	j := &subJob{m: m, key: key, file: id + "_" + source, id: id, source: source, rel: rel, convert: codec != "ass" && codec != "ssa",
		fonts: fonts, seen: map[string]bool{}, changed: make(chan struct{}), used: time.Now()}
	if b, err := os.ReadFile(filepath.Join(m.subDir, key+".ass")); err == nil {
		now := time.Now()
		os.Chtimes(filepath.Join(m.subDir, key+".ass"), now, now) // kept while used
		j.load(string(b))
		j.done = true
		return j // not kept in m.subs: the file answers next time too
	}
	m.subs[key] = j
	return j
}

func (j *subJob) load(text string) {
	head, body, _ := cutEvents(text)
	j.header = head
	for _, l := range strings.Split(body, "\n") {
		if st, ok := dialogueStart(l); ok {
			j.lines = append(j.lines, subLine{st, l})
		}
	}
}

// cutEvents splits an ASS file after the [Events] Format line.
func cutEvents(text string) (string, string, bool) {
	i := strings.Index(text, "[Events]")
	if i < 0 {
		return "", "", false
	}
	k := strings.Index(text[i:], "\nFormat:")
	if k < 0 {
		return "", "", false
	}
	e := strings.IndexByte(text[i+k+1:], '\n')
	if e < 0 {
		return "", "", false
	}
	cut := i + k + 1 + e + 1
	return text[:cut], text[cut:], true
}

// dialogueStart: the start time of a "Dialogue: layer,0:01:02.34,…" line, in seconds.
func dialogueStart(l string) (float64, bool) {
	rest, ok := strings.CutPrefix(l, "Dialogue:")
	if !ok {
		return 0, false
	}
	f := strings.SplitN(rest, ",", 3)
	if len(f) < 3 {
		return 0, false
	}
	return assSeconds(strings.TrimSpace(f[1]))
}

func assSeconds(s string) (float64, bool) {
	p := strings.Split(s, ":")
	if len(p) != 3 {
		return 0, false
	}
	h, e1 := strconv.Atoi(p[0])
	mi, e2 := strconv.Atoi(p[1])
	se, e3 := strconv.ParseFloat(p[2], 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, false
	}
	return float64(h)*3600 + float64(mi)*60 + se, true
}

// notify wakes every viewer; call with j.mu held.
func (j *subJob) notify() {
	close(j.changed)
	j.changed = make(chan struct{})
}

// leave: a viewer's stream ended. Without viewers reading stops at once (what was read stays in memory for
// the next viewer): the player keeps its stream open for as long as the track is chosen.
func (j *subJob) leave() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.viewers--
	j.used = time.Now()
	if j.viewers == 0 && j.pass != nil {
		j.pass.cancel()
	}
}

// quiet stops the readers of other tracks of the same file that nobody watches any more, so this one has
// the file's subtitle lane to itself.
func (j *subJob) quiet() {
	j.m.mu.Lock()
	defer j.m.mu.Unlock()
	for _, o := range j.m.subs {
		if o == j || o.file != j.file {
			continue
		}
		o.mu.Lock()
		if o.pass != nil && o.viewers == 0 {
			o.pass.cancel()
		}
		o.mu.Unlock()
	}
}

// covered: whether t has been read already.
func covered(cover []span, t float64) bool {
	for _, c := range cover {
		if c.a <= t && t < c.b {
			return true
		}
	}
	return false
}

// at: the player is at t. Reading moves there unless t is read already or the reader is about to get there.
func (j *subJob) at(t float64) {
	if t < 0 || math.IsNaN(t) || t > 1e6 {
		t = 0
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.done || j.err != "" {
		return
	}
	if covered(j.cover, t) {
		j.want = t // the gap after it comes next
	} else {
		j.want = math.Max(0, t-subLead)
		if p := j.pass; p != nil && !(p.from <= t && t <= p.front+subAhead) {
			p.cancel() // the loop starts again at want
		}
	}
	if !j.running && j.viewers > 0 {
		j.running = true
		go j.loop()
	}
}

// nextGap: where to read next — from want (or the end of what covers it) to the next part read already;
// after the end of the file, from the start. ok=false: the whole track is read.
func nextGap(cover []span, want float64) (from, to float64, ok bool) {
	sort.Slice(cover, func(a, b int) bool { return cover[a].a < cover[b].a })
	for _, start := range []float64{want, 0} {
		s := start
		for _, c := range cover {
			if c.a <= s+0.5 && s < c.b {
				s = c.b
			}
		}
		if math.IsInf(s, 1) {
			continue
		}
		to := math.Inf(1)
		for _, c := range cover {
			if c.a > s && c.a < to {
				to = c.a
			}
		}
		return s, to, true
	}
	return 0, 0, false
}

func addCover(cover []span, a, b float64) []span {
	if b <= a {
		return cover
	}
	cover = append(cover, span{a, b})
	sort.Slice(cover, func(x, y int) bool { return cover[x].a < cover[y].a })
	out := cover[:1]
	for _, c := range cover[1:] {
		last := &out[len(out)-1]
		if c.a <= last.b+0.5 {
			last.b = math.Max(last.b, c.b)
		} else {
			out = append(out, c)
		}
	}
	return out
}

func (j *subJob) loop() {
	for {
		j.mu.Lock()
		if j.viewers == 0 || j.done || j.err != "" {
			j.running = false
			j.mu.Unlock()
			return
		}
		from, to, ok := nextGap(j.cover, j.want)
		if !ok {
			j.mu.Unlock()
			j.save() // before the viewers hear it is complete: the next open reads the file
			j.mu.Lock()
			j.done, j.running = true, false
			j.notify()
			j.mu.Unlock()
			return
		}
		ctx, cancel := context.WithCancel(context.Background())
		p := &subPass{from: from, front: from, cancel: cancel}
		j.pass = p
		j.mu.Unlock()
		j.quiet()

		t0 := time.Now()
		end, err := j.read(ctx, p, to)
		moved := ctx.Err() != nil
		cancel()
		j.mu.Lock()
		j.pass = nil
		switch {
		case moved:
			j.cover = addCover(j.cover, from, p.front)
		case err != nil:
			j.err = err.Error()
			j.notify()
			j.m.mu.Lock()
			if j.m.subs[j.key] == j {
				delete(j.m.subs, j.key) // choosing the track again starts over
			}
			j.m.mu.Unlock()
		default:
			j.cover = addCover(j.cover, from, end)
		}
		n := len(j.lines)
		j.mu.Unlock()
		if err != nil {
			slog.Warn("embedded subtitle read failed", "mod", "subs", "item", j.id, "track", j.rel, "from", from, "err", err)
		} else {
			slog.Info("embedded subtitle read", "mod", "subs", "item", j.id, "track", j.rel, "from", from, "to", secs(to), "reached", secs(p.front), "stopped", moved, "lines", n, "ms", time.Since(t0).Milliseconds())
		}
	}
}

// read runs one ffmpeg from `from` until `to` (or the end of the file) and adds what it reads. end is where
// the read part ends.
func (j *subJob) read(ctx context.Context, p *subPass, to float64) (float64, error) {
	m := j.m
	f, err := m.open(ctx, j.id, j.source)
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil
		}
		return 0, err
	}
	// -xerror: a read that breaks off ends ffmpeg with an error instead of looking like the end of the file
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-probesize", "2000000", "-analyzeduration", "1000000"}
	fontDir := filepath.Join(m.subDir, j.file+".fonts")
	var tmpFonts string
	if j.fonts > 0 {
		if _, err := os.Stat(fontDir); errors.Is(err, os.ErrNotExist) {
			if os.MkdirAll(m.subDir, 0o755) == nil {
				tmpFonts, _ = os.MkdirTemp(m.subDir, j.file+".fonts-")
			}
		}
	}
	if tmpFonts != "" {
		defer os.RemoveAll(tmpFonts) // left only when it was not moved into place
		// named by position: an attachment's own file name is not trusted as a path
		for i := 0; i < j.fonts && i < 64; i++ {
			args = append(args, fmt.Sprintf("-dump_attachment:t:%d", i), filepath.Join(tmpFonts, strconv.Itoa(i)))
		}
	}
	if p.from > 0 {
		args = append(args, "-ss", strconv.FormatFloat(p.from, 'f', 2, 64))
	}
	codec := "copy"
	if j.convert {
		codec = "ass"
	}
	args = append(args, "-copyts", "-i", m.base+f.key+"?lane=sub", "-map", fmt.Sprintf("0:s:%d", j.rel), "-c:s", codec,
		"-ignore_readorder", "1", "-flush_packets", "1", "-f", "ass", "pipe:1")
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := exec.CommandContext(rctx, "ffmpeg", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &limited{b: &stderr, n: 4096}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("未能启动 ffmpeg")
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("未能启动 ffmpeg")
	}
	t0, first := time.Now(), true
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 64<<10), maxSubLine)
	var head strings.Builder
	inHead, events, reached := true, false, false
	for sc.Scan() {
		l := strings.TrimRight(sc.Text(), "\r")
		if inHead {
			head.WriteString(l + "\n")
			if l == "[Events]" {
				events = true
			} else if events && strings.HasPrefix(l, "Format:") {
				inHead = false
				if tmpFonts != "" {
					if err := os.Rename(tmpFonts, fontDir); err != nil && !exists(fontDir) {
						slog.Warn("embedded subtitle fonts not kept", "mod", "subs", "item", j.id, "err", err)
					}
				}
				j.mu.Lock()
				if j.header == "" {
					j.header = head.String()
					j.notify()
				}
				j.mu.Unlock()
			}
			continue
		}
		st, ok := dialogueStart(l)
		if !ok {
			continue
		}
		if st >= to {
			reached = true // the rest was read before
			stop()
			break
		}
		j.mu.Lock()
		if !j.seen[l] {
			j.seen[l] = true
			j.lines = append(j.lines, subLine{st, l})
			j.notify()
		}
		if st > p.front {
			p.front = st
		}
		j.mu.Unlock()
		if first {
			first = false
			slog.Info("embedded subtitle: reading", "mod", "subs", "item", j.id, "track", j.rel, "from", p.from, "first_ms", time.Since(t0).Milliseconds())
		}
	}
	werr := cmd.Wait()
	switch {
	case ctx.Err() != nil:
		return 0, nil
	case reached:
		return to, nil
	case werr != nil:
		f.mu.Lock()
		busy := time.Since(f.busyAt) < 15*time.Second
		f.mu.Unlock()
		if busy {
			return 0, errors.New(busyMsg)
		}
		msg := firstLine(stderr.String())
		if msg == "" {
			msg = werr.Error()
		}
		return 0, fmt.Errorf("未能提取字幕：%s", msg)
	case inHead:
		return 0, errors.New("未能提取字幕：ffmpeg 没有输出")
	}
	return math.Inf(1), nil // the end of the file
}

// save writes the complete track (events by time) to CACHE_DIR/subs and lets the memory go.
func (j *subJob) save() {
	j.mu.Lock()
	lines := append([]subLine(nil), j.lines...)
	header := j.header
	j.mu.Unlock()
	sort.SliceStable(lines, func(a, b int) bool { return lines[a].start < lines[b].start })
	var b strings.Builder
	b.WriteString(header)
	for _, l := range lines {
		b.WriteString(l.text + "\n")
	}
	p := filepath.Join(j.m.subDir, j.key+".ass")
	err := os.MkdirAll(j.m.subDir, 0o755)
	if err == nil {
		err = os.WriteFile(p+".tmp", []byte(b.String()), 0o644)
	}
	if err == nil {
		err = os.Rename(p+".tmp", p)
	}
	if err != nil {
		slog.Warn("embedded subtitle not kept on disk", "mod", "subs", "item", j.id, "err", err)
		return
	}
	slog.Info("embedded subtitle complete", "mod", "subs", "item", j.id, "track", j.rel, "lines", len(lines))
	j.m.mu.Lock()
	if j.m.subs[j.key] == j {
		delete(j.m.subs, j.key)
	}
	j.m.mu.Unlock()
}

// sweepSubs drops unfinished tracks nobody has watched for a while, and files on disk unused for 30 days.
func (m *remuxer) sweepSubs() {
	m.mu.Lock()
	for k, j := range m.subs {
		j.mu.Lock()
		idle := j.viewers == 0 && !j.running && time.Since(j.used) > subJobTTL
		j.mu.Unlock()
		if idle {
			delete(m.subs, k)
		}
	}
	m.mu.Unlock()
	ents, _ := os.ReadDir(m.subDir)
	for _, e := range ents {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > subKeep {
			if err := os.RemoveAll(filepath.Join(m.subDir, e.Name())); err != nil {
				slog.Warn("old subtitle cache not removed", "mod", "subs", "name", e.Name(), "err", err)
			}
		}
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// secs for logs: +Inf (the end of the file) is not a JSON number.
func secs(v float64) any {
	if math.IsInf(v, 0) {
		return "end"
	}
	return v
}
