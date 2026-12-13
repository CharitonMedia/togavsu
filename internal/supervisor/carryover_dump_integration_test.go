//go:build integration

package supervisor

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
)

// TestCarryRoundTrip runs carry-over on a real dump: the database as staff left it is
// dumped, rolled back by hand to an older state, diffed, and brought back. After the
// bring-back the live data matches the dump again, with every value type intact.
func TestCarryRoundTrip(t *testing.T) {
	c, exec := carryTestDB(t)
	ctx := context.Background()
	exec(`DROP SCHEMA IF EXISTS carry_test_trip CASCADE;
CREATE SCHEMA carry_test_trip;
CREATE FUNCTION carry_test_trip.f() RETURNS text LANGUAGE sql AS $$ SELECT 'COPY carry_test_trip.docs (id) FROM stdin;' $$;
CREATE TABLE carry_test_trip.docs (
  kind text NOT NULL, id text NOT NULL, body text NOT NULL,
  n numeric, f double precision, at timestamptz, b bytea, tags text[], j jsonb,
  total integer GENERATED ALWAYS AS (length(body)) STORED,
  PRIMARY KEY (kind, id));
CREATE TABLE carry_test_trip.log (id bigserial PRIMARY KEY, entity_id text, note text);
INSERT INTO carry_test_trip.docs (kind, id, body, n, f, at, b, tags, j) VALUES
  ('matter', 'm1', '{"name":"Smith"}', 1.50, 0.1, '2026-12-01 10:00:00+00', '\x00ff', '{a,"b c"}', '{"k":[1,2]}'),
  ('time', 't1', E'{"matter_id":"m1","note":"tab\\there\\nline\\\\ end"}', NULL, 1e300, NULL, NULL, NULL, NULL),
  ('time', 't2', '{"matter_id":"m1"}', -0.0001, 'NaN', '2026-12-02 01:02:03.456789-06', '\x', '{}', 'null');
INSERT INTO carry_test_trip.log (entity_id, note) VALUES ('t1', 'made'), ('t2', 'made');`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_trip CASCADE;") })

	var dump bytes.Buffer
	if err := DumpCommand(os.Getenv("TOGAVSU_PG_DUMP"), c.URL)(ctx, &dump); err != nil {
		t.Fatal(err)
	}
	keep := func(name string) bool { return strings.HasPrefix(name, "carry_test_trip.") }
	saved, err := ParseDump(bytes.NewReader(dump.Bytes()), keep)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved) != 2 || saved["carry_test_trip.docs"] == nil || len(saved["carry_test_trip.docs"].Rows) != 3 {
		t.Fatalf("parsed %v", saved)
	}
	names := []string{"carry_test_trip.docs", "carry_test_trip.log"}
	live, err := c.Read(ctx, names)
	if err != nil {
		t.Fatal(err)
	}
	if items := CarryDiff(saved, live); len(items) != 0 {
		t.Fatalf("unchanged database differs from its dump: %+v", items)
	}

	// What a restore to an older backup does: t2 and its log row were not there yet, t1
	// had an older body, and n1 was deleted after that backup.
	exec(`DELETE FROM carry_test_trip.docs WHERE id = 't2';
DELETE FROM carry_test_trip.log WHERE entity_id = 't2';
UPDATE carry_test_trip.docs SET body = '{"matter_id":"m1","note":"old"}' WHERE id = 't1';
INSERT INTO carry_test_trip.docs (kind, id, body) VALUES ('note', 'n1', '{"matter_id":"m1"}');`)
	live, err = c.Read(ctx, names)
	if err != nil {
		t.Fatal(err)
	}
	items := CarryDiff(saved, live)
	ops := map[string]string{}
	for _, it := range items {
		ops[it.Table+"/"+it.RecordID+"/"+it.Op] = it.MatterID
	}
	want := map[string]string{
		"carry_test_trip.docs/t2/added":   "m1",
		"carry_test_trip.docs/t1/changed": "m1",
		"carry_test_trip.docs/n1/deleted": "m1",
	}
	for k, m := range want {
		got, ok := ops[k]
		if !ok || got != m {
			t.Fatalf("items %v, want %s with matter %s", ops, k, m)
		}
	}
	if len(items) != 4 {
		t.Fatalf("items %v", ops)
	}
	if err := c.Apply(ctx, carryTestJobID(), items, nil); err != nil {
		t.Fatal(err)
	}
	live, err = c.Read(ctx, names)
	if err != nil {
		t.Fatal(err)
	}
	if items := CarryDiff(saved, live); len(items) != 0 {
		t.Fatalf("after bring-back the database still differs: %+v", items)
	}
	if got := carryQuery(t, c, "SELECT total FROM carry_test_trip.docs WHERE id = 't2'"); len(got) != 1 || got[0] != "18" {
		t.Fatalf("generated column %q", got)
	}
}

// TestCarryRestoreAndBringBack is the whole carry-over on a real database and real
// backups: staff work saved after a backup is collected when that backup is restored,
// listed by record with its matter, and brought back, history and all.
func TestCarryRestoreAndBringBack(t *testing.T) {
	c, exec := carryTestDB(t)
	ctx := context.Background()
	psql := os.Getenv("TOGAVSU_PSQL")
	admin, err := withDatabase(c.URL, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	exec(`DROP SCHEMA IF EXISTS core CASCADE;
CREATE SCHEMA core;
CREATE TABLE core.practice_records (kind text NOT NULL, id text NOT NULL, seq bigint NOT NULL, body text NOT NULL, PRIMARY KEY (kind, id));
CREATE TABLE core.audit_log (id bigint PRIMARY KEY, entity_id text, action text);
CREATE TABLE core.sessions (id text PRIMARY KEY);
INSERT INTO core.practice_records VALUES ('matter', 'm1', 1, '{"id":"m1","name":"Smith"}'), ('time', 't1', 2, '{"id":"t1","matter_id":"m1","hours":1}');`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS core CASCADE;") })
	store := &Store{Dir: t.TempDir(), Passphrase: "synthetic-passphrase", Dump: DumpCommand(os.Getenv("TOGAVSU_PG_DUMP"), c.URL)}
	backup, err := store.Create(ctx, reasonPreUpdate)
	if err != nil {
		t.Fatal(err)
	}
	// Staff keep working after the backup.
	exec(`INSERT INTO core.practice_records VALUES ('time', 't2', 3, '{"id":"t2","matter_id":"m1","hours":2}');
UPDATE core.practice_records SET body = '{"id":"t1","matter_id":"m1","hours":1.5}' WHERE id = 't1';
INSERT INTO core.audit_log VALUES (1, 't2', 'created');
INSERT INTO core.sessions VALUES ('s-after');`)
	safety, err := store.Create(ctx, reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	err = store.Restore(ctx, backup.ID, "", func(ctx context.Context, p RestorePayload) error {
		return RestoreIntoCleanDatabase(ctx, psql, admin, c.URL, p.Dump, p.Manifest.RecordCounts)
	})
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	rt := &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}}
	carry := &Carryover{
		Store:   &CarryStore{Dir: CarryDir(store.Dir), Passphrase: func() (string, error) { return store.Passphrase, nil }},
		Backups: store, DB: c, Runtime: rt, Gate: &Gate{},
	}
	rec := RestoreRecord{ID: "restore-20261211T020000Z-00000000000000a1", BackupID: backup.ID}
	set, err := carry.Collect(ctx, rec, safety.ID)
	if err != nil {
		t.Fatal(err)
	}
	detail, err := carry.Detail(ctx, set.ID)
	if err != nil {
		t.Fatal(err)
	}
	work := map[string]CarryItemView{}
	for _, it := range detail.Items {
		work[it.RecordID] = it
	}
	if len(work) != 2 || work["t2"].Op != CarryAdded || work["t1"].Op != CarryChanged ||
		work["t2"].MatterID != "m1" || work["t1"].MatterID != "m1" || work["t2"].HistoryCount != 1 ||
		work["t2"].Status != CarryPending || work["t1"].Status != CarryPending {
		t.Fatalf("listed %+v", detail.Items)
	}
	job, err := carry.BringBack(ctx, set.ID, []string{work["t2"].Key}, nil, false, false, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if err := carry.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if job, err = carry.Job(set.ID, job.ID); err != nil || job.Status != "completed" {
		t.Fatalf("job %+v %v", job, err)
	}
	got := carryQuery(t, c, "SELECT string_agg(id || '=' || body, ';' ORDER BY id) FROM core.practice_records WHERE kind = 'time'")
	if len(got) != 1 || got[0] != `t1={"id":"t1","matter_id":"m1","hours":1};t2={"id":"t2","matter_id":"m1","hours":2}` {
		t.Fatalf("time rows %q", got)
	}
	if got := carryQuery(t, c, "SELECT count(*) FROM core.audit_log WHERE entity_id = 't2'"); got[0] != "1" {
		t.Fatalf("history row did not come back: %q", got)
	}
	if got := carryQuery(t, c, "SELECT count(*) FROM core.sessions"); got[0] != "0" {
		t.Fatalf("a sign-in session came back: %q", got)
	}
	if detail, err = carry.Detail(ctx, set.ID); err != nil {
		t.Fatal(err)
	}
	for _, it := range detail.Items {
		want := CarryPending
		if it.RecordID == "t2" {
			want = CarryApplied
		}
		if it.Status != want {
			t.Fatalf("%s is %s, want %s", it.RecordID, it.Status, want)
		}
	}
}
