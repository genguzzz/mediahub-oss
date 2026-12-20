# server-go — 影库后端（Go 版，不依赖 MoviePilot）

一个进程替换 `server/`（Node）+ MoviePilot + 插件 `plugin/prowlarr115/`：App 的 `/v1/*`、`/admin/*`、`/updates/*` 路径和返回结构不变，App 不用改；另外内置一个 Web 界面（Emby 网页端 + Emby 管理 + 发现 / 订阅 / 资源搜索 / 入库任务 / 健康检查）。

```
iPhone 影库 / 浏览器 ──HTTPS──▶ mediahub (Go, :8793)
   ├─ TMDb API（搜索、详情、季、人物、发现、推荐）  ←  原来经 MoviePilot
   ├─ Prowlarr API + 直连源 Nyaa / AnimeTosho / Mikan / 动漫花园 / sukebei   ←  原来插件 + MP 搜索
   ├─ 选片策略 policy（插件 policy.py 原样移植）
   ├─ 入库流水线：115 离线（网页接口）→ 卡住转 NAS 缓冲（qBittorrent）→ OpenList 写 strm → Emby 刷新 → 推送确认
   ├─ 订阅：自己存；RSS 检查（每 30 分钟）+ 定时搜索 → 选片 → 入库；可选每天自动订阅 Bangumi 新番（原来 MP 订阅 + 自动订阅助手 + 插件守卫）
   ├─ Emby：管理 API（API key）+ 以 App 账号登录的 websocket（LibraryChanged 推送确认刮削）
   ├─ 在线源目录 catalog（JavDB / Jable / hanime / Hanime1，FlareSolverr、SOURCE_PROXY 出口）
   └─ Web 界面 / 和 /emby/*（反代到网关：播放 → go-emby2openlist → 302 115 直链）
```

## 模块

| 包 | 内容 | 对应旧代码 |
|---|---|---|
| `cmd/mediahub` | 入口、中间件（令牌、CORS、request id、x-cache-epoch） | `server.ts` 头部 |
| `internal/auth` | 用 Emby 账号登录（会话 Cookie / Bearer）、邀请码注册、用户管理、非管理员可访问的路由；`APP_TOKEN` 仍是管理员凭据（见 `internal/web/README.md`「Accounts」） | 新增 |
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
| `internal/adult` | AV（番号/磁力 → 115 → MDC 收件箱 → MDC 刮削结果 → 原片挪到 `AV/<演员>/<番号>/`）与里番（Bangumi 识别 → `里番/<中文名> [bangumiid=N]/Season 1`），走同一条流水线；追更目录 + sukebei RSS（`HENTAI_AUTO=1`） | `adult.py`、`hub.py` AV/里番部分 |
| `internal/subscribe` | 订阅存储、每集状态、定时搜索、RSS 检查（`rss.go`）、自动订阅新番与守卫（`auto.go`） | MP 订阅 + RSS、自动订阅助手、插件订阅守卫 |
| `internal/testfake` | 测试用的 Prowlarr / TMDb / 115 / OpenList / qBittorrent / Bangumi 假服务 | — |
| `internal/ai` | AI 助手 `/v1/ai/*`、`/admin/ai/settings`：模型在 agentd 里跑（`AGENTD_URL` / `AGENTD_TOKEN`），每轮的工具经 `/internal/mcp/<令牌>`（只答 127.0.0.1）交给 agentd，工具在进程内经 mux 调本服务的 `/v1` 路由；对话、记忆、设置沿用 Node 版的 `DATA_DIR/ai/` 文件（[docs/AI.md](../docs/AI.md)） | `server/src/ai/*` |
| `internal/subsearch` | 在线字幕：迅雷（免密钥）、射手网（可选 `ASSRT_TOKEN`）、sub_share（直接读 GitHub，只收动画）；字幕按时间读成文本；安装字幕时按音轨校准 ASS 时间轴（ffmpeg） | `subsearch.ts`、`assrt.ts`、`subtitles.ts`、插件 `subs.py` |
| `internal/ugc`、`internal/douban` | B 站 / YouTube 视频、UP 主与频道、直播、评论、字幕（`/v1/ugc/*`，出口 `bilibili` / `youtube`）；豆瓣相关推荐（`/v1/douban/related`，直接读豆瓣移动版接口，出口 `douban`） | `ugc.ts`；原来经 MoviePilot `/douban/recommend` |
| `internal/autosubs` | 自动补中文字幕：入库后没有中文字幕的动画集从 sub_share 补，ffmpeg 比对时间轴并平移（`AUTO_SUBS`） | 插件 `pipeline.autosubs`、`subs.py` |
| `internal/notify` | 通知（Telegram bot → 群，`NOTIFY_TELEGRAM_*`）：入库、失败、待识别、补字幕、AV / 里番、批量、自动订阅 | 插件 `self.notify` 经 MoviePilot 消息渠道 |
| `internal/catalog` | 在线源目录与解析播放 | `server/src/catalog/*`、`egress.ts` |
| `internal/updates`、`internal/images` | Expo OTA、图片代理与缓存 | `updates.ts`、`images.ts` |
| `internal/web` | 内置 Web 界面、`/emby/*` 反代、Emby 管理接口 `/v1/embyadmin/*` | 新增 |
| `internal/server` | `/v1` 核心路由（概览、媒体、发现、搜索、入库、订阅、Emby、健康、统计、反馈、日志…） | `server.ts` |

**strm 地址**：strm 里写的是 `OPENLIST_PUBLIC` + `/d/<路径>`。Emby 把这个地址交给播放端（经 go-emby2openlist 307 到 iPhone、电视、Emby 网页），所以它必须能从外面打开（公网网关，如 `https://emby.example.com:8920`），不能是容器名、localhost 或内网地址。2026-12-12 迁移时它被留成了容器名，当天新入库的 24 个 strm 在所有客户端都播不了。现在：入库写 strm 前检查，是内部地址就不写、任务失败并说明原因；启动时记一条错误日志；健康检查 `strm_internal` 按 Emby 存的播放地址找出客户端打不开的条目。

不再依赖 MoviePilot：每一项原来的依赖换成了什么、去掉和新增的配置、还没移植的插件功能，见 [docs/moviepilot-removal.md](docs/moviepilot-removal.md)。

## 数据

`$DATA_DIR/mediahub.db`（SQLite，WAL）：集合 `tasks`（以 info hash 为键，字段沿用插件任务结构）、`subs`、`subs_ended`（删除或完成过的订阅，自动订阅不再加回来）、`blacklist`、`settings`、`sessions`（登录会话，以令牌的 SHA-256 为键）、`invites`（邀请码）、`userprefs`（每个 Emby 用户的设置）；表 `events`（每个任务最近 60 条）。`$DATA_DIR` 下还有沿用 Node 版的文件：`stats/`、`events/`（埋点）、`logs/`、`feedback/`、`ai/`（AI 对话、记忆、设置）、`cache-control.json`、`app-config.json`，所以可以直接把旧的 DATA_DIR 挂进来。

## 进度

改造的来龙去脉、切换步骤和提交记录见 [docs/GO_SERVER.md](../docs/GO_SERVER.md)。

- **已有**：App 的全部主要 `/v1` 接口；TMDb 搜索/详情/发现（TMDb 榜单、豆瓣榜单（直接读豆瓣移动版接口）+ Bangumi 每日放送；api.bgm.tv 从服务器要 15–25 秒且偶尔 502，所以保留上一次取到的放送表，超过 6 小时在后台刷新，失败时记日志并继续用旧的）；渐进资源搜索 + 选片打分；影视、AV、里番入库（115 离线、NAS 缓冲、strm、Emby 确认）、任务列表/事件/重试/取消/删除/黑名单/换资源；订阅、RSS、自动订阅新番；在线字幕搜索；在线源目录；AI 助手（经 agentd）；OTA；Emby 账号与邀请；Web 界面（浏览、播放器、Emby 管理、发现、搜索入库、订阅、任务、健康）；Dockerfile。自动入库（批量规则）、选片策略与按作品覆盖、自动补字幕、通知（Telegram）、合并季与绝对集号换算。
- **还没有**：iOS 壳（Capacitor）。插件功能逐项对照见 [docs/moviepilot-removal.md](docs/moviepilot-removal.md)「Plugin features」。

## AV 与里番

和影视共用一条流水线（115 离线、卡住提示、NAS 缓冲、换资源、黑名单、事件），只有入库和刮削两步不同：

- **AV**：`POST /v1/ingest`（`kind: av`，磁力）或 `POST /v1/av/add`（番号 / 磁力；番号在 sukebei 真人区挑 FHD ≤ 9 GB > 720p，中文字幕、做种多优先）。115 下完后最大的视频写成 `AV/download/<番号>[-C].strm`（MDC 的收件箱），同一轮交给 MDC（`MDC_URL`，网页「手动任务」用的同一个接口）。MDC 不能通知，只有在有 AV 任务等它时每轮（2 分钟）读一次它的任务表：刮好的按 MDC 的目标路径把 115 原片挪到 `<MEDIA_ROOT>/AV/<演员>/<番号>/`、改写 strm、删掉收件箱里的硬链接副本、通知 Emby；失败的任务显示「MDC 刮削失败」和原因，`POST /v1/av/retry` 重新交。
- **收件箱里没有任务管的 strm**（不是本服务写的，例如接手前留下的）：在收件箱放了一小时以上才算（旧插件同时运行时几分钟内就会交走），列在入库页 AV 行和健康检查 `av_inbox`，不会自动处理；点「重新刮削」（`/v1/av/retry {name}`）才变成一个任务交给 MDC，「移除」（`/v1/av/cancel {key: "inbox:<名>"}`）删掉它。
- **里番**：`POST /v1/ingest`（`kind: hentai`，磁力 + 发布标题）。系列名从标题解析，Bangumi 识别：有 `BANGUMI_TOKEN` 用 API，否则经 Emby 的 Bangumi 插件（能搜到 R18），再退到 Bangumi 公开搜索；只有罗马音的先经 AniDB 标题表（FlareSolverr + `PROXY_115` 家宽出口，每天一次）或 hanime 数据库换成日文原名。认不出来任务停在「Bangumi 上没找到这部」，`POST /v1/pipeline/{hash}/bangumi {id}` 指定后继续。Emby 推送这一部时确认（有 Bangumi ID 和海报）；目录写了 `[bangumiid=N]` 而 Emby 认成别的，当场按 N 识别。健康检查 `hentai_ids` 列出没按 ID 识别的系列，可一键识别。
- **追更目录与 sukebei RSS**（`HENTAI_AUTO=1`，默认关）：RSS 每 30 分钟只收追更目录里的系列或已知里番工作室的发布，追更目录每天在 sukebei 搜一次没齐的系列。旧 MoviePilot 插件还在跑同样的任务时不要打开，否则两边会重复下载。`GET /v1/hentai` 看状态，`POST /v1/hentai/follow {titles}` 加追更并立即搜索，`POST /v1/hentai/run {rss, search}` 立即跑一次，`POST /v1/hentai/import` 导入插件的系列状态和追更目录。
- **换资源**：`GET /v1/pipeline/{hash}/candidates` 对 AV 按番号（meta 里没有就从发布标题取）搜 sukebei 真人区，按上面挑片的规则排序；对里番按发布标题里的系列名搜 sukebei 动画区，这一集在前、合集其次、别的集最后，每组 1080p > 做种 > 体积。排第一的标「推荐」，不打分；一次 sukebei 查询，40 秒内答复。`POST /v1/pipeline/{hash}/reselect` 与影视相同（旧资源拉黑，新资源进同一目录，meta 原样带上）。
- 标题解析、番号、相似度与插件逐字对照过：150 条 sukebei 实际标题的解析结果和 1800 对标题的相似度完全一致。

## 运行

```bash
cd server-go
cp .env.example .env   # 填令牌和各服务地址
go run ./cmd/mediahub
docker build -t mediahub-go .
```

`deploy/compose.test.yml` 是一套自带 Emby + OpenList 的隔离测试栈（只绑 127.0.0.1）：`cd deploy && docker compose -p mhgo -f compose.test.yml --env-file test.env up -d --build`，`test.env` 至少要有 `APP_TOKEN`、`ADMIN_TOKEN`、`OPENLIST_PASS`、`EMBY_USER/EMBY_PASS`、`EMBY_API_KEY`。

接入整套部署（`deploy/compose/`）时，用这个镜像替换 `mediahub` 和 `moviepilot` 两个服务（MoviePilot 容器、镜像和 `MP_API_KEY` 都不再需要）；OpenList、Emby、go-emby2openlist、网关、qBittorrent、FlareSolverr 照旧。在同一个 compose 网络里，`*_URL` 可以用服务名（`http://openlist:5244`、`http://emby:8096`、`http://qbittorrent:8080`）；用主机网络（`network_mode: host`）运行时服务名解析不了，每个 `*_URL` 都要写成本机能访问的地址（如 `http://127.0.0.1:5244`）。`FLARESOLVERR_URL` 没有默认值，不填就是未配置（系统状态会提示）。`EMBY_PLAY_URL` 指向 go-emby2openlist，网页端播放就走 302。AI 助手要求和 agentd 共用主机网络（正式环境就是 `network_mode: host`）：agentd 经 `http://127.0.0.1:$PORT/internal/mcp/…` 回调工具，这个端点只接受本机回环、不带代理头的请求，被拒的请求会在日志里留一行 `mcp request refused`。

## 已验证 / 未验证

- 已验证（隔离测试栈：真实 Emby 4.10 + OpenList 4.2，本地存储模拟 115）：服务启动、令牌鉴权、Emby 事件连接；`/v1/emby/*`（库、最新、条目、媒体信息、扫描）、`/v1/drive/list`、`/v1/openlist`、`/v1/overview`、`/v1/stats`、`/v1/health`、`/v1/system/status`、`/v1/pipeline`、`/v1/blacklist`、`/v1/history`、`/v1/subscriptions`、`/v1/sources`、`/v1/catalog`、`/admin/config`、OTA manifest；关键词资源搜索（SSE，Nyaa / AnimeTosho / Mikan / 动漫花园）；TMDb（作品搜索、详情、发现、人物、智能搜索、订阅新建 / 详情 / 取消、入库计划试跑）。
- Web 界面（`web/`，Vue）：在桌面 1440×900 和手机 375×812 下逐页点过全部页面，控制台无报错；经 `/emby/Videos` 直接播放 strm；把每个请求人为延迟 1.5 秒，用浏览器的布局偏移接口测得各页累计偏移为 0（桌面仪表盘约 0.003）；`capacitor://localhost` 的预检通过。iOS 壳（Xcode 工程、IPA）还没有做。
- 用假服务测过（`internal/testfake`，`go test ./...`）：经 Prowlarr 搜索与选片、提交 115 离线 → OpenList 写 strm、115 失败转 qBittorrent 缓冲 → 复制到 115 → strm、改为另一部、订阅搜索提交、RSS 命中订阅、自动订阅新番及各项守卫、系统状态各行。
- 在正式环境上跑过（真实 115、OpenList、Emby、Prowlarr、MDC）：影视入库与 Emby 推送确认、网页播放（含只转音频、两路重新封装、内嵌字幕）、Bangumi 每日放送、健康检查全部各项、AV 经 MDC 刮削整理入库（收件箱里卡住的两个文件）、里番状态导入；里番的 Bangumi 识别经 Emby 插件的接口形状核对过。
- 还没在正式环境走过：新提交一部 AV / 里番从下载到入库的全程（假服务里测过）、NAS 缓冲（qBittorrent）、里番追更目录与 sukebei RSS（`HENTAI_AUTO` 关着）、AniDB 标题表下载。
