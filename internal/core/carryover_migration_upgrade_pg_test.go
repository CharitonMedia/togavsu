package core

import (
	"context"
	"slices"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
)

// The carry-over migrations must upgrade an install that already applied
// main's module-uninstall backup migration, rather than insert older versions.
func TestCarryoverMigrationsUpgradeMain(t *testing.T) {
	ctx := context.Background()
	pool, err := db.OpenPostgres(testDSN(t), "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	var before, after []db.Migration
	for _, m := range ms {
		if m.Version <= 2380 {
			before = append(before, m)
		}
		if m.Version <= 2400 {
			after = append(after, m)
		}
	}
	spec := db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}
	if err := db.Apply(ctx, pool, spec); err != nil {
		t.Fatal(err)
	}
	var latest int
	if err := pool.QueryRowContext(ctx, `SELECT max(version) FROM core.schema_migrations WHERE owner=$1`, db.CoreOwner).Scan(&latest); err != nil || latest != 2380 {
		t.Fatalf("pre-upgrade version %d: %v", latest, err)
	}
	spec.Migrations = after
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	applied, err := db.ApplyVersionsConn(ctx, conn, spec)
	if err != nil || !slices.Equal(applied, []int{2390, 2400}) {
		t.Fatalf("upgrade applied %v: %v", applied, err)
	}
	for _, table := range []string{"trust_balance_checks", "module_two_phase"} {
		var exists bool
		if err := conn.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, "core."+table).Scan(&exists); err != nil || !exists {
			t.Fatalf("missing %s: %v", table, err)
		}
	}
	applied, err = db.ApplyVersionsConn(ctx, conn, spec)
	if err != nil || len(applied) != 0 {
		t.Fatalf("repeat applied %v: %v", applied, err)
	}
}
