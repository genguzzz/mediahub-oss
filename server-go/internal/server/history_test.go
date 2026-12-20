package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/adult"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subscribe"
)

// 下载记录 (and 概览's recent list) from the task records, in Node's (MoviePilot history) shape: S02E12, who picked
// it in words, the release title and where it was found, the TMDb poster.
func TestHistoryFromTasks(t *testing.T) {
	s, _, w := flowServer(t)
	mux := http.NewServeMux()
	s.registerSubs(mux)
	w.AddTV(276, "杀手旅店", "Hotel", ago(300), map[int]int{1: 13, 2: 13})
	w.TV[276]["poster_path"] = "/hotel.jpg"
	if err := s.St.Put("subs", "7", subscribe.Sub{ID: 7, TmdbID: 276, Type: "tv", Title: "杀手旅店", By: "自动订阅助手"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	s.Pipe.Adopt(strings.Repeat("a", 40), &pipeline.Task{Dir: "/115/Emby/动漫/杀手旅店/Season 2", Title: "[Erai-raws] Hotel Inhumans Season 2 - 12", Name: "Hotel - 12.mkv",
		Added: now, Status: "done", Meta: pipeline.Meta{"tmdbid": 276, "type": "电视剧", "title": "杀手旅店", "season": 2, "episodes": []any{12}, "sub_id": 7,
			"pick": map[string]any{"by": "subscription", "title": "[Erai-raws] Hotel Inhumans Season 2 - 12 [1080p]", "site": "AnimeTosho"}}}, "test")
	s.Pipe.Adopt(strings.Repeat("b", 40), &pipeline.Task{Dir: "/115/Emby/动漫/杀手旅店/Season 1", Title: "[LoliHouse] 杀手旅店 [01-13 合集]", Name: "folder",
		Added: now - 60, Status: "done", Meta: pipeline.Meta{"tmdbid": 276, "type": "电视剧", "title": "杀手旅店", "season": 1, "episodes": []any{1, 2, 3, 13},
			"pick": map[string]any{"by": "manual", "title": "[LoliHouse] 杀手旅店 [01-13 合集]"}}}, "test")
	// AV and 里番 downloads are not 影视 history (they have their own screens)
	s.Pipe.Adopt(strings.Repeat("e", 40), &pipeline.Task{Dir: "/115/Emby/下载", Title: "magnet:?xt=urn:btih:eeee", Added: now + 10, Status: "done",
		Meta: pipeline.Meta{"kind": "av", "title": "AV"}}, "test")
	s.Pipe.Adopt(strings.Repeat("f", 40), &pipeline.Task{Dir: "/115/Emby/里番/X/Season 1", Title: "X - 01", Added: now + 20, Status: "done",
		Meta: pipeline.Meta{"kind": "hentai", "title": "X"}}, "test")
	_, m := call(t, mux, "GET", "/v1/history?page=1", "")
	items, _ := m["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("history %v", m)
	}
	a, b := items[0].(map[string]any), items[1].(map[string]any)
	if a["se"] != "S02E12" || a["by"] != "自动订阅助手" || a["site"] != "AnimeTosho" || a["torrent"] != "[Erai-raws] Hotel Inhumans Season 2 - 12 [1080p]" || a["poster"] == nil {
		t.Fatalf("subscription row %v", a)
	}
	if b["se"] != "S01E01-E13" || b["by"] != "手动入库" || b["torrent"] != "[LoliHouse] 杀手旅店 [01-13 合集]" {
		t.Fatalf("manual row %v", b)
	}
}

// 健康检查 names a stuck AV task by its 番号 or release, never the 「AV」 placeholder; AV waits for MDC, not Emby.
func TestHealthAVRows(t *testing.T) {
	s, _, _ := flowServer(t)
	s.AV = adult.NewAV(s.Pipe, s.OL, s.C115, s.Emby, "")
	s.Hentai = adult.NewHentai(s.Pipe, s.OL, s.Emby, s.St, "", "", "", t.TempDir(), false)
	now := time.Now().Unix()
	s.Pipe.Adopt(strings.Repeat("c", 40), &pipeline.Task{Dir: "/115/Emby/下载", Title: "some release 1080p", Added: now - 7200, Status: "downloading", Stalled: now - 3600,
		Meta: pipeline.Meta{"kind": "av", "code": "", "title": "AV", "pick": map[string]any{"by": "manual", "title": "some release 1080p"}}}, "test")
	s.Pipe.Adopt(strings.Repeat("d", 40), &pipeline.Task{Dir: "/115/Emby/下载", Title: "ABC-123", Added: now - 7200, Status: "done", Done: now - 7000,
		Meta: pipeline.Meta{"kind": "av", "code": "ABC-123", "title": "ABC-123"}}, "test")
	h := s.runHealth(context.Background())
	for _, c := range h["checks"].([]map[string]any) {
		items := c["items"].([]map[string]any)
		switch c["key"] {
		case "stalled":
			if len(items) != 1 || items[0]["title"] != "some release 1080p" {
				t.Fatalf("stalled %v", items)
			}
		case "unconfirmed":
			if len(items) != 0 {
				t.Fatalf("AV waiting for MDC listed as unconfirmed: %v", items)
			}
		}
	}
}
