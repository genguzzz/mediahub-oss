// Package catalog: the adult catalogs (AV / 里番 index) and online stream sources, with their /v1 routes (port of
// server/src/catalog). To add a source: write a Provider or StreamProvider (types.go) and list it in Register; the
// app reads /v1/catalog for what exists.
package catalog

import (
	"log/slog"
	"net/http"
	"os/exec"
	"regexp"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog/egress"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

type registry struct {
	catalogs []*Provider
	streams  []*StreamProvider
	hentai   *hentaiLibrary
}

// Register adds this package's routes.
func Register(mux *http.ServeMux, cfg *config.Config, em *emby.Client) {
	dataDir, cacheDir = cfg.DataDir, cfg.CacheDir
	flareURL = cfg.FlareSolverrURL
	egress.Configure(cfg.SourceProxy, cfg.IndexProxy, cfg.DataDir)

	embyAv := &embyAV{em: em, libName: "AV"}
	hentaiLib := &hentaiLibrary{em: em}
	reg := &registry{hentai: hentaiLib}
	javdb := javdbProvider()
	// Hanime1 needs an exit that the site accepts (SOURCE_PROXY hanime1=…); without one it is not offered.
	reg.catalogs = []*Provider{javdb, jableProvider(), embyAv.provider(), hanimeProvider()}
	reg.streams = []*StreamProvider{embyStreams(em, em.UserID, hentaiLib, embyAv), jableStreams()}
	if hanime1Enabled() {
		if _, err := exec.LookPath("curl"); err != nil {
			slog.Error("hanime1 is offered but curl is missing: every Hanime1 page will fail (install curl in the image)", "mod", "catalog")
		}
		reg.catalogs = append(reg.catalogs, hanime1Provider())
		reg.streams = append(reg.streams, hanime1Streams())
	}
	cache.OnClear(func() {
		clearPages()
		clearEmbyCache(embyAv)
		hentaiLib.mu.Lock()
		hentaiLib.series = nil
		hentaiLib.mu.Unlock()
	})

	// Keep JavDB's home rows warm (plain HTTP through its exit). Jable lists go through Cloudflare and load when opened.
	go func() {
		time.Sleep(5 * time.Second)
		for {
			if _, err := javdb.Home(); err != nil {
				slog.Warn("catalog warm failed", "mod", "catalog", "p", javdb.ID, "err", err)
			}
			time.Sleep(25 * time.Minute)
		}
	}()

	reg.routes(mux)
}

func (reg *registry) routes(mux *http.ServeMux) {
	// JavDB account (Settings → JavDB 账号): status, a fresh captcha, log in with what the owner typed, log out.
	mux.HandleFunc("GET /v1/javdb/session", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return JavdbStatus(), nil
	}))
	mux.HandleFunc("POST /v1/javdb/session/start", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return javdbLoginStart()
	}))
	mux.HandleFunc("POST /v1/javdb/session", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b loginBody
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if l := utf8.RuneCountInString; l(b.ID) > 40 || l(b.Email) < 1 || l(b.Email) > 200 || l(b.Password) < 1 || l(b.Password) > 200 ||
			l(b.Captcha) < 1 || l(b.Captcha) > 20 {
			return nil, httpx.BadRequest("")
		}
		res := javdbLogin(b)
		slog.Info("javdb login", "mod", "catalog", "rid", httpx.RequestID(r), "ok", res.OK)
		return res, nil
	}))
	mux.HandleFunc("DELETE /v1/javdb/session", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		javdbLogout()
		return map[string]bool{"ok": true}, nil
	}))

	mux.HandleFunc("GET /v1/catalog", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		providers := []map[string]any{}
		for _, c := range reg.catalogs {
			ps := c.PersonSorts
			if ps == nil {
				ps = c.Sorts
			}
			pis := c.PersonIndexSorts
			if pis == nil {
				pis = []Sort{}
			}
			providers = append(providers, map[string]any{"id": c.ID, "name": c.Name, "kind": c.Kind, "note": c.Note, "sorts": c.Sorts,
				"personSorts": ps, "personIndexSorts": pis, "tagFilter": c.TagFilter, "people": c.Persons != nil})
		}
		streams := []map[string]any{}
		for _, s := range reg.streams {
			streams = append(streams, map[string]any{"id": s.ID, "name": s.Name, "kinds": s.Kinds})
		}
		return map[string]any{"providers": providers, "streams": streams}, nil
	}))

	mux.HandleFunc("GET /v1/catalog/{p}/home", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, err := reg.catalog(r.PathValue("p"))
		if err != nil {
			return nil, err
		}
		rows, err := c.Home()
		if err != nil {
			return nil, err
		}
		if rows == nil {
			rows = []HomeRow{}
		}
		for k := range rows {
			rows[k].Items = reg.owned(c, fixItems(rows[k].Items))
		}
		return map[string]any{"rows": rows}, nil
	}))

	mux.HandleFunc("GET /v1/catalog/{p}/list", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, err := reg.catalog(r.PathValue("p"))
		if err != nil {
			return nil, err
		}
		q, err := listQuery(r, c)
		if err != nil {
			return nil, err
		}
		pg, err := c.List(q)
		if err != nil {
			return nil, err
		}
		pg.Items = reg.owned(c, fixItems(pg.Items))
		return pg, nil
	}))

	mux.HandleFunc("GET /v1/catalog/{p}/tags", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, err := reg.catalog(r.PathValue("p"))
		if err != nil {
			return nil, err
		}
		tags, err := c.Tags()
		if err != nil {
			return nil, err
		}
		if tags == nil {
			tags = []TagCount{}
		}
		return map[string]any{"tags": tags}, nil
	}))

	mux.HandleFunc("GET /v1/catalog/{p}/persons", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, err := reg.catalog(r.PathValue("p"))
		if err != nil {
			return nil, err
		}
		qv := httpx.Query(r)
		def := "count"
		if len(c.PersonIndexSorts) > 0 {
			def = c.PersonIndexSorts[0].ID
		}
		sort := qv.Str("sort", def)
		if utf8.RuneCountInString(sort) > 20 {
			return nil, httpx.BadRequest("")
		}
		page, err := qv.Int("page", 1, 1, 500)
		if err != nil {
			return nil, err
		}
		if c.Persons == nil {
			return nil, httpx.Errf(400, "这个索引源没有人物索引")
		}
		pg, err := c.Persons(sort, page)
		if err != nil {
			return nil, err
		}
		if pg.Items == nil {
			pg.Items = []Person{}
		}
		return map[string]any{"items": pg.Items, "total": pg.Total, "page": pg.Page, "hasMore": pg.HasMore, "persons": pg.Items}, nil
	}))

	mux.HandleFunc("GET /v1/catalog/{p}/item/{id}", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, d, err := reg.detail(r)
		if err != nil {
			return nil, err
		}
		// Emby is not an "online source": a work already in the library gets its own play button.
		found, _ := reg.sources(c, d, false)
		var lib *StreamSource
		for k := range found {
			if found[k].Provider == "emby" {
				lib = &found[k]
				break
			}
		}
		d.Episodes = reg.owned(c, d.Episodes)
		if d.SourceName == "" {
			d.SourceName = c.Name
		}
		d.InLibrary = lib != nil || d.InLibrary
		var library any
		if lib != nil {
			l := map[string]any{"embyId": lib.EmbyID, "folder": lib.EmbyFolder}
			if lib.Note != "" {
				l["note"] = lib.Note
			}
			library = l
		}
		more := false
		for _, s := range reg.streams {
			more = more || (s.Slow && s.has(c.Kind))
		}
		return map[string]any{
			"item": d, "kind": c.Kind, "tagFilter": c.TagFilter, "library": library,
			"streams": []StreamSource{}, "streamErrors": []string{}, "moreStreams": more,
		}, nil
	}))

	// Sources that need page fetches (Jable…), asked for separately so the detail shows at once.
	mux.HandleFunc("GET /v1/catalog/{p}/item/{id}/streams", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, d, err := reg.detail(r)
		if err != nil {
			return nil, err
		}
		items, errs := reg.sources(c, d, true)
		return map[string]any{"streams": items, "errors": errs}, nil
	}))

	mux.HandleFunc("GET /v1/stream/{s}/resolve", httpx.JSON(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var s *StreamProvider
		for _, x := range reg.streams {
			if x.ID == r.PathValue("s") {
				s = x
			}
		}
		if s == nil || s.Resolve == nil {
			return nil, httpx.Errf(400, "这个播放源不需要解析")
		}
		ref := r.URL.Query().Get("ref")
		if ref == "" || utf8.RuneCountInString(ref) > 500 {
			return nil, httpx.BadRequest("")
		}
		res, err := s.Resolve(ref)
		if err != nil {
			return nil, err
		}
		return res, nil
	}))
}

func (reg *registry) catalog(id string) (*Provider, error) {
	for _, c := range reg.catalogs {
		if c.ID == id {
			return c, nil
		}
	}
	return nil, httpx.Errf(404, "没有这个索引源")
}

var (
	itemID  = regexp.MustCompile(`^[\w-]{1,60}$`)
	sinceRe = regexp.MustCompile(`^\d{4}(-\d{2}-\d{2})?$`)
)

func (reg *registry) detail(r *http.Request) (*Provider, *Detail, error) {
	c, err := reg.catalog(r.PathValue("p"))
	if err != nil {
		return nil, nil, err
	}
	id := r.PathValue("id")
	if !itemID.MatchString(id) {
		return nil, nil, httpx.BadRequest("")
	}
	d, err := c.Item(id)
	if err != nil {
		return nil, nil, err
	}
	if d == nil {
		return nil, nil, httpx.Errf(404, "索引里没有这一部")
	}
	fixDetail(d)
	return c, d, nil
}

func listQuery(r *http.Request, c *Provider) (ListQuery, error) {
	qv := httpx.Query(r)
	q := ListQuery{Sort: qv.Str("sort", c.Sorts[0].ID), Tag: qv.Get("tag"), Person: qv.Get("person"), Q: qv.Get("q"), Since: qv.Get("since")}
	n := utf8.RuneCountInString
	if n(q.Sort) > 20 || n(q.Tag) > 60 || n(q.Person) > 80 || n(q.Q) > 100 || (qv.Has("since") && !sinceRe.MatchString(q.Since)) {
		return q, httpx.BadRequest("")
	}
	var err error
	if q.Page, err = qv.Int("page", 1, 1, 500); err != nil {
		return q, err
	}
	if q.Size, err = qv.Int("size", 30, 1, 60); err != nil {
		return q, err
	}
	return q, nil
}

// owned marks 里番 index entries that are in the library (hanime: by its stored titles; others: the card's titles).
// AV entries come from the library already.
func (reg *registry) owned(c *Provider, items []Item) []Item {
	if c.Kind != Hentai {
		return items
	}
	match, err := reg.hentai.matcher()
	if err != nil {
		slog.Warn("里番 library match failed", "mod", "catalog", "err", err)
		return items
	}
	for k := range items {
		titles := normTitle(items[k].Title) + "|" + normTitle("")
		if c.ID == "hanime" {
			titles = hanimeTitlesOf(items[k].ID)
		}
		items[k].InLibrary = match(titles) != ""
	}
	return items
}

// sources asks every stream provider of the catalog's kind (slow or not) in parallel; failures become messages.
func (reg *registry) sources(c *Provider, d *Detail, slow bool) ([]StreamSource, []string) {
	var ps []*StreamProvider
	for _, s := range reg.streams {
		if s.has(c.Kind) && s.Slow == slow {
			ps = append(ps, s)
		}
	}
	found := make([][]StreamSource, len(ps))
	errs := make([]string, len(ps))
	var wg sync.WaitGroup
	for i, s := range ps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := s.Find(d, c.Kind)
			if err != nil {
				errs[i] = s.Name + "：" + err.Error()
				return
			}
			found[i] = got
		}()
	}
	wg.Wait()
	items, msgs := []StreamSource{}, []string{}
	for i := range ps {
		items = append(items, found[i]...)
		if errs[i] != "" {
			msgs = append(msgs, errs[i])
		}
	}
	return items, msgs
}
