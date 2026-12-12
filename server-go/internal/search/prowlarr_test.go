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

// Smart and raw searches through Prowlarr (a fake): TMDb names become queries, other works are dropped,
// the policy scores what is left and recommends a pick.
func TestSearchViaProwlarr(t *testing.T) {
	w := testfake.New()
	defer w.Close()
	w.AddTV(701, "Search Show", "Search Show", time.Now().AddDate(0, 0, -100).Format("2006-01-02"), map[int]int{1: 4})
	w.AddRelease(testfake.Release{Title: "Search.Show.S01.2160p.WEB-DL.HEVC-GRP", Hash: strings.Repeat("a", 40), Size: 12e9})
	w.AddRelease(testfake.Release{Title: "Search.Show.S01.1080p.WEB-DL.H264-GRP", Hash: strings.Repeat("b", 40), Size: 6e9})
	w.AddRelease(testfake.Release{Title: "Search.Party.S01E01.1080p.WEB-DL.H264-X", Hash: strings.Repeat("c", 40), Size: 1e9})
	e := New(Deps{Prowlarr: &indexer.Prowlarr{URL: w.Prowlarr.URL, Key: "key"}, TMDb: tmdb.New(w.TMDb.URL, "k", "zh-CN"), Policy: policy.Default})
	ctx := context.Background()

	one := 1
	jid, _, err := e.Start(Params{Mode: "smart", TmdbID: 701, Type: "tv", Season: &one})
	if err != nil {
		t.Fatal(err)
	}
	e.Collect(ctx, jid, 30*time.Second, true)
	items, media, _ := e.Results(jid)
	if media == nil || media.TmdbID != 701 {
		t.Fatalf("media %+v", media)
	}
	if len(w.ProwlarrQueries()) == 0 {
		t.Fatal("Prowlarr was not asked")
	}
	var rec []string
	for _, it := range items {
		if strings.Contains(it.Title, "Party") {
			t.Fatalf("another work kept: %s", it.Title)
		}
		if it.Recommended {
			rec = append(rec, it.Title)
		}
	}
	if len(items) != 2 || len(rec) == 0 {
		t.Fatalf("items %d recommended %v", len(items), rec)
	}
	if !strings.Contains(items[0].Title, "2160p") {
		t.Fatalf("policy order: first is %s", items[0].Title)
	}

	jid, _, err = e.Start(Params{Mode: "raw", Keywords: []string{"Search"}, Sources: []string{"prowlarr"}})
	if err != nil {
		t.Fatal(err)
	}
	e.Collect(ctx, jid, 30*time.Second, true)
	items, _, _ = e.Results(jid)
	if len(items) != 3 {
		t.Fatalf("raw search kept %d", len(items))
	}
}
