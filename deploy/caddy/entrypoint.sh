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
# Whose X-Forwarded-For Caddy believes. "host" is a web server on this computer: its
# requests reach this container from the Docker network's gateway. Anything else is a
# list of addresses or CIDR ranges. Unset believes nobody but this container itself.
trusted=${TOGAVSU_TRUSTED_PROXY:-}
case "$trusted" in
  '') TOGAVSU_TRUSTED_PROXY_RANGES=127.0.0.1/32 ;;
  host)
    gateway=$(awk '$2 == "00000000" { print $3; exit }' "${TOGAVSU_ROUTE_TABLE:-/proc/net/route}")
    case "$gateway" in
      [0-9A-F][0-9A-F][0-9A-F][0-9A-F][0-9A-F][0-9A-F][0-9A-F][0-9A-F]) ;;
      *) echo "TOGAVSU_TRUSTED_PROXY=host: this container has no default gateway" >&2; exit 2 ;;
    esac
    # The kernel prints the address as a little-endian hex word.
    TOGAVSU_TRUSTED_PROXY_RANGES=$(printf '%d.%d.%d.%d' \
      "0x$(printf %s "$gateway" | cut -c7-8)" "0x$(printf %s "$gateway" | cut -c5-6)" \
      "0x$(printf %s "$gateway" | cut -c3-4)" "0x$(printf %s "$gateway" | cut -c1-2)")/32
    ;;
  *[!0-9a-fA-F.:/\ ]*)
    echo "TOGAVSU_TRUSTED_PROXY must be host, or IP addresses or CIDR ranges separated by spaces" >&2
    exit 2 ;;
  *) TOGAVSU_TRUSTED_PROXY_RANGES=$trusted ;;
esac
export TOGAVSU_TRUSTED_PROXY_RANGES
mkdir -p /run/caddy-admin
chmod 755 /run/caddy-admin
if [ -s /runtime/upstream ]; then
  CORE_UPSTREAM=$(tr -d ' \n\r' < /runtime/upstream)
  export CORE_UPSTREAM
fi
exec caddy run --config /etc/caddy/Caddyfile --adapter caddyfile
