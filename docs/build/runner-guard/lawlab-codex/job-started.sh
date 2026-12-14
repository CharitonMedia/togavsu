#!/usr/bin/env bash
# Runs before every job on the LawLab Codex builder runner, which holds Patrick's Codex sign-in.
# Same pattern as the LawLab review runner's guard (/opt/togavsu-lawlab-guard/job-started.sh) and the
# Render-1 review runners (docs/build/runner-guard/README.md): only the Lane agent workflow, dispatched fresh
# from current main by pattalkslaw-del with worker codex, may run here.
set -euo pipefail

deny() {
  echo "LawLab Codex runner guard refused this job: $1"
  # A failed hook alone still lets steps marked always() run, so end this job's Runner.Worker first.
  local pid=$$ comm
  while pid=$(ps -o ppid= -p "$pid" 2>/dev/null | tr -d ' ') && [ -n "$pid" ] && [ "$pid" -gt 1 ]; do
    comm=$(ps -o comm= -p "$pid" 2>/dev/null || true)
    if [ "$comm" = Runner.Worker ]; then
      kill -KILL "$pid" 2>/dev/null || true
      break
    fi
  done
  exit 1
}

# Any unexpected error before the job is approved goes through deny too.
set -E
trap 'deny "guard error at line $LINENO"' ERR

repo=CharitonMedia/togavsu
[ "${GITHUB_REPOSITORY:-}" = "$repo" ] || deny "repository ${GITHUB_REPOSITORY:-unset}"
[ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] || deny "event is not workflow_dispatch"
[ "${GITHUB_REF:-}" = refs/heads/main ] || deny "dispatch is not on main"
[ "${GITHUB_WORKFLOW_REF:-}" = "$repo/.github/workflows/lane-agent.yml@refs/heads/main" ] \
  || deny "workflow is not the Lane agent"
[ "${GITHUB_ACTOR:-}" = pattalkslaw-del ] || deny "dispatcher is not authorized"
[ "${GITHUB_TRIGGERING_ACTOR:-}" = pattalkslaw-del ] || deny "rerun by another account"
[ "${GITHUB_RUN_ATTEMPT:-}" = 1 ] || deny "dispatch a fresh lane instead of rerunning"
worker=$(jq -er '.inputs.worker' "${GITHUB_EVENT_PATH:-/nonexistent}") || deny "cannot read the dispatch inputs"
[ "$worker" = codex ] || deny "worker is not codex"

# Pin the whole job, including the workflow's own steps, to trusted main.
trusted=$(git ls-remote "https://github.com/$repo.git" refs/heads/main | cut -f1)
[[ "$trusted" =~ ^[0-9a-f]{40}$ ]] || deny "cannot resolve main"
[ "${GITHUB_WORKFLOW_SHA:-}" = "$trusted" ] || deny "workflow revision differs from current main"
echo "LawLab Codex runner guard: trusted main dispatch"

# Approved. Housekeeping below never refuses the job.
trap - ERR
set +e
sudo chown -R runner:runner /work 2>/dev/null
sudo chmod 1777 /tmp
# Keep only the sign-in: sessions, logs and any config a run left behind are cleared before each job.
find /codex-home -mindepth 1 -maxdepth 1 ! -name auth.json -exec rm -rf -- {} + 2>/dev/null
ids=$(docker ps -aq 2>/dev/null)
[ -n "$ids" ] && docker rm -f $ids >/dev/null 2>&1
docker network prune -f >/dev/null 2>&1
if [ "${DOCKER_HOST:-}" = unix:///run/dind/docker.sock ] && [ "$(docker info --format '{{.Name}}' 2>/dev/null)" = "$RUNNER_NAME" ]; then
  docker builder prune -af --keep-storage 4GB 2>/dev/null | tail -1
  docker image prune -af --filter until=2h 2>/dev/null | tail -1
fi
exit 0
