package supervisor

import (
	"slices"
	"strings"
	"testing"
)

var (
	carrySubjFileCols  = []string{"id", "matter_id", "name"}
	carrySubjVerCols   = []string{"id", "file_id", "number"}
	carrySubjMarkCols  = []string{"id", "file_version_id", "quarantined"}
	carrySubjAuditCols = []string{"id", "entity", "entity_id", "field", "new_value"}
	carrySubjVerFK     = []CarryForeignKey{{Columns: []string{"file_id"}, RefTable: "core.files", RefColumns: []string{"id"}}}
	carrySubjMarkFK    = []CarryForeignKey{{Columns: []string{"file_version_id"}, RefTable: "core.file_versions", RefColumns: []string{"id"}}}
)

// carrySubjectData is the safety backup (saved) and the restored database for the review
// finding: version v1 of file f1 on walled matter mB is the same in both, and staff
// quarantined it after the backup. That left a quarantine mark q1 with a separate id and
// an audit row a1 keyed by v1. Only q1 and a1 differ.
func carrySubjectData() (saved, restored CarryData) {
	tables := func(marks, audit [][]string) CarryData {
		return CarryData{
			"core.files": {Name: "core.files", Columns: carrySubjFileCols, Key: []string{"id"},
				Rows: [][]string{{"f1", "mB", "scan.pdf"}}},
			"core.file_versions": {Name: "core.file_versions", Columns: carrySubjVerCols, Key: []string{"id"},
				ForeignKeys: carrySubjVerFK, Rows: [][]string{{"v1", "f1", "1"}}},
			"core.file_quarantine_marks": {Name: "core.file_quarantine_marks", Columns: carrySubjMarkCols, Key: []string{"id"},
				ForeignKeys: carrySubjMarkFK, Rows: marks},
			"core.audit_log": {Name: "core.audit_log", Columns: carrySubjAuditCols, Key: []string{"id"}, Rows: audit},
		}
	}
	saved = tables([][]string{{"q1", "v1", "1"}}, [][]string{{"a1", "file_version", "v1", "quarantined", "true"}})
	restored = tables(nil, nil)
	return saved, restored
}

// carrySubjectFixture is a set made by CarryDiff from carrySubjectData, with the safety
// backup's wall on mB letting in u-in alone. fileMatter is the matter f1 has in the live
// database now. edit, when set, changes the items before the set is saved.
func carrySubjectFixture(fileMatter string, edit func([]CarryItem) []CarryItem) func(*CarrySet, *fakeCarryDB) {
	return func(set *CarrySet, db *fakeCarryDB) {
		saved, restored := carrySubjectData()
		set.Items = CarryDiff(saved, restored)
		if edit != nil {
			set.Items = edit(set.Items)
		}
		set.SavedWalls = map[string]CarrySavedWall{"mB": {Users: []string{"u-in"}}}
		db.schema = map[string]CarryLiveTable{
			"core.files":                 {Columns: carrySubjFileCols, Key: []string{"id"}},
			"core.file_versions":         {Columns: carrySubjVerCols, Key: []string{"id"}},
			"core.file_quarantine_marks": {Columns: carrySubjMarkCols, Key: []string{"id"}},
			"core.audit_log":             {Columns: carrySubjAuditCols, Key: []string{"id"}, AppendOnly: true},
		}
		db.rows = map[string][]string{}
		db.live = CarryData{
			"core.files": {Name: "core.files", Columns: carrySubjFileCols, Key: []string{"id"},
				Rows: [][]string{{"f1", fileMatter, "scan.pdf"}}},
			"core.file_versions": {Name: "core.file_versions", Columns: carrySubjVerCols, Key: []string{"id"},
				ForeignKeys: carrySubjVerFK, Rows: [][]string{{"v1", "f1", "1"}}},
			"core.file_quarantine_marks": {Name: "core.file_quarantine_marks", Columns: carrySubjMarkCols, Key: []string{"id"},
				ForeignKeys: carrySubjMarkFK},
			"core.audit_log": {Name: "core.audit_log", Columns: carrySubjAuditCols, Key: []string{"id"}},
		}
	}
}

// carrySubjectKey is the key of the item of table whose record is id.
func carrySubjectKey(t *testing.T, items []CarryItem, table, id string) string {
	t.Helper()
	for _, it := range items {
		if it.Table == table && it.RecordID == id {
			return it.Key
		}
	}
	t.Fatalf("no %s item %s in %+v", table, id, items)
	return ""
}

// carrySavedWallSkip is the skip list the core sends for user: every item and history
// row on a matter whose saved wall keeps user out, as carryWalled works it out from
// saved_walls.
func carrySavedWallSkip(d CarryDetail, user string) []string {
	out := func(m string) bool {
		w, ok := d.SavedWalls[m]
		return ok && !slices.Contains(w.Users, user)
	}
	var skip []string
	for _, it := range d.Items {
		ms := slices.Concat([]string{it.MatterID, it.MatterFrom, it.MatterNow}, it.Matters, it.MattersNow)
		if slices.ContainsFunc(ms, out) {
			skip = append(skip, it.Key)
		}
	}
	for _, h := range d.HistoryRows {
		if slices.ContainsFunc(h.Matters, out) {
			skip = append(skip, h.Key)
		}
	}
	return skip
}

func carryHistoryRowOf(t *testing.T, d CarryDetail, key string) CarryHistoryView {
	t.Helper()
	h, ok := carryHistoryViews(d)[key]
	if !ok {
		t.Fatalf("history row %s is missing from %+v", key, d.HistoryRows)
	}
	return h
}

// CarryDiff resolves the audit row's subject against the saved and the restored data,
// though the version it names isn't in the diff: the row is on the version's file's
// matter.
func TestCarryDiffAuditSubjectUnchangedVersion(t *testing.T) {
	saved, restored := carrySubjectData()
	items := CarryDiff(saved, restored)
	if len(items) != 2 {
		t.Fatalf("items %+v", items)
	}
	for _, it := range items {
		switch it.Table {
		case "core.audit_log":
			if !it.History || !it.SubjectFound || !slices.Equal(it.Matters, []string{"mB"}) {
				t.Fatalf("audit row %+v", it)
			}
		case "core.file_quarantine_marks":
			if it.MatterID != "mB" || it.SubjectFound {
				t.Fatalf("mark %+v", it)
			}
		default:
			t.Fatalf("unexpected item %+v", it)
		}
	}
}

// The review finding: the audit row left by quarantining an unchanged version on walled
// matter mB lists mB, so Bring back all leaves it out for an admin outside the wall and
// writes it for one on the wall.
func TestCarryAuditSubjectWalledThroughBringBackAll(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carrySubjectFixture("mB", nil))
	ctx := t.Context()
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	set, _, err := c.Store.Load(carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	audit := carrySubjectKey(t, set.Items, "core.audit_log", "a1")
	mark := carrySubjectKey(t, set.Items, "core.file_quarantine_marks", "q1")
	if h := carryHistoryRowOf(t, d, audit); !slices.Equal(h.Matters, []string{"mB"}) || h.Status != CarryPending || !h.Ready {
		t.Fatalf("audit row %+v", h)
	}
	if _, ok := d.WallVersions["mB"]; !ok {
		t.Fatalf("no wall version for mB: %v", d.WallVersions)
	}
	if _, ok := d.SavedWalls["mB"]; !ok {
		t.Fatalf("saved walls %v", d.SavedWalls)
	}

	// An admin outside the wall: the core skips the mark and the audit row, and nothing
	// is left to bring back.
	skip := carrySavedWallSkip(d, "u-out")
	slices.Sort(skip)
	want := []string{audit, mark}
	slices.Sort(want)
	if !slices.Equal(skip, want) {
		t.Fatalf("skip %v, want %v", skip, want)
	}
	_, err = c.BringBack(ctx, carryTestSet, nil, skip, true, false, "u-out")
	if _, ok := err.(*CarryRefusal); !ok || !strings.Contains(err.Error(), "Nothing in this carry-over is ready") {
		t.Fatalf("outsider: err = %v", err)
	}
	if _, ok := db.rows[audit]; ok {
		t.Fatal("the audit row was written for an admin outside the wall")
	}

	// An admin on the wall: nothing is skipped and both rows are written.
	if skip := carrySavedWallSkip(d, "u-in"); len(skip) != 0 {
		t.Fatalf("member skip %v", skip)
	}
	job, err := c.BringBackGuarded(ctx, carryTestSet, nil, nil, true, false, "u-in", nil, d.WallVersions)
	got := carryWaitJob(t, c, job, err)
	if got.Status != "completed" || got.Applied != 2 {
		t.Fatalf("%+v", got)
	}
	if _, ok := db.rows[audit]; !ok {
		t.Fatal("the audit row was not written for an admin on the wall")
	}
}

// A set saved before the subject was resolved on the saved side: the live lookup still
// places the audit row on mB.
func TestCarryAuditSubjectResolvedLive(t *testing.T) {
	old := func(items []CarryItem) []CarryItem {
		for i := range items {
			if items[i].History {
				items[i].SubjectFound, items[i].Matters = false, nil
			}
		}
		return items
	}
	c, _, _, _ := testCarryoverWith(t, carrySubjectFixture("mB", old))
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	set, _, err := c.Store.Load(carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	audit := carrySubjectKey(t, set.Items, "core.audit_log", "a1")
	if h := carryHistoryRowOf(t, d, audit); !slices.Equal(h.Matters, []string{"mB"}) || h.Status != CarryPending {
		t.Fatalf("audit row %+v", h)
	}
}

// Staff moved the file to matter mC after the restore: the audit row is on mC as well as
// mB, so the core walls it by the matter its subject is on now.
func TestCarryAuditSubjectMovedAfterRestore(t *testing.T) {
	c, db, rt, _ := testCarryoverWith(t, carrySubjectFixture("mC", nil))
	ctx := t.Context()
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	set, _, err := c.Store.Load(carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	audit := carrySubjectKey(t, set.Items, "core.audit_log", "a1")
	mark := carrySubjectKey(t, set.Items, "core.file_quarantine_marks", "q1")
	if h := carryHistoryRowOf(t, d, audit); !slices.Equal(h.Matters, []string{"mB", "mC"}) {
		t.Fatalf("audit row %+v", h)
	}
	if _, ok := d.WallVersions["mC"]; !ok {
		t.Fatalf("no wall version for mC: %v", d.WallVersions)
	}
	// A caller that checked walls only on mB is refused the audit row.
	_, err = c.BringBackGuarded(ctx, carryTestSet, nil, []string{mark}, true, false, "u-in", nil, map[string]string{"mB": d.WallVersions["mB"]})
	if got := carryRefused(t, err); !slices.Equal(got, []string{audit}) {
		t.Fatalf("refused %v", got)
	}
	// The wall of mC, the live matter, changes in the moment before the cores stop: the
	// final recheck reads it and fails the job with nothing written.
	rt.stopHook = func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		db.walls = map[string][]string{"mC": {"wall w1 on mC for u2"}}
	}
	job, err := c.BringBackGuarded(ctx, carryTestSet, nil, []string{mark}, true, false, "u-in", nil, d.WallVersions)
	got := carryWaitJob(t, c, job, err)
	if got.Status != "failed" || got.Applied != 0 || db.applied != nil {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(got.Error, "Staff changed who can see") {
		t.Fatalf("error %q", got.Error)
	}
}

// Staff move the file to another matter in the moment before the cores stop: the final
// recheck follows the audit row's subject live again and fails the job.
func TestCarryRecheckAuditSubjectMovedAfterChoosing(t *testing.T) {
	c, db, rt, _ := testCarryoverWith(t, carrySubjectFixture("mB", nil))
	ctx := t.Context()
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	set, _, err := c.Store.Load(carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	mark := carrySubjectKey(t, set.Items, "core.file_quarantine_marks", "q1")
	rt.stopHook = func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		db.live["core.files"].Rows[0][1] = "mD"
	}
	job, err := c.BringBackGuarded(ctx, carryTestSet, nil, []string{mark}, true, false, "u-in", nil, d.WallVersions)
	got := carryWaitJob(t, c, job, err)
	if got.Status != "failed" || got.Applied != 0 || db.applied != nil {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(got.Error, "Staff moved 1 of these records to another matter") {
		t.Fatalf("error %q", got.Error)
	}
}

// An audit row about a version found in no backup and not in the database now can't be
// placed on a matter, so it is refused and Bring back all leaves it. One about a
// firm-wide record that is gone is not refused.
func TestCarryAuditSubjectFoundNowhere(t *testing.T) {
	extra := func(items []CarryItem) []CarryItem {
		mk := func(id, entity, subject string) CarryItem {
			return CarryItem{Key: id, Table: "core.audit_log", RecordID: id, Op: CarryAdded, History: true, KeyColumns: []string{"id"},
				SavedColumns: carrySubjAuditCols, Saved: []string{id, entity, subject, "quarantined", "true"}}
		}
		return append(items, mk("lost", "file_version", "v9"), mk("user", "user", "u9"))
	}
	c, db, _, _ := testCarryoverWith(t, carrySubjectFixture("mB", extra))
	ctx := t.Context()
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if h := carryHistoryRowOf(t, d, "lost"); h.Status != CarryRefused || h.Ready || len(h.Matters) != 0 {
		t.Fatalf("lost %+v", h)
	}
	if h := carryHistoryRowOf(t, d, "user"); h.Status != CarryPending || !h.Ready {
		t.Fatalf("user %+v", h)
	}
	job, err := c.BringBackGuarded(ctx, carryTestSet, nil, nil, true, false, "u-in", nil, d.WallVersions)
	got := carryWaitJob(t, c, job, err)
	if got.Status != "completed" || slices.Contains(got.Items, "lost") || !slices.Contains(got.Items, "user") {
		t.Fatalf("%+v", got)
	}
	if _, ok := db.rows["lost"]; ok {
		t.Fatal("the unplaced audit row was written")
	}
}
