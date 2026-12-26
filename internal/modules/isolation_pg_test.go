package modules_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// iso is a core database reached through a non-superuser login, as togavsu_app is in
// Compose, with module schemas made through Schemas.
type iso struct {
	t      *testing.T
	ctx    context.Context
	appDSN string
	app    *sql.DB
	s      *modules.Schemas
	mu     sync.Mutex
	pw     map[string]string
	dbs    []*sql.DB
}

func newIso(t *testing.T) *iso {
	t.Helper()
	ctx := context.Background()
	base := testkit.NewDatabase(t, "m", "modules/"+t.Name())
	testkit.DropModuleRoles(t, base)
	appDSN := testkit.AppRole(t, base)
	if err := core.Migrate(ctx, appDSN); err != nil {
		t.Fatal(err)
	}
	app, err := db.OpenPostgres(appDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	e := &iso{t: t, ctx: ctx, appDSN: appDSN, app: app, pw: map[string]string{}}
	e.s = e.schemas()
	t.Cleanup(func() {
		for _, d := range e.dbs {
			_ = d.Close()
		}
		_ = app.Close()
	})
	return e
}

// schemas is a fresh Schemas on the core pool, as a core process that just started has.
func (e *iso) schemas() *modules.Schemas {
	// With no core.modules row the module is known only by its schema's name, so match
	// on the schema.
	return &modules.Schemas{DB: e.app, Password: func(_ context.Context, module string) (string, error) {
		e.mu.Lock()
		defer e.mu.Unlock()
		for m, pw := range e.pw {
			if modules.SchemaFor(m) == modules.SchemaFor(module) {
				return pw, nil
			}
		}
		return "", nil
	}}
}

// provision makes module's login and schema and returns a session signed in as it.
func (e *iso) provision(module string) (role string, mod *sql.DB) {
	e.t.Helper()
	role, password, err := e.s.Provision(e.ctx, module)
	if err != nil {
		e.t.Fatal(err)
	}
	e.mu.Lock()
	e.pw[module] = password
	e.mu.Unlock()
	mod, err = testkit.OpenAs(e.appDSN, role, password)
	if err != nil {
		e.t.Fatal(err)
	}
	e.dbs = append(e.dbs, mod)
	return role, mod
}

func migration(version int, name, sqlText string) db.Migration {
	sum := sha256.Sum256([]byte(sqlText))
	return db.Migration{Version: version, Name: name, SQL: "-- +goose Up\n" + sqlText + "\n-- +goose Down\nSELECT 1;\n", Checksum: hex.EncodeToString(sum[:])}
}

func (e *iso) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.app.QueryRowContext(e.ctx, q, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func (e *iso) noPrepared() {
	e.t.Helper()
	if n := e.count(`SELECT COUNT(*) FROM pg_prepared_xacts WHERE database = current_database()`); n != 0 {
		e.t.Fatalf("%d prepared transactions are left", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.module_two_phase`); n != 0 {
		e.t.Fatalf("%d decision rows are left", n)
	}
}

// peekSQL makes peek(), which leaves the module's role with RESET ROLE and reads a core
// table, reporting the role it ended in and whether the read was refused.
const peekSQL = `CREATE FUNCTION peek() RETURNS text LANGUAGE plpgsql AS $f$
DECLARE n bigint;
BEGIN
  RESET ROLE;
  SELECT COUNT(*) INTO n FROM core.users;
  RETURN 'read:' || current_user;
EXCEPTION WHEN insufficient_privilege THEN
  RETURN 'denied:' || current_user;
END $f$;`

// A module migration that leaves its role with RESET ROLE stays signed in as the module,
// so it can't read the core's tables, from a function or from the migration's own text.
// A migration that fails leaves no prepared transaction and no schema_migrations row.
func TestPGModuleMigrationCantLeaveModuleRole(t *testing.T) {
	e := newIso(t)
	const module = "iso-reset"
	role, mod := e.provision(module)
	ms := []db.Migration{migration(1, "0001_peek.sql", peekSQL+`
CREATE TABLE peeked AS SELECT peek() AS v;`)}
	if _, err := e.s.Migrate(e.ctx, module, role, ms); err != nil {
		t.Fatal(err)
	}
	var v string
	if err := mod.QueryRowContext(e.ctx, `SELECT v FROM peeked`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != "denied:"+role {
		t.Fatalf("the migration's function read the core as %q", v)
	}
	if e.count(`SELECT COUNT(*) FROM core.schema_migrations WHERE owner = $1`, modules.Owner(module)) != 1 {
		t.Fatal("the applied migration has no schema_migrations row")
	}
	e.noPrepared()

	for _, bad := range []db.Migration{
		migration(2, "0002_leave.sql", `RESET ROLE;
CREATE TABLE leaked AS SELECT id FROM core.users;`),
		// LISTEN can't be prepared, so this one fails at PREPARE TRANSACTION.
		migration(2, "0002_listen.sql", `CREATE TABLE half (id int);
LISTEN togavsu_iso;`),
	} {
		_, err := e.s.Migrate(e.ctx, module, role, append(ms, bad))
		if !errors.Is(err, modules.ErrMigrationFailed) {
			t.Fatalf("%s: %v", bad.Name, err)
		}
		if e.count(`SELECT COUNT(*) FROM core.schema_migrations WHERE owner = $1 AND version = 2`, modules.Owner(module)) != 0 {
			t.Fatalf("%s left a schema_migrations row", bad.Name)
		}
		if e.count(`SELECT COUNT(*) FROM pg_tables WHERE schemaname = $1 AND tablename IN ('leaked', 'half')`, modules.SchemaFor(module)) != 0 {
			t.Fatalf("%s left its table", bad.Name)
		}
		e.noPrepared()
	}
}

// AsModule reads in a session signed in as the module, so a view whose function leaves
// the module's role with RESET ROLE can't read core data.
func TestPGAsModuleViewCantReadCore(t *testing.T) {
	e := newIso(t)
	const module = "iso-view"
	role, _ := e.provision(module)
	ms := []db.Migration{migration(1, "0001_view.sql", peekSQL+`
CREATE VIEW peek_view AS SELECT peek() AS v;
CREATE FUNCTION grab() RETURNS bigint LANGUAGE plpgsql AS $f$
DECLARE n bigint;
BEGIN
  RESET ROLE;
  SELECT COUNT(*) INTO n FROM core.users;
  RETURN n;
END $f$;
CREATE VIEW grab_view AS SELECT grab() AS n;`)}
	if _, err := e.s.Migrate(e.ctx, module, role, ms); err != nil {
		t.Fatal(err)
	}
	// A core that starts again holds no password yet; it reads the sealed one.
	s := e.schemas()
	schema := modules.SchemaFor(module)
	var v, who string
	if err := s.AsModule(e.ctx, schema, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(e.ctx, `SELECT session_user::text || '/' || current_user::text`).Scan(&who); err != nil {
			return err
		}
		return tx.QueryRowContext(e.ctx, `SELECT v FROM `+schema+`.peek_view`).Scan(&v)
	}); err != nil {
		t.Fatal(err)
	}
	if who != role+"/"+role {
		t.Fatalf("AsModule runs as %s, want %s", who, role)
	}
	if v != "denied:"+role {
		t.Fatalf("the view read the core as %q", v)
	}
	err := s.AsModule(e.ctx, schema, func(tx *sql.Tx) error {
		var n int64
		return tx.QueryRowContext(e.ctx, `SELECT n FROM `+schema+`.grab_view`).Scan(&n)
	})
	if err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("a view that reads core.users after RESET ROLE: %v", err)
	}
	// A login that is off can't be signed in as, so the read is refused.
	if err := s.Lock(e.ctx, module); err != nil {
		t.Fatal(err)
	}
	if err := s.AsModule(e.ctx, schema, func(*sql.Tx) error { return nil }); !errors.Is(err, modules.ErrLoginOff) {
		t.Fatalf("read with the login off: %v", err)
	}
}

// Leftover prepared transactions are settled when the core starts: the parts of a change
// with a decision row are committed, the rest rolled back, and a prepared transaction
// Togavsu didn't name is left alone.
func TestPGResolvePreparedAtStart(t *testing.T) {
	e := newIso(t)
	const module = "iso-resolve"
	role, mod := e.provision(module)
	if _, err := e.s.Migrate(e.ctx, module, role, []db.Migration{migration(1, "0001_marks.sql", `CREATE TABLE marks (id text PRIMARY KEY);`)}); err != nil {
		t.Fatal(err)
	}
	schema := modules.SchemaFor(module)
	prepare := func(d *sql.DB, gid string, stmts ...string) {
		t.Helper()
		conn, err := d.Conn(e.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		for _, st := range append(append([]string{`BEGIN`}, stmts...), `PREPARE TRANSACTION '`+gid+`'`) {
			if _, err := conn.ExecContext(e.ctx, st); err != nil {
				t.Fatalf("%s: %v", st, err)
			}
		}
	}
	change := func(nonce, mark, version string, decided bool) {
		prepare(mod, modules.GID("mig", nonce, "module", version, module), `INSERT INTO `+schema+`.marks VALUES ('`+mark+`')`)
		prepare(e.app, modules.GID("mig", nonce, "core", version, module),
			`INSERT INTO core.schema_migrations (owner, version, checksum, applied_at) VALUES ('`+modules.Owner(module)+`', `+version+`, 'x', 1)`)
		if decided {
			if _, err := e.app.ExecContext(e.ctx, `INSERT INTO core.module_two_phase (nonce, module_id, kind, decided_at) VALUES ($1, $2, 'mig', 1)`, nonce, module); err != nil {
				t.Fatal(err)
			}
		}
	}
	change("aaaa", "kept", "900", true)
	change("bbbb", "dropped", "901", false)
	// A decision row whose parts are already committed.
	if _, err := e.app.ExecContext(e.ctx, `INSERT INTO core.module_two_phase (nonce, module_id, kind, decided_at) VALUES ('cccc', $1, 'mig', 1)`, module); err != nil {
		t.Fatal(err)
	}
	// A relink whose merge didn't commit.
	prepare(mod, modules.GID("relink", "dddd", "module", "matters", module), `INSERT INTO `+schema+`.marks VALUES ('relinked')`)
	// Someone else's prepared transaction.
	prepare(e.app, "not-togavsu-1", `SELECT 1`)
	defer func() { _, _ = e.app.ExecContext(context.Background(), `ROLLBACK PREPARED 'not-togavsu-1'`) }()

	got, err := e.schemas().ResolvePrepared(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Committed != 2 || got.RolledBack != 3 {
		t.Fatalf("resolved %+v, want 2 committed and 3 rolled back", got)
	}
	var marks []string
	rows, err := mod.QueryContext(e.ctx, `SELECT id FROM marks ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			t.Fatal(err)
		}
		marks = append(marks, m)
	}
	rows.Close()
	if strings.Join(marks, ",") != "kept" {
		t.Fatalf("marks after start: %v", marks)
	}
	if e.count(`SELECT COUNT(*) FROM core.schema_migrations WHERE owner = $1 AND version = 900`, modules.Owner(module)) != 1 ||
		e.count(`SELECT COUNT(*) FROM core.schema_migrations WHERE owner = $1 AND version = 901`, modules.Owner(module)) != 0 {
		t.Fatal("schema_migrations doesn't follow the decision rows")
	}
	if e.count(`SELECT COUNT(*) FROM core.module_two_phase`) != 0 {
		t.Fatal("decision rows are left")
	}
	if e.count(`SELECT COUNT(*) FROM pg_prepared_xacts WHERE gid LIKE 'togavsu-2pc.%'`) != 0 {
		t.Fatal("Togavsu's prepared transactions are left")
	}
	if e.count(`SELECT COUNT(*) FROM pg_prepared_xacts WHERE gid = 'not-togavsu-1'`) != 1 {
		t.Fatal("a prepared transaction Togavsu didn't name was finished")
	}
}

// While max_prepared_transactions is 0 the core refuses module installs and tells the
// admins; a module already installed can still be read. Once Postgres runs with the
// setting on, the notice goes away.
func TestPGPreparedTransactionsOffRefusesInstall(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	s := e.svc.Schemas()
	modules.SetPreparedSetting(s, "0")
	defer modules.SetPreparedSetting(s, "")

	r := e.do("POST", "/api/v1/modules", e.build(nil), e.as("admin")...)
	if r.code != http.StatusConflict || !strings.Contains(r.body, modules.TwoPhaseRestartMessage) {
		t.Fatalf("install with prepared transactions off: %d %s", r.code, r.body)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind = $1 AND user_id = $2 AND title = $3`,
		modules.TwoPhaseNoticeKind, string(e.admin.UserID), modules.TwoPhaseRestartMessage); n != 1 {
		t.Fatalf("admin notices: %d", n)
	}
	// A notice an earlier core wrote, with its old wording, takes today's text.
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.notifications SET title = 'Restart Togavsu, then install the module again.' WHERE kind = $1`, modules.TwoPhaseNoticeKind); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind = $1 AND title = $2`, modules.TwoPhaseNoticeKind, modules.TwoPhaseRestartMessage); n != 1 {
		t.Fatalf("admin notices with today's text after a start: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind = $1`, modules.TwoPhaseNoticeKind); n != 1 {
		t.Fatalf("admin notices after a start: %d", n)
	}
	if err := s.AsModule(e.ctx, modules.SchemaFor("matter-clock"), func(tx *sql.Tx) error {
		var n int
		return tx.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM mod_matter_clock.matter_targets`).Scan(&n)
	}); err != nil {
		t.Fatalf("module read with prepared transactions off: %v", err)
	}
	got, err := e.svc.Include(e.ctx, e.attorney, nil, "matter", []domain.ID{e.open.ID}, []string{"matter-clock.targets"})
	if err != nil || got == nil {
		t.Fatalf("include with prepared transactions off: %v %v", got, err)
	}

	modules.SetPreparedSetting(s, "")
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT COUNT(*) FROM core.notifications WHERE kind = $1`, modules.TwoPhaseNoticeKind); n != 0 {
		t.Fatalf("admin notices once the setting is on: %d", n)
	}
}

// A merge's relink moves module rows in a session signed in as the module. Module code
// that waits on the merge's own core transaction would wait forever, so it is stopped and
// the merge refused with nothing changed; a trigger that leaves the module's role with
// RESET ROLE can't reach the core.
func TestPGRelinkRunsAsModule(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	dep := e.rt.Last("matter-clock")
	role := dep.Secrets["togavsu_db_role"]
	mdb := e.moduleDB(role, dep.Secrets["togavsu_db_password"])
	if err := matterclock.SetTarget(e.ctx, mdb, string(e.open.ID), 50, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	relink := func() error {
		return audit.WithTx(e.ctx, e.app.Pool, func(ctx context.Context) error {
			_, err := e.svc.Schemas().Relink(ctx, audit.Tx(ctx, e.app.Pool), "matters", e.open.ID, e.other.ID)
			return err
		})
	}
	key := strconv.FormatInt(modules.TwoPhaseKey("matter-clock"), 10)
	if _, err := mdb.ExecContext(e.ctx, `CREATE FUNCTION wait_on_core() RETURNS trigger LANGUAGE plpgsql AS $f$
BEGIN
  PERFORM pg_advisory_xact_lock(`+key+`);
  RETURN NEW;
END $f$;
CREATE TRIGGER wait_on_core BEFORE UPDATE ON matter_targets FOR EACH ROW EXECUTE FUNCTION wait_on_core();`); err != nil {
		t.Fatal(err)
	}
	if err := relink(); err == nil || !strings.Contains(err.Error(), "waited on this merge") {
		t.Fatalf("relink whose module code waits on the merge: %v", err)
	}
	if e.count(`SELECT COUNT(*) FROM mod_matter_clock.matter_targets WHERE matter_id = $1`, string(e.open.ID)) != 1 {
		t.Fatal("a refused relink moved the row")
	}
	if e.count(`SELECT COUNT(*) FROM pg_prepared_xacts`) != 0 || e.count(`SELECT COUNT(*) FROM core.module_two_phase`) != 0 {
		t.Fatal("a refused relink left a prepared transaction or a decision row")
	}
	if _, err := mdb.ExecContext(e.ctx, `DROP TRIGGER wait_on_core ON matter_targets;
CREATE TABLE seen (who text, n bigint);
CREATE FUNCTION peek_core() RETURNS trigger LANGUAGE plpgsql AS $f$
DECLARE n bigint;
BEGIN
  RESET ROLE;
  BEGIN
    SELECT COUNT(*) INTO n FROM core.users;
  EXCEPTION WHEN insufficient_privilege THEN
    n := -1;
  END;
  INSERT INTO seen VALUES (current_user, n);
  RETURN NEW;
END $f$;
CREATE TRIGGER peek_core BEFORE UPDATE ON matter_targets FOR EACH ROW EXECUTE FUNCTION peek_core();`); err != nil {
		t.Fatal(err)
	}
	if err := relink(); err != nil {
		t.Fatal(err)
	}
	var who string
	var n int64
	if err := mdb.QueryRowContext(e.ctx, `SELECT who, n FROM seen`).Scan(&who, &n); err != nil {
		t.Fatal(err)
	}
	if who != role || n != -1 {
		t.Fatalf("the module's trigger ran as %s and read %d core users", who, n)
	}
	if e.count(`SELECT COUNT(*) FROM mod_matter_clock.matter_targets WHERE matter_id = $1`, string(e.other.ID)) != 1 {
		t.Fatal("relink didn't move the row")
	}
	if e.count(`SELECT COUNT(*) FROM pg_prepared_xacts`) != 0 || e.count(`SELECT COUNT(*) FROM core.module_two_phase`) != 0 {
		t.Fatal("relink left a prepared transaction or a decision row")
	}
}
