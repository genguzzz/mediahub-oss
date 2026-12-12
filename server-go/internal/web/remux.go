package web

// Remux: direct play for a file whose picture the browser decodes but whose sound it cannot (EAC3, DTS,
// TrueHD…), or with a non-default audio track. ffmpeg copies the video untouched and converts only the chosen
// audio track to AAC, written as one progressive fragmented MP4 that <video> plays as it arrives. A seek is
// a new request with ?t=. This replaces Emby's HLS transcode for that case: Emby probes the file and its
// ffmpeg reaches the 115 CDN directly from here, which took 6–10 s before the first segment.
//
// The time goes into round trips: every jump in the file (header, the index at the end, then the data) is a
// new request to the CDN at about 1 s each. So ffmpeg reads the file through a small range proxy on loopback
// that keeps each file's first and last bytes (where a container keeps its header and its index) in memory
// and fetches them in parallel when the file is opened; only the jump to the data goes out to 115. Requests
// to the CDN go through PROXY_115 when it is set (from a host far from 115, a relay closer to it answers
// faster) on kept-alive connections.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

const (
	remuxUA    = "mediahub-remux/1" // the CDN link is bound to the User-Agent that resolved it
	headBytes  = 2 << 20
	tailBytes  = 4 << 20
	maxFiles   = 8
	fileTTL    = 30 * time.Minute
	maxRemuxes = 3
)

type resolver func(ctx context.Context, id, source, ua string) (string, int64, error)

type cdnFile struct {
	key        string
	id, source string
	mu         sync.Mutex
	url        string
	size       int64
	head, tail []byte
	tailAt     int64
	used       time.Time
	ready      chan struct{}
	err        error
	// 115 allows two open reads per file (across links and User-Agents; a third gets 403). Each of our readers
	// has a lane of its own: "play" (the remux stream; "audio" too when it reads the audio apart, split=1) and
	// "sub" (embedded subtitles, subs.go), each with at
	// most one CDN read, so with the browser's own direct-play read the file never has more than two. A split
	// remux uses both, so embedded subtitles read at the same time are refused (and say so).
	// busyAt is when a read was refused although nothing of ours in that lane held the file.
	lanes  map[string]*lane
	busyAt time.Time
}

// lane: the CDN read in progress for one reader of a file.
type lane struct {
	stop context.CancelFunc
	done chan struct{}
}

type statusErr struct{ code int }

func (e statusErr) Error() string { return fmt.Sprintf("115 CDN 返回 %d", e.code) }

const busyMsg = "115 拒绝读取：同一个文件同时最多两个连接，它可能正在别处播放（其他标签页、设备或 Emby 自己的转码）"

type remuxer struct {
	resolve resolver
	client  *http.Client
	base    string // loopback URL ffmpeg reads from
	mu      sync.Mutex
	files   map[string]*cdnFile
	streams map[string]*remuxStream
	sem     chan struct{}
	subs    map[string]*subJob // embedded subtitle extractions (subs.go)
	subDir  string
	em      *emby.Client
}

func registerRemux(mux *http.ServeMux, cfg *config.Config, em *emby.Client, resolve resolver) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		slog.Warn("ffmpeg not found: audio remux off, those files play through Emby's transcode", "mod", "remux")
		none := func(w http.ResponseWriter, r *http.Request) {
			httpx.Write(w, http.StatusNotImplemented, map[string]string{"error": "服务器没有 ffmpeg"})
		}
		for _, p := range []string{"GET /v1/remux/open/{id}", "GET /v1/remux/sub/{id}", "POST /v1/remux/sub/{id}/at", "GET /v1/remux/sub/{id}/font/{n}"} {
			mux.HandleFunc(p, none)
		}
		return
	}
	tr := &http.Transport{MaxIdleConnsPerHost: 8, IdleConnTimeout: 90 * time.Second, ResponseHeaderTimeout: 20 * time.Second}
	if cfg.Proxy115 != "" {
		if u, err := url.Parse(cfg.Proxy115); err == nil {
			tr.Proxy = http.ProxyURL(u)
		} else {
			slog.Warn("PROXY_115 is not a URL, reaching the 115 CDN directly", "mod", "remux")
		}
	}
	m := &remuxer{resolve: resolve, client: &http.Client{Transport: tr}, files: map[string]*cdnFile{}, streams: map[string]*remuxStream{}, sem: make(chan struct{}, maxRemuxes),
		subs: map[string]*subJob{}, subDir: filepath.Join(cfg.CacheDir, "subs"), em: em}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		slog.Error("remux: loopback listener failed", "mod", "remux", "err", err)
		return
	}
	m.base = "http://" + ln.Addr().String() + "/f/"
	lm := http.NewServeMux()
	lm.HandleFunc("GET /f/{key}", m.serveRange)
	go func() { slog.Error("remux listener stopped", "mod", "remux", "err", http.Serve(ln, lm)) }()
	go m.sweep()
	mux.HandleFunc("GET /v1/remux/open/{id}", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) { return m.openStream(w, r, em) }))
	mux.HandleFunc("GET /v1/remux/play/{sid}", m.attach)
	m.registerSubs(mux)
}

// ---------- the browser's stream ----------

// A stream is opened in two steps. GET /v1/remux/open/{id} starts ffmpeg and answers once the first bytes
// exist, with the film time the stream starts at (the keyframe at or before ?t=: fragmented MP4 starts every
// track at 0, so the player adds it to the element's time). <video> then plays GET /v1/remux/play/{sid}, which
// is that ffmpeg's output. A stream nobody attaches to within 30 s is stopped.
type remuxStream struct {
	cmd    *exec.Cmd
	cancel context.CancelFunc
	out    io.ReadCloser
	first  []byte
	taken  bool
	item   string
	file   string
	stderr *bytes.Buffer
}

var keyframeRx = regexp.MustCompile(`demuxer -> ist_index:\d+:\d+ type:video .*?pkt_pts_time:(-?[\d.]+)`)

func (m *remuxer) openStream(w http.ResponseWriter, r *http.Request, em *emby.Client) (any, error) {
	id, q := r.PathValue("id"), r.URL.Query()
	source := q.Get("source")
	if !idRx.MatchString(id) || source != "" && !idRx.MatchString(source) {
		return nil, httpx.Errf(400, "编号不对")
	}
	at, _ := strconv.ParseFloat(q.Get("t"), 64)
	if at < 0 || at > 1e6 {
		at = 0
	}
	res, err := em.UserItems(r.Context(), url.Values{"Ids": {id}, "Fields": {"MediaSources"}}) // only what the user may see
	if err != nil || len(res.Items) == 0 || len(res.Items[0].MediaSources) == 0 {
		return nil, httpx.Errf(502, "未能读取条目")
	}
	ms := res.Items[0].MediaSources[0]
	for _, s := range res.Items[0].MediaSources {
		if s.ID == source {
			ms = s
		}
	}
	// split=1: the file is badly interleaved (the audio for a moment sits far from its video in the file, e.g.
	// 175 MB apart). One reader would jump between the two places for every chunk, each jump a new 115
	// connection, and fall behind; so the video and the audio are read as two inputs, each going straight
	// through its own part of the file in a lane of its own ("play" and "audio": 115's two reads per file).
	split := q.Get("split") == "1"
	vcodec, acodec, arel, found := "", "", 0, false
	want, _ := strconv.Atoi(q.Get("audio"))
	n := 0
	for _, s := range ms.MediaStreams {
		switch {
		case s.Type == "Video" && vcodec == "":
			vcodec = strings.ToLower(s.Codec)
		case s.Type == "Audio" && !s.IsExternal:
			if !found && (q.Get("audio") == "" || s.Index == want) {
				arel, found, acodec = n, true, strings.ToLower(s.Codec)
			}
			n++
		}
	}
	if !found {
		return nil, httpx.Errf(400, "没有这个音轨")
	}
	select {
	case m.sem <- struct{}{}:
	default:
		return nil, httpx.Errf(503, "同时转换的播放太多，请稍后再试")
	}
	release := func() { <-m.sem }
	t0 := time.Now()
	f, err := m.open(r.Context(), id, ms.ID)
	if err != nil {
		release()
		var he *httpx.Error
		if errors.As(err, &he) {
			return nil, he
		}
		return nil, httpx.Errf(502, "未能打开文件：%v", err)
	}
	m.mu.Lock() // a new stream of a file replaces the one before it (a seek): 115 would refuse two readers
	for _, old := range m.streams {
		if old.file == f.key {
			old.cancel()
		}
	}
	m.mu.Unlock()
	// -noaccurate_seek: the audio starts at the same keyframe as the copied video (an accurate seek trims the
	// audio to ?t= while the video starts earlier, and the two would be out of step). -debug_ts reports the
	// keyframe's time; nothing else is read from it.
	args := []string{"-nostdin", "-hide_banner", "-loglevel", "info", "-debug_ts", "-probesize", "2000000", "-analyzeduration", "1000000"}
	if at > 0 {
		args = append(args, "-noaccurate_seek", "-ss", strconv.FormatFloat(at, 'f', 2, 64))
	}
	if split {
		// the same -ss on both: each input is the whole file, so each seeks to the same video keyframe
		// (the audio of the second follows it) and the two stay in step (checked: the copied audio packets are
		// the source's from that keyframe on)
		args = append(args, "-i", m.base+f.key)
		if at > 0 {
			args = append(args, "-noaccurate_seek", "-ss", strconv.FormatFloat(at, 'f', 2, 64))
		}
		args = append(args, "-i", m.base+f.key+"?lane=audio", "-map", "0:v:0", "-map", fmt.Sprintf("1:a:%d", arel), "-c:v", "copy")
	} else {
		args = append(args, "-i", m.base+f.key, "-map", "0:v:0", "-map", fmt.Sprintf("0:a:%d", arel), "-c:v", "copy")
	}
	switch vcodec {
	case "hevc", "h265":
		args = append(args, "-tag:v", "hvc1")
	case "h264", "avc":
		args = append(args, "-tag:v", "avc1")
	}
	if split && acodec == "aac" {
		args = append(args, "-c:a", "copy") // the browser plays it as it is; only the order was wrong
	} else {
		args = append(args, "-c:a", "aac", "-b:a", "256k", "-ac", "2")
	}
	args = append(args, "-sn", "-dn", "-map_metadata", "-1", "-map_chapters", "-1",
		"-f", "mp4", "-movflags", "empty_moov+default_base_moof+frag_keyframe", "-frag_duration", "1000000", "pipe:1")
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "ffmpeg", args...)
	out, err := cmd.StdoutPipe()
	errp, err2 := cmd.StderrPipe()
	if err != nil || err2 != nil || cmd.Start() != nil {
		cancel()
		release()
		return nil, httpx.Errf(500, "未能启动 ffmpeg")
	}
	st := &remuxStream{cmd: cmd, cancel: cancel, out: out, item: id, file: f.key, stderr: &bytes.Buffer{}}
	start := make(chan float64, 1)
	go func() { // the keyframe time, then keep the last error lines and drop the per-packet lines
		sc := bufio.NewScanner(errp)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		got := false
		for sc.Scan() {
			line := sc.Text()
			if !got {
				if mm := keyframeRx.FindStringSubmatch(line); mm != nil {
					v, _ := strconv.ParseFloat(mm[1], 64)
					start <- v
					got = true
				}
				continue
			}
			if strings.Contains(line, "rror") && st.stderr.Len() < 4096 {
				st.stderr.WriteString(line + "\n")
			}
		}
		if !got {
			close(start)
		}
	}()
	buf := make([]byte, 64<<10)
	nr, _ := io.ReadAtLeast(out, buf, 1)
	kf, ok := <-start
	if nr == 0 || !ok {
		cancel()
		cmd.Wait()
		release()
		slog.Warn("remux produced nothing", "mod", "remux", "item", id, "t", at, "ffmpeg", strings.TrimSpace(st.stderr.String()))
		f.mu.Lock()
		busy := time.Since(f.busyAt) < 15*time.Second
		f.mu.Unlock()
		if busy {
			return nil, httpx.Errf(409, "%s", busyMsg)
		}
		return nil, httpx.Errf(502, "未能转换这个文件：%s", firstLine(st.stderr.String()))
	}
	st.first = buf[:nr]
	sid := randomID()
	m.mu.Lock()
	m.streams[sid] = st
	m.mu.Unlock()
	go func() { // stop when ffmpeg ends, or when nobody attached in time
		done := make(chan struct{})
		go func() { cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			m.mu.Lock()
			taken := st.taken
			m.mu.Unlock()
			if !taken {
				cancel()
			}
			<-done
		}
		m.mu.Lock()
		delete(m.streams, sid)
		m.mu.Unlock()
		cancel()
		release()
	}()
	ms0 := time.Since(t0).Milliseconds()
	slog.Info("remux started", "mod", "remux", "item", id, "t", at, "start", kf, "audio", arel, "first_ms", ms0)
	return map[string]any{"url": "/v1/remux/play/" + sid, "start": kf, "ms": ms0}, nil
}

func (m *remuxer) attach(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	st := m.streams[r.PathValue("sid")]
	if st != nil && st.taken {
		st = nil // one viewer per stream: a second request (a seek) opens a new one
	}
	if st != nil {
		st.taken = true
	}
	m.mu.Unlock()
	if st == nil {
		http.Error(w, "这个播放流已结束", http.StatusGone)
		return
	}
	defer st.cancel()
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	chunk := st.first
	buf := make([]byte, 64<<10)
	for {
		if _, err := w.Write(chunk); err != nil {
			return // the browser left (seek, close)
		}
		if fl != nil {
			fl.Flush()
		}
		n, err := st.out.Read(buf)
		if err != nil {
			if msg := strings.TrimSpace(st.stderr.String()); msg != "" && r.Context().Err() == nil {
				slog.Warn("remux ended with an error", "mod", "remux", "item", st.item, "ffmpeg", msg)
			}
			return
		}
		chunk = buf[:n]
	}
}

func randomID() string {
	b := make([]byte, 16)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// ---------- files on the CDN ----------

// open returns the file with its head and tail loaded, resolving the CDN link the first time.
func (m *remuxer) open(ctx context.Context, id, source string) (*cdnFile, error) {
	key := id + "_" + source
	m.mu.Lock()
	f := m.files[key]
	if f == nil {
		if len(m.files) >= maxFiles {
			var old *cdnFile
			for _, x := range m.files {
				if old == nil || x.used.Before(old.used) {
					old = x
				}
			}
			delete(m.files, old.key)
		}
		f = &cdnFile{key: key, id: id, source: source, ready: make(chan struct{}), lanes: map[string]*lane{}}
		m.files[key] = f
		go m.load(f)
	}
	f.used = time.Now()
	m.mu.Unlock()
	select {
	case <-f.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if f.err != nil {
		m.mu.Lock()
		if m.files[key] == f {
			delete(m.files, key) // the next play tries again
		}
		m.mu.Unlock()
		return nil, f.err
	}
	return f, nil
}

func (m *remuxer) load(f *cdnFile) {
	defer close(f.ready)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	loc, _, err := m.resolve(ctx, f.id, f.source, remuxUA)
	if err == nil && loc == "" {
		err = httpx.Errf(409, "这个文件不在 115 上，无法单独转换音频")
	}
	if err != nil {
		f.err = err
		return
	}
	f.url = loc
	t0 := time.Now()
	// one after the other: two reads of one file at once are refused (the second reuses the connection)
	var size int64
	f.tail, size, f.err = m.fetch(ctx, loc, fmt.Sprintf("bytes=-%d", tailBytes))
	if f.err == nil {
		f.head, _, f.err = m.fetch(ctx, loc, fmt.Sprintf("bytes=0-%d", headBytes-1))
	}
	if errors.As(f.err, new(statusErr)) && f.err.(statusErr).code == 403 {
		f.err = httpx.Errf(409, "%s", busyMsg)
	}
	if f.err != nil {
		slog.Warn("remux: reading the file's head/tail failed", "mod", "remux", "item", f.id, "err", f.err)
		return
	}
	f.size, f.tailAt = size, size-int64(len(f.tail))
	slog.Info("remux file opened", "mod", "remux", "item", f.id, "size", size, "ms", time.Since(t0).Milliseconds())
}

// fetch reads a whole small range; size is the file's total from Content-Range.
func (m *remuxer) fetch(ctx context.Context, u, rng string) ([]byte, int64, error) {
	resp, err := m.get(ctx, u, rng)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, tailBytes+1))
	return b, totalSize(resp.Header.Get("Content-Range")), err
}

func (m *remuxer) get(ctx context.Context, u, rng string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", remuxUA)
	req.Header.Set("Range", rng)
	resp, err := m.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // without the URL: the CDN link carries a signature and is never logged
		}
		return nil, fmt.Errorf("115 CDN: %w", err)
	}
	if resp.StatusCode != http.StatusPartialContent {
		resp.Body.Close()
		return nil, statusErr{resp.StatusCode}
	}
	return resp, nil
}

// serveRange answers ffmpeg's range reads: from memory where the head or tail covers them, from the CDN past
// that. A link that has expired is resolved again once.
func (m *remuxer) serveRange(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	f := m.files[r.PathValue("key")]
	if f != nil {
		f.used = time.Now()
	}
	m.mu.Unlock()
	if f == nil {
		http.NotFound(w, r)
		return
	}
	from, to := parseRange(r.Header.Get("Range"), f.size)
	slog.Debug("remux range", "mod", "remux", "item", f.id, "range", r.Header.Get("Range"), "head", from < int64(len(f.head)), "tail", from >= f.tailAt)
	if from < 0 {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", f.size))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, to, f.size))
	w.Header().Set("Content-Length", strconv.FormatInt(to-from+1, 10))
	w.WriteHeader(http.StatusPartialContent)
	pos := from
	if pos < int64(len(f.head)) {
		end := min(to+1, int64(len(f.head)))
		if _, err := w.Write(f.head[pos:end]); err != nil {
			return
		}
		pos = end
	}
	if pos > to {
		return
	}
	if pos >= f.tailAt {
		w.Write(f.tail[pos-f.tailAt : to-f.tailAt+1])
		return
	}
	// the middle: stream from the CDN up to where the tail starts, then the tail from memory
	upTo := min(to, f.tailAt-1)
	ln := r.URL.Query().Get("lane")
	if ln != "sub" && ln != "audio" {
		ln = "play"
	}
	n, err := m.readCDN(r.Context(), f, ln, pos, upTo, w)
	if err != nil {
		if r.Context().Err() == nil {
			slog.Warn("remux: CDN read failed", "mod", "remux", "item", f.id, "at", pos, "err", err)
		}
		return // ffmpeg sees a short read and reports it
	}
	pos += n
	if pos == f.tailAt && to >= f.tailAt {
		w.Write(f.tail[:to-f.tailAt+1])
	}
}

// readCDN streams [from, to] of the file into w. A new read in a lane first ends the lane's read before it
// (ffmpeg opens the new connection before closing the old on a seek, and 115 would refuse a third) and waits
// for it to close. A 403
// just after that handoff is the old connection not yet gone at 115: asked again twice. One that stays is
// either an expired link (resolved again once) or the file being read elsewhere (busyAt, said to the user).
func (m *remuxer) readCDN(ctx context.Context, f *cdnFile, laneName string, from, to int64, w io.Writer) (int64, error) {
	f.mu.Lock()
	ln := f.lanes[laneName]
	if ln == nil {
		ln = &lane{}
		f.lanes[laneName] = ln
	}
	if ln.stop != nil {
		ln.stop()
	}
	prev := ln.done
	rctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	ln.stop, ln.done = stop, done
	f.mu.Unlock()
	defer func() { stop(); close(done) }()
	if prev != nil {
		select {
		case <-prev:
		case <-time.After(2 * time.Second):
		}
	}
	rng := fmt.Sprintf("bytes=%d-%d", from, to)
	var resp *http.Response
	var err error
	for try := 0; try < 4; try++ {
		if try > 0 {
			time.Sleep(time.Duration(try) * 250 * time.Millisecond)
		}
		if try == 3 { // still refused: perhaps the link expired
			if loc, _, rerr := m.resolve(rctx, f.id, f.source, remuxUA); rerr == nil && loc != "" {
				f.url = loc
			}
		}
		resp, err = m.get(rctx, f.url, rng)
		var se statusErr
		if err == nil || rctx.Err() != nil || !errors.As(err, &se) || se.code != 403 {
			break
		}
		slog.Debug("remux: CDN refused, retrying", "mod", "remux", "item", f.id, "try", try)
	}
	if err != nil && rctx.Err() != nil {
		return 0, nil // superseded by a newer read, or the reader left
	}
	if err != nil {
		var se statusErr
		if errors.As(err, &se) && se.code == 403 {
			f.mu.Lock()
			f.busyAt = time.Now()
			f.mu.Unlock()
		}
		return 0, err
	}
	defer resp.Body.Close()
	t0 := time.Now()
	n, err := io.Copy(w, resp.Body)
	slog.Debug("remux CDN read", "mod", "remux", "item", f.id, "from", from, "bytes", n, "ms", time.Since(t0).Milliseconds())
	if rctx.Err() != nil {
		err = nil // ended by the reader or by a newer read
	}
	return n, err
}

func (m *remuxer) sweep() {
	for range time.Tick(5 * time.Minute) {
		m.mu.Lock()
		for k, f := range m.files {
			if time.Since(f.used) > fileTTL {
				delete(m.files, k)
			}
		}
		m.mu.Unlock()
		m.sweepSubs()
	}
}

// parseRange: "bytes=a-", "bytes=a-b" (or none) → inclusive [from, to]; from -1 when unsatisfiable.
func parseRange(h string, size int64) (int64, int64) {
	from, to := int64(0), size-1
	if spec, ok := strings.CutPrefix(h, "bytes="); ok {
		a, b, _ := strings.Cut(spec, "-")
		if a == "" {
			return -1, 0
		}
		var err error
		if from, err = strconv.ParseInt(a, 10, 64); err != nil {
			return -1, 0
		}
		if b != "" {
			if e, err := strconv.ParseInt(b, 10, 64); err == nil && e < to {
				to = e
			}
		}
	}
	if from < 0 || from > to {
		return -1, 0
	}
	return from, to
}

func totalSize(cr string) int64 {
	_, total, ok := strings.Cut(cr, "/")
	if !ok {
		return 0
	}
	n, _ := strconv.ParseInt(total, 10, 64)
	return n
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

type limited struct {
	b *bytes.Buffer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.n - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}
