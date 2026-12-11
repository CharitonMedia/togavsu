package supervisor

import (
	"strings"
	"testing"
)

// carryJobOf runs a bring-back to the end and returns its job.
func carryJobOf(t *testing.T, c *Carryover, keys, skip []string, all, force bool) CarryJob {
	t.Helper()
	job, err := c.BringBack(t.Context(), carryTestSet, keys, skip, all, force, "u1")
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
	return got
}

func TestCarryBringBackRechecksAfterStop(t *testing.T) {
	c, db, rt, order := testCarryover(t)
	// The first read chooses the items; the second runs once the core has stopped. Staff
	// save over "same" in between.
	db.onRows = func(f *fakeCarryDB, n int) {
		if n == 2 {
			f.rows["same"] = []string{"time", "r2", "saved meanwhile", "m1"}
		}
	}
	got := carryJobOf(t, c, []string{"pending", "same"}, nil, false, false)
	if got.Status != "failed" || got.Applied != 0 || !strings.Contains(got.Error, "Nothing was written") || !strings.Contains(got.Error, "Staff saved 1 change") {
		t.Fatalf("%+v", got)
	}
	if len(db.applied) != 0 {
		t.Fatalf("wrote %d batches over new work", len(db.applied))
	}
	seq := strings.Join(*order, " ")
	if strings.Index(seq, "stop:core-1") < 0 || !containsStep(*order, "restart:core-1") || rt.states["core-1"] != "running" {
		t.Fatalf("order %v", *order)
	}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if st := carryStatuses(d); st["same"].Status != CarryConflict || st["pending"].Status != CarryPending {
		t.Fatalf("%+v %+v", st["same"], st["pending"])
	}
}

// A forced item replaces the change the admin saw. One saved over it in the moment
// before the cores stopped (moved to a walled matter, say) fails the job, and nothing
// is written.
func TestCarryBringBackForcedItemIsRechecked(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	got := carryJobOf(t, c, []string{"changed"}, nil, false, true)
	if got.Status != "completed" || got.Applied != 1 {
		t.Fatalf("%+v", got)
	}

	c, db, _, _ = testCarryover(t)
	db.onRows = func(f *fakeCarryDB, n int) {
		if n == 2 {
			f.rows["changed"] = []string{"time", "r3", "edited again", "m9"}
		}
	}
	got = carryJobOf(t, c, []string{"changed"}, nil, false, true)
	if got.Status != "failed" || got.Applied != 0 || db.applied != nil {
		t.Fatalf("%+v", got)
	}
}

// The caller checked walls on the list it read. A record staff moved to another matter
// after that is refused, so a forced bring-back never writes over a record now on a
// matter the caller wasn't checked against.
func TestCarryBringBackCheckedRefusesAMovedRecord(t *testing.T) {
	c, db, _, _ := testCarryover(t)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if st := carryStatuses(d); st["changed"].MatterNow != "" {
		t.Fatalf("matter_now on a record that didn't move: %+v", st["changed"])
	}
	db.rows["changed"] = []string{"time", "r3", "edited", "m9"}
	if d, _ = c.Detail(t.Context(), carryTestSet); carryStatuses(d)["changed"].MatterNow != "m9" {
		t.Fatalf("matter_now: %+v", carryStatuses(d)["changed"])
	}
	_, err = c.BringBackChecked(t.Context(), carryTestSet, []string{"changed"}, nil, false, true, "u1", map[string]string{"changed": ""})
	if got := carryRefused(t, err); strings.Join(got, ",") != "changed" {
		t.Fatalf("refused %v", got)
	}
	job, err := c.BringBackChecked(t.Context(), carryTestSet, []string{"changed"}, nil, false, true, "u1", map[string]string{"changed": "m9"})
	if err != nil || job.Status != "running" {
		t.Fatalf("%+v %v", job, err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestCarryBringBackAllSkips(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	// "pending" is on a matter walled from the admin: it stays, and so do r1's history rows.
	// h3 goes with "skip", which was left out, so it stays too.
	got := carryJobOf(t, c, nil, []string{"pending"}, true, false)
	if want := "same,gone,nullcol"; got.Status != "completed" || strings.Join(got.Items, ",") != want {
		t.Fatalf("%+v, want %s", got, want)
	}
	st, _ := c.Store.State(carryTestSet)
	for _, k := range []string{"pending", "h1", "h2"} {
		if st.Marks[k].State == CarryApplied {
			t.Fatalf("%s brought back though skipped", k)
		}
	}
}

func TestCarryLeaveOutAllSkips(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	d, err := c.LeaveOut(t.Context(), carryTestSet, nil, []string{"same"}, true, false, "u2")
	if err != nil {
		t.Fatal(err)
	}
	got := carryStatuses(d)
	if got["same"].Status != CarryPending || got["pending"].Status != CarryLeftOut {
		t.Fatalf("%+v %+v", got["same"], got["pending"])
	}
}

func TestCarryMirrorRowsComeWithTheirRecord(t *testing.T) {
	mirror := func(key, table, op string, cols, row []string) CarryItem {
		it := CarryItem{Key: key, Table: table, RecordID: row[0], Op: op, History: true, Mirror: true, KeyColumns: []string{"id"}}
		if op == CarryDeleted {
			it.RestoredColumns, it.Restored = cols, row
		} else {
			it.SavedColumns, it.Saved = cols, row
		}
		return it
	}
	c, db, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items,
			// The core.matters copy of r1, and an invoice line of r5, deleted with it.
			mirror("m-r1", "core.matters", CarryAdded, []string{"id", "name"}, []string{"r1", "Smith"}),
			mirror("l-r5", "core.invoice_lines", CarryDeleted, []string{"id", "invoice_id"}, []string{"l9", "r5"}),
			mirror("m-r2", "core.matters", CarryAdded, []string{"id", "name"}, []string{"r2", "Jones"}),
		)
		db.schema["core.matters"] = CarryLiveTable{Columns: []string{"id", "name"}, Key: []string{"id"}}
		db.schema["core.invoice_lines"] = CarryLiveTable{Columns: []string{"id", "invoice_id"}, Key: []string{"id"}}
		db.rows["l-r5"] = []string{"l9", "r5"}
	})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	st := carryStatuses(d)
	if _, listed := st["m-r1"]; listed || d.History != 3 || st["pending"].HistoryCount != 2 {
		t.Fatalf("mirror rows listed or counted as history: %d items, history %d, %+v", len(d.Items), d.History, st["pending"])
	}
	got := carryJobOf(t, c, []string{"pending", "gone"}, nil, false, false)
	if want := "pending,gone,h1,h2,m-r1,l-r5"; got.Status != "completed" || strings.Join(got.Items, ",") != want {
		t.Fatalf("%+v, want %s", got, want)
	}
	if _, still := db.rows["l-r5"]; still {
		t.Fatal("the invoice line of a deleted invoice stayed")
	}
}

// A record left out keeps its copies and history out of Bring back all, so the
// core.matters copy of a matter never comes back without the matter.
func TestCarryBringBackAllLeavesOutTheCopiesOfALeftOutRecord(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items, CarryItem{Key: "m-r1", Table: "core.matters", RecordID: "r1", Op: CarryAdded, History: true, Mirror: true,
			KeyColumns: []string{"id"}, SavedColumns: []string{"id", "name"}, Saved: []string{"r1", "Smith"}})
		db.schema["core.matters"] = CarryLiveTable{Columns: []string{"id", "name"}, Key: []string{"id"}}
	})
	if err := c.Store.Mark(carryTestSet, []string{"pending"}, CarryMark{State: CarryLeftOut, By: "u1"}); err != nil {
		t.Fatal(err)
	}
	got := carryJobOf(t, c, nil, nil, true, false)
	for _, k := range got.Items {
		if k == "pending" || k == "m-r1" || k == "h1" || k == "h2" {
			t.Fatalf("Bring back all took %s of a left-out record: %v", k, got.Items)
		}
	}
	if len(got.Items) == 0 {
		t.Fatal("Bring back all took nothing")
	}
}
