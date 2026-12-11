package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/cache"
	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
)

// Downloaders: NAS qBittorrent, 115 offline tasks and OpenList tasks (the plugin's /hub/qb, /hub/offline,
// /hub/openlist). Shapes = QbTorrent / OfflineTask / OlTask in app/src/lib/api.ts.
func (s *S) registerDownloaders(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/qb", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		filter, err := oneOf(httpx.Query(r), "filter", "all", "all", "downloading", "seeding", "completed", "paused", "active", "inactive", "stalled", "errored")
		if err != nil {
			return nil, err
		}
		torrents, transfer, err := s.qbList(r.Context(), filter)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "torrents": torrents, "transfer": transfer}, nil
	}))

	mux.HandleFunc("POST /v1/qb/action", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Hashes      []string `json:"hashes"`
			Action      string   `json:"action"`
			DeleteFiles bool     `json:"deleteFiles"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if !validHashes(b.Hashes) {
			return nil, httpx.BadRequest("")
		}
		switch b.Action {
		case "pause", "resume", "delete", "recheck", "reannounce":
		default:
			return nil, httpx.BadRequest("")
		}
		if !s.QB.Configured() {
			return nil, httpx.Errf(503, "没有配置 qBittorrent（QB_URL）")
		}
		ctx := r.Context()
		hs := strings.Join(b.Hashes, "|")
		code := 200
		var err error
		switch b.Action {
		case "pause", "resume":
			s.QB.Pause(ctx, hs, b.Action == "pause")
		case "delete":
			code, err = s.QB.Post(ctx, "/api/v2/torrents/delete", url.Values{"hashes": {hs}, "deleteFiles": {fmt.Sprint(b.DeleteFiles)}})
		default:
			code, err = s.QB.Post(ctx, "/api/v2/torrents/"+b.Action, url.Values{"hashes": {hs}})
		}
		if err != nil {
			return nil, err
		}
		slog.Info("qb action", "mod", "qb", "action", b.Action, "n", len(b.Hashes), "code", code)
		return map[string]any{"ok": code == 200, "code": code}, nil
	}))

	mux.HandleFunc("GET /v1/offline", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		tasks, err := s.offlineTasks(r.Context(), 3)
		if err != nil {
			return nil, err
		}
		mine := s.ownTaskDirs()
		rows := make([]map[string]any, 0, len(tasks))
		for h, t := range tasks {
			dir, ours := mine[h]
			var d any
			if ours {
				d = dir
			}
			rows = append(rows, map[string]any{"hash": h, "name": t.Name, "size": t.Size, "percent": t.PercentDone, "status": t.Status,
				"rate": t.Rate, "peers": t.Peers, "added": t.AddTime, "updated": t.LastUpdate, "dir": d, "ours": ours})
		}
		sort.SliceStable(rows, func(a, b int) bool { return rows[a]["added"].(int64) > rows[b]["added"].(int64) })
		return map[string]any{"ok": true, "tasks": rows}, nil
	}))

	mux.HandleFunc("POST /v1/offline/delete", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Hashes []string `json:"hashes"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if !validHashes(b.Hashes) {
			return nil, httpx.BadRequest("")
		}
		if !s.C115.Configured() {
			return nil, httpx.Errf(503, "没有配置 115（COOKIE_115）")
		}
		n := 0
		for _, h := range b.Hashes {
			if err := s.C115.TaskDel(r.Context(), strings.ToLower(h)); err != nil {
				slog.Warn("115 offline task delete failed", "mod", "115", "hash", h, "err", err)
				continue
			}
			n++
		}
		cache.Forget(offlineKey + ":3")
		return map[string]any{"ok": true, "deleted": n}, nil
	}))

	mux.HandleFunc("GET /v1/openlist", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		if !s.OL.Configured() {
			return nil, httpx.Errf(503, "没有配置 OpenList（OPENLIST_URL / OPENLIST_PASS）")
		}
		kinds := []string{"copy", "upload", "offline_download", "offline_download_transfer"}
		out := map[string]any{"ok": true}
		var mu sync.Mutex
		var wg sync.WaitGroup
		groups := map[string]map[string]any{}
		for _, k := range kinds {
			groups[k] = map[string]any{}
			for _, done := range []bool{false, true} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					data, err := s.OL.Tasks(r.Context(), k, done)
					if err != nil {
						slog.Warn("openlist tasks failed", "mod", "openlist", "kind", k, "done", done, "err", err)
						data = nil
					}
					if done && len(data) > 30 {
						data = data[len(data)-30:]
					}
					rows := make([]map[string]any, 0, len(data))
					for _, d := range data {
						rows = append(rows, map[string]any{"id": d["id"], "name": d["name"], "state": d["state"], "status": d["status"],
							"progress": d["progress"], "error": d["error"], "total": d["total_bytes"], "start": d["start_time"], "end": d["end_time"]})
					}
					key := "undone"
					if done {
						key = "done"
					}
					mu.Lock()
					groups[k][key] = rows
					mu.Unlock()
				}()
			}
		}
		wg.Wait()
		for k, g := range groups {
			out[k] = g
		}
		return out, nil
	}))
}

var hashRx = regexp.MustCompile(`^[0-9a-f]{40}$`)

func validHashes(hs []string) bool {
	if len(hs) < 1 || len(hs) > 100 {
		return false
	}
	for _, h := range hs {
		if !hashRx.MatchString(h) {
			return false
		}
	}
	return true
}

var qbKeys = []string{"hash", "name", "size", "total_size", "progress", "dlspeed", "upspeed", "eta", "state", "category",
	"added_on", "completion_on", "num_seeds", "num_leechs", "ratio", "save_path", "tags"}

// qbList: torrents (newest first, the keys the app uses) and the transfer info.
func (s *S) qbList(ctx context.Context, filter string) ([]map[string]any, map[string]any, error) {
	if !s.QB.Configured() {
		return nil, nil, httpx.Errf(503, "没有配置 qBittorrent（QB_URL）")
	}
	var list []map[string]any
	if err := s.QB.Get(ctx, "/api/v2/torrents/info", url.Values{"filter": {filter}, "sort": {"added_on"}, "reverse": {"true"}}, &list); err != nil {
		return nil, nil, fmt.Errorf("qBittorrent 读取失败：%v", err)
	}
	rows := make([]map[string]any, 0, len(list))
	for _, t := range list {
		row := make(map[string]any, len(qbKeys))
		for _, k := range qbKeys {
			row[k] = t[k]
		}
		rows = append(rows, row)
	}
	transfer := map[string]any{}
	if err := s.QB.Get(ctx, "/api/v2/transfer/info", url.Values{}, &transfer); err != nil {
		slog.Warn("qb transfer info failed", "mod", "qb", "err", err)
		transfer = map[string]any{}
	}
	return rows, transfer, nil
}

// qbSummary for the overview: active torrents and the current speeds.
func (s *S) qbSummary(ctx context.Context) (map[string]any, error) {
	rows, tr, err := s.qbList(ctx, "active")
	if err != nil {
		return nil, err
	}
	num := func(v any) float64 {
		f, _ := v.(float64)
		return f
	}
	return map[string]any{"active": len(rows), "dl": num(tr["dl_info_speed"]), "up": num(tr["up_info_speed"])}, nil
}

const offlineKey = "c115:offline"

// offlineTasks: 115 offline tasks, memoised 10 s like the plugin (the page polls every 15 s).
func (s *S) offlineTasks(ctx context.Context, pages int) (map[string]clients.OfflineTask, error) {
	if !s.C115.Configured() {
		return nil, httpx.Errf(503, "没有配置 115（COOKIE_115）")
	}
	return cache.Remember(fmt.Sprintf("%s:%d", offlineKey, pages), 10*time.Second, func() (map[string]clients.OfflineTask, error) {
		return s.C115.Tasks(ctx, pages)
	})
}

// ownTaskDirs: info hash → target folder of the ingest tasks this server submitted.
func (s *S) ownTaskDirs() map[string]string {
	out := map[string]string{}
	all, err := s.St.All("tasks")
	if err != nil {
		slog.Warn("tasks read failed", "mod", "offline", "err", err)
		return out
	}
	for h, raw := range all {
		var t struct {
			Dir string `json:"dir"`
		}
		_ = json.Unmarshal(raw, &t)
		out[strings.ToLower(h)] = t.Dir
	}
	return out
}
