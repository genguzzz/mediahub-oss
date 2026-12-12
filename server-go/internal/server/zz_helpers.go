package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"github.com/genguzzz/mediahub-oss/server-go/internal/auth"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
)

// Helpers for emby_routes.go, downloaders.go and misc.go.

var idRx = regexp.MustCompile(`^\w+$`)

// pathID reads the {id} path value (an Emby id: word characters only).
func pathID(r interface{ PathValue(string) string }) (string, error) {
	id := r.PathValue("id")
	if !idRx.MatchString(id) {
		return "", httpx.BadRequest("")
	}
	return id, nil
}

// qv builds a query from key/value pairs, skipping empty values (like the Node server's embyGet).
func qv(kv ...string) url.Values {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		if kv[i+1] != "" {
			q.Set(kv[i], kv[i+1])
		}
	}
	return q
}

// oneOf returns q[k] (or def when absent) if it is one of allowed; otherwise a 400.
func oneOf(q httpx.Q, k, def string, allowed ...string) (string, error) {
	v := q.Str(k, def)
	for _, a := range allowed {
		if v == a {
			return v, nil
		}
	}
	return "", httpx.BadRequest("")
}

func runeLen(s string) int { return utf8.RuneCountInString(s) }

// lastRunes keeps the last n characters (Python s[-n:]).
func lastRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}

// ---------- Emby ----------

var adultLibs = []string{"AV", "里番"}

func isAdultLib(name string) bool { return name == "AV" || name == "里番" }

// adultOK: the request asks for adult content (adult=1) and, for a signed-in user, their own 成人内容 setting
// allows it.
func (s *S) adultOK(r *http.Request) bool {
	return httpx.Query(r).Bool("adult") && auth.AdultAllowed(r.Context(), s.St)
}

// adultItem: an AV / 里番 item. Most items carry their file path; a collection (BoxSet) has none (Emby keeps
// it in its own data folder), so it is judged by its first item, remembered for 10 minutes. A failed lookup
// counts as adult: hiding a collection is the safe side.
type adultMark struct {
	at    time.Time
	adult bool
}

var boxSetAdult sync.Map // BoxSet id → adultMark

func (s *S) adultItem(ctx context.Context, it emby.Item) bool {
	if inAdultLib(it.Path) {
		return true
	}
	if it.Type != "BoxSet" {
		return false
	}
	if m, ok := boxSetAdult.Load(it.ID); ok && time.Since(m.(adultMark).at) < 10*time.Minute {
		return m.(adultMark).adult
	}
	res, err := s.Emby.Items(ctx, url.Values{"ParentId": {it.ID}, "Recursive": {"true"}, "IncludeItemTypes": {"Movie,Episode,Video"}, "Limit": {"1"}, "Fields": {"Path"}})
	if err != nil {
		slog.Warn("collection adult check failed, hiding it", "mod", "emby", "id", it.ID, "err", err)
		return true
	}
	adult := len(res.Items) > 0 && inAdultLib(res.Items[0].Path)
	boxSetAdult.Store(it.ID, adultMark{time.Now(), adult})
	return adult
}

// inAdultLib: the item's path is inside an AV / 里番 library.
func inAdultLib(p string) bool {
	for _, l := range adultLibs {
		if strings.Contains(p, "/"+l+"/") {
			return true
		}
	}
	return false
}

const embyFields = "ProductionYear,ProviderIds,DateCreated,ChildCount,RecursiveItemCount,Path,PremiereDate"

type imgRef struct {
	ID  string `json:"id"`
	Tag string `json:"tag"`
}

// embyBriefT is the app's EmbyBrief (api.ts).
type embyBriefT struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Year     *int    `json:"year"`
	Series   *string `json:"series"`
	SeriesID *string `json:"seriesId"`
	Season   *int    `json:"season"`
	Episode  *int    `json:"episode"`
	Image    *imgRef `json:"image"`
	Tmdbid   *string `json:"tmdbid"`
	Added    *string `json:"added"`
	Count    *int    `json:"count"`
	Scraped  bool    `json:"scraped"`
	Favorite bool    `json:"favorite,omitempty"`
	Watched  bool    `json:"watched,omitempty"`
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func embyBrief(i emby.Item) embyBriefT {
	b := embyBriefT{ID: i.ID, Name: i.Name, Type: i.Type, Series: strPtr(i.SeriesName), SeriesID: strPtr(i.SeriesID),
		Season: i.ParentIndexNumber, Episode: i.IndexNumber, Added: strPtr(i.DateCreated)}
	if i.ProductionYear != 0 {
		y := i.ProductionYear
		b.Year = &y
	}
	// Episodes without their own still fall back to the series poster.
	if t := i.ImageTags["Primary"]; t != "" {
		b.Image = &imgRef{i.ID, t}
	} else if i.Type == "Episode" && i.SeriesID != "" && i.SeriesPrimaryImageTag != "" {
		b.Image = &imgRef{i.SeriesID, i.SeriesPrimaryImageTag}
	}
	if t, ok := i.ProviderIds["Tmdb"]; ok {
		b.Tmdbid = &t
	}
	if i.RecursiveItemCount != nil {
		b.Count = i.RecursiveItemCount
	} else {
		b.Count = i.ChildCount
	}
	b.Watched, _ = i.UserData["Played"].(bool)
	b.Favorite, _ = i.UserData["IsFavorite"].(bool)
	b.Scraped = i.ImageTags["Primary"] != "" && len(i.ProviderIds) > 0
	return b
}

// libOL maps an Emby path (EMBY_LIB_ROOT/...) to the same file in the library inside OpenList; "" when outside.
func (s *S) libOL(embyPath string) string {
	root := s.Cfg.EmbyLibRoot
	if embyPath == "" || !strings.HasPrefix(embyPath, root+"/") || strings.Contains(embyPath, "..") {
		return ""
	}
	return s.Cfg.LibOLRoot + embyPath[len(root):]
}

// embyPathOf is the inverse of libOL.
func (s *S) embyPathOf(olPath string) string {
	return s.Cfg.EmbyLibRoot + strings.TrimPrefix(olPath, s.Cfg.LibOLRoot)
}

// ---------- files ----------

var videoExts = []string{".mp4", ".mkv", ".avi", ".wmv", ".mov", ".ts", ".m2ts", ".webm", ".flv", ".rmvb", ".iso", ".m4v"}

func isVideo(name string) bool {
	n := strings.ToLower(name)
	for _, e := range videoExts {
		if strings.HasSuffix(n, e) {
			return true
		}
	}
	return false
}

var subExts = []string{".ass", ".ssa", ".srt", ".vtt", ".sup", ".sub", ".idx"}

func isSubtitle(name string) bool {
	n := strings.ToLower(name)
	for _, e := range subExts {
		if strings.HasSuffix(n, e) {
			return true
		}
	}
	return false
}

// stemOf drops the last extension (Python name.rsplit(".", 1)[0]).
func stemOf(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[:i]
	}
	return name
}

// splitPath: "/a/b/c" → "/a/b", "c".
func splitPath(p string) (string, string) {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return "", p
	}
	return p[:i], p[i+1:]
}

// episode numbers in a file name (pipeline.py ep_of): season is -1 when unknown.
type epNum struct{ season, ep int }

var epPatterns = []string{
	`[Ss](\d{1,2})[Ee](\d{1,3})`, `\b[Ee][Pp]?(\d{1,3})\b`, `第\s*(\d{1,3})\s*[集话話]`,
	`\s-\s(\d{1,3})(?:v\d)?['’]?(?:\s|\[|\(|\.|$)`, `\[(\d{1,3})(?:v\d)?\]`,
	`\[(\d{1,3})(?:v\d)?\s*\(\d{1,3}\)\]`,
	`\.(\d{2,3})\.(?!\d)`,
}

const epExtra = `(?i)\b(NC\s?OP|NC\s?ED|OVA|OAD|SPs?|Skit|Menu|PV|CM|Preview|Trailer|Teaser|Program|Bonus|Extras?|Specials?|Recap)\b`

func epOf(name string) *epNum {
	name = strings.ReplaceAll(name, "_", " ")
	for _, rx := range epPatterns {
		if g := policy.Find(rx, name); g != nil {
			if len(g) == 3 {
				s, _ := strconv.Atoi(g[1])
				e, _ := strconv.Atoi(g[2])
				return &epNum{s, e}
			}
			e, _ := strconv.Atoi(g[1])
			return &epNum{-1, e}
		}
	}
	_, base := splitPath(name)
	if !policy.Match(epExtra, base) {
		if g := policy.Find(`[A-Za-z)!?]\s(\d{1,3})(?:\s+END)?\s*[\[(]`, base); g != nil {
			e, _ := strconv.Atoi(g[1])
			return &epNum{-1, e}
		}
	}
	return nil
}

// decodeSubtitle returns subtitle text as UTF-8: UTF-16 by BOM, UTF-8 (BOM dropped) when valid, else GB18030
// (many Chinese .srt are GBK). Same rule as server/src/subtitles.ts.
func decodeSubtitle(raw []byte) []byte {
	if len(raw) >= 2 && (raw[0] == 0xff && raw[1] == 0xfe || raw[0] == 0xfe && raw[1] == 0xff) {
		le := raw[0] == 0xff
		body := raw[2:]
		u := make([]uint16, len(body)/2)
		for i := range u {
			if le {
				u[i] = uint16(body[2*i]) | uint16(body[2*i+1])<<8
			} else {
				u[i] = uint16(body[2*i])<<8 | uint16(body[2*i+1])
			}
		}
		return []byte(string(utf16.Decode(u)))
	}
	if utf8.Valid(raw) {
		return bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf})
	}
	out, err := simplifiedchinese.GB18030.NewDecoder().Bytes(raw)
	if err != nil {
		return bytes.ToValidUTF8(raw, []byte("�"))
	}
	return out
}

// ---------- JS-like value helpers (events / playstats) ----------

// truthy is JavaScript truthiness for a decoded JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	}
	return true
}

// jsNumber is JavaScript Number(v); ok=false for NaN.
func jsNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case nil:
		return 0, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case string:
		t := strings.TrimSpace(x)
		if t == "" {
			return 0, true
		}
		f, err := strconv.ParseFloat(t, 64)
		return f, err == nil && !math.IsInf(f, 0)
	}
	return 0, false
}

// jsString is JavaScript String(v) for the scalar values events carry.
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprint(err)
}

// envShareBase: OPENLIST_SHARE_BASE, the OpenList address share links use (reachable from outside); optional.
func envShareBase() string { return strings.TrimSpace(os.Getenv("OPENLIST_SHARE_BASE")) }
