// Package adult: AV and 里番 ingest (ported from plugin/prowlarr115/adult.py). Both run through the shared pipeline
// (115 offline, stall handling, NAS buffer, reselect, blacklist, events); only the ingest and scrape steps differ:
//
//	AV:   番号 or magnet → 115 offline to <root>/下载 → <lib>/AV/download/<番号>.strm (MDC's inbox) → MDC manual job →
//	      MDC moves the strm to AV/library/<演员>/<番号>/ and writes NFO / images → the 115 file moves to
//	      <root>/AV/<演员>/<番号>/ and the strm is rewritten → Emby.
//	里番: release → Bangumi identification → 115 offline to <root>/里番/<series>/Season 1 →
//	      <lib>/里番/<Bangumi 中文名> [bangumiid=N]/Season 1/<名> S01Exx.strm → Emby's Bangumi plugin scrapes it.
package adult

import (
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
)

const (
	minAV     = 100e6
	minHentai = 50e6
	matchMin  = 0.8
	catAnime  = "1_1" // sukebei Art - Anime
	catReal   = "2_2" // sukebei Real Life - Videos
)

var videoExt = []string{".mp4", ".mkv", ".avi", ".wmv", ".mov", ".ts", ".m2ts", ".webm", ".flv", ".rmvb", ".iso", ".m4v"}

const (
	codeRx = `(?<![A-Z0-9])([A-Z]{2,6})-?(\d{2,5})(?![0-9])`
	// AV: rape / drugging / anything involving minors is never ingested (same list as media-service jable_hot_ingest)
	avReject = `(?i)レ.?[×●〇]?プ|レイプ|強姦|强奸|輪[●〇×姦]|睡姦|昏睡|ロリ|ショタ|幼女|幼[児少稚齢]|小学|中学|\bJS\b|\bJC\b|` +
		`未成年|(?<![大留])学生|女子校生|女子[●〇]生|制服少女`
	cnSub  = `(?i)中文字幕|中字|[-_](?:C|UC|CH)(?![A-Za-z0-9])|\[ch\]|-ch\b`
	junkRx = `(?i)同人誌|同人CG|同人アニメ|漫画|Manga|Pictures|Photobook|\bVR\b|VR180|ASMR|\bJOI\b|\bSFM\b|\bMMD\b|Blender|` +
		`\[RJ\d+\]|\[d_\d+\]|\bKoikatsu\b|\bHoney\s*Select\b|ボイコミ|モーションコミック|ボイス付き`
	javRx   = `(?i)\b[A-Z]{2,6}-\d{3,5}(?![\dp])|\d{3,4}[A-Z]{2,5}-\d{3,5}|4k2\.com|_FHD_CH|\[8KVR\]|Reducing Mosaic`
	liveRx  = `短剧|国产|探花|主播|自拍|偷拍|良家|网红|骚妇|约炮|直播录屏|byg666|52746770`
	minorRx = `(?i)ロリ|loli|ショタ|shota|幼女|園児|小学生|\bJS\b`
	volRx   = `(?i)\s*(?:第\s*(\d+|[〇一二三四五六七八九十]{1,3})\s*[巻話章]|(\d+)\s*時限目|\bVol\.?\s*(\d+)|[＃#]\s*(\d+))(?:\s.*)?$`
	// studios whose sukebei releases are 里番 even when the series is not followed
	hentaiStudios = `(?i)ピンクパイナップル|Pink Pineapple|エイ・ワン・シー|a1c|ショーテン|PoRO|collaborationworks|Queen Bee|nur|MS Pictures|` +
		`Mary Jane|EDGE|BOMB!\s*CUTE!\s*BOMB!|Lune|GREEN BUNNY|イメージ・ハウス|Milky|DISCOVERY|テイジイエル|T-Rex|バニラ|Vanilla|` +
		`SugarBoy|アームス|Arms|セルメイト|CherryLips|チェリーリップス|pixy|ひまじん|Himajin|ZIZ|じゅうしぃまんご|Juicy Mango`
	sep       = " 　~〜～・-－:：!！?？「『(（[【"
	kanaKanji = `[぀-ヿ一-鿿]`
)

var epRx = []string{
	`^\[\d+\]\[\d+\]\[.+?\]\s*(.+?)\s+第(\d+)話`,
	`^\[\d+\]\[\d+\]\[.+?\]\s*(.+?)(?:\s*\[|\s*$)`,
	`^\[.+?\]\s*(?:[^/\[]*?/\s*)?(.+?)\s*-\s*(\d+)\s*(?:\[|\(|v\d|$)`,
	`^\[.+?\]\s*(.+?)\s+第[〇一二三四五六七八九十]{1,3}[話巻]`, // [KyokuSai] 勇者姫ミリア 第三話 …
	`^\[.+?\]\s*(.+?)(?:\s*\[|\s*$)`,
	`^(.+?)\s+第(\d+)話`,
}

// loc: the first match of p in s → rune start, rune end and groups; ok false when none.
func loc(p, s string) (int, int, []string, bool) {
	r := policy.Rx(p)
	if r == nil {
		return 0, 0, nil, false
	}
	m, _ := r.FindStringMatch(s)
	if m == nil {
		return 0, 0, nil, false
	}
	gs := m.Groups()
	out := make([]string, len(gs))
	for i, g := range gs {
		if len(g.Captures) > 0 {
			out[i] = g.String()
		}
	}
	return m.Index, m.Index + m.Length, out, true
}

func runes(s string, a, b int) string {
	rs := []rune(s)
	if b < 0 || b > len(rs) {
		b = len(rs)
	}
	if a > b {
		a = b
	}
	return string(rs[a:b])
}

// Safe: a name usable as a folder.
func Safe(name string) string { return strings.TrimSpace(policy.Replace(`[\\/:*?"<>|]`, name, " ")) }

// Rejected: real-life / live-stream / minor content that 里番 ingest refuses; AV tasks are 番号 releases anyway, so
// av=true skips the JAV check.
func Rejected(text string, av bool) bool {
	return (!av && policy.Match(javRx, text)) || policy.Match(liveRx, text) || policy.Match(minorRx, text)
}

var kanji = map[rune]int{'〇': 0, '一': 1, '二': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}

// kanjiNum: 一〜九十九（「三」=3、「十二」=12、「二十」=20）; 0 = not a number.
func kanjiNum(s string) int {
	if s == "" {
		return 0
	}
	for _, c := range s {
		if _, ok := kanji[c]; !ok && c != '十' {
			return 0
		}
	}
	if !strings.ContainsRune(s, '十') {
		n := 0
		for _, c := range s {
			n = n*10 + kanji[c]
		}
		return n
	}
	a, b, _ := strings.Cut(s, "十")
	tens, ones := 1, 0
	if a != "" {
		tens = kanji[[]rune(a)[0]]
	}
	if b != "" {
		ones = kanji[[]rune(b)[0]]
	}
	return tens*10 + ones
}

func num(s string) int {
	if n, err := strconv.Atoi(s); err == nil {
		return n
	}
	return kanjiNum(s)
}

// SplitVol: '性活週間 THE ANIMATION 第2巻' → ('性活週間 THE ANIMATION', 2); 0 = no volume.
func SplitVol(title string) (string, int) {
	if a, _, g, ok := loc(volRx, title); ok && a > 0 {
		for _, x := range g[1:] {
			if x != "" {
				return strings.TrimSpace(runes(title, 0, a)), num(x)
			}
		}
	}
	return strings.TrimSpace(title), 0
}

// FileEp: the episode in a file or release name; 0 = none.
func FileEp(name string) int {
	if m := policy.Find(`第\s*([〇一二三四五六七八九十]{1,3})\s*[巻話章]`, name); m != nil && kanjiNum(m[1]) > 0 {
		return kanjiNum(m[1]) // 「第三話」（KyokuSai 等）
	}
	if m := policy.Find(`([前中後后])[編篇编]`, name); m != nil {
		// 「断れない母 前編 / 後編」: with a 中編 the caller moves 後編 to 3
		return tern(m[1] == "前", 1, 2)
	}
	for _, rx := range []string{`第\s*(\d+)\s*[巻話]`, `(\d+)\s*時限目`, `\s-\s(\d{1,3})(?:v\d)?(?:\s|\[|\(|\.|$)`, `[#＃]\s*(\d{1,3})(?!\d)`,
		`(?i)\b(?:EP?|Episode|Vol(?:ume)?)[\s._-]*(\d{1,3})\b`, `\[(\d{1,2})\]`, `_(\d{1,2})_`} {
		if m := policy.Find(rx, name); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	return 0
}

func tern[T any](c bool, a, b T) T {
	if c {
		return a
	}
	return b
}

// ParseRelease: a sukebei 里番 release title → (series, episode); "" when it is not a 里番 release.
func ParseRelease(raw string) (string, int) {
	raw = trimVideoExt(raw)
	if policy.Match(`^\(同人|^\(C\d`, raw) || policy.Match(junkRx, raw) || Rejected(raw, false) {
		return "", 0
	}
	for _, rx := range epRx {
		m := policy.Find(rx, raw)
		if m == nil {
			continue
		}
		title := strings.TrimSpace(policy.Replace(`(?i)\s*(?:The Animation|Animation|OVA|BD|Blu-?ray).*$`, strings.TrimSpace(m[1]), ""))
		title = strings.TrimSpace(policy.Replace(`(?i)\s*\d+p$`, title, ""))
		if len([]rune(title)) >= 2 {
			ep := 1
			if len(m) > 2 && m[2] != "" {
				ep, _ = strconv.Atoi(m[2])
			}
			return title, ep
		}
	}
	return "", 0
}

// trimVideoExt: a file name used as a title (115 task names, buffer files) parses like its release title.
func trimVideoExt(raw string) string {
	return strings.TrimSpace(policy.Replace(`(?i)\.(mkv|mp4|avi|ts|wmv|m4v)$`, strings.TrimSpace(raw), ""))
}

// SeriesNames: release title → (series, other names worth a Bangumi search).
// 「[AmateurSubs] Kyonyuu ga … Tsuma 01-02 (English subs) [DVDRip 576p] (巨乳が2人…妻 )」
// → ('Kyonyuu ga … Tsuma', ['巨乳が2人…妻']): group, specs, episode range and subtitle notes go; the Japanese name in
// brackets is kept apart.
func SeriesNames(raw string) (string, []string) {
	raw = trimVideoExt(raw)
	t := raw
	var alts []string
	// 「罗马音 (日文名…)」: from the first bracket holding Japanese on, the rest is the Japanese name (which may hold
	// brackets itself: 「あの女（ひと）と」)
	if a, b, _, ok := loc(`[(（]\s*(?=[^()（）]*[぀-ヿ㐀-鿿])`, t); ok &&
		policy.Match(kanaKanji, runes(t, b, -1)) && !policy.Match(kanaKanji, runes(t, 0, a)) {
		// the Japanese name ends at its closing bracket: a trailing 「 - English Softsubs」 is not part of it
		end, depth := -1, 0
		for i, r := range []rune(t)[b:] {
			if r == '(' || r == '（' {
				depth++
			} else if r == ')' || r == '）' {
				if depth == 0 {
					end = b + i
					break
				}
				depth--
			}
		}
		jp := policy.Replace(`\s*\[[^\]]*\]\s*`, runes(t, b, end), " ")
		jp = strings.TrimSpace(policy.Replace(`[)）\s]+$`, jp, ""))
		t = strings.TrimSpace(runes(t, 0, a))
		if jp != "" {
			alts = append(alts, jp)
		}
	}
	for _, m := range policy.FindAll(`[(（]([^()（）]{2,})(?:[)）]|$)`, t) { // a cut-off 「(NTR騎士」 counts too
		if x := strings.TrimSpace(m[1]); policy.Match(kanaKanji, x) {
			alts = append(alts, x)
		}
	}
	for _, a := range append([]string(nil), alts...) {
		alts = append(alts, strings.TrimSpace(policy.Replace(`\s*(上巻|下巻|中巻|前編|後編|中編|前篇|後篇)\s*$`, a, "")))
	}
	t = policy.Replace(`^\s*\[[^\]]*\]\s*`, t, "")
	t = policy.Replace(`\s*[\[(（][^\])）]*[\])）]`, t, " ")
	t = policy.Replace(`(?i)\b(english|eng|chinese|chs|cht)\s*subs?\b`, t, " ")
	t = policy.Replace(`\s*[(（][^()（）]*$`, t, "")
	t = policy.Replace(`\s+(上巻|下巻|中巻|前編|後編|中編|前篇|後篇)$`, strings.TrimSpace(t), "")
	t = policy.Replace(`\s+[-–]?\s*(?:#|ep?\.?\s*)?\d{1,3}(?:\s*[-~]\s*\d{1,3})?\s*$`, strings.TrimSpace(t), "")
	t = policy.Replace(`\s*第\s*[\d〇一二三四五六七八九十]+\s*[話话巻].*$`, t, "")
	t = strings.Trim(policy.Replace(`\s+`, t, " "), " -_")
	if t == "" {
		t = strings.TrimSpace(raw)
	}
	seen := map[string]bool{}
	var out []string
	for _, a := range alts {
		if a != "" && !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	return t, out
}

// simp: NFKC, lower case, Traditional → Simplified.
func simp(s string) string {
	return catalog.ToSimplified(strings.ToLower(norm.NFKC.String(s)))
}

// Norm: the comparison key of a title (no punctuation, spaces, "the animation" / "OVA").
func Norm(t string) string {
	t = policy.Replace(`the animation|animation|\bova\b`, simp(t), "")
	var b strings.Builder
	for _, r := range t {
		if unicode.IsLetter(r) || unicode.IsNumber(r) { // Python's \w without "_": isalnum (letters, every kind of number)
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Score: title similarity 0..1. Same = 1; the query followed by a separator (a subtitle) = 0.9; followed by a digit =
// a sequel (≤ 0.5); one containing the other (the shorter at least half the longer) = 0.8.
func Score(q string, names []string) float64 {
	qr, qn, best := strings.TrimSpace(simp(q)), Norm(q), 0.0
	for _, raw := range names {
		nr, n := strings.TrimSpace(simp(raw)), Norm(raw)
		if qn == "" || n == "" {
			continue
		}
		if qn == n {
			return 1
		}
		r := ratio([]rune(qn), []rune(n))
		for _, ab := range [][2]string{{nr, qr}, {qr, nr}} {
			a, b := ab[0], ab[1]
			if b != "" && strings.HasPrefix(a, b) {
				rest := a[len(b):]
				switch {
				case rest != "" && unicode.IsDigit([]rune(rest)[0]):
					r = min(r, 0.5)
				case rest != "" && strings.ContainsRune(sep, []rune(rest)[0]), strings.HasPrefix(strings.TrimSpace(rest), "the animation"):
					r = max(r, 0.9)
				}
			}
		}
		// equal lengths: "contains" would hold for any two names (「大好きなママ」 was taken for 「大小姐喜欢H」)
		short, long := qn, n
		if len([]rune(qn)) > len([]rune(n)) {
			short, long = n, qn
		}
		if ls := len([]rune(short)); ls >= max(3, len([]rune(long))/2) && strings.Contains(long, short) &&
			!policy.Match(regexpQuote(short)+`\d`, long) {
			r = max(r, 0.8)
		}
		best = max(best, r)
	}
	return best
}

func regexpQuote(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strings.ContainsRune(`\.+*?()|[]{}^$#`, r) || unicode.IsSpace(r) {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ratio: difflib.SequenceMatcher(None, a, b).ratio() (Ratcliff/Obershelp: 2·matches / total).
func ratio(a, b []rune) float64 {
	if len(a)+len(b) == 0 {
		return 1
	}
	var m func(a, b []rune) int
	m = func(a, b []rune) int {
		bi, bj, bk := 0, 0, 0
		for i := range a {
			for j := range b {
				k := 0
				for i+k < len(a) && j+k < len(b) && a[i+k] == b[j+k] {
					k++
				}
				if k > bk {
					bi, bj, bk = i, j, k
				}
			}
		}
		if bk == 0 {
			return 0
		}
		return bk + m(a[:bi], b[:bj]) + m(a[bi+bk:], b[bj+bk:])
	}
	return 2 * float64(m(a, b)) / float64(len(a)+len(b))
}

// AVCode: the 番号 in a file name or title, upper case with a dash (489155.com@DLDSS-537-U → DLDSS-537); "" = none.
func AVCode(name string) string {
	s := strings.ToUpper(policy.Replace(`^.*@`, name, ""))
	s = policy.Replace(`\b(?:1080P|720P|2160P|4K|FHD|HD|X26[45]|H26[45]|HEVC)\b`, s, " ")
	m := policy.Find(codeRx, s)
	if m == nil {
		return ""
	}
	n := m[2]
	for len(n) < 3 {
		n = "0" + n
	}
	return m[1] + "-" + n
}

// Magnet for an info hash, with sukebei's trackers.
func Magnet(h string) string {
	return "magnet:?xt=urn:btih:" + h + "&tr=udp%3A%2F%2Ftracker.opentrackr.org%3A1337%2Fannounce&tr=http%3A%2F%2Fsukebei.tracker.wf%3A8888%2Fannounce"
}

func isVideo(p string) bool {
	l := strings.ToLower(p)
	for _, e := range videoExt {
		if strings.HasSuffix(l, e) {
			return true
		}
	}
	return false
}
