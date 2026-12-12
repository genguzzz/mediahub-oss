package subscribe

// The RSS check (what MoviePilot's subscription RSS did). Release feeds cannot notify, so every RSS_EVERY_MIN
// minutes the newest releases of every source are read once (Deps.Feed: each Prowlarr indexer's RSS, AnimeTosho)
// and matched against the running subscriptions by name. A subscription that a new release matches — the name
// is in the title, the season fits, and it carries an episode still wanted (or no episode number) — is searched
// at once with the same smart search and selection policy as a manual search; the search decides what is
// submitted. Releases already seen are not matched twice. The result of the last check is in
// GET /v1/subscriptions/status; feed errors are listed there and logged.

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/text/unicode/norm"

	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
)

type rssState struct {
	mu   sync.Mutex
	seen map[string]int64 // release key → first seen (unix)
	last *RSSResult
}

// RSSResult is one RSS check.
type RSSResult struct {
	At       int64            `json:"at"`
	Releases int              `json:"releases"`
	New      int              `json:"new"`
	Matched  []map[string]any `json:"matched"`
	Errors   []string         `json:"errors"`
}

var (
	nameNorm = regexp.MustCompile(`[\s\p{P}\p{S}]+`)
	sxxexx   = regexp.MustCompile(`(?i)\bS(\d{1,2})E\d{1,4}`)
)

func normName(s string) string {
	return nameNorm.ReplaceAllString(strings.ToLower(norm.NFKC.String(s)), "")
}

// usableName: long enough to identify a work inside a release title (2 CJK characters, 4 latin ones).
func usableName(n string) bool {
	r := []rune(n)
	if len(r) == 0 {
		return false
	}
	ascii := true
	for _, c := range r {
		if c > 0x7f {
			ascii = false
			break
		}
	}
	if ascii {
		return len(r) >= 4
	}
	return len(r) >= 2
}

func releaseKey(r indexer.Row) string {
	if h := indexer.Btih(r.Magnet); h != "" {
		return h
	}
	return r.Site + "|" + r.Title
}

// RSSOnce reads the feeds and searches the subscriptions that new releases match.
func (m *Manager) RSSOnce(ctx context.Context) *RSSResult {
	res := &RSSResult{At: time.Now().Unix(), Matched: []map[string]any{}, Errors: []string{}}
	defer func() {
		m.rss.mu.Lock()
		m.rss.last = res
		m.rss.mu.Unlock()
	}()
	if m.d.Feed == nil {
		res.Errors = append(res.Errors, "没有可读的发布源")
		return res
	}
	var subs []*Sub
	for _, s := range m.List() {
		if s.State == "R" {
			subs = append(subs, s)
		}
	}
	if len(subs) == 0 {
		return res
	}
	rows, errs := m.d.Feed(ctx)
	res.Releases = len(rows)
	res.Errors = append(res.Errors, errs...)
	for _, e := range errs {
		slog.Warn("rss feed failed", "mod", "subscribe", "err", e)
	}
	now := time.Now().Unix()
	var fresh []indexer.Row
	m.rss.mu.Lock()
	if m.rss.seen == nil {
		m.rss.seen = map[string]int64{}
	}
	for k, at := range m.rss.seen {
		if now-at > 7*86400 {
			delete(m.rss.seen, k)
		}
	}
	for _, r := range rows {
		k := releaseKey(r)
		if _, ok := m.rss.seen[k]; ok {
			continue
		}
		m.rss.seen[k] = now
		fresh = append(fresh, r)
	}
	m.rss.mu.Unlock()
	res.New = len(fresh)
	if len(fresh) == 0 {
		return res
	}
	type nt struct {
		row  indexer.Row
		norm string
		meta indexer.Meta
	}
	ns := make([]nt, len(fresh))
	for i, r := range fresh {
		ns[i] = nt{r, normName(r.Title), indexer.ParseTitle(r.Title)}
	}
	for _, s := range subs {
		names := m.subNames(ctx, s)
		if len(names) == 0 {
			continue
		}
		var hit *nt
		for i := range ns {
			if m.rssMatch(s, names, ns[i].norm, ns[i].meta, ns[i].row.Title) {
				hit = &ns[i]
				break
			}
		}
		if hit == nil {
			continue
		}
		row := map[string]any{"id": s.ID, "title": s.Title, "release": hit.row.Title, "site": hit.row.Site}
		if last, err := time.ParseInLocation("2006-01-02 15:04:05", s.LastSearch, time.Local); err == nil && time.Since(last) < 15*time.Minute {
			row["searched"] = false
			row["note"] = "15 分钟内搜过"
			res.Matched = append(res.Matched, row)
			continue
		}
		n, err := m.SearchNow(ctx, s.ID)
		row["searched"] = err == nil
		row["submitted"] = n
		if err != nil {
			row["note"] = err.Error()
			slog.Warn("rss: subscription search failed", "mod", "subscribe", "id", s.ID, "err", err)
		}
		slog.Info("rss matched subscription", "mod", "subscribe", "id", s.ID, "release", hit.row.Title, "submitted", n)
		res.Matched = append(res.Matched, row)
	}
	return res
}

// subNames: the work's names (TMDb title, original, English, alternatives), normalized, usable ones only.
func (m *Manager) subNames(ctx context.Context, s *Sub) []string {
	cand := []string{s.Title}
	if m.d.TMDb != nil {
		if md, err := m.d.TMDb.Detail(ctx, s.Type, s.TmdbID); err == nil {
			cand = append(cand, md.Title, md.OriginalTitle, md.EnTitle, md.TwTitle, md.HkTitle)
			cand = append(cand, md.Names...)
		} else {
			slog.Warn("rss: tmdb detail failed", "mod", "subscribe", "id", s.ID, "err", err)
		}
	}
	seen := map[string]bool{}
	var out []string
	for _, c := range cand {
		n := normName(c)
		if usableName(n) && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	return out
}

// rssMatch: the release names the work, fits the season, and has an episode still wanted (tv) / the year (movie).
func (m *Manager) rssMatch(s *Sub, names []string, title string, meta indexer.Meta, raw string) bool {
	named := false
	for _, n := range names {
		if strings.Contains(title, n) {
			named = true
			break
		}
	}
	if !named {
		return false
	}
	if s.Type == "movie" {
		return s.Year == "" || strings.Contains(raw, s.Year)
	}
	season := meta.Season
	if m := sxxexx.FindStringSubmatch(raw); season == nil && m != nil {
		n, _ := strconv.Atoi(m[1])
		season = &n
	}
	if season != nil && s.Season != nil && *season != *s.Season && *season > 0 {
		return false
	}
	if len(meta.Episodes) == 0 || s.Start > 1 { // mid-season starts: releases may number the cour from 1
		return true
	}
	for _, e := range meta.Episodes {
		if e >= s.Start && !contains(s.Note, e) {
			return true
		}
	}
	return false
}

// RSSLast: the last check (nil before the first).
func (m *Manager) RSSLast() *RSSResult {
	m.rss.mu.Lock()
	defer m.rss.mu.Unlock()
	return m.rss.last
}

// RSSLoop checks the feeds every RSSEvery minutes (first check after 2 minutes). Off when RSSEvery is 0.
func (m *Manager) RSSLoop(ctx context.Context) {
	if m.d.RSSEvery <= 0 || m.d.Feed == nil {
		return
	}
	wait := 2 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		m.RSSOnce(ctx)
		wait = time.Duration(m.d.RSSEvery) * time.Minute
	}
}
