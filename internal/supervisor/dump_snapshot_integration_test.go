//go:build integration

package supervisor

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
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

	dump, release, err := SnapshotDumpCommand(psql, os.Getenv("TOGAVSU_PG_DUMP"), url)(ctx)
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
