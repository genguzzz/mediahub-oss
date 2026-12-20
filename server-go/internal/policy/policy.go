// Package policy: search keywords and the selection policy (score + pick the set of releases that covers a
// season). A port of plugin/prowlarr115/policy.py; the policy JSON keeps the same keys so a saved policy carries
// over. The Jinja score_expr and custom keyword templates are not supported (the default template is built in).
package policy

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
)

const cnNum = "零一二三四五六七八九十"

var cnRunes = []rune(cnNum)

func cnIndex(s string) int {
	for i, r := range cnRunes {
		if string(r) == s {
			return i
		}
	}
	return -1
}

// Policy is the selection policy (DEFAULT_POLICY keys).
type Policy struct {
	TV struct {
		PerEpisodeGB      [2]float64 `json:"per_episode_gb"`
		IdealPerEpisodeGB [2]float64 `json:"ideal_per_episode_gb"`
	} `json:"tv"`
	Movie struct {
		MinGB   float64    `json:"min_gb"`
		MaxGB   float64    `json:"max_gb"`
		IdealGB [2]float64 `json:"ideal_gb"`
	} `json:"movie"`
	Weights        map[string]float64 `json:"weights"`
	CNGroups       []string           `json:"cn_groups"`
	Groups         []string           `json:"groups"`
	Exclude        []string           `json:"exclude"`
	RequireCNSub   bool               `json:"require_cn_sub"`
	ExcludeHardsub bool               `json:"exclude_hardsub"`
	MaxGBPerHour   float64            `json:"max_gb_per_hour"`
	MinScore       float64            `json:"min_score"`
}

const defaultJSON = `{
 "tv": {"per_episode_gb": [0.25, 4.0], "ideal_per_episode_gb": [1.0, 3.0]},
 "movie": {"min_gb": 2.0, "max_gb": 90.0, "ideal_gb": [8.0, 40.0]},
 "weights": {"hevc": 20, "av1": 6, "avc": 0, "2160p": 24, "1080p": 10, "720p": -15, "bd": 10, "web": 3,
   "hdr": 4, "dv_only": -30, "cn_sub": 0, "cn_sub_inner": 0, "bilingual": 0, "softsub": 4, "pack": 18, "group": 12,
   "seeders_log": 3, "size_ideal": 10, "size_ok": 0, "size_bad": -40,
   "foreign": -35, "multi_season_extra": -15, "bitrate_high": -30},
 "cn_groups": ["喵萌", "Nekomoe", "千夏", "豌豆", "BeanSub", "华盟", "诸神", "Kamigami", "北宇治", "桜都", "Sakurato",
   "云光", "LoliHouse", "Airota", "SweetSub", "澄空", "SumiSora", "极影", "动漫国", "幻樱", "7³ACG", "DBD-Raws",
   "Snow-Raws", "悠哈", "ANi", "jibaketa", "绿茶", "织梦", "MCE", "猎户", "风之圣殿", "银色子弹"],
 "groups": ["LoliHouse", "喵萌奶茶屋", "Nekomoe", "桜都", "Sakurato", "VCB-Studio", "沸班亚马", "MTBB",
   "Beatrice-Raws", "ANi", "DBD-Raws", "Snow-Raws", "7³ACG", "SweetSub", "北宇治", "千夏",
   "Kamigami", "澄空", "SumiSora", "云光", "极影", "动漫国", "幻樱", "Moozzi2", "BlackRose", "Judas",
   "SubsPlease", "Erai-raws", "ASW", "ToonsHub", "VARYG", "EMBER"],
 "exclude": ["(?i)\\bREMUX\\b", "(?i)\\bBDMV\\b", "(?i)\\bISO\\b", "(?i)\\b(cam|ts|hdcam|telesync)\\b",
   "(?i)\\bxvid\\b", "(?i)(?<![0-9])480p", "(?i)english dub(?!.*dual)", "(?i)\\b(sample|trailer|ost|soundtrack)\\b"],
 "require_cn_sub": false, "exclude_hardsub": true, "max_gb_per_hour": 10, "min_score": 25
}`

// Default returns a fresh copy of the default policy.
func Default() *Policy {
	var p Policy
	_ = json.Unmarshal([]byte(defaultJSON), &p)
	return &p
}

// Load merges a stored policy (JSON) over the defaults: nested objects merge key by key (load_policy).
func Load(raw string) *Policy {
	base := map[string]any{}
	_ = json.Unmarshal([]byte(defaultJSON), &base)
	if strings.TrimSpace(raw) != "" {
		over := map[string]any{}
		if json.Unmarshal([]byte(raw), &over) == nil {
			for k, v := range over {
				if vm, ok := v.(map[string]any); ok {
					if bm, ok := base[k].(map[string]any); ok {
						for kk, vv := range vm {
							bm[kk] = vv
						}
						continue
					}
				}
				base[k] = v
			}
		}
	}
	b, _ := json.Marshal(base)
	var p Policy
	if json.Unmarshal(b, &p) != nil {
		return Default()
	}
	return &p
}

func (p *Policy) w(k string) float64 {
	if v, ok := p.Weights[k]; ok {
		return v
	}
	return Default().Weights[k]
}

// ---------- keywords ----------

// Target is what a search is for.
type Target struct {
	Keyword, Title, OriginalTitle, EnTitle, Year string
	Names                                        []string
	Seasons                                      []int
}

func head(n string) string {
	h := strings.TrimSpace(Split(`\s*[～~:：\-－—]\s*`, n)[0])
	if h != "" && h != strings.TrimSpace(n) {
		return h
	}
	return ""
}

// Queries renders the default keyword template (DEFAULT_QUERY_TEMPLATES), deduplicated, at most limit.
func Queries(t Target, limit int) []string {
	title := t.Title
	if title == "" {
		title = t.Keyword
	}
	var names []string
	for _, n := range append([]string{title, t.OriginalTitle, t.EnTitle}, t.Names...) {
		if n != "" {
			names = append(names, n)
		}
	}
	var latin []string
	seen := map[string]bool{}
	for _, n := range names {
		if Match(`^[\x20-\x7e]+$`, n) && len([]rune(Norm(n))) >= 4 && !seen[Norm(n)] {
			seen[Norm(n)] = true
			latin = append(latin, n)
		}
	}
	enSrc := t.EnTitle
	if enSrc == "" && len(latin) > 0 {
		enSrc = latin[0]
	}
	enHead := ""
	if enSrc != "" {
		enHead = strings.TrimSpace(Split(`\s*[:：]\s*`, enSrc)[0])
	}
	short, shortOrig := head(title), head(t.OriginalTitle)
	lines := []string{t.Keyword, t.OriginalTitle, short, shortOrig}
	for _, s := range t.Seasons {
		if s <= 1 {
			continue
		}
		cn := strconv.Itoa(s)
		if s >= 0 && s <= 10 {
			cn = string(cnRunes[s])
		}
		lines = append(lines, short+" 第"+cn+"季", fmt.Sprintf("%s %d期", short, s))
		if enHead != "" {
			lines = append(lines, fmt.Sprintf("%s S%d", enHead, s), fmt.Sprintf("%s Season %d", enHead, s))
		}
	}
	for i, n := range latin {
		if i >= 3 {
			break
		}
		lines = append(lines, n)
	}
	var out []string
	done := map[string]bool{}
	for _, q := range lines {
		q = strings.TrimSpace(q)
		k := Norm(q)
		if q != "" && k != "" && !done[k] {
			done[k] = true
			out = append(out, q)
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// ---------- features ----------

const (
	softRx = `(?i)内封|內封|外挂|外掛|soft-?subs?|multi-?subs?|msubs|\bass(x\d)?\b|字幕轨|\[(简|繁|简繁|简日|繁日)?(内封|外挂)`
	hardRx = `(?i)内嵌|內嵌|hard-?sub(bed|s)?|\bHC\b|hardcoded|^\s*\[ANi\]|\[Baha\]`
)

func IsSoftsub(t string) bool { return Match(softRx, t) }
func IsHardsub(t string) bool { return Match(hardRx, t) && !IsSoftsub(t) }

// Features extracted from a release title.
type Features struct {
	Title                                    string
	SizeGB                                   float64
	Seeders                                  int
	Episodes                                 []int
	HEVC, AV1, AVC                           bool
	Res                                      string
	BD, Web, HDR, CNSub, Foreign, CNSubInner bool
	DVOnly                                   bool // Dolby Vision with no HDR10 layer named (profile 5): browsers show it green
	Softsub, Hardsub, Bilingual              bool
	Groups                                   []string
}

func groupHit(g, t, low string) bool {
	if isASCII(g) && len(g) <= 4 {
		return Match(`(?<![A-Za-z])`+escape(g)+`(?![A-Za-z])`, t)
	}
	return strings.Contains(low, strings.ToLower(g))
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > 127 {
			return false
		}
	}
	return true
}

func escape(s string) string { return regexpEscape(s) }

func regexpEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.+*?()|[]{}^$#&-~ `, r) {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

func Feat(title string, size float64, seeders int, episodes []int, p *Policy) Features {
	t := title
	low := strings.ToLower(t)
	f := Features{Title: t, SizeGB: size / 1e9, Seeders: seeders, Episodes: episodes}
	for _, g := range p.Groups {
		if groupHit(g, t, low) {
			f.Groups = append(f.Groups, g)
		}
	}
	f.HEVC = Match(`(?i)hevc|x265|h\.?265`, t)
	f.AV1 = Match(`(?i)\bav1\b`, t)
	f.AVC = Match(`(?i)\bavc\b|x264|h\.?264`, t)
	switch {
	case Match(`(?i)2160p|4k|uhd`, t):
		f.Res = "2160p"
	case Match(`(?i)1080p`, t):
		f.Res = "1080p"
	case Match(`(?i)720p`, t):
		f.Res = "720p"
	}
	f.BD = Match(`(?i)\bbd|blu-?ray|bdrip`, t)
	f.Web = Match(`(?i)web-?(dl|rip)|webrip`, t)
	f.HDR = Match(`(?i)\bhdr|dolby ?vision|\bdv\b`, t)
	f.DVOnly = Match(`(?i)dolby ?vision|\bdo?vi?\b`, t) && !Match(`(?i)\bhdr(10)?\b|hdr10\+?|\bhlg\b`, t)
	f.CNSub = Match(`简|繁|中文|中字|双语|chs|cht|\bgb\b|big5|jpsc|jptc|zh-?(cn|tw|hans|hant)`, low)
	if !f.CNSub {
		for _, g := range p.CNGroups {
			if isASCII(g) {
				if Match(`(?<![A-Za-z])`+escape(g)+`(?![A-Za-z])`, t) {
					f.CNSub = true
				}
			} else if strings.Contains(low, strings.ToLower(g)) {
				f.CNSub = true
			}
		}
	}
	f.Foreign = Match(`(?i)\b(vostfr|vf|truefrench|french|ita|italian|rus|russian|castellano|latino|german|deutsch|ger|pt-?br|portuguese|vie|vietsub|vietnamese|thai|indo|indonesian|arabic|polish|turkish)\b`, t) &&
		!Match(`简|繁|chs|cht|multi-?subs?`, low)
	f.CNSubInner = Match(`内封|內封|softsub`, low)
	f.Softsub = IsSoftsub(t)
	f.Hardsub = IsHardsub(t)
	f.Bilingual = Match(`双语|雙語|简日|繁日|jpsc|jptc|中日`, low)
	return f
}

// Tags shown on a result (hub._score).
func (f Features) Tags() []string {
	var out []string
	for _, x := range []struct {
		n  string
		ok bool
	}{{"HEVC", f.HEVC}, {"AV1", f.AV1}, {"HDR", f.HDR}, {"仅杜比视界", f.DVOnly}, {"BD", f.BD}, {"WEB", f.Web && !f.BD}, {"中字", f.CNSub}, {"内封", f.CNSubInner},
		{"软字幕", f.Softsub}, {"硬字幕", f.Hardsub}, {"双语", f.Bilingual}} {
		if x.ok {
			out = append(out, x.n)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

// Veto: hard exclusions (exclude patterns, hardsub, required Chinese subs); "" = allowed.
func Veto(title string, p *Policy, f *Features) string {
	for _, rx := range p.Exclude {
		if Match(rx, title) {
			return "排除：" + rx
		}
	}
	hard := IsHardsub(title)
	if f != nil {
		hard = f.Hardsub
	}
	if p.ExcludeHardsub && hard {
		return "硬字幕"
	}
	if p.RequireCNSub {
		ff := f
		if ff == nil {
			x := Feat(title, 0, 0, nil, p)
			ff = &x
		}
		if !ff.CNSub {
			return "要求中文字幕"
		}
	}
	return ""
}

func gbPerHour(sizeBytes float64, nEps int, epMinutes float64) (float64, bool) {
	if sizeBytes == 0 || epMinutes == 0 {
		return 0, false
	}
	return sizeBytes / 1e9 / (float64(max(1, nEps)) * epMinutes / 60), true
}

func fmtNum(v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	if v >= 0 {
		return "+" + s
	}
	return s
}

// Score returns (score, reasons, ok); ok=false means vetoed (reasons[0] says why).
func Score(f Features, kind string, p *Policy, needEps int, epMinutes float64) (float64, []string, bool) {
	why := []string{}
	if bad := Veto(f.Title, p, &f); bad != "" {
		return 0, []string{bad}, false
	}
	s := 0.0
	add := func(k string, cond bool, note string) {
		if cond && p.w(k) != 0 {
			s += p.w(k)
			if note == "" {
				note = k
			}
			why = append(why, note+fmtNum(p.w(k)))
		}
	}
	add("hevc", f.HEVC, "")
	add("av1", f.AV1 && !f.HEVC, "")
	add("avc", f.AVC && !(f.HEVC || f.AV1), "")
	if f.Res != "" {
		add(f.Res, true, "")
	}
	add("bd", f.BD, "")
	add("web", f.Web && !f.BD, "")
	add("hdr", f.HDR, "")
	add("dv_only", f.DVOnly, "仅杜比视界")
	add("cn_sub", f.CNSub, "中文字幕")
	add("cn_sub_inner", f.CNSubInner, "内封")
	add("bilingual", f.Bilingual, "双语")
	add("softsub", f.Softsub, "软字幕")
	g := ""
	if len(f.Groups) > 0 {
		g = f.Groups[0]
	}
	add("group", len(f.Groups) > 0, "大组"+g)
	add("foreign", f.Foreign, "外语版")
	nEps := len(f.Episodes)
	if nEps == 0 {
		if kind == "tv" {
			nEps = needEps
		} else {
			nEps = 1
		}
	}
	add("pack", kind == "tv" && nEps >= max(2, max(needEps, 2)), "合集")
	if p.w("seeders_log") != 0 && f.Seeders > 1 {
		s += p.w("seeders_log") * math.Log10(float64(f.Seeders))
	}
	if kind == "tv" {
		per := f.SizeGB / float64(max(1, nEps))
		lo, hi := p.TV.PerEpisodeGB[0], p.TV.PerEpisodeGB[1]
		ilo, ihi := p.TV.IdealPerEpisodeGB[0], p.TV.IdealPerEpisodeGB[1]
		tag := "size_bad"
		if ilo <= per && per <= ihi {
			tag = "size_ideal"
		} else if lo <= per && per <= hi {
			tag = "size_ok"
		}
		add(tag, true, fmt.Sprintf("每集%.1fG", per))
	} else {
		// The bounds are for a feature film; a short one (a short film, a special) needs proportionally less, so
		// below 90 minutes they shrink with the runtime (Piper, 6 min: 2 GB minimum → 0.1 GB).
		gb, k := f.SizeGB, 1.0
		if epMinutes > 0 && epMinutes < 90 {
			k = epMinutes / 120
		}
		tag := "size_bad"
		if p.Movie.IdealGB[0]*k <= gb && gb <= p.Movie.IdealGB[1]*k {
			tag = "size_ideal"
		} else if p.Movie.MinGB*k <= gb && gb <= p.Movie.MaxGB {
			tag = "size_ok"
		}
		add(tag, true, fmt.Sprintf("%.1fG", gb))
	}
	if !(kind == "tv" && nEps == 0) {
		n := 1
		if kind == "tv" {
			n = nEps
		}
		maxGPH := p.MaxGBPerHour
		if maxGPH == 0 {
			maxGPH = 10
		}
		if gph, ok := gbPerHour(f.SizeGB*1e9, n, epMinutes); ok && gph > maxGPH {
			add("bitrate_high", true, fmt.Sprintf("每小时%.0fG", gph))
		}
	}
	return s, why, true
}

// ---------- seasons ----------

var genericSeason = `(?i)^(第\s*\d+\s*季|season\s*\d+|特别篇|specials?|第[一二三四五六七八九十]+季)$`
var seasonTags = []string{`(?i)\bS(?:eason)?\s*0?(\d{1,2})(?!\d)(?!\s*E\d)`, `(?i)\b(\d)(?:st|nd|rd|th)\s*season`, `第\s*([一二三四五六七八九十\d]+)\s*[季期]`,
	`(?<![\d第])(\d)\s*期`, `△\s*(\d)(?!\d)`, `\s(II|III|IV)(?=[\s\]/|)～:]|$)`, `([ⅡⅢⅣ])`}
var roman = map[string]int{"II": 2, "III": 3, "IV": 4, "Ⅱ": 2, "Ⅲ": 3, "Ⅳ": 4}

// TitleSeason: the season a title names explicitly; 0 when none.
func TitleSeason(t string) int {
	for _, rx := range seasonTags {
		m := Find(rx, t)
		if m == nil {
			continue
		}
		g := m[1]
		if v, ok := roman[g]; ok {
			return v
		}
		if n, err := strconv.Atoi(g); err == nil {
			return n
		}
		if i := cnIndex(g); i >= 0 {
			return i
		}
		return 0
	}
	return 0
}

// TitleSeasons: every season a title names (S1+S2, Season 1-3 …).
func TitleSeasons(t string) []int {
	if m := Find(`(?i)\bS(?:eason)?\s*0?(\d)\s*[-~]\s*S?(?:eason)?\s*0?(\d)\b`, t); m != nil {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[2])
		var out []int
		for i := a; i <= b; i++ {
			out = append(out, i)
		}
		return out
	}
	set := map[int]bool{}
	for _, m := range FindAll(`(?i)\bS(?:eason\s*)?0?(\d{1,2})(?!\d)(?!\s*E\d)`, t) {
		n, _ := strconv.Atoi(m[1])
		set[n] = true
	}
	for _, m := range FindAll(`第\s*([一二三四五六七八九十\d]+)\s*季`, t) {
		if i := cnIndex(m[1]); i >= 0 {
			set[i] = true
		} else if n, err := strconv.Atoi(m[1]); err == nil {
			set[n] = true
		}
	}
	if len(set) == 0 {
		if one := TitleSeason(t); one != 0 {
			return []int{one}
		}
		return nil
	}
	out := make([]int, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// NameSeason: a digit 2–9 right after the work's name (「上低音号2」).
func NameSeason(title string, names []string) int {
	t := Norm(title)
	for _, n := range names {
		n = Norm(n)
		rs := []rune(n)
		if len(rs) < 2 || (rs[len(rs)-1] >= '0' && rs[len(rs)-1] <= '9') {
			continue
		}
		if m := Find(escape(n)+`([2-9])(?!\d)`, t); m != nil {
			v, _ := strconv.Atoi(m[1])
			return v
		}
	}
	return 0
}

// Cand is a release candidate for Pick.
type Cand struct {
	Idx      int
	Title    string
	Size     float64
	Seeders  int
	Episodes []int
	Bonus    float64
	BonusWhy string
	EpOffset int
	// SeasonStarts: for a multi-season pack going into TMDb's merged season, where each of its seasons starts.
	SeasonStarts map[int]int
	Score        float64
	Why          []string
}

func seasonOK(c *Cand, season int, names map[int]string, counts map[int]int, works []string) (float64, string, bool) {
	if season == 0 {
		return 0, "", true
	}
	t := Norm(c.Title)
	var wn []string
	for _, w := range works {
		if w != "" {
			wn = append(wn, Norm(w))
		}
	}
	arcs := map[int]string{}
	for s, n := range names {
		nn := Norm(n)
		if n == "" || Match(genericSeason, strings.TrimSpace(n)) || len([]rune(nn)) < 2 {
			continue
		}
		clash := false
		for _, w := range wn {
			if w != "" && (strings.Contains(w, nn) || strings.Contains(nn, w)) {
				clash = true
			}
		}
		if !clash {
			arcs[s] = nn
		}
	}
	if own, ok := arcs[season]; ok && strings.Contains(t, own) {
		return 15, fmt.Sprintf("篇章「%s」+15", names[season]), true
	}
	keys := make([]int, 0, len(arcs))
	for s := range arcs {
		keys = append(keys, s)
	}
	sort.Ints(keys)
	for _, s := range keys {
		if s != season && strings.Contains(t, arcs[s]) {
			return 0, fmt.Sprintf("属于第%d季「%s」", s, names[s]), false
		}
	}
	ts := TitleSeason(c.Title)
	if ts == 0 {
		ts = NameSeason(c.Title, works)
	}
	if ts != 0 && ts != season {
		return 0, fmt.Sprintf("标题写的是第%d季", ts), false
	}
	eps := c.Episodes
	if n := counts[season]; len(eps) > 0 && n > 0 && maxOf(eps) > n+1 && minOf(eps) > n {
		prev := 0
		for k, v := range counts {
			if k > 0 && k < season {
				prev += v
			}
		}
		all := prev > 0
		for _, e := range eps {
			if !(prev < e && e <= prev+n) {
				all = false
			}
		}
		if all {
			ne := make([]int, len(eps))
			for i, e := range eps {
				ne[i] = e - prev
			}
			c.Episodes = ne
			return 0, fmt.Sprintf("绝对集号-%d", prev), true
		}
		return 0, fmt.Sprintf("集号 %d-%d 超出本季 %d 集", minOf(eps), maxOf(eps), n), false
	}
	if ts == 0 && season > 1 && len(eps) == 0 {
		return -10, "没写季号-10", true
	}
	return 0, "", true
}

func minOf(xs []int) int {
	m := xs[0]
	for _, x := range xs {
		m = min(m, x)
	}
	return m
}
func maxOf(xs []int) int {
	m := xs[0]
	for _, x := range xs {
		m = max(m, x)
	}
	return m
}

const (
	tvPack    = `(?i)TV\s*全集|全集|\b\d{2}\s*[-~]\s*\d{2}\b|\bseason\b|\bS\d{2}\b|合集|全\d+话|batch`
	movieish  = `(?i)\b(movie|film|gekijou?ban)\b|劇場版|剧场版|\bArc\s*(?=[\[(]|$)`
	movieColl = `(?i)三部|四部|合集|collection|trilogy|\b\d\s*-\s*\d\b|1\+2|序\+破`
	rangeRx   = `(?i)[\[\s(【第](\d{1,3})(\.\d)?\s*[-~～]\s*(\d{1,3})(?=\s*(?:合集|话|話|集|fin|end|\]|】|\)|\(|\s|$))`
	yearRx    = `(?<!\d)(19\d\d|20\d\d)(?!\d)`
)

// FillRange takes an episode range from the title when the parser found none (「[24.9-36合集]」→ 25..36).
func FillRange(c *Cand) {
	if len(c.Episodes) > 0 {
		return
	}
	for _, m := range FindAll(rangeRx, c.Title) {
		a, _ := strconv.Atoi(m[1])
		b, _ := strconv.Atoi(m[3])
		if m[2] != "" {
			a++
		}
		if 0 < a && a < b && b <= 2000 && !(1900 <= a && a <= 2100) {
			for e := a; e <= b; e++ {
				c.Episodes = append(c.Episodes, e)
			}
			return
		}
	}
}

// YearConflict: a movie release naming another year than the work's ("" = fine).
func YearConflict(title, year string, names []string) string {
	y := 0
	if len(year) >= 4 {
		y, _ = strconv.Atoi(year[:4])
	}
	if y == 0 {
		return ""
	}
	own := map[int]bool{}
	for _, n := range names {
		for _, m := range FindAll(yearRx, n) {
			v, _ := strconv.Atoi(m[1])
			own[v] = true
		}
	}
	var ys []int
	for _, m := range FindAll(yearRx, title) {
		v, _ := strconv.Atoi(m[1])
		if !own[v] {
			ys = append(ys, v)
		}
	}
	if len(ys) == 0 {
		return ""
	}
	var series []int
	for o := range own {
		if abs(o-y) <= 1 {
			series = append(series, o)
		}
	}
	if len(series) > 0 {
		sort.Ints(series)
		parts := make([]string, len(series))
		for i, s := range series {
			parts[i] = strconv.Itoa(s)
		}
		return fmt.Sprintf("标题年份 %d 和作品（%s）不是同一年的那一部", ys[0], strings.Join(parts, "/"))
	}
	for _, v := range ys {
		if abs(v-y) <= 1 {
			return ""
		}
	}
	return fmt.Sprintf("标题年份 %d 和作品 %d 对不上", ys[0], y)
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// PickInput is the context for Pick.
type PickInput struct {
	Kind        string // tv / movie
	WantEps     []int
	Season      int // 0 = none
	SeasonNames map[int]string
	SeasonCount map[int]int
	Names       []string // the work's names
	MovieYear   string
	EpMinutes   float64
	// SeasonStarts: where the release groups' seasons start inside a merged TMDb season, from TMDb's air dates
	// (batch _cour_starts); nil = infer from the candidates.
	SeasonStarts map[int]int
	Siblings     []string // names of other works with the same name (remake, spin-off): titles with them are dropped
	WantSeasons  []int    // the seasons this run downloads; a multi-season pack with others is marked down
	SeasonYear   int      // the season's first air year: a release naming another year (±1) is another work
}

// PickResult: chosen candidates, top-ranked, missing episodes.
type PickResult struct {
	Chosen  []Cand
	Ranked  []Cand
	Missing []int
}

// Pick filters by season / movie context, scores and chooses (policy.pick, including the merged-season mapping
// of multi-cour TMDb seasons in merged.go).
func Pick(cands []Cand, p *Policy, in PickInput) PickResult {
	var adj []Cand
	var keys []string
	for _, n := range in.Names {
		if k := Norm(n); len([]rune(k)) >= 3 {
			keys = append(keys, k)
		}
	}
	if in.Kind == "tv" {
		for i := range cands {
			FillRange(&cands[i])
		}
	}
	cands = dropSiblings(cands, in.Names, in.Siblings)
	mg := newMerged(cands, in)
	for _, c := range cands {
		if mg != nil {
			if c2, keep, done := mg.adjust(c); done {
				if keep {
					adj = append(adj, c2)
				}
				continue
			}
		}
		if in.Kind == "tv" && len(c.Episodes) == 0 && len(in.WantEps) > 1 && Match(movieish, c.Title) && !Match(tvPack, c.Title) && len(TitleSeasons(c.Title)) == 0 {
			continue
		}
		if in.Kind == "tv" && in.SeasonYear > 0 && mg == nil {
			var ys []int
			for _, m := range FindAll(`[\(\[（【]\s*((?:19|20)\d{2})(?:\s*[-~]\s*(?:19|20)\d{2})?\s*[\)\]）】]`, c.Title) {
				y, _ := strconv.Atoi(m[1])
				ys = append(ys, y)
			}
			other := len(ys) > 0
			for _, y := range ys {
				if abs(y-in.SeasonYear) <= 1 {
					other = false
				}
			}
			if other {
				continue // 「Spice and Wolf (2024)」 is not the 2008 one
			}
		}
		if in.Kind == "tv" {
			bonus, why, ok := seasonOK(&c, in.Season, in.SeasonNames, in.SeasonCount, in.Names)
			if !ok {
				continue
			}
			ss := TitleSeasons(c.Title)
			var extra []int
			for _, k := range ss {
				if k != in.Season && !slices.Contains(in.WantSeasons, k) {
					extra = append(extra, k)
				}
			}
			if (len(ss) > 1 && len(extra) > 0) || (Match(`(?i)complete series|全系列|全季|series\s*\+\s*movie`, c.Title) && len(in.WantSeasons) <= 1) {
				w := p.w("multi_season_extra")
				bonus += w
				if why != "" {
					why += " "
				}
				why += "含不需要的季" + fmtNum(w)
			}
			c.Bonus, c.BonusWhy = bonus, why
		} else {
			if YearConflict(c.Title, in.MovieYear, in.Names) != "" {
				continue
			}
			t := Norm(c.Title)
			named := false
			for _, k := range keys {
				if strings.Contains(t, k) {
					named = true
				}
			}
			b, w := 0.0, []string{}
			if Match(tvPack, c.Title) && !named {
				b -= 40
				w = append(w, "像TV合集-40")
			}
			if Match(movieColl, c.Title) {
				b -= 20
				w = append(w, "系列合集-20")
			}
			if named {
				b += 10
				w = append(w, "片名匹配+10")
			}
			c.Bonus, c.BonusWhy = b, strings.Join(w, " ")
		}
		adj = append(adj, c)
	}
	return pickRanked(adj, p, in)
}

func pickRanked(cands []Cand, p *Policy, in PickInput) PickResult {
	var ranked []Cand
	for _, c := range cands {
		f := Feat(c.Title, c.Size, c.Seeders, c.Episodes, p)
		sc, why, ok := Score(f, in.Kind, p, len(in.WantEps), in.EpMinutes)
		if !ok {
			continue
		}
		sc += c.Bonus
		if c.BonusWhy != "" {
			why = append(why, c.BonusWhy)
		}
		c.Score, c.Why = math.Round(sc*10)/10, why
		ranked = append(ranked, c)
	}
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].Score > ranked[j].Score })
	top := ranked
	if len(top) > 15 {
		top = top[:15]
	}
	floor := p.MinScore
	var good []Cand
	for _, c := range ranked {
		if c.Score >= floor {
			good = append(good, c)
		}
	}
	if in.Kind != "tv" {
		if len(good) > 0 {
			return PickResult{Chosen: good[:1], Ranked: top}
		}
		return PickResult{Ranked: top}
	}
	want := map[int]bool{}
	for _, e := range in.WantEps {
		want[e] = true
	}
	covers := func(eps []int) bool {
		set := map[int]bool{}
		for _, e := range eps {
			set[e] = true
		}
		for e := range want {
			if !set[e] {
				return false
			}
		}
		return true
	}
	var full []Cand
	for _, c := range good {
		if len(c.Episodes) == 0 || covers(c.Episodes) {
			full = append(full, c)
		}
	}
	var chosen []Cand
	covered := map[int]bool{}
	for _, c := range good {
		newEp, outside, hit := false, 0, false
		for _, e := range c.Episodes {
			if !covered[e] {
				newEp = true
			}
			if !want[e] && e != 0 {
				outside++
			}
			if want[e] {
				hit = true
			}
		}
		if len(c.Episodes) > 0 && newEp && outside <= 2 && hit {
			chosen = append(chosen, c)
			for _, e := range c.Episodes {
				covered[e] = true
			}
		}
		all := len(want) > 0
		for e := range want {
			if !covered[e] {
				all = false
			}
		}
		if all {
			break
		}
	}
	// drop picks fully covered by the others
	for i := 0; i < len(chosen) && len(chosen) > 1; i++ {
		others := map[int]bool{}
		for j, o := range chosen {
			if j != i {
				for _, e := range o.Episodes {
					others[e] = true
				}
			}
		}
		sub := true
		for _, e := range chosen[i].Episodes {
			if !others[e] {
				sub = false
			}
		}
		if sub {
			chosen = append(chosen[:i], chosen[i+1:]...)
			i--
		}
	}
	allCovered := len(want) > 0
	for e := range want {
		if !covered[e] {
			allCovered = false
		}
	}
	if len(full) > 0 {
		avg := -1e9
		if len(chosen) > 0 && allCovered {
			s := 0.0
			for _, c := range chosen {
				s += c.Score
			}
			avg = s / float64(len(chosen))
		}
		if full[0].Score >= avg-5 {
			return PickResult{Chosen: full[:1], Ranked: top}
		}
	}
	var missing []int
	for e := range want {
		if !covered[e] {
			missing = append(missing, e)
		}
	}
	sort.Ints(missing)
	return PickResult{Chosen: chosen, Ranked: top, Missing: missing}
}
