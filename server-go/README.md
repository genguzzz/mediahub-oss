# server-go — 影库后端（Go 版，不依赖 MoviePilot）

一个进程替换 `server/`（Node）+ MoviePilot + 插件 `plugin/prowlarr115/`：App 的 `/v1/*`、`/admin/*`、`/updates/*` 路径和返回结构不变，App 不用改；另外内置一个 Web 界面（Emby 网页端 + Emby 管理 + 发现 / 订阅 / 资源搜索 / 入库任务 / 健康检查）。

```
iPhone 影库 / 浏览器 ──HTTPS──▶ mediahub (Go, :8793)
   ├─ TMDb API（搜索、详情、季、人物、发现、推荐）  ←  原来经 MoviePilot
   ├─ Prowlarr API + 直连源 Nyaa / AnimeTosho / Mikan / 动漫花园 / sukebei   ←  原来插件 + MP 搜索
   ├─ 选片策略 policy（插件 policy.py 原样移植）
   ├─ 入库流水线：115 离线（网页接口）→ 卡住转 NAS 缓冲（qBittorrent）→ OpenList 写 strm → Emby 刷新 → 推送确认
   ├─ 订阅：自己存，定时按订阅搜索 → 选片 → 入库（原来 MP 订阅 + 插件）
   ├─ Emby：管理 API（API key）+ 以 App 账号登录的 websocket（LibraryChanged 推送确认刮削）
   ├─ 在线源目录 catalog（JavDB / Jable / hanime / Hanime1，FlareSolverr、SOURCE_PROXY 出口）
   └─ Web 界面 / 和 /emby/*（反代到网关：播放 → go-emby2openlist → 302 115 直链）
```

## 模块

| 包 | 内容 | 对应旧代码 |
|---|---|---|
| `cmd/mediahub` | 入口、中间件（令牌、CORS、request id、x-cache-epoch） | `server.ts` 头部 |
| `internal/httpx` | JSON handler、错误（status + 中文信息 + code）、出站 HTTP | — |
| `internal/config` | 全部配置来自环境变量（`.env.example`） | `config.ts` + 插件配置 |
| `internal/cache` | 内存 memo、缓存 epoch、远程配置 | `cacheControl.ts`、`appConfig.ts` |
| `internal/store` | SQLite（纯 Go 驱动）：按集合存 JSON 文档 + 每个任务的事件日志 | 插件 `get_data/save_data` |
| `internal/emby` | Emby 管理 API、推送监听 | `embyEvents.ts`、`clients.Emby` |
| `internal/tmdb` | TMDb v3 客户端，输出 MP 风格的 media 结构 | MP `/media/*`、插件 `tmdb.py` |
| `internal/clients` | OpenList、115、qBittorrent | `clients.py` |
| `internal/indexer` | Prowlarr 搜索 / 索引器管理、直连源、种子名解析 | `hub.py` 搜索、`sources.py`、MP 的标题识别 |
| `internal/policy` | 关键词、特征、打分、`pick` | `policy.py` |
| `internal/search` | 渐进搜索任务（SSE 推送、翻页、复用、取消） | `hub.py` 渐进搜索 |
| `internal/pipeline` | 任务、提交、115 跟踪、缓冲、strm、Emby 确认、黑名单、事件 | `pipeline.py`、`hub.py` 任务部分 |
| `internal/subscribe` | 订阅存储、每集状态、定时搜索 | MP 订阅 + `hub.subscription` |
| `internal/subsearch` | 在线字幕：迅雷（免密钥）、射手网（可选 `ASSRT_TOKEN`）、sub_share（直接读 GitHub，只收动画）；字幕按时间读成文本 | `subsearch.ts`、`assrt.ts`、`subtitles.ts`、插件 `subs.py` 的查找部分 |
| `internal/catalog` | 在线源目录与解析播放 | `server/src/catalog/*`、`egress.ts` |
| `internal/updates`、`internal/images` | Expo OTA、图片代理与缓存 | `updates.ts`、`images.ts` |
| `internal/web` | 内置 Web 界面、`/emby/*` 反代、Emby 管理接口 `/v1/embyadmin/*` | 新增 |
| `internal/server` | `/v1` 核心路由（概览、媒体、发现、搜索、入库、订阅、Emby、健康、统计、反馈、日志…） | `server.ts` |

## 数据

`$DATA_DIR/mediahub.db`（SQLite，WAL）：集合 `tasks`（以 info hash 为键，字段沿用插件任务结构）、`subs`、`blacklist`、`settings`；表 `events`（每个任务最近 60 条）。`$DATA_DIR` 下还有沿用 Node 版的文件：`stats/`、`events/`（埋点）、`logs/`、`feedback/`、`cache-control.json`、`app-config.json`，所以可以直接把旧的 DATA_DIR 挂进来。

## 分阶段

1. **本阶段**：App 主要 `/v1` 接口；TMDb 搜索/详情/发现（TMDb 榜单 + Bangumi 每日放送）；渐进资源搜索 + 选片打分；影视入库（115 离线 → strm → Emby 刷新 → 推送确认）、任务列表/事件/重试/取消/删除/黑名单/换资源；订阅（新增、删除、每集状态、定时搜索）；在线源目录；OTA；Web 界面（浏览、播放、Emby 管理、发现、搜索入库、订阅、任务、健康）；Dockerfile。
2. **下一阶段**：NAS 缓冲的逐个上传、合并季/绝对集号换算的全部细节、自动补字幕（sub_share）、豆瓣榜单、AV（MDC 收件箱）与里番（Bangumi 目录）入库步骤、字幕安装（`POST /v1/emby/item/{id}/subtitles/install`；在线字幕搜索 `/v1/subs/search|files|read` 已实现，见 `internal/subsearch`）、AI 助手（`/v1/ai/*`）、UGC（B 站 / YouTube）。这些接口在本阶段返回 501 和中文说明，App 里对应功能显示错误而不是崩溃。

## 运行

```bash
cd server-go
cp .env.example .env   # 填令牌和各服务地址
go run ./cmd/mediahub
docker build -t mediahub-go .
```

`deploy/compose.test.yml` 是一套自带 Emby + OpenList 的隔离测试栈（只绑 127.0.0.1）：`cd deploy && docker compose -p mhgo -f compose.test.yml --env-file test.env up -d --build`，`test.env` 至少要有 `APP_TOKEN`、`ADMIN_TOKEN`、`OPENLIST_PASS`、`EMBY_USER/EMBY_PASS`、`EMBY_API_KEY`。

接入整套部署（`deploy/compose/`）时，用这个镜像替换 `mediahub` 和 `moviepilot` 两个服务；OpenList、Emby、go-emby2openlist、网关、qBittorrent、FlareSolverr 照旧，服务名用默认的 `openlist`、`emby`、`qbittorrent`、`flaresolverr`。`EMBY_PLAY_URL` 指向 go-emby2openlist，网页端播放就走 302。

## 已验证 / 未验证

- 已验证（隔离测试栈：真实 Emby 4.10 + OpenList 4.2，本地存储模拟 115）：服务启动、令牌鉴权、Emby 事件连接；`/v1/emby/*`（库、最新、条目、媒体信息、扫描）、`/v1/drive/list`、`/v1/openlist`、`/v1/overview`、`/v1/stats`、`/v1/health`、`/v1/system/status`、`/v1/pipeline`、`/v1/blacklist`、`/v1/history`、`/v1/subscriptions`、`/v1/sources`、`/v1/catalog`、`/admin/config`、OTA manifest；关键词资源搜索（SSE，Nyaa / AnimeTosho / Mikan / 动漫花园）；TMDb（作品搜索、详情、发现、人物、智能搜索、订阅新建 / 详情 / 取消、入库计划试跑）。
- Web 界面（`web/`，Vue）：在桌面 1440×900 和手机 375×812 下逐页点过全部页面，控制台无报错；经 `/emby/Videos` 直接播放 strm；把每个请求人为延迟 1.5 秒，用浏览器的布局偏移接口测得各页累计偏移为 0（桌面仪表盘约 0.003）；`capacitor://localhost` 的预检通过。iOS 壳（Xcode 工程、IPA）还没有做。
- 未验证（测试环境没有对应账号）：115 离线提交与跟踪、qBittorrent 缓冲、Prowlarr 索引器、FlareSolverr 出口。这些路径有单元测试覆盖的部分（集数解析、步骤/状态、字幕解码），但没有对真服务跑过。
