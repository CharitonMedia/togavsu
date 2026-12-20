#!/bin/sh
# Gate for a required check that is made of several parallel jobs (Product CI "Core tests"
# and "Supervisor tests"). NEEDS is the job's toJSON(needs). The check passes only when
# every job it needs passed. On a failure it prints each failed job's link and the end of
# its log, so the reason shows on the required check itself, not only on the shard.
# GATE_JOBS: an extended regex for the names of the jobs behind this check.
set -eu
# Accept a skipped component only when this run's routing excludes it.
test_jobs=$(printf '%s\n' "$NEEDS" | jq --arg scope "${SKIP_SUITES:-}" '
  def omitted($suite): $scope | contains("," + $suite + ",");
  del(.scope)
  | with_entries(select((.value.result == "skipped" and
      ((.key == "supervisor-suite" and omitted("supervisor"))
      or (.key == "supervisor-checks" and omitted("supervisor") and omitted("ui"))
      or (.key == "core-race" and omitted("race"))
      or (.key == "core-image-cases" and omitted("image"))
      or ((.key == "supervisor-update-load" or .key == "core-first-run")
          and omitted("extended")))) | not))')
if ! printf '%s\n' "$NEEDS" | jq -e '.scope.result == "success"' >/dev/null; then
  echo "Product test routing did not complete" >&2
  exit 1
fi
printf '%s\n' "$test_jobs" | jq -r 'to_entries[] | "\(.key): \(.value.result)"'
if printf '%s\n' "$test_jobs" | jq -e 'all(.[]; .result == "success")' >/dev/null; then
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
