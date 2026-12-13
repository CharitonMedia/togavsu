#!/bin/bash
# Job-end housekeeping for the dedicated LawLab Docker-in-Docker lanes.
# GitHub removes its own service containers after this step. Postgres services
# use tmpfs; the runner's existing job-start hook handles canceled-job leftovers.
# Do not delete named volumes, tagged images, running containers or build cache.
set -u
warn() { printf '::warning title=Job cleanup::%s\n' "$1"; }
# Fail closed if a runner is moved, renamed, or connected to a different daemon.
if [[ ${RUNNER_ENVIRONMENT:-} != self-hosted || ! ${RUNNER_NAME:-} =~ ^lawlab-togavsu-[1-9][0-9]*$ || ${DOCKER_HOST:-} != unix:///run/dind/docker.sock || -n ${DOCKER_CONTEXT:-} ]]; then
  warn 'Skipping cleanup: not a dedicated LawLab runner socket.'
  exit 0
fi
engine=(docker --host unix:///run/dind/docker.sock)
if ! daemon=$("${engine[@]}" info --format '{{.Name}}' 2>/dev/null) || [[ $daemon != "$RUNNER_NAME" ]]; then
  warn 'Skipping cleanup: Docker daemon identity does not match this runner.'
  exit 0
fi
run() {
  local label=$1; shift
  local out
  if out=$("${engine[@]}" "$@" 2>&1); then
    printf '%s\n%s\n' "$label" "$out"
  else
    warn "$label failed."
  fi
}
run 'Removing stopped containers' container prune -f
# Without --all, Docker 29 prunes only unused anonymous volumes.
run 'Removing unused anonymous volumes' volume prune -f
run 'Removing unused networks' network prune -f
run 'Removing dangling images' image prune -f
exit 0
