package supervisor

import (
	"errors"
	"slices"
	"testing"
)

// carryLooseHistory adds history rows whose record isn't listed: an event about file f9
// on matter m9 (a download of a file that didn't change), an audit log row about f9
// that names no matter, and an audit log row about matter m8 itself.
func carryLooseHistory(set *CarrySet, db *fakeCarryDB) {
	auditCols := []string{"id", "entity", "entity_id", "action"}
	set.Items = append(set.Items,
		CarryItem{Key: "ev", Table: "core.events", RecordID: "ev", MatterID: "m9", Op: CarryAdded, History: true, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "action", "record_id", "matter_id"}, Saved: []string{"ev", "download", "f9", "m9"}},
		CarryItem{Key: "au", Table: "core.audit_log", RecordID: "au", Op: CarryAdded, History: true, KeyColumns: []string{"id"},
			SavedColumns: auditCols, Saved: []string{"au", "file", "f9", "download"}},
		CarryItem{Key: "am", Table: "core.audit_log", RecordID: "am", Op: CarryAdded, History: true, KeyColumns: []string{"id"},
			SavedColumns: auditCols, Saved: []string{"am", "matter", "m8", "update"}},
	)
	db.schema["core.audit_log"] = CarryLiveTable{Columns: auditCols, Key: []string{"id"}, AppendOnly: true}
	db.schema["core.events"] = CarryLiveTable{Columns: []string{"id", "action", "record_id", "matter_id"}, Key: []string{"id"}}
}

func carryHistoryViews(d CarryDetail) map[string]CarryHistoryView {
	out := map[string]CarryHistoryView{}
	for _, h := range d.HistoryRows {
		out[h.Key] = h
	}
	return out
}

func TestCarryDetailHistoryRowsCarryTheirMatters(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, carryLooseHistory)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	got := carryHistoryViews(d)
	want := map[string][]string{
		// h1 names no matter; its record r1 is listed on m1.
		"h1": {"m1"},
		"h3": {"m1"},
		// The event names m9 itself; the audit row about the same file takes m9 from it.
		"ev": {"m9"},
		"au": {"m9"},
		// An audit row about a matter is on that matter.
		"am": {"m8"},
	}
	for k, ms := range want {
		h, ok := got[k]
		if !ok {
			t.Fatalf("history row %s is missing from %+v", k, d.HistoryRows)
		}
		if !slices.Equal(h.Matters, ms) || h.Status != CarryPending {
			t.Errorf("%s: matters %v status %s, want %v pending", k, h.Matters, h.Status, ms)
		}
	}
	for _, m := range []string{"m1", "m8", "m9"} {
		if _, ok := d.WallVersions[m]; !ok {
			t.Errorf("no wall version for %s: %v", m, d.WallVersions)
		}
	}
	if _, ok := carryStatuses(d)["ev"]; ok {
		t.Fatal("a history row is listed as an item")
	}
}

func TestCarryBringBackAllSkipsWalledHistoryRows(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryLooseHistory)
	ctx := t.Context()
	// The core names the history rows on matters walled from the admin in skip.
	job, err := c.BringBack(ctx, carryTestSet, nil, []string{"ev", "au"}, true, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(job.Items, "ev") || slices.Contains(job.Items, "au") {
		t.Fatalf("job items %v hold a skipped history row", job.Items)
	}
	if !slices.Contains(job.Items, "am") || !slices.Contains(job.Items, "h1") {
		t.Fatalf("job items %v", job.Items)
	}
	if _, ok := db.rows["ev"]; ok {
		t.Fatal("the skipped event was written")
	}
	// Left out of the job, the rows are still there to bring back.
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if h := carryHistoryViews(d)["ev"]; h.Status != CarryPending {
		t.Fatalf("ev after the job: %+v", h)
	}
}

func TestCarryBringBackNamedSkipsWalledHistoryRows(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	ctx := t.Context()
	job, err := c.BringBack(ctx, carryTestSet, []string{"pending"}, []string{"h2"}, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(job.Items, "h1") || slices.Contains(job.Items, "h2") {
		t.Fatalf("job items %v", job.Items)
	}
}

func TestCarryBringBackSkippedRecordKeepsItsHistory(t *testing.T) {
	// A second listed item on r1, skipped: r1's history stays out even though the
	// named item on r1 comes.
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items, CarryItem{Key: "other", Table: "core.time_entries", RecordID: "r1", MatterID: "m2", Op: CarryAdded,
			KeyColumns: []string{"id"}, SavedColumns: []string{"id", "minutes"}, Saved: []string{"r1", "5"}})
	})
	ctx := t.Context()
	job, err := c.BringBack(ctx, carryTestSet, []string{"pending"}, []string{"other"}, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(job.Items, "h1") || slices.Contains(job.Items, "h2") {
		t.Fatalf("job items %v hold history of a skipped record", job.Items)
	}
}

func TestCarryBringBackGuardsHistoryRowMatters(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryLooseHistory)
	ctx := t.Context()
	// The caller checked walls only on m1 and m8: the rows on m9 (the event, and the
	// audit row that takes m9 from its file) are refused.
	expectWalls := map[string]string{"m1": carryWallVersion(db.walls["m1"]), "m8": carryWallVersion(db.walls["m8"])}
	_, err := c.BringBackGuarded(ctx, carryTestSet, nil, nil, true, false, "u1", nil, expectWalls)
	var ref *CarryRefusal
	if !errors.As(err, &ref) {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(ref.Items, []string{"au", "ev"}) {
		t.Fatalf("refused %v", ref.Items)
	}
}
