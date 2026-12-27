#!/bin/sh
# Validate bind address and host ports before docker compose up.
set -eu
dir=$(CDPATH= cd -- "$(dirname "$0")" && pwd)
if command -v python3 >/dev/null 2>&1; then
  exec python3 "$dir/preflight.py" "$@"
fi
if command -v python >/dev/null 2>&1; then
  exec python "$dir/preflight.py" "$@"
fi
echo "preflight needs Python 3 to check TOGAVSU_BIND_ADDRESS, TOGAVSU_HTTP_PORT and TOGAVSU_HTTPS_PORT" >&2
exit 2
