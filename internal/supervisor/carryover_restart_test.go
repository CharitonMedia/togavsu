package supervisor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// carryLostCoreDown runs a bring-back of "pending" whose write commits but loses its
// answer while the database can't be reached, and whose core then fails to start. edit
// runs on the fakes before the job starts. It returns the job as saved.
func carryLostCoreDown(t *testing.T, edit func(db *fakeCarryDB)) (*Carryover, *fakeCarryDB, *scriptRuntime, *[]string, CarryJob) {
	t.Helper()
	c, db, rt, order := testCarryover(t)
	c.pause = func(time.Duration) {}
	db.lostAnswer = errors.New("psql: server closed the connection unexpectedly")
	db.committedErr = errors.New("psql: could not connect to server")
	rt.failStart = "core-1"
	if edit != nil {
		edit(db)
	}
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "running" || !got.Unconfirmed || !got.Restart || rt.states["core-1"] == "running" || !c.restarts.Load() {
		t.Fatalf("setup: job %+v core %q restarts %v", got, rt.states["core-1"], c.restarts.Load())
	}
	return c, db, rt, order, got
}

// carryNoticeCount counts the admin notices with subject.
func carryNoticeCount(t *testing.T, c *Carryover, subject string) int {
	t.Helper()
	notices, err := c.Outbox.List()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, m := range notices {
		if m.Subject == subject {
			n++
		}
	}
	return n
}

// A write that lost its answer, followed by a core that failed to start, leaves the job
// running, unconfirmed and marked for restart. The scheduled retry starts the core once
// it can, even though the outcome is still open, and records the outcome once the
// commit record answers; until the write's session has ended it records nothing.
func TestCarryLostAnswerCoreDownRetriedUntilSettled(t *testing.T) {
	c, db, rt, order, job := carryLostCoreDown(t, nil)
	if carryNoticeCount(t, c, "Bringing back saved work needs a check") != 1 {
		t.Fatal("no notice that the write needs a check")
	}
	// The database and the core are both still down: nothing is recorded, nothing is lost.
	if err := c.RetryRestarts(t.Context()); err == nil {
		t.Fatal("retry reported success while the core and the database are down")
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "running" || !got.Unconfirmed || !got.Restart || !c.restarts.Load() {
		t.Fatalf("%+v restarts %v", got, c.restarts.Load())
	}
	// The core can start again, and the database answers, but the write's session is
	// still open: the core starts and the outcome waits.
	rt.failStart = ""
	db.mu.Lock()
	db.committedErr = nil
	db.openReads = carryCommitReads
	db.mu.Unlock()
	*order = nil
	if err := c.RetryRestarts(t.Context()); err == nil || !strings.Contains(err.Error(), "still can't read") {
		t.Fatalf("retry with the session open: %v", err)
	}
	if rt.states["core-1"] != "running" || !containsStep(*order, "health") {
		t.Fatalf("core not started while the outcome is open: %v", *order)
	}
	got, _ = c.Job(carryTestSet, job.ID)
	if got.Status != "running" || !got.Unconfirmed || got.Restart || got.Applied != 0 {
		t.Fatalf("outcome recorded while the write's session was open: %+v", got)
	}
	if carryNoticeCount(t, c, "Togavsu is running again") != 1 {
		t.Fatal("no notice that the core is back")
	}
	// The session has ended: the next scheduled pass records the outcome.
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ = c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Unconfirmed || got.Restart || got.Applied != len(got.Items) {
		t.Fatalf("%+v", got)
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State != CarryApplied || st.Marks["pending"].Job != job.ID {
		t.Fatalf("%+v", st.Marks["pending"])
	}
	if carryNoticeCount(t, c, "Saved work was brought back") != 1 {
		t.Fatal("no notice of the outcome")
	}
	// Nothing is open now, so the next scheduled call reads nothing.
	*order = nil
	if err := c.RetryRestarts(t.Context()); err != nil || len(*order) != 0 || c.restarts.Load() {
		t.Fatalf("idle retry did work: %v %v", err, *order)
	}
}

// An outcome settled while the core still can't start keeps the core start on the job:
// the scheduled retry keeps trying it, the outcome stays as recorded, and the core
// comes back once it can. The request that settles the job doesn't drop the retry even
// when an earlier scheduled pass had nothing left to do.
func TestCarrySettledOutcomeKeepsCoreRetry(t *testing.T) {
	c, db, rt, order, job := carryLostCoreDown(t, nil)
	db.mu.Lock()
	db.committedErr = nil
	db.mu.Unlock()
	// As if the scheduled pass had cleared its flag: settling must raise it again.
	c.restarts.Store(false)
	if _, err := c.LeaveOut(t.Context(), carryTestSet, []string{"skip"}, nil, false, true, "u1"); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Unconfirmed || !got.Restart || got.Applied != len(got.Items) || !strings.Contains(got.Error, "keeps trying") {
		t.Fatalf("settling dropped the core start: %+v", got)
	}
	if !c.restarts.Load() {
		t.Fatal("settling left the scheduled retry off while the core is down")
	}
	for range 3 {
		*order = nil
		if err := c.RetryRestarts(t.Context()); err == nil {
			t.Fatal("retry reported success while the core can't start")
		}
		if !containsStep(*order, "restart:core-1") {
			t.Fatalf("core start not tried: %v", *order)
		}
		got, _ = c.Job(carryTestSet, job.ID)
		if got.Status != "completed" || !got.Restart || got.Applied != len(got.Items) || !c.restarts.Load() {
			t.Fatalf("%+v restarts %v", got, c.restarts.Load())
		}
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State != CarryApplied {
		t.Fatalf("%+v", st.Marks["pending"])
	}
	if n := carryNoticeCount(t, c, "Saved work was brought back"); n != 1 {
		t.Fatalf("outcome notices %d", n)
	}
	rt.failStart = ""
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ = c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Restart || rt.states["core-1"] != "running" {
		t.Fatalf("%+v core %q", got, rt.states["core-1"])
	}
	if carryNoticeCount(t, c, "Togavsu is running again") != 1 {
		t.Fatal("no notice that the core is back")
	}
}

// Logins that fail to come back on hold the core start, but not the outcome: the
// scheduled retry records the outcome at once, turns the logins on at the next pass,
// and starts the core after them.
func TestCarryLoginRetryThenCoreStart(t *testing.T) {
	c, db, rt, order, job := carryLostCoreDown(t, func(db *fakeCarryDB) {
		db.roles = []string{"core_app", "mod_a_1234"}
		db.restoreErr, db.restoreFails = errors.New("psql: connection refused"), 1
	})
	if len(job.LockedRoles) != 2 {
		t.Fatalf("%+v", job)
	}
	rt.failStart = ""
	db.mu.Lock()
	db.committedErr = nil
	db.restoreFails = 1
	db.mu.Unlock()
	*order = nil
	if err := c.RetryRestarts(t.Context()); err == nil {
		t.Fatal("retry reported success while the logins are off")
	}
	if containsStep(*order, "restart:core-1") || rt.states["core-1"] == "running" {
		t.Fatalf("core started before its logins were on: %v", *order)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Unconfirmed || got.Applied != len(got.Items) || !got.Restart || len(got.LockedRoles) != 2 || !strings.Contains(got.Error, "logins") {
		t.Fatalf("%+v", got)
	}
	if !c.restarts.Load() {
		t.Fatal("scheduled retry turned off with logins and a core still down")
	}
	*order = nil
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if carryStepAt(t, *order, "logins-on") > carryStepAt(t, *order, "restart:core-1") {
		t.Fatalf("order %v", *order)
	}
	got, _ = c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Restart || len(got.LockedRoles) != 0 || len(db.locked) != 0 || rt.states["core-1"] != "running" {
		t.Fatalf("%+v locked %v", got, db.locked)
	}
	if carryNoticeCount(t, c, "Database logins are back on") != 1 || carryNoticeCount(t, c, "Togavsu is running again") != 1 {
		t.Fatal("missing notices")
	}
}

// A supervisor that starts with such a job on file starts its core and settles its
// outcome at startup, whichever answers first.
func TestCarryRecoverStartsCoreOfUnconfirmedJob(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	c.pause = func(time.Duration) {}
	rt.states = map[string]string{"core-1": "exited"}
	job := CarryJob{ID: "job-20261211T020000Z-0000000000000004", SetID: carryTestSet, Status: "running", Unconfirmed: true,
		Items: []string{"pending"}, By: "u1", Stopped: []string{"core-1"}, Restart: true}
	if err := c.Store.PutJob(carryTestSet, job); err != nil {
		t.Fatal(err)
	}
	db.commits = map[string]bool{job.ID: true}
	db.committedErr = errors.New("psql: could not connect to server")
	if err := c.Recover(t.Context()); err == nil {
		t.Fatal("recover reported the outcome read")
	}
	if !containsStep(*order, "restart:core-1") || rt.states["core-1"] != "running" {
		t.Fatalf("core not started: %v", *order)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "running" || !got.Unconfirmed || got.Restart || !c.restarts.Load() {
		t.Fatalf("%+v restarts %v", got, c.restarts.Load())
	}
	db.mu.Lock()
	db.committedErr = nil
	db.mu.Unlock()
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ = c.Job(carryTestSet, job.ID); got.Status != "completed" || got.Unconfirmed {
		t.Fatalf("%+v", got)
	}
}

// A bring-back that can't save which cores it is about to stop stops none of them.
func TestCarryBringBackStopsNothingWithoutAStopRecord(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	state := filepath.Join(c.Store.Dir, carryTestSet+".state.json")
	rt.onList = func() {
		// The state file can't be read or replaced once a directory stands in its place.
		if err := os.Remove(state); err != nil {
			t.Error(err)
		}
		if err := os.Mkdir(state, 0o700); err != nil {
			t.Error(err)
		}
	}
	if _, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if containsStep(*order, "stop:core-1") {
		t.Fatalf("core stopped with no saved stop record: %v", *order)
	}
	if db.applied != nil {
		t.Fatalf("records written: %v", db.applied)
	}
	notices, _ := c.Outbox.List()
	if len(notices) != 1 || notices[0].Subject != "Bringing back saved work failed" || !strings.Contains(notices[0].Body, "couldn't save which cores") {
		t.Fatalf("%+v", notices)
	}
}

// A core that doesn't come back healthy after a bring-back stays on the job until it
// does: the scheduled retry starts it again and clears the mark.
func TestCarryRestartFailureIsRetried(t *testing.T) {
	c, _, rt, order := testCarryover(t)
	rt.health = errors.New("not healthy yet")
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || !got.Restart || len(got.Stopped) != 1 || !strings.Contains(got.Error, "keeps trying") {
		t.Fatalf("%+v", got)
	}
	if err := c.RetryRestarts(t.Context()); err == nil {
		t.Fatal("retry reported success while the core is still unhealthy")
	}
	if got, _ := c.Job(carryTestSet, job.ID); !got.Restart {
		t.Fatalf("restart mark cleared too early: %+v", got)
	}
	rt.health = nil
	*order = nil
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !containsStep(*order, "health") {
		t.Fatalf("no restart tried: %v", *order)
	}
	if got, _ := c.Job(carryTestSet, job.ID); got.Restart {
		t.Fatalf("restart mark kept after the core came back: %+v", got)
	}
	notices, _ := c.Outbox.List()
	if last := notices[len(notices)-1]; last.Subject != "Togavsu is running again" {
		t.Fatalf("%+v", notices)
	}
	// Nothing is pending now, so the next scheduled call reads nothing.
	*order = nil
	if err := c.RetryRestarts(t.Context()); err != nil || len(*order) != 0 {
		t.Fatalf("idle retry did work: %v %v", err, *order)
	}
}

// A supervisor that restarts with such a job on file starts its cores at startup.
func TestCarryRecoverRetriesRestart(t *testing.T) {
	c, _, rt, order := testCarryover(t)
	rt.states = map[string]string{"core-1": "exited"}
	job := CarryJob{ID: "job-20261211T020000Z-0000000000000002", SetID: carryTestSet, Status: "completed",
		Items: []string{"pending"}, Stopped: []string{"core-1"}, Restart: true}
	if err := c.Store.PutJob(carryTestSet, job); err != nil {
		t.Fatal(err)
	}
	if err := c.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !containsStep(*order, "restart:core-1") {
		t.Fatalf("core not started: %v", *order)
	}
	if got, _ := c.Job(carryTestSet, job.ID); got.Restart || got.Status != "completed" {
		t.Fatalf("%+v", got)
	}
}
