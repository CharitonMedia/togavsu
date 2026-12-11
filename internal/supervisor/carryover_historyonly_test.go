package supervisor

import (
	"slices"
	"strings"
	"testing"
)

// carryWaitJob waits for the running job and returns it as saved.
func carryWaitJob(t *testing.T, c *Carryover, job CarryJob, err error) CarryJob {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	got, err := c.Job(carryTestSet, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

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

// carryHistoryOnly is a list that holds only history rows: the download event and audit
// rows of carryLooseHistory, about a file that didn't change and a matter, with no
// listed record at all.
func carryHistoryOnly(set *CarrySet, db *fakeCarryDB) {
	set.Items = nil
	carryLooseHistory(set, db)
}

// A download of an unchanged file leaves only an audit row and a timeline event. The
// detail counts them in history_ready, and Bring back all writes them, though no listed
// item is ready.
func TestCarryBringBackAllHistoryOnly(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryHistoryOnly)
	ctx := t.Context()
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Items) != 0 || d.HistoryReady != 3 || d.History != 3 {
		t.Fatalf("items %+v ready %d history %d", d.Items, d.HistoryReady, d.History)
	}
	job, err := c.BringBack(ctx, carryTestSet, nil, nil, true, false, "u1")
	got := carryWaitJob(t, c, job, err)
	if got.Status != "completed" || got.Applied != 3 {
		t.Fatalf("%+v", got)
	}
	items := slices.Clone(got.Items)
	slices.Sort(items)
	if !slices.Equal(items, []string{"am", "au", "ev"}) {
		t.Fatalf("job items %v", got.Items)
	}
	for _, k := range []string{"am", "au", "ev"} {
		if _, ok := db.rows[k]; !ok {
			t.Fatalf("%s was not written", k)
		}
	}
	d, err = c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if d.HistoryReady != 0 {
		t.Fatalf("ready after the job: %d", d.HistoryReady)
	}
	// Written already, nothing is left to start a job with.
	_, err = c.BringBack(ctx, carryTestSet, nil, nil, true, false, "u1")
	if got := carryRefused(t, err); len(got) != 0 {
		t.Fatalf("refused %v", got)
	}
}

// Rows named in skip stay out: the rest still start a job, and with every row skipped
// nothing is ready.
func TestCarryBringBackAllHistoryOnlySkips(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryHistoryOnly)
	ctx := t.Context()
	_, err := c.BringBack(ctx, carryTestSet, nil, []string{"am", "au", "ev"}, true, false, "u1")
	if _, ok := err.(*CarryRefusal); !ok || !strings.Contains(err.Error(), "Nothing in this carry-over is ready") {
		t.Fatalf("err = %v", err)
	}
	job, err := c.BringBack(ctx, carryTestSet, nil, []string{"au", "ev"}, true, false, "u1")
	got := carryWaitJob(t, c, job, err)
	if got.Status != "completed" || !slices.Equal(got.Items, []string{"am"}) {
		t.Fatalf("%+v", got)
	}
	if _, ok := db.rows["ev"]; ok {
		t.Fatal("the skipped event was written")
	}
}

// history_ready counts only the rows Bring back all takes now: a row whose record was
// left out stays out with it.
func TestCarryDetailHistoryReady(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	// h1 and h2 go with r1, pending; h3 goes with r7, which was left out.
	if d.HistoryReady != 2 {
		t.Fatalf("history ready %d", d.HistoryReady)
	}
}
