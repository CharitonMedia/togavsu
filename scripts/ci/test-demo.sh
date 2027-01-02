#!/bin/sh
# Demo build checks: vet and build every package with the demo build tag, run the
# demo-tagged tests against real Postgres, and build the demo core image. Release
# builds and their tests stay in test-core.sh. The demo-tagged run covers only the
# demo's own tests: other packages' tests assume a release build and its sign-in rules.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
cd "$root"
if [ -z "${TOGAVSU_TEST_DATABASE_URL:-}" ]; then
  echo "TOGAVSU_TEST_DATABASE_URL is required: demo tests run against real Postgres" >&2
  exit 1
fi
go vet -tags demo ./...
go build -tags demo ./...
log=$(mktemp)
trap 'rm -f "$log"' EXIT
names='^(TestTestInstall|TestLocalCommandClient|TestPublicDemo|TestCoreSetupTestInstall|TestLoadSampleFirm|TestSampleClaim|TestLocalTestInstall)'
if ! go test -count=1 -timeout 0 -tags demo -v -run "$names" ./cmd/core/ ./internal/billing/ ./internal/core/ ./internal/identity/ ./internal/smtpsend/ >"$log" 2>&1; then
  cat "$log"
  echo "demo tests failed" >&2
  exit 1
fi
cat "$log"
if grep -E -- '--- SKIP' "$log"; then
  echo "a demo test was skipped" >&2
  exit 1
fi
for name in TestPublicDemoIdentityGates TestPublicDemoProduct TestPublicDemoSignInRefusesCrossSitePosts TestPublicDemoSignInFromBrowser TestPublicDemoReceiptFormCapped TestLoadSampleFirmOnSealedPostgres \
  TestCoreSetupTestInstallRetiresCodeAndSyncsBackup TestPublicDemoCardFormBrowser TestPublicDemoSystemMailCatcherAndHold \
  TestPublicDemoClientPortalModule TestPublicDemoModuleRoutes TestPublicDemoModuleTransport TestTestInstallDemoModuleCommand TestPublicDemoMarketplace; do
  grep -q -- "--- PASS: $name " "$log" || { echo "$name did not pass" >&2; exit 1; }
done
docker=${DOCKER:-docker}
"$docker" build -f deploy/core.Dockerfile --build-arg TOGAVSU_BUILD_TAGS=demo -t togavsu-core:demo .
label=$("$docker" image inspect --format '{{index .Config.Labels "togavsu.demo"}}' togavsu-core:demo)
if [ "$label" != true ]; then
  echo "demo image togavsu.demo label must be true (was $label)" >&2
  exit 1
fi
echo "demo build checks passed"
