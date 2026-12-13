#!/bin/sh
# 生成 .env：从 .env.example 复制，空着的令牌/口令填随机值。已有 .env 时只补空项，不覆盖。
set -e
cd "$(dirname "$0")"
[ -f .env ] || cp .env.example .env
rand() { openssl rand -hex "$1" 2>/dev/null || head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }
for k in APP_TOKEN ADMIN_TOKEN MP_API_KEY OPENLIST_ADMIN_PASSWORD GE2O_API_SECRET; do
  if grep -q "^$k=$" .env; then
    v=$(rand 24)
    sed -i.bak "s|^$k=$|$k=$v|" .env && rm -f .env.bak
    echo "$k：已生成（${#v} 字符）"
  fi
done
chmod 600 .env
. ./.env
mkdir -p "${DATA_ROOT:-./data}"/server/updates "${DATA_ROOT:-./data}"/media/library "${DATA_ROOT:-./data}"/gateway/certs
echo "已写入 .env。改好 PUBLIC_URL / EMBY_PUBLIC_URL 等再 docker compose up -d"
