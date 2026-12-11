package supervisor

import (
	"errors"
	"strings"
	"testing"
)

// TestCarryDiffNoKeyRecordsCopies checks that the diff records, for each row of a table
// with no key, how many identical rows the restore loaded.
func TestCarryDiffNoKeyRecordsCopies(t *testing.T) {
	saved := CarryData{"m.t": carryTable("m.t", nil, []string{"a"}, "x", "x", "y", "w")}
	restored := CarryData{"m.t": carryTable("m.t", nil, []string{"a"}, "x", "z", "w", "w", "w")}
	got := map[string][]int{}
	for _, it := range CarryDiff(saved, restored) {
		if it.Copies == nil {
			t.Fatalf("no copies on %+v", it)
		}
		_, row := carryRowOf(it)
		got[it.Op+":"+row[0]] = append(got[it.Op+":"+row[0]], it.Copies.Restored)
	}
	want := map[string][]int{
		"added:x":   {1},
		"added:y":   {0},
		"deleted:z": {1},
		"deleted:w": {3, 3},
	}
	if len(got) != len(want) {
		t.Fatalf("items %v, want %v", got, want)
	}
	for k, w := range want {
		if strings.Join(carryInts(got[k]), ",") != strings.Join(carryInts(w), ",") {
			t.Errorf("%s: %v, want %v", k, got[k], w)
		}
	}
	keyed := CarryData{"m.k": carryTable("m.k", []string{"a"}, []string{"a"}, "1")}
	for _, it := range CarryDiff(keyed, CarryData{}) {
		if it.Copies != nil {
			t.Fatalf("a keyed row has copies: %+v", it)
		}
	}
}

func carryInts(v []int) []string {
	out := make([]string, len(v))
	for i, n := range v {
		out[i] = carryCopyWords(n)
	}
	return out
}

// TestCarryApplyCountsCopies checks the write's check for rows of a table with no key:
// items of one value are counted together against the number of copies they expect,
// and each delete removes one copy.
func TestCarryApplyCountsCopies(t *testing.T) {
	rels := carryTestRels()
	del := func(key string) CarryItem {
		return CarryItem{Key: key, Table: "app.nokey", Op: CarryDeleted, RestoredColumns: []string{"a", "b"}, Restored: []string{"1", "2"},
			Copies: &CarryCopies{Restored: 3, Live: 2}}
	}
	add := CarryItem{Key: "n-add", Table: "app.nokey", Op: CarryAdded, SavedColumns: []string{"a", "b"}, Saved: []string{"5", "6"},
		Copies: &CarryCopies{Restored: 1, Live: 1}}
	plan, err := buildCarryApply(rels, []CarryItem{del("n-del1"), del("n-del2"), add}, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	script := plan.script.b.String()
	want := []string{
		`CREATE TEMP TABLE carry_check_0 ON COMMIT DROP AS SELECT "a" AS carry_v0, "b" AS carry_v1, 0::bigint AS carry_n FROM "app"."nokey" WITH NO DATA;`,
		// Both deletes expect the count evaluate worked out (Live), not the count the
		// restore loaded, and the add its own.
		"COPY pg_temp.carry_check_0 (carry_v0, carry_v1, carry_n) FROM STDIN;\n1\t2\t2\n1\t2\t2\n5\t6\t1\n\\.\n",
		`IF EXISTS (SELECT 1 FROM pg_temp.carry_check_0 AS carry_d WHERE (SELECT count(*) FROM ONLY "app"."nokey" AS carry_t WHERE carry_t."a"::text IS NOT DISTINCT FROM carry_d.carry_v0::text AND carry_t."b"::text IS NOT DISTINCT FROM carry_d.carry_v1::text) <> carry_d.carry_n) THEN RAISE EXCEPTION`,
		`INSERT INTO "app"."nokey" ("a", "b") SELECT "a", "b" FROM pg_temp.carry_0;`,
		`WHERE carry_d."carry_item" = 0 AND carry_s."a"::text IS NOT DISTINCT FROM carry_d."a"::text AND carry_s."b"::text IS NOT DISTINCT FROM carry_d."b"::text LIMIT 1);`,
		`WHERE carry_d."carry_item" = 1 AND carry_s."a"::text IS NOT DISTINCT FROM carry_d."a"::text AND carry_s."b"::text IS NOT DISTINCT FROM carry_d."b"::text LIMIT 1);`,
		"COMMIT;\n",
	}
	at := 0
	for _, w := range want {
		i := strings.Index(script[at:], w)
		if i < 0 {
			t.Fatalf("script lacks, in order:\n%s\n\nscript:\n%s", w, script)
		}
		at += i + len(w)
	}
	if strings.Count(script, "DELETE FROM ONLY \"app\".\"nokey\"") != 2 {
		t.Fatalf("deletes:\n%s", script)
	}
	if strings.Contains(script, "NOT EXISTS (SELECT 1 FROM ONLY \"app\".\"nokey\"") {
		t.Fatalf("a row with no key is checked only for being there:\n%s", script)
	}

	// A forced item is counted against the copies the admin saw.
	forced := map[string]carryLive{"n-del1": {row: []string{"1", "2", "1"}, found: true}}
	plan, err = buildCarryApply(rels, []CarryItem{del("n-del1")}, forced, "")
	if err != nil {
		t.Fatal(err)
	}
	if script := plan.script.b.String(); !strings.Contains(script, "FROM STDIN;\n1\t2\t1\n\\.\n") {
		t.Fatalf("forced count:\n%s", script)
	}
	forced = map[string]carryLive{"n-del1": {found: false}}
	plan, err = buildCarryApply(rels, []CarryItem{del("n-del1")}, forced, "")
	if err != nil {
		t.Fatal(err)
	}
	if script := plan.script.b.String(); !strings.Contains(script, "FROM STDIN;\n1\t2\t0\n\\.\n") {
		t.Fatalf("forced absent count:\n%s", script)
	}

	// Without a count there is nothing to check against, so nothing is written.
	bare := del("n-del1")
	bare.Copies = nil
	if _, err := buildCarryApply(rels, []CarryItem{bare}, nil, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("no count: %v", err)
	}
	forced = map[string]carryLive{"n-del1": {row: []string{"1", "2"}, found: true}}
	if _, err := buildCarryApply(rels, []CarryItem{del("n-del1")}, forced, ""); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("forced row with no count: %v", err)
	}
}

// TestCarryCopiesOf checks how the count Rows answers is read.
func TestCarryCopiesOf(t *testing.T) {
	it := CarryItem{Op: CarryDeleted, RestoredColumns: []string{"a", "b"}, Restored: []string{"1", "2"}}
	cases := []struct {
		row   []string
		found bool
		n     int
		ok    bool
	}{
		{nil, false, 0, true},
		{[]string{"1", "2", "3"}, true, 3, true},
		{[]string{"1", "2"}, true, 0, false},
		{[]string{"1", "2", "x"}, true, 0, false},
		{[]string{"1", "2", "0"}, true, 0, false},
	}
	for _, c := range cases {
		if n, ok := carryCopiesOf(it, c.row, c.found); n != c.n || ok != c.ok {
			t.Errorf("%q %v: %d %v, want %d %v", c.row, c.found, n, ok, c.n, c.ok)
		}
	}
}

// TestCarryDetailCountsCopies checks the statuses of rows of a table with no key: each
// is pending only while the live table holds the copies it expects.
func TestCarryDetailCountsCopies(t *testing.T) {
	const tbl = "m.t"
	cols := []string{"a"}
	del := func(key, v string, restored int) CarryItem {
		return CarryItem{Key: key, Table: tbl, RecordID: key, Op: CarryDeleted, RestoredColumns: cols, Restored: []string{v},
			Copies: &CarryCopies{Restored: restored}}
	}
	add := func(key, v string, restored int) CarryItem {
		return CarryItem{Key: key, Table: tbl, RecordID: key, Op: CarryAdded, SavedColumns: cols, Saved: []string{v},
			Copies: &CarryCopies{Restored: restored}}
	}
	// A set saved before Copies was kept: the restore loaded two copies of s and staff
	// had deleted both, so the diff keyed them as copy 0 and copy 1.
	legacy := func(n int) CarryItem {
		return CarryItem{Key: CarryKey(tbl, carryOccurrence([]string{"s"}, n)), Table: tbl, RecordID: "legacy", Op: CarryDeleted,
			RestoredColumns: cols, Restored: []string{"s"}}
	}
	l0, l1 := legacy(0), legacy(1)
	stray := CarryItem{Key: "w-stray", Table: tbl, RecordID: "stray", Op: CarryDeleted, RestoredColumns: cols, Restored: []string{"u"}}
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		db.schema[tbl] = CarryLiveTable{Columns: cols}
		set.Items = append(set.Items,
			// Two copies restored, staff had one; nobody touched it since.
			del("w-del", "x", 2),
			// Two copies restored, staff had one, and someone removed one after the
			// restore: deleting the last copy would undo that.
			del("w-del-gone", "y", 2),
			// One copy restored, staff had two: the copy is there, so it is pending.
			add("w-add", "z", 1),
			// None restored, and someone saved a copy after the restore.
			add("w-add-more", "q", 0),
			// Two copies added; one is brought back already, so one copy is expected.
			add("w-a1", "r", 0),
			add("w-a2", "r", 0),
			l0, l1, stray,
		)
		db.rows["w-del"] = []string{"x", "2"}
		db.rows["w-del-gone"] = []string{"y", "1"}
		db.rows["w-add"] = []string{"z", "1"}
		db.rows["w-add-more"] = []string{"q", "1"}
		db.rows["w-a2"] = []string{"r", "1"}
		db.rows[l0.Key] = []string{"s", "2"}
		db.rows[l1.Key] = []string{"s", "2"}
		db.rows["w-stray"] = []string{"u", "1"}
	})
	if err := c.Store.Mark(carryTestSet, []string{"w-a1"}, CarryMark{State: CarryApplied, Job: "job-x"}); err != nil {
		t.Fatal(err)
	}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	got := carryStatuses(d)
	want := map[string]string{
		"w-del": CarryPending, "w-del-gone": CarryConflict, "w-add": CarryPending, "w-add-more": CarryConflict,
		"w-a1": CarryApplied, "w-a2": CarryPending, l0.Key: CarryPending, l1.Key: CarryPending, "w-stray": CarryConflict,
	}
	for k, st := range want {
		if got[k].Status != st {
			t.Errorf("%s: %s (%s), want %s", k, got[k].Status, got[k].Reason, st)
		}
	}
	if r := got["w-del-gone"].Reason; !strings.Contains(r, "2 copies of this one should be there, and one is there now") {
		t.Errorf("reason %q", r)
	}
	if r := got["w-add-more"].Reason; !strings.Contains(r, "no copy of this one should be there, and one is there now") {
		t.Errorf("reason %q", r)
	}
	if r := got["w-stray"].Reason; !strings.Contains(r, "can't work out how many copies") {
		t.Errorf("reason %q", r)
	}

	// The job takes the count with it, so the write checks the same count again.
	job, err := c.BringBack(t.Context(), carryTestSet, []string{"w-del", "w-a2"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Job(carryTestSet, job.ID); err != nil || got.Status != "completed" {
		t.Fatalf("%+v %v", got, err)
	}
	db := c.DB.(*fakeCarryDB)
	if len(db.applied) != 1 {
		t.Fatalf("Apply calls %d", len(db.applied))
	}
	live := map[string]int{}
	for _, it := range db.applied[0] {
		if it.Copies != nil {
			live[it.Key] = it.Copies.Live
		}
	}
	if live["w-del"] != 2 || live["w-a2"] != 1 {
		t.Fatalf("counts handed to Apply %v", live)
	}
}
