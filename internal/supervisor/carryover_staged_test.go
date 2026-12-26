package supervisor

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A database whose max_prepared_transactions is too low for the job's steps refuses
// the job before any core stops, with the message that points to the upgrade steps, and the items stay pending.
func TestCarryRestartNeededRefusesBeforeStopping(t *testing.T) {
	c, db, _, order := testCarryover(t)
	db.readyErr = ErrCarryRestartNeeded
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "failed" || got.Error != ErrCarryRestartNeeded.Error() || !strings.Contains(got.Error, "Upgrade an older install in docs/release/INSTALL.md") || strings.Contains(got.Error, "Restart Togavsu") {
		t.Fatalf("%+v", got)
	}
	if containsStep(*order, "stop:core-1") || containsStep(*order, "apply") || len(got.Stopped) != 0 {
		t.Fatalf("a refused job stopped or wrote: %v", *order)
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State == CarryApplied {
		t.Fatalf("%+v", st.Marks["pending"])
	}
}

// A job in steps whose later step fails keeps the earlier step: its items are marked
// applied, the rest stay on the list, and the job says so.
func TestCarryStepsStopPartway(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	db.steps = [][]string{{"pending", "h1", "h2"}, {"gone"}}
	db.failStep = 2
	db.stepErr = errors.New("psql: the database refused the change")
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending", "gone"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if len(got.Items) != 4 {
		t.Fatalf("items %v", got.Items)
	}
	want := "Togavsu brought back 3 of the 4 records, in steps, and then stopped. The other 1 weren't written and are still on the list. Bring them back again. Cause: "
	if got.Status != "failed" || got.Applied != 3 || !strings.HasPrefix(got.Error, want) || !strings.Contains(got.Error, "the database refused the change") {
		t.Fatalf("%+v", got)
	}
	if !got.Staged || got.Write != nil || got.Waves != 1 || strings.Join(got.Written, ",") != "pending,h1,h2" {
		t.Fatalf("steps on the job %+v", got)
	}
	st, _ := c.Store.State(carryTestSet)
	for _, k := range []string{"pending", "h1", "h2"} {
		if st.Marks[k].State != CarryApplied || st.Marks[k].Job != job.ID {
			t.Fatalf("%s %+v", k, st.Marks[k])
		}
	}
	if st.Marks["gone"].State == CarryApplied {
		t.Fatalf("gone %+v", st.Marks["gone"])
	}
	if !containsStep(*order, "restart:core-1") || rt.states["core-1"] != "running" {
		t.Fatalf("core not restarted: %v", *order)
	}
	notices, _ := c.Outbox.List()
	if len(notices) != 1 || notices[0].Subject != "Bringing back saved work failed" || !strings.Contains(notices[0].Body, "3 of the 4 records") {
		t.Fatalf("%+v", notices)
	}
	// Bringing the rest back again writes only what is left, from the next step on.
	db.failStep = 0
	again, err := c.BringBack(t.Context(), carryTestSet, []string{"gone"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Job(carryTestSet, again.ID); got.Status != "completed" || got.Applied != 1 {
		t.Fatalf("%+v", got)
	}
}

// A step cut off once its sessions all prepared and it was saved as committing is
// committed by the job before it records an outcome, and the job completes.
func TestCarryStepCutCommits(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	db.steps = [][]string{{"pending", "h1", "h2"}}
	db.cutStep = 1
	db.stepErr = errors.New("psql: server closed the connection unexpectedly")
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Applied != 3 || got.Error != "" || got.Write != nil {
		t.Fatalf("%+v", got)
	}
	if len(db.prepared) != 0 || db.ends == 0 {
		t.Fatalf("prepared %v, ends %d", db.prepared, db.ends)
	}
	st, _ := c.Store.State(carryTestSet)
	if st.Marks["pending"].State != CarryApplied {
		t.Fatalf("%+v", st.Marks["pending"])
	}
}

// A step's session still in the database once its psql returned is ended before the
// step is settled (EndWrite): the step saved as committing is then committed, the job
// records its outcome, and only then does the core start.
func TestCarryStepOpenSessionEndedBeforeSettle(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	c.pause = func(time.Duration) {}
	db.steps = [][]string{{"pending", "h1", "h2"}}
	db.cutStep = 1
	db.stepErr = errors.New("psql: server closed the connection unexpectedly")
	// Without EndWrite every settle would find the step's session open.
	db.endOpen = 100
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Unconfirmed || got.Write != nil || got.Applied != 3 || db.endWrites == 0 {
		t.Fatalf("%+v", got)
	}
	if len(db.prepared) != 0 {
		t.Fatalf("prepared %v", db.prepared)
	}
	if carryStepAt(t, *order, "end-write") > carryStepAt(t, *order, "restart:core-1") || rt.states["core-1"] != "running" {
		t.Fatalf("order %v", *order)
	}
}

// A step cut off while the database can't be reached stays prepared, and the core stays
// stopped: nothing starts while the step could still commit trust ledger rows. Once the
// database answers, the scheduled retry commits the step, records the outcome, and only
// then starts the core.
func TestCarryStepHeldUntilDatabaseAnswers(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	c.pause = func(time.Duration) {}
	db.steps = [][]string{{"pending", "h1", "h2"}}
	db.cutStep = 1
	db.stepErr = errors.New("psql: server closed the connection unexpectedly")
	db.committedErr = errors.New("psql: could not connect to server")
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"pending"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "running" || !got.Unconfirmed || !got.Restart || got.Write == nil || got.Write.Phase != CarryPhaseCommitting {
		t.Fatalf("%+v", got)
	}
	if len(db.prepared) != 1 || containsStep(*order, "restart:core-1") || rt.states["core-1"] == "running" {
		t.Fatalf("prepared %v order %v", db.prepared, *order)
	}
	db.mu.Lock()
	db.committedErr = nil
	db.mu.Unlock()
	*order = nil
	if err := c.RetryRestarts(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ = c.Job(carryTestSet, job.ID)
	if got.Status != "completed" || got.Restart || len(db.prepared) != 0 || rt.states["core-1"] != "running" {
		t.Fatalf("%+v prepared %v", got, db.prepared)
	}
	if carryStepAt(t, *order, "end-write") > carryStepAt(t, *order, "restart:core-1") {
		t.Fatalf("order %v", *order)
	}
}

// After a supervisor restart, a step saved as committing is committed, and one still
// preparing is rolled back; a job that committed earlier steps keeps them either way.
func TestCarryRecoverStep(t *testing.T) {
	for _, tc := range []struct {
		name    string
		phase   string
		written []string
		status  string
		applied []string
		subject string
	}{
		{"committing commits", CarryPhaseCommitting, nil, "completed", []string{"pending", "h1"}, "Saved work was brought back"},
		{"preparing rolls back", CarryPhasePreparing, nil, "interrupted", nil, "Bringing back saved work was interrupted"},
		{"earlier steps stay", CarryPhasePreparing, []string{"h1"}, "interrupted", []string{"h1"}, "Bringing back saved work was interrupted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, db, rt, order := testCarryover(t)
			rt.states = map[string]string{"core-1": "exited"}
			id := "job-20261211T020000Z-0000000000000009"
			wave := len(tc.written) + 1
			gid := carryWaveGid(id, wave, 0)
			var keys []string
			var items []CarryItem
			set, _, err := c.Store.Load(carryTestSet)
			if err != nil {
				t.Fatal(err)
			}
			for _, it := range set.Items {
				if it.Key == "pending" || (it.Key == "h1" && len(tc.written) == 0) {
					keys = append(keys, it.Key)
					items = append(items, it)
				}
			}
			db.prepared = map[string]fakePrepared{gid: {record: carryWaveRecord(id, wave), items: items}}
			if len(tc.written) > 0 {
				db.commits = map[string]bool{carryWaveRecord(id, 1): true}
			}
			job := CarryJob{ID: id, SetID: carryTestSet, Status: "running", Items: []string{"pending", "h1"}, Stopped: []string{"core-1"}, By: "u1",
				Staged: true, Written: tc.written, Waves: len(tc.written),
				Write: &CarryWrite{Wave: wave, Phase: tc.phase, Gids: []string{gid}, Items: keys}}
			if err := c.Store.PutJob(carryTestSet, job); err != nil {
				t.Fatal(err)
			}
			if tc.phase == CarryPhaseCommitting {
				unwritable := errors.New("synthetic: state temporarily unwritable")
				c.Store.failFinish = func() error { return unwritable }
				if err := c.Recover(t.Context()); !errors.Is(err, unwritable) {
					t.Fatalf("startup recovery: %v", err)
				}
				got, err := c.Job(carryTestSet, id)
				if err != nil || got.Write == nil || got.Write.Phase != CarryPhaseCommitting ||
					!db.commits[carryWaveRecord(id, wave)] || containsStep(*order, "restart:core-1") {
					t.Fatalf("durable commit decision: %+v, order %v, err %v", got, *order, err)
				}
				c.Store.failFinish = nil
				if err := c.RetryRestarts(t.Context()); err != nil {
					t.Fatal(err)
				}
				if len(db.applied) != 1 {
					t.Fatalf("the committed step was replayed: %+v", db.applied)
				}
			} else if err := c.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !containsStep(*order, "restart:core-1") {
				t.Fatalf("stopped core not started: %v", *order)
			}
			got, _ := c.Job(carryTestSet, id)
			if got.Status != tc.status || got.Write != nil || got.Applied != len(tc.applied) {
				t.Fatalf("%+v", got)
			}
			if len(tc.written) > 0 && !strings.Contains(got.Error, "brought back 1 of the 2 records") {
				t.Fatalf("error %q", got.Error)
			}
			if len(db.prepared) != 0 {
				t.Fatalf("prepared left %v", db.prepared)
			}
			st, _ := c.Store.State(carryTestSet)
			for _, k := range []string{"pending", "h1"} {
				if (st.Marks[k].State == CarryApplied) != strings.Contains(strings.Join(tc.applied, ","), k) {
					t.Fatalf("%s %+v", k, st.Marks[k])
				}
			}
			notices, _ := c.Outbox.List()
			if len(notices) != 1 || notices[0].Subject != tc.subject {
				t.Fatalf("%+v", notices)
			}
		})
	}
}
