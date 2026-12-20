---
name: mediahub-ops
description: Operate a running 影库 (mediahub) deployment — ingest tasks and their steps, 115 / NAS buffer state, swapping a release, health check, storage and library stats, Emby push status, user feedback, app logs, subscriptions, selection policy, 里番 re-identification. Use when asked to check why something did not ingest, why a download is stuck, what the 概览 shows, to handle feedback or health findings, or to inspect the backend/plugin. Triggers: 入库, 任务, 下载不动, 换资源, 刮削, 健康检查, 需要处理, 存储, 115 空间, 反馈, 日志, 订阅, 选片, 里番识别, mediahub, 影库, ops. Not for building or shipping the app (CLAUDE.md, Ship it) or for instance setup (docs/INSTANCE.md).
---

# mediahub-ops

Everything goes through `<skill_dir>/scripts/ops.sh`, which runs each call on `$DEPLOY_HOST` over ssh and reads tokens there (`APP_TOKEN_CMD`, `ADMIN_TOKEN_CMD`; `MP_API_KEY_CMD` only for the raw `hub` / `mp` calls to an old MoviePilot stack; set them in your instance's `instance.env`, see `instance.env.example`). Nothing secret is printed or copied to your machine. Responses are JSON. Every command talks to the Go server's `/v1` (`server-go/`); the task commands also work against the old Node server.

## Commands

```
ops.sh tasks [N]                  ingest tasks (影视/AV/里番) with six steps, stage, 115/qB progress
ops.sh task <hash>                event log + download detail (115 state or NAS buffer files)
ops.sh candidates <hash>          other releases for the same work/season/episodes, scored
ops.sh reselect <hash> <magnet> [true]   swap release (cancel + blacklist old); true = NAS buffer
ops.sh retry <hash> [strm|buffer|offline]  retry a task step
ops.sh task-meta <hash> '<json>'  change a task's ingest parameters (merged_season, ep_offset, season_starts, ep_max; null deletes), then `retry <hash>`
ops.sh cancel <hash>              cancel a task and delete what it downloaded on 115
ops.sh health [run]               last health findings / scan now (read-only)
ops.sh fix <key> <id>             act on one finding (hentai_ids → identify, unconfirmed → re-check)
ops.sh confirm                    re-check every task waiting for Emby confirmation
ops.sh stats [refresh]            storage + library stats (refresh obeys the 10-min minimum)
ops.sh emby-events                Emby push listener status (connected, events, forwarded)
ops.sh feedback                   user feedback reports with Emby snapshots
ops.sh feedback-done <id> [note]  mark a report handled (shown in the app)
ops.sh logs | events [YYYY-MM-DD] uploaded app logs / usage events
ops.sh ai-stream <chatId> [secs]  follow a running assistant turn's SSE events (tool calls, cast requests)
ops.sh log <id> [grep] [tail]     one uploaded app log (e.g. `log 752269c1 img`)
ops.sh srvlog [pattern] [since]   server log lines (journald JSON), e.g. `srvlog '"mod":"images"' '2 hours ago'`
ops.sh cache [clear | maxage <秒> | off]   app/server cache control: show; clear (new epoch: every app drops its cached lists, server caches emptied); cap list freshness
ops.sh config [set <key> <json> | unset <key>]   remote app config (docs/APP.md#remote-config), e.g. `config set aiOrb false`
ops.sh img <path>                 fetch one backend image: status, type, bytes, time
ops.sh subs | sub <id>            subscriptions + RSS / auto-subscribe status / one subscription's per-episode state
ops.sh blacklist                  releases the pipeline will not pick again
ops.sh policy [set '<json>' | reset]   selection policy (merge update; reset = back to POLICY / defaults)
ops.sh override ['<json>']        per-work ingest overrides; set {"tmdbid":N,"season":S,"merged_season":2,"ep_offset":40} or {"merge_into":"动漫/<folder>"}; only tmdbid+season deletes
ops.sh bangumi <hash> <id>        a 里番 task Bangumi did not recognise: use this Bangumi id and continue
ops.sh test                       system status (Emby/OpenList/115/qB/Prowlarr/TMDb/FlareSolverr/通知)
ops.sh v1|admin|hub|mp <METHOD> <path> [json]   raw call (backend /v1, /admin, plugin, MoviePilot)
```

## How to investigate

1. **A title did not ingest / is slow** → `tasks`, then `task <hash>`. The failing step and its log line say where: 搜索选片 (what was picked and why), 115 离线 (0% → `stalled`; size 0 = 115 cannot fetch metadata), 生成 strm (`no-video` = no episode recognised), 刮削 (waiting for Emby; check `emby-events` is connected).
2. **Download stuck** → `candidates <hash>`; `reselect` a better-seeded one, or `retry <hash> buffer`.
3. **概览 shows 需要处理** → `health`, act with `fix` or on the task; never add a periodic job to "auto-fix" a finding (CLAUDE.md, Design rules).
4. **Feedback** → `feedback`; the Emby snapshot (path, provider ids, images, streams) usually shows the cause; fix, then `feedback-done <id> "what was done"`.
5. **Subscription not progressing** → `sub <id>`: per-episode state, Bangumi vs TMDb episode counts.

6. **Images do not load** → upload the app log, then `log <id> img:`. `failed` (error, ms, full URL), `slow` (> 5 s) and `missing` (the card had no image URL, i.e. the source has no poster) are logged once per URL per session. TMDb / Bangumi / 豆瓣 / JavDB URLs are loaded by the phone directly; only `/v1/img/ext` (Jable, hanime) and Emby go through the backend, whose side is `srvlog '"img res"'` and `srvlog '"mod":"images"'`; `img <path>` fetches one through the backend.

## Logging

Server: one logger (`server/src/log.ts`, Fastify's, JSON to journald). Modules use `logger("<mod>")`, so every line has `mod`; request handlers use `req.log`, which carries `rid`. The app logs the same `rid` on every API call (`app/src/lib/log.ts`, tag per module, uploaded from Settings → 上传日志). The plugin uses MoviePilot's logger with the `【Prowlarr115】` prefix. Log where an error is swallowed, log slow upstream calls, never log tokens.

## Gotchas

- Emby push only reaches signed-in user sessions; the server listens with the app's Emby account. If `emby-events` shows `connected: false`, check `EMBY_*` in the server env.
- Scrape confirmation is push-driven; tasks finished before the listener existed need one `confirm`.
- Selection: 4K HEVC first, > 10 GB per hour penalised, hardsubs excluded. MP's rule group only orders by tags; the plugin filters MP's results with the same policy.
- Your instance's own hosts and paths are in `~/.config/mediahub/NOTES.md`, not here.
