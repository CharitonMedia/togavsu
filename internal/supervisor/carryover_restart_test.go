package supervisor

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
