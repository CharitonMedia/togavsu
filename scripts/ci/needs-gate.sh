#!/bin/sh
# Gate for a required check that is made of several parallel jobs (Product CI "Core tests"
# and "Supervisor tests"). NEEDS is the job's toJSON(needs). The check passes only when
# every job it needs passed. On a failure it prints each failed job's link and the end of
# its log, so the reason shows on the required check itself, not only on the shard.
# GATE_JOBS: an extended regex for the names of the jobs behind this check.
set -eu
# Scope is a routing decision. It can be skipped on normal product runs.
test_jobs=$(printf '%s\n' "$NEEDS" | jq 'del(.scope)')
printf '%s\n' "$test_jobs" | jq -r 'to_entries[] | "\(.key): \(.value.result)"'
if printf '%s\n' "$test_jobs" | jq -e 'length > 0 and all(.[]; .result == "success")' >/dev/null; then
  echo "every job passed"
  exit 0
fi
gh api "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/attempts/$GITHUB_RUN_ATTEMPT/jobs?per_page=100" \
  --jq '.jobs[] | select(.conclusion != null and .conclusion != "success" and .conclusion != "skipped") | "\(.id)\t\(.name)\t\(.html_url)"' \
  2>/dev/null | grep -E "	(${GATE_JOBS})" | while IFS='	' read -r id name url; do
  echo
  echo "=== $name failed: $url"
  gh api "repos/$GITHUB_REPOSITORY/actions/jobs/$id/logs" 2>/dev/null | sed 's/^[0-9T:.-]*Z //' | grep -v '^##\[' | tail -n 80 || echo "(log not readable)"
done || true
echo "a job behind this check did not pass" >&2
exit 1
