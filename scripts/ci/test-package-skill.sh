#!/usr/bin/env bash
# Synthetic source repository only; the setup skill lands in a separate PR.
if [ -z "${BASH_VERSION:-}" ]; then exec bash "$0" "$@"; fi
set -euo pipefail
root=$(cd -- "$(dirname -- "$0")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fail() { echo "FAIL package-skill: $*" >&2; exit 1; }
script=$root/scripts/release/package-skill.sh
mkdir "$work/repo"
cd "$work/repo"
git init -q
mkdir -p skills/togavsu-setup/reference skills/togavsu-setup/scripts
printf '# Setup fixture\n' > skills/togavsu-setup/SKILL.md
printf 'Reference fixture\n' > skills/togavsu-setup/reference/install.md
printf '#!/bin/sh\nexit 0\n' > skills/togavsu-setup/scripts/check.sh
printf 'Unrelated file\n' > other.txt
git add skills other.txt
git -c user.name=Codex -c user.email=codex@agents.nemolegal.internal commit -qm 'Setup skill fixture'
git tag v1.0.0-alpha.1
revision=$(git rev-parse HEAD)
# Local edits must not leak into the tagged archive.
printf '# Uncommitted change\n' > skills/togavsu-setup/SKILL.md
printf 'Untracked file\n' > skills/togavsu-setup/untracked.txt
for ref in v1.0.0-alpha.1 "$revision"; do
  sh "$script" "$ref" "$work/skill.zip"
  python3 - "$work/skill.zip" <<'PY'
from pathlib import Path
import sys
import zipfile

with zipfile.ZipFile(sys.argv[1]) as archive:
    files = {entry.filename for entry in archive.infolist() if not entry.is_dir()}
    assert files == {'togavsu-setup/SKILL.md', 'togavsu-setup/reference/install.md',
                     'togavsu-setup/scripts/check.sh'}, files
    assert archive.read('togavsu-setup/SKILL.md') == b'# Setup fixture\n'
    assert archive.read('togavsu-setup/reference/install.md') == b'Reference fixture\n'
    assert archive.read('togavsu-setup/scripts/check.sh') == b'#!/bin/sh\nexit 0\n'
    assert archive.testzip() is None
PY
done
echo "PASS package-skill: tag and commit archives contain only the committed skill tree with the required prefix"
# Even an older publisher invoking the target revision's packager must refuse
# a held revision, while an older unheld tag remains independently packageable.
mkdir -p deploy/release
printf 'hold\n' > deploy/release/LICENSE-DISTRIBUTION-HOLD
git add deploy/release/LICENSE-DISTRIBUTION-HOLD
git -c user.name=Codex -c user.email=codex@agents.nemolegal.internal commit -qm 'Held revision fixture'
git tag held
for ref in HEAD held; do
  if sh "$script" "$ref" "$work/held.zip" > "$work/hold.log" 2>&1; then
    fail "accepted held revision $ref"
  fi
  grep -Fq 'binary distribution license hold' "$work/hold.log" || fail 'missing hold message'
  [[ ! -e $work/held.zip ]] || fail 'held revision created an archive'
done
sh "$script" "$revision" "$work/unheld.zip"
git rm -q deploy/release/LICENSE-DISTRIBUTION-HOLD
echo "PASS package-skill: target-revision hold refuses publication without affecting earlier unheld tags"
git rm -qf skills/togavsu-setup/SKILL.md
git -c user.name=Codex -c user.email=codex@agents.nemolegal.internal commit -qm 'Missing SKILL.md fixture'
for ref in HEAD nonexistent-ref; do
  if sh "$script" "$ref" "$work/refused.zip" > "$work/refusal.log" 2>&1; then
    fail "accepted missing SKILL.md at $ref"
  fi
  grep -Fq "skills/togavsu-setup/SKILL.md is missing at $ref" "$work/refusal.log" || fail 'missing clear refusal'
  [[ ! -e $work/refused.zip ]] || fail 'refusal created an archive'
done
if sh "$script" --help > "$work/usage.log" 2>&1; then fail 'accepted wrong argument count'; fi
grep -q '^usage:' "$work/usage.log" || fail 'missing usage'
echo "PASS package-skill: missing SKILL.md, unknown ref and argument refusals"
