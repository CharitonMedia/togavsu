//go:build integration

package supervisor

import (
	"bytes"
	"context"
	"fmt"
	neturl "net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var carryJobSeq atomic.Int64

// carryTestJobID names a fresh job for each Apply, as each job writes one commit row.
func carryTestJobID() string {
	return fmt.Sprintf("job-test-%d-%d", time.Now().UnixNano(), carryJobSeq.Add(1))
}

func carryTestDB(t *testing.T) (PsqlCarry, func(string)) {
	t.Helper()
	url := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TOGAVSU_TEST_DATABASE_URL is required")
	}
	bin := os.Getenv("TOGAVSU_PSQL")
	exec := func(sql string) {
		t.Helper()
		if err := ApplyCommand(bin, url)(context.Background(), strings.NewReader(sql)); err != nil {
			t.Fatal(err)
		}
	}
	return PsqlCarry{Bin: bin, URL: url}, exec
}

func carryQuery(t *testing.T, c PsqlCarry, sql string) []string {
	t.Helper()
	lines, err := psqlLines(context.Background(), c.bin(), c.URL, sql)
	if err != nil {
		t.Fatal(err)
	}
	return lines
}

// carryDumpRows is the COPY block pg_dump writes for one table, split on tabs.
func carryDumpRows(t *testing.T, url, table string) [][]string {
	t.Helper()
	var out bytes.Buffer
	if err := DumpCommand(os.Getenv("TOGAVSU_PG_DUMP"), url)(context.Background(), &out); err != nil {
		t.Fatal(err)
	}
	var rows [][]string
	in := false
	found := false
	for _, line := range strings.Split(out.String(), "\n") {
		if !in {
			if strings.HasPrefix(line, "COPY "+table+" ") && strings.HasSuffix(line, " FROM stdin;") {
				in, found = true, true
			}
			continue
		}
		if line == `\.` {
			in = false
			continue
		}
		rows = append(rows, strings.Split(line, "\t"))
	}
	if !found {
		t.Fatalf("no COPY block for %s in the dump", table)
	}
	return rows
}

func carrySortRows(rows [][]string) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = strings.Join(r, "\t")
	}
	sort.Strings(out)
	return out
}

func TestCarryAppBackupAfterBringBack(t *testing.T) {
	db, exec := carryGuardDB(t, "carry_test_app_dump", "carry_test_dump_app")
	exec(`CREATE ROLE carry_test_dump_app LOGIN NOSUPERUSER PASSWORD 'carry-test-dump';
CREATE SCHEMA core AUTHORIZATION carry_test_dump_app;
SET ROLE carry_test_dump_app;
CREATE TABLE core.synthetic_records (id text PRIMARY KEY);
RESET ROLE;
CREATE TABLE core.togavsu_carry_commit (job_id text PRIMARY KEY, committed_at timestamptz NOT NULL DEFAULT now());
GRANT INSERT ON core.togavsu_carry_commit TO carry_test_dump_app;`)
	db.App = "carry_test_dump_app"
	db.AppURL = carryRoleURL(t, db.URL, db.App, "carry-test-dump")
	job := carryTestJobID()
	item := CarryItem{Key: "synthetic", Table: "core.synthetic_records", RecordID: "row-1", Op: CarryAdded,
		KeyColumns: []string{"id"}, SavedColumns: []string{"id"}, Saved: []string{"row-1"}}
	if err := db.Apply(t.Context(), job, []CarryItem{item}, nil); err != nil {
		t.Fatal(err)
	}
	if rows := carryDumpRows(t, db.AppURL, carryCommitTable); len(rows) != 1 || rows[0][0] != job {
		t.Fatalf("app backup commit rows: %v", rows)
	}
	if rows := carryDumpRows(t, db.AppURL, item.Table); !reflect.DeepEqual(rows, [][]string{{"row-1"}}) {
		t.Fatalf("app backup carried rows: %v", rows)
	}
	got := carryQuery(t, PsqlCarry{Bin: db.Bin, URL: db.AppURL}, `SELECT string_agg(privilege, ',' ORDER BY privilege)
FROM unnest(ARRAY['SELECT','INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER']) AS p(privilege)
WHERE has_table_privilege(current_user, 'core.togavsu_carry_commit', privilege);`)
	if !reflect.DeepEqual(got, []string{"INSERT,SELECT"}) {
		t.Fatalf("app commit table privileges: %v", got)
	}
}

func TestCarrySchema(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_schema CASCADE;
CREATE SCHEMA carry_test_schema;
CREATE TABLE carry_test_schema.parent (id integer PRIMARY KEY, name text);
CREATE TABLE carry_test_schema.child (
  a text, gone integer, b integer,
  twice integer GENERATED ALWAYS AS (b * 2) STORED,
  "Odd ""name""" text,
  parent_id integer REFERENCES carry_test_schema.parent,
  PRIMARY KEY (b, a));
ALTER TABLE carry_test_schema.child DROP COLUMN gone;
CREATE TABLE carry_test_schema.nokey (x integer);`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_schema CASCADE;") })
	got, err := c.Schema(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	child, ok := got["carry_test_schema.child"]
	if !ok {
		t.Fatalf("child missing from %v", got)
	}
	if want := []string{"a", "b", `Odd "name"`, "parent_id"}; !reflect.DeepEqual(child.Columns, want) {
		t.Fatalf("child columns %q, want %q", child.Columns, want)
	}
	if want := []string{"b", "a"}; !reflect.DeepEqual(child.Key, want) {
		t.Fatalf("child key %q, want %q", child.Key, want)
	}
	if child.AppendOnly {
		t.Fatal("child is append-only")
	}
	if nk := got["carry_test_schema.nokey"]; len(nk.Key) != 0 || !reflect.DeepEqual(nk.Columns, []string{"x"}) {
		t.Fatalf("nokey %+v", nk)
	}
	for name := range got {
		if strings.HasPrefix(name, "pg_catalog.") || strings.HasPrefix(name, "information_schema.") {
			t.Fatalf("system table %s listed", name)
		}
	}
}

func TestCarryReadMatchesDump(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_read CASCADE;
CREATE SCHEMA carry_test_read;
CREATE TABLE carry_test_read.typed (
  id integer PRIMARY KEY, body text, at timestamptz, day date, span interval,
  amount numeric(12,4), ratio double precision, small real, doc jsonb, blob bytea,
  flag boolean, tags text[], nums integer[], uid uuid);
INSERT INTO carry_test_read.typed VALUES
 (1, E'tab\there\nnew line\\back slash\rcr', '2026-12-11 09:30:00.123456+00', '2026-01-02', '1 day 02:03:04',
  12345.6789, 0.1, 1.1, '{"b": [1, 2], "a": "x\ty"}', '\x00ff5c0a', true, ARRAY['a b', 'c"d', NULL, E'e\\f'], ARRAY[1,2,3],
  '6f1c2b1e-9c5d-4c1a-8f53-0d7b1d1f2a3b'),
 (2, 'unicode: é ü 中文 😀', '1999-12-31 23:59:59-06', '0044-03-15 BC', '-3 mons', -0.5, 1e300, 'NaN', 'null', '', false, '{}', NULL, NULL),
 (3, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL),
 (4, '', 'infinity', 'infinity', '0', 0, '-Infinity', 3.4028235e38, '[]', '\x', NULL, ARRAY[''], ARRAY[-1], NULL);
CREATE TABLE carry_test_read.one (v text);
INSERT INTO carry_test_read.one VALUES (''), (NULL), ('\N');`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_read CASCADE;") })
	data, err := c.Read(context.Background(), []string{"carry_test_read.typed", "carry_test_read.one", "carry_test_read.missing", "carry_test_read.typed"})
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != 2 {
		t.Fatalf("read %d tables, want 2", len(data))
	}
	if _, ok := data["carry_test_read.missing"]; ok {
		t.Fatal("missing table read")
	}
	for _, name := range []string{"carry_test_read.typed", "carry_test_read.one"} {
		tbl := data[name]
		if tbl == nil || tbl.Name != name {
			t.Fatalf("%s: %+v", name, tbl)
		}
		want := carrySortRows(carryDumpRows(t, c.URL, name))
		got := carrySortRows(tbl.Rows)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s rows differ from pg_dump\n got: %q\nwant: %q", name, got, want)
		}
	}
	typed := data["carry_test_read.typed"]
	if len(typed.Rows) != 4 || len(typed.Columns) != 14 || !reflect.DeepEqual(typed.Key, []string{"id"}) {
		t.Fatalf("typed %d rows, columns %q, key %q", len(typed.Rows), typed.Columns, typed.Key)
	}
	if len(data["carry_test_read.one"].Rows) != 3 {
		t.Fatalf("one rows %q", data["carry_test_read.one"].Rows)
	}
}

// carryApplySetup is a parent/child pair. parent.note has a default; parent.id is serial.
func carryApplySetup(t *testing.T, exec func(string)) {
	exec(`DROP SCHEMA IF EXISTS carry_test_apply CASCADE;
CREATE SCHEMA carry_test_apply;
CREATE TABLE carry_test_apply.parent (id serial PRIMARY KEY, name text NOT NULL, note text NOT NULL DEFAULT 'dflt');
CREATE TABLE carry_test_apply.child (id integer PRIMARY KEY, parent_id integer NOT NULL REFERENCES carry_test_apply.parent, body text);
INSERT INTO carry_test_apply.parent (name, note) VALUES ('one', 'live'), ('two', 'live');
INSERT INTO carry_test_apply.child VALUES (10, 1, 'first'), (12, 2, 'second');`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_apply CASCADE;") })
}

func TestCarryInvalidatesOnlyRestoredTrustBalances(t *testing.T) {
	c, exec := carryGuardDB(t, "carry_test_trust_balances")
	exec(`CREATE SCHEMA core;
CREATE TABLE core.trust_ledger (id text PRIMARY KEY, trust_account_id text, client_id text, matter_id text);
CREATE TABLE core.trust_ledger_details (id text PRIMARY KEY, ledger_id text REFERENCES core.trust_ledger(id));
CREATE TABLE core.trust_balance_cache (trust_account_id text, client_id text, matter_id text, balance_cents bigint, balance_day text);
INSERT INTO core.trust_ledger VALUES ('old','a','c','m2');
INSERT INTO core.trust_balance_cache VALUES ('a','c','m1',100,'2026-06-15'), ('a','c','m2',200,'2026-06-15'), ('b','c','m1',300,'2026-06-15');`)
	items := []CarryItem{
		{Key: "entry", Table: "core.trust_ledger", Op: CarryAdded, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "trust_account_id", "client_id", "matter_id"}, Saved: []string{"new", "a", "c", "m1"}},
		{Key: "detail", Table: "core.trust_ledger_details", Op: CarryAdded, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "ledger_id"}, Saved: []string{"detail", "old"}},
	}
	if err := c.Apply(t.Context(), carryTestJobID(), items, nil); err != nil {
		t.Fatal(err)
	}
	got := carryQuery(t, c, "SELECT balance_cents || ':' || balance_day FROM core.trust_balance_cache ORDER BY balance_cents")
	if strings.Join(got, ",") != "100:,200:,300:2026-06-15" {
		t.Fatalf("balances after carry-over: %v", got)
	}
}

func TestCarryApply(t *testing.T) {
	c, exec := carryTestDB(t)
	carryApplySetup(t, exec)
	ctx := context.Background()
	pt, ct := "carry_test_apply.parent", "carry_test_apply.child"
	// The saved rows come from a version without parent.note.
	items := []CarryItem{
		{Key: "child-add", Table: ct, Op: CarryAdded, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "parent_id", "body"}, Saved: []string{"11", "3", `tab\there`}},
		{Key: "parent-add", Table: pt, Op: CarryAdded, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "name"}, Saved: []string{"3", "three"}},
		{Key: "parent-change", Table: pt, Op: CarryChanged, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "name"}, Saved: []string{"1", "uno"},
			RestoredColumns: []string{"id", "name"}, Restored: []string{"1", "one"}, Fields: []string{"name"}},
		{Key: "child-delete", Table: ct, Op: CarryDeleted, KeyColumns: []string{"id"},
			RestoredColumns: []string{"id", "parent_id", "body"}, Restored: []string{"12", "2", "second"}},
		{Key: "parent-delete", Table: pt, Op: CarryDeleted, KeyColumns: []string{"id"},
			RestoredColumns: []string{"id", "name"}, Restored: []string{"2", "two"}},
	}
	before, err := c.Rows(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"parent-change": {"1", "one"},
		"child-delete":  {"12", "2", "second"},
		"parent-delete": {"2", "two"},
	}
	if !reflect.DeepEqual(before, want) {
		t.Fatalf("rows before %q, want %q", before, want)
	}
	if err := c.Apply(ctx, carryTestJobID(), items, nil); err != nil {
		t.Fatal(err)
	}
	parents := carryQuery(t, c, "SELECT id || ':' || name || ':' || note FROM carry_test_apply.parent ORDER BY id")
	if got := strings.Join(parents, ","); got != "1:uno:live,3:three:dflt" {
		t.Fatalf("parents %s", got)
	}
	children := carryQuery(t, c, "SELECT id || ':' || parent_id || ':' || replace(body, E'\\t', '<tab>') FROM carry_test_apply.child ORDER BY id")
	if got := strings.Join(children, ","); got != "10:1:first,11:3:tab<tab>here" {
		t.Fatalf("children %s", got)
	}
	// The sequence moved past the carried row.
	next := carryQuery(t, c, "SELECT nextval('carry_test_apply.parent_id_seq')")
	if len(next) != 1 || next[0] != "4" {
		t.Fatalf("next id %q, want 4", next)
	}
	after, err := c.Rows(ctx, items)
	if err != nil {
		t.Fatal(err)
	}
	want = map[string][]string{
		"child-add":     {"11", "3", `tab\there`},
		"parent-add":    {"3", "three"},
		"parent-change": {"1", "uno"},
	}
	if !reflect.DeepEqual(after, want) {
		t.Fatalf("rows after %q, want %q", after, want)
	}
}

func TestCarryApplyRollsBack(t *testing.T) {
	c, exec := carryTestDB(t)
	carryApplySetup(t, exec)
	ctx := context.Background()
	good := CarryItem{Key: "good", Table: "carry_test_apply.parent", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "name", "note"}, Saved: []string{"5", "five", "n"}}
	orphan := CarryItem{Key: "orphan", Table: "carry_test_apply.child", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "parent_id", "body"}, Saved: []string{"20", "99", "x"}}
	err := c.Apply(ctx, carryTestJobID(), []CarryItem{good, orphan}, nil)
	if err == nil {
		t.Fatal("orphan child applied")
	}
	if !strings.Contains(err.Error(), "carry_test_apply.child") || !strings.Contains(err.Error(), "foreign key") {
		t.Fatalf("error %v", err)
	}
	if u, perr := neturl.Parse(c.URL); perr == nil && u.User != nil {
		if pw, ok := u.User.Password(); ok && pw != "" && strings.Contains(err.Error(), pw) {
			t.Fatalf("error leaks the password: %v", err)
		}
	}
	if n := carryQuery(t, c, "SELECT count(*) FROM carry_test_apply.parent WHERE id = 5"); n[0] != "0" {
		t.Fatal("good row committed despite the failure")
	}
	// A value COPY cannot read names the item.
	bad := CarryItem{Key: "bad-int", Table: "carry_test_apply.child", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "parent_id", "body"}, Saved: []string{"abc", "1", "x"}}
	err = c.Apply(ctx, carryTestJobID(), []CarryItem{good, bad}, nil)
	if err == nil || !strings.Contains(err.Error(), "item bad-int") || !strings.Contains(err.Error(), "carry_test_apply.child") {
		t.Fatalf("error %v", err)
	}
	if n := carryQuery(t, c, "SELECT count(*) FROM carry_test_apply.parent WHERE id = 5"); n[0] != "0" {
		t.Fatal("good row committed despite the failure")
	}
	// A saved value for a column the live table lacks is refused before anything runs.
	lost := CarryItem{Key: "lost", Table: "carry_test_apply.parent", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "name", "removed"}, Saved: []string{"6", "six", "kept"}}
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{good, lost}, nil); err == nil || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("error %v", err)
	}
	// The same column holding NULL is dropped and the row applies.
	lost.Saved[2] = CarryNull
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{lost}, nil); err != nil {
		t.Fatal(err)
	}
	if n := carryQuery(t, c, "SELECT note FROM carry_test_apply.parent WHERE id = 6"); len(n) != 1 || n[0] != "dflt" {
		t.Fatalf("row 6 %q", n)
	}
}

func TestCarryNoKeyTable(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_nokey CASCADE;
CREATE SCHEMA carry_test_nokey;
CREATE TABLE carry_test_nokey.t (a integer, b text, doc json);
INSERT INTO carry_test_nokey.t VALUES (1, 'x', '{"k": 1}'), (1, 'x', '{"k": 1}'), (2, 'y', NULL);`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_nokey CASCADE;") })
	ctx := context.Background()
	del := CarryItem{Key: "del", Table: "carry_test_nokey.t", Op: CarryDeleted,
		RestoredColumns: []string{"a", "b", "doc"}, Restored: []string{"1", "x", `{"k": 1}`},
		Copies: &CarryCopies{Restored: 2, Live: 2}}
	add := CarryItem{Key: "add", Table: "carry_test_nokey.t", Op: CarryAdded,
		SavedColumns: []string{"a", "b", "doc"}, Saved: []string{"3", "z", CarryNull},
		Copies: &CarryCopies{Restored: 0, Live: 0}}
	rows, err := c.Rows(ctx, []CarryItem{del, add})
	if err != nil {
		t.Fatal(err)
	}
	// A row with no key ends with how many live rows read the same.
	if want := map[string][]string{"del": {"1", "x", `{"k": 1}`, "2"}}; !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows %q, want %q", rows, want)
	}
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{del, add}, nil); err != nil {
		t.Fatal(err)
	}
	got := carryQuery(t, c, "SELECT a || ':' || b FROM carry_test_nokey.t ORDER BY a")
	if strings.Join(got, ",") != "1:x,2:y,3:z" {
		t.Fatalf("rows %q", got)
	}
	changed := CarryItem{Key: "chg", Table: "carry_test_nokey.t", Op: CarryChanged,
		SavedColumns: []string{"a", "b", "doc"}, Saved: []string{"2", "w", CarryNull},
		RestoredColumns: []string{"a", "b", "doc"}, Restored: []string{"2", "y", CarryNull}}
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{changed}, nil); err == nil {
		t.Fatal("changed row of a table with no key applied")
	}
}

// carryCopiesSetUp makes carry_test_copies.t with two identical rows (1, x) and one
// (2, y), as a restore loaded them, and returns the items the diff finds against a
// safety backup where staff kept one (1, x): one deleted copy. evaluate reads them
// against the live table, as a list or a bring-back does.
func carryCopiesSetUp(t *testing.T) (PsqlCarry, func(string), []carryEval) {
	t.Helper()
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_copies CASCADE;
CREATE SCHEMA carry_test_copies;
CREATE TABLE carry_test_copies.t (a integer, b text);
INSERT INTO carry_test_copies.t VALUES (1, 'x'), (1, 'x'), (2, 'y');`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_copies CASCADE;") })
	const tbl = "carry_test_copies.t"
	saved := CarryData{tbl: carryTable(tbl, nil, []string{"a", "b"}, "1\tx", "2\ty")}
	restored := CarryData{tbl: carryTable(tbl, nil, []string{"a", "b"}, "1\tx", "1\tx", "2\ty")}
	items := CarryDiff(saved, restored)
	if len(items) != 1 || items[0].Op != CarryDeleted || items[0].Copies == nil || items[0].Copies.Restored != 2 {
		t.Fatalf("items %+v", items)
	}
	return c, exec, carryCopiesEvaluate(t, c, items)
}

func carryCopiesEvaluate(t *testing.T, c PsqlCarry, items []CarryItem) []carryEval {
	t.Helper()
	set := CarrySet{ID: "carry-20261211T010203Z-00000000000000cc", Items: items}
	evals, err := (&Carryover{DB: c}).evaluate(context.Background(), set, CarryState{})
	if err != nil {
		t.Fatal(err)
	}
	return evals
}

func carryCopiesCount(t *testing.T, c PsqlCarry) string {
	t.Helper()
	return strings.Join(carryQuery(t, c, "SELECT count(*) FROM carry_test_copies.t WHERE a = 1 AND b = 'x'"), ",")
}

// TestCarryNoKeyCopyRemovedAfterRestore: the restore loaded two identical rows, staff had
// kept one, and someone removed one after the restore. Deleting would remove the last
// copy, the one that person kept, so the item is a conflict and the write removes
// nothing.
func TestCarryNoKeyCopyRemovedAfterRestore(t *testing.T) {
	c, exec, _ := carryCopiesSetUp(t)
	exec(`DELETE FROM carry_test_copies.t WHERE ctid = (SELECT ctid FROM carry_test_copies.t WHERE a = 1 LIMIT 1);`)
	const tbl = "carry_test_copies.t"
	saved := CarryData{tbl: carryTable(tbl, nil, []string{"a", "b"}, "1\tx", "2\ty")}
	restored := CarryData{tbl: carryTable(tbl, nil, []string{"a", "b"}, "1\tx", "1\tx", "2\ty")}
	evals := carryCopiesEvaluate(t, c, CarryDiff(saved, restored))
	e := evals[0]
	if e.base != CarryConflict || !strings.Contains(e.reason, "2 copies of this one should be there, and one is there now") {
		t.Fatalf("status %s (%s)", e.base, e.reason)
	}
	err := c.Apply(context.Background(), carryTestJobID(), []CarryItem{e.item}, nil)
	if err == nil || !strings.Contains(err.Error(), "a record changed while Togavsu was bringing records back") {
		t.Fatalf("apply: %v", err)
	}
	if n := carryCopiesCount(t, c); n != "1" {
		t.Fatalf("copies left %s, want 1", n)
	}
}

// TestCarryNoKeyDeletesOneCopy: the restore loaded two identical rows, staff had kept one,
// and nobody touched them since. Bringing the delete back removes exactly one copy.
func TestCarryNoKeyDeletesOneCopy(t *testing.T) {
	c, exec, evals := carryCopiesSetUp(t)
	e := evals[0]
	if e.base != CarryPending || e.item.Copies == nil || e.item.Copies.Live != 2 {
		t.Fatalf("status %s (%s) copies %+v", e.base, e.reason, e.item.Copies)
	}
	if err := c.Apply(context.Background(), carryTestJobID(), []CarryItem{e.item}, nil); err != nil {
		t.Fatal(err)
	}
	if n := carryCopiesCount(t, c); n != "1" {
		t.Fatalf("copies left %s, want 1", n)
	}
	if got := carryQuery(t, c, "SELECT count(*) FROM carry_test_copies.t"); strings.Join(got, ",") != "2" {
		t.Fatalf("rows %q, want 2", got)
	}
	// Two items of one value in one job are counted together and delete two copies,
	// never every match.
	exec(`INSERT INTO carry_test_copies.t VALUES (1, 'x'), (1, 'x');`)
	two := []CarryItem{e.item, e.item}
	two[1].Key = "second"
	two[0].Copies = &CarryCopies{Restored: 3, Live: 3}
	two[1].Copies = &CarryCopies{Restored: 3, Live: 3}
	if err := c.Apply(context.Background(), carryTestJobID(), two, nil); err != nil {
		t.Fatal(err)
	}
	if n := carryCopiesCount(t, c); n != "1" {
		t.Fatalf("copies left %s, want 1", n)
	}
}

// TestCarryNoKeyCopiesChangeBeforeWrite: the copies are counted again inside the write,
// so a copy added or removed between the check and the write fails the job and writes
// nothing.
func TestCarryNoKeyCopiesChangeBeforeWrite(t *testing.T) {
	c, exec, evals := carryCopiesSetUp(t)
	e := evals[0]
	if e.base != CarryPending {
		t.Fatalf("status %s (%s)", e.base, e.reason)
	}
	// Someone saves a third copy after the check.
	exec(`INSERT INTO carry_test_copies.t VALUES (1, 'x');`)
	err := c.Apply(context.Background(), carryTestJobID(), []CarryItem{e.item}, nil)
	if err == nil || !strings.Contains(err.Error(), "a record changed while Togavsu was bringing records back") {
		t.Fatalf("apply after a copy was added: %v", err)
	}
	if n := carryCopiesCount(t, c); n != "3" {
		t.Fatalf("copies %s, want 3", n)
	}
	// Someone removes two copies after the check.
	exec(`DELETE FROM carry_test_copies.t WHERE ctid IN (SELECT ctid FROM carry_test_copies.t WHERE a = 1 LIMIT 2);`)
	err = c.Apply(context.Background(), carryTestJobID(), []CarryItem{e.item}, nil)
	if err == nil || !strings.Contains(err.Error(), "a record changed while Togavsu was bringing records back") {
		t.Fatalf("apply after copies were removed: %v", err)
	}
	if n := carryCopiesCount(t, c); n != "1" {
		t.Fatalf("copies %s, want 1", n)
	}
	// An added copy is counted the same way: one copy restored, staff had two, and
	// someone removed the restored copy between the check and the write.
	const tbl = "carry_test_copies.t"
	saved := CarryData{tbl: carryTable(tbl, nil, []string{"a", "b"}, "1\tx", "1\tx", "2\ty")}
	restored := CarryData{tbl: carryTable(tbl, nil, []string{"a", "b"}, "1\tx", "2\ty")}
	added := carryCopiesEvaluate(t, c, CarryDiff(saved, restored))
	if len(added) != 1 || added[0].item.Op != CarryAdded || added[0].base != CarryPending {
		t.Fatalf("added %+v", added)
	}
	exec(`DELETE FROM carry_test_copies.t WHERE a = 1;`)
	err = c.Apply(context.Background(), carryTestJobID(), []CarryItem{added[0].item}, nil)
	if err == nil || !strings.Contains(err.Error(), "a record changed while Togavsu was bringing records back") {
		t.Fatalf("apply of an added copy after the restored copy was removed: %v", err)
	}
	if n := carryCopiesCount(t, c); n != "0" {
		t.Fatalf("copies %s, want 0", n)
	}
}

func TestCarryAppendOnly(t *testing.T) {
	c, _ := carryTestDB(t)
	ctx := context.Background()
	admin, err := withDatabase(c.URL, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	name := "carry_test_ledger"
	_ = psqlExec(ctx, c.bin(), admin, "DROP DATABASE IF EXISTS "+name)
	if err := psqlExec(ctx, c.bin(), admin, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = psqlExec(context.Background(), c.bin(), admin, "DROP DATABASE IF EXISTS "+name) })
	url, err := withDatabase(c.URL, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyCommand(c.bin(), url)(ctx, strings.NewReader(`CREATE SCHEMA core;
CREATE TABLE core.audit_log (id bigint PRIMARY KEY, msg text);
CREATE TABLE core.matters (id text PRIMARY KEY);
INSERT INTO core.audit_log VALUES (1, 'restored');`)); err != nil {
		t.Fatal(err)
	}
	ledger := PsqlCarry{Bin: c.Bin, URL: url}
	schema, err := ledger.Schema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !schema["core.audit_log"].AppendOnly || schema["core.matters"].AppendOnly {
		t.Fatalf("append-only %+v", schema)
	}
	add := CarryItem{Key: "a2", Table: "core.audit_log", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "msg"}, Saved: []string{"2", "later"}}
	changed := CarryItem{Key: "a1", Table: "core.audit_log", Op: CarryChanged, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "msg"}, Saved: []string{"1", "rewritten"},
		RestoredColumns: []string{"id", "msg"}, Restored: []string{"1", "restored"}}
	deleted := CarryItem{Key: "a1d", Table: "core.audit_log", Op: CarryDeleted, KeyColumns: []string{"id"},
		RestoredColumns: []string{"id", "msg"}, Restored: []string{"1", "restored"}}
	for _, bad := range []CarryItem{changed, deleted} {
		if err := ledger.Apply(ctx, carryTestJobID(), []CarryItem{add, bad}, nil); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: error %v", bad.Op, err)
		}
	}
	// An added row held by a different row with the same unique values was never written,
	// so the job fails and writes nothing. The admin chose it over the live row (force).
	other := CarryItem{Key: "a1a", Table: "core.audit_log", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "msg"}, Saved: []string{"1", "other"}}
	live := carryLive{row: []string{"1", "restored"}, found: true}
	job := carryTestJobID()
	if err := ledger.Apply(ctx, job, []CarryItem{add, other}, map[string]carryLive{"a1a": live}); err == nil || !strings.Contains(err.Error(), "already holds the same unique values") {
		t.Fatalf("error %v", err)
	}
	if done, err := ledger.Committed(ctx, job); err != nil || done {
		t.Fatalf("failed job reads committed: %v %v", done, err)
	}
	// An added row that is already there as it was saved is left as it is.
	same := CarryItem{Key: "a1s", Table: "core.audit_log", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "msg"}, Saved: []string{"1", "restored"}}
	job = carryTestJobID()
	if err := ledger.Apply(ctx, job, []CarryItem{add, same}, map[string]carryLive{"a1s": live}); err != nil {
		t.Fatal(err)
	}
	if done, err := ledger.Committed(ctx, job); err != nil || !done {
		t.Fatalf("job reads uncommitted: %v %v", done, err)
	}
	got, err := psqlLines(ctx, c.bin(), url, "SELECT id || ':' || msg FROM core.audit_log ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "1:restored,2:later" {
		t.Fatalf("audit_log %q", got)
	}
}

// A file and its new version come back together. Staff saved a different version with
// the same number after the restore, so the carried version can't go in: the job fails,
// the file still points to a version that exists, and no commit row is written.
func TestCarryFileVersionTaken(t *testing.T) {
	c, _ := carryTestDB(t)
	ctx := context.Background()
	admin, err := withDatabase(c.URL, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	name := "carry_test_versions"
	_ = psqlExec(ctx, c.bin(), admin, "DROP DATABASE IF EXISTS "+name)
	if err := psqlExec(ctx, c.bin(), admin, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = psqlExec(context.Background(), c.bin(), admin, "DROP DATABASE IF EXISTS "+name) })
	url, err := withDatabase(c.URL, name)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyCommand(c.bin(), url)(ctx, strings.NewReader(`CREATE SCHEMA core;
CREATE TABLE core.files (id text PRIMARY KEY, current_version_id text);
CREATE TABLE core.file_versions (id text PRIMARY KEY, file_id text NOT NULL, version integer NOT NULL, UNIQUE (file_id, version));
INSERT INTO core.files VALUES ('f1', 'v1');
INSERT INTO core.file_versions VALUES ('v1', 'f1', 1), ('v2-staff', 'f1', 2);
UPDATE core.files SET current_version_id = 'v2-staff';`)); err != nil {
		t.Fatal(err)
	}
	db := PsqlCarry{Bin: c.Bin, URL: url}
	file := CarryItem{Key: "file", Table: "core.files", Op: CarryChanged, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "current_version_id"}, Saved: []string{"f1", "v2-carried"},
		RestoredColumns: []string{"id", "current_version_id"}, Restored: []string{"f1", "v1"}}
	version := CarryItem{Key: "ver", Table: "core.file_versions", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "file_id", "version"}, Saved: []string{"v2-carried", "f1", "2"}}
	// The admin chose the file over the version staff saved (force).
	forced := map[string]carryLive{"file": {row: []string{"f1", "v2-staff"}, found: true}}
	job := carryTestJobID()
	if err := db.Apply(ctx, job, []CarryItem{file, version}, forced); err == nil || !strings.Contains(err.Error(), "already holds the same unique values") {
		t.Fatalf("error %v", err)
	}
	got, err := psqlLines(ctx, c.bin(), url, "SELECT f.current_version_id || ':' || v.version FROM core.files f JOIN core.file_versions v ON v.id = f.current_version_id")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "v2-staff:2" {
		t.Fatalf("current version %q", got)
	}
	if done, err := db.Committed(ctx, job); err != nil || done {
		t.Fatalf("failed job reads committed: %v %v", done, err)
	}
}

func TestCarryIdentityColumn(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_ident CASCADE;
CREATE SCHEMA carry_test_ident;
CREATE TABLE carry_test_ident.t (id integer GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text);
INSERT INTO carry_test_ident.t (name) VALUES ('one'), ('two');`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_ident CASCADE;") })
	items := []CarryItem{
		{Key: "add", Table: "carry_test_ident.t", Op: CarryAdded, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "name"}, Saved: []string{"7", "seven"}},
		{Key: "chg", Table: "carry_test_ident.t", Op: CarryChanged, KeyColumns: []string{"id"},
			SavedColumns: []string{"id", "name"}, Saved: []string{"2", "deux"},
			RestoredColumns: []string{"id", "name"}, Restored: []string{"2", "two"}},
	}
	if err := c.Apply(context.Background(), carryTestJobID(), items, nil); err != nil {
		t.Fatal(err)
	}
	got := carryQuery(t, c, "SELECT id || ':' || name FROM carry_test_ident.t ORDER BY id")
	if strings.Join(got, ",") != "1:one,2:deux,7:seven" {
		t.Fatalf("rows %q", got)
	}
	next := carryQuery(t, c, "SELECT nextval(pg_get_serial_sequence('carry_test_ident.t', 'id'))")
	if len(next) != 1 || next[0] != "8" {
		t.Fatalf("next id %q, want 8", next)
	}
}

func TestCarryApplyReindexesBilling(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_billing CASCADE;
CREATE SCHEMA carry_test_billing;
CREATE TABLE carry_test_billing.billing_records (kind text, id text, body text NOT NULL, indexed integer NOT NULL DEFAULT 0, PRIMARY KEY (kind, id));
INSERT INTO carry_test_billing.billing_records VALUES ('invoice', 'i1', 'old', 1), ('invoice', 'i2', 'other', 1);`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_billing CASCADE;") })
	tb := "carry_test_billing.billing_records"
	cols := []string{"kind", "id", "body", "indexed"}
	items := []CarryItem{
		{Key: "add", Table: tb, Op: CarryAdded, KeyColumns: []string{"kind", "id"}, SavedColumns: cols, Saved: []string{"time_entry", "t1", "new", "1"}},
		{Key: "chg", Table: tb, Op: CarryChanged, KeyColumns: []string{"kind", "id"}, SavedColumns: cols, Saved: []string{"invoice", "i1", "paid", "1"},
			RestoredColumns: cols, Restored: []string{"invoice", "i1", "old", "1"}, Fields: []string{"body"}},
	}
	if err := c.Apply(context.Background(), carryTestJobID(), items, nil); err != nil {
		t.Fatal(err)
	}
	got := carryQuery(t, c, "SELECT kind || ':' || id || ':' || body || ':' || indexed FROM carry_test_billing.billing_records ORDER BY kind, id")
	// The rows written wait for the billing store to index them; the other row is untouched.
	if s := strings.Join(got, ","); s != "invoice:i1:paid:0,invoice:i2:other:1,time_entry:t1:new:0" {
		t.Fatalf("rows %s", s)
	}
	rows, err := c.Rows(context.Background(), items)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range items {
		if !carryWritten(it, rows) {
			t.Fatalf("%s does not read as written once indexed is 0: %q", it.Key, rows[it.Key])
		}
	}
}

// Exercise the destination revision guard against actual PostgreSQL rows, not
// just generated SQL. A changed destination must leave no recovered version.
func TestCarryStorageRevisionPG(t *testing.T) {
	db, exec := carryGuardDB(t, "carry_test_storage_rev")
	exec(`CREATE SCHEMA core;
CREATE TABLE core.storage_backends (id text PRIMARY KEY, settings text NOT NULL);
CREATE TABLE core.file_object_locations (object_id text PRIMARY KEY, storage_backend_id text REFERENCES core.storage_backends(id), storage_key text NOT NULL);
CREATE TABLE core.file_versions (id text PRIMARY KEY);
INSERT INTO core.storage_backends VALUES ('original','old'),('moved','old');
INSERT INTO core.file_object_locations VALUES ('v1','moved','key');`)
	ctx := t.Context()
	obj := CarryObject{ObjectID: "v1", BackendID: "original"}
	read := func() string {
		t.Helper()
		versions, err := db.StorageVersions(ctx, []CarryObject{obj})
		if err != nil || len(versions) != 1 {
			t.Fatalf("storage revisions: %v %v", versions, err)
		}
		return versions[0]
	}
	item := CarryItem{Key: "version", Table: "core.file_versions", RecordID: "v1", Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: []string{"id"}, Saved: []string{"v1"}}
	apply := func(version string) error {
		checked := map[string]carryStorageCheck{item.Key: {object: obj, version: version}}
		return db.Apply(context.WithValue(ctx, carryStorageKey{}, checked), carryTestJobID(), []CarryItem{item}, nil)
	}
	stale := read()
	exec("UPDATE core.storage_backends SET settings='new' WHERE id='moved';")
	if err := apply(stale); err == nil || !strings.Contains(err.Error(), "storage configuration changed") {
		t.Fatalf("stale destination: %v", err)
	}
	if got := carryQuery(t, db, "SELECT count(*) FROM core.file_versions"); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("stale destination wrote a file: %v", got)
	}
	if err := apply(read()); err != nil {
		t.Fatal(err)
	}
	if got := carryQuery(t, db, "SELECT id FROM core.file_versions"); !reflect.DeepEqual(got, []string{"v1"}) {
		t.Fatalf("fresh destination did not write file: %v", got)
	}
}
