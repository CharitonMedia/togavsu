#!/usr/bin/env bash
# Run from the repository whose tag or commit is being packaged.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
if [[ $# != 2 ]]; then
  echo "usage: $0 <tag-or-commit> <out.zip>" >&2
  exit 1
fi
ref=$1
output=$2
skill=skills/togavsu-setup
# Historical release workflows also call this target-revision script before
# pushing images. The hold belongs to the selected revision, not the runner.
if git cat-file -e "$ref:deploy/release/LICENSE-DISTRIBUTION-HOLD" 2>/dev/null; then
  echo "package-skill refused: binary distribution license hold at $ref; see third-party/README.md" >&2
  exit 1
fi
if [[ $(git cat-file -t "$ref:$skill/SKILL.md" 2>/dev/null || true) != blob ]]; then
  echo "package-skill refused: $skill/SKILL.md is missing at $ref" >&2
  exit 1
fi
temporary=$(mktemp "$output.tmp.XXXXXX")
trap 'rm -f -- "$temporary"' EXIT
git archive --format=zip --prefix=togavsu-setup/ "$ref:$skill" > "$temporary"
mv -- "$temporary" "$output"
