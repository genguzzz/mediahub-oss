package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/genguzzz/mediahub-oss/server-go/internal/ugc"
)

// A fake Bilibili (search/type, live status) and YouTube (InnerTube search / browse / next / player + captions).
func fakeUGC(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	js := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	mux.HandleFunc("/x/web-interface/search/type", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !strings.HasPrefix(r.Header.Get("cookie"), "buvid3=") || r.Header.Get("referer") == "" {
			js(w, map[string]any{"code": -412, "message": "请求被拦截"})
			return
		}
		switch q.Get("search_type") {
		case "video":
			if q.Get("keyword") == "blocked" {
				js(w, map[string]any{"code": -412, "message": "请求被拦截"})
				return
			}
			if q.Get("keyword") == "UP" { // uploads: one of theirs on two pages, one by someone else
				js(w, map[string]any{"code": 0, "data": map[string]any{"result": []any{
					map[string]any{"bvid": "BV1own", "mid": 42, "title": "mine", "pubdate": 1700000000, "play": "12"},
					map[string]any{"bvid": "BV1other", "mid": 7, "title": "not mine", "pubdate": 1710000000},
				}}})
				return
			}
			js(w, map[string]any{"code": 0, "data": map[string]any{"result": []any{
				map[string]any{"bvid": "BV1xx", "title": `<em class="keyword">龙猫</em> 解说 &amp; 彩蛋`, "author": "UP", "pic": "//i0.hdslb.com/a.jpg",
					"duration": "12:3", "play": 1234, "pubdate": 1735776000, "order": q.Get("order"), "duration_q": q.Get("duration")},
				map[string]any{"title": "no bvid"},
			}}})
		case "bili_user":
			js(w, map[string]any{"code": 0, "data": map[string]any{"result": []any{
				map[string]any{"mid": 42, "uname": "<em>UP</em>", "fans": 1000, "videos": 0, "upic": "http://i0.hdslb.com/u.jpg", "usign": "hi", "room_id": 99, "is_live": 1},
				map[string]any{"mid": 43, "uname": "B", "fans": 0, "room_id": 0},
			}}})
		case "live_room":
			js(w, map[string]any{"code": 0, "data": map[string]any{"result": []any{
				map[string]any{"roomid": 1, "live_status": 0, "title": "off", "online": 999, "uname": "a", "uid": 5},
				map[string]any{"roomid": 2, "live_status": 1, "title": "on small", "online": 10, "uname": "b", "uid": 6, "live_time": "2026-01-01 10:00:00"},
				map[string]any{"roomid": 3, "live_status": 1, "title": "on big", "online": 500, "uname": "c", "uid": 7, "user_cover": "//x/c.jpg"},
			}}})
		}
	})
	mux.HandleFunc("/room/v1/Room/get_status_info_by_uids", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query()["uids[]"][0] != "42" {
			t.Errorf("uids: %v", r.URL.RawQuery)
		}
		js(w, map[string]any{"code": 0, "data": map[string]any{"42": map[string]any{"room_id": 99, "live_status": 1, "title": "直播中", "online": 77,
			"area_v2_name": "单机", "uname": "UP", "live_time": 1735776000, "keyframe": "http://k/k.jpg"}}})
	})
	vr := func(id, title, views string) map[string]any {
		return map[string]any{"itemSectionRenderer": map[string]any{"contents": []any{map[string]any{"videoRenderer": map[string]any{
			"videoId": id, "title": map[string]any{"runs": []any{map[string]any{"text": title}}}, "ownerText": map[string]any{"runs": []any{map[string]any{"text": "chan"}}},
			"lengthText": map[string]any{"simpleText": "3:21"}, "viewCountText": map[string]any{"simpleText": views}, "publishedTimeText": map[string]any{"simpleText": "3 年前"},
		}}}}}
	}
	search := func(sections ...any) map[string]any {
		return map[string]any{"contents": map[string]any{"twoColumnSearchResultsRenderer": map[string]any{"primaryContents": map[string]any{"sectionListRenderer": map[string]any{"contents": sections}}}}}
	}
	mux.HandleFunc("/youtubei/v1/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") == "" {
			w.WriteHeader(403)
			return
		}
		var b map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &b)
		switch strings.TrimPrefix(r.URL.Path, "/youtubei/v1/") {
		case "search":
			switch b["params"] {
			case "EgIQAg==":
				js(w, search(map[string]any{"itemSectionRenderer": map[string]any{"contents": []any{map[string]any{"channelRenderer": map[string]any{
					"channelId": "UCabcdefghijklmnopqrstuv", "title": map[string]any{"simpleText": "Chan"},
					"subscriberCountText": map[string]any{"simpleText": "@chan"}, "videoCountText": map[string]any{"simpleText": "12万位订阅者"},
					"thumbnail": map[string]any{"thumbnails": []any{map[string]any{"url": "//yt3/a.jpg"}, map[string]any{"url": "//yt3/b.jpg"}}},
				}}}}}))
			case "EgJAAQ==":
				js(w, search(vr("live1", "small", "12 人正在观看"), vr("live2", "big", "1.5K watching")))
			default:
				if b["query"] == "fail" {
					w.WriteHeader(500)
					return
				}
				js(w, search(vr("vid123", "Totoro "+toStr(b["params"]), "1,234,567 views")))
			}
		case "browse":
			js(w, map[string]any{"metadata": map[string]any{"playlistMetadataRenderer": map[string]any{"title": "Uploads from Chan"}},
				"contents": map[string]any{"x": []any{
					map[string]any{"playlistVideoRenderer": map[string]any{"videoId": "pv1", "title": map[string]any{"simpleText": "old layout"},
						"lengthText": map[string]any{"simpleText": "1:00"}, "videoInfo": map[string]any{"runs": []any{map[string]any{"text": "3万次观看"}, map[string]any{"text": " • "}, map[string]any{"text": "2天前"}}}}},
					map[string]any{"lockupViewModel": map[string]any{"contentId": "lv1", "contentType": "LOCKUP_CONTENT_TYPE_VIDEO",
						"contentImage": map[string]any{"badge": map[string]any{"text": "10:05"}},
						"metadata": map[string]any{"lockupMetadataViewModel": map[string]any{"title": map[string]any{"content": "new layout"},
							"metadata": map[string]any{"rows": []any{map[string]any{"parts": []any{map[string]any{"text": map[string]any{"content": "2.5M views"}}, map[string]any{"text": map[string]any{"content": "1 year ago"}}}}}}}}}},
				}}})
		case "next":
			if b["videoId"] != nil {
				js(w, map[string]any{"engagementPanels": []any{map[string]any{"engagementPanelSectionListRenderer": map[string]any{"panelIdentifier": "engagement-panel-comments-section",
					"content": map[string]any{"sectionListRenderer": map[string]any{"contents": []any{map[string]any{"itemSectionRenderer": map[string]any{"contents": []any{
						map[string]any{"continuationItemRenderer": map[string]any{"continuationEndpoint": map[string]any{"continuationCommand": map[string]any{"token": "T1"}}}}}}}}}}}}}})
				return
			}
			c := map[string]any{"author": map[string]any{"displayName": "@u"}, "properties": map[string]any{"content": map[string]any{"content": "nice " + toStr(b["continuation"])}, "publishedTime": "1 天前"},
				"toolbar": map[string]any{"likeCountNotliked": " 12 ", "replyCount": "3"}}
			out := map[string]any{"frameworkUpdates": map[string]any{"entityBatchUpdate": map[string]any{"mutations": []any{map[string]any{"payload": map[string]any{"commentEntityPayload": c}}}}}}
			if b["continuation"] == "T1" {
				out["onResponseReceivedEndpoints"] = []any{map[string]any{"appendContinuationItemsAction": map[string]any{"continuationItems": []any{
					map[string]any{"continuationItemRenderer": map[string]any{"continuationEndpoint": map[string]any{"continuationCommand": map[string]any{"token": "T2"}}}}}}}}
			}
			js(w, out)
		case "player":
			if toStr(dig(b, "context", "client", "clientName")) != "ANDROID" {
				t.Errorf("player client: %v", b["context"])
			}
			js(w, map[string]any{"playabilityStatus": map[string]any{"status": "OK"}, "videoDetails": map[string]any{"title": "T", "author": "A", "lengthSeconds": "120"},
				"captions": map[string]any{"playerCaptionsTracklistRenderer": map[string]any{"captionTracks": []any{
					map[string]any{"languageCode": "en", "baseUrl": "/api/timedtext?lang=en"},
					map[string]any{"languageCode": "zh-Hans", "baseUrl": "/api/timedtext?lang=zh-asr", "kind": "asr"},
					map[string]any{"languageCode": "zh-Hant", "baseUrl": "/api/timedtext?lang=zh"},
				}}}})
		}
	})
	mux.HandleFunc("/api/timedtext", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("lang") != "zh" {
			t.Errorf("track: %s", r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `<timedtext><body><p t="1000" d="2000">龙猫<s ac="1">来了</s></p><p t="5000" d="1000">  </p><p t="65000">下一  句&amp;</p></body></timedtext>`)
	})
	return httptest.NewServer(mux)
}

func toStr(v any) string {
	s, _ := v.(string)
	return s
}

func dig(v any, path ...string) any {
	for _, k := range path {
		m, _ := v.(map[string]any)
		v = m[k]
	}
	return v
}

func TestUGCRoutes(t *testing.T) {
	up := fakeUGC(t)
	defer up.Close()
	s, mux := testServer(t)
	s.UGC = ugc.New()
	s.UGC.BiliAPI, s.UGC.BiliLive, s.UGC.YouTube = up.URL, up.URL, up.URL

	// Bilibili video search
	code, m := call(t, mux, "GET", "/v1/ugc/search?site=bilibili&q=%E9%BE%99%E7%8C%AB&sort=latest", "")
	items, _ := m["items"].([]any)
	if code != 200 || len(items) != 1 {
		t.Fatalf("bilibili search: %d %v", code, m)
	}
	want := map[string]any{"site": "bilibili", "id": "BV1xx", "title": "龙猫 解说 & 彩蛋", "author": "UP", "cover": "https://i0.hdslb.com/a.jpg",
		"duration": "12:03", "views": 1234.0, "published": "2025-01-02", "url": "https://www.bilibili.com/video/BV1xx"}
	for k, v := range want {
		if items[0].(map[string]any)[k] != v {
			t.Errorf("bilibili %s: %v, want %v", k, items[0].(map[string]any)[k], v)
		}
	}
	if code, m := call(t, mux, "GET", "/v1/ugc/search?site=bilibili&q=blocked", ""); code != 502 || !strings.Contains(m["error"].(string), "B站搜索失败：请求被拦截") {
		t.Errorf("bilibili blocked: %d %v", code, m)
	}

	// YouTube search: sort and filter become InnerTube params
	code, m = call(t, mux, "GET", "/v1/ugc/search?site=youtube&q=totoro&filter=week", "")
	items, _ = m["items"].([]any)
	if code != 200 || len(items) != 1 {
		t.Fatalf("youtube search: %d %v", code, m)
	}
	v := items[0].(map[string]any)
	if v["title"] != "Totoro EgIIAw==" || v["views"] != 1234567.0 || v["author"] != "chan" || v["duration"] != "3:21" || v["published"] != "3 年前" ||
		v["cover"] != "https://i.ytimg.com/vi/vid123/mqdefault.jpg" || v["url"] != "https://www.youtube.com/watch?v=vid123" {
		t.Errorf("youtube video: %v", v)
	}
	if code, _ := call(t, mux, "GET", "/v1/ugc/search?site=youtube&q=fail", ""); code != 502 {
		t.Errorf("youtube fail: %d", code)
	}

	// creators
	_, m = call(t, mux, "GET", "/v1/ugc/creators?site=bilibili&q=UP", "")
	cs := m["items"].([]any)
	c0, c1 := cs[0].(map[string]any), cs[1].(map[string]any)
	if c0["name"] != "UP" || c0["followers"] != 1000.0 || c0["videos"] != nil || c0["avatar"] != "https://i0.hdslb.com/u.jpg" ||
		c0["live"].(map[string]any)["live"] != true || c0["live"].(map[string]any)["roomId"] != "99" {
		t.Errorf("bilibili creator: %v", c0)
	}
	if l, ok := c1["live"]; !ok || l != nil {
		t.Errorf("bilibili creator without a room: %v", c1)
	}
	_, m = call(t, mux, "GET", "/v1/ugc/creators?site=youtube&q=Chan", "")
	yc := m["items"].([]any)[0].(map[string]any)
	if _, has := yc["live"]; has || yc["followers"] != 120000.0 || yc["avatar"] != "https://yt3/b.jpg" || yc["id"] != "UCabcdefghijklmnopqrstuv" {
		t.Errorf("youtube channel: %v", yc)
	}

	// uploads
	if code, m := call(t, mux, "GET", "/v1/ugc/uploads?site=bilibili&id=42", ""); code != 400 || m["error"] != "B站需要 UP 主名字（name）" {
		t.Errorf("uploads without name: %d %v", code, m)
	}
	_, m = call(t, mux, "GET", "/v1/ugc/uploads?site=bilibili&id=42&name=UP", "")
	if ups := m["items"].([]any); len(ups) != 1 || ups[0].(map[string]any)["id"] != "BV1own" || ups[0].(map[string]any)["views"] != 12.0 {
		t.Errorf("bilibili uploads: %v", m)
	}
	_, m = call(t, mux, "GET", "/v1/ugc/uploads?site=youtube&id=UCabcdefghijklmnopqrstuv", "")
	ups := m["items"].([]any)
	if len(ups) != 2 {
		t.Fatalf("youtube uploads: %v", m)
	}
	a, b := ups[0].(map[string]any), ups[1].(map[string]any)
	if a["id"] != "pv1" || a["author"] != "Chan" || a["views"] != 30000.0 || a["published"] != "2天前" {
		t.Errorf("playlist video: %v", a)
	}
	if b["id"] != "lv1" || b["title"] != "new layout" || b["duration"] != "10:05" || b["views"] != 2500000.0 || b["published"] != "1 year ago" {
		t.Errorf("lockup video: %v", b)
	}
	if code, _ := call(t, mux, "GET", "/v1/ugc/uploads?site=youtube&id=nope", ""); code != 400 {
		t.Errorf("bad channel id: %d", code)
	}

	// live
	_, m = call(t, mux, "GET", "/v1/ugc/live?q=game", "")
	rooms := m["items"].([]any)
	if len(rooms) != 3 || rooms[0].(map[string]any)["roomId"] != "3" || rooms[1].(map[string]any)["roomId"] != "2" || rooms[2].(map[string]any)["live"] != false ||
		rooms[0].(map[string]any)["cover"] != "https://x/c.jpg" || rooms[1].(map[string]any)["since"] != "2026-01-01 10:00:00" {
		t.Errorf("bilibili live: %v", rooms)
	}
	_, m = call(t, mux, "GET", "/v1/ugc/live?q=game&site=youtube", "")
	if yr := m["items"].([]any); len(yr) != 2 || yr[0].(map[string]any)["roomId"] != "live2" || yr[0].(map[string]any)["online"] != 1500.0 {
		t.Errorf("youtube live: %v", m)
	}
	_, m = call(t, mux, "GET", "/v1/ugc/live?uids=42", "")
	st := m["status"].(map[string]any)["42"].(map[string]any)
	if st["live"] != true || st["online"] != 77.0 || st["since"] != "2025-01-02T00:00" || st["cover"] != "https://k/k.jpg" || st["uid"] != "42" {
		t.Errorf("live status: %v", st)
	}
	if code, m := call(t, mux, "GET", "/v1/ugc/live", ""); code != 400 || m["error"] != "需要 q 或 uids" {
		t.Errorf("live without q: %d %v", code, m)
	}

	// comments: two pages
	_, m = call(t, mux, "GET", "/v1/ugc/comments?id=abcdefg&limit=5", "")
	cm := m["items"].([]any)
	if len(cm) != 2 || cm[0].(map[string]any)["text"] != "nice T1" || cm[1].(map[string]any)["text"] != "nice T2" || cm[0].(map[string]any)["likes"] != "12" || cm[0].(map[string]any)["replies"] != 3.0 {
		t.Errorf("comments: %v", cm)
	}

	// transcript: uploaded zh track over the auto one; search and read-from
	code, m = call(t, mux, "GET", "/v1/ugc/transcript?id=abcdefg", "")
	if code != 200 || m["lang"] != "zh-Hant" || m["title"] != "T" || m["lengthSec"] != 120.0 || m["total"] != 2.0 || len(m["langs"].([]any)) != 3 {
		t.Fatalf("transcript: %d %v", code, m)
	}
	if lines := m["lines"].([]any); lines[0].(map[string]any)["text"] != "龙猫来了" || lines[1].(map[string]any)["text"] != "下一 句&" {
		t.Errorf("transcript lines: %v", lines)
	}
	_, m = call(t, mux, "GET", "/v1/ugc/transcript?id=abcdefg&q=%E4%B8%8B%E4%B8%80", "")
	if m["hits"] != 1.0 || m["results"].([]any)[0].(map[string]any)["at"] != "0:01:05" {
		t.Errorf("transcript search: %v", m)
	}

	for path, want := range map[string]int{
		"/v1/ugc/search?site=x&q=a":                 400,
		"/v1/ugc/search?site=youtube":               400,
		"/v1/ugc/search?site=youtube&q=a&sort=x":    400,
		"/v1/ugc/comments?id=a":                     400,
		"/v1/ugc/comments?site=bilibili&id=abcdefg": 400,
		"/v1/ugc/transcript?id=abcdefg&from=-1":     400,
		"/v1/ugc/live?uids=1,a":                     400,
	} {
		if code, m := call(t, mux, "GET", path, ""); code != want {
			t.Errorf("%s: %d %v", path, code, m)
		}
	}
}
