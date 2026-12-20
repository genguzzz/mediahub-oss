package subsearch

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const cidA = "05327D18D580D5D3AD78B4854B11B5CDA4F055EA"
const cidB = "06F203BFFD6A363A1BE4D36F6DD6552DB71B8919"
const token = "secret-assrt-token-123"

// fake answers as all three sources: /xunlei, /files/…, /assrt/…, /gh/…, /raw/….
func fake(t *testing.T, ghCalls *atomic.Int32) (*Client, *httptest.Server) {
	mux := http.NewServeMux()
	mux.HandleFunc("/xunlei", func(w http.ResponseWriter, r *http.Request) {
		name := r.URL.Query().Get("name")
		data := []map[string]any{}
		if strings.HasPrefix(name, "龙猫") {
			data = append(data,
				map[string]any{"cid": cidA, "ext": "srt", "name": "My.Neighbor.Totoro.1988.srt", "duration": 5180873, "languages": []string{"简体"}},
				map[string]any{"cid": cidB, "ext": "ASS", "name": "Totoro.繁体.ass", "duration": 4000000, "languages": []string{"繁体"}},
				map[string]any{"cid": "nothex", "ext": "srt", "name": "bad cid"},
				map[string]any{"cid": cidA, "ext": "rar", "name": "an archive"},
			)
		}
		if strings.Contains(name, "S01E03") {
			data = append(data, map[string]any{"cid": cidA, "ext": "srt", "name": "Show.S01E03.WEB.srt", "languages": []string{"简英双语"}})
			data = append(data, map[string]any{"cid": cidB, "ext": "srt", "name": "Show.S01E04.WEB.srt", "languages": []string{"简体"}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	})
	mux.HandleFunc("/files/05/32/"+cidA+".srt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("1\n00:00:01,000 --> 00:00:02,500\n你好\n"))
	})
	mux.HandleFunc("/assrt/sub/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != token {
			_ = json.NewEncoder(w).Encode(map[string]any{"status": 101, "errmsg": "token invalid"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 0, "sub": map[string]any{"subs": []any{
			map[string]any{"id": 601, "native_name": "龙猫  ", "videoname": "Totoro.1988.BluRay", "subtype": "ASS", "lang": map[string]any{"desc": "简"}},
			map[string]any{"id": 602, "native_name": "某剧", "videoname": "Show.S02.WEB", "subtype": "SRT"},
		}}})
	})
	mux.HandleFunc("/assrt/sub/detail", func(w http.ResponseWriter, r *http.Request) {
		srv := "http://" + r.Host
		_ = json.NewEncoder(w).Encode(map[string]any{"status": 0, "sub": map[string]any{"subs": []any{map[string]any{
			"filelist": []any{
				map[string]any{"f": "readme.txt", "s": "1KB", "url": srv + "/dl/readme"},
				map[string]any{"f": "Totoro.chs.ass", "s": "40KB", "url": srv + "/dl/chs"},
			}}}}})
	})
	mux.HandleFunc("/dl/chs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("[Script Info]\nDialogue: 0,0:00:01.00,0:00:02.00,Default,,0,0,0,,{\\b1}你好\\N世界\n"))
	})
	mux.HandleFunc("/gh/contents/subs_list/animation/", func(w http.ResponseWriter, r *http.Request) {
		ghCalls.Add(1)
		year := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if year != "2023" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{"name": "(2023.01.04)葬送的芙莉莲", "type": "dir", "path": "subs_list/animation/2023/(2023.01.04)葬送的芙莉莲", "sha": "s1"},
			{"name": "(2023.07.01)葬送的芙莉莲 第二季", "type": "dir", "path": "subs_list/animation/2023/(2023.07.01)葬送的芙莉莲 第二季", "sha": "s2"},
			{"name": "(2023.01.05)复仇者", "type": "dir", "path": "subs_list/animation/2023/(2023.01.05)复仇者", "sha": "s3"},
		})
	})
	mux.HandleFunc("/gh/git/trees/s1", func(w http.ResponseWriter, r *http.Request) {
		ghCalls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"tree": []map[string]any{
			{"path": "TV/GroupA", "type": "tree"},
			{"path": "TV/GroupA/[GroupA] Frieren [01][TC].ass", "type": "blob"},
			{"path": "TV/GroupA/[GroupA] Frieren [01][SC].ass", "type": "blob"},
			{"path": "TV/GroupA/[GroupA] Frieren [02][SC].ass", "type": "blob"},
			{"path": "BD/GroupB/Frieren - 02 [BD].srt", "type": "blob"},
			{"path": "BD/GroupB/fonts.zip", "type": "blob"},
		}})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	c := New(token)
	c.XunleiAPI, c.XunleiFiles, c.AssrtAPI = srv.URL+"/xunlei", srv.URL+"/files", srv.URL+"/assrt"
	c.GitHubAPI, c.GitHubRaw = srv.URL+"/gh", srv.URL+"/raw/"
	return c, srv
}

func ip(n int) *int { return &n }

func TestSearchFilm(t *testing.T) {
	var gh atomic.Int32
	c, _ := fake(t, &gh)
	res, errs := c.Search(context.Background(), Query{Names: []string{"龙猫", "となりのトトロ"}, RuntimeSec: 5181})
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
	// xunlei: 2 usable of 4 (bad cid and archive dropped); assrt: 2 packs; not anime → no sub_share call
	if len(res) != 4 || gh.Load() != 0 {
		t.Fatalf("got %d results, %d GitHub calls: %+v", len(res), gh.Load(), res)
	}
	top := res[0]
	if top.Source != "xunlei:"+cidA+".srt" || top.Match != "duration" || top.DurationSec != 5181 || top.Lang != "简体" {
		t.Errorf("best: %+v", top)
	}
	found := false
	for _, r := range res {
		found = found || r.Source == "xunlei:"+cidB+".ass" && r.Format == "ass"
	}
	if !found {
		t.Errorf("ext lower-cased: %+v", res)
	}
	var pack *Result
	for i := range res {
		if res[i].Provider == "assrt" && res[i].Source == "assrt:601" {
			pack = &res[i]
		}
	}
	if pack == nil || !pack.Pack || pack.Name != "龙猫" || pack.Release == nil || *pack.Release != "Totoro.1988.BluRay" {
		t.Errorf("assrt pack: %+v", pack)
	}
}

func TestSearchEpisodeAndSubShare(t *testing.T) {
	var gh atomic.Int32
	c, _ := fake(t, &gh)
	q := Query{Names: []string{"葬送的芙莉莲", "Frieren"}, Season: ip(1), Episode: ip(2), Year: 2023, Anime: true}
	res, errs := c.Search(context.Background(), q)
	if len(errs) != 0 {
		t.Fatalf("errors: %v", errs)
	}
	if len(res) == 0 || res[0].Provider != "sub_share" || res[0].Match != "episode" {
		t.Fatalf("sub_share first: %+v", res)
	}
	// group A has more episodes in 简体; season 1 picks the folder without 第二季
	want := "sub_share:subs_list/animation/2023/(2023.01.04)葬送的芙莉莲/TV/GroupA/[GroupA] Frieren [02][SC].ass"
	if res[0].Source != want || res[0].Name != "葬送的芙莉莲 第 2 集" || res[0].Format != "ass" {
		t.Errorf("sub_share result: %+v", res[0])
	}
	// 2023 listed, 2022 / 2024 404, one tree
	n := gh.Load()
	if n != 4 {
		t.Errorf("GitHub calls %d", n)
	}
	// a second search is served from the day cache
	c.Search(context.Background(), q)
	if gh.Load() != n {
		t.Errorf("GitHub asked again: %d", gh.Load())
	}
}

func TestEpisodeMatch(t *testing.T) {
	var gh atomic.Int32
	c, _ := fake(t, &gh)
	c.AssrtToken = ""
	res, _ := c.Search(context.Background(), Query{Names: []string{"Show"}, Season: ip(1), Episode: ip(3)})
	if len(res) != 2 || res[0].Name != "Show.S01E03.WEB.srt" || res[0].Match != "episode" || res[1].Match != "" {
		t.Fatalf("%+v", res)
	}
	rx := episodeRx(ip(2), ip(3))
	for _, s := range []string{"Show.S02E03.mkv", "Show 2x03", "第3集", "[03]", "Show - 03 [1080p]", "Show.E03.", "＃3"} {
		if !rx.MatchString(s) {
			t.Errorf("should match %q", s)
		}
	}
	for _, s := range []string{"Show.S02E13", "第33集", "[13]", "2003"} {
		if rx.MatchString(s) {
			t.Errorf("should not match %q", s)
		}
	}
}

func TestFetch(t *testing.T) {
	var gh atomic.Int32
	c, _ := fake(t, &gh)
	ctx := context.Background()
	b, name, err := c.Fetch(ctx, "xunlei:"+strings.ToLower(cidA)+".srt")
	if err != nil || !strings.Contains(string(b), "你好") || name != cidA+".srt" {
		t.Fatalf("xunlei: %q %q %v", b, name, err)
	}
	files, err := c.Files(ctx, "assrt:601")
	if err != nil || len(files) != 1 || files[0].Source != "assrt:601/2" || files[0].Name != "Totoro.chs.ass" {
		t.Fatalf("files: %+v %v", files, err)
	}
	if b, _, err = c.Fetch(ctx, "assrt:601/2"); err != nil || !strings.Contains(string(b), "Dialogue") {
		t.Fatalf("assrt file: %q %v", b, err)
	}
	for _, bad := range []string{"assrt:601", "xunlei:abc.srt", "sub_share:../x.ass", "sub_share:a/fonts.zip", "file:/etc/passwd", "assrt:601/9"} {
		if _, _, err := c.Fetch(ctx, bad); err == nil {
			t.Errorf("%s: no error", bad)
		}
	}
}

// The token travels in assrt's query string: it must not reach an error message or the log.
func TestAssrtTokenNeverShown(t *testing.T) {
	var buf bytes.Buffer
	old := log
	log = slog.New(slog.NewTextHandler(&buf, nil)).With("mod", "subs")
	defer func() { log = old }()

	var gh atomic.Int32
	c, srv := fake(t, &gh)
	c.AssrtToken = "wrong-" + token
	res, errs := c.Search(context.Background(), Query{Names: []string{"龙猫"}})
	if errs["assrt"] == "" || len(res) != 2 {
		t.Fatalf("assrt should fail alone: %v %+v", errs, res)
	}
	srv.Close() // transport errors carry the URL in Go's *url.Error
	_, errs = c.Search(context.Background(), Query{Names: []string{"龙猫"}})
	all := buf.String() + errs["assrt"] + errs["xunlei"]
	if errs["assrt"] == "" || strings.Contains(all, token) {
		t.Fatalf("token shown: %s", all)
	}
	c.AssrtToken = ""
	if _, err := c.Files(context.Background(), "assrt:1"); err == nil || !strings.Contains(err.Error(), "ASSRT_TOKEN") {
		t.Errorf("no token: %v", err)
	}
}

func TestCues(t *testing.T) {
	ass := "[Script Info]\n[Events]\nDialogue: 0,0:00:05.00,0:00:06.00,OP,,0,0,0,,la la\nDialogue: 0,0:01:02.50,0:01:04.00,Default,,0,0,0,,{\\i1}直升机\\N撒钱\nDialogue: 0,0:00:10.00,0:00:11.00,Default,,0,0,0,,第一句, 有逗号\n"
	cues := ParseCues(ass)
	if len(cues) != 2 || cues[0].Text != "第一句, 有逗号" || cues[1].Text != "直升机 撒钱" || cues[1].Start != 62.5 {
		t.Fatalf("ass: %+v", cues)
	}
	srt := "1\r\n00:00:01,000 --> 00:00:02,000\r\n<i>Hello</i>\r\n\r\n2\r\n00:00:03,500 --> 00:00:04,000\r\nWorld\r\nagain\r\n"
	cues = ParseCues(srt)
	if len(cues) != 2 || cues[0].Text != "Hello" || cues[1].Text != "World again" || cues[1].Start != 3.5 {
		t.Fatalf("srt: %+v", cues)
	}
	m := SearchCues(ParseCues(ass), "撒钱", 0, 40, 1)
	hits := m["results"].([]CueHit)
	if m["hits"] != 1 || hits[0].At != "0:01:02" || len(hits[0].Context) != 1 {
		t.Errorf("search: %+v", m)
	}
	m = SearchCues(ParseCues(ass), "", 30, 40, 1)
	if lines := m["lines"].([]CueView); len(lines) != 1 || lines[0].Sec != 62 {
		t.Errorf("from: %+v", m)
	}
}
