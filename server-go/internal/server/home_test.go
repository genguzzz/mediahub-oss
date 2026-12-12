package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
)

func TestHome(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/emby/Library/VirtualFolders":
			fmt.Fprint(w, `[{"Name":"电影","ItemId":"1"},{"Name":"剧集","ItemId":"2"},{"Name":"AV","ItemId":"3"}]`)
		case "/emby/Items":
			switch r.URL.Query().Get("ParentId") {
			case "1":
				fmt.Fprint(w, `{"Items":[{"Name":"A","Id":"10","BackdropImageTags":["tag"],"UserData":{"IsFavorite":true}},{"Id":"11","Path":"/AV/hidden"}]}`)
			case "2":
				w.WriteHeader(503)
			default:
				t.Error("unexpected library")
			}
		default:
			t.Error("unexpected request")
		}
	}))
	defer upstream.Close()
	s, mux := testServer(t)
	s.Emby = emby.New(upstream.URL, t.Name(), "", "", "")
	s.registerHome(mux)
	code, d := call(t, mux, "GET", "/v1/emby/home", "")
	if code != 200 {
		t.Fatal(code)
	}
	rows := d["libraries"].([]any)
	if len(rows) != 2 || rows[1].(map[string]any)["error"] == nil {
		t.Fatal("expected partial results")
	}
	items := rows[0].(map[string]any)["items"].([]any)
	if len(items) != 1 {
		t.Fatal("unexpected adult item")
	}
	item := items[0].(map[string]any)
	if item["backdrop"] == nil || item["favorite"] != true || item["path"] != nil {
		t.Fatal("invalid item")
	}
	for _, body := range []string{`{"field":"unknown","value":true}`, `{"field":"favorite"}`} {
		if status, _ := call(t, mux, "POST", "/v1/emby/item/10/state", body); status != 400 {
			t.Error(status)
		}
	}
}
