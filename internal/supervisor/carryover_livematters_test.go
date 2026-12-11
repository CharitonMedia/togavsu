package supervisor

import (
	"slices"
	"strings"
	"testing"
)

// carryLinkFixture adds a link between two files, saved after the backup and not brought
// back yet. It has no matter column: CarryDiff took m1 and m2 from its files. a and b
// are the matters files f1 and f2 have now.
func carryLinkFixture(a, b string) func(*CarrySet, *fakeCarryDB) {
	linkCols := []string{"id", "from_file_id", "to_file_id"}
	return func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items, CarryItem{Key: "link", Table: "core.file_links", RecordID: "l1", MatterID: "m1", MatterFrom: "m2",
			Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: linkCols, Saved: []string{"l1", "f1", "f2"}})
		db.schema["core.files"] = CarryLiveTable{Columns: carryFileCols, Key: []string{"id"}}
		db.schema["core.file_links"] = CarryLiveTable{Columns: linkCols, Key: []string{"id"}}
		db.live = CarryData{
			"core.files": {Name: "core.files", Columns: carryFileCols, Key: []string{"id"},
				Rows: [][]string{{"f1", a, "a.pdf"}, {"f2", b, "b.pdf"}}},
			"core.file_links": {Name: "core.file_links", Columns: linkCols, Key: []string{"id"},
				ForeignKeys: []CarryForeignKey{
					{Columns: []string{"from_file_id"}, RefTable: "core.files", RefColumns: []string{"id"}},
					{Columns: []string{"to_file_id"}, RefTable: "core.files", RefColumns: []string{"id"}},
				}},
		}
	}
}

// The review finding: both files of a saved link move to two other matters after the
// restore. The link is on both now, so the detail names both, their walls are versioned,
// and a bring-back checked against a list that knew only one of them is refused.
func TestCarryLiveMattersBothParentsMoved(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryLinkFixture("m3", "m4"))
	db.walls = map[string][]string{"m4": {"wall w1 on m4 for u2"}}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	v := carryStatuses(d)["link"]
	if v.Status != CarryPending || v.MatterNow != "m3" || !slices.Equal(v.MattersNow, []string{"m3", "m4"}) {
		t.Fatalf("%+v", v)
	}
	for _, m := range []string{"m1", "m2", "m3", "m4"} {
		if _, ok := d.WallVersions[m]; !ok {
			t.Fatalf("no wall version for %s: %v", m, d.WallVersions)
		}
	}
	// A caller that checked only the first matter now is refused.
	_, err = c.BringBackGuarded(t.Context(), carryTestSet, []string{"link"}, nil, false, false, "u1", map[string]string{"link": "m3"}, d.WallVersions)
	if got := carryRefused(t, err); strings.Join(got, ",") != "link" {
		t.Fatalf("refused %v", got)
	}
	// A wall version list missing the second matter is refused too.
	partial := map[string]string{}
	for m, ver := range d.WallVersions {
		if m != "m4" {
			partial[m] = ver
		}
	}
	_, err = c.BringBackGuarded(t.Context(), carryTestSet, []string{"link"}, nil, false, false, "u1", map[string]string{"link": "m3,m4"}, partial)
	if got := carryRefused(t, err); strings.Join(got, ",") != "link" {
		t.Fatalf("refused %v", got)
	}
	job, err := c.BringBackGuarded(t.Context(), carryTestSet, []string{"link"}, nil, false, false, "u1", map[string]string{"link": "m3,m4"}, d.WallVersions)
	if got := carryWaitJob(t, c, job, err); got.Status != "completed" || got.Applied != 1 {
		t.Fatalf("%+v", got)
	}
}

// One file moved and the other stayed on a matter the link already names: only the moved
// one is a matter now.
func TestCarryLiveMattersOneParentMoved(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, carryLinkFixture("m1", "m4"))
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if v := carryStatuses(d)["link"]; v.MatterNow != "m4" || !slices.Equal(v.MattersNow, []string{"m4"}) {
		t.Fatalf("%+v", v)
	}
}

// The admin chose the link while only its first file had moved. Staff move the second
// file before the cores stop: the job follows both parents again and fails with nothing
// written.
func TestCarryRecheckSecondParentMovedAfterChoosing(t *testing.T) {
	c, db, rt, _ := testCarryoverWith(t, carryLinkFixture("m3", "m2"))
	rt.stopHook = func() {
		db.mu.Lock()
		defer db.mu.Unlock()
		db.live["core.files"].Rows[1][1] = "m4"
	}
	job, err := c.BringBackChecked(t.Context(), carryTestSet, []string{"link"}, nil, false, false, "u1", map[string]string{"link": "m3"})
	got := carryWaitJob(t, c, job, err)
	if got.Status != "failed" || got.Applied != 0 || db.applied != nil {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(got.Error, "Staff moved 1 of these records to another matter") {
		t.Fatalf("error %q", got.Error)
	}
}

func TestCarryNowsKey(t *testing.T) {
	if carryNowsKey(nil) != "" || carryNowsKey([]string{"m3"}) != "m3" || carryNowsKey([]string{"m4", "m3", "m4"}) != "m3,m4" {
		t.Fatal("key")
	}
	if !carrySameNows([]string{"m4", "m3"}, []string{"m3", "m4"}) || carrySameNows([]string{"m3"}, []string{"m3", "m4"}) {
		t.Fatal("same")
	}
}
