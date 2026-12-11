package supervisor

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// A storage location names its version or rendition by object_id with no foreign key,
// and object_kind says which. It belongs to that object's file and matter, so the walls of
// that matter apply to it. Where a version and a rendition share an id, object_kind picks.
func TestCarryDiffLocationMatterThroughObject(t *testing.T) {
	data := func() CarryData {
		d := carryFileData()
		d["core.files"].Rows = append(d["core.files"].Rows, []string{"f2", "m2", "B"})
		d["core.file_versions"].Rows = append(d["core.file_versions"].Rows, []string{"v2", "u1", "f2", "1"})
		// A rendition of the m2 file whose id is the id of the m1 version.
		d["core.file_renditions"].Rows = append(d["core.file_renditions"].Rows, []string{"v1", "v2"})
		return d
	}
	locCols := []string{"object_id", "object_kind", "storage_backend_id", "storage_key", "sealed", "updated_at"}
	saved := data()
	saved["core.file_object_locations"] = carryTable("core.file_object_locations", []string{"object_id"}, locCols,
		"v1\tversion\tb1\tv1\t1\t5", "r1\trendition\tb1\tr1\t1\t5", "v2\tversion\tb2\tv2\t1\t5")
	moveCols := []string{"move_id", "object_id", "object_kind", "from_backend_id", "from_key", "size_bytes", "sha256", "status"}
	saved["core.storage_move_items"] = carryTable("core.storage_move_items", []string{"move_id", "object_id"}, moveCols,
		"mv1\tv1\trendition\tb1\tv1\t1\tx\tpending")
	restored := data()
	restored["core.file_object_locations"] = carryTable("core.file_object_locations", []string{"object_id"}, locCols)
	restored["core.storage_move_items"] = carryTable("core.storage_move_items", []string{"move_id", "object_id"}, moveCols)
	got := carryByRecord(CarryDiff(saved, restored))
	for rec, want := range map[string]string{
		"core.file_object_locations/v1":  "m1",
		"core.file_object_locations/r1":  "m1",
		"core.file_object_locations/v2":  "m2",
		"core.storage_move_items/mv1|v1": "m2",
	} {
		if it, ok := got[rec]; !ok || it.MatterID != want || it.MatterFrom != "" {
			t.Errorf("%s = %+v, want matter %s", rec, it, want)
		}
	}
}

// The live side follows the same link: a location whose version's file staff moved to
// another matter after the restore reads that matter as matter_now.
func TestCarryLiveLocationMatterThroughObject(t *testing.T) {
	locCols := []string{"object_id", "object_kind", "storage_backend_id", "storage_key", "sealed"}
	verCols := []string{"id", "file_id"}
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items, CarryItem{Key: "loc", Table: carryLocationTable, RecordID: "v1", MatterID: "m1",
			Op: CarryChanged, KeyColumns: []string{"object_id"}, SavedColumns: locCols, Saved: []string{"v1", "version", "b2", "v1", "1"},
			RestoredColumns: locCols, Restored: []string{"v1", "version", "b1", "v1", "1"}, Fields: []string{"storage_backend_id"}})
		db.schema[carryLocationTable] = CarryLiveTable{Columns: locCols, Key: []string{"object_id"}}
		db.schema["core.file_versions"] = CarryLiveTable{Columns: verCols, Key: []string{"id"}}
		db.schema["core.files"] = CarryLiveTable{Columns: carryFileCols, Key: []string{"id"}}
		db.rows["loc"] = []string{"v1", "version", "b1", "v1", "1"}
		db.live = CarryData{
			"core.files": {Name: "core.files", Columns: carryFileCols, Key: []string{"id"}, Rows: [][]string{{"f1", "m3", "brief.pdf"}}},
			// A rendition shares the id; object_kind says the location is the version's.
			"core.file_renditions": {Name: "core.file_renditions", Columns: []string{"id", "file_version_id"}, Rows: [][]string{{"v1", "vx"}}},
			"core.file_versions": {Name: "core.file_versions", Columns: verCols, Key: []string{"id"}, Rows: [][]string{{"v1", "f1"}},
				ForeignKeys: []CarryForeignKey{fk("file_id", "core.files")}},
		}
	})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["loc"]; v.MatterNow != "m3" || v.Status != CarryPending {
		t.Fatalf("%+v", v)
	}
}

var (
	carryCompVersionCols = []string{"id", "file_id", "storage_backend_id", "storage_key"}
	carryCompLocCols     = []string{"object_id", "object_kind", "storage_backend_id", "storage_key", "sealed"}
	carryCompMarkCols    = []string{"id", "file_version_id", "quarantined", "source"}
)

// carryCompanionsFixture adds a version saved after the backup with its location and a
// scanner's quarantine mark, and a second version whose location is not in the set.
func carryCompanionsFixture(set *CarrySet, db *fakeCarryDB) {
	added := func(key, table string, cols, saved []string) CarryItem {
		return CarryItem{Key: key, Table: table, RecordID: saved[0], MatterID: "m1", Op: CarryAdded,
			KeyColumns: []string{cols[0]}, SavedColumns: cols, Saved: saved}
	}
	set.Items = append(set.Items,
		added("version", "core.file_versions", carryCompVersionCols, []string{"v9", "f1", "b1", "v9"}),
		added("loc", carryLocationTable, carryCompLocCols, []string{"v9", "version", "b2", "v9", "0"}),
		added("mark", carryQuarantineTable, carryCompMarkCols, []string{"q1", "v9", "1", "scanner"}),
		added("lone", "core.file_versions", carryCompVersionCols, []string{"v8", "f1", "b1", "v8"}),
	)
	db.schema["core.file_versions"] = CarryLiveTable{Columns: carryCompVersionCols, Key: []string{"id"}}
	db.schema[carryLocationTable] = CarryLiveTable{Columns: carryCompLocCols, Key: []string{"object_id"}}
	db.schema[carryQuarantineTable] = CarryLiveTable{Columns: carryCompMarkCols, Key: []string{"id"}}
}

func carryAppliedKeys(db *fakeCarryDB) []string {
	var out []string
	for _, items := range db.applied {
		for _, it := range items {
			out = append(out, it.Key)
		}
	}
	slices.Sort(out)
	return out
}

// Named alone, a version brings its location and quarantine mark into the same job, so
// the core never reads it from the old copy or serves it without the scanner's mark.
func TestCarryNamedVersionBringsItsCompanions(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryCompanionsFixture)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryPending || !reflect.DeepEqual(v.Needs, []string{"loc", "mark"}) {
		t.Fatalf("%+v", v)
	}
	job := carryJobOf(t, c, []string{"version"}, nil, false, false)
	if job.Status != "completed" || len(db.applied) != 1 {
		t.Fatalf("%+v %v", job, db.applied)
	}
	if got := carryAppliedKeys(db); !reflect.DeepEqual(got, []string{"loc", "mark", "version"}) {
		t.Fatalf("written %v", got)
	}
}

// A version with no location row in the set and none on the live database has nothing
// that says where its bytes are, so it is refused. One whose location is live is not.
func TestCarryVersionWithNoLocationRefused(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryCompanionsFixture)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["lone"]; v.Status != CarryRefused || v.Reason != carryBytesNowhere {
		t.Fatalf("%+v", v)
	}
	if _, err := c.BringBack(t.Context(), carryTestSet, []string{"lone"}, nil, false, false, "u1"); err == nil {
		t.Fatal("refused version brought back")
	}
	db.live = CarryData{carryLocationTable: {Name: carryLocationTable, Columns: carryCompLocCols, Rows: [][]string{{"v8", "version", "b1", "v8", "0"}}}}
	d, err = c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["lone"]; v.Status != CarryPending {
		t.Fatalf("%+v", v)
	}
	// A live location of a rendition that shares the id places nothing.
	db.live[carryLocationTable].Rows[0][1] = "rendition"
	d, err = c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["lone"]; v.Status != CarryRefused {
		t.Fatalf("%+v", v)
	}
}

// A companion that can't come holds the version: left out, the version stays in the
// list with a reason and a named bring-back is refused naming it; waiting, the version
// waits too.
func TestCarryVersionHeldByItsCompanion(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryCompanionsFixture)
	if _, err := c.LeaveOut(t.Context(), carryTestSet, []string{"loc"}, nil, false, false, "u1"); err != nil {
		t.Fatal(err)
	}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; !strings.Contains(v.Reason, "left out") || !slices.Contains(v.Needs, "loc") {
		t.Fatalf("%+v", v)
	}
	_, err = c.BringBack(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1")
	if got := carryRefused(t, err); !reflect.DeepEqual(got, []string{"loc"}) {
		t.Fatalf("refused %v", got)
	}
	job := carryJobOf(t, c, nil, nil, true, false)
	if slices.Contains(job.Items, "version") || slices.Contains(job.Items, "mark") || db.applied == nil {
		t.Fatalf("job %v", job.Items)
	}

	c2, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		carryCompanionsFixture(set, db)
		// This version of the table has no source column yet: the mark waits.
		db.schema[carryQuarantineTable] = CarryLiveTable{Columns: carryCompMarkCols[:3], Key: []string{"id"}}
	})
	d, err = c2.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	st := carryStatuses(d)
	if st["mark"].Status != CarryWaiting || st["version"].Status != CarryWaiting || !strings.HasPrefix(st["version"].Reason, "The scanner's quarantine mark") {
		t.Fatalf("%+v %+v", st["mark"], st["version"])
	}
}

// A location that conflicts with work saved after the restore comes, with its version,
// only with force.
func TestCarryVersionCompanionInConflict(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		carryCompanionsFixture(set, db)
		db.rows["loc"] = []string{"v9", "version", "b3", "v9", "1"}
	})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["version"]; v.Status != CarryPending || !strings.Contains(v.Reason, "only with force") {
		t.Fatalf("%+v", v)
	}
	_, err = c.BringBack(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1")
	if got := carryRefused(t, err); !reflect.DeepEqual(got, []string{"loc"}) {
		t.Fatalf("refused %v", got)
	}
	job := carryJobOf(t, c, []string{"version"}, nil, false, true)
	if job.Status != "completed" {
		t.Fatalf("%+v", job)
	}
	if got := carryAppliedKeys(db); !reflect.DeepEqual(got, []string{"loc", "mark", "version"}) {
		t.Fatalf("written %v", got)
	}
}

// A companion on a matter the version isn't on is not taken along unasked, since the
// core checked walls only on the version; the request is refused naming it.
func TestCarryNamedVersionLeavesCompanionOnAnotherMatter(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		carryCompanionsFixture(set, db)
		for i := range set.Items {
			if set.Items[i].Key == "mark" {
				set.Items[i].MatterID = "m2"
			}
		}
	})
	_, err := c.BringBack(t.Context(), carryTestSet, []string{"version"}, nil, false, false, "u1")
	if got := carryRefused(t, err); !reflect.DeepEqual(got, []string{"mark"}) {
		t.Fatalf("refused %v", got)
	}
	if db.applied != nil {
		t.Fatalf("written %v", db.applied)
	}
}
