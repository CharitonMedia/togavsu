#!/bin/sh
# AC-041's reproduction check. The Word part of AC-041 is a manual run recorded in
# docs/release/evidence/AC-041-word.md on one DOCX the browser editor saved. This saves a
# new one the same way, inside the core image (its wordcraft-cli and browser editor), and
# fails unless it is the same file byte for byte (local headers, compressed data, data
# descriptors, layout, central directory, end record), with only entry times and the two
# docProps/core.xml dates, and what follows from them, allowed to differ
# (internal/editor word_evidence_test.go). When it passes, the recorded Word verdict holds for what this
# revision saves, and scripts/release/full_acceptance.py keeps AC-041's evidence current
# even though a watched path changed. When it fails, repeat the Word check.
# TOGAVSU_WORD_EVIDENCE_OUT, if set, receives the saved DOCX for that check.
# Needs Docker and TOGAVSU_TEST_DATABASE_URL reachable from the host network. Synthetic data only.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
docker=${DOCKER:-docker}
if [ -z "${TOGAVSU_TEST_DATABASE_URL:-}" ]; then
  echo "TOGAVSU_TEST_DATABASE_URL is required" >&2
  exit 1
fi
if ! "$docker" image inspect togavsu-core:local >/dev/null 2>&1; then
  sh "$root/scripts/ci/build-core-image.sh"
fi
"$docker" build -q -f "$root/deploy/core-test.Dockerfile" -t togavsu-core-test:local "$root" >/dev/null
work=$(mktemp -d)
chmod 777 "$work"
trap 'rm -rf "$work"' EXIT
log=$work/word-evidence.log
# Keep the saved DOCX when asked, on failure too: a failed comparison is exactly when the
# Word check needs a new file.
keep() {
  if [ -n "${TOGAVSU_WORD_EVIDENCE_OUT:-}" ] && [ -f "$work/saved.docx" ]; then
    cp "$work/saved.docx" "$TOGAVSU_WORD_EVIDENCE_OUT"
    echo "saved DOCX kept at $TOGAVSU_WORD_EVIDENCE_OUT"
  fi
}
if ! "$docker" run --rm --network host --user "$(id -u):$(id -g)" \
    -v "$root:/src" -v "$work:/out" -w /src \
    -e TOGAVSU_TEST_DATABASE_URL -e CI=1 \
    -e TOGAVSU_WORDCRAFT_CLI=/usr/local/bin/wordcraft-cli -e TOGAVSU_REQUIRE_WORDCRAFT_CLI=1 \
    -e TOGAVSU_EDITOR_DIST=/usr/share/togavsu/editor \
    -e TOGAVSU_BROWSER_E2E=1 -e CHROME=/usr/bin/chromium -e PUPPETEER_CORE=/opt/e2e/node_modules/puppeteer-core \
    -e TOGAVSU_WORD_EVIDENCE_STRICT=1 -e TOGAVSU_WORD_EVIDENCE_OUT=/out/saved.docx \
    togavsu-core-test:local go test -count=1 -timeout 0 -v -run '^(TestBrowserEditPageE2E|TestWordEvidenceComparison)$' ./internal/editor/ >"$log" 2>&1; then
  cat "$log"
  keep
  echo "word evidence check failed" >&2
  exit 1
fi
cat "$log"
keep
if grep -E -- '--- SKIP' "$log"; then
  echo "a word evidence case was skipped" >&2
  exit 1
fi
for name in TestBrowserEditPageE2E TestWordEvidenceComparison; do
  grep -q -- "--- PASS: $name " "$log" || { echo "$name did not pass" >&2; exit 1; }
done
grep -q "AC-041 word evidence: reproduced" "$log" || { echo "the saved DOCX was not compared with the Word-tested file" >&2; exit 1; }
echo "word evidence reproduced: $(sha256sum "$work/saved.docx" | cut -d' ' -f1) saved, same package as docs/release/evidence/AC-041-word.docx"
