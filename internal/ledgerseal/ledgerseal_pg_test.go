package ledgerseal

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sync"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// The seal runs at the first start of every core, and the ledger owner and writer roles are
// shared by every database on the server. Several cores (or test packages) starting at once
// on one server must all seal cleanly, both when they race to create the roles and when they
// race to harden an owner that has the wrong attributes. The script runs here against role
// names nobody else uses, so the first round starts with no roles at all.
func TestPostgresScriptConcurrentFromFreshRoles(t *testing.T) {
	raw := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("TOGAVSU_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := sql.Open("pgx", raw)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-registered first, so registering the pool close here keeps the pool
	// open until the fixture cleanup below has dropped every database and role.
	t.Cleanup(func() { admin.Close() })
	tag := make([]byte, 4)
	if _, err := rand.Read(tag); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(tag)
	owner := "seal_race_owner_" + suffix
	writers := map[string]string{"audit_log": "seal_race_aw_" + suffix, "ai_call_log": "seal_race_lw_" + suffix}
	app := "seal_race_app_" + suffix
	const n = 4
	names := make([]string, n)
	dbs := make([]*sql.DB, n)
	t.Cleanup(func() {
		for i, db := range dbs {
			if db != nil {
				db.Close()
			}
			if names[i] != "" {
				if _, err := admin.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, names[i]); err != nil {
					t.Errorf("end sessions on %s: %v", names[i], err)
				}
				if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+names[i]); err != nil {
					t.Errorf("drop database %s: %v", names[i], err)
				}
			}
		}
		for _, r := range []string{owner, writers["audit_log"], writers["ai_call_log"], app} {
			if _, err := admin.ExecContext(ctx, "DROP ROLE IF EXISTS "+r); err != nil {
				t.Errorf("drop role %s: %v", r, err)
			}
		}
	})
	if _, err := admin.ExecContext(ctx, "CREATE ROLE "+app+" NOLOGIN"); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		names[i] = fmt.Sprintf("seal_race_%s_%d", suffix, i)
		if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+names[i]); err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + names[i]
		if dbs[i], err = sql.Open("pgx", u.String()); err != nil {
			t.Fatal(err)
		}
		for _, stmt := range []string{
			"CREATE SCHEMA core",
			"CREATE TABLE core.audit_log (id bigint PRIMARY KEY)",
		} {
			if _, err := dbs[i].ExecContext(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
	}
	seal := script(owner, writers, app)
	for round := range 5 {
		if round > 0 {
			// Give the owner a wrong attribute, so every seal in the round goes to fix it.
			if _, err := admin.ExecContext(ctx, "ALTER ROLE "+owner+" INHERIT"); err != nil {
				t.Fatal(err)
			}
		}
		start := make(chan struct{})
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i, db := range dbs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = db.ExecContext(ctx, seal)
			}()
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, database %d: %v", round, i, err)
			}
		}
		checkSealed(ctx, t, admin, dbs, owner, writers, round)
	}
}

// checkSealed fails t unless owner is hardened, every writer role exists, and owner owns
// schema core and core.audit_log in every database in dbs.
func checkSealed(ctx context.Context, t *testing.T, admin *sql.DB, dbs []*sql.DB, owner string, writers map[string]string, round int) {
	t.Helper()
	var loose bool
	if err := admin.QueryRowContext(ctx, `SELECT rolcanlogin OR rolinherit OR rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls
		FROM pg_roles WHERE rolname = $1`, owner).Scan(&loose); err != nil {
		t.Fatalf("round %d: owner role: %v", round, err)
	}
	if loose {
		t.Fatalf("round %d: owner is not hardened", round)
	}
	for _, w := range writers {
		var ok bool
		if err := admin.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", w).Scan(&ok); err != nil || !ok {
			t.Fatalf("round %d: writer %s missing: %v", round, w, err)
		}
	}
	for i, db := range dbs {
		var schemaOwner, tableOwner string
		if err := db.QueryRowContext(ctx, `SELECT pg_get_userbyid(nspowner) FROM pg_namespace WHERE nspname = 'core'`).Scan(&schemaOwner); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(ctx, `SELECT tableowner FROM pg_tables WHERE schemaname = 'core' AND tablename = 'audit_log'`).Scan(&tableOwner); err != nil {
			t.Fatal(err)
		}
		if schemaOwner != owner || tableOwner != owner {
			t.Fatalf("round %d, database %d: core owned by %s, audit_log by %s, want %s", round, i, schemaOwner, tableOwner, owner)
		}
	}
}

// In the fresh-role test above, the seal that creates the owner commits both writer roles
// before the other seals get past the owner, so the writers' duplicate-role handlers are
// never raced. Seals with a hardened owner do not race each other there either: REVOKE
// owner FROM app holds a lock on the owner role until the seal commits, so seals on one
// server reach the writer roles one at a time. What does race them is the audit and AI
// log installers, which create the same writer roles at core start in other databases.
// Here the owner already exists and is hardened, as a finished seal leaves it, and every
// round starts with no writer roles. A session in another database creates writer roles
// the way those installers do and holds its transaction open until a seal is waiting on
// its new rows, so that seal's CREATE ROLE fails as a duplicate once the installer
// commits, and the script's handler has to absorb it. Rounds take turns: one holds both
// writers, the next has the audit writer committed and holds only the AI writer, so the
// duplicate path runs for each. The script runs against
// role names nobody else uses.
func TestPostgresScriptConcurrentWritersFromHardenedOwner(t *testing.T) {
	raw := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("TOGAVSU_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := sql.Open("pgx", raw)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run last-registered first, so registering the pool close here keeps the pool
	// open until the fixture cleanup below has dropped every database and role.
	t.Cleanup(func() { admin.Close() })
	tag := make([]byte, 4)
	if _, err := rand.Read(tag); err != nil {
		t.Fatal(err)
	}
	suffix := hex.EncodeToString(tag)
	owner := "seal_wrace_owner_" + suffix
	writers := map[string]string{"audit_log": "seal_wrace_aw_" + suffix, "ai_call_log": "seal_wrace_lw_" + suffix}
	app := "seal_wrace_app_" + suffix
	var names []string
	var pools []*sql.DB
	dropDatabase := func(name string) error {
		if _, err := admin.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name); err != nil {
			return fmt.Errorf("end sessions on %s: %w", name, err)
		}
		if _, err := admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+name); err != nil {
			return fmt.Errorf("drop database %s: %w", name, err)
		}
		return nil
	}
	dropWriters := func() error {
		for _, w := range writers {
			if _, err := admin.ExecContext(ctx, "DROP ROLE IF EXISTS "+w); err != nil {
				return fmt.Errorf("drop role %s: %w", w, err)
			}
		}
		return nil
	}
	t.Cleanup(func() {
		for _, p := range pools {
			p.Close()
		}
		for _, name := range names {
			if err := dropDatabase(name); err != nil {
				t.Error(err)
			}
		}
		if err := dropWriters(); err != nil {
			t.Error(err)
		}
		for _, r := range []string{owner, app} {
			if _, err := admin.ExecContext(ctx, "DROP ROLE IF EXISTS "+r); err != nil {
				t.Errorf("drop role %s: %v", r, err)
			}
		}
	})
	if _, err := admin.ExecContext(ctx, "CREATE ROLE "+app+" NOLOGIN"); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	// newDatabase creates a database with the core tables the seal hands to the owner and
	// grants to the writers.
	newDatabase := func(name string) *sql.DB {
		t.Helper()
		names = append(names, name)
		if _, err := admin.ExecContext(ctx, "CREATE DATABASE "+name); err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + name
		db, err := sql.Open("pgx", u.String())
		if err != nil {
			t.Fatal(err)
		}
		pools = append(pools, db)
		for _, stmt := range []string{
			"CREATE SCHEMA core",
			"CREATE TABLE core.audit_log (id bigint PRIMARY KEY)",
			"CREATE TABLE core.ai_call_log (id bigint PRIMARY KEY)",
		} {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		return db
	}
	seal := script(owner, writers, app)
	// One seal in a setup database leaves the owner as every later seal finds it. Dropping
	// the database and the writer roles then leaves only the hardened owner.
	setupName := "seal_wrace_" + suffix + "_setup"
	setup := newDatabase(setupName)
	if _, err := setup.ExecContext(ctx, seal); err != nil {
		t.Fatal(err)
	}
	setup.Close()
	if err := dropDatabase(setupName); err != nil {
		t.Fatal(err)
	}
	if err := dropWriters(); err != nil {
		t.Fatal(err)
	}
	const n = 4
	// Each case lists the writer tables whose roles the installer holds uncommitted. The
	// first holds both, so a seal blocks on the audit writer. The second commits the audit
	// writer first and holds only the AI writer, so a seal blocks on that one and its
	// duplicate create runs too.
	cases := [][]string{{"audit_log", "ai_call_log"}, {"ai_call_log"}}
	for round := range 10 {
		held := cases[round%len(cases)]
		for _, w := range writers {
			var present bool
			if err := admin.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)", w).Scan(&present); err != nil {
				t.Fatal(err)
			}
			if present {
				t.Fatalf("round %d: writer %s exists before the seals start", round, w)
			}
		}
		for table, w := range writers {
			if !slices.Contains(held, table) {
				if _, err := admin.ExecContext(ctx, createRoleSQL(w)); err != nil {
					t.Fatalf("round %d: create %s: %v", round, w, err)
				}
			}
		}
		dbs := make([]*sql.DB, n)
		roundNames := make([]string, n)
		for i := range n {
			roundNames[i] = fmt.Sprintf("seal_wrace_%s_%d_%d", suffix, round, i)
			dbs[i] = newDatabase(roundNames[i])
		}
		// The installer's transaction creates the held writer roles and stays open.
		installer, err := admin.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, table := range held {
			if _, err := installer.ExecContext(ctx, createRoleSQL(writers[table])); err != nil {
				_ = installer.Rollback()
				t.Fatalf("round %d: installer creates %s: %v", round, writers[table], err)
			}
		}
		start := make(chan struct{})
		done := make(chan struct{})
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i, db := range dbs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, errs[i] = db.ExecContext(ctx, seal)
			}()
		}
		go func() {
			wg.Wait()
			close(done)
		}()
		close(start)
		// Wait until a seal blocks on the installer's uncommitted role, then commit it. If
		// every seal ends first, none reached the writer roles, and the errors say why.
		blocked := false
		for !blocked {
			select {
			case <-done:
				_ = installer.Rollback()
				t.Fatalf("round %d: the seals ended before one waited on the installer: %v", round, errs)
			default:
			}
			if err := admin.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
				WHERE datname = ANY($1) AND wait_event_type = 'Lock' AND wait_event = 'transactionid')`, roundNames).Scan(&blocked); err != nil {
				_ = installer.Rollback()
				t.Fatal(err)
			}
		}
		if err := installer.Commit(); err != nil {
			t.Fatalf("round %d: installer commit: %v", round, err)
		}
		<-done
		for i, err := range errs {
			if err != nil {
				t.Fatalf("round %d, database %d: %v", round, i, err)
			}
		}
		checkSealed(ctx, t, admin, dbs, owner, writers, round)
		// Drop this round's databases and the writer roles, so the next round again starts
		// with the hardened owner and no writers.
		for _, db := range dbs {
			db.Close()
		}
		for _, name := range roundNames {
			if err := dropDatabase(name); err != nil {
				t.Fatal(err)
			}
		}
		if err := dropWriters(); err != nil {
			t.Fatal(err)
		}
	}
}

// createRoleSQL creates the NOLOGIN writer role name when it is missing, as the audit and
// AI log installers and the test harness do for the shared writer roles.
func createRoleSQL(name string) string {
	return `DO $body$ BEGIN
	  IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '` + name + `') THEN
	    CREATE ROLE ` + name + ` NOLOGIN NOINHERIT NOSUPERUSER NOCREATEDB NOCREATEROLE;
	  END IF;
	EXCEPTION WHEN duplicate_object OR unique_violation THEN NULL;
	END $body$`
}
