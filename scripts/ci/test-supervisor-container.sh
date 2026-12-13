#!/bin/sh
# Run the supervisor tests (scripts/ci/test-supervisor.sh) inside the supervisor test image, which
# has sudo, sshd, a non-root user and the Docker CLI, so every supervisor test runs for real
# instead of depending on what the host happens to have. The checkout is mounted at the same path
# and the host network and Docker socket are shared, so the Docker-backed tests see the same paths
# and loopback ports the engine does.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
docker=${DOCKER:-docker}
image=togavsu-supervisor-test:local
"$docker" build -q -f "$root/scripts/ci/supervisor-test-image/Dockerfile" -t "$image" "$root/scripts/ci" >/dev/null
socket=/var/run/docker.sock
set -- --rm --network host -v "$root:$root" -w "$root"
if [ -S "$socket" ]; then
  set -- "$@" -v "$socket:$socket"
fi
if [ -n "${TOGAVSU_IT_REGISTRY_PORT:-}" ]; then
  set -- "$@" -e TOGAVSU_IT_REGISTRY_PORT
fi
exec "$docker" run "$@" "$image" sh scripts/ci/test-supervisor.sh
