package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func tableExists(t *testing.T, db *sql.DB, name string) bool {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1`, name).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func appliedVersions(t *testing.T, db *sql.DB, owner string) []int {
	t.Helper()
	rows, err := db.QueryContext(context.Background(), `SELECT version FROM schema_migrations WHERE owner = $1 AND version > 0 ORDER BY version`, owner)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return out
}

func applyVersions(ctx context.Context, db *sql.DB, spec ApplySpec) ([]int, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return ApplyVersionsConn(ctx, conn, spec)
}

func revert(ctx context.Context, db *sql.DB, spec ApplySpec, versions []int) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	return RevertConn(ctx, conn, spec, versions)
}

// A release whose third migration fails leaves none of the release's migrations behind
// when it runs as one transaction, and rows written before the update stay.
func TestOneTransactionFailureUndoesTheWholeRelease(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	base := []Migration{{Version: 1, SQL: "CREATE TABLE clients (id TEXT PRIMARY KEY, name TEXT);\n"}}
	if _, err := applyVersions(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: base, OneTransaction: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO clients (id, name) VALUES ('c1', 'Ada')`); err != nil {
		t.Fatal(err)
	}
	release := append(append([]Migration(nil), base...),
		Migration{Version: 2, SQL: "CREATE TABLE matters (id TEXT PRIMARY KEY);\n"},
		Migration{Version: 3, SQL: "ALTER TABLE clients ADD COLUMN phone TEXT;\n"},
		Migration{Version: 4, SQL: "INSERT INTO missing_table (id) VALUES ('x');\n"},
	)
	applied, err := applyVersions(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: release, OneTransaction: true})
	if err == nil || !strings.Contains(err.Error(), "missing_table") {
		t.Fatalf("expected the missing_table migration to fail, got %v", err)
	}
	if len(applied) != 0 {
		t.Fatalf("a rolled back release reported %v as applied", applied)
	}
	if got := appliedVersions(t, db, CoreOwner); len(got) != 1 || got[0] != 1 {
		t.Fatalf("schema_migrations after the failed release: %v", got)
	}
	if tableExists(t, db, "matters") {
		t.Fatal("migration 2 stayed after the release failed")
	}
	var cols int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_name = 'clients' AND column_name = 'phone'`).Scan(&cols); err != nil || cols != 0 {
		t.Fatal("migration 3 stayed after the release failed", cols, err)
	}
	var name string
	if err := db.QueryRowContext(ctx, `SELECT name FROM clients WHERE id = 'c1'`).Scan(&name); err != nil || name != "Ada" {
		t.Fatal("existing row lost", name, err)
	}
	assertDefaultSearchPath(t, db)

	// The fixed release applies cleanly afterwards.
	release[3] = Migration{Version: 4, SQL: "CREATE INDEX clients_name ON clients (name);\n"}
	applied, err = applyVersions(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: release, OneTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 3 || applied[0] != 2 || applied[2] != 4 {
		t.Fatalf("applied %v", applied)
	}
}

// core migrate runs each migration in its own transaction. When a later one fails, the
// ones before it stay and are reported, so the update can undo exactly those.
func TestFailedMigrationReportsTheOnesBeforeIt(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	base := []Migration{{Version: 1, SQL: "CREATE TABLE clients (id TEXT PRIMARY KEY, name TEXT);\n"}}
	if _, err := applyVersions(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: base}); err != nil {
		t.Fatal(err)
	}
	release := append(append([]Migration(nil), base...),
		Migration{Version: 2, SQL: "-- +goose Up\nCREATE TABLE matters (id TEXT PRIMARY KEY);\n-- +goose Down\nDROP TABLE matters;\n"},
		Migration{Version: 3, SQL: "INSERT INTO missing_table (id) VALUES ('x');\n"},
	)
	spec := ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: release}
	applied, err := applyVersions(ctx, db, spec)
	if err == nil || len(applied) != 1 || applied[0] != 2 || !tableExists(t, db, "matters") {
		t.Fatalf("applied %v err %v", applied, err)
	}
	if err := revert(ctx, db, spec, applied); err != nil {
		t.Fatal(err)
	}
	if got := appliedVersions(t, db, CoreOwner); len(got) != 1 || got[0] != 1 || tableExists(t, db, "matters") {
		t.Fatalf("after the undo: %v", got)
	}
}

// Two migration runs on one schema never overlap, so the ledger read after a failed
// run holds only that run's commits.
func TestMigrationRunsOnOneSchemaWaitForEachOther(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	other, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	// Another process is migrating the same schema.
	if _, err := other.ExecContext(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, "togavsu.migrate:"); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := applyVersions(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: []Migration{{Version: 1, SQL: "CREATE TABLE clients (id TEXT PRIMARY KEY);\n"}}})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the run went ahead while another held the schema: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if tableExists(t, db, "clients") {
		t.Fatal("migration ran while another run held the schema")
	}
	if _, err := other.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, "togavsu.migrate:"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !tableExists(t, db, "clients") {
		t.Fatal("migration did not run once the schema was free")
	}
}

// A canceled run rolls back too, and the session is clean for the next borrower.
func TestOneTransactionCanceledRunRollsBack(t *testing.T) {
	db := openDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	ms := []Migration{
		{Version: 1, SQL: "CREATE TABLE first_step (id TEXT);\n"},
		{Version: 2, SQL: "SELECT pg_sleep(30);\n"},
	}
	migrationAfterSearchPath = func(context.Context, *sql.Conn) error { return nil }
	t.Cleanup(func() { migrationAfterSearchPath = nil })
	done := make(chan error, 1)
	go func() {
		_, err := applyVersions(ctx, db, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms, OneTransaction: true})
		done <- err
	}()
	for i := 0; i < 200; i++ {
		var n int
		_ = db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM pg_stat_activity WHERE query LIKE 'SELECT pg_sleep(30)%'`).Scan(&n)
		if n > 0 {
			break
		}
		sleepBrief()
	}
	cancel()
	if err := <-done; err == nil {
		t.Fatal("canceled run reported success")
	}
	var n int
	if err := db.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'core' AND table_name = 'first_step'`).Scan(&n); err != nil || n != 0 {
		t.Fatal("canceled run left migration 1", n, err)
	}
	assertDefaultSearchPath(t, db)
}

func TestHasDown(t *testing.T) {
	cases := map[string]bool{
		"CREATE TABLE a (id INT);": false,
		"-- +goose Up\nCREATE TABLE a (id INT);\n-- +goose Down\nSELECT 1;":         false,
		"-- +goose Up\nCREATE TABLE a (id INT);\n-- +goose Down\n-- nothing\n\n":    false,
		"-- +goose Up\nCREATE TABLE a (id INT);\n-- +goose Down\nDROP TABLE a;\n":   true,
		"-- +goose Up\nCREATE TABLE a (id INT);\r\n-- +goose down\r\nDROP TABLE a;": true,
	}
	for text, want := range cases {
		if got := HasDown(text); got != want {
			t.Errorf("HasDown(%q) = %v, want %v", text, got, want)
		}
	}
}

// Revert undoes applied migrations in place and keeps rows written after them.
func TestRevertUndoesAppliedMigrationsAndKeepsLaterRows(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	ms := []Migration{
		{Version: 1, SQL: "CREATE TABLE clients (id TEXT PRIMARY KEY);\n"},
		{Version: 2, SQL: "-- +goose Up\nALTER TABLE clients ADD COLUMN phone TEXT;\n-- +goose Down\nALTER TABLE clients DROP COLUMN phone;\n"},
		{Version: 3, SQL: "-- +goose Up\nCREATE TABLE notes (id TEXT);\n-- +goose Down\nDROP TABLE notes;\n"},
	}
	spec := ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: ms, OneTransaction: true}
	if _, err := applyVersions(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: ms[:1]}); err != nil {
		t.Fatal(err)
	}
	applied, err := applyVersions(ctx, db, spec)
	if err != nil || len(applied) != 2 {
		t.Fatal(applied, err)
	}
	// Staff keep working on the new version before it's undone.
	if _, err := db.ExecContext(ctx, `INSERT INTO clients (id, phone) VALUES ('after', '555')`); err != nil {
		t.Fatal(err)
	}
	if err := revert(ctx, db, spec, []int{1}); !errors.Is(err, ErrNotReversible) {
		t.Fatalf("migration 1 has no down section, got %v", err)
	}
	if !tableExists(t, db, "notes") {
		t.Fatal("a refused revert changed something")
	}
	if err := revert(ctx, db, spec, []int{99}); !errors.Is(err, ErrNotReversible) {
		t.Fatalf("unknown version, got %v", err)
	}
	if err := revert(ctx, db, spec, applied); err != nil {
		t.Fatal(err)
	}
	if tableExists(t, db, "notes") {
		t.Fatal("notes table stayed")
	}
	if got := appliedVersions(t, db, CoreOwner); len(got) != 1 || got[0] != 1 {
		t.Fatalf("schema_migrations after revert: %v", got)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM clients WHERE id = 'after'`).Scan(&n); err != nil || n != 1 {
		t.Fatal("row written after the update was lost", n, err)
	}
	// The same release applies again once fixed.
	if applied, err := applyVersions(ctx, db, spec); err != nil || len(applied) != 2 {
		t.Fatal(applied, err)
	}
}

// A down section that fails rolls the whole revert back.
func TestRevertFailureChangesNothing(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	ms := []Migration{
		{Version: 2, SQL: "-- +goose Up\nCREATE TABLE a (id INT);\n-- +goose Down\nDROP TABLE a;\n"},
		{Version: 3, SQL: "-- +goose Up\nCREATE TABLE b (id INT);\n-- +goose Down\nDROP TABLE missing_table;\n"},
	}
	spec := ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: ms, OneTransaction: true}
	if _, err := applyVersions(ctx, db, spec); err != nil {
		t.Fatal(err)
	}
	if err := revert(ctx, db, spec, []int{3, 2}); err == nil {
		t.Fatal("expected the down section to fail")
	}
	if !tableExists(t, db, "a") || !tableExists(t, db, "b") {
		t.Fatal("a failed revert left part of its work")
	}
	if got := appliedVersions(t, db, CoreOwner); len(got) != 2 {
		t.Fatalf("schema_migrations after failed revert: %v", got)
	}
}

func sleepBrief() { time.Sleep(25 * time.Millisecond) }

// A migration whose connection drops mid-run leaves which ones committed unknown:
// the ledger can't be read back, so the run says so instead of reporting a list.
func TestLostConnectionLeavesTheCommittedSetUnknown(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	release := []Migration{
		{Version: 1, SQL: "CREATE TABLE clients (id TEXT PRIMARY KEY);\n"},
		{Version: 2, SQL: "SELECT pg_terminate_backend(pg_backend_pid());\n"},
	}
	_, err := applyVersions(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: release})
	if !errors.Is(err, ErrCommitUnknown) {
		t.Fatalf("err %v", err)
	}
	if got := appliedVersions(t, db, CoreOwner); len(got) != 1 || got[0] != 1 {
		t.Fatalf("ledger %v", got)
	}
}
