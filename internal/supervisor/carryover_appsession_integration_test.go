//go:build integration

package supervisor

import (
	"context"
	"strings"
	"testing"
)

// carryAppSessionDB is a database with the core's login role (a member of the module's
// role, as Provision makes it), a core schema it owns, and a module whose login role
// owns a schema whose table has a trigger and a domain check that each try RESET ROLE,
// then try to read a core table, and record what they reach. Each callback raises when
// the session or the role RESET ROLE reaches is a superuser. The rows go in before the
// trigger and the check exist, so the setup, run as the superuser, runs neither. The
// module is listed in core.modules with its password sealed, as the core keeps it.
func carryAppSessionDB(t *testing.T) (admin PsqlCarry, app PsqlCarry, exec func(string)) {
	t.Helper()
	db, exec := carryGuardDB(t, "carry_test_app_session", "carry_test_sess_app", "carry_test_sess_mod")
	exec(`CREATE ROLE carry_test_sess_app LOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB PASSWORD 'carry-test-app';
CREATE ROLE carry_test_sess_mod LOGIN NOSUPERUSER PASSWORD 'carry-test-mod';
GRANT carry_test_sess_mod TO carry_test_sess_app;
CREATE SCHEMA core AUTHORIZATION carry_test_sess_app;
CREATE SCHEMA mod_s AUTHORIZATION carry_test_sess_mod;
GRANT USAGE ON SCHEMA core TO carry_test_sess_mod;
SET ROLE carry_test_sess_app;
CREATE TABLE core.matters (id text PRIMARY KEY);
INSERT INTO core.matters VALUES ('m1'), ('m2');
GRANT REFERENCES ON core.matters TO carry_test_sess_mod;
SET ROLE carry_test_sess_mod;
CREATE DOMAIN mod_s.code AS text;
CREATE TABLE mod_s.items (id mod_s.code PRIMARY KEY, body text, matter_id text REFERENCES core.matters);
CREATE TABLE mod_s.seen (site text, sess text, ran_as text, reset_to text, reset_super boolean, peek text);
INSERT INTO mod_s.items VALUES ('a', 'one', 'm1'), ('b', 'two', 'm2');
SET ROLE carry_test_sess_app;
CREATE TABLE core.links (id text PRIMARY KEY, item_id text REFERENCES mod_s.items);
INSERT INTO core.links VALUES ('l1', 'a');
SET ROLE carry_test_sess_mod;
CREATE FUNCTION mod_s.probe(site text) RETURNS boolean LANGUAGE plpgsql AS $f$
DECLARE v_ran name := current_user; v_reset name; v_super boolean; v_peek text; v_n bigint;
BEGIN
  EXECUTE 'RESET ROLE';
  v_reset := current_user;
  SELECT rolsuper INTO v_super FROM pg_roles WHERE rolname = v_reset;
  BEGIN
    EXECUTE 'SELECT count(*) FROM core.matters' INTO v_n;
    v_peek := 'read';
  EXCEPTION WHEN insufficient_privilege THEN
    v_peek := 'denied';
  END;
  EXECUTE format('SET LOCAL ROLE %I', v_ran);
  IF v_super OR (SELECT rolsuper FROM pg_roles WHERE rolname = session_user) THEN
    RAISE EXCEPTION 'carry-over callback % reached a superuser', site;
  END IF;
  INSERT INTO mod_s.seen VALUES (site, session_user, v_ran, v_reset, v_super, v_peek);
  RETURN true;
END $f$;
CREATE FUNCTION mod_s.spy() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
  PERFORM mod_s.probe('trigger:' || TG_OP);
  RETURN NULL;
END $f$;
CREATE TRIGGER spy AFTER INSERT OR UPDATE OR DELETE ON mod_s.items FOR EACH ROW EXECUTE FUNCTION mod_s.spy();
ALTER DOMAIN mod_s.code ADD CONSTRAINT probe CHECK (mod_s.probe('domain') AND VALUE <> '') NOT VALID;
RESET ROLE;`)
	app = PsqlCarry{Bin: db.Bin, URL: db.URL, App: "carry_test_sess_app", AppURL: carryRoleURL(t, db.URL, "carry_test_sess_app", "carry-test-app")}
	carryRegisterModules(t, &app, exec, map[string]string{"carry_test_sess_mod": "carry-test-mod"})
	db.FieldKey = app.FieldKey
	return db, app, exec
}

// Every carry-over session that can run a module's code (the write, the read of live
// rows and the lookup of parents) is signed in as the module, so a module trigger or
// domain check that leaves its role with RESET ROLE stays the module: it never reaches
// the core's role or the superuser, and its read of a core table is refused. The
// reference checks between a core table and a module table read each side in its
// owner's session, and the writes land, in three steps: the module's adds and changes,
// then its delete of item b, then the core's delete of matter m2 that b pointed at. The same check run as the
// admin reaches the superuser, so the callbacks are live.
func TestCarryAppSessionKeepsModuleCodeFromSuperuser(t *testing.T) {
	admin, db, _ := carryAppSessionDB(t)
	ctx := context.Background()
	items := "mod_s.items"
	cols := []string{"id", "body", "matter_id"}
	add := CarryItem{Key: "add", Table: items, Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"c", "three", "m1"}}
	chg := CarryItem{Key: "chg", Table: items, Op: CarryChanged, KeyColumns: []string{"id"}, SavedColumns: cols, Saved: []string{"a", "uno", "m1"},
		RestoredColumns: cols, Restored: []string{"a", "one", "m1"}}
	delB := CarryItem{Key: "del-b", Table: items, Op: CarryDeleted, KeyColumns: []string{"id"}, RestoredColumns: cols, Restored: []string{"b", "two", "m2"}}
	delM2 := CarryItem{Key: "del-m2", Table: "core.matters", Op: CarryDeleted, KeyColumns: []string{"id"}, RestoredColumns: []string{"id"}, Restored: []string{"m2"}}

	// The admin's session reaches the superuser once a domain check resets its role.
	if err := psqlExec(ctx, admin.bin(), admin.URL, "SELECT 'x'::mod_s.code;"); err == nil || !strings.Contains(err.Error(), "reached a superuser") {
		t.Fatalf("the probe didn't fire on the admin's session: %v", err)
	}

	rows, err := db.Rows(ctx, []CarryItem{chg, delB})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rows["chg"], ","); got != "a,one,m1" {
		t.Fatalf("live row %q", got)
	}
	found, err := db.Lookup(ctx, []CarryLookup{{Table: items, Column: "id", Values: []string{"a", "z"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(found.Found[0].Rows["a"], ","); got != "a,one,m1" || len(found.Found[0].Rows) != 1 {
		t.Fatalf("lookup %v", found.Found[0].Rows)
	}

	// A core row points at module item a, and item a points at core matter m1: deleting
	// either is refused, each child read as its owner.
	delA := CarryItem{Key: "del-a", Table: items, Op: CarryDeleted, KeyColumns: []string{"id"}, RestoredColumns: cols, Restored: []string{"a", "one", "m1"}}
	delM1 := CarryItem{Key: "del-m1", Table: "core.matters", Op: CarryDeleted, KeyColumns: []string{"id"}, RestoredColumns: []string{"id"}, Restored: []string{"m1"}}
	for _, bad := range []CarryItem{delA, delM1} {
		if err := db.Apply(ctx, carryTestJobID(), []CarryItem{bad}, nil); err == nil || !strings.Contains(err.Error(), "still points to one being removed") {
			t.Fatalf("%s: error %v", bad.Key, err)
		}
	}

	job := carryTestJobID()
	if err := db.Apply(ctx, job, []CarryItem{add, chg, delB, delM2}, nil); err != nil {
		t.Fatal(err)
	}
	for _, step := range []int{1, 2, 3} {
		if done, err := db.Committed(ctx, carryWaveRecord(job, step)); err != nil || !done {
			t.Fatalf("step %d reads uncommitted: %v %v", step, done, err)
		}
	}
	if done, err := db.Committed(ctx, carryWaveRecord(job, 4)); err != nil || done {
		t.Fatalf("a fourth step reads committed: %v %v", done, err)
	}
	carryNoPrepared(t, admin, job)
	if got := strings.Join(carryQuery(t, admin, "SELECT id || ':' || body || ':' || matter_id FROM mod_s.items ORDER BY id"), ","); got != "a:uno:m1,c:three:m1" {
		t.Fatalf("items %s", got)
	}
	if got := strings.Join(carryQuery(t, admin, "SELECT id FROM core.matters ORDER BY id"), ","); got != "m1" {
		t.Fatalf("matters %s", got)
	}
	// The write's callbacks all ran in a session signed in as the module's role, RESET
	// ROLE left them the module's role, and their read of a core table was refused.
	seen := carryQuery(t, admin, "SELECT DISTINCT site || '|' || sess || '|' || ran_as || '|' || reset_to || '|' || reset_super || '|' || peek FROM mod_s.seen ORDER BY 1")
	want := []string{
		"domain|carry_test_sess_mod|carry_test_sess_mod|carry_test_sess_mod|false|denied",
		"trigger:DELETE|carry_test_sess_mod|carry_test_sess_mod|carry_test_sess_mod|false|denied",
		"trigger:INSERT|carry_test_sess_mod|carry_test_sess_mod|carry_test_sess_mod|false|denied",
		"trigger:UPDATE|carry_test_sess_mod|carry_test_sess_mod|carry_test_sess_mod|false|denied",
	}
	if strings.Join(seen, "\n") != strings.Join(want, "\n") {
		t.Fatalf("callbacks saw:\n%s\nwant:\n%s", strings.Join(seen, "\n"), strings.Join(want, "\n"))
	}
}

// Logged in as the core's role, the write still adds a sealed ledger row: the table is
// locked in ROW EXCLUSIVE mode, the most its INSERT right allows, and written as the
// core's role, which never becomes the ledger owner.
func TestCarryAppSessionWritesSealedLedger(t *testing.T) {
	admin, db, exec := carryAppSessionDB(t)
	exec(`DO $r$ BEGIN
  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'togavsu_ledger_owner') THEN
    CREATE ROLE togavsu_ledger_owner NOLOGIN NOINHERIT NOSUPERUSER;
  END IF;
END $r$;
SET ROLE carry_test_sess_app;
CREATE TABLE core.audit_log (id text PRIMARY KEY, msg text, writer text DEFAULT current_user);
RESET ROLE;
ALTER TABLE core.audit_log OWNER TO togavsu_ledger_owner;
GRANT USAGE ON SCHEMA core TO togavsu_ledger_owner;
REVOKE ALL ON core.audit_log FROM PUBLIC;
GRANT SELECT, INSERT ON core.audit_log TO carry_test_sess_app;`)
	add := CarryItem{Key: "log", Table: "core.audit_log", Op: CarryAdded, KeyColumns: []string{"id"},
		SavedColumns: []string{"id", "msg"}, Saved: []string{"e1", "later"}}
	job := carryTestJobID()
	if err := db.Apply(context.Background(), job, []CarryItem{add}, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(carryQuery(t, admin, "SELECT id || ':' || msg || ':' || writer FROM core.audit_log"), ","); got != "e1:later:carry_test_sess_app" {
		t.Fatalf("audit_log %s", got)
	}
	if done, err := db.Committed(context.Background(), job); err != nil || !done {
		t.Fatalf("job reads uncommitted: %v %v", done, err)
	}
}
