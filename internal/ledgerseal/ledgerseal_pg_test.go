package ledgerseal

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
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
		var inherit bool
		if err := admin.QueryRowContext(ctx, "SELECT rolinherit FROM pg_roles WHERE rolname = $1", owner).Scan(&inherit); err != nil {
			t.Fatalf("round %d: owner role: %v", round, err)
		}
		if inherit {
			t.Fatalf("round %d: owner still inherits", round)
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
}
