package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/douban"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subsearch"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// /v1/douban/related against a fake rexxar and the fake TMDb: one work resolves, one stays Douban-only.
func TestDoubanRelated(t *testing.T) {
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("referer") != "https://m.douban.com/" {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/movie/1292052/recommendations":
			_ = json.NewEncoder(w).Encode([]any{
				map[string]any{"id": "1292720", "type": "movie", "title": "阿甘正传", "card_subtitle": "1994 / 美国 / 剧情", "rating": map[string]any{"value": 9.5},
					"pic": map[string]any{"large": "https://img3.doubanio.com/view/photo/m_ratio_poster/public/p510876253.jpg"}},
				map[string]any{"id": "1000001", "type": "movie", "title": "冷门片", "card_subtitle": "2001 / 日本", "rating": nil,
					"pic": map[string]any{"normal": "https://img1.doubanio.com/view/photo/s_ratio_poster/public/p1.jpg"}},
			})
		default:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"code":404,"msg":"traversal_error"}`))
		}
	}))
	defer db.Close()
	world := testfake.New()
	defer world.Close()
	world.Search["阿甘正传"] = []map[string]any{{"id": 13, "title": "阿甘正传", "original_title": "Forrest Gump", "release_date": "1994-06-23", "poster_path": "/p.jpg"}}

	s, mux := testServer(t)
	s.Douban = &douban.Client{Base: db.URL}
	s.TMDb = tmdb.New(world.TMDb.URL, "k", "zh-CN")

	code, m := call(t, mux, "GET", "/v1/douban/related?id=1292052", "")
	items, _ := m["items"].([]any)
	if code != 200 || len(items) != 2 {
		t.Fatalf("related: %d %v", code, m)
	}
	a, b := items[0].(map[string]any), items[1].(map[string]any)
	if a["tmdbid"] != 13.0 || a["title"] != "阿甘正传" || a["originalTitle"] != "Forrest Gump" || a["year"] != "1994" || a["doubanRating"] != 9.5 ||
		a["type"] != "movie" || a["poster"] != "https://image.tmdb.org/t/p/w342/p.jpg" {
		t.Errorf("resolved: %v", a)
	}
	if _, ok := a["library"]; !ok {
		t.Errorf("library missing: %v", a)
	}
	if b["tmdbid"] != nil || b["title"] != "冷门片" || b["year"] != "2001" || b["doubanRating"] != nil || b["vote"] != 0.0 || b["poster"] == nil {
		t.Errorf("douban only: %v", b)
	}
	if code, m := call(t, mux, "GET", "/v1/douban/related?id=1292052&type=tv", ""); code != 404 {
		t.Errorf("unknown subject: %d %v", code, m)
	}
	for _, p := range []string{"/v1/douban/related", "/v1/douban/related?id=12", "/v1/douban/related?id=1292052&type=x"} {
		if code, _ := call(t, mux, "GET", p, ""); code != 400 {
			t.Errorf("%s: %d", p, code)
		}
	}
}

// fakeEmby serves one strm item for the app user and records refreshes.
type fakeEmby struct {
	mu        sync.Mutex
	items     map[string]string // id → Path
	refreshed []string
}

func (f *fakeEmby) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/emby")
	if r.Method == "POST" && strings.HasSuffix(p, "/Refresh") {
		f.refreshed = append(f.refreshed, strings.Split(p, "/")[2]+" "+r.URL.Query().Get("ReplaceAllMetadata"))
		w.WriteHeader(204)
		return
	}
	if strings.HasPrefix(p, "/Users/u1/Items/") {
		id := strings.TrimPrefix(p, "/Users/u1/Items/")
		if path, ok := f.items[id]; ok {
			_ = json.NewEncoder(w).Encode(map[string]any{"Id": id, "Name": "X", "Type": "Movie", "Path": path})
			return
		}
	}
	w.WriteHeader(404)
}

func TestSubtitleInstall(t *testing.T) {
	world := testfake.New()
	defer world.Close()
	world.Put("/library/电影/龙猫 (1988)/龙猫.strm", []byte("https://gw.example/d/115/Emby/电影/龙猫 (1988)/Totoro.mkv\n"))
	world.Put("/115/Emby/电影/龙猫 (1988)/Totoro.mkv", []byte("video"))
	world.Put("/115/Emby/电影/龙猫 (1988)/Totoro.cht.ass", []byte("[Script Info]\nDialogue: 0,0:00:01.00,0:00:02.00,Default,,0,0,0,,台詞\n"))

	gbk, _ := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("1\n00:00:01,000 --> 00:00:02,000\n龙猫来了\n"))
	subs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/files/05/32/"+fakeCid+".srt" {
			_, _ = w.Write(gbk)
			return
		}
		w.WriteHeader(404)
	}))
	defer subs.Close()
	fe := &fakeEmby{items: map[string]string{"m1": "/media/library/电影/龙猫 (1988)/龙猫.strm", "v1": "/media/library/电影/x.mkv"}}
	es := httptest.NewServer(fe)
	defer es.Close()

	s, mux := testServer(t)
	s.Emby = emby.New(es.URL, "key", "", "", "/media/library")
	s.Emby.Status.UserID = "u1"
	s.OL = clients.NewOpenList(world.OpenList.URL, "admin", "pass", "https://gw.example")
	s.Online = subsearch.New("")
	s.Online.XunleiFiles = subs.URL + "/files"

	// an online .srt (GBK) beside the strm in the library, as UTF-8; no timing check for srt
	code, m := call(t, mux, "POST", "/v1/emby/item/m1/subtitles/install", `{"source":"xunlei:`+fakeCid+`.srt"}`)
	if code != 200 || m["ok"] != true || m["path"] != "/library/电影/龙猫 (1988)/龙猫.chs.srt" || m["offset"] != nil || m["shifted"] != false {
		t.Fatalf("install: %d %v", code, m)
	}
	if b, _ := world.File("/library/电影/龙猫 (1988)/龙猫.chs.srt"); !strings.Contains(string(b), "龙猫来了") {
		t.Errorf("written: %q", b)
	}
	if len(fe.refreshed) != 1 || fe.refreshed[0] != "m1 false" {
		t.Errorf("refresh: %v", fe.refreshed)
	}

	// a 115 file, beside the video on 115, without the timing check
	code, m = call(t, mux, "POST", "/v1/emby/item/m1/subtitles/install", `{"source":"file:/115/Emby/电影/龙猫 (1988)/Totoro.cht.ass","target":"115","lang":"cht","align":false}`)
	if code != 200 || m["path"] != "/115/Emby/电影/龙猫 (1988)/Totoro.cht.ass" {
		t.Fatalf("install 115: %d %v", code, m)
	}

	for body, want := range map[string]int{
		`{"source":"file:/etc/passwd.ass"}`:                      400,
		`{"source":"file:/115/Emby/../x.ass"}`:                   400,
		`{"source":"ftp://x/y.ass"}`:                             400,
		`{"source":"xunlei:` + fakeCid + `.srt","lang":"zh-CN"}`: 400,
		`{"source":"xunlei:` + fakeCid + `.srt","target":"nas"}`: 400,
		`{"source":"abc"}`:                                       400,
	} {
		if code, m := call(t, mux, "POST", "/v1/emby/item/m1/subtitles/install", body); code != want {
			t.Errorf("%s: %d %v", body, code, m)
		}
	}
	if code, m := call(t, mux, "POST", "/v1/emby/item/v1/subtitles/install", `{"source":"xunlei:`+fakeCid+`.srt"}`); code != 400 || m["error"] != "这个条目不是 strm，不能装字幕" {
		t.Errorf("not a strm: %d %v", code, m)
	}
	if code, _ := call(t, mux, "POST", "/v1/emby/item/zz/subtitles/install", `{"source":"xunlei:`+fakeCid+`.srt"}`); code != 404 {
		t.Errorf("unknown item: %d", code)
	}
}
