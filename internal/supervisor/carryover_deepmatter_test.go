package supervisor

import "testing"

// The matter a row with no matter of its own shows comes from its nearest parents: the
// walk stops at a parent that names a matter and follows a parent that names none.

var (
	carryNoteCols   = []string{"id", "parent_id"}
	carryParentCols = []string{"id", "matter_id", "file_id"}
)

// carryChainData is a three-level chain as a dump holds it: note n1 with no matter, its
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

// The note shows the matter of its parent, and the file past that parent adds nothing.
func TestCarryDiffStopsAtParentWithMatter(t *testing.T) {
	it, ok := carryByRecord(CarryDiff(carryChainData("m2", true), carryChainData("m2", false)))["mod_x.notes/n1"]
	if !ok || it.Op != CarryAdded || it.MatterID != "m1" || it.MatterFrom != "" {
		t.Fatalf("note = %+v", it)
	}
}

// A second parent with no matter that leads to m3 gives the second matter the note
// shows.
func TestCarryDiffNearestMattersFirst(t *testing.T) {
	saved := carryChainData("m2", true)
	saved["mod_x.notes"] = carryTable("mod_x.notes", []string{"id"}, []string{"id", "parent_id", "folder_id"}, "n1\tp1\tg1")
	saved["mod_x.notes"].ForeignKeys = []CarryForeignKey{fk("parent_id", "mod_x.parents"), fk("folder_id", "mod_x.folders")}
	saved["mod_x.folders"] = carryTable("mod_x.folders", []string{"id"}, []string{"id", "matter_ref"}, "g1\tm3")
	saved["mod_x.folders"].ForeignKeys = []CarryForeignKey{fk("matter_ref", "core.matters")}
	restored := carryChainData("m2", false)
	it := carryByRecord(CarryDiff(saved, restored))["mod_x.notes/n1"]
	if it.MatterID != "m1" || it.MatterFrom != "m3" {
		t.Fatalf("note = %+v", it)
	}
}
