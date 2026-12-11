package supervisor

import (
	"slices"
	"strings"
	"testing"
)

var carryExtCols = []string{"id", "matter_id", "file_id"}

// carryExtFixture adds a module extension row saved after the backup and not brought back
// yet. It names matter m1 itself and points at file f1, which is on fileMatter now. The
// live files table holds f1, and the module table's foreign key leads to it.
func carryExtFixture(fileMatter string) func(*CarrySet, *fakeCarryDB) {
	return func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items, CarryItem{Key: "ext", Table: "mod_intake.extensions", RecordID: "x1", MatterID: "m1",
			Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: carryExtCols, Saved: []string{"x1", "m1", "f1"}})
		db.schema["core.files"] = CarryLiveTable{Columns: carryFileCols, Key: []string{"id"}}
		db.schema["mod_intake.extensions"] = CarryLiveTable{Columns: carryExtCols, Key: []string{"id"}}
		db.live = CarryData{
			"core.files": {Name: "core.files", Columns: carryFileCols, Key: []string{"id"},
				Rows: [][]string{{"f1", fileMatter, "brief.pdf"}}},
			"mod_intake.extensions": {Name: "mod_intake.extensions", Columns: carryExtCols, Key: []string{"id"},
				ForeignKeys: []CarryForeignKey{{Columns: []string{"file_id"}, RefTable: "core.files", RefColumns: []string{"id"}}}},
		}
	}
}

// The review finding: a module extension names visible matter m1 and points at a file
// staff moved from m1 to walled matter m2 after the restore. The row names a matter
// itself, but its parent is followed anyway, so the list shows it on m2 now, names m2's
// wall version, and a bring-back checked against a list that missed m2 is refused.
func TestCarryLiveMatterOwnMatterRowFollowsMovedParent(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryExtFixture("m2"))
	db.walls = map[string][]string{"m2": {"wall w1 on m2 for u2"}}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	v := carryStatuses(d)["ext"]
	if v.Status != CarryPending || v.MatterID != "m1" || v.MatterNow != "m2" || !slices.Equal(v.MattersNow, []string{"m2"}) {
		t.Fatalf("%+v", v)
	}
	if _, ok := d.WallVersions["m2"]; !ok {
		t.Fatalf("no wall version for m2: %v", d.WallVersions)
	}
	_, err = c.BringBackGuarded(t.Context(), carryTestSet, []string{"ext"}, nil, false, false, "u1", map[string]string{"ext": ""}, d.WallVersions)
	if got := carryRefused(t, err); strings.Join(got, ",") != "ext" {
		t.Fatalf("refused %v", got)
	}
	job, err := c.BringBackGuarded(t.Context(), carryTestSet, []string{"ext"}, nil, false, false, "u1", map[string]string{"ext": "m2"}, d.WallVersions)
	if got := carryWaitJob(t, c, job, err); got.Status != "completed" || got.Applied != 1 {
		t.Fatalf("%+v", got)
	}
}

// The file stays on the matter the row names: nothing is on another matter now.
func TestCarryLiveMatterOwnMatterRowUnmovedParent(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, carryExtFixture("m1"))
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["ext"]; v.Status != CarryPending || v.MatterNow != "" || len(v.MattersNow) != 0 {
		t.Fatalf("%+v", v)
	}
}

// The admin chose the extension while its file was still on m1. Staff move the file to
// m2 before the cores stop: the final recheck follows the parent of the row that names
// m1 too, and the job fails with nothing written.
func TestCarryRecheckOwnMatterRowParentMovedAfterChoosing(t *testing.T) {
	c, db, rt, _ := testCarryoverWith(t, carryExtFixture("m1"))
	rt.stopHook = func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		db.live["core.files"].Rows[0][1] = "m2"
	}
	job, err := c.BringBackChecked(t.Context(), carryTestSet, []string{"ext"}, nil, false, false, "u1", map[string]string{"ext": ""})
	got := carryWaitJob(t, c, job, err)
	if got.Status != "failed" || got.Applied != 0 || db.applied != nil {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(got.Error, "Staff moved 1 of these records to another matter") {
		t.Fatalf("error %q", got.Error)
	}
}

// A deleted extension has no saved row: its live row, which names m1 itself, is followed
// to the file staff moved to m2.
func TestCarryLiveMatterOwnMatterLiveRowFollowed(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		carryExtFixture("m2")(set, db)
		it := &set.Items[len(set.Items)-1]
		it.Op, it.Saved, it.SavedColumns = CarryDeleted, nil, nil
		it.RestoredColumns, it.Restored = carryExtCols, []string{"x1", "m1", "f1"}
		db.rows["ext"] = []string{"x1", "m1", "f1"}
	})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["ext"]; v.Status != CarryPending || !slices.Equal(v.MattersNow, []string{"m2"}) {
		t.Fatalf("%+v", v)
	}
}

// carryParentRows keeps rows that name a matter, and follows a live row only when it
// reads otherwise than the saved row.
func TestCarryParentRowsKeepsRowsWithOwnMatter(t *testing.T) {
	it := CarryItem{Table: "mod_intake.extensions", RecordID: "x1", SavedColumns: carryExtCols, Saved: []string{"x1", "m1", "f1"}}
	if got := carryParentRows(it, nil, false); len(got) != 1 || !slices.Equal(got[0].row, it.Saved) {
		t.Fatalf("saved only: %+v", got)
	}
	if got := carryParentRows(it, []string{"x1", "m1", "f1"}, true); len(got) != 1 {
		t.Fatalf("same live row: %+v", got)
	}
	live := []string{"x1", "m3", "f2"}
	got := carryParentRows(it, live, true)
	if len(got) != 2 || !slices.Equal(got[1].row, live) {
		t.Fatalf("other live row: %+v", got)
	}
}
