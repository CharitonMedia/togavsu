//go:build integration

package supervisor

import (
	"context"
	"os"
	"strings"
	"testing"
)

// Unresolved transactions must survive a refused restore. Once the fixture's
// owning coordinator settles them, the same restore can safely proceed.
func TestRestorePreservesUnresolvedPrepared(t *testing.T) {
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
	const mod = "carry_test_prep_mod"
	modURL := carryRoleURL(t, url, mod, "carry-test-prep")
	runMod := func(sql string) {
		t.Helper()
		if err := psqlExec(ctx, psql, modURL, sql); err != nil {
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
		mig      = "togavsu-2pc.mig.n1.core.0001.mod_test"
		carry    = "togavsu-carry-job-1-w1-1"
		module   = "mod_billing-xa-7"
		late     = "mod_billing-xa-8"
		lookLike = "togavsu-carry"
	)
	cleanup := func() {
		for _, gid := range prepared() {
			switch gid {
			case mig, carry, module, late, lookLike:
				_ = psqlExec(ctx, psql, url, "ROLLBACK PREPARED "+carryLiteral(gid))
			}
		}
		_ = apply(ctx, strings.NewReader("DROP SCHEMA IF EXISTS core CASCADE;"))
		_ = psqlExec(ctx, psql, url, "DROP ROLE IF EXISTS "+mod)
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
	run(`CREATE ROLE ` + mod + ` LOGIN PASSWORD 'carry-test-prep';
GRANT USAGE ON SCHEMA core TO ` + mod + `;
GRANT INSERT ON core.synthetic_items TO ` + mod + `;`)
	clear := ClearPreparedCommand(psql, admin, url)

	run(`CREATE TABLE core.module_two_phase (nonce text, module_id text, kind text);
INSERT INTO core.module_two_phase VALUES ('n1', 'mod_test', 'mig');`)
	run(`BEGIN; INSERT INTO core.synthetic_items VALUES (3, 'decided'); PREPARE TRANSACTION '` + mig + `';`)
	if err := clear(ctx); err == nil || !strings.Contains(err.Error(), "committed module change") {
		t.Fatalf("restore didn't refuse unresolved committed work: %v", err)
	}
	if got := prepared(); len(got) != 1 || got[0] != mig {
		t.Fatalf("committed decision lost its prepared work: %v", got)
	}
	run(`COMMIT PREPARED '` + mig + `';`)
	run(`DELETE FROM core.synthetic_items WHERE id=3; DELETE FROM core.module_two_phase;`)

	// Known, unknown and look-alike names must all survive the guard.
	run(`BEGIN; INSERT INTO core.synthetic_items VALUES (3, 'migration'); PREPARE TRANSACTION '` + mig + `';`)
	run(`BEGIN; INSERT INTO core.synthetic_items VALUES (4, 'carry'); PREPARE TRANSACTION '` + carry + `';`)
	run(`BEGIN; INSERT INTO core.synthetic_items VALUES (5, 'look-alike'); PREPARE TRANSACTION '` + lookLike + `';`)
	runMod(`BEGIN; INSERT INTO core.synthetic_items VALUES (6, 'module'); PREPARE TRANSACTION '` + module + `';`)
	if got := len(prepared()); got != 4 {
		t.Fatalf("prepared %d, want 4", got)
	}
	if err := clear(ctx); err == nil {
		t.Fatal("restore guard accepted unresolved work")
	}
	if got := prepared(); len(got) != 4 {
		t.Fatalf("guard discarded prepared work: %v", got)
	}
	// Explicitly settle the synthetic transactions whose intended outcome the
	// fixture owns. The restore guard itself never rolls them back.
	for _, gid := range []string{mig, carry, lookLike, module} {
		run("ROLLBACK PREPARED " + carryLiteral(gid))
	}
	if err := clear(ctx); err != nil {
		t.Fatal(err)
	}
	safety, err := store.Create(ctx, reasonSafety)
	if err != nil {
		t.Fatal(err)
	}
	if safety.ID == "" {
		t.Fatal("no safety backup")
	}

	// A module prepares one more after the initial guard. The swap must refuse
	// and preserve it, including across recovery.
	runMod(`BEGIN; INSERT INTO core.synthetic_items VALUES (7, 'late'); PREPARE TRANSACTION '` + late + `';`)
	err = store.Restore(ctx, backup.ID, "", func(ctx context.Context, p RestorePayload) error {
		return RestoreIntoCleanDatabase(ctx, psql, admin, url, p.Dump, p.Manifest.RecordCounts)
	})
	if err == nil {
		t.Fatal("swap accepted unresolved prepared transaction")
	}
	if got := prepared(); len(got) != 1 || got[0] != late {
		t.Fatalf("swap discarded unresolved transaction: %v", got)
	}
	runMod("ROLLBACK PREPARED " + carryLiteral(late))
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
	left, err := psqlLines(ctx, psql, admin, "SELECT gid FROM pg_prepared_xacts")
	if err != nil {
		t.Fatal(err)
	}
	for _, gid := range left {
		if gid == late {
			t.Fatalf("%s outlived the swap", late)
		}
	}
	// Nothing to roll back is no error.
	if err := clear(ctx); err != nil {
		t.Fatal(err)
	}
}
