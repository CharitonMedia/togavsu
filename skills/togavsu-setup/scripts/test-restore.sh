#!/usr/bin/env bash
# Test-restores one Togavsu backup into a temporary database and compares record
# counts. Nothing live is touched. Runs inside the supervisor container, which has
# bash but no curl:
#
#   docker compose exec -T supervisor bash -s <backup_id> < test-restore.sh
#
# It prints the supervisor's HTTP answer; success is HTTP 200 with {"status":"ok"}.
set -euo pipefail

id="${1:-}"
if [[ -z "$id" || "$id" == *[!A-Za-z0-9._-]* ]]; then
  echo "usage: test-restore.sh <backup_id>" >&2
  exit 2
fi

token_file="${SUPERVISOR_TOKEN_FILE:-/appsecrets/supervisor_token}"
listen="${SUPERVISOR_LISTEN:-:8081}"
port="${listen##*:}"
port="${port:-8081}"
token="$(tr -d '\r\n' < "$token_file")"
body="{\"backup_id\":\"$id\"}"

exec 3<>"/dev/tcp/127.0.0.1/$port"
printf 'POST /v1/test-restores HTTP/1.1\r\nHost: supervisor\r\nAuthorization: Bearer %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s' \
  "$token" "${#body}" "$body" >&3
unset token
answer="$(cat <&3)"
exec 3>&-
printf '%s\n' "$answer" | tr -d '\r'
[[ "$(printf '%s' "$answer" | head -n1)" == *" 200 "* ]]
