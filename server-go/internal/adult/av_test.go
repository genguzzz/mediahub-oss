package adult

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/testfake"
)

// fakeMDC: MDC's manual jobs and task list. A job "scrapes" at once: the inbox strm is linked into
// /media/library/<actor>/<code>/<code>.strm (MDC organises with hard links, so the inbox keeps its copy).
type fakeMDC struct {
	mu    sync.Mutex
	w     *testfake.World
	tasks []map[string]any
	jobs  [][]string
	fail  string // a file name MDC fails on
}

func (m *fakeMDC) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	switch r.URL.Path {
	case "/api/manual-jobs":
		var b struct {
			Pathes []string `json:"pathes"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		m.jobs = append(m.jobs, b.Pathes)
		for _, p := range b.Pathes {
			name := strings.TrimPrefix(p, "/media/download/")
			code := strings.TrimSuffix(name, ".strm")
			t := map[string]any{"id": len(m.tasks) + 1, "source_path": p, "status": 2, "created_at": time.Now().Format(time.RFC3339),
				"target_path": "/media/library/女优A/" + code + "/" + code + ".strm", "actors": "女优A", "title": "标题"}
			if name == m.fail {
				t["status"], t["target_path"], t["error_message"] = -1, "", "番号没找到"
			} else if b, ok := m.w.File("/library/AV/download/" + name); ok {
				m.w.Put("/library/AV/library/女优A/"+code+"/"+code+".strm", b)
			}
			m.tasks = append(m.tasks, t)
		}
		rw.Write([]byte(`{"ok":true}`))
	case "/api/tasks":
		json.NewEncoder(rw).Encode(map[string]any{"data": m.tasks})
	default:
		http.NotFound(rw, r)
	}
}

func newAV(t *testing.T) (*pipeline.Pipeline, *AV, *testfake.World, *fakeMDC) {
	t.Helper()
	w := testfake.New()
	t.Cleanup(w.Close)
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg := &config.Config{MediaRoot: "/115/Emby", LibOLRoot: "/library", EmbyLibRoot: "/media/library", BufferLocal: "/downloads/buf", BufferOL: w.BufferOL, BufferMaxGB: 20}
	c115 := clients.NewCloud115("UID=1_A1_2; CID=x", "")
	c115.SetHTTPClient(w.Client115())
	ol := clients.NewOpenList(w.OpenList.URL, "admin", "pass", "http://openlist.public")
	em := emby.New("", "", "", "", cfg.EmbyLibRoot)
	p := pipeline.New(pipeline.Deps{Cfg: cfg, St: st, Emby: em, OL: ol, C115: c115, QB: clients.NewQBit(w.QB.URL, "u", "p"), Policy: policy.Default})
	mdc := &fakeMDC{w: w}
	srv := httptest.NewServer(mdc)
	t.Cleanup(srv.Close)
	return p, NewAV(p, ol, c115, em, srv.URL), w, mdc
}

const hashAV = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// magnet → 115 → <番号>.strm in MDC's inbox → MDC job → 115 file moved under AV/<演员>/<番号>/, strm rewritten.
func TestAVThroughMDC(t *testing.T) {
	p, a, w, mdc := newAV(t)
	ctx := context.Background()
	res := a.Add(ctx, []string{"magnet:?xt=urn:btih:" + hashAV + "&dn=EBWH-374"}, false, true)
	if len(res) != 1 || res[0]["ok"] != true || res[0]["code"] != "EBWH-374" {
		t.Fatalf("add: %v", res)
	}
	w.Finish115(hashAV, "EBWH-374", map[string][]byte{"EBWH-374-C.mp4": []byte(strings.Repeat("v", 5000)), "ad.mp4": []byte("x")})
	p.Run(ctx) // strm in the inbox, then (same round) handed to MDC
	tk := p.Get(hashAV)
	if tk.Status != "done" || tk.Meta.Str("strm") != "EBWH-374-C.strm" {
		t.Fatalf("after finish: status %s meta %v (fail %q, strm errors %d)", tk.Status, tk.Meta, tk.FailReason, tk.StrmErrors)
	}
	if len(mdc.jobs) != 1 || mdc.jobs[0][0] != "/media/download/EBWH-374-C.strm" {
		t.Fatalf("MDC jobs: %v", mdc.jobs)
	}
	a.Round(ctx) // MDC's result → organise
	tk = p.Get(hashAV)
	if tk.Emby <= 0 || tk.Meta.Str("mdc") != "done" {
		t.Fatalf("not organised: emby %d meta %v", tk.Emby, tk.Meta)
	}
	moved := "/115/Emby/AV/女优A/EBWH-374-C/EBWH-374-C.mp4"
	if _, ok := w.File(moved); !ok {
		t.Fatalf("115 file not moved: %v", w.List("/115/Emby"))
	}
	b, ok := w.File("/library/AV/library/女优A/EBWH-374-C/EBWH-374-C.strm")
	if !ok || !strings.Contains(string(b), "/d/115/Emby/AV/") {
		t.Fatalf("library strm %q", b)
	}
	if _, ok := w.File("/library/AV/download/EBWH-374-C.strm"); ok {
		t.Fatal("inbox copy left behind (MDC would scrape it again)")
	}
	if stage, _, failed := pipeline.Steps(tk); stage != "已入库" || failed {
		t.Fatalf("stage %q failed %v", stage, failed)
	}
}

// MDC fails → the task shows it (scrape-failed); 重新刮削 sends it again.
func TestAVScrapeFailedAndRetry(t *testing.T) {
	p, a, w, mdc := newAV(t)
	ctx := context.Background()
	mdc.fail = "JUR-061.strm"
	a.Add(ctx, []string{"magnet:?xt=urn:btih:" + hashAV + "&dn=JUR-061"}, false, true)
	w.Finish115(hashAV, "JUR-061.mp4", map[string][]byte{"JUR-061.mp4": []byte(strings.Repeat("v", 5000))})
	p.Run(ctx)
	a.Round(ctx)
	tk := p.Get(hashAV)
	if tk.Status != "scrape-failed" || !strings.Contains(tk.FailReason, "番号没找到") {
		t.Fatalf("status %s reason %q", tk.Status, tk.FailReason)
	}
	if stage, steps, failed := pipeline.Steps(tk); !failed || steps[4].State != "error" || !strings.Contains(stage, "MDC") {
		t.Fatalf("view: %q %v %v", stage, steps[4], failed)
	}
	mdc.fail = ""
	if n, err := a.Retry(ctx, ""); err != nil || n != 1 {
		t.Fatalf("retry %d %v", n, err)
	}
	time.Sleep(200 * time.Millisecond) // Retry runs a round in the background; wait for it, then one more
	a.Round(ctx)
	a.Round(ctx)
	if tk = p.Get(hashAV); tk.Emby <= 0 {
		t.Fatalf("after retry: status %s meta %v", tk.Status, tk.Meta)
	}
}

// An inbox file no task knows is listed, not touched, until 重新刮削 adopts it.
func TestAVOrphanAdoptedOnRequest(t *testing.T) {
	p, a, w, mdc := newAV(t)
	ctx := context.Background()
	w.Put("/115/Emby/下载/old/EBWH-374.mp4", []byte(strings.Repeat("v", 5000)))
	w.Put("/library/AV/download/EBWH-374.strm", []byte("http://openlist.public/d/115/Emby/%E4%B8%8B%E8%BD%BD/old/EBWH-374.mp4"))
	if rows := a.Rows(ctx); len(rows) != 1 || rows[0]["key"] != "inbox:EBWH-374.strm" {
		t.Fatalf("rows %v", rows)
	}
	a.Round(ctx)
	if len(mdc.jobs) != 0 {
		t.Fatal("an orphan was sent to MDC without being asked")
	}
	if n, err := a.Retry(ctx, "EBWH-374.strm"); err != nil || n != 1 {
		t.Fatalf("adopt %d %v", n, err)
	}
	time.Sleep(200 * time.Millisecond)
	a.Round(ctx)
	h := orphanKey("EBWH-374.strm")
	tk := p.Get(h)
	if tk == nil || tk.Emby <= 0 {
		t.Fatalf("adopted task %+v", tk)
	}
	if _, ok := w.File("/115/Emby/AV/女优A/EBWH-374/EBWH-374.mp4"); !ok {
		t.Fatalf("not moved: %v", w.List("/115/Emby"))
	}
	if _, ok := w.File("/115/Emby/下载/old"); ok {
		t.Fatal("the emptied torrent folder should go")
	}
	if rows := a.Rows(ctx); len(rows) != 0 {
		t.Fatalf("still listed: %v", rows)
	}
}
