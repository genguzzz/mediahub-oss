package search

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// MoviePilot's season match: a release naming no season is season 1 (杀手旅店 S2 was offered the season-1
// 「[01-13 合集]」 and showed 「库里已有 12 集」).
func TestSeasonFits(t *testing.T) {
	for _, c := range []struct {
		title  string
		season int
		want   bool
	}{
		{"[LoliHouse] 杀手旅店 / HOTEL INHUMANS [01-13 合集][WebRip 1080p HEVC-10bit AAC][简繁内封字幕][Fin]", 2, false},
		{"[LoliHouse] 杀手旅店 / HOTEL INHUMANS [01-13 合集][WebRip 1080p HEVC-10bit AAC][简繁内封字幕][Fin]", 1, true},
		{"[SubsPlease] Hotel Inhumans (01-13) (1080p) [Batch]", 2, false},
		{"[Erai-raws] Hotel Inhumans Season 2 - 12 [1080p CR WEBRip HEVC AAC][MultiSub]", 2, true},
		{"[Erai-raws] HOTEL INHUMANS S02E10 [1080p CR WEBRip HEVC AAC][MultiSub]", 2, true},
		{"[Erai-raws] HOTEL INHUMANS S02E10 [1080p CR WEBRip HEVC AAC][MultiSub]", 1, false},
		{"Show S01-S02 1080p BluRay", 2, true},
		{"[Sub] 上低音号2 第05话 [1080p]", 2, true},
	} {
		if got := seasonFits(c.title, c.season, []string{"上低音号"}); got != c.want {
			t.Errorf("seasonFits(%q, %d) = %v", c.title, c.season, got)
		}
	}
}

// An absolute episode number of season 2 (LoliHouse numbers on from season 1) becomes this season's.
func TestRelabelAbs(t *testing.T) {
	counts := map[int]int{1: 13, 2: 13}
	got := relabelAbs("[LoliHouse] 杀手旅店 / HOTEL INHUMANS - 24 [WebRip 1080p HEVC-10bit AAC][简繁内封字幕]", 2, counts)
	if got != "[LoliHouse] 杀手旅店 / HOTEL INHUMANS - 11 [WebRip 1080p HEVC-10bit AAC][简繁内封字幕] S02" {
		t.Fatalf("relabel: %q", got)
	}
	for _, keep := range []string{
		"[LoliHouse] 杀手旅店 / HOTEL INHUMANS - 07 [WebRip 1080p]", // within the season: not absolute
		"[X] Hotel Inhumans S01E24 [1080p]",                     // names another season
		"[X] Hotel Inhumans - 40 [1080p]",                       // past this season too
	} {
		if got := relabelAbs(keep, 2, counts); got != keep {
			t.Errorf("relabelled %q → %q", keep, got)
		}
	}
	if got := relabelAbs("[X] Show - 24 [1080p]", 1, counts); got != "[X] Show - 24 [1080p]" {
		t.Errorf("season 1 relabelled: %q", got)
	}
}

// A season-2 smart search keeps the season's releases (absolute numbers rewritten) and drops the season-1 pack.
func TestSmartSearchSeason2DropsSeason1Pack(t *testing.T) {
	w := testfake.New()
	defer w.Close()
	w.AddTV(702, "Hotel Show", "Hotel Show", time.Now().AddDate(0, 0, -200).Format("2006-01-02"), map[int]int{1: 13, 2: 13})
	w.AddRelease(testfake.Release{Title: "[LoliHouse] Hotel Show [01-13 合集][WebRip 1080p HEVC-10bit AAC][简繁内封字幕][Fin]", Hash: strings.Repeat("a", 40), Size: 8e9})
	w.AddRelease(testfake.Release{Title: "[Erai-raws] Hotel Show Season 2 - 12 [1080p CR WEBRip HEVC AAC][MultiSub]", Hash: strings.Repeat("b", 40), Size: 1e9})
	w.AddRelease(testfake.Release{Title: "[LoliHouse] Hotel Show - 24 [WebRip 1080p HEVC-10bit AAC][简繁内封字幕]", Hash: strings.Repeat("c", 40), Size: 7e8})
	e := New(Deps{Prowlarr: &indexer.Prowlarr{URL: w.Prowlarr.URL, Key: "key"}, TMDb: tmdb.New(w.TMDb.URL, "k", "zh-CN"), Policy: policy.Default})
	two := 2
	jid, _, err := e.Start(Params{Mode: "smart", TmdbID: 702, Type: "tv", Season: &two})
	if err != nil {
		t.Fatal(err)
	}
	e.Collect(context.Background(), jid, 30*time.Second, true)
	items, _, _ := e.Results(jid)
	var titles []string
	for _, it := range items {
		titles = append(titles, it.Title)
		if strings.Contains(it.Title, "合集") {
			t.Fatalf("season-1 pack offered for season 2: %v", titles)
		}
	}
	if len(items) != 2 {
		t.Fatalf("items %v", titles)
	}
	for _, it := range items {
		if strings.Contains(it.Title, "LoliHouse") && (len(it.Episodes) != 1 || it.Episodes[0] != 11 || !strings.HasSuffix(it.Title, " S02")) {
			t.Fatalf("absolute episode not rewritten: %q %v", it.Title, it.Episodes)
		}
	}
	// a reused finished job reports how long the search took, not its age
	j := e.get(jid)
	j.mu.Lock()
	j.spent, j.t0 = 1500*time.Millisecond, time.Now().Add(-time.Hour)
	el := j.elapsed()
	j.mu.Unlock()
	if el != 1.5 {
		t.Fatalf("elapsed %v", el)
	}
}

// An animated series is searched on the anime direct sources only, never through Prowlarr (hub plan.direct).
func TestAnimeSearchSkipsProwlarr(t *testing.T) {
	w := testfake.New()
	defer w.Close()
	w.AddTV(703, "Anime Show", "アニメ", time.Now().AddDate(0, 0, -30).Format("2006-01-02"), map[int]int{1: 12}, 16)
	e := New(Deps{Prowlarr: &indexer.Prowlarr{URL: w.Prowlarr.URL, Key: "key"}, TMDb: tmdb.New(w.TMDb.URL, "k", "zh-CN"), Policy: policy.Default})
	j := &Job{kind: "tv", tmdbid: 703}
	if err := e.setup(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	if len(j.pairs) != 1 || j.pairs[0].Kind != "anime" {
		t.Fatalf("pairs %+v", j.pairs)
	}
	m := &tmdb.Media{Genres: []tmdb.Genre{{ID: 16}}}
	if animeDirect("movie", m) {
		t.Fatal("an animated movie goes through Prowlarr like the plugin's")
	}
}
