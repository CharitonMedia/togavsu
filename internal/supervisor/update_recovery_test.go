package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

// recoveryDecision is the table in togavsu-core-prd.md section 6, one case per row:
// no snapshot; the new core never started (a committed undo keeps the rolled-back
// database, anything else restores the snapshot, and a restore already done or
// under way isn't started again); and the new core started (the changes stay).
func TestRecoveryDecision(t *testing.T) {
	never := recoveryState{Open: true, Snapshot: true, Stopped: true}
	with := func(f func(*recoveryState)) recoveryState {
		s := never
		f(&s)
		return s
	}
	for _, tc := range []struct {
		name string
		s    recoveryState
		want recoveryStep
	}{
		{"nothing open", recoveryState{Snapshot: true, Stopped: true}, recoverNothing},
		{"update hasn't ended, no rollback began", with(func(s *recoveryState) { s.Stopped = false }), recoverNothing},
		{"row 1: no snapshot", with(func(s *recoveryState) { s.Snapshot = false }), recoverNoSnapshot},
		{"row 2: undo not begun", never, recoverRollback},
		{"row 2: undo committed", with(func(s *recoveryState) { s.UndoBegun = true; s.UndoDone = true }), recoverUndone},
		{"row 2: undo committed, cut off before the update ended", with(func(s *recoveryState) { s.Stopped = false; s.UndoBegun = true; s.UndoDone = true }), recoverUndone},
		{"row 2: undo failed, cut off, or report unreadable", with(func(s *recoveryState) { s.UndoBegun = true }), recoverRestore},
		{"row 2: undo cut off before the update ended", with(func(s *recoveryState) { s.Stopped = false; s.UndoBegun = true }), recoverRestore},
		{"row 2: earlier restore failed", with(func(s *recoveryState) { s.UndoBegun = true; s.Restore = restoreFailed }), recoverRestore},
		{"row 2: snapshot already restored", with(func(s *recoveryState) { s.UndoBegun = true; s.Restore = restoreCompleted }), recoverRestored},
		{"row 2: restore still under way", with(func(s *recoveryState) { s.UndoBegun = true; s.Restore = restoreUnfinished }), recoverRestoreUnfinished},
		{"row 3: new core started, undo not begun", with(func(s *recoveryState) { s.CoreStarted = true }), recoverLeaveForAdmin},
		{"row 3: new core started, undo begun", with(func(s *recoveryState) { s.CoreStarted = true; s.UndoBegun = true }), recoverLeaveForAdmin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := recoveryDecision(tc.s); got != tc.want {
				t.Fatalf("got %d, want %d", got, tc.want)
			}
		})
	}
}

const revertName = "togavsu-migrate-rev"

// revertID is the undo one-shot's container ID, which Docker saves its log under.
const revertID = "4f1c2b9a0d3e"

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
// reads the journal, the undo's report and the restore journal before it chooses,
// so a committed undo is reported and never followed by a restore, and everything
// else restores the pre-update backup exactly once.
func TestRecoveryAfterAStopAtEachUndoStep(t *testing.T) {
	const restored = "Update undone: pre-update backup restored"
	const reversed = "Update undone: database changes reversed"
	const interrupted = "Update needs attention: restoring the backup was interrupted"
	const committed = "2026-01-02T02:31:00Z reverted=3001,3000\n"
	named := func(r *updateIntent) { r.RevertName = revertName }
	created := func(r *updateIntent) { r.RevertName = revertName; r.RevertID = revertID }
	for _, tc := range []struct {
		name    string
		journal func(*updateIntent)
		live    *string
		saved   *string
		restore string // the restore journal's status for the backup, "" for none
		want    bool   // a restore runs now
		mail    string
	}{
		{name: "undo journaled as begun, container never made", journal: named, want: true, mail: restored},
		{name: "container made, its ID not journaled yet", journal: named, live: ptr(""), want: true, mail: restored},
		{name: "undo running, nothing printed yet", journal: created, live: ptr(""), want: true, mail: restored},
		{name: "undo refused before changing anything", journal: created, live: ptr("2026-01-02T02:31:00Z reverted=none\n"), want: true, mail: restored},
		{name: "undo committed, report in the container", journal: created, live: ptr(committed), mail: reversed},
		{name: "undo committed, container removed, report saved under its ID", journal: created, saved: ptr(committed), mail: reversed},
		{name: "undo committed, container removed, only the name journaled", journal: named, saved: ptr(committed), want: true, mail: restored},
		{name: "undo outcome journaled as committed", journal: func(r *updateIntent) { r.RevertUndone = true }, mail: reversed},
		{name: "undo outcome journaled as not committed", want: true, mail: restored},
		{name: "undo settled as unknown, container left", journal: func(r *updateIntent) { created(r); r.RevertSettled = true }, live: ptr(committed), want: true, mail: restored},
		{name: "restore journaled as begun, never accepted", journal: func(r *updateIntent) { r.RestoreStarted = true }, want: true, mail: restored},
		{name: "restore accepted and finished", journal: func(r *updateIntent) { r.RestoreStarted = true }, restore: "completed", mail: restored},
		{name: "restore accepted and failed", journal: func(r *updateIntent) { r.RestoreStarted = true }, restore: "failed", want: true, mail: restored},
		{name: "restore still under way", journal: func(r *updateIntent) { r.RestoreStarted = true }, restore: "running", mail: interrupted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			up, rt := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
			rt.removed = map[string]bool{}
			if tc.live != nil {
				rt.liveLogs = map[string]string{revertName: *tc.live, revertID: *tc.live}
			}
			if tc.saved != nil {
				rt.savedLogs = map[string]string{revertID: *tc.saved}
			}
			restores := 0
			up.Restore = func(context.Context, string) error {
				order = append(order, "restore")
				restores++
				return nil
			}
			up.RestoreBegun = func(string) (string, bool, error) {
				if restores > 0 {
					return "completed", true, nil
				}
				return tc.restore, tc.restore != "", nil
			}
			heldUndo(t, up, tc.journal)
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if stepIndex(order, "revert:") >= 0 || (restores == 1) != tc.want || restores > 1 {
				t.Fatalf("order %v", order)
			}
			got, _, _ := up.Journal.Latest("op1")
			if got.RollbackPending || got.RollbackStarted || got.RevertName != "" || got.RevertID != "" || !got.terminal() {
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

// Before the new core starts, a held rollback is settled the same way whether the
// update path or a recovery reaches it: a held undo that never began runs, and a
// started core leaves the changes for the admin, also with the undo begun.
func TestRecoveryRowsForAHeldRollback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		journal func(*updateIntent)
		revert  bool
		mail    string
	}{
		{"undo not begun runs now", func(r *updateIntent) { r.RollbackStarted = false; r.Status = "failed" }, true, "Update undone: database changes reversed"},
		{"new core started, undo not begun", func(r *updateIntent) { r.RollbackStarted = false; r.Status = "failed"; r.CandidateStarted = true }, false, "Update stopped: database changes left for you"},
		{"new core started, undo begun", func(r *updateIntent) { r.CandidateStarted = true }, false, "Update stopped: database changes left for you"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var order []string
			up, rt := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
			rt.removed = map[string]bool{}
			up.Restore = func(context.Context, string) error {
				order = append(order, "restore")
				return nil
			}
			heldUndo(t, up, tc.journal)
			if err := up.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if (stepIndex(order, "revert:") >= 0) != tc.revert || containsStep(order, "restore") {
				t.Fatalf("order %v", order)
			}
			if notes := mailed(t, up); len(notes) != 1 || !strings.HasPrefix(notes[0], tc.mail) {
				t.Fatalf("notes %q", notes)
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
// so a later recovery finds it there and doesn't restore the same backup again. A
// restore journal that can't be read decides nothing until the next start.
func TestRestoreTheUpdateJournalMissedIsNotRunAgain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  string
		found   bool
		err     error
		restore bool
		mail    string
	}{
		{"no earlier restore", "", false, nil, true, "Update undone: pre-update backup restored"},
		{"restore finished", "completed", true, nil, false, "Update undone: pre-update backup restored"},
		{"restore failed", "failed", true, nil, true, "Update undone: pre-update backup restored"},
		{"restore unfinished", "running", true, nil, false, "Update needs attention: restoring the backup was interrupted"},
		{"restore journal unreadable", "", false, errors.New("journal unreadable"), false, ""},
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
			err := up.Recover(context.Background())
			if (err != nil) != (tc.err != nil) || containsStep(order, "restore") != tc.restore {
				t.Fatalf("err %v, order %v", err, order)
			}
			notes := mailed(t, up)
			if tc.mail == "" {
				got, _, _ := up.Journal.Latest("op1")
				if len(notes) != 0 || !got.RollbackPending {
					t.Fatalf("decided without the restore journal: notes %q, journal %+v", notes, got)
				}
				return
			}
			if len(notes) != 1 || !strings.HasPrefix(notes[0], tc.mail) {
				t.Fatalf("notes %q", notes)
			}
		})
	}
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

// idReverter stands in for DockerMigrator.RunRevert: it reports the undo
// container's ID before the undo starts, then the supervisor is killed after the
// undo committed and its container was removed, before the outcome was journaled.
type idReverter struct {
	journal *UpdateJournal
	seen    updateIntent
	fail    error
	started bool
}

func (r *idReverter) Revert(context.Context, string, string, []int) error {
	panic("Revert called; RunRevert expected")
}

func (r *idReverter) RunRevert(_ context.Context, _, _ string, _ []int, created func(string) error) error {
	if err := created(revertID); err != nil {
		return fmt.Errorf("%w: journal the undo container: %v", ErrRevertFailed, err)
	}
	r.started = true
	if open, err := r.journal.Incomplete(); err == nil && len(open) == 1 {
		r.seen = open[0]
	}
	return r.fail
}

// The undo's container ID is journaled before the undo starts. Docker saves a
// removed container's log under its ID, so a supervisor killed after the undo
// committed and its container was removed, and before the outcome was journaled,
// finds the report by that ID on restart and restores nothing.
func TestUndoReportIsFoundByItsContainerIDAfterRemoval(t *testing.T) {
	var order []string
	up, _ := unstartedUpdater(t, &order, nil)
	rev := &idReverter{journal: up.Journal}
	up.Reverter = rev
	if _, err := up.Apply(context.Background(), true); err == nil {
		t.Fatal("the update with a new core that never started succeeded")
	}
	if !rev.started || rev.seen.RevertID != revertID || !rev.seen.RollbackStarted {
		t.Fatalf("journal when the undo started %+v", rev.seen)
	}

	// Restart on the journal as it stood while the undo ran: the container is gone
	// and its report is in the log saved under its ID.
	var after []string
	next, nrt := rollbackUpdater(t, &after, nil, &scriptReverter{order: &after})
	nrt.removed = map[string]bool{}
	nrt.savedLogs = map[string]string{revertID: "2026-01-02T02:31:00Z reverted=3001,3000\n"}
	restored := false
	next.Restore = func(context.Context, string) error { restored = true; return nil }
	if err := next.Journal.Put(rev.seen); err != nil {
		t.Fatal(err)
	}
	if err := next.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if restored || stepIndex(after, "revert:") >= 0 {
		t.Fatalf("restored %v, order %v", restored, after)
	}
	if notes := mailed(t, next); len(notes) != 1 || !strings.HasPrefix(notes[0], "Update undone: database changes reversed") {
		t.Fatalf("notes %q", notes)
	}
}

// Docker saves the undo container's log under its ID, not its name, and RunRevert
// hands that ID over before the undo starts. When the ID can't be handed over,
// the undo doesn't start and nothing changes.
func TestRunRevertReportsItsContainerID(t *testing.T) {
	serve := func(started *bool) *httptest.Server {
		var mu sync.Mutex
		gone := false
		mux := http.NewServeMux()
		mux.HandleFunc("/v1.44/images/create", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("{\"status\":\"Status: downloaded\"}\n"))
		})
		mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]string{"Id": "c0ffee0123456789"})
		})
		mux.HandleFunc("/v1.44/containers/c0ffee0123456789/start", func(w http.ResponseWriter, r *http.Request) {
			*started = true
			w.WriteHeader(http.StatusNoContent)
		})
		mux.HandleFunc("/v1.44/containers/c0ffee0123456789/stop", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotModified) })
		mux.HandleFunc("/v1.44/containers/c0ffee0123456789/wait", func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]int{"StatusCode": 0})
		})
		mux.HandleFunc("/v1.44/containers/c0ffee0123456789/logs", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("2026-01-02T02:31:00Z reverted=3001,3000\n"))
		})
		mux.HandleFunc("/v1.44/containers/c0ffee0123456789/json", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			if gone {
				http.Error(w, "no such container", http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"Id":"c0ffee0123456789","Name":"/togavsu-migrate-undo","State":{"Status":"exited","Running":false},"Config":{"Tty":true}}`))
		})
		mux.HandleFunc("/v1.44/containers/c0ffee0123456789", func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			gone = true
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		})
		return httptest.NewServer(mux)
	}
	t.Run("ID handed over", func(t *testing.T) {
		started := false
		srv := serve(&started)
		defer srv.Close()
		rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, LogDir: t.TempDir()}
		got := ""
		err := (DockerMigrator{Docker: rt}).RunRevert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000, 3001}, func(id string) error {
			if started {
				t.Fatal("the ID was handed over after the undo started")
			}
			got = id
			return nil
		})
		if err != nil || got != "c0ffee0123456789" {
			t.Fatalf("id %q err %v", got, err)
		}
		if logs, err := rt.SavedLog(got, logLabelMigrate); err != nil || revertedValue(logs) != "3001,3000" {
			t.Fatalf("saved log by ID %q %v", logs, err)
		}
		if _, err := rt.SavedLog("togavsu-migrate-undo", logLabelMigrate); !errors.Is(err, ErrNotFound) {
			t.Fatalf("saved log found by name: %v", err)
		}
	})
	t.Run("ID not handed over", func(t *testing.T) {
		started := false
		srv := serve(&started)
		defer srv.Close()
		rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, LogDir: t.TempDir()}
		err := (DockerMigrator{Docker: rt}).RunRevert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000}, func(string) error {
			return errors.New("journal full")
		})
		if !errors.Is(err, ErrRevertFailed) || started {
			t.Fatalf("err %v, started %v", err, started)
		}
	})
}

// The supervisor journals that the new core is starting, then stops before Docker
// gets the start request. The journal is copied at that moment and a fresh
// supervisor starts from it. Docker still shows the new core created, so it never
// ran and changed nothing: recovery clears the started mark before it removes the
// core, and the update's migrations are undone (row 2 of the table). When Docker
// shows that the core did run, the changes stay for the admin (row 3).
func TestStopBetweenTheStartIntentAndTheStartRequest(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
		undo  bool
		mail  string
	}{
		{name: "Docker never got the start", state: "created", undo: true, mail: "Update undone: database changes reversed"},
		{name: "the new core ran", state: "exited", mail: "Update stopped: database changes left for you"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first []string
			up, rt := rollbackUpdater(t, &first, errors.New("unhealthy"), &scriptReverter{order: &first})
			var snap []byte
			var next ContainerInfo
			rt.beforeStart = func(id string) {
				if snap != nil || !strings.HasPrefix(id, "new-") {
					return
				}
				raw, err := os.ReadFile(up.Journal.path)
				if err != nil {
					t.Fatal(err)
				}
				snap = raw
				for _, c := range rt.started {
					if c.ID == id {
						next = c
					}
				}
			}
			_, _ = up.Apply(context.Background(), true)
			if snap == nil {
				t.Fatalf("the new core was never started: %v", first)
			}

			var order []string
			again, rt2 := rollbackUpdater(t, &order, nil, &scriptReverter{order: &order})
			if err := os.WriteFile(again.Journal.path, snap, 0o600); err != nil {
				t.Fatal(err)
			}
			pending, err := again.Journal.Incomplete()
			if err != nil || len(pending) != 1 {
				t.Fatalf("pending %+v %v", pending, err)
			}
			if rec := pending[0]; !rec.CandidateStarted || !rec.RollbackPending || rec.NextID != next.ID || rec.BackupID == "" {
				t.Fatalf("journal at the stop %+v", rec)
			}
			next.State, next.Running = tc.state, false
			rt2.started = []ContainerInfo{next}
			if err := again.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			if stepIndex(order, "remove:"+next.ID) < 0 {
				t.Fatalf("the new core was not removed: %v", order)
			}
			if reverted := stepIndex(order, "revert:"); (reverted >= 0) != tc.undo || (tc.undo && reverted < stepIndex(order, "remove:"+next.ID)) || containsStep(order, "restore") {
				t.Fatalf("order %v", order)
			}
			got, _, _ := again.Journal.Latest(pending[0].ID)
			if got.RollbackPending || !got.terminal() || got.CandidateStarted == tc.undo {
				t.Fatalf("journal %+v", got)
			}
			notes := mailed(t, again)
			if len(notes) != 1 || !strings.HasPrefix(notes[0], tc.mail) {
				t.Fatalf("notes %q", notes)
			}
		})
	}
}
