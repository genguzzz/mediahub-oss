#!/bin/sh
# 包装官方 /entrypoint.sh（以 root 启动做准备，再用 su-exec 降到 PUID:PGID 运行 OpenList）：
#  - OPENLIST_ADMIN_PASSWORD 非空时把 admin 密码设成它（每次启动都会同步）
#  - 把 admin 令牌写到 ${TOKEN_FILE:-/shared/openlist.token}，ge2o 从同一个卷读取
#  - OPENLIST_STORAGES 里的「挂载路径=本地目录」不存在时建成本地存储（strm 与 NAS 缓冲落在这里）
set -e
cd /opt/openlist
mkdir -p data
chown -R "${PUID:-1001}:${PGID:-1001}" data 2>/dev/null || true
as_user() { su-exec "${PUID:-1001}:${PGID:-1001}" "$@"; }

if [ -n "$OPENLIST_ADMIN_PASSWORD" ]; then
  as_user ./openlist admin set "$OPENLIST_ADMIN_PASSWORD" >/dev/null 2>&1 || echo "[mediahub] 未能设置 admin 密码"
fi
TOKEN_FILE="${TOKEN_FILE:-/shared/openlist.token}"
if [ -d "$(dirname "$TOKEN_FILE")" ]; then
  tok=$(as_user ./openlist admin token 2>/dev/null | sed -n 's/.*[Tt]oken[^:]*: *//p' | tail -1)
  if [ -n "$tok" ]; then umask 077; printf '%s' "$tok" > "$TOKEN_FILE"; chmod 644 "$TOKEN_FILE"; echo "[mediahub] 已写入 OpenList 令牌（${#tok} 字符）"; fi
fi

provision() {
  [ -n "$OPENLIST_ADMIN_PASSWORD" ] && [ -n "$OPENLIST_STORAGES" ] || return 0
  api=http://127.0.0.1:5244/api
  i=0; until curl -fsS "$api/public/settings" >/dev/null 2>&1; do i=$((i+1)); [ $i -gt 60 ] && return 1; sleep 1; done
  jwt=$(curl -fsS -H 'Content-Type: application/json' -d "$(jq -nc --arg p "$OPENLIST_ADMIN_PASSWORD" '{username:"admin",password:$p}')" "$api/auth/login" | jq -r '.data.token // empty')
  [ -n "$jwt" ] || { echo "[mediahub] 未能登录 OpenList，跳过建存储"; return 0; }
  have=$(curl -fsS -H "Authorization: $jwt" "$api/admin/storage/list?page=1&per_page=500" | jq -r '.data.content[].mount_path')
  echo "$OPENLIST_STORAGES" | tr ';' '\n' | while IFS='=' read -r mount dir; do
    [ -n "$mount" ] && [ -n "$dir" ] || continue
    echo "$have" | grep -qxF "$mount" && continue
    mkdir -p "$dir" && chown "${PUID:-1001}:${PGID:-1001}" "$dir" 2>/dev/null || true
    body=$(jq -nc --arg m "$mount" --arg d "$dir" '{mount_path:$m,driver:"Local",order:0,remark:"mediahub",cache_expiration:0,web_proxy:false,webdav_policy:"native_proxy",down_proxy_url:"",extract_folder:"",enable_sign:false,addition:({root_folder_path:$d,thumbnail:false,show_hidden:true,mkdir_perm:"777"}|tojson)}')
    r=$(curl -fsS -H "Authorization: $jwt" -H 'Content-Type: application/json' -d "$body" "$api/admin/storage/create" | jq -r '.code')
    echo "[mediahub] 本地存储 $mount -> $dir：$r"
  done
}
provision &
exec su-exec "${PUID:-1001}:${PGID:-1001}" /entrypoint.sh "$@"
