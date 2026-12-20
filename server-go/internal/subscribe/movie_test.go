package subscribe

import (
	"context"
	"testing"
)

// A movie subscription carried over with a season 1 (MoviePilot, or converted from Bangumi) shows no season in the
// list or the detail (the app read it as 「S1」 and 「TMDb 本季」).
func TestMovieSubscriptionHasNoSeason(t *testing.T) {
	m, w := newManager(t, AutoConfig{})
	w.AddMovie(1814090, "电影", "Movie", "2026-01-01")
	one := 1
	m.put(&Sub{ID: 5, TmdbID: 1814090, Type: "movie", Title: "电影", Season: &one, State: "R"})
	if v := m.Get(5).View(); v["season"] != (*int)(nil) {
		t.Fatalf("list season %v", v["season"])
	}
	d := m.Detail(context.Background(), 5)
	if sub := d["sub"].(map[string]any); sub["season"] != (*int)(nil) {
		t.Fatalf("detail season %v", sub["season"])
	}
	if tm := d["tmdb"].(map[string]any); tm["season"] != nil || tm["id"] != nil {
		t.Fatalf("detail tmdb %v", tm)
	}
}
