package supervisor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// recoveryDecision is the one place Recover chooses what a held rollback needs. A
// committed undo is never followed by a restore; an undo that began without a
// report that it committed restores the backup; a restore that began isn't run
// again; and once the new core may have started, the changes stay for the admin.
func TestRecoveryDecision(t *testing.T) {
	held := updateIntent{ID: "op1", BackupID: "op1", RollbackPending: true}
	with := func(f func(*updateIntent)) updateIntent {
		rec := held
		f(&rec)
		return rec
	}
	for _, tc := range []struct {
		name string
		rec  updateIntent
		cut  bool
		want recoveryStep
	}{
		{"nothing held", updateIntent{ID: "op1"}, false, recoverNothing},
		{"held, not begun, update still running", with(func(r *updateIntent) { r.Status = "running" }), false, recoverNothing},
		{"held, not begun, update failed", with(func(r *updateIntent) { r.Status = "failed" }), false, recoverRollback},
		{"undo begun, no report", with(func(r *updateIntent) { r.RollbackStarted = true }), true, recoverRestore},
		{"undo begun, outcome not journaled", with(func(r *updateIntent) { r.RollbackStarted = true; r.Status = "failed" }), false, recoverRestore},
		{"undo committed, cut short", with(func(r *updateIntent) { r.RollbackStarted = true; r.RevertUndone = true }), true, recoverUndone},
		{"undo committed, journaled", with(func(r *updateIntent) { r.RollbackStarted = true; r.RevertUndone = true; r.Status = "failed" }), false, recoverUndone},
		{"restore begun", with(func(r *updateIntent) { r.RollbackStarted = true; r.RestoreStarted = true }), false, recoverRestoreInterrupted},
		{"restore begun after a committed undo report", with(func(r *updateIntent) { r.RollbackStarted = true; r.RevertUndone = true; r.RestoreStarted = true }), false, recoverRestoreInterrupted},
		{"new core started, not begun", with(func(r *updateIntent) { r.CandidateStarted = true; r.Status = "failed" }), false, recoverLeaveForAdmin},
		{"new core may have served, undo begun", with(func(r *updateIntent) { r.RollbackMayHaveServed = true; r.RollbackStarted = true }), false, recoverLeaveForAdmin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recoveryDecision(tc.rec, tc.cut); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

const revertName = "togavsu-migrate-rev"

// heldUndo journals a held rollback as the update path leaves it at each step of
// the undo, so a test can stop the supervisor there and start it again.
func heldUndo(t *testing.T, up *Updater, f func(*updateIntent)) {
	t.Helper()
	rec := updateIntent{ID: "op1", Status: "running", Phase: "failed", BackupID: "op1", RollbackPending: true, RollbackStarted: true, RollbackApplied: []int{3000, 3001}, RollbackReason: "health", RollbackImage: "togavsu-core:2.0.0"}
	if f != nil {
		f(&rec)
	}
	if err := up.Journal.Put(rec); err != nil {
		t.Fatal(err)
	}
}

// The supervisor is stopped at each step of an undo and started again. Recover
// reads the journal and the undo's report before it chooses, so a committed undo
// is reported and never followed by a restore, and everything else restores the
// pre-update backup exactly once.
func TestRecoveryAfterAStopAtEachUndoStep(t *testing.T) {
	const restored = "Update undone: pre-update backup restored"
	const reversed = "Update undone: database changes reversed"
	const interrupted = "Update needs attention: restoring the backup was interrupted"
	for _, tc := range []struct {
		name    string
		journal func(*updateIntent)
		live    *string
		saved   *string
		restore bool
		mail    string
	}{
		{name: "undo journaled as begun, container never made", journal: func(r *updateIntent) { r.RevertName = revertName }, restore: true, mail: restored},
		{name: "undo running, nothing printed yet", journal: func(r *updateIntent) { r.RevertName = revertName }, live: ptr(""), restore: true, mail: restored},
		{name: "undo refused before changing anything", journal: func(r *updateIntent) { r.RevertName = revertName }, live: ptr("2026-01-02T02:31:00Z reverted=none\n"), restore: true, mail: restored},
		{name: "undo committed, report in the container", journal: func(r *updateIntent) { r.RevertName = revertName }, live: ptr("2026-01-02T02:31:00Z reverted=3001,3000\n"), mail: reversed},
		{name: "undo committed, container gone, report saved", journal: func(r *updateIntent) { r.RevertName = revertName }, saved: ptr("2026-01-02T02:31:00Z reverted=3001,3000\n"), mail: reversed},
		{name: "undo outcome journaled as committed", journal: func(r *updateIntent) { r.RevertUndone = true }, mail: reversed},
		{name: "undo outcome journaled as not committed", journal: nil, restore: true, mail: restored},
		{name: "undo settled as unknown, container left", journal: func(r *updateIntent) { r.RevertName = revertName; r.RevertSettled = true }, live: ptr("2026-01-02T02:31:00Z reverted=3001,3000\n"), restore: true, mail: restored},
		{name: "restore journaled as begun", journal: func(r *updateIntent) { r.RestoreStarted = true }, mail: interrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			up, rt := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
			rt.removed = map[string]bool{}
			if tc.live != nil {
				rt.liveLogs = map[string]string{revertName: *tc.live}
			}
			if tc.saved != nil {
				rt.savedLogs = map[string]string{revertName: *tc.saved}
			}
			up.Restore = func(context.Context, string) error {
				order = append(order, "restore")
				return nil
			}
			heldUndo(t, up, tc.journal)
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			restores := 0
			for _, step := range order {
				if step == "restore" {
					restores++
				}
			}
			if stepIndex(order, "revert:") >= 0 || (restores == 1) != tc.restore || restores > 1 {
				t.Fatalf("order %v", order)
			}
			got, _, _ := up.Journal.Latest("op1")
			if got.RollbackPending || got.RollbackStarted || got.RevertName != "" || !got.terminal() {
				t.Fatalf("journal %+v", got)
			}
			notes := mailed(t, up)
			if len(notes) != 1 || !strings.HasPrefix(notes[0], tc.mail) {
				t.Fatalf("notes %q", notes)
			}
			// Starting again changes nothing more.
			order = nil
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if containsStep(order, "restore") || len(mailed(t, up)) != 1 {
				t.Fatalf("second start: order %v, notes %q", order, mailed(t, up))
			}
		})
	}
}

// When the stop fails and Docker still shows the undo running, its report can't be
// final, so nothing is decided and the container stays until the next start.
func TestRecoveryWaitsForARunningUndo(t *testing.T) {
	var order []string
	up, rt := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
	rt.removed = map[string]bool{}
	rt.liveLogs = map[string]string{revertName: ""}
	rt.stopID = revertName
	rt.stopHook = func() { rt.states[revertName] = "running" }
	up.Restore = func(context.Context, string) error {
		order = append(order, "restore")
		return nil
	}
	heldUndo(t, up, func(r *updateIntent) { r.RevertName = revertName })
	if err := up.Recover(context.Background()); err == nil {
		t.Fatalf("recover reported success with the undo still running; order %v", order)
	}
	if containsStep(order, "restore") || containsStep(order, "remove:"+revertName) || len(mailed(t, up)) != 0 {
		t.Fatalf("order %v notes %q", order, mailed(t, up))
	}
	// The undo commits and stops; the next start reads its report.
	order = nil
	rt.stopID = ""
	rt.stopHook = nil
	rt.liveLogs[revertName] = "2026-01-02T02:31:00Z reverted=3001,3000\n"
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if containsStep(order, "restore") {
		t.Fatalf("order %v", order)
	}
	if notes := mailed(t, up); len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: database changes reversed") {
		t.Fatalf("notes %q", notes)
	}
}

// A restore the update journal failed to record is still in the restore journal,
// so a later recovery finds it there and doesn't restore the same backup again.
func TestRestoreTheUpdateJournalMissedIsNotRunAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		found  bool
		err    error
		mail   string
	}{
		{"restore finished", "completed", true, nil, "Update undone: pre-update backup restored"},
		{"restore ended otherwise", "failed", true, nil, "Update needs attention: restoring the backup was interrupted"},
		{"restore journal unreadable", "", false, errors.New("journal unreadable"), "Update rollback failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			up, rt := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
			rt.removed = map[string]bool{}
			up.Restore = func(context.Context, string) error {
				order = append(order, "restore")
				return nil
			}
			up.RestoreBegun = func(backupID string) (string, bool, error) {
				if backupID != "op1" {
					t.Fatalf("asked about backup %q", backupID)
				}
				return tc.status, tc.found, tc.err
			}
			heldUndo(t, up, nil)
			_ = up.Recover(context.Background())
			if containsStep(order, "restore") {
				t.Fatalf("order %v", order)
			}
			if notes := mailed(t, up); len(notes) != 1 || !strings.HasPrefix(notes[0], tc.mail) {
				t.Fatalf("notes %q", notes)
			}
		})
	}
	t.Run("no earlier restore", func(t *testing.T) {
		var order []string
		up, rt := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
		rt.removed = map[string]bool{}
		up.Restore = func(context.Context, string) error {
			order = append(order, "restore")
			return nil
		}
		up.RestoreBegun = func(string) (string, bool, error) { return "", false, nil }
		heldUndo(t, up, nil)
		if err := up.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		if !containsStep(order, "restore") {
			t.Fatalf("order %v", order)
		}
	})
}

// The restore journal ties a restore to the update by its backup ID and source.
func TestJournalFindsTheUpdateRestore(t *testing.T) {
	j := OpenJournal(t.TempDir() + "/restores.jsonl")
	for _, rec := range []RestoreRecord{
		{ID: "r1", BackupID: "op1", Source: "upload", Status: "completed"},
		{ID: "r2", BackupID: "op2", Source: RestoreSourceUpdate, Status: "completed"},
		{ID: "r3", BackupID: "op1", Source: RestoreSourceUpdate, Status: "failed"},
	} {
		if err := j.Put(journalRecord{Record: rec, Phase: phaseAccepted}); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := j.UpdateRestore("op1")
	if err != nil || !ok || got.ID != "r3" {
		t.Fatalf("got %+v %v %v", got, ok, err)
	}
	if _, ok, err := j.UpdateRestore("op3"); err != nil || ok {
		t.Fatalf("found a restore for an update that ran none: %v %v", ok, err)
	}
}

func ptr(s string) *string { return &s }

// A stopped one-shot whose log Docker can't read keeps its container for the next
// start, so a read that works later is the one used. After unreadableReportTries
// starts in a row the report counts as unknown: the new core never started, so the
// pre-update backup is restored and the supervisor starts again instead of failing
// every time.
func TestUnreadableReportOfAStoppedOneShotCountsAsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name string
		put  func(*testing.T, *Updater)
		id   string
		log  string
	}{
		{"core migrate", putStarting, "mig1", completeReport},
		{"core migrate-down", func(t *testing.T, up *Updater) {
			heldUndo(t, up, func(r *updateIntent) { r.RevertName = revertName })
		}, revertName, "2026-01-02T02:31:00Z reverted=3001,3000\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			up, rt := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
			rt.removed = map[string]bool{}
			rt.liveLogs = map[string]string{tc.id: tc.log}
			rt.failLiveLog = 1 << 30
			up.Restore = func(context.Context, string) error {
				order = append(order, "restore")
				return nil
			}
			tc.put(t, up)
			for try := 1; try < unreadableReportTries; try++ {
				if err := up.Recover(context.Background()); err == nil {
					t.Fatalf("start %d recovered without the report; order %v", try, order)
				}
				if stepIndex(order, "remove:"+tc.id) >= 0 || stepIndex(order, "revert:") >= 0 || containsStep(order, "restore") || len(mailed(t, up)) != 0 {
					t.Fatalf("start %d: order %v, notes %q", try, order, mailed(t, up))
				}
			}
			order = nil
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if stepIndex(order, "remove:"+tc.id) < 0 || stepIndex(order, "revert:") >= 0 || !containsStep(order, "restore") {
				t.Fatalf("order %v", order)
			}
			got, _, _ := up.Journal.Latest("op1")
			if got.RollbackPending || !got.terminal() {
				t.Fatalf("journal %+v", got)
			}
			if notes := mailed(t, up); len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: pre-update backup restored") {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}
