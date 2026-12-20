# MoviePilot removal

`server-go` runs search → pick → ingest, subscriptions and everything the two MoviePilot plugins did without MoviePilot. This page lists every former MoviePilot dependency and what replaced it, the configuration that changed, and what is still not ported.

The two plugins:

- **Prowlarr115** (`plugin/prowlarr115/`, ours): search sources, selection policy, the 115 / NAS buffer → strm → Emby pipeline, the subscription guard (`on_subscribe_added`, `ended_subs`, `/sub_identity`), AV / 里番.
- **自动订阅助手** (a third-party MoviePilot plugin, not in this repo): added each season's new anime (Mikan / Bangumi) as MoviePilot subscriptions every day. Prowlarr115's guard deleted what it should not have added.

## Inventory

| MoviePilot dependency (old) | Replacement in `server-go` |
|---|---|
| `MP_URL`, `MP_API_KEY`, the Node server's `mp()` / `mpRaw()` (`server/src/mp.ts`) | None needed: no code calls MoviePilot. The keys are gone from `server-go` config. |
| TMDb through MP (`/media/search`, `/media/{id}`, seasons, person, discover, recommendations) and the plugin's `/hub/tmdb/*` | `internal/tmdb` (TMDb v3, `TMDB_API_KEY`), answers in the shape the app expects |
| Douban through MP (`/recommend/douban_*` for 发现 → 豆瓣, `/douban/recommend/{id}` for related works) | `internal/douban`: Douban's mobile API (m.douban.com/rexxar, egress source `douban`), same section keys and item shape |
| MP's title recognition (`MetaInfo`) | `indexer.ParseTitle`, `policy` (seasons, episodes, group, resolution) |
| Smart search = MP `search_by_id` + the plugin's SearchSources hook | `internal/search` smart mode: TMDb names → `policy.Queries` → Prowlarr indexers (+ Nyaa / AnimeTosho / Mikan for anime), identity and season checks, `policy.Pick` |
| MP download event + `policy.veto` cancelling vetoed picks | The pick happens before submit (`search` / `subscribe`); `pipeline.Submit` sends only the chosen release |
| MP subscriptions (`/subscribe/*`, `Subscribe` table, `note`, `lack`, `state`) | `internal/subscribe`, collection `subs` in `$DATA_DIR/mediahub.db`: per-episode state, `note` / `lack`, `start` |
| MP subscription search (scheduled) | `Manager.Loop`, every `SUBSCRIBE_EVERY_MIN` (240) |
| MP subscription RSS (site feeds) | `subscribe/rss.go`: every `RSS_EVERY_MIN` (30) reads the newest releases (`indexer.Latest`: each usable Prowlarr indexer's RSS, AnimeTosho), matches them to running subscriptions by name, season and wanted episode, and searches the ones that match. Result: `GET /v1/subscriptions/status`; feed errors also in 健康检查 |
| Failure rollback: the plugin removed a failed release's episodes from the MP subscription's `note` | `pipeline` `OnFail` → `subscribe.onFail` (episodes wanted again, release blacklisted) |
| 自动订阅助手 (daily new-anime subscriptions) | `subscribe/auto.go`, `AUTO_SUBSCRIBE=bangumi`: once a day reads Bangumi's calendar, keeps works whose run started in the last 100 days, maps each to a TMDb work + season + first episode (a later cour of a merged TMDb season starts at its first episode; releases numbered from 1 are shifted by `ep_offset`), subscribes it as `自动订阅助手`. `POST /v1/subscriptions/auto/run` runs it now |
| Plugin subscription guard after `SubscribeAdded` (delete duplicates, ended, no season, blocked, > 100 episodes) | The same rules run before adding, so nothing is added and deleted: ended subscriptions are remembered in `subs_ended` (on delete and on completion), an existing subscription of the same work + season is kept, `SUBSCRIBE_BLOCK`, `SUBSCRIBE_MAX_TOTAL`, no TMDb season → skipped. Every skip is listed with its reason |
| `/sub_identity` (TMDb identity of Bangumi-sourced subscriptions) | Every subscription is stored with its TMDb id, season and start, so the identity is the record itself |
| MP download history (`/history/download`) | `GET /v1/history` from the task records (`tasks`) |
| Plugin data (`get_data` / `save_data`) | SQLite store (`internal/store`): `tasks`, `subs`, `subs_ended`, `blacklist`, `settings`, `events` |
| MP scheduler running the plugin's `track` every 5 min | `pipeline.Loop`: a round every 2 min (115 cannot notify) and on every submit / Emby push |
| Plugin AV / 里番 (`adult.py`: MDC inbox, MDC results, Bangumi identification, follow list, sukebei RSS) | `internal/adult` on the shared pipeline (`pipeline.Kind`); `MDC_URL`, `BANGUMI_TOKEN`, `HENTAI_AUTO`. See the README, AV 与里番 |
| MP notifications (`_post` → `post_message`, MP's message channel: a Telegram bot posting into the owner's group) | `internal/notify`: the same events to a Telegram chat (`NOTIFY_TELEGRAM_TOKEN`, `NOTIFY_TELEGRAM_CHAT`); also task events, 健康检查 rows and `slog` lines (`mod=notify`) |
| Plugin `/hub/*` routes the Node server proxied (pipeline, 115, qB, OpenList, Emby JSON / images, stats, health, delete) | `internal/server`, `internal/pipeline`, `internal/clients`, `internal/emby`, `internal/images` |
| Plugin `/retarget` (move a task to another work) | `pipeline.Retarget`, `POST /v1/pipeline/{hash}/retarget` (dry run first, as the app does) |
| 系统状态 row for MoviePilot | Removed. Rows: Emby, OpenList, 115, qBittorrent, Prowlarr, TMDb, FlareSolverr, 通知（Telegram）; each is asked directly, and a row that is not configured says which env key to set |
| Compose: `moviepilot` service, `MP_API_KEY`, `MP_URL`, `docker/moviepilot` image (`deploy/compose/` on `main`) | Replace `mediahub` + `moviepilot` with this image (`server-go/Dockerfile`); no MoviePilot container, image or key |

## Configuration

Removed (no longer read by anything in `server-go`): `MP_URL`, `MP_API_KEY`, and the plugin's settings page (its values are env keys now: Prowlarr, OpenList, 115 cookie, qB, Emby, roots).

New:

| Key | Default | What |
|---|---|---|
| `RSS_EVERY_MIN` | 30 | RSS check interval; 0 = off |
| `AUTO_SUBSCRIBE` | empty (off) | `bangumi` = the new-anime helper |
| `SUBSCRIBE_MAX_TOTAL` | 100 | the helper skips longer runs |
| `SUBSCRIBE_BLOCK` | empty | comma-separated title parts the helper skips |
| `NOTIFY_TELEGRAM_TOKEN`, `NOTIFY_TELEGRAM_CHAT` | empty (off) | the bot and chat the plugin's MoviePilot channel used |
| `NOTIFY_PROXY` | empty | proxy for api.telegram.org |
| `AUTO_SUBS` | 1 | 0 = no automatic subtitles after an anime ingest |

Changed: `FLARESOLVERR_URL` has no default any more (it was `http://flaresolverr:8191/v1`). The server may run with host networking, where a compose service name does not resolve; set the address this process can reach (for example `http://127.0.0.1:8191/v1`). Empty = not configured, and 系统状态 says `未配置：设置 FLARESOLVERR_URL`. The same holds for the other `*_URL` defaults (`EMBY_URL`, `OPENLIST_URL`, `QB_URL`, `PROWLARR_URL`): they are compose service names; with host networking set them explicitly.

## Plugin features

Every plugin hook, route and scheduled job, and what does it now.

| Plugin | Go (`server-go/internal/…`) |
|---|---|
| Service `Prowlarr115Track` (every 5 min: 115 progress, buffer, strm, Emby give-up) | `pipeline.Loop` (every 2 min and on every submit / Emby push) |
| Service `Prowlarr115Adult` (MDC results, 里番 RSS / follow list) | `adult.AV.Round` on every pipeline round with AV work; `adult.Hentai.Loop` (`HENTAI_AUTO=1`) |
| `ResourceDownload` hook + `_plan` (folder, merged season, `abs_offset`, overrides, `merge_into`) | `pipeline.PlanWith` (`plan.go`) |
| `make_strms` (ep_offset, `season_starts`, `abs_offset`, `ep_max`, merged season, extras) | `pipeline.makeStrms` (`strm.go`); the TVDB numbering was off since 2026-10-27 and is not ported |
| `search_torrents` / `_target_filter` (merged-season releases let through, absolute numbers) | `search`: a merged season keeps 「第N季」 releases; `policy.Pick` maps them (`policy/merged.go`), the item carries `epOffset` / `seasonStarts` into the task |
| `SubscribeAdded` guard, `SubscribeComplete` / `SubscribeDeleted` (ended) | `subscribe/auto.go` (guards before adding, `subs_ended`) |
| `_on_task_failed` (blacklist + give the episodes back; notify when the subscription ended) | `pipeline.failed` → `subscribe.onFail` (+ 「⚠️」 when the subscription is gone) |
| `self.notify` / MP's own 「资源下载」 | `internal/notify` (Telegram): ⬇️ 开始下载 (not for batch picks: those are in 📋 批量入库完成), ⚠️ NAS 缓冲 / 没认出视频 / 3 小时没刮削 / 可能认错 / 订阅已结束, ❌ 太大 / 死种 / strm 失败, 📦 入库等待刮削, ✅ Emby 已刮削, ❓ 待识别 / 里番待识别, 🈶 补字幕, 🔞 AV / 里番入库, ⚠️ AV 刮削失败, 📋 批量入库完成, 🆕 自动订阅新番 (the guard's 🛑 messages become its skip lines, each reason once) |
| `autosubs` + `subs.py` (sub_share, ffprobe, audio offset, shift) | `internal/autosubs` on `pipeline.OnStrm` (`AUTO_SUBS`) |
| `/batch` (batch.py: aired → download, airing → subscribe, merged-season starts, siblings, season year, only missing episodes, summary) | `POST /v1/ingest/auto` (`mode` auto / download / subscribe, `replace`, `dry_run`), `GET /v1/ingest/auto/{job}` in the plugin's shape (`server/batch.go`). An airing season becomes a subscription whose first search downloads what has aired |
| `/policy` GET / POST | `GET` / `POST /v1/policy` (`{policy}` merge, `{reset}`); keyword templates are built in (no `query_templates`) |
| `/override` | `GET` / `POST /v1/overrides` |
| `/task_meta` | `POST /v1/pipeline/{hash}/meta` |
| `/submit`, `/av/add`, `/hentai/submit`, `/hentai/add` | `POST /v1/ingest` (`kind`), `/v1/av/add`, `/v1/hentai/follow` |
| `/retry`, `/cancel`, `/run`, `/retarget`, `/av/retry`, `/av/cancel`, `/hub/task/*`, `/hub/blacklist*` | `/v1/pipeline/{hash}/…`, `/v1/pipeline/run`, `/v1/av/*`, `/v1/blacklist*` |
| `/adult/status`, `/adult/run`, `/adult/import` | `GET /v1/hentai`, `POST /v1/hentai/run`, `POST /v1/hentai/import` |
| `/hentai/fix`, `/hub/health/fix` | `POST /v1/health/fix` (`hentai_ids`, `unconfirmed`) |
| `/test` | `GET /v1/system/status` |
| `/hub/*` read routes (pipeline, offline, qB, OpenList, Emby, stats, health, subs, drive, share, delete) | `internal/server`, `internal/web` |
| `/hub/emby/changed` (Emby push) | `emby.Listen` → `pipeline.OnEmbyItems` |
| `/hub/subs/install` | `POST /v1/emby/item/{id}/subtitles/install` (beside the strm via OpenList, ASS timing checked against the audio) |

Not ported, on purpose:

- `/anime/tmdb_renumber`, `/rename_folder`: one-off migrations (TVDB → TMDb numbering, folder names) that already ran.
- `/hentai/relib` (re-identify a whole series and move its folder) and `/hentai/scan` (rebuild missing strm of every series): repair tools without an app screen. A task Bangumi did not recognise takes an id with `POST /v1/pipeline/{hash}/bangumi`; Emby items with a wrong id are fixed from 健康检查 `hentai_ids`.
- `/retry_status` (bulk retry by status), `/queries` (keyword preview), `/sub_identity`, `/hub/debug/threads`: diagnostics; a subscription is stored with its TMDb identity.
- The settings-page inboxes (AV / 里番 待入库 text boxes): `/v1/av/add` and `/v1/hentai/follow`.

## Tests

`internal/testfake` fakes Prowlarr, TMDb, 115, OpenList (one shared file tree, 115 mounted at `/115`), qBittorrent, Bangumi and the Telegram Bot API. Covered: merged-season / absolute-number planning and strm, overrides, task meta, notifications (`pipeline/plan_test.go`), the merged-season pick (`policy/merged_test.go`), a merged-season subscription and the auto-subscribe notice (`subscribe/merged_test.go`), 自动入库 / policy / overrides routes (`server/batch_test.go`), auto subtitles (`autosubs`), search through Prowlarr (`search/prowlarr_test.go`), submit to 115 offline → strm through OpenList, the qB buffer copy to 115 → strm, 115 failure → buffer, retarget (`pipeline/flow_test.go`), a subscription check submitting to 115, the RSS match, the auto-subscribe helper with every guard (`subscribe/flow_test.go`), and the system status rows (`server/zz_routes_test.go`).
