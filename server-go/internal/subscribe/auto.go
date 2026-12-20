package subscribe

// The auto-subscribe helper (replaces MoviePilot's 自动订阅助手 plugin and the Prowlarr115 plugin's subscription
// guard). Once a day, when AUTO_SUBSCRIBE=bangumi, it reads Bangumi's airing calendar, keeps the works whose
// current run started in the last 100 days (this season's new anime), maps each to a TMDb work, season and first
// episode (a TMDb season that merges several cours starts the subscription at the first episode of this cour),
// and subscribes it. The guards the plugin applied after the fact run before anything is added:
//   - a work + season that was subscribed before and ended (deleted or complete) is not added again;
//   - a work + season already subscribed (from any source) is not added twice;
//   - titles in SUBSCRIBE_BLOCK are skipped;
//   - a run longer than SUBSCRIBE_MAX_TOTAL episodes (long runners) is skipped — subscribe it by hand with a start;
//   - a work without a TMDb season for this run (a film listed as a series) is skipped.
// Every skip is listed in the run's result (GET /v1/subscriptions/status) and logged.

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
)

const AutoBy = "自动订阅助手"

// AutoConfig: AUTO_SUBSCRIBE (source; "" = off), SUBSCRIBE_MAX_TOTAL, SUBSCRIBE_BLOCK.
type AutoConfig struct {
	Source   string
	MaxTotal int
	Block    []string
}

// BangumiCalendarURL is Bangumi's airing calendar (a variable for tests).
var BangumiCalendarURL = "https://api.bgm.tv/calendar"

const endedColl = "subs_ended"

type ended struct {
	At    int64  `json:"at"`
	How   string `json:"how"`
	Title string `json:"title"`
}

func endedKey(kind string, tmdbid int, season *int) string {
	s := 0
	if season != nil {
		s = *season
	}
	return fmt.Sprintf("%s:%d:%d", kind, tmdbid, s)
}

// remember an ended subscription (deleted / complete) so the helper does not add it again.
func (m *Manager) remember(s *Sub, how string) {
	if s == nil {
		return
	}
	if err := m.d.St.Put(endedColl, endedKey(s.Type, s.TmdbID, s.Season), ended{At: time.Now().Unix(), How: how, Title: s.Title}); err != nil {
		slog.Warn("remember ended subscription failed", "mod", "subscribe", "id", s.ID, "err", err)
	}
}

func (m *Manager) wasEnded(kind string, tmdbid int, season *int) *ended {
	var e ended
	if m.d.St.Get(endedColl, endedKey(kind, tmdbid, season), &e) != nil {
		return nil
	}
	return &e
}

type bgmItem struct {
	ID      int    `json:"id"`
	Name    string `json:"name"`
	NameCN  string `json:"name_cn"`
	AirDate string `json:"air_date"`
}

// AutoResult is one run of the helper.
type AutoResult struct {
	At       int64            `json:"at"`
	Source   string           `json:"source"`
	Seen     int              `json:"seen"`
	Existing int              `json:"existing"`
	Added    []map[string]any `json:"added"`
	Skipped  []map[string]any `json:"skipped"`
	Error    string           `json:"error,omitempty"`
}

// AutoRun runs the helper once (also from POST /v1/subscriptions/auto/run).
func (m *Manager) AutoRun(ctx context.Context) *AutoResult {
	res := &AutoResult{At: time.Now().Unix(), Source: m.d.Auto.Source, Added: []map[string]any{}, Skipped: []map[string]any{}}
	defer func() { _ = m.d.St.Put("settings", "auto_sub_last", res) }()
	if m.d.Auto.Source != "bangumi" {
		res.Error = "自动订阅没有开启（设置 AUTO_SUBSCRIBE=bangumi）"
		return res
	}
	if m.d.TMDb == nil || !m.d.TMDb.Configured() {
		res.Error = "没有配置 TMDb（TMDB_API_KEY），无法把新番对应到 TMDb"
		return res
	}
	if !m.auto.TryLock() {
		res.Error = "上一轮自动订阅还没结束"
		return res
	}
	defer m.auto.Unlock()
	var days []struct {
		Items []bgmItem `json:"items"`
	}
	if err := httpx.GetJSON(ctx, BangumiCalendarURL, map[string]string{"User-Agent": "mediahub-server/1.0"}, 30*time.Second, &days); err != nil {
		res.Error = "读取 Bangumi 每日放送失败：" + err.Error()
		slog.Warn("auto subscribe: bangumi calendar failed", "mod", "subscribe", "err", err)
		return res
	}
	now := time.Now()
	from, to := now.AddDate(0, 0, -100).Format("2006-01-02"), now.AddDate(0, 0, 14).Format("2006-01-02")
	var added []int
	for _, d := range days {
		for _, it := range d.Items {
			if it.AirDate == "" || it.AirDate < from || it.AirDate > to {
				continue
			}
			res.Seen++
			name := it.NameCN
			if name == "" {
				name = it.Name
			}
			skip := func(why string) {
				res.Skipped = append(res.Skipped, map[string]any{"name": name, "bangumiId": it.ID, "why": why})
				slog.Info("auto subscribe skipped", "mod", "subscribe", "name", name, "why", why)
			}
			if b := m.blocked(it.Name, it.NameCN); b != "" {
				skip("在屏蔽名单里（" + b + "）")
				continue
			}
			md, season, start, total, why := m.mapBangumi(ctx, it)
			if why != "" {
				skip(why)
				continue
			}
			if dup := m.Subscribed(md.TmdbID, season); dup != nil {
				res.Existing++
				continue
			}
			if e := m.wasEnded("tv", md.TmdbID, &season); e != nil {
				skip(fmt.Sprintf("订阅%s过（%s），不再自动加回来", e.How, time.Unix(e.At, 0).Format("2006-01-02")))
				continue
			}
			if lim := m.maxTotal(); total-start+1 > lim {
				skip(fmt.Sprintf("这一季共 %d 集，超过 %d 集（SUBSCRIBE_MAX_TOTAL）；要追的话手动订阅并设起始集", total-start+1, lim))
				continue
			}
			ss := season
			out, err := m.create(ctx, md.TmdbID, "tv", md.Title, md.Year, &ss, start, AutoBy, false)
			if err != nil {
				skip("订阅失败：" + err.Error())
				continue
			}
			id, _ := out["id"].(int)
			if existing, _ := out["existing"].(bool); existing {
				res.Existing++
				continue
			}
			added = append(added, id)
			res.Added = append(res.Added, map[string]any{"id": id, "name": name, "tmdbid": md.TmdbID, "season": season, "start": start})
		}
	}
	slog.Info("auto subscribe run", "mod", "subscribe", "seen", res.Seen, "added", len(res.Added), "skipped", len(res.Skipped), "existing", res.Existing)
	m.notifyAuto(res)
	// First searches one after another (a dozen parallel smart searches would hit every indexer at once).
	for _, id := range added {
		if n, err := m.SearchNow(ctx, id); err != nil {
			slog.Warn("subscription search failed", "mod", "subscribe", "id", id, "err", err)
		} else {
			slog.Info("subscription searched", "mod", "subscribe", "id", id, "submitted", n)
		}
	}
	return res
}

// notifyAuto tells the owner what the helper added and why it skipped a work (the plugin's guard posted 「🛑 已拦截…」
// when it deleted what MoviePilot's helper had added). A work skipped for the same reason as before is not
// reported again, so the daily run does not repeat itself; ended subscriptions stay silent, as in the plugin.
func (m *Manager) notifyAuto(res *AutoResult) {
	var lines []string
	for _, a := range res.Added {
		lines = append(lines, fmt.Sprintf("• 已订阅 %v 第 %v 季（从第 %v 集）", a["name"], a["season"], a["start"]))
	}
	for _, s := range res.Skipped {
		why, _ := s["why"].(string)
		if strings.Contains(why, "不再自动加回来") {
			continue
		}
		key := fmt.Sprintf("%v", s["bangumiId"])
		var seen string
		if m.d.St.Get("auto_sub_skipped", key, &seen) == nil && seen == why {
			continue
		}
		_ = m.d.St.Put("auto_sub_skipped", key, why)
		lines = append(lines, fmt.Sprintf("• 跳过 %v：%s", s["name"], why))
	}
	if len(lines) == 0 {
		return
	}
	m.d.Pipe.Notify(fmt.Sprintf("🆕 自动订阅新番（新增 %d 部）", len(res.Added)), strings.Join(lines, "\n"))
}

func (m *Manager) maxTotal() int {
	if m.d.Auto.MaxTotal > 0 {
		return m.d.Auto.MaxTotal
	}
	return 100
}

func (m *Manager) blocked(names ...string) string {
	for _, b := range m.d.Auto.Block {
		b = strings.TrimSpace(b)
		if b == "" {
			continue
		}
		for _, n := range names {
			if n != "" && strings.Contains(n, b) {
				return b
			}
		}
	}
	return ""
}

// Subscribed: a subscription of this work + season (any start, any source; MoviePilot's exist_ok).
func (m *Manager) Subscribed(tmdbid, season int) *Sub {
	for _, s := range m.List() {
		if s.TmdbID == tmdbid && s.Type == "tv" && s.Season != nil && *s.Season == season {
			return s
		}
	}
	return nil
}

// mapBangumi: a Bangumi calendar entry → (TMDb work, season, first episode, episodes in the season, why not).
// The season is the last TMDb season that started by the Bangumi air date (+30 days for early TMDb dates); when
// that season started more than 45 days earlier, TMDb merged this cour into it, and the subscription starts after
// the episodes that aired before the Bangumi air date.
func (m *Manager) mapBangumi(ctx context.Context, it bgmItem) (*tmdb.Media, int, int, int, string) {
	if m.d.Resolve == nil {
		return nil, 0, 0, 0, "没有 TMDb 识别"
	}
	year := ""
	if len(it.AirDate) >= 4 {
		year = it.AirDate[:4]
	}
	var hit *tmdb.Media
	for _, n := range []string{it.NameCN, it.Name} {
		if n == "" {
			continue
		}
		if r, err := m.d.Resolve(ctx, n, year, "tv"); err == nil && r != nil {
			hit = r
			break
		} else if err != nil {
			slog.Warn("auto subscribe: tmdb resolve failed", "mod", "subscribe", "name", n, "err", err)
		}
	}
	if hit == nil {
		return nil, 0, 0, 0, "TMDb 里找不到对应的剧集"
	}
	md, err := m.d.TMDb.Detail(ctx, "tv", hit.TmdbID)
	if err != nil {
		return nil, 0, 0, 0, "读取 TMDb 详情失败：" + err.Error()
	}
	air, err := time.Parse("2006-01-02", it.AirDate)
	if err != nil {
		return nil, 0, 0, 0, "Bangumi 播出日期不对：" + it.AirDate
	}
	limit := air.AddDate(0, 0, 30).Format("2006-01-02")
	season, sAir := 0, ""
	for _, x := range md.Seasons {
		if x.SeasonNumber > 0 && x.AirDate != "" && x.AirDate <= limit && x.SeasonNumber > season {
			season, sAir = x.SeasonNumber, x.AirDate
		}
	}
	if season == 0 {
		return nil, 0, 0, 0, fmt.Sprintf("TMDb「%s」没有 %s 前开播的季", md.Title, limit)
	}
	start := 1
	total := md.SeasonEpisodes()[season]
	if sa, err := time.Parse("2006-01-02", sAir); err == nil && air.Sub(sa) > 45*24*time.Hour {
		eps, err := m.d.TMDb.SeasonEpisodes(ctx, md.TmdbID, season)
		if err != nil {
			return nil, 0, 0, 0, "读取 TMDb 分集失败：" + err.Error()
		}
		for _, e := range eps {
			if e.AirDate != "" && e.AirDate < it.AirDate {
				start = max(start, e.EpisodeNumber+1)
			}
		}
		total = max(total, len(eps))
	}
	return md, season, start, total, ""
}

// AutoLoop runs the helper once a day (first run 10 minutes after start). Off unless AUTO_SUBSCRIBE is set.
func (m *Manager) AutoLoop(ctx context.Context) {
	if m.d.Auto.Source == "" {
		return
	}
	wait := 10 * time.Minute
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		m.AutoRun(ctx)
		wait = 24 * time.Hour
	}
}

// AutoLast: the last run's result (nil before the first).
func (m *Manager) AutoLast() *AutoResult {
	var r AutoResult
	if m.d.St.Get("settings", "auto_sub_last", &r) != nil {
		return nil
	}
	return &r
}
