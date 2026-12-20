package search

import (
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

func TestIdentityMovieSequel(t *testing.T) {
	m := &tmdb.Media{Type: "电影", Title: "沙丘3", OriginalTitle: "Dune: Part Three", EnTitle: "Dune: Part Three"}
	for title, want := range map[string]bool{
		"Dune.Part.Three.2026.2160p.WEB-DL.DDP5.1.H.265":   true,
		"[沙丘3].Dune.Part.Three.2026.1080p":                true,
		"[DBD-Raws][4K_HDR][沙丘/Dune][2160P][BDRip][HEVC]": false, // the first film
		"Dune.Prophecy.S01E03.2160p.WEB":                   false, // a series episode
	} {
		if got := identity(m, title); got != want {
			t.Errorf("%q: %v", title, got)
		}
	}
	tv := &tmdb.Media{Type: "电视剧", Title: "葬送的芙莉莲", OriginalTitle: "葬送のフリーレン", EnTitle: "Frieren: Beyond Journey's End"}
	if !identity(tv, "[Erai-raws] Frieren - 05 [1080p]") {
		t.Error("series head match lost")
	}
}
