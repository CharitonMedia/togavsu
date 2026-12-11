package supervisor

import (
	"strings"
	"testing"
)

var (
	carryFileCols    = []string{"id", "matter_id", "name"}
	carryVersionCols = []string{"id", "file_id", "name"}
)

// carryVersionFixture adds a file version saved after the backup, not brought back
// yet. It has no matter column: CarryDiff took m1 from its file f1. live is the live
// files table and the versions' foreign key to it; fileMatter is the matter f1 has now.
func carryVersionFixture(fileMatter string) func(*CarrySet, *fakeCarryDB) {
	return func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items, CarryItem{Key: "version", Table: "core.file_versions", RecordID: "v1", MatterID: "m1",
			Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: carryVersionCols, Saved: []string{"v1", "f1", "brief.pdf"}})
		db.schema["core.files"] = CarryLiveTable{Columns: carryFileCols, Key: []string{"id"}}
		db.schema["core.file_versions"] = CarryLiveTable{Columns: carryVersionCols, Key: []string{"id"}}
		db.live = CarryData{
			"core.files": {Name: "core.files", Columns: carryFileCols, Key: []string{"id"},
				Rows: [][]string{{"f0", "m1", "other.pdf"}, {"f1", fileMatter, "brief.pdf"}}},
			"core.file_versions": {Name: "core.file_versions", Columns: carryVersionCols, Key: []string{"id"},
				ForeignKeys: []CarryForeignKey{{Columns: []string{"file_id"}, RefTable: "core.files", RefColumns: []string{"id"}}}},
		}
	}
}

func TestCarryLiveMatterUnmovedParent(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, carryVersionFixture("m1"))
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryPending || v.MatterID != "m1" || v.MatterNow != "" {
		t.Fatalf("%+v", v)
	}
}

// The review finding: a pending file version takes its matter from its file. Staff move
// the file to a walled matter after the restore. The version reads as on that matter
// now, so the core walls it, and a bring-back checked against the old list is refused.
func TestCarryLiveMatterMovedParent(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, carryVersionFixture("m2"))
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryPending || v.MatterID != "m1" || v.MatterNow != "m2" {
		t.Fatalf("%+v", v)
	}
	_, err = c.BringBackChecked(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1", map[string]string{"version": ""})
	if got := carryRefused(t, err); strings.Join(got, ",") != "version" {
		t.Fatalf("refused %v", got)
	}
	job, err := c.BringBackChecked(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1", map[string]string{"version": "m2"})
	if err != nil || job.Status != "running" {
		t.Fatalf("%+v %v", job, err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil || got.Status != "completed" || got.Applied != 1 {
		t.Fatalf("%+v %v", got, err)
	}
}

// Two steps, through a link with no foreign key (carryLinks: file_uploads.file_id), then
// a foreign key: an upload names a file whose folder names the matter.
func TestCarryLiveMatterTwoSteps(t *testing.T) {
	uploadCols := []string{"id", "file_id"}
	folderCols := []string{"id", "matter_id"}
	fileCols := []string{"id", "folder_id"}
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items, CarryItem{Key: "upload", Table: "core.file_uploads", RecordID: "u1", MatterID: "m1",
			Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: uploadCols, Saved: []string{"u1", "f1"}})
		db.schema["core.file_uploads"] = CarryLiveTable{Columns: uploadCols, Key: []string{"id"}}
		db.schema["core.files"] = CarryLiveTable{Columns: fileCols, Key: []string{"id"}}
		db.schema["core.folders"] = CarryLiveTable{Columns: folderCols, Key: []string{"id"}}
		db.live = CarryData{
			"core.files": {Name: "core.files", Columns: fileCols, Rows: [][]string{{"f1", "d2"}},
				ForeignKeys: []CarryForeignKey{{Columns: []string{"folder_id"}, RefTable: "core.folders", RefColumns: []string{"id"}}}},
			"core.folders": {Name: "core.folders", Columns: folderCols, Rows: [][]string{{"d1", "m1"}, {"d2", "m3"}}},
		}
	})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["upload"]; v.MatterNow != "m3" {
		t.Fatalf("%+v", v)
	}
}

// A parent moved to the matter the record came from reaches no matter the core doesn't
// check already, so nothing changes.
func TestCarryLiveMatterKnownMatter(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		carryVersionFixture("m5")(set, db)
		set.Items[len(set.Items)-1].MatterFrom = "m5"
	})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.MatterNow != "" {
		t.Fatalf("%+v", v)
	}
}

// The live walk follows the same links in the same order as the dump side.
func TestCarryLinksForMatchesGraph(t *testing.T) {
	tbl := &CarryTable{Name: "core.invoice_lines", Columns: []string{"id", "b_id", "a_id", "time_entry_id"},
		ForeignKeys: []CarryForeignKey{
			{Columns: []string{"a_id"}, RefTable: "core.a", RefColumns: []string{"id"}},
			{Columns: []string{"b_id"}, RefTable: "core.b", RefColumns: []string{"id"}},
			{Columns: []string{"a_id", "b_id"}, RefTable: "core.ab", RefColumns: []string{"a", "b"}},
		}}
	g := newCarryGraph(CarryData{tbl.Name: tbl}, CarryData{})
	got := carryLinksFor(tbl.Name, tbl.Columns, tbl.ForeignKeys)
	want := g.linksOf(tbl.Name)
	if len(got) != 4 || len(got) != len(want) {
		t.Fatalf("%v %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%v %v", got, want)
		}
	}
	if got[0].col != "b_id" || got[2].parent != "core.time_entries" {
		t.Fatalf("%v", got)
	}
}
