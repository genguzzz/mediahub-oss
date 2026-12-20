package policy

import (
	"strings"
	"testing"
)

func seq(a, b int) []int {
	var out []int
	for e := a; e <= b; e++ {
		out = append(out, e)
	}
	return out
}

// TMDb season 1 has 60 episodes; release groups publish S1..S5 of 12. With the cour starts from TMDb air dates,
// an 「S3 01-12」 pack is episodes 25-36 with ep_offset 24 and covers what is wanted there.
func TestPickMergedSeasonWithStarts(t *testing.T) {
	cands := []Cand{
		{Idx: 0, Title: "[Grp] Bungou Dogs S3 [01-12][1080p HEVC]", Size: 12e9, Seeders: 30, Episodes: seq(1, 12)},
		{Idx: 1, Title: "[Grp] Bungou Dogs S4 - 05 [1080p]", Size: 1e9, Seeders: 30, Episodes: []int{5}},
	}
	in := PickInput{Kind: "tv", Season: 1, SeasonCount: map[int]int{1: 60}, WantEps: seq(25, 36), EpMinutes: 24,
		SeasonStarts: map[int]int{1: 1, 2: 13, 3: 25, 4: 37, 5: 49}, Names: []string{"Bungou Dogs"}}
	res := Pick(cands, Default(), in)
	if len(res.Chosen) != 1 || res.Chosen[0].Idx != 0 {
		t.Fatalf("chosen %+v ranked %+v", res.Chosen, res.Ranked)
	}
	c := res.Chosen[0]
	if c.EpOffset != 24 || c.Episodes[0] != 25 || c.Episodes[len(c.Episodes)-1] != 36 || !strings.Contains(c.BonusWhy, "合并季：第3季 → 25-36") {
		t.Fatalf("mapping %+v", c)
	}
	for _, r := range res.Ranked {
		if r.Idx == 1 {
			t.Fatal("a single episode of 「S4」 must not be mapped")
		}
	}
}

// Without TMDb starts they are inferred from the candidates: S1 pack of 12 → S2 starts at 13. A multi-season pack
// from season 1 carries season_starts.
func TestPickMergedSeasonInferred(t *testing.T) {
	cands := []Cand{
		{Idx: 0, Title: "[Grp] Show S1 [01-12][1080p]", Size: 10e9, Seeders: 10, Episodes: seq(1, 12)},
		{Idx: 1, Title: "[Grp] Show S2 [01-12][1080p HEVC]", Size: 10e9, Seeders: 40, Episodes: seq(1, 12)},
		{Idx: 2, Title: "[Grp] Show S1+S2 [1080p HEVC]", Size: 20e9, Seeders: 40},
	}
	in := PickInput{Kind: "tv", Season: 1, SeasonCount: map[int]int{1: 36}, WantEps: seq(13, 24), EpMinutes: 24, Names: []string{"Show"}}
	m := newMerged(cands, in)
	if m.starts[2] != 13 {
		t.Fatalf("starts %v", m.starts)
	}
	c, keep, done := m.adjust(cands[1])
	if !keep || !done || c.EpOffset != 12 || c.Episodes[0] != 13 {
		t.Fatalf("S2: %+v", c)
	}
	c, keep, _ = m.adjust(cands[2])
	if !keep || c.SeasonStarts[2] != 13 || c.Episodes[0] != 1 || c.Episodes[len(c.Episodes)-1] != 24 {
		t.Fatalf("S1+S2: %+v", c)
	}
}

// Sibling works and other years are dropped; seasons of this run in a pack are not marked down.
func TestPickSiblingsYearAndWantSeasons(t *testing.T) {
	cands := []Cand{
		{Idx: 0, Title: "Spice and Wolf Merchant Meets the Wise Wolf - 03 [1080p]", Size: 1.4e9, Seeders: 50, Episodes: []int{3}},
		{Idx: 1, Title: "Spice and Wolf (2024) - 03 [1080p]", Size: 1.4e9, Seeders: 50, Episodes: []int{3}},
		{Idx: 2, Title: "Spice and Wolf (2008) - 03 [1080p]", Size: 1.4e9, Seeders: 50, Episodes: []int{3}},
	}
	in := PickInput{Kind: "tv", Season: 1, SeasonCount: map[int]int{1: 13}, WantEps: []int{3}, EpMinutes: 24, SeasonYear: 2008,
		Names: []string{"Spice and Wolf"}, Siblings: []string{"Spice and Wolf: Merchant Meets the Wise Wolf"}}
	res := Pick(cands, Default(), in)
	if len(res.Ranked) != 1 || res.Ranked[0].Idx != 2 {
		t.Fatalf("ranked %+v", res.Ranked)
	}
	pack := []Cand{{Idx: 0, Title: "Show S01-S02 [1080p HEVC]", Size: 30e9, Seeders: 50}}
	a := Pick(pack, Default(), PickInput{Kind: "tv", Season: 1, SeasonCount: map[int]int{1: 12, 2: 12}, WantEps: seq(1, 12), Names: []string{"Show"}})
	b := Pick(pack, Default(), PickInput{Kind: "tv", Season: 1, SeasonCount: map[int]int{1: 12, 2: 12}, WantEps: seq(1, 12), Names: []string{"Show"}, WantSeasons: []int{1, 2}})
	if len(a.Ranked) != 1 || len(b.Ranked) != 1 || b.Ranked[0].Score <= a.Ranked[0].Score {
		t.Fatalf("want_seasons: %v vs %v", a.Ranked, b.Ranked)
	}
}
