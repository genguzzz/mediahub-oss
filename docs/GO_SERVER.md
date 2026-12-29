# Go 版服务端（server-go）改造说明

把 `server/`（Node + Fastify）、MoviePilot 和插件 `plugin/prowlarr115/` 三样合成一个 Go 进程 `server-go/`。App 用的 `/v1/*`、`/admin/*`、`/updates/*` 路径和返回结构不变，App 不用改、不用重新编译，只要把后端地址指过来。另外多了一个内置的 Web 界面（浏览、播放、管理、入库），可以替代 Emby 网页端。

本页讲改了什么、为什么、怎么切换、还差什么。细节分别在：

| 内容 | 文档 |
|---|---|
| 模块、AV 与里番、运行、验证情况 | [server-go/README.md](../server-go/README.md) |
| 每一项 MoviePilot 依赖换成了什么、配置变化 | [server-go/docs/moviepilot-removal.md](../server-go/docs/moviepilot-removal.md) |
| Web 界面：路由、播放器、转封装、内嵌字幕、账号、页面 | [server-go/internal/web/README.md](../server-go/internal/web/README.md) |
| 全部配置项 | [server-go/.env.example](../server-go/.env.example) |

## 为什么改

- **三个进程、三份状态。** 旧后端转发给插件，插件挂在 MoviePilot 上：任务在插件数据里，订阅在 MoviePilot 的表里，App 账号在 Node 里。一个问题要在三处查日志，MoviePilot 升级还可能弄坏插件。
- **MoviePilot 只用到一小部分。** 实际用到的是 TMDb 查询、标题识别、订阅表和定时器，插件反过来还要拦它的下载事件、删它自动加的订阅。
- **网页端。** Emby 自带网页端播不好 115 上的很多文件（音轨格式、交错差的 MP4、内嵌字幕），而且没有入库和订阅。

## 结构

```
iPhone 影库 / 浏览器 ──HTTPS──▶ mediahub (Go，一个进程)
   ├─ TMDb API                         原来经 MoviePilot
   ├─ Prowlarr + 直连源（Nyaa、AnimeTosho、Mikan、动漫花园、sukebei）
   ├─ 选片策略（插件 policy.py 原样移植）
   ├─ 入库流水线：115 离线 → 卡住转 NAS 缓冲（qBittorrent）→ OpenList 写 strm → Emby → 推送确认
   │    影视 / AV（MDC）/ 里番（Bangumi）共用，只有入库和刮削两步不同
   ├─ 订阅、RSS 检查、自动订阅新番（原来 MoviePilot 订阅 + 自动订阅助手 + 插件守卫）
   ├─ Emby：管理 API + 以 App 账号登录的 websocket（LibraryChanged）
   ├─ SQLite：任务、事件、订阅、黑名单、设置、账号、里番系列
   └─ Web 界面 / 和 /emby/*（播放经网关 → go-emby2openlist → 302 到 115）
```

Emby、OpenList、go-emby2openlist、网关、qBittorrent、Prowlarr、FlareSolverr、MDC 都照旧，不需要 MoviePilot。

## 替换关系（摘要）

| 旧 | 新（`server-go/internal/…`） |
|---|---|
| Node 后端 `server/`（路由、App 配置、OTA、在线源目录） | `server`、`cache`、`updates`、`catalog` |
| MoviePilot：TMDb、标题识别、订阅、下载历史、定时器 | `tmdb`、`indexer.ParseTitle`、`subscribe`、`pipeline` |
| 插件：搜索、选片、115 / 缓冲 / strm / Emby 确认、健康检查 | `search`、`policy`、`pipeline`、`clients`、`emby`、`server`（健康检查） |
| 插件 AV / 里番（`adult.py`） | `adult`（挂在流水线上的 `pipeline.Kind`） |
| 第三方「自动订阅助手」 | `subscribe/auto.go`（`AUTO_SUBSCRIBE=bangumi`） |
| 插件数据 `get_data/save_data` | `store`（SQLite，纯 Go 驱动） |

逐项对照见 [moviepilot-removal.md](../server-go/docs/moviepilot-removal.md)。

## 新增的东西

- **Web 界面**（Vue，嵌进二进制）：首页、发现、媒体库（经 Emby 排序筛选）、详情（演职员、相似作品、TMDb 推荐）、资源搜索与入库、订阅、任务、健康检查、管理。返回时页面保持原样。
- **网页播放器**：自己的控件、选集、在线字幕和时间偏移。链接直接从 OpenList 取，首帧约 1.5 秒。浏览器放不了的音轨（EAC3、DTS 等）只转音频；声音和画面在文件里相距很远的 MP4，改用两路读取重新封装（自动识别，记住这个文件）。内嵌字幕由服务端从播放位置开始读取。
- **账号**：用 Emby 账号登录，邀请码注册，用户和邀请码管理，每个人看到自己的 Emby 数据；`ADMIN_USERS` 指定网站管理员；`APP_TOKEN` 仍是管理员凭据。成人内容按各人的开关隐藏。
- **在线字幕搜索**：迅雷、射手网（`ASSRT_TOKEN`）、sub_share。
- **AV 与里番入库**：见 [server-go/README.md](../server-go/README.md)「AV 与里番」。
- **健康检查新增**：
  - `strm_internal`：Emby 里存的播放地址客户端打不开。
  - `mdc_failed`：AV 刮削失败。
  - `av_inbox`：MDC 收件箱里没人管的文件。
  - `hentai_ids`：里番没按 Bangumi ID 识别。

## 改造中发现并修掉的问题

- **strm 写成内部地址，所有客户端都播不了。** `OPENLIST_PUBLIC` 默认等于 `OPENLIST_URL`。迁移时它被留成了容器名，于是当天入库的 strm 全写成 `http://<容器名>:5244/d/…`：Emby 能查到片子，但 iPhone、Emby 网页都播不了。现在三处防护：
  - 写 strm 前检查：地址是容器名、localhost 或内网地址就不写，任务失败并说明原因。
  - 启动时记一条错误日志。
  - 健康检查 `strm_internal` 按 Emby 实际存的地址扫描。

  `.env.example` 也不再用内部地址做示例。`OPENLIST_PUBLIC` 必须填客户端能打开的网关地址。
- **Bangumi 每日放送偶尔失败。** api.bgm.tv 从服务器访问要 15–25 秒，偶尔返回 502。现在保留上一次取到的放送表，超过 6 小时在后台刷新，刷新失败就继续用旧的。
- **AV 收件箱里卡着两个文件。** 迁移时有两个 strm 留在收件箱里，却没有交给 MDC。现在这类文件会列出来，点一次「重新刮削」就交给 MDC。

## 配置变化

- **不再需要**：`MP_URL`、`MP_API_KEY`，以及 MoviePilot 容器。
- **新增**：
  - 订阅：`SUBSCRIBE_EVERY_MIN`、`RSS_EVERY_MIN`、`AUTO_SUBSCRIBE`、`SUBSCRIBE_MAX_TOTAL`、`SUBSCRIBE_BLOCK`。
  - 账号：`ADMIN_USERS`、`EMBY_USER_TEMPLATE`、`SESSION_DAYS`、`COOKIE_INSECURE`、`TRUST_PROXY`。
  - 统一登录（可选，默认关闭）：`SSO_ISSUER`、`SSO_CLIENT_ID`、`SSO_CLIENT_SECRET`、`SSO_OWNER`（唯一允许登录的身份的 `sub`），回调地址 `<站点>/api/auth/sso/callback`；登录到 `SSO_EMBY_USER` / `SSO_EMBY_PASS` 指定的 Emby 账号，不填则用 `EMBY_USER` / `EMBY_PASS`。`LOCAL_LOGIN=off` 只保留统一登录，关闭密码登录和邀请注册（统一登录未配置好时不生效）。
  - 在线字幕：`ASSRT_TOKEN`。
  - AV / 里番：`MDC_URL`、`BANGUMI_TOKEN`、`HENTAI_AUTO`。
  - 通知：`NOTIFY_TELEGRAM_TOKEN`、`NOTIFY_TELEGRAM_CHAT`（填 MoviePilot「服务通知群」渠道用的那个 bot 和群），可选 `NOTIFY_PROXY`；自动补字幕 `AUTO_SUBS`（默认开）。
  - 插件配置里的值改成了环境变量：`COOKIE_115`、`PROXY_115`、`QB_*`、`BUFFER_*`、`PROWLARR_*`。
- **用主机网络运行时**（`network_mode: host`），服务名解析不了，每个 `*_URL` 都要写本机能访问的地址。`FLARESOLVERR_URL` 没有默认值。
- **`OPENLIST_PUBLIC`**：写进 strm 的地址，必须是客户端能打开的网关地址（见上一节）。
- **`SOURCE_PROXY`**：和 Node 版同一个写法，直接沿用旧值。Hanime1 只有配了 `hanime1=<出口>` 才出现在在线源目录和播放源里（没配时目录少一项、hanime 条目没有 Hanime1 播放源）；它的页面经 curl 读取，镜像里已装 curl。B 站、YouTube、豆瓣分别是 `bilibili`、`youtube`、`douban`，不写就直连。

## 怎么切换

1. **和旧系统并行部署**：用 `server-go/Dockerfile` 构建，配好环境变量，起在另一个端口和域名上。新旧共用同一个 115、OpenList、Emby 和媒体库目录。
2. **在新服务上检查**：在网页端浏览、播放，入库一部片，跑一次健康检查。
3. **导入插件和 MoviePilot 的状态**（切换当天，停掉 MoviePilot 和新服务之后做一次）：
   - 在 MoviePilot 那台机器上导出一个 JSON：`plugindata` 表里 `plugin_id = Prowlarr115` 的全部键（`tasks`、`events`、`blacklist`、`ended_subs`、`hentai`、`hentai_catalog`、`overrides`…）放进 `plugindata`；`subscribe` 表每一行放进 `subscribe`；插件 `/sub_identity` 的 `items` 放进 `identity`；插件也没对上 TMDb 的 Bangumi 订阅，手工核对后写进 `bangumi`（`{"<Bangumi ID>": {tmdbid, season, offset}}`）。
   - 用新服务的镜像跑 `mediahub import-plugin <dump.json>`（同样的 `DATA_DIR`）。它拒绝在服务运行时执行；每条记录先按本服务的类型校验，读不了的、对不上 TMDb 的列在输出的 `Skipped` 里，不会静默丢掉。
   - 导入的东西：任务（含事件、NAS 缓冲进度；集数换成媒体库编号）、黑名单、结束过的订阅、订阅（Bangumi 来源的按身份偏移换成 TMDb 集号）、里番系列和追更目录（和本服务已有的合并）、按作品的覆盖。
   - 同时把 Node 的 `DATA_DIR` 里的 `ai/`、`feedback/`、`logs/`、`events/`、`stats/`、`app-config.json`、`cache-control.json`、`javdb-session.json`、`cf-clearance.json` 拷过来（文件格式相同）；OTA 目录直接挂同一个（`UPDATES_DIR`，`UPDATES_BASE` 保持 App 里写死的地址）。
   - 并行期间只想带里番状态时，用 `POST /v1/hentai/import`（只合并，不覆盖）。
4. **把 App 指过来**：App 的后端地址指向新服务（或者把旧域名反代过来）。App 不用重新编译。
5. **停掉旧系统**：停掉 Node 后端和 MoviePilot，再打开新服务上的后台任务：`HENTAI_AUTO=1`，需要的话再开 `AUTO_SUBSCRIBE`。通知在并行期间也先别配：两边会各发一遍。
   - 两边同时运行时不要打开这些后台任务。新旧会各自下载同样的东西，造成重复。
   - 新服务只处理自己创建的任务，不会去动旧插件写的文件，所以并行期间是安全的。也因此并行期间 `/v1/offline` 的 `dir` / `ours` 和健康检查里带「任务」按钮的行（`task`）只对新服务自己的任务有值，旧插件的任务在这里显示为 `dir: null`、`ours: false`。

## 还没移植

插件的每一项功能和现在由谁做，见 [moviepilot-removal.md](../server-go/docs/moviepilot-removal.md)「Plugin features」。后来补上的：通知（Telegram，和插件经 MoviePilot 发到的是同一个群）、自动补字幕、合并季与绝对集号换算、自动入库的批量规则和返回格式、`/v1/policy`、`/v1/overrides`、`/v1/pipeline/{hash}/meta`。

- **故意不移植**：一次性迁移工具 `/rename_folder`、`/anime/tmdb_renumber`；没有 App 界面的修复工具 `/hentai/relib`、`/hentai/scan`；诊断接口。
- AI 助手（经 agentd）、UGC（B 站、YouTube）、豆瓣相关推荐与豆瓣榜单、字幕安装也已移植，App 用到的接口都不再返回 501。

## 测试

- **单元测试**：`cd server-go && go vet ./... && go test ./...`。测试用 `internal/testfake` 里的假服务（Prowlarr、sukebei、TMDb、115、OpenList、qBittorrent、Bangumi）跑完整流程：影视入库、NAS 缓冲、换资源、订阅、RSS、自动订阅、AV 经 MDC（含失败重试和收件箱里没人管的文件）、里番入库、AV 和里番换资源。
- **与插件对照**：标题解析、番号、相似度这几个函数，拿 150 条 sukebei 真实标题、1800 对标题，和插件的 Python 实现逐项比对，结果完全一致。
- **Web 界面**：`cd server-go/web && npx vue-tsc --noEmit && npm run build`。

## 提交记录

| 提交 | 内容 |
|---|---|
| `1349fb1` | Go 后端，替换 Node 后端和 MoviePilot + Prowlarr115 |
| `5341d0a`–`5adbb2e` | Vue 网页端、播放器（自有控件、115 单读、首帧约 1.5 秒、选集、错误卡片） |
| `1a3c6ef`、`2b6227f`、`73f1614` | 订阅、RSS、自动订阅新番脱离 MoviePilot；迁移清单 |
| `3b39eb6`、`601fefa`、`dab20d6` | Emby 账号登录、邀请注册、用户管理、鉴权日志 |
| `d89fa95`、`79c2344` | 在线字幕搜索、字幕时间偏移 |
| `2db1297`、`831e86a` | 只转音频播放 EAC3/DTS；短片不被大小规则误判 |
| `9859d59`–`c257352` | 首页骨架、返回保持页面、统一管理页、网站管理员、转换标签 |
| `92b28f5` | 保留上一次的 Bangumi 放送表 |
| `030b07f` | 媒体库经 Emby 排序筛选 |
| `0338f9d`、`056cbdd` | 内嵌字幕 |
| `ac8033f` | 详情页演职员、相似作品、推荐 |
| `0f17c57` | 交错差的文件用两路读取重新封装 |
| `681213f` | 不再写只有本机能打开的 strm |
| `10d4728` | AV 与里番入库 |
