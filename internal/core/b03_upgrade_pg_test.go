package core

import (
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestB03UpgradeFromOriginMainAddsStartupState applies origin/main through
// migration 2600, then the rest of this release. startup_state must land after
// that upgrade, not as an out-of-order earlier version.
func TestB03UpgradeFromOriginMainAddsStartupState(t *testing.T) {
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
	var added db.Migration
	var before []db.Migration
	for _, m := range ms {
		if strings.Contains(m.Name, "module_startup_state") {
			added = m
		}
		if m.Version <= 2600 {
			before = append(before, m)
		}
	}
	if added.Version == 0 {
		t.Fatal("this release has no module startup_state migration")
	}
	if added.Version <= 2600 {
		t.Fatalf("startup_state migration version %d is not after origin/main 2600", added.Version)
	}
	if task, ok := db.TaskForVersion(added.Version); !ok || task != "b03-module-startup" {
		t.Fatalf("startup_state version %d task %q", added.Version, task)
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
	applied, err := db.ApplySealedVersions(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms})
	if err != nil {
		t.Fatalf("upgrade from origin/main applied %v: %v", applied, err)
	}
	found := false
	for _, v := range applied {
		if v == added.Version {
			found = true
		}
		if v <= 2600 {
			t.Fatalf("upgrade reapplied origin/main version %d in %v", v, applied)
		}
	}
	if !found {
		t.Fatalf("upgrade applied %v, want startup_state version %d", applied, added.Version)
	}
	var n int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = 'core' AND table_name = 'modules' AND column_name = 'startup_state'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("startup_state column missing after upgrade")
	}
}
