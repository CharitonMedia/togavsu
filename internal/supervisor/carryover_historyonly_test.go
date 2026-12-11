package supervisor

import (
	"slices"
	"strings"
	"testing"
)

// carryHistoryOnly is a list that holds only history rows: the download event and audit
// rows of carryLooseHistory, about a file that didn't change and a matter, with no
// listed record at all.
func carryHistoryOnly(set *CarrySet, db *fakeCarryDB) {
	set.Items = nil
	carryLooseHistory(set, db)
}

// The review finding: a download of an unchanged file leaves only an audit row and a
// timeline event. Bring back all writes them, though no listed item is ready.
func TestCarryBringBackAllHistoryOnly(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryHistoryOnly)
	ctx := t.Context()
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Items) != 0 {
		t.Fatalf("items %+v", d.Items)
	}
	for k, h := range carryHistoryViews(d) {
		if !h.Ready || h.Status != CarryPending {
			t.Fatalf("%s: %+v", k, h)
		}
	}
	job, err := c.BringBackGuarded(ctx, carryTestSet, nil, nil, true, false, "u1", nil, d.WallVersions)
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
	for k, h := range carryHistoryViews(d) {
		if h.Status != CarryApplied || h.Ready {
			t.Fatalf("%s after the job: %+v", k, h)
		}
	}
	// Written already, nothing is left to start a job with.
	_, err = c.BringBack(ctx, carryTestSet, nil, nil, true, false, "u1")
	if got := carryRefused(t, err); len(got) != 0 {
		t.Fatalf("refused %v", got)
	}
}

// The core names the history rows on matters walled from the admin in skip: the rest
// still start a job, and with every row skipped nothing is ready.
func TestCarryBringBackAllHistoryOnlySkipsWalled(t *testing.T) {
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

// History rows alone pass the same wall checks as any item: a caller that checked walls
// only on m8 is refused the rows on m9.
func TestCarryBringBackAllHistoryOnlyGuardsWalls(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryHistoryOnly)
	expectWalls := map[string]string{"m8": carryWallVersion(db.walls["m8"])}
	_, err := c.BringBackGuarded(t.Context(), carryTestSet, nil, nil, true, false, "u1", nil, expectWalls)
	if got := carryRefused(t, err); !slices.Equal(got, []string{"au", "ev"}) {
		t.Fatalf("refused %v", got)
	}
}

// Staff change the wall of m9 in the moment before the cores stop: the final recheck
// fails the history only job with nothing written.
func TestCarryRecheckHistoryOnlyWallChanged(t *testing.T) {
	c, db, rt, _ := testCarryoverWith(t, carryHistoryOnly)
	ctx := t.Context()
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	rt.stopHook = func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		db.walls = map[string][]string{"m9": {"wall w1 on m9 for u2"}}
	}
	job, err := c.BringBackGuarded(ctx, carryTestSet, nil, nil, true, false, "u1", nil, d.WallVersions)
	got := carryWaitJob(t, c, job, err)
	if got.Status != "failed" || got.Applied != 0 || db.applied != nil {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(got.Error, "Staff changed who can see") {
		t.Fatalf("error %q", got.Error)
	}
}

// Ready marks only the rows Bring back all takes now: a row whose record was left out
// stays out with it, and so does a row whose record waits.
func TestCarryDetailHistoryReady(t *testing.T) {
	c, _, _, _ := testCarryover(t)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	got := carryHistoryViews(d)
	// h1 and h2 go with r1, pending; h3 goes with r7, which was left out.
	if !got["h1"].Ready || !got["h2"].Ready || got["h3"].Ready {
		t.Fatalf("history rows %+v", d.HistoryRows)
	}
}
