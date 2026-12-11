package supervisor

import (
	"slices"
	"strings"
	"testing"
)

// The review finding: the walk stopped at the first parent that named a matter. A note
// with no matter points at a parent row on visible matter m1, and that parent points at
// a file on walled matter m2. The walk records m1 and keeps following the parent's links,
// so m2's wall is checked too. The deeper chain puts a second row on m1 and a row with no
// matter between the note and the file, with a link back up that makes a cycle.

var (
	carryNoteCols    = []string{"id", "parent_id"}
	carryParentCols  = []string{"id", "matter_id", "file_id"}
	carryDeepCols    = []string{"id", "matter_id", "section_id"}
	carrySectionCols = []string{"id", "matter_id", "folder_id", "back_id"}
	carryFolderCols  = []string{"id", "file_id"}
)

// carryChainData is the three-level chain as a dump holds it: note n1 with no matter, its
// parent p1 on m1, and p1's file f1 on fileMatter.
func carryChainData(fileMatter string, withNote bool) CarryData {
	notes := carryTable("mod_x.notes", []string{"id"}, carryNoteCols)
	if withNote {
		notes.Rows = [][]string{{"n1", "p1"}}
	}
	notes.ForeignKeys = []CarryForeignKey{fk("parent_id", "mod_x.parents")}
	parents := carryTable("mod_x.parents", []string{"id"}, carryParentCols, "p1\tm1\tf1")
	parents.ForeignKeys = []CarryForeignKey{fk("file_id", "core.files")}
	return CarryData{
		"mod_x.notes":   notes,
		"mod_x.parents": parents,
		"core.files":    carryTable("core.files", []string{"id"}, carryFileCols, "f1\t"+fileMatter+"\tbrief.pdf"),
	}
}

// carryDeepData is the deeper chain: note n1 points at d1 on m1, d1 at section s1 also on
// m1, s1 at folder g1 with no matter, and g1 at file f1 on fileMatter. s1 also links back
// to d1, a cycle the walk has to end.
func carryDeepData(fileMatter string, withNote bool) CarryData {
	notes := carryTable("mod_x.notes", []string{"id"}, carryNoteCols)
	if withNote {
		notes.Rows = [][]string{{"n1", "d1"}}
	}
	notes.ForeignKeys = []CarryForeignKey{fk("parent_id", "mod_x.deep")}
	deep := carryTable("mod_x.deep", []string{"id"}, carryDeepCols, "d1\tm1\ts1")
	deep.ForeignKeys = []CarryForeignKey{fk("section_id", "mod_x.sections")}
	sections := carryTable("mod_x.sections", []string{"id"}, carrySectionCols, "s1\tm1\tg1\td1")
	sections.ForeignKeys = []CarryForeignKey{fk("folder_id", "mod_x.folders"), fk("back_id", "mod_x.deep")}
	folders := carryTable("mod_x.folders", []string{"id"}, carryFolderCols, "g1\tf1")
	folders.ForeignKeys = []CarryForeignKey{fk("file_id", "core.files")}
	return CarryData{
		"mod_x.notes":    notes,
		"mod_x.deep":     deep,
		"mod_x.sections": sections,
		"mod_x.folders":  folders,
		"core.files":     carryTable("core.files", []string{"id"}, carryFileCols, "f1\t"+fileMatter+"\tbrief.pdf"),
	}
}

// Saved side: the note saved after the backup reaches m1 through its parent and m2
// through the parent's file, in both chains.
func TestCarryDiffFollowsPastParentWithMatter(t *testing.T) {
	for name, data := range map[string]func(string, bool) CarryData{"three levels": carryChainData, "deeper": carryDeepData} {
		got := carryByRecord(CarryDiff(data("m2", true), data("m2", false)))
		it, ok := got["mod_x.notes/n1"]
		if !ok || it.Op != CarryAdded || it.MatterID != "m1" || !slices.Equal(it.Matters, []string{"m1", "m2"}) {
			t.Fatalf("%s: note = %+v", name, it)
		}
		// The file on the matter the parent names adds nothing more.
		got = carryByRecord(CarryDiff(data("m1", true), data("m1", false)))
		if it := got["mod_x.notes/n1"]; it.MatterID != "m1" || it.MatterFrom != "" || !slices.Equal(it.Matters, []string{"m1"}) {
			t.Fatalf("%s: unmoved note = %+v", name, it)
		}
	}
}

// The nearest matter stays first: a parent with no matter that leads to m3 is followed
// before the parent that names m1 is followed on to m2.
func TestCarryDiffNearestMattersFirst(t *testing.T) {
	saved := carryChainData("m2", true)
	saved["mod_x.notes"] = carryTable("mod_x.notes", []string{"id"}, []string{"id", "parent_id", "folder_id"}, "n1\tp1\tg1")
	saved["mod_x.notes"].ForeignKeys = []CarryForeignKey{fk("parent_id", "mod_x.parents"), fk("folder_id", "mod_x.folders")}
	saved["mod_x.folders"] = carryTable("mod_x.folders", []string{"id"}, []string{"id", "matter_ref"}, "g1\tm3")
	saved["mod_x.folders"].ForeignKeys = []CarryForeignKey{fk("matter_ref", "core.matters")}
	restored := carryChainData("m2", false)
	it := carryByRecord(CarryDiff(saved, restored))["mod_x.notes/n1"]
	if it.MatterID != "m1" || it.MatterFrom != "m3" || !slices.Equal(it.Matters, []string{"m1", "m3", "m2"}) {
		t.Fatalf("note = %+v", it)
	}
}

// carrySavedChainFixture puts the note CarryDiff found in the set, with live rows that
// read as the dump did.
func carrySavedChainFixture(data func(string, bool) CarryData) func(*CarrySet, *fakeCarryDB) {
	return func(set *CarrySet, db *fakeCarryDB) {
		it := carryByRecord(CarryDiff(data("m2", true), data("m2", false)))["mod_x.notes/n1"]
		it.Key = "note"
		set.Items = append(set.Items, it)
		db.live = data("m2", false)
		for name, tb := range db.live {
			db.schema[name] = CarryLiveTable{Columns: tb.Columns, Key: tb.Key}
		}
	}
}

// Saved side, listing: the note's matters name m2, its wall is versioned, and a caller
// whose wall check left m2 out is refused.
func TestCarryListingNamesMatterPastParentWithMatter(t *testing.T) {
	for name, data := range map[string]func(string, bool) CarryData{"three levels": carryChainData, "deeper": carryDeepData} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			c, db, _, _ := testCarryoverWith(t, carrySavedChainFixture(data))
			db.walls = map[string][]string{"m2": {"wall w1 on m2 for u2"}}
			d, err := c.Detail(t.Context(), carryTestSet)
			if err != nil {
				t.Fatal(err)
			}
			v := carryStatuses(d)["note"]
			if v.Status != CarryPending || v.MatterID != "m1" || !slices.Contains(v.Matters, "m2") || len(v.MattersNow) != 0 {
				t.Fatalf("%+v", v)
			}
			if _, ok := d.WallVersions["m2"]; !ok {
				t.Fatalf("no wall version for m2: %v", d.WallVersions)
			}
			partial := map[string]string{}
			for m, ver := range d.WallVersions {
				if m != "m2" {
					partial[m] = ver
				}
			}
			_, err = c.BringBackGuarded(t.Context(), carryTestSet, []string{"note"}, nil, false, false, "u1", map[string]string{"note": ""}, partial)
			if got := carryRefused(t, err); strings.Join(got, ",") != "note" {
				t.Fatalf("refused %v", got)
			}
		})
	}
}

// carryLiveChainFixture puts in the set a note saved while its file was on m1, so the
// saved side found m1 alone. The live rows hold the chain with the file on fileMatter now.
func carryLiveChainFixture(data func(string, bool) CarryData, fileMatter string) func(*CarrySet, *fakeCarryDB) {
	return func(set *CarrySet, db *fakeCarryDB) {
		it := carryByRecord(CarryDiff(data("m1", true), data("m1", false)))["mod_x.notes/n1"]
		it.Key = "note"
		set.Items = append(set.Items, it)
		db.live = data(fileMatter, false)
		for name, tb := range db.live {
			db.schema[name] = CarryLiveTable{Columns: tb.Columns, Key: tb.Key}
		}
	}
}

// Live side: staff moved the file to walled matter m2 after the restore. The list shows
// the note on m2 now, names m2's wall version, and a bring-back by a caller that checked
// no matter now is refused.
func TestCarryLiveMatterFollowsPastParentWithMatter(t *testing.T) {
	for name, data := range map[string]func(string, bool) CarryData{"three levels": carryChainData, "deeper": carryDeepData} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			c, db, _, _ := testCarryoverWith(t, carryLiveChainFixture(data, "m2"))
			db.walls = map[string][]string{"m2": {"wall w1 on m2 for u2"}}
			d, err := c.Detail(t.Context(), carryTestSet)
			if err != nil {
				t.Fatal(err)
			}
			v := carryStatuses(d)["note"]
			if v.Status != CarryPending || v.MatterID != "m1" || v.MatterNow != "m2" || !slices.Equal(v.MattersNow, []string{"m2"}) {
				t.Fatalf("%+v", v)
			}
			if _, ok := d.WallVersions["m2"]; !ok {
				t.Fatalf("no wall version for m2: %v", d.WallVersions)
			}
			_, err = c.BringBackGuarded(t.Context(), carryTestSet, []string{"note"}, nil, false, false, "u1", map[string]string{"note": ""}, d.WallVersions)
			if got := carryRefused(t, err); strings.Join(got, ",") != "note" {
				t.Fatalf("refused %v", got)
			}
			job, err := c.BringBackGuarded(t.Context(), carryTestSet, []string{"note"}, nil, false, false, "u1", map[string]string{"note": "m2"}, d.WallVersions)
			if got := carryWaitJob(t, c, job, err); got.Status != "completed" || got.Applied != 1 {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// Live side, final recheck: the admin chose the note while its file was on m1. Staff
// move the file to m2 before the cores stop; the recheck follows past the parent that
// names m1 and the job fails with nothing written.
func TestCarryRecheckFollowsPastParentWithMatter(t *testing.T) {
	for name, data := range map[string]func(string, bool) CarryData{"three levels": carryChainData, "deeper": carryDeepData} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			c, db, rt, _ := testCarryoverWith(t, carryLiveChainFixture(data, "m1"))
			rt.stopHook = func() {
				db.mu.Lock()
				defer db.mu.Unlock()
				db.live["core.files"].Rows[0][1] = "m2"
			}
			job, err := c.BringBackChecked(t.Context(), carryTestSet, []string{"note"}, nil, false, false, "u1", map[string]string{"note": ""})
			got := carryWaitJob(t, c, job, err)
			if got.Status != "failed" || got.Applied != 0 || db.applied != nil {
				t.Fatalf("%+v", got)
			}
			if !strings.Contains(got.Error, "Staff moved 1 of these records to another matter") {
				t.Fatalf("error %q", got.Error)
			}
		})
	}
}
