#!/usr/bin/env bash
# The togavsu-postgres image (deploy/postgres/Dockerfile) on a real Docker engine:
# what ships in it, a first start from an empty volume, and data that survives a restart
# and a new container. Synthetic data only; the password is made up at run time.
#
# Env: TOGAVSU_POSTGRES_IMAGE tests an image that is already built (default: build
# togavsu-postgres:local from this tree). DOCKER names the docker program.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
docker=${DOCKER:-docker}
image=${TOGAVSU_POSTGRES_IMAGE:-}
if [ -z "$image" ]; then
  image=togavsu-postgres:local
  "$docker" build -q -f "$root/deploy/postgres/Dockerfile" -t "$image" "$root" >/dev/null
fi
name=togavsu-pg-image-$$
net=$name-net
data=$name-data
secrets=$name-secrets
work=$(mktemp -d)
fail() { echo "FAIL postgres-image: $*" >&2; exit 1; }
cleanup() {
  status=$?
  if [ "$status" -ne 0 ]; then
    "$docker" logs --tail 60 "$name" >&2 2>/dev/null || true
  fi
  "$docker" rm -f "$name" "$name-nopass" >/dev/null 2>&1 || true
  "$docker" volume rm -f "$data" "$secrets" >/dev/null 2>&1 || true
  "$docker" network rm "$net" >/dev/null 2>&1 || true
  rm -rf "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# --- what ships.
"$docker" run --rm --network none "$image" sh -eu -c '
  . /etc/os-release
  [ "$ID" = ubuntu ] && [ "$VERSION_ID" = 26.04 ] || { echo "not Ubuntu 26.04: $ID $VERSION_ID" >&2; exit 1; }
  postgres --version | grep -Eq "^postgres \(PostgreSQL\) 17\." || { echo "not PostgreSQL 17" >&2; exit 1; }
  for tool in pg_isready psql pg_dump initdb pg_ctl setpriv; do
    command -v "$tool" >/dev/null || { echo "missing $tool" >&2; exit 1; }
  done
  for gone in gosu gpg pebble curl; do
    if command -v "$gone" >/dev/null; then echo "$gone is in the image" >&2; exit 1; fi
  done
  [ ! -e /usr/bin/pebble ] || { echo "/usr/bin/pebble is in the image" >&2; exit 1; }
  [ "$(id -u postgres):$(id -g postgres)" = 999:999 ] || { echo "postgres is not 999:999" >&2; exit 1; }
  [ "$PGDATA" = /var/lib/postgresql/data ] || { echo "PGDATA is $PGDATA" >&2; exit 1; }
  lic=/usr/share/licenses/togavsu
  for file in LICENSE NOTICE LICENSE-SUMMARY.md sbom-packages.txt third-party/SOURCE-OFFER.md \
              third-party/docker-postgres/LICENSE third-party/docker-postgres/AUTHORS; do
    [ -s "$lic/$file" ] || { echo "missing $lic/$file" >&2; exit 1; }
  done
  grep -Fq "Docker PostgreSQL Authors" "$lic/third-party/docker-postgres/LICENSE"
  grep -Fq "Permission is hereby granted, free of charge" "$lic/third-party/docker-postgres/LICENSE"
  grep -Fq "Docker PostgreSQL Authors" /usr/local/bin/docker-entrypoint.sh
  grep -Eq "^postgresql-17[[:space:]].*pgdg" "$lic/sbom-packages.txt" || { echo "postgresql-17 is not from the PostgreSQL apt repository" >&2; exit 1; }
  grep -q "^libc6" "$lic/sbom-packages.txt"
  [ ! -e "$lic/sbom-debian.txt" ]
  test -s /usr/share/doc/postgresql-17/copyright
'
echo "PASS postgres-image: Ubuntu 26.04, PostgreSQL 17 from the PostgreSQL apt repository, licenses and package list present; no gosu, gnupg, curl or pebble"

# --- a first start from empty volumes.
"$docker" network create "$net" >/dev/null
"$docker" volume create "$data" >/dev/null
"$docker" volume create "$secrets" >/dev/null
# The password file the way deploy/bootstrap/bootstrap-secrets.sh leaves it: root:999, 0640.
"$docker" run --rm --network none -u 0 -v "$secrets:/pgsecrets" --entrypoint /bin/sh "$image" -eu -c '
  umask 077
  od -An -tx1 -N 24 /dev/urandom | tr -d " \n" > /pgsecrets/postgres_password
  chown root:999 /pgsecrets /pgsecrets/postgres_password
  chmod 750 /pgsecrets
  chmod 640 /pgsecrets/postgres_password'
mkdir "$work/initdb"
printf 'CREATE TABLE initdb_sql (n int);\nINSERT INTO initdb_sql VALUES (1);\n' > "$work/initdb/10-table.sql"
printf 'psql -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "CREATE TABLE initdb_sh (n int)"\n' > "$work/initdb/20-table.sh"
chmod -R a+rX "$work/initdb"
start() {
  "$docker" run -d --name "$name" --network "$net" --network-alias pg \
    -e POSTGRES_USER=togavsu -e POSTGRES_DB=togavsu -e POSTGRES_PASSWORD_FILE=/pgsecrets/postgres_password \
    -v "$data:/var/lib/postgresql/data" -v "$secrets:/pgsecrets:ro" \
    -v "$work/initdb:/docker-entrypoint-initdb.d:ro" \
    --health-cmd 'pg_isready -h 127.0.0.1 -U togavsu -d togavsu' --health-interval 2s --health-retries 30 \
    "$image" postgres -c max_connections=100 -c max_prepared_transactions=100 >/dev/null
}
ready() {
  local i=0
  until [ "$("$docker" inspect --format '{{.State.Health.Status}}' "$name")" = healthy ]; do
    i=$((i + 1))
    [ "$i" -lt 90 ] || fail "postgres did not become healthy"
    [ "$("$docker" inspect --format '{{.State.Running}}' "$name")" = true ] || fail "postgres stopped during start"
    sleep 1
  done
}
# A second container on the same network, logging in over TCP with the password file.
client() {
  "$docker" run --rm -i --network "$net" -v "$secrets:/pgsecrets:ro" --entrypoint /bin/sh "$image" -eu -c '
    PGPASSWORD=$(tr -d "\n" < /pgsecrets/postgres_password); export PGPASSWORD
    exec psql -v ON_ERROR_STOP=1 -h pg -U togavsu -d togavsu -At "$@"' sh "$@"
}
left=$("$docker" run --rm --network none -u 0 -v "$data:/d" --entrypoint /bin/sh "$image" -c 'find /d -mindepth 1 | wc -l')
[ "$left" = 0 ] || fail "the data volume is not empty before the first start"
start
ready
[ "$(client -c 'SELECT current_user, current_database()')" = 'togavsu|togavsu' ] || fail "cannot log in as togavsu over TCP"
[ "$(client -c 'SELECT rolsuper FROM pg_roles WHERE rolname = current_user')" = t ] || fail "POSTGRES_USER is not the superuser"
[ "$(client -c 'SHOW server_version_num' | cut -c1-2)" = 17 ] || fail "the server is not PostgreSQL 17"
[ "$(client -c 'SHOW max_prepared_transactions')" = 100 ] || fail "command-line settings did not reach the server"
[ "$(client -c 'SHOW data_directory')" = /var/lib/postgresql/data ] || fail "wrong data directory"
[ "$(client -c 'SELECT datcollate FROM pg_database WHERE datname = current_database()')" = en_US.utf8 ] || fail "the database collation is not en_US.utf8"
[ "$(client -c 'SELECT n FROM initdb_sql')" = 1 ] || fail "/docker-entrypoint-initdb.d/*.sql did not run"
[ "$(client -c "SELECT to_regclass('initdb_sh') IS NOT NULL")" = t ] || fail "/docker-entrypoint-initdb.d/*.sh did not run"
# The server process runs as postgres, never root.
[ "$("$docker" exec "$name" sh -c 'stat -c %u /proc/1')" = 999 ] || fail "the server does not run as the postgres user"
# A wrong password is refused over the network.
if "$docker" run --rm --network "$net" -e PGPASSWORD=wrong-synthetic-value --entrypoint psql "$image" \
    -h pg -U togavsu -d togavsu -Atc 'SELECT 1' >/dev/null 2>&1; then
  fail "a wrong password logged in"
fi
echo "PASS postgres-image: first start from an empty volume; POSTGRES_USER, POSTGRES_DB, POSTGRES_PASSWORD_FILE and /docker-entrypoint-initdb.d honoured; pg_isready healthy; server runs as postgres; wrong password refused"

# --- data survives a restart, a clean stop and a new container on the same volume.
client -c 'CREATE TABLE kept (note text)' -c "INSERT INTO kept VALUES ('before restart')" >/dev/null
"$docker" restart "$name" >/dev/null
ready
[ "$(client -c 'SELECT note FROM kept')" = 'before restart' ] || fail "the row did not survive a restart"
"$docker" stop -t 60 "$name" >/dev/null
[ "$("$docker" inspect --format '{{.State.ExitCode}}' "$name")" = 0 ] || fail "postgres did not stop cleanly"
# Read the log from a file: grep -q stops at the first match, and under pipefail a docker logs
# that is still writing then fails the pipeline.
"$docker" logs "$name" > "$work/stop.log" 2>&1
grep -q 'database system is shut down' "$work/stop.log" || fail "no clean shutdown in the log"
"$docker" rm "$name" >/dev/null
start
ready
[ "$(client -c 'SELECT note FROM kept')" = 'before restart' ] || fail "the row did not survive a new container"
[ "$(client -c 'SELECT count(*) FROM initdb_sql')" = 1 ] || fail "init scripts ran again on an existing database"
"$docker" logs "$name" > "$work/again.log" 2>&1
grep -q 'Skipping initialization' "$work/again.log" || fail "an existing database was initialized again"
echo "PASS postgres-image: data survives a restart, a clean stop and a new container on the same volume; init scripts do not run twice"

# --- no password, no database.
if "$docker" run --name "$name-nopass" --network none -e POSTGRES_USER=togavsu "$image" >"$work/nopass.log" 2>&1; then
  fail "started without a password"
fi
grep -q 'superuser password is not specified' "$work/nopass.log" || fail "missing the no-password refusal: $(cat "$work/nopass.log")"
echo "PASS postgres-image: an empty volume with no password is refused"
