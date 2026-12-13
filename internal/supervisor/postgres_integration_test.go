//go:build integration

package supervisor

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestPostgresRestoreReplacesEvolvedSchema(t *testing.T) {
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
	reset := "DROP SCHEMA IF EXISTS core CASCADE; DROP SCHEMA IF EXISTS extra_mod CASCADE;"
	if err := apply(ctx, strings.NewReader(reset)); err != nil {
		t.Fatal(err)
	}
	seed := `
CREATE SCHEMA core;
CREATE TABLE core.synthetic_items (id integer PRIMARY KEY, name text);
INSERT INTO core.synthetic_items (id, name) VALUES (1, 'alpha'), (2, 'beta'), (3, 'gamma');
`
	if err := apply(ctx, strings.NewReader(seed)); err != nil {
		t.Fatal(err)
	}
	store := &Store{
		Dir:        t.TempDir(),
		Passphrase: "synthetic-passphrase",
		Dump:       DumpCommand(os.Getenv("TOGAVSU_PG_DUMP"), url),
	}
	meta, err := store.Create(ctx, reasonPreUpdate)
	if err != nil {
		t.Fatal(err)
	}
	evolved := `
INSERT INTO core.synthetic_items (id, name) VALUES (4, 'later');
CREATE TABLE core.extra (id integer);
CREATE SCHEMA extra_mod;
CREATE TABLE extra_mod.kept (id integer);
`
	if err := apply(ctx, strings.NewReader(evolved)); err != nil {
		t.Fatal(err)
	}
	err = store.Restore(ctx, meta.ID, "wrong-passphrase", func(context.Context, RestorePayload) error {
		t.Fatal("wrong passphrase reached apply")
		return nil
	})
	if err == nil {
		t.Fatal("wrong passphrase was accepted")
	}
	err = store.Restore(ctx, meta.ID, "", func(ctx context.Context, payload RestorePayload) error {
		if payload.Manifest.RecordCounts["core.synthetic_items"] != 3 {
			t.Fatalf("manifest counts %#v", payload.Manifest.RecordCounts)
		}
		return RestoreIntoCleanDatabase(ctx, psql, admin, url, payload.Dump, payload.Manifest.RecordCounts)
	})
	if err != nil {
		t.Fatal(err)
	}
	names, err := psqlLines(ctx, psql, url, "SELECT name FROM core.synthetic_items ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(names, ",") != "alpha,beta,gamma" {
		t.Fatalf("rows %v", names)
	}
	extra, err := psqlLines(ctx, psql, url, "SELECT count(*) FROM information_schema.tables WHERE table_schema = 'core' AND table_name = 'extra'")
	if err != nil {
		t.Fatal(err)
	}
	if len(extra) != 1 || extra[0] != "0" {
		t.Fatalf("core.extra survived: %v", extra)
	}
	mod, err := psqlLines(ctx, psql, url, "SELECT count(*) FROM information_schema.schemata WHERE schema_name = 'extra_mod'")
	if err != nil {
		t.Fatal(err)
	}
	if len(mod) != 1 || mod[0] != "0" {
		t.Fatalf("extra_mod survived: %v", mod)
	}
}

// A failed update puts the database back on a real Postgres. When the update's
// migration can be undone in place, the undo keeps the row written after the
// pre-update backup and never replays the backup. When it can't, the pre-update
// backup is restored and that later row is gone, as the admin's email says.
// The new core never starts, so the update's committed migration is undone in place
// (or, with no down section, the backup is restored). A new core that started may
// have saved data on the new schema, so then the migration stays for the admin.
func TestUpdateRollbackKeepsWriteAfterSnapshot(t *testing.T) {
	t.Run("undone in place", func(t *testing.T) { updateRollbackOnPostgres(t, true, false) })
	t.Run("backup restored", func(t *testing.T) { updateRollbackOnPostgres(t, false, false) })
	t.Run("new core started, changes kept", func(t *testing.T) { updateRollbackOnPostgres(t, true, true) })
}

func updateRollbackOnPostgres(t *testing.T, reversible, started bool) {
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
	if err := apply(ctx, strings.NewReader("DROP SCHEMA IF EXISTS core CASCADE; CREATE SCHEMA core; CREATE TABLE core.synthetic_items (id integer PRIMARY KEY, name text); INSERT INTO core.synthetic_items (id, name) VALUES (1, 'before');")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = ApplyCommand(psql, url)(context.Background(), strings.NewReader("DROP SCHEMA IF EXISTS core CASCADE;"))
	})
	store := &Store{
		Dir:        t.TempDir(),
		Passphrase: "synthetic-passphrase",
		Dump:       DumpCommand(os.Getenv("TOGAVSU_PG_DUMP"), url),
	}
	var order []string
	up := &Updater{
		Now:      func() time.Time { return time.Date(2026, 1, 2, 2, 30, 0, 0, time.UTC) },
		Window:   Window{Start: 2 * time.Hour, End: 4 * time.Hour, Location: time.UTC},
		Registry: staticRegistry{Release{Image: testReleaseImage, Version: "9.0.0"}},
		Verifier: allowVerifier{},
		Runtime:  &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "old", Name: "core", Labels: map[string]string{"togavsu.version": "1.0.0"}}}, health: errors.New("unhealthy"), neverStart: !started},
		Proxy:    &scriptProxy{order: &order, live: strPtr("core:8080")},
		Backup: func(ctx context.Context, reason string) (BackupMeta, error) {
			meta, err := store.Create(ctx, reason)
			if err != nil {
				return meta, err
			}
			// Staff keep saving while the update runs.
			return meta, apply(ctx, strings.NewReader("INSERT INTO core.synthetic_items (id, name) VALUES (2, 'after-snapshot');"))
		},
		Migrator: sqlMigrator{apply: apply, order: &order},
		Reverter: sqlReverter{apply: apply, reversible: reversible},
	}
	replayed := false
	up.Restore = func(ctx context.Context, id string) error {
		replayed = true
		return store.Restore(ctx, id, "", func(ctx context.Context, payload RestorePayload) error {
			return RestoreIntoCleanDatabase(ctx, psql, admin, url, payload.Dump, payload.Manifest.RecordCounts)
		})
	}
	got, err := up.Apply(ctx, true)
	if started && !errors.Is(err, ErrHealth) {
		t.Fatalf("got %v", err)
	}
	if !started && (err == nil || got.Reason != "start") {
		t.Fatalf("got %v (result %+v)", err, got)
	}
	cols, err := psqlLines(ctx, psql, url, "SELECT count(*) FROM information_schema.columns WHERE table_schema = 'core' AND table_name = 'synthetic_items' AND column_name = 'phone'")
	if err != nil {
		t.Fatal(err)
	}
	names, err := psqlLines(ctx, psql, url, "SELECT name FROM core.synthetic_items ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	if started {
		if len(cols) != 1 || cols[0] != "1" {
			t.Fatalf("the update's column was removed after the new core started: %v (result %+v)", cols, got)
		}
		if got.Rollback != "preserved_writes" || got.Restored || replayed {
			t.Fatalf("result %+v replayed %v", got, replayed)
		}
		if strings.Join(names, ",") != "before,after-snapshot" {
			t.Fatalf("rows %v", names)
		}
		return
	}
	if len(cols) != 1 || cols[0] != "0" {
		t.Fatalf("the update's column is still there: %v (result %+v)", cols, got)
	}
	if reversible {
		if got.Rollback != "migrations_reversed" || got.Restored || replayed {
			t.Fatalf("result %+v replayed %v", got, replayed)
		}
		if strings.Join(names, ",") != "before,after-snapshot" {
			t.Fatalf("rows %v", names)
		}
		return
	}
	if got.Rollback != "backup_restored" || !got.Restored || !replayed {
		t.Fatalf("result %+v replayed %v", got, replayed)
	}
	if strings.Join(names, ",") != "before" {
		t.Fatalf("rows %v", names)
	}
}

// sqlMigrator commits one real migration, as core migrate does, and reports it.
type sqlMigrator struct {
	apply func(context.Context, io.Reader) error
	order *[]string
}

func (m sqlMigrator) Apply(context.Context, string) (bool, error) { return true, nil }

func (m sqlMigrator) RunMigration(ctx context.Context, image, name string, _ migrationStep) (migrationStatus, error) {
	*m.order = append(*m.order, "migrate:"+image)
	err := m.apply(ctx, strings.NewReader("ALTER TABLE core.synthetic_items ADD COLUMN phone text;"))
	return migrationStatus{Known: true, Ran: err == nil, Applied: []int{3000}, Name: name}, err
}

// sqlReverter runs the migration's down section, or reports it has none.
type sqlReverter struct {
	apply      func(context.Context, io.Reader) error
	reversible bool
}

func (r sqlReverter) Revert(ctx context.Context, _, _ string, versions []int) error {
	if !r.reversible || len(versions) != 1 || versions[0] != 3000 {
		return ErrMigrationNotReversible
	}
	return r.apply(ctx, strings.NewReader("ALTER TABLE core.synthetic_items DROP COLUMN phone;"))
}

var errMigration = errString("migration failed")

type errString string

func (e errString) Error() string { return string(e) }

type migratorFunc func(context.Context, string) (bool, error)

func (f migratorFunc) Apply(ctx context.Context, image string) (bool, error) { return f(ctx, image) }
