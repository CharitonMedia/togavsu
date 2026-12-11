#!/bin/bash
# Last step of every job on the LawLab runners: removes what this job left behind.
# Each LawLab runner has its own Docker-in-Docker daemon and its own /tmp and runs
# one job at a time, so the leftovers here came from this runner's jobs. Running
# containers, volumes and images still in use, the build cache (cleared nightly)
# and the runner's own sockets in /tmp are left alone. Never fails the job.
set -u
before=$(df -Pk /tmp | awk 'NR==2{print $4}')
docker container prune -f >/dev/null 2>&1 || true
docker volume prune -af >/dev/null 2>&1 || docker volume prune -f >/dev/null 2>&1 || true
docker network prune -f >/dev/null 2>&1 || true
docker image prune -f >/dev/null 2>&1 || true
# /tmp entries made since this job began (the runner writes the event file at job start).
if [ -f "${GITHUB_EVENT_PATH:-}" ]; then
  find /tmp -mindepth 1 -maxdepth 1 -newer "$GITHUB_EVENT_PATH" \
    ! -name 'clr-debug-pipe-*' ! -name 'dotnet-diagnostic-*' -print0 2>/dev/null |
    while IFS= read -r -d '' p; do
      rm -rf -- "$p" 2>/dev/null || sudo -n rm -rf -- "$p" 2>/dev/null || true
    done
fi
after=$(df -Pk /tmp | awk 'NR==2{print $4}')
echo "Job cleanup freed $(( (after - before) / 1024 )) MB on this runner."
exit 0
