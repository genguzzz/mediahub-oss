// Package server wires every route. The /v1 routes keep the paths and answer shapes of the Node server
// (server/src/server.ts), so the iPhone app connects unchanged; what the Node server asked MoviePilot and the
// Prowlarr115 plugin for is answered here directly (server-go/docs/moviepilot-removal.md lists what replaced what).
package server

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/genguzzz/mediahub-oss/server-go/internal/adult"
	"github.com/genguzzz/mediahub-oss/server-go/internal/ai"
	"github.com/genguzzz/mediahub-oss/server-go/internal/autosubs"

	"github.com/genguzzz/mediahub-oss/server-go/internal/catalog"
	"github.com/genguzzz/mediahub-oss/server-go/internal/clients"
	"github.com/genguzzz/mediahub-oss/server-go/internal/config"
	"github.com/genguzzz/mediahub-oss/server-go/internal/douban"
	"github.com/genguzzz/mediahub-oss/server-go/internal/emby"
	"github.com/genguzzz/mediahub-oss/server-go/internal/httpx"
	"github.com/genguzzz/mediahub-oss/server-go/internal/images"
	"github.com/genguzzz/mediahub-oss/server-go/internal/indexer"
	"github.com/genguzzz/mediahub-oss/server-go/internal/notify"
	"github.com/genguzzz/mediahub-oss/server-go/internal/pipeline"
	"github.com/genguzzz/mediahub-oss/server-go/internal/policy"
	"github.com/genguzzz/mediahub-oss/server-go/internal/search"
	"github.com/genguzzz/mediahub-oss/server-go/internal/store"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subscribe"
	"github.com/genguzzz/mediahub-oss/server-go/internal/subsearch"
	"github.com/genguzzz/mediahub-oss/server-go/internal/tmdb"
	"github.com/genguzzz/mediahub-oss/server-go/internal/ugc"
	"github.com/genguzzz/mediahub-oss/server-go/internal/updates"
	"github.com/genguzzz/mediahub-oss/server-go/internal/web"
)

// S holds every client the routes use.
type S struct {
	Cfg    *config.Config
	St     *store.Store
	Emby   *emby.Client
	OL     *clients.OpenList
	C115   *clients.Cloud115
	QB     *clients.QBit
	Prow   *indexer.Prowlarr
	TMDb   *tmdb.Client
	Search *search.Engine
	Pipe   *pipeline.Pipeline
	Subs   *subscribe.Manager
	Online *subsearch.Client // online subtitles (迅雷, 射手网, sub_share)
	UGC    *ugc.Client       // Bilibili / YouTube
	Douban *douban.Client    // Douban recommendations
	AV     *adult.AV
	Hentai *adult.Hentai
	Notify *notify.Notifier // the owner's Telegram channel (NOTIFY_TELEGRAM_*); nil-safe
}

// Policy: the selection policy (settings.policy merged over the default; POLICY env as the base).
func (s *S) Policy() *policy.Policy {
	var raw string
	if s.St.Get("settings", "policy", &raw) == nil && raw != "" {
		return policy.Load(raw)
	}
	return policy.Load(s.Cfg.Policy)
}

func Register(ctx context.Context, mux *http.ServeMux, cfg *config.Config, st *store.Store, em *emby.Client) *S {
	s := &S{Cfg: cfg, St: st, Emby: em,
		OL:   clients.NewOpenList(cfg.OpenListURL, cfg.OpenListUser, cfg.OpenListPass, cfg.OpenListPublic),
		C115: clients.NewCloud115(cfg.Cookie115, cfg.Proxy115),
		QB:   clients.NewQBit(cfg.QBURL, cfg.QBUser, cfg.QBPass),
		Prow: &indexer.Prowlarr{URL: cfg.ProwlarrURL, Key: cfg.ProwlarrKey, Exclude: cfg.ExcludeIndexers},
		TMDb: tmdb.New(cfg.TMDBURL, cfg.TMDBKey, cfg.TMDBLang),
	}
	indexer.SetProxy(cfg.IndexProxy)
	s.Online = subsearch.New(cfg.AssrtToken)
	s.UGC, s.Douban = ugc.New(), douban.New()
	s.Search = search.New(search.Deps{Prowlarr: s.Prow, TMDb: s.TMDb, Policy: s.Policy, Have: s.have})
	s.Notify = notify.New(cfg.NotifyTelegramToken, cfg.NotifyTelegramChat, cfg.NotifyProxy)
	if !s.Notify.Configured() {
		slog.Warn("notifications off: set NOTIFY_TELEGRAM_TOKEN and NOTIFY_TELEGRAM_CHAT to get 入库 / 失败 / 待识别 messages", "mod", "notify")
	}
	s.Pipe = pipeline.New(pipeline.Deps{Cfg: cfg, St: st, Emby: em, OL: s.OL, C115: s.C115, QB: s.QB, Policy: s.Policy, Notify: s.Notify})
	if cfg.AutoSubs {
		as := autosubs.New(ctx, autosubs.Deps{OL: s.OL, Subs: s.Online, Pipe: s.Pipe, Root: cfg.MediaRoot})
		s.Pipe.OnStrm(as.Queue)
	}
	s.AV = adult.NewAV(s.Pipe, s.OL, s.C115, em, cfg.MDCURL)
	s.Hentai = adult.NewHentai(s.Pipe, s.OL, em, st, cfg.BangumiToken, cfg.FlareSolverrURL, cfg.Proxy115, cfg.CacheDir, cfg.HentaiAuto)
	s.Subs = subscribe.New(subscribe.Deps{St: st, TMDb: s.TMDb, Search: s.Search, Pipe: s.Pipe, Have: s.have, Every: cfg.SubscribeEvery,
		Feed:     func(ctx context.Context) ([]indexer.Row, []string) { return indexer.Latest(ctx, s.Prow, true) },
		RSSEvery: cfg.RSSEvery, Resolve: s.resolveTMDb,
		Auto: subscribe.AutoConfig{Source: cfg.AutoSubscribe, MaxTotal: cfg.SubMaxTotal, Block: cfg.SubBlock}})

	catalog.Register(mux, cfg, em)
	updates.Register(mux, cfg, em)
	images.Register(mux, cfg, em)
	web.Register(mux, cfg, em)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"ok":true}`)) })

	s.registerMedia(mux)
	s.registerSearch(mux)
	s.registerPipeline(mux)
	s.registerBatch(mux)
	s.registerSubs(mux)
	s.registerEmby(mux)
	s.registerHome(mux)
	s.registerDownloaders(mux)
	s.registerMisc(mux)
	s.registerMaint(mux)
	s.registerOverview(mux)
	ai.New(cfg, mux).Register(mux)

	go s.Pipe.Loop(ctx)
	go s.Subs.Loop(ctx)
	go s.Subs.RSSLoop(ctx)
	go s.Subs.AutoLoop(ctx)
	go s.Hentai.Loop(ctx)
	go em.Listen(ctx, func(ids []string) { s.Pipe.OnEmbyItems(context.Background(), ids) })
	go s.healthLoop(ctx)
	return s
}

// shorthand
type H = httpx.Handler

func j(h H) http.HandlerFunc { return httpx.JSON(h) }

func notYet(what string) http.HandlerFunc {
	return j(func(w http.ResponseWriter, r *http.Request) (any, error) {
		return nil, httpx.Errf(501, "%s：Go 版服务端还没实现（第二阶段）", what)
	})
}
