package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/auth"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

func TestLibraryQuery(t *testing.T) {
	parse := func(raw string, uid string) (url.Values, error) {
		v, _ := url.ParseQuery(raw)
		return libraryQuery(httpx.Q{Values: v}, uid)
	}
	p, err := parse("parent=637&sort=rating&genre=剧情&genre=悬疑&year=1990s&year=2003&year=1994&tag=a&rating=8&played=0&favorites=1&order=asc", "u1")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"ParentId": "637", "SortBy": "CommunityRating,SortName", "SortOrder": "Ascending", "Genres": "剧情|悬疑", "Tags": "a",
		"Years": "1990,1991,1992,1993,1994,1995,1996,1997,1998,1999,2003", "MinCommunityRating": "8",
		"Filters": "IsFavorite,IsUnplayed", "UserId": "u1", "IncludeItemTypes": "Movie,Series",
	}
	for k, v := range want {
		if p.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, p.Get(k), v)
		}
	}
	// defaults: newest added first, name ascending, no filters
	p, _ = parse("", "")
	if p.Get("SortBy") != "DateCreated,SortName" || p.Get("SortOrder") != "Descending" || p.Get("Filters") != "" || p.Get("Years") != "" || p.Has("UserId") {
		t.Errorf("defaults: %v", p)
	}
	if p, _ = parse("sort=name", ""); p.Get("SortOrder") != "Ascending" {
		t.Error("name ascends by default")
	}
	if p, _ = parse("sort=name&order=desc", ""); p.Get("SortOrder") != "Descending" {
		t.Error("order=desc")
	}
	for _, bad := range []string{"sort=random", "sort=x", "order=up", "year=199", "year=1995s", "rating=10", "rating=0", "played=2",
		"genre=a|b", "genre=", "parent=a/b", "tag=x&tag="} {
		if _, err := parse(bad, "u1"); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
	// favourites, played state and 最近播放 need an Emby user
	for _, raw := range []string{"favorites=1", "played=1", "sort=played"} {
		if _, err := parse(raw, ""); err == nil {
			t.Errorf("%s without a user accepted", raw)
		}
	}
}

func TestLibraryFilters(t *testing.T) {
	var mu sync.Mutex
	calls := map[string]int{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		mu.Lock()
		calls[r.URL.Path+"?"+q.Get("ParentId")]++
		mu.Unlock()
		if r.URL.Path != "/emby/Library/VirtualFolders" && (q.Get("IncludeItemTypes") != "Movie,Series" || q.Get("Recursive") != "true") {
			t.Errorf("query %v", q)
		}
		switch r.URL.Path {
		case "/emby/Library/VirtualFolders":
			fmt.Fprint(w, `[{"Name":"电影","ItemId":"1"},{"Name":"剧集","ItemId":"2"},{"Name":"AV","ItemId":"3"}]`)
		case "/emby/Genres":
			fmt.Fprint(w, map[string]string{"1": `{"Items":[{"Name":"剧情"},{"Name":"动作"}]}`, "2": `{"Items":[{"Name":"剧情"},{"Name":"喜剧"}]}`,
				"3": `{"Items":[{"Name":"成人"}]}`, "": `{"Items":[{"Name":"剧情"},{"Name":"成人"}]}`}[q.Get("ParentId")])
		case "/emby/Years":
			fmt.Fprint(w, map[string]string{"1": `{"Items":[{"Name":"1994"},{"Name":"2020"}]}`, "2": `{"Items":[{"Name":"2020"},{"Name":"2023"}]}`,
				"3": `{"Items":[{"Name":"2001"}]}`, "": `{"Items":[{"Name":"2001"}]}`}[q.Get("ParentId")])
		case "/emby/Tags":
			fmt.Fprint(w, `{"Items":[]}`)
		default:
			t.Errorf("unexpected %s", r.URL.Path)
		}
	}))
	defer upstream.Close()
	s, mux := testServer(t)
	s.Emby = emby.New(upstream.URL, t.Name(), "", "", "")

	// without 成人内容: the union of the non-adult libraries
	code, d := call(t, mux, "GET", "/v1/emby/filters?noAdult=1", "")
	if code != 200 || fmt.Sprint(d["genres"]) != "[剧情 动作 喜剧]" && fmt.Sprint(d["genres"]) != "[剧情 喜剧 动作]" || fmt.Sprint(d["years"]) != "[2023 2020 1994]" || fmt.Sprint(d["tags"]) != "[]" {
		t.Fatalf("all: %d %v", code, d)
	}
	if calls["/emby/Genres?3"] != 0 || calls["/emby/Genres?"] != 0 {
		t.Error("asked an adult library or all libraries")
	}
	// an adult library without 成人内容 has nothing to filter by
	if code, d = call(t, mux, "GET", "/v1/emby/filters?parent=3&noAdult=1", ""); code != 200 || fmt.Sprint(d["genres"]) != "[]" {
		t.Fatalf("adult library: %d %v", code, d)
	}
	// one library keeps Emby's order
	if code, d = call(t, mux, "GET", "/v1/emby/filters?parent=1", ""); code != 200 || fmt.Sprint(d["genres"]) != "[剧情 动作]" || fmt.Sprint(d["years"]) != "[2020 1994]" {
		t.Fatalf("library: %d %v", code, d)
	}
	// with 成人内容 (APP_TOKEN): all libraries in one call
	if code, d = call(t, mux, "GET", "/v1/emby/filters", ""); code != 200 || fmt.Sprint(d["genres"]) != "[剧情 成人]" {
		t.Fatalf("all, adult: %d %v", code, d)
	}
	// cached
	before := calls["/emby/Genres?1"]
	call(t, mux, "GET", "/v1/emby/filters?parent=1", "")
	if calls["/emby/Genres?1"] != before {
		t.Error("not cached")
	}
	if code, _ = call(t, mux, "GET", "/v1/emby/filters?parent=a-b", ""); code != 400 {
		t.Error(code)
	}
	if !auth.UserAllowed("GET", "/v1/emby/filters") {
		t.Error("users may read filters")
	}
}
