package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

func TestDecodeSubtitle(t *testing.T) {
	want := "1\n00:00:01,000 --> 00:00:02,000\n你好，世界\n"
	gbk, _ := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(want))
	bom := append([]byte{0xef, 0xbb, 0xbf}, want...)
	le := []byte{0xff, 0xfe}
	be := []byte{0xfe, 0xff}
	for _, r := range want {
		le = append(le, byte(r), byte(r>>8))
		be = append(be, byte(r>>8), byte(r))
	}
	for name, in := range map[string][]byte{"utf8": []byte(want), "bom": bom, "gbk": gbk, "utf16le": le, "utf16be": be} {
		if got := string(decodeSubtitle(in)); got != want {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

func TestEpOf(t *testing.T) {
	cases := map[string]*epNum{
		"Show.S02E05.1080p.mkv":                 {2, 5},
		"[Group] Show - 03 [1080p].ass":         {-1, 3},
		"Show 第12集.srt":                         {-1, 12},
		"[VCB] Show [12(24)][Ma10p].mkv":        {-1, 12},
		"Show.07.chs.ass":                       {-1, 7},
		"Brotherhood 64 END [BD 1080p].mkv":     {-1, 64},
		"Show NCOP 01 [BD].mkv":                 nil,
		"[DB]Koyomimonogatari_-_03_(10bit).mkv": {-1, 3},
	}
	for name, want := range cases {
		got := epOf(name)
		if (got == nil) != (want == nil) || got != nil && *got != *want {
			t.Errorf("%s: got %v want %v", name, got, want)
		}
	}
}

func testServer(t *testing.T) (*S, *http.ServeMux) {
	dir := t.TempDir()
	cfg := &config.Config{DataDir: dir, EmbyLibRoot: "/media/library", LibOLRoot: "/library", MediaRoot: "/115/Emby"}
	s := &S{Cfg: cfg, Emby: emby.New("", "", "", "", ""), OL: clients.NewOpenList("", "", "", ""), C115: clients.NewCloud115("", ""),
		QB: clients.NewQBit("", "", ""), Prow: &indexer.Prowlarr{}, TMDb: tmdb.New("", "", "")}
	mux := http.NewServeMux() // registering also checks the patterns do not conflict
	s.registerEmby(mux)
	s.registerDownloaders(mux)
	s.registerMisc(mux)
	return s, mux
}

func call(t *testing.T, mux *http.ServeMux, method, path, body string) (int, map[string]any) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var m map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &m)
	return rec.Code, m
}

func TestRoutes(t *testing.T) {
	s, mux := testServer(t)
	if code, m := call(t, mux, "GET", "/v1/qb", ""); code != 503 || !strings.Contains(m["error"].(string), "qBittorrent") {
		t.Errorf("qb: %d %v", code, m)
	}
	if code, _ := call(t, mux, "GET", "/v1/qb?filter=bogus", ""); code != 400 {
		t.Errorf("qb filter: %d", code)
	}
	if code, m := call(t, mux, "GET", "/v1/ai/settings", ""); code != 200 || m["configured"] != false {
		t.Errorf("ai settings: %d %v", code, m)
	}
	if code, _ := call(t, mux, "POST", "/v1/ai/chat", "{}"); code != 501 {
		t.Errorf("ai chat: %d", code)
	}
	if code, m := call(t, mux, "GET", "/v1/system/status", ""); code != 200 || len(m["deps"].([]any)) != 8 {
		t.Errorf("status: %d %v", code, m)
	}
	if code, m := call(t, mux, "GET", "/v1/drive/list?path=/etc", ""); code != 200 || m["ok"] != false {
		t.Errorf("drive: %d %v", code, m)
	}
	if code, _ := call(t, mux, "GET", "/v1/subs/file?path=/etc/passwd", ""); code != 404 {
		t.Errorf("subs file: %d", code)
	}

	// events
	if code, _ := call(t, mux, "POST", "/v1/events", `{"events":[{"e":"play_timeline","t":"2026-01-01T00:00:00Z","s":"x","p":{"frame":900,"container":"mkv"}},{"e":"open","t":"t","s":"x","p":{"ok":false}}]}`); code != 200 {
		t.Fatalf("events: %d", code)
	}
	if code, m := call(t, mux, "GET", "/admin/events", ""); code != 200 || m["total"].(float64) != 2 {
		t.Errorf("admin events: %d %v", code, m)
	}
	if code, m := call(t, mux, "GET", "/admin/playstats?days=1", ""); code != 200 || m["overall"].(map[string]any)["plays"].(float64) != 1 {
		t.Errorf("playstats: %d %v", code, m)
	}
	if code, _ := call(t, mux, "POST", "/v1/events", `{"events":[{"e":"x","t":"t","s":"s","p":{"a":{"b":1}}}]}`); code != 400 {
		t.Errorf("bad event prop: %d", code)
	}

	// logs
	code, m := call(t, mux, "POST", "/v1/logs", `{"log":"a\nhello b\nc","meta":{"v":"1"}}`)
	if code != 200 {
		t.Fatalf("log: %d", code)
	}
	id := m["id"].(string)
	req := httptest.NewRequest("GET", "/admin/logs/"+id+"?grep=HELLO", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Body.String() != "hello b\n" {
		t.Errorf("log grep: %q", rec.Body.String())
	}

	// feedback
	code, m = call(t, mux, "POST", "/v1/feedback", `{"kinds":["缺集"],"item":{"title":"T","tmdbid":12}}`)
	if code != 200 {
		t.Fatalf("feedback: %d %v", code, m)
	}
	fid := m["id"].(string)
	if code, _ := call(t, mux, "POST", "/v1/feedback/"+fid, `{"status":"done","note":"ok"}`); code != 200 {
		t.Errorf("feedback update: %d", code)
	}
	if _, m := call(t, mux, "GET", "/v1/feedback?status=done", ""); len(m["items"].([]any)) != 1 {
		t.Errorf("feedback list: %v", m)
	}
	if _, m := call(t, mux, "GET", "/admin/feedback", ""); m["byLibrary"].(map[string]any)["?"].(float64) != 1 {
		t.Errorf("admin feedback: %v", m)
	}
	if code, _ := call(t, mux, "POST", "/v1/feedback", `{"kinds":["nope"],"item":{"title":"T"}}`); code != 400 {
		t.Errorf("feedback bad kind: %d", code)
	}
	if _, err := os.Stat(filepath.Join(s.Cfg.DataDir, "feedback", fid+".json")); err != nil {
		t.Error(err)
	}
	if s.libOL("/media/library/电影/a.strm") != "/library/电影/a.strm" || s.libOL("/other/a") != "" {
		t.Error("libOL")
	}
}

// System status needs nothing but the services themselves (no MoviePilot row); a service that is not configured
// names the env keys to set; a configured one is asked directly.
func TestSystemStatusRows(t *testing.T) {
	_, mux := testServer(t)
	code, m := call(t, mux, "GET", "/v1/system/status", "")
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	want := map[string]string{"Emby": "EMBY_API_KEY", "OpenList": "OPENLIST_PASS", "115": "COOKIE_115", "qBittorrent": "QB_URL",
		"Prowlarr": "PROWLARR_API_KEY", "TMDb": "TMDB_API_KEY", "FlareSolverr": "FLARESOLVERR_URL", "通知（Telegram）": "NOTIFY_TELEGRAM_TOKEN"}
	deps := m["deps"].([]any)
	if len(deps) != len(want) {
		t.Fatalf("rows %v", deps)
	}
	for _, d := range deps {
		row := d.(map[string]any)
		name := row["name"].(string)
		if strings.Contains(strings.ToLower(name), "moviepilot") {
			t.Fatalf("MoviePilot row: %v", row)
		}
		if key, ok := want[name]; !ok || !strings.HasPrefix(row["error"].(string), "未配置：设置 ") || !strings.Contains(row["error"].(string), key) {
			t.Errorf("%s: %v", name, row)
		}
	}
}
