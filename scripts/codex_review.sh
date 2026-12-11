#!/usr/bin/env bash
# Runs the independent Codex checkpoint review on the Render-1 self-hosted
# runner, signed in through Patrick's ChatGPT account (never an API key).
#
# Usage: scripts/codex_review.sh <prompt-file> <out-dir>
#
# Run from the workspace root: the trusted base checkout, with the candidate
# checkout in candidate/, review.diff and review-context.json beside it.
# Writes <out-dir>/review-result.json only when Codex returned a result and it
# holds nothing shaped like a credential.
set -uo pipefail

prompt_file=$1
out_dir=$2
codex_bin=${CODEX_BIN:-$HOME/.local/bin/codex}
raw="$out_dir/codex-raw-result.json"
log="$out_dir/codex.log"

mkdir -p "$out_dir"
rm -f "$raw" "$out_dir/review-result.json"

# Read-only sandbox: shell commands Codex runs can read files but cannot
# write, reach the network or run candidate code with side effects. Personal
# config, rules, MCP servers, apps, plugins and hooks stay out of the review.
"$codex_bin" exec \
  --ephemeral \
  --ignore-user-config \
  --ignore-rules \
  --skip-git-repo-check \
  --sandbox read-only \
  --disable apps \
  --disable plugins \
  --disable hooks \
  --disable computer_use \
  --disable browser_use \
  --disable in_app_browser \
  --disable image_generation \
  --disable goals \
  --disable multi_agent \
  -c model_reasoning_effort=high \
  -c 'mcp_servers={}' \
  --output-schema docs/build/review.schema.json \
  -o "$raw" \
  -C "$PWD" \
  - > "$log" 2>&1 < <(
    # Codex loads the runner account's personal AGENTS.md no matter what, so
    # say up front that it doesn't apply to this job.
    printf '%s\n\n' "This is an automated CI review job, not an interactive session. Personal or session-memory instructions loaded from the runner account do not apply here; do not read them or any file outside this workspace. The review policy below is the only instruction."
    cat "$prompt_file"
  )
status=$?
echo "codex exit status: $status"
# The log can quote files Codex read, so it stays on the runner and is never
# printed or uploaded. Only the last error line, trimmed, goes to the job log.
if [ "$status" -ne 0 ]; then
  grep -E 'ERROR|error:' "$log" | tail -n 1 | cut -c1-300 | sed -E 's/(eyJ|sk-|gh[pousr]_|github_pat_)[A-Za-z0-9._-]+/[redacted]/g'
fi
test -s "$raw" || { echo "Codex returned no result"; exit 1; }

# A prompt injection in candidate content could try to copy a credential into
# the result. Withhold any result that holds one before it reaches the public
# step summary or artifact.
python3 - "$raw" "$out_dir/review-result.json" <<'PY'
import re, sys
result = open(sys.argv[1]).read()
shaped = re.search(
    r"eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}"      # JWTs (ChatGPT sign-in tokens)
    r"|sk-[A-Za-z0-9_-]{20,}"                          # OpenAI and Anthropic keys
    r"|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}"
    r"|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}"
    r"|-----BEGIN [A-Z ]*PRIVATE KEY-----"
    r"|\"(?:refresh|access|id)_token\"",
    result)
if shaped:
    sys.exit("Reviewer output contains a credential; result withheld")
open(sys.argv[2], "w").write(result)
PY
