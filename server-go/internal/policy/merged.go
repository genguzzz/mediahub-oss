package policy

import (
	"fmt"
	"sort"
	"strings"
)

// TMDb merges several cours into one season (药屋少女 S1 = 50 集, 文豪野犬 S1 = 60 集) while release groups publish
// 「第N季」 numbered from 01. When the wanted season has ≥ 30 episodes, a candidate's title season k is mapped to
// where it starts in that season: from in.SeasonStarts (TMDb air-date gaps, the most reliable), else from the
// candidates themselves (a 「S2 01-13(38-50)」 parsed as absolute numbers, or the size of the season k-1 packs).
// Port of the merged branch of the plugin's policy.pick.

type merged struct {
	in     PickInput
	starts map[int]int
	relMax map[int]int
	given  bool
}

func newMerged(cands []Cand, in PickInput) *merged {
	if in.Kind != "tv" || in.Season == 0 || in.SeasonCount[in.Season] < 30 {
		return nil
	}
	m := &merged{in: in, starts: map[int]int{}, relMax: map[int]int{}}
	for _, c := range cands {
		ss := TitleSeasons(c.Title)
		if len(ss) == 0 {
			ss = []int{1}
		}
		if len(ss) != 1 || len(c.Episodes) == 0 {
			continue
		}
		k := ss[0]
		if _, ok := m.starts[k]; k > 1 && minOf(c.Episodes) > 30 && !ok {
			m.starts[k] = minOf(c.Episodes)
		} else if maxOf(c.Episodes) <= 30 && len(c.Episodes) >= 6 {
			m.relMax[k] = max(m.relMax[k], maxOf(c.Episodes))
		}
	}
	if len(in.SeasonStarts) > 0 {
		m.given = true
		m.starts = map[int]int{}
		for k, v := range in.SeasonStarts {
			m.starts[k] = v
		}
	}
	if _, ok := m.starts[1]; !ok {
		m.starts[1] = 1
	}
	for k := 2; k < 10; k++ {
		_, have := m.starts[k]
		prev, ok := m.starts[k-1]
		if !have && ok && m.relMax[k-1] > 0 {
			m.starts[k] = prev + m.relMax[k-1]
		}
	}
	return m
}

// span: the episodes of the group's season k inside the merged season ([a, b)), ok=false when unknown.
func (m *merged) span(k int) (int, int, bool) {
	a, ok := m.starts[k]
	if !ok {
		return 0, 0, false
	}
	last := a + m.relMax[k]
	if m.given {
		last = m.in.SeasonCount[m.in.Season] + 1
	}
	end := last
	if nx, ok := m.starts[k+1]; ok {
		end = nx
	}
	if end <= a {
		return 0, 0, false
	}
	return a, end, true
}

// adjust → (candidate, keep, handled): handled=false lets the ordinary season checks run.
func (m *merged) adjust(c Cand) (Cand, bool, bool) {
	ss := TitleSeasons(c.Title)
	eps := c.Episodes
	if len(ss) == 0 && len(eps) == 0 {
		ss = []int{1}
	}
	if len(ss) > 0 && !(len(ss) == 1 && ss[0] == 1) && len(eps) > 0 && len(eps) < 6 {
		return c, false, true // single episodes of 「第N季」: too risky to map (a spin-off 「汪！2」 mixes in)
	}
	if len(ss) > 0 && (len(eps) == 0 || maxOf(eps) <= 30) {
		var all []int
		for _, k := range ss {
			a, b, ok := m.span(k)
			if !ok {
				return c, false, true // where these seasons sit in the merged season is unknown: skip
			}
			for e := a; e < b; e++ {
				all = append(all, e)
			}
		}
		off := m.starts[ss[0]] - 1
		if len(eps) > 0 && len(ss) == 1 {
			ne := make([]int, len(eps))
			for i, e := range eps {
				ne[i] = e + off
			}
			c.Episodes = ne
		} else {
			c.Episodes = all
		}
		c.EpOffset = 0
		if len(ss) == 1 {
			c.EpOffset = off
		} else {
			if off != 0 {
				return c, false, true // a multi-season pack not starting at season 1: numbers cannot be unified
			}
			c.SeasonStarts = map[int]int{}
			for _, k := range ss {
				c.SeasonStarts[k] = m.starts[k]
			}
		}
		parts := make([]string, len(ss))
		for i, k := range ss {
			parts[i] = fmt.Sprint(k)
		}
		c.Bonus, c.BonusWhy = 0, fmt.Sprintf("合并季：第%s季 → %d-%d", strings.Join(parts, "+"), c.Episodes[0], c.Episodes[len(c.Episodes)-1])
		return c, true, true
	}
	if len(eps) > 0 && minOf(eps) > 30 {
		c.Bonus, c.BonusWhy, c.EpOffset = 0, "绝对集号", 0
		if len(ss) > 0 {
			if st, ok := m.starts[ss[0]]; ok {
				c.EpOffset = st - 1
			}
		}
		return c, true, true
	}
	return c, false, false
}

// dropSiblings removes candidates naming another work of the same name (狼与香辛料 2008 vs 2024 「行商邂逅贤狼」):
// a sibling's name minus the parts it shares with ours must be ≥ 4 characters to count.
func dropSiblings(cands []Cand, ours, siblings []string) []Cand {
	if len(siblings) == 0 {
		return cands
	}
	var own []string
	for _, n := range ours {
		if k := Norm(n); len([]rune(k)) >= 2 {
			own = append(own, k)
		}
	}
	sort.Slice(own, func(a, b int) bool { return len(own[a]) > len(own[b]) })
	var sibs []string
	for _, n := range siblings {
		k := Norm(n)
		for _, o := range own {
			k = strings.ReplaceAll(k, o, "")
		}
		if len([]rune(k)) >= 4 {
			sibs = append(sibs, k)
		}
	}
	if len(sibs) == 0 {
		return cands
	}
	out := cands[:0:0]
	for _, c := range cands {
		t := Norm(c.Title)
		hit := false
		for _, k := range sibs {
			if strings.Contains(t, k) {
				hit = true
			}
		}
		if !hit {
			out = append(out, c)
		}
	}
	return out
}
