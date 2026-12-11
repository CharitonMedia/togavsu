package supervisor

import (
	"errors"
	"testing"
	"time"
)

const carryOpenJob = "job-20261211T020000Z-00000000000000b1"

// carryPutJob saves job on the test set.
func carryPutJob(t *testing.T, c *Carryover, job CarryJob) {
	t.Helper()
	if err := c.Store.PutJob(carryTestSet, job); err != nil {
		t.Fatal(err)
	}
}

// carryWantOpenRefusal checks err is the plain 409 refusal with want as its message.
func carryWantOpenRefusal(t *testing.T, err error, want string) {
	t.Helper()
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("not refused as busy: %v", err)
	}
	if code, status := PublicCode(err); code != "operation_in_progress" || status != 409 {
		t.Fatalf("code %s %d", code, status)
	}
	if got := publicMessage(err); got != want {
		t.Fatalf("message\n got %q\nwant %q", got, want)
	}
}

// A list whose finished job still owes a duty stays until the duty is done, since the
// job in its state file is what the scheduled retry and the next start work from.
func TestCarryDeleteWaitsForOpenDuties(t *testing.T) {
	for _, tc := range []struct {
		name string
		job  CarryJob
		want string
		edit func(*fakeCarryDB, *scriptRuntime)
	}{
		{
			name: "logins still off",
			job:  CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "completed", Items: []string{"pending"}, LockedRoles: []string{"mod_billing"}},
			want: "Carry-over " + carryTestSet + " can't be deleted yet: a bring-back from it isn't finished, because the database logins of the modules are still turned off. Togavsu keeps working on it on its schedule. Delete the list once that is done.",
		},
		{
			name: "core still down",
			job:  CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "failed", Items: []string{"pending"}, Stopped: []string{"core-1"}, Restart: true},
			want: "Carry-over " + carryTestSet + " can't be deleted yet: a bring-back from it isn't finished, because a core it stopped hasn't come back healthy yet. Togavsu keeps working on it on its schedule. Delete the list once that is done.",
			edit: func(_ *fakeCarryDB, rt *scriptRuntime) { rt.states = map[string]string{"core-1": "exited"} },
		},
		{
			name: "logins off and core down",
			job:  CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "completed", Items: []string{"pending"}, Stopped: []string{"core-1"}, Restart: true, LockedRoles: []string{"mod_billing"}},
			want: "Carry-over " + carryTestSet + " can't be deleted yet: a bring-back from it isn't finished, because the database logins of the modules are still turned off and a core it stopped hasn't come back healthy yet. Togavsu keeps working on it on its schedule. Delete the list once that is done.",
			edit: func(_ *fakeCarryDB, rt *scriptRuntime) { rt.states = map[string]string{"core-1": "exited"} },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, db, rt, _ := testCarryover(t)
			if tc.edit != nil {
				tc.edit(db, rt)
			}
			carryPutJob(t, c, tc.job)
			carryWantOpenRefusal(t, c.Delete(t.Context(), carryTestSet), tc.want)
			if _, err := c.Store.Meta(carryTestSet); err != nil {
				t.Fatalf("list removed: %v", err)
			}
			if release, ok := c.Gate.Try(); !ok {
				t.Fatal("gate still held")
			} else {
				release()
			}
			if err := c.tendJob(t.Context(), tc.job); err != nil {
				t.Fatal(err)
			}
			got, _ := c.Job(carryTestSet, tc.job.ID)
			if carryJobOpen(got) {
				t.Fatalf("still open after tending: %+v", got)
			}
			if err := c.Delete(t.Context(), carryTestSet); err != nil {
				t.Fatal(err)
			}
			if _, err := c.Store.Meta(carryTestSet); !errors.Is(err, ErrNotFound) {
				t.Fatalf("list still there: %v", err)
			}
		})
	}
}

// An unconfirmed job holds its list while its outcome can't be read, and still holds it
// once the outcome is recorded while a core it stopped is down.
func TestCarryDeleteWaitsForUnconfirmedJob(t *testing.T) {
	c, db, rt, _ := testCarryover(t)
	c.pause = func(time.Duration) {}
	rt.states = map[string]string{"core-1": "exited"}
	rt.failStart = "core-1"
	job := CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "running", Unconfirmed: true, Items: []string{"pending"}, Stopped: []string{"core-1"}, Restart: true}
	carryPutJob(t, c, job)
	db.committedErr = errors.New("psql: could not connect to server")
	if err := c.Delete(t.Context(), carryTestSet); !errors.Is(err, ErrBusy) {
		t.Fatalf("deleted while the outcome is unread: %v", err)
	}
	// The outcome reads now; the core is still down, so the list stays.
	db.mu.Lock()
	db.committedErr = nil
	db.commits = map[string]bool{job.ID: true}
	db.mu.Unlock()
	carryWantOpenRefusal(t, c.Delete(t.Context(), carryTestSet),
		"Carry-over "+carryTestSet+" can't be deleted yet: a bring-back from it isn't finished, because a core it stopped hasn't come back healthy yet. Togavsu keeps working on it on its schedule. Delete the list once that is done.")
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Unconfirmed || !got.Restart {
		t.Fatalf("%+v", got)
	}
	rt.failStart = ""
	if err := c.tendJob(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(t.Context(), carryTestSet); err != nil {
		t.Fatal(err)
	}
}

// An unconfirmed job alone: tendJob settles it, and the list can go.
func TestCarryDeleteAfterUnconfirmedSettles(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	c.pause = func(time.Duration) {}
	job := CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "running", Unconfirmed: true, Items: []string{"pending"}}
	carryPutJob(t, c, job)
	db.committedErr = errors.New("psql: could not connect to server")
	if err := c.Delete(t.Context(), carryTestSet); !errors.Is(err, ErrBusy) {
		t.Fatalf("deleted while the outcome is unread: %v", err)
	}
	if err := c.tendJob(t.Context(), job); err == nil {
		t.Fatal("tendJob settled an unreadable outcome")
	}
	db.mu.Lock()
	db.committedErr = nil
	db.mu.Unlock()
	if err := c.tendJob(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Job(carryTestSet, job.ID); got.Status != "failed" || carryJobOpen(got) {
		t.Fatalf("%+v", got)
	}
	if err := c.Delete(t.Context(), carryTestSet); err != nil {
		t.Fatal(err)
	}
}

func TestCarryOpenWhat(t *testing.T) {
	for _, tc := range []struct {
		job  CarryJob
		want string
	}{
		{CarryJob{Status: "running", Unconfirmed: true}, "Togavsu is still checking whether its records went in"},
		{CarryJob{Status: "running"}, "Togavsu is still checking whether its records went in"},
		{CarryJob{Status: "running", Unconfirmed: true, Restart: true, LockedRoles: []string{"m"}},
			"the database logins of the modules are still turned off and Togavsu is still checking whether its records went in, and the core it stopped stays stopped until then"},
		{CarryJob{Status: "completed", Restart: true}, "a core it stopped hasn't come back healthy yet"},
		{CarryJob{Status: "completed"}, "it isn't finished yet"},
	} {
		if got := carryOpenWhat(tc.job); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.job, got, tc.want)
		}
	}
}

// carryOpenRestoreHarness is carryRestoreHarness with the test set saved, so a job can
// be put on it, and no pause between commit record reads.
func carryOpenRestoreHarness(t *testing.T) (*Operations, *Carryover, *fakeCarryDB, *[]string) {
	t.Helper()
	ops, carry, _, order, _ := carryRestoreHarness(t, true)
	carry.pause = func(time.Duration) {}
	set, _ := carryFixture()
	if err := carry.Store.Save(set); err != nil {
		t.Fatal(err)
	}
	return ops, carry, carry.DB.(*fakeCarryDB), order
}

// A restore replaces the live database, where an unconfirmed bring-back's commit record
// is read, so it waits until that outcome is recorded. The refusal publishes no restore.
func TestRestoreWaitsForUnconfirmedBringBack(t *testing.T) {
	ops, carry, db, order := carryOpenRestoreHarness(t)
	meta, err := ops.Store.Create(t.Context(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	job := CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "running", Unconfirmed: true, Items: []string{"pending"}}
	carryPutJob(t, carry, job)
	db.committedErr = errors.New("psql: could not connect to server")
	rec, err := ops.Restore(t.Context(), meta.ID)
	carryWantOpenRefusal(t, err, "A restore can't start yet: a bring-back from carry-over "+carryTestSet+" is still being checked, because Togavsu is still checking whether its records went in. Togavsu keeps checking it on its schedule. Start the restore again once that is done.")
	if rec.ID != "" || containsStep(*order, "apply-dump") {
		t.Fatalf("restore went ahead: %+v %v", rec, *order)
	}
	if pending, _ := ops.Journal.Incomplete(); len(pending) != 0 {
		t.Fatalf("refused restore journaled: %+v", pending)
	}
	if release, ok := ops.Gate.Try(); !ok {
		t.Fatal("gate still held")
	} else {
		release()
	}
	// Once the record reads, admission settles the job itself and the restore runs.
	db.mu.Lock()
	db.committedErr = nil
	db.commits = map[string]bool{job.ID: true}
	db.mu.Unlock()
	rec, err = ops.Restore(t.Context(), meta.ID)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("%+v %v", rec, err)
	}
	if got, _ := carry.Job(carryTestSet, job.ID); got.Status != "completed" || got.Unconfirmed {
		t.Fatalf("%+v", got)
	}
	if stepIndex(*order, "apply-dump") < 0 {
		t.Fatalf("%v", *order)
	}
}

// A job a supervisor restart cut off has no recorded outcome either, so a restore waits
// for it too. The first admission can't settle its write and leaves the job unconfirmed
// with its core stopped; the next one settles it from the record (nothing written),
// starts the core and goes on.
func TestRestoreWaitsForCutOffBringBack(t *testing.T) {
	ops, carry, db, _ := carryOpenRestoreHarness(t)
	meta, err := ops.Store.Create(t.Context(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	job := CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "running", Items: []string{"pending"}, Stopped: []string{"core-1"}}
	carryPutJob(t, carry, job)
	db.committedErr = errors.New("psql: could not connect to server")
	_, err = ops.Restore(t.Context(), meta.ID)
	carryWantOpenRefusal(t, err, "A restore can't start yet: a bring-back from carry-over "+carryTestSet+" is still being checked, because Togavsu is still checking whether its records went in, and the core it stopped stays stopped until then. Togavsu keeps checking it on its schedule. Start the restore again once that is done.")
	db.mu.Lock()
	db.committedErr = nil
	db.mu.Unlock()
	if rec, err := ops.Restore(t.Context(), meta.ID); err != nil || rec.Status != "completed" {
		t.Fatalf("%+v %v", rec, err)
	}
	if got, _ := carry.Job(carryTestSet, job.ID); got.Status != "failed" || carryJobOpen(got) {
		t.Fatalf("%+v", got)
	}
}

// An update waits for a job whose logins are still off; a settle pass that turns them
// back on lets the next update go ahead.
func TestUpdateWaitsForOpenBringBack(t *testing.T) {
	ops, carry, db, _ := carryOpenRestoreHarness(t)
	ops.Updater = &Updater{Paused: true}
	job := CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "completed", Items: []string{"pending"}, LockedRoles: []string{"mod_billing"}}
	carryPutJob(t, carry, job)
	db.restoreErr = errors.New("psql: could not connect to server")
	db.restoreFails = 1
	_, err := ops.Update(t.Context(), false)
	carryWantOpenRefusal(t, err, "An update can't start yet: a bring-back from carry-over "+carryTestSet+" is still being checked, because the database logins of the modules are still turned off. Togavsu keeps checking it on its schedule. Start the update again once that is done.")
	if !notAttempted(err) {
		t.Fatal("the scheduler would count the refusal as a failed update")
	}
	if _, err := ops.Update(t.Context(), false); !errors.Is(err, ErrUpdatesPaused) {
		t.Fatalf("update still held after its logins came back: %v", err)
	}
	if got, _ := carry.Job(carryTestSet, job.ID); len(got.LockedRoles) != 0 {
		t.Fatalf("%+v", got)
	}
}

// Nothing open, nothing refused: BeforeSwap reads the lists and touches no job.
func TestCarryBeforeSwapNothingOpen(t *testing.T) {
	c, db, _, order := testCarryover(t)
	carryPutJob(t, c, CarryJob{ID: carryOpenJob, SetID: carryTestSet, Status: "completed", Items: []string{"pending"}})
	if err := c.BeforeSwap(t.Context(), "restore"); err != nil {
		t.Fatal(err)
	}
	if db.restores != 0 || len(*order) != 0 {
		t.Fatalf("BeforeSwap acted on a finished job: %v", *order)
	}
	var none *Carryover
	if err := none.BeforeSwap(t.Context(), "restore"); err != nil {
		t.Fatal(err)
	}
}

// A bring-back doesn't start while a restore or an update its journal holds open is
// still to be recovered, and leaves the gate free.
func TestCarryBringBackWaitsForUnresolvedRestore(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	c.Unresolved = func() error { return ErrRecoveryRequired }
	if _, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1"); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("bring-back started past an open restore: %v", err)
	}
	if len(db.applied) != 0 {
		t.Fatal("bring-back wrote")
	}
	if release, ok := c.Gate.Try(); !ok {
		t.Fatal("gate still held")
	} else {
		release()
	}
	if st, _ := c.Store.State(carryTestSet); len(st.Jobs) != 0 {
		t.Fatalf("job saved: %+v", st.Jobs)
	}
	c.Unresolved = func() error { return nil }
	if _, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(db.applied) != 1 {
		t.Fatalf("applied %d", len(db.applied))
	}
}

// Operations.Unresolved reads the restore journal.
func TestOperationsUnresolvedReadsJournal(t *testing.T) {
	ops, _, rt, _, _ := carryRestoreHarness(t, true)
	if err := ops.Unresolved(); err != nil {
		t.Fatal(err)
	}
	rt.health = errors.New("core is not healthy")
	meta, err := ops.Store.Create(t.Context(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := ops.Restore(t.Context(), meta.ID); err == nil || rec.Status != "running" {
		t.Fatalf("%+v %v", rec, err)
	}
	if err := ops.Unresolved(); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("open restore not reported: %v", err)
	}
}
