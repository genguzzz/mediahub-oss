package catalog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
)

// ---------- 里番 library matching (server/test/hentaiMatch.test.ts) ----------

type fakeEmby map[string]any

func (f fakeEmby) Get(_ context.Context, p string, _ url.Values, out any) error {
	b, _ := json.Marshal(f[p])
	return json.Unmarshal(b, out)
}

func hentaiMatcher(t *testing.T) func(string) string {
	lib := &hentaiLibrary{em: fakeEmby{
		"/Library/VirtualFolders": []map[string]string{{"Name": "里番", "ItemId": "lib"}},
		"/Items": map[string]any{"Items": []map[string]string{
			{"Id": "s1", "Name": "姐妹调教饲育者", "OriginalTitle": "シスターブリーダー"},
			{"Id": "s2", "Name": "楓与铃", "OriginalTitle": "らぶみー「楓と鈴」THE ANIMATION"},
			{"Id": "s3", "Name": "OVA", "OriginalTitle": ""}, // too short to match by name
		}},
	}}
	m, err := lib.matcher()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func titles(t ...string) string {
	for i := range t {
		t[i] = normTitle(t[i])
	}
	return strings.Join(t, "|")
}

func TestHentaiTraditionalMatchesSimplified(t *testing.T) {
	if got := hentaiMatcher(t)(titles("姐妹調教飼育者 5 [中文字幕]")); got != "s1" {
		t.Fatalf("got %q", got)
	}
}

func TestHentaiJapaneseTitleMatches(t *testing.T) {
	m := hentaiMatcher(t)
	if got := m(titles("OVA シスターブリーダー ＃5")); got != "s1" {
		t.Fatalf("got %q", got)
	}
	if got := m(titles("らぶみー「楓と鈴」 2")); got != "s2" {
		t.Fatalf("got %q", got)
	}
}

func TestHentaiShortAndUnknownDontMatch(t *testing.T) {
	m := hentaiMatcher(t)
	for _, s := range []string{"OVA 某某某 1", "完全不同的作品 1"} {
		if got := m(titles(s)); got != "" {
			t.Fatalf("%s matched %q", s, got)
		}
	}
}

func TestEpisodeAndHelpers(t *testing.T) {
	for in, want := range map[string]int{"姐妹 ＃6": 6, "Title 3 [中文字幕]": 3, "No number": 1, "#12 x": 12} {
		if got := epOf(in); got != want {
			t.Errorf("epOf(%q) = %d, want %d", in, got, want)
		}
	}
	if got := thousands(1234567); got != "1,234,567" {
		t.Errorf("thousands = %s", got)
	}
	if got := avIntro(" T ", []string{"A", "B"}, "S", 120, []string{"x"}); got != "T\n\nA、B 主演，S 出品，片长 120 分钟。类别：x。" {
		t.Errorf("avIntro = %q", got)
	}
}

// ---------- page cache rules (server/test/catalogCache.test.ts) ----------

func TestPageCache(t *testing.T) {
	egress.Configure("javdb=direct", "", t.TempDir())
	MinInterval.Plain = 80 * time.Millisecond
	RetryWaits = []time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
	var hits, flaky atomic.Int32
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if flaky.Load() > 0 {
			flaky.Add(-1)
			w.WriteHeader(502)
			fmt.Fprint(w, "bad gateway")
			return
		}
		if fail.Load() {
			w.WriteHeader(500)
			fmt.Fprint(w, "down")
			return
		}
		fmt.Fprintf(w, "page %d", n)
	}))
	defer srv.Close()
	u := srv.URL + "/list"
	get := func(u string) (string, error) { return proxied(u, "", egress.Javdb, nil) }

	// requests inside the minimum interval share one fetch
	var wg sync.WaitGroup
	got := make([]string, 3)
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i], _ = get(u) }()
	}
	wg.Wait()
	if hits.Load() != 1 || got[0] != "page 1" || got[1] != "page 1" || got[2] != "page 1" {
		t.Fatalf("shared fetch: hits %d, %v", hits.Load(), got)
	}
	if s, _ := get(u); s != "page 1" || hits.Load() != 1 {
		t.Fatalf("cached: %s", s)
	}

	// after the interval the page is fetched again
	time.Sleep(120 * time.Millisecond)
	if s, _ := get(u); s != "page 2" {
		t.Fatalf("refetch: %s", s)
	}

	// a failed refetch answers with the last good copy, and the failure is not cached
	time.Sleep(120 * time.Millisecond)
	fail.Store(true)
	if s, err := get(u); s != "page 2" || err != nil || hits.Load() != 3 {
		t.Fatalf("last good: %s %v hits %d", s, err, hits.Load())
	}
	fail.Store(false)
	if s, _ := get(u); s != "page 4" {
		t.Fatalf("failure cached: %s", s)
	}

	// a brief 502 is retried; a lasting one says the site is temporarily down
	flaky.Store(1)
	if s, err := get(u + "?flaky"); err != nil || !strings.HasPrefix(s, "page ") {
		t.Fatalf("retry: %s %v", s, err)
	}
	flaky.Store(5)
	if _, err := get(u + "?down"); err == nil || !strings.Contains(err.Error(), "站点暂时不可用（502）") {
		t.Fatalf("lasting 502: %v", err)
	}
	flaky.Store(0)

	// no copy yet: the failure is reported
	fail.Store(true)
	if _, err := get(u + "?other"); err == nil || !strings.Contains(err.Error(), "页面返回 500") {
		t.Fatalf("no copy: %v", err)
	}
}

// ---------- HTML parsing ----------

func TestHanime1Cards(t *testing.T) {
	html := `<a href="https://hanime1.me/watch?v=12"><img src="https://vdownload.hembed.com/image/thumbnail/12.jpg"><div class="title">姐妹 ＃1</div><i>thumb_up</i> 95%</a>` +
		`<a href="https://hanime1.me/watch?v=13">` + strings.Repeat("x", 1700) + `</a>`
	cards := h1Cards(html)
	if len(cards) != 1 || cards[0].ID != "12" || cards[0].Title != "姐妹 ＃1" || cards[0].PosterAspect == 0 || *cards[0].Rating != 9.5 {
		t.Fatalf("cards %+v", cards)
	}
}
