//go:build integration

package supervisor

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

// A transaction a module migration prepared and never finished is in the core database
// when a restore runs. The restore path rolls it back before the safety backup, so the
// dump and the swap go through, and its work is gone with the database it was in. A
// prepared transaction Togavsu didn't start stops the restore with nothing rolled back.
func TestRestoreRollsBackTogavsuPrepared(t *testing.T) {
	url := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if url == "" {
		t.Fatal("TOGAVSU_TEST_DATABASE_URL is required")
	}
	admin, err := withDatabase(url, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	psql := os.Getenv("TOGAVSU_PSQL")
	apply := ApplyCommand(psql, url)
	run := func(sql string) {
		t.Helper()
		if err := apply(ctx, strings.NewReader(sql)); err != nil {
			t.Fatal(err)
		}
	}
	prepared := func() []string {
		t.Helper()
		got, err := psqlLines(ctx, psql, url, "SELECT gid FROM pg_prepared_xacts WHERE database = current_database() ORDER BY gid")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	const (
		mig     = "togavsu-2pc.mig.n1.core.0001.mod_test"
		carry   = "togavsu-carry-job-1-w1-1"
		foreign = "external-tool-1"
	)
	cleanup := func() {
		for _, gid := range prepared() {
			if gid == mig || gid == carry || gid == foreign {
				_ = psqlExec(ctx, psql, url, "ROLLBACK PREPARED "+carryLiteral(gid))
			}
		}
		_ = apply(ctx, strings.NewReader("DROP SCHEMA IF EXISTS core CASCADE;"))
	}
	cleanup()
	t.Cleanup(cleanup)
	run(`CREATE SCHEMA core;
CREATE TABLE core.synthetic_items (id integer PRIMARY KEY, name text);
INSERT INTO core.synthetic_items VALUES (1, 'alpha'), (2, 'beta');`)
	store := &Store{Dir: t.TempDir(), Passphrase: "synthetic-passphrase", Dump: DumpCommand(os.Getenv("TOGAVSU_PG_DUMP"), url)}
	backup, err := store.Create(ctx, reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	clear := ClearPreparedCommand(psql, admin, url)

	// A prepared transaction Togavsu didn't start blocks the restore, and nothing,
	// Togavsu's own prepared transaction included, is rolled back.
	run(`BEGIN; INSERT INTO core.synthetic_items VALUES (3, 'module'); PREPARE TRANSACTION '` + mig + `';`)
	run(`BEGIN; INSERT INTO core.synthetic_items VALUES (4, 'other'); PREPARE TRANSACTION '` + foreign + `';`)
	if err := clear(ctx); !errors.Is(err, ErrForeignPrepared) {
		t.Fatalf("err = %v", err)
	}
	if got := strings.Join(prepared(), ","); got != foreign+","+mig {
		t.Fatalf("prepared %s", got)
	}
	if err := psqlExec(ctx, psql, url, "ROLLBACK PREPARED '"+foreign+"'"); err != nil {
		t.Fatal(err)
	}

	// Togavsu's prepared transactions alone: a migration's, and one of a bring-back's
	// steps. Both are rolled back, and the restore that follows goes through.
	run(`BEGIN; INSERT INTO core.synthetic_items VALUES (5, 'carry'); PREPARE TRANSACTION '` + carry + `';`)
	if err := clear(ctx); err != nil {
		t.Fatal(err)
	}
	if got := prepared(); len(got) != 0 {
		t.Fatalf("still prepared %v", got)
	}
	safety, err := store.Create(ctx, reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	if safety.ID == "" {
		t.Fatal("no safety backup")
	}
	err = store.Restore(ctx, backup.ID, "", func(ctx context.Context, p RestorePayload) error {
		return RestoreIntoCleanDatabase(ctx, psql, admin, url, p.Dump, p.Manifest.RecordCounts)
	})
	if err != nil {
		t.Fatal(err)
	}
	names, err := psqlLines(ctx, psql, url, "SELECT name FROM core.synthetic_items ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "alpha,beta" {
		t.Fatalf("rows %v", names)
	}
	// Nothing to roll back is no error.
	if err := clear(ctx); err != nil {
		t.Fatal(err)
	}
}
