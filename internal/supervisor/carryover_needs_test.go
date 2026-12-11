package supervisor

import (
	"errors"
	"reflect"
	"sort"
	"testing"
)

// carryNeedsFixture adds a file, its new version and that version's storage row, all
// saved after the backup, and a time entry on a matter added after the backup.
func carryNeedsFixture(set *CarrySet, db *fakeCarryDB) {
	file := func(key, table, id string, cols, saved []string) CarryItem {
		return CarryItem{Key: key, Table: table, RecordID: id, MatterID: "m1", Op: CarryAdded, KeyColumns: []string{"id"},
			SavedColumns: cols, Saved: saved}
	}
	set.Items = append(set.Items,
		file("file", "core.files", "f1", []string{"id", "matter_id", "current_version_id"}, []string{"f1", "m1", "v1"}),
		file("version", "core.file_versions", "v1", []string{"id", "file_id", "storage_id"}, []string{"v1", "f1", "s1"}),
		file("storage", "core.storage_objects", "s1", []string{"id", "path"}, []string{"s1", "a/b"}),
		CarryItem{Key: "newmatter", Table: "core.practice_records", Kind: "matter", RecordID: "m9", MatterID: "m9", Op: CarryAdded,
			KeyColumns: []string{"kind", "id"}, SavedColumns: carryPR, Saved: []string{"matter", "m9", `{"Name":"New"}`, CarryNull}},
		CarryItem{Key: "onnew", Table: "core.practice_records", Kind: "time", RecordID: "r9", MatterID: "m9", Op: CarryAdded,
			KeyColumns: []string{"kind", "id"}, SavedColumns: carryPR, Saved: []string{"time", "r9", `{"MatterID":"m9","Minutes":6}`, "m9"}},
	)
	db.schema["core.files"] = CarryLiveTable{Columns: []string{"id", "matter_id", "current_version_id"}, Key: []string{"id"}}
	db.schema["core.file_versions"] = CarryLiveTable{Columns: []string{"id", "file_id", "storage_id"}, Key: []string{"id"}}
	db.schema["core.storage_objects"] = CarryLiveTable{Columns: []string{"id", "path"}, Key: []string{"id"}}
}

func carryRefused(t *testing.T, err error) []string {
	t.Helper()
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("not refused: %v", err)
	}
	got := append([]string(nil), refusal.Items...)
	sort.Strings(got)
	return got
}

func TestCarryBringBackNamedFileNeedsItsVersion(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryNeedsFixture)
	// The list names what each item needs, so the page can bring them back together.
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if st := carryStatuses(d); !reflect.DeepEqual(st["file"].Needs, []string{"storage", "version"}) || st["storage"].Needs != nil {
		t.Fatalf("needs: %v %v", st["file"].Needs, st["storage"].Needs)
	}
	_, err = c.BringBack(t.Context(), carryTestSet, []string{"file"}, nil, false, false, "u1")
	if got := carryRefused(t, err); !reflect.DeepEqual(got, []string{"storage", "version"}) {
		t.Fatalf("refused %v", got)
	}
	_, err = c.BringBack(t.Context(), carryTestSet, []string{"onnew"}, nil, false, false, "u1")
	if got := carryRefused(t, err); !reflect.DeepEqual(got, []string{"newmatter"}) {
		t.Fatalf("refused %v", got)
	}
	if db.applied != nil {
		t.Fatalf("written after a refusal: %v", db.applied)
	}
	if _, release := c.Gate.Try(); !release {
		t.Fatal("gate still held")
	}
}

func TestCarryBringBackNamedFileWithItsNeeds(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryNeedsFixture)
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"file", "version", "storage"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, _ := c.Job(carryTestSet, job.ID); got.Status != "completed" || len(db.applied) != 1 || len(db.applied[0]) != 3 {
		t.Fatalf("%+v %v", got, db.applied)
	}
	// The version is in now, so the file's needs are met on a later, separate request too.
	c2, db2, _, _ := testCarryoverWith(t, carryNeedsFixture)
	if err := c2.Store.Mark(carryTestSet, []string{"version", "storage"}, CarryMark{State: CarryApplied, Job: "job-y"}); err != nil {
		t.Fatal(err)
	}
	if _, err := c2.BringBack(t.Context(), carryTestSet, []string{"file"}, nil, false, false, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := c2.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(db2.applied) != 1 || len(db2.applied[0]) != 1 || db2.applied[0][0].Key != "file" {
		t.Fatalf("%v", db2.applied)
	}
}

func TestCarryBringBackAllLeavesItemsWhoseNeedsStay(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryNeedsFixture)
	// The storage row is left out, so its version, and the file that points at the
	// version, stay in the list; everything else comes back.
	if _, err := c.LeaveOut(t.Context(), carryTestSet, []string{"storage"}, nil, false, false, "u1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.BringBack(t.Context(), carryTestSet, nil, nil, true, false, "u1"); err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(db.applied) != 1 {
		t.Fatalf("%v", db.applied)
	}
	var keys []string
	for _, it := range db.applied[0] {
		keys = append(keys, it.Key)
		if it.Key == "file" || it.Key == "version" || it.Key == "storage" {
			t.Fatalf("%s written without what it needs", it.Key)
		}
	}
	found := map[string]bool{}
	for _, k := range keys {
		found[k] = true
	}
	if !found["newmatter"] || !found["onnew"] || !found["pending"] {
		t.Fatalf("%v", keys)
	}
}
