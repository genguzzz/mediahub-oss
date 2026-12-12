# Web UI (`internal/web`)

A Vue 3 single-page app in [`server-go/web/`](../../web/) (Vite, TypeScript, reka-ui, lucide icons, hls.js; the same stack as an iOS build through Capacitor). The built files in `web/dist/` are committed and embedded into the binary (`web/embed.go`, `//go:embed all:dist`), so `go build` and the Dockerfile need no Node.

## Build

```sh
cd server-go/web
npm ci
npm run dev      # Vite on :5173, proxies /v1 and /emby to MEDIAHUB_API (default http://127.0.0.1:8793)
npm run build    # vue-tsc type check, then dist/ — commit dist/ with the source change
```

`WEB_DIR=/path/to/server-go/web/dist` serves a build from disk without rebuilding the Go binary. `dist/index.html` is served at `/` and `/web/`; hashed files under `/web/assets/` are cached for a year, everything else is `no-cache`.

### iOS (Capacitor)

`web/capacitor.config.ts` (placeholder app id `com.example.mediahub`, `webDir: dist`) is ready for `npx cap add ios`; the native project is not in this repo. In the app (`src/native.ts`, `isNative`) the login screen also asks for the server address, stored in `localStorage` (`mh_server`); every `/v1` call goes to that origin with `Authorization: Bearer`. Every URL is built by `apiUrl()`; images, video and subtitles go through `mediaUrl()`, which adds `?token=` (an `<img>` or `<video>` cannot send a header). The server answers CORS for any origin, as the Node server did (`cmd/mediahub` middleware: `access-control-allow-origin: *`, OPTIONS → 204): auth is a bearer token, never a cookie, so this covers `capacitor://localhost` and the app's web preview without exposing anything. Direct play redirects to the CDN, so the `<video>` element has no `crossorigin` attribute.

## Routes (Go)

| Route | Auth | What |
|---|---|---|
| `GET /`, `GET /web/`, `GET /web/...` | none | `index.html` and the built assets |
| `GET/HEAD /emby/Videos/...`, `DELETE /emby/Videos/ActiveEncodings` | APP_TOKEN (bearer, or `?token=` on GET/HEAD, checked here); every other `/emby` path is 404 | Reverse proxy to `EMBY_PLAY_URL` for playback only. HLS playlists get the token added to their relative segment and playlist links. Before forwarding it strips the token, cookies and any `api_key` and adds `X-Emby-Token` server-side. Redirects (playback 302 to the CDN) go to the browser and are not followed. The key is scrubbed from text bodies (m3u8, JSON) and from `Location`. |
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
| `GET /v1/embyadmin/play/{id}` | 〃 | the item and the resume position, answered at once |
| `GET /v1/embyadmin/play/{id}/sources` | 〃 | PlaybackInfo (as the app's Emby user when signed in). The first call on a strm Emby has never analyzed takes about 5 s while Emby probes the file, so the player does not wait for it |
| `POST /v1/embyadmin/playing {event, itemId, mediaSourceId, positionTicks, paused, playSession}` | 〃 | Start, progress and stop through `/Users/{uid}/PlayingItems/{id}`. Skipped (`skipped:true`) when the server has no Emby user session |
| `GET /v1/remux/open/{id}?source&audio&t` | 〃 | Starts an audio-only conversion (below) at `t` and answers `{url, start, ms}` once the first bytes exist; `start` is the film time the stream begins at |
| `GET /v1/remux/play/{sid}` | APP_TOKEN, `?token=` allowed | That conversion's output, a progressive fragmented MP4; one viewer, gone after it ends or 30 s unclaimed |

Ids are checked against `^\w+$`. Errors use `httpx.Errf` with Chinese messages.

### Audio-only conversion (remux)

A file whose picture the browser plays but whose sound it can't (EAC3, DTS, TrueHD…), or with a non-default
audio track chosen, used to go to Emby's HLS transcode: Emby probed the file and its ffmpeg reached the 115
CDN directly from the server, 6–10 s before the first segment. Now the server runs ffmpeg itself (in the
image): video copied, the chosen audio track to AAC stereo, written as one progressive fragmented MP4.

- **Where the time went.** ffmpeg jumps around a file (header, the index at its end, the data), and each
  jump is a new CDN request of about 1 s. A loopback range proxy keeps each file's first 2 MB and last 4 MB in
  memory (fetched when the file is first opened, cached 30 min), so only the jump to the data goes to 115.
  CDN reads go through `PROXY_115` when set. Measured on 搏击俱乐部 (12.5 GB, HEVC + EAC3): first frame
  3.2 s from a click, a far seek 2.3–2.7 s on the server (5 s in the browser).
- **115 allows one open read per file**, across links and User-Agents (a second gets 403). A new read cancels
  the previous one and waits for it to close; a new stream of a file stops the older one (a seek); a 403
  that stays means the file is open elsewhere (another tab, device, or Emby's own transcode), and the player
  says so.
- **Time.** Fragmented MP4 starts every track at 0, and a stream copy can only start at a keyframe, so
  `-noaccurate_seek` starts the audio at that same keyframe, ffmpeg's `-debug_ts` gives its time, and the
  player adds it (`base`) to the element's clock for the bar, progress reports, subtitles (cue times shifted,
  JASSUB `timeOffset`) and seeks. A seek outside what has arrived opens a new stream. The duration comes from
  Emby, since the stream knows only what has arrived.
- Up to 3 conversions at once; each costs one audio encode (the video is copied).

## Auth in the browser

The access token is entered once and stored in `localStorage` (no cookie; an old `mh_token` cookie is expired on start). Every `/v1` fetch, including the SSE search stream (read with `fetch`, not `EventSource`), sends `Authorization: Bearer`. `?token=` is accepted only on GET/HEAD of `/v1/img/...`, `/v1/subs/file` and `/emby/Videos/...`, the URLs an `<img>`, `<video>` or `<track>` loads. A 401 clears the token and shows the login form again. The Emby key and the token never appear in the HTML or JS.

## Front-end structure

```
web/src/
  theme/tokens.css   theme-independent tokens: type scale, radii, motion, gutter, the "on media" layer
  theme/themes.css   color themes, one [data-theme] block each
  theme/index.ts     theme registry (THEMES) and applyTheme()
  style.css          base elements and shared classes (.btn, .panel, .tag, .posters, .skel, page transitions)
  components/ui/     primitives on reka-ui (Modal, Select, Tabs, Segmented, Img, ErrorBox, Empty, SlideRow …)
  components/        app parts (PosterCard → MediaCard / EmbyCard, Widget, TaskCard, dialogs, NavDrawer, Spotlight)
  views/             one file per route (router.ts)
  api.ts store.ts native.ts actions.ts fmt.ts composables/
```

**Restyling.** Components use only `var(--…)`: no literal colors, and radii come from `--radius-*`. Artwork overlays use the `--media-*` tokens (light text on a dark scrim in every theme), and the home spotlight and login use `--hero-*`. A new look is a new block in `themes.css` plus an entry in `THEMES`; Settings and the header toggle pick it up. Shape, type and motion change in `tokens.css` for all themes at once.

**Loading without jumps.** Every list shows a placeholder with the size of what replaces it: `<PosterCard skeleton>` has the same artwork, title and subtitle boxes as a real card, detail pages render the hero frame with placeholder blocks, and dashboard cards reserve their usual height (`Widget` `minH`). The scrollbar's space is always reserved (`scrollbar-gutter: stable`). Measured with the Layout Instability API, with every request slowed by 1.5 s: cumulative layout shift is 0 on every page at 1440×900 and 375×812, except about 0.003 on the dashboard.

**Motion.** Routes fade out in 120 ms and settle in over 260 ms (`.route-*` in `style.css`). Images fade in when loaded, the home spotlight crossfades its backdrops and advances every 8 s (paused on hover), dialogs rise in, and the mobile menu slides in from the right. All durations are tokens, and `prefers-reduced-motion` turns them off.

**Navigation.** On PC the header shows 首页 / 媒体库 / 发现 / 订阅 and a 更多 menu. Below 900 px those four are a bottom tab bar, and the other pages are in a menu sheet behind the menu button at the top right (`NavDrawer`). Both menus use the same grouped list in `App.vue`.

**Player.** `#/play/{id}` (`views/Player.vue` + `player/`) has its own controls in a Netflix layout drawn with the project tokens: title on top; a full-width progress bar (hover time, remaining time) and one control row at the bottom (play, ±10 s, volume, next episode, 选集, 音频和字幕, speed, 画面/版本/播放方式, PiP, fullscreen). The four panels behave and look alike: a mouse opens one by resting on its button and closes it by leaving (touch toggles), each grows out of its button, the heading stays while the list under it scrolls, and a panel never runs past the space above the controls. 选集 lists the series' episodes by season with thumbnails, marks the one playing, and warms the link of the one the pointer rests on. Everything fades after 3 s of stillness while playing. A saved position resumes at once, with 从 mm:ss 继续播放 · 从头播放 as a quiet line above the bar for 8 s. Touch: tap shows the controls, double tap on a side seeks ±10 s, holding plays at 2×. Keys: space/K, ←/→, ↑/↓, F, M, [ ].

How it plays, and why (measured against a 115 strm library):

- **Direct play first** (`player/plan.ts`). The `<video>` element asks `/emby/Videos/{id}/stream`; the proxy forwards it to `EMBY_PLAY_URL`, the go-emby2openlist gateway answers 307 to the 115 CDN, and the browser then reads the CDN itself with Range requests (no server in the byte path; the CDN link is bound to the browser's User-Agent, which the proxy forwards). Chromium-based browsers play MKV with H.264/HEVC natively. The CDN sends no CORS headers, so JS demuxers (libmedia, mpegts.js) cannot read it; that is why the player stays on the native element.
- **115 links**: the player resolves the CDN link once (`GET /v1/embyadmin/stream/{id}/link`) and plays from it. The server takes the strm URL from the item (`/Items?Fields=MediaSources`, milliseconds, no probe) and asks OpenList directly through `OPENLIST_URL` with the browser's User-Agent, stopping at its redirect: 0.3–0.9 s, or about 3 s for a folder OpenList hasn't listed in 30 minutes (its 115 driver takes 2 requests a second). The Emby gateway is not used for this: it would only add a hop (with its internal redirect on, it also downloaded from the CDN before answering, 1–4 s from this host). The detail page fetches the link of what 播放 opens (and of an episode the pointer rests on) ahead of the click (`player/warm.ts`), so a first play from there starts about 1.5 s after the click. When the browser refuses to start with sound (a `/play` link opened directly, no click yet), playback starts muted with 开启声音 above the bar; a seek while paused plays from there. 115 allows two connections per file (`c=2`; a third Range request gets 403), and Chrome's loader stays within that on its own: measured on MKV, start 1.7 s, a seek 0.5–0.7 s, one open connection at a time. Every `currentTime` write within 250 ms collapses into one (`player/seek.ts`), and the progress bar holds the target until the element reports it. If no data arrives for 12 s the player says so and offers 重新连接.
- **MP4 is weaker than MKV in Chromium**: on an MP4 whose audio chunks hold 1–2 samples, Chromium reads audio after a seek from the wrong place (sample index used as chunk index, 1.4× too far), so it alternates two far-apart readers, each request carrying 32–128 KB, and playback keeps waiting. MKV is unaffected. Not possible in a browser, tried: a service worker cannot limit connections (fetch with an init drops Range; `web/public/web/sw.js` is a retired worker that unregisters itself), JS demuxers cannot read the CDN (no CORS), reopening the source on far seeks costs more requests and hit 403, and relaying bytes through the server is too slow for remote viewers.
- **HLS only when needed, as narrow as possible**: audio the browser cannot decode (AC3, EAC3, DTS, TrueHD) or a non-default audio track → Emby copies the video and transcodes only the audio (fMP4 segments, hls.js); undecodable video or an image subtitle (PGS/DVD) → full H.264 transcode with the subtitle burned in. Emby's ffmpeg reads the file from 115, so the first segment takes 15–35 s.
- **Subtitles** are drawn by the player, not the browser: text tracks as `Stream.vtt` cues in an overlay that lifts above the controls; ASS/SSA with their styling through JASSUB (libass WASM, lazy, 2 MB) with the MKV's embedded fonts (Emby attachments) and a system CJK font via the Local Font Access API (asked on the first ASS pick; without it, VTT). Only external tracks are picked automatically: an embedded track makes Emby read the whole file from 115 (30–60 s the first time, cached after).
- No silent retries: a failed direct play (for example an expired CDN link after a long pause) shows 重试 / 改用 Emby 转码.

## Pages (`web/src/views/*.vue`, hash router in `web/src/router.ts`)

| Page | Hash | Calls |
|---|---|---|
| 首页 | `#/home` | `/v1/emby/home` (resume, next up, the newest items of each library; each row fails on its own), `/v1/discover/trending` |
| 观看记录 | `#/watch` | `/v1/emby/played?kind=recent\|resume\|played` |
| 人物 | `#/person/{id}` | `/v1/tmdb/person/{id}` |
| 仪表盘 | `#/dashboard` | `/v1/emby/played?kind=resume`, `/v1/emby/latest`, `/v1/stats`, `/v1/overview` + `/v1/pipeline`, `/v1/embyadmin/sessions`, `/v1/health` (each card loads and fails on its own; tasks and sessions refresh every 30 s) |
| 媒体库 | `#/library[/{viewId}]?sort&q&start`, `#/item/{id}` | `/v1/emby/views` (`adult` views hidden unless enabled), `/v1/emby/items` (paged 48), `/v1/emby/item/{id}`. The buttons 刷新元数据 / 识别 use `/v1/embyadmin/items/...`. 删除 calls `/v1/emby/item/{id}/delete` as a dry run, shows the plan, asks for confirmation, then deletes |
| 播放 | `#/play/{id}` | `/v1/embyadmin/play/{id}` and `/stream/{id}/link` start direct play straight away; `/play/{id}/sources` is asked once the link is in (Emby's probe goes through the same OpenList) and only switches route (or fills audio and subtitle lists) when the streams need it; otherwise `/emby/Videos/{id}/stream?static=true&MediaSourceId=` or `/emby/Videos/{id}/master.m3u8` (see Player above). Subtitles `/emby/Videos/{id}/{msid}/Subtitles/{i}/Stream.{vtt,ass}`, fonts `/emby/Videos/{id}/{msid}/Attachments/{i}/Stream`, progress `/v1/embyadmin/playing`, next episode through `/v1/emby/item/{seriesId}` |
| 探索 | `#/explore?type&genre&network&sort` | `/v1/tmdb/discover` (infinite scroll) |
| 推荐 | `#/discover`, `#/discover/{id}` | `/v1/discover`, `/v1/discover/{id}?page=`. Douban items without a TMDb id resolve through `/v1/media/resolve` |
| 作品页 | `#/media/{type}/{id}` | `/v1/media/{type}/{id}`, `/…/related`. 订阅 → `POST /v1/subscriptions`. 自动入库 → `POST /v1/ingest/auto`, polled through `/v1/ingest/auto/{job}` |
| 搜索 | `#/search?q=` | `/v1/media/search`. The top bar has the same search in a popover (`/` focuses it) |
| 资源搜索 | `#/resources?tmdbid&type&season&title` (smart) or `?kw=&src=` (raw) | SSE `/v1/search/stream`, `POST /v1/search/stream/more`, `/v1/sources`. A row opens a dialog that calls `POST /v1/ingest` with `dryRun:true` first, then the real submit |
| 订阅 | `#/subscribe?type&id=` (`#/subscribe/{id}` redirects) | `/v1/subscriptions`, `/v1/subscriptions/{id}`, `POST …/{id}/search`, `DELETE …/{id}`; the strip under the tabs shows `/v1/subscriptions/status` (last RSS check, last auto-subscribe run and what it skipped) with 检查 RSS (`POST …/rss/run`) and 运行自动订阅 (`POST …/auto/run`, only when `AUTO_SUBSCRIBE` is set) |
| 入库任务 | `#/tasks?f=&hash=` | `/v1/pipeline` (every 5 s while visible), `…/{hash}/events`, `/files`, `/candidates`, `/reselect`, `/retry {mode}`, `/cancel`, `/delete {files}`, `POST /v1/pipeline/run`; 黑名单 tab: `/v1/blacklist`, `POST /v1/blacklist/remove` |
| 下载器 | `#/downloads?t=115\|qb\|openlist` | `/v1/offline` (15 s), `POST /v1/offline/delete`; `/v1/qb?filter=` (5 s), `POST /v1/qb/action`; `/v1/openlist` (10 s) |
| Emby 管理 | `#/admin/{overview,libraries,users,tasks,log}` | `/v1/embyadmin/*` (tasks poll every 2 s while one is running) |
| 健康检查 | `#/health` | `/v1/system/status` (shown if the server has it), `/v1/health`, `POST /v1/health/run`, `POST /v1/health/fix` |
| 设定 | `#/settings` | Token (and server address in the app), theme (dark by default), adult content, `POST /v1/cache/clear`, `/v1/config` (read-only), `/v1/system/status` |

Anyone holding APP_TOKEN gets the Emby admin key's rights through `/v1/embyadmin` (and playback through `/emby/Videos`). Treat the token like an Emby admin password.
