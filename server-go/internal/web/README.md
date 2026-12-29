# Web UI (`internal/web`)

A Vue 3 single-page app in [`server-go/web/`](../../web/) (Vite, TypeScript, reka-ui, lucide icons, hls.js; the same stack as an iOS build through Capacitor). The built files in `web/dist/` are committed and embedded into the binary (`web/embed.go`, `//go:embed all:dist`), so `go build` and the Dockerfile need no Node.

## Build

```sh
cd server-go/web
npm ci
npm run dev      # Vite on :5173, proxies /v1 and /emby to MEDIAHUB_API (default http://127.0.0.1:8793)
npm run build    # vue-tsc type check, then dist/ — commit dist/ with the source change
```

`WEB_DIR=/path/to/server-go/web/dist` serves a build from disk without rebuilding the Go binary. `dist/index.html` is served at `/` and `/web/` with `no-cache` and an ETag (a 304 until the next build); hashed files under `/web/assets/` are cached for a year (`immutable`, gzipped once and kept), everything else is `no-cache`. Images: an Emby image with a tag and a TMDb file are `immutable` for a year, an Emby image without a tag 7 days. Text answers of 1 KB or more (JSON, HTML, CSS, JS, SVG) are gzipped by the server itself (`httpx.Gzip`), whatever proxy is in front; event streams, media, images and ranges are left alone.

### iOS (Capacitor)

`web/capacitor.config.ts` (placeholder app id `com.example.mediahub`, `webDir: dist`) is ready for `npx cap add ios`; the native project is not in this repo. In the app (`src/native.ts`, `isNative`) the login screen also asks for the server address, stored in `localStorage` (`mh_server`); every `/v1` call goes to that origin with `Authorization: Bearer` (an account sign-in asks for a session token, `bearer: true`, instead of the cookie). Every URL is built by `apiUrl()`; images, video and subtitles go through `mediaUrl()`, which adds `?token=` when the device keeps a token (an `<img>` or `<video>` cannot send a header). The server answers CORS for any origin, as the Node server did (`cmd/mediahub` middleware: `access-control-allow-origin: *`, OPTIONS → 204), never with credentials: a foreign page cannot send the session cookie (SameSite=Strict, and cookie-authenticated changes must come from the same origin), so this covers `capacitor://localhost` and the app's web preview without exposing anything. Direct play redirects to the CDN, so the `<video>` element has no `crossorigin` attribute.

## Routes (Go)

| Route | Auth | What |
|---|---|---|
| `GET /`, `GET /web/`, `GET /web/...` | none | `index.html` and the built assets |
| `GET/HEAD /emby/Videos/...`, `DELETE /emby/Videos/ActiveEncodings` | any session (cookie, bearer or `?token=` on GET/HEAD) or APP_TOKEN; every other `/emby` path is 404 | Reverse proxy to `EMBY_PLAY_URL` for playback only. HLS playlists get the request's token (bearer or `?token=`; none for a cookie session) added to their relative segment and playlist links. Before forwarding it strips the token, cookies and any `api_key` and adds `X-Emby-Token` server-side: the session user's own Emby token, or the admin key for APP_TOKEN. Redirects (playback 302 to the CDN) go to the browser and are not followed. The key and the user's token are scrubbed from text bodies (m3u8, JSON) and from `Location`. |
| `GET /v1/embyadmin/info` | admin | `/System/Info` and whether the server is signed in as the app's Emby user |
| `GET /v1/embyadmin/sessions` | 〃 | `/Sessions` with something playing (item, position, transcode reasons) |
| `GET /v1/embyadmin/libraries` | 〃 | `/Library/VirtualFolders` with movie, series and episode counts and scan progress |
| `POST /v1/embyadmin/libraries/scan {id?}` | 〃 | Without an id: `/Library/Refresh`. With an id: `/Items/{id}/Refresh` |
| `POST /v1/embyadmin/items/{id}/refresh {mode, images}` | 〃 | `scan` → Default; `missing` → FullRefresh; `replace` → FullRefresh + ReplaceAllMetadata. `images` sets ReplaceAllImages |
| `GET /v1/embyadmin/items/{id}/identify` | 〃 | The item and its `/Items/{id}/ExternalIdInfos` |
| `POST /v1/embyadmin/items/{id}/identify/search {name, year, providers}` | 〃 | `POST /Items/RemoteSearch/{Movie\|Series…}` |
| `POST /v1/embyadmin/items/{id}/identify/apply {result, replaceImages}` | 〃 | `POST /Items/RemoteSearch/Apply/{id}` |
| `GET /v1/embyadmin/users` | 〃 | `/Users` (admin, disabled, folder access) |
| `POST /v1/embyadmin/users {username, password}` | 〃 | New Emby user (`internal/auth`, as registration without an invite) |
| `DELETE /v1/embyadmin/users/{id}` | 〃 | Deletes the Emby user (with its watch history), then this server's sessions and settings of it. Not yourself, not the server's `EMBY_USER`, not the last administrator |
| `POST /v1/embyadmin/users/{id}/password {password}` | 〃 | Resets the password (Emby `ResetPassword`, then the new one); the user's other sessions end and their Emby tokens are revoked |
| `POST /v1/embyadmin/users/{id}/disabled {disabled}` | 〃 | Sets `Policy.IsDisabled`; disabling ends the user's sessions. Same limits as delete |
| `GET/POST /v1/embyadmin/users/{id}/libraries {all, folders}` | 〃 | Reads the whole `/Users/{id}` Policy, sets EnableAllFolders and EnabledFolders (using the id form the policy already uses) and posts the whole policy back |
| `GET /v1/embyadmin/tasks`, `POST …/tasks/{id}/run`, `POST …/tasks/{id}/stop` | 〃 | `/ScheduledTasks?IsHidden=false`; run and stop through `/ScheduledTasks/Running/{id}` |
| `GET /v1/embyadmin/activity?start&limit` | 〃 | `/System/ActivityLog/Entries` |
| `GET /v1/embyadmin/play/{id}` | any session | the item and the signed-in user's resume position (APP_TOKEN: the app user's), answered at once |
| `GET /v1/embyadmin/play/{id}/sources` | any session | PlaybackInfo as the signed-in user, with their Emby token (APP_TOKEN: the app's Emby user). The first call on a strm Emby has never analyzed takes about 5 s while Emby probes the file, so the player does not wait for it |
| `GET /v1/embyadmin/stream/{id}/link` | any session | The 115 CDN link for direct play; the item is read as the signed-in user, so a library they may not see answers 404 |
| `POST /v1/embyadmin/playing {event, itemId, mediaSourceId, positionTicks, paused, playSession}` | any session | Start, progress and stop through `/Users/{uid}/PlayingItems/{id}` as the signed-in user with their token. Skipped (`skipped:true`) for APP_TOKEN when the server has no Emby user session |

| `GET /v1/remux/open/{id}?source&audio&t` | any session | Starts an audio-only conversion (below) at `t` and answers `{url, start, ms}` once the first bytes exist; `start` is the film time the stream begins at |
| `GET /v1/remux/play/{sid}` | any session (cookie, or `?token=`) | That conversion's output, a progressive fragmented MP4; one viewer, gone after it ends or 30 s unclaimed |
| `GET /v1/remux/sub/{id}?source&index&t` | any session (cookie, or `?token=`) | An embedded text subtitle track (Emby stream `index`) as ASS text, read from `t` (below): the header, every event read so far, then new events as they are read; the response ends when the whole track is in (`; error: …` as the last line when reading failed). 404 for an external or unknown track, 415 for an image track |
| `POST /v1/remux/sub/{id}/at?source&index&t` | any session | The player is at `t` (a seek): reading moves there unless that part is read already or the reader is about to reach it. `{ok:false}` when the track is not being read |
| `GET /v1/remux/sub/{id}/font/{n}?source` | any session (cookie, or `?token=`) | The file's `n`-th attachment (a font), saved on the first read of the file; 404 until then |

Ids are checked against `^\w+$`. Errors use `httpx.Errf` with Chinese messages.

### Audio-only conversion (remux)

The player says when it converts: a quiet 音频转换 (or 转码 for Emby's HLS) tag at the right of the top bar; hovering or
focusing it shows why (the codec the browser lacks, or the chosen track), how (picture copied, sound to AAC stereo) and
the state (preparing, or playing with N seconds buffered, and how long this stretch took to start). If the converted
stream breaks off (a server restart, a dropped connection: MediaError 2), the player opens it again where it stopped
with a toast, at most once a minute; a second break within the minute shows the error card.

**Badly interleaved files** (`split=1`). Some MP4s are muxed so that the audio for a moment sits far from its video in
the file (one seen: the same at 0 s, the audio 175 MB behind the video at 14:30, the gap growing). A browser reads in
file order, so to play one second it downloads minutes ahead: it crawls a second at a time with a spinner while data
keeps arriving, so neither the waiting state nor the 12 s watchdog fires. Emby does no better (its transcode of that
file ran at 0.013× from one reader jumping between the two places, every jump a new 115 connection), and our one-lane
remux produced nothing for the same reason. The player spots it in direct play (over 10 s of play under 5 s of
progress, almost nothing buffered at the position, data 30 s+ past it still growing), remembers the source in
`localStorage` (`mh.interleaved`) and plays it through `/v1/remux/open/{id}?split=1`: ffmpeg opens the file twice,
video from the first input (lane `play`) and audio from the second (lane `audio`), so each reads straight through its
own part of the file (about 190 Mbit/s here, the film needs 3.8). Both inputs seek to the same video keyframe, so they
stay in step (the copied audio packets are the source's from that keyframe). AAC is copied, other audio converted as
usual. A non-split remux that stalls 12 s switches to split too. The tag says 重新封装. Split uses both of 115's reads,
so embedded subtitles read at the same time are refused.

**Dolby Vision profile 5** (Emby `ExtendedVideoSubType` `DoviProfile5x`, typical of streaming WEB-DLs named `DV`
without `HDR10`) has no HDR10/SDR base layer; Chromium decodes it as plain HEVC and the picture is green and purple.
Emby's transcode on this server only scales (no Dolby Vision reshaping or tone mapping), and doing it ourselves
(ffmpeg libplacebo) needs a GPU the server lacks, so the player plays it and shows a 杜比视界 tag whose hover says
why the colours are off and that the iOS app shows them right. The selection policy scores such releases down
(`dv_only`, −30) so ingest prefers a DV+HDR10 or plain HDR10 release.

A file whose picture the browser plays but whose sound it can't (EAC3, DTS, TrueHD…), or with a non-default
audio track chosen, used to go to Emby's HLS transcode: Emby probed the file and its ffmpeg reached the 115
CDN directly from the server, 6–10 s before the first segment. Now the server runs ffmpeg itself (in the
image): video copied, the chosen audio track to AAC stereo, written as one progressive fragmented MP4.

- **Where the time went.** ffmpeg jumps around a file (header, the index at its end, the data), and each
  jump is a new CDN request of about 1 s. A loopback range proxy keeps each file's first 2 MB and last 4 MB in
  memory (fetched when the file is first opened, cached 30 min), so only the jump to the data goes to 115.
  CDN reads go through `PROXY_115` when set. Measured on 搏击俱乐部 (12.5 GB, HEVC + EAC3): first frame
  3.2 s from a click, a far seek 2.3–2.7 s on the server (5 s in the browser).
- **115 allows two open reads per file**, across links and User-Agents (a third gets 403; measured with three
  concurrent range reads of one file, through one link and through three). Each of our readers has a lane
  with at most one CDN read: `play` (this conversion) and `sub` (embedded subtitles, below), so with the
  browser's own direct-play read a file never has more than two. A new read in a lane cancels the lane's
  previous one and waits for it to close; a new stream of a file stops the older one (a seek); a 403 that
  stays means the file is open elsewhere (another tab, device, or Emby's own transcode), and the player says
  so.
- **Time.** Fragmented MP4 starts every track at 0, and a stream copy can only start at a keyframe, so
  `-noaccurate_seek` starts the audio at that same keyframe, ffmpeg's `-debug_ts` gives its time, and the
  player adds it (`base`) to the element's clock for the bar, progress reports, subtitles (cue times shifted,
  JASSUB `timeOffset`) and seeks. A seek outside what has arrived opens a new stream. The duration comes from
  Emby, since the stream knows only what has arrived.
- Up to 3 conversions at once; each costs one audio encode (the video is copied).

### Embedded subtitles (`subs.go`)

A subtitle track inside an MKV is spread through the whole file next to the picture, so reading it means
reading the file. Emby's `Subtitles/{i}/Stream.*` reads it from start to end before answering: minutes for a
film on 115 with nothing on screen (the player said "首次需要 30–60 秒"), and with the browser already reading
the file, Emby's second extraction of it got `403 Forbidden` from 115 (Emby's ffmpeg log: track 3
still reading after 58 s when the page closed, track 4 refused at once). The iOS player never asks: its
demuxer reads the subtitle packets from the same stream it plays.

Here the server's ffmpeg reads the track (`-map 0:s:N -c:s copy -f ass -copyts`, non-ASS text tracks
converted to ASS) through the remux range proxy in the `sub` lane, **starting 10 s before where the player
is**, and the events go to the player as they are read. After the end of the file it reads from the start
up to where it began, so the whole track arrives while the film plays. A seek to a part not read yet moves
the reader there (`POST …/at`); a part read already, or one the reader will reach within 2 minutes of film,
does not. Reading stops when the last viewer of the track leaves (what was read stays in memory 30 minutes),
and a reader of another track of the same file that nobody watches is stopped, so the lane has one reader.
The first read of a file also saves its attachments (fonts, named by position, not by their own file
names) for the ASS renderer. A complete track is written to `CACHE_DIR/subs/{item}_{source}_{index}.ass`
and later answered from there at once; files unused for 30 days are removed. A failed read ends the stream
with its reason (`; error: …`, shown as 未能读取字幕：…); choosing the track again starts over. Measured on
the deployment host (名侦探柯南：高速公路的堕天使, 6.5 GB MKV, two ASS tracks, 18 font subsets 3.3 MB): first events 7–9 s after
choosing a track on a file the server had not opened (OpenList link, head and index, fonts); a seek to a part
not read yet, 5.3 s to the first event there; the whole 6.5 GB file read in 4.6 minutes (about 24× playback), a 265 MB episode in 15 s.

## Accounts (`internal/auth`)

People sign in with their **Emby accounts**; there is no user database of our own. Who administers *this site* is separate from Emby's own flag: `ADMIN_USERS` (comma-separated Emby user IDs) lists them; when it is empty, Emby's administrators (`Policy.IsAdministrator`) are the admins (`config.IsAdmin`).

- **Sign-in** `POST /v1/auth/login {username, password, bearer?}` → Emby `POST /Users/AuthenticateByName` with a DeviceId of its own per session (so logging out one browser leaves the others signed in). The server stores a session — Emby user id, name, admin flag and that user's Emby access token — in the store (`sessions`, keyed by the SHA-256 of the session token, so restarts keep everyone signed in and the database holds no usable session token). The browser gets an opaque `mhs_…` token in the `mh_session` cookie (HttpOnly, Secure unless `COOKIE_INSECURE=1`, SameSite=Strict, `SESSION_DAYS`); with `bearer:true` (the iOS shell) the token is in the answer instead and goes in `Authorization: Bearer`. A session unused for `SESSION_DAYS` ends.
- **Every request** with a session re-reads its Emby user at most every 5 minutes with the user's own token: a revoked token, a deleted or disabled user ends the session; admin rights follow Emby.
- **Logout** `POST /v1/auth/logout` deletes the session, revokes its Emby token (`/Sessions/Logout`) and clears the cookie. `GET /v1/auth/me` says who is signed in (`kind: emby|app`, `admin`, `adult`). `PUT /v1/auth/prefs {adult}` keeps 成人内容 per Emby user on the server (`userprefs`).
- **Registration** `POST /v1/auth/register {code, username, password, bearer?}` needs an invite code: `POST /Users/New`, set the password, then the policy of `EMBY_USER_TEMPLATE` (never administrator, never disabled) or, without a template, Emby's default with every library except AV / 里番 and no deleting; then it signs the new user in. A failed step deletes the half-made user. Names: 2–32 letters, digits, CJK and `_ - . @`; passwords 6–128 characters. Taken names answer 用户名已被使用.
- **Invites** (`invites`): `GET /v1/invites`, `POST /v1/invites {uses 1–100, days 0–365 (0 = never), note}`, `POST /v1/invites/{id}/revoke`, `DELETE /v1/invites/{id}`. Codes are `XXXXX-XXXXX` without look-alike characters; case and dashes do not matter when typed. A code is checked against every invite in constant time; registrations run one at a time so a code is never used more often than allowed; each use records the Emby user and time.
- **Limits**: 20 sign-ins per IP and 8 per user name in 10 minutes (a success clears the name's count); 10 registrations per IP an hour. The IP is the connection's unless `TRUST_PROXY=1` (then `X-Real-IP` / `X-Forwarded-For`).
- **CSRF**: the cookie is SameSite=Strict, CORS never allows credentials, and a cookie-authenticated POST/PUT/DELETE (and a cookie sign-in) must come from this origin (`Origin` / `Sec-Fetch-Site`), otherwise 403 请求来源不对.
- **Logs** name the user and the action, never a password or token.

**Who may call what.** `APP_TOKEN` (Bearer) is an admin credential for scripts, the iOS app and the owner: everything under `/v1` as before, acting as the server's app Emby user (`EMBY_USER`). An Emby administrator's session has the same reach, acting as themselves. Any other session gets playback and browsing only (`auth.UserAllowed`): `/v1/session`, `/v1/auth/*`, `/v1/emby/{home,views,latest,played,items,filters}`, `/v1/emby/item/{id}` and its `/state`, `/v1/embyadmin/play/*`, `/stream/{id}/link`, `/playing`, `/v1/remux/*` (open, play, sub, sub/at, sub/font), `/v1/img/*`, `/v1/media|tmdb|discover/*`, `/v1/reviews`, and `/emby/Videos/...`. Everything else (ingest, tasks, downloaders, health and system status, settings and config, Emby 管理, invites, users) answers 403 需要管理员权限.

**Per-user data.** Resume positions, played state and favourites, the home rows 继续观看 / 接着追剧, 观看记录, library views and items (`UserId` set, so Emby applies the user's library access), the player's position and progress reports, and the `/emby` proxy all use the signed-in user's Emby identity and token (`emby.Identity` in the request context; `Client.UID`, `UserGet`, `UserSend`, `UserItems`, `UserViews`). Shared caches (library lookups, images) keep using the admin key. For a session, `adult=1` counts only when that user's own 成人内容 setting is on.

## Auth in the browser

The login page takes an Emby user name and password, or with 使用邀请码注册 an invite code, user name, password and confirmation; 使用访问令牌 switches to the APP_TOKEN. A browser signed in with an account keeps nothing readable by scripts (the session is the HttpOnly cookie; fetches use `credentials: 'same-origin'`). The access token, when used, is stored in `localStorage` (an old `mh_token` cookie is expired on start) and sent as `Authorization: Bearer` on every `/v1` fetch, including the SSE search stream (read with `fetch`, not `EventSource`). `?token=` is accepted only on GET/HEAD of `/v1/img/...`, `/v1/subs/file`, `/v1/remux/play/...`, `/v1/remux/sub/...` and `/emby/Videos/...`, the URLs an `<img>`, `<video>` or `<track>` loads. A 401 signs out and shows the login form again. The Emby key, Emby tokens and the session token never appear in the HTML or JS. The header's account menu shows who is signed in with 设置 and 退出登录; pages and buttons for administrators (订阅, 入库, 下载器, 仪表盘, Emby 管理, 健康检查, 刷新元数据 / 识别 / 删除, 订阅 / 搜索资源 / 自动入库) are hidden for other accounts and their routes redirect to 首页.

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

**Loading without jumps.** Every list shows a placeholder with the size of what replaces it: `<PosterCard skeleton>` has the same artwork, title and subtitle boxes as a real card, detail pages render the hero frame with the placeholders inside the real heading, tag row, button row and overview (`.skel-t`, so they take those elements' line heights), the home page's placeholder is its usual layout (a wide 继续观看 row, the library links, a poster row), slide rows' placeholder titles are real `h2` line boxes, and dashboard cards reserve their usual height (`Widget` `minH`). The scrollbar's space is always reserved (`scrollbar-gutter: stable`). Measured with the Layout Instability API, with every request slowed by 1.5 s: cumulative layout shift is 0 on every page at 1440×900 and 375×812, except about 0.003 on the dashboard.

**Data and going back.** Every GET a page shows goes through `useGet` (`composables/load.ts`): the last answer of each URL is kept for the page's life (cleared on sign-out), so anything shown once shows again at once — a page opened again, a tab or filter switched back — and is refreshed quietly; a skeleton appears only the first time. The browsing pages (`nav.ts` `KEEP`: 首页, 媒体库, 条目, 发现, 榜单, 探索, 搜索, 观看记录, 作品, 人物; at most 10) are kept alive by App.vue, so going back shows them exactly as they were left: no request, the same banner slide, each row's horizontal scroll (SlideRow) and the page scroll (`scrollBehavior` waits for the old page to fade out first). The shell stays mounted (hidden) while the player is open, so back from the player is the same. A kept page that comes back after more than a minute reloads its data in place; one that watches the route uses `pageKey`, so it never loads another page's query while hidden. Measured (home scrolled, a row scrolled, third banner slide, open a film, back): before, skeleton at 0.7 s, content at 1.75 s, 2 API calls and 35 image requests, scroll and slide lost; after, content in 0.16–0.2 s (the fade), 0 requests, everything as left.

**Motion.** Routes fade out in 120 ms and settle in over 260 ms (`.route-*` in `style.css`). Images fade in when loaded, the home spotlight crossfades its backdrops and advances every 8 s (paused on hover), dialogs rise in, and the mobile menu slides in from the right. All durations are tokens, and `prefers-reduced-motion` turns them off.

**Navigation.** On PC the header shows 首页 / 媒体库 / 发现 / 订阅 and a 更多 menu that opens on hover (a click still toggles it). 更多 holds only the pages people open often: 观看记录, 资源搜索, 入库任务 and 管理 for admins; 观看记录, 分类探索 and 设置 for members (admins reach 设置 from the account menu). Below 900 px the four are a bottom tab bar and the same list is a menu sheet behind the menu button at the top right (`NavDrawer`); both come from one list in `App.vue`.

**管理** (`#/admin/{overview,libraries,downloads,users,health,log}`, `views/Admin.vue`) is every administrative page in one place, as tabs: 概览 (the dashboard, `Dashboard.vue`), 媒体库 (Emby libraries and its scheduled tasks), 下载器 (`Downloads.vue`), 用户 (accounts, then invite codes), 健康检查 (`Health.vue`), 日志 (Emby activity). The embedded pages keep their actions, which sit at the right end of the tab row; switching tabs keeps the page mounted, so only the content below the tabs changes. The old addresses `#/dashboard`, `#/downloads`, `#/health`, `#/admin/invites` and `#/admin/tasks` redirect to their tab.

**Player.** `#/play/{id}` (`views/Player.vue` + `player/`) has its own controls in a Netflix layout drawn with the project tokens: title on top; a full-width progress bar (hover time, remaining time) and one control row at the bottom (play, ±10 s, volume, next episode, 选集, 音频和字幕, speed, 画面/版本/播放方式, PiP, fullscreen). The four panels behave and look alike: a mouse opens one by resting on its button and closes it by leaving (touch toggles), each grows out of its button, the heading stays while the list under it scrolls, and a panel never runs past the space above the controls. 选集 lists the series' episodes by season with thumbnails, marks the one playing, and warms the link of the one the pointer rests on. Everything fades after 3 s of stillness while playing. A saved position resumes at once, with 从 mm:ss 继续播放 · 从头播放 as a quiet line above the bar for 8 s. Touch: tap shows the controls, double tap on a side seeks ±10 s, holding plays at 2×. Keys: space/K, ←/→, ↑/↓, F, M, [ ], Z / X (subtitles 0.1 s earlier / later; with Shift 0.5 s).

How it plays, and why (measured against a 115 strm library):

- **Direct play first** (`player/plan.ts`). The `<video>` element asks `/emby/Videos/{id}/stream`; the proxy forwards it to `EMBY_PLAY_URL`, the go-emby2openlist gateway answers 307 to the 115 CDN, and the browser then reads the CDN itself with Range requests (no server in the byte path; the CDN link is bound to the browser's User-Agent, which the proxy forwards). Chromium-based browsers play MKV with H.264/HEVC natively. The CDN sends no CORS headers, so JS demuxers (libmedia, mpegts.js) cannot read it; that is why the player stays on the native element.
- **115 links**: the player resolves the CDN link once (`GET /v1/embyadmin/stream/{id}/link`) and plays from it. The server takes the strm URL from the item (`/Items?Fields=MediaSources`, milliseconds, no probe) and asks OpenList directly through `OPENLIST_URL` with the browser's User-Agent, stopping at its redirect: 0.3–0.9 s, or about 3 s for a folder OpenList hasn't listed in 30 minutes (its 115 driver takes 2 requests a second). The Emby gateway is not used for this: it would only add a hop (with its internal redirect on, it also downloaded from the CDN before answering, 1–4 s from this host). The detail page fetches the link of what 播放 opens (and of an episode the pointer rests on) ahead of the click (`player/warm.ts`), so a first play from there starts about 1.5 s after the click. When the browser refuses to start with sound (a `/play` link opened directly, no click yet), playback starts muted with 开启声音 above the bar; a seek while paused plays from there. 115 allows two connections per file (`c=2`; a third Range request gets 403), and Chrome's loader stays within that on its own: measured on MKV, start 1.7 s, a seek 0.5–0.7 s, one open connection at a time. Every `currentTime` write within 250 ms collapses into one (`player/seek.ts`), and the progress bar holds the target until the element reports it. If no data arrives for 12 s the player says so and offers 重新连接.
- **MP4 is weaker than MKV in Chromium**: on an MP4 whose audio chunks hold 1–2 samples, Chromium reads audio after a seek from the wrong place (sample index used as chunk index, 1.4× too far), so it alternates two far-apart readers, each request carrying 32–128 KB, and playback keeps waiting. MKV is unaffected. Not possible in a browser, tried: a service worker cannot limit connections (fetch with an init drops Range; `web/public/web/sw.js` is a retired worker that unregisters itself), JS demuxers cannot read the CDN (no CORS), reopening the source on far seeks costs more requests and hit 403, and relaying bytes through the server is too slow for remote viewers.
- **HLS only when needed, as narrow as possible**: audio the browser cannot decode (AC3, EAC3, DTS, TrueHD) or a non-default audio track → Emby copies the video and transcodes only the audio (fMP4 segments, hls.js); undecodable video or an image subtitle (PGS/DVD) → full H.264 transcode with the subtitle burned in. Emby's ffmpeg reads the file from 115, so the first segment takes 15–35 s.
- **Subtitles** are drawn by the player, not the browser: text cues in an overlay that lifts above the controls; ASS/SSA with their styling through JASSUB (libass WASM, lazy, 2 MB) with the MKV's embedded fonts and a system CJK font via the Local Font Access API (asked on the first ASS pick; without it, plain text cues). External tracks come from Emby (`Stream.vtt` / `Stream.ass`, files beside the video). Embedded tracks come from the server (`player/embedded.ts`, `/v1/remux/sub`, see Embedded subtitles above): the renderer starts with the ASS header and takes events as they stream in (JASSUB `processData`, or `VTTCue`s on the element's own text track), and `seekTo` reports seeks. Only external tracks are picked automatically: an embedded track has the server read the whole file from 115.
- **在线字幕** (`components/player/OnlineSubs.vue`): 字幕 → 在线字幕 slides a second view into the 音频和字幕 panel (same anatomy: heading, a search row, a scrolling list, a fixed footer). It searches `/v1/subs/search?embyId=` at once — the server adds the item's names (series or film, original title), season / episode, runtime, first-air year and whether it is anime — and the row above the list can change the title, season and episode and search again (`q`, `season`, `episode`). Results are best first with source (迅雷 / 射手网 / sub_share), language, format and 集数匹配 / 时长匹配; a 射手网 pack opens into its files (`/v1/subs/files`). A source that failed is named in the footer. Answers are kept for the page's life unless a source failed. A pick loads `/v1/subs/file?path=<source>`: ASS / SSA through JASSUB (no embedded fonts, the system CJK font), everything else (and ASS without font access) converted to WebVTT in the browser (`player/subText.ts`) for the cue renderer. The server side is `internal/subsearch` (迅雷 needs no key; 射手网 needs `ASSRT_TOKEN`; sub_share is read from GitHub's API, 60 anonymous calls an hour, cached for a day).
- **字幕时间偏移** (`player/subOffset.ts`, `components/player/SubTiming.vue`): −0.5 / −0.1 / +0.1 / +0.5 s under 字幕 with the current value (字幕提前 1.5 秒 / 字幕延后 0.5 秒) and 重置; Z / X and Shift+Z / Shift+X do the same and show the value on the video. It applies live: text cues are moved on the hidden track (each cue keeps its own time), JASSUB gets it as `timeOffset` and redraws when paused. Remembered per item in `localStorage` (`mh_sub_offset_<itemId>`).
- No silent retries: a failed direct play (for example an expired CDN link after a long pause) shows 重试 / 改用 Emby 转码.

## Opening the iOS app (`web/src/appLink.ts`, `components/AppPlay.vue`)

On iPhone and iPad browsers, films, episodes, library cards and the player carry a button with the 影库 mark that opens `mediahub://player?id=<Emby id>` (with `at=` seconds from the web player) or `mediahub://emby/<id>` for a series: these are the app's own routes (`app/src/app`). A page cannot tell whether the app is installed, so it is a setting of the browser (设置 → 影库 App): on for administrators, off for others.

## 媒体库: sorting and filtering

One row at the top: search, sort (field + a 升序 / 降序 toggle) and 筛选. Both menus are reka **Popovers (non-modal)**: a modal Select locks the body's scroll, which hid the scrollbar and added `padding-right`, so the grid narrowed and right-aligned controls moved by the scrollbar's width (measured at 1280 px: the 4th card moved 5 px, cards shrank 1.7 px, the search box moved 10 px). Now nothing moves (0 px on every rect). The filter count sits on the button's corner, so it never changes the button's width. Active filters show as removable chips under the library tiles with 清除全部. Every choice is in the URL query (reload, back and forward keep it); a change keeps the old grid, dimmed, with a thin running line above it, until the new page arrives.

What Emby 4.10 does, checked against the live server (`/Items` as the user, `IncludeItemTypes=Movie,Series`, `Recursive`):

| UI | Query | Emby |
|---|---|---|
| 排序 添加时间 / 最近更新 / 名称 / 年份 / 评分 / 时长 / 最近播放 | `sort=added\|updated\|name\|year\|rating\|runtime\|played`, `order=asc\|desc` (default: name ascending, the rest descending) | `SortBy` DateCreated / DateLastContentAdded / SortName / ProductionYear,PremiereDate / CommunityRating / Runtime / DatePlayed, then SortName; `SortOrder` |
| 类型 | `genre=` (repeated; any of them) | `Genres=a\|b` |
| 年份 (decades and years) | `year=2019`, `year=1990s` (repeated) | `Years=1990,…,1999,2019` |
| 标签 (only when the library has any) | `tag=` (repeated) | `Tags=a\|b` |
| 评分 9 / 8 / 7 / 6 分以上 | `rating=8` | `MinCommunityRating` |
| 观看 未看 / 已看 | `played=0\|1` | `Filters=IsUnplayed\|IsPlayed` (a series counts as watched when every episode is) |
| 收藏 只看收藏 | `favorites=1` | `Filters=IsFavorite` |

The options come from `GET /v1/emby/filters?parent=&noAdult=` → `{genres, years (newest first), tags}`: Emby's `/Genres`, `/Years` and `/Tags` with `ParentId`, as the user, cached 5 minutes per user and library set. Without 成人内容 an adult library offers nothing and 全部 is the union of the other libraries. Left out on purpose: `Random` (each page would be a new shuffle), `CriticRating` / `MinCriticRating` (no data; the filter is ignored), `OfficialRatings` (country-prefixed codes such as `SG-M18`, `TW-6+`), `Studios` (150+ per library), and `Is4K` / `IsHD` / `HasSubtitles` / `VideoTypes`: they work, but Emby has media info for only 13 of 76 movies (strm files are probed on first play), so they would hide most of the library.

## Pages (`web/src/views/*.vue`, hash router in `web/src/router.ts`)

| Page | Hash | Calls |
|---|---|---|
| 首页 | `#/home` | `/v1/emby/home` (resume, next up, the newest items of each library; each row fails on its own), `/v1/discover/trending` |
| 观看记录 | `#/watch` | `/v1/emby/played?kind=recent\|resume\|played` |
| 人物 | `#/person/{id}` | `/v1/tmdb/person/{id}` |
| 管理 · 概览 | `#/admin` | `/v1/emby/played?kind=resume`, `/v1/emby/latest`, `/v1/stats`, `/v1/overview` + `/v1/pipeline`, `/v1/embyadmin/sessions`, `/v1/health` (each card loads and fails on its own; tasks and sessions refresh every 30 s) |
| 媒体库 | `#/library[/{viewId}]?q&sort&order&genre&year&tag&rating&played&favorites&start`, `#/item/{id}` | `/v1/emby/views` (`adult` views hidden unless enabled), `/v1/emby/items` (paged 48; query as in the section above), `/v1/emby/filters?parent=` (what the 筛选 panel offers), `/v1/emby/item/{id}`. The buttons 刷新元数据 / 识别 use `/v1/embyadmin/items/...`. 删除 calls `/v1/emby/item/{id}/delete` as a dry run, shows the plan, asks for confirmation, then deletes. Below the item: 演职员 (TMDb's when the work has a TMDb id, linking to 人物; else Emby's), a credits line (导演 · 编剧 · 出品), 媒体库里的相似作品 (`/v1/emby/item/{id}/related`: Emby people, studios and `/Items/{id}/Similar`, as the signed-in user, adult left out unless enabled), and TMDb's 合集 and 相关推荐 (`/v1/media/{type}/{tmdb}` and `/related`) |
| 播放 | `#/play/{id}` | `/v1/embyadmin/play/{id}` and `/stream/{id}/link` start direct play straight away; `/play/{id}/sources` is asked once the link is in (Emby's probe goes through the same OpenList) and only switches route (or fills audio and subtitle lists) when the streams need it; otherwise `/emby/Videos/{id}/stream?static=true&MediaSourceId=` or `/emby/Videos/{id}/master.m3u8` (see Player above). Subtitles `/emby/Videos/{id}/{msid}/Subtitles/{i}/Stream.{vtt,ass}` (external), `/v1/remux/sub/{id}` and its `/at`, `/font/{n}` (embedded), online subtitles `/v1/subs/search`, `/v1/subs/files`, `/v1/subs/file?path=<source>`, progress `/v1/embyadmin/playing`, next episode through `/v1/emby/item/{seriesId}` |
| 探索 | `#/explore?type&genre&network&sort` | `/v1/tmdb/discover` (infinite scroll) |
| 推荐 | `#/discover`, `#/discover/{id}` | `/v1/discover`, `/v1/discover/{id}?page=`. Douban items without a TMDb id resolve through `/v1/media/resolve` |
| 作品页 | `#/media/{type}/{id}` | `/v1/media/{type}/{id}`, `/…/related`. 订阅 → `POST /v1/subscriptions`. 自动入库 → `POST /v1/ingest/auto`, polled through `/v1/ingest/auto/{job}` |
| 搜索 | `#/search?q=` | `/v1/media/search`. The top bar has the same search in a popover (`/` focuses it) |
| 资源搜索 | `#/resources?tmdbid&type&season&title` (smart) or `?kw=&src=` (raw) | SSE `/v1/search/stream`, `POST /v1/search/stream/more`, `/v1/sources`. A row opens a dialog that calls `POST /v1/ingest` with `dryRun:true` first, then the real submit |
| 订阅 | `#/subscribe?type&id=` (`#/subscribe/{id}` redirects) | `/v1/subscriptions`, `/v1/subscriptions/{id}`, `POST …/{id}/search`, `DELETE …/{id}`; the strip under the tabs shows `/v1/subscriptions/status` (last RSS check, last auto-subscribe run and what it skipped) with 检查 RSS (`POST …/rss/run`) and 运行自动订阅 (`POST …/auto/run`, only when `AUTO_SUBSCRIBE` is set) |
| 入库任务 | `#/tasks?f=&hash=` | `/v1/pipeline` (every 5 s while visible), `…/{hash}/events`, `/files`, `/candidates`, `/reselect`, `/retry {mode}`, `/cancel`, `/delete {files}`, `POST /v1/pipeline/run`; 黑名单 tab: `/v1/blacklist`, `POST /v1/blacklist/remove` |
| 管理 · 下载器 | `#/admin/downloads` | `/v1/offline` (15 s), `POST /v1/offline/delete`; `/v1/qb?filter=` (5 s), `POST /v1/qb/action`; `/v1/openlist` (10 s) |
| 管理 · 媒体库 / 用户 / 日志 | `#/admin/{libraries,users,log}` | `/v1/embyadmin/*` (tasks poll every 2 s while one is running). 用户 (`components/UserAdmin.vue`): 新建用户, 可见媒体库, 重设密码, 禁用 / 启用, 删除 (one action: deletes the Emby account and its watch history, signs it out everywhere; asks first). 邀请码 (`components/InviteAdmin.vue`): 新建 with uses, days and a note (copied on creation), 复制, 撤销, 删除, and who registered with each |
| 管理 · 健康检查 | `#/admin/health` | `/v1/system/status` (shown if the server has it), `/v1/health`, `POST /v1/health/run`, `POST /v1/health/fix` |
| 设定 | `#/settings` | 账号 (who is signed in, 退出登录) or, with the access token, 更换访问令牌 (and server address in the app), theme (dark by default), adult content (`PUT /v1/auth/prefs` for accounts, this device for the token); for admins `POST /v1/cache/clear`, `/v1/config` (read-only), `/v1/system/status` |
| 登录 | (no hash: shown while signed out) | `POST /v1/auth/login`, `POST /v1/auth/register`, then `/v1/auth/me` and `/v1/session` |

Anyone holding APP_TOKEN gets the Emby admin key's rights through `/v1/embyadmin` (and playback through `/emby/Videos`). Treat the token like an Emby admin password; give people accounts instead.
