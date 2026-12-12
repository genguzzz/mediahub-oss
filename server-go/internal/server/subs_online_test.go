package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/genguzzz/mediahub-oss/server-go/internal/subsearch"
)

const fakeCid = "05327D18D580D5D3AD78B4854B11B5CDA4F055EA"

// The /v1/subs routes against a fake 迅雷 (search + a GBK .srt file); no Emby, no 射手网 token.
func TestOnlineSubRoutes(t *testing.T) {
	gbk, _ := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("1\n00:01:02,000 --> 00:01:03,000\n直升机撒钱\n\n2\n00:01:05,000 --> 00:01:06,000\n下一句\n"))
	up := http.NewServeMux()
	up.HandleFunc("/xunlei", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{
			map[string]any{"cid": fakeCid, "ext": "srt", "name": r.URL.Query().Get("name") + ".srt", "languages": []string{"简体"}},
		}})
	})
	up.HandleFunc("/files/05/32/"+fakeCid+".srt", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(gbk) })
	srv := httptest.NewServer(up)
	defer srv.Close()

	s, mux := testServer(t)
	s.Online = subsearch.New("")
	s.Online.XunleiAPI, s.Online.XunleiFiles = srv.URL+"/xunlei", srv.URL+"/files"
	s.Online.GitHubAPI = srv.URL + "/gh" // never asked: not anime

	code, m := call(t, mux, "GET", "/v1/subs/search?q=%E9%BE%99%E7%8C%AB&season=1&episode=3", "")
	res, _ := m["results"].([]any)
	if code != 200 || m["query"] != "龙猫" || m["season"] != 1.0 || m["episode"] != 3.0 || len(res) != 1 {
		t.Fatalf("search: %d %v", code, m)
	}
	first := res[0].(map[string]any)
	if first["source"] != "xunlei:"+fakeCid+".srt" || first["provider"] != "xunlei" || first["match"] != "episode" || first["name"] != "龙猫 S01E03.srt" {
		t.Errorf("result: %v", first)
	}
	if _, ok := m["errors"].(map[string]any); !ok {
		t.Errorf("errors missing: %v", m)
	}

	// the file, as UTF-8
	req := httptest.NewRequest("GET", "/v1/subs/file?path=xunlei:"+fakeCid+".srt", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "直升机撒钱") || rec.Header().Get("content-type") != "application/x-subrip; charset=utf-8" {
		t.Fatalf("file: %d %q %q", rec.Code, rec.Header().Get("content-type"), rec.Body.String())
	}

	code, m = call(t, mux, "GET", "/v1/subs/read?path=xunlei:"+fakeCid+".srt&q=%E6%92%92%E9%92%B1", "")
	if code != 200 || m["hits"] != 1.0 || m["total"] != 2.0 {
		t.Fatalf("read q: %d %v", code, m)
	}
	code, m = call(t, mux, "GET", "/v1/subs/read?path=xunlei:"+fakeCid+".srt&from=64&limit=5", "")
	if lines, _ := m["lines"].([]any); code != 200 || len(lines) != 1 || lines[0].(map[string]any)["at"] != "0:01:05" {
		t.Fatalf("read from: %d %v", code, m)
	}

	for path, want := range map[string]int{
		"/v1/subs/search":                400, // neither q nor embyId
		"/v1/subs/search?embyId=a-b":     400,
		"/v1/subs/search?q=x&episode=-1": 400,
		"/v1/subs/search?embyId=abc":     503, // no Emby user session in the test
		"/v1/subs/files?source=assrt:12": 503, // no ASSRT_TOKEN
		"/v1/subs/files?source=xunlei:1": 400,
		"/v1/subs/file?path=assrt:12":    400, // a pack can't be read
		"/v1/subs/read?path=/etc/passwd": 404,
		"/v1/subs/read?path=x&limit=500": 400,
	} {
		if code, m := call(t, mux, "GET", path, ""); code != want {
			t.Errorf("%s: %d %v", path, code, m)
		}
	}
}
