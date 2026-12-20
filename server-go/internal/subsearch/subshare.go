package subsearch

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// sub_share (github.com/foxofice/sub_share), read straight from GitHub: the repo is laid out as
// subs_list/animation/<first-air year>/(<date>)<中文名>[续/2期…]/<version>/<group>/*.ass, so a work is found by
// name in its year folder (±1), and one group's files are matched to episodes. Anime only. GitHub allows 60
// anonymous API calls an hour: year folders and trees are kept for a day, so a search costs at most 4 calls the
// first time and none after. Port of plugin/prowlarr115/subs.py (find_work / plan / ep_of).

type ghEntry struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Sha  string `json:"sha"`
	Type string `json:"type"`
}

var ghHeaders = map[string]string{"accept": "application/vnd.github+json"}

func (c *Client) yearDirs(ctx context.Context, year int) ([]ghEntry, error) {
	v, err := c.remember(fmt.Sprintf("dirs:%d", year), 24*time.Hour, func() (any, error) {
		out := []ghEntry{}
		_, err := c.get(ctx, fmt.Sprintf("%s/contents/subs_list/animation/%d", c.GitHubAPI, year), ghHeaders, 30*time.Second, 16<<20, &out)
		var ue *httpx.UpstreamError
		if errors.As(err, &ue) && ue.Status == 404 {
			return []ghEntry{}, nil // no folder for that year
		}
		return out, ghErr(err)
	})
	if err != nil {
		return nil, err
	}
	return v.([]ghEntry), nil
}

type ghTree struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

func (c *Client) tree(ctx context.Context, sha string) ([]ghTree, error) {
	v, err := c.remember("tree:"+sha, 24*time.Hour, func() (any, error) {
		var out struct {
			Tree []ghTree `json:"tree"`
		}
		_, err := c.get(ctx, fmt.Sprintf("%s/git/trees/%s?recursive=1", c.GitHubAPI, sha), ghHeaders, 30*time.Second, 32<<20, &out)
		return out.Tree, ghErr(err)
	})
	if err != nil {
		return nil, err
	}
	return v.([]ghTree), nil
}

// ghErr names GitHub's anonymous rate limit (403 / 429) plainly.
func ghErr(err error) error {
	var ue *httpx.UpstreamError
	if errors.As(err, &ue) && (ue.Status == 403 || ue.Status == 429) {
		return &httpx.UpstreamError{Status: 502, Msg: "GitHub 本小时的匿名访问次数已用完（60 次），稍后再试"}
	}
	return err
}

// normName: NFKC, lower case, letters and digits only.
func normName(s string) string {
	s = strings.ToLower(norm.NFKC.String(s))
	var b strings.Builder
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var (
	datePrefix  = regexp.MustCompile(`^\([\d.]+\)`)
	seasonWords = map[int][]string{
		2: {"续", "2期", "第二季", "Ⅱ", "II", "2nd"}, 3: {"完", "3期", "第三季", "Ⅲ", "III", "3rd"},
		4: {"4期", "第四季", "Ⅳ"}, 5: {"5期", "第五季"},
	}
)

func hasAny(s string, words []string) bool {
	for _, w := range words {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

// findWork: the work's folder in <year>±1; for season > 1 the one marked 续 / 2期 / 第二季 wins, for season 1 a
// marked one loses.
func (c *Client) findWork(ctx context.Context, names []string, year, season int) (*ghEntry, error) {
	var keys []string
	for _, n := range names {
		if k := normName(n); len([]rune(k)) >= 2 {
			keys = append(keys, k)
		}
	}
	var best *ghEntry
	bestScore, failed := 0, 0
	var lastErr error
	for _, y := range []int{year, year - 1, year + 1} {
		dirs, err := c.yearDirs(ctx, y)
		if err != nil {
			failed++
			lastErr = err
			continue
		}
		for i := range dirs {
			d := dirs[i]
			if d.Type != "dir" {
				continue
			}
			name := datePrefix.ReplaceAllString(d.Name, "")
			n := normName(name)
			hit := 0
			for _, k := range keys {
				if (strings.Contains(n, k) || strings.Contains(k, n)) && len([]rune(k)) > hit {
					hit = len([]rune(k))
				}
			}
			if hit == 0 {
				continue
			}
			sc := hit
			if season > 1 && hasAny(name, seasonWords[season]) {
				sc += 5
			}
			if season == 1 {
				for _, ws := range seasonWords {
					if hasAny(name, ws) {
						sc -= 5
						break
					}
				}
			}
			if y == year {
				sc += 2
			}
			if best == nil || sc > bestScore {
				best, bestScore = &d, sc
			}
		}
	}
	// every year failing (rate limit, no answer) is an error, not "not found"
	if best == nil && failed == 3 {
		return nil, lastErr
	}
	return best, nil
}

var epRxs = []*regexp.Regexp{
	regexp.MustCompile(`[Ss]\d{1,2}[Ee](\d{1,3})`), regexp.MustCompile(`\[(\d{1,3})(?:v\d)?\]`),
	regexp.MustCompile(`\s-\s(\d{1,3})(?:v\d)?[\s.\[]`), regexp.MustCompile(`第\s*(\d{1,3})\s*[集话話]`),
	regexp.MustCompile(`[\s_.](\d{2})[\s_.\[]`), regexp.MustCompile(`\b(\d{2})\b`),
}

// epOf: the episode number in a subtitle file name, or -1.
func epOf(name string) int {
	for _, rx := range epRxs {
		if m := rx.FindStringSubmatch(name); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	return -1
}

var (
	simpPath = regexp.MustCompile(`sc|chs|简|gb|jpsc`)
	tradPath = regexp.MustCompile(`tc|cht|繁|big5`)
)

// plan picks one group folder (most of the wanted episodes, then 简体, then BD, then the shortest path) and
// returns {episode: repo path}.
func (c *Client) plan(ctx context.Context, work *ghEntry, want map[int]bool) (map[int]string, error) {
	tree, err := c.tree(ctx, work.Sha)
	if err != nil {
		return nil, err
	}
	type pick struct {
		rank int
		path string
	}
	groups := map[string]map[int]pick{}
	for _, e := range tree {
		low := strings.ToLower(e.Path)
		if e.Type != "blob" || !(strings.HasSuffix(low, ".ass") || strings.HasSuffix(low, ".ssa") || strings.HasSuffix(low, ".srt")) {
			continue
		}
		g, base := "", e.Path
		if i := strings.LastIndex(e.Path, "/"); i >= 0 {
			g, base = e.Path[:i], e.Path[i+1:]
		}
		ep := epOf(base)
		if ep < 0 {
			continue
		}
		rank := 0
		if simpPath.MatchString(low) {
			rank = 2
		} else if tradPath.MatchString(low) {
			rank = 1
		}
		cur := groups[g]
		if cur == nil {
			cur = map[int]pick{}
			groups[g] = cur
		}
		if p, ok := cur[ep]; !ok || rank > p.rank {
			cur[ep] = pick{rank, e.Path}
		}
	}
	if len(groups) == 0 {
		return map[int]string{}, nil
	}
	type gs struct {
		overlap, ranks int
		bd             bool
		g              string
	}
	better := func(a, b gs) bool {
		if a.overlap != b.overlap {
			return a.overlap > b.overlap
		}
		if a.ranks != b.ranks {
			return a.ranks > b.ranks
		}
		if a.bd != b.bd {
			return a.bd
		}
		if len(a.g) != len(b.g) {
			return len(a.g) < len(b.g)
		}
		return a.g < b.g
	}
	var top *gs
	for g, m := range groups {
		s := gs{g: g, bd: strings.Contains(strings.ToLower(g), "bd")}
		for ep, p := range m {
			if want == nil || want[ep] {
				s.overlap++
			}
			s.ranks += p.rank
		}
		if top == nil || better(s, *top) {
			t := s
			top = &t
		}
	}
	out := map[int]string{}
	for ep, p := range groups[top.g] {
		if want == nil || want[ep] {
			out[ep] = work.Path + "/" + p.path // tree paths are relative to the work folder
		}
	}
	return out, nil
}

// SubShareFor: the sub_share work folder for names / year / season and one group's file per wanted episode
// ({episode: Fetch source "sub_share:<path>"}); work "" = not found (the auto-subtitle step).
func (c *Client) SubShareFor(ctx context.Context, names []string, year, season int, eps []int) (string, map[int]string, error) {
	work, err := c.findWork(ctx, names, year, max(season, 1))
	if err != nil || work == nil {
		return "", nil, err
	}
	want := map[int]bool{}
	for _, e := range eps {
		want[e] = true
	}
	files, err := c.plan(ctx, work, want)
	if err != nil {
		return "", nil, err
	}
	out := map[int]string{}
	for ep, p := range files {
		out[ep] = "sub_share:" + p
	}
	return datePrefix.ReplaceAllString(work.Name, ""), out, nil
}

func (c *Client) subShare(ctx context.Context, q Query) ([]Result, error) {
	if q.Year == 0 || !q.Anime || len(q.Names) == 0 {
		return nil, nil
	}
	season := 1
	if q.Season != nil && *q.Season > 0 {
		season = *q.Season
	}
	work, err := c.findWork(ctx, q.Names, q.Year, season)
	if err != nil || work == nil {
		return nil, err
	}
	var want map[int]bool // nil = every episode
	if q.Episode != nil {
		want = map[int]bool{*q.Episode: true}
	}
	files, err := c.plan(ctx, work, want)
	if err != nil {
		return nil, err
	}
	name := datePrefix.ReplaceAllString(work.Name, "")
	eps := make([]int, 0, len(files))
	for ep := range files {
		eps = append(eps, ep)
	}
	sort.Ints(eps)
	out := make([]Result, 0, len(eps))
	for _, ep := range eps {
		p := files[ep]
		out = append(out, Result{Source: "sub_share:" + p, Provider: "sub_share", Name: fmt.Sprintf("%s 第 %d 集", name, ep),
			Lang: "简", Format: strings.ToLower(p[strings.LastIndex(p, ".")+1:])})
	}
	return out, nil
}
