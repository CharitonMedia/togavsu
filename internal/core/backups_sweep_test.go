package core

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// The sweep of unfinished chunked uploads reads an upload's last-write time only
// while it holds the lock that chunks are written under: an idle upload is removed,
// a fresh one is kept, one whose chunk is being written is left alone, and once that
// chunk lands the next sweep sees its new time and keeps the upload.
func TestSweepIdleChunksReadsTimesUnderTheUploadLock(t *testing.T) {
	b := &backups{uploads: t.TempDir()}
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
	lock, _ := b.chunks.LoadOrStore(busy, &sync.Mutex{})
	lock.(*sync.Mutex).Lock()

	b.sweepIdleChunks(cutoff)
	if present(idle) {
		t.Fatal("an idle upload was kept")
	}
	if _, err := os.Stat(filepath.Join(b.uploads, idle+".part.json")); !os.IsNotExist(err) {
		t.Fatalf("an idle upload's meta was kept: %v", err)
	}
	if _, held := b.chunks.Load(idle); held {
		t.Fatal("a swept upload left a lock behind")
	}
	if !present(fresh) || !present(busy) {
		t.Fatalf("fresh kept %v, busy kept %v", present(fresh), present(busy))
	}

	// The chunk being written lands, then the writer lets go of the lock.
	if err := os.Chtimes(filepath.Join(b.uploads, busy+".part"), time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	lock.(*sync.Mutex).Unlock()
	b.sweepIdleChunks(cutoff)
	if !present(busy) || !present(fresh) {
		t.Fatalf("after its chunk landed, busy kept %v, fresh kept %v", present(busy), present(fresh))
	}
}
