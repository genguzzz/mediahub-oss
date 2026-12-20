// Package migrate imports the state of the MoviePilot plugin Prowlarr115 and MoviePilot's subscriptions into the
// Go store, once, when a deployment switches from Node + MoviePilot to this server.
//
// Input: one JSON dump made on the MoviePilot host:
//
//	{"plugindata": {<key>: <value>, …},   // table plugindata, plugin_id = Prowlarr115 (tasks, events, blacklist,
//	                                       // ended_subs, hentai, hentai_catalog, …)
//	 "subscribe":  [<row>, …],             // table subscribe, every column
//	 "identity":   [{id, tmdbid, season, offset, source}, …],   // the plugin's /sub_identity answer
//	 "bangumi":    {"<bangumi id>": {tmdbid, season, offset}, …}}  // checked by hand where the plugin had no mapping
//
// Task records keep the plugin's field names (pipeline.Task was ported from them), so they are copied as they are.
// MoviePilot numbers a Bangumi-sourced subscription's episodes from 1; here every subscription is in TMDb numbering
// with Start = first wanted TMDb episode, so those are shifted by the plugin's identity offset.
package migrate

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/genguzzz/mediahub-oss/server-go/internal/adult"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
)

type Dump struct {
	PluginData map[string]json.RawMessage `json:"plugindata"`
	Subscribe  []map[string]any           `json:"subscribe"`
	Identity   []Identity                 `json:"identity"`
	Bangumi    map[string]Identity        `json:"bangumi"`
}

type Identity struct {
	ID     int    `json:"id"`
	TmdbID int    `json:"tmdbid"`
	Season *int   `json:"season"`
	Offset int    `json:"offset"`
	Source string `json:"source"`
}

// Report: what was written and what was left out (with the reason), per collection.
type Report struct {
	Tasks, Events, Blacklist, Ended, Subs, Hentai, Catalog, Overrides int
	Skipped                                                           []string
}

// Plugin writes the dump into st. Records already in st under the same key are replaced: the plugin is the source of
// truth until the switch. Go-only tasks (other keys) are kept.
func Plugin(st *store.Store, d *Dump) (*Report, error) {
	r := &Report{}
	if err := tasks(st, d, r); err != nil {
		return r, err
	}
	if err := events(st, d, r); err != nil {
		return r, err
	}
	if err := blacklist(st, d, r); err != nil {
		return r, err
	}
	if err := ended(st, d, r); err != nil {
		return r, err
	}
	if err := subs(st, d, r); err != nil {
		return r, err
	}
	if err := hentai(st, d, r); err != nil {
		return r, err
	}
	if err := overrides(st, d, r); err != nil {
		return r, err
	}
	return r, nil
}

func tasks(st *store.Store, d *Dump, r *Report) error {
	var all map[string]json.RawMessage
	if err := unmarshal(d.PluginData["tasks"], &all); err != nil {
		return fmt.Errorf("tasks: %w", err)
	}
	for h, raw := range all {
		raw, err := normaliseTask(raw)
		if err != nil {
			r.Skipped = append(r.Skipped, fmt.Sprintf("任务 %s：%v", h, err))
			continue
		}
		var t pipeline.Task
		if err := json.Unmarshal(raw, &t); err != nil {
			r.Skipped = append(r.Skipped, fmt.Sprintf("任务 %s：%v", h, err))
			continue
		}
		if t.Status == "scraping" && t.Meta.Str("kind") == "av" {
			// the plugin had a status for 「MDC is scraping」; here that is a done AV task with meta.mdc
			t.Status = "done"
			if t.Meta == nil {
				t.Meta = pipeline.Meta{}
			}
			t.Meta["mdc"] = "scraping"
		}
		if err := st.Put("tasks", strings.ToLower(h), &t); err != nil {
			return err
		}
		r.Tasks++
	}
	return nil
}

// normaliseTask turns the plugin's task shape into this server's where they differ:
//   - buffer.uploading / uploaded: {name: {"since": ts}} → {name: ts}
//   - meta.episodes: the plugin kept the release's own numbers and added meta.ep_offset when showing them; here
//     meta.episodes is library numbering (ep_offset stays, the strm step still needs it for the files)
func normaliseTask(raw json.RawMessage) (json.RawMessage, error) {
	var t map[string]any
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, err
	}
	if b, _ := t["buffer"].(map[string]any); b != nil {
		for _, k := range []string{"uploading", "uploaded"} {
			if m, _ := b[k].(map[string]any); m != nil {
				for name, v := range m {
					if o, ok := v.(map[string]any); ok {
						m[name] = o["since"]
					}
				}
			}
		}
	}
	if m, _ := t["meta"].(map[string]any); m != nil {
		off, _ := m["ep_offset"].(float64)
		if eps, ok := m["episodes"].([]any); ok && off > 0 {
			for i, e := range eps {
				if n, ok := e.(float64); ok {
					eps[i] = n + off
				}
			}
		}
	}
	return json.Marshal(t)
}

// events: the plugin keeps [at, step, level, msg] per task hash.
func events(st *store.Store, d *Dump, r *Report) error {
	var all map[string][][]any
	if err := unmarshal(d.PluginData["events"], &all); err != nil {
		return fmt.Errorf("events: %w", err)
	}
	for h, evs := range all {
		key := strings.ToLower(h)
		st.DeleteEvents(key)
		for _, e := range evs {
			if len(e) < 4 {
				continue
			}
			at, _ := e[0].(float64)
			st.AddEventAt(key, int64(at), fmt.Sprint(e[1]), fmt.Sprint(e[2]), fmt.Sprint(e[3]))
			r.Events++
		}
	}
	return nil
}

func blacklist(st *store.Store, d *Dump, r *Report) error {
	var all map[string]json.RawMessage
	if err := unmarshal(d.PluginData["blacklist"], &all); err != nil {
		return fmt.Errorf("blacklist: %w", err)
	}
	for h, raw := range all {
		var e pipeline.BlackEntry
		if err := json.Unmarshal(raw, &e); err != nil {
			r.Skipped = append(r.Skipped, fmt.Sprintf("黑名单 %s：%v", h, err))
			continue
		}
		if err := st.Put("blacklist", strings.ToLower(h), &e); err != nil {
			return err
		}
		r.Blacklist++
	}
	return nil
}

// ended: plugin keys are "<source>:<id>:<season>"; here "<tv|movie>:<tmdbid>:<season>". Bangumi keys go through the
// identity of a subscription with the same Bangumi id when there is one.
func ended(st *store.Store, d *Dump, r *Report) error {
	var all map[string]struct {
		At   int64  `json:"at"`
		How  string `json:"how"`
		Name string `json:"name"`
	}
	if err := unmarshal(d.PluginData["ended_subs"], &all); err != nil {
		return fmt.Errorf("ended_subs: %w", err)
	}
	bgm := bangumiIDs(d)
	for k, e := range all {
		p := strings.Split(k, ":")
		if len(p) != 3 {
			r.Skipped = append(r.Skipped, "ended "+k+"：格式不对")
			continue
		}
		tmdb, _ := strconv.Atoi(p[1])
		season, _ := strconv.Atoi(p[2])
		if p[0] == "bangumi" {
			id, ok := bgm[p[1]]
			if !ok || id.Season == nil {
				r.Skipped = append(r.Skipped, fmt.Sprintf("ended %s（%s）：没有对应的 TMDb 条目", k, e.Name))
				continue
			}
			tmdb, season = id.TmdbID, *id.Season
		}
		kind := "tv"
		if season == 0 {
			kind = "movie"
		}
		if err := st.Put("subs_ended", fmt.Sprintf("%s:%d:%d", kind, tmdb, season),
			map[string]any{"at": e.At, "how": e.How, "title": e.Name}); err != nil {
			return err
		}
		r.Ended++
	}
	return nil
}

func subs(st *store.Store, d *Dump, r *Report) error {
	ids := identities(d)
	bgm := bangumiIDs(d)
	maxID := 0
	for _, row := range d.Subscribe {
		id := num(row["id"])
		ident, ok := ids[id]
		if (!ok || ident.TmdbID == 0) && str(row["media_source"]) == "bangumi" {
			ident, ok = bgm[str(row["media_id"])]
		}
		title := str(row["name"])
		if !ok || ident.TmdbID == 0 {
			r.Skipped = append(r.Skipped, fmt.Sprintf("订阅 %d %s：没有 TMDb 身份", id, title))
			continue
		}
		kind := "tv"
		if str(row["type"]) == "电影" {
			kind = "movie"
		}
		s := map[string]any{"id": id, "tmdbid": ident.TmdbID, "type": kind, "title": title, "year": str(row["year"]),
			"state": str(row["state"]), "by": str(row["username"]), "note": []int{}, "start": 1,
			"lastSearch": str(row["last_search"]), "lastUpdate": str(row["last_update"]), "created": 0}
		if p := str(row["poster"]); p != "" {
			s["poster"] = p
		}
		if s["state"] == "" {
			s["state"] = "R"
		}
		if kind == "tv" {
			season := ident.Season
			if season == nil {
				one := 1
				season = &one
			}
			s["season"] = *season
			// TMDb-sourced rows are already in TMDb numbering; Bangumi-sourced ones count from 1 (offset = how far
			// the cour starts into the TMDb season)
			shift := 0
			if str(row["media_source"]) == "bangumi" {
				shift = ident.Offset
			}
			start := num(row["start_episode"])
			if start < 1 {
				start = 1
			}
			start += shift
			if ident.Offset+1 > start {
				start = ident.Offset + 1
			}
			s["start"] = start
			if t := num(row["total_episode"]); t > 0 {
				s["total"] = t + shift
			}
			if row["lack_episode"] != nil {
				s["lack"] = num(row["lack_episode"])
			}
			var note []int
			_ = json.Unmarshal([]byte(str(row["note"])), &note)
			for i := range note {
				note[i] += shift
			}
			if note != nil {
				s["note"] = note
			}
		}
		var have struct {
			TmdbID int `json:"tmdbid"`
		}
		if st.Get("subs", strconv.Itoa(id), &have) == nil && have.TmdbID != ident.TmdbID {
			// a subscription made on this server already uses the id: refuse rather than replace it
			return fmt.Errorf("订阅 %d 已被本服务的另一个订阅（TMDb %d）占用，没有导入；先处理冲突再导入", id, have.TmdbID)
		}
		if err := st.Put("subs", strconv.Itoa(id), s); err != nil {
			return err
		}
		maxID = max(maxID, id)
		r.Subs++
	}
	var seq int
	_ = st.Get("settings", "sub_seq", &seq)
	if maxID > seq {
		return st.Put("settings", "sub_seq", maxID)
	}
	return nil
}

// hentai: plugin hentai.downloaded → one doc per series (collection hentai, the plugin's field names); the follow
// list and the RSS / search bookmarks → settings hentai_catalog.
func hentai(st *store.Store, d *Dump, r *Report) error {
	var h struct {
		Downloaded map[string]json.RawMessage `json:"downloaded"`
		LastRSS    float64                    `json:"last_rss"`
		LastSearch float64                    `json:"last_search"`
		Seen       []string                   `json:"seen_hashes"`
	}
	if err := unmarshal(d.PluginData["hentai"], &h); err != nil {
		return fmt.Errorf("hentai: %w", err)
	}
	for k, raw := range h.Downloaded {
		var sr adult.Series
		if err := json.Unmarshal(raw, &sr); err != nil {
			r.Skipped = append(r.Skipped, fmt.Sprintf("里番 %s：%v", k, err))
			continue
		}
		if sr.Lib == "" {
			sr.Lib = sr.Folder
		}
		if err := st.Put("hentai", k, &sr); err != nil {
			return err
		}
		r.Hentai++
	}
	var cat struct {
		Series  []adult.CatalogEntry `json:"series"`
		Updated any                  `json:"updated"` // a number, or a date string in older plugin data
	}
	if err := unmarshal(d.PluginData["hentai_catalog"], &cat); err != nil {
		return fmt.Errorf("hentai_catalog: %w", err)
	}
	// merge into what this server already follows (plugin entries win on the same title)
	var cur struct {
		Series []adult.CatalogEntry `json:"series"`
	}
	_ = st.Get("settings", "hentai_catalog", &cur)
	seen := map[string]bool{}
	for _, e := range cat.Series {
		seen[e.Title] = true
	}
	for _, e := range cur.Series {
		if !seen[e.Title] {
			cat.Series = append(cat.Series, e)
		}
	}
	if len(h.Seen) > 4000 {
		h.Seen = h.Seen[len(h.Seen)-4000:]
	}
	doc := map[string]any{"series": cat.Series, "updated": int64(numf(cat.Updated)), "last_rss": int64(h.LastRSS),
		"last_search": int64(h.LastSearch), "seen": h.Seen}
	if cat.Series == nil {
		doc["series"] = []adult.CatalogEntry{}
	}
	r.Catalog = len(cat.Series)
	return st.Put("settings", "hentai_catalog", doc)
}

// bangumiIDs: Bangumi id → TMDb identity, from Bangumi-sourced MP subscriptions the plugin mapped, then the
// hand-checked table in the dump.
func bangumiIDs(d *Dump) map[string]Identity {
	ids := identities(d)
	out := map[string]Identity{}
	for _, row := range d.Subscribe {
		if str(row["media_source"]) == "bangumi" {
			if id, ok := ids[num(row["id"])]; ok && id.TmdbID > 0 {
				out[str(row["media_id"])] = id
			}
		}
	}
	for k, v := range d.Bangumi {
		out[k] = v
	}
	return out
}

// overrides: plugin keys "tmdbid|season" with season "None" for a movie → "tmdbid|".
func overrides(st *store.Store, d *Dump, r *Report) error {
	var all map[string]json.RawMessage
	if err := unmarshal(d.PluginData["overrides"], &all); err != nil {
		return fmt.Errorf("overrides: %w", err)
	}
	for k, raw := range all {
		k = strings.TrimSuffix(k, "None")
		if err := st.Put("overrides", k, raw); err != nil {
			return err
		}
		r.Overrides++
	}
	return nil
}

func identities(d *Dump) map[int]Identity {
	out := map[int]Identity{}
	for _, id := range d.Identity {
		out[id.ID] = id
	}
	return out
}

func unmarshal(raw json.RawMessage, v any) error {
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, v)
}

func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func numf(v any) float64 {
	f, _ := v.(float64)
	return f
}

func num(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(x)
		return n
	}
	return 0
}
