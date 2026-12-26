#!/bin/sh
# Run only during maintenance, after verifying/pulling the target release and taking a backup.
# Retain the detached updater-owned core for diagnosis; keep all named volumes.
# Safe to run again after it stops partway: it carries on with no core running.
set -eu

docker=${DOCKER:-docker}
compose() { "$docker" compose "$@"; }
fail() { printf 'Togavsu maintenance: %s\n' "$*" >&2; exit 1; }

# Derive the project from its Caddy service, not from the directory name or a
# search across all of the engine's core containers.
caddy=$(compose "$@" ps --all --quiet caddy)
case "$caddy" in
  ''|*[!0-9a-f]*) fail "expected exactly one existing Caddy service in this Compose project" ;;
esac
project=$("$docker" inspect --format '{{index .Config.Labels "com.docker.compose.project"}}' "$caddy")
case "$project" in
  ''|*[!a-z0-9_-]*) fail "cannot verify the existing Compose project" ;;
esac
network=${project}_default
network_id=$("$docker" network inspect --format '{{.Id}}' "$network")
case "$network_id" in
  ''|*[!0-9a-f]*) fail "cannot identify this project's one default network" ;;
esac
[ "$("$docker" network inspect --format '{{index .Labels "com.docker.compose.project"}}/{{index .Labels "com.docker.compose.network"}}' "$network_id")" = "$project/default" ] \
  || fail "cannot verify this project's default network"
running_core() {
  # Docker's ps network-name filter can partially match other projects.
  # Enumerate member IDs exclusively from this verified network object.
  members=$("$docker" network inspect --format '{{range $id, $_ := .Containers}}{{println $id}}{{end}}' "$network_id") || return 1
  for member in $members; do
    case "$member" in
      *[!0-9a-f]*) return 1 ;;
    esac
    role=$("$docker" inspect --format '{{if .State.Running}}{{index .Config.Labels "togavsu.role"}}{{end}}' "$member") || return 1
    if [ "$role" = core ]; then printf '%s\n' "$member"; fi
  done
}
# The first release ran the optional Laya container by default, on the network Compose
# named <project>_category_model. Laya now sits behind a profile, so "up" leaves that
# container running, and Compose then can't remove the old network under it.
legacy_laya() {
  ids=$("$docker" ps --all --quiet --no-trunc \
    --filter "label=com.docker.compose.project=$project" \
    --filter "label=com.docker.compose.service=laya") || return 1
  for id in $ids; do
    case "$id" in
      *[!0-9a-f]*) return 1 ;;
    esac
    # Docker's filters can match more than was asked for. Read the labels and the
    # network names back from the container itself.
    owner=$("$docker" inspect --format '{{index .Config.Labels "com.docker.compose.project"}}/{{index .Config.Labels "com.docker.compose.service"}}' "$id") || return 1
    [ "$owner" = "$project/laya" ] || continue
    attached=$("$docker" inspect --format '{{range $name, $_ := .NetworkSettings.Networks}}{{println $name}}{{end}}' "$id") || return 1
    for name in $attached; do
      if [ "$name" = "${project}_category_model" ]; then printf '%s\n' "$id"; fi
    done
  done
}

previous=$(running_core) || fail "cannot inspect this project's cores; no changes made"
case "$previous" in
  # An earlier run that failed partway already stopped the core. Carry on from there.
  '') printf 'No core is running for %s. Continuing the maintenance start.\n' "$project" ;;
  *[!0-9a-f]*) fail "expected at most one running core on $network; no changes made" ;;
esac

# Stop the updater and the edge before stopping a serving core that Compose
# may not own. Verify nobody replaced it while we were entering maintenance.
compose "$@" stop supervisor caddy
current=$(running_core) || fail "cannot verify the running core; inspect before continuing"
[ "$current" = "$previous" ] || fail "serving core changed; inspect before continuing"
if [ -n "$previous" ]; then
  "$docker" stop "$previous" >/dev/null
  printf 'Stopped the serving core %s. Its container is kept.\n' "$previous"
  current=$(running_core) || fail "cannot verify the running core; inspect before continuing"
  [ -z "$current" ] || fail "a core is still running; inspect before continuing"
fi

# Remove only the container. Its model folder is a bind mount and no volume is touched.
# To keep using Laya, start it again afterwards with its profile.
old_laya=$(legacy_laya) || fail "cannot inspect this project's Laya container; run this script again after fixing that"
for id in $old_laya; do
  "$docker" stop "$id" >/dev/null || fail "cannot stop the old Laya container $id; run this script again after fixing that"
  "$docker" rm "$id" >/dev/null || fail "cannot remove the old Laya container $id; run this script again after fixing that"
  printf 'Removed the old Laya container %s from %s_category_model. Its model files are untouched.\n' "$id" "$project"
done

# Restore Caddy's Compose-service DNS default without touching its certs,
# the database, the backup volumes, or the retained previous container.
compose "$@" run --rm --no-deps --pull never -T --entrypoint /bin/sh caddy -c 'rm -f /runtime/upstream'

# Installs made before v1.1.0-alpha.1 ran PostgreSQL on Debian. The Togavsu Postgres image
# is Ubuntu, which sorts text by newer rules, so an index on text built under the old ones
# can return wrong results until it is rebuilt. Start the database alone on the new image,
# with the one-shot it waits for and no core, and rebuild every database whose recorded
# sort order version differs from the one this image provides.
compose "$@" up -d --wait --no-build --pull never postgres
stale=$(compose "$@" exec -T postgres psql -U togavsu -d togavsu --set ON_ERROR_STOP=1 -At -c \
  'SELECT datname FROM pg_database WHERE datallowconn AND datcollversion <> pg_database_collation_actual_version(oid) ORDER BY datname') \
  || fail "cannot compare the databases' sort order versions; no core was started. Fix that and run this script again"
# Work a module left prepared keeps its locks, and a rebuild would wait on them for good.
# Only a core settles that work, so stop here, before any rebuild, and say how.
if [ -n "$stale" ]; then
  held=$(compose "$@" exec -T postgres psql -U togavsu -d togavsu --set ON_ERROR_STOP=1 -At -c \
    'SELECT DISTINCT d.datname FROM pg_database d JOIN pg_prepared_xacts x ON x.database = d.datname WHERE d.datallowconn AND d.datcollversion <> pg_database_collation_actual_version(d.oid) ORDER BY 1') \
    || fail "cannot look for prepared work in the databases; no core was started. Fix that and run this script again"
  if [ -n "$held" ]; then
    held=$(printf '%s' "$held" | tr '\n' ' ')
    if [ -n "$previous" ]; then
      fail "unfinished module work is holding locks in: $held. Nothing was rebuilt and no core was started. The core settles that work: run 'docker start $previous', wait a minute, then run this script again"
    fi
    fail "unfinished module work is holding locks in: $held. Nothing was rebuilt and no core was started. The core settles that work: start the core container the earlier run stopped, with 'docker start' and the ID that run printed, wait a minute, then run this script again"
  fi
fi
# The new version is recorded only after the rebuild, so a run that stops here leaves the
# database listed and the next run rebuilds it again. Nothing limits how long this takes.
while IFS= read -r db; do
  [ -n "$db" ] || continue
  # psql quotes the name as an identifier, and PGDATABASE is never read as a connection string.
  printf '%s\n' 'SET statement_timeout = 0;' 'SET lock_timeout = 0;' \
    'REINDEX DATABASE :"db";' 'ALTER DATABASE :"db" REFRESH COLLATION VERSION;' \
    | compose "$@" exec -T -e PGDATABASE="$db" postgres psql -U togavsu -q --set ON_ERROR_STOP=1 --set db="$db" >/dev/null \
    || fail "cannot rebuild the indexes of database $db; no core was started. Fix that and run this script again"
  printf 'Rebuilt the indexes of database %s for the new sort order.\n' "$db"
done <<EOF
$stale
EOF

compose "$@" up -d --wait --no-build --pull never
replacement=$(compose "$@" ps --quiet core)
case "$replacement" in
  ''|*[!0-9a-f]*) fail "expected one Compose core after the maintenance start" ;;
esac
serving=$("$docker" inspect --format '{{.Id}}' "$replacement")
current=$(running_core) || fail "cannot verify the running core after maintenance"
[ "$current" = "$serving" ] || fail "the Compose core is not this project's only running core"
printf 'Only the Compose core is running for %s: %s\n' "$project" "$serving"
