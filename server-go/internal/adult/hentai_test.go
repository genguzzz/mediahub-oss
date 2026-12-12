package adult

import (
	"context"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
)

// A release of a known series (identity imported from the plugin) → 115 → one strm per episode in the
// Bangumi-named folder; the episode already in the library is "another version", not a new strm.
func TestHentaiKnownSeries(t *testing.T) {
	w := testfake.New()
	t.Cleanup(w.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{MediaRoot: "/115/Emby", LibOLRoot: "/library", EmbyLibRoot: "/media/library", BufferLocal: "/downloads/buf", BufferOL: w.BufferOL, BufferMaxGB: 20}
	c115 := clients.NewCloud115("UID=1_A1_2; CID=x", "")
	c115.SetHTTPClient(w.Client115())
	ol := clients.NewOpenList(w.OpenList.URL, "admin", "pass", "http://openlist.public")
	em := emby.New("", "", "", "", cfg.EmbyLibRoot)
	p := pipeline.New(pipeline.Deps{Cfg: cfg, St: st, Emby: em, OL: ol, C115: c115, QB: clients.NewQBit(w.QB.URL, "u", "p"), Policy: policy.Default})
	h := NewHentai(p, ol, em, st, "", "", "", t.TempDir(), false)
	lib := "勇者姬米莉亚 [bangumiid=123]"
	n, _ := h.Import(map[string]*Series{"勇者姫ミリア": {Folder: lib, Lib: lib, Season: 1, Bgm: &Bgm{ID: 123, Name: "勇者姫ミリア", NameCN: "勇者姬米莉亚"}}}, nil)
	if n != 1 {
		t.Fatal("import")
	}
	w.Put("/library/里番/"+lib+"/Season 1/勇者姬米莉亚 S01E01.strm", []byte("http://openlist.public/d/x"))
	ctx := context.Background()
	const hh = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	res := h.Submit(ctx, "magnet:?xt=urn:btih:"+hh, "[Maho.sub] 勇者姫ミリア - 02 [1080p]", 0)
	if res["ok"] != true || res["lib"] != lib || res["ep"] != 2 {
		t.Fatalf("submit %v", res)
	}
	w.Finish115(hh, "[Maho.sub] 勇者姫ミリア - 02 [1080p]", map[string][]byte{
		"[Maho.sub] 勇者姫ミリア - 02 [1080p].mkv": []byte(strings.Repeat("v", 6000)),
		"前作/[Maho.sub] 別の作品 - 01.mkv":        []byte(strings.Repeat("v", 6000)),
	})
	p.Run(ctx)
	tk := p.Get(hh)
	if tk.Status != "done" || len(tk.Strm) != 1 || tk.Meta.Str("lib") != lib {
		t.Fatalf("status %s strm %v meta %v (strm errors %d)", tk.Status, tk.Strm, tk.Meta, tk.StrmErrors)
	}
	if _, ok := w.File("/library/里番/" + lib + "/Season 1/勇者姬米莉亚 S01E02.strm"); !ok {
		t.Fatalf("no strm: %v", w.List("/library/里番"))
	}
	if !strings.HasPrefix(tk.Dir, "/115/Emby/里番/"+lib+"/Season 1") {
		t.Fatalf("115 dir %s", tk.Dir)
	}
	if got := h.Folder(tk); got != "/media/library/里番/"+lib {
		t.Fatalf("emby folder %s", got)
	}
}
