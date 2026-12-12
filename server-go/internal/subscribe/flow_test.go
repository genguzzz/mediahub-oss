package subscribe

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/search"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// newManager: subscriptions wired to the fakes — TMDb, Prowlarr, 115, OpenList, Bangumi. No MoviePilot.
func newManager(t *testing.T, auto AutoConfig) (*Manager, *testfake.World) {
	t.Helper()
	w := testfake.New()
	t.Cleanup(w.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{MediaRoot: "/115/Emby", LibOLRoot: "/library", EmbyLibRoot: "/media/library", BufferOL: w.BufferOL}
	c115 := clients.NewCloud115("UID=1_A1_2", "")
	c115.SetHTTPClient(w.Client115())
	pipe := pipeline.New(pipeline.Deps{Cfg: cfg, St: st, Emby: emby.New("", "", "", "", cfg.EmbyLibRoot),
		OL: clients.NewOpenList(w.OpenList.URL, "admin", "pass", "http://openlist.public"), C115: c115, QB: clients.NewQBit("", "", ""), Policy: policy.Default})
	prow := &indexer.Prowlarr{URL: w.Prowlarr.URL, Key: "key"}
	tm := tmdb.New(w.TMDb.URL, "k", "zh-CN")
	eng := search.New(search.Deps{Prowlarr: prow, TMDb: tm, Policy: policy.Default})
	resolve := func(ctx context.Context, title, year, kind string) (*tmdb.Media, error) {
		list, err := tm.SearchKind(ctx, title, kind, "")
		if err != nil || len(list) == 0 {
			return nil, err
		}
		return &list[0], nil
	}
	BangumiCalendarURL = w.Bangumi.URL + "/calendar"
	m := New(Deps{St: st, TMDb: tm, Search: eng, Pipe: pipe, Resolve: resolve, Auto: auto,
		Feed: func(ctx context.Context) ([]indexer.Row, []string) { return indexer.Latest(ctx, prow, false) }})
	return m, w
}

func day(off int) string { return time.Now().AddDate(0, 0, off).Format("2006-01-02") }

func hashOf(n byte) string { return strings.Repeat(string("0123456789abcdef"[n%16]), 40) }

// A subscription check: aired episodes not in the library → smart search through Prowlarr → policy pick →
// 115 offline into the work's folder; the episodes are noted and the task carries the subscription.
func TestSubscriptionSearchSubmitsTo115(t *testing.T) {
	m, w := newManager(t, AutoConfig{})
	ctx := context.Background()
	w.AddTV(501, "Fake Show", "Fake Show", day(-120), map[int]int{1: 4})
	w.AddRelease(testfake.Release{Title: "Fake.Show.S01.1080p.WEB-DL.H264-GRP", Hash: hashOf(1), Size: 6e9})
	w.AddRelease(testfake.Release{Title: "Other.Thing.S01E01.1080p.WEB-DL.H264-GRP", Hash: hashOf(2), Size: 1.5e9})
	one := 1
	out, err := m.create(ctx, 501, "tv", "Fake Show", "", &one, 1, "app", false)
	if err != nil {
		t.Fatal(err)
	}
	id := out["id"].(int)
	n, err := m.SearchNow(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("submitted %d, prowlarr queries %v", n, w.ProwlarrQueries())
	}
	ot := w.OfflineTask(hashOf(1))
	if ot == nil || ot.Dir != "/115/Emby/剧集/Fake Show ("+day(-120)[:4]+") [tmdbid=501]/Season 1" {
		t.Fatalf("115 task %+v", ot)
	}
	if w.OfflineTask(hashOf(2)) != nil {
		t.Fatal("submitted a release of another work")
	}
	s := m.Get(id)
	if len(s.Note) != 4 || s.Lack == nil || *s.Lack != 0 || s.LastSearch == "" {
		t.Fatalf("subscription after search: %+v", s)
	}
	task := m.d.Pipe.Get(hashOf(1))
	if sid, _ := task.Meta.Int("sub_id"); sid != id {
		t.Fatalf("task meta %v", task.Meta)
	}
	// nothing more wanted: a second check submits nothing
	if n, _ := m.SearchNow(ctx, id); n != 0 {
		t.Fatalf("second search submitted %d", n)
	}
}

// The RSS check: a new release naming a running subscription triggers its search; seen releases do not again.
func TestRSSMatchesSubscription(t *testing.T) {
	m, w := newManager(t, AutoConfig{})
	ctx := context.Background()
	w.AddTV(502, "Rss Show", "Rss Show", day(-60), map[int]int{1: 8})
	one := 1
	out, _ := m.create(ctx, 502, "tv", "Rss Show", "", &one, 1, "app", false)
	id := out["id"].(int)
	w.AddRelease(testfake.Release{Title: "Unrelated.S01E01.1080p.WEB-DL.H264-X", Hash: hashOf(3), Size: 1e9})
	w.AddRelease(testfake.Release{Title: "Rss.Show.S01E05.1080p.WEB-DL.H264-GRP", Hash: hashOf(4), Size: 1.5e9})
	r := m.RSSOnce(ctx)
	if r.Releases != 2 || r.New != 2 || len(r.Matched) != 1 || r.Matched[0]["id"] != id {
		t.Fatalf("rss result %+v", r)
	}
	if r.Matched[0]["searched"] != true {
		t.Fatalf("not searched: %+v", r.Matched[0])
	}
	if w.OfflineTask(hashOf(4)) == nil {
		t.Fatal("matched release was not submitted")
	}
	if !contains(m.Get(id).Note, 5) {
		t.Fatalf("note %v", m.Get(id).Note)
	}
	r = m.RSSOnce(ctx)
	if r.New != 0 || len(r.Matched) != 0 {
		t.Fatalf("second check %+v", r)
	}
}

func TestRSSMatchRules(t *testing.T) {
	m := &Manager{}
	two := 2
	s := &Sub{Type: "tv", Season: &two, Start: 1, Note: []int{1, 2}}
	names := []string{normName("Some Show")}
	try := func(title string) bool {
		return m.rssMatch(s, names, normName(title), indexer.ParseTitle(title), title)
	}
	if !try("Some.Show.S02E03.1080p") {
		t.Error("wanted episode not matched")
	}
	if try("Some.Show.S02E02.1080p") {
		t.Error("an episode already submitted matched")
	}
	if try("Some.Show.S01E03.1080p") {
		t.Error("another season matched")
	}
	if try("Other.Show.S02E03.1080p") {
		t.Error("another work matched")
	}
	mv := &Sub{Type: "movie", Year: "2024"}
	if m.rssMatch(mv, names, normName("Some.Show.1999.1080p"), indexer.Meta{}, "Some.Show.1999.1080p") {
		t.Error("a movie of another year matched")
	}
	if usableName("abc") || !usableName("abcd") || !usableName("进击") {
		t.Error("usableName")
	}
}

// The auto-subscribe helper: this season's Bangumi entries → TMDb season + start; the guards run before adding.
func TestAutoSubscribe(t *testing.T) {
	m, w := newManager(t, AutoConfig{Source: "bangumi", MaxTotal: 100, Block: []string{"屏蔽"}})
	ctx := context.Background()
	// a new show (season 2 started 10 days ago)
	w.AddTV(601, "新番一", "Shin One", day(-400), map[int]int{1: 12})
	w.TV[601]["seasons"] = append(w.TV[601]["seasons"].([]map[string]any), map[string]any{"season_number": 2, "episode_count": 12, "air_date": day(-10)})
	w.Episodes["601:2"] = []map[string]any{{"episode_number": 1, "air_date": day(-10)}, {"episode_number": 2, "air_date": day(-3)}}
	// a later cour merged into one TMDb season: the subscription starts at the cour's first episode
	w.AddTV(602, "合并季", "Gappei", day(-150), map[int]int{1: 24})
	// a long runner
	w.AddTV(603, "长篇", "Chouhen", day(-30), map[int]int{1: 500})
	// ended before
	w.AddTV(604, "看完了", "Owari", day(-20), map[int]int{1: 12})
	four := 1
	m.remember(&Sub{Type: "tv", TmdbID: 604, Season: &four, Title: "看完了"}, "删除")
	// already subscribed by hand
	w.AddTV(605, "已订阅", "Sumi", day(-20), map[int]int{1: 12})
	one := 1
	if _, err := m.create(ctx, 605, "tv", "已订阅", "", &one, 1, "app", false); err != nil {
		t.Fatal(err)
	}
	w.Calendar = []map[string]any{
		{"id": 1, "name": "Shin One 2nd", "name_cn": "新番一", "air_date": day(-10)},
		{"id": 2, "name": "Gappei", "name_cn": "合并季", "air_date": day(-150 + 84)},
		{"id": 3, "name": "Chouhen", "name_cn": "长篇", "air_date": day(-30)},
		{"id": 4, "name": "Owari", "name_cn": "看完了", "air_date": day(-20)},
		{"id": 5, "name": "Sumi", "name_cn": "已订阅", "air_date": day(-20)},
		{"id": 6, "name": "Blocked", "name_cn": "屏蔽的", "air_date": day(-20)},
		{"id": 7, "name": "Nowhere", "name_cn": "找不到", "air_date": day(-20)},
		{"id": 8, "name": "Old", "name_cn": "老番", "air_date": day(-900)},
	}
	r := m.AutoRun(ctx)
	if r.Error != "" {
		t.Fatal(r.Error)
	}
	added := map[int]map[string]any{}
	for _, a := range r.Added {
		added[a["tmdbid"].(int)] = a
	}
	if len(added) != 2 || added[601]["season"] != 2 || added[601]["start"] != 1 || added[602]["season"] != 1 || added[602]["start"] != 13 {
		t.Fatalf("added %v; skipped %v", r.Added, r.Skipped)
	}
	why := map[string]string{}
	for _, s := range r.Skipped {
		why[s["name"].(string)] = s["why"].(string)
	}
	for name, part := range map[string]string{"长篇": "SUBSCRIBE_MAX_TOTAL", "看完了": "不再自动加回来", "屏蔽的": "屏蔽", "找不到": "TMDb 里找不到"} {
		if !strings.Contains(why[name], part) {
			t.Errorf("%s: skip reason %q", name, why[name])
		}
	}
	if r.Seen != 7 || r.Existing != 1 {
		t.Errorf("seen %d existing %d", r.Seen, r.Existing)
	}
	for _, s := range m.List() {
		if s.TmdbID == 602 && (s.By != AutoBy || s.Start != 13 || s.Total != 24) {
			t.Errorf("merged-cour subscription %+v", s)
		}
	}
	// a second run adds nothing new
	if r2 := m.AutoRun(ctx); len(r2.Added) != 0 || r2.Existing != 3 {
		t.Fatalf("second run added %v existing %d", r2.Added, r2.Existing)
	}
	// deleting a helper subscription keeps it from coming back
	for _, s := range m.List() {
		if s.TmdbID == 601 {
			m.Delete(s.ID)
		}
	}
	r3 := m.AutoRun(ctx)
	for _, s := range r3.Skipped {
		if s["name"] == "新番一" && strings.Contains(s["why"].(string), "删除") {
			return
		}
	}
	t.Fatalf("deleted subscription came back: added %v skipped %v", r3.Added, r3.Skipped)
}
