#!/bin/sh
# 生成 listen 片段：MEDIAHUB_TLS=on 时用 /etc/nginx/certs/{fullchain.pem,privkey.pem} 终止 TLS（后端 443、Emby 8920），
# 否则都是明文（后端 80、Emby 8920），TLS 交给前面已有的反代 / Cloudflare 等。
set -e
d=/etc/nginx/mediahub
mkdir -p "$d"
# 容器没有 IPv6 时不监听 [::]
l6() { [ -f /proc/net/if_inet6 ] && printf 'listen [::]:%s; ' "$1" || true; }
if [ "$MEDIAHUB_TLS" = "on" ]; then
  [ -s /etc/nginx/certs/fullchain.pem ] && [ -s /etc/nginx/certs/privkey.pem ] || { echo "MEDIAHUB_TLS=on 但 /etc/nginx/certs 下缺 fullchain.pem / privkey.pem" >&2; exit 1; }
  tls='ssl_certificate /etc/nginx/certs/fullchain.pem; ssl_certificate_key /etc/nginx/certs/privkey.pem; ssl_protocols TLSv1.2 TLSv1.3; ssl_session_cache shared:mh_ssl:4m; ssl_session_timeout 1d;'
  printf 'listen 443 ssl; %s http2 on; %s\n' "$(l6 '443 ssl')" "$tls" > "$d/listen-server.conf"
  printf 'listen 8920 ssl; %s http2 on; %s\n' "$(l6 '8920 ssl')" "$tls" > "$d/listen-emby.conf"
  printf 'server { listen 80; %s return 301 https://$host$request_uri; }\n' "$(l6 80)" > "$d/redirect.conf"
else
  printf 'listen 80; %s\n' "$(l6 80)" > "$d/listen-server.conf"
  printf 'listen 8920; %s\n' "$(l6 8920)" > "$d/listen-emby.conf"
  : > "$d/redirect.conf"
fi
