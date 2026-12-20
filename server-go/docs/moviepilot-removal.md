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
| MP notifications (`_post`) | Task events (`/v1/pipeline/{hash}/events`), 健康检查 rows, `slog` lines (`mod=pipeline` / `subscribe`) |
| Plugin `/hub/*` routes the Node server proxied (pipeline, 115, qB, OpenList, Emby JSON / images, stats, health, delete) | `internal/server`, `internal/pipeline`, `internal/clients`, `internal/emby`, `internal/images` |
| Plugin `/retarget` (move a task to another work) | `pipeline.Retarget`, `POST /v1/pipeline/{hash}/retarget` (dry run first, as the app does) |
| 系统状态 row for MoviePilot | Removed. Rows: Emby, OpenList, 115, qBittorrent, Prowlarr, TMDb, FlareSolverr; each is asked directly, and a row that is not configured says which env key to set |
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

Changed: `FLARESOLVERR_URL` has no default any more (it was `http://flaresolverr:8191/v1`). The server may run with host networking, where a compose service name does not resolve; set the address this process can reach (for example `http://127.0.0.1:8191/v1`). Empty = not configured, and 系统状态 says `未配置：设置 FLARESOLVERR_URL`. The same holds for the other `*_URL` defaults (`EMBY_URL`, `OPENLIST_URL`, `QB_URL`, `PROWLARR_URL`): they are compose service names; with host networking set them explicitly.

## Not ported yet (plugin features, not MoviePilot dependencies)

These answer 501 with a Chinese message, as before:

- Plugin maintenance routes without an app screen: `/rename_folder`, `/anime/tmdb_renumber`, `/batch`, `/task_meta`, `/override`, `/policy` (the policy is `POLICY` / `settings.policy`).
- Automatic subtitles (`sub_share`). Online subtitle search (`/v1/subs/search|read|files`) and subtitle install (`POST /v1/emby/item/{id}/subtitles/install`: beside the strm via OpenList, ASS timing checked against the audio with ffmpeg, then the Emby item is refreshed) are in `internal/subsearch` and `internal/server/subs_install.go`.
- The full merged-season / absolute-episode mapping of `_plan` (only `ep_offset` for a mid-season start is used).

## Tests

`internal/testfake` fakes Prowlarr, TMDb, 115, OpenList (one shared file tree, 115 mounted at `/115`), qBittorrent and Bangumi. Covered: search through Prowlarr (`search/prowlarr_test.go`), submit to 115 offline → strm through OpenList, the qB buffer copy to 115 → strm, 115 failure → buffer, retarget (`pipeline/flow_test.go`), a subscription check submitting to 115, the RSS match, the auto-subscribe helper with every guard (`subscribe/flow_test.go`), and the system status rows (`server/zz_routes_test.go`).
