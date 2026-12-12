package modules_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// A restore loads the dump as the core's login with no owners or grants, so the
// module's schema and tables come back owned by the core and its login loses its
// grants on core. The core gives them back at start, before any module starts, and
// the module can read and write again.
func TestPGModuleLoginGetsItsSchemaBackAfterARestore(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	dep := e.rt.Last("matter-clock")
	role := dep.Secrets["togavsu_db_role"]
	mdb := e.moduleDB(role, dep.Secrets["togavsu_db_password"])
	if err := matterclock.SetTarget(e.ctx, mdb, string(e.open.ID), 120, "before", time.Now()); err != nil {
		t.Fatal(err)
	}
	// The module makes more kinds of objects through its login.
	for _, st := range []string{
		`CREATE TYPE mood AS ENUM ('calm', 'busy')`,
		`CREATE DOMAIN tenths AS INTEGER CHECK (VALUE >= 0)`,
		`CREATE TABLE serials (id SERIAL PRIMARY KEY, m mood, t tenths)`,
		`CREATE VIEW target_count AS SELECT COUNT(*) AS n FROM matter_targets`,
		`CREATE FUNCTION two() RETURNS INTEGER LANGUAGE sql AS 'SELECT 2'`,
	} {
		if _, err := mdb.ExecContext(e.ctx, st); err != nil {
			t.Fatalf("%s: %v", st, err)
		}
	}
	// What a restore leaves: every module object owned by the core, no grants.
	schema := modules.SchemaFor("matter-clock")
	q := `"` + role + `"`
	for _, st := range []string{
		`REASSIGN OWNED BY ` + q + ` TO CURRENT_USER`,
		`REVOKE USAGE ON SCHEMA core FROM ` + q,
		`REVOKE REFERENCES (id) ON core.matters FROM ` + q,
	} {
		if _, err := e.app.Pool.ExecContext(e.ctx, st); err != nil {
			t.Fatalf("%s: %v", st, err)
		}
	}
	if err := matterclock.SetTarget(e.ctx, mdb, string(e.open.ID), 130, "lost", time.Now()); err == nil {
		t.Fatalf("the module login still writes after losing its grants: %v", err)
	}

	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	if err := matterclock.SetTarget(e.ctx, mdb, string(e.open.ID), 140, "after", time.Now()); err != nil {
		t.Fatalf("the module login can't write after the core started: %v", err)
	}
	var n int
	if err := mdb.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM matter_targets`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("the module login can't read its rows: %d %v", n, err)
	}
	if n := e.count(`SELECT
		  (SELECT COUNT(*) FROM pg_class c JOIN pg_namespace s ON s.oid = c.relnamespace
		    WHERE s.nspname = $1 AND pg_get_userbyid(c.relowner) <> $2)
		+ (SELECT COUNT(*) FROM pg_proc p JOIN pg_namespace s ON s.oid = p.pronamespace
		    WHERE s.nspname = $1 AND pg_get_userbyid(p.proowner) <> $2)
		+ (SELECT COUNT(*) FROM pg_type y JOIN pg_namespace s ON s.oid = y.typnamespace
		    WHERE s.nspname = $1 AND pg_get_userbyid(y.typowner) <> $2)
		+ (SELECT COUNT(*) FROM pg_namespace WHERE nspname = $1 AND pg_get_userbyid(nspowner) <> $2)`, schema, role); n != 0 {
		t.Fatalf("%d module objects are still owned by the core", n)
	}
	for _, st := range []string{`INSERT INTO serials (m, t) VALUES ('busy', 3)`, `SELECT two()`, `SELECT n FROM target_count`} {
		if _, err := mdb.ExecContext(e.ctx, st); err != nil {
			t.Fatalf("%s as the module login: %v", st, err)
		}
	}
	// Its login still can't read core tables.
	if err := mdb.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM core.matters`).Scan(&n); pgCode(err) != "42501" {
		t.Fatalf("the module login reads core matters: %v", err)
	}
	// A second start changes nothing.
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
}

// A restore onto another server brings the module's schema back without its login,
// since logins live outside the database. The core makes the login again at start,
// with the password the module's record holds, and the module reads and writes.
func TestPGModuleLoginIsMadeAgainOnAServerWithoutIt(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	dep := e.rt.Last("matter-clock")
	role := dep.Secrets["togavsu_db_role"]
	mdb := e.moduleDB(role, dep.Secrets["togavsu_db_password"])
	if err := matterclock.SetTarget(e.ctx, mdb, string(e.open.ID), 120, "before", time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = mdb.Close()
	q := `"` + role + `"`
	for _, st := range []string{
		`REASSIGN OWNED BY ` + q + ` TO CURRENT_USER`,
		`DROP OWNED BY ` + q,
		`DROP ROLE ` + q,
	} {
		if _, err := e.app.Pool.ExecContext(e.ctx, st); err != nil {
			t.Fatalf("%s: %v", st, err)
		}
	}
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	mdb = e.moduleDB(role, dep.Secrets["togavsu_db_password"])
	if err := matterclock.SetTarget(e.ctx, mdb, string(e.open.ID), 140, "after", time.Now()); err != nil {
		t.Fatalf("the module login can't write after the core started: %v", err)
	}
	var n int
	if err := mdb.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM matter_targets`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("the module login reads %d rows: %v", n, err)
	}
	if err := mdb.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM core.matters`).Scan(&n); pgCode(err) != "42501" {
		t.Fatalf("the module login reads core matters: %v", err)
	}
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
}

// An uninstall that deletes data works on a supervisor from before module data
// when the module keeps no data folder.
func TestPGUninstallOnASupervisorFromBeforeModuleData(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	e.rt.RemoveDataFail = fmt.Errorf("synthetic: %w", modules.ErrSupervisorTooOld)
	r := e.do("POST", "/api/v1/modules/matter-clock/uninstall", map[string]any{"data": "delete", "confirmation": "matter-clock"}, e.as("admin")...)
	if r.code != http.StatusOK || e.schemaExists("matter-clock") {
		t.Fatalf("uninstall of a module with no data folder: %d %s", r.code, r.body)
	}
}

// A module that keeps a data folder keeps its data on a supervisor from before
// module data, and the admin is told to update.
func TestPGUninstallKeepsFilesOnASupervisorFromBeforeModuleData(t *testing.T) {
	f := newEnv(t)
	raw := f.build(func(m map[string][]byte) {
		m[modules.ManifestFile] = []byte(withContainer(string(m[modules.ManifestFile]), "  data_dir: /var/lib/clock\n  quiesce: /quiesce\n"))
	})
	if r := f.do("POST", "/api/v1/modules", raw, f.as("admin")...); r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	f.approveAll("matter-clock")
	f.backups.ModuleData = []string{"matter-clock"}
	f.rt.RemoveDataFail = fmt.Errorf("synthetic: %w", modules.ErrSupervisorTooOld)
	r := f.do("POST", "/api/v1/modules/matter-clock/uninstall", map[string]any{"data": "delete", "confirmation": "matter-clock"}, f.as("admin")...)
	if r.code != http.StatusConflict || !strings.Contains(r.body, "needs an update") {
		t.Fatalf("uninstall of a module with files on an older supervisor: %d %s", r.code, r.body)
	}
	if !f.schemaExists("matter-clock") {
		t.Fatal("the module's rows went while its files were kept")
	}
}

// Logins live outside the database a restore replaces, so after a restore one can
// disagree with the module's record. The core sets each login to the record at
// start: a module the restored record has enabled signs in with the password that
// record holds, and one it has disabled can't sign in at all.
func TestPGModuleLoginFollowsTheRestoredRecord(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	dep := e.rt.Last("matter-clock")
	role := dep.Secrets["togavsu_db_role"]
	password := dep.Secrets["togavsu_db_password"]
	canLogin := func() bool {
		return e.count(`SELECT COUNT(*) FROM pg_roles WHERE rolname = $1 AND rolcanlogin`, role) == 1
	}
	// An enabled backup restored over a disabled copy: the login is off and has a
	// password from after the backup.
	q := `"` + role + `"`
	if _, err := e.app.Pool.ExecContext(e.ctx, `ALTER ROLE `+q+` NOLOGIN PASSWORD 'set after the backup'`); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	if !canLogin() {
		t.Fatal("the login of a module the record has enabled can't sign in")
	}
	mdb := e.moduleDB(role, password)
	var one int
	if err := mdb.QueryRowContext(e.ctx, `SELECT 1`).Scan(&one); err != nil {
		t.Fatalf("the module can't sign in with the password its record holds: %v", err)
	}
	// A disabled backup restored over an enabled copy: the login is still on.
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET enabled = 0, status = $1 WHERE id = 'matter-clock'`, modules.StatusDisabled); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	if canLogin() {
		t.Fatal("the login of a module the record has disabled can still sign in")
	}
}
