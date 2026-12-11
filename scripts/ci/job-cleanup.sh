#!/bin/bash
# Last step of every job on the LawLab runners: removes what this job left behind.
# Each LawLab runner has its own Docker-in-Docker daemon and its own /tmp and runs
# one job at a time, so the leftovers here came from this runner's jobs. Running
# containers, volumes and images still in use, the build cache (cleared nightly)
# and the runner's sockets and pipes in /tmp are left alone. Never fails the job.
set -u
before=$(df -Pk /tmp | awk 'NR==2{print $4}')
docker container prune -f >/dev/null 2>&1 || true
docker volume prune -af >/dev/null 2>&1 || docker volume prune -f >/dev/null 2>&1 || true
docker network prune -f >/dev/null 2>&1 || true
docker image prune -f >/dev/null 2>&1 || true

# /tmp: remove top-level entries created (birth time, not modification time) after
# this job began, plus entries created and last changed more than a day ago, which
# a cancelled job left behind. The runner writes the event file at job start.
# Hidden entries, sockets, pipes and entries without a birth time are kept.
start=$(stat -c %W "${GITHUB_EVENT_PATH:-/nonexistent}" 2>/dev/null || echo 0)
day_ago=$(( $(date +%s) - 86400 ))
if [ "$start" -gt 0 ]; then
  for p in /tmp/*; do
    [ -e "$p" ] || continue
    if [ -S "$p" ] || [ -p "$p" ]; then continue; fi
    born=$(stat -c %W "$p" 2>/dev/null || echo 0)
    changed=$(stat -c %Y "$p" 2>/dev/null || echo 0)
    [ "$born" -gt 0 ] || continue
    if [ "$born" -ge "$start" ] || { [ "$born" -lt "$day_ago" ] && [ "$changed" -lt "$day_ago" ]; }; then
      rm -rf -- "$p" 2>/dev/null || sudo -n rm -rf -- "$p" 2>/dev/null || true
    fi
  done
fi
after=$(df -Pk /tmp | awk 'NR==2{print $4}')
echo "Job cleanup freed $(( (after - before) / 1024 )) MB on this runner."
exit 0
