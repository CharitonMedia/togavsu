#!/bin/sh
# Run supervisor tests. Uses the repo module when contracts have published
# go.mod, and a temporary module with the same path until then.
set -eu
# Each supervisor go test run stops after 30 minutes, so a hung test fails
# (docs/decisions/2026-12-12-supervisor-test-time-limit.md).
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)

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
if [ -f "$root/go.mod" ]; then
  cd "$root"
  go test -timeout 30m ./internal/supervisor/ ./cmd/supervisor/
  go test -timeout 30m -race ./internal/supervisor/ ./cmd/supervisor/
  go test -count=1 -timeout 30m -v ./internal/supervisor/ -run '^(TestPathOwnedTemp|TestPathTempRestoreStall|TestPathShareFallback|TestPathDisposeRestoresForeign|TestAbortedPathUpload|TestPathCleanStageCrash|TestPathSidecarCrash|TestPathQuarantineStage|TestPathPublishDurability|TestPathAbortProof|TestPathNoHardlink|TestRenameat2Number|TestPathPrejournalResidual)$'
  go build -o /dev/null ./cmd/supervisor
  compile_arm64_supervisor
  # The module container path (PUT/DELETE /v1/modules/{name}) on a real engine.
  if docker info >/dev/null 2>&1; then
    sh "$root/scripts/ci/test-module-container.sh"
  else
    echo "Docker engine unavailable: TestModuleContainerOnDocker NOT run" >&2
    [ "${TOGAVSU_RELEASE_ACCEPTANCE:-0}" != 1 ] || exit 1
  fi
  exit 0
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
