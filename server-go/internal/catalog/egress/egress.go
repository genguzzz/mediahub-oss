// Package egress: where each outside source goes out (port of server/src/egress.ts). Some sites refuse the
// server's address (country or datacenter blocks) and need another exit; which one depends on the deployment:
//
//	SOURCE_PROXY="javdb=http://127.0.0.1:10809;hanime=socks5://user:pass@host:1080;tmdb=direct"
//
// Values: `direct`, `http(s)://…` (HTTP CONNECT proxy) or `socks5://…` / `socks5h://…`. A source not listed goes
// direct, except `javdb`, which falls back to INDEX_PROXY. SOURCE_FLARESOLVERR (read here from the environment)
// names a FlareSolverr per source for sites behind a Cloudflare challenge ("javdb=http://127.0.0.1:8193/v1");
// clearance.go keeps their clearance. Jable pages go through FLARESOLVERR_URL, which uses its own network.
package egress

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

type Source string

const (
	Javdb    Source = "javdb"
	Jable    Source = "jable"
	Hanime   Source = "hanime"
	Hanime1  Source = "hanime1"
	TMDb     Source = "tmdb"
	Douban   Source = "douban"
	Bangumi  Source = "bangumi"
	Bilibili Source = "bilibili"
	YouTube  Source = "youtube"
)

// Sources lists every known source (for summaries).
var Sources = []Source{Javdb, Jable, Hanime, Hanime1, TMDb, Douban, Bangumi, Bilibili, YouTube}

// UA is the desktop browser user agent sent to sources by default.
const UA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/144.0.0.0 Safari/537.36"

var (
	mu       sync.Mutex
	loaded   bool
	proxies  map[string]string
	solvers  map[string]string
	dataDir  string
	clients  = map[string]*http.Client{}
	directTr = newTransport(nil, false)
	ipv4Tr   = newTransport(nil, true)
)

func parseList(s string) map[string]string {
	m := map[string]string{}
	for _, part := range regexp.MustCompile(`[;\n]`).Split(s, -1) {
		if i := strings.Index(part, "="); i > 0 {
			m[strings.ToLower(strings.TrimSpace(part[:i]))] = strings.TrimSpace(part[i+1:])
		}
	}
	return m
}

// Configure sets the exits (from config: SOURCE_PROXY, INDEX_PROXY, DATA_DIR). Without a call the package reads
// the same variables from the environment on first use.
func Configure(sourceProxy, indexProxy, dir string) {
	mu.Lock()
	defer mu.Unlock()
	configure(sourceProxy, indexProxy, dir)
}

func configure(sourceProxy, indexProxy, dir string) {
	proxies = parseList(sourceProxy)
	if _, ok := proxies["javdb"]; !ok && indexProxy != "" {
		proxies["javdb"] = indexProxy
	}
	solvers = parseList(os.Getenv("SOURCE_FLARESOLVERR"))
	if dir == "" {
		dir = "./data"
	}
	dataDir = dir
	clients = map[string]*http.Client{}
	loaded = true
	slog.Info("egress per source", "mod", "egress", "sources", summaryLocked())
}

func ensure() {
	if !loaded {
		d := os.Getenv("DATA_DIR")
		configure(os.Getenv("SOURCE_PROXY"), os.Getenv("INDEX_PROXY"), d)
	}
}

// ProxyOf returns the proxy URL for a source, or "" for direct (credentials are never logged).
func ProxyOf(s Source) string {
	mu.Lock()
	defer mu.Unlock()
	ensure()
	return proxyLocked(s)
}

func proxyLocked(s Source) string {
	v := proxies[string(s)]
	if v == "direct" {
		return ""
	}
	return v
}

// SolverOf returns the source's FlareSolverr endpoint, or "".
func SolverOf(s Source) string {
	mu.Lock()
	defer mu.Unlock()
	ensure()
	return solvers[string(s)]
}

func newTransport(proxy *url.URL, ipv4 bool) *http.Transport {
	d := &net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		MaxIdleConnsPerHost: 8, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 20 * time.Second,
		ForceAttemptHTTP2: true, DialContext: d.DialContext,
	}
	if ipv4 {
		tr.DialContext = func(ctx context.Context, _ string, addr string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp4", addr)
		}
	}
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
	}
	return tr
}

var noRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// Client returns the HTTP client for a source (its proxy or direct). follow=false leaves redirects to the caller.
// Callers set deadlines through the request context.
func Client(s Source, follow bool) *http.Client {
	mu.Lock()
	defer mu.Unlock()
	ensure()
	p := proxyLocked(s)
	key := p + "|" + map[bool]string{true: "f", false: "m"}[follow]
	if c := clients[key]; c != nil {
		return c
	}
	tr := directTr
	if p != "" {
		u, err := url.Parse(regexp.MustCompile(`(?i)^socks5h:`).ReplaceAllString(p, "socks5:"))
		if err != nil {
			slog.Warn("invalid proxy URL, going direct", "mod", "egress", "source", string(s))
		} else {
			tr = newTransport(u, false)
		}
	}
	c := &http.Client{Transport: tr}
	if !follow {
		c.CheckRedirect = noRedirect
	}
	clients[key] = c
	return c
}

// IPv4Client goes out directly over IPv4 only: a Cloudflare clearance is bound to the IP that solved it, and
// FlareSolverr's Docker network is IPv4-only.
func IPv4Client() *http.Client { return &http.Client{Transport: ipv4Tr} }

// Summary says how each source goes out (for logs and /admin): "direct", "http proxy host:port", "socks5 host:port".
func Summary() map[Source]string {
	mu.Lock()
	defer mu.Unlock()
	ensure()
	return summaryLocked()
}

func summaryLocked() map[Source]string {
	out := map[Source]string{}
	for _, s := range Sources {
		p := proxyLocked(s)
		if p == "" {
			if s == Jable {
				out[s] = "FlareSolverr (its own network) + direct IPv4 with its clearance"
			} else {
				out[s] = "direct"
			}
			continue
		}
		u, err := url.Parse(p)
		if err != nil || u.Host == "" {
			out[s] = "invalid proxy URL"
			continue
		}
		port := u.Port()
		if port == "" {
			port = map[bool]string{true: "443", false: "80"}[u.Scheme == "https"]
		}
		v := u.Scheme + " proxy " + u.Hostname() + ":" + port
		if solvers[string(s)] != "" {
			v += " + Cloudflare clearance"
		}
		out[s] = v
	}
	return out
}
