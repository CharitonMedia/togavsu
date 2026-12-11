package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
)

// The sweep of unfinished chunked uploads reads an upload's last-write time only
// while it holds the lock that chunks are written under: an idle upload is removed,
// a fresh one is kept, one whose chunk is being written is left alone, and once that
// chunk lands the next sweep sees its new time and keeps the upload.
func TestSweepIdleChunksReadsTimesUnderTheUploadLock(t *testing.T) {
	pool, err := db.OpenPostgres(testDSN(t), "core")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	b := &backups{app: &App{Pool: pool}, uploads: t.TempDir()}
	ctx := context.Background()
	now := time.Now()
	upload := func(age time.Duration) string {
		t.Helper()
		var raw [32]byte
		if _, err := rand.Read(raw[:]); err != nil {
			t.Fatal(err)
		}
		token := hex.EncodeToString(raw[:])
		for _, name := range []string{token + ".part", token + ".part.json"} {
			path := filepath.Join(b.uploads, name)
			if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
				t.Fatal(err)
			}
		}
		return token
	}
	present := func(token string) bool {
		_, err := os.Stat(filepath.Join(b.uploads, token+".part"))
		return err == nil
	}
	cutoff := now.Add(-24 * time.Hour)
	idle, fresh, busy := upload(25*time.Hour), upload(time.Hour), upload(25*time.Hour)
	err = audit.WithTx(ctx, pool, func(lockCtx context.Context) error {
		locked, err := b.tryUploadLock(lockCtx, busy)
		if err != nil || !locked {
			t.Fatalf("hold upload lock: %v, %v", locked, err)
		}
		b.sweepIdleChunks(ctx, cutoff)
		if present(idle) {
			t.Fatal("an idle upload was kept")
		}
		if _, err := os.Stat(filepath.Join(b.uploads, idle+".part.json")); !os.IsNotExist(err) {
			t.Fatalf("an idle upload's meta was kept: %v", err)
		}
		if !present(fresh) || !present(busy) {
			t.Fatalf("fresh kept %v, busy kept %v", present(fresh), present(busy))
		}
		return os.Chtimes(filepath.Join(b.uploads, busy+".part"), now, now)
	})
	if err != nil {
		t.Fatal(err)
	}
	b.sweepIdleChunks(ctx, cutoff)
	if !present(busy) || !present(fresh) {
		t.Fatalf("after its chunk landed, busy kept %v, fresh kept %v", present(busy), present(fresh))
	}
}

// A restart can leave bytes on disk that were never committed in the sidecar.
func TestBackupChunkReplacesUncommittedTail(t *testing.T) {
	part := filepath.Join(t.TempDir(), "archive.part")
	if err := os.WriteFile(part, []byte("abcunfinished"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeChunk(part, uploadChunk{Start: 3, End: 5}, strings.NewReader("def")); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(part); err != nil || string(data) != "abcdef" {
		t.Fatalf("resumed part: %q, %v", data, err)
	}
}

func TestSweepKeepsFreshPartFiles(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	cutoff := old.Add(time.Hour)
	for _, fresh := range []bool{false, true} {
		base := filepath.Join(dir, "upload")
		state, part := base+".part.json", base+".part"
		if err := saveChunkMeta(state, chunkMeta{Total: 6, Offset: 3}); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(state, old, old); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(part, []byte("abc"), 0o600); err != nil {
			t.Fatal(err)
		}
		if !fresh {
			if err := os.Chtimes(part, old, old); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := (&backups{}).sweepIdleUpload(context.Background(), state, cutoff); err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{state, part} {
			_, err := os.Stat(path)
			if fresh && err != nil || !fresh && !os.IsNotExist(err) {
				t.Fatalf("fresh=%v, stat %s: %v", fresh, filepath.Base(path), err)
			}
		}
	}
}

// A whole upload holds its part's file lock while the body arrives. If the
// bytes pause past the cutoff, the sweep leaves the part alone until the
// writer lets go, and then removes it.
func TestSweepLeavesALockedPartAlone(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * time.Hour)
	cutoff := old.Add(time.Hour)
	base := filepath.Join(dir, "upload")
	state, part := base+".part.json", base+".part"
	if err := saveChunkMeta(state, chunkMeta{Total: 6, Offset: 3}); err != nil {
		t.Fatal(err)
	}
	writer, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := syscall.Flock(int(writer.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteString("abc"); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{state, part} {
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatal(err)
		}
	}
	sweep := func() {
		t.Helper()
		if _, err := (&backups{}).sweepIdleUpload(context.Background(), state, cutoff); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	for _, path := range []string{state, part} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the sweep removed %s while its writer held it: %v", filepath.Base(path), err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	sweep()
	for _, path := range []string{state, part} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("the sweep kept %s after its writer let go: %v", filepath.Base(path), err)
		}
	}
}
