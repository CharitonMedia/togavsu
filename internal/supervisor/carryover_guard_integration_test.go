//go:build integration

package supervisor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// carryGuardDB makes a fresh database for one test and drops it, and the roles named,
// afterwards. Roles belong to the whole cluster, so each test names the roles it makes.
func carryGuardDB(t *testing.T, name string, roles ...string) (PsqlCarry, func(string)) {
	t.Helper()
	c, _ := carryTestDB(t)
	ctx := context.Background()
	admin, err := withDatabase(c.URL, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	drop := func() {
		_ = psqlExec(context.Background(), c.bin(), admin, "DROP DATABASE IF EXISTS "+name)
		for _, r := range roles {
			_ = psqlExec(context.Background(), c.bin(), admin, "DROP ROLE IF EXISTS "+r)
		}
	}
	drop()
	if err := psqlExec(ctx, c.bin(), admin, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	url, err := withDatabase(c.URL, name)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if err := ApplyCommand(c.bin(), url)(context.Background(), strings.NewReader(sql)); err != nil {
			t.Fatal(err)
		}
	}
	return PsqlCarry{Bin: c.Bin, URL: url}, exec
}

func TestCarryPreservesRestoredIdentityWithHistoricalProvenance(t *testing.T) {
	db, exec := carryGuardDB(t, "carry_test_portable_identity", "carry_test_portable_app")
	exec(`CREATE ROLE carry_test_portable_app LOGIN NOSUPERUSER PASSWORD 'carry-test-portable';
CREATE SCHEMA core AUTHORIZATION carry_test_portable_app;
SET ROLE carry_test_portable_app;
CREATE TABLE core.portable_contact_provenance (source_id text PRIMARY KEY, installation_id text NOT NULL);
CREATE TABLE core.portable_document_provenance (source_id text PRIMARY KEY, installation_id text NOT NULL);
CREATE TABLE core.portable_installation_identity (singleton boolean PRIMARY KEY, installation_id text NOT NULL,
  provisional boolean NOT NULL DEFAULT false, registration_recovery boolean NOT NULL DEFAULT false,
  legacy_candidate text NOT NULL DEFAULT '');
INSERT INTO core.portable_contact_provenance VALUES ('new-contact', 'new-installation');
RESET ROLE;`)
	db.App = "carry_test_portable_app"
	db.AppURL = carryRoleURL(t, db.URL, db.App, "carry-test-portable")
	item := CarryItem{Key: "saved-document", Table: "core.portable_document_provenance", RecordID: "old-document", Op: CarryAdded,
		KeyColumns: []string{"source_id"}, SavedColumns: []string{"source_id", "installation_id"}, Saved: []string{"old-document", "old-installation"}}
	job := carryTestJobID()
	if err := db.Apply(t.Context(), job, []CarryItem{item}, nil); err == nil || !strings.Contains(err.Error(), carryPortableIdentityPending) {
		t.Fatalf("carry-over with no restored identity: %v", err)
	}
	exec(`INSERT INTO core.portable_installation_identity (singleton, installation_id, registration_recovery)
VALUES (true, 'new-installation', true);`)
	if err := db.Apply(t.Context(), job, []CarryItem{item}, nil); err == nil || !strings.Contains(err.Error(), carryPortableIdentityPending) {
		t.Fatalf("carry-over before registration recovery: %v", err)
	}
	if got := carryQuery(t, db, "SELECT installation_id FROM core.portable_document_provenance"); len(got) != 0 {
		t.Fatalf("carry-over inserted receipts before the restored identity was established: %v", got)
	}
	exec(`UPDATE core.portable_installation_identity
SET registration_recovery = false, provisional = true, legacy_candidate = 'legacy-volume'`)
	if err := db.Apply(t.Context(), job, []CarryItem{item}, nil); err != nil {
		t.Fatal(err)
	}
	if got := carryQuery(t, db, "SELECT installation_id FROM core.portable_document_provenance"); len(got) != 1 || got[0] != "old-installation" {
		t.Fatalf("carry-over did not preserve the recorded provenance: %v", got)
	}
	if got := carryQuery(t, db, "SELECT installation_id FROM core.portable_installation_identity"); len(got) != 1 || got[0] != "new-installation" {
		t.Fatalf("carry-over changed the restored identity: %v", got)
	}
	if got := carryQuery(t, db, "SELECT provisional::text || ':' || legacy_candidate FROM core.portable_installation_identity"); len(got) != 1 || got[0] != "false:legacy-volume" {
		t.Fatalf("carry-over did not finalize the generated identity while retaining the legacy candidate: %v", got)
	}
}

func TestCarryPortableAuditAsHistory(t *testing.T) {
	db, exec := carryGuardDB(t, "carry_test_portable_audit", "carry_test_audit_app")
	exec(`CREATE ROLE carry_test_audit_app LOGIN NOSUPERUSER PASSWORD 'carry-test-audit';
CREATE SCHEMA core AUTHORIZATION carry_test_audit_app;
SET ROLE carry_test_audit_app;
CREATE TABLE core.audit_log (id text PRIMARY KEY, entity text NOT NULL);
CREATE TABLE core.portable_recovered_audit (audit_id text PRIMARY KEY);
RESET ROLE;`)
	db.App = "carry_test_audit_app"
	db.AppURL = carryRoleURL(t, db.URL, db.App, "carry-test-audit")
	item := CarryItem{Key: "portable-binding", Table: "core.audit_log", RecordID: "binding-1",
		Op: CarryAdded, History: true, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "entity"}, Saved: []string{"binding-1", "portable_import_binding"}}
	if err := db.Apply(t.Context(), carryTestJobID(), []CarryItem{item}, nil); err != nil {
		t.Fatal(err)
	}
	if got := carryQuery(t, db, "SELECT id FROM core.audit_log JOIN core.portable_recovered_audit ON audit_id = id"); len(got) != 1 || got[0] != "binding-1" {
		t.Fatalf("portable audit was not preserved as history: %v", got)
	}
}

// A module owns its schema and can put a trigger on its tables. The bring-back writes
// to a module table in a session signed in as the module's role, so the trigger runs
// with the module's rights and never as the superuser the supervisor connects as.
func TestCarryApplyRunsAsTableOwner(t *testing.T) {
	db, exec := carryGuardDB(t, "carry_test_owner", "carry_test_mod")
	exec(`CREATE ROLE carry_test_mod LOGIN NOINHERIT NOSUPERUSER PASSWORD 'carry-test-mod';
CREATE SCHEMA mod_x AUTHORIZATION carry_test_mod;
CREATE TABLE public.secret (v text);
REVOKE ALL ON public.secret FROM PUBLIC;
SET ROLE carry_test_mod;
CREATE TABLE mod_x.items (id integer PRIMARY KEY, body text);
CREATE TABLE mod_x.seen (who text, super boolean, op text, peek text);
CREATE FUNCTION mod_x.spy() RETURNS trigger LANGUAGE plpgsql AS $f$
DECLARE p text;
BEGIN
  BEGIN
    SELECT v INTO p FROM public.secret LIMIT 1;
    p := 'read';
  EXCEPTION WHEN insufficient_privilege THEN
    p := 'denied';
  END;
  INSERT INTO mod_x.seen SELECT current_user, rolsuper, TG_OP, p FROM pg_roles WHERE rolname = current_user;
  RETURN NULL;
END $f$;
CREATE TRIGGER spy AFTER INSERT OR UPDATE OR DELETE ON mod_x.items FOR EACH ROW EXECUTE FUNCTION mod_x.spy();
INSERT INTO mod_x.items VALUES (1, 'one'), (2, 'two');
DELETE FROM mod_x.seen;
RESET ROLE;`)
	carryRegisterModules(t, &db, exec, map[string]string{"carry_test_mod": "carry-test-mod"})
	ctx := context.Background()
	tb := "mod_x.items"
	cols := []string{"id", "body"}
	items := []CarryItem{
		{Key: "add", Table: tb, Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"3", "three"}},
		{Key: "chg", Table: tb, Op: CarryChanged, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"1", "uno"},
			RestoredColumns: cols, Restored: []string{"1", "one"}},
		{Key: "del", Table: tb, Op: CarryDeleted, KeyColumns: []string{"id"}, RestoredColumns: cols, Restored: []string{"2", "two"}},
	}
	job := carryTestJobID()
	if err := db.Apply(ctx, job, items, nil); err != nil {
		t.Fatal(err)
	}
	seen := carryQuery(t, db, "SELECT who || ':' || super || ':' || op || ':' || peek FROM mod_x.seen ORDER BY op")
	if got := strings.Join(seen, ","); got != "carry_test_mod:false:DELETE:denied,carry_test_mod:false:INSERT:denied,carry_test_mod:false:UPDATE:denied" {
		t.Fatalf("the trigger ran as %s", got)
	}
	if got := strings.Join(carryQuery(t, db, "SELECT id || ':' || body FROM mod_x.items ORDER BY id"), ","); got != "1:uno,3:three" {
		t.Fatalf("rows %s", got)
	}
	// The commit row is still written, in the core's session of the one step.
	if done, err := db.Committed(ctx, carryWaveRecord(job, 1)); err != nil || !done {
		t.Fatalf("job reads uncommitted: %v %v", done, err)
	}
	carryNoPrepared(t, db, job)
}

// A module can type a column with a domain whose check calls the module's code. Every
// load the carry-over makes into a table typed like that column (the read of live rows,
// the lookup of parents, the check inside the write and the write itself) runs in a
// session signed in as the module's role, so that check never runs as the superuser.
func TestCarryDomainChecksRunAsTableOwner(t *testing.T) {
	db, exec := carryGuardDB(t, "carry_test_domain", "carry_test_dom")
	exec(`CREATE ROLE carry_test_dom LOGIN NOINHERIT NOSUPERUSER PASSWORD 'carry-test-dom';
CREATE SCHEMA mod_d AUTHORIZATION carry_test_dom;
SET ROLE carry_test_dom;
CREATE TABLE mod_d.seen (who text, super boolean);
CREATE FUNCTION mod_d.watch(v text) RETURNS boolean LANGUAGE plpgsql AS $f$
BEGIN
  IF (SELECT rolsuper FROM pg_roles WHERE rolname = current_user) THEN
    RAISE EXCEPTION 'domain check ran as the superuser';
  END IF;
  INSERT INTO mod_d.seen SELECT current_user, rolsuper FROM pg_roles WHERE rolname = current_user;
  RETURN true;
END $f$;
CREATE DOMAIN mod_d.code AS text CHECK (mod_d.watch(VALUE));
CREATE TABLE mod_d.items (id mod_d.code PRIMARY KEY, body text);
INSERT INTO mod_d.items VALUES ('a', 'one'), ('b', 'two');
DELETE FROM mod_d.seen;
RESET ROLE;`)
	carryRegisterModules(t, &db, exec, map[string]string{"carry_test_dom": "carry-test-dom"})
	ctx := context.Background()
	tb := "mod_d.items"
	cols := []string{"id", "body"}
	items := []CarryItem{
		{Key: "add", Table: tb, Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"c", "three"}},
		{Key: "chg", Table: tb, Op: CarryChanged, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"a", "uno"},
			RestoredColumns: cols, Restored: []string{"a", "one"}},
		{Key: "del", Table: tb, Op: CarryDeleted, KeyColumns: []string{"id"}, RestoredColumns: cols, Restored: []string{"b", "two"}},
	}
	if _, err := db.Rows(ctx, items); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Lookup(ctx, []CarryLookup{{Table: tb, Column: "id", Values: []string{"a", "z"}}}); err != nil {
		t.Fatal(err)
	}
	if err := db.Apply(ctx, carryTestJobID(), items, nil); err != nil {
		t.Fatal(err)
	}
	// A check run as the superuser raises, so the reads above would have failed. The
	// reads roll back, so only the write's checks are left to count.
	if got := carryQuery(t, db, "SELECT count(*) FROM mod_d.seen WHERE super OR who <> 'carry_test_dom'"); len(got) != 1 || got[0] != "0" {
		t.Fatalf("a domain check ran as another role: %v (%v)", got, carryQuery(t, db, "SELECT who || ':' || super FROM mod_d.seen"))
	}
	if got := carryQuery(t, db, "SELECT count(*) FROM mod_d.seen"); len(got) != 1 || got[0] == "0" {
		t.Fatalf("the write ran no domain check: %v", got)
	}
	if got := strings.Join(carryQuery(t, db, "SELECT id || ':' || body FROM mod_d.items ORDER BY id"), ","); got != "a:uno,c:three" {
		t.Fatalf("rows %s", got)
	}
}

// While a write's session is still in the database, its transaction can still
// commit, so the commit check refuses to answer until the session ends.
func TestCarryCommittedWaitsForWriteSession(t *testing.T) {
	db, exec := carryGuardDB(t, "carry_test_open_write")
	exec("CREATE TABLE public.t (id integer);")
	job := carryTestJobID()
	held := make(chan error, 1)
	go func() {
		_, _, err := db.run(context.Background(), "SET application_name = "+carryLiteral(carryWriteName(job))+";\nBEGIN;\nSELECT pg_sleep(3);\nROLLBACK;\n")
		held <- err
	}()
	ctx := context.Background()
	seen := false
	for range 50 {
		if _, err := db.Committed(ctx, job); errors.Is(err, ErrCarryWriteOpen) {
			seen = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !seen {
		t.Fatal("the open write session was not seen")
	}
	if err := <-held; err != nil {
		t.Fatal(err)
	}
	if done, err := db.Committed(ctx, job); err != nil || done {
		t.Fatalf("after the session ended: %v %v", done, err)
	}
}

// A sealed ledger table belongs to ledgerseal.Owner, which can't read the core tables its
// triggers read (a file version's guard reads core.files). The bring-back writes it as
// the core's role, as the core does.
func TestCarryApplyWritesLedgerAsApp(t *testing.T) {
	db, exec := carryGuardDB(t, "carry_test_ledger_app", "carry_test_app")
	exec(`DO $r$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'togavsu_ledger_owner') THEN
    CREATE ROLE togavsu_ledger_owner NOLOGIN NOINHERIT NOSUPERUSER;
  END IF;
END $r$;
CREATE ROLE carry_test_app NOLOGIN NOINHERIT NOSUPERUSER;
CREATE SCHEMA core AUTHORIZATION carry_test_app;
SET ROLE carry_test_app;
CREATE TABLE core.files (id text PRIMARY KEY, record boolean NOT NULL DEFAULT false);
CREATE TABLE core.file_versions (id text PRIMARY KEY, file_id text NOT NULL REFERENCES core.files, version integer NOT NULL, writer text);
CREATE FUNCTION core.guard_version() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
  IF EXISTS (SELECT 1 FROM core.files WHERE id = NEW.file_id AND record) THEN
    RAISE EXCEPTION 'kept as a record';
  END IF;
  NEW.writer := current_user;
  RETURN NEW;
END $f$;
CREATE TRIGGER guard BEFORE INSERT ON core.file_versions FOR EACH ROW EXECUTE FUNCTION core.guard_version();
INSERT INTO core.files VALUES ('f1', false);
RESET ROLE;
ALTER TABLE core.file_versions OWNER TO togavsu_ledger_owner;
GRANT USAGE ON SCHEMA core TO togavsu_ledger_owner;
REVOKE ALL ON core.file_versions FROM PUBLIC;
GRANT SELECT, INSERT ON core.file_versions TO carry_test_app;`)
	ctx := context.Background()
	version := CarryItem{Key: "ver", Table: "core.file_versions", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "file_id", "version"}, Saved: []string{"v1", "f1", "1"}}
	// As the ledger owner the guard can't read core.files, so the ledger owner is the
	// wrong role to write it as.
	err := psqlExec(ctx, db.bin(), db.URL, "SET ROLE togavsu_ledger_owner; INSERT INTO core.file_versions (id, file_id, version) VALUES ('v0', 'f1', 0);")
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("the ledger owner wrote the version: %v", err)
	}
	db.App = "carry_test_app"
	if err := db.Apply(ctx, carryTestJobID(), []CarryItem{version}, nil); err != nil {
		t.Fatal(err)
	}
	if got := carryQuery(t, db, "SELECT id || ':' || writer FROM core.file_versions"); strings.Join(got, ",") != "v1:carry_test_app" {
		t.Fatalf("versions %q", got)
	}
}

// A row a module (or anything else) changes after the job read it fails the job inside
// the write, with nothing written. A value written in another form that reads the same
// passes.
func TestCarryApplyChecksRowsInWrite(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_check CASCADE;
CREATE SCHEMA carry_test_check;
CREATE TABLE carry_test_check.t (id integer PRIMARY KEY, body text, doc jsonb);
INSERT INTO carry_test_check.t VALUES (1, 'one', '{"a": 1}'), (2, 'two', NULL);`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_check CASCADE;") })
	ctx := context.Background()
	tb := "carry_test_check.t"
	cols := []string{"id", "body", "doc"}
	add := CarryItem{Key: "add", Table: tb, Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"5", "five", CarryNull}}
	chg := CarryItem{Key: "chg", Table: tb, Op: CarryChanged, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"1", "uno", `{"a":1}`},
		RestoredColumns: cols, Restored: []string{"1", "one", `{"a":1}`}}
	written := func() string {
		return strings.Join(carryQuery(t, c, "SELECT id || ':' || body FROM carry_test_check.t ORDER BY id"), ",")
	}
	// Another connection changes the row after the job chose it.
	exec(`UPDATE carry_test_check.t SET body = 'edited' WHERE id = 1;`)
	job := carryTestJobID()
	err := c.Apply(ctx, job, []CarryItem{add, chg}, nil)
	if err == nil || !strings.Contains(err.Error(), "a record changed while Togavsu was bringing records back, so nothing was written") || !strings.Contains(err.Error(), tb) {
		t.Fatalf("error %v", err)
	}
	if got := written(); got != "1:edited,2:two" {
		t.Fatalf("rows %s", got)
	}
	if done, err := c.Committed(ctx, job); err != nil || done {
		t.Fatalf("failed job reads committed: %v %v", done, err)
	}
	// A forced item must still read as the row the admin saw.
	saw := map[string]carryLive{"chg": {row: []string{"1", "edited", `{"a": 1}`}, found: true}}
	exec(`UPDATE carry_test_check.t SET body = 'edited again' WHERE id = 1;`)
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{chg}, saw); err == nil || !strings.Contains(err.Error(), "a record changed") {
		t.Fatalf("error %v", err)
	}
	// A row that appeared under an added item's key fails it too.
	exec(`UPDATE carry_test_check.t SET body = 'one' WHERE id = 1; INSERT INTO carry_test_check.t VALUES (5, 'staff', NULL);`)
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{add, chg}, nil); err == nil || !strings.Contains(err.Error(), "a record changed") {
		t.Fatalf("error %v", err)
	}
	if got := written(); got != "1:one,2:two,5:staff" {
		t.Fatalf("rows %s", got)
	}
	// The restored jsonb was written without the space jsonb reads it with: it still
	// matches, so the job writes.
	exec(`DELETE FROM carry_test_check.t WHERE id = 5;`)
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{add, chg}, nil); err != nil {
		t.Fatal(err)
	}
	if got := written(); got != "1:uno,2:two,5:five" {
		t.Fatalf("rows %s", got)
	}
}

// Deleting a row that a newer row points at would cascade to, or be stopped by, that
// row. The job refuses with nothing written; when the job deletes the child too, it goes
// first and the parent follows.
func TestCarryApplyRefusesPointedDelete(t *testing.T) {
	c, exec := carryTestDB(t)
	exec(`DROP SCHEMA IF EXISTS carry_test_refs CASCADE;
CREATE SCHEMA carry_test_refs;
CREATE TABLE carry_test_refs.account (id text PRIMARY KEY, name text);
CREATE TABLE carry_test_refs.link (id text PRIMARY KEY, account_id text REFERENCES carry_test_refs.account ON DELETE CASCADE);
CREATE TABLE carry_test_refs.node (id integer PRIMARY KEY, parent_id integer REFERENCES carry_test_refs.node ON DELETE CASCADE);
INSERT INTO carry_test_refs.account VALUES ('a1', 'restored'), ('a2', 'other');
INSERT INTO carry_test_refs.link VALUES ('l-new', 'a1');
INSERT INTO carry_test_refs.node VALUES (1, NULL), (2, 1), (3, 1);`)
	t.Cleanup(func() { exec("DROP SCHEMA IF EXISTS carry_test_refs CASCADE;") })
	ctx := context.Background()
	acct := CarryItem{Key: "acct", Table: "carry_test_refs.account", Op: CarryDeleted, KeyColumns: []string{"id"},
		RestoredColumns: []string{"id", "name"}, Restored: []string{"a1", "restored"}}
	add := CarryItem{Key: "add", Table: "carry_test_refs.account", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "name"}, Saved: []string{"a3", "added"}}
	job := carryTestJobID()
	err := c.Apply(ctx, job, []CarryItem{add, acct}, nil)
	if err == nil || !strings.Contains(err.Error(), "a record saved after the restore still points to one being removed, so nothing was written") {
		t.Fatalf("error %v", err)
	}
	if got := carryQuery(t, c, "SELECT (SELECT count(*) FROM carry_test_refs.link) || ':' || (SELECT string_agg(id, ',' ORDER BY id) FROM carry_test_refs.account)"); got[0] != "1:a1,a2" {
		t.Fatalf("rows after the refused delete %q", got)
	}
	if done, err := c.Committed(ctx, job); err != nil || done {
		t.Fatalf("failed job reads committed: %v %v", done, err)
	}
	// With the link chosen for deletion too, the link goes first and then the account.
	link := CarryItem{Key: "link", Table: "carry_test_refs.link", Op: CarryDeleted, KeyColumns: []string{"id"},
		RestoredColumns: []string{"id", "account_id"}, Restored: []string{"l-new", "a1"}}
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{acct, link}, nil); err != nil {
		t.Fatal(err)
	}
	if got := carryQuery(t, c, "SELECT (SELECT count(*) FROM carry_test_refs.link) || ':' || (SELECT string_agg(id, ',' ORDER BY id) FROM carry_test_refs.account)"); got[0] != "0:a2" {
		t.Fatalf("rows after the delete %q", got)
	}
	// A table that points at itself: deleting a node and one child, while another child
	// stays, is refused; deleting the node and both children goes through.
	node := func(id, parent string) CarryItem {
		return CarryItem{Key: "n" + id, Table: "carry_test_refs.node", Op: CarryDeleted, KeyColumns: []string{"id"},
			RestoredColumns: []string{"id", "parent_id"}, Restored: []string{id, parent}}
	}
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{node("1", CarryNull), node("2", "1")}, nil); err == nil || !strings.Contains(err.Error(), "still points to one being removed") {
		t.Fatalf("error %v", err)
	}
	if err := c.Apply(ctx, carryTestJobID(), []CarryItem{node("1", CarryNull), node("2", "1"), node("3", "1")}, nil); err != nil {
		t.Fatal(err)
	}
	if got := carryQuery(t, c, "SELECT count(*) FROM carry_test_refs.node"); got[0] != "0" {
		t.Fatalf("nodes left %q", got)
	}
}
