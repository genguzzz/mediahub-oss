# Web UI (`internal/web`)

A single-page app built from plain HTML, JS modules and CSS. It has no build step and no npm. The files under `static/` are embedded into the binary with `embed.FS`. Set `WEB_DIR=/path/to/server-go/internal/web/static` to serve them from disk while developing. The only vendored library is `static/vendor/hls.light.min.js` (hls.js 1.6.16, Apache-2.0, license header kept). It is loaded only when HLS transcoding is used.

## Routes (Go)

| Route | Auth | What |
|---|---|---|
| `GET /`, `GET /web/...` | none | `index.html` and the static files |
| `ANY /emby/...` | APP_TOKEN (bearer, `?token=` or `mh_token` cookie, checked here) | Reverse proxy to `EMBY_PLAY_URL`. Before forwarding it strips the token, cookies and any `api_key` and adds `X-Emby-Token` server-side. Redirects (playback 302 to the CDN) go to the browser and are not followed. The key is scrubbed from text bodies (m3u8, JSON) and from `Location`. |
| `GET /v1/embyadmin/info` | /v1 middleware | `/System/Info` and whether the server is signed in as the app's Emby user |
| `GET /v1/embyadmin/sessions` | 〃 | `/Sessions` with something playing (item, position, transcode reasons) |
| `GET /v1/embyadmin/libraries` | 〃 | `/Library/VirtualFolders` with movie, series and episode counts and scan progress |
| `POST /v1/embyadmin/libraries/scan {id?}` | 〃 | Without an id: `/Library/Refresh`. With an id: `/Items/{id}/Refresh` |
| `POST /v1/embyadmin/items/{id}/refresh {mode, images}` | 〃 | `scan` → Default; `missing` → FullRefresh; `replace` → FullRefresh + ReplaceAllMetadata. `images` sets ReplaceAllImages |
| `GET /v1/embyadmin/items/{id}/identify` | 〃 | The item and its `/Items/{id}/ExternalIdInfos` |
| `POST /v1/embyadmin/items/{id}/identify/search {name, year, providers}` | 〃 | `POST /Items/RemoteSearch/{Movie\|Series…}` |
| `POST /v1/embyadmin/items/{id}/identify/apply {result, replaceImages}` | 〃 | `POST /Items/RemoteSearch/Apply/{id}` |
| `GET /v1/embyadmin/users` | 〃 | `/Users` (admin, disabled, folder access) |
| `GET/POST /v1/embyadmin/users/{id}/libraries {all, folders}` | 〃 | Reads the whole `/Users/{id}` Policy, sets EnableAllFolders and EnabledFolders (using the id form the policy already uses) and posts the whole policy back |
| `GET /v1/embyadmin/tasks`, `POST …/tasks/{id}/run`, `POST …/tasks/{id}/stop` | 〃 | `/ScheduledTasks?IsHidden=false`; run and stop through `/ScheduledTasks/Running/{id}` |
| `GET /v1/embyadmin/activity?start&limit` | 〃 | `/System/ActivityLog/Entries` |
| `GET /v1/embyadmin/play/{id}` | 〃 | PlaybackInfo (as the app's Emby user when signed in) and the resume position |
| `POST /v1/embyadmin/playing {event, itemId, mediaSourceId, positionTicks, paused, playSession}` | 〃 | Start, progress and stop through `/Users/{uid}/PlayingItems/{id}`. Skipped (`skipped:true`) when the server has no Emby user session |

Ids are checked against `^\w+$`. Errors use `httpx.Errf` with Chinese messages.

## Auth in the browser

The access token is entered once and stored in `localStorage`. It is also set as the cookie `mh_token` (`path=/; SameSite=Strict`, plus `Secure` on https), only so that `<img>`, `<video>`, `<track>` and `/emby` work. Every `/v1` fetch, including the SSE search stream, which is read with `fetch` and not `EventSource`, sends `Authorization: Bearer`. A 401 clears the token and shows the login form again. The Emby key and the token never appear in the HTML or JS.

## Pages (`static/js/pages/*.js`, hash router in `main.js`)

| Page | Hash | Calls |
|---|---|---|
| 仪表盘 | `#/dashboard` | `/v1/emby/played?kind=resume`, `/v1/emby/latest`, `/v1/stats`, `/v1/overview` + `/v1/pipeline`, `/v1/embyadmin/sessions`, `/v1/health` (each card loads and fails on its own; tasks and sessions refresh every 30 s) |
| 媒体库 | `#/library[/{viewId}]?sort&q&start`, `#/item/{id}` | `/v1/emby/views` (`adult` views hidden unless enabled), `/v1/emby/items` (paged 48), `/v1/emby/item/{id}`. The buttons 刷新元数据 / 识别 use `/v1/embyadmin/items/...`. 删除 calls `/v1/emby/item/{id}/delete` as a dry run, shows the plan, asks for confirmation, then deletes |
| 播放 | `#/play/{id}` | `/v1/embyadmin/play/{id}`, then a direct stream through `/emby/Videos/{id}/stream?static=true&MediaSourceId=`. The fallback is 转码播放 through `/emby/Videos/{id}/master.m3u8` (native HLS or hls.js). Subtitles come from `/emby/Videos/{id}/{msid}/Subtitles/{i}[/{startTicks}]/Stream.vtt`, progress goes to `/v1/embyadmin/playing`, and the next episode is found through `/v1/emby/item/{seriesId}` |
| 推荐 | `#/discover?g=`, `#/discover/{id}` | `/v1/discover`, `/v1/discover/{id}?page=`. Douban items without a TMDb id resolve through `/v1/media/resolve` |
| 作品页 | `#/media/{type}/{id}` | `/v1/media/{type}/{id}`, `/…/related`. 订阅 → `POST /v1/subscriptions`. 自动入库 → `POST /v1/ingest/auto`, polled through `/v1/ingest/auto/{job}` |
| 搜索 | `#/search?q=` | `/v1/media/search`. The top bar has the same search in a popover (`/` focuses it) |
| 资源搜索 | `#/resources?tmdbid&type&season&title` (smart) or `?kw=&src=` (raw) | SSE `/v1/search/stream`, `POST /v1/search/stream/more`, `/v1/sources`. A row opens a dialog that calls `POST /v1/ingest` with `dryRun:true` first, then the real submit |
| 订阅 | `#/subscribe`, `#/subscribe/{id}` | `/v1/subscriptions`, `/v1/subscriptions/{id}`, `POST …/{id}/search`, `DELETE …/{id}` |
| 入库任务 | `#/tasks?f=&hash=` | `/v1/pipeline` (every 5 s while visible), `…/{hash}/events`, `/files`, `/candidates`, `/reselect`, `/retry {mode}`, `/cancel`, `/delete {files}`, `POST /v1/pipeline/run` |
| Emby 管理 | `#/admin/{overview,libraries,users,tasks,log}` | `/v1/embyadmin/*` (tasks poll every 2 s while one is running) |
| 健康检查 | `#/health` | `/v1/system/status` (shown if the server has it), `/v1/health`, `POST /v1/health/run`, `POST /v1/health/fix` |
| 设置 | `#/settings` | Token, theme (dark by default), adult content, `POST /v1/cache/clear` |

Anyone holding APP_TOKEN gets the Emby admin key's rights through `/emby/...` and `/v1/embyadmin`. Treat the token like an Emby admin password.
