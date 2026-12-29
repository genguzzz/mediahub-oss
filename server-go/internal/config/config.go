// Package config: every setting comes from the environment (server-go/.env.example lists them). Secrets never live
// in the repo. One process holds what the Node server, MoviePilot (TMDb, subscriptions, RSS, history) and the
// Prowlarr115 plugin held before; nothing here talks to MoviePilot.
package config

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/genguzzz/mediahub-oss/server-go/internal/sso"
)

type Config struct {
	Host, Port        string
	DataDir, CacheDir string
	AppToken          string
	// Single sign-on (optional): SSO_ISSUER, SSO_CLIENT_ID, SSO_CLIENT_SECRET, SSO_OWNER, SSO_NAME. It signs in to one
	// Emby account: SSO_EMBY_USER / SSO_EMBY_PASS, by default EMBY_USER / EMBY_PASS.
	SSO                      sso.Config
	SSOEmbyUser, SSOEmbyPass string
	// LOCAL_LOGIN=off leaves only that way for people: no Emby password, no registration. APP_TOKEN and sessions that exist
	// go on. It has no effect while SSO is not set up.
	LocalLogin  bool
	AdminToken  string
	UpdatesDir  string
	UpdatesBase string
	PublicURL   string // how phones reach this server (used for nothing secret; optional)
	WebDir      string // optional: serve the web UI from disk instead of the embedded copy (development)

	TMDBKey      string // TMDb v3 API key or v4 read token
	TMDBURL      string
	TMDBLang     string
	TMDBImageURL string

	EmbyURL       string // Emby as this server reaches it (admin API with EMBY_API_KEY)
	EmbyAPIKey    string
	EmbyPublicURL string // Emby / gateway address the app logs in to (GET /v1/emby/account)
	EmbyUser      string
	EmbyPass      string
	EmbyPlayURL   string // what the web UI's /emby proxy forwards to (the gateway: playback → go-emby2openlist 302)
	EmbyLibRoot   string // library root as Emby sees it (/media/library)

	ProwlarrURL     string
	ProwlarrKey     string
	ExcludeIndexers []int

	OpenListURL    string
	OpenListUser   string
	OpenListPass   string
	OpenListPublic string // base written into strm (reachable by Emby / go-emby2openlist)
	MediaRoot      string // 115 media root inside OpenList (/115/Emby)
	LibOLRoot      string // library root inside OpenList (local storage, /library)

	Cookie115 string
	Proxy115  string

	QBURL, QBUser, QBPass string
	BufferLocal           string // qB save path for the NAS buffer
	BufferOL              string // the same folder seen through OpenList
	BufferMaxGB           float64

	FlareSolverrURL string
	SourceProxy     string
	IndexProxy      string
	PlayerUA        string

	Policy string // optional JSON overriding the selection policy

	AssrtToken string // optional: 射手网 (assrt.net) API token for online subtitles; never logged

	MDCURL       string // MDC (AV scraper) backend; empty = AV ingest stops at MDC's inbox
	BangumiToken string // optional: Bangumi API token for 里番 identification; never logged
	HentaiAuto   bool   // HENTAI_AUTO=1: follow list + sukebei RSS 里番 ingest on their own

	// Notifications (internal/notify): the Telegram bot + chat the plugin's MoviePilot channel posted to.
	NotifyTelegramToken string // never logged
	NotifyTelegramChat  string
	NotifyProxy         string // optional proxy for api.telegram.org
	AutoSubs            bool   // AUTO_SUBS (default on): fetch Chinese subtitles from sub_share after an anime ingest
	// AdminUsers: the Emby user IDs that administer this site. Sign-in is Emby's, but being an Emby administrator
	// is a separate matter: when the list is set, only these accounts are admins here; when empty, Emby's own
	// administrators are.
	AdminUsers []string

	SubscribeEvery int      // minutes between full searches of every running subscription (0 = off)
	RSSEvery       int      // minutes between RSS checks of the release feeds (0 = off)
	AutoSubscribe  string   // "bangumi" = subscribe this season's new anime once a day; "" = off
	SubMaxTotal    int      // the helper skips runs longer than this many episodes
	SubBlock       []string // the helper skips titles containing any of these

	// Accounts (internal/auth): web sign-in with Emby users.
	UserTemplate   string // EMBY_USER_TEMPLATE: Emby user (name or id) whose policy new accounts copy
	SessionDays    int    // SESSION_DAYS: a session ends after this many days without use
	CookieInsecure bool   // COOKIE_INSECURE=1: session cookie without Secure (plain-HTTP LAN only)
	TrustProxy     bool   // TRUST_PROXY=1: client IP for rate limits from X-Forwarded-For / X-Real-IP

	// AI assistant (internal/ai): the model runs in agentd, the host's shared Claude Agent SDK runtime.
	AgentdURL   string // AGENTD_URL, default http://127.0.0.1:8795
	AgentdToken string // AGENTD_TOKEN: this app's tenant token; empty = the assistant answers "not configured"
	AIModel     string // AI_MODEL / AI_EFFORT / AI_WEB_SEARCH: defaults; the app's stored settings win
	AIEffort    string
	AIWebSearch bool
}

func env(k, def string) string {
	if v, ok := os.LookupEnv(k); ok && v != "" {
		return v
	}
	return def
}

func Load() (*Config, error) {
	c := &Config{
		Host: env("HOST", "0.0.0.0"), Port: env("PORT", "8793"),
		DataDir: env("DATA_DIR", "./data"), CacheDir: env("CACHE_DIR", "./cache"),
		AppToken: os.Getenv("APP_TOKEN"), AdminToken: os.Getenv("ADMIN_TOKEN"),
		UpdatesDir: env("UPDATES_DIR", "./updates"), UpdatesBase: env("UPDATES_BASE", "https://media.example.com/updates"),
		PublicURL: os.Getenv("PUBLIC_URL"), WebDir: os.Getenv("WEB_DIR"),

		TMDBKey: os.Getenv("TMDB_API_KEY"), TMDBURL: strings.TrimRight(env("TMDB_URL", "https://api.themoviedb.org/3"), "/"),
		TMDBLang: env("TMDB_LANG", "zh-CN"), TMDBImageURL: strings.TrimRight(env("TMDB_IMAGE_URL", "https://image.tmdb.org/t/p"), "/"),

		EmbyURL: strings.TrimRight(env("EMBY_URL", "http://emby:8096"), "/"), EmbyAPIKey: os.Getenv("EMBY_API_KEY"),
		EmbyPublicURL: strings.TrimRight(env("EMBY_PUBLIC_URL", "https://emby.example.com:8920"), "/"),
		EmbyUser:      os.Getenv("EMBY_USER"), EmbyPass: os.Getenv("EMBY_PASS"),
		SSO: sso.FromEnv(os.Getenv, ""), SSOEmbyUser: os.Getenv("SSO_EMBY_USER"), SSOEmbyPass: os.Getenv("SSO_EMBY_PASS"),
		LocalLogin:  !strings.EqualFold(strings.TrimSpace(os.Getenv("LOCAL_LOGIN")), "off"),
		EmbyLibRoot: strings.TrimRight(env("EMBY_LIB_ROOT", "/media/library"), "/"),

		ProwlarrURL: strings.TrimRight(os.Getenv("PROWLARR_URL"), "/"), ProwlarrKey: os.Getenv("PROWLARR_API_KEY"),

		OpenListURL:  strings.TrimRight(env("OPENLIST_URL", "http://openlist:5244"), "/"),
		OpenListUser: env("OPENLIST_USER", "admin"), OpenListPass: os.Getenv("OPENLIST_PASS"),
		MediaRoot: "/" + strings.Trim(env("MEDIA_ROOT", "/115/Emby"), "/"),
		LibOLRoot: "/" + strings.Trim(env("LIB_OL_ROOT", "/library"), "/"),

		Cookie115: os.Getenv("COOKIE_115"), Proxy115: os.Getenv("PROXY_115"),

		QBURL: strings.TrimRight(os.Getenv("QB_URL"), "/"), QBUser: os.Getenv("QB_USER"), QBPass: os.Getenv("QB_PASS"),
		BufferLocal: env("BUFFER_LOCAL", "/downloads/.mediahub-buffer"), BufferOL: env("BUFFER_OL", "/buffer"),

		FlareSolverrURL: strings.TrimRight(os.Getenv("FLARESOLVERR_URL"), "/"), // no default host, see .env.example
		SourceProxy:     os.Getenv("SOURCE_PROXY"), IndexProxy: os.Getenv("INDEX_PROXY"),
		PlayerUA: env("PLAYER_UA", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Mobile/15E148"),
		Policy:   os.Getenv("POLICY"),
	}
	c.OpenListPublic = strings.TrimRight(env("OPENLIST_PUBLIC", c.OpenListURL), "/")
	c.EmbyPlayURL = strings.TrimRight(env("EMBY_PLAY_URL", c.EmbyURL), "/")
	c.BufferMaxGB, _ = strconv.ParseFloat(env("BUFFER_MAX_GB", "20"), 64)
	c.AssrtToken = strings.TrimSpace(os.Getenv("ASSRT_TOKEN"))
	c.MDCURL = strings.TrimRight(os.Getenv("MDC_URL"), "/")
	c.BangumiToken = strings.TrimSpace(os.Getenv("BANGUMI_TOKEN"))
	c.HentaiAuto = os.Getenv("HENTAI_AUTO") == "1"
	c.NotifyTelegramToken = strings.TrimSpace(os.Getenv("NOTIFY_TELEGRAM_TOKEN"))
	c.NotifyTelegramChat = strings.TrimSpace(os.Getenv("NOTIFY_TELEGRAM_CHAT"))
	c.NotifyProxy = strings.TrimSpace(os.Getenv("NOTIFY_PROXY"))
	c.AutoSubs = env("AUTO_SUBS", "1") != "0"
	for _, id := range strings.Split(os.Getenv("ADMIN_USERS"), ",") {
		if id = strings.TrimSpace(id); id != "" {
			c.AdminUsers = append(c.AdminUsers, strings.ToLower(id))
		}
	}
	c.SubscribeEvery, _ = strconv.Atoi(env("SUBSCRIBE_EVERY_MIN", "240"))
	c.RSSEvery, _ = strconv.Atoi(env("RSS_EVERY_MIN", "30"))
	c.AutoSubscribe = strings.ToLower(strings.TrimSpace(os.Getenv("AUTO_SUBSCRIBE")))
	if c.AutoSubscribe != "" && c.AutoSubscribe != "bangumi" {
		return nil, fmt.Errorf("AUTO_SUBSCRIBE=%q: only \"bangumi\" (or empty for off) is supported", c.AutoSubscribe)
	}
	c.SubMaxTotal, _ = strconv.Atoi(env("SUBSCRIBE_MAX_TOTAL", "100"))
	for _, s := range strings.Split(os.Getenv("SUBSCRIBE_BLOCK"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			c.SubBlock = append(c.SubBlock, s)
		}
	}
	c.UserTemplate = os.Getenv("EMBY_USER_TEMPLATE")
	if c.SSOEmbyUser == "" {
		c.SSOEmbyUser, c.SSOEmbyPass = c.EmbyUser, c.EmbyPass
	}
	c.SessionDays, _ = strconv.Atoi(env("SESSION_DAYS", "30"))
	c.CookieInsecure = os.Getenv("COOKIE_INSECURE") == "1"
	c.TrustProxy = os.Getenv("TRUST_PROXY") == "1"
	c.AgentdURL = strings.TrimRight(env("AGENTD_URL", "http://127.0.0.1:8795"), "/")
	c.AgentdToken = strings.TrimSpace(os.Getenv("AGENTD_TOKEN"))
	c.AIModel = strings.TrimSpace(os.Getenv("AI_MODEL"))
	c.AIEffort = strings.TrimSpace(os.Getenv("AI_EFFORT"))
	c.AIWebSearch = os.Getenv("AI_WEB_SEARCH") != "0"
	for _, s := range strings.Split(os.Getenv("EXCLUDE_INDEXERS"), ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			c.ExcludeIndexers = append(c.ExcludeIndexers, n)
		}
	}
	if c.AppToken == "" || c.AdminToken == "" {
		return nil, fmt.Errorf("missing env APP_TOKEN / ADMIN_TOKEN")
	}
	return c, nil
}

// Missing lists the optional integrations that are not configured (shown on the health page).
func (c *Config) Missing() []string {
	var out []string
	add := func(ok bool, name string) {
		if !ok {
			out = append(out, name)
		}
	}
	add(c.TMDBKey != "", "TMDB_API_KEY")
	add(c.EmbyAPIKey != "", "EMBY_API_KEY")
	add(c.ProwlarrURL != "" && c.ProwlarrKey != "", "PROWLARR_URL/PROWLARR_API_KEY")
	add(c.OpenListPass != "", "OPENLIST_PASS")
	add(c.Cookie115 != "", "COOKIE_115")
	add(c.QBURL != "", "QB_URL")
	return out
}

// IsAdmin says whether an Emby user administers this site (see AdminUsers).
func (c *Config) IsAdmin(userID string, embyAdmin bool) bool {
	if len(c.AdminUsers) == 0 {
		return embyAdmin
	}
	return slices.Contains(c.AdminUsers, strings.ToLower(userID))
}
