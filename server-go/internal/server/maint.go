package server

import (
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
)

// The plugin's maintenance routes that the ops skill and hand fixes use: the selection policy (/policy),
// per-work ingest overrides (/override) and a submitted task's ingest parameters (/task_meta).
func (s *S) registerMaint(mux *http.ServeMux) {
	// GET: the effective selection policy (stored settings.policy, else POLICY, merged over the defaults).
	mux.HandleFunc("GET /v1/policy", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]any{"ok": true, "policy": s.Policy(), "stored": s.storedPolicy() != ""}, nil
	}))
	// POST {policy: {...some keys...}}: merged into the effective policy (nested objects key by key) and stored;
	// {reset: true} drops the stored one (back to POLICY / the defaults).
	mux.HandleFunc("POST /v1/policy", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b struct {
			Policy map[string]any `json:"policy"`
			Reset  bool           `json:"reset"`
		}
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		if b.Reset {
			if err := s.St.Delete("settings", "policy"); err != nil {
				return nil, err
			}
			slog.Info("policy reset", "mod", "server")
			return map[string]any{"ok": true, "policy": s.Policy(), "stored": false}, nil
		}
		if len(b.Policy) == 0 {
			return nil, httpx.BadRequest("policy 为空")
		}
		cur := map[string]any{}
		raw, _ := json.Marshal(s.Policy())
		_ = json.Unmarshal(raw, &cur)
		for k, v := range b.Policy {
			if vm, ok := v.(map[string]any); ok {
				if cm, ok := cur[k].(map[string]any); ok {
					for kk, vv := range vm {
						cm[kk] = vv
					}
					continue
				}
			}
			cur[k] = v
		}
		out, _ := json.Marshal(cur)
		var check policy.Policy
		if err := json.Unmarshal(out, &check); err != nil {
			return nil, httpx.Errf(400, "策略格式不对：%v", err)
		}
		if err := s.St.Put("settings", "policy", string(out)); err != nil {
			return nil, err
		}
		slog.Info("policy updated", "mod", "server", "keys", len(b.Policy))
		return map[string]any{"ok": true, "policy": s.Policy(), "stored": true}, nil
	}))

	mux.HandleFunc("GET /v1/overrides", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return map[string]any{"ok": true, "overrides": s.Pipe.SortedOverrides()}, nil
	}))
	// POST {tmdbid, season, …extra}: parameters for the next downloads of that work + season (merged_season,
	// ep_offset, merge_into "动漫/<folder>"); only tmdbid + season deletes it.
	mux.HandleFunc("POST /v1/overrides", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		var b map[string]any
		if err := httpx.Body(r, &b); err != nil {
			return nil, err
		}
		id, ok := b["tmdbid"].(float64)
		if !ok || id <= 0 {
			return nil, httpx.BadRequest("需要 tmdbid")
		}
		var season *int
		if v, ok := b["season"].(float64); ok && v > 0 {
			n := int(v)
			season = &n
		}
		extra := map[string]any{}
		for k, v := range b {
			if k != "tmdbid" && k != "season" && v != nil {
				extra[k] = v
			}
		}
		if err := s.Pipe.SetOverride(int(id), season, extra); err != nil {
			return nil, err
		}
		slog.Info("override", "mod", "server", "tmdbid", int(id), "season", season, "keys", len(extra))
		return map[string]any{"ok": true, "overrides": s.Pipe.SortedOverrides()}, nil
	}))

	// POST {meta: {merged_season, ep_offset, season_starts, ep_max, …}}: change a task's ingest parameters (null
	// deletes a key); then retry its strm step.
	mux.HandleFunc("POST /v1/pipeline/{hash}/meta", j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		h, err := hashParam(r)
		if err != nil {
			return nil, err
		}
		var b struct {
			Meta map[string]any `json:"meta"`
		}
		if err := httpx.Body(r, &b); err != nil || len(b.Meta) == 0 {
			return nil, httpx.BadRequest("需要 meta")
		}
		for _, k := range []string{"kind", "pick"} {
			if _, ok := b.Meta[k]; ok {
				return nil, httpx.Errf(400, "不能改 %s", k)
			}
		}
		meta, ok := s.Pipe.SetTaskMeta(h, b.Meta)
		if !ok {
			return map[string]any{"ok": false, "error": "任务不存在"}, nil
		}
		s.Pipe.Event(h, "manual", "改了入库参数，重新生成 strm 后生效", "info")
		return map[string]any{"ok": true, "hash": h, "meta": meta}, nil
	}))
}

func (s *S) storedPolicy() string {
	var raw string
	_ = s.St.Get("settings", "policy", &raw)
	return raw
}
