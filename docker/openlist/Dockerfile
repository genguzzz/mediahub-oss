# OpenList + 首次启动配置：设管理员密码、把管理员令牌写到共享卷（ge2o 读取）、建本地存储（媒体库 / NAS 缓冲）。
ARG OPENLIST_VERSION=v4.2.10
FROM openlistteam/openlist:${OPENLIST_VERSION}
USER root
RUN apk add --no-cache curl jq
COPY docker/openlist/mediahub-init.sh /mediahub-init.sh
RUN chmod +x /mediahub-init.sh
ENTRYPOINT ["/mediahub-init.sh"]
