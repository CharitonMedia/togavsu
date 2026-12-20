package main

import (
	"bytes"
	"context"
	"database/sql"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/bootstrap"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// outValue is the value of key= in a command's stdout, or "" when the line is missing.
func outValue(out, key string) string {
	for _, line := range strings.Split(out, "\n") {
		if v, ok := strings.CutPrefix(line, key+"="); ok {
			return v
		}
	}
	return ""
}

func parsedVersions(t *testing.T, raw string) []int {
	t.Helper()
	vs, err := parseVersions(raw)
	if err != nil {
		t.Fatalf("versions %q: %v", raw, err)
	}
	return vs
}

// coreObjects lists schema core's tables, columns and functions, as kind:name.
func coreObjects(t *testing.T, q *sql.DB) []string {
	t.Helper()
	rows, err := q.Query(`SELECT 'table:' || tablename FROM pg_tables WHERE schemaname = 'core'
		UNION ALL SELECT 'column:' || table_name || '.' || column_name FROM information_schema.columns WHERE table_schema = 'core'
		UNION ALL SELECT 'function:' || p.proname FROM pg_proc p JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'core'
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

// blocker returns SQL that puts something in the way of creating object, and SQL that
// clears it again.
func blocker(object string) (block, clear string) {
	kind, name, _ := strings.Cut(object, ":")
	switch kind {
	case "table":
		return `CREATE TABLE core.` + name + ` (blocker int)`, `DROP TABLE core.` + name
	case "column":
		tbl, col, _ := strings.Cut(name, ".")
		return `ALTER TABLE core.` + tbl + ` ADD COLUMN ` + col + ` int`, `ALTER TABLE core.` + tbl + ` DROP COLUMN ` + col
	default:
		return `CREATE FUNCTION core.` + name + `() RETURNS int LANGUAGE sql AS 'SELECT 1'`, `DROP FUNCTION core.` + name + `()`
	}
}

// TestMigrateDownCommand (AC-016): core migrate prints the versions it committed, and
// still names them when a later migration fails; core migrate-down undoes the newest
// ones, prints reverted=, and leaves the ledgers sealed; it exits 3 with nothing changed
// when a version has no down section, and 2 for a bad version list.
func TestMigrateDownCommand(t *testing.T) {
	ctx := context.Background()
	super := testkit.NewDatabase(t, "md", "cmd/core/"+t.Name())
	appDSN := testkit.AppRole(t, super)
	syntheticEnv(t)
	t.Setenv("TOGAVSU_DATABASE_URL", appDSN)
	t.Setenv(bootstrap.AdminDatabaseURLName, testkit.AdminURL(t))
	admin, err := db.OpenPostgres(super, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	appDB, err := db.OpenPostgres(appDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	defer appDB.Close()
	sealed := func(stage string) {
		t.Helper()
		if err := db.VerifySealed(ctx, appDB); err != nil {
			t.Fatalf("%s: VerifySealed: %v", stage, err)
		}
	}
	run := func(f func(*bytes.Buffer, *bytes.Buffer) int) (int, string, string) {
		var out, errb bytes.Buffer
		code := f(&out, &errb)
		return code, out.String(), errb.String()
	}
	migrateNow := func() (int, string, string) {
		return run(func(o, e *bytes.Buffer) int { return migrate(ctx, o, e) })
	}
	down := func(args ...string) (int, string, string) {
		return run(func(o, e *bytes.Buffer) int { return migrateDown(ctx, args, o, e) })
	}

	code, out, errs := migrateNow()
	all := parsedVersions(t, outValue(out, "applied"))
	if code != 0 || outValue(out, "migrated") != "true" || len(all) < 3 {
		t.Fatalf("first migrate: exit %d stdout %q stderr %q", code, out, errs)
	}
	sealed("first migrate")
	newest := all[len(all)-1]

	// Bad version lists exit 2 before touching the database.
	for _, args := range [][]string{nil, {""}, {"x"}, {"0"}, {"5,-1"}, {"1", "2"}} {
		if code, _, _ := down(args...); code != 2 {
			t.Fatalf("migrate-down %q: exit %d", args, code)
		}
	}

	// The first core migration has no down section: exit 3, and nothing is undone,
	// including the newest one named with it, and it says so with reverted=none.
	before := coreObjects(t, admin)
	if code, out, errs := down(strconv.Itoa(newest) + "," + strconv.Itoa(all[0])); code != 3 || outValue(out, "reverted") != "none" || !strings.Contains(errs, "down section") {
		t.Fatalf("migrate-down with a one-way version: exit %d stdout %q stderr %q", code, out, errs)
	}
	if after := coreObjects(t, admin); !slices.Equal(before, after) {
		t.Fatalf("a refused migrate-down changed the schema: %v -> %v", before, after)
	}
	sealed("refused migrate-down")

	// Removing matter walls deletes existing memberships. The supervisor must
	// restore a snapshot because the migration cannot be undone in place.
	const dropMatterWalls = 2440
	if code, out, errs := down(strconv.Itoa(dropMatterWalls)); code != 3 || outValue(out, "reverted") != "none" || !strings.Contains(errs, "down section") {
		t.Fatalf("migrate-down for removed matter walls: exit %d stdout %q stderr %q", code, out, errs)
	}
	if after := coreObjects(t, admin); !slices.Equal(before, after) {
		t.Fatalf("the refused matter-wall undo changed the schema: %v -> %v", before, after)
	}
	all = slices.DeleteFunc(all, func(version int) bool { return version == dropMatterWalls })

	// Undo the newest migrations until one removes a schema object. Data-only
	// migrations (such as SMTP setting preservation) are reversible too, but
	// cannot be made to fail by creating a conflicting schema object.
	const smtpUpgrade = 2350
	var created []string
	blockedIndex := len(all) - 1
	for ; blockedIndex > 1; blockedIndex-- {
		version := all[blockedIndex]
		before := coreObjects(t, admin)
		if code, out, errs := down(strconv.Itoa(version)); code != 0 || outValue(out, "reverted") != strconv.Itoa(version) {
			t.Fatalf("migrate-down %d: exit %d stdout %q stderr %q", version, code, out, errs)
		}
		sealed("migrate-down tail")
		after := coreObjects(t, admin)
		for _, object := range before {
			if !slices.Contains(after, object) {
				created = append(created, object)
			}
		}
		if len(created) != 0 || version == smtpUpgrade {
			break
		}
	}
	if len(created) == 0 && all[blockedIndex] != smtpUpgrade {
		t.Fatal("no reversible migration to obstruct")
	}
	previous := all[blockedIndex-1]
	if code, out, errs := down(strconv.Itoa(previous)); code != 0 || outValue(out, "reverted") != strconv.Itoa(previous) {
		t.Fatalf("migrate-down %d: exit %d stdout %q stderr %q", previous, code, out, errs)
	}
	sealed("migrate-down predecessor")
	var object, block, clear string
	if len(created) == 0 && all[blockedIndex] == smtpUpgrade {
		if _, err := admin.ExecContext(ctx, `INSERT INTO core.settings
			(id, created_at, updated_at, created_by, key, value)
			VALUES ('smtp-port-fixture', 1, 1, '019b76da-a800-7000-8000-000000000001', 'mail.smtp_port', '465')`); err != nil {
			t.Fatal(err)
		}
		object = "mail.smtp_security.2350 primary key"
		block = `INSERT INTO core.settings (id, created_at, updated_at, created_by, key, value)
			VALUES ('mail.smtp_security.2350', 1, 1, '019b76da-a800-7000-8000-000000000001', 'synthetic.blocker', 'block')`
		clear = `DELETE FROM core.settings WHERE id = 'mail.smtp_security.2350' AND key = 'synthetic.blocker'`
	} else {
		if len(created) == 0 {
			t.Fatalf("migration %d created no table, column or function to put in the way", all[blockedIndex])
		}
		object = created[0]
		for _, candidate := range created {
			if strings.HasPrefix(candidate, "table:") {
				object = candidate
				break
			}
		}
		block, clear = blocker(object)
	}
	if _, err := admin.ExecContext(ctx, block); err != nil {
		t.Fatalf("%s: %v", block, err)
	}
	code, out, errs = migrateNow()
	if code != 1 || outValue(out, "migrated") != "true" || outValue(out, "applied") != strconv.Itoa(previous) {
		t.Fatalf("migrate with %s in the way: exit %d stdout %q stderr %q", object, code, out, errs)
	}
	if _, err := admin.ExecContext(ctx, clear); err != nil {
		t.Fatalf("%s: %v", clear, err)
	}
	var remaining []string
	for _, version := range all[blockedIndex:] {
		remaining = append(remaining, strconv.Itoa(version))
	}
	if code, out, errs := migrateNow(); code != 0 || outValue(out, "applied") != strings.Join(remaining, ",") {
		t.Fatalf("migrate after clearing the way: exit %d stdout %q stderr %q", code, out, errs)
	}
	sealed("migrate again")
	if all[blockedIndex] == smtpUpgrade {
		var value string
		var audits int
		if err := admin.QueryRowContext(ctx, `SELECT value FROM core.settings WHERE key = 'mail.smtp_security'`).Scan(&value); err != nil || value != "starttls" {
			t.Fatalf("SMTP upgrade retry: value=%q err=%v", value, err)
		}
		if err := admin.QueryRowContext(ctx, `SELECT count(*) FROM core.audit_log WHERE entity = 'setting' AND entity_id = 'mail.smtp_security' AND reason LIKE 'migration 2350:%'`).Scan(&audits); err != nil || audits != 1 {
			t.Fatalf("SMTP upgrade audit: count=%d err=%v", audits, err)
		}
	}

	// Undoing the migrations from the one that created an append-only table (2300, the
	// trust reconciliation sign-offs) to the newest drops that table. That is a good
	// undo: it exits 0, and every append-only table still there stays sealed.
	const signoffs = 2300
	var tail []string
	var replay []int
	for _, v := range all {
		if v >= signoffs {
			tail = append(tail, strconv.Itoa(v))
			replay = append(replay, v)
		}
	}
	if len(tail) == 0 || tail[0] != strconv.Itoa(signoffs) {
		t.Fatalf("migration %d is not among %v", signoffs, all)
	}
	list := strings.Join(tail, ",")
	if code, out, errs := down(list); code != 0 || outValue(out, "reverted") == "" {
		t.Fatalf("migrate-down %s: exit %d stdout %q stderr %q", list, code, out, errs)
	}
	if slices.Contains(coreObjects(t, admin), "table:trust_reconciliation_signoffs") {
		t.Fatal("migrate-down left trust_reconciliation_signoffs")
	}
	if err := db.VerifySealedPresent(ctx, appDB); err != nil {
		t.Fatalf("after migrate-down %s: %v", list, err)
	}
	// Reset the tested one-way migration marker only after the newer rows
	// are gone, so the full tail is reapplied in version order.
	if _, err := admin.ExecContext(ctx, `DELETE FROM core.schema_migrations WHERE owner = $1 AND version = $2`, db.CoreOwner, dropMatterWalls); err != nil {
		t.Fatal(err)
	}
	replay = append(replay, dropMatterWalls)
	slices.Sort(replay)
	wantReplay := make([]string, 0, len(replay))
	for _, version := range replay {
		wantReplay = append(wantReplay, strconv.Itoa(version))
	}
	if code, out, errs := migrateNow(); code != 0 || outValue(out, "applied") != strings.Join(wantReplay, ",") {
		t.Fatalf("migrate after undoing %s: exit %d stdout %q stderr %q", list, code, out, errs)
	}
	sealed("migrate after undoing the sign-offs")
	if code, out, _ := migrateNow(); code != 0 || outValue(out, "migrated") != "false" || outValue(out, "applied") != "" {
		t.Fatalf("migrate with nothing pending: exit %d stdout %q", code, out)
	}
	// Reproduce the integration branch's ledger with both document migrations
	// already installed and the contact migration still recorded as version 2440.
	if _, err := admin.ExecContext(ctx, `DELETE FROM core.schema_migrations WHERE owner = $1 AND version = 2440`, db.CoreOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, `UPDATE core.schema_migrations SET version = 2440 WHERE owner = $1 AND version = 2441`, db.CoreOwner); err != nil {
		t.Fatal(err)
	}
	if code, out, errs := migrateNow(); code != 0 || outValue(out, "applied") != "2440" {
		t.Fatalf("migrate the portable branch ledger: exit %d stdout %q stderr %q", code, out, errs)
	}
}
