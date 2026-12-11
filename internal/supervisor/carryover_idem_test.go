package supervisor

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

var carryIdemCols = []string{"actor_id", "operation", "idem_key", "request_hash", "response", "created_at"}

func carryIdemLedger(key, id string) CarryItem {
	return CarryItem{Key: key, Table: "core.trust_ledger", RecordID: id, MatterID: "m1", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "amount"}, Saved: []string{id, "5"}}
}

func carryIdemItem(key, op, response string) CarryItem {
	return CarryItem{Key: key, Table: carryIdemTable, RecordID: "u1|" + op + "|" + key, Op: CarryAdded, History: true, Mirror: true,
		KeyColumns: []string{"actor_id", "operation", "idem_key"}, SavedColumns: carryIdemCols,
		Saved: []string{"u1", op, key, "hash", response, "1"}}
}

// A dump's trust_idempotency rows are kept, as mirror rows that are not listed.
func TestCarryIdemDiffKeepsReplayRecords(t *testing.T) {
	if CarrySkipped(carryIdemTable) {
		t.Fatal("trust_idempotency is skipped")
	}
	saved := CarryData{carryIdemTable: carryTable(carryIdemTable, []string{"actor_id", "operation", "idem_key"}, carryIdemCols,
		"u1\ttrust.post\tk1\th\t{\"entry\":{\"id\":\"l1\"}}\t1")}
	items := CarryDiff(saved, CarryData{})
	if len(items) != 1 || !items[0].History || !items[0].Mirror || items[0].Op != CarryAdded {
		t.Fatalf("items = %+v", items)
	}
}

// carryIdemFixture adds trust writes and their replay records to the ops fixture:
//   - post: entry l9 and its replay record i1;
//   - bulk: entries l10 and l11 written by one request, replay record i2;
//   - retried: entry l12, whose key a client used again after the restore (i3 is live);
//   - old: a replay record whose entry was there before the backup;
//   - future: a replay record of an operation this version doesn't know.
func carryIdemFixture(set *CarrySet, db *fakeCarryDB) {
	set.Items = append(set.Items,
		carryIdemLedger("post", "l9"),
		carryIdemItem("i1", "trust.post", `{"entry":{"id":"l9"},"balances":{}}`),
		carryIdemLedger("bulk-a", "l10"),
		carryIdemLedger("bulk-b", "l11"),
		carryIdemItem("i2", "trust.post_bulk", `[{"entry":{"id":"l10"}},{"entry":{"id":"l11"}}]`),
		carryIdemLedger("retried", "l12"),
		carryIdemItem("i3", "trust.reverse:l0", `{"entry":{"id":"l12"}}`),
		carryIdemItem("old", "trust.post", `{"entry":{"id":"l-before"}}`),
		carryIdemItem("future", "trust.something_new", `{"id":"x"}`),
	)
	db.schema[carryIdemTable] = CarryLiveTable{Columns: carryIdemCols, Key: []string{"actor_id", "operation", "idem_key"}}
	db.rows["i3"] = []string{"u1", "trust.reverse:l0", "i3", "hash", `{"entry":{"id":"l99"}}`, "2"}
}

func TestCarryIdemDetail(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, carryIdemFixture)
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	st := carryStatuses(d)
	for _, k := range []string{"i1", "i2", "i3", "old", "future"} {
		if _, listed := st[k]; listed {
			t.Fatalf("replay record %s is listed", k)
		}
	}
	if st["post"].Status != CarryPending {
		t.Fatalf("post %+v", st["post"])
	}
	if got := st["bulk-a"].Needs; len(got) != 1 || got[0] != "bulk-b" {
		t.Fatalf("bulk-a needs %v", got)
	}
	if r := st["retried"]; r.Status != CarryConflict || r.Reason != carryIdemRetried {
		t.Fatalf("retried %+v", r)
	}
	rows := map[string]CarryHistoryView{}
	for _, h := range d.HistoryRows {
		rows[h.Key] = h
	}
	if h := rows["i1"]; !h.Mirror || h.Status != CarryPending || !slices.Contains(h.Matters, "m1") {
		t.Fatalf("i1 %+v", h)
	}
	if rows["i3"].Status != CarryConflict || rows["future"].Status != CarryWaiting {
		t.Fatalf("i3 %+v future %+v", rows["i3"], rows["future"])
	}
}

func TestCarryIdemComesWithItsWrite(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryIdemFixture)
	ctx := t.Context()
	job, err := c.BringBack(ctx, carryTestSet, []string{"post"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(job.Items, ",") != "post,i1" {
		t.Fatalf("items %v", job.Items)
	}
	// A replay record is never chosen on its own.
	if _, err := c.BringBack(ctx, carryTestSet, []string{"i2"}, nil, false, false, "u1"); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("replay record named: %v", err)
	}
	// One entry of a bulk post needs the other; together they take the replay record once.
	_, err = c.BringBack(ctx, carryTestSet, []string{"bulk-a"}, nil, false, false, "u1")
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || strings.Join(refusal.Items, ",") != "bulk-b" {
		t.Fatalf("bulk-a alone: %v", err)
	}
	job, err = c.BringBack(ctx, carryTestSet, []string{"bulk-a", "bulk-b"}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(job.Items, ",") != "bulk-a,bulk-b,i2" {
		t.Fatalf("items %v", job.Items)
	}
	if n := len(db.applied); n != 2 || len(db.applied[1]) != 3 {
		t.Fatalf("applied %+v", db.applied)
	}
}

func TestCarryIdemRetriedNeedsForce(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryIdemFixture)
	ctx := t.Context()
	_, err := c.BringBack(ctx, carryTestSet, []string{"retried"}, nil, false, false, "u1")
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) || strings.Join(refusal.Items, ",") != "retried" {
		t.Fatalf("without force: %v", err)
	}
	job, err := c.BringBack(ctx, carryTestSet, []string{"retried"}, nil, false, true, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Join(job.Items, ",") != "retried,i3" {
		t.Fatalf("items %v", job.Items)
	}
	// The newer answer the replay record replaces is checked again inside the write.
	if was, ok := db.forced[0]["i3"]; !ok || !was.found || was.row[4] != `{"entry":{"id":"l99"}}` {
		t.Fatalf("forced %+v", db.forced[0])
	}
}

func TestCarryIdemBringBackAll(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, carryIdemFixture)
	ctx := t.Context()
	job, err := c.BringBack(ctx, carryTestSet, nil, nil, true, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"post", "i1", "bulk-a", "bulk-b", "i2", "old"} {
		if !slices.Contains(job.Items, k) {
			t.Fatalf("%s missing from %v", k, job.Items)
		}
	}
	// The retried write and its replay record wait for force; an operation Togavsu
	// doesn't know waits too.
	for _, k := range []string{"retried", "i3", "future"} {
		if slices.Contains(job.Items, k) {
			t.Fatalf("%s in %v", k, job.Items)
		}
	}
}

// A replay record that can't come holds its write back with it.
func TestCarryIdemWaitingHoldsWrite(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		carryIdemFixture(set, db)
		delete(db.schema, carryIdemTable)
	})
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if r := carryStatuses(d)["post"]; r.Status != CarryWaiting || !strings.HasPrefix(r.Reason, carryIdemHeld) {
		t.Fatalf("post %+v", r)
	}
}

func TestCarryIdemCoversByColumn(t *testing.T) {
	match := func(key, id, group, action string) CarryItem {
		return CarryItem{Key: key, Table: "core.trust_matches", RecordID: id, Op: CarryAdded, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "group_id", "action"}, Saved: []string{id, group, action}}
	}
	evals := []carryEval{
		{item: match("m-a", "r1", "g1", "match")},
		{item: match("m-b", "r2", "g1", "match")},
		{item: match("m-u", "r3", "g1", "unmatch")},
		{item: carryIdemItem("im", "trust.match", `{"id":"g1"}`)},
		{item: carryIdemItem("iu", "trust.unmatch/g1", `{"id":"g1"}`)},
	}
	covers, unknown := carryIdemCovers(evals)
	if len(unknown) != 0 {
		t.Fatalf("unknown %d", len(unknown))
	}
	if got := carryIdemRecords(covers[&evals[3]]); strings.Join(got, ",") != "r1,r2" {
		t.Fatalf("match covers %v", got)
	}
	if got := carryIdemRecords(covers[&evals[4]]); strings.Join(got, ",") != "r3" {
		t.Fatalf("unmatch covers %v", got)
	}
}
