#!/bin/sh
# Turns on prepared transactions in CI's Postgres service containers, which take no
# command line. Togavsu commits module work that changes both the core and a module
# schema with two-phase commit (internal/modules/twophase.go), so its tests need
# max_prepared_transactions above 0. Both settings are written so they stay paired, as
# in compose.yaml. Pass each service container's id; each restarts once.
set -eu
docker=${DOCKER:-docker}
[ "$#" -gt 0 ] || { echo "usage: $0 container-id..." >&2; exit 2; }
for id in "$@"; do
  "$docker" exec "$id" psql -v ON_ERROR_STOP=1 -U togavsu -d togavsu -c "ALTER SYSTEM SET max_connections = 100"
  "$docker" exec "$id" psql -v ON_ERROR_STOP=1 -U togavsu -d togavsu -c "ALTER SYSTEM SET max_prepared_transactions = 100"
  "$docker" restart "$id" >/dev/null
  until "$docker" exec "$id" pg_isready -U togavsu -d togavsu -h 127.0.0.1 >/dev/null 2>&1; do
    sleep 1
  done
  got=$("$docker" exec "$id" psql -U togavsu -d togavsu -Atc "SHOW max_prepared_transactions")
  [ "$got" = "100" ] || { echo "max_prepared_transactions is $got in $id" >&2; exit 1; }
  echo "prepared transactions on in $id"
done
