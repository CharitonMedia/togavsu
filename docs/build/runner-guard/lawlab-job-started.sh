#!/usr/bin/env bash
# Installed root-owned on the dedicated LawLab review runner.
set -euo pipefail

deny() {
  echo "LawLab review runner guard refused this job: $1"
  # A failed hook alone still lets steps marked always() run, so end this job's
  # Runner.Worker process before any step can start. The runner service keeps
  # running and takes the next job as usual.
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

workflow_ref="$repo/.github/workflows/lawlab-checkpoint.yml@refs/heads/main"
[ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] || deny "event is not workflow_dispatch"
[ "${GITHUB_REF:-}" = refs/heads/main ] || deny "dispatch is not on main"
[ "${GITHUB_WORKFLOW_REF:-}" = "$workflow_ref" ] || deny "workflow is not the LawLab checkpoint"
[ "${GITHUB_ACTOR:-}" = pattalkslaw-del ] || deny "dispatcher is not authorized"
[ "${GITHUB_RUN_ATTEMPT:-}" = 1 ] || deny "dispatch a fresh review instead of rerunning"

# Pin the whole checkout, including the workflow's scripts, to trusted main.
trusted=$(git ls-remote "https://github.com/$repo.git" refs/heads/main | cut -f1)
[[ "$trusted" =~ ^[0-9a-f]{40}$ ]] || deny "cannot resolve main"
[ "${GITHUB_WORKFLOW_SHA:-}" = "$trusted" ] || deny "workflow revision differs from current main"
echo "LawLab review runner guard: trusted main dispatch"
