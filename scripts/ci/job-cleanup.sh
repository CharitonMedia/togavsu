#!/bin/bash
# Last step of every job on the LawLab runners: removes what this job left behind.
# Each LawLab runner has its own Docker-in-Docker daemon and runs one job at a time,
# so stopped containers, unused volumes and networks, and dangling images there came
# from this runner's jobs. Running containers, volumes and images still in use, and
# the build cache (cleared nightly) are left alone.
# Temp files: each LawLab job points TMPDIR at the runner's temp folder
# ($RUNNER_TEMP), which the runner empties itself between jobs, so this script
# deletes no files. Never fails the job; each failed operation prints a warning.
set -u
before=$(df -Pk "${RUNNER_TEMP:-/tmp}" | awk 'NR==2{print $4}')

run() {
  local label=$1; shift
  local out
  if ! out=$("$@" 2>&1); then
    echo "::warning title=Job cleanup::${label} failed: $(printf '%s' "$out" | tail -n 1)"
    return 1
  fi
}

run "Removing stopped containers" docker container prune -f || true
run "Removing unused volumes" docker volume prune -af \
  || run "Removing unused volumes (older Docker)" docker volume prune -f || true
run "Removing unused networks" docker network prune -f || true
run "Removing dangling images" docker image prune -f || true

after=$(df -Pk "${RUNNER_TEMP:-/tmp}" | awk 'NR==2{print $4}')
echo "Job cleanup freed $(( (after - before) / 1024 )) MB on this runner."
exit 0
