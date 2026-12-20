package subsearch

// Timing check for an ASS subtitle against the video's audio (port of the plugin's subs.py offset / shift, same
// algorithm as scripts/subs/sub_offset.py): ffmpeg decodes the first 10 minutes of audio at 8 kHz, speech is where
// the 100 ms energy is above its 55th percentile, subtitle activity is where a Dialogue line (not OP / ED / songs /
// signs) is on screen, and the offset is the lag (±10 s, 0.1 s steps) where the two correlate best.

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	alignSecs = 600 // seconds of audio read
	window    = 800 // samples per 100 ms at 8 kHz
)

var alignSkip = regexp.MustCompile(`(?i)^(op|ed|lrc|song|title|staff|comment)`)

// Offset returns how many seconds the subtitle is early against the audio (positive: shift it later), or nil
// when there is too little audio (< 60 s) or no dialogue to compare. An error means ffmpeg could not read the audio.
func Offset(ctx context.Context, videoURL string, ass []byte) (*float64, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-loglevel", "error", "-t", strconv.Itoa(alignSecs), "-i", videoURL,
		"-vn", "-ac", "1", "-ar", "8000", "-af", "highpass=f=300,lowpass=f=3000", "-f", "s16le", "pipe:1")
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 200 {
			msg = msg[len(msg)-200:]
		}
		return nil, fmt.Errorf("ffmpeg 读音轨失败：%v %s", err, msg)
	}
	pcm := make([]int16, out.Len()/2)
	_ = binary.Read(bytes.NewReader(out.Bytes()[:len(pcm)*2]), binary.LittleEndian, pcm)
	return BestOffset(SpeechActivity(pcm), string(ass)), nil
}

// SpeechActivity: per 100 ms window, 1 where the log energy is above its 55th percentile, else 0. Nil below 60 s.
func SpeechActivity(pcm []int16) []float64 {
	n := len(pcm) / window
	if n < 600 {
		return nil
	}
	e := make([]float64, n)
	for i := range e {
		var sum float64
		for _, x := range pcm[i*window : (i+1)*window] {
			sum += float64(x) * float64(x)
		}
		e[i] = math.Log1p(math.Sqrt(sum / window))
	}
	th := percentile(e, 55)
	v := make([]float64, n)
	for i, x := range e {
		if x > th {
			v[i] = 1
		}
	}
	return v
}

// percentile with linear interpolation (numpy's default).
func percentile(xs []float64, p float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	pos := p / 100 * float64(len(s)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	return s[lo] + (s[hi]-s[lo])*(pos-float64(lo))
}

func assClock(t string) (float64, bool) {
	p := strings.Split(strings.TrimSpace(t), ":")
	if len(p) != 3 {
		return 0, false
	}
	h, e1 := strconv.Atoi(p[0])
	m, e2 := strconv.Atoi(p[1])
	s, e3 := strconv.ParseFloat(p[2], 64)
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, false
	}
	return float64(h)*3600 + float64(m)*60 + s, true
}

// dialogueSteps: 1 for each 100 ms step (of n) where a dialogue line is on screen.
func dialogueSteps(ass string, n int) []float64 {
	s := make([]float64, n)
	for _, line := range strings.Split(strings.TrimPrefix(ass, "\ufeff"), "\n") {
		line = strings.TrimRight(line, "\r")
		if !strings.HasPrefix(line, "Dialogue") {
			continue
		}
		p := strings.SplitN(line, ",", 10)
		if len(p) < 10 || alignSkip.MatchString(p[3]) {
			continue
		}
		a, ok1 := assClock(p[1])
		b, ok2 := assClock(p[2])
		if !ok1 || !ok2 {
			continue
		}
		for i := max(int(a*10), 0); i < min(int(b*10), n); i++ {
			s[i] = 1
		}
	}
	return s
}

// BestOffset: the lag in seconds (−10 … 10, 0.1 s steps) where speech and dialogue line up best; nil when either
// side is empty.
func BestOffset(speech []float64, ass string) *float64 {
	n := len(speech)
	if n == 0 {
		return nil
	}
	s := dialogueSteps(ass, n)
	has := false
	for _, x := range s {
		if x != 0 {
			has = true
			break
		}
	}
	if !has {
		return nil
	}
	v := append([]float64(nil), speech...)
	center(v)
	center(s)
	best, bestK := math.Inf(-1), 0
	for k := -100; k <= 100; k++ {
		var dot float64
		// v[max(0,k) : n+min(0,k)] · s[max(0,-k) : n-max(0,k)]
		vi, si := max(0, k), max(0, -k)
		for i := 0; i < n-abs(k); i++ {
			dot += v[vi+i] * s[si+i]
		}
		if dot > best {
			best, bestK = dot, k
		}
	}
	off := float64(bestK) / 10
	return &off
}

func center(xs []float64) {
	var m float64
	for _, x := range xs {
		m += x
	}
	m /= float64(len(xs))
	for i := range xs {
		xs[i] -= m
	}
}

// ShiftASS moves every Dialogue line by secs (never before 0) and returns UTF-8 with a BOM.
func ShiftASS(ass []byte, secs float64) []byte {
	f := func(x string) string {
		t, ok := assClock(x)
		if !ok {
			return x
		}
		v := math.Max(0, t+secs)
		return fmt.Sprintf("%d:%02d:%05.2f", int(v/3600), int(math.Mod(v, 3600)/60), math.Mod(v, 60))
	}
	var b strings.Builder
	b.WriteString("\ufeff")
	for _, line := range strings.SplitAfter(strings.TrimPrefix(string(ass), "\ufeff"), "\n") {
		if strings.HasPrefix(line, "Dialogue:") {
			if p := strings.SplitN(line, ",", 4); len(p) == 4 {
				p[1], p[2] = f(p[1]), f(p[2])
				line = strings.Join(p, ",")
			}
		}
		b.WriteString(line)
	}
	return []byte(b.String())
}
