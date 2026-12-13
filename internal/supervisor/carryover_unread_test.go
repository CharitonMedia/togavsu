package supervisor

import (
	"errors"
	"testing"
)

// A module Togavsu can't sign in as (its login is off) leaves only that module's items and
// the items that need them refused; the detail view still lists everything, and a
// bring-back still writes the rest.
func TestCarryRowsUnreadModuleRefusesOnlyItsItems(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryNeedsFixture)
	db.unread = map[string]string{"storage": carryModuleOffReason}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	got := carryStatuses(d)
	if got["storage"].Status != CarryRefused || got["storage"].Reason != carryModuleOffReason {
		t.Fatalf("storage %s (%s)", got["storage"].Status, got["storage"].Reason)
	}
	for _, k := range []string{"version", "file"} {
		if got[k].Status != CarryRefused || got[k].Reason != carryNeedsUnreadReason {
			t.Errorf("%s %s (%s)", k, got[k].Status, got[k].Reason)
		}
	}
	for _, k := range []string{"pending", "newmatter", "onnew"} {
		if got[k].Status != CarryPending {
			t.Errorf("%s %s (%s), want it ready", k, got[k].Status, got[k].Reason)
		}
	}
	if got["changed"].Status != CarryConflict {
		t.Errorf("changed %s (%s)", got["changed"].Status, got["changed"].Reason)
	}

	// A named bring-back of an unread item is refused; nothing is written.
	_, err = c.BringBack(t.Context(), carryTestSet, []string{"storage"}, nil, false, false, "u1")
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("not refused: %v", err)
	}
	if db.applied != nil {
		t.Fatalf("written after a refusal: %v", db.applied)
	}

	// Bring back all writes everything else.
	if _, err := c.BringBack(t.Context(), carryTestSet, nil, nil, true, false, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(db.applied) != 1 {
		t.Fatalf("%v", db.applied)
	}
	wrote := map[string]bool{}
	for _, it := range db.applied[0] {
		wrote[it.Key] = true
	}
	for _, k := range []string{"storage", "version", "file"} {
		if wrote[k] {
			t.Errorf("%s written though its module can't be read", k)
		}
	}
	for _, k := range []string{"pending", "newmatter", "onnew"} {
		if !wrote[k] {
			t.Errorf("%s not written", k)
		}
	}
}

// recheck, right before the write, still fails the job when an item it would write
// can't be read.
func TestCarryRowsUnreadFailsRecheck(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryNeedsFixture)
	db.onRows = func(f *fakeCarryDB, n int) {
		if n > 1 {
			f.unread = map[string]string{"newmatter": carryModuleOffReason}
		}
	}
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"newmatter"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, _ := c.Job(carryTestSet, job.ID)
	if got.Status != "failed" || db.applied != nil {
		t.Fatalf("%+v %v", got, db.applied)
	}
}
