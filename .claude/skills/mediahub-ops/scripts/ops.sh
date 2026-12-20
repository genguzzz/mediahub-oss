#!/usr/bin/env bash
# Operate a mediahub deployment from your machine: backend /v1 + /admin (the Go server; the old plugin /hub/* and
# MoviePilot only through the raw `hub` / `mp` commands).
# Every call runs on $DEPLOY_HOST over ssh; tokens are read there by the *_CMD settings and never printed or copied.
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)"
ROOT="$(cd "$SCRIPT_DIR/../../../.." && pwd -P)"
# shellcheck source=/dev/null
. "$ROOT/scripts/lib/instance.sh"
instance_load
instance_require DEPLOY_HOST APP_TOKEN_CMD ADMIN_TOKEN_CMD
MP_URL="${MP_URL:-http://127.0.0.1:3000}"
SERVER_LOCAL_URL="${SERVER_LOCAL_URL:-http://127.0.0.1:8793}"
PLUGIN="${PLUGIN_ID:-Prowlarr115}"

# remote <auth: app|admin|mp> <METHOD> <url> [json-body]
remote() {
  local auth="$1" method="$2" url="$3" body="${4:-}" cmd hdr
  case "$auth" in
    app) cmd="$APP_TOKEN_CMD"; hdr="authorization: Bearer" ;;
    admin) cmd="$ADMIN_TOKEN_CMD"; hdr="authorization: Bearer" ;;
    mp) cmd="${MP_API_KEY_CMD:?set MP_API_KEY_CMD for the old MoviePilot stack}"; hdr="X-API-KEY:" ;;
  esac
  # shellcheck disable=SC2029
  ssh "$DEPLOY_HOST" "T=\$($cmd); curl -sS --noproxy '*' -m 180 -X $method -H \"$hdr \$T\" -H 'content-type: application/json' \
    $( [ -n "$body" ] && printf -- "--data-binary %q" "$body" ) $(printf %q "$url") | python3 -m json.tool --no-ensure-ascii 2>/dev/null || true"
}
# rawget <auth> <url> [curl -w format]: no JSON formatting (text, images).
rawget() {
  local cmd hdr
  case "$1" in app) cmd="$APP_TOKEN_CMD" ;; admin) cmd="$ADMIN_TOKEN_CMD" ;; esac
  # shellcheck disable=SC2029
  ssh "$DEPLOY_HOST" "T=\$($cmd); curl -sS --noproxy '*' -m 180 -H \"authorization: Bearer \$T\" ${3:+-o /dev/null -w $(printf %q "$3")} $(printf %q "$2")"
}
v1() { remote app "$1" "$SERVER_LOCAL_URL$2" "${3:-}"; }
adm() { remote admin "$1" "$SERVER_LOCAL_URL$2" "${3:-}"; }
hub() { remote mp "$1" "$MP_URL/api/v1/plugin/$PLUGIN$2" "${3:-}"; }
mp() { remote mp "$1" "$MP_URL/api/v1$2" "${3:-}"; }

usage() { sed -n '/^## Commands/,/^## /p' "$SCRIPT_DIR/../SKILL.md" | sed '$d'; exit "${1:-0}"; }
cmd="${1:-help}"; shift || true
case "$cmd" in
  v1) v1 "$@" ;;
  admin) adm "$@" ;;
  hub) hub "$@" ;;
  mp) mp "$@" ;;
  tasks) v1 GET "/v1/pipeline?limit=${1:-30}" ;;
  task) v1 GET "/v1/pipeline/$1/events"; v1 GET "/v1/pipeline/$1/files" ;;
  candidates) v1 GET "/v1/pipeline/$1/candidates" ;;
  reselect) v1 POST "/v1/pipeline/$1/reselect" "{\"magnet\":\"$2\",\"buffer\":${3:-false}}" ;;
  retry) v1 POST "/v1/pipeline/$1/retry" "{\"mode\":\"${2:-strm}\"}" ;;
  cancel) v1 POST "/v1/pipeline/$1/cancel" '{}' ;;
  task-meta) v1 POST "/v1/pipeline/$1/meta" "{\"meta\":$2}" ;;
  health) if [ "${1:-}" = run ]; then v1 POST /v1/health/run '{}'; else v1 GET /v1/health; fi ;;
  fix) v1 POST /v1/health/fix "{\"key\":\"$1\",\"id\":\"$2\"}" ;;
  confirm) v1 POST /v1/health/fix '{"key":"unconfirmed","id":""}' ;;
  stats) if [ "${1:-}" = refresh ]; then v1 GET '/v1/stats?refresh=1'; else v1 GET /v1/stats; fi ;;
  emby-events) adm GET /admin/emby/events ;;
  feedback) adm GET /admin/feedback ;;
  feedback-done) v1 POST "/v1/feedback/$1" "{\"status\":\"done\",\"note\":\"${2:-}\"}" ;;
  cache) case "${1:-}" in clear) adm POST /admin/cache '{"clear":true}' ;; maxage) adm POST /admin/cache "{\"maxAge\":${2:-null}}" ;; off) adm POST /admin/cache '{"maxAge":null}' ;; *) adm GET /admin/cache ;; esac ;;
  config) case "${1:-}" in set) adm PUT /admin/config "{\"set\":{\"$2\":$3}}" ;; unset) adm PUT /admin/config "{\"unset\":[\"$2\"]}" ;; *) adm GET /admin/config ;; esac ;;
  logs) adm GET /admin/logs ;;
  ai-stream) ssh "$DEPLOY_HOST" "T=\$($APP_TOKEN_CMD); curl -sSN --noproxy '*' -m ${2:-120} -H \"authorization: Bearer \$T\" $SERVER_LOCAL_URL/v1/ai/chats/$1/stream" ;;
  log) rawget admin "$SERVER_LOCAL_URL/admin/logs/$1?tail=${3:-400}${2:+&grep=$(python3 -c 'import sys,urllib.parse;print(urllib.parse.quote(sys.argv[1]))' "$2")}" ;;
  img) rawget app "$SERVER_LOCAL_URL$1" '%{http_code} %{content_type} %{size_download} bytes %{time_total}s\n' ;;
  srvlog) ssh "$DEPLOY_HOST" "journalctl -u ${SERVER_UNIT:-mediahub} --since $(printf %q "${2:-1 hour ago}") --no-pager -o cat | grep -F -- $(printf %q "${1:-\"level\"}") | tail -n 200" ;;
  events) adm GET "/admin/events?day=${1:-$(date +%F)}" ;;
  subs) v1 GET /v1/subscriptions; v1 GET /v1/subscriptions/status ;;
  sub) v1 GET "/v1/subscriptions/$1" ;;
  blacklist) v1 GET /v1/blacklist ;;
  policy) case "${1:-get}" in set) v1 POST /v1/policy "{\"policy\":$2}" ;; reset) v1 POST /v1/policy '{"reset":true}' ;; *) v1 GET /v1/policy ;; esac ;;
  override) if [ -n "${1:-}" ]; then v1 POST /v1/overrides "$1"; else v1 GET /v1/overrides; fi ;;
  bangumi) v1 POST "/v1/pipeline/$1/bangumi" "{\"id\":$2}" ;;
  test) v1 GET /v1/system/status ;;
  help|-h|--help) usage 0 ;;
  *) echo "unknown command: $cmd" >&2; usage 1 ;;
esac
