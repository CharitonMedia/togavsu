//go:build integration

package supervisor

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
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
	psql := os.Getenv("TOGAVSU_PSQL")
	if psql == "" {
		psql = "psql"
	}
	apply := ApplyCommand(psql, url)
	setup := `DROP SCHEMA IF EXISTS snap_mod CASCADE;
CREATE SCHEMA snap_mod;
CREATE TABLE snap_mod.notes (id integer PRIMARY KEY, body text);
INSERT INTO snap_mod.notes VALUES (1, 'before the snapshot');`
	if err := apply(ctx, strings.NewReader(setup)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = apply(context.Background(), strings.NewReader("DROP SCHEMA IF EXISTS snap_mod CASCADE;")) })

	// The paused module: a session holding the table's exclusive lock.
	held := exec.Command(psql, "-X", "-q", "-v", "ON_ERROR_STOP=1", "--dbname", url)
	in, err := held.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	held.Stdout, held.Stderr = io.Discard, io.Discard
	if err := held.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close(); _ = held.Wait() }()
	if _, err := io.WriteString(in, "BEGIN;\nLOCK TABLE snap_mod.notes IN ACCESS EXCLUSIVE MODE;\n"); err != nil {
		t.Fatal(err)
	}
	for i := 0; ; i++ {
		got, err := psqlLines(ctx, psql, url, "SELECT count(*) FROM pg_locks l JOIN pg_class c ON c.oid = l.relation WHERE c.relname = 'notes' AND l.mode = 'AccessExclusiveLock' AND l.granted")
		if err == nil && len(got) == 1 && got[0] == "1" {
			break
		}
		if i > 100 {
			t.Fatalf("lock not taken: %v %v", got, err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	dump, release, err := SnapshotDumpCommand(psql, os.Getenv("TOGAVSU_PG_DUMP"), url)(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// The module runs again and finishes its work after the snapshot.
	if _, err := io.WriteString(in, "INSERT INTO snap_mod.notes VALUES (2, 'after the snapshot');\nCOMMIT;\n"); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	if err := held.Wait(); err != nil {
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

func TestBackupRestoreWaitsForModuleRelink(t *testing.T) {
	db, run := carryGuardDB(t, "backup_test_relink")
	carryNeedPrepared(t, db)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	admin, err := withDatabase(db.URL, "postgres")
	if err != nil {
		t.Fatal(err)
	}
	const relink = "togavsu-2pc.relink.abc123.module.matters.synthetic-module"
	const unknown = "synthetic-undecided"
	t.Cleanup(func() {
		for _, gid := range []string{relink, unknown} {
			_ = psqlExec(context.Background(), db.bin(), db.URL, "ROLLBACK PREPARED "+carryLiteral(gid))
		}
	})
	run(`CREATE SCHEMA core;
CREATE SCHEMA mod_synthetic;
CREATE TABLE core.matters (id text PRIMARY KEY, archived boolean NOT NULL DEFAULT false);
CREATE TABLE core.audit_log (id integer PRIMARY KEY, action text);
CREATE TABLE core.module_two_phase (nonce text PRIMARY KEY, module_id text, kind text);
CREATE TABLE mod_synthetic.items (id integer PRIMARY KEY, matter_id text REFERENCES core.matters);
CREATE TABLE mod_synthetic.other_work (id integer);
INSERT INTO core.matters VALUES ('source', false), ('survivor', false);
INSERT INTO mod_synthetic.items VALUES (1, 'source');`)
	run("BEGIN; UPDATE mod_synthetic.items SET matter_id = 'survivor'; PREPARE TRANSACTION " + carryLiteral(relink) + ";")
	run("BEGIN; INSERT INTO mod_synthetic.other_work VALUES (1); PREPARE TRANSACTION " + carryLiteral(unknown) + ";")
	// The merge's own transaction commits its archive, audit and decision together.
	run(fmt.Sprintf(`BEGIN;
SELECT pg_advisory_xact_lock_shared(%d);
UPDATE core.matters SET archived = true WHERE id = 'source';
INSERT INTO core.audit_log VALUES (1, 'matter.merged');
INSERT INTO core.module_two_phase VALUES ('abc123', 'synthetic-module', 'relink');
COMMIT;`, domain.ModuleSnapshotLock))

	store := &Store{
		Dir: t.TempDir(), Passphrase: "synthetic-passphrase",
		DumpSnapshot: SnapshotDumpCommand(db.bin(), os.Getenv("TOGAVSU_PG_DUMP"), db.URL),
	}
	ops := &Operations{Store: store, Gate: &Gate{}}
	type result struct {
		meta BackupMeta
		err  error
	}
	done := make(chan result, 1)
	go func() {
		meta, err := ops.CreateBackup(ctx, reasonManual)
		done <- result{meta, err}
	}()
	for {
		lock, err := psqlLines(ctx, db.bin(), db.URL, `SELECT EXISTS (
  SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND mode = 'ExclusiveLock' AND granted
  AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case early := <-done:
			t.Fatalf("backup returned before the relink settled: %+v", early)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		default:
		}
		if len(lock) == 1 && lock[0] == "t" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The core's finisher runs in this window. The unrelated prepared transaction
	// must survive the backup and its uncommitted row must stay out of the archive.
	run("COMMIT PREPARED " + carryLiteral(relink) + "; DELETE FROM core.module_two_phase;")
	var backup result
	select {
	case backup = <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if backup.err != nil {
		t.Fatal(backup.err)
	}
	if got := carryQuery(t, db, "SELECT gid FROM pg_prepared_xacts WHERE database = current_database()"); len(got) != 1 || got[0] != unknown {
		t.Fatalf("backup changed unrelated prepared work: %v", got)
	}
	run("ROLLBACK PREPARED " + carryLiteral(unknown) + "; UPDATE mod_synthetic.items SET matter_id = 'source';")
	err = store.Restore(ctx, backup.meta.ID, "", func(ctx context.Context, p RestorePayload) error {
		return RestoreIntoCleanDatabase(ctx, db.bin(), admin, db.URL, p.Dump, p.Manifest.RecordCounts)
	})
	if err != nil {
		t.Fatal(err)
	}
	got := carryQuery(t, db, `SELECT m.archived::text || ':' || a.action || ':' || i.matter_id || ':' ||
  (SELECT count(*) FROM mod_synthetic.other_work)::text
FROM core.matters m CROSS JOIN core.audit_log a CROSS JOIN mod_synthetic.items i WHERE m.id = 'source'`)
	if len(got) != 1 || got[0] != "true:matter.merged:survivor:0" {
		t.Fatalf("restored archive, audit, module link and unrelated rows: %v", got)
	}
}
