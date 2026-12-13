//go:build integration

package supervisor

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// carryReplaySchema is the part of the core's schema these tests need: calendar events,
// billing documents, and the calendar's and the core's replay tables as migrations 0500
// and 1256 create them.
const carryReplaySchema = `DROP SCHEMA IF EXISTS core CASCADE;
CREATE SCHEMA core;
CREATE TABLE core.calendar_events (id text PRIMARY KEY, title text NOT NULL, matter_id text);
CREATE TABLE core.billing_records (kind text NOT NULL, id text NOT NULL, body text NOT NULL, PRIMARY KEY (kind, id));
CREATE TABLE core.calendar_idempotency (
  idem_key TEXT PRIMARY KEY,
  request_hash TEXT NOT NULL,
  status INTEGER NOT NULL,
  body TEXT NOT NULL
);
CREATE TABLE core.core_idempotency (
  actor TEXT NOT NULL,
  operation TEXT NOT NULL,
  idem_key TEXT NOT NULL,
  request_hash TEXT NOT NULL,
  status INTEGER NOT NULL,
  response TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  PRIMARY KEY (actor, operation, idem_key)
);
INSERT INTO core.calendar_events VALUES ('e0', 'Intake call', NULL);`

// carryReplayRestore builds the schema, takes the backup, lets staff save work (after),
// takes the safety backup, restores the backup and collects the carry-over set. staff
// holds the COPY rows of the replay tables as staff left them, by table.
func carryReplayRestore(t *testing.T, after string, before ...string) (carry *Carryover, c PsqlCarry, exec func(string), id string, staff map[string][]string) {
	t.Helper()
	c, exec = carryTestDB(t)
	ctx := context.Background()
	admin, err := withDatabase(c.URL, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	exec(carryReplaySchema)
	for _, sql := range before {
		exec(sql)
	}
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS core CASCADE;") })
	store := &Store{Dir: t.TempDir(), Passphrase: "synthetic-passphrase", Dump: DumpCommand(os.Getenv("TOGAVSU_PG_DUMP"), c.URL)}
	backup, err := store.Create(ctx, reasonPreUpdate)
	if err != nil {
		t.Fatal(err)
	}
	exec(after)
	staff = map[string][]string{}
	for _, table := range []string{"core.calendar_idempotency", "core.core_idempotency"} {
		staff[table] = carrySortRows(carryDumpRows(t, c.URL, table))
	}
	safety, err := store.Create(ctx, reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	err = store.Restore(ctx, backup.ID, "", func(ctx context.Context, p RestorePayload) error {
		return RestoreIntoCleanDatabase(ctx, os.Getenv("TOGAVSU_PSQL"), admin, c.URL, p.Dump, p.Manifest.RecordCounts)
	})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	carry = &Carryover{
		Store:   &CarryStore{Dir: CarryDir(store.Dir), Passphrase: func() (string, error) { return store.Passphrase, nil }},
		Backups: store, DB: c, Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}}, Gate: &Gate{},
	}
	set, err := carry.Collect(ctx, RestoreRecord{ID: "restore-20261211T020000Z-00000000000000b1", BackupID: backup.ID}, safety.ID)
	if err != nil {
		t.Fatal(err)
	}
	return carry, c, exec, set.ID, staff
}

// carryReplayListed is the detail's items by record id, and fails when a replay record
// is listed.
func carryReplayListed(t *testing.T, carry *Carryover, id string) map[string]CarryItemView {
	t.Helper()
	d, err := carry.Detail(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]CarryItemView{}
	for _, it := range d.Items {
		if strings.HasSuffix(it.Table, "_idempotency") || it.Kind == "idempotency" {
			t.Fatalf("replay record listed: %+v", it)
		}
		out[it.RecordID] = it
	}
	return out
}

func carryReplayBring(t *testing.T, carry *Carryover, id string, keys []string, force bool) CarryJob {
	t.Helper()
	ctx := context.Background()
	job, err := carry.BringBack(ctx, id, keys, nil, false, force, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := carry.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if job, err = carry.Job(id, job.ID); err != nil || job.Status != "completed" {
		t.Fatalf("job %+v %v", job, err)
	}
	return job
}

func carrySQLText(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// carryCalendarRequest runs a calendar create the way calendar.Handler.idempotent does,
// against the test database: a stored answer for the key replays it and writes nothing
// (a different request hash is a conflict); otherwise it inserts the event and stores
// the answer. It reports whether the request was replayed.
func carryCalendarRequest(t *testing.T, c PsqlCarry, exec func(string), scope, hash, newID string) bool {
	t.Helper()
	stored := carryQuery(t, c, "SELECT request_hash FROM core.calendar_idempotency WHERE idem_key = "+carrySQLText(scope))
	if len(stored) == 1 {
		if stored[0] != hash {
			t.Fatalf("Idempotency-Key %s used with a different request", scope)
		}
		return true
	}
	exec(`INSERT INTO core.calendar_events VALUES (` + carrySQLText(newID) + `, 'Hearing', 'm1');
INSERT INTO core.calendar_idempotency VALUES (` + carrySQLText(scope) + `, ` + carrySQLText(hash) + `, 201, ` +
		carrySQLText(`{"id":"`+newID+`","matter_id":"m1"}`+"\n") + `);`)
	return false
}

const carryCalScope = "u1|tok1||POST /v1/calendar/events|key-1"

// A calendar event saved after the backup comes back with its replay record, so the
// client's retry with its original Idempotency-Key replays the answer and makes no
// second event.
func TestCarryReplayCalendarEventNoSecondCopy(t *testing.T) {
	carry, c, exec, id, staff := carryReplayRestore(t, `INSERT INTO core.calendar_events VALUES ('e1', 'Hearing', 'm1');
INSERT INTO core.calendar_idempotency VALUES (`+carrySQLText(carryCalScope)+`, 'hash-1', 201, E'{"id":"e1","matter_id":"m1"}\n');`)
	saved := staff["core.calendar_idempotency"]
	if len(saved) != 1 {
		t.Fatalf("staff left %q", saved)
	}
	if got := carryDumpRows(t, c.URL, "core.calendar_idempotency"); len(got) != 0 {
		t.Fatalf("the restore kept %q", got)
	}
	listed := carryReplayListed(t, carry, id)
	if len(listed) != 1 || listed["e1"].Status != CarryPending {
		t.Fatalf("listed %+v", listed)
	}
	job := carryReplayBring(t, carry, id, []string{listed["e1"].Key}, false)
	if len(job.Items) != 2 || job.Applied != 2 {
		t.Fatalf("job %+v: the event did not come back with its replay record", job)
	}
	if got := carrySortRows(carryDumpRows(t, c.URL, "core.calendar_idempotency")); !slices.Equal(got, saved) {
		t.Fatalf("replay record %q, saved %q", got, saved)
	}
	if !carryCalendarRequest(t, c, exec, carryCalScope, "hash-1", "e1-again") {
		t.Fatal("the retry ran the request again")
	}
	if got := carryQuery(t, c, "SELECT string_agg(id, ',' ORDER BY id) FROM core.calendar_events"); len(got) != 1 || got[0] != "e0,e1" {
		t.Fatalf("events %q", got)
	}
}

// A LawPay payment saved after the backup comes back with the core's replay record of
// the charge, byte for byte, so a retry of the same key finds the stored answer and
// never reaches the code that would charge the card.
func TestCarryReplayLawPayChargeNotRepeated(t *testing.T) {
	response := `{"content_type":"application/json","data":"{\"ok\":true,\"payment_id\":\"p1\",\"lawpay_transaction_id\":\"tx1\",\"amount_cents\":500,\"status\":\"approved\"}\n"}`
	carry, c, _, id, staff := carryReplayRestore(t, `INSERT INTO core.billing_records VALUES ('payment', 'p1', '{"id":"p1","amount_cents":500,"lawpay_transaction_id":"tx1"}');
INSERT INTO core.core_idempotency VALUES ('u1', 'chargePortalPay', 'key-2', 'hash-2', 200, $j$`+response+`$j$, 1765418400000000);`)
	saved := staff["core.core_idempotency"]
	if len(saved) != 1 {
		t.Fatalf("staff left %q", saved)
	}
	listed := carryReplayListed(t, carry, id)
	if len(listed) != 1 || listed["p1"].Status != CarryPending || listed["p1"].Kind != "payment" {
		t.Fatalf("listed %+v", listed)
	}
	job := carryReplayBring(t, carry, id, []string{listed["p1"].Key}, false)
	if len(job.Items) != 2 {
		t.Fatalf("job %+v: the payment did not come back with its replay record", job)
	}
	if got := carrySortRows(carryDumpRows(t, c.URL, "core.core_idempotency")); !slices.Equal(got, saved) {
		t.Fatalf("replay record %q, saved %q", got, saved)
	}
	// The core's idemStored and idempotentTx read the stored answer by caller,
	// operation and key before idempotentCharge calls LawPay; a stored answer for the
	// same request hash is replayed.
	charges := 0
	stored := carryQuery(t, c, "SELECT request_hash || '|' || status || '|' || response FROM core.core_idempotency WHERE actor = 'u1' AND operation = 'chargePortalPay' AND idem_key = 'key-2'")
	switch {
	case len(stored) == 1 && strings.HasPrefix(stored[0], "hash-2|200|"):
		if strings.TrimPrefix(stored[0], "hash-2|200|") != response {
			t.Fatalf("stored answer %q", stored[0])
		}
	default:
		charges++
	}
	if charges != 0 {
		t.Fatal("the retry would charge the card again")
	}
	if got := carryQuery(t, c, "SELECT count(*) FROM core.billing_records WHERE kind = 'payment'"); got[0] != "1" {
		t.Fatalf("payments %q", got)
	}
}

// A client that sends the request again after the restore makes its record again and
// stores a new answer under the same key. The saved event is then in conflict, with a
// reason that says so; force brings it back, and the live replay record keeps the newer
// answer.
func TestCarryReplayRerunIsConflict(t *testing.T) {
	carry, c, exec, id, _ := carryReplayRestore(t, `INSERT INTO core.calendar_events VALUES ('e1', 'Hearing', 'm1');
INSERT INTO core.calendar_idempotency VALUES (`+carrySQLText(carryCalScope)+`, 'hash-1', 201, E'{"id":"e1","matter_id":"m1"}\n');`)
	// The core is running again and the client retries before the admin acts.
	if carryCalendarRequest(t, c, exec, carryCalScope, "hash-1", "e2") {
		t.Fatal("the restored database replayed a request it never saw")
	}
	live := carryDumpRows(t, c.URL, "core.calendar_idempotency")
	listed := carryReplayListed(t, carry, id)
	e1 := listed["e1"]
	if e1.Status != CarryConflict || e1.Reason != carryReplayRerun {
		t.Fatalf("e1 %+v", e1)
	}
	_, err := carry.BringBack(context.Background(), id, []string{e1.Key}, nil, false, false, "u1")
	var refusal *CarryRefusal
	if !errors.As(err, &refusal) {
		t.Fatalf("without force: %v", err)
	}
	job := carryReplayBring(t, carry, id, []string{e1.Key}, true)
	if len(job.Items) != 1 || job.Applied != 1 {
		t.Fatalf("job %+v", job)
	}
	if got := carryDumpRows(t, c.URL, "core.calendar_idempotency"); !slices.Equal(carrySortRows(got), carrySortRows(live)) {
		t.Fatalf("live replay record replaced: %q, was %q", got, live)
	}
	if got := carryQuery(t, c, "SELECT string_agg(id, ',' ORDER BY id) FROM core.calendar_events"); len(got) != 1 || got[0] != "e0,e1,e2" {
		t.Fatalf("events %q", got)
	}
}

// An unkeyed flat-fee withdrawal changes several core tables and an existing
// invoice. A real backup/restore must not permit restoring only the debit.
func TestCarryReplayUnkeyedFlatFeeBundle(t *testing.T) {
	before := `CREATE TABLE core.trust_ledger (id text PRIMARY KEY, matter_id text NOT NULL, cents bigint NOT NULL);
CREATE TABLE core.trust_ledger_details (id text PRIMARY KEY, ledger_id text NOT NULL REFERENCES core.trust_ledger(id));
CREATE TABLE core.trust_flat_fee_applications (id text PRIMARY KEY, trust_entry_id text NOT NULL REFERENCES core.trust_ledger(id), matter_id text NOT NULL, amount_cents bigint NOT NULL);
INSERT INTO core.billing_records VALUES ('invoice', 'fee-invoice', '{"ID":"fee-invoice","MatterID":"m1","AmountPaidCents":0}');`
	after := `INSERT INTO core.trust_ledger VALUES ('fee-ledger', 'm1', -500);
INSERT INTO core.trust_ledger_details VALUES ('fee-detail', 'fee-ledger');
INSERT INTO core.trust_flat_fee_applications VALUES ('fee-app', 'fee-ledger', 'm1', 500);
INSERT INTO core.billing_records VALUES ('payment', 'fee-payment', '{"ID":"fee-payment","MatterID":"m1","InvoiceID":"fee-invoice","TrustEntryID":"fee-ledger","matter_fee":true}');
UPDATE core.billing_records SET body='{"ID":"fee-invoice","MatterID":"m1","AmountPaidCents":500}' WHERE id='fee-invoice';`
	carry, c, _, id, _ := carryReplayRestore(t, after, before)
	listed := carryReplayListed(t, carry, id)
	ids := []string{"fee-ledger", "fee-detail", "fee-app", "fee-payment", "fee-invoice"}
	keys := make([]string, 0, len(ids))
	for _, record := range ids {
		it, ok := listed[record]
		if !ok {
			t.Fatalf("missing %s from %+v", record, listed)
		}
		keys = append(keys, it.Key)
	}
	if _, err := carry.BringBack(t.Context(), id, keys[:1], nil, false, false, "u1"); err == nil {
		t.Fatal("standalone debit restored")
	}
	if got := carryQuery(t, c, "SELECT count(*) FROM core.trust_ledger"); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("partial debit written: %v", got)
	}
	job := carryReplayBring(t, carry, id, keys, false)
	if job.Applied != len(keys) {
		t.Fatalf("incomplete bundle: %+v", job)
	}
	for _, table := range []string{"trust_ledger", "trust_ledger_details", "trust_flat_fee_applications"} {
		if got := carryQuery(t, c, "SELECT count(*) FROM core."+table); !slices.Equal(got, []string{"1"}) {
			t.Fatalf("%s: %v", table, got)
		}
	}
	if got := carryQuery(t, c, "SELECT body::jsonb->>'AmountPaidCents' FROM core.billing_records WHERE id='fee-invoice'"); !slices.Equal(got, []string{"500"}) {
		t.Fatalf("invoice total: %v", got)
	}
	if got := carryQuery(t, c, "SELECT body::jsonb->>'TrustEntryID' FROM core.billing_records WHERE id='fee-payment'"); !slices.Equal(got, []string{"fee-ledger"}) {
		t.Fatalf("payment link: %v", got)
	}
}
