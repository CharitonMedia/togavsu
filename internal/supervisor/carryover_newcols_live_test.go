package supervisor

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// carryDocsCols are core.docs as staff left it: label was added by a newer version than
// the backup the restore went back to.
var carryDocsCols = []string{"id", "body", "label"}

// withCarryNewCol adds a changed core.docs item whose restored row has no label column,
// and a live core.docs table. With label false the live table is still the restored
// version's (the item waits); with it true an update has added label with defs.
func withCarryNewCol(label bool, defs CarryDefaults, live []string) func(*CarrySet, *fakeCarryDB) {
	return func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items, CarryItem{Key: "doc", Table: "core.docs", RecordID: "d1", Op: CarryChanged,
			KeyColumns: []string{"id"}, Fields: []string{"body", "label"},
			SavedColumns: carryDocsCols, Saved: []string{"d1", "new", "staff label"},
			RestoredColumns: []string{"id", "body"}, Restored: []string{"d1", "old"}})
		t := CarryLiveTable{Columns: []string{"id", "body"}, Key: []string{"id"}, Defaults: CarryDefaults{
			"id": {known: true, null: true}, "body": {known: true, null: true}}}
		if label {
			t.Columns = carryDocsCols
			t.Defaults = defs
		}
		db.schema["core.docs"] = t
		if live != nil {
			db.rows["doc"] = live
		}
	}
}

var carryDocsDefaults = CarryDefaults{
	"id":    {known: true, null: true},
	"body":  {known: true, null: true},
	"label": {known: true, val: "x"},
}

func carryDocStatus(t *testing.T, c *Carryover) CarryItemView {
	t.Helper()
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	return carryStatuses(d)["doc"]
}

func TestCarryLiveColumns(t *testing.T) {
	it := CarryItem{SavedColumns: []string{"id", "note", "body", "label"}, RestoredColumns: []string{"id", "body", "gone"}}
	if got := carryLiveColumns(it); !reflect.DeepEqual(got, []string{"id", "body", "gone", "note", "label"}) {
		t.Fatalf("changed: %v", got)
	}
	added := CarryItem{SavedColumns: []string{"id", "body"}}
	if got := carryLiveColumns(added); !reflect.DeepEqual(got, []string{"id", "body"}) {
		t.Fatalf("added: %v", got)
	}
	deleted := CarryItem{RestoredColumns: []string{"id", "body"}}
	if got := carryLiveColumns(deleted); !reflect.DeepEqual(got, []string{"id", "body"}) {
		t.Fatalf("deleted: %v", got)
	}
	// Rows projects a live row onto that order; a column the live table lacks reads \N.
	live := carryIndex([]string{"body", "label", "id"})
	if got := carryProject(carryLiveColumns(it), live, []string{"b", "l", "1"}); !reflect.DeepEqual(got, []string{"1", "b", CarryNull, CarryNull, "l"}) {
		t.Fatalf("project: %v", got)
	}
}

func TestCarryRelDefaults(t *testing.T) {
	s := func(v string) *string { return &v }
	r := carryRel{Columns: []carryCol{
		{Name: "id", Identity: "d"},
		{Name: "label", Default: s("'x'::text")},
		{Name: "n", Default: s("0")},
		{Name: "done", Default: s("false")},
		{Name: "at", Default: s("now()")},
		{Name: "seq", Default: s("nextval('core.t_seq_seq'::regclass)")},
		{Name: "note"},
		{Name: "k", Default: s("NULL::text")},
		{Name: "e", Default: s("'-1.5'::numeric")},
	}}
	want := CarryDefaults{
		"id":    {},
		"label": {known: true, val: "x"},
		"n":     {known: true, val: "0", num: true},
		"done":  {known: true, val: "f"},
		"at":    {},
		"seq":   {},
		"note":  {known: true, null: true},
		"k":     {known: true, null: true},
		"e":     {known: true, val: "-1.5", num: true},
	}
	if got := r.defaults(); !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults = %+v", got)
	}
}

// The item waits for label; once an update adds it, the row the update filled with
// label's default comes back without force.
func TestCarryNewColumnAtDefaultBringsBack(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, withCarryNewCol(false, nil, []string{"d1", "old"}))
	if st := carryDocStatus(t, c); st.Status != CarryWaiting || !strings.Contains(st.Reason, "label") {
		t.Fatalf("before the update: %+v", st)
	}

	c, db, _, _ := testCarryoverWith(t, withCarryNewCol(true, carryDocsDefaults, []string{"d1", "old", "x"}))
	if st := carryDocStatus(t, c); st.Status != CarryPending {
		t.Fatalf("after the update: %+v", st)
	}
	ctx := t.Context()
	job, err := c.BringBack(ctx, carryTestSet, []string{"doc"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil || got.Status != "completed" || got.Applied != 1 || got.Force {
		t.Fatalf("%+v %v", got, err)
	}
	if len(db.applied) != 1 || db.applied[0][0].Key != "doc" {
		t.Fatalf("applied %+v", db.applied)
	}
}

// Staff saved a label after the update added it: bringing the item back would write
// the saved label over it, so it needs force.
func TestCarryNewColumnStaffValueNeedsForce(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, withCarryNewCol(true, carryDocsDefaults, []string{"d1", "old", "typed after the update"}))
	st := carryDocStatus(t, c)
	if st.Status != CarryConflict || !strings.Contains(st.Reason, "column label") {
		t.Fatalf("%+v", st)
	}
	ctx := t.Context()
	_, err := c.BringBack(ctx, carryTestSet, []string{"doc"}, nil, false, false, "u1")
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || len(refusal.Items) != 1 || refusal.Items[0] != "doc" {
		t.Fatalf("no force: %v", err)
	}
	job, err := c.BringBack(ctx, carryTestSet, []string{"doc"}, nil, false, true, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Job(carryTestSet, job.ID); err != nil || got.Status != "completed" || !got.Force {
		t.Fatalf("%+v %v", got, err)
	}
}

// A forced item keeps the wide row it was chosen against: a label staff change in the
// moment before the write fails the job, though body still reads as the restore left it.
func TestCarryNewColumnForcedRowRechecked(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, withCarryNewCol(true, carryDocsDefaults, []string{"d1", "old", "first"}))
	db.onRows = func(f *fakeCarryDB, n int) {
		if n == 2 {
			f.rows["doc"] = []string{"d1", "old", "second"}
		}
	}
	ctx := t.Context()
	job, err := c.BringBack(ctx, carryTestSet, []string{"doc"}, nil, false, true, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil || got.Status != "failed" || !strings.Contains(got.Error, "Staff saved") {
		t.Fatalf("%+v %v", got, err)
	}
	if len(db.applied) != 0 {
		t.Fatalf("applied %+v", db.applied)
	}
}

// A pending item whose new column staff fill in between the list and the write is
// caught by the recheck.
func TestCarryNewColumnRecheckCatchesStaffValue(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, withCarryNewCol(true, carryDocsDefaults, []string{"d1", "old", "x"}))
	db.onRows = func(f *fakeCarryDB, n int) {
		if n == 2 {
			f.rows["doc"] = []string{"d1", "old", "typed"}
		}
	}
	ctx := t.Context()
	job, err := c.BringBack(ctx, carryTestSet, []string{"doc"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Job(carryTestSet, job.ID); err != nil || got.Status != "failed" || len(db.applied) != 0 {
		t.Fatalf("%+v %v applied %d", got, err, len(db.applied))
	}
}

// A default that can't be read as a literal leaves nothing to compare the live value
// with, so the item needs force whatever the column holds. So does a table read with no
// defaults at all.
func TestCarryNewColumnUnknownDefaultNeedsForce(t *testing.T) {
	for name, defs := range map[string]CarryDefaults{
		"expression": {"id": {known: true, null: true}, "body": {known: true, null: true}, "label": {}},
		"missing":    {"id": {known: true, null: true}, "body": {known: true, null: true}},
		"none":       nil,
	} {
		for _, v := range []string{"2026-12-01 10:00:00+00", CarryNull} {
			c, _, _, _ := testCarryoverWith(t, withCarryNewCol(true, defs, []string{"d1", "old", v}))
			st := carryDocStatus(t, c)
			if st.Status != CarryConflict || !strings.Contains(st.Reason, "can't check") {
				t.Fatalf("%s %q: %+v", name, v, st)
			}
		}
	}
}

// A body change after the restore still reads as a change, ahead of the label check.
func TestCarryNewColumnRestoredColumnsFirst(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, withCarryNewCol(true, carryDocsDefaults, []string{"d1", "edited", "typed"}))
	if st := carryDocStatus(t, c); st.Status != CarryConflict || !strings.Contains(st.Reason, "changed after the restore") {
		t.Fatalf("%+v", st)
	}
}
