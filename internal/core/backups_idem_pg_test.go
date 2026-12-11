package core

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

	// A retry that finds the stored answer replays it even if the answer
	// expires while the body streams: it was found live, and it never changes.
	expire := func(context.Context) {
		if _, err := super.ExecContext(ctx, `UPDATE core_idempotency SET created_at = 1 WHERE idem_key = $1`, key); err != nil {
			t.Error(err)
		}
	}
	uploadReplaying = expire
	t.Cleanup(func() { uploadReplaying = nil })
	if r := send(); r.Code != http.StatusCreated || str(t, r.JSON, "upload_token") != token || count("requested") != 1 {
		t.Fatalf("replay during expiry: %d %s, intents %d", r.Code, r.Body, count("requested"))
	}
	uploadReplaying = nil

	// The stored answer has expired before the request: the key is free, so
	// the request publishes under the key's lock, and its intent is
	// committed first.
	var locked bool
	uploadIdemLocked = func(context.Context) { locked = true }
	r := send()
	if r.Code != http.StatusCreated || r.JSON["complete"] != true || str(t, r.JSON, "upload_token") == token || !locked {
		t.Fatalf("after expiry: %d %s, locked %v", r.Code, r.Body, locked)
	}
	if count("requested") != 2 || count("uploaded") != 2 || !paired() {
		t.Fatalf("after expiry: intents %d, outcomes %d, paired %v", count("requested"), count("uploaded"), paired())
	}
}

// A whole upload with an Idempotency-Key is staged once in the uploads folder
// and published by renaming that file, so a restore upload never needs room for
// two archives. A keyed retry replays the answer and stages nothing.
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
	if left, _ := filepath.Glob(filepath.Join(app.backups.uploads, incomingPrefix+"*")); len(left) > 0 || len(staged) != 1 {
		t.Fatalf("staged bodies left %v, %d staged for two requests", left, len(staged))
	}
	archives, _ := filepath.Glob(filepath.Join(app.backups.uploads, "*.tgbk"))
	if len(archives) != 1 {
		t.Fatalf("uploads folder holds %v, want one archive", archives)
	}
}

// A keyed retry of a whole upload that already committed is checked as it
// streams and never written to disk, so a volume with room for one archive
// still gives the caller its original token. Different bytes under the same
// key are refused, and nothing is staged for them either.
func TestBackupUploadKeyedReplayStagesNothing(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	app, _, _, bot := backupBot(t, supSrv.URL)
	body := []byte("a whole archive whose first answer was lost")
	send := func(b []byte) testkit.Resp {
		return bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000ee", b,
			"Content-Type", "application/octet-stream", "Idempotency-Key", "whole-lost-reply")
	}
	first := send(body)
	if first.Code != http.StatusCreated || first.JSON["complete"] != true {
		t.Fatalf("keyed whole upload: %d %s", first.Code, first.Body)
	}
	token := str(t, first.JSON, "upload_token")

	var staged int
	uploadStaged = func(string) { staged++ }
	t.Cleanup(func() { uploadStaged = nil })
	var replayed int
	uploadReplaying = func(context.Context) {
		replayed++
		// Nothing new may appear in the uploads folder while the body streams.
		if left, _ := filepath.Glob(filepath.Join(app.backups.uploads, incomingPrefix+"*")); len(left) > 0 {
			t.Errorf("staged files during a replay: %v", left)
		}
	}
	t.Cleanup(func() { uploadReplaying = nil })
	before, _ := os.ReadDir(app.backups.uploads)

	again := send(body)
	if again.Code != http.StatusCreated || str(t, again.JSON, "upload_token") != token || again.JSON["complete"] != true {
		t.Fatalf("keyed retry: %d %s", again.Code, again.Body)
	}
	if staged != 0 || replayed != 1 {
		t.Fatalf("keyed retry staged %d bodies, replayed %d times", staged, replayed)
	}
	if after, _ := os.ReadDir(app.backups.uploads); len(after) != len(before) {
		t.Fatalf("uploads folder went from %d to %d entries", len(before), len(after))
	}

	other := send([]byte("different bytes under the same key"))
	if other.Code != http.StatusConflict || other.JSON["code"] != "idempotency_conflict" {
		t.Fatalf("key reused with other bytes: %d %s", other.Code, other.Body)
	}
	if staged != 0 || replayed != 2 {
		t.Fatalf("refused retry staged %d bodies, replayed %d times", staged, replayed)
	}
	if after, _ := os.ReadDir(app.backups.uploads); len(after) != len(before) {
		t.Fatalf("uploads folder went from %d to %d entries after a refusal", len(before), len(after))
	}
}

// A keyed first part or whole upload whose answer fails to commit made a token
// the caller never got. Its bytes are removed before the error is answered, so
// the uploads folder holds nothing extra and a retry with the same key has room
// for its own copy. The rows for its received part still commit. Bytes whose
// token a stored answer names are kept.
func TestBackupUploadKeyedRollbackRemovesItsBytes(t *testing.T) {
	sup := &fakeSupervisor{dests: map[string]map[string]any{}}
	supSrv := httptest.NewServer(sup.handler(t))
	defer supSrv.Close()
	app, dsn, _, bot := backupBot(t, supSrv.URL)
	super, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close()
	ctx := context.Background()
	uploads := app.backups.uploads
	if err := os.MkdirAll(uploads, 0o700); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := super.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// The answer's insert fails at commit, after the work has saved its bytes.
	// An answer marked stored-elsewhere stands in for one that did commit.
	exec(`CREATE FUNCTION test_fail_receipt() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN IF NEW.operation = 'createBackupUpload' AND NEW.request_hash <> 'stored-elsewhere' THEN
			RAISE EXCEPTION 'synthetic late failure'; END IF; RETURN NEW; END $$`)
	defer exec(`DROP FUNCTION test_fail_receipt()`)
	failing := func(send func() testkit.Resp) testkit.Resp {
		t.Helper()
		exec(`CREATE CONSTRAINT TRIGGER test_fail_receipt AFTER INSERT ON core_idempotency DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION test_fail_receipt()`)
		defer exec(`DROP TRIGGER test_fail_receipt ON core_idempotency`)
		return send()
	}
	listing := func() []string {
		t.Helper()
		entries, err := os.ReadDir(uploads)
		if err != nil {
			t.Fatal(err)
		}
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		return names
	}
	under := func(token string) []string {
		t.Helper()
		names, err := filepath.Glob(filepath.Join(uploads, token+"*"))
		if err != nil {
			t.Fatal(err)
		}
		return names
	}
	received := func(auditID string) int {
		t.Helper()
		var n int
		if err := super.QueryRowContext(ctx, `SELECT count(*) FROM audit_log WHERE entity = 'backup_upload' AND field = 'received' AND entity_id = $1`, auditID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	type stranded struct {
		token, auditID string
		files          []string
	}
	var got []stranded
	var storeAnswer func(token string)
	uploadRolledBack = func(token string) {
		meta, err := readChunkMeta(filepath.Join(uploads, token+".part.json"))
		if err != nil {
			t.Errorf("stranded upload's sidecar: %v", err)
		}
		got = append(got, stranded{token, meta.AuditID, under(token)})
		if storeAnswer != nil {
			storeAnswer(token)
		}
	}
	t.Cleanup(func() { uploadRolledBack = nil })
	// added is what the uploads folder holds now that it did not hold before.
	added := func(before []string) []string {
		t.Helper()
		was := map[string]bool{}
		for _, name := range before {
			was[name] = true
		}
		var out []string
		for _, name := range listing() {
			if !was[name] {
				out = append(out, name)
			}
		}
		return out
	}
	holds := func(files []string, suffix string) bool {
		for _, name := range files {
			if strings.HasSuffix(name, suffix) {
				return true
			}
		}
		return false
	}

	// A keyed first part of a ranged upload.
	firstPart := func() testkit.Resp {
		return bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000cc", []byte("abc"),
			"Content-Type", "application/octet-stream", "Content-Range", "bytes 0-2/6", "Idempotency-Key", "rollback-first-part")
	}
	before := listing()
	if r := failing(firstPart); r.Code < http.StatusInternalServerError {
		t.Fatalf("first part whose answer failed to commit: %d %s", r.Code, r.Body)
	}
	if len(got) != len("x") || !holds(got[0].files, ".part") {
		t.Fatalf("the failed first part saved no bytes under its token: %+v", got)
	}
	part := got[0]
	if left := under(part.token); len(left) > 0 {
		t.Fatalf("bytes left under the stranded token: %v", left)
	}
	if extra := added(before); len(extra) > 0 {
		t.Fatalf("uploads folder holds more after the failure: %v", extra)
	}
	if n := received(part.auditID); n != len("x") {
		t.Fatalf("the removed part has %d received rows", n)
	}
	retry := firstPart()
	if retry.Code != http.StatusCreated || retry.JSON["complete"] != false {
		t.Fatalf("first part retry: %d %s", retry.Code, retry.Body)
	}
	token := str(t, retry.JSON, "upload_token")
	if token == part.token {
		t.Fatal("the retry got the token the failed request never answered with")
	}
	if extra := added(before); len(extra) != len("xx") || !holds(extra, token+".part") || !holds(extra, token+".part.json") {
		t.Fatalf("uploads folder after the retry: %v", extra)
	}
	if parts, _ := filepath.Glob(filepath.Join(uploads, "*.part")); len(parts) != len("x") {
		t.Fatalf("parts on disk after the retry: %v", parts)
	}
	if data, err := os.ReadFile(filepath.Join(uploads, token+".part")); err != nil || string(data) != "abc" {
		t.Fatalf("retried part: %q, %v", data, err)
	}

	// A keyed whole upload. Its archive was published under the interim name
	// before the answer failed to commit.
	body := []byte("a whole archive whose answer failed to commit")
	whole := func(key string) func() testkit.Resp {
		return func() testkit.Resp {
			return bot.kit().Raw("POST", "/api/v1/backup-uploads?backup_id=20261101T000000Z-00000000000000dd", body,
				"Content-Type", "application/octet-stream", "Idempotency-Key", key)
		}
	}
	before = listing()
	if r := failing(whole("rollback-whole")); r.Code < http.StatusInternalServerError {
		t.Fatalf("whole upload whose answer failed to commit: %d %s", r.Code, r.Body)
	}
	if len(got) != len("xx") || !holds(got[1].files, publishingArchiveSuffix) {
		t.Fatalf("the failed whole upload published nothing under its token: %+v", got)
	}
	archive := got[1]
	if left := under(archive.token); len(left) > 0 {
		t.Fatalf("bytes left under the stranded token: %v", left)
	}
	if extra := added(before); len(extra) > 0 {
		t.Fatalf("uploads folder holds more after the failure: %v", extra)
	}
	if n := received(archive.auditID); n != len("x") {
		t.Fatalf("the removed archive has %d received rows", n)
	}
	again := whole("rollback-whole")()
	if again.Code != http.StatusCreated || again.JSON["complete"] != true {
		t.Fatalf("whole upload retry: %d %s", again.Code, again.Body)
	}
	token = str(t, again.JSON, "upload_token")
	for _, name := range added(before) {
		if !strings.HasPrefix(name, token) {
			t.Fatalf("uploads folder after the retry holds %s, not under the retry's token", name)
		}
	}
	archives, _ := filepath.Glob(filepath.Join(uploads, "*.tgbk"))
	if len(archives) != len("x") || archives[0] != filepath.Join(uploads, token+uploadedArchiveSuffix) {
		t.Fatalf("archives after the retry: %v", archives)
	}
	if data, err := os.ReadFile(archives[0]); err != nil || !bytes.Equal(data, body) {
		t.Fatalf("retried archive: %q, %v", data, err)
	}

	// An answer that names the token committed after all, as when only the
	// commit's reply was lost: the bytes stay.
	var actor string
	if err := super.QueryRowContext(ctx, `SELECT actor FROM core_idempotency WHERE idem_key = 'rollback-whole'`).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	storeAnswer = func(token string) {
		// The hook runs on the server's goroutine, so it reports with Error.
		if _, err := super.ExecContext(ctx, `INSERT INTO core_idempotency (actor, operation, idem_key, request_hash, status, response, created_at) VALUES ($1, 'createBackupUpload', 'rollback-stored', 'stored-elsewhere', 201, $2, $3)`,
			actor, `{"upload_token":"`+token+`"}`, time.Now().UnixMicro()); err != nil {
			t.Error(err)
		}
	}
	if r := failing(whole("rollback-stored")); r.Code < http.StatusInternalServerError {
		t.Fatalf("whole upload whose answer failed to commit: %d %s", r.Code, r.Body)
	}
	if len(got) != len("xxx") {
		t.Fatalf("stranded uploads: %+v", got)
	}
	if kept := under(got[2].token); !reflect.DeepEqual(kept, got[2].files) || !holds(kept, publishingArchiveSuffix) {
		t.Fatalf("bytes a stored answer names: had %v, kept %v", got[2].files, kept)
	}
}
