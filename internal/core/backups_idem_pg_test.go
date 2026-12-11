package core

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// A keyed request that may publish decides under the key's lock whether it does the
// work, and saves its intent only then: concurrent repeats of one key save one
// intent, and an answer that expires once the request holds the lock is decided
// once, so the request that publishes always has its intent committed first.
func TestBackupUploadKeyedIntentDecidedUnderTheLock(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	_, dsn, _, bot := backupBot(t, supSrv.URL)
	super, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close()
	ctx := context.Background()
	count := func(field string) int {
		t.Helper()
		var n int
		if err := super.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE entity = 'backup_upload' AND field = $1`, field).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	paired := func() bool {
		t.Helper()
		var orphans int
		if err := super.QueryRowContext(ctx, `SELECT count(*) FROM audit_log u WHERE u.entity = 'backup_upload' AND u.field = 'uploaded'
			AND NOT EXISTS (SELECT 1 FROM audit_log r WHERE r.entity = 'backup_upload' AND r.field = 'requested' AND r.entity_id = u.entity_id AND r.created_at <= u.created_at)`).Scan(&orphans); err != nil {
			t.Fatal(err)
		}
		return orphans == 0
	}
	const key = "keyed-intent-race"
	send := func() testkit.Resp {
		return bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000cc", []byte("mno"),
			"Content-Type", "application/octet-stream", "Content-Range", "bytes 0-2/3", "Idempotency-Key", key)
	}
	t.Cleanup(func() { uploadIdemLocked = nil })

	// Concurrent repeats: the first to hold the lock waits until the others
	// queue behind it, so they all decide after it commits.
	const repeats = 4
	var first atomic.Bool
	uploadIdemLocked = func(context.Context) {
		if !first.CompareAndSwap(false, true) {
			return
		}
		for range 500 {
			var waiting int
			if err := super.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiting); err != nil || waiting >= repeats-1 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	answers := make([]testkit.Resp, repeats)
	var wg sync.WaitGroup
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			answers[i] = send()
		}()
	}
	wg.Wait()
	token := ""
	for i, r := range answers {
		if r.Code != http.StatusCreated || r.JSON["complete"] != true {
			t.Fatalf("repeat %d: %d %s", i, r.Code, r.Body)
		}
		if got := str(t, r.JSON, "upload_token"); token == "" {
			token = got
		} else if got != token {
			t.Fatalf("repeat %d published a second upload: %s and %s", i, token, got)
		}
	}
	if count("requested") != 1 || count("uploaded") != 1 || !paired() {
		t.Fatalf("concurrent repeats: intents %d, outcomes %d, paired %v", count("requested"), count("uploaded"), paired())
	}

	// A plain repeat replays and saves nothing.
	uploadIdemLocked = nil
	if r := send(); r.Code != http.StatusCreated || str(t, r.JSON, "upload_token") != token || count("requested") != 1 {
		t.Fatalf("replay: %d %s, intents %d", r.Code, r.Body, count("requested"))
	}

	// The stored answer expires after the request starts and before its
	// locked check: the key is free, so the request publishes, and its
	// intent is committed first.
	uploadIdemLocked = func(context.Context) {
		if _, err := super.ExecContext(ctx, `UPDATE core_idempotency SET created_at = 1 WHERE idem_key = $1`, key); err != nil {
			t.Error(err)
		}
	}
	r := send()
	if r.Code != http.StatusCreated || r.JSON["complete"] != true || str(t, r.JSON, "upload_token") == token {
		t.Fatalf("after expiry: %d %s", r.Code, r.Body)
	}
	if count("requested") != 2 || count("uploaded") != 2 || !paired() {
		t.Fatalf("after expiry: intents %d, outcomes %d, paired %v", count("requested"), count("uploaded"), paired())
	}
}

// A whole upload with an Idempotency-Key is staged once in the uploads folder
// and published by renaming that file, so a restore upload never needs room for
// two archives. A keyed retry replays the answer and leaves no staged body.
func TestBackupUploadKeyedWholeKeepsOneCopy(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	app, _, _, bot := backupBot(t, supSrv.URL)
	var staged []string
	uploadStaged = func(path string) {
		staged = append(staged, path)
	}
	t.Cleanup(func() { uploadStaged = nil })
	var inode os.FileInfo
	uploadIdemLocked = func(context.Context) {
		if inode != nil || len(staged) == 0 {
			return
		}
		st, err := os.Stat(staged[len(staged)-1])
		if err != nil {
			t.Errorf("staged body: %v", err)
			return
		}
		inode = st
	}
	t.Cleanup(func() { uploadIdemLocked = nil })
	body := []byte("a whole archive sent in one request")
	send := func() testkit.Resp {
		return bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000dd", body,
			"Content-Type", "application/octet-stream", "Idempotency-Key", "whole-one-copy")
	}
	first := send()
	if first.Code != http.StatusCreated || first.JSON["complete"] != true {
		t.Fatalf("keyed whole upload: %d %s", first.Code, first.Body)
	}
	token := str(t, first.JSON, "upload_token")
	published, err := os.Stat(filepath.Join(app.backups.uploads, token+uploadedArchiveSuffix))
	if err != nil {
		t.Fatal(err)
	}
	if inode == nil || !os.SameFile(inode, published) {
		t.Fatal("the published archive is a second copy of the staged body, not the staged file itself")
	}
	if data, err := os.ReadFile(filepath.Join(app.backups.uploads, token+uploadedArchiveSuffix)); err != nil || !bytes.Equal(data, body) {
		t.Fatalf("published archive: %q, %v", data, err)
	}
	again := send()
	if again.Code != http.StatusCreated || str(t, again.JSON, "upload_token") != token {
		t.Fatalf("keyed retry: %d %s", again.Code, again.Body)
	}
	if left, _ := filepath.Glob(filepath.Join(app.backups.uploads, incomingPrefix+"*")); len(left) > 0 || len(staged) != 2 {
		t.Fatalf("staged bodies left %v after %d requests", left, len(staged))
	}
	archives, _ := filepath.Glob(filepath.Join(app.backups.uploads, "*.tgbk"))
	if len(archives) != 1 {
		t.Fatalf("uploads folder holds %v, want one archive", archives)
	}
}
