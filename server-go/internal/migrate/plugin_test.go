package migrate

import (
	"encoding/json"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/adult"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

// Shapes copied from a real plugin dump (trimmed).
const dump = `{
 "plugindata": {
  "tasks": {"347827C10A44A30D6333194A17D768B117E15245": {"dir": "/115/Emby/里番/X/Season 1", "title": "X", "url": "magnet:?xt=urn:btih:347827c1", "added": 1797789261,
     "status": "done", "meta": {"kind": "hentai", "series": "X", "lib": "X [bangumiid=1]"}, "ts": {"submitted": 1797789261}, "percent": 99, "size": 2.1e8, "emby": 1797790365},
   "bad": {"added": "yesterday"},
   "aaaa000000000000000000000000000000000000": {"dir": "/d", "title": "B", "url": "u", "added": 1, "status": "buffer", "meta": {"episodes": [1, 2], "ep_offset": 40},
     "ts": {}, "buffer": {"since": 5, "reason": "r", "uploaded": {"a.mkv": 6}, "uploading": {"b.mkv": {"since": 7}}}}},
  "events": {"347827c10a44a30d6333194a17d768b117e15245": [[1797789268, "select", "info", "手动选择"], [1797789280, "offline", "warn", "115 离线列表里暂时找不到"]]},
  "blacklist": {"8ffe52b1f29acce3ad35f6c8c84a05824f4e2cfa": {"at": 1793286012, "reason": "手动换资源", "title": "t", "dir": "/d"}},
  "ended_subs": {"themoviedb:283938:1": {"at": 1, "how": "删除", "name": "学生会也有洞！"}, "bangumi:624085:1": {"at": 2, "how": "完成", "name": "倪亚"}, "bangumi:9:1": {"at": 3, "how": "完成", "name": "?"}},
  "hentai": {"downloaded": {"X": {"folder": "X", "lib": "X [bangumiid=1]", "season": 1, "episodes": {"1": {"hash": "h", "title": "t", "added": 5}}, "added": 4,
     "bgm": {"id": 1, "name": "エックス", "name_cn": "叉"}, "names": ["エックス"]}}, "last_rss": 10, "last_search": 11, "seen_hashes": ["a"]},
  "overrides": {"30984|1": {"merged_season": 2, "ep_offset": 40}, "78102|None": {"merged_season": 2}},
  "hentai_catalog": {"series": [{"title": "オナホ", "cn_title": "c", "episodes": [1], "source": "top_rated"}], "updated": "2026-12-01"}
 },
 "subscribe": [
  {"id": 4, "name": "学生会也有洞！", "year": "2026", "type": "电视剧", "media_source": "themoviedb", "media_id": "283938", "season": 1, "state": "R", "total_episode": 12, "start_episode": 3, "lack_episode": 1, "note": "[9, 10, 11]", "username": "自动订阅助手"},
  {"id": 41, "name": "倪亚", "year": "2026", "type": "电视剧", "media_source": "bangumi", "media_id": "624085", "season": 1, "state": "R", "total_episode": 25, "start_episode": null, "lack_episode": 14, "note": "[1, 2, 3]", "username": "自动订阅助手"},
  {"id": 96, "name": "少女与战车", "year": "2025", "type": "电影", "media_source": "bangumi", "media_id": "544624", "season": null, "state": "R", "username": "自动订阅助手"},
  {"id": 99, "name": "没有身份", "type": "电视剧", "media_source": "bangumi", "media_id": "1"}
 ],
 "identity": [{"id": 4, "tmdbid": 283938, "season": 1, "offset": 2, "source": "themoviedb"}, {"id": 41, "tmdbid": 555, "season": 2, "offset": 12, "source": "bangumi"},
  {"id": 96, "tmdbid": 777, "season": null, "offset": 0, "source": "bangumi"}],
 "bangumi": {"1": {"tmdbid": 888, "season": 3, "offset": 0}, "9": {"tmdbid": 999, "season": 1, "offset": 0}}
}`

func TestImportPluginDump(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var d Dump
	if err := json.Unmarshal([]byte(dump), &d); err != nil {
		t.Fatal(err)
	}
	r, err := Plugin(st, &d)
	if err != nil {
		t.Fatal(err)
	}
	if r.Tasks != 2 || r.Overrides != 2 || r.Events != 2 || r.Blacklist != 1 || r.Ended != 3 || r.Subs != 4 || r.Hentai != 1 || r.Catalog != 1 || len(r.Skipped) != 1 {
		t.Fatalf("report %+v", r)
	}
	var tk pipeline.Task
	if err := st.Get("tasks", "347827c10a44a30d6333194a17d768b117e15245", &tk); err != nil || tk.Status != "done" || tk.Meta.Str("lib") != "X [bangumiid=1]" || tk.Emby == 0 {
		t.Fatalf("task %+v %v", tk, err)
	}
	var bt pipeline.Task
	if err := st.Get("tasks", "aaaa000000000000000000000000000000000000", &bt); err != nil || bt.Buffer.Uploading["b.mkv"] != 7 || bt.Buffer.Uploaded["a.mkv"] != 6 {
		t.Fatalf("buffer task %+v %v", bt.Buffer, err)
	}
	if eps := bt.Meta.Ints("episodes"); len(eps) != 2 || eps[0] != 41 || bt.Meta["ep_offset"] != 40.0 {
		t.Fatalf("episodes in library numbering %v", bt.Meta)
	}
	var ov map[string]any
	if st.Get("overrides", "78102|", &ov) != nil || st.Get("overrides", "30984|1", &ov) != nil || ov["ep_offset"] != 40.0 {
		t.Fatalf("overrides %v", ov)
	}
	if ev := st.Events("347827c10a44a30d6333194a17d768b117e15245"); len(ev) != 2 || ev[0].At != 1797789268 {
		t.Fatalf("events %+v", ev)
	}
	sub := func(id string) map[string]any {
		var m map[string]any
		_ = st.Get("subs", id, &m)
		return m
	}
	// TMDb-sourced: unchanged numbering
	if s := sub("4"); s["start"] != 3.0 || s["total"] != 12.0 || s["tmdbid"] != 283938.0 || len(s["note"].([]any)) != 3 || s["note"].([]any)[0] != 9.0 {
		t.Fatalf("sub 4 %v", s)
	}
	// Bangumi-sourced cour 2 of a merged TMDb season: TMDb numbering starts at offset+1
	if s := sub("41"); s["start"] != 13.0 || s["total"] != 37.0 || s["season"] != 2.0 || s["note"].([]any)[0] != 13.0 {
		t.Fatalf("sub 41 %v", s)
	}
	if s := sub("96"); s["type"] != "movie" || s["tmdbid"] != 777.0 || s["season"] != nil {
		t.Fatalf("sub 96 %v", s)
	}
	if s := sub("99"); s["tmdbid"] != 888.0 || s["season"] != 3.0 {
		t.Fatalf("sub 99 from the hand-checked table %v", s)
	}
	var seq int
	if _ = st.Get("settings", "sub_seq", &seq); seq != 99 {
		t.Fatalf("sub_seq %d", seq)
	}
	var e map[string]any
	if st.Get("subs_ended", "tv:555:2", &e) != nil || st.Get("subs_ended", "tv:283938:1", &e) != nil {
		t.Fatal("ended keys")
	}
	var sr adult.Series
	if err := st.Get("hentai", "X", &sr); err != nil || sr.Bgm == nil || sr.Bgm.ID != 1 || len(sr.Names) != 1 {
		t.Fatalf("hentai %+v %v", sr, err)
	}
	var cat map[string]any
	if st.Get("settings", "hentai_catalog", &cat) != nil || len(cat["series"].([]any)) != 1 || cat["last_rss"] != 10.0 {
		t.Fatalf("catalog %v", cat)
	}
}
