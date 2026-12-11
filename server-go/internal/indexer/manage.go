package indexer

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"
)

func LangName(l string) string {
	if n := langName[l]; n != "" {
		return n
	}
	return l
}

func PrivacyName(p string) string { return privacyName[p] }

// SortedDirect: the direct sources' ids in registry order (adult ones hidden unless allowed by the caller).
func SortedDirect() []string {
	ids := make([]string, 0, len(Direct))
	for _, d := range Direct {
		ids = append(ids, d.ID)
	}
	return ids
}

func errText(body any) string {
	if xs, ok := body.([]any); ok {
		var parts []string
		for _, x := range xs {
			if m, ok := x.(map[string]any); ok {
				parts = append(parts, fmt.Sprint(m["errorMessage"]))
			}
		}
		return strings.Join(parts, "；")
	}
	s := fmt.Sprint(body)
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// Catalog: every torrent definition; public ones can be added in one tap.
func (p *Prowlarr) Catalog(ctx context.Context) (map[string]any, error) {
	var schema []Indexer
	code, err := p.Call(ctx, "GET", "/indexer/schema", nil, 60*time.Second, &schema)
	if err != nil || code != 200 {
		return map[string]any{"ok": false, "error": fmt.Sprintf("Prowlarr 返回 %d：%v", code, err)}, nil
	}
	ix, _ := p.Indexers(ctx)
	have := map[string]int{}
	for _, i := range ix {
		have[i.DefinitionName] = i.ID
	}
	items := []map[string]any{}
	for _, d := range schema {
		if d.Protocol != "torrent" {
			continue
		}
		var added any
		if id, ok := have[d.DefinitionName]; ok {
			added = id
		}
		row := map[string]any{"name": d.Name, "addedId": added, "addable": d.Privacy == "public"}
		for k, v := range IndexerMeta(d) {
			row[k] = v
		}
		items = append(items, row)
	}
	sort.SliceStable(items, func(a, b int) bool {
		x, y := items[a], items[b]
		if x["addable"] != y["addable"] {
			return x["addable"] == true
		}
		if (x["lang"] == "zh") != (y["lang"] == "zh") {
			return x["lang"] == "zh"
		}
		return strings.ToLower(fmt.Sprint(x["name"])) < strings.ToLower(fmt.Sprint(y["name"]))
	})
	return map[string]any{"ok": true, "items": items}, nil
}

// Add a public definition.
func (p *Prowlarr) Add(ctx context.Context, def string) map[string]any {
	var schema []map[string]any
	code, err := p.Call(ctx, "GET", "/indexer/schema", nil, 60*time.Second, &schema)
	if err != nil || code != 200 {
		return map[string]any{"ok": false, "error": "没有这个索引器定义"}
	}
	var d map[string]any
	for _, x := range schema {
		if x["definitionName"] == def {
			d = x
		}
	}
	if d == nil {
		return map[string]any{"ok": false, "error": "没有这个索引器定义"}
	}
	if d["privacy"] != "public" {
		return map[string]any{"ok": false, "error": "这个站需要账号，请在 Prowlarr 网页里添加并填写凭据"}
	}
	var profiles []map[string]any
	_, _ = p.Call(ctx, "GET", "/appprofile", nil, 15*time.Second, &profiles)
	prof := any(1)
	if len(profiles) > 0 {
		prof = profiles[0]["id"]
	}
	d["enable"], d["priority"], d["appProfileId"], d["tags"] = true, 25, prof, []any{}
	var body any
	code, err = p.Call(ctx, "POST", "/indexer", d, 60*time.Second, &body)
	if err != nil || (code != 200 && code != 201) {
		return map[string]any{"ok": false, "error": fmt.Sprintf("添加失败（%d）：%s", code, errText(body))}
	}
	m, _ := body.(map[string]any)
	slog.Info("prowlarr indexer added", "mod", "indexer", "name", d["name"])
	return map[string]any{"ok": true, "id": m["id"], "name": m["name"]}
}

func (p *Prowlarr) SetEnable(ctx context.Context, id int, enable bool) map[string]any {
	var cur map[string]any
	code, err := p.Call(ctx, "GET", fmt.Sprintf("/indexer/%d", id), nil, 15*time.Second, &cur)
	if err != nil || code != 200 || cur == nil {
		return map[string]any{"ok": false, "error": "没有这个索引器"}
	}
	cur["enable"] = enable
	var body any
	code, err = p.Call(ctx, "PUT", fmt.Sprintf("/indexer/%d", id), cur, 60*time.Second, &body)
	if err != nil || (code != 200 && code != 202) {
		return map[string]any{"ok": false, "error": fmt.Sprintf("保存失败（%d）：%s", code, errText(body))}
	}
	return map[string]any{"ok": true}
}

func (p *Prowlarr) Delete(ctx context.Context, id int) map[string]any {
	code, err := p.Call(ctx, "DELETE", fmt.Sprintf("/indexer/%d", id), nil, 30*time.Second, nil)
	if err != nil || (code != 200 && code != 204) {
		return map[string]any{"ok": false, "error": fmt.Sprintf("删除失败（%d）", code)}
	}
	return map[string]any{"ok": true}
}
