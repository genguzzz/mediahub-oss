# MoviePilot V3 + 预装插件 Prowlarr115（本地插件源 /opt/mediahub-plugins）。
# 不自动升级：插件包装了 MP 搜索内部函数，升级 MP 版本前先测插件（见 docs/DOCKER.md）。
ARG MP_VERSION=3.2.18
FROM jxxghp/moviepilot-v3:${MP_VERSION}
COPY plugin/package.v3.json /opt/mediahub-plugins/package.v3.json
COPY plugin/prowlarr115/ /opt/mediahub-plugins/plugins.v3/prowlarr115/
RUN pip install --no-cache-dir -r /opt/mediahub-plugins/plugins.v3/prowlarr115/requirements.txt \
 && find /opt/mediahub-plugins -name '__pycache__' -prune -exec rm -rf {} +
ENV MOVIEPILOT_AUTO_UPDATE=false \
    PLUGIN_LOCAL_REPO_PATHS=/opt/mediahub-plugins \
    NGINX_PORT=3000 PORT=3001
