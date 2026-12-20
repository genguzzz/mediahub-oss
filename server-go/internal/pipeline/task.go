package pipeline

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
)

// Task is one ingest (one info hash), stored as a document in the "tasks" collection. Keys follow the plugin's
// task records, so its data could be imported as is.
type Task struct {
	Dir          string           `json:"dir"`
	Title        string           `json:"title"`
	URL          string           `json:"url"`
	Added        int64            `json:"added"`
	Status       string           `json:"status"`
	Meta         Meta             `json:"meta"`
	TS           map[string]int64 `json:"ts"`
	Name         string           `json:"name,omitempty"`
	Percent      float64          `json:"percent,omitempty"`
	Size         float64          `json:"size,omitempty"`
	Stalled      int64            `json:"stalled,omitempty"`
	Buffer       *Buffer          `json:"buffer,omitempty"`
	Done         int64            `json:"done,omitempty"`
	Emby         int64            `json:"emby,omitempty"` // >0 confirmed at, <0 gave up at
	Strm         []string         `json:"strm,omitempty"`
	StrmErrors   int              `json:"strm_errors,omitempty"`
	EmptyRounds  int              `json:"empty_rounds,omitempty"`
	Warned       int64            `json:"warned,omitempty"`
	FailReason   string           `json:"fail_reason,omitempty"`
	IdentityWarn string           `json:"identity_warn,omitempty"`
	APITS        float64          `json:"api_ts,omitempty"`
}

type Buffer struct {
	Since     int64            `json:"since"`
	Reason    string           `json:"reason"`
	Uploaded  map[string]int64 `json:"uploaded"`
	Uploading map[string]int64 `json:"uploading"` // name → since
}

// Meta: the work the task ingests into (tmdbid, type 电影/电视剧, season, episodes, ep_offset, pick …). Free-form
// like the plugin's, read through the helpers below.
type Meta map[string]any

func (m Meta) Str(k string) string {
	switch v := m[k].(type) {
	case string:
		return v
	case nil:
		return ""
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

func (m Meta) Int(k string) (int, bool) {
	switch v := m[k].(type) {
	case float64:
		return int(v), true
	case int:
		return v, true
	case int64:
		return int(v), true
	case string:
		n, err := strconv.Atoi(v)
		return n, err == nil
	}
	return 0, false
}

func (m Meta) IntOr(k string, def int) int {
	if n, ok := m.Int(k); ok {
		return n
	}
	return def
}

func (m Meta) Ints(k string) []int {
	var out []int
	if xs, ok := m[k].([]any); ok {
		for _, x := range xs {
			switch v := x.(type) {
			case float64:
				out = append(out, int(v))
			case string:
				if n, err := strconv.Atoi(v); err == nil {
					out = append(out, n)
				}
			}
		}
	}
	if xs, ok := m[k].([]int); ok {
		out = append(out, xs...)
	}
	return out
}

func (m Meta) Map(k string) map[string]any {
	if v, ok := m[k].(map[string]any); ok {
		return v
	}
	return nil
}

func now() int64 { return time.Now().Unix() }

// apiNow: the api_ts stamp of an API change (a round that read the task earlier does not overwrite it).
func apiNow() float64 { return float64(time.Now().UnixNano()) / 1e9 }

// seasonStarts: meta.season_starts ({"2": 13, …}: where the release group's season k starts in TMDb's merged
// season) as numbers.
func seasonStarts(m Meta) map[int]int {
	out := map[int]int{}
	switch v := m["season_starts"].(type) {
	case map[string]any:
		for k, x := range v {
			n, err := strconv.Atoi(k)
			if err != nil {
				continue
			}
			switch e := x.(type) {
			case float64:
				out[n] = int(e)
			case int:
				out[n] = e
			}
		}
	case map[string]int:
		for k, e := range v {
			if n, err := strconv.Atoi(k); err == nil {
				out[n] = e
			}
		}
	case map[int]int:
		for k, e := range v {
			out[k] = e
		}
	}
	return out
}

const (
	minMovie     = 300e6
	minEpisode   = 50e6
	stallHint    = 30 * 60
	gb           = 1 << 30
	deadAfter    = 24 * 3600
	uploadTO     = 6 * 3600
	embyGiveUp   = 3 * 3600
	strmMaxErr   = 5
	chunk        = 256 * 1024
	bufferCat    = "mp115buffer"
	maxBlacklist = 3000
)

var libs = []string{"电影", "剧集", "动漫"}

// offlineLimit: how long 115 may take, 1 h per GB (at least 1 h).
func offlineLimit(size float64) int64 {
	return int64(max(1.0, size/gb) * 3600)
}

func fmtLimit(sec int64) string {
	s := strconv.FormatFloat(float64(sec)/3600, 'f', 1, 64)
	s = strings.TrimSuffix(strings.TrimSuffix(s, "0"), ".")
	return s + " 小时"
}

func (t *Task) mark(step string) {
	if t.TS == nil {
		t.TS = map[string]int64{}
	}
	if _, ok := t.TS[step]; !ok {
		t.TS[step] = now()
	}
}

func (t *Task) kind() string {
	if k := t.Meta.Str("kind"); k != "" {
		return k
	}
	return "media"
}

// Label: '/115/Emby/动漫/无职转生 (2021) [tmdbid=1]/Season 2' -> '无职转生 (2021) 第2季'.
func Label(d string) string {
	parts := strings.Split(d, "/")
	name := d
	if len(parts) > 4 {
		name = parts[4]
	}
	name = policy.Replace(`\s*\[(tmdbid|bangumiid)=\d+\]$`, name, "")
	if m := policy.Find(`/Season (\d+)$`, d); m != nil {
		return name + " 第" + m[1] + "季"
	}
	if strings.HasSuffix(d, "/Specials") {
		return name + " 特别篇"
	}
	return name
}

// epOf: (season or -1, episode) from a file name; ok=false when unknown.
func epOf(name string) (int, int, bool) {
	name = strings.ReplaceAll(name, "_", " ")
	rxs := []string{`[Ss](\d{1,2})[Ee](\d{1,3})`, `\b[Ee][Pp]?(\d{1,3})\b`, `第\s*(\d{1,3})\s*[集话話]`,
		`\s-\s(\d{1,3})(?:v\d)?['’]?(?:\s|\[|\(|\.|$)`, `\[(\d{1,3})(?:v\d)?\]`, `\[(\d{1,3})(?:v\d)?\s*\(\d{1,3}\)\]`, `\.(\d{2,3})\.(?!\d)`}
	for _, rx := range rxs {
		if m := policy.Find(rx, name); m != nil {
			if len(m) == 3 {
				s, _ := strconv.Atoi(m[1])
				e, _ := strconv.Atoi(m[2])
				return s, e, true
			}
			e, _ := strconv.Atoi(m[1])
			return -1, e, true
		}
	}
	base := name[strings.LastIndex(name, "/")+1:]
	if !policy.Match(extraRx, base) {
		if m := policy.Find(`[A-Za-z)!?]\s(\d{1,3})(?:\s+END)?\s*[\[(]`, base); m != nil {
			e, _ := strconv.Atoi(m[1])
			return -1, e, true
		}
	}
	return 0, 0, false
}

const (
	extraDirRx = `(?i)/(menus?|pvs?|cms?|sps?|nc\s*op[^/]*|nc\s*ed[^/]*|extras?|bonus|specials?|特典[^/]*|映像特典|scans?|cds?|preview|trailers?|making|interview)/`
	extraTagRx = `(?i)[\[(（【](menu\d*|pv\d*|cm\d*|nc\s?op\d*|nc\s?ed\d*|preview|trailer|teaser|bdmenu|特典)[\])）】]`
	extraRx    = `(?i)\b(NC\s?OP|NC\s?ED|OVA|OAD|SPs?|Skit|Menu|PV|CM|Preview|Trailer|Teaser|Program|Bonus|Extras?|Specials?|Recap)\b`
)

var videoExt = []string{".mp4", ".mkv", ".avi", ".wmv", ".mov", ".ts", ".m2ts", ".webm", ".flv", ".rmvb", ".iso", ".m4v"}
var subExt = []string{".ass", ".ssa", ".srt", ".sup"}

func hasExt(name string, exts []string) bool {
	low := strings.ToLower(name)
	for _, e := range exts {
		if strings.HasSuffix(low, e) {
			return true
		}
	}
	return false
}

// subLang: Emby's external subtitle suffix.
func subLang(name string) string {
	n := strings.ToLower(name)
	switch {
	case policy.Match(`jptc|cht|big5|\btc\b|繁`, n):
		return "cht"
	case policy.Match(`jpsc|chs|\bgb\b|\bsc\b|简`, n):
		return "chs"
	case policy.Match(`[._\[ -](en|eng|english)[._\] ]`, n):
		return "en"
	case policy.Match(`[._\[ -](ja|jp|jpn)[._\] ]`, n):
		return "ja"
	}
	return "zh"
}

// versionLabel: the Emby multi-version name (「2160p DBD-Raws」).
func versionLabel(remote string) string {
	name := remote[strings.LastIndex(remote, "/")+1:]
	var parts []string
	if m := policy.Find(`(?i)\b(2160p|1080p|720p|4k)\b`, name); m != nil {
		parts = append(parts, m[1])
	}
	if m := policy.Find(`^\s*[\[【]([^\]】]{2,24})[\]】]`, name); m != nil {
		parts = append(parts, m[1])
	}
	label := strings.Join(parts, " ")
	if label == "" {
		stem := name
		if i := strings.LastIndex(stem, "."); i > 0 {
			stem = stem[:i]
		}
		label = policy.Replace(`[\[\]【】]`, stem, "")
		if r := []rune(label); len(r) > 24 {
			label = string(r[:24])
		}
	}
	label = strings.TrimSpace(policy.Replace(`[\\/:*?"<>|]`, label, " "))
	if label == "" {
		return "版本2"
	}
	return label
}

// Safe: a folder name without characters 115 / Emby trip over.
func Safe(name string) string {
	return strings.TrimSpace(policy.Replace(`[\\/:*?"<>|]`, name, " "))
}

func split(p string) (dir, name string) {
	i := strings.LastIndex(p, "/")
	return p[:i], p[i+1:]
}
