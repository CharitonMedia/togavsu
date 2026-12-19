#!/usr/bin/env bash
# Job-started hook for the render-1-codex GitHub Actions runner.
#
# This runner runs as togavsu-review, an account that exists only for this
# review and holds its own Codex sign-in on Patrick's ChatGPT account.
# It must only ever run the two Togavsu review workflows, exactly as they are
# on main, so a pull request cannot put its own code on Render-1. Any job that
# doesn't pass these checks fails before its first step.
#
# Extra allowed workflow-file hashes (sha256, one per line) can go in
# allowed-workflows.sha256 next to this file, for bootstrapping a change to the
# review workflow itself. Keep that file empty otherwise.
set -euo pipefail

deny() {
  echo "Render-1 runner guard refused this job: $1"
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

wref=${GITHUB_WORKFLOW_REF:-}
wsha=${GITHUB_WORKFLOW_SHA:-}
path=${wref#"$repo/"}
path=${path%%@*}

case "${GITHUB_EVENT_NAME:-}:$path" in
  pull_request:.github/workflows/codex-checkpoint.yml)
    : ;; # Pull requests into any branch are reviewed; the workflow file must still match main.
  workflow_dispatch:.github/workflows/module-checkpoint.yml)
    [ "${GITHUB_REF:-}" = refs/heads/main ] || deny "dispatch is not on main" ;;
  *)
    deny "workflow $path on ${GITHUB_EVENT_NAME:-unset} is not allowed here" ;;
esac

[[ "$wsha" =~ ^[0-9a-f]{40}$ ]] || deny "missing workflow revision"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
git -C "$tmp" init -q
url="https://github.com/$repo.git"

git -C "$tmp" fetch -q --depth 1 --no-tags "$url" "$wsha" || deny "cannot fetch workflow revision"
got=$(git -C "$tmp" show "FETCH_HEAD:$path" | sha256sum | cut -d' ' -f1)

git -C "$tmp" fetch -q --depth 1 --no-tags "$url" refs/heads/main || deny "cannot fetch main"
want=$(git -C "$tmp" show "FETCH_HEAD:$path" 2>/dev/null | sha256sum | cut -d' ' -f1)

if [ "$got" = "$want" ]; then
  echo "Render-1 runner guard: $path matches main"
  exit 0
fi
allow="$(dirname "$(readlink -f "$0")")/allowed-workflows.sha256"
if [ -f "$allow" ] && grep -qx "$got" "$allow"; then
  echo "Render-1 runner guard: $path is on the local allow list"
  exit 0
fi
deny "$path differs from main"
