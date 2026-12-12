package server

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/auth"
	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// Emby routes (server.ts "Emby" + the plugin's /hub/emby/*, /hub/subs/*, /hub/drive/list), answered by calling
// Emby and OpenList directly.
func (s *S) registerEmby(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/emby/account", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		server := s.Cfg.EmbyPublicURL
		if server == "" {
			server = s.Cfg.EmbyURL
		}
		return map[string]any{"server": server, "username": s.Cfg.EmbyUser, "password": s.Cfg.EmbyPass}, nil
	}))

	mux.HandleFunc("GET /v1/emby/views", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		// Per user: a signed-in user sees only the libraries Emby gives them.
		key := "emby:views"
		if id := emby.IdentityFrom(r.Context()); id != nil && !id.Admin {
			key += ":" + id.UserID
		}
		folders, err := cache.Remember(key, 5*time.Minute, func() ([]emby.VirtualFolder, error) {
			return s.Emby.UserViews(r.Context())
		})
		if err != nil {
			return nil, err
		}
		views := make([]map[string]any, 0, len(folders))
		for _, f := range folders {
			views = append(views, map[string]any{"id": f.ItemID, "name": f.Name, "type": f.CollectionType, "adult": isAdultLib(f.Name)})
		}
		return map[string]any{"views": views}, nil
	}))

	mux.HandleFunc("GET /v1/emby/latest", j(s.embyLatest))
	mux.HandleFunc("GET /v1/emby/played", j(s.embyPlayed))
	mux.HandleFunc("GET /v1/emby/items", j(s.embyItems))
	mux.HandleFunc("GET /v1/emby/item/{id}", j(s.embyItem))

	mux.HandleFunc("POST /v1/emby/item/{id}/refresh", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r)
		if err != nil {
			return nil, err
		}
		var b struct{ Replace bool }
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		// same as the plugin: full refresh, replace=true also drops the existing metadata and images
		rep := fmt.Sprint(b.Replace)
		if err := s.Emby.Send(r.Context(), "POST", "/Items/"+id+"/Refresh", url.Values{"Recursive": {"true"}, "MetadataRefreshMode": {"FullRefresh"},
			"ImageRefreshMode": {"FullRefresh"}, "ReplaceAllMetadata": {rep}, "ReplaceAllImages": {rep}}, nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}))

	mux.HandleFunc("POST /v1/emby/item/{id}/delete", j(s.embyDelete))
	mux.HandleFunc("POST /v1/emby/item/{id}/share", j(s.embyShare))

	mux.HandleFunc("POST /v1/emby/scan", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if err := s.Emby.Send(r.Context(), "POST", "/Library/Refresh", nil, nil, nil); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true}, nil
	}))
	mux.HandleFunc("GET /v1/emby/activity", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return s.embyActivity(r.Context())
	}))

	mux.HandleFunc("GET /v1/emby/item/{id}/media", j(s.embyMedia))
	mux.HandleFunc("GET /v1/emby/item/{id}/subtitles", j(s.embySubtitles))

	mux.HandleFunc("GET /v1/subs/list", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		u := r.URL.Query().Get("url")
		if u == "" || runeLen(u) > 2000 {
			return nil, httpx.BadRequest("")
		}
		return s.subsList(r.Context(), u, ""), nil
	}))
	mux.HandleFunc("GET /v1/subs/file", j(s.subsFile))
	mux.HandleFunc("GET /v1/drive/list", j(s.driveList))

	mux.HandleFunc("GET /v1/subs/search", notYet("在线字幕搜索"))
	mux.HandleFunc("GET /v1/subs/read", notYet("读取字幕内容"))
	mux.HandleFunc("GET /v1/subs/files", notYet("射手网字幕包"))
	mux.HandleFunc("POST /v1/emby/item/{id}/subtitles/install", notYet("安装字幕"))
}

// ---------- browse ----------

func (s *S) embyLatest(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	parent := q.Get("parent")
	if parent != "" && !idRx.MatchString(parent) {
		return nil, httpx.BadRequest("")
	}
	limit, err := q.Int("limit", 30, 1, 100)
	if err != nil {
		return nil, err
	}
	adult := s.adultOK(r)
	ctx := r.Context()
	var parents []string
	if parent != "" {
		parents = []string{parent}
	} else if !adult {
		views, err := s.Emby.UserViews(ctx)
		if err != nil {
			return nil, err
		}
		for _, v := range views {
			if !isAdultLib(v.Name) {
				parents = append(parents, v.ItemID)
			}
		}
	}
	if len(parents) == 0 && !adult {
		return map[string]any{"items": []embyBriefT{}}, nil
	}
	if len(parents) == 0 {
		parents = []string{""}
	}
	lists := make([][]emby.Item, len(parents))
	var wg sync.WaitGroup
	for k, p := range parents {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := s.Emby.UserItems(ctx, qv("Recursive", "true", "ParentId", p, "IncludeItemTypes", "Movie,Episode", "SortBy", "DateCreated",
				"SortOrder", "Descending", "Limit", fmt.Sprint(limit), "Fields", embyFields, "EnableImageTypes", "Primary"))
			if err != nil {
				slog.Warn("emby latest failed", "mod", "emby", "parent", p, "err", err)
				return
			}
			lists[k] = res.Items
		}()
	}
	wg.Wait()
	var all []emby.Item
	for _, l := range lists {
		all = append(all, l...)
	}
	sort.SliceStable(all, func(a, b int) bool { return all[a].DateCreated > all[b].DateCreated })
	if len(all) > limit {
		all = all[:limit]
	}
	items := make([]embyBriefT, 0, len(all))
	for _, i := range all {
		if !adult && s.adultItem(r.Context(), i) {
			continue
		}
		items = append(items, embyBrief(i))
	}
	return map[string]any{"items": items}, nil
}

type playedRow struct {
	embyBriefT
	Played   *string `json:"played"`
	Plays    *int    `json:"plays"`
	Finished bool    `json:"finished"`
	Progress *int    `json:"progress"`
}

// The signed-in user's watching (APP_TOKEN: the app's Emby user): played (finished), resume (started, not finished) or recent
// (both, by last played). AV / 里番 only with adult=1 — filtered before the limit.
func (s *S) embyPlayed(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	kind, err := oneOf(q, "kind", "recent", "recent", "played", "resume")
	if err != nil {
		return nil, err
	}
	limit, err := q.Int("limit", 30, 1, 100)
	if err != nil {
		return nil, err
	}
	adult := s.adultOK(r)
	ctx := r.Context()
	uid := s.Emby.UID(ctx)
	if uid == "" {
		return nil, httpx.Errf(503, "服务端还没登录 Emby 用户")
	}
	type hit struct {
		i    emby.Item
		kind string
	}
	fetch := func(k string) []hit {
		p := "/Users/" + uid + "/Items"
		if k == "resume" {
			p += "/Resume"
		}
		qq := qv("Recursive", "true", "IncludeItemTypes", "Movie,Episode", "Limit", fmt.Sprint(min(200, limit*4)),
			"Fields", embyFields+",UserDataPlayCount,UserDataLastPlayedDate", "EnableUserData", "true")
		if k == "played" {
			qq.Set("Filters", "IsPlayed")
			qq.Set("SortBy", "DatePlayed")
			qq.Set("SortOrder", "Descending")
		}
		var res emby.Items
		if err := s.Emby.UserGet(ctx, p, qq, &res); err != nil {
			slog.Warn("emby played failed", "mod", "emby", "kind", k, "err", err)
			return nil
		}
		out := make([]hit, 0, len(res.Items))
		for _, i := range res.Items {
			out = append(out, hit{i, k})
		}
		return out
	}
	var all []hit
	if kind == "recent" {
		var a, b []hit
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); a = fetch("played") }()
		go func() { defer wg.Done(); b = fetch("resume") }()
		wg.Wait()
		all = append(a, b...)
	} else {
		all = fetch(kind)
	}
	seen := map[string]bool{}
	rows := []playedRow{}
	for _, h := range all {
		if (!adult && s.adultItem(r.Context(), h.i)) || seen[h.i.ID] {
			continue
		}
		seen[h.i.ID] = true
		u := h.i.UserData
		row := playedRow{embyBriefT: embyBrief(h.i)}
		if v, ok := u["LastPlayedDate"].(string); ok && v != "" {
			row.Played = &v
		}
		if v, ok := u["PlayCount"].(float64); ok {
			n := int(v)
			row.Plays = &n
		}
		row.Finished = h.kind == "played" || truthy(u["Played"])
		if v, ok := u["PlayedPercentage"].(float64); ok && h.kind == "resume" {
			n := int(math.Floor(v + 0.5))
			row.Progress = &n
		}
		rows = append(rows, row)
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	sort.SliceStable(rows, func(a, b int) bool { return str(rows[a].Played) > str(rows[b].Played) })
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return map[string]any{"items": rows}, nil
}

func (s *S) embyItems(w http.ResponseWriter, r *http.Request) (any, error) {
	q := httpx.Query(r)
	parent, term := q.Get("parent"), q.Get("q")
	if parent != "" && !idRx.MatchString(parent) || runeLen(term) > 100 {
		return nil, httpx.BadRequest("")
	}
	start, err := q.Int("start", 0, 0, math.MaxInt32)
	if err != nil {
		return nil, err
	}
	limit, err := q.Int("limit", 40, 1, 100)
	if err != nil {
		return nil, err
	}
	sortKey, err := oneOf(q, "sort", "added", "added", "name", "year")
	if err != nil {
		return nil, err
	}
	noAdult := q.Get("noAdult") == "1" || !auth.AdultAllowed(r.Context(), s.St)
	sortBy := map[string]string{"added": "DateCreated", "name": "SortName", "year": "ProductionYear,SortName"}[sortKey]
	order := "Descending"
	if sortKey == "name" {
		order = "Ascending"
	}
	params := qv("Recursive", "true", "ParentId", parent, "SearchTerm", term, "IncludeItemTypes", "Movie,Series",
		"StartIndex", fmt.Sprint(start), "Limit", fmt.Sprint(limit), "SortBy", sortBy, "SortOrder", order, "Fields", embyFields)
	uid := s.Emby.UID(r.Context())
	if uid != "" {
		params.Set("UserId", uid)
		params.Set("EnableUserData", "true")
	}
	if q.Bool("favorites") {
		if uid == "" {
			return nil, httpx.Errf(503, "服务端还没登录 Emby 用户")
		}
		params.Set("Filters", "IsFavorite")
	}
	res, err := s.Emby.UserItems(r.Context(), params)
	if err != nil {
		return nil, err
	}
	items := []embyBriefT{}
	for _, i := range res.Items {
		if noAdult && s.adultItem(r.Context(), i) {
			continue
		}
		items = append(items, embyBrief(i))
	}
	return map[string]any{"total": res.TotalRecordCount, "items": items}, nil
}

var unscrapedEp = regexp.MustCompile(`^(第\s*\d+\s*集|Episode \d+|.* S\d+E\d+)$`)

type embyDetailItem struct {
	embyBriefT
	Overview  string            `json:"overview"`
	Genres    []string          `json:"genres"`
	Rating    *float64          `json:"rating"`
	Status    string            `json:"status"`
	Path      string            `json:"path"`
	Providers map[string]string `json:"providers"`
	Backdrop  *imgRef           `json:"backdrop"`
}

type seasonGroup struct {
	Season   int          `json:"season"`
	Episodes []embyBriefT `json:"episodes"`
}

func (s *S) embyItem(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	ctx := r.Context()
	uid := s.Emby.UID(ctx)
	params := qv("Ids", id, "Fields", embyFields+",Overview,Genres,CommunityRating,Status")
	if uid != "" {
		params.Set("UserId", uid)
		params.Set("EnableUserData", "true")
	}
	res, err := s.Emby.UserItems(ctx, params)
	if err != nil {
		return nil, err
	}
	if len(res.Items) == 0 {
		return nil, httpx.Errf(404, "Emby 里没有这个条目")
	}
	it := res.Items[0]
	seasons := []seasonGroup{}
	if it.Type == "Series" {
		var eps emby.Items
		epParams := qv("Fields", "ProviderIds,DateCreated,Path,PremiereDate", "EnableImageTypes", "Primary")
		if uid != "" {
			epParams.Set("UserId", uid)
			epParams.Set("EnableUserData", "true")
		}
		if err := s.Emby.UserGet(ctx, "/Shows/"+id+"/Episodes", epParams, &eps); err != nil {
			return nil, err
		}
		by := map[int][]embyBriefT{}
		for _, e := range eps.Items {
			sn := 0
			if e.ParentIndexNumber != nil {
				sn = *e.ParentIndexNumber
			}
			b := embyBrief(e)
			b.Scraped = e.Name != "" && !unscrapedEp.MatchString(e.Name)
			by[sn] = append(by[sn], b)
		}
		keys := make([]int, 0, len(by))
		for k := range by {
			keys = append(keys, k)
		}
		sort.Ints(keys)
		for _, k := range keys {
			seasons = append(seasons, seasonGroup{k, by[k]})
		}
	}
	d := embyDetailItem{embyBriefT: embyBrief(it), Overview: it.Overview, Genres: it.Genres, Rating: it.CommunityRating, Status: it.Status,
		Path: it.Path, Providers: it.ProviderIds}
	if d.Genres == nil {
		d.Genres = []string{}
	}
	if d.Providers == nil {
		d.Providers = map[string]string{}
	}
	if len(it.BackdropImageTags) > 0 && it.BackdropImageTags[0] != "" {
		d.Backdrop = &imgRef{it.ID, it.BackdropImageTags[0]}
	}
	return map[string]any{"item": d, "seasons": seasons, "canTrack": uid != ""}, nil
}

// ---------- activity ----------

// embyActivity: Emby's running scheduled tasks (scan / scrape progress), recent library tasks and the activity
// log (entries of AV / 里番 items marked adult). Shape = EmbyActivity in api.ts.
func (s *S) embyActivity(ctx context.Context) (map[string]any, error) {
	var tasks []map[string]any
	if err := s.Emby.Get(ctx, "/ScheduledTasks", url.Values{"IsHidden": {"false"}}, &tasks); err != nil {
		return nil, err
	}
	running := []map[string]any{}
	recent := []map[string]any{}
	for _, t := range tasks {
		st, _ := t["State"].(string)
		if st == "Running" || st == "Cancelling" {
			running = append(running, map[string]any{"id": t["Id"], "name": t["Name"], "category": t["Category"],
				"progress": t["CurrentProgressPercentage"], "state": t["State"]})
		}
		cat, _ := t["Category"].(string)
		last, _ := t["LastExecutionResult"].(map[string]any)
		if (cat == "Library" || cat == "Metadata" || cat == "媒体库" || cat == "元数据") && len(last) > 0 {
			recent = append(recent, map[string]any{"id": t["Id"], "name": t["Name"], "status": last["Status"], "end": last["EndTimeUtc"]})
		}
	}
	var lr struct{ Items []map[string]any }
	if err := s.Emby.Get(ctx, "/System/ActivityLog/Entries", url.Values{"Limit": {"30"}}, &lr); err != nil {
		return nil, err
	}
	idSet := map[string]bool{}
	for _, e := range lr.Items {
		if id := fmt.Sprint(e["ItemId"]); e["ItemId"] != nil && id != "" {
			idSet[id] = true
		}
	}
	adult := map[string]bool{}
	if len(idSet) > 0 {
		ids := make([]string, 0, len(idSet))
		for id := range idSet {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		res, err := s.Emby.Items(ctx, url.Values{"Ids": {strings.Join(ids, ",")}, "Fields": {"Path"}})
		if err != nil {
			slog.Warn("emby activity item paths failed", "mod", "emby", "err", err)
		} else {
			for _, i := range res.Items {
				if s.adultItem(ctx, i) {
					adult[i.ID] = true
				}
			}
		}
	}
	log := make([]map[string]any, 0, len(lr.Items))
	for _, e := range lr.Items {
		ov := e["ShortOverview"]
		if !truthy(ov) {
			ov = e["Overview"]
		}
		iid := ""
		if e["ItemId"] != nil {
			iid = fmt.Sprint(e["ItemId"])
		}
		log = append(log, map[string]any{"name": e["Name"], "type": e["Type"], "date": e["Date"], "severity": e["Severity"],
			"overview": ov, "adult": iid != "" && adult[iid]})
	}
	return map[string]any{"ok": true, "running": running, "library_tasks": recent, "log": log}, nil
}

// ---------- delete ----------

// embyDelete: delete an Emby item (movie / series / season / episode) — its strm and folder in the library, the
// Emby record and, with files=true, the 115 files the strm point at (plus same-name subtitles); a 115 work folder
// left without videos goes too. dryRun (default) returns the plan only. Only touches MEDIA_ROOT and the library.
func (s *S) embyDelete(w http.ResponseWriter, r *http.Request) (any, error) {
	iid, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var b struct {
		Files  bool  `json:"files"`
		DryRun *bool `json:"dryRun"`
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	dry := b.DryRun == nil || *b.DryRun
	slog.Warn("emby delete", "mod", "emby", "id", iid, "files", b.Files, "dry", dry)
	ctx := r.Context()
	res, err := s.Emby.Items(ctx, url.Values{"Ids": {iid}, "Fields": {"Path"}})
	if err != nil {
		return nil, err
	}
	if len(res.Items) == 0 {
		return map[string]any{"ok": false, "error": "Emby 里没有这个条目"}, nil
	}
	it := res.Items[0]
	typ := it.Type
	switch typ {
	case "CollectionFolder", "UserView", "Folder", "BoxSet":
		return map[string]any{"ok": false, "error": "不能删整个媒体库或合集"}, nil
	}
	videos := []emby.Item{it}
	if typ != "Movie" && typ != "Episode" && typ != "Video" {
		vr, err := s.Emby.Items(ctx, url.Values{"ParentId": {iid}, "Recursive": {"true"}, "IncludeItemTypes": {"Movie,Episode,Video"}, "Fields": {"Path"}})
		if err != nil {
			return nil, err
		}
		videos = vr.Items
	}
	var stubs []string
	for _, v := range videos {
		if st := s.libOL(v.Path); st != "" {
			stubs = append(stubs, st)
		}
	}
	root, lib := s.Cfg.MediaRoot, s.Cfg.LibOLRoot
	libDirs, libFiles := []string{}, []string{}
	if (typ == "Series" || typ == "Season") && s.libOL(it.Path) != "" {
		libDirs = append(libDirs, s.libOL(it.Path))
	} else {
		for _, st := range stubs {
			d, n := splitPath(st)
			stem := stemOf(n)
			entries, err := s.OL.List(ctx, d, false)
			if err != nil {
				return nil, err
			}
			media := 0
			for _, e := range entries {
				if strings.HasSuffix(strings.ToLower(e.Name), ".strm") || isVideo(e.Name) {
					media++
				}
			}
			if typ == "Movie" && media <= 1 && strings.Count(d, "/") > strings.Count(lib, "/")+1 {
				libDirs = append(libDirs, d)
				continue
			}
			for _, e := range entries {
				if e.Name == n || strings.HasPrefix(e.Name, stem+".") || strings.HasPrefix(e.Name, stem+"-") {
					libFiles = append(libFiles, d+"/"+e.Name)
				}
			}
		}
	}
	remotes, skipped := []string{}, []string{}
	if b.Files {
		for _, st := range stubs {
			if !strings.HasSuffix(st, ".strm") {
				continue
			}
			rp := s.OL.RemoteOfStrm(ctx, st)
			if rp != "" && strings.HasPrefix(rp, root+"/") && strings.Count(rp, "/") >= strings.Count(root, "/")+2 {
				remotes = append(remotes, rp)
			} else if rp != "" {
				skipped = append(skipped, rp)
			}
		}
	}
	plan := map[string]any{"ok": true, "dry_run": dry, "item": map[string]any{"id": iid, "name": it.Name, "type": typ}, "videos": len(videos),
		"libDirs": libDirs, "libFiles": libFiles, "remotes": remotes, "skipped": skipped}
	if dry {
		return plan, nil
	}

	errs := []string{}
	removedDirs := []string{}
	for _, rp := range remotes { // 115: the video and same-name subtitles
		d, n := splitPath(rp)
		stem := stemOf(n)
		entries, err := s.OL.List(ctx, d, true)
		if err == nil {
			var names []string
			for _, e := range entries {
				if e.Name == n || strings.HasPrefix(e.Name, stem+".") {
					names = append(names, e.Name)
				}
			}
			if len(names) > 0 {
				err = s.OL.Remove(ctx, d, names)
			}
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("115 %s：%v", lastRunes(rp, 60), err))
		}
	}
	dirSet := map[string]bool{}
	for _, rp := range remotes {
		d, _ := splitPath(rp)
		dirSet[d] = true
	}
	dirs := make([]string, 0, len(dirSet))
	for d := range dirSet {
		dirs = append(dirs, d)
	}
	sort.SliceStable(dirs, func(a, b int) bool { return len(dirs[a]) > len(dirs[b]) })
	for _, d := range dirs { // a work folder left without videos goes too
		if strings.Count(d, "/") < strings.Count(root, "/")+2 {
			continue
		}
		e, err := s.OL.GetEntry(ctx, d)
		if err == nil && e != nil {
			var all []string
			files, werr := s.OL.Walk(ctx, d)
			err = werr
			if err == nil {
				hasVideo := false
				for _, f := range files {
					all = append(all, f.Name)
					if isVideo(f.Name) {
						hasVideo = true
					}
				}
				if !hasVideo {
					parent, folder := splitPath(d)
					if err = s.OL.Remove(ctx, parent, []string{folder}); err == nil {
						removedDirs = append(removedDirs, d)
					}
				}
			}
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("115 目录 %s：%v", lastRunes(d, 60), err))
		}
	}
	// the Emby record (Emby may delete the strm itself)
	if err := s.Emby.Send(ctx, "DELETE", "/Items/"+iid, nil, nil, nil); err != nil {
		slog.Warn("emby item delete failed", "mod", "emby", "id", iid, "err", err)
	}
	for _, d := range libDirs {
		e, err := s.OL.GetEntry(ctx, d)
		if err == nil && e != nil {
			parent, folder := splitPath(d)
			err = s.OL.Remove(ctx, parent, []string{folder})
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("媒体库 %s：%v", lastRunes(d, 60), err))
		}
	}
	for _, f := range libFiles {
		e, err := s.OL.GetEntry(ctx, f)
		if err == nil && e != nil {
			d, n := splitPath(f)
			err = s.OL.Remove(ctx, d, []string{n})
		}
		if err != nil {
			errs = append(errs, fmt.Sprintf("媒体库 %s：%v", lastRunes(f, 60), err))
		}
	}
	gone := libDirs
	if len(gone) == 0 {
		gone = nil
		for _, f := range libFiles {
			d, _ := splitPath(f)
			gone = append(gone, d)
		}
	}
	ups := []map[string]string{{"Path": it.Path, "UpdateType": "Deleted"}}
	for _, x := range gone {
		ups = append(ups, map[string]string{"Path": s.embyPathOf(x), "UpdateType": "Deleted"})
	}
	if err := s.Emby.Send(ctx, "POST", "/Library/Media/Updated", nil, map[string]any{"Updates": ups}, nil); err != nil {
		slog.Warn("emby media updated failed", "mod", "emby", "err", err)
	}
	slog.Info("emby item deleted", "mod", "emby", "name", it.Name, "type", typ, "remotes", len(remotes), "libDirs", len(libDirs),
		"libFiles", len(libFiles), "errors", len(errs))
	plan["dry_run"] = false
	plan["removedRemoteDirs"] = removedDirs
	plan["errors"] = errs
	plan["ok"] = len(errs) == 0
	return plan, nil
}

// ---------- share ----------

const shareTag = "mediahub:"

type olShare struct {
	ID       string   `json:"id"`
	Files    []string `json:"files"`
	Expires  *string  `json:"expires"`
	Remark   string   `json:"remark"`
	Disabled bool     `json:"disabled"`
}

// embyShare: a temporary OpenList share for a library item. A movie / episode shares its video file; a series /
// season shares its folder on 115 and lists a direct link (/sd/) per episode. A share of the same item with
// enough time left is reused. Link base: OPENLIST_SHARE_BASE (reachable from outside), else OPENLIST_PUBLIC.
func (s *S) embyShare(w http.ResponseWriter, r *http.Request) (any, error) {
	iid, err := pathID(r)
	if err != nil {
		return nil, err
	}
	var b struct {
		Hours *float64 `json:"hours"`
	}
	if err := httpx.Body(r, &b); err != nil {
		return nil, err
	}
	hours := 72
	if b.Hours != nil {
		if *b.Hours != math.Trunc(*b.Hours) || *b.Hours < 1 || *b.Hours > 720 {
			return nil, httpx.BadRequest("")
		}
		hours = int(*b.Hours)
	}
	ctx := r.Context()
	res, err := s.Emby.Items(ctx, url.Values{"Ids": {iid}, "Fields": {"Path"}})
	if err != nil {
		return nil, err
	}
	if len(res.Items) == 0 {
		return map[string]any{"ok": false, "error": "Emby 里没有这个条目"}, nil
	}
	it := res.Items[0]
	typ := it.Type
	videos := []emby.Item{it}
	switch typ {
	case "Movie", "Episode", "Video":
	case "Series", "Season":
		vr, err := s.Emby.Items(ctx, url.Values{"ParentId": {iid}, "Recursive": {"true"}, "IncludeItemTypes": {"Episode,Video"}, "Fields": {"Path"}})
		if err != nil {
			return nil, err
		}
		videos = vr.Items
	default:
		return map[string]any{"ok": false, "error": "不能分享 " + typ}, nil
	}
	root := s.Cfg.MediaRoot
	type ep struct {
		season, num  int
		name, remote string
	}
	var eps []ep
	for _, v := range videos {
		stub := s.libOL(v.Path)
		if stub == "" || !strings.HasSuffix(stub, ".strm") {
			continue
		}
		rp := s.OL.RemoteOfStrm(ctx, stub)
		if rp != "" && strings.HasPrefix(rp, root+"/") && strings.Count(rp, "/") >= strings.Count(root, "/")+2 {
			e := ep{name: v.Name, remote: rp}
			if v.ParentIndexNumber != nil {
				e.season = *v.ParentIndexNumber
			}
			if v.IndexNumber != nil {
				e.num = *v.IndexNumber
			}
			eps = append(eps, e)
		}
	}
	if len(eps) == 0 {
		return map[string]any{"ok": false, "error": "这个条目的文件不在 115 上（没有指向 115 的 strm），没法分享"}, nil
	}
	sort.SliceStable(eps, func(a, b int) bool {
		x, y := eps[a], eps[b]
		if x.season != y.season {
			return x.season < y.season
		}
		if x.num != y.num {
			return x.num < y.num
		}
		if x.name != y.name {
			return x.name < y.name
		}
		return x.remote < y.remote
	})
	single := len(eps) == 1
	target := eps[0].remote
	if !single {
		target = commonDir(eps[0].remote, eps[1:], func(e ep) string { return e.remote })
		if strings.Count(target, "/") < strings.Count(root, "/")+2 {
			return map[string]any{"ok": false, "error": "这部作品的文件分散在多个目录，没法用一个分享"}, nil
		}
	}
	base := strings.TrimRight(shareBase(s), "/")
	tag := shareTag + iid
	now := time.Now()
	var share *olShare
	var list struct {
		Content []olShare `json:"content"`
	}
	if err := s.OL.Call(ctx, "/api/share/list?page=1&per_page=500", map[string]any{}, &list); err != nil {
		slog.Warn("openlist share list failed", "mod", "openlist", "err", err)
	} else {
		for k := range list.Content {
			sh := &list.Content[k]
			left := 1e9
			if sh.Expires != nil && *sh.Expires != "" {
				if t, err := time.Parse(time.RFC3339, *sh.Expires); err == nil {
					left = t.Sub(now).Seconds()
				}
			}
			if sh.Remark == tag && len(sh.Files) == 1 && sh.Files[0] == target && left > float64(hours)*3600/2 && !sh.Disabled {
				share = sh
				break
			}
		}
	}
	reused := share != nil
	if share == nil {
		exp := now.Add(time.Duration(hours) * time.Hour).UTC().Format("2006-01-02T15:04:05Z")
		var created olShare
		if err := s.OL.Call(ctx, "/api/share/create", map[string]any{"files": []string{target}, "expires": exp, "remark": tag,
			"order_by": "name", "order_direction": "asc"}, &created); err != nil {
			return nil, err
		}
		share = &created
	}
	if share.ID == "" {
		return map[string]any{"ok": false, "error": "OpenList 没返回分享 id"}, nil
	}
	sid := share.ID
	var files []map[string]string
	if single {
		name := it.Name
		if name == "" {
			_, name = splitPath(eps[0].remote)
		}
		files = []map[string]string{{"name": name, "url": base + "/sd/" + sid}}
	} else {
		for _, e := range eps {
			rel := strings.Split(e.remote[len(target)+1:], "/")
			for k, x := range rel {
				rel[k] = url.PathEscape(x)
			}
			name := e.name
			if e.num != 0 {
				name = fmt.Sprintf("S%02dE%02d ", e.season, e.num) + name
			}
			files = append(files, map[string]string{"name": name, "url": base + "/sd/" + sid + "/" + strings.Join(rel, "/")})
		}
	}
	var expires any
	if share.Expires != nil {
		expires = *share.Expires
	}
	return map[string]any{"ok": true, "id": sid, "url": base + "/@s/" + sid, "expires": expires, "title": it.Name, "type": typ,
		"reused": reused, "files": files}, nil
}

// commonDir is os.path.commonpath over paths (component-wise).
func commonDir[T any](first string, rest []T, path func(T) string) string {
	parts := strings.Split(first, "/")
	for _, x := range rest {
		other := strings.Split(path(x), "/")
		n := 0
		for n < len(parts) && n < len(other) && parts[n] == other[n] {
			n++
		}
		parts = parts[:n]
	}
	return strings.Join(parts, "/")
}

// ---------- media and subtitles ----------

// embyFull reads one item as the request's Emby user (APP_TOKEN: the server's), with media sources and streams.
func (s *S) embyFull(ctx context.Context, id string) (*emby.Item, error) {
	uid := s.Emby.UID(ctx)
	if uid == "" {
		return nil, httpx.Errf(503, "服务端还没登录 Emby 用户")
	}
	var it emby.Item
	err := s.Emby.UserGet(ctx, "/Users/"+uid+"/Items/"+id, url.Values{"Fields": {embyFields + ",MediaSources,MediaStreams,OriginalTitle,Overview,Genres,Studios,People,Tags"}}, &it)
	if ue, ok := err.(*httpx.UpstreamError); ok && (ue.Status == 404 || ue.Status == 400) {
		return nil, httpx.Errf(404, "Emby 里没有这个条目")
	}
	if err != nil {
		return nil, err
	}
	if it.ID == "" {
		return nil, httpx.Errf(404, "Emby 里没有这个条目")
	}
	return &it, nil
}

// One item's files: the strm in the library, what it points at, container, size, bitrate and every stream.
func (s *S) embyMedia(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	it, err := s.embyFull(r.Context(), id)
	if err != nil {
		return nil, err
	}
	var runtime any
	if it.RunTimeTicks != 0 {
		runtime = int64(math.Floor(float64(it.RunTimeTicks)/1e7 + 0.5))
	}
	sources := []map[string]any{}
	for _, m := range it.MediaSources {
		streams := []map[string]any{}
		for _, x := range m.MediaStreams {
			title := x.DisplayTitle
			if title == "" {
				title = x.Title
			}
			st := map[string]any{"index": x.Index, "type": x.Type, "codec": x.Codec, "lang": x.Language, "title": title, "external": x.IsExternal, "default": x.IsDefault}
			switch x.Type {
			case "Video":
				st["width"], st["height"] = x.Width, x.Height
			case "Audio":
				st["channels"] = x.Channels
			}
			if x.IsExternal && x.Path != "" {
				st["file"] = x.Path
			}
			streams = append(streams, st)
		}
		sources = append(sources, map[string]any{"id": m.ID, "target": m.Path, "container": m.Container, "size": m.Size, "bitrate": m.Bitrate, "streams": streams})
	}
	providers := it.ProviderIds
	if providers == nil {
		providers = map[string]string{}
	}
	return map[string]any{"id": it.ID, "name": it.Name, "type": it.Type, "series": strPtr(it.SeriesName), "season": it.ParentIndexNumber,
		"episode": it.IndexNumber, "path": it.Path, "runtime": runtime, "providers": providers, "sources": sources}, nil
}

// Subtitles of an item: embedded tracks (Emby), and files beside the strm in the library and beside the video on 115.
func (s *S) embySubtitles(w http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	it, err := s.embyFull(r.Context(), id)
	if err != nil {
		return nil, err
	}
	embedded := []map[string]any{}
	files := map[string]any{"ok": false, "error": "没有媒体来源"}
	if len(it.MediaSources) > 0 {
		src := it.MediaSources[0]
		for _, x := range src.MediaStreams {
			if x.Type != "Subtitle" || x.IsExternal {
				continue
			}
			title := x.DisplayTitle
			if title == "" {
				title = x.Title
			}
			embedded = append(embedded, map[string]any{"index": x.Index, "lang": x.Language, "title": title, "codec": x.Codec})
		}
		if src.Path != "" {
			files = s.subsList(r.Context(), src.Path, it.Path)
		}
	}
	out := map[string]any{"embedded": embedded, "files": []any{}}
	if files["ok"] == true {
		out["files"] = files["subs"]
	} else {
		out["filesError"] = files["error"]
	}
	return out, nil
}

var (
	subDirRx  = regexp.MustCompile(`(?i)^(subs?|subtitles?|字幕|sc|tc|chs|cht)$`)
	subLangs  = []string{"chs", "cht", "sc", "tc", "jpsc", "jptc", "zh", "chi", "eng", "en", "jpn", "ja"}
	subLangRx = func() []*regexp.Regexp {
		out := make([]*regexp.Regexp, len(subLangs))
		for k, t := range subLangs {
			out[k] = regexp.MustCompile(`(?i)[._\[\(\s]` + t + `[._\]\)\s]`)
		}
		return out
	}()
	strmLinkRx = regexp.MustCompile(`^https?://[^/]+/d(/[^?]+)`)
)

type subFile struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Match  int    `json:"match"`
	Lang   string `json:"lang"`
	Format string `json:"format"`
	Where  string `json:"where"`
}

// subFiles lists subtitle files in d and its subtitle folders (Subs/, 字幕/ …, at most 3). match: 2 = same stem
// as the video, 1 = same episode number, 0 = other.
func (s *S) subFiles(ctx context.Context, d, stem string, ep *epNum, where string) ([]subFile, error) {
	entries, err := s.OL.List(ctx, d, false)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir && subDirRx.MatchString(e.Name) {
			dirs = append(dirs, e.Name)
		}
	}
	if len(dirs) > 3 {
		dirs = dirs[:3]
	}
	found := []subFile{}
	scan := func(dir string, items []clients.Entry) {
		for _, e := range items {
			n := e.Name
			if e.IsDir || !isSubtitle(n) {
				continue
			}
			match := 0
			if strings.HasPrefix(n, stem) {
				match = 2
			} else if ep != nil {
				if fe := epOf(n); fe != nil && fe.ep == ep.ep && (fe.season == -1 || fe.season == ep.season) {
					match = 1
				}
			}
			lang := ""
			probe := "." + stemOf(n) + "."
			for k, rx := range subLangRx {
				if rx.MatchString(probe) {
					lang = subLangs[k]
					break
				}
			}
			ext := strings.ToLower(n[strings.LastIndex(n, ".")+1:])
			found = append(found, subFile{Name: n, Path: dir + "/" + n, Size: e.Size, Match: match, Lang: lang, Format: ext, Where: where})
		}
	}
	scan(d, entries)
	for _, n := range dirs {
		sub, err := s.OL.List(ctx, d+"/"+n, false)
		if err != nil {
			continue
		}
		scan(d+"/"+n, sub)
	}
	return found, nil
}

// subsList: subtitle files beside the video on 115 (url = the strm's OpenList link or a 115 path) and, with strm
// (the Emby path of the strm), beside the strm in the library. Shape of the plugin's /hub/subs/list.
func (s *S) subsList(ctx context.Context, link, strm string) map[string]any {
	libFound := []subFile{}
	if lib := s.libOL(strm); lib != "" {
		ld, lname := splitPath(lib)
		stem := strings.TrimSuffix(lname, ".strm")
		if fs, err := s.subFiles(ctx, ld, stem, epOf(lname), "library"); err != nil {
			slog.Warn("library subtitles list failed", "mod", "subs", "err", err)
		} else {
			for _, f := range fs {
				if f.Match > 0 {
					libFound = append(libFound, f)
				}
			}
		}
	}
	remote := link
	if m := strmLinkRx.FindStringSubmatch(link); m != nil {
		if p, err := url.PathUnescape(m[1]); err == nil {
			remote = p
		} else {
			remote = m[1]
		}
	}
	if !strings.HasPrefix(remote, s.Cfg.MediaRoot+"/") || strings.Contains(remote, "..") {
		return map[string]any{"ok": false, "error": "不在 115 媒体目录里"}
	}
	d, video := splitPath(remote)
	found, err := s.subFiles(ctx, d, stemOf(video), epOf(video), "115")
	if err != nil {
		return map[string]any{"ok": false, "error": "列目录失败：" + errText(err)}
	}
	sort.SliceStable(found, func(a, b int) bool {
		if found[a].Match != found[b].Match {
			return found[a].Match > found[b].Match
		}
		return found[a].Name < found[b].Name
	})
	subs := append(libFound, found...)
	if len(subs) > 80 {
		subs = subs[:80]
	}
	return map[string]any{"ok": true, "dir": d, "video": video, "subs": subs}
}

var subMime = map[string]string{"srt": "application/x-subrip", "vtt": "text/vtt", "ass": "text/x-ssa", "ssa": "text/x-ssa"}

// subsFile: one subtitle file (≤ 20 MB) from 115 or the library; text formats re-encoded to UTF-8 (many Chinese
// .srt are GBK), image formats (sup / idx) untouched.
func (s *S) subsFile(w http.ResponseWriter, r *http.Request) (any, error) {
	p := r.URL.Query().Get("path")
	if p == "" || runeLen(p) > 2000 {
		return nil, httpx.BadRequest("")
	}
	if !strings.HasPrefix(p, "/") {
		// online sources (assrt:… / xunlei:…) come from /v1/subs/search, not ported yet
		return nil, httpx.Errf(501, "在线字幕：Go 版服务端还没实现（第二阶段）")
	}
	inside := strings.HasPrefix(p, s.Cfg.MediaRoot+"/") || strings.HasPrefix(p, s.Cfg.LibOLRoot+"/")
	if !inside || strings.Contains(p, "..") || !isSubtitle(p) {
		w.WriteHeader(404)
		return httpx.Raw{}, nil
	}
	ctx := r.Context()
	e, err := s.OL.GetEntry(ctx, p)
	if err != nil {
		return nil, err
	}
	if e == nil {
		w.WriteHeader(404)
		return httpx.Raw{}, nil
	}
	if e.Size > 20<<20 {
		w.WriteHeader(413)
		return httpx.Raw{}, nil
	}
	data, err := s.OL.Read(ctx, p, "")
	if err != nil {
		return nil, err
	}
	ext := strings.ToLower(p[strings.LastIndex(p, ".")+1:])
	mime, text := subMime[ext]
	if text {
		data = decodeSubtitle(data)
		mime += "; charset=utf-8"
	} else {
		mime = "application/octet-stream"
	}
	w.Header().Set("content-type", mime)
	w.Header().Set("cache-control", "private, max-age=3600")
	w.WriteHeader(200)
	_, _ = w.Write(data)
	return httpx.Raw{}, nil
}

// driveList: one folder of the 115 media root (via OpenList) or of the library, read-only.
func (s *S) driveList(w http.ResponseWriter, r *http.Request) (any, error) {
	p := r.URL.Query().Get("path")
	if runeLen(p) > 2000 {
		return nil, httpx.BadRequest("")
	}
	root, lib := s.Cfg.MediaRoot, s.Cfg.LibOLRoot
	if p == "" {
		p = root
	}
	p = strings.TrimRight(p, "/")
	if strings.Contains(p, "..") || !(p == root || strings.HasPrefix(p, root+"/") || p == lib || strings.HasPrefix(p, lib+"/")) {
		return map[string]any{"ok": false, "error": fmt.Sprintf("只能看 %s 和 %s 下面", root, lib)}, nil
	}
	entries, err := s.OL.List(r.Context(), p, false)
	if err != nil {
		return map[string]any{"ok": false, "error": "列目录失败：" + errText(err)}, nil
	}
	type row struct {
		Name     string `json:"name"`
		Dir      bool   `json:"dir"`
		Size     int64  `json:"size"`
		Modified string `json:"modified"`
	}
	rows := make([]row, 0, len(entries))
	for _, e := range entries {
		m := e.Modified
		if len(m) > 19 {
			m = m[:19]
		}
		rows = append(rows, row{e.Name, e.IsDir, e.Size, m})
	}
	sort.SliceStable(rows, func(a, b int) bool {
		if rows[a].Dir != rows[b].Dir {
			return rows[a].Dir
		}
		return rows[a].Name < rows[b].Name
	})
	total := len(rows)
	if len(rows) > 300 {
		rows = rows[:300]
	}
	return map[string]any{"ok": true, "path": p, "roots": map[string]string{"115": root, "library": lib}, "total": total, "items": rows}, nil
}

// shareBase: where share links point (must be reachable from outside).
func shareBase(s *S) string {
	if v := envShareBase(); v != "" {
		return v
	}
	return s.Cfg.OpenListPublic
}
