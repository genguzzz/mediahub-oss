package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/douban"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// 发现 → 豆瓣: the eight Douban sections (Node's keys, titles and order) read from rexxar lists, paged by 30.
func TestDoubanDiscover(t *testing.T) {
	old := fetchBangumiCalendar
	defer func() { fetchBangumiCalendar = old }()
	fetchBangumiCalendar = func() ([]bgmDay, error) { return nil, nil }
	var mu sync.Mutex
	var asked []string
	db := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		switch r.URL.Path {
		case "/subject_collection/movie_top250/items":
			_ = json.NewEncoder(w).Encode(map[string]any{"total": 250, "subject_collection_items": []any{
				map[string]any{"id": "1292052", "type": "movie", "title": "肖申克的救赎", "card_subtitle": "1994 / 美国 / 剧情 犯罪 / 弗兰克·德拉邦特 / 蒂姆·罗宾斯", "description": "希望让人自由。",
					"cover_url": "https://img3.doubanio.com/view/photo/m_ratio_poster/public/p1.jpg", "rating": map[string]any{"value": 9.7}},
				map[string]any{"id": "9", "type": "book", "title": "不是影视"},
			}})
		case "/movie/recommend":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{
				map[string]any{"id": "26725031", "type": "movie", "title": "无海报", "year": "1984", "comment": map[string]any{"id": "x"}},
			}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer db.Close()
	world := testfake.New()
	defer world.Close()
	world.Search["无海报"] = []map[string]any{{"id": 77, "title": "无海报", "release_date": "1984-12-24", "poster_path": "/q.jpg"}}

	s, _ := testServer(t)
	s.Douban = &douban.Client{Base: db.URL}
	s.TMDb = tmdb.New(world.TMDb.URL, "k", "zh-CN")
	mux := http.NewServeMux()
	s.registerMedia(mux)

	_, m := call(t, mux, "GET", "/v1/discover", "")
	var ids []string
	for _, x := range m["sections"].([]any) {
		if sec := x.(map[string]any); sec["group"] == "douban" {
			ids = append(ids, sec["id"].(string))
		}
	}
	if strings.Join(ids, ",") != "douban_top250,douban_weekly_cn,douban_weekly_global,douban_top_movies,douban_tv,douban_movie,douban_anime,douban_showing" {
		t.Errorf("douban sections: %v", ids)
	}

	code, m := call(t, mux, "GET", "/v1/discover/douban_top250?page=2", "")
	items, _ := m["items"].([]any)
	if code != 200 || m["title"] != "豆瓣电影 Top250" || m["ranked"] != true || len(items) != 1 {
		t.Fatalf("top250: %d %v", code, m)
	}
	it := items[0].(map[string]any)
	if it["source"] != "douban" || it["sourceId"] != "1292052" || it["tmdbid"] != nil || it["year"] != "1994" || it["vote"] != 9.7 ||
		it["overview"] != "1994 / 美国 / 剧情 犯罪 / 弗兰克·德拉邦特 / 蒂姆·罗宾斯" || it["poster"] == nil || it["type"] != "movie" {
		t.Errorf("top250 item: %v", it)
	}
	if _, ok := it["library"]; !ok {
		t.Errorf("library missing: %v", it)
	}
	if !strings.Contains(asked[0], "start=30") || !strings.Contains(asked[0], "count=30") {
		t.Errorf("paging: %v", asked)
	}
	if _, m := call(t, mux, "GET", "/v1/discover/douban_top250?page=10", ""); len(m["items"].([]any)) != 0 {
		t.Errorf("past max: %v", m)
	}

	// no poster: the TMDb work's poster and id
	_, m = call(t, mux, "GET", "/v1/discover/douban_top_movies", "")
	it = m["items"].([]any)[0].(map[string]any)
	if it["tmdbid"] != 77.0 || it["poster"] != "https://image.tmdb.org/t/p/w342/q.jpg" || it["overview"] != "" {
		t.Errorf("resolved poster: %v", it)
	}
	if !strings.Contains(asked[len(asked)-1], "sort=S") {
		t.Errorf("sort: %v", asked)
	}
	if code, _ := call(t, mux, "GET", "/v1/discover/douban_tv", ""); code != 404 {
		t.Errorf("upstream 404: %d", code)
	}
}
