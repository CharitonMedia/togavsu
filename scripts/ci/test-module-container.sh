#!/bin/sh
# Module container integration (PRD 6, 9.3): builds the Matter Clock sample image,
# publishes it to a throwaway local registry so it has a registry digest, drops the
# local copy so the supervisor really pulls by digest, then runs
# TestModuleContainerOnDocker: core supervisor client -> supervisor API -> Docker,
# and TestModuleDataBackupRestoreOnDocker: a module's rows in a throwaway Postgres 17
# and its data volume through one real backup and restore.
# Needs a Docker engine; uses synthetic secrets and rows only.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
cd "$root"
port=${TOGAVSU_IT_REGISTRY_PORT:-5055}
reg=togavsu-it-registry-$$
net=togavsu-it-net-$$
pg=togavsu-it-pg-$$
repo=localhost:$port/togavsu-matter-clock
if [ "${TOGAVSU_RELEASE_ACCEPTANCE:-0}" = 1 ]; then
  . "$root/scripts/ci/local-docker-socket.sh"
  DOCKER_SOCKET=$(local_docker_socket docker)
  export DOCKER_SOCKET
  installed=$(docker ps -aq --filter label=togavsu.module=matter-clock)
  if [ -n "$installed" ] || docker container inspect togavsu-mod-matter-clock >/dev/null 2>&1; then
    echo "Release acceptance requires an engine without an existing Matter Clock container" >&2
    exit 1
  fi
fi
cleanup() {
  docker ps -aq --filter "network=$net" --filter label=togavsu.module=matter-clock | xargs -r docker rm -f >/dev/null 2>&1 || true
  docker rm -f "$reg" >/dev/null 2>&1 || true
  docker rm -f "$pg" >/dev/null 2>&1 || true
  docker network rm "$net" >/dev/null 2>&1 || true
}
trap cleanup EXIT
docker network create "$net" >/dev/null
docker run -d --name "$reg" -p "127.0.0.1:$port:5000" registry:2 >/dev/null
docker pull -q busybox:1.36 >/dev/null
docker pull -q postgres:17 >/dev/null
docker run -d --name "$pg" --network none -e POSTGRES_USER=togavsu -e POSTGRES_PASSWORD=synthetic-postgres-password \
  -e POSTGRES_DB=togavsu postgres:17 >/dev/null
docker build -q -f examples/matter-clock/Dockerfile -t "$repo:it" . >/dev/null
i=0
until docker push -q "$repo:it" >/dev/null 2>&1; do
  i=$((i + 1))
  [ "$i" -lt 20 ] || { echo "registry did not accept the push" >&2; exit 1; }
  sleep 1
done
digest=$(docker image inspect "$repo:it" --format '{{range .RepoDigests}}{{println .}}{{end}}' | grep "^$repo@" | head -n1 | cut -d@ -f2)
[ -n "$digest" ] || { echo "no registry digest for $repo:it" >&2; exit 1; }
docker image rm -f "$repo:it" "$repo@$digest" >/dev/null 2>&1 || true
# The image's first start runs its init scripts on a socket only, then restarts on
# TCP; the test connects over 127.0.0.1, so wait for that while the container runs.
until docker exec "$pg" psql -X -q -d "postgres://togavsu:synthetic-postgres-password@127.0.0.1:5432/togavsu" -c 'SELECT 1' >/dev/null 2>&1; do
  [ "$(docker inspect --format '{{.State.Running}}' "$pg")" = true ] || { docker logs "$pg" >&2; echo "Postgres stopped" >&2; exit 1; }
  sleep 1
done
TOGAVSU_MODULE_IT_IMAGE=$repo TOGAVSU_MODULE_IT_DIGEST=$digest TOGAVSU_MODULE_IT_NETWORK=$net TOGAVSU_MODULE_IT_POSTGRES=$pg \
  go test -count=1 -timeout 0 -v -run '^(TestModuleContainerOnDocker|TestModuleDataBackupRestoreOnDocker)$' ./internal/modules/
