package subscribe

import (
	"context"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
)

// A subscription starting mid-season (Start 13 of a merged 24-episode season): cour-relative releases are shifted
// by Start-1, releases already in TMDb's numbering keep their numbers — a single or a pack alike.
func TestMidSeasonSubscriptionNumbers(t *testing.T) {
	for _, c := range []struct {
		name, title string
		size        float64
		files       []string
		offset      int
		want        []string
	}{
		{"single absolute", "[Grp] Mid Show - 15 [1080p]", 1.5e9, []string{"[Grp] Mid Show - 15 [1080p].mkv"}, 0, []string{"S01E15"}},
		{"single cour-relative", "[Grp] Mid Show - 03 [1080p]", 1.5e9, []string{"[Grp] Mid Show - 03 [1080p].mkv"}, 12, []string{"S01E15"}},
		{"cour-relative pack", "[Grp] Mid Show [01-12][1080p]", 12e9,
			[]string{"[Grp] Mid Show - 01 [1080p].mkv", "[Grp] Mid Show - 02 [1080p].mkv", "[Grp] Mid Show - 12 [1080p].mkv"}, 12,
			[]string{"S01E13", "S01E14", "S01E24"}},
		{"absolute pack", "[Grp] Mid Show [15-18][1080p]", 6e9,
			[]string{"[Grp] Mid Show - 15 [1080p].mkv", "[Grp] Mid Show - 16 [1080p].mkv", "[Grp] Mid Show - 18 [1080p].mkv"}, 0,
			[]string{"S01E15", "S01E16", "S01E18"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, w := newManager(t, AutoConfig{})
			ctx := context.Background()
			w.AddTV(661, "Mid Show", "Mid Show", day(-400), map[int]int{1: 24}) // not animated: an anime searches the real direct sources
			w.AddRelease(testfake.Release{Title: c.title, Hash: hashOf(5), Size: c.size})
			one := 1
			out, err := m.create(ctx, 661, "tv", "Mid Show", "", &one, 13, "app", false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := m.SearchNow(ctx, out["id"].(int)); err != nil {
				t.Fatal(err)
			}
			tk := m.d.Pipe.Get(hashOf(5))
			if tk == nil {
				t.Fatalf("not submitted; 115 tasks: %v", w.Offline)
			}
			if got := tk.Meta.IntOr("ep_offset", 0); got != c.offset {
				t.Fatalf("ep_offset %d, want %d (%v)", got, c.offset, tk.Meta)
			}
			files := map[string][]byte{}
			for _, f := range c.files {
				files[f] = []byte(strings.Repeat("v", 4096))
			}
			w.Finish115(hashOf(5), c.title, files)
			m.d.Pipe.Run(ctx)
			if got := m.d.Pipe.Get(hashOf(5)); got.Status != "done" {
				t.Fatalf("status %s (%s)", got.Status, got.FailReason)
			}
			lib := strings.Join(w.List("/library"), "\n")
			for _, e := range c.want {
				if !strings.Contains(lib, "Mid Show "+e+".strm") {
					t.Fatalf("no %s; library:\n%s", e, lib)
				}
			}
			if n := strings.Count(lib, ".strm"); n != len(c.want) {
				t.Fatalf("%d strm, want %d; library:\n%s", n, len(c.want), lib)
			}
		})
	}
}
