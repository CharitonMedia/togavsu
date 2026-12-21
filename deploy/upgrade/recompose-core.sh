#!/bin/sh
# Run only during maintenance, after verifying/pulling the target release and taking a backup.
# Retain the detached updater-owned core for diagnosis; keep all named volumes.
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
previous=$(running_core) || fail "cannot inspect this project's cores; no changes made"
case "$previous" in
  ''|*[!0-9a-f]*) fail "expected one running core on $network; no changes made" ;;
esac

# Stop the updater and the edge before stopping a serving core that Compose
# may not own. Verify nobody replaced it while we were entering maintenance.
compose "$@" stop supervisor caddy
current=$(running_core) || fail "cannot verify the running core; inspect before continuing"
[ "$current" = "$previous" ] || fail "serving core changed; inspect before continuing"
"$docker" stop "$previous" >/dev/null
current=$(running_core) || fail "cannot verify the running core; inspect before continuing"
[ -z "$current" ] || fail "a core is still running; inspect before continuing"

# Restore Caddy's Compose-service DNS default without touching its certs,
# the database, the backup volumes, or the retained previous container.
compose "$@" run --rm --no-deps --pull never -T --entrypoint /bin/sh caddy -c 'rm -f /runtime/upstream'
compose "$@" up -d --wait --no-build --pull never
replacement=$(compose "$@" ps --quiet core)
case "$replacement" in
  ''|*[!0-9a-f]*) fail "expected one Compose core after the maintenance start" ;;
esac
serving=$("$docker" inspect --format '{{.Id}}' "$replacement")
current=$(running_core) || fail "cannot verify the running core after maintenance"
[ "$current" = "$serving" ] || fail "the Compose core is not this project's only running core"
printf 'Only the Compose core is running for %s: %s\n' "$project" "$serving"
