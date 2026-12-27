package core

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestA05UpgradeFromOriginMainAllowsReversalType applies origin/main through
// migration 2600, then the rest of this release. New reversals must be able to
// store entry_type reversal after that upgrade, not as an out-of-order 400-range
// version.
func TestA05UpgradeFromOriginMainAllowsReversalType(t *testing.T) {
	ctx := context.Background()
	adminDSN := testDSN(t)
	dsn := testkit.AppRole(t, adminDSN)
	plain, err := db.OpenPostgres(adminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	var reversal db.Migration
	var before []db.Migration
	for _, m := range ms {
		if strings.Contains(m.Name, "reversal_entry_type") {
			reversal = m
		}
		if m.Version <= 2600 {
			before = append(before, m)
		}
	}
	if reversal.Version == 0 {
		t.Fatal("this release has no reversal entry_type migration")
	}
	if reversal.Version <= 2600 {
		t.Fatalf("reversal migration version %d is not after origin/main 2600", reversal.Version)
	}
	if task, ok := db.TaskForVersion(reversal.Version); !ok || task != "a05-future-trust-reversals" {
		t.Fatalf("reversal version %d task %q", reversal.Version, task)
	}
	has2600 := false
	for _, m := range before {
		if m.Version == 2600 {
			has2600 = true
		}
		if m.Version > 2600 {
			t.Fatalf("origin/main baseline includes later migration %d %s", m.Version, m.Name)
		}
	}
	if !has2600 {
		t.Fatal("baseline must include origin/main through migration 2600")
	}
	pool, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	var role string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplySealed(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatalf("origin/main through 2600: %v", err)
	}
	var beforeDef string
	if err := pool.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'trust_ledger_entry_type_check'`).Scan(&beforeDef); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(beforeDef, "reversal") {
		t.Fatalf("origin/main already allows reversal: %s", beforeDef)
	}
	applied, err := db.ApplySealedVersions(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms})
	if err != nil {
		t.Fatalf("upgrade from origin/main applied %v: %v", applied, err)
	}
	found := false
	for _, v := range applied {
		if v == reversal.Version {
			found = true
		}
		if v <= 2600 {
			t.Fatalf("upgrade reapplied origin/main version %d in %v", v, applied)
		}
	}
	if !found {
		t.Fatalf("upgrade applied %v, want reversal version %d", applied, reversal.Version)
	}
	var def string
	if err := pool.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'trust_ledger_entry_type_check'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(def, "reversal") {
		t.Fatalf("entry type check after upgrade: %s", def)
	}
}
