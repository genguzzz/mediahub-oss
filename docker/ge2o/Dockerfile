# go-emby2openlist：播放请求 302 到 115 CDN。配置由 deploy/nas/ge2o.config.template.yml 在启动时渲染。
ARG GE2O_VERSION=v2.9.0
FROM ambitiousjun/go-emby2openlist:${GE2O_VERSION}
COPY deploy/nas/ge2o.config.template.yml /mediahub/config.template.yml
COPY docker/ge2o/entrypoint.sh /mediahub/entrypoint.sh
RUN chmod +x /mediahub/entrypoint.sh
ENTRYPOINT ["/mediahub/entrypoint.sh"]
CMD ["./main"]
