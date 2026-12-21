#!/bin/sh
# Backup and restore against a real Postgres. Synthetic rows only.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/../.." && pwd)
url=${TOGAVSU_TEST_DATABASE_URL:-}
if [ -z "$url" ]; then
  echo "PENDING database integration: set TOGAVSU_TEST_DATABASE_URL" >&2
  exit 1
fi
dump=${TOGAVSU_PG_DUMP:-pg_dump}
psql=${TOGAVSU_PSQL:-psql}
export TOGAVSU_PG_DUMP="$dump"
export TOGAVSU_PSQL="$psql"
if [ -f "$root/go.mod" ]; then
  cd "$root"
else
  work=$(mktemp -d)
  trap 'rm -rf "$work"' EXIT
  mkdir -p "$work/internal"
  # Match supervisor-build's internal packages in the root Dockerfile.
  cp -a "$root/internal/supervisor" "$work/internal/supervisor"
  cp -a "$root/internal/ledgerseal" "$work/internal/ledgerseal"
  cp -a "$root/internal/demo" "$work/internal/demo"
  cp -a "$root/internal/bootstrap" "$work/internal/bootstrap"
  cp -a "$root/internal/moduleproxy" "$work/internal/moduleproxy"
  cp -a "$root/internal/fieldkey" "$work/internal/fieldkey"
  cp -a "$root/internal/domain" "$work/internal/domain"
  printf 'module github.com/CharitonMedia/togavsu\n\ngo 1.27\n' > "$work/go.mod"
  cd "$work"
fi
log=$(mktemp)
# Every integration-tagged restore test. -v is required so CI logs show each
# safety test actually ran; a name filter that omits one is a failure.
# The build tag also compiles the rest of the package. This list is every
# Test in the integration files, not the sshd and Compose tests.
# 30 minute limit: docs/decisions/2026-12-12-supervisor-test-time-limit.md.
if ! go test -tags=integration -count=1 -timeout 30m -v ./internal/supervisor/ -run '^(TestPostgresRestoreReplacesEvolvedSchema|TestUpdateRollbackKeepsWriteAfterSnapshot|TestPostgres17Swap|TestDelayedRenameCannotCommitAfterRecovery|TestInFlightRenameCannotCommitAfterAFailedRestore|TestCommittedRenameSurvivesLostJournal|TestOwnedTempDatabaseSurvivesOnlyWhenVerified|TestUnverifiedAllocationRestartsWriters|TestRolledBackRecoveryKeepsRecreatedFreshDatabase|TestLostCreateAcknowledgmentRecoversWriters|TestSwapIntentBeforePromoteCannotCommitAfterRecovery|TestReplacedCleanupVerifiesIdentity|TestEarlierCleanupFollowsTheNextRestore|TestWrongClusterAbsenceStaysPending|TestDifferentClusterIsRejected|TestRestoreKeepsCoreRoleOwnership|TestRestoreSealsLedgers|TestSnapshotDumpReadsFromTheSnapshot|TestBackupRestoreWaitsForModuleRelink|TestCarryAppBackupAfterBringBack|TestCarrySchema|TestCarryReadMatchesDump|TestCarryApply|TestCarryApplyRollsBack|TestCarryNoKeyTable|TestCarryNoKeyCopyRemovedAfterRestore|TestCarryNoKeyDeletesOneCopy|TestCarryNoKeyCopiesChangeBeforeWrite|TestCarryAppendOnly|TestCarryIdentityColumn|TestCarryRoundTrip|TestCarryRestoreAndBringBack|TestCarryApplyReindexesBilling|TestCarryFileVersionTaken|TestCarryLookupReadsLiveParents|TestCarryApplyRunsAsTableOwner|TestCarryDomainChecksRunAsTableOwner|TestCarryAppSessionKeepsModuleCodeFromSuperuser|TestCarryAppSessionWritesSealedLedger|TestCarryCommittedWaitsForWriteSession|TestCarryApplyWritesLedgerAsApp|TestCarryApplyChecksRowsInWrite|TestCarryApplyRefusesPointedDelete|TestCarryNewColumnsLiveRows|TestCarryLoginsCutEndsModuleSessions|TestCarryStagedParentThenChild|TestCarryStagedForeignKeyLockTimesOut|TestCarryStagedModuleFailureRollsBackCore|TestCarryStagedRecoveryCommitsPrepared|TestCarryStagedDecisionSaveFailure|TestCarryStagedRecoveryRollsBackUnprepared|TestCarryStagedLoginStaysCut|TestRestorePreservesUnresolvedPrepared|TestCarryReplayCalendarEventNoSecondCopy|TestCarryReplayLawPayChargeNotRepeated|TestCarryReplayRerunIsConflict|TestCarryReplayUnkeyedFlatFeeBundle|TestCarrySettleCommittingBeforeCoreStart|TestCarrySettlePreparingBeforeCoreStart|TestCarrySettleLingeringWriteBeforeCoreStart|TestCarryRowsModuleLoginOffLeavesOthersRead)($|/)' >"$log" 2>&1; then
  cat "$log" >&2
  rm -f "$log"
  exit 1
fi
cat "$log"
if grep -q "no tests to run" "$log"; then
  echo "integration suite matched nothing" >&2
  rm -f "$log"
  exit 1
fi
for name in \
  TestPostgresRestoreReplacesEvolvedSchema \
  TestUpdateRollbackKeepsWriteAfterSnapshot \
  TestPostgres17Swap \
  TestInFlightRenameCannotCommitAfterAFailedRestore \
  TestDelayedRenameCannotCommitAfterRecovery \
  TestCommittedRenameSurvivesLostJournal \
  TestOwnedTempDatabaseSurvivesOnlyWhenVerified \
  TestUnverifiedAllocationRestartsWriters \
  TestRolledBackRecoveryKeepsRecreatedFreshDatabase \
  TestLostCreateAcknowledgmentRecoversWriters \
  TestSwapIntentBeforePromoteCannotCommitAfterRecovery \
  TestReplacedCleanupVerifiesIdentity \
  TestEarlierCleanupFollowsTheNextRestore \
  TestWrongClusterAbsenceStaysPending \
  TestDifferentClusterIsRejected \
  TestRestoreKeepsCoreRoleOwnership \
  TestRestoreSealsLedgers \
  TestBackupRestoreWaitsForModuleRelink \
  TestCarryAppBackupAfterBringBack \
  TestCarrySchema \
  TestCarryReadMatchesDump \
  TestCarryApply \
  TestCarryApplyRollsBack \
  TestCarryNoKeyTable \
  TestCarryNoKeyCopyRemovedAfterRestore \
  TestCarryNoKeyDeletesOneCopy \
  TestCarryNoKeyCopiesChangeBeforeWrite \
  TestCarryAppendOnly \
  TestCarryIdentityColumn \
  TestCarryRoundTrip \
  TestCarryRestoreAndBringBack \
  TestCarryApplyReindexesBilling \
  TestCarryFileVersionTaken \
  TestCarryLookupReadsLiveParents \
  TestCarryApplyRunsAsTableOwner \
  TestCarryDomainChecksRunAsTableOwner \
  TestCarryAppSessionKeepsModuleCodeFromSuperuser \
  TestCarryAppSessionWritesSealedLedger \
  TestCarryCommittedWaitsForWriteSession \
  TestCarryApplyWritesLedgerAsApp \
  TestCarryApplyChecksRowsInWrite \
  TestCarryApplyRefusesPointedDelete \
  TestCarryNewColumnsLiveRows \
  TestCarryLoginsCutEndsModuleSessions \
  TestCarryStagedParentThenChild \
  TestCarryStagedForeignKeyLockTimesOut \
  TestCarryStagedModuleFailureRollsBackCore \
  TestCarryStagedRecoveryCommitsPrepared \
  TestCarryStagedDecisionSaveFailure \
  TestCarryStagedRecoveryRollsBackUnprepared \
  TestCarryStagedLoginStaysCut \
  TestRestorePreservesUnresolvedPrepared \
  TestCarryReplayCalendarEventNoSecondCopy \
  TestCarryReplayLawPayChargeNotRepeated \
  TestCarryReplayRerunIsConflict \
  TestCarryReplayUnkeyedFlatFeeBundle \
  TestCarrySettleCommittingBeforeCoreStart \
  TestCarrySettlePreparingBeforeCoreStart \
  TestCarrySettleLingeringWriteBeforeCoreStart \
  TestCarryRowsModuleLoginOffLeavesOthersRead
do
  if ! grep -q -e "=== RUN   ${name}$" "$log"; then
    echo "backup integration did not run ${name}" >&2
    rm -f "$log"
    exit 1
  fi
  if ! grep -q -e "--- PASS: ${name} " "$log"; then
    echo "backup integration did not pass ${name}" >&2
    rm -f "$log"
    exit 1
  fi
done
rm -f "$log"

# The full repository can exercise a real MyCase import through the core.
if [ -d "$root/internal/core" ]; then
  go test -count=1 -v ./internal/core/ -run '^TestMyCaseMatterBackupRestore$'
fi
