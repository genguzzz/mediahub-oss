package egress

// Cloudflare clearance for proxied sources (server/test/cfClearance.test.ts): a challenged request is solved once
// through the source's FlareSolverr, retried with cf_clearance + the solver's user agent next to the caller's
// cookies, kept for later requests, shared by concurrent requests, and never sent to another host.

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const solverUA = "SolverBrowser/1.0"

type seenReq struct{ url, cookie, ua string }

func TestClearance(t *testing.T) {
	var solves atomic.Int32
	var challengeAlways atomic.Bool
	var mu sync.Mutex
	var seen []seenReq
	okCookie := regexp.MustCompile(`cf_clearance=ok\d`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/v1" {
			n := solves.Add(1)
			var b struct{ URL string }
			_ = json.NewDecoder(r.Body).Decode(&b)
			time.Sleep(30 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok", "solution": map[string]any{"userAgent": solverUA,
				"cookies": []map[string]string{{"name": "cf_clearance", "value": fmt.Sprintf("ok%d", n)}, {"name": "_jdb_session", "value": "anon"}}, "url": b.URL}})
			return
		}
		cookie, ua := r.Header.Get("cookie"), r.Header.Get("user-agent")
		mu.Lock()
		seen = append(seen, seenReq{r.URL.RequestURI(), cookie, ua})
		mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/img") {
			fmt.Fprint(w, "img")
			return
		}
		if r.URL.Path == "/denied" { // a site's own 403 (not Cloudflare): passed through untouched
			w.Header().Set("server", "cloudflare")
			w.WriteHeader(403)
			fmt.Fprint(w, "forbidden by site")
			return
		}
		if challengeAlways.Load() || !okCookie.MatchString(cookie) || ua != solverUA {
			w.Header().Set("server", "cloudflare")
			if strings.HasPrefix(r.URL.Path, "/h1") { // Hanime1 style: block page, no cf-mitigated header
				w.Header().Set("content-type", "text/html")
				w.WriteHeader(403)
				fmt.Fprint(w, "<title>Attention Required! | Cloudflare</title>")
				return
			}
			w.Header().Set("cf-mitigated", "challenge")
			w.WriteHeader(403)
			fmt.Fprint(w, "Just a moment...")
			return
		}
		fmt.Fprintf(w, "page %s", cookie)
	}))
	defer srv.Close()
	site := srv.URL
	dir := t.TempDir()
	t.Setenv("SOURCE_FLARESOLVERR", "javdb="+site+"/v1;hanime1="+site+"/v1")
	Configure("javdb=direct;hanime1=direct", "", dir)
	clrMu.Lock()
	clrs = nil
	clrMu.Unlock()

	body := func(r *http.Response) string {
		b, _ := io.ReadAll(r.Body)
		r.Body.Close()
		return string(b)
	}

	// challenge → one solve → retried with clearance, solver UA and the login cookie
	res, err := ProxiedRaw(site+"/censored", map[string]string{"cookie": "_jdb_session=login"}, Init{}, Javdb)
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("first: %v %v", err, res)
	}
	if got := body(res); got != "page cf_clearance=ok1; _jdb_session=login" || solves.Load() != 1 {
		t.Fatalf("first body %q solves %d", got, solves.Load())
	}
	var kept map[string]clr
	b, _ := os.ReadFile(filepath.Join(dir, "cf-clearance.json"))
	_ = json.Unmarshal(b, &kept)
	// only cf_clearance: the solver's anonymous session must not replace the login
	if kept["javdb"].Cookie != "cf_clearance=ok1" || kept["javdb"].UA != solverUA {
		t.Fatalf("kept %+v", kept)
	}

	// kept clearance is reused without solving
	if res, _ := ProxiedRaw(site+"/rankings", nil, Init{}, Javdb); res.StatusCode != 200 || solves.Load() != 1 {
		t.Fatalf("reuse: %d solves %d", res.StatusCode, solves.Load())
	}

	// a plain 403 from the site is returned as is, without solving
	before := solves.Load()
	res, _ = ProxiedRaw(site+"/denied", nil, Init{}, Javdb)
	if res.StatusCode != 403 || body(res) != "forbidden by site" || solves.Load() != before {
		t.Fatal("plain 403 changed")
	}

	// clearance is not sent to another host (image CDN)
	mu.Lock()
	seen = nil
	mu.Unlock()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(site, "http://"))
	res, _ = ProxiedRaw("http://localhost:"+port+"/img/a.jpg", nil, Init{}, Javdb)
	body(res)
	if seen[0].cookie != "" || seen[0].ua == solverUA {
		t.Fatalf("clearance leaked: %+v", seen[0])
	}

	// hanime1 goes through curl: block page → solve → page, headers and status parsed
	if _, err := exec.LookPath("curl"); err == nil {
		before = solves.Load()
		res, err = ProxiedRaw(site+"/h1/search?genre=%E8%A3%8F", map[string]string{"user-agent": "Fixed/120", "referer": "https://example.com/"}, Init{}, Hanime1)
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("hanime1: %v", err)
		}
		if got := body(res); !regexp.MustCompile(`^page cf_clearance=ok\d+$`).MatchString(got) || solves.Load()-before != 1 {
			t.Fatalf("hanime1 body %q solves %d", got, solves.Load()-before)
		}
		mu.Lock()
		last := seen[len(seen)-1]
		mu.Unlock()
		if last.ua != solverUA {
			t.Fatalf("hanime1 ua %q", last.ua)
		}
		res, _ = ProxiedRaw(site+"/denied", nil, Init{}, Hanime1)
		if res.StatusCode != 403 || body(res) != "forbidden by site" {
			t.Fatal("hanime1 plain 403 changed")
		}
	}

	// concurrent challenged requests share one solve
	challengeAlways.Store(true)
	var wg sync.WaitGroup
	for _, p := range []string{"/a", "/b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := ProxiedRaw(site+p, nil, Init{}, Javdb)
			if err == nil {
				body(r)
			}
		}()
	}
	wg.Wait()
	challengeAlways.Store(false)
	before = solves.Load()
	codes := make([]int, 3)
	for i, p := range []string{"/c", "/d", "/e"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if r, err := ProxiedRaw(site+p, nil, Init{}, Javdb); err == nil {
				codes[i] = r.StatusCode
				body(r)
			}
		}()
	}
	wg.Wait()
	if codes[0] != 200 || codes[1] != 200 || codes[2] != 200 || solves.Load()-before > 2 {
		t.Fatalf("concurrent: %v solves %d", codes, solves.Load()-before)
	}

	// still challenged after a fresh solve → error, not an endless loop
	challengeAlways.Store(true)
	before = solves.Load()
	if _, err := ProxiedRaw(site+"/x", nil, Init{}, Javdb); err == nil || !strings.Contains(err.Error(), "Cloudflare 验证不被接受") {
		t.Fatalf("endless: %v", err)
	}
	if solves.Load()-before != 1 {
		t.Fatalf("solves %d", solves.Load()-before)
	}
}

func TestSummaryAndProxyParsing(t *testing.T) {
	t.Setenv("SOURCE_FLARESOLVERR", "")
	Configure("hanime=socks5h://u:p@proxy.example.com:1080; tmdb=direct\nbangumi=http://proxy.example.com", "http://index.example.com:8080", t.TempDir())
	s := Summary()
	if s[Hanime] != "socks5h proxy proxy.example.com:1080" || s[TMDb] != "direct" || s[Bangumi] != "http proxy proxy.example.com:80" ||
		s[Javdb] != "http proxy index.example.com:8080" || !strings.HasPrefix(s[Jable], "FlareSolverr") {
		t.Fatalf("summary %+v", s)
	}
	if ProxyOf(TMDb) != "" || Client(Hanime, true).Transport == directTr {
		t.Fatal("proxy routing")
	}
}
