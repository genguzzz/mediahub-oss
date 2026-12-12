package subsearch

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Cue is one timed line of a subtitle (/v1/subs/read: find a scene by what is said, or read from a time).
type Cue struct {
	Start, End float64
	Text       string
}

var (
	assInfo  = regexp.MustCompile(`(?im)^\s*\[Script Info\]`)
	assDia   = regexp.MustCompile(`(?m)^Dialogue:`)
	assSkip  = regexp.MustCompile(`(?i)^(op|ed|lrc|song|title|staff|comment|sign|screen)`)
	assTags  = regexp.MustCompile(`\{[^}]*\}`)
	assBreak = regexp.MustCompile(`\\[Nn]`)
	htmlTags = regexp.MustCompile(`<[^>]+>`)
	blockSep = regexp.MustCompile(`\r?\n\s*\r?\n`)
	lineSep  = regexp.MustCompile(`\r?\n`)
	srtTime  = regexp.MustCompile(`(?:(\d+):)?(\d+):(\d+)[.,](\d+)`)
)

func assTime(t string) float64 {
	p := strings.Split(strings.TrimSpace(t), ":")
	if len(p) != 3 {
		return 0
	}
	h, _ := strconv.ParseFloat(p[0], 64)
	m, _ := strconv.ParseFloat(p[1], 64)
	s, _ := strconv.ParseFloat(p[2], 64)
	return h*3600 + m*60 + s
}

func srtSec(t string) float64 {
	m := srtTime.FindStringSubmatch(strings.TrimSpace(t))
	if m == nil {
		return 0
	}
	h, _ := strconv.ParseFloat(m[1], 64)
	mi, _ := strconv.ParseFloat(m[2], 64)
	s, _ := strconv.ParseFloat(m[3], 64)
	f, _ := strconv.ParseFloat("0."+m[4], 64)
	return h*3600 + mi*60 + s + f
}

// ParseCues reads ASS / SSA (dialogue only; songs and signs skipped) or SRT / VTT text (already UTF-8).
func ParseCues(text string) []Cue {
	out := []Cue{}
	if assInfo.MatchString(text) || assDia.MatchString(text) {
		// "Dialogue: Layer,Start,End,Style,Name,MarginL,MarginR,MarginV,Effect,Text"
		for _, line := range lineSep.Split(text, -1) {
			if !strings.HasPrefix(line, "Dialogue:") {
				continue
			}
			p := strings.SplitN(line[9:], ",", 10)
			if len(p) < 10 || assSkip.MatchString(strings.TrimSpace(p[3])) {
				continue
			}
			t := assBreak.ReplaceAllString(assTags.ReplaceAllString(p[9], ""), " ")
			t = strings.TrimSpace(strings.ReplaceAll(t, `\h`, " "))
			if t != "" {
				out = append(out, Cue{assTime(p[1]), assTime(p[2]), t})
			}
		}
	} else {
		for _, block := range blockSep.Split(text, -1) {
			lines := lineSep.Split(block, -1)
			i := -1
			for k, l := range lines {
				if strings.Contains(l, "-->") {
					i = k
					break
				}
			}
			if i < 0 {
				continue
			}
			ab := strings.SplitN(lines[i], "-->", 2)
			t := strings.Join(lines[i+1:], " ")
			t = strings.TrimSpace(assTags.ReplaceAllString(htmlTags.ReplaceAllString(t, ""), ""))
			if t != "" {
				out = append(out, Cue{srtSec(ab[0]), srtSec(ab[1]), t})
			}
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].Start < out[b].Start })
	// the same line twice in a row (bilingual tracks, karaoke layers) reads as one
	kept := out[:0]
	for i, c := range out {
		if i == 0 || c.Text != out[i-1].Text || c.Start-out[i-1].Start > 2 {
			kept = append(kept, c)
		}
	}
	return kept
}

func clock(n float64) string {
	s := int(math.Max(0, math.Floor(n)))
	return fmt.Sprintf("%d:%02d:%02d", s/3600, s%3600/60, s%60)
}

type CueView struct {
	At   string `json:"at"`
	Sec  int    `json:"sec"`
	Text string `json:"text"`
}

type CueHit struct {
	CueView
	Context []CueView `json:"context"`
}

func view(c Cue) CueView {
	t := []rune(c.Text)
	if len(t) > 160 {
		t = t[:160]
	}
	return CueView{At: clock(c.Start), Sec: int(math.Floor(c.Start)), Text: string(t)}
}

func normText(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(norm.NFKC.String(s))), "")
}

var wordSep = regexp.MustCompile(`[\s,，|、]+`)

// SearchCues: the lines matching any of the words in q (with `around` lines on each side), or `limit` lines
// from `from` seconds. Shape of server/src/subtitles.ts searchCues.
func SearchCues(cues []Cue, q string, from float64, limit, around int) map[string]any {
	if strings.TrimSpace(q) != "" {
		var words []string
		for _, w := range wordSep.Split(q, -1) {
			if w = normText(w); w != "" {
				words = append(words, w)
			}
		}
		results := []CueHit{}
		for i, c := range cues {
			if len(results) >= limit {
				break
			}
			t := normText(c.Text)
			hit := false
			for _, w := range words {
				if strings.Contains(t, w) {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
			v := CueHit{CueView: view(c), Context: []CueView{}}
			for k := max(0, i-around); k < min(len(cues), i+around+1); k++ {
				if k != i {
					v.Context = append(v.Context, view(cues[k]))
				}
			}
			results = append(results, v)
		}
		return map[string]any{"total": len(cues), "hits": len(results), "results": results}
	}
	lines := []CueView{}
	for i, c := range cues {
		if c.Start >= from {
			for _, x := range cues[i:min(len(cues), i+limit)] {
				lines = append(lines, view(x))
			}
			break
		}
	}
	return map[string]any{"total": len(cues), "lines": lines}
}
