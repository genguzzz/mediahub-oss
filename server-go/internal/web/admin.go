package web

// Emby 管理 API for the web UI (/v1/embyadmin/..., admin only via auth.Check). Calls Emby directly with
// EMBY_API_KEY; ids are checked with ^\w+$. Also the player's item info and progress reports, which every
// signed-in user may call and which act as that user with their own Emby token (em.UserGet / UserSend).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

var idRx = regexp.MustCompile(`^\w+$`)

func pathID(r *http.Request, name string) (string, error) {
	id := r.PathValue(name)
	if !idRx.MatchString(id) {
		return "", httpx.BadRequest("编号不对")
	}
	return id, nil
}

// upstream turns an Emby failure into a Chinese message, keeping the status.
func upstream(what string, err error) error {
	if err == nil {
		return nil
	}
	var he *httpx.Error
	if errors.As(err, &he) {
		return err
	}
	st := 502
	var ue *httpx.UpstreamError
	if errors.As(err, &ue) {
		st = ue.Status
	}
	return httpx.Errf(st, "未能%s：%s", what, err.Error())
}

func registerAdmin(mux *http.ServeMux, cfg *config.Config, em *emby.Client) {
	h := func(pattern string, fn httpx.Handler) { mux.HandleFunc(pattern, httpx.JSON(fn)) }
	ok := map[string]any{"ok": true}

	h("GET /v1/embyadmin/info", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var info map[string]any
		if err := em.Get(r.Context(), "/System/Info", nil, &info); err != nil {
			return nil, upstream("读取 Emby 信息", err)
		}
		out := map[string]any{"userConfigured": em.UserID() != ""}
		for _, k := range []string{"ServerName", "Version", "OperatingSystemDisplayName", "HasPendingRestart", "HasUpdateAvailable", "Id"} {
			out[k] = info[k]
		}
		return out, nil
	})

	// 正在播放
	h("GET /v1/embyadmin/sessions", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var ss []struct {
			ID, UserName, Client, DeviceName, ApplicationVersion, LastActivityDate string
			NowPlayingItem                                                         *struct {
				ID                     string `json:"Id"`
				Name, Type, SeriesName string
				ParentIndexNumber      *int
				IndexNumber            *int
				RunTimeTicks           int64
				ImageTags              map[string]string
				SeriesID               string `json:"SeriesId"`
				SeriesPrimaryImageTag  string
			}
			PlayState *struct {
				PositionTicks int64
				IsPaused      bool
				PlayMethod    string
			}
			TranscodingInfo *struct {
				VideoCodec, AudioCodec, Container string
				IsVideoDirect, IsAudioDirect      bool
				TranscodeReasons                  []string
				CompletionPercentage              float64
			}
		}
		if err := em.Get(r.Context(), "/Sessions", nil, &ss); err != nil {
			return nil, upstream("读取会话", err)
		}
		out := []map[string]any{}
		for _, s := range ss {
			if s.NowPlayingItem == nil {
				continue
			}
			n := s.NowPlayingItem
			var img map[string]string
			if t := n.ImageTags["Primary"]; t != "" {
				img = map[string]string{"id": n.ID, "tag": t}
			} else if n.SeriesID != "" && n.SeriesPrimaryImageTag != "" {
				img = map[string]string{"id": n.SeriesID, "tag": n.SeriesPrimaryImageTag}
			}
			row := map[string]any{"id": s.ID, "user": s.UserName, "client": s.Client, "device": s.DeviceName, "lastActivity": s.LastActivityDate,
				"item": map[string]any{"id": n.ID, "name": n.Name, "type": n.Type, "series": n.SeriesName, "season": n.ParentIndexNumber,
					"episode": n.IndexNumber, "runtime": n.RunTimeTicks, "image": img}}
			if p := s.PlayState; p != nil {
				row["position"], row["paused"], row["method"] = p.PositionTicks, p.IsPaused, p.PlayMethod
			}
			if t := s.TranscodingInfo; t != nil {
				row["transcode"] = map[string]any{"video": t.VideoCodec, "audio": t.AudioCodec, "container": t.Container, "videoDirect": t.IsVideoDirect,
					"audioDirect": t.IsAudioDirect, "reasons": t.TranscodeReasons, "progress": t.CompletionPercentage}
			}
			out = append(out, row)
		}
		return map[string]any{"sessions": out}, nil
	})

	// 媒体库 with item counts and scan progress.
	h("GET /v1/embyadmin/libraries", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var vf []struct {
			Name, ItemID, CollectionType, RefreshStatus string
			Locations                                   []string
			RefreshProgress                             *float64
		}
		if err := em.Get(r.Context(), "/Library/VirtualFolders", nil, &vf); err != nil {
			return nil, upstream("读取媒体库", err)
		}
		for i := range vf {
			vf[i].ItemID = vfID(vf[i].ItemID)
		}
		type count struct{ Movie, Series, Episode int }
		counts := make([]count, len(vf))
		var wg sync.WaitGroup
		for i, f := range vf {
			for _, t := range []string{"Movie", "Series", "Episode"} {
				wg.Add(1)
				go func(i int, parent, t string) {
					defer wg.Done()
					ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
					defer cancel()
					res, err := em.Items(ctx, url.Values{"ParentId": {parent}, "Recursive": {"true"}, "IncludeItemTypes": {t}, "Limit": {"0"}})
					if err != nil {
						return
					}
					switch t {
					case "Movie":
						counts[i].Movie = res.TotalRecordCount
					case "Series":
						counts[i].Series = res.TotalRecordCount
					default:
						counts[i].Episode = res.TotalRecordCount
					}
				}(i, f.ItemID, t)
			}
		}
		wg.Wait()
		out := []map[string]any{}
		for i, f := range vf {
			out = append(out, map[string]any{"id": f.ItemID, "name": f.Name, "type": f.CollectionType, "paths": f.Locations,
				"refreshProgress": f.RefreshProgress, "refreshStatus": f.RefreshStatus,
				"movies": counts[i].Movie, "series": counts[i].Series, "episodes": counts[i].Episode})
		}
		return map[string]any{"libraries": out}, nil
	})

	// 扫描：id empty = all libraries.
	h("POST /v1/embyadmin/libraries/scan", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			ID string `json:"id"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if b.ID == "" {
			return ok, upstream("开始扫描", em.Send(r.Context(), "POST", "/Library/Refresh", nil, nil, nil))
		}
		if !idRx.MatchString(b.ID) {
			return nil, httpx.BadRequest("编号不对")
		}
		q := url.Values{"Recursive": {"true"}, "MetadataRefreshMode": {"Default"}, "ImageRefreshMode": {"Default"}}
		return ok, upstream("开始扫描", em.Send(r.Context(), "POST", "/Items/"+b.ID+"/Refresh", q, nil, nil))
	})

	// 刷新元数据: scan (扫描新文件) / missing (补全缺失) / replace (替换全部); images = 替换图片 (not with scan).
	h("POST /v1/embyadmin/items/{id}/refresh", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		var b struct {
			Mode   string `json:"mode"`
			Images bool   `json:"images"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		q := url.Values{"Recursive": {"true"}}
		switch b.Mode {
		case "", "scan":
			q.Set("MetadataRefreshMode", "Default")
			q.Set("ImageRefreshMode", "Default")
			b.Images = false
		case "missing":
			q.Set("MetadataRefreshMode", "FullRefresh")
			q.Set("ImageRefreshMode", "FullRefresh")
		case "replace":
			q.Set("MetadataRefreshMode", "FullRefresh")
			q.Set("ImageRefreshMode", "FullRefresh")
			q.Set("ReplaceAllMetadata", "true")
		default:
			return nil, httpx.BadRequest("刷新方式不对")
		}
		q.Set("ReplaceAllImages", strconv.FormatBool(b.Images))
		return ok, upstream("刷新元数据", em.Send(r.Context(), "POST", "/Items/"+id+"/Refresh", q, nil, nil))
	})

	// 识别: the item and its provider id fields.
	h("GET /v1/embyadmin/items/{id}/identify", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		it, err := itemBrief(r.Context(), em, id)
		if err != nil {
			return nil, err
		}
		var ext []map[string]any
		if err := em.Get(r.Context(), "/Items/"+id+"/ExternalIdInfos", nil, &ext); err != nil {
			return nil, upstream("读取外部编号", err)
		}
		return map[string]any{"item": map[string]any{"id": it.ID, "name": it.Name, "year": it.ProductionYear, "type": it.Type, "providers": it.ProviderIds}, "fields": ext}, nil
	})

	h("POST /v1/embyadmin/items/{id}/identify/search", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		var b struct {
			Name      string            `json:"name"`
			Year      int               `json:"year"`
			Providers map[string]string `json:"providers"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		it, err := itemBrief(r.Context(), em, id)
		if err != nil {
			return nil, err
		}
		kind, err := searchType(it.Type)
		if err != nil {
			return nil, err
		}
		info := map[string]any{"Name": b.Name, "ProviderIds": b.Providers}
		if b.Year > 0 {
			info["Year"] = b.Year
		}
		var res []map[string]any
		body := map[string]any{"SearchInfo": info, "ItemId": id, "IncludeDisabledProviders": true}
		if err := em.Send(r.Context(), "POST", "/Items/RemoteSearch/"+kind, nil, body, &res); err != nil {
			return nil, upstream("搜索", err)
		}
		return map[string]any{"results": res}, nil
	})

	h("POST /v1/embyadmin/items/{id}/identify/apply", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		var b struct {
			Result        map[string]any `json:"result"`
			ReplaceImages bool           `json:"replaceImages"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if len(b.Result) == 0 {
			return nil, httpx.BadRequest("没有选择结果")
		}
		q := url.Values{"ReplaceAllImages": {strconv.FormatBool(b.ReplaceImages)}}
		return ok, upstream("应用识别结果", em.Send(r.Context(), "POST", "/Items/RemoteSearch/Apply/"+id, q, b.Result, nil))
	})

	// 用户
	h("GET /v1/embyadmin/users", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var us []struct {
			ID               string `json:"Id"`
			Name             string
			LastActivityDate string
			LastLoginDate    string
			Policy           struct {
				IsAdministrator, IsDisabled, EnableAllFolders bool
				EnabledFolders                                []string
			}
		}
		if err := em.Get(r.Context(), "/Users", nil, &us); err != nil {
			return nil, upstream("读取用户", err)
		}
		out := []map[string]any{}
		for _, u := range us {
			out = append(out, map[string]any{"id": u.ID, "name": u.Name, "admin": cfg.IsAdmin(u.ID, u.Policy.IsAdministrator), "disabled": u.Policy.IsDisabled,
				"lastActivity": u.LastActivityDate, "lastLogin": u.LastLoginDate, "allFolders": u.Policy.EnableAllFolders, "folders": len(u.Policy.EnabledFolders)})
		}
		return map[string]any{"users": out}, nil
	})

	h("GET /v1/embyadmin/users/{id}/libraries", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		pol, folders, err := userFolders(r.Context(), em, id)
		if err != nil {
			return nil, err
		}
		enabled := strList(pol["EnabledFolders"])
		list := []map[string]any{}
		for _, f := range folders {
			list = append(list, map[string]any{"id": f.ID, "name": f.Name, "enabled": slices.Contains(enabled, f.ID) || f.GUID != "" && slices.Contains(enabled, f.GUID)})
		}
		all, _ := pol["EnableAllFolders"].(bool)
		return map[string]any{"all": all, "folders": list}, nil
	})

	// 可见媒体库: read the whole policy, change two fields, post it back (Emby replaces the whole object).
	h("POST /v1/embyadmin/users/{id}/libraries", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		var b struct {
			All     bool     `json:"all"`
			Folders []string `json:"folders"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		pol, folders, err := userFolders(r.Context(), em, id)
		if err != nil {
			return nil, err
		}
		// Keep the id form the policy already uses (older Emby: folder Id, newer: Guid).
		old := strList(pol["EnabledFolders"])
		useGUID := true
		for _, f := range folders {
			if slices.Contains(old, f.ID) {
				useGUID = false
			}
		}
		ids := []string{}
		for _, want := range b.Folders {
			for _, f := range folders {
				if f.ID == want {
					if useGUID && f.GUID != "" {
						ids = append(ids, f.GUID)
					} else {
						ids = append(ids, f.ID)
					}
				}
			}
		}
		pol["EnableAllFolders"] = b.All
		pol["EnabledFolders"] = ids
		return ok, upstream("保存可见媒体库", em.Send(r.Context(), "POST", "/Users/"+id+"/Policy", nil, pol, nil))
	})

	// 计划任务
	h("GET /v1/embyadmin/tasks", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var ts []struct {
			ID                        string `json:"Id"`
			Name, Category, State     string
			Description, Key          string
			CurrentProgressPercentage *float64
			LastExecutionResult       *struct {
				StartTimeUtc, EndTimeUtc, Status, ErrorMessage string
			}
		}
		if err := em.Get(r.Context(), "/ScheduledTasks", url.Values{"IsHidden": {"false"}}, &ts); err != nil {
			return nil, upstream("读取计划任务", err)
		}
		out := []map[string]any{}
		for _, t := range ts {
			row := map[string]any{"id": t.ID, "name": t.Name, "category": t.Category, "state": t.State, "description": t.Description,
				"key": t.Key, "progress": t.CurrentProgressPercentage}
			if l := t.LastExecutionResult; l != nil {
				row["last"] = map[string]any{"start": l.StartTimeUtc, "end": l.EndTimeUtc, "status": l.Status, "error": l.ErrorMessage}
			}
			out = append(out, row)
		}
		return map[string]any{"tasks": out}, nil
	})

	h("POST /v1/embyadmin/tasks/{id}/run", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return ok, upstream("运行任务", em.Send(r.Context(), "POST", "/ScheduledTasks/Running/"+id, nil, nil, nil))
	})

	h("POST /v1/embyadmin/tasks/{id}/stop", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		return ok, upstream("停止任务", em.Send(r.Context(), "DELETE", "/ScheduledTasks/Running/"+id, nil, nil, nil))
	})

	// 日志 (activity log)
	h("GET /v1/embyadmin/activity", func(w http.ResponseWriter, r *http.Request) (any, error) {
		q := httpx.Query(r)
		start, err := q.Int("start", 0, 0, 1_000_000)
		if err != nil {
			return nil, err
		}
		limit, err := q.Int("limit", 50, 1, 200)
		if err != nil {
			return nil, err
		}
		var res struct {
			Items []struct {
				ID                                        int64 `json:"Id"`
				Name, Type, Date, Severity, ShortOverview string
				Overview                                  string
				UserID                                    string `json:"UserId"`
			}
			TotalRecordCount int
		}
		if err := em.Get(r.Context(), "/System/ActivityLog/Entries", url.Values{"StartIndex": {strconv.Itoa(start)}, "Limit": {strconv.Itoa(limit)}}, &res); err != nil {
			return nil, upstream("读取活动日志", err)
		}
		out := []map[string]any{}
		for _, e := range res.Items {
			ov := e.ShortOverview
			if ov == "" {
				ov = e.Overview
			}
			out = append(out, map[string]any{"id": e.ID, "name": e.Name, "type": e.Type, "date": e.Date, "severity": e.Severity, "overview": ov})
		}
		return map[string]any{"total": res.TotalRecordCount, "items": out}, nil
	})

	// Player: PlaybackInfo + resume position, as the signed-in user (APP_TOKEN: the app's Emby user).
	// The item (title, resume position) answers in milliseconds; the streams (PlaybackInfo) make Emby probe a
	// .strm it hasn't read yet, which reads the file from 115 and takes seconds the first time. The player
	// starts direct play from the first and only waits for the second when the file needs another route.
	h("GET /v1/embyadmin/play/{id}", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		uid := em.UID(r.Context()) // the signed-in user's resume position (APP_TOKEN: the app user's)
		var it emby.Item
		if uid != "" {
			err = em.UserGet(r.Context(), "/Users/"+uid+"/Items/"+id, url.Values{"Fields": {"ProductionYear"}}, &it)
		} else {
			var res *emby.Items
			if res, err = em.Items(r.Context(), url.Values{"Ids": {id}, "Fields": {"ProductionYear"}}); err == nil && len(res.Items) == 0 {
				err = httpx.Errf(404, "Emby 里没有这个条目")
			} else if err == nil {
				it = res.Items[0]
			}
		}
		if err != nil {
			return nil, upstream("读取条目", err)
		}
		var pos float64
		if v, ok := it.UserData["PlaybackPositionTicks"].(float64); ok {
			pos = v
		}
		return map[string]any{"item": map[string]any{"id": it.ID, "name": it.Name, "type": it.Type, "series": it.SeriesName, "seriesId": it.SeriesID,
			"season": it.ParentIndexNumber, "episode": it.IndexNumber, "runtime": it.RunTimeTicks, "year": it.ProductionYear},
			"position": int64(pos), "report": uid != ""}, nil
	})

	h("GET /v1/embyadmin/play/{id}/sources", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		q := url.Values{}
		if uid := em.UID(r.Context()); uid != "" {
			q.Set("UserId", uid)
		}
		var pi struct {
			MediaSources  []map[string]any
			PlaySessionID string `json:"PlaySessionId"`
			ErrorCode     string
		}
		if err := em.UserSend(r.Context(), "POST", "/Items/"+id+"/PlaybackInfo", q, map[string]any{}, &pi); err != nil {
			return nil, upstream("读取播放信息", err)
		}
		if pi.ErrorCode != "" {
			return nil, httpx.Errf(502, "Emby 不允许播放：%s", pi.ErrorCode)
		}
		sources := []map[string]any{}
		for _, s := range pi.MediaSources {
			src := map[string]any{}
			for _, k := range []string{"Id", "Name", "Container", "Size", "Bitrate", "RunTimeTicks", "MediaStreams", "SupportsDirectStream", "SupportsTranscoding", "DefaultAudioStreamIndex", "DefaultSubtitleStreamIndex"} {
				src[k] = s[k]
			}
			sources = append(sources, src)
		}
		return map[string]any{"sources": sources, "playSession": pi.PlaySessionID}, nil
	})

	// The CDN link for direct play, resolved here so the browser points <video> at the 115 CDN itself. The strm
	// URL comes from the item (Emby answers that in milliseconds, without probing) and is asked of OpenList
	// directly, stopping at its redirect: the link is bound to the User-Agent, so the browser's is forwarded.
	// The Emby gateway is not involved: it follows the link to the CDN itself before answering, and that first
	// connection from here to 115 costs 1–4 s the browser then pays again. url "" = not a strm (Emby serves the
	// file): the client plays through /emby.
	noFollow := &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resolve := func(ctx context.Context, id, source, ua string) (string, int64, error) {
		return resolveStream(ctx, cfg, em, noFollow, id, source, ua)
	}
	h("GET /v1/embyadmin/stream/{id}/link", func(w http.ResponseWriter, r *http.Request) (any, error) {
		id, err := pathID(r, "id")
		if err != nil {
			return nil, err
		}
		source := r.URL.Query().Get("source")
		if source != "" && !idRx.MatchString(source) {
			return nil, httpx.Errf(400, "source 不合法")
		}
		loc, took, err := resolve(r.Context(), id, source, r.UserAgent())
		if err != nil {
			return nil, err
		}
		if loc == "" {
			return map[string]any{"url": ""}, nil
		}
		return map[string]any{"url": loc, "ms": took}, nil
	})
	registerRemux(mux, cfg, em, resolve)

	// Progress reports as the signed-in user (APP_TOKEN: the app's user), with that user's token. Skipped when
	// there is no user (APP_TOKEN and the server not signed in).
	h("POST /v1/embyadmin/playing", func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Event         string `json:"event"`
			ItemID        string `json:"itemId"`
			MediaSourceID string `json:"mediaSourceId"`
			PositionTicks int64  `json:"positionTicks"`
			Paused        bool   `json:"paused"`
			PlaySession   string `json:"playSession"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		uid := em.UID(r.Context())
		if uid == "" {
			return map[string]any{"ok": false, "skipped": true}, nil
		}
		if !idRx.MatchString(b.ItemID) || b.MediaSourceID != "" && !idRx.MatchString(b.MediaSourceID) {
			return nil, httpx.BadRequest("编号不对")
		}
		q := url.Values{"MediaSourceId": {b.MediaSourceID}, "PositionTicks": {strconv.FormatInt(max(b.PositionTicks, 0), 10)},
			"IsPaused": {strconv.FormatBool(b.Paused)}, "PlaySessionId": {b.PlaySession}, "PlayMethod": {"DirectStream"}}
		p := "/Users/" + uid + "/PlayingItems/" + b.ItemID
		var err error
		switch b.Event {
		case "start":
			err = em.UserSend(r.Context(), "POST", p, q, nil, nil)
		case "progress":
			err = em.UserSend(r.Context(), "POST", p+"/Progress", q, nil, nil)
		case "stop":
			err = em.UserSend(r.Context(), "DELETE", p, q, nil, nil)
		default:
			return nil, httpx.BadRequest("")
		}
		return ok, upstream("报告播放进度", err)
	})
}

// vfID: VirtualFolders ItemId is a string id; keep only safe ones.
func vfID(s string) string {
	if idRx.MatchString(s) {
		return s
	}
	return ""
}

func itemBrief(ctx context.Context, em *emby.Client, id string) (*emby.Item, error) {
	res, err := em.Items(ctx, url.Values{"Ids": {id}, "Fields": {"ProviderIds,ProductionYear,Path,MediaSources"}})
	if err != nil {
		return nil, upstream("读取条目", err)
	}
	if len(res.Items) == 0 {
		return nil, httpx.Errf(404, "Emby 里没有这个条目")
	}
	return &res.Items[0], nil
}

func searchType(t string) (string, error) {
	switch t {
	case "Movie", "Series", "BoxSet", "Person", "MusicAlbum", "MusicArtist", "Game", "Book", "Trailer", "MusicVideo":
		return t, nil
	case "Season", "Episode":
		return "", httpx.BadRequest("季和单集不能识别，请识别整部剧集")
	}
	return "", httpx.Errf(400, "这种条目（%s）不能识别", t)
}

type folder struct{ ID, GUID, Name string }

func userFolders(ctx context.Context, em *emby.Client, uid string) (map[string]any, []folder, error) {
	var u struct{ Policy map[string]any }
	if err := em.Get(ctx, "/Users/"+uid, nil, &u); err != nil {
		return nil, nil, upstream("读取用户", err)
	}
	if u.Policy == nil {
		return nil, nil, httpx.Errf(502, "Emby 没有返回用户权限")
	}
	var fs []struct {
		ID   string `json:"Id"`
		GUID string `json:"Guid"`
		Name string
	}
	if err := em.Get(ctx, "/Library/SelectableMediaFolders", nil, &fs); err != nil {
		return nil, nil, upstream("读取媒体库", err)
	}
	out := make([]folder, 0, len(fs))
	for _, f := range fs {
		out = append(out, folder{ID: f.ID, GUID: f.GUID, Name: f.Name})
	}
	return u.Policy, out, nil
}

func strList(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, x := range arr {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

// resolveStream: the 115 CDN link of an item's file for the given User-Agent (the link is bound to it), via the
// strm URL and OpenList's redirect. "" = not a strm (Emby serves the file itself). The item is read as the
// request's user (a library they may not see answers 404); without a session, as the admin.
func resolveStream(ctx context.Context, cfg *config.Config, em *emby.Client, noFollow *http.Client, id, source, ua string) (string, int64, error) {
	res, err := em.UserItems(ctx, url.Values{"Ids": {id}, "Fields": {"MediaSources"}}) // only what the request's user may see

	if err != nil {
		return "", 0, upstream("读取条目", err)
	}
	if len(res.Items) == 0 || len(res.Items[0].MediaSources) == 0 {
		return "", 0, httpx.Errf(404, "Emby 里没有这个条目的文件")
	}
	ms := res.Items[0].MediaSources[0]
	for _, m := range res.Items[0].MediaSources {
		if m.ID == source {
			ms = m
		}
	}
	target := ms.Path
	for _, base := range []string{cfg.OpenListPublic, cfg.EmbyPlayURL} { // strm bases that mean "this OpenList"
		if base != "" && strings.HasPrefix(target, base+"/d/") {
			target = cfg.OpenListURL + strings.TrimPrefix(target, base)
		}
	}
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		return "", 0, nil
	}
	req, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return "", 0, httpx.Errf(502, "这个条目的 strm 地址不对")
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Range", "bytes=0-0")
	t0 := time.Now()
	resp, err := noFollow.Do(req)
	if err != nil {
		return "", 0, upstream("读取播放地址", err)
	}
	resp.Body.Close()
	took := time.Since(t0).Milliseconds()
	if took > 2000 {
		slog.Info("slow stream link", "mod", "web", "item", id, "ms", took)
	}
	loc := resp.Header.Get("Location")
	if resp.StatusCode >= 400 {
		slog.Warn("stream link failed", "mod", "web", "item", id, "status", resp.StatusCode)
		return "", 0, httpx.Errf(502, "读取不到这个文件（OpenList 返回 %d）：115 里的文件可能已被移动或删除，可以在媒体库里重新入库", resp.StatusCode)
	}
	u, err := url.Parse(loc)
	if resp.StatusCode < 300 || err != nil || u.Scheme != "https" && u.Scheme != "http" {
		return "", 0, nil // served by OpenList itself (not 115): play through /emby
	}
	return loc, took, nil
}
