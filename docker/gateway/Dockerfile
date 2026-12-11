# 网关：影库后端（含 OTA 静态资源）+ Emby 前端（播放请求分流给 ge2o，图片缓存）。
# 站点模板 templates/*.conf.template 由 nginx 官方镜像在启动时用环境变量渲染。
FROM nginx:1.29-alpine
COPY docker/gateway/templates/ /etc/nginx/templates/
COPY docker/gateway/40-mediahub-listen.sh /docker-entrypoint.d/40-mediahub-listen.sh
RUN rm -f /etc/nginx/conf.d/default.conf && chmod +x /docker-entrypoint.d/40-mediahub-listen.sh && mkdir -p /etc/nginx/mediahub /var/cache/nginx/emby-img
ENV NGINX_ENVSUBST_FILTER='^(MEDIAHUB_|EMBY_UPSTREAM|GE2O_UPSTREAM|SERVER_UPSTREAM)' \
    MEDIAHUB_SERVER_NAME=_ MEDIAHUB_EMBY_SERVER_NAME=_ \
    SERVER_UPSTREAM=mediahub:8793 EMBY_UPSTREAM=emby:8096 GE2O_UPSTREAM=ge2o:8095 \
    MEDIAHUB_TLS=off
EXPOSE 80 443 8920
