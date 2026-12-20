package autosubs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subsearch"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
)

const ass1 = "[Script Info]\nDialogue: 0,0:00:01.00,0:00:02.00,Default,,0,0,0,,你好\n"

// a sub_share fake: one 2023 work with episodes 1 and 2 (简体).
func ghFake(t *testing.T) *subsearch.Client {
	mux := http.NewServeMux()
	mux.HandleFunc("/gh/contents/subs_list/animation/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/2023") {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"name": "(2023.10.01)测试番", "type": "dir", "path": "subs_list/animation/2023/(2023.10.01)测试番", "sha": "w1"}})
	})
	mux.HandleFunc("/gh/git/trees/w1", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"tree": []map[string]any{
			{"path": "TV/Grp/[Grp] Test [01][SC].ass", "type": "blob"}, {"path": "TV/Grp/[Grp] Test [02][SC].ass", "type": "blob"}}})
	})
	mux.HandleFunc("/raw/", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(ass1)) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := subsearch.New("")
	c.GitHubAPI, c.GitHubRaw = srv.URL+"/gh", srv.URL+"/raw/"
	return c
}

func setup(t *testing.T) (*pipeline.Pipeline, *testfake.World, *clients.OpenList) {
	w := testfake.New()
	t.Cleanup(w.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{MediaRoot: "/115/Emby", LibOLRoot: "/library", EmbyLibRoot: "/media/library"}
	ol := clients.NewOpenList(w.OpenList.URL, "admin", "pass", "http://openlist.public")
	p := pipeline.New(pipeline.Deps{Cfg: cfg, St: st, Emby: emby.New("", "", "", "", cfg.EmbyLibRoot), OL: ol,
		C115: clients.NewCloud115("", ""), QB: clients.NewQBit("", "", ""), Policy: policy.Default})
	return p, w, ol
}

// An anime episode without Chinese subtitles gets the sub_share file next to its strm, shifted by the measured
// offset; an episode that already has one is left alone.
func TestAutoSubsFromSubShare(t *testing.T) {
	p, w, ol := setup(t)
	ctx := context.Background()
	dir := "/115/Emby/动漫/测试番 (2023) [tmdbid=9]/Season 1"
	lib := "/library/动漫/测试番 (2023) [tmdbid=9]/Season 1"
	var made []string
	for _, e := range []string{"01", "02", "03"} {
		remote := dir + "/[Grp] Test - " + e + ".mkv"
		w.Put(remote, []byte("v"))
		stub := lib + "/测试番 S01E" + e + ".strm"
		if err := p.WriteStrm(ctx, stub, remote); err != nil {
			t.Fatal(err)
		}
		made = append(made, stub)
	}
	w.Put(lib+"/测试番 S01E03.chs.ass", []byte("x")) // already has one
	probes := 0
	a := &AutoSubs{d: Deps{OL: ol, Subs: ghFake(t), Pipe: p, Root: "/115/Emby",
		Probe:  func(ctx context.Context, u string) (bool, error) { probes++; return false, nil },
		Offset: func(ctx context.Context, u string, b []byte) (float64, bool) { return 1.5, true }}}
	task := &pipeline.Task{Dir: dir, Meta: pipeline.Meta{"title": "测试番", "year": "2023", "season": 1.0, "type": "电视剧"}}
	note := a.Run(ctx, task, made)
	if !strings.Contains(note, "自动补中文字幕 2/2 集") || !strings.Contains(note, "测试番") || !strings.Contains(note, "时间轴已平移 +1.5s") {
		t.Fatalf("note %q", note)
	}
	if probes != 1 {
		t.Fatalf("probed %d times (one per release folder)", probes)
	}
	b, ok := w.File(lib + "/测试番 S01E01.chs.ass")
	if !ok || !strings.Contains(string(b), "0:00:02.50,0:00:03.50") || !strings.HasPrefix(string(b), "\uFEFF") {
		t.Fatalf("subtitle %q", b)
	}
	if b, _ := w.File(lib + "/测试番 S01E03.chs.ass"); string(b) != "x" {
		t.Fatal("existing subtitle replaced")
	}
}

// Not anime → only a note; a video with a Chinese stream → nothing to do; a probe error is reported.
func TestAutoSubsNotes(t *testing.T) {
	p, w, ol := setup(t)
	ctx := context.Background()
	dir := "/115/Emby/剧集/Drama (2023) [tmdbid=10]/Season 1"
	stub := "/library/剧集/Drama (2023) [tmdbid=10]/Season 1/Drama S01E01.strm"
	w.Put(dir+"/Drama.S01E01.mkv", []byte("v"))
	if err := p.WriteStrm(ctx, stub, dir+"/Drama.S01E01.mkv"); err != nil {
		t.Fatal(err)
	}
	task := &pipeline.Task{Dir: dir, Meta: pipeline.Meta{"title": "Drama", "year": "2023", "season": 1.0}}
	mk := func(cn bool, err error) *AutoSubs {
		return &AutoSubs{d: Deps{OL: ol, Subs: ghFake(t), Pipe: p, Root: "/115/Emby",
			Probe: func(context.Context, string) (bool, error) { return cn, err }, Offset: func(context.Context, string, []byte) (float64, bool) { return 0, false }}}
	}
	if n := mk(false, nil).Run(ctx, task, []string{stub}); n != "1 集没有中文字幕（非动画，sub_share 不覆盖）" {
		t.Fatalf("not anime: %q", n)
	}
	if n := mk(true, nil).Run(ctx, task, []string{stub}); n != "" {
		t.Fatalf("has Chinese stream: %q", n)
	}
	if n := mk(false, errors.New("boom")).Run(ctx, task, []string{stub}); !strings.Contains(n, "boom") {
		t.Fatalf("probe error: %q", n)
	}
}

func TestOffsetAndProbeParsing(t *testing.T) {
	// voice from 3.0 s to 5.0 s every 10 s; the subtitle says 2.0 s → 4.0 s: it is 1 s early
	n := 700
	pcm := make([]float64, n*800)
	var lines []string
	for k := 0; k < n/100; k++ {
		for i := (k*100 + 30) * 800; i < (k*100+50)*800; i++ {
			pcm[i] = 3000 * math.Sin(float64(i))
		}
		lines = append(lines, "Dialogue: 0,0:"+two(k*10/60)+":"+two(k*10%60+2)+".00,0:"+two(k*10/60)+":"+two(k*10%60+4)+".00,Default,,0,0,0,,x")
	}
	off, ok := Offset(pcm, []byte(strings.Join(lines, "\n")))
	if !ok || math.Abs(off-1.0) > 0.11 {
		t.Fatalf("offset %v %v", off, ok)
	}
	if !HasCNStream([]byte(`{"streams":[{"tags":{"language":"eng"}},{"tags":{"title":"简体中文"}}]}`)) ||
		HasCNStream([]byte(`{"streams":[{"tags":{"language":"jpn"}}]}`)) {
		t.Fatal("probe parsing")
	}
}

func two(n int) string { return fmt.Sprintf("%02d", n) }
