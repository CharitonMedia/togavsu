//go:build integration

package supervisor

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A session that holds an exclusive table lock, as a paused module mid-migration
// would, doesn't stall the snapshot. The dump waits only until that session ends,
// and reads the rows as they were when the snapshot was taken.
func TestSnapshotDumpReadsFromTheSnapshot(t *testing.T) {
	url := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TOGAVSU_TEST_DATABASE_URL is required")
	}
	ctx := context.Background()
	apply := ApplyCommand(os.Getenv("TOGAVSU_PSQL"), url)
	setup := `DROP SCHEMA IF EXISTS snap_mod CASCADE;
CREATE SCHEMA snap_mod;
CREATE TABLE snap_mod.notes (id integer PRIMARY KEY, body text);
INSERT INTO snap_mod.notes VALUES (1, 'before the snapshot');`
	if err := apply(ctx, strings.NewReader(setup)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = apply(context.Background(), strings.NewReader("DROP SCHEMA IF EXISTS snap_mod CASCADE;")) })

	held, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close(ctx)
	tx, err := held.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, "LOCK TABLE snap_mod.notes IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}

	dump, release, err := SnapshotDumpCommand(os.Getenv("TOGAVSU_PG_DUMP"), url)(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// The module runs again and finishes its work after the snapshot.
	if _, err := tx.Exec(ctx, "INSERT INTO snap_mod.notes VALUES (2, 'after the snapshot')"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := dump(ctx, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "before the snapshot") || strings.Contains(out.String(), "after the snapshot") {
		t.Fatalf("dump does not read from the snapshot:\n%s", out.String())
	}
}
