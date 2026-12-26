#!/bin/sh
# Run supervisor tests. Uses the repo module when contracts have published
# go.mod, and a temporary module with the same path until then.
#
# With no argument this runs the whole suite. `test-supervisor.sh SHARD TOTAL` runs one shard
# of it (Product CI's "Supervisor suite N/4" jobs): that shard's share of both go test runs,
# split by scripts/ci/go-test-shard.py, and its share of the parts listed in PARTS below.
# The shards together run every test and every part once. `test-supervisor.sh SHARD TOTAL parts`
# only prints the shard's parts; scripts/test_supervisor_shards.py checks the split with it.
set -eu
# Each supervisor go test run stops after 30 minutes, so a hung test fails
# (docs/decisions/2026-12-12-supervisor-test-time-limit.md).
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
shard=${1:-}
total=${2:-}
case "$shard:$total" in
  :) ;;
  *[!0-9:]*|:*|*:) echo "usage: test-supervisor.sh [SHARD TOTAL [parts]]" >&2; exit 2 ;;
  *) if [ "$shard" -lt 1 ] || [ "$shard" -gt "$total" ]; then echo "SHARD must be between 1 and TOTAL" >&2; exit 2; fi ;;
esac

# The suite's parts after the two go test runs, in the order a whole run does them.
# Part N belongs to shard ((N - 1) mod TOTAL) + 1, so every part is in exactly one shard.
PARTS="path_tests build_supervisor compile_arm64_supervisor module_container"
parts() {
  n=0
  for part in $PARTS; do
    n=$((n + 1))
    if [ -z "$shard" ] || [ $(( (n - 1) % total + 1 )) -eq "$shard" ]; then
      echo "$part"
    fi
  done
}
if [ "${3:-}" = parts ]; then
  parts
  exit 0
fi

if [ "${TOGAVSU_RELEASE_ACCEPTANCE:-0}" = 1 ]; then
  engine_id=$(docker info --format '{{.ID}}')
  if [ -z "$engine_id" ] || [ "$engine_id" != "${TOGAVSU_TEST_DOCKER_ID:-}" ]; then
    echo "The supervisor test container is using a different Docker engine" >&2
    exit 1
  fi
fi

compile_arm64_supervisor() {
  out=$(mktemp)
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go test -c -o "$out" ./internal/supervisor/
  CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o /dev/null ./cmd/supervisor
  q=""
  if command -v qemu-aarch64-static >/dev/null 2>&1; then
    q=qemu-aarch64-static
  elif command -v qemu-aarch64 >/dev/null 2>&1; then
    q=qemu-aarch64
  fi
  if [ -n "$q" ]; then
    "$q" "$out" -test.count=1 -test.timeout 30m -test.run '^TestRenameat2Number$'
  else
    echo "arm64 supervisor tests compiled; qemu-aarch64 is absent so the renameat2 syscall was not executed"
  fi
  rm -f "$out"
}
# Both go test runs: all of them, or this shard's tests. A shard run is `go test -count=1
# -timeout 30m -run '^(its tests)$'` for each package, the same limit as the whole run.
go_tests() {
  if [ -z "$shard" ]; then
    go test -timeout 30m ./internal/supervisor/ ./cmd/supervisor/
    go test -timeout 30m -race ./internal/supervisor/ ./cmd/supervisor/
  else
    python3 "$root/scripts/ci/go-test-shard.py" --suite supervisor --split --shard "$shard" --total "$total" \
      -- ./internal/supervisor/ ./cmd/supervisor/
    python3 "$root/scripts/ci/go-test-shard.py" --suite supervisor-race --split --shard "$shard" --total "$total" \
      -race -- ./internal/supervisor/ ./cmd/supervisor/
  fi
}
path_tests() {
  go test -count=1 -timeout 30m -v ./internal/supervisor/ -run '^(TestPathOwnedTemp|TestPathTempRestoreStall|TestPathShareFallback|TestPathDisposeRestoresForeign|TestAbortedPathUpload|TestPathCleanStageCrash|TestPathSidecarCrash|TestPathQuarantineStage|TestPathPublishDurability|TestPathAbortProof|TestPathNoHardlink|TestRenameat2Number|TestPathPrejournalResidual)$'
}
build_supervisor() {
  go build -o /dev/null ./cmd/supervisor
}
# The module container path (PUT/DELETE /v1/modules/{name}) on a real engine.
module_container() {
  if docker info >/dev/null 2>&1; then
    sh "$root/scripts/ci/test-module-container.sh"
  else
    echo "Docker engine unavailable: TestModuleContainerOnDocker NOT run" >&2
    [ "${TOGAVSU_RELEASE_ACCEPTANCE:-0}" != 1 ] || exit 1
  fi
}
if [ -f "$root/go.mod" ]; then
  cd "$root"
  go_tests
  for part in $(parts); do
    "$part"
  done
  exit 0
fi
if [ -n "$shard" ]; then
  echo "shards need the repository's go.mod" >&2
  exit 2
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/cmd" "$work/internal"
# Match supervisor-build's source set in the root Dockerfile, with no external dependencies.
cp -a "$root/cmd/supervisor" "$work/cmd/supervisor"
cp -a "$root/internal/supervisor" "$work/internal/supervisor"
cp -a "$root/internal/ledgerseal" "$work/internal/ledgerseal"
cp -a "$root/internal/demo" "$work/internal/demo"
cp -a "$root/internal/bootstrap" "$work/internal/bootstrap"
cp -a "$root/internal/moduleproxy" "$work/internal/moduleproxy"
cp -a "$root/internal/fieldkey" "$work/internal/fieldkey"
cp -a "$root/internal/domain" "$work/internal/domain"
printf 'module github.com/CharitonMedia/togavsu\n\ngo 1.27\n' > "$work/go.mod"
cd "$work"
go test -timeout 30m ./internal/supervisor/ ./cmd/supervisor/
go test -timeout 30m -race ./internal/supervisor/ ./cmd/supervisor/
go test -count=1 -timeout 30m -v ./internal/supervisor/ -run '^(TestPathOwnedTemp|TestPathTempRestoreStall|TestPathShareFallback|TestPathDisposeRestoresForeign|TestAbortedPathUpload|TestPathCleanStageCrash|TestPathSidecarCrash|TestPathQuarantineStage|TestPathPublishDurability|TestPathAbortProof|TestPathNoHardlink|TestRenameat2Number|TestPathPrejournalResidual)$'
go build -o /dev/null ./cmd/supervisor
compile_arm64_supervisor
