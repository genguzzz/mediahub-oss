package pipeline

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/notify"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// anime with one merged TMDb season of 60 episodes (four release-group seasons of 12 + one of 12).
func mergedShow() *tmdb.Media {
	return &tmdb.Media{Type: "电视剧", TmdbID: 77, Title: "Merged Dogs", Year: "2016", Genres: []tmdb.Genre{{ID: 16}},
		Seasons: []tmdb.Season{{SeasonNumber: 1, EpisodeCount: 60, AirDate: "2016-04-07"}}}
}

// two plain seasons of 12.
func twoSeasons() *tmdb.Media {
	return &tmdb.Media{Type: "电视剧", TmdbID: 88, Title: "Blue Box", Year: "2024", Genres: []tmdb.Genre{{ID: 16}},
		Seasons: []tmdb.Season{{SeasonNumber: 1, EpisodeCount: 12, AirDate: "2024-10-03"}, {SeasonNumber: 2, EpisodeCount: 12, AirDate: "2026-01-08"}}}
}

func vid(n int) []byte { return []byte(strings.Repeat("v", n)) }

func strmOf(t *testing.T, w *testfake.World, stub string) string {
	t.Helper()
	b, ok := w.File(stub)
	if !ok {
		t.Fatalf("no %s; library: %v", stub, w.List("/library"))
	}
	return string(b)
}

// A release group's 「S3」 inside TMDb's merged season: the folder is the merged season, ep_offset makes E01 → E25.
func TestMergedSeasonOffset(t *testing.T) {
	p, w := newFlow(t)
	ctx := context.Background()
	three := 3
	h, dir, err := p.SubmitFor(ctx, mergedShow(), &three, "magnet:?xt=urn:btih:"+hashA, "[Grp] Merged Dogs S3 [01-12]",
		Meta{"merged_season": 1, "ep_offset": 24, "ep_max": 36})
	if err != nil {
		t.Fatal(err)
	}
	if dir != "/115/Emby/动漫/Merged Dogs (2016) [tmdbid=77]/Season 1" {
		t.Fatalf("dir %s", dir)
	}
	files := map[string][]byte{}
	for _, n := range []string{"01", "02", "12"} {
		files["[Grp] Merged Dogs S3 - "+n+" [1080p].mkv"] = vid(4096)
	}
	w.Finish115(hashA, "[Grp] Merged Dogs S3 [01-12]", files)
	p.Run(ctx)
	if got := p.Get(h); got.Status != "done" {
		t.Fatalf("status %s (%s)", got.Status, got.FailReason)
	}
	base := "/library/动漫/Merged Dogs (2016) [tmdbid=77]/Season 1/Merged Dogs "
	for _, e := range []string{"S01E25", "S01E26", "S01E36"} {
		if !strings.Contains(strmOf(t, w, base+e+".strm"), "S3%20-%20") && !strings.Contains(strmOf(t, w, base+e+".strm"), "S3 - ") {
			t.Fatalf("%s points elsewhere", e)
		}
	}
	if _, ok := w.File(base + "S01E01.strm"); ok {
		t.Fatal("E01 written: offset not applied")
	}
}

// A pack in the publisher's own absolute numbers ([26]-[37] where TMDb's cour starts at 25) shifts to off0+1; a
// single episode above the offset is already in TMDb numbering and keeps its number.
func TestEpOffsetShiftOnlyForPacks(t *testing.T) {
	for _, c := range []struct {
		files []string
		want  []string
	}{
		{[]string{"Merged Dogs - 26.mkv", "Merged Dogs - 27.mkv", "Merged Dogs - 37.mkv"}, []string{"S01E25", "S01E26", "S01E36"}},
		{[]string{"Merged Dogs - 27.mkv"}, []string{"S01E27"}},
	} {
		p, w := newFlow(t)
		ctx := context.Background()
		one := 1
		h, _, err := p.SubmitFor(ctx, mergedShow(), &one, "magnet:?xt=urn:btih:"+hashA, "Merged Dogs", Meta{"ep_offset": 24})
		if err != nil {
			t.Fatal(err)
		}
		files := map[string][]byte{}
		for _, f := range c.files {
			files[f] = vid(4096)
		}
		w.Finish115(hashA, "Merged Dogs", files)
		p.Run(ctx)
		if got := p.Get(h); got.Status != "done" {
			t.Fatalf("status %s (%s)", got.Status, got.FailReason)
		}
		for _, e := range c.want {
			strmOf(t, w, "/library/动漫/Merged Dogs (2016) [tmdbid=77]/Season 1/Merged Dogs "+e+".strm")
		}
	}
}

// A multi-season pack into a merged season: season_starts by the file's subfolder (S2 episode 1 → 13).
func TestMergedSeasonStarts(t *testing.T) {
	p, w := newFlow(t)
	ctx := context.Background()
	one := 1
	h, _, err := p.SubmitFor(ctx, mergedShow(), &one, "magnet:?xt=urn:btih:"+hashA, "Merged Dogs S1+S2 BD",
		Meta{"merged_season": 1, "season_starts": map[string]any{"1": 1.0, "2": 13.0}})
	if err != nil {
		t.Fatal(err)
	}
	w.Finish115(hashA, "Merged Dogs S1+S2 BD", map[string][]byte{
		"Season 1/Merged Dogs - 01.mkv": vid(4096), "Season 1/Merged Dogs - 12.mkv": vid(4096),
		"Season 2/Merged Dogs - 01.mkv": vid(4096), "Season 2/Merged Dogs - 03.mkv": vid(4096)})
	p.Run(ctx)
	if got := p.Get(h); got.Status != "done" {
		t.Fatalf("status %s (%s)", got.Status, got.FailReason)
	}
	base := "/library/动漫/Merged Dogs (2016) [tmdbid=77]/Season 1/Merged Dogs "
	for e, src := range map[string]string{"S01E01": "Season%201/", "S01E12": "Season%201/", "S01E13": "Season%202/", "S01E15": "Season%202/"} {
		if s := strmOf(t, w, base+e+".strm"); !strings.Contains(s, src) && !strings.Contains(s, strings.ReplaceAll(src, "%20", " ")) {
			t.Fatalf("%s → %s", e, s)
		}
	}
}

// Season 2 releases numbered absolutely (「Blue Box - 14」 = S2E02): abs_offset from the plan converts them.
func TestAbsoluteNumbersOfLaterSeason(t *testing.T) {
	p, w := newFlow(t)
	ctx := context.Background()
	two := 2
	dir, meta := p.Plan(ctx, twoSeasons(), &two)
	if !strings.HasSuffix(dir, "/Season 2") || meta.IntOr("abs_offset", 0) != 12 || meta.IntOr("ep_count", 0) != 12 || meta.Str("season_year") != "2026" {
		t.Fatalf("plan %s %v", dir, meta)
	}
	h, _, err := p.SubmitFor(ctx, twoSeasons(), &two, "magnet:?xt=urn:btih:"+hashA, "[Grp] Blue Box - 14", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Finish115(hashA, "[Grp] Blue Box - 14 [1080p].mkv", nil)
	w.Put(dir+"/[Grp] Blue Box - 14 [1080p].mkv", vid(4096))
	p.Run(ctx)
	if got := p.Get(h); got.Status != "done" {
		t.Fatalf("status %s (%s)", got.Status, got.FailReason)
	}
	strmOf(t, w, "/library/动漫/Blue Box (2024) [tmdbid=88]/Season 2/Blue Box S02E02.strm")
}

// A stored override (the plugin's /override) moves a work's season into another TMDb season with an offset, and
// merge_into puts it into another work's folder.
func TestOverrides(t *testing.T) {
	p, _ := newFlow(t)
	ctx := context.Background()
	one := 1
	if err := p.SetOverride(88, &one, Meta{"merged_season": 2, "ep_offset": 40}); err != nil {
		t.Fatal(err)
	}
	dir, meta := p.Plan(ctx, twoSeasons(), &one)
	if !strings.HasSuffix(dir, "/Season 2") || meta.IntOr("ep_offset", 0) != 40 || meta.IntOr("merged_season", 0) != 2 {
		t.Fatalf("override not applied: %s %v", dir, meta)
	}
	if err := p.SetOverride(88, &one, Meta{"merge_into": "动漫/Older Work (2010) [tmdbid=5]", "merged_season": 2}); err != nil {
		t.Fatal(err)
	}
	dir, _ = p.Plan(ctx, twoSeasons(), &one)
	if dir != "/115/Emby/动漫/Older Work (2010) [tmdbid=5]/Season 2" {
		t.Fatalf("merge_into: %s", dir)
	}
	if len(p.SortedOverrides()) != 1 {
		t.Fatalf("overrides %v", p.SortedOverrides())
	}
	if err := p.SetOverride(88, &one, nil); err != nil || len(p.SortedOverrides()) != 0 {
		t.Fatalf("delete: %v %v", err, p.SortedOverrides())
	}
	// a season TMDb has as its own merged one: 「S3」 of a 60-episode season lands in that season
	three := 3
	if dir, _ := p.Plan(ctx, mergedShow(), &three); !strings.HasSuffix(dir, "/Season 1") {
		t.Fatalf("merged default: %s", dir)
	}
}

// SetTaskMeta (the plugin's /task_meta): keys set, null deletes, the round does not overwrite it.
func TestSetTaskMeta(t *testing.T) {
	p, _ := newFlow(t)
	ctx := context.Background()
	one := 1
	h, _, err := p.SubmitFor(ctx, show(), &one, "magnet:?xt=urn:btih:"+hashA, "Fake.Show.S01", Meta{"ep_max": 8})
	if err != nil {
		t.Fatal(err)
	}
	m, ok := p.SetTaskMeta(h, map[string]any{"ep_offset": 12.0, "ep_max": nil})
	if !ok || m.IntOr("ep_offset", 0) != 12 || m["ep_max"] != nil {
		t.Fatalf("meta %v", m)
	}
	if got := p.Get(h); got.Meta.IntOr("ep_offset", 0) != 12 || got.APITS == 0 {
		t.Fatalf("stored %v", got.Meta)
	}
	if _, ok := p.SetTaskMeta(strings.Repeat("f", 40), map[string]any{"x": 1}); ok {
		t.Fatal("unknown task changed")
	}
}

// Notifications go to the Telegram channel: buffer switch, strm written (📦), and the strm hook runs.
func TestNotificationsAndStrmHook(t *testing.T) {
	p, w := newFlow(t)
	n := notify.New(testfake.TelegramToken, "-1001", "")
	n.SetAPI(w.Telegram.URL)
	p.SetNotifier(n)
	var hooked []string
	p.OnStrm(func(h string, t *Task, made []string) { hooked = append(hooked, made...) })
	ctx := context.Background()
	one := 1
	h, _, err := p.SubmitFor(ctx, show(), &one, "magnet:?xt=urn:btih:"+hashA, "Fake.Show.S01E01", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Offline[hashA].Status = -1
	p.Run(ctx) // → NAS buffer, notified
	w.FinishQB(hashA, "Fake.Show.S01E01", map[string][]byte{"Fake.Show.S01E01.mkv": vid(9000)})
	p.Run(ctx)
	p.Run(ctx)
	if got := p.Get(h); got.Status != "done" {
		t.Fatalf("status %s", got.Status)
	}
	if len(hooked) != 1 || !strings.HasSuffix(hooked[0], "Fake Show S01E01.strm") {
		t.Fatalf("strm hook %v", hooked)
	}
	deadline := time.Now().Add(3 * time.Second)
	for len(w.Messages()) < 3 && time.Now().Before(deadline) { // 开始下载, NAS 缓冲, 入库
		time.Sleep(20 * time.Millisecond)
	}
	msgs := strings.Join(w.Messages(), "\n---\n")
	if !strings.Contains(msgs, "⚠️ Fake Show (2025) 第1季\n115 离线失败，改用 NAS 缓冲下载") || !strings.Contains(msgs, "📦 Fake Show (2025) 第1季\nNAS 缓冲上传完成，入库 1 个文件") {
		t.Fatalf("messages:\n%s", msgs)
	}
	if w.Sent[0].Chat != "-1001" {
		t.Fatalf("chat %q", w.Sent[0].Chat)
	}
}
