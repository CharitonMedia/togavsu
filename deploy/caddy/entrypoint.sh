#!/bin/sh
# Read the upstream the supervisor recorded so a Caddy restart keeps the
# core that passed its health check.
set -eu
https_port=${TOGAVSU_HTTPS_PORT:-443}
case "$https_port" in
  [1-9]|[1-9][0-9]|[1-9][0-9][0-9]|[1-9][0-9][0-9][0-9]|[1-9][0-9][0-9][0-9][0-9]) ;;
  *) echo "TOGAVSU_HTTPS_PORT must be a whole number from 1 to 65535" >&2; exit 2 ;;
esac
if [ "$https_port" -gt 65535 ]; then
  echo "TOGAVSU_HTTPS_PORT must be a whole number from 1 to 65535" >&2
  exit 2
fi
. /etc/caddy/tls-mode.sh
if [ "$https_port" = 443 ]; then
  TOGAVSU_HTTPS_SUFFIX=
else
  TOGAVSU_HTTPS_SUFFIX=:$https_port
fi
export TOGAVSU_HTTPS_SUFFIX
mkdir -p /run/caddy-admin
chmod 755 /run/caddy-admin
if [ -s /runtime/upstream ]; then
  CORE_UPSTREAM=$(tr -d ' \n\r' < /runtime/upstream)
  export CORE_UPSTREAM
fi
exec caddy run --config /etc/caddy/Caddyfile --adapter caddyfile
