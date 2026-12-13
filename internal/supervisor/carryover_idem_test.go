package supervisor

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var carryIdemCols = []string{"actor_id", "operation", "idem_key", "request_hash", "response", "created_at"}

func carryIdemLedger(key, id string) CarryItem {
	return CarryItem{Key: key, Table: "core.trust_ledger", RecordID: id, MatterID: "m1", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "amount"}, Saved: []string{id, "5"}}
}

func TestCarryUnkeyedTrustEntryNeedsDetails(t *testing.T) {
	detailCols := []string{"id", "ledger_id", "check_number", "effective_on"}
	c, db, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items,
			carryIdemLedger("unkeyed", "l13"),
			carryIdemLedger("older-entry", "l12"),
			CarryItem{Key: "detail", Table: "core.trust_ledger_details", RecordID: "l13", MatterID: "m1", Op: CarryAdded,
				KeyColumns: []string{"id"}, SavedColumns: detailCols, Saved: []string{"l13", "l13", "41", "2026-12-09"}},
		)
		db.schema["core.trust_ledger_details"] = CarryLiveTable{Columns: detailCols, Key: []string{"id"}, AppendOnly: true}
	})
	for key, want := range map[string]string{"unkeyed": "detail", "detail": "unkeyed"} {
		_, err := c.BringBack(t.Context(), carryTestSet, []string{key}, nil, false, false, "u1")
		if got := carryRefused(t, err); !slices.Equal(got, []string{want}) {
			t.Fatalf("%s needs %s, got %v", key, want, got)
		}
	}
	job := carryJobOf(t, c, []string{"unkeyed", "detail", "older-entry"}, nil, false, false)
	if job.Status != "completed" || !slices.Equal(carryAppliedKeys(db), []string{"detail", "older-entry", "unkeyed"}) {
		t.Fatalf("job %+v, written %v", job, carryAppliedKeys(db))
	}
	if got := db.rows["detail"]; !slices.Equal(got, []string{"l13", "l13", "41", "2026-12-09"}) {
		t.Fatalf("saved details changed: %v", got)
	}
}

// Billing posts the fee without a trust idempotency key. Selecting any one
// part of the saved application must not allow the debit to be restored alone.
func TestCarryUnkeyedFlatFeeBundle(t *testing.T) {
	const ledger = "fee-ledger"
	cols := []string{"id", "trust_entry_id", "matter_id", "amount_cents"}
	fixture := func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items,
			carryIdemLedger("fee-ledger", ledger),
			CarryItem{Key: "fee-application", Table: "core.trust_flat_fee_applications", RecordID: "fa1", MatterID: "m1",
				Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"fa1", ledger, "m1", "5"}},
			carryDoc("core.billing_records", "payment", "fp1", `{"TrustEntryID":"fee-ledger","InvoiceID":"fi1","matter_fee":true}`),
			carryDoc("core.billing_records", "invoice", "fi1", `{"AmountPaidCents":5}`),
			carryDoc("core.billing_records", "payment", "fp2", `{"InvoiceID":"fi1","AmountCents":1}`),
			carryIdemLedger("unrelated-ledger", "other"),
		)
		db.schema["core.trust_flat_fee_applications"] = CarryLiveTable{Columns: cols, Key: []string{"id"}, AppendOnly: true}
		db.schema["core.billing_records"] = CarryLiveTable{Columns: carryDocCols, Key: []string{"kind", "id"}}
	}
	bundle := []string{"fee-application", "fee-ledger", "invoice-fi1", "payment-fp1", "payment-fp2"}
	t.Run("named", func(t *testing.T) {
		c, db, _, _ := testCarryoverWith(t, fixture)
		for _, key := range bundle {
			_, err := c.BringBack(t.Context(), carryTestSet, []string{key}, nil, false, false, "u1")
			want := slices.DeleteFunc(slices.Clone(bundle), func(k string) bool { return k == key })
			if got := carryRefused(t, err); !slices.Equal(got, want) {
				t.Fatalf("%s needs %v, got %v", key, want, got)
			}
		}
		job := carryJobOf(t, c, bundle, nil, false, false)
		if job.Status != "completed" || !slices.Equal(carryAppliedKeys(db), bundle) {
			t.Fatalf("job %+v, written %v", job, carryAppliedKeys(db))
		}
	})
	for _, key := range bundle {
		t.Run("all_skip_"+key, func(t *testing.T) {
			c, db, _, _ := testCarryoverWith(t, fixture)
			job := carryJobOf(t, c, nil, []string{key}, true, false)
			if job.Status != "completed" {
				t.Fatalf("job %+v", job)
			}
			got := carryAppliedKeys(db)
			for _, item := range bundle {
				if slices.Contains(got, item) {
					t.Fatalf("partial bundle restored after skipping %s: %v", key, got)
				}
			}
			if !slices.Contains(got, "unrelated-ledger") {
				t.Fatalf("unrelated debit not restored: %v", got)
			}
		})
	}
}

func TestCarryUnkeyedOperatingPaymentBundle(t *testing.T) {
	const table = "core.billing_records"
	fixture := func(set *CarrySet, db *fakeCarryDB) {
		invoice := carryDoc(table, "invoice", "i1", `{"amount_paid_cents":8}`)
		invoice.Op = CarryChanged
		invoice.RestoredColumns, invoice.Restored = carryDocCols, []string{"invoice", "i1", `{"amount_paid_cents":0}`}
		db.schema[table] = CarryLiveTable{Columns: carryDocCols, Key: []string{"kind", "id"}}
		db.rows[invoice.Key] = invoice.Restored
		set.Items = append(set.Items, invoice,
			carryDoc(table, "payment", "p1", `{"invoice_id":"i1","amount_cents":5,"account":"operating"}`),
			carryDoc(table, "payment", "p2", `{"InvoiceID":"i1","AmountCents":3,"Account":"operating"}`),
			carryDoc(table, "payment", "other", `{"invoice_id":"i2","amount_cents":2,"account":"operating"}`),
		)
	}
	bundle := []string{"invoice-i1", "payment-p1", "payment-p2"}
	t.Run("selective", func(t *testing.T) {
		c, db, _, _ := testCarryoverWith(t, fixture)
		for _, key := range bundle {
			_, err := c.BringBack(t.Context(), carryTestSet, []string{key}, nil, false, false, "u1")
			want := slices.DeleteFunc(slices.Clone(bundle), func(k string) bool { return k == key })
			if got := carryRefused(t, err); !slices.Equal(got, want) {
				t.Fatalf("%s needs %v, got %v", key, want, got)
			}
		}
		job := carryJobOf(t, c, bundle, nil, false, false)
		if job.Status != "completed" || !slices.Equal(carryAppliedKeys(db), bundle) {
			t.Fatalf("job %+v, written %v", job, carryAppliedKeys(db))
		}
	})
	for _, key := range bundle {
		t.Run("all_skip_"+key, func(t *testing.T) {
			c, db, _, _ := testCarryoverWith(t, fixture)
			job := carryJobOf(t, c, nil, []string{key}, true, false)
			got := carryAppliedKeys(db)
			if job.Status != "completed" || !slices.Contains(got, "payment-other") {
				t.Fatalf("job %+v, written %v", job, got)
			}
			for _, item := range bundle {
				if slices.Contains(got, item) {
					t.Fatalf("partial bundle restored after skipping %s: %v", key, got)
				}
			}
		})
	}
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
	if r := st["retried"]; r.Status != CarryRefused || r.Reason != carryIdemRetried {
		t.Fatalf("retried %+v", r)
	}
	rows := carryEvalsByKey(t, c)
	if h := rows["i1"]; !h.item.Mirror || h.status != CarryPending {
		t.Fatalf("i1 %+v", h)
	}
	if rows["i3"].status != CarryRefused || rows["future"].status != CarryWaiting {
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

// A write whose key a client used again after the restore is refused, with force too.
func TestCarryIdemRetriedRefusedWithForce(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryIdemFixture)
	ctx := t.Context()
	for _, force := range []bool{false, true} {
		_, err := c.BringBack(ctx, carryTestSet, []string{"retried"}, nil, false, force, "u1")
		var refusal *CarryRefusal
		if !errors.As(err, &refusal) || strings.Join(refusal.Items, ",") != "retried" {
			t.Fatalf("force %v: %v", force, err)
		}
	}
	if len(db.applied) != 0 {
		t.Fatalf("applied %+v", db.applied)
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
	// The retried write and its replay record are refused; an operation Togavsu doesn't
	// know waits.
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

// carryIdemWithdrawalFixture adds a withdrawal a client sent again after the restore with
// the same Idempotency-Key: the saved work holds the first posting (entry l13 for -100
// and its details row) and its replay record i4; the live database holds the replay
// record of the retry, which answers with the newer entry l98, already in the balance.
// old-reused is a replay record whose entry was there before the backup, its key used
// again after the restore too.
func carryIdemWithdrawalFixture(set *CarrySet, db *fakeCarryDB) {
	withdrawal := carryIdemLedger("withdrawal", "l13")
	withdrawal.Saved = []string{"l13", "-100"}
	set.Items = append(set.Items,
		withdrawal,
		CarryItem{Key: "withdrawal-detail", Table: "core.trust_ledger_details", RecordID: "d13", MatterID: "m1", Op: CarryAdded,
			KeyColumns: []string{"id"}, SavedColumns: []string{"id", "ledger_id"}, Saved: []string{"d13", "l13"}},
		carryIdemItem("i4", "trust.post", `{"entry":{"id":"l13"}}`),
		carryIdemItem("old-reused", "trust.post", `{"entry":{"id":"l-before-2"}}`),
	)
	db.schema["core.trust_ledger_details"] = CarryLiveTable{Columns: []string{"id", "ledger_id"}, Key: []string{"id"}, AppendOnly: true}
	db.rows["i4"] = []string{"u1", "trust.post", "i4", "hash", `{"entry":{"id":"l98"}}`, "2"}
	db.rows["old-reused"] = []string{"u1", "trust.post", "old-reused", "hash", `{"entry":{"id":"l97"}}`, "2"}
}

// carryIdemBalance is the trust balance the live ledger holds: the retry's entry l98
// (-100), and every ledger row a job wrote.
func carryIdemBalance(t *testing.T, set CarrySet, db *fakeCarryDB) int {
	t.Helper()
	total := -100
	for _, it := range set.Items {
		row, ok := db.rows[it.Key]
		if it.Table != "core.trust_ledger" || !ok {
			continue
		}
		n, err := strconv.Atoi(carryRowVal(it.SavedColumns, row)("amount"))
		if err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}

func TestCarryIdemWithdrawalRetriedAfterRestore(t *testing.T) {
	var set CarrySet
	c, db, _, _ := testCarryoverWith(t, func(s *CarrySet, db *fakeCarryDB) {
		carryIdemFixture(s, db)
		carryIdemWithdrawalFixture(s, db)
		set = *s
	})
	ctx := t.Context()
	d, err := c.Detail(ctx, carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	// The list shows the withdrawal and every ledger row tied to it refused.
	st := carryStatuses(d)
	for _, k := range []string{"withdrawal", "withdrawal-detail"} {
		if r := st[k]; r.Status != CarryRefused || r.Reason != carryIdemRetried {
			t.Fatalf("%s %+v", k, r)
		}
	}
	rows := carryEvalsByKey(t, c)
	for _, k := range []string{"i4", "old-reused"} {
		if h := rows[k]; h.status != CarryRefused {
			t.Fatalf("%s %+v", k, h)
		}
	}
	// An unrelated replay key still carries.
	if st["post"].Status != CarryPending || rows["i1"].status != CarryPending {
		t.Fatalf("post %+v i1 %+v", st["post"], rows["i1"])
	}
	before := carryIdemBalance(t, set, db)
	// Force can't bring the withdrawal back, named alone or with its details row.
	for _, keys := range [][]string{{"withdrawal"}, {"withdrawal", "withdrawal-detail"}} {
		_, err := c.BringBack(ctx, carryTestSet, keys, nil, false, true, "u1")
		var refusal *CarryRefusal
		if !errors.As(err, &refusal) || strings.Join(refusal.Items, ",") != strings.Join(keys, ",") {
			t.Fatalf("force %v: %v", keys, err)
		}
	}
	// Bring back all, with force, leaves both postings' rows and replay records out.
	job, err := c.BringBack(ctx, carryTestSet, nil, nil, true, true, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"withdrawal", "withdrawal-detail", "i4", "old-reused", "retried", "i3"} {
		if slices.Contains(job.Items, k) {
			t.Fatalf("%s in %v", k, job.Items)
		}
	}
	for _, k := range []string{"post", "i1"} {
		if !slices.Contains(job.Items, k) {
			t.Fatalf("%s missing from %v", k, job.Items)
		}
	}
	for k, want := range map[string]string{"i4": `{"entry":{"id":"l98"}}`, "old-reused": `{"entry":{"id":"l97"}}`} {
		if got := db.rows[k][4]; got != want {
			t.Fatalf("%s live answer replaced: %s", k, got)
		}
	}
	if _, ok := db.rows["withdrawal"]; ok {
		t.Fatal("the first withdrawal was posted again")
	}
	// The only change to the balance is the unrelated writes that came back (post and
	// the bulk post, 5 each); the withdrawal is in it once.
	if after := carryIdemBalance(t, set, db); after != before+15 {
		t.Fatalf("balance %d, was %d", after, before)
	}
}

// With only the retried withdrawal in the set, a forced bring-back of everything leaves
// the balance as it was.
func TestCarryIdemWithdrawalBalanceUnchanged(t *testing.T) {
	var set CarrySet
	c, db, _, _ := testCarryoverWith(t, func(s *CarrySet, db *fakeCarryDB) {
		db.schema[carryIdemTable] = CarryLiveTable{Columns: carryIdemCols, Key: []string{"actor_id", "operation", "idem_key"}}
		carryIdemWithdrawalFixture(s, db)
		set = *s
	})
	before := carryIdemBalance(t, set, db)
	got := carryJobOf(t, c, nil, nil, true, true)
	if got.Status != "completed" {
		t.Fatalf("%+v", got)
	}
	for _, batch := range db.applied {
		for _, it := range batch {
			if it.Table == "core.trust_ledger" || it.Table == "core.trust_ledger_details" || it.Table == carryIdemTable {
				t.Fatalf("wrote %s %s", it.Table, it.Key)
			}
		}
	}
	if after := carryIdemBalance(t, set, db); after != before {
		t.Fatalf("balance %d, was %d", after, before)
	}
}

// A replay record whose key a client uses in the moment before the write fails the job
// inside the write, and nothing is written.
func TestCarryIdemKeyUsedBeforeWrite(t *testing.T) {
	c, db, _, _ := testCarryoverWith(t, carryIdemFixture)
	db.onRows = func(f *fakeCarryDB, n int) {
		if n == 2 {
			f.rows["i1"] = []string{"u1", "trust.post", "i1", "hash", `{"entry":{"id":"l96"}}`, "2"}
		}
	}
	got := carryJobOf(t, c, []string{"post"}, nil, false, false)
	if got.Status != "failed" || got.Applied != 0 || len(db.applied) != 0 {
		t.Fatalf("%+v applied %+v", got, db.applied)
	}
	d, err := c.Detail(t.Context(), carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	if r := carryStatuses(d)["post"]; r.Status != CarryRefused || r.Reason != carryIdemRetried {
		t.Fatalf("post %+v", r)
	}
}

// A replay record handed to the write as forced is refused there, before anything runs.
func TestCarryIdemForcedRefusedInWrite(t *testing.T) {
	it := carryIdemItem("i9", "trust.post", `{"entry":{"id":"l9"}}`)
	forced := map[string]carryLive{"i9": {row: []string{"u1", "trust.post", "i9", "hash", `{"entry":{"id":"l99"}}`, "2"}, found: true}}
	rels := map[string]carryRel{carryIdemTable: {Schema: "core", Name: "trust_idempotency", Kind: "r",
		Columns: []carryCol{{Name: "actor_id"}, {Name: "operation"}, {Name: "idem_key"}, {Name: "request_hash"}, {Name: "response"}, {Name: "created_at"}},
		Key:     []string{"actor_id", "operation", "idem_key"}}}
	if _, err := buildCarryApply(rels, []CarryItem{it}, forced, ""); !errors.Is(err, ErrBadRequest) || !strings.Contains(err.Error(), carryIdemForcedMsg) {
		t.Fatalf("apply: %v", err)
	}
	if _, err := buildCarryApply(rels, []CarryItem{it}, nil, ""); err != nil {
		t.Fatalf("not forced: %v", err)
	}
	c, _, _, _ := testCarryoverWith(t, carryIdemFixture)
	if err := c.recheck(t.Context(), []CarryItem{it}, forced); !errors.Is(err, ErrBadRequest) {
		t.Fatalf("recheck: %v", err)
	}
}

// carryEvalsByKey evaluates the test set and returns every item and history or mirror
// row with its status, by key.
func carryEvalsByKey(t *testing.T, c *Carryover) map[string]carryEval {
	t.Helper()
	set, st, err := c.Store.Load(carryTestSet)
	if err != nil {
		t.Fatal(err)
	}
	evals, err := c.evaluate(t.Context(), set, st)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]carryEval{}
	for _, e := range evals {
		out[e.item.Key] = e
	}
	return out
}

func TestCarryIdemSkipRequiredTrustReplay(t *testing.T) {
	t.Run("named", func(t *testing.T) {
		c, db, _, _ := testCarryoverWith(t, carryIdemFixture)
		_, err := c.BringBack(t.Context(), carryTestSet, []string{"post"}, []string{"i1"}, false, false, "u1")
		if got := carryRefused(t, err); !slices.Contains(got, "i1") {
			t.Fatalf("missing replay not refused: %v", got)
		}
		if len(db.applied) != 0 {
			t.Fatalf("partial write: %+v", db.applied)
		}
	})
	t.Run("all", func(t *testing.T) {
		c, db, _, _ := testCarryoverWith(t, carryIdemFixture)
		job := carryJobOf(t, c, nil, []string{"i2"}, true, false)
		if job.Status != "completed" {
			t.Fatalf("job %+v", job)
		}
		got := carryAppliedKeys(db)
		for _, key := range []string{"bulk-a", "bulk-b", "i2"} {
			if slices.Contains(got, key) {
				t.Fatalf("partial replay bundle: %v", got)
			}
		}
		if !slices.Contains(got, "post") || !slices.Contains(got, "i1") {
			t.Fatalf("independent write not restored: %v", got)
		}
	})
}

func TestCarryTrustPageFlatFeeBundle(t *testing.T) {
	cols := []string{"id", "trust_entry_id", "matter_id", "amount_cents"}
	fixture := func(set *CarrySet, db *fakeCarryDB) {
		set.Items = append(set.Items,
			carryIdemLedger("fee-ledger", "fee-ledger"),
			CarryItem{Key: "fee-application", Table: "core.trust_flat_fee_applications", RecordID: "fa1", MatterID: "m1", Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"fa1", "fee-ledger", "m1", "5"}},
			carryDoc("core.billing_records", "payment", "fp1", `{"MatterID":"m1","TrustEntryID":"","InvoiceID":"fi1","matter_fee":true,"trust_synced":true}`),
			carryDoc("core.billing_records", "invoice", "fi1", `{"MatterID":"m1","AmountPaidCents":5}`),
			carryIdemLedger("unrelated-ledger", "other"),
		)
		db.schema["core.trust_flat_fee_applications"] = CarryLiveTable{Columns: cols, Key: []string{"id"}, AppendOnly: true}
		db.schema["core.billing_records"] = CarryLiveTable{Columns: carryDocCols, Key: []string{"kind", "id"}}
	}
	bundle := []string{"fee-application", "fee-ledger", "invoice-fi1", "payment-fp1"}
	for _, key := range bundle {
		t.Run(key, func(t *testing.T) {
			c, db, _, _ := testCarryoverWith(t, fixture)
			_, err := c.BringBack(t.Context(), carryTestSet, []string{key}, nil, false, false, "u1")
			want := slices.DeleteFunc(slices.Clone(bundle), func(k string) bool { return k == key })
			if got := carryRefused(t, err); !slices.Equal(got, want) {
				t.Fatalf("needs %v, got %v", want, got)
			}
			job := carryJobOf(t, c, nil, []string{key}, true, false)
			if job.Status != "completed" || !slices.Contains(carryAppliedKeys(db), "unrelated-ledger") {
				t.Fatalf("job %+v", job)
			}
			for _, k := range bundle {
				if slices.Contains(carryAppliedKeys(db), k) {
					t.Fatalf("partial flat fee restored: %v", carryAppliedKeys(db))
				}
			}
		})
	}
}

func TestCarryUnkeyedHourlyTrustTransferBundle(t *testing.T) {
	c, _, _, _ := testCarryoverWith(t, func(set *CarrySet, db *fakeCarryDB) {
		invoice := carryDoc("core.billing_records", "invoice", "hourly", `{"AmountPaidCents":500,"BalanceDueCents":0}`)
		invoice.Op = CarryChanged
		invoice.RestoredColumns = invoice.SavedColumns
		invoice.Restored = []string{"invoice", "hourly", `{"AmountPaidCents":0,"BalanceDueCents":500}`}
		set.Items = append(set.Items, invoice,
			carryIdemLedger("hourly-debit", "hourly-debit"),
			carryDoc("core.billing_records", "payment", "hourly", `{"InvoiceID":"hourly","TrustEntryID":"hourly-debit","Destination":"operating","Method":"internal_transfer","AmountCents":500}`),
		)
		db.rows[invoice.Key] = invoice.Restored
		db.schema["core.billing_records"] = CarryLiveTable{Columns: carryDocCols, Key: []string{"kind", "id"}}
	})
	bundle := []string{"hourly-debit", "invoice-hourly", "payment-hourly"}
	for _, key := range bundle {
		_, err := c.BringBack(t.Context(), carryTestSet, []string{key}, nil, false, false, "u1")
		want := slices.DeleteFunc(slices.Clone(bundle), func(k string) bool { return k == key })
		if got := carryRefused(t, err); !slices.Equal(got, want) {
			t.Fatalf("%s needs %v, got %v", key, want, got)
		}
	}
	job := carryJobOf(t, c, nil, []string{"payment-hourly"}, true, false)
	for _, key := range bundle {
		if slices.Contains(job.Items, key) {
			t.Fatalf("partial hourly transfer in %v", job.Items)
		}
	}
	job = carryJobOf(t, c, bundle, nil, false, false)
	if job.Status != "completed" || job.Applied != len(bundle) {
		t.Fatalf("whole bundle was not restored: %+v", job)
	}
}
