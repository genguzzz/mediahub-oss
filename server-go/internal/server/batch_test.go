package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/notify"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/search"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subscribe"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

// flowServer: the server wired to the fakes (TMDb, Prowlarr, 115, OpenList, Telegram), with the batch and
// maintenance routes.
func flowServer(t *testing.T) (*S, *http.ServeMux, *testfake.World) {
	t.Helper()
	w := testfake.New()
	t.Cleanup(w.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{DataDir: t.TempDir(), MediaRoot: "/115/Emby", LibOLRoot: "/library", EmbyLibRoot: "/media/library", BufferOL: w.BufferOL}
	c115 := clients.NewCloud115("UID=1_A1_2", "")
	c115.SetHTTPClient(w.Client115())
	s := &S{Cfg: cfg, St: st, Emby: emby.New("", "", "", "", cfg.EmbyLibRoot), OL: clients.NewOpenList(w.OpenList.URL, "admin", "pass", "http://openlist.public"),
		C115: c115, QB: clients.NewQBit("", "", ""), Prow: &indexer.Prowlarr{URL: w.Prowlarr.URL, Key: "key"}, TMDb: tmdb.New(w.TMDb.URL, "k", "zh-CN")}
	s.Notify = notify.New(testfake.TelegramToken, "-1001", "")
	s.Notify.SetAPI(w.Telegram.URL)
	s.Search = search.New(search.Deps{Prowlarr: s.Prow, TMDb: s.TMDb, Policy: s.Policy, Have: s.have})
	s.Pipe = pipeline.New(pipeline.Deps{Cfg: cfg, St: st, Emby: s.Emby, OL: s.OL, C115: s.C115, QB: s.QB, Policy: s.Policy, Notify: s.Notify})
	s.Subs = subscribe.New(subscribe.Deps{St: st, TMDb: s.TMDb, Search: s.Search, Pipe: s.Pipe, Have: s.have})
	mux := http.NewServeMux()
	s.registerBatch(mux)
	s.registerMaint(mux)
	return s, mux, w
}

func waitJob(t *testing.T, mux *http.ServeMux, job string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_, m := call(t, mux, "GET", "/v1/ingest/auto/"+job, "")
		if m["status"] == "done" {
			return m
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("job did not finish")
	return nil
}

func ago(days int) string { return time.Now().AddDate(0, 0, -days).Format("2006-01-02") }

// 自动入库 answers in the plugin's batch shape (status, results[].seasons[].action / chosen), which the app and the
// web UI read; an aired season is downloaded, an airing one subscribed, and the owner gets the summary.
func TestAutoIngestBatch(t *testing.T) {
	s, mux, w := flowServer(t)
	w.AddTV(701, "Batch Show", "Batch Show", ago(400), map[int]int{1: 4})
	w.AddTV(702, "Airing Show", "Airing Show", ago(14), map[int]int{1: 12})
	w.AddRelease(testfake.Release{Title: "Batch.Show.S01.1080p.WEB-DL.H265-GRP", Hash: strings.Repeat("a", 40), Size: 8e9})
	code, m := call(t, mux, "POST", "/v1/ingest/auto", `{"items":[{"tmdbid":701,"type":"tv"},{"tmdbid":702,"type":"tv"}]}`)
	if code != 200 || m["ok"] != true {
		t.Fatalf("start %d %v", code, m)
	}
	j := waitJob(t, mux, m["job"].(string))
	res := j["results"].([]any)
	first := res[0].(map[string]any)
	s1 := first["seasons"].([]any)[0].(map[string]any)
	if s1["action"] != "已提交 1/1 个下载" || s1["chosen"].([]any)[0].(map[string]any)["title"] != "Batch.Show.S01.1080p.WEB-DL.H265-GRP" {
		t.Fatalf("aired season: %v", s1)
	}
	if tk := s.Pipe.Get(strings.Repeat("a", 40)); tk == nil || tk.Meta.Map("pick")["by"] != "auto" {
		t.Fatalf("task %+v", tk)
	}
	second := res[1].(map[string]any)["seasons"].([]any)[0].(map[string]any)
	if !strings.HasPrefix(second["action"].(string), "已订阅 #") {
		t.Fatalf("airing season: %v", second)
	}
	if len(s.Subs.List()) != 1 {
		t.Fatalf("subscriptions %v", s.Subs.List())
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(strings.Join(w.Messages(), "\n"), "📋 批量入库完成（2 部") {
		time.Sleep(20 * time.Millisecond)
	}
	if all := strings.Join(w.Messages(), "\n"); !strings.Contains(all, "📋 批量入库完成（2 部") || !strings.Contains(all, "S1 已提交 1/1 个下载") ||
		strings.Contains(all, "开始下载") { // a batch pick is in the summary only
		t.Fatalf("messages %q", w.Messages())
	}
}

// dry_run reports the pick without submitting; mode subscribe only subscribes.
func TestAutoIngestDryRunAndSubscribe(t *testing.T) {
	s, mux, w := flowServer(t)
	w.AddTV(703, "Dry Show", "Dry Show", ago(400), map[int]int{1: 4})
	w.AddRelease(testfake.Release{Title: "Dry.Show.S01.1080p.WEB-DL.H265-GRP", Hash: strings.Repeat("b", 40), Size: 8e9})
	_, m := call(t, mux, "POST", "/v1/ingest/auto", `{"tmdbid":703,"type":"tv","dry_run":true}`)
	j := waitJob(t, mux, m["job"].(string))
	s1 := j["results"].([]any)[0].(map[string]any)["seasons"].([]any)[0].(map[string]any)
	if s1["action"] != "dry-run" || len(s1["chosen"].([]any)) != 1 || s.Pipe.Get(strings.Repeat("b", 40)) != nil {
		t.Fatalf("dry run: %v", s1)
	}
	_, m = call(t, mux, "POST", "/v1/ingest/auto", `{"tmdbid":703,"type":"tv","mode":"subscribe"}`)
	j = waitJob(t, mux, m["job"].(string))
	s1 = j["results"].([]any)[0].(map[string]any)["seasons"].([]any)[0].(map[string]any)
	if !strings.Contains(s1["action"].(string), "订阅") || len(s.Subs.List()) != 1 {
		t.Fatalf("subscribe: %v", s1)
	}
	if code, _ := call(t, mux, "POST", "/v1/ingest/auto", `{"tmdbid":703,"type":"tv","mode":"bogus"}`); code != 400 {
		t.Fatalf("bad mode %d", code)
	}
}

// An airing season already subscribed from a later start (the auto-subscribe helper's merged cour at 13) is not
// subscribed a second time from 1.
func TestAutoIngestKeepsExistingSubscription(t *testing.T) {
	s, mux, w := flowServer(t)
	w.AddTV(704, "Cour Show", "Cour Show", ago(140), map[int]int{1: 24})
	one := 1
	if _, err := s.Subs.Create(t.Context(), 704, "tv", "Cour Show", "", &one, 13); err != nil {
		t.Fatal(err)
	}
	_, m := call(t, mux, "POST", "/v1/ingest/auto", `{"tmdbid":704,"type":"tv","mode":"subscribe"}`)
	j := waitJob(t, mux, m["job"].(string))
	s1 := j["results"].([]any)[0].(map[string]any)["seasons"].([]any)[0].(map[string]any)
	if !strings.HasPrefix(s1["action"].(string), "已有订阅 #") || len(s.Subs.List()) != 1 {
		t.Fatalf("action %v; subscriptions %v", s1["action"], s.Subs.List())
	}
}

// A new job drops finished jobs older than a day; running and recent ones stay.
func TestAutoJobsPruned(t *testing.T) {
	old := time.Now().Add(-25 * time.Hour).Unix()
	autoJobs.Store("0000aaaa", &autoJob{ID: "0000aaaa", Status: "done", Finished: old})
	autoJobs.Store("0000bbbb", &autoJob{ID: "0000bbbb", Status: "running", Started: old})
	autoJobs.Store("0000cccc", &autoJob{ID: "0000cccc", Status: "done", Finished: time.Now().Unix()})
	t.Cleanup(func() {
		for _, k := range []string{"0000aaaa", "0000bbbb", "0000cccc"} {
			autoJobs.Delete(k)
		}
	})
	pruneAutoJobs(time.Now().Add(-24 * time.Hour).Unix())
	for k, want := range map[string]bool{"0000aaaa": false, "0000bbbb": true, "0000cccc": true} {
		if _, ok := autoJobs.Load(k); ok != want {
			t.Errorf("%s kept=%v", k, ok)
		}
	}
}

// Emby failing: the season is reported as unreadable and nothing is downloaded (an empty library would mean
// re-downloading the whole season).
func TestAutoIngestEmbyError(t *testing.T) {
	s, mux, w := flowServer(t)
	down := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { rw.WriteHeader(500) }))
	t.Cleanup(down.Close)
	s.Emby = emby.New(down.URL, "key", "", "", s.Cfg.EmbyLibRoot)
	w.AddTV(705, "Emby Down", "Emby Down", ago(400), map[int]int{1: 4})
	w.AddRelease(testfake.Release{Title: "Emby.Down.S01.1080p.WEB-DL.H265-GRP", Hash: strings.Repeat("c", 40), Size: 8e9})
	_, m := call(t, mux, "POST", "/v1/ingest/auto", `{"tmdbid":705,"type":"tv"}`)
	j := waitJob(t, mux, m["job"].(string))
	s1 := j["results"].([]any)[0].(map[string]any)["seasons"].([]any)[0].(map[string]any)
	if !strings.HasPrefix(s1["action"].(string), "未能读取 Emby") || s.Pipe.Get(strings.Repeat("c", 40)) != nil {
		t.Fatalf("action %v", s1["action"])
	}
}

// /v1/policy merges and stores; reset drops it. /v1/overrides set / list / delete; /v1/pipeline/{hash}/meta.
func TestMaintRoutes(t *testing.T) {
	s, mux, _ := flowServer(t)
	code, m := call(t, mux, "POST", "/v1/policy", `{"policy":{"min_score":40,"weights":{"hevc":30}}}`)
	if code != 200 || m["stored"] != true {
		t.Fatalf("set %d %v", code, m)
	}
	p := s.Policy()
	if p.MinScore != 40 || p.Weights["hevc"] != 30 || p.Weights["2160p"] != 24 {
		t.Fatalf("merged policy %+v", p)
	}
	if _, m = call(t, mux, "GET", "/v1/policy", ""); m["policy"].(map[string]any)["min_score"] != 40.0 {
		t.Fatalf("get %v", m)
	}
	if _, m = call(t, mux, "POST", "/v1/policy", `{"reset":true}`); m["stored"] != false || s.Policy().MinScore != 25 {
		t.Fatalf("reset %v", m)
	}
	if code, _ = call(t, mux, "POST", "/v1/overrides", `{"season":1}`); code != 400 {
		t.Fatalf("override without tmdbid %d", code)
	}
	_, m = call(t, mux, "POST", "/v1/overrides", `{"tmdbid":30984,"season":1,"merged_season":2,"ep_offset":40}`)
	ov := m["overrides"].([]any)
	if len(ov) != 1 || ov[0].(map[string]any)["extra"].(map[string]any)["ep_offset"] != 40.0 {
		t.Fatalf("override %v", m)
	}
	if _, m = call(t, mux, "POST", "/v1/overrides", `{"tmdbid":30984,"season":1}`); len(m["overrides"].([]any)) != 0 {
		t.Fatalf("override delete %v", m)
	}
	h := strings.Repeat("c", 40)
	_ = s.St.Put("tasks", h, pipeline.Task{Dir: "/115/Emby/动漫/X [tmdbid=1]/Season 1", Status: "done", Meta: pipeline.Meta{"ep_offset": 3.0}})
	_, m = call(t, mux, "POST", "/v1/pipeline/"+h+"/meta", `{"meta":{"ep_offset":null,"merged_season":1}}`)
	if m["ok"] != true || s.Pipe.Get(h).Meta["ep_offset"] != nil || s.Pipe.Get(h).Meta.IntOr("merged_season", 0) != 1 {
		t.Fatalf("task meta %v", m)
	}
	if code, _ = call(t, mux, "POST", "/v1/pipeline/"+h+"/meta", `{"meta":{"kind":"av"}}`); code != 400 {
		t.Fatalf("kind change allowed: %d", code)
	}
}
