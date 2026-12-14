#!/usr/bin/env bash
# Use the same sandbox and output checks as the core Codex checkpoint.
set -uo pipefail
out_dir="$RUNNER_TEMP/codex-review-output"
raw="$out_dir/codex-raw-result.json"
log="$out_dir/codex.log"
mkdir -p "$out_dir"
rm -f "$raw" "$out_dir/review-result.json"
release=$(readlink -f "$HOME/.codex/packages/standalone/current")
codex_bin="$release/bin/codex"
bwrap_bin="$release/codex-resources/bwrap"
if [ ! -x "$codex_bin" ] || [ ! -x "$bwrap_bin" ]; then echo "Codex is not installed on this runner"; exit 1; fi
# The Codex permission profile that keeps the reviewer's commands inside the
# workspace must be the reviewed copy in docs/build/runner-guard, and no MCP
# server may be switched on. Either check failing stops the job.
echo "20b8c004081290c67d176326ae0bb8381379e580dae779cc127f7de779e7c8e5  $HOME/.codex/togavsu-ci-review.config.toml" \
  | sha256sum --check --quiet --status || { echo "Codex review profile is missing or changed"; exit 1; }
"$codex_bin" -p togavsu-ci-review mcp list --json 2>/dev/null \
  | python3 -c 'import json,sys; sys.exit(any(s.get("enabled", True) for s in json.load(sys.stdin)))' \
  || { echo "An MCP server is enabled for the review profile"; exit 1; }

# The runner account, togavsu-review, exists only for this review and holds
# its own Codex sign-in, with no personal settings or instructions. The outer
# bubblewrap hides the rest of Render-1 from the reviewer: home (apart from
# the Codex folder), /opt (the runner and its credentials),
# /mnt, /media, /srv, /run and /tmp. The workspace is read-only and only the
# output folder is writable. Inside it, Codex's togavsu-ci-review permission
# profile lets each shell command it runs read only the workspace and basic
# system files, never the Codex sign-in, and blocks writes, network and web
# search. Rules, MCP servers, apps, plugins and hooks stay out of the review.
"$bwrap_bin" \
  --ro-bind / / \
  --tmpfs "$HOME" --bind "$HOME/.codex" "$HOME/.codex" \
  --tmpfs /opt --tmpfs /mnt --tmpfs /media --tmpfs /srv \
  --tmpfs /run --ro-bind /run/systemd/resolve /run/systemd/resolve \
  --tmpfs /tmp \
  --ro-bind "$GITHUB_WORKSPACE" "$GITHUB_WORKSPACE" \
  --bind "$out_dir" "$out_dir" \
  --dev /dev --proc /proc --die-with-parent \
  --chdir "$GITHUB_WORKSPACE" \
  "$codex_bin" exec \
    --ephemeral \
    --ignore-rules \
    --skip-git-repo-check \
    -p togavsu-ci-review \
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
    --output-schema docs/build/review.schema.json \
    -o "$raw" \
    -C "$GITHUB_WORKSPACE" \
    - < "$PROMPT_FILE" > "$log" 2>&1
status=$?
# The log can quote files Codex read, so it stays on the runner. Only fixed
# messages reach the public job log, and any error stops the job before a
# result is accepted.
if [ "$status" -ne 0 ]; then
  echo "Codex exited with status $status; no result accepted"
  exit 1
fi
test -s "$raw" || { echo "Codex returned no result"; exit 1; }

# A prompt injection in candidate content could try to copy a credential into
# the result. Decode the result and check every string in it, both for known
# credential shapes and against the runner account's real Codex sign-in
# values, and withhold any match before it reaches the public step summary or
# artifact. Nothing from the sign-in file is printed.
python3 - "$raw" "$out_dir/review-result.json" "$HOME/.codex/auth.json" <<'PY'
import json, re, sys
raw = open(sys.argv[1]).read()
try:
    decoded = json.loads(raw)
except ValueError:
    sys.exit("Reviewer output is not valid JSON; result withheld")

def strings(node):
    if isinstance(node, dict):
        for key, value in node.items():
            yield str(key)
            yield from strings(value)
    elif isinstance(node, list):
        for item in node:
            yield from strings(item)
    elif isinstance(node, str):
        yield node

text = raw + "\n" + "\n".join(strings(decoded))
shaped = re.search(
    r"eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}"      # JWTs (ChatGPT sign-in tokens)
    r"|sk-[A-Za-z0-9_-]{20,}"                          # OpenAI and Anthropic keys
    r"|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}"
    r"|xox[abprs]-[A-Za-z0-9-]{10,}|AKIA[0-9A-Z]{16}"
    r"|-----BEGIN [A-Z ]*PRIVATE KEY-----",
    text)
if shaped:
    sys.exit("Reviewer output contains a credential; result withheld")
try:
    secrets = [s for s in strings(json.load(open(sys.argv[3]))) if len(s) >= 16]
except (OSError, ValueError):
    sys.exit("Codex sign-in values could not be checked; result withheld")
for secret in secrets:
    # Any 24-character piece of a sign-in value, taken every 8 characters,
    # catches a copied stretch of 32 characters or more.
    pieces = [secret] if len(secret) < 24 else [
        secret[i:i + 24] for i in range(0, len(secret) - 23, 8)]
    if any(piece in text for piece in pieces):
        sys.exit("Reviewer output contains a credential; result withheld")
open(sys.argv[2], "w").write(raw)
PY
