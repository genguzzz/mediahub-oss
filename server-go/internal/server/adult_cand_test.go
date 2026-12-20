package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
)

func hx(c byte) string { return strings.Repeat(string(c), 40) }

func candIDs(t *testing.T, m map[string]any) ([]string, []map[string]any) {
	t.Helper()
	if m["ok"] != true {
		t.Fatalf("candidates %v", m)
	}
	var ids []string
	var rows []map[string]any
	for _, x := range m["results"].([]any) {
		r := x.(map[string]any)
		ids = append(ids, r["id"].(string)[:1])
		rows = append(rows, r)
	}
	return ids, rows
}

// 换资源 for AV and 里番 tasks: sukebei searched by 番号 / series, ranked by the rules that pick their releases; the
// reselect then runs through the same pipeline (old release blacklisted, new one in the same folder, meta kept).
func TestAdultCandidatesReselect(t *testing.T) {
	s, _, w := flowServer(t)
	old := indexer.SukebeiURL
	indexer.SukebeiURL = w.Sukebei.URL
	t.Cleanup(func() { indexer.SukebeiURL = old })
	mux := http.NewServeMux()
	s.registerPipeline(mux)

	// AV: FHD ≤ 9 GB > 720p > others, Chinese subtitles before seeders; other 番号 and tiny files left out
	for _, r := range []testfake.Release{
		{Title: "ABC-123 720p", Hash: hx('3'), Size: 2e9, Seeders: 99},
		{Title: "ABC-123 FHD", Hash: hx('2'), Size: 5e9, Seeders: 30},
		{Title: "ABC-123 FHD 中文字幕", Hash: hx('1'), Size: 5e9, Seeders: 3},
		{Title: "ABC-123 FHD remux", Hash: hx('4'), Size: 12e9, Seeders: 99},
		{Title: "ABC-1234 FHD", Hash: hx('5'), Size: 5e9, Seeders: 99},
		{Title: "ABC-123 FHD sample", Hash: hx('6'), Size: 0.3e9, Seeders: 99},
	} {
		w.AddSukebei("2_2", r)
	}
	// a task migrated from the plugin: no 番号 in meta, only in the release title
	s.Pipe.Adopt(hx('2'), &pipeline.Task{Dir: "/115/Emby/下载", Title: "ABC-123 FHD", Name: "ABC-123.mp4", Status: "done",
		Meta: pipeline.Meta{"kind": "av", "code": "", "title": "AV"}}, "test")
	s.Pipe.BlacklistAdd(hx('3'), "无法播放", nil)
	_, m := call(t, mux, "GET", "/v1/pipeline/"+hx('2')+"/candidates", "")
	ids, rows := candIDs(t, m)
	if strings.Join(ids, "") != "1234" || w.SukeQ[0] != "ABC-123" {
		t.Fatalf("AV order %v (queries %v)", ids, w.SukeQ)
	}
	if rows[0]["recommended"] != true || rows[1]["recommended"] != false || rows[1]["current"] != true || rows[2]["blacklisted"] != "无法播放" ||
		rows[0]["score"] != nil || rows[0]["source"] != "sukebei" || !strings.Contains(strings.Join(anyStrs(rows[0]["tags"]), ","), "中文字幕") {
		t.Fatalf("AV rows %v", rows)
	}

	_, m = call(t, mux, "POST", "/v1/pipeline/"+hx('2')+"/reselect", `{"magnet":"`+rows[0]["magnet"].(string)+`","title":"ABC-123 FHD 中文字幕"}`)
	if m["ok"] != true || m["hash"] != hx('1') {
		t.Fatalf("AV reselect %v", m)
	}
	nt := s.Pipe.Get(hx('1'))
	if nt == nil || nt.Dir != "/115/Emby/下载" || nt.Meta.Str("kind") != "av" || nt.Meta.Str("replaced_from") != hx('2') || s.Pipe.Blacklist()[hx('2')] == nil {
		t.Fatalf("AV reselected task %+v", nt)
	}

	// 里番: searched by the release's series (the key can be a Chinese catalog name), this episode first, then batches
	for _, r := range []testfake.Release{
		{Title: "[Emotion] Foo Bar - 01 (フーバー) - English Softsubs", Hash: hx('a'), Size: 300e6, Seeders: 80},
		{Title: "[Emotion] Foo Bar - 02 (フーバー) - English Softsubs", Hash: hx('b'), Size: 300e6, Seeders: 120},
		{Title: "[Group] Foo Bar - 02 [1080p]", Hash: hx('c'), Size: 600e6, Seeders: 5},
		{Title: "[Group] Foo Bar 01-02 Batch [1080p]", Hash: hx('d'), Size: 900e6, Seeders: 9},
		{Title: "[Group] Foo Bar - 02 [1080p] tiny", Hash: hx('e'), Size: 10e6, Seeders: 50},
	} {
		w.AddSukebei("1_1", r)
	}
	dir := "/115/Emby/里番/某系列 [bangumiid=9]/Season 1"
	s.Pipe.Adopt(hx('b'), &pipeline.Task{Dir: dir, Title: "[Emotion] Foo Bar - 02 (フーバー) - English Softsubs", Name: "Foo Bar - 02.mkv", Status: "done",
		Meta: pipeline.Meta{"kind": "hentai", "title": "某系列 [bangumiid=9]", "series": "某系列", "lib": "某系列 [bangumiid=9]", "ep": 2}}, "test")
	_, m = call(t, mux, "GET", "/v1/pipeline/"+hx('b')+"/candidates", "")
	ids, rows = candIDs(t, m)
	if strings.Join(ids, "") != "cbda" || w.SukeQ[len(w.SukeQ)-1] != "Foo Bar" {
		t.Fatalf("hentai order %v (queries %v)", ids, w.SukeQ)
	}
	task := m["task"].(map[string]any)
	if rows[0]["recommended"] != true || rows[1]["current"] != true || len(anyStrs(rows[2]["episodes"])) != 0 ||
		!strings.Contains(strings.Join(anyStrs(rows[2]["tags"]), ","), "合集") || len(task["episodes"].([]any)) != 1 {
		t.Fatalf("hentai rows %v task %v", rows, task)
	}
	_, m = call(t, mux, "POST", "/v1/pipeline/"+hx('b')+"/reselect", `{"magnet":"`+rows[0]["magnet"].(string)+`","title":"[Group] Foo Bar - 02 [1080p]"}`)
	if m["ok"] != true || m["hash"] != hx('c') {
		t.Fatalf("hentai reselect %v", m)
	}
	nt = s.Pipe.Get(hx('c'))
	if nt == nil || nt.Dir != dir || nt.Meta.Str("kind") != "hentai" || nt.Meta.Str("series") != "某系列" || nt.Meta.IntOr("ep", 0) != 2 {
		t.Fatalf("hentai reselected task %+v", nt)
	}

	// no 番号 anywhere: said plainly, no search
	s.Pipe.Adopt(hx('f'), &pipeline.Task{Dir: "/115/Emby/下载", Title: "some release", Status: "done", Meta: pipeline.Meta{"kind": "av", "title": "AV"}}, "test")
	n := len(w.SukeQ)
	if _, m = call(t, mux, "GET", "/v1/pipeline/"+hx('f')+"/candidates", ""); m["ok"] != false || !strings.Contains(m["error"].(string), "番号") || len(w.SukeQ) != n {
		t.Fatalf("no code %v", m)
	}
}

func anyStrs(v any) []string {
	var out []string
	xs, _ := v.([]any)
	for _, x := range xs {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
