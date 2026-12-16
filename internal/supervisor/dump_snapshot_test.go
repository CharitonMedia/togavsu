package supervisor

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fakePsql(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "psql")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSnapshotDumpReportsAPsqlThatEndsWithoutASnapshot(t *testing.T) {
	bin := fakePsql(t, `echo 'connection refused' >&2; exit 2`)
	_, release, err := SnapshotDumpCommand(bin, "pg_dump", "postgres://db")(context.Background(), nil)
	if err == nil || release != nil {
		t.Fatalf("err = %v, release set = %v", err, release != nil)
	}
}

func TestSnapshotDumpStopsWaitingWhenTheBackupIsCancelled(t *testing.T) {
	bin := fakePsql(t, `exec sleep 60`)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, _, err := SnapshotDumpCommand(bin, "pg_dump", "postgres://db")(ctx, nil)
	if err == nil || time.Since(start) > 10*time.Second {
		t.Fatalf("err = %v after %s", err, time.Since(start))
	}
}

func TestSnapshotDumpEndsTheSessionOnRelease(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ended")
	bin := fakePsql(t, `echo `+snapshotReady+`; echo `+snapshotReady+`; echo 00000003-0000001B-1; cat >/dev/null; touch `+marker)
	_, release, err := SnapshotDumpCommand(bin, "pg_dump", "postgres://db")(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	release()
	release()
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("psql still running after release: %v", err)
	}
}
