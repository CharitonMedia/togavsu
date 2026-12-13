package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAPIAuthBackupAndRedaction(t *testing.T) {
	dir := t.TempDir()
	store := testStore(t)
	store.Dir = dir
	store.Book = &DestinationBook{Key: testInstallerKey(), Path: filepath.Join(dir, "destinations.json")}
	var logs bytes.Buffer
	log := slog.New(ScrubHandler{Next: slog.NewTextHandler(&logs, nil)})
	ops := &Operations{
		Store:      store,
		Gate:       &Gate{},
		Ledger:     OpenLedger(filepath.Join(dir, "ledger.jsonl")),
		Passphrase: func() (string, error) { return "synthetic-passphrase", nil },
		ApplyDump: func(_ context.Context, r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		},
		Runtime: &scriptRuntime{order: &[]string{}, cores: []ContainerInfo{{ID: "core", Name: "core", Image: "togavsu-core:1"}}},
	}
	srv := httptest.NewServer(NewMux("local-token", ops, log))
	defer srv.Close()

	res, err := http.Get(srv.URL + "/health")
	if err != nil || res.StatusCode != 200 {
		t.Fatalf("health %v %v", res, err)
	}
	res.Body.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/backups", strings.NewReader(`{"reason":"manual"}`))
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status %d", res.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/v1/backups", strings.NewReader(`{"reason":"manual"}`))
	req.Header.Set("Authorization", "Bearer wrong-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token %d", res.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/v1/backups", strings.NewReader(`{"reason":"manual"}`))
	req.Header.Set("Authorization", "Bearer local-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("create %d %s", res.StatusCode, body)
	}
	var meta BackupMeta
	if err := json.NewDecoder(res.Body).Decode(&meta); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "local-token") || strings.Contains(logs.String(), "synthetic-passphrase") {
		t.Fatalf("log leaked secrets: %s", logs.String())
	}

	req, _ = http.NewRequest(http.MethodGet, srv.URL+"/v1/backups/"+meta.ID+"/archive", nil)
	req.Header.Set("Authorization", "Bearer local-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("download %d %s", res.StatusCode, res.Header.Get("Content-Type"))
	}
	whole, err := io.ReadAll(res.Body)
	if err != nil || res.ContentLength != int64(len(whole)) || res.ContentLength != meta.Bytes {
		t.Fatalf("whole download length %d, received %d, %v", res.ContentLength, len(whole), err)
	}
	// A Range header reads one part of the archive; the parts join to the whole.
	ranged := func(rg string) (int, string, []byte) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/backups/"+meta.ID+"/archive", nil)
		req.Header.Set("Authorization", "Bearer local-token")
		req.Header.Set("Range", rg)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, res.Header.Get("Content-Range"), body
	}
	mid := len(whole) / 2
	code, cr, head := ranged(fmt.Sprintf("bytes=0-%d", mid-1))
	if code != http.StatusPartialContent || cr != fmt.Sprintf("bytes 0-%d/%d", mid-1, len(whole)) {
		t.Fatalf("first range %d %q", code, cr)
	}
	code, cr, tail := ranged(fmt.Sprintf("bytes=%d-", mid))
	if code != http.StatusPartialContent || cr != fmt.Sprintf("bytes %d-%d/%d", mid, len(whole)-1, len(whole)) || !bytes.Equal(append(head, tail...), whole) {
		t.Fatalf("second range %d %q, parts join to %d of %d bytes", code, cr, len(head)+len(tail), len(whole))
	}
	if code, cr, _ := ranged(fmt.Sprintf("bytes=%d-", len(whole))); code != http.StatusRequestedRangeNotSatisfiable || cr != fmt.Sprintf("bytes */%d", len(whole)) {
		t.Fatalf("range past the end %d %q", code, cr)
	}
	for _, bad := range []string{"bytes=0-1,4-5", "bytes=-5", "bytes=9-2", "items=0-1"} {
		if code, _, _ := ranged(bad); code != http.StatusBadRequest {
			t.Fatalf("Range %q answered %d", bad, code)
		}
	}

	spec := `{"id":"share","kind":"s3","endpoint":"http://127.0.0.1:9","region":"us-east-1","bucket":"b","access_key":"AKIA","secret_key":"super-secret-value"}`
	req, _ = http.NewRequest(http.MethodPost, srv.URL+"/v1/backup-destinations", strings.NewReader(spec))
	req.Header.Set("Authorization", "Bearer local-token")
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusCreated || strings.Contains(string(body), "super-secret-value") {
		t.Fatalf("destination response %d %s", res.StatusCode, body)
	}
	stored, err := os.ReadFile(store.Book.Path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(stored, []byte("super-secret-value")) || !bytes.Contains(stored, []byte(destSealPrefix)) {
		t.Fatalf("destination file kept the credential: %s", stored)
	}
}

func TestRestoreFailureRollsBackToSafety(t *testing.T) {
	store := testStore(t)
	calls := 0
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(context.Context, io.Reader) error {
			calls++
			return io.ErrClosedPipe
		},
		Runtime: &scriptRuntime{order: &[]string{}, cores: []ContainerInfo{{ID: "old", Name: "core", Image: "img"}}},
		Outbox:  OpenOutbox(filepath.Join(store.Dir, "outbox.jsonl")),
		Ledger:  OpenLedger(filepath.Join(store.Dir, "ledger.jsonl")),
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if err == nil || rec.Status != "failed" {
		t.Fatalf("restore %+v %v", rec, err)
	}
	if calls != 1 {
		t.Fatalf("apply calls %d", calls)
	}
	notes, err := ops.Outbox.List()
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes %+v %v", notes, err)
	}
}

func TestRestoreRestartsStoppedContainer(t *testing.T) {
	store := testStore(t)
	var order []string
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(_ context.Context, r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1", Name: "togavsu-core-abc", Image: "img"}}},
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("%+v %v", rec, err)
	}
	if !containsStep(order, "restart:core-1") || !containsStep(order, "health") {
		t.Fatalf("order %v", order)
	}
	for _, step := range order {
		if strings.HasPrefix(step, "start:") {
			t.Fatalf("created a replacement instead of restarting: %v", order)
		}
	}
}

func TestSafetyRestoreFailureDoesNotResume(t *testing.T) {
	store := testStore(t)
	var order []string
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(context.Context, io.Reader) error {
			return io.ErrClosedPipe
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}},
		Outbox:  OpenOutbox(filepath.Join(store.Dir, "outbox.jsonl")),
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if err == nil || rec.Status == "completed" {
		t.Fatalf("%+v %v", rec, err)
	}
	if strings.Contains(err.Error(), "safety restore failed") {
		t.Fatalf("replayed recovery over unchanged data: %v", err)
	}
	if !containsStep(order, "restart:core-1") {
		t.Fatalf("writers were not restarted: %v", order)
	}
	notes, err := ops.Outbox.List()
	if err != nil || len(notes) != 1 {
		t.Fatalf("notes %+v %v", notes, err)
	}
	if strings.Contains(notes[0].Body, "was applied") {
		t.Fatalf("notice claimed recovery: %s", notes[0].Body)
	}
}

func TestRestoreRestartErrorIsNotSuccess(t *testing.T) {
	store := testStore(t)
	var order []string
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(_ context.Context, r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}, failStart: "core-1"},
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if err == nil || rec.Status == "completed" {
		t.Fatalf("%+v %v", rec, err)
	}
}

func TestRejectedRestoreLeavesWritersAndData(t *testing.T) {
	store := testStore(t)
	var order []string
	var marker int
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(context.Context, io.Reader) error {
			marker = 2
			return nil
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}},
	}
	marker = 1
	_, err := ops.Restore(context.Background(), "missing-backup")
	if err == nil {
		t.Fatal("accepted a missing archive")
	}
	if marker != 1 {
		t.Fatalf("data changed to %d", marker)
	}
	if len(order) != 0 {
		t.Fatalf("writers were touched: %v", order)
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	store.Passphrase = "wrong-passphrase"
	_, err = ops.Restore(context.Background(), meta.ID)
	if !errors.Is(err, ErrDecrypt) {
		t.Fatalf("got %v", err)
	}
	if marker != 1 || len(order) != 0 {
		t.Fatalf("marker %d order %v", marker, order)
	}
}

func TestFileBearingArchiveDoesNotReplaceTheDatabase(t *testing.T) {
	store := testStore(t)
	body := []byte("synthetic-file-bytes")
	sum, err := sha256Hex(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	store.Files = func(context.Context) ([]FileBlob, error) {
		return []FileBlob{{
			Name:   "matter/note.txt",
			SHA256: sum,
			Open:   func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil },
		}}, nil
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	var marker int
	var order []string
	marker = 1
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyRestore: func(ctx context.Context, payload RestorePayload) error {
			marker = 2
			return ApplyProductRestore(ctx, "psql", "postgres://togavsu@127.0.0.1/postgres", "postgres://togavsu@127.0.0.1/togavsu", nil, payload)
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}},
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if !errors.Is(err, ErrFileRestoreUnsupported) || rec.Status == "completed" {
		t.Fatalf("%+v %v", rec, err)
	}
	if marker != 1 || len(order) != 0 {
		t.Fatalf("marker %d order %v", marker, order)
	}
	err = store.Restore(context.Background(), meta.ID, "", func(_ context.Context, payload RestorePayload) error {
		if len(payload.Files) != 1 || payload.Files[0].SHA256 != sum {
			t.Fatalf("payload files %+v", payload.Files)
		}
		got, err := os.ReadFile(payload.Files[0].Path)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, body) {
			t.Fatalf("bytes %q", got)
		}
		return ApplyProductRestore(context.Background(), "/bin/false", "postgres://example/postgres", "postgres://example/togavsu", nil, payload)
	})
	if !errors.Is(err, ErrFileRestoreUnsupported) {
		t.Fatalf("shipped restore %v", err)
	}
}

func TestRestoreIgnoresCallerCancelDuringApply(t *testing.T) {
	store := testStore(t)
	caller, cancel := context.WithCancel(context.Background())
	var order []string
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(ctx context.Context, r io.Reader) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			_, err := io.Copy(io.Discard, r)
			return err
		},
		Runtime: &scriptRuntime{
			order:    &order,
			cores:    []ContainerInfo{{ID: "core-1"}},
			stopHook: cancel,
		},
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(caller, meta.ID)
	if err != nil || rec.Status != "completed" {
		t.Fatalf("%+v %v caller %v", rec, err, caller.Err())
	}
}

func TestAcceptedRestoreIsPollableAfterDisconnect(t *testing.T) {
	store := testStore(t)
	started := make(chan struct{})
	release := make(chan struct{})
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(ctx context.Context, r io.Reader) error {
			close(started)
			<-release
			if ctx.Err() != nil {
				return ctx.Err()
			}
			_, err := io.Copy(io.Discard, r)
			return err
		},
		Runtime: &scriptRuntime{order: &[]string{}, cores: []ContainerInfo{{ID: "core-1"}}},
		Ledger:  OpenLedger(filepath.Join(store.Dir, "ledger.jsonl")),
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewMux("local-token", ops, nil))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/restores", strings.NewReader(`{"backup_id":"`+meta.ID+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer local-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d %s", res.StatusCode, body)
	}
	var accepted RestoreRecord
	if err := json.Unmarshal(body, &accepted); err != nil {
		t.Fatal(err)
	}
	waitApplyStarted(t, started, srv.URL, accepted.ID)
	cancel()
	close(release)
	for {
		req, _ = http.NewRequest(http.MethodGet, srv.URL+"/v1/restores/"+accepted.ID, nil)
		req.Header.Set("Authorization", "Bearer local-token")
		res, err = http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ = io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("restore %s after disconnect: status %d %s", accepted.ID, res.StatusCode, body)
		}
		var polled RestoreRecord
		if err := json.Unmarshal(body, &polled); err != nil {
			t.Fatal(err)
		}
		switch polled.Status {
		case "completed":
		case "accepted", "running":
			time.Sleep(20 * time.Millisecond)
			continue
		default:
			t.Fatalf("restore did not complete after disconnect: %+v", polled)
		}
		break
	}
}

func TestRestoreTimeoutStillRestartsCores(t *testing.T) {
	store := testStore(t)
	var order []string
	ops := &Operations{
		Store:          store,
		Gate:           &Gate{},
		Now:            store.Now,
		RestoreTimeout: 30 * time.Millisecond,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(ctx context.Context, _ io.Reader) error {
			<-ctx.Done()
			return ctx.Err()
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}},
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if err == nil || rec.Status == "completed" {
		t.Fatalf("%+v %v", rec, err)
	}
	if strings.Contains(err.Error(), "restart failed") || !containsStep(order, "restart:core-1") {
		t.Fatalf("restart used the expired restore context: %v %v", err, order)
	}
}

func TestCommittedRestoreReportsCleanupFailure(t *testing.T) {
	store := testStore(t)
	var order []string
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyRestore: func(context.Context, RestorePayload) error {
			return fmt.Errorf("%w: drop database: busy", ErrRestoreCleanup)
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}},
		Outbox:  OpenOutbox(filepath.Join(store.Dir, "outbox.jsonl")),
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if !errors.Is(err, ErrRestoreCleanup) || rec.Status != "completed" || rec.Error != "cleanup_pending" {
		t.Fatalf("%+v %v", rec, err)
	}
	if !containsStep(order, "restart:core-1") {
		t.Fatalf("writers left stopped: %v", order)
	}
	notes, err := ops.Outbox.List()
	if err != nil || len(notes) != 1 || strings.Contains(notes[0].Body, "left in place") {
		t.Fatalf("notes %+v %v", notes, err)
	}
}

func TestOverlappingRestoresDoNotReplaceTheJob(t *testing.T) {
	store := testStore(t)
	started := make(chan struct{})
	releaseApply := make(chan struct{})
	var once sync.Once
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(ctx context.Context, r io.Reader) error {
			once.Do(func() {
				close(started)
				<-releaseApply
			})
			if ctx.Err() != nil {
				return ctx.Err()
			}
			_, err := io.Copy(io.Discard, r)
			return err
		},
		Runtime: &scriptRuntime{order: &[]string{}, cores: []ContainerInfo{{ID: "core-1"}}},
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewMux("local-token", ops, nil))
	defer srv.Close()
	res, body := authJSON(t, srv.URL, http.MethodPost, "/v1/restores", `{"backup_id":"`+meta.ID+`"}`)
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("status %d %s", res.StatusCode, body)
	}
	var accepted RestoreRecord
	if err := json.Unmarshal(body, &accepted); err != nil {
		t.Fatal(err)
	}
	if accepted.ID == meta.ID+"-restore" || accepted.Status != "accepted" {
		t.Fatalf("%+v", accepted)
	}
	waitApplyStarted(t, started, srv.URL, accepted.ID)
	for _, id := range []string{meta.ID, other.ID} {
		busy, busyBody := authJSON(t, srv.URL, http.MethodPost, "/v1/restores", `{"backup_id":"`+id+`"}`)
		if busy.StatusCode != http.StatusConflict || !strings.Contains(string(busyBody), "operation_in_progress") {
			t.Fatalf("backup %s status %d %s", id, busy.StatusCode, busyBody)
		}
		if strings.Contains(string(busyBody), `"status":"failed"`) || strings.Contains(string(busyBody), accepted.ID) {
			t.Fatalf("busy response rewrote the job: %s", busyBody)
		}
	}
	if _, ok := ops.Job(meta.ID + "-restore"); ok {
		t.Fatal("legacy restore id was published")
	}
	polled, ok := ops.Job(accepted.ID)
	if !ok || polled.Status == "failed" || polled.Error != "" || polled.BackupID != meta.ID || polled.ID != accepted.ID {
		t.Fatalf("in-flight job changed: %+v %v", polled, ok)
	}
	got, gotBody := authJSON(t, srv.URL, http.MethodGet, "/v1/restores/"+accepted.ID, "")
	if got.StatusCode != http.StatusOK {
		t.Fatalf("poll %d %s", got.StatusCode, gotBody)
	}
	var visible RestoreRecord
	if err := json.Unmarshal(gotBody, &visible); err != nil {
		t.Fatal(err)
	}
	if visible.ID != accepted.ID || visible.Status == "failed" || visible.BackupID != meta.ID {
		t.Fatalf("poll replaced the job: %+v", visible)
	}
	close(releaseApply)
	waitRestoreStatus(t, srv.URL, accepted.ID, "completed")
	again, againBody := authJSON(t, srv.URL, http.MethodPost, "/v1/restores", `{"backup_id":"`+other.ID+`"}`)
	if again.StatusCode != http.StatusAccepted {
		t.Fatalf("later restore %d %s", again.StatusCode, againBody)
	}
	var second RestoreRecord
	if err := json.Unmarshal(againBody, &second); err != nil {
		t.Fatal(err)
	}
	if second.ID == accepted.ID || second.ID == other.ID+"-restore" {
		t.Fatalf("operation id was reused: %+v", second)
	}
	waitRestoreStatus(t, srv.URL, second.ID, "completed")
	first, _ := ops.Job(accepted.ID)
	if first.Status != "completed" || first.BackupID != meta.ID {
		t.Fatalf("first job after overlap: %+v", first)
	}
}

func TestDestinationHandlersSerializeMutations(t *testing.T) {
	store := testStore(t)
	dir := t.TempDir()
	store.Book = &DestinationBook{Key: testInstallerKey(), Path: filepath.Join(dir, "destinations.json")}
	ops := &Operations{Store: store, Gate: &Gate{}, Passphrase: func() (string, error) { return store.Passphrase, nil }}
	srv := httptest.NewServer(NewMux("local-token", ops, nil))
	defer srv.Close()
	for i := 0; i < 8; i++ {
		res, body := authJSON(t, srv.URL, http.MethodPost, "/v1/backup-destinations", fmt.Sprintf(`{"id":"d%d","kind":"path","path":"/tmp/dest%d","retention_days":%d}`, i, i, 11+i))
		if res.StatusCode != http.StatusCreated {
			t.Fatalf("create d%d: %d %s", i, res.StatusCode, body)
		}
	}
	call := func(method, path, payload string) (int, []byte, error) {
		var body io.Reader
		if payload != "" {
			body = strings.NewReader(payload)
		}
		req, err := http.NewRequest(method, srv.URL+path, body)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer local-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		return res.StatusCode, raw, nil
	}
	var wg sync.WaitGroup
	errc := make(chan error, 32)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				status, body, err := call(http.MethodDelete, fmt.Sprintf("/v1/backup-destinations/d%d", i), "")
				if err != nil || status != http.StatusNoContent {
					errc <- fmt.Errorf("delete d%d: %d %s %v", i, status, body, err)
				}
				return
			}
			status, body, err := call(http.MethodPost, "/v1/backup-destinations", fmt.Sprintf(`{"id":"d%d","kind":"path","path":"/tmp/upd%d","retention_days":%d}`, i, i, 100+i))
			if err != nil || status != http.StatusCreated {
				errc <- fmt.Errorf("update d%d: %d %s %v", i, status, body, err)
			}
		}(i)
	}
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			status, body, err := call(http.MethodPost, "/v1/backup-destinations", fmt.Sprintf(`{"id":"same","kind":"path","path":"/tmp/same%d","retention_days":%d}`, i, 200+i))
			if err != nil || status != http.StatusCreated {
				errc <- fmt.Errorf("same %d: %d %s %v", i, status, body, err)
			}
		}(i)
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Error(err)
	}
	specs, err := store.Book.Specs()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]DestinationSpec{}
	for _, spec := range specs {
		if _, dup := byID[spec.ID]; dup {
			t.Fatalf("duplicate %s", spec.ID)
		}
		byID[spec.ID] = spec
	}
	for i := 0; i < 8; i++ {
		spec, ok := byID[fmt.Sprintf("d%d", i)]
		if i%2 == 0 {
			if ok {
				t.Fatalf("deleted d%d survived: %+v", i, spec)
			}
			continue
		}
		if !ok || spec.Path != fmt.Sprintf("/tmp/upd%d", i) || spec.RetentionDays != 100+i {
			t.Fatalf("d%d = %+v", i, spec)
		}
	}
	same, ok := byID["same"]
	if !ok {
		t.Fatal("same destination missing")
	}
	index := same.RetentionDays - 200
	if index < 0 || index >= 12 || same.Path != fmt.Sprintf("/tmp/same%d", index) {
		t.Fatalf("same destination mixed fields: %+v", same)
	}
	partials, err := filepath.Glob(filepath.Join(dir, ".partial-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(partials) != 0 {
		t.Fatalf("partial files left behind: %v", partials)
	}
}

func TestUnobservedSwapDoesNotClaimDataLeftInPlace(t *testing.T) {
	store := testStore(t)
	var order []string
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyRestore: func(context.Context, RestorePayload) error {
			return errSwapUnobserved
		},
		Runtime: &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "core-1"}}},
		Outbox:  OpenOutbox(filepath.Join(store.Dir, "outbox.jsonl")),
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := ops.Restore(context.Background(), meta.ID)
	if !errors.Is(err, errSwapUnobserved) || rec.Status == "completed" || rec.Status == "failed" {
		t.Fatalf("%+v %v", rec, err)
	}
	if containsStep(order, "restart:core-1") {
		t.Fatalf("restarted writers without a live catalog: %v", order)
	}
	if rec.Recovery != "catalog_unobserved" {
		t.Fatalf("recovery %+v", rec)
	}
	notes, err := ops.Outbox.List()
	if err != nil || len(notes) != 1 || strings.Contains(notes[0].Body, "left in place") || !strings.Contains(notes[0].Body, "not restarted") {
		t.Fatalf("notes %+v %v", notes, err)
	}
}

func authJSON(t *testing.T, base, method, path, payload string) (*http.Response, []byte) {
	t.Helper()
	var body io.Reader
	if payload != "" {
		body = strings.NewReader(payload)
	}
	req, err := http.NewRequest(method, base+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer local-token")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	return res, raw
}

func waitRestoreStatus(t *testing.T, base, id, status string) {
	t.Helper()
	// A loaded CI runner can take several seconds to finish a restore.
	for {
		res, body := authJSON(t, base, http.MethodGet, "/v1/restores/"+id, "")
		if res.StatusCode != http.StatusOK {
			t.Fatalf("poll %d %s", res.StatusCode, body)
		}
		var polled RestoreRecord
		if err := json.Unmarshal(body, &polled); err != nil {
			t.Fatal(err)
		}
		if polled.Status == status {
			return
		}
		if polled.Status == "failed" {
			t.Fatalf("restore failed: %+v", polled)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBusyRejectsSecondBackup(t *testing.T) {
	store := testStore(t)
	ops := &Operations{Store: store, Gate: &Gate{}, Passphrase: func() (string, error) { return store.Passphrase, nil }}
	release, ok := ops.Gate.Try()
	if !ok {
		t.Fatal("gate")
	}
	defer release()
	_, err := ops.CreateBackup(context.Background(), reasonManual)
	code, _ := PublicCode(err)
	if err == nil || code != "operation_in_progress" {
		t.Fatalf("got %v", err)
	}
}

// A restore must not report a terminal status while it still holds the gate,
// or a client that sees "completed" gets operation_in_progress on its next
// operation. The release hook holds the window open, so the check is
// deterministic.
func TestTerminalRestoreIsPublishedAfterGateRelease(t *testing.T) {
	for _, tc := range []struct {
		name  string
		apply func(context.Context, io.Reader) error
		want  string
	}{
		{"completed", func(_ context.Context, r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		}, "completed"},
		{"failed", func(context.Context, io.Reader) error {
			return errors.New("apply failed")
		}, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := testStore(t)
			ops := &Operations{
				Store: store,
				Gate:  &Gate{},
				Now:   store.Now,
				Passphrase: func() (string, error) {
					return store.Passphrase, nil
				},
				ApplyDump: tc.apply,
				Runtime:   &scriptRuntime{order: &[]string{}, cores: []ContainerInfo{{ID: "core-1"}}},
			}
			meta, err := store.Create(context.Background(), reasonManual)
			if err != nil {
				t.Fatal(err)
			}
			rec, release, err := ops.admitRestore(context.Background(), meta.ID)
			if err != nil {
				t.Fatal(err)
			}
			releasing := make(chan struct{})
			proceed := make(chan struct{})
			finished := make(chan RestoreRecord, 1)
			go func() {
				done, _ := ops.runRestore(rec, func() {
					close(releasing)
					<-proceed
					release()
				})
				finished <- done
			}()
			select {
			case <-releasing:
			case got := <-finished:
				t.Fatalf("returned before the blocked step started: %+v", got)
			}
			if _, ok := ops.Gate.Try(); ok {
				t.Fatal("gate free before release")
			}
			polled, ok, err := ops.LookupRestore(rec.ID)
			if err != nil || !ok {
				t.Fatalf("lookup %v %v", ok, err)
			}
			if terminalRestore(polled.Status) {
				t.Fatalf("terminal status %q visible while the gate is held", polled.Status)
			}
			close(proceed)
			done := <-finished
			if done.Status != tc.want {
				t.Fatalf("returned %+v", done)
			}
			polled, ok, err = ops.LookupRestore(rec.ID)
			if err != nil || !ok || polled.Status != tc.want {
				t.Fatalf("after release %+v %v %v", polled, ok, err)
			}
			free, ok := ops.Gate.Try()
			if !ok {
				t.Fatal("gate still held after a terminal status was published")
			}
			free()
		})
	}
}

// A restore admitted the moment an earlier restore frees the gate must not
// drop the earlier restore's terminal record, and Wait must not return
// before that record is published.
func TestRestoreAdmittedAtReleaseKeepsEarlierRecord(t *testing.T) {
	store := testStore(t)
	ops := &Operations{
		Store: store,
		Gate:  &Gate{},
		Now:   store.Now,
		Passphrase: func() (string, error) {
			return store.Passphrase, nil
		},
		ApplyDump: func(_ context.Context, r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		},
		Runtime: &scriptRuntime{order: &[]string{}, cores: []ContainerInfo{{ID: "core-1"}}},
	}
	first, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	recA, release, err := ops.admitRestore(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	var recB RestoreRecord
	doneA, _ := ops.runRestore(recA, func() {
		release()
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if err := ops.Wait(ctx); err == nil {
			t.Error("Wait returned before the first restore was published")
		}
		var err error
		recB, err = ops.Restore(context.Background(), second.ID)
		if err != nil {
			t.Errorf("second restore: %v", err)
		}
	})
	if doneA.Status != "completed" || recB.Status != "completed" {
		t.Fatalf("returned %+v and %+v", doneA, recB)
	}
	for _, id := range []string{recA.ID, recB.ID} {
		polled, ok, err := ops.LookupRestore(id)
		if err != nil || !ok || polled.Status != "completed" {
			t.Fatalf("restore %s reports %+v %v %v", id, polled, ok, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := ops.Wait(ctx); err != nil {
		t.Fatalf("Wait after both restores: %v", err)
	}
}

// A repeat of a restore request, under the Togavsu-Request-Id the first sent, gets
// that restore back and starts nothing: while it runs, after it ends, and from a
// supervisor that restarted and knows it only from the ledger. A failed admission
// carries no request id, so a retry of it runs.
func TestRestoreRequestIDStartsOneRestore(t *testing.T) {
	store := testStore(t)
	started := make(chan struct{}, 4)
	releaseApply := make(chan struct{})
	var applies atomic.Int32
	dir := t.TempDir()
	journal := OpenJournal(filepath.Join(dir, "restore-journal.jsonl"))
	ledger := OpenLedger(filepath.Join(dir, "ledger.jsonl"))
	newOps := func() *Operations {
		return &Operations{
			Store:      store,
			Gate:       &Gate{},
			Now:        store.Now,
			Journal:    journal,
			Ledger:     ledger,
			Passphrase: func() (string, error) { return store.Passphrase, nil },
			ApplyDump: func(ctx context.Context, r io.Reader) error {
				applies.Add(1)
				started <- struct{}{}
				<-releaseApply
				_, err := io.Copy(io.Discard, r)
				return err
			},
			Runtime: &scriptRuntime{order: &[]string{}, cores: []ContainerInfo{{ID: "core-1"}}},
		}
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewMux("local-token", newOps(), nil))
	post := func(base, request string) (int, RestoreRecord, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, base+"/v1/restores", strings.NewReader(`{"backup_id":"`+meta.ID+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer local-token")
		if request != "" {
			req.Header.Set("Togavsu-Request-Id", request)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		var rec RestoreRecord
		_ = json.Unmarshal(raw, &rec)
		return res.StatusCode, rec, raw
	}
	code, first, raw := post(srv.URL, "req-a")
	if code != http.StatusAccepted || first.Request != "req-a" {
		t.Fatalf("first: %d %s", code, raw)
	}
	<-started
	code, again, raw := post(srv.URL, "req-a")
	if code != http.StatusAccepted || again.ID != first.ID {
		t.Fatalf("a repeat while the restore runs: %d %s", code, raw)
	}
	if code, _, raw := post(srv.URL, "req-b"); code != http.StatusConflict {
		t.Fatalf("another request while the restore runs: %d %s", code, raw)
	}
	close(releaseApply)
	waitRestoreStatus(t, srv.URL, first.ID, "completed")
	code, after, raw := post(srv.URL, "req-a")
	if code != http.StatusAccepted || after.ID != first.ID || after.Status != "completed" {
		t.Fatalf("a repeat after the restore ended: %d %s", code, raw)
	}
	srv.Close()

	// The supervisor restarted: its memory is gone and the ledger still has the id.
	srv = httptest.NewServer(NewMux("local-token", newOps(), nil))
	defer srv.Close()
	code, restarted, raw := post(srv.URL, "req-a")
	if code != http.StatusAccepted || restarted.ID != first.ID {
		t.Fatalf("a repeat after a restart: %d %s", code, raw)
	}
	// The ledger missed its lines; the journal committed the id with the restore.
	srv.Close()
	ledger = OpenLedger(filepath.Join(dir, "ledger-empty.jsonl"))
	srv = httptest.NewServer(NewMux("local-token", newOps(), nil))
	defer srv.Close()
	code, journaled, raw := post(srv.URL, "req-a")
	if code != http.StatusAccepted || journaled.ID != first.ID {
		t.Fatalf("a repeat the ledger lost: %d %s", code, raw)
	}
	if n := applies.Load(); n != 1 {
		t.Fatalf("one request ran %d restores", n)
	}
	if code, _, raw := post(srv.URL, "not a request id"); code != http.StatusBadRequest {
		t.Fatalf("a malformed request id: %d %s", code, raw)
	}
}

// A restore keeps who asked for it and when its countdown was set, in the record
// and the ledger: the core's audit rows for both are replaced by the restore.
func TestRestoreRecordKeepsWhoAskedAndWhen(t *testing.T) {
	store := testStore(t)
	dir := t.TempDir()
	ledgerPath := filepath.Join(dir, "ledger.jsonl")
	ops := &Operations{
		Store:      store,
		Gate:       &Gate{},
		Now:        store.Now,
		Journal:    OpenJournal(filepath.Join(dir, "restore-journal.jsonl")),
		Ledger:     OpenLedger(ledgerPath),
		Passphrase: func() (string, error) { return store.Passphrase, nil },
		ApplyDump: func(ctx context.Context, r io.Reader) error {
			_, err := io.Copy(io.Discard, r)
			return err
		},
		Runtime: &scriptRuntime{order: &[]string{}, cores: []ContainerInfo{{ID: "core-1"}}},
	}
	meta, err := store.Create(context.Background(), reasonManual)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewMux("local-token", ops, nil))
	defer srv.Close()
	post := func(headers map[string]string) (int, RestoreRecord, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/restores", strings.NewReader(`{"backup_id":"`+meta.ID+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer local-token")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		var rec RestoreRecord
		_ = json.Unmarshal(raw, &rec)
		return res.StatusCode, rec, raw
	}
	for name, h := range map[string]map[string]string{
		"a malformed user": {"Togavsu-Request-Id": "req-x", "Togavsu-Restore-By": "not a user id"},
		"a malformed time": {"Togavsu-Request-Id": "req-x", "Togavsu-Restore-Scheduled-At": "Tuesday"},
	} {
		if code, _, raw := post(h); code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", name, code, raw)
		}
	}
	set := time.Date(2026, 12, 11, 9, 30, 0, 0, time.UTC)
	code, rec, raw := post(map[string]string{
		"Togavsu-Request-Id":           "req-who",
		"Togavsu-Restore-By":           "0b9e6f2a-4c1d-4e8b-9a7f-3d2c1b0a9e8f",
		"Togavsu-Restore-Scheduled-At": set.Format(time.RFC3339Nano),
	})
	if code != http.StatusAccepted || rec.RequestedBy != "0b9e6f2a-4c1d-4e8b-9a7f-3d2c1b0a9e8f" || !rec.ScheduledAt.Equal(set) {
		t.Fatalf("restore: %d %s", code, raw)
	}
	waitRestoreStatus(t, srv.URL, rec.ID, "completed")
	got, err := os.ReadFile(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `"requested_by":"0b9e6f2a-4c1d-4e8b-9a7f-3d2c1b0a9e8f"`) || !strings.Contains(string(got), `"scheduled_at":"2026-12-11T09:30:00Z"`) {
		t.Fatalf("the ledger lost who asked and when: %s", got)
	}
	// A supervisor that knows the restore only from its ledger still names them.
	back, ok := recordFromLedger(t, ledgerPath, rec.ID)
	if !ok || back.RequestedBy != rec.RequestedBy || !back.ScheduledAt.Equal(set) {
		t.Fatalf("read from the ledger: %+v", back)
	}
}

func recordFromLedger(t *testing.T, path, id string) (RestoreRecord, bool) {
	t.Helper()
	ops := &Operations{Ledger: OpenLedger(path)}
	rec, ok, err := ops.LookupRestore(id)
	if err != nil {
		t.Fatal(err)
	}
	return rec, ok
}

// A restore the journal holds but the ledger never got, as when the ledger append
// failed while the restore was still running, is found by its request id and is on
// the whole list, so a core that restarted still sees it.
func TestRestoreListReadsTheJournal(t *testing.T) {
	dir := t.TempDir()
	ops := &Operations{
		Store:   testStore(t),
		Gate:    &Gate{},
		Journal: OpenJournal(filepath.Join(dir, "restore-journal.jsonl")),
		Ledger:  OpenLedger(filepath.Join(dir, "ledger.jsonl")),
	}
	running := RestoreRecord{ID: "restore-20261211T120000Z-00000000000000aa", BackupID: "20261211T110000Z-0123456789abcdef",
		Status: "running", Started: time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC), Request: "req-journal-only"}
	if err := ops.Journal.Put(journalRecord{Record: running, Phase: phaseApplying}); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(NewMux("local-token", ops, nil))
	defer srv.Close()
	get := func(q string) (int, []RestoreRecord) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/v1/restores"+q, nil)
		req.Header.Set("Authorization", "Bearer local-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var got struct {
			Restores []RestoreRecord `json:"restores"`
		}
		_ = json.NewDecoder(res.Body).Decode(&got)
		return res.StatusCode, got.Restores
	}
	if code, list := get(""); code != http.StatusOK || len(list) != 1 || list[0].ID != running.ID || list[0].Status != "running" {
		t.Fatalf("whole list: %d %+v", code, list)
	}
	code, list := get("?request=req-journal-only")
	if code != http.StatusOK || len(list) != 1 || list[0].ID != running.ID || list[0].Status != "running" {
		t.Fatalf("lookup by request: %d %+v", code, list)
	}
	finish := ops.beginAdmission("req-unknown")
	second := ops.beginAdmission("req-unknown")
	finish()
	if code, _ := get("?request=req-unknown"); code != http.StatusConflict {
		t.Fatalf("in-flight request reported settled: %d", code)
	}
	second()
	if code, list := get("?request=req-unknown"); code != http.StatusOK || len(list) != 0 {
		t.Fatalf("unknown request: %d %+v", code, list)
	}
	if code, _ := get("?request=not%20an%20id"); code != http.StatusBadRequest {
		t.Fatalf("malformed request id: %d", code)
	}
}

func TestBackupDownloadAbortsOnShortFile(t *testing.T) {
	for _, rg := range []string{"", "bytes=1-"} {
		t.Run("range="+rg, func(t *testing.T) {
			store := testStore(t)
			meta, err := store.Create(context.Background(), reasonManual)
			if err != nil {
				t.Fatal(err)
			}
			mux := NewMux("local-token", &Operations{Store: store}, nil)
			aborted := make(chan any, 1)
			truncated := make(chan error, 1)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer func() {
					v := recover()
					aborted <- v
					if v != nil {
						panic(v)
					}
				}()
				mux.ServeHTTP(truncateOnArchiveHeader{w, func() {
					truncated <- os.Truncate(filepath.Join(store.Dir, meta.ID+".tgbk"), meta.Bytes/2)
				}}, r)
			}))
			defer srv.Close()

			req, err := http.NewRequest(http.MethodGet, srv.URL+"/v1/backups/"+meta.ID+"/archive", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer local-token")
			wantCode, wantSize := http.StatusOK, meta.Bytes
			if rg != "" {
				req.Header.Set("Range", rg)
				wantCode, wantSize = http.StatusPartialContent, meta.Bytes-1
			}
			res, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != wantCode || res.ContentLength != wantSize {
				t.Fatalf("status %d, Content-Length %d", res.StatusCode, res.ContentLength)
			}
			data, err := io.ReadAll(res.Body)
			if err == nil || int64(len(data)) >= wantSize {
				t.Fatalf("short file looked complete: %d bytes, %v", len(data), err)
			}
			if err := <-truncated; err != nil {
				t.Fatal(err)
			}
			if v := <-aborted; v != http.ErrAbortHandler {
				t.Fatalf("handler abort: %v", v)
			}
		})
	}
}

type truncateOnArchiveHeader struct {
	http.ResponseWriter
	truncate func()
}

func (w truncateOnArchiveHeader) WriteHeader(code int) {
	w.ResponseWriter.WriteHeader(code)
	w.ResponseWriter.(http.Flusher).Flush()
	w.truncate()
}

func TestBackupNonzeroRangeRefusesSameLengthDamage(t *testing.T) {
	for _, warm := range []bool{false, true} {
		t.Run(fmt.Sprint(warm), func(t *testing.T) {
			store := testStore(t)
			meta, err := store.Create(context.Background(), reasonManual)
			if err != nil {
				t.Fatal(err)
			}
			mux := NewMux("local-token", &Operations{Store: store}, nil)
			get := func(rangeHeader string) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodGet, "/v1/backups/"+meta.ID+"/archive", nil)
				req.Header.Set("Authorization", "Bearer local-token")
				req.Header.Set("Range", rangeHeader)
				res := httptest.NewRecorder()
				mux.ServeHTTP(res, req)
				return res
			}
			if warm {
				if res := get("bytes=0-1"); res.Code != http.StatusPartialContent {
					t.Fatalf("initial range: %d", res.Code)
				}
			}
			path := filepath.Join(store.Dir, meta.ID+".tgbk")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			raw[len(raw)-1] ^= 0xff
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if res := get("bytes=1-2"); res.Code < 400 || res.Header().Get("Content-Range") != "" {
				t.Fatalf("damaged archive served: %d", res.Code)
			}
		})
	}
}

// waitApplyStarted waits for an accepted restore to reach its apply step. It fails at
// once if the restore ends first, for example when its safety backup fails.
func waitApplyStarted(t *testing.T, started <-chan struct{}, base, id string) {
	t.Helper()
	for {
		select {
		case <-started:
			return
		default:
		}
		res, body := authJSON(t, base, http.MethodGet, "/v1/restores/"+id, "")
		var rec RestoreRecord
		if res.StatusCode != http.StatusOK || json.Unmarshal(body, &rec) != nil {
			t.Fatalf("restore %s: status %d %s", id, res.StatusCode, body)
		}
		if rec.Status == "failed" || rec.Status == "completed" {
			select {
			case <-started:
				return
			default:
			}
			t.Fatalf("restore ended before apply started: %+v", rec)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
