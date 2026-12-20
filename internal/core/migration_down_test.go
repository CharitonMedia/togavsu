package core

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/db"
)

// migrationsWithoutDown are the core migrations that shipped before a failed update
// could undo a migration in place. Undoing one of them needs the pre-update backup.
// Later migrations need a down section unless rollback explicitly requires a snapshot.
var migrationsWithoutDown = map[int]bool{
	1: true, 1000: true, 1300: true, 1301: true, 1302: true, 1303: true, 1304: true, 1305: true,
	1400: true, 1450: true, 1500: true, 1501: true, 1502: true, 1550: true, 1600: true,
	1900: true, 1901: true, 1905: true, 2101: true, 2150: true, 2260: true, 2261: true,
	2440: true, // Removing matter walls permanently deletes their membership data.
}

func TestNewCoreMigrationsHaveDownSections(t *testing.T) {
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if !migrationsWithoutDown[m.Version] && !db.HasDown(m.SQL) {
			t.Errorf("core migration %d (%s) needs a -- +goose Down section that undoes it, so a failed update can put the database back without the backup", m.Version, m.Name)
		}
	}
}

// Every core down section runs: apply the whole release, then undo everything that can
// be undone, newest first, in one transaction.
func TestCoreMigrationDownSectionsRoundTrip(t *testing.T) {
	ctx := context.Background()
	dsn := testDSN(t)
	pool, err := db.OpenPostgres(dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	spec := db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms, OneTransaction: true}
	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	applied, err := db.ApplyVersionsConn(ctx, conn, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != len(ms) {
		t.Fatalf("applied %d of %d", len(applied), len(ms))
	}
	var reversible []int
	for _, m := range ms {
		if db.HasDown(m.SQL) {
			reversible = append(reversible, m.Version)
		}
	}
	if err := db.RevertConn(ctx, conn, spec, reversible); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM core.schema_migrations WHERE owner = $1 AND version > 0`, db.CoreOwner).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != len(ms)-len(reversible) {
		t.Fatalf("%d migrations left recorded, want %d", left, len(ms)-len(reversible))
	}
}
