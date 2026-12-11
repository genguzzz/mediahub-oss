# 影库后端（server/）。构建上下文是仓库根目录：docker build -f docker/server/Dockerfile .
FROM node:22-bookworm-slim AS deps
RUN apt-get update && apt-get install -y --no-install-recommends git ca-certificates && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY server/package.json server/package-lock.json ./
RUN npm ci --omit=dev --no-audit --no-fund && npm cache clean --force

FROM node:22-bookworm-slim
# curl：Hanime1 等站点走 curl 子进程；tar：OTA 更新包解压
RUN apt-get update && apt-get install -y --no-install-recommends curl tar ca-certificates tzdata && rm -rf /var/lib/apt/lists/*
WORKDIR /app
COPY --from=deps /app/node_modules ./node_modules
COPY server/package.json ./
COPY server/src ./src
ENV NODE_ENV=production HOST=0.0.0.0 PORT=8793 \
    DATA_DIR=/data/data CACHE_DIR=/data/cache UPDATES_DIR=/data/updates
VOLUME /data
EXPOSE 8793
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s CMD curl -fsS http://127.0.0.1:8793/health || exit 1
CMD ["node", "src/server.ts"]
