package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// newFlow: a pipeline wired to the fakes (115, OpenList, qBittorrent); no Emby, no MoviePilot.
func newFlow(t *testing.T) (*Pipeline, *testfake.World) {
	t.Helper()
	w := testfake.New()
	t.Cleanup(w.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{MediaRoot: "/115/Emby", LibOLRoot: "/library", EmbyLibRoot: "/media/library",
		BufferLocal: "/downloads/buf", BufferOL: w.BufferOL, BufferMaxGB: 20}
	c115 := clients.NewCloud115("UID=1_A1_2; CID=x", "")
	c115.SetHTTPClient(w.Client115())
	p := New(Deps{Cfg: cfg, St: st, Emby: emby.New("", "", "", "", cfg.EmbyLibRoot),
		OL:   clients.NewOpenList(w.OpenList.URL, "admin", "pass", "http://openlist.public"),
		C115: c115, QB: clients.NewQBit(w.QB.URL, "u", "p"), Policy: policy.Default})
	return p, w
}

func show() *tmdb.Media {
	return &tmdb.Media{Type: "电视剧", TmdbID: 42, Title: "Fake Show", Year: "2025",
		Seasons: []tmdb.Season{{SeasonNumber: 1, EpisodeCount: 8, AirDate: "2025-01-01"}}}
}

const hashA = "0123456789abcdef0123456789abcdef01234567"

// Submit → 115 offline → (115 finishes) → strm through OpenList.
func TestSubmitTo115ThenStrm(t *testing.T) {
	p, w := newFlow(t)
	ctx := context.Background()
	one := 1
	h, dir, err := p.SubmitFor(ctx, show(), &one, "magnet:?xt=urn:btih:"+hashA+"&dn=Fake.Show.S01E01", "Fake.Show.S01E01.1080p", Meta{"episodes": []any{1}})
	if err != nil {
		t.Fatal(err)
	}
	if h != hashA || dir != "/115/Emby/剧集/Fake Show (2025) [tmdbid=42]/Season 1" {
		t.Fatalf("hash %s dir %s", h, dir)
	}
	ot := w.OfflineTask(hashA)
	if ot == nil || ot.Dir != dir || !strings.Contains(ot.URL, "tr=") {
		t.Fatalf("115 offline task: %+v", ot)
	}
	if got := p.Get(h); got == nil || got.Status != "downloading" {
		t.Fatalf("task: %+v", got)
	}

	w.Finish115(hashA, "Fake.Show.S01E01.1080p", map[string][]byte{"Fake.Show.S01E01.1080p.mkv": []byte(strings.Repeat("v", 4096))})
	p.Run(ctx)
	got := p.Get(h)
	if got.Status != "done" {
		t.Fatalf("status %s (fail %q, strm errors %d)", got.Status, got.FailReason, got.StrmErrors)
	}
	stub := "/library/剧集/Fake Show (2025) [tmdbid=42]/Season 1/Fake Show S01E01.strm"
	b, ok := w.File(stub)
	if !ok {
		t.Fatalf("no strm; library: %v", w.List("/library"))
	}
	want := "http://openlist.public/d/115/Emby/"
	if !strings.HasPrefix(string(b), want) || !strings.Contains(string(b), "Fake.Show.S01E01.1080p.mkv?sign=") {
		t.Fatalf("strm content %q", b)
	}
	if len(got.Strm) != 1 {
		t.Fatalf("task strm list %v", got.Strm)
	}
}

// The NAS buffer: qBittorrent downloads, each finished file is copied to 115 through OpenList, then strm.
func TestBufferThroughQBittorrent(t *testing.T) {
	p, w := newFlow(t)
	ctx := context.Background()
	one := 1
	h, dir, err := p.SubmitFor(ctx, show(), &one, "magnet:?xt=urn:btih:"+hashA, "Fake.Show.S01E02", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.BufferStart(ctx, h, "test"); err != nil {
		t.Fatal(err)
	}
	tr := w.Torrent(hashA)
	if tr == nil || tr.SavePath != "/downloads/buf/"+hashA || tr.Category != bufferCat {
		t.Fatalf("qB torrent: %+v", tr)
	}
	if got := p.Get(h); got.Status != "buffer" {
		t.Fatalf("status %s", got.Status)
	}
	w.FinishQB(hashA, "Fake.Show.S01E02.1080p", map[string][]byte{"Fake.Show.S01E02.1080p.mkv": []byte(strings.Repeat("b", 9000))})
	p.Run(ctx) // copy to 115 starts
	if _, ok := w.File(dir + "/Fake.Show.S01E02.1080p/Fake.Show.S01E02.1080p.mkv"); !ok {
		t.Fatalf("not copied to 115: %v", w.List("/115"))
	}
	p.Run(ctx) // copy verified → uploaded → strm
	got := p.Get(h)
	if got.Status != "done" {
		t.Fatalf("status %s (fail %q)", got.Status, got.FailReason)
	}
	if !w.Torrent(hashA).Deleted {
		t.Fatal("qB torrent not removed after upload")
	}
	b, ok := w.File("/library/剧集/Fake Show (2025) [tmdbid=42]/Season 1/Fake Show S01E02.strm")
	if !ok || !strings.Contains(string(b), "/d/115/Emby/") {
		t.Fatalf("strm %q ok=%v", b, ok)
	}
}

// A 115 offline failure switches to the NAS buffer at once (no silent retry, an event says why).
func TestOfflineFailureGoesToBuffer(t *testing.T) {
	p, w := newFlow(t)
	ctx := context.Background()
	one := 1
	h, _, err := p.SubmitFor(ctx, show(), &one, "magnet:?xt=urn:btih:"+hashA, "Fake.Show.S01E03", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Offline[hashA].Status = -1
	p.Run(ctx)
	if got := p.Get(h); got.Status != "buffer" || got.Buffer == nil || got.Buffer.Reason != "115 离线失败" {
		t.Fatalf("task after 115 failure: %+v", got)
	}
	if w.Torrent(hashA) == nil {
		t.Fatal("not added to qB")
	}
}

// Retarget: a finished task under the wrong work moves to the right one; old strm go, new strm come.
func TestRetarget(t *testing.T) {
	p, w := newFlow(t)
	ctx := context.Background()
	one := 1
	h, _, err := p.SubmitFor(ctx, show(), &one, "magnet:?xt=urn:btih:"+hashA, "Fake.Show.S01E04", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Finish115(hashA, "Right.Show.S01E04", map[string][]byte{"Right.Show.S01E04.mkv": []byte(strings.Repeat("r", 5000))})
	p.Run(ctx)
	oldStub := "/library/剧集/Fake Show (2025) [tmdbid=42]/Season 1/Fake Show S01E04.strm"
	if _, ok := w.File(oldStub); !ok {
		t.Fatalf("setup: no strm %v", w.List("/library"))
	}
	right := &tmdb.Media{Type: "电视剧", TmdbID: 43, Title: "Right Show", Year: "2024", Seasons: []tmdb.Season{{SeasonNumber: 1, EpisodeCount: 6}}}
	plan, err := p.Retarget(ctx, h, right, &one, true)
	if err != nil || plan["dir"] != "/115/Emby/剧集/Right Show (2024) [tmdbid=43]/Season 1" {
		t.Fatalf("dry run %v %v", plan, err)
	}
	if _, err := p.Retarget(ctx, h, right, &one, false); err != nil {
		t.Fatal(err)
	}
	if _, ok := w.File(oldStub); ok {
		t.Fatal("old strm kept")
	}
	if _, ok := w.File("/115/Emby/剧集/Right Show (2024) [tmdbid=43]/Season 1/Right.Show.S01E04/Right.Show.S01E04.mkv"); !ok {
		t.Fatalf("not moved: %v", w.List("/115"))
	}
	p.Run(ctx)
	if got := p.Get(h); got.Status != "done" || got.Meta.Str("tmdbid") != "43" {
		t.Fatalf("after retarget: %s %v", got.Status, got.Meta)
	}
	if _, ok := w.File("/library/剧集/Right Show (2024) [tmdbid=43]/Season 1/Right Show S01E04.strm"); !ok {
		t.Fatalf("no new strm: %v", w.List("/library"))
	}
}

// A strm with an internal base (a container name, as left once by a migration) plays on no client: not written.
func TestStrmRefusesInternalBase(t *testing.T) {
	p, w := newFlow(t)
	p.d.OL = clients.NewOpenList(w.OpenList.URL, "admin", "pass", "http://emby-openlist:5244")
	err := p.writeStrm(context.Background(), "/library/电影/X (2025)/X (2025).strm", "/115/Emby/X/x.mkv")
	if err == nil || !strings.Contains(err.Error(), "OPENLIST_PUBLIC") {
		t.Fatalf("want a refusal naming OPENLIST_PUBLIC, got %v", err)
	}
}
