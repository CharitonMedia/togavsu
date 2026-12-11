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
// another matter after the restore reads that matter as matter_now. No version in the
// set brings this location, so it is refused, but the list still shows its matters.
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
	if v := carryStatuses(d)["loc"]; v.MatterNow != "m3" || v.Status != CarryRefused || v.Reason != carryLocationAlone {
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

// carryAloneFixture is carryCompanionsFixture with a location row a storage move changed
// after the restore for a version that was there at the backup (no version in the set
// brings it), and the storage move's item row for that version.
func carryAloneFixture(set *CarrySet, db *fakeCarryDB) {
	carryCompanionsFixture(set, db)
	moveCols := []string{"move_id", "object_id", "object_kind", "from_backend_id", "from_key", "size_bytes", "sha256", "status"}
	set.Items = append(set.Items,
		CarryItem{Key: "aloneloc", Table: carryLocationTable, RecordID: "v1", MatterID: "m1", Op: CarryChanged,
			KeyColumns: []string{"object_id"}, SavedColumns: carryCompLocCols, Saved: []string{"v1", "version", "b2", "v1", "0"},
			RestoredColumns: carryCompLocCols, Restored: []string{"v1", "version", "b1", "v1", "0"}, Fields: []string{"storage_backend_id"}},
		CarryItem{Key: "moveitem", Table: carryMoveItemsTable, RecordID: "mv1|v1", MatterID: "m1", Op: CarryAdded,
			KeyColumns: []string{"move_id", "object_id"}, SavedColumns: moveCols, Saved: []string{"mv1", "v1", "version", "b1", "v1", "1", "x", "pending"}},
	)
	db.rows["aloneloc"] = []string{"v1", "version", "b1", "v1", "0"}
	db.schema[carryMoveItemsTable] = CarryLiveTable{Columns: moveCols, Key: []string{"move_id", "object_id"}}
}

// A location only a storage move changed, and the move's item row, are refused with a
// reason that tells the admin to run the move again. Named, the bring-back is refused;
// all skips them. The version saved after the backup still comes back with its location
// and quarantine mark.
func TestCarryLocationAloneRefused(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryAloneFixture)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	st := carryStatuses(d)
	if v := st["aloneloc"]; v.Status != CarryRefused || v.Reason != carryLocationAlone {
		t.Fatalf("aloneloc %+v", v)
	}
	if v := st["moveitem"]; v.Status != CarryRefused || v.Reason != carryMoveAlone {
		t.Fatalf("moveitem %+v", v)
	}
	if v := st["loc"]; v.Status != CarryPending {
		t.Fatalf("loc %+v", v)
	}
	for _, keys := range [][]string{{"aloneloc"}, {"moveitem"}, {"version", "aloneloc"}} {
		for _, force := range []bool{false, true} {
			_, err := c.BringBack(t.Context(), carryTestSet, keys, nil, false, force, "u1")
			got := carryRefused(t, err)
			for _, k := range got {
				if k != "aloneloc" && k != "moveitem" {
					t.Fatalf("%v force %v: refused %v", keys, force, got)
				}
			}
		}
	}
	if db.applied != nil {
		t.Fatalf("written %v", db.applied)
	}
	job := carryJobOf(t, c, nil, nil, true, true)
	if job.Status != "completed" || slices.Contains(job.Items, "aloneloc") || slices.Contains(job.Items, "moveitem") {
		t.Fatalf("%+v", job)
	}
	got := carryAppliedKeys(db)
	for _, k := range []string{"loc", "mark", "version"} {
		if !slices.Contains(got, k) {
			t.Fatalf("written %v, want %s", got, k)
		}
	}
	if slices.Contains(got, "aloneloc") || slices.Contains(got, "moveitem") {
		t.Fatalf("written %v", got)
	}
}

// A location a version brings comes back only with that version: named alone, the
// request is refused naming the version, and named together they come back in one job.
func TestCarryLocationComesOnlyWithItsVersion(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryCompanionsFixture)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["loc"]; v.Status != CarryPending || !slices.Contains(v.Needs, "version") {
		t.Fatalf("%+v", v)
	}
	_, err = c.BringBack(t.Context(), carryTestSet, []string{"loc"}, nil, false, false, "u1")
	if got := carryRefused(t, err); !slices.Contains(got, "version") {
		t.Fatalf("refused %v", got)
	}
	if db.applied != nil {
		t.Fatalf("written %v", db.applied)
	}
	job := carryJobOf(t, c, []string{"loc", "version"}, nil, false, false)
	if job.Status != "completed" || len(db.applied) != 1 {
		t.Fatalf("%+v %v", job, db.applied)
	}
	if got := carryAppliedKeys(db); !reflect.DeepEqual(got, []string{"loc", "mark", "version"}) {
		t.Fatalf("written %v", got)
	}
}

// A version whose bytes are refused holds its location: the location is refused with it
// and all leaves both out.
func TestCarryLocationFollowsItsRefusedVersion(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryCompanionsFixture)
	// The fixture's version row records no size or SHA-256, so its bytes can't be checked.
	c.Objects = &fakeObjects{}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	st := carryStatuses(d)
	if st["version"].Status != CarryRefused || st["version"].Reason != carryBytesUnchecked {
		t.Fatalf("version %+v", st["version"])
	}
	if v := st["loc"]; v.Status != CarryRefused || !strings.HasSuffix(v.Reason, carryBytesUnchecked) || !strings.HasPrefix(v.Reason, "This comes back only with the file version") {
		t.Fatalf("loc %+v", v)
	}
	if _, err := c.BringBack(t.Context(), carryTestSet, nil, nil, true, true, "u1"); err == nil {
		c.Wait(t.Context())
	}
	if got := carryAppliedKeys(db); slices.Contains(got, "loc") || slices.Contains(got, "version") {
		t.Fatalf("written %v", got)
	}
}
