#!/bin/sh
# Run the supervisor tests (scripts/ci/test-supervisor.sh) inside the supervisor test image, which
# has sudo, sshd, a non-root user and the Docker CLI, so every supervisor test runs for real
# instead of depending on what the host happens to have. The checkout is mounted at the same path
# and the host network and Docker socket are shared, so the Docker-backed tests see the same paths
# and loopback ports the engine does. `test-supervisor-container.sh SHARD TOTAL` runs one shard.
set -eu
shard_args="${1:-} ${2:-}"
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
docker=${DOCKER:-docker}
image=togavsu-supervisor-test:local
socket=/var/run/docker.sock
set -- --rm --network host -v "$root:$root" -w "$root"
if [ "${TOGAVSU_RELEASE_ACCEPTANCE:-0}" = 1 ]; then
  . "$root/scripts/ci/local-docker-socket.sh"
  selected_socket=$(local_docker_socket "$docker")
  engine_id=$("$docker" info --format '{{.ID}}')
  if [ -z "$engine_id" ]; then
    echo "Could not identify the Docker engine for release acceptance" >&2
    exit 1
  fi
  set -- "$@" --mount "type=bind,source=$selected_socket,target=$socket" \
    -e "DOCKER_HOST=unix://$socket" -e TOGAVSU_RELEASE_ACCEPTANCE=1 -e "TOGAVSU_TEST_DOCKER_ID=$engine_id"
elif [ -S "$socket" ]; then
  set -- "$@" -v "$socket:$socket"
fi
if [ -n "${TOGAVSU_IT_REGISTRY_PORT:-}" ]; then
  set -- "$@" -e TOGAVSU_IT_REGISTRY_PORT
fi
"$docker" build -q -f "$root/scripts/ci/supervisor-test-image/Dockerfile" -t "$image" "$root/scripts/ci" >/dev/null
# Unquoted: no words when no shard was asked for.
exec "$docker" run "$@" "$image" sh scripts/ci/test-supervisor.sh $shard_args
