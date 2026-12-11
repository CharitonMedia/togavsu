package supervisor

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

const completeReport = "2026-01-02T02:30:01Z migrated=true\n2026-01-02T02:30:01Z applied=3000,3001\n2026-01-02T02:30:01Z migrate-report=done\n"

// putStarting journals an update whose supervisor stopped after core migrate
// started and before its report went in the journal.
func putStarting(t *testing.T, up *Updater) {
	t.Helper()
	if err := up.Journal.Put(updateIntent{ID: "op1", Status: "running", Phase: "migration_starting", MigrationName: "togavsu-migrate-abc", MigrationID: "mig1", MigrationImage: testReleaseImage, BackupID: "op1", CurrentID: "old", CurrentName: "core"}); err != nil {
		t.Fatal(err)
	}
}

// On restart, the report goes in the journal before the one-shot that holds it is
// removed. A supervisor killed between the two finds the report in the journal,
// even with the container's output and the saved log both gone.
func TestRestartJournalsTheReportBeforeRemovingItsContainer(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := rollbackUpdater(t, &order, nil, rev)
	rt.removed = map[string]bool{}
	rt.liveLogs = map[string]string{"mig1": completeReport}
	// The remove never lands: the process dies right after the journal write.
	rt.failRemove = 1 << 30
	putStarting(t, up)
	if err := up.Recover(context.Background()); err == nil {
		t.Fatalf("recover reported success with the container still there; order %v", order)
	}
	if stepIndex(order, "log:mig1") < 0 || stepIndex(order, "remove-fail:mig1") < stepIndex(order, "log:mig1") || stepIndex(order, "revert:") >= 0 {
		t.Fatalf("order %v", order)
	}
	mid, _, _ := up.Journal.Latest("op1")
	if !mid.ReportRead || !mid.RollbackPending || !slices.Equal(mid.RollbackApplied, []int{3000, 3001}) || mid.MigrationRan != "true" {
		t.Fatalf("journal before the remove %+v", mid)
	}

	// A new supervisor: the container's output and every saved log are gone.
	order = nil
	rt.failRemove = 0
	rt.liveLogs = nil
	rt.savedLogs = nil
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stepIndex(order, "log:mig1") >= 0 || stepIndex(order, "remove:mig1") < 0 || stepIndex(order, "revert:") < stepIndex(order, "remove:mig1") || containsStep(order, "restore") {
		t.Fatalf("order %v", order)
	}
	if !slices.Equal(rev.versions, []int{3000, 3001}) {
		t.Fatalf("reverted %v", rev.versions)
	}
	after, _, _ := up.Journal.Latest("op1")
	if after.RollbackPending || after.Status != "failed" {
		t.Fatalf("journal %+v", after)
	}
}

// When the report can't be read from the container or can't be journaled, the
// container stays for the next try, and nothing is decided from a missing report.
func TestRestartKeepsTheContainerUntilItsReportIsJournaled(t *testing.T) {
	for _, tc := range []struct {
		name      string
		failRead  bool
		failWrite bool
	}{
		{"reading the report fails", true, false},
		{"journaling the report fails", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			rev := &scriptReverter{order: &order}
			up, rt := rollbackUpdater(t, &order, nil, rev)
			rt.removed = map[string]bool{}
			rt.liveLogs = map[string]string{"mig1": completeReport}
			putStarting(t, up)
			if tc.failRead {
				rt.failLiveLog = 1
			}
			if tc.failWrite {
				up.Journal.failPhase = "migration_starting"
				up.Journal.failRemaining = 1
			}
			if err := up.Recover(context.Background()); err == nil {
				t.Fatalf("recover reported success; order %v", order)
			}
			if stepIndex(order, "remove:mig1") >= 0 || stepIndex(order, "revert:") >= 0 || containsStep(order, "restore") {
				t.Fatalf("order %v", order)
			}
			if notes := mailed(t, up); len(notes) != 0 {
				t.Fatalf("notes %q", notes)
			}
			// The next start reads the report, journals it, removes the container and
			// undoes the changes.
			order = nil
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if stepIndex(order, "log:mig1") < 0 || stepIndex(order, "remove:mig1") < stepIndex(order, "log:mig1") || stepIndex(order, "revert:") < 0 {
				t.Fatalf("order %v", order)
			}
			if !slices.Equal(rev.versions, []int{3000, 3001}) {
				t.Fatalf("reverted %v", rev.versions)
			}
		})
	}
}

// A stop that fails can leave core migrate running, so its log may not be whole.
// The report is read only once Docker shows the one-shot stopped; until then the
// container stays and nothing is decided. A report that lands later is the one used.
func TestRestartWaitsForTheMigrateContainerToStop(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := rollbackUpdater(t, &order, nil, rev)
	rt.removed = map[string]bool{}
	// So far core migrate has only said it started.
	rt.liveLogs = map[string]string{"mig1": "2026-01-02T02:30:01Z migrated=true\n"}
	rt.stopID = "mig1"
	rt.stopHook = func() { rt.states["mig1"] = "running" }
	putStarting(t, up)
	if err := up.Recover(context.Background()); err == nil {
		t.Fatalf("recover reported success with core migrate still running; order %v", order)
	}
	if stepIndex(order, "log:mig1") >= 0 || stepIndex(order, "remove:mig1") >= 0 || stepIndex(order, "revert:") >= 0 || containsStep(order, "restore") {
		t.Fatalf("order %v", order)
	}
	mid, _, _ := up.Journal.Latest("op1")
	if mid.ReportRead || mid.RollbackPending {
		t.Fatalf("journal %+v", mid)
	}
	if notes := mailed(t, up); len(notes) != 0 {
		t.Fatalf("notes %q", notes)
	}

	// Core migrate finishes and its whole report is there on the next start.
	order = nil
	rt.stopID = ""
	rt.stopHook = nil
	rt.liveLogs["mig1"] = completeReport
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stepIndex(order, "log:mig1") < 0 || stepIndex(order, "remove:mig1") < stepIndex(order, "log:mig1") || stepIndex(order, "revert:") < 0 || containsStep(order, "restore") {
		t.Fatalf("order %v", order)
	}
	if !slices.Equal(rev.versions, []int{3000, 3001}) {
		t.Fatalf("reverted %v", rev.versions)
	}
}

// A stop refused because the one-shot already exited, as Docker does, doesn't hold
// up reading its report.
func TestRestartReadsTheReportWhenTheStopFindsItExited(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := rollbackUpdater(t, &order, nil, rev)
	rt.removed = map[string]bool{}
	rt.liveLogs = map[string]string{"mig1": completeReport}
	rt.stopID = "mig1"
	putStarting(t, up)
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stepIndex(order, "log:mig1") < 0 || stepIndex(order, "remove:mig1") < stepIndex(order, "log:mig1") || stepIndex(order, "revert:") < 0 {
		t.Fatalf("order %v", order)
	}
	if !slices.Equal(rev.versions, []int{3000, 3001}) {
		t.Fatalf("reverted %v", rev.versions)
	}
}

// snapshotReverter saves the update journal as it stands when the undo begins,
// standing in for a supervisor killed partway through the undo.
type snapshotReverter struct {
	order   *[]string
	journal *UpdateJournal
	seen    updateIntent
}

func (r *snapshotReverter) Revert(_ context.Context, _, name string, _ []int) error {
	*r.order = append(*r.order, "revert:"+name)
	if open, err := r.journal.Incomplete(); err == nil && len(open) == 1 {
		r.seen = open[0]
	}
	return ErrMigrationNotReversible
}

// The undo that runs right away because core migrate's report couldn't be journaled
// is journaled as begun before it runs. A supervisor killed partway doesn't run the
// same undo again on restart; the new core never started, so it restores the
// pre-update backup and emails the admin.
func TestImmediateUndoIsJournaledAsBegun(t *testing.T) {
	var order []string
	up, _ := rollbackUpdater(t, &order, nil, nil)
	rev := &snapshotReverter{order: &order, journal: up.Journal}
	up.Reverter = rev
	up.Journal.failPhase = "migration_reported"
	up.Journal.failRemaining = 1
	if _, err := up.Apply(context.Background(), true); !errors.Is(err, ErrMigrationNotJournaled) {
		t.Fatal(err)
	}
	seen := rev.seen
	if !seen.RollbackPending || !seen.RollbackStarted || !slices.Equal(seen.RollbackApplied, []int{3000, 3001}) || seen.RollbackImage != testReleaseImage {
		t.Fatalf("journal when the undo began %+v", seen)
	}

	// Restart on the journal as it stood mid-undo.
	var after []string
	next, _ := rollbackUpdater(t, &after, nil, &scriptReverter{order: &after})
	if err := next.Journal.Put(seen); err != nil {
		t.Fatal(err)
	}
	if err := next.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if stepIndex(after, "revert:") >= 0 && !strings.HasPrefix(after[stepIndex(after, "revert:")], "revert:"+seen.RevertName) {
		t.Fatalf("order %v", after)
	}
	if !containsStep(after, "restore") {
		t.Fatalf("order %v", after)
	}
	for _, step := range after {
		if strings.HasPrefix(step, "revert:") {
			t.Fatalf("undo ran again: %v", after)
		}
	}
	notes := mailed(t, next)
	if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: pre-update backup restored") {
		t.Fatalf("notes %q", notes)
	}
}

// A journal write that fails while the new core is being set up stops the update
// for that reason, before the new core runs. When the changes can't be undone in
// place, the pre-update backup is restored, so no change is left behind.
func TestStartJournalFailureRestoresTheBackup(t *testing.T) {
	for _, phase := range []string{"candidate_intended", "candidate_created"} {
		t.Run(phase, func(t *testing.T) {
			var order []string
			rev := &scriptReverter{order: &order, err: ErrMigrationNotReversible}
			up, rt := rollbackUpdater(t, &order, nil, rev)
			rt.neverStart = true
			up.Journal.failPhase = phase
			up.Journal.failRemaining = 1
			got, err := up.Apply(context.Background(), true)
			if !errors.Is(err, ErrUpdateJournal) || got.Reason != "journal" || got.Rollback != "backup_restored" || !got.Restored {
				t.Fatalf("result %+v %v order %v", got, err, order)
			}
			if !containsStep(order, "restore") {
				t.Fatalf("order %v", order)
			}
			notes := mailed(t, up)
			if len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: pre-update backup restored") || !strings.Contains(notes[0], "restored backup "+got.BackupID) {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}

// The report couldn't be journaled, so the changes were undone right away, and then
// the one-shot container couldn't be removed. The undo is in the journal, so the
// restart removes the container without reading the report or undoing again.
func TestUndoneReportIsNotUndoneAgainAfterARestart(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := rollbackUpdater(t, &order, nil, rev)
	up.Migrator = startingMigrator{versionMigrator{order: &order, applied: []int{3000, 3001}, stuck: true}, nil}
	rt.removed = map[string]bool{}
	rt.liveLogs = map[string]string{"*": completeReport}
	rt.failRemove = 1
	up.Journal.failPhase = "migration_reported"
	up.Journal.failRemaining = 1
	if _, err := up.Apply(context.Background(), true); !errors.Is(err, ErrMigrationNotJournaled) {
		t.Fatalf("%v order %v", err, order)
	}
	if n := countSteps(order, "revert:"); n != 1 || stepIndex(order, "remove-fail:") < stepIndex(order, "revert:") {
		t.Fatalf("order %v", order)
	}
	order = nil
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if countSteps(order, "revert:") != 0 || stepIndex(order, "log:") >= 0 || stepIndex(order, "remove:") < 0 {
		t.Fatalf("order %v", order)
	}
}

// With the journal down, the report is in no record, so the container that holds
// it stays for the next start to read.
func TestUnjournaledReportKeepsItsContainer(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := rollbackUpdater(t, &order, nil, rev)
	// Once core migrate starts, every journal write fails, the undo's among them.
	up.Migrator = startingMigrator{versionMigrator{order: &order, applied: []int{3000, 3001}, stuck: true}, func() { up.Journal.failRemaining = 1 << 30 }}
	rt.removed = map[string]bool{}
	if _, err := up.Apply(context.Background(), true); err == nil {
		t.Fatalf("order %v", order)
	}
	for _, step := range order {
		if strings.HasPrefix(step, "remove:") || strings.HasPrefix(step, "revert:") {
			t.Fatalf("order %v", order)
		}
	}
}

func countSteps(order []string, prefix string) int {
	n := 0
	for _, s := range order {
		if strings.HasPrefix(s, prefix) {
			n++
		}
	}
	return n
}

// startingMigrator journals migration_starting with the container's ID before core
// migrate runs, as DockerMigrator does.
type startingMigrator struct {
	versionMigrator
	// started runs once migration_starting is journaled.
	started func()
}

func (m startingMigrator) RunMigration(ctx context.Context, image, name string, before migrationStep) (migrationStatus, error) {
	if before != nil {
		if err := before("migration_starting", migrationStatus{Name: name, ID: "mig-stuck"}); err != nil {
			return migrationStatus{Name: name}, err
		}
	}
	if m.started != nil {
		m.started()
	}
	return m.versionMigrator.RunMigration(ctx, image, name, before)
}
