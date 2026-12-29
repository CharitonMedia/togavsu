#!/bin/sh
# Core tests: vet and test every Go package in the module against real Postgres,
# including identity, practice, the composed core and its end-to-end HTTP tests, then
# the phase 4 cases inside the built core image. Needs Docker.
# The supervisor's own suites stay in test-supervisor.sh and test-backup-integration.sh.
#
# With no argument this runs every part below in order, in one process. CI runs the same
# parts as parallel jobs (Product CI, "Core tests"), each against its own Postgres:
#   release              full core checks, with supervisor tests in the separate container gate
#   lint                 gofmt and go vet
#   go SHARD TOTAL       one shard of the full run of every package
#   race SHARD TOTAL     one shard of the -race -short run of core and practice
#   affected SHARD TOTAL one shard of the packages a pull request's changes can affect
#   only                 the tests in TOGAVSU_GO_ONLY ("PACKAGE:PATTERN ..."), which read a
#                        changed Dockerfile or deploy/ file (scripts/ci/product-test-plan.py)
#   strict               the -v database run that fails on any skip
#   image-cases          the phase 4 cases inside the core image
# Shards come from scripts/ci/go-test-shard.py; together they run every test once.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
cd "$root"
mode=${1:-all}
docker=${DOCKER:-docker}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

need_db() {
  if [ -z "${TOGAVSU_TEST_DATABASE_URL:-}" ]; then
    echo "TOGAVSU_TEST_DATABASE_URL is required: core tests run against real Postgres" >&2
    exit 1
  fi
}

lint() {
  test -z "$(gofmt -l cmd internal api web)" || { gofmt -l cmd internal api web >&2; echo "gofmt" >&2; exit 1; }
  go vet ./...
}

# The core image (deploy/core.Dockerfile) builds LawCraft's wordcraft-cli and browser
# editor at the pin. The host run uses the image's own builds, so the lawcraft-editor
# case runs here instead of skipping; scripts/ci/test-core-image-cases.sh then runs the
# phase 4 cases inside the image with its Tesseract, Chromium and the editor build.
# CI's shards take both from the image its "Core image build" job made
# (TOGAVSU_CORE_TOOLS, a folder holding wordcraft-cli and editor/); anywhere else the
# image is built here.
tools() {
  if [ -n "${TOGAVSU_CORE_TOOLS:-}" ]; then
    test -x "$TOGAVSU_CORE_TOOLS/wordcraft-cli" && test -f "$TOGAVSU_CORE_TOOLS/editor/index.html" \
      || { echo "TOGAVSU_CORE_TOOLS has no wordcraft-cli or editor build" >&2; exit 1; }
    dir=$TOGAVSU_CORE_TOOLS
  else
    sh scripts/ci/build-core-image.sh
    dir=$work/tools
    mkdir -p "$dir"
    cid=$("$docker" create togavsu-core:local)
    "$docker" cp "$cid:/usr/local/bin/wordcraft-cli" "$dir/wordcraft-cli"
    "$docker" cp "$cid:/usr/share/togavsu/editor" "$dir/editor"
    "$docker" rm "$cid" >/dev/null
  fi
  export TOGAVSU_WORDCRAFT_CLI="$dir/wordcraft-cli" TOGAVSU_REQUIRE_WORDCRAFT_CLI=1 TOGAVSU_EDITOR_DIST="$dir/editor"
}

# -count=1 so a cached pass never stands in for a run against this database. -timeout 0:
# no test-time limit, so the phase 4 cases (a 1 GiB upload, a 120-page scan) finish. The
# output goes to a file first: a pipe into tee would report tee's status, not go test's.
full() {
  log=$work/full.log
  # Supervisor packages stop after 30 minutes, so a hung test fails
  # (docs/decisions/2026-12-12-supervisor-test-time-limit.md);
  # every other package keeps no limit. One listing feeds both groups.
  go list ./... >"$work/packages"
  supervisor=$(grep -e '/internal/supervisor$' -e '/cmd/supervisor$' "$work/packages" || true)
  rest=$(grep -v -e '/internal/supervisor$' -e '/cmd/supervisor$' "$work/packages" || true)
  if [ -z "$supervisor" ] || [ -z "$rest" ]; then
    echo "package listing is missing the supervisor or the other packages" >&2
    exit 1
  fi
  if ! (
    go test -count=1 -timeout 0 $rest || exit "$?"
    if [ "$mode" != release ]; then
      go test -count=1 -timeout 30m $supervisor
    fi
  ) >"$log" 2>&1; then
    cat "$log"
    echo "core tests failed" >&2
    exit 1
  fi
  cat "$log"
}

# A skipped Postgres test is a failure here: CI must exercise the database paths.
# Every phase 4 documents case and every integrate-extensions case is in this strict run, the editor case with the image's
# wordcraft-cli (TOGAVSU_REQUIRE_WORDCRAFT_CLI makes a missing CLI a failure, not a skip).
# The two browser cases need Chromium and Playwright, which this job doesn't have. They run in the core
# image cases (scripts/ci/test-core-image-cases.sh), where each one must pass.
browser_cases='^(TestPGPasuChatRefreshBrowserClearsRevokedConversation|TestSetupRetryBrowser)$'
strict() {
  log=$work/strict.log
  go test -count=1 -timeout 0 -v -skip "$browser_cases" -run 'PG|Postgres|Durable|Core|FirstRun|Contract|Roles|Bearer|Practice|Fresh|Setup|Finance|Trust|Billing|DocumentsCalendar|DocumentsStorage|DocumentsLawCraft|DocumentsDocTender|PurgedFile|DTCorpus|ExtensionsModule|ExtensionsMarketplace|ExtensionsAI|ExtensionsUI' ./internal/core/ ./internal/practice/ ./internal/identity/ ./internal/audit/ ./internal/db/ ./internal/ledgerseal/ ./internal/modules/ ./internal/trust/ ./internal/billing/ ./internal/calendar/ ./internal/doctender/ >"$log" 2>&1 || { cat "$log"; exit 1; }
  if grep -E -- '--- SKIP' "$log"; then
    echo "a database test was skipped" >&2
    exit 1
  fi
  for name in TestDocumentsCalendarDeadlines TestDocumentsStorageVersionsMoves TestDocumentsLawCraftEditor TestDocumentsDocTenderCorpus TestDocumentsDocTenderTokensAndMCP \
    TestExtensionsModuleLifecycle TestExtensionsMarketplaceAlerts TestExtensionsAIMediation TestExtensionsUIModules \
    TestPostgresScriptConcurrentFromFreshRoles TestPostgresSealLedgersConcurrentAcrossDatabases TestPostgresScriptConcurrentWritersFromHardenedOwner \
    TestPostgresInstallPrivilegesConcurrentFromAbsentRole TestPostgresInstallAILogConcurrentFromAbsentRole; do
    grep -q -- "--- PASS: $name " "$log" || { cat "$log"; echo "$name did not pass in the strict run" >&2; exit 1; }
  done
}

# -short keeps the race run's resumable upload at 64 MiB; the full run above sends 1 GiB.
race() {
  go test -count=1 -timeout 0 -race -short ./internal/core/ ./internal/practice/
}

shard_args() {
  case "${1:-}:${2:-}" in
    *[!0-9:]*|:*|*:) echo "usage: test-core.sh $mode SHARD TOTAL" >&2; exit 2 ;;
  esac
}

case "$mode" in
  all|release)
    need_db
    lint
    tools
    full
    strict
    race
    sh scripts/ci/test-core-image-cases.sh
    echo "core tests passed: $(go list ./... | wc -l | tr -d ' ') packages"
    ;;
  lint)
    lint
    ;;
  go)
    shard_args "${2:-}" "${3:-}"
    need_db
    tools
    python3 scripts/ci/go-test-shard.py --suite go --shard "$2" --total "$3" -- ./...
    ;;
  race)
    shard_args "${2:-}" "${3:-}"
    need_db
    tools
    python3 scripts/ci/go-test-shard.py --suite race --shard "$2" --total "$3" -race -short -- ./internal/core/ ./internal/practice/
    ;;
  affected)
    shard_args "${2:-}" "${3:-}"
    need_db
    tools
    python3 scripts/ci/affected-go-packages.py >"$work/packages"
    cat "$work/packages"
    if [ -s "$work/packages" ] && grep -q . "$work/packages"; then
      python3 scripts/ci/go-test-shard.py --suite go --shard "$2" --total "$3" -- $(cat "$work/packages")
    fi
    ;;
  only)
    need_db
    tools
    set -f
    for item in ${TOGAVSU_GO_ONLY:?}; do
      case "${item%%:*}" in
        */internal/supervisor/|*/cmd/supervisor/) limit=30m ;;
        *) limit=0 ;;
      esac
      go test -count=1 -timeout "$limit" -v -run "${item#*:}" "${item%%:*}"
    done
    set +f
    ;;
  strict)
    need_db
    tools
    strict
    ;;
  image-cases)
    need_db
    sh scripts/ci/test-core-image-cases.sh
    ;;
  *)
    echo "usage: test-core.sh [all | release | lint | go SHARD TOTAL | race SHARD TOTAL | affected SHARD TOTAL | only | strict | image-cases]" >&2
    exit 2
    ;;
esac
