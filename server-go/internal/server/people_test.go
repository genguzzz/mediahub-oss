package server

import (
	"context"
	"fmt"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// A series' credits name no "Director" (that is per episode): the detail page still shows its crew, from the
// jobs MoviePilot kept (TMDb tv 283938: Series Director 龙轮直征, Editor 泷川三智).
func TestTVCrew(t *testing.T) {
	w := testfake.New()
	defer w.Close()
	w.AddTV(283938, "番", "番", "2026-01-01", map[int]int{1: 12}, 16)
	w.TV[283938]["credits"] = map[string]any{
		"cast": []any{map[string]any{"id": 1, "name": "声优", "character": "主角"}},
		"crew": []any{
			map[string]any{"id": 2, "name": "龙轮直征", "job": "Series Director"},
			map[string]any{"id": 3, "name": "今村亮", "job": "Character Designer"},
			map[string]any{"id": 4, "name": "泷川三智", "job": "Editor"},
		},
	}
	m, err := tmdb.New(w.TMDb.URL, "k", "zh-CN").Detail(context.Background(), "tv", 283938)
	if err != nil {
		t.Fatal(err)
	}
	var crew []string
	for _, p := range people(m) {
		if p["kind"] == "crew" {
			crew = append(crew, fmt.Sprint(p["role"], " ", p["name"]))
		}
	}
	if fmt.Sprint(crew) != "[导演 龙轮直征 剪辑 泷川三智]" {
		t.Fatalf("crew %v", crew)
	}
}
