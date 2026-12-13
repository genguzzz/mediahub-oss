#!/bin/sh
# 挂载了 /app/config.yml 就原样使用；否则用模板渲染：
#   EMBY_HOST（默认 http://emby:8096）、OPENLIST_HOST（默认 http://openlist:5244）
#   OPENLIST_TOKEN，未设置时等待并读取 OpenList 写到共享卷的 ${OPENLIST_TOKEN_FILE:-/shared/openlist.token}
#   GE2O_API_SECRET，未设置时随机生成
set -e
cd /app
if [ -f /app/config.yml ] && [ "${GE2O_RENDER:-auto}" != "always" ] && ! grep -q '# rendered by mediahub' /app/config.yml; then
  exec "$@"
fi
tok="$OPENLIST_TOKEN"
f="${OPENLIST_TOKEN_FILE:-/shared/openlist.token}"
i=0
while [ -z "$tok" ]; do
  [ -s "$f" ] && tok=$(cat "$f") && break
  i=$((i+1)); [ $i -gt 120 ] && { echo "[mediahub] 没有 OPENLIST_TOKEN，也读不到 $f" >&2; exit 1; }
  sleep 1
done
secret="${GE2O_API_SECRET:-$(head -c 18 /dev/urandom | od -An -tx1 | tr -d ' \n')}"
esc() { printf '%s' "$1" | sed -e 's/[\/&|]/\\&/g'; }
{ echo "# rendered by mediahub"; sed \
  -e "s|http://emby-host:8096|$(esc "${EMBY_HOST:-http://emby:8096}")|" \
  -e "s|http://openlist-host:5244|$(esc "${OPENLIST_HOST:-http://openlist:5244}")|" \
  -e "s|{{OPENLIST_TOKEN}}|$(esc "$tok")|" \
  -e "s|{{GE2O_API_SECRET}}|$(esc "$secret")|" \
  /mediahub/config.template.yml; } > /app/config.yml
chmod 600 /app/config.yml
echo "[mediahub] 已渲染 ge2o 配置（Emby ${EMBY_HOST:-http://emby:8096}，OpenList ${OPENLIST_HOST:-http://openlist:5244}）"
exec "$@"
