package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// testAdminDSN is TOGAVSU_TEST_DATABASE_URL, the same variable CI sets for every package.
var testAdminDSN = func() string {
	if raw := os.Getenv("TOGAVSU_TEST_DATABASE_URL"); raw != "" {
		return raw
	}
	return "postgres://togavsu:togavsu@127.0.0.1:5432/togavsu?sslmode=disable"
}()

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	return openPostgres(t, "")
}

func openCoreDB(t *testing.T) *sql.DB {
	t.Helper()
	plain := openPostgres(t, "")
	applyEmbedded(t, plain)
	_ = plain.Close()
	return openPostgresNamed(t, dbName(t), "core")
}

func openPostgres(t *testing.T, searchPath string) *sql.DB {
	t.Helper()
	return openPostgresKey(t, t.Name(), searchPath)
}

// openPostgresKey is openPostgres for a fresh database named from key, so one test can
// hold several.
func openPostgresKey(t *testing.T, key, searchPath string) *sql.DB {
	t.Helper()
	admin, err := OpenPostgres(testAdminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	if err := admin.PingContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	name := dbNameKey(key)
	if _, err := admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(context.Background(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin, err := OpenPostgres(testAdminDSN, "")
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.ExecContext(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
		_, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+name)
	})
	return openPostgresNamed(t, name, searchPath)
}

func openPostgresNamed(t *testing.T, name, searchPath string) *sql.DB {
	t.Helper()
	u, err := url.Parse(testAdminDSN)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	db, err := OpenPostgres(u.String(), searchPath)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(4)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func dbName(t *testing.T) string {
	t.Helper()
	return dbNameKey(t.Name())
}

func dbNameKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "t" + hex.EncodeToString(sum[:8])
}

func applyEmbedded(t *testing.T, db *sql.DB) {
	t.Helper()
	ms, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	ms = append(ms, eventModuleMigration(t)...)
	if err := Apply(context.Background(), db, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
}

func actor() domain.Principal {
	return domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
}

// laterRangeTables are tables outside PRD section 5. Each lives in its task's migration range.
var laterRangeTables = map[string]bool{"practice_records": true, "core_file_share_links": true, "trust_ledger_details": true,
	"bank_statement_imports": true, "bank_statement_lines": true, "bank_csv_mappings": true, "trust_matches": true,
	"bank_import_uploads": true, "trust_reconciliation_signoffs": true,
	"invoice_autopay": true, "invoice_autopay_charges": true, "invoice_autopay_module_calls": true,
	"invoice_autopay_module_events": true, "invoice_autopay_sync": true, "invoice_autopay_deposits": true,
	"invoice_autopay_grant_payments": true, "invoice_autopay_transaction_payments": true,
	"portable_contact_duplicate": true, "portable_contact_provenance": true, "portable_document_provenance": true, "portable_document_version_provenance": true,
	"portable_installation_alias": true, "portable_installation_identity": true, "portable_recovered_audit": true,
	"mycase_matter_mapping": true, "mycase_contact_mapping": true, "mycase_needs_review": true}

func TestSchemaContract(t *testing.T) {
	sqlText, err := SchemaSQL()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range eventModuleMigration(t) {
		sqlText += "\n" + m.SQL
	}
	// Matter intake ships in the late core range, beyond installed batch2 heads.
	intake, err := os.ReadFile("../core/migrations/1801_matter_intake.sql")
	if err != nil {
		t.Fatal(err)
	}
	sqlText += "\n" + string(intake)
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bjsonb\b`),
		regexp.MustCompile(`(?i)\bpg_trgm\b`),
		regexp.MustCompile(`(?i)\bcreate\s+trigger\b`),
		regexp.MustCompile(`(?i)\bcreate\s+function\b`),
		regexp.MustCompile(`(?i)\bcreate\s+procedure\b`),
		regexp.MustCompile(`(?i)\bcreate\s+extension\b`),
		regexp.MustCompile(`(?i)\bcreate\s+type\b`),
		regexp.MustCompile(`(?i)\buuid_generate\b`),
		regexp.MustCompile(`(?i)\bgen_random_uuid\b`),
		regexp.MustCompile(`(?i)\bilike\b`),
		regexp.MustCompile(`(?i)\breturning\b`),
		regexp.MustCompile(`(?i)\bnow\s*\(`),
		regexp.MustCompile(`(?i)\bserial\b`),
		regexp.MustCompile(`(?i)[a-z_]+\s*\[\]`),
	} {
		if re.FindStringIndex(sqlText) != nil {
			t.Fatalf("non-portable SQL %s", re)
		}
	}
	bodies := map[string]string{}
	for _, m := range regexp.MustCompile(`(?is)create table\s+([a-z_]+)\s*\((.*?)\);`).FindAllStringSubmatch(sqlText, -1) {
		bodies[m[1]] = m[2]
	}
	// Expand-only migrations add columns without changing original CREATE TABLE checksums.
	for _, m := range regexp.MustCompile(`(?im)^ALTER TABLE\s+(?:core\.)?([a-z_]+)\s+ADD COLUMN\s+([a-z_]+)\s+([^;]+);`).FindAllStringSubmatch(sqlText, -1) {
		if _, ok := bodies[m[1]]; !ok {
			t.Fatalf("column added to unknown table %s", m[1])
		}
		bodies[m[1]] += "\n  " + m[2] + " " + m[3]
	}
	// A table a later migration's Up section drops is gone from the schema.
	ms, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	dropTable := regexp.MustCompile(`(?im)^DROP TABLE\s+(?:IF EXISTS\s+)?(?:core\.)?([a-z_]+)\s*;`)
	for _, m := range ms {
		up := m.SQL
		if i := strings.Index(up, "-- +goose Down"); i >= 0 {
			up = up[:i]
		}
		for _, d := range dropTable.FindAllStringSubmatch(up, -1) {
			delete(bodies, d[1])
		}
	}
	seen := map[string]bool{}
	for _, rec := range domain.RecordTypes() {
		name := rec.TableName()
		if seen[name] {
			t.Fatal("duplicate", name)
		}
		seen[name] = true
		body, ok := bodies[name]
		if !ok {
			t.Fatal("missing table", name)
		}
		for _, col := range columnsOf(t, reflect.TypeOf(rec)) {
			if !regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(col) + `\s`).MatchString(body) {
				t.Errorf("%s missing column %s", name, col)
			}
		}
	}
	for name := range bodies {
		if !seen[name] && !laterRangeTables[name] {
			t.Errorf("unexpected table %s", name)
		}
	}
	if len(seen) != 53 {
		t.Fatal(len(seen))
	}
}

func columnsOf(t *testing.T, typ reflect.Type) []string {
	t.Helper()
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	var out []string
	for i := 0; i < typ.NumField(); i++ {
		f := typ.Field(i)
		if f.Anonymous {
			out = append(out, columnsOf(t, f.Type)...)
			continue
		}
		tag := f.Tag.Get("db")
		if tag == "" {
			t.Fatalf("%s.%s missing db tag", typ.Name(), f.Name)
		}
		// A column a later core migration adds (Matter.Archived, core migration 1244)
		// is tagged "-" here: it is not in this package's base schema.
		if tag == "-" {
			continue
		}
		out = append(out, tag)
	}
	return out
}

func TestMigrationRunner(t *testing.T) {
	ctx := context.Background()
	if Rebind("SELECT ? , ?", "postgres") != "SELECT $1 , $2" {
		t.Fatal(Rebind("SELECT ? , ?", "postgres"))
	}
	if Rebind("SELECT ?", "sqlite") != "SELECT ?" {
		t.Fatal("sqlite rebind")
	}
	db := openDB(t)
	if err := Apply(ctx, db, ApplySpec{Owner: CoreOwner, Schema: "core;drop"}); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{
		"0010_later.sql":   {Data: []byte("INSERT INTO earlier (id) VALUES ('x');\n")},
		"0002_earlier.sql": {Data: []byte("CREATE TABLE earlier (id TEXT);\n")},
	}
	ms, err := LoadFS(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal("rerun", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE owner = $1`, CoreOwner).Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	ms[0].SQL += "\n-- edited\n"
	ms[0].Checksum = ""
	if err := Apply(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: ms}); !errors.Is(err, ErrChecksum) {
		t.Fatal(err)
	}
	other := []Migration{{Version: 2, Name: "0002_earlier", SQL: "CREATE TABLE IF NOT EXISTS earlier (id TEXT);\n"}}
	if err := Apply(ctx, db, ApplySpec{Owner: "mod_clock", Dialect: "postgres", Migrations: other}); err != nil {
		t.Fatal(err)
	}
	dup := []Migration{{Version: 4, SQL: "SELECT 1"}, {Version: 4, SQL: "SELECT 1"}}
	if err := Apply(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: dup}); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
}

func TestMovedMigrationIsNotRunTwice(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	saved := movedMigrations
	movedMigrations = []movedMigration{{owner: "mod_moved", from: 3, to: 30}, {owner: "mod_moved", from: 4, to: 40}}
	t.Cleanup(func() { movedMigrations = saved })
	table := "CREATE TABLE moved_once (id TEXT);\n"
	old := []Migration{
		{Version: 3, Name: "0003_moved_once", SQL: table},
		{Version: 4, Name: "0004_edited", SQL: "SELECT 1;\n"},
	}
	renumbered := 0
	count := func() { renumbered++ }
	if err := Apply(ctx, db, ApplySpec{Owner: "mod_moved", Dialect: "postgres", Migrations: old, Renumbered: count}); err != nil {
		t.Fatal(err)
	}
	if renumbered != 0 {
		t.Fatal("a fresh install was reported as renumbered")
	}
	// The renumbered copy would fail if it ran again; the edited one must still run.
	moved := []Migration{
		{Version: 30, Name: "0030_moved_once", SQL: table},
		{Version: 40, Name: "0040_edited", SQL: "CREATE TABLE moved_edited (id TEXT);\n"},
	}
	// Undoing the applied versions doesn't put the old number back, so the caller
	// is told the ledger was renumbered.
	if err := Apply(ctx, db, ApplySpec{Owner: "mod_moved", Dialect: "postgres", Migrations: moved, Renumbered: count}); err != nil {
		t.Fatal(err)
	}
	if renumbered != 1 {
		t.Fatalf("renumbered reported %d times", renumbered)
	}
	if err := Apply(ctx, db, ApplySpec{Owner: "mod_moved", Dialect: "postgres", Migrations: moved, Renumbered: count}); err != nil {
		t.Fatal(err)
	}
	if renumbered != 1 {
		t.Fatal("a run with nothing left to move was reported as renumbered")
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE owner = 'mod_moved' AND version IN (30, 40)`).Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE owner = 'mod_moved' AND version = 3`).Scan(&n); err != nil || n != 0 {
		t.Fatal("the carried migration kept its old number", n, err)
	}
	if _, err := db.ExecContext(ctx, `SELECT id FROM moved_edited`); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationRejectsNoTransaction(t *testing.T) {
	forms := []string{
		"-- +goose NO TRANSACTION\n-- +goose Up\nCREATE TABLE kept (id TEXT);\nINSERT INTO missing_table (id) VALUES ('x');\n",
		"-- +goose no transaction\nCREATE TABLE kept (id TEXT);\nINSERT INTO missing_table (id) VALUES ('x');\n",
	}
	for i, sqlText := range forms {
		t.Run(fmt.Sprintf("form%d", i), func(t *testing.T) {
			ctx := context.Background()
			db := openDB(t)
			err := Apply(ctx, db, ApplySpec{
				Owner: CoreOwner, Dialect: "postgres",
				Migrations: []Migration{{Version: 11, SQL: sqlText}},
			})
			if !errors.Is(err, ErrTransaction) || !strings.Contains(err.Error(), "NO TRANSACTION") {
				t.Fatalf("expected the directive to be rejected, got %v", err)
			}
			var n int
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'kept'`).Scan(&n); err != nil || n != 0 {
				t.Fatal("NO TRANSACTION migration left a table", n, err)
			}
			if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'schema_migrations'`).Scan(&n); err != nil || n != 0 {
				t.Fatal("rejected migration created the ledger", n, err)
			}
		})
	}
}

func TestMigrationRollback(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	bad := []Migration{{Version: 11, SQL: "CREATE TABLE kept (id TEXT); INSERT INTO missing_table (id) VALUES ('x');"}}
	err := Apply(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: bad})
	if err == nil || !strings.Contains(err.Error(), "missing_table") {
		t.Fatalf("expected the missing_table statement to fail, got %v", err)
	}
	var n int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = 11`).Scan(&n); err != nil || n != 0 {
		t.Fatal("failed migration recorded", n, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'public' AND table_name = 'kept'`).Scan(&n); err != nil || n != 0 {
		t.Fatal("failed migration left a table", n, err)
	}
}

func TestMigrationSearchPathFailureAndBorrower(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	migrationAfterSearchPath = func(context.Context, *sql.Conn) error {
		return errors.New("prepare failed")
	}
	t.Cleanup(func() { migrationAfterSearchPath = nil })
	err := Apply(ctx, db, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: []Migration{{Version: 1, SQL: "SELECT 1"}}})
	if err == nil || !strings.Contains(err.Error(), "prepare failed") {
		t.Fatal(err)
	}
	assertDefaultSearchPath(t, db)

	holder, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_lock(424242)`); err != nil {
		t.Fatal(err)
	}
	defer holder.ExecContext(context.Background(), `SELECT pg_advisory_unlock(424242)`)
	started := make(chan struct{})
	migrationAfterSearchPath = func(context.Context, *sql.Conn) error {
		close(started)
		return nil
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- Apply(ctx, db, ApplySpec{
			Owner: CoreOwner, Schema: "core", Dialect: "postgres",
			Migrations: []Migration{{Version: 1, SQL: "SELECT pg_advisory_xact_lock(424242); CREATE TABLE borrowed_ok (id INT);"}},
		})
	}()
	<-started
	assertDefaultSearchPath(t, db)
	if _, err := holder.ExecContext(ctx, `SELECT pg_advisory_unlock(424242)`); err != nil {
		t.Fatal(err)
	}
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	migrationAfterSearchPath = nil
	assertDefaultSearchPath(t, db)
}

func assertDefaultSearchPath(t *testing.T, db *sql.DB) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 4; i++ {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var sp string
		if err := conn.QueryRowContext(ctx, `SHOW search_path`).Scan(&sp); err != nil {
			conn.Close()
			t.Fatal(err)
		}
		var one int
		if err := conn.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil || one != 1 {
			conn.Close()
			t.Fatal(err, one)
		}
		conn.Close()
		if sp == "core" || strings.HasPrefix(sp, "core,") || strings.HasPrefix(sp, "core ") {
			t.Fatalf("borrowed connection %d has search_path %q", i, sp)
		}
	}
}

func TestPostgresMigrationConnectionIsolation(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	ms := []Migration{{
		Version: 1,
		SQL:     "CREATE TABLE path_probe (sp TEXT);\nINSERT INTO path_probe (sp) VALUES (current_setting('search_path'));\n",
	}}
	if err := Apply(ctx, db, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	var seen string
	if err := db.QueryRowContext(ctx, `SELECT sp FROM core.path_probe`).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(seen, "core") {
		t.Fatalf("migration connection search_path %q", seen)
	}
	for i := 0; i < 8; i++ {
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var sp string
		if err := conn.QueryRowContext(ctx, `SHOW search_path`).Scan(&sp); err != nil {
			t.Fatal(err)
		}
		if sp == "core" || strings.HasPrefix(sp, "core,") || strings.HasPrefix(sp, "core ") {
			t.Fatalf("pooled connection %d kept search_path %q", i, sp)
		}
		var n int
		err = conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM path_probe`).Scan(&n)
		if err == nil {
			t.Fatalf("unqualified path_probe visible on connection %d with search_path %q", i, sp)
		}
		if err := conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRecognizedMigrationGapsCanBeAppliedTogether(t *testing.T) {
	spec := ApplySpec{Owner: CoreOwner, Migrations: []Migration{
		{Version: 2440}, {Version: 2441}, {Version: 2460}, {Version: 2461}, {Version: 2470},
	}}
	applied := map[int]bool{2441: true, 2461: true, 2470: true}
	if !pendingReusedVersion(spec, applied) {
		t.Fatal("expected both reused migrations to be accepted together")
	}
	spec.Migrations = append(spec.Migrations, Migration{Version: 2430})
	if pendingReusedVersion(spec, applied) {
		t.Fatal("an unrelated migration gap was accepted")
	}
}

func TestRangesAndEmbedded(t *testing.T) {
	if err := ValidateMigrationVersions(nil); err != nil {
		t.Fatal(err)
	}
	ms, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateMigrationVersions(ms); err != nil {
		t.Fatal(err)
	}
	want := map[int]string{1: "contracts", 200: "practice", 2150: "intake-portal-invite", 2201: "b3-cu3", 2360: "b3-pln-autopay", 2361: "b3-pln-autopay", 2362: "b3-pln-autopay", 2363: "b3-pln-autopay", 2364: "b3-pln-autopay", 2365: "b3-pln-autopay", 2366: "b3-pln-autopay", 2367: "b3-pln-autopay", 2368: "b3-pln-autopay", 2369: "b3-pln-autopay", 2370: "b3-pln-autopay", 2371: "b3-pln-autopay", 2280: "b3-trc-ledger", 2290: "b3-trc-match", 2291: "b3-trc-match", 2300: "b3-trc-signoff", 2440: "open-matter-access", 2441: "portable-contacts-commit", 2450: "portable-document-write", 2451: "portable-document-write", 2461: "portable-installation-identity", 2470: "mycase-matter-mapping", 2471: "mycase-matter-mapping"}
	for _, m := range ms {
		task, ok := TaskForVersion(m.Version)
		if !ok || want[m.Version] != task {
			t.Fatal(m.Version, task, m.Name)
		}
		if m.Version == 1 && !strings.Contains(m.Name, "core_schema") {
			t.Fatal(m.Name)
		}
		delete(want, m.Version)
	}
	if len(want) != 0 {
		t.Fatal(len(ms), want)
	}
	if err := ValidateMigrationVersions([]Migration{{Version: 5000}}); err == nil {
		t.Fatal("unallocated version accepted")
	}
}

// The autopay block (2360-2371) ships in internal/db/migrations, so a program or package
// test that applies db.Embedded() alone, with no billing tables, gets every autopay table,
// the attention codes 2363 and 2370 add, the one-autopay-per-source-payment index 2366 adds,
// the event's deposit column 2367 adds, the grant payment table and one-charge-per-payment
// index 2368 adds, the charge's autopay_changed column 2369 adds, and the
// one-payment-per-processor-transaction table 2371 adds.
func TestAutopayMigrationsApplyFromEmbeddedAlone(t *testing.T) {
	ctx := context.Background()
	pool := openCoreDB(t)
	var billing sql.NullString
	if err := pool.QueryRowContext(ctx, `SELECT to_regclass('core.billing_records')::text`).Scan(&billing); err != nil || billing.Valid {
		t.Fatalf("billing_records exists without billing's migrations: %v %v", billing, err)
	}
	for _, table := range []string{"invoice_autopay", "invoice_autopay_charges", "invoice_autopay_module_calls",
		"invoice_autopay_module_events", "invoice_autopay_sync", "invoice_autopay_deposits", "invoice_autopay_grant_payments", "invoice_autopay_transaction_payments"} {
		var got sql.NullString
		if err := pool.QueryRowContext(ctx, `SELECT to_regclass($1)::text`, "core."+table).Scan(&got); err != nil || !got.Valid {
			t.Fatalf("core.%s missing after db.Embedded(): %v", table, err)
		}
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO invoice_autopay (id, matter_id, contact_id, client_user_id, source_charge_id, cap_cents, authorization_text, authorized_at, status, created_at, updated_at)
		VALUES ('ap', 'm', 'c', 'u', 'src', 100, 'I authorize', now(), 'active', now(), now())`); err != nil {
		t.Fatal(err)
	}
	// 2366: a source payment gives one autopay, stopped or not; rows with none are not limited.
	const sourced = `INSERT INTO invoice_autopay (id, matter_id, contact_id, client_user_id, source_charge_id, source_payment_id, cap_cents, authorization_text, authorized_at, status, created_at, updated_at)
		VALUES ($1, 'm', 'c', 'u', 'src', $2, 100, 'I authorize', now(), 'stopped', now(), now())`
	for _, row := range [][2]string{{"ap-none", ""}, {"ap-paid", "pay"}} {
		if _, err := pool.ExecContext(ctx, sourced, row[0], row[1]); err != nil {
			t.Fatal(row, err)
		}
	}
	if _, err := pool.ExecContext(ctx, sourced, "ap-again", "pay"); err == nil || !strings.Contains(err.Error(), "invoice_autopay_source_payment") {
		t.Fatalf("a second autopay for one source payment: %v", err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO invoice_autopay_charges (id, autopay_id, invoice_id, matter_id, scheduled_id, amount_cents, scheduled_for, status, attention, created_at, updated_at)
		VALUES ('ch', 'ap', 'inv', 'm', 'sch', 100, '2026-12-11', 'failed', 'transaction_conflict', now(), now())`); err != nil {
		t.Fatal(err)
	}
	// 2370: a LawPay charge reported paid without a positive amount is flagged amount_unknown.
	if _, err := pool.ExecContext(ctx, `INSERT INTO invoice_autopay_charges (id, autopay_id, invoice_id, matter_id, scheduled_id, amount_cents, scheduled_for, status, attention, created_at, updated_at)
		VALUES ('ch-amount', 'ap', 'inv-amount', 'm', 'sch-amount', 100, '2026-12-11', 'scheduled', 'amount_unknown', now(), now())`); err != nil {
		t.Fatal(err)
	}
	// 2367: a set-aside event names the deposit it recorded; one that recorded none keeps it empty.
	if _, err := pool.ExecContext(ctx, `INSERT INTO invoice_autopay_module_events (module_id, event_id, event, charge_id, set_aside, received_at, deposit_transaction_id)
		VALUES ('mod', 'ev', 'plan.occurrence_paid', 'ch', true, now(), 'tx')`); err != nil {
		t.Fatal(err)
	}
	// 2368: a payment is the deposit of at most one charge; charges with none are not limited.
	const paidCharge = `INSERT INTO invoice_autopay_charges (id, autopay_id, invoice_id, matter_id, scheduled_id, amount_cents, scheduled_for, status, payment_id, created_at, updated_at)
		VALUES ($1, 'ap', $1, 'm', $1, 100, '2026-12-11', 'paid', $2, now(), now())`
	for _, row := range [][2]string{{"ch-none", ""}, {"ch-none-2", ""}, {"ch-paid", "pay"}} {
		if _, err := pool.ExecContext(ctx, paidCharge, row[0], row[1]); err != nil {
			t.Fatal(row, err)
		}
	}
	if _, err := pool.ExecContext(ctx, paidCharge, "ch-again", "pay"); err == nil || !strings.Contains(err.Error(), "invoice_autopay_charges_payment") {
		t.Fatalf("a second charge with one payment: %v", err)
	}
	// 2368: an initialization binds one payment, and a payment one initialization.
	const bound = `INSERT INTO invoice_autopay_grant_payments (initialization_id, payment_id, created_at) VALUES ($1, $2, now())`
	if _, err := pool.ExecContext(ctx, bound, "init", "pay"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, bound, "init", "pay-2"); err == nil || !strings.Contains(err.Error(), "invoice_autopay_grant_payments_pkey") {
		t.Fatalf("a second payment for one initialization: %v", err)
	}
	if _, err := pool.ExecContext(ctx, bound, "init-2", "pay"); err == nil || !strings.Contains(err.Error(), "invoice_autopay_grant_payments_payment") {
		t.Fatalf("a second initialization for one payment: %v", err)
	}
	// 2371: a processor transaction is one payment; the same transaction id from another
	// processor is another transaction.
	const claimed = `INSERT INTO invoice_autopay_transaction_payments (processor, transaction_id, payment_id, created_at) VALUES ($1, $2, $3, now())`
	for _, row := range [][3]string{{"mod", "tx", "pay"}, {"mod-2", "tx", "pay-2"}} {
		if _, err := pool.ExecContext(ctx, claimed, row[0], row[1], row[2]); err != nil {
			t.Fatal(row, err)
		}
	}
	if _, err := pool.ExecContext(ctx, claimed, "mod", "tx", "pay-3"); err == nil || !strings.Contains(err.Error(), "invoice_autopay_transaction_payments_pkey") {
		t.Fatalf("a second payment for one processor transaction: %v", err)
	}
	// 2369: a charge recorded after its autopay changed is marked; every other keeps false.
	var changed bool
	if err := pool.QueryRowContext(ctx, `SELECT autopay_changed FROM invoice_autopay_charges WHERE id = 'ch'`).Scan(&changed); err != nil || changed {
		t.Fatal(changed, err)
	}
	var version int64
	if err := pool.QueryRowContext(ctx, `INSERT INTO invoice_autopay_sync (invoice_id, created_at, updated_at) VALUES ('inv', now(), now()) RETURNING version`).Scan(&version); err != nil || version < 1 {
		t.Fatal(version, err)
	}
	var n int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM invoice_autopay_deposits`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

// TestAutopayTransactionBackfill: a database upgraded from before the processor
// transaction claims (2371) holds payments, autopay deposits and paid autopay charges with
// no claim rows. 2371 fills a claim for each transaction they recorded, trusting a deposit
// first, then a paid charge, then a payment (completed before any other, then the oldest),
// gives none to a payment with no source or reference.
func TestAutopayTransactionBackfill(t *testing.T) {
	ctx := context.Background()
	plain := openPostgres(t, "")
	ms, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	ms = append(ms, eventModuleMigration(t)...)
	sort.Slice(ms, func(i, j int) bool { return ms[i].Version < ms[j].Version })
	var before []Migration
	for _, m := range ms {
		if m.Version < 2371 {
			before = append(before, m)
		}
	}
	if err := Apply(ctx, plain, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatal(err)
	}
	pool := openPostgresNamed(t, dbName(t), "core")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(q, err)
		}
	}
	exec(`INSERT INTO practice_areas (id, created_at, updated_at, created_by, name, matter_types, stages, active) VALUES ('pa', 1, 1, 'sys', 'General', '[]', '[]', 1)`)
	exec(`INSERT INTO contacts (id, created_at, updated_at, created_by, kind, given_name, middle_name, family_name, prefix, suffix, full_name, preferred_name,
		also_known_as, date_of_birth, date_of_death, ssn_ein_ciphertext, entity_type, formation_state, formation_date, archived, source)
		VALUES ('c', 1, 1, 'sys', 'person', 'Pat', '', 'Payer', '', '', 'Pat Payer', '', '', '', '', '', '', '', '', 0, 'ui')`)
	exec(`INSERT INTO users (id, created_at, updated_at, created_by, name, email, roles, active, default_hourly_rate_cents, bar_number, bar_state)
		VALUES ('u', 1, 1, 'sys', 'Attorney', 'attorney@example.test', '[]', 1, 0, '', '')`)
	exec(`INSERT INTO matters (id, created_at, updated_at, created_by, number, name, practice_area_id, status, stage, case_number, court, client_position,
		opened_on, closed_on, close_reason, statute_of_limitations, billing_type, flat_fee_cents, matter_rate_cents, responsible_attorney_id)
		VALUES ('m', 1, 1, 'sys', '1', 'Matter', 'pa', 'open', '', '', '', '', '', '', '', '', 'hourly', 0, 0, 'u')`)
	pay := func(id, source, ref, status string) {
		t.Helper()
		exec(`INSERT INTO payments (id, created_at, updated_at, created_by, contact_id, matter_id, amount_cents, destination, method, reference_number, status, source)
			VALUES ($1, 1, 1, 'sys', 'c', 'm', 400, 'trust', 'other', $2, $3, $4)`, id, ref, status, source)
	}
	// A plan's installment and a grant's payment, each its transaction's one payment.
	pay("pay-plan", "mod", "tx-plan", "completed")
	pay("pay-grant", "mod-2", "tx-grant", "pending")
	// Two payments with one transaction: the completed one holds it, though it is newer.
	pay("pay-a-failed", "mod", "tx-dup", "failed")
	pay("pay-b-completed", "mod", "tx-dup", "completed")
	// An autopay deposit holds its transaction over an older payment with the same reference.
	pay("pay-0-stray", "mod", "tx-dep", "completed")
	pay("pay-dep", "mod", "tx-dep", "completed")
	exec(`INSERT INTO invoice_autopay_deposits (processor, transaction_id, matter_id, payment_id, created_at) VALUES ('mod', 'tx-dep', 'm', 'pay-dep', now())`)
	// A paid LawPay charge holds its transaction over an older payment with the same reference.
	pay("pay-0-other", "lawpay", "tx-charge", "completed")
	pay("pay-charge", "lawpay", "tx-charge", "completed")
	exec(`INSERT INTO invoice_autopay (id, matter_id, contact_id, client_user_id, source_charge_id, cap_cents, authorization_text, authorized_at, status, created_at, updated_at)
		VALUES ('ap', 'm', 'c', 'u', 'src', 100, 'I authorize', now(), 'active', now(), now())`)
	exec(`INSERT INTO invoice_autopay_charges (id, autopay_id, invoice_id, matter_id, scheduled_id, amount_cents, scheduled_for, status, lawpay_transaction_id, payment_id, created_at, updated_at)
		VALUES ('ch', 'ap', 'inv', 'm', 'sch', 400, '2026-12-11', 'paid', 'tx-charge', 'pay-charge', now(), now())`)
	// No source or no reference: no transaction.
	pay("pay-manual", "", "1042", "completed")
	pay("pay-noref", "mod", "", "completed")

	if err := Apply(ctx, plain, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.QueryContext(ctx, `SELECT processor, transaction_id, payment_id FROM invoice_autopay_transaction_payments ORDER BY processor, transaction_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[string]string{}
	for rows.Next() {
		var processor, tx, payment string
		if err := rows.Scan(&processor, &tx, &payment); err != nil {
			t.Fatal(err)
		}
		got[processor+"/"+tx] = payment
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"mod/tx-plan": "pay-plan", "mod-2/tx-grant": "pay-grant", "mod/tx-dup": "pay-b-completed",
		"mod/tx-dep": "pay-dep", "lawpay/tx-charge": "pay-charge"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("claims after 2371:\n got %v\nwant %v", got, want)
	}
}

func TestAppendOnlyNotEnforcedAtDatabase(t *testing.T) {
	ctx := context.Background()
	db := openCoreDB(t)
	if err := ApplyReference(ctx, db, "postgres"); err != nil {
		t.Fatal(err)
	}
	if err := ApplySynthetic(ctx, db, "postgres"); err != nil {
		t.Fatal(err)
	}
	// These names are the append-only section 5 tables. The application role can
	// still rewrite them. Identity, practice, trust, files, and modules have to
	// make both statements fail before their acceptance. This test is the gap.
	tables := []string{"trust_ledger", "audit_log", "events", "file_versions", "file_renditions", "ai_call_log"}
	for _, table := range tables {
		if !regexp.MustCompile(`^[a-z_]+$`).MatchString(table) {
			t.Fatal(table)
		}
		res, err := db.ExecContext(ctx, "UPDATE "+table+" SET updated_at = updated_at")
		if err != nil {
			t.Fatalf("%s: raw UPDATE was rejected (%v). When immutability lands, replace this gap test with a rejection test", table, err)
		}
		n, err := res.RowsAffected()
		if err != nil || n < 1 {
			t.Fatalf("%s: expected a rewritten row, n=%d err=%v", table, n, err)
		}
		if _, err := db.ExecContext(ctx, "DELETE FROM "+table+" WHERE false"); err != nil {
			t.Fatalf("%s: raw DELETE was rejected (%v). When immutability lands, replace this gap test with a rejection test", table, err)
		}
	}
}

func TestSeedAndSetup(t *testing.T) {
	ctx := context.Background()
	db := openCoreDB(t)
	setup, err := ReadSetup(ctx, db)
	if err != nil || setup.Complete {
		t.Fatal(setup, err)
	}
	if err := ApplyReference(ctx, db, "postgres"); err != nil {
		t.Fatal(err)
	}
	if err := ApplyReference(ctx, db, "postgres"); err != nil {
		t.Fatal("reference rerun", err)
	}
	var settingsN, cats int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM settings`).Scan(&settingsN); err != nil {
		t.Fatal(err)
	}
	if settingsN != len(settings.Definitions()) {
		t.Fatal(settingsN, len(settings.Definitions()))
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM doc_categories`).Scan(&cats); err != nil || cats != 17 {
		t.Fatal(cats, err)
	}
	setup, err = ReadSetup(ctx, db)
	if err != nil || setup.Complete || setup.FirmName != "" {
		t.Fatal(setup, err)
	}
	if err := ApplySynthetic(ctx, db, "postgres"); err != nil {
		t.Fatal(err)
	}
	if err := ApplySynthetic(ctx, db, "postgres"); !errors.Is(err, ErrAlreadySeeded) {
		t.Fatal(err)
	}
	for _, rec := range domain.RecordTypes() {
		var n int
		q := "SELECT COUNT(*) FROM " + rec.TableName()
		if err := db.QueryRowContext(ctx, q).Scan(&n); err != nil || n < 1 {
			t.Fatalf("%s count %d err %v", rec.TableName(), n, err)
		}
	}
	setup, err = ReadSetup(ctx, db)
	if err != nil || !setup.Complete || setup.FirmName != "Seed Firm" || setup.AdminUsers != 1 || setup.AdminTOTP != 1 {
		t.Fatal(setup, err)
	}
	var migrations int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&migrations); err != nil || migrations < 1 {
		t.Fatal(migrations, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO matter_parties (id, created_at, updated_at, created_by, matter_id, contact_id, role, is_primary, role_attributes, service_address, notes) VALUES ('bad', 1, 1, 'x', 'missing-matter', 'missing-contact', 'client', 0, '{}', '', '')`); err == nil {
		t.Fatal("foreign key not enforced")
	}
	id, err := domain.ComposeV7(uint64(seedAt.UnixMilli()), 1, 900)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO fee_agreements (id, created_at, updated_at, created_by, matter_id, fee_type, amount_cents, services, status, signed_on, void_reason, file_id)
		SELECT $1, created_at, updated_at, created_by, matter_id, fee_type, amount_cents, services, 'signed', signed_on, void_reason, file_id FROM fee_agreements LIMIT 1`, string(id)); err == nil {
		t.Fatal("second active fee agreement accepted")
	}
	voidID, err := domain.ComposeV7(uint64(seedAt.UnixMilli()), 1, 901)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO fee_agreements (id, created_at, updated_at, created_by, matter_id, fee_type, amount_cents, services, status, signed_on, void_reason, file_id)
		SELECT $1, created_at, updated_at, created_by, matter_id, fee_type, amount_cents, services, 'void', signed_on, 'seed', file_id FROM fee_agreements LIMIT 1`, string(voidID)); err != nil {
		t.Fatal("void agreement", err)
	}
	timerID, err := domain.ComposeV7(uint64(seedAt.UnixMilli()), 1, 902)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO timers (id, created_at, updated_at, created_by, matter_id, user_id, started_at, stopped_at, time_entry_id)
		SELECT $1, created_at, updated_at, created_by, matter_id, user_id, started_at, NULL, NULL FROM timers LIMIT 1`, string(timerID)); err == nil {
		t.Fatal("second running timer accepted")
	}
}

func TestSettingsStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := openCoreDB(t)
	if err := ApplyReference(ctx, db, "postgres"); err != nil {
		t.Fatal(err)
	}
	store := SettingsStore{DB: db, Dialect: "postgres"}
	reg, err := settings.New(store, allowAudit{})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reg.Get(ctx, "firm.matter_number_format")
	if err != nil || got != "YYYY-NNNN" {
		t.Fatal(got, err)
	}
	if _, err := reg.Set(ctx, "billing.time_increment_minutes", "10", actor()); err != nil {
		t.Fatal(err)
	}
	got, err = reg.Get(ctx, "billing.time_increment_minutes")
	if err != nil || got != "10" {
		t.Fatal(got, err)
	}
	if _, err := reg.Reset(ctx, "billing.time_increment_minutes", actor()); err != nil {
		t.Fatal(err)
	}
	got, err = reg.Get(ctx, "billing.time_increment_minutes")
	if err != nil || got != "6" {
		t.Fatal(got, err)
	}
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 3)
	}
	sealed, err := settings.NewSealingStore(store, key, func(k string) bool { return k == "mail.smtp_password" })
	if err != nil {
		t.Fatal(err)
	}
	secretReg, err := settings.New(sealed, allowAudit{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := secretReg.Set(ctx, "mail.smtp_password", "stored-secret", actor()); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'mail.smtp_password'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "stored-secret") || !strings.HasPrefix(raw, "enc:v1:") {
		t.Fatal(raw)
	}
	got, err = secretReg.Get(ctx, "mail.smtp_password")
	if err != nil || got != "stored-secret" {
		t.Fatal(got, err)
	}
	var audits int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE entity = 'setting' AND entity_id = 'billing.time_increment_minutes'`).Scan(&audits); err != nil || audits < 1 {
		t.Fatal(audits, err)
	}
	regFail, err := settings.New(store, failAudit{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := regFail.Set(ctx, "search.min_chars", "4", actor()); err == nil {
		t.Fatal("failed audit committed a setting")
	}
	got, err = reg.Get(ctx, "search.min_chars")
	if err != nil || got != "2" {
		t.Fatal(got, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE entity_id = 'search.min_chars'`).Scan(&audits); err != nil || audits != 0 {
		t.Fatal(audits, err)
	}
	who := domain.Principal{
		UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin, domain.RoleAttorney},
		Source: domain.SourceAPIToken, TokenID: "tok-1", ModuleID: "matter-clock",
	}
	if _, err := reg.Set(ctx, "notes.page_size", "30", who); err != nil {
		t.Fatal(err)
	}
	var role, source, reason string
	if err := db.QueryRowContext(ctx, `SELECT role, source, reason FROM audit_log WHERE entity_id = 'notes.page_size'`).Scan(&role, &source, &reason); err != nil {
		t.Fatal(err)
	}
	if role != "admin,attorney" || source != "api_token" || !strings.Contains(reason, "token=tok-1") || !strings.Contains(reason, "module=matter-clock") {
		t.Fatalf("role=%q source=%q reason=%q", role, source, reason)
	}

	var beforeValue string
	var beforeAt int64
	var auditsBefore int
	if err := db.QueryRowContext(ctx, `SELECT value, updated_at FROM settings WHERE key = 'security.lockout_attempts'`).Scan(&beforeValue, &beforeAt); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log`).Scan(&auditsBefore); err != nil {
		t.Fatal(err)
	}
	denied := []domain.Principal{
		{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI},
		{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAccountant}, Source: domain.SourceUI},
		{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleClient}, Source: domain.SourceUI},
		{UserID: domain.SystemUserID, Source: domain.SourceAPIToken},
	}
	for _, who := range denied {
		if _, err := reg.Set(ctx, "security.lockout_attempts", "8", who); !errors.Is(err, settings.ErrForbidden) {
			t.Fatalf("set %+v: %v", who.Roles, err)
		}
		if _, err := reg.Reset(ctx, "security.lockout_attempts", who); !errors.Is(err, settings.ErrForbidden) {
			t.Fatalf("reset %+v: %v", who.Roles, err)
		}
	}
	var afterValue string
	var afterAt int64
	var auditsAfter int
	if err := db.QueryRowContext(ctx, `SELECT value, updated_at FROM settings WHERE key = 'security.lockout_attempts'`).Scan(&afterValue, &afterAt); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log`).Scan(&auditsAfter); err != nil {
		t.Fatal(err)
	}
	if afterValue != beforeValue || afterAt != beforeAt || auditsAfter != auditsBefore {
		t.Fatalf("denied write changed settings or audits: value %s->%s at %d->%d audits %d->%d", beforeValue, afterValue, beforeAt, afterAt, auditsBefore, auditsAfter)
	}
}

type failAudit struct{}

func (failAudit) SettingChanged(context.Context, settings.Change) error {
	return errors.New("audit down")
}

func TestPostgresSettingsInterleaved(t *testing.T) {
	ctx := context.Background()
	db := openCoreDB(t)
	if err := ApplyReference(ctx, db, "postgres"); err != nil {
		t.Fatal(err)
	}
	store := SettingsStore{DB: db, Dialect: "postgres"}
	entered := make(chan struct{})
	release := make(chan struct{})
	regA, err := settings.New(store, blockAudit{entered: entered, release: release})
	if err != nil {
		t.Fatal(err)
	}
	regB, err := settings.New(store, allowAudit{})
	if err != nil {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() {
		_, err := regA.Set(ctx, "notes.page_size", "50", actor())
		errCh <- err
	}()
	<-entered
	done := make(chan error, 1)
	go func() {
		_, err := regB.Set(ctx, "notes.page_size", "40", actor())
		done <- err
	}()
	close(release)
	if err := <-errCh; err == nil {
		t.Fatal("rolled back writer returned success")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	got, err := regB.Get(ctx, "notes.page_size")
	if err != nil || got != "40" {
		t.Fatalf("interleaved value %s %v", got, err)
	}
}

type blockAudit struct {
	entered chan struct{}
	release chan struct{}
}

func (b blockAudit) SettingChanged(context.Context, settings.Change) error {
	b.entered <- struct{}{}
	<-b.release
	return errors.New("audit down")
}

type allowAudit struct{}

func (allowAudit) SettingChanged(context.Context, settings.Change) error { return nil }

// TestApplyCount is the count `core migrate` prints as migrated=true or false for the
// supervisor's update migrator: new migrations, none on a rerun, and the ones applied
// before a later migration failed.
func TestApplyCount(t *testing.T) {
	ctx := context.Background()
	db := openDB(t)
	ms := []Migration{
		{Version: 2, Name: "0002_a", SQL: "CREATE TABLE count_a (id TEXT);\n"},
		{Version: 3, Name: "0003_b", SQL: "CREATE TABLE count_b (id TEXT);\n"},
	}
	n, err := ApplyCount(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: ms})
	if err != nil || n != 2 {
		t.Fatalf("first run applied %d, %v; want 2", n, err)
	}
	n, err = ApplyCount(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: ms})
	if err != nil || n != 0 {
		t.Fatalf("rerun applied %d, %v; want 0", n, err)
	}
	more := append(ms,
		Migration{Version: 4, Name: "0004_c", SQL: "CREATE TABLE count_c (id TEXT);\n"},
		Migration{Version: 5, Name: "0005_bad", SQL: "INSERT INTO count_missing (id) VALUES ('x');\n"})
	n, err = ApplyCount(ctx, db, ApplySpec{Owner: CoreOwner, Dialect: "postgres", Migrations: more})
	if err == nil || n != 1 {
		t.Fatalf("partial run applied %d, %v; want 1 and the count_missing error", n, err)
	}
}

func TestEventModuleMigrationExpandsWithoutRewritingActors(t *testing.T) {
	pool := openDB(t)
	ctx := context.Background()
	ms, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	ms = append(ms, eventModuleMigration(t)...)
	sort.Slice(ms, func(i, j int) bool { return ms[i].Version < ms[j].Version })
	var versions []int
	for _, m := range ms {
		versions = append(versions, m.Version)
	}
	if !reflect.DeepEqual(versions, []int{1, 200, 1550, 2150, 2201, 2280, 2290, 2291, 2300, 2360, 2361, 2362, 2363, 2364, 2365, 2366, 2367, 2368, 2369, 2370, 2371, 2440, 2441, 2450, 2451, 2461, 2470, 2471}) {
		t.Fatalf("unexpected migration versions: %v", versions)
	}
	if err := Apply(ctx, pool, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms[:2]}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO core.events (id,created_at,updated_at,created_by,actor_kind,actor_id,action,record_type,record_id,summary,client_visible) VALUES ('historic',1,1,'person','staff','person','synthetic.created','matter','record','Existing actor',0)`); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, pool, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	var actor, module, summary string
	if err := pool.QueryRowContext(ctx, `SELECT actor_id,module_id,summary FROM core.events WHERE id='historic'`).Scan(&actor, &module, &summary); err != nil {
		t.Fatal(err)
	}
	if actor != "person" || module != "" || summary != "Existing actor" {
		t.Fatalf("historical event rewritten: %s %s %s", actor, module, summary)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO core.events (id,created_at,updated_at,created_by,actor_kind,actor_id,module_id,action,record_type,record_id,summary,client_visible) VALUES ('delegated',2,2,'person','staff','person','synthetic-module','synthetic.created','matter','record','Delegated actor',0)`); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRowContext(ctx, `SELECT actor_id,module_id FROM core.events WHERE id='delegated'`).Scan(&actor, &module); err != nil || actor != "person" || module != "synthetic-module" {
		t.Fatalf("new attribution: %s %s %v", actor, module, err)
	}
}

// Late core updates are applied after domain migrations in composed installs.
func eventModuleMigration(t *testing.T) []Migration {
	t.Helper()
	const name = "1550_event_module.sql"
	raw, err := os.ReadFile("../core/migrations/" + name)
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := LoadFS(fstest.MapFS{name: {Data: raw}})
	if err != nil {
		t.Fatal(err)
	}
	if task, ok := TaskForVersion(migrations[0].Version); !ok || task != "core-update-2d" {
		t.Fatalf("attribution migration allocation: %s", task)
	}
	return migrations
}

func TestPostgresSettingsCaseExamplesAudit(t *testing.T) {
	ctx := context.Background()
	db := openCoreDB(t)
	if err := ApplyReference(ctx, db, "postgres"); err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(SettingsStore{DB: db, Dialect: "postgres"}, failAudit{})
	if err != nil {
		t.Fatal(err)
	}
	// A failure inserting the second durable audit row must roll back both
	// values and the first audit row, before any external notification.
	if _, err := db.ExecContext(ctx, `ALTER TABLE audit_log ADD CONSTRAINT refuse_derived_audit CHECK (entity_id <> 'practice.case_number_patterns')`); err != nil {
		t.Fatal(err)
	}
	examples := `["2026-CV-1"]`
	if _, err := reg.Set(ctx, "practice.case_number_examples", examples, actor()); err == nil {
		t.Fatal("expected transactional audit failure")
	}
	for _, def := range settings.Definitions() {
		if def.Key == "practice.case_number_examples" || def.Key == "practice.case_number_patterns" {
			if got, err := reg.Get(ctx, def.Key); err != nil || got != def.Default {
				t.Fatalf("failed pair changed %s: %q %v", def.Key, got, err)
			}
		}
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE entity_id IN ('practice.case_number_examples', 'practice.case_number_patterns')`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed pair left audit rows: %d %v", count, err)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE audit_log DROP CONSTRAINT refuse_derived_audit`); err != nil {
		t.Fatal(err)
	}
	// The external auditor fails, but both durable audit rows and values commit.
	if _, err := reg.Set(ctx, "practice.case_number_examples", examples, actor()); err != nil {
		t.Fatalf("committed save reported as failed: %v", err)
	}
	for _, key := range []string{"practice.case_number_examples", "practice.case_number_patterns"} {
		value, err := reg.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var audited string
		if err := db.QueryRowContext(ctx, `SELECT new_value FROM audit_log WHERE entity = 'setting' AND entity_id = $1`, key).Scan(&audited); err != nil || audited != value {
			t.Fatalf("%s durable audit: %q value: %q error: %v", key, audited, value, err)
		}
	}
}

func TestContactProvenanceMigrationAllocationAndUpgrade(t *testing.T) {
	for _, version := range []int{2150, 2199} {
		if task, ok := TaskForVersion(version); !ok || task != "intake-portal-invite" {
			t.Fatalf("allocation %d %s", version, task)
		}
	}
	ctx := context.Background()
	pool := openDB(t)
	migrations, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, pool, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: migrations[:2]}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO core.contacts (id,created_at,updated_at,created_by,kind,given_name,middle_name,family_name,prefix,suffix,full_name,preferred_name,also_known_as,date_of_birth,date_of_death,ssn_ein_ciphertext,entity_type,formation_state,formation_date,archived,source) VALUES ('historic',1,1,'system','person','','','','','','Historic','','','','','','','','',0,'')`); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, pool, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: migrations}); err != nil {
		t.Fatal(err)
	}
	var module, workflow string
	if err := pool.QueryRowContext(ctx, `SELECT created_module_id,created_workflow_id FROM core.contacts WHERE id='historic'`).Scan(&module, &workflow); err != nil {
		t.Fatal(err)
	}
	if module != "" || workflow != "" {
		t.Fatal("historic contact was attributed to a workflow")
	}
}

func TestPortableIdentityMigrationPreservesLegacyAuditAndConflictingProvenance(t *testing.T) {
	ctx := context.Background()
	pool := openDB(t)
	migrations, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	var prior []Migration
	for _, migration := range migrations {
		if migration.Version < 2461 {
			prior = append(prior, migration)
		}
	}
	spec := ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: prior}
	if err := Apply(ctx, pool, spec); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO core.audit_log
		(id, created_at, updated_at, created_by, actor_id, role, source, entity, entity_id, field, old_value, new_value, reason)
		VALUES ('restore-start', 1, 1, 'system', 'system', '', 'system', 'restore', 'backup', 'started', '', '', ''),
		       ('outgoing-stage', 1, 1, 'system', 'system', '', 'system', 'portable_import_stage', 'job', 'state', '', 'staged', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.ExecContext(ctx, `INSERT INTO core.portable_contact_provenance
		(installation_id, source_system, dataset_id, entity, source_id, contact_id, projection_sha256, revision,
		 job_id, profile_id, namespace, evidence_reference, evidence_revision, archive_digest, binding_audit_id,
		 format_version, schema_sha256, table_version, created_at, created_by)
		SELECT installation, 'legacy', 'dataset', 'contacts', 'source-contact', contact, 'projection', 'revision',
		 'job', 'profile', 'namespace', 'evidence', 'revision', 'archive', 'binding', '1', 'schema', '1', 1, 'system'
		FROM (VALUES ('old-volume', 'first-contact'), ('replacement-volume', 'second-contact')) AS copies(installation, contact)`); err != nil {
		t.Fatal(err)
	}
	spec.Migrations = migrations
	if err := Apply(ctx, pool, spec); err != nil {
		t.Fatal(err)
	}
	var recovered bool
	if err := pool.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM core.portable_recovered_audit WHERE audit_id = 'outgoing-stage'
	)`).Scan(&recovered); err != nil || recovered {
		t.Fatalf("a restore start falsely classified active audit: classified=%t err=%v", recovered, err)
	}
	var count int
	var contactIndex, documentIndex bool
	if err := pool.QueryRowContext(ctx, `SELECT count(*),
		to_regclass('core.portable_contact_provenance_dataset_source') IS NOT NULL,
		to_regclass('core.portable_document_provenance_dataset_source') IS NOT NULL
		FROM core.portable_contact_provenance`).Scan(&count, &contactIndex, &documentIndex); err != nil || count != 2 || contactIndex || !documentIndex {
		t.Fatalf("legacy reservations or index status changed: count=%d contact=%t document=%t err=%v", count, contactIndex, documentIndex, err)
	}
}

func TestPortableDocumentVersionMigrationPreserves2450Rows(t *testing.T) {
	ctx := context.Background()
	plain := openPostgres(t, "")
	migrations, err := Embedded()
	if err != nil {
		t.Fatal(err)
	}
	var prior []Migration
	var hasVersionHistory bool
	for _, migration := range migrations {
		if migration.Version < 2451 {
			prior = append(prior, migration)
		}
		if migration.Version == 2451 {
			hasVersionHistory = true
		}
	}
	if !hasVersionHistory {
		t.Fatal("2451 missing")
	}
	if err := Apply(ctx, plain, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: prior}); err != nil {
		t.Fatal(err)
	}
	if err := plain.Close(); err != nil {
		t.Fatal(err)
	}
	db := openPostgresNamed(t, dbName(t), "core")
	if err := ApplySynthetic(ctx, db, "postgres"); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT f.id, v.id, f.matter_id, f.created_by, v.size_bytes, v.sha256, v.media_type
		FROM files f JOIN file_versions v ON v.id = f.current_version_id ORDER BY f.id`)
	if err != nil {
		t.Fatal(err)
	}
	type seeded struct {
		file, version, matter, user, sha, media string
		size                                    int64
	}
	var seededRows []seeded
	for rows.Next() {
		var row seeded
		if err := rows.Scan(&row.file, &row.version, &row.matter, &row.user, &row.size, &row.sha, &row.media); err != nil {
			t.Fatal(err)
		}
		seededRows = append(seededRows, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(seededRows) < 2 {
		t.Fatal("synthetic files missing")
	}
	kept, other := seededRows[0], seededRows[1]
	var user string
	if err := db.QueryRowContext(ctx, `SELECT id FROM users ORDER BY id LIMIT 1`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	kept.user, other.user = user, user
	archive := strings.Repeat("c", 64)
	insert := `INSERT INTO portable_document_provenance (
		installation_id, source_system, dataset_id, source_file_id, source_version_id, source_version_number,
		file_id, version_id, size_bytes, sha256, media_type, matter_id, folder_id, display_name, archive_sha256, created_at, created_by
	) VALUES ($1,'synthetic','dataset-kept',$2,$3,$4,$5,$6,$7,$8,$9,$10,'',$11,$12,1,$13)`
	if _, err := db.ExecContext(ctx, insert, "install-kept", "file-kept", "ver-kept", 1, kept.file, kept.version, kept.size, kept.sha, kept.media, kept.matter, "Kept.txt", archive, kept.user); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, insert, "install-kept", "file-later", "ver-later", 2, other.file, other.version, other.size, other.sha, other.media, other.matter, "Later.txt", archive, other.user); err == nil {
		t.Fatal("2450 accepted a version number other than 1")
	}
	if err := Apply(ctx, db, ApplySpec{Owner: CoreOwner, Schema: "core", Dialect: "postgres", Migrations: migrations}); err != nil {
		t.Fatal(err)
	}
	var number int64
	var version, sha, name, fileID string
	if err := db.QueryRowContext(ctx, `SELECT source_version_number, version_id, sha256, display_name, file_id FROM portable_document_provenance WHERE source_file_id = 'file-kept'`).Scan(&number, &version, &sha, &name, &fileID); err != nil {
		t.Fatal(err)
	}
	if number != 1 || version != kept.version || sha != kept.sha || name != "Kept.txt" || fileID != kept.file {
		t.Fatalf("2450 row changed: %d %s %s %s %s", number, version, sha, name, fileID)
	}
	var history int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM portable_document_version_provenance WHERE source_file_id = 'file-kept'`).Scan(&history); err != nil || history != 0 {
		t.Fatalf("2450 row gained history %d %v", history, err)
	}
	if _, err := db.ExecContext(ctx, insert, "install-kept", "file-zero", "ver-zero", 0, other.file, other.version, other.size, other.sha, other.media, other.matter, "Zero.txt", archive, other.user); err == nil {
		t.Fatal("a zero source version number was stored")
	}
	if _, err := db.ExecContext(ctx, insert, "install-kept", "file-later", "ver-later", 2, other.file, other.version, other.size, other.sha, other.media, other.matter, "Later.txt", archive, other.user); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT source_version_number, version_id, display_name FROM portable_document_provenance WHERE source_file_id = 'file-kept'`).Scan(&number, &version, &name); err != nil {
		t.Fatal(err)
	}
	if number != 1 || version != kept.version || name != "Kept.txt" {
		t.Fatal("a later insert rewrote the 2450 row")
	}
}
