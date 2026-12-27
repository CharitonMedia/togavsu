package core

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestF09UpgradeFromOriginMainAppliesSkippedStatus applies origin/main through
// migration 2590, then the rest of this release with Goose. A skipped Doc Tender
// unit status must land after that upgrade, not as an out-of-order 2004.
func TestF09UpgradeFromOriginMainAppliesSkippedStatus(t *testing.T) {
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
	maxVersion := 0
	for _, m := range ms {
		if m.Version > maxVersion {
			maxVersion = m.Version
		}
	}
	laterVersion := maxVersion + 1
	later := db.Migration{Version: laterVersion, Name: fmt.Sprintf("%d_later_noop.sql", laterVersion), SQL: "-- +goose Up\nSELECT 1;\n"}
	ms = append(ms, later)
	var skipped db.Migration
	var before []db.Migration
	for _, m := range ms {
		if strings.Contains(m.Name, "unit_status_skipped") {
			skipped = m
		}
		if m.Version <= 2590 {
			before = append(before, m)
		}
	}
	if skipped.Version == 0 {
		t.Fatal("this release has no skipped-status migration")
	}
	if skipped.Version <= 2590 {
		t.Fatalf("skipped-status migration version %d is not after origin/main 2590", skipped.Version)
	}
	if task, ok := db.TaskForVersion(skipped.Version); !ok || task == "" {
		t.Fatalf("skipped-status version %d is outside the allocated ranges", skipped.Version)
	}
	has2590 := false
	for _, m := range before {
		if m.Version == 2590 {
			has2590 = true
		}
		if m.Version > 2590 {
			t.Fatalf("origin/main baseline includes later migration %d %s", m.Version, m.Name)
		}
	}
	if !has2590 {
		t.Fatal("baseline must include origin/main through migration 2590")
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
		t.Fatalf("origin/main through 2590: %v", err)
	}
	applied, err := db.ApplySealedVersions(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms})
	if err != nil {
		t.Fatalf("upgrade from origin/main applied %v: %v", applied, err)
	}
	if len(applied) == 0 {
		t.Fatal("upgrade from origin/main applied zero migrations")
	}
	found := false
	found2600 := false
	foundLater := false
	for _, v := range applied {
		if v == skipped.Version {
			found = true
		}
		if v == 2600 {
			found2600 = true
		}
		if v == later.Version {
			foundLater = true
		}
		if v <= 2590 {
			t.Fatalf("upgrade reapplied origin/main version %d in %v", v, applied)
		}
	}
	if !found {
		t.Fatalf("upgrade applied %v, want skipped-status version %d", applied, skipped.Version)
	}
	if !found2600 {
		t.Fatalf("upgrade applied %v, want 2600", applied)
	}
	if !foundLater {
		t.Fatalf("upgrade applied %v, want later migration %d", applied, later.Version)
	}
	var def string
	if err := pool.QueryRowContext(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = 'doc_tender_units_status_check'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(def, "skipped") {
		t.Fatalf("unit status check after upgrade: %s", def)
	}
}
