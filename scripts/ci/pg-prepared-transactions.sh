#!/bin/sh
# Turns on prepared transactions in CI's Postgres service containers, which take no
# command line. Togavsu commits module work that changes both the core and a module
# schema with two-phase commit (internal/modules/twophase.go), so its tests need
# max_prepared_transactions above 0. Both settings are written so they stay paired, as
# in compose.yaml. Pass each service container's id; each restarts once.
# PGDATA must be a persistent (job-scoped) volume, not tmpfs: Docker restart
# clears tmpfs and would lose postgresql.auto.conf and the settings.
set -eu
docker=${DOCKER:-docker}
[ "$#" -gt 0 ] || { echo "usage: $0 container-id..." >&2; exit 2; }
for id in "$@"; do
  "$docker" exec "$id" psql -v ON_ERROR_STOP=1 -U togavsu -d togavsu -c "ALTER SYSTEM SET max_connections = 100"
  "$docker" exec "$id" psql -v ON_ERROR_STOP=1 -U togavsu -d togavsu -c "ALTER SYSTEM SET max_prepared_transactions = 100"
  "$docker" restart "$id" >/dev/null
  attempts=0
  until "$docker" exec "$id" pg_isready -U togavsu -d togavsu -h 127.0.0.1 >/dev/null 2>&1; do
    attempts=$((attempts + 1))
    [ "$attempts" -lt 60 ] || { echo "Postgres did not become ready in $id" >&2; exit 1; }
    sleep 1
  done
  got=$("$docker" exec "$id" psql -U togavsu -d togavsu -Atc "SHOW max_prepared_transactions")
  [ "$got" = "100" ] || { echo "max_prepared_transactions is $got in $id" >&2; exit 1; }
  echo "prepared transactions on in $id"
done
