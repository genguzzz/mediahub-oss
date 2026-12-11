# Docker Compose 部署

一个 `docker-compose.yml` 起整套服务，镜像由 `.github/workflows/docker.yml` 发布到 GHCR（amd64 + arm64）。
这是 [`DEPLOY_PROMPT.md`](DEPLOY_PROMPT.md) 之外的另一种部署方式：适合一台机器装全部服务；已有 Emby / MoviePilot 等的环境仍按提示词复用。

| 服务 | 镜像 | 作用 |
|---|---|---|
| `gateway` | `ghcr.io/<owner>/mediahub-gateway` | nginx：后端（80/443，含 OTA 静态资源）+ Emby 前端（8920，播放请求分流给 ge2o，图片缓存） |
| `mediahub` | `ghcr.io/<owner>/mediahub-server` | 影库后端（`server/`） |
| `moviepilot` | `ghcr.io/<owner>/mediahub-moviepilot` | MoviePilot V3（固定版本）+ 预装本地插件 Prowlarr115 |
| `openlist` | `ghcr.io/<owner>/mediahub-openlist` | OpenList；启动时设 admin 密码、导出令牌、建本地存储 |
| `ge2o` | `ghcr.io/<owner>/mediahub-ge2o` | go-emby2openlist；配置由 `deploy/nas/ge2o.config.template.yml` 渲染，令牌自动读取 |
| `emby` | `emby/embyserver` | 媒体库 |
| `prowlarr` | `lscr.io/linuxserver/prowlarr` | 索引器 |
| `flaresolverr` | `ghcr.io/flaresolverr/flaresolverr` | 可选，`--profile flaresolverr` |
| `qbittorrent` | `lscr.io/linuxserver/qbittorrent` | 可选，NAS 缓冲，`--profile qbittorrent` |

## 启动

```bash
mkdir mediahub && cd mediahub
base=https://raw.githubusercontent.com/genguzzz/mediahub-oss/main/deploy/compose
curl -fsSLO $base/docker-compose.yml -O $base/.env.example -O $base/init.sh
sh init.sh                 # 生成 .env，随机填好 APP_TOKEN / ADMIN_TOKEN / MP_API_KEY / OpenList 密码
vi .env                    # PUBLIC_URL、EMBY_PUBLIC_URL、端口、TLS
docker compose up -d       # 可选服务：docker compose --profile flaresolverr --profile qbittorrent up -d
curl -s http://127.0.0.1/health   # {"ok":true}
```

fork 发布了自己的镜像后，把 `.env` 的 `MEDIAHUB_IMAGE_PREFIX` 改成 `ghcr.io/<你的账号>/mediahub`。

## 目录（`DATA_ROOT`，默认 `./data`）

| 目录 | 内容 |
|---|---|
| `server/` | 后端 `data`、`cache`、`updates`（OTA，网关只读挂载） |
| `moviepilot/config` | MP 配置与数据库 |
| `openlist/` | OpenList 数据 |
| `emby/` | Emby 配置 |
| `media/` | 共享媒体目录：`library/`（strm、NFO、字幕；Emby 库路径 `/media/library`）与 `.mp115-buffer/`（NAS 缓冲） |
| `gateway/certs` | `MEDIAHUB_TLS=on` 时放 `fullchain.pem`、`privkey.pem` |

OpenList 自动建的本地存储 `/media/媒体库`、`/media/.mp115-buffer` 与插件默认的 `lib_ol_root`、`buffer_ol` 一致；
插件默认的服务地址 `http://openlist:5244`、`http://emby:8096`、`http://qbittorrent:8080`、`http://flaresolverr:8191` 就是 compose 里的服务名。

## 首次配置

管理端口默认只绑 `127.0.0.1`，从自己电脑用 `ssh -L 3000:127.0.0.1:3000 -L 5244:127.0.0.1:5244 -L 8096:127.0.0.1:8096 -L 9696:127.0.0.1:9696 <服务器>` 访问。

1. **OpenList**（:5244，admin / `.env` 里的 `OPENLIST_ADMIN_PASSWORD`）：添加 115 存储，挂到 `/115`；关闭直链签名过期。
2. **Emby**（:8096）：完成向导；新建电影/剧集/动漫库，路径在 `/media/library` 下；新建 API Key；建 App 用的账号，填进 `.env` 的 `EMBY_USER` / `EMBY_PASS`。
3. **Prowlarr**（:9696）：加索引器，记下 API Key。
4. **MoviePilot**（:3000）：首次打开是初始化页，建管理员，API Key 填 `.env` 里的 `MP_API_KEY`（环境变量已注入，保持一致）。插件市场里安装「115 媒体入库」（本地插件），按 [`DEPLOY_PROMPT.md`](DEPLOY_PROMPT.md) 第 4 步填 Prowlarr、OpenList、115 Cookie、Emby 等。
5. `docker compose up -d mediahub` 让后端读到新的 Emby 账号；`curl -H "Authorization: Bearer $APP_TOKEN" http://127.0.0.1/v1/pipeline` 应返回 `{"ok":true,...}`。

## TLS 与对外地址

- `MEDIAHUB_TLS=off`（默认）：网关明文 80 / 8920，前面接已有反代、Cloudflare 或隧道。
- `MEDIAHUB_TLS=on`：网关用 `gateway/certs` 下的证书在 443 / 8920 终止 TLS，80 跳转 443。
- `PUBLIC_URL` 是后端对外地址（OTA 地址 = `$PUBLIC_URL/updates`），`EMBY_PUBLIC_URL` 是 App 直连 Emby 的地址；两者都会编译进 IPA，见 [`INSTANCE.md`](INSTANCE.md)。

## 升级

```bash
docker compose pull && docker compose up -d
```

MoviePilot 版本固定在镜像里（`docker/moviepilot/Dockerfile` 的 `MP_VERSION`），并关闭了自动升级：插件包装了 MP 搜索内部函数，升级 MP 前先在测试环境确认插件搜索正常，再改版本号发布新镜像。

## 自己构建镜像

```bash
for n in server moviepilot openlist ge2o gateway; do
  docker build -t ghcr.io/<你的账号>/mediahub-$n:latest -f docker/$n/Dockerfile .
done
```

AI 助手依赖单独运行的 agentd（`AGENTD_URL` / `AGENTD_TOKEN`），不在这套 compose 里。
