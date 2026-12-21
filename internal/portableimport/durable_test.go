package portableimport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	diskMarker = "SyntheticMarkerAda9f3c2a7b"
	diskSource = "contact-marker-9f3c2a7b"
	diskExport = "export-marker-9f3c2a7b"
)

func TestDurableReplayAfterReopen(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	preview, raw := stageMarker(t, repo, scope)
	if preview.SourceBinding != sourceBindingUnverified || preview.CommitAllowed || preview.DomainWrites != 0 || preview.Authorization != authorizationNotEvaluated {
		t.Fatalf("closed preview %+v", preview)
	}
	if preview.ClaimedSourceSystem != "synthetic-system" || preview.ClaimedSourceDatasetID != "dataset-1" {
		t.Fatalf("claims %+v", preview)
	}
	if len(preview.Records) != 1 || preview.Records[0].Disposition != "inserted" {
		t.Fatalf("records %+v", preview.Records)
	}
	reopened, err := OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := reopened.Resume(context.Background(), scope)
	if err != nil {
		t.Fatal(err)
	}
	if previewJSON(t, resumed) != previewJSON(t, preview) {
		t.Fatalf("replay\n%s\n%s", previewJSON(t, resumed), previewJSON(t, preview))
	}
	got, err := reopened.Projection(context.Background(), scope, "contacts", diskSource)
	if err != nil || !bytes.Contains(got, []byte(diskMarker)) {
		t.Fatalf("projection %q err %v", got, err)
	}
	assertNoPlaintext(t, repo.root, raw)
}

func TestStagedContactsRechecksLegacyReferenceFindings(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	scope := testScope()
	raw := buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":       jsonl(`{"id":"contact-1","kind":"person","full_name":"Synthetic Contact","archived":false}`),
		"matter_parties": jsonl(`{"id":"party-1","role":"client","contact":{"entity":"contacts","withheld":true,"reason":"outside_scope"},"matter":{"entity":"matters","id":"missing"}}`),
	}})
	if _, err := repo.Stage(ctx, scope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	body, err := repo.load(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	body.RequiredReferencesChecked = false
	body.Preview.Findings = []Finding{{Code: "withheld_required_reference", Entity: "matter_parties", SourceID: "party-1"}}
	plain, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := seal(repo.key, scope, plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publishedPath(repo, scope), sealed, 0o600); err != nil {
		t.Fatal(err)
	}
	preview, _, _, err := repo.StagedContacts(ctx, scope)
	if err != nil || !hasFinding(preview, "missing_dependency", "matter_parties", "party-1") {
		t.Fatalf("legacy integrity findings %+v, err %v", preview.Findings, err)
	}
}

func TestDurableRepeatKeepsTheSealedBytes(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	preview, raw := stageMarker(t, repo, scope)
	before, err := os.ReadFile(publishedPath(repo, scope))
	if err != nil {
		t.Fatal(err)
	}
	second, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(publishedPath(repo, scope))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) || previewJSON(t, second) != previewJSON(t, preview) {
		t.Fatal("retry rewrote the published preview")
	}
	other := contactArchive(t, "export-2", `{"id":"c2","display_name":"Grace","kind":"person"}`)
	_, err = repo.Stage(context.Background(), scope, bytes.NewReader(other), int64(len(other)))
	if !errors.Is(err, errJobScope) || strings.Contains(err.Error(), "Grace") || strings.Contains(err.Error(), diskMarker) {
		t.Fatalf("err %v", err)
	}
	resumed, err := repo.Resume(context.Background(), scope)
	if err != nil || previewJSON(t, resumed) != previewJSON(t, preview) {
		t.Fatalf("resume %v", err)
	}
	assertNoPlaintext(t, repo.root, raw)
}

func TestDurableLegacyPaymentStatusReportsOnlyAllocationMatch(t *testing.T) {
	ctx := context.Background()
	repo := newStagingRepo(t)
	scope := testScope()
	raw := paymentArchive(t, "10000", "6000", "4000")
	if _, err := repo.Stage(ctx, scope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	body, err := repo.load(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	for i := range body.Preview.Records {
		record := &body.Preview.Records[i]
		if record.Identity.Entity == "payments" {
			record.Reconciliation = "matched"
		}
	}
	plain, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := seal(repo.key, scope, plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publishedPath(repo, scope), sealed, 0o600); err != nil {
		t.Fatal(err)
	}
	resumed, err := repo.Resume(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	payment := findRecord(t, resumed, "payments", "payment-1")
	if payment.Reconciliation != "allocations_match" || payment.Posting != "blocked" {
		t.Fatalf("legacy payment status: %+v", payment)
	}
}

func TestDurableTamperWrongScopeAndKey(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	preview, raw := stageMarker(t, repo, scope)
	otherKey, err := OpenRepository(repo.root, stagingKey(9))
	if err != nil {
		t.Fatal(err)
	}
	_, err = otherKey.Resume(context.Background(), scope)
	assertClosedError(t, err, ErrKeyUnavailable)

	copied := Scope{Owner: scope.Owner, Job: "job-2"}
	sealed, err := os.ReadFile(publishedPath(repo, scope))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repo.scopePath(copied), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publishedPath(repo, copied), append([]byte(nil), sealed...), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = repo.Resume(context.Background(), copied)
	assertClosedError(t, err, ErrScope)
	kept, err := repo.Resume(context.Background(), scope)
	if err != nil || previewJSON(t, kept) != previewJSON(t, preview) {
		t.Fatal(err)
	}

	path := publishedPath(repo, scope)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body[len(body)-1] ^= 0x1
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = repo.Resume(context.Background(), scope)
	assertClosedError(t, err, ErrCorrupt)
	_, err = repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	assertClosedError(t, err, ErrCorrupt)

	result, err := repo.Cleanup(context.Background(), time.Now().Add(time.Hour))
	if err != nil || result.RemovedJobs < 1 {
		t.Fatalf("cleanup %+v %v", result, err)
	}
	restored, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err != nil || restored.ContentDigest != preview.ContentDigest {
		t.Fatalf("restage %v digest %s", err, restored.ContentDigest)
	}
	assertNoPlaintext(t, repo.root, raw)
}

func TestDurableUnavailableKey(t *testing.T) {
	dir := t.TempDir()
	if _, err := OpenRepository(dir, nil); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatal(err)
	}
	if _, err := OpenRepository(dir, []byte("short")); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "new-staging")
	if _, err := OpenRepository(missing, bytes.Repeat([]byte{1}, sha256.Size-1)); !errors.Is(err, ErrKeyUnavailable) {
		t.Fatal(err)
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("directory created without a key")
	}
}

func TestDurableEmptyScope(t *testing.T) {
	repo := newStagingRepo(t)
	raw := markerArchive(t)
	_, err := repo.Stage(context.Background(), Scope{}, bytes.NewReader(raw), int64(len(raw)))
	assertClosedError(t, err, ErrScope)
	_, err = repo.Resume(context.Background(), Scope{Owner: "owner-1"})
	assertClosedError(t, err, ErrScope)
}

func TestDurableInjectedWriteFailure(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	raw := markerArchive(t)
	previous := durableWrite
	t.Cleanup(func() { durableWrite = previous })
	durableWrite = func(path string, data []byte) error {
		if bytes.Contains(data, []byte(diskMarker)) || bytes.Contains(data, raw) || bytes.Contains(data, []byte(diskSource)) {
			t.Errorf("plaintext reached %s", filepath.Base(path))
		}
		return errors.New("injected staging write failure")
	}
	_, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err == nil || strings.Contains(err.Error(), diskMarker) || strings.Contains(err.Error(), diskSource) {
		t.Fatal(err)
	}
	_, err = repo.Resume(context.Background(), scope)
	assertClosedError(t, err, ErrNotPublished)
	assertNoPlaintext(t, repo.root, raw)
	durableWrite = previous
	preview, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := repo.Resume(context.Background(), scope)
	if err != nil || previewJSON(t, resumed) != previewJSON(t, preview) {
		t.Fatal(err)
	}
}

func TestDurableInterruptedPublishRetries(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	raw := markerArchive(t)
	previous := beforeDurablePublish
	t.Cleanup(func() { beforeDurablePublish = previous })
	beforeDurablePublish = func(context.Context) error {
		return errors.New("injected publication interruption")
	}
	_, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err == nil || strings.Contains(err.Error(), diskMarker) {
		t.Fatal(err)
	}
	if _, err := os.Stat(publishedPath(repo, scope)); !os.IsNotExist(err) {
		t.Fatal("interrupted stage published a preview")
	}
	if _, err := os.Stat(filepath.Join(repo.scopePath(scope), filePending)); err != nil {
		t.Fatal(err)
	}
	_, err = repo.Resume(context.Background(), scope)
	assertClosedError(t, err, ErrNotPublished)
	assertNoPlaintext(t, repo.root, raw)
	beforeDurablePublish = previous
	preview, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo.scopePath(scope), filePending)); !os.IsNotExist(err) {
		t.Fatal("retry left the pending file")
	}
	resumed, err := repo.Resume(context.Background(), scope)
	if err != nil || previewJSON(t, resumed) != previewJSON(t, preview) {
		t.Fatal(err)
	}
	if preview.Records[0].Disposition != "inserted" {
		t.Fatalf("retry disposition %+v", preview.Records[0])
	}
}

func TestDurableInterruptedPublishDoesNotAdoptADifferentSnapshot(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	first := markerArchive(t)
	previous := beforeDurablePublish
	t.Cleanup(func() { beforeDurablePublish = previous })
	beforeDurablePublish = func(context.Context) error { return errors.New("stop before publish") }
	if _, err := repo.Stage(context.Background(), scope, bytes.NewReader(first), int64(len(first))); err == nil {
		t.Fatal("expected interruption")
	}
	beforeDurablePublish = previous
	second := contactArchive(t, "export-2", `{"id":"c2","display_name":"GraceMarker9f3c2a7b","kind":"person"}`)
	preview, err := repo.Stage(context.Background(), scope, bytes.NewReader(second), int64(len(second)))
	if err != nil {
		t.Fatal(err)
	}
	if preview.ExportID != "export-2" || len(preview.Records) != 1 || preview.Records[0].Identity.SourceID != "c2" {
		t.Fatalf("adopted the interrupted archive: %+v", preview)
	}
	got, err := repo.Projection(context.Background(), scope, "contacts", "c2")
	if err != nil || !bytes.Contains(got, []byte("GraceMarker9f3c2a7b")) {
		t.Fatalf("projection %q %v", got, err)
	}
	if other, err := repo.Projection(context.Background(), scope, "contacts", diskSource); err != nil || other != nil {
		t.Fatalf("interrupted projection remained %q %v", other, err)
	}
	assertNoPlaintext(t, repo.root, first)
	assertNoPlaintext(t, repo.root, second)
}

func TestDurableContextCancelDoesNotPublish(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	raw := markerArchive(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := repo.Stage(ctx, scope, bytes.NewReader(raw), int64(len(raw))); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(repo.root)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != scopeLockDir {
			t.Fatal("cancelled stage created a scope directory")
		}
	}

	previous := beforeDurablePublish
	t.Cleanup(func() { beforeDurablePublish = previous })
	ctx, cancel = context.WithCancel(context.Background())
	beforeDurablePublish = func(ctx context.Context) error {
		cancel()
		return ctx.Err()
	}
	if _, err := repo.Stage(ctx, scope, bytes.NewReader(raw), int64(len(raw))); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	_, err = repo.Resume(context.Background(), scope)
	assertClosedError(t, err, ErrNotPublished)
	assertNoPlaintext(t, repo.root, raw)
	beforeDurablePublish = previous
	if _, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
}

func TestDurableCancelSticksUntilCleanup(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	preview, raw := stageMarker(t, repo, scope)
	if err := repo.Cancel(context.Background(), scope); err != nil {
		t.Fatal(err)
	}
	if err := repo.Cancel(context.Background(), scope); err != nil {
		t.Fatal(err)
	}
	_, err := repo.Resume(context.Background(), scope)
	assertClosedError(t, err, ErrCancelled)
	_, err = repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	assertClosedError(t, err, ErrCancelled)
	assertNoPlaintext(t, repo.root, raw)
	result, err := repo.Cleanup(context.Background(), time.Now().Add(time.Hour))
	if err != nil || result.RemovedJobs != 1 {
		t.Fatalf("cleanup %+v %v", result, err)
	}
	restored, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err != nil || restored.ContentDigest != preview.ContentDigest {
		t.Fatalf("restage %v", err)
	}
}

func TestDurableConcurrentPublication(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	raw := markerArchive(t)
	const workers = 8
	var group sync.WaitGroup
	errc := make(chan error, workers)
	previews := make(chan Preview, workers)
	for i := 0; i < workers; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			preview, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				errc <- err
				return
			}
			previews <- preview
		}()
	}
	group.Wait()
	close(errc)
	close(previews)
	for err := range errc {
		t.Fatal(err)
	}
	var first string
	var count int
	for preview := range previews {
		count++
		body := previewJSON(t, preview)
		if first == "" {
			first = body
		}
		if body != first {
			t.Fatal("concurrent previews differ")
		}
	}
	if count != workers {
		t.Fatalf("published %d previews", count)
	}
	assertNoPlaintext(t, repo.root, raw)
}

func TestDurableConcurrentDistinctArchives(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	first := markerArchive(t)
	second := contactArchive(t, "export-2", `{"id":"c2","display_name":"GraceMarker9f3c2a7b","kind":"person"}`)
	var group sync.WaitGroup
	type outcome struct {
		err error
	}
	results := make(chan outcome, 2)
	for _, raw := range [][]byte{first, second} {
		group.Add(1)
		go func(raw []byte) {
			defer group.Done()
			_, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
			results <- outcome{err}
		}(raw)
	}
	group.Wait()
	close(results)
	var wins int
	for item := range results {
		if item.err == nil {
			wins++
			continue
		}
		if !errors.Is(item.err, errJobScope) || strings.Contains(item.err.Error(), diskMarker) || strings.Contains(item.err.Error(), "GraceMarker9f3c2a7b") {
			t.Fatal(item.err)
		}
	}
	if wins != 1 {
		t.Fatalf("wins %d", wins)
	}
	resumed, err := repo.Resume(context.Background(), scope)
	if err != nil || len(resumed.Records) != 1 {
		t.Fatalf("resume %v records %d", err, len(resumed.Records))
	}
	assertNoPlaintext(t, repo.root, first)
	assertNoPlaintext(t, repo.root, second)
}

func TestDurableCancelRacesStage(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	raw := markerArchive(t)
	var group sync.WaitGroup
	group.Add(2)
	var stageErr error
	var cancelErr error
	go func() {
		defer group.Done()
		_, stageErr = repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	}()
	go func() {
		defer group.Done()
		cancelErr = repo.Cancel(context.Background(), scope)
	}()
	group.Wait()
	if cancelErr != nil {
		t.Fatal(cancelErr)
	}
	if stageErr != nil && !errors.Is(stageErr, ErrCancelled) {
		t.Fatal(stageErr)
	}
	_, err := repo.Resume(context.Background(), scope)
	assertClosedError(t, err, ErrCancelled)
	assertNoPlaintext(t, repo.root, raw)
}

func TestDurableCleanupUsesCallerCutoff(t *testing.T) {
	repo := newStagingRepo(t)
	raw := markerArchive(t)
	oldAt := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	newAt := time.Date(2024, 6, 7, 8, 9, 10, 0, time.UTC)
	cutoff := time.Date(2022, 1, 1, 0, 0, 0, 0, time.UTC)
	repo.now = func() time.Time { return oldAt }
	oldScope := Scope{Owner: "owner-1", Job: "old-job"}
	if _, err := repo.Stage(context.Background(), oldScope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	cancelledScope := Scope{Owner: "owner-1", Job: "cancelled-job"}
	if _, err := repo.Stage(context.Background(), cancelledScope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	if err := repo.Cancel(context.Background(), cancelledScope); err != nil {
		t.Fatal(err)
	}
	repo.now = func() time.Time { return newAt }
	newScope := Scope{Owner: "owner-1", Job: "new-job"}
	kept, err := repo.Stage(context.Background(), newScope, bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	previous := beforeDurablePublish
	t.Cleanup(func() { beforeDurablePublish = previous })
	beforeDurablePublish = func(context.Context) error { return errors.New("stop before publish") }
	partialScope := Scope{Owner: "owner-1", Job: "partial-job"}
	if _, err := repo.Stage(context.Background(), partialScope, bytes.NewReader(raw), int64(len(raw))); err == nil {
		t.Fatal("expected interruption")
	}
	beforeDurablePublish = previous
	pending := filepath.Join(repo.scopePath(partialScope), filePending)
	if err := os.Chtimes(pending, oldAt, oldAt); err != nil {
		t.Fatal(err)
	}
	keptResult, err := repo.Cleanup(context.Background(), oldAt)
	if err != nil || keptResult.RemovedJobs != 0 || keptResult.RemovedPartials != 0 {
		t.Fatalf("equal cutoff removed %+v %v", keptResult, err)
	}
	result, err := repo.Cleanup(context.Background(), cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if result.RemovedJobs != 2 || result.RemovedPartials != 1 {
		t.Fatalf("cleanup %+v", result)
	}
	resumed, err := repo.Resume(context.Background(), newScope)
	if err != nil || previewJSON(t, resumed) != previewJSON(t, kept) {
		t.Fatal(err)
	}
	for _, scope := range []Scope{oldScope, cancelledScope, partialScope} {
		_, err := repo.Resume(context.Background(), scope)
		if !errors.Is(err, ErrNotPublished) {
			t.Fatalf("%s resume %v", scope.Job, err)
		}
	}
	assertNoPlaintext(t, repo.root, raw)
}

func TestDurableRejectsCommittedPreview(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	snapshot := []byte("invented-snapshot-bytes")
	sum := sha256.Sum256(snapshot)
	preview := Preview{
		SourceBinding: sourceBindingUnverified, Authorization: authorizationNotEvaluated,
		ContentDigest: digestRecords(map[string]storedRecord{}), CommitAllowed: true,
		Records: []StagedRecord{}, Findings: []Finding{}, Coverage: []EntityCoverage{},
	}
	body := durableBody{SnapshotDigest: hex.EncodeToString(sum[:]), Snapshot: snapshot, Preview: preview}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := seal(stagingKey(7), scope, raw)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, snapshot) {
		t.Fatal("seal left the snapshot in plaintext")
	}
	if err := os.MkdirAll(repo.scopePath(scope), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(publishedPath(repo, scope), sealed, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = repo.Resume(context.Background(), scope)
	assertClosedError(t, err, ErrCorrupt)
}

func TestDurableCleanupOverlapKeepsScopeExclusion(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	preview, raw := stageMarker(t, repo, scope)
	before, err := os.Stat(repo.scopeLockPath(scope))
	if err != nil {
		t.Fatal(err)
	}
	held := make(chan struct{})
	release := make(chan struct{})
	previousLocked := afterScopeLocked
	previousWaiting := beforeScopeExclusion
	t.Cleanup(func() {
		afterScopeLocked = previousLocked
		beforeScopeExclusion = previousWaiting
	})
	var once sync.Once
	afterScopeLocked = func() error {
		once.Do(func() { close(held) })
		<-release
		return nil
	}
	type resumeResult struct {
		preview Preview
		err     error
	}
	resumed := make(chan resumeResult, 1)
	go func() {
		got, err := repo.Resume(context.Background(), scope)
		resumed <- resumeResult{got, err}
	}()
	<-held
	arrived := make(chan struct{})
	beforeScopeExclusion = func() { close(arrived) }
	type cleanupResult struct {
		result CleanupResult
		err    error
	}
	cleaned := make(chan cleanupResult, 1)
	go func() {
		result, err := repo.Cleanup(context.Background(), time.Now().Add(time.Hour))
		cleaned <- cleanupResult{result, err}
	}()
	<-arrived
	if _, err := os.Stat(publishedPath(repo, scope)); err != nil {
		t.Fatalf("cleanup removed the scope while its lock was held: %v", err)
	}
	close(release)
	got := <-resumed
	if got.err != nil || previewJSON(t, got.preview) != previewJSON(t, preview) {
		t.Fatalf("resume during overlap: %v", got.err)
	}
	finished := <-cleaned
	if finished.err != nil || finished.result.RemovedJobs != 1 {
		t.Fatalf("cleanup %+v %v", finished.result, finished.err)
	}
	if _, err := repo.Resume(context.Background(), scope); !errors.Is(err, ErrNotPublished) {
		t.Fatal(err)
	}
	if _, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(repo.scopeLockPath(scope))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("scope lock file changed across cleanup and recreation")
	}
	assertNoPlaintext(t, repo.root, raw)
}

func TestDurableDirectorySyncOrderAndFailure(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	raw := markerArchive(t)
	previous := persistDir
	t.Cleanup(func() { persistDir = previous })
	var order []string
	persistDir = func(dir string) error {
		order = append(order, dir)
		return previous(dir)
	}
	if _, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	if !syncBefore(order, repo.root, repo.scopePath(scope)) {
		t.Fatalf("parent sync did not precede the scope directory: %v", order)
	}
	order = nil
	cancelScope := Scope{Owner: "owner-1", Job: "sync-cancel"}
	if err := repo.Cancel(context.Background(), cancelScope); err != nil {
		t.Fatal(err)
	}
	if !syncBefore(order, repo.root, repo.scopePath(cancelScope)) {
		t.Fatalf("cancel parent sync did not precede the scope directory: %v", order)
	}

	persistDir = func(dir string) error {
		if dir == repo.root {
			return errors.New("injected directory sync failure")
		}
		return previous(dir)
	}
	failedScope := Scope{Owner: "owner-1", Job: "sync-fail"}
	_, err := repo.Stage(context.Background(), failedScope, bytes.NewReader(raw), int64(len(raw)))
	if err == nil || strings.Contains(err.Error(), diskMarker) {
		t.Fatal(err)
	}
	if _, err := os.Stat(publishedPath(repo, failedScope)); !os.IsNotExist(err) {
		t.Fatal("stage acknowledged publication without a durable parent entry")
	}
	cancelFail := Scope{Owner: "owner-1", Job: "cancel-sync-fail"}
	if err := repo.Cancel(context.Background(), cancelFail); err == nil || strings.Contains(err.Error(), diskMarker) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo.scopePath(cancelFail), fileCancelled)); !os.IsNotExist(err) {
		t.Fatal("cancel acknowledged a marker without a durable parent entry")
	}
	scopeSync := Scope{Owner: "owner-1", Job: "scope-sync-fail"}
	persistDir = func(dir string) error {
		if dir == repo.scopePath(scopeSync) {
			return errors.New("injected directory sync failure")
		}
		return previous(dir)
	}
	_, err = repo.Stage(context.Background(), scopeSync, bytes.NewReader(raw), int64(len(raw)))
	if err == nil || strings.Contains(err.Error(), diskMarker) {
		t.Fatal(err)
	}
	if _, err := os.Stat(publishedPath(repo, scopeSync)); !os.IsNotExist(err) {
		t.Fatal("stage acknowledged publication without a durable scope directory")
	}
	cancelScopeSync := Scope{Owner: "owner-1", Job: "cancel-scope-sync"}
	persistDir = func(dir string) error {
		if dir == repo.scopePath(cancelScopeSync) {
			return errors.New("injected directory sync failure")
		}
		return previous(dir)
	}
	if err := repo.Cancel(context.Background(), cancelScopeSync); err == nil || strings.Contains(err.Error(), diskMarker) {
		t.Fatal("cancel acknowledged a failed scope directory sync")
	}
}

func TestDurableRetrySyncsVisiblePublication(t *testing.T) {
	repo := newStagingRepo(t)
	scope := testScope()
	raw := markerArchive(t)
	previous := persistDir
	t.Cleanup(func() { persistDir = previous })
	persistDir = func(dir string) error {
		if dir == repo.scopePath(scope) {
			if _, err := os.Stat(filepath.Join(dir, filePublished)); err == nil {
				return errors.New("injected directory sync failure")
			}
		}
		return previous(dir)
	}
	_, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err == nil || strings.Contains(err.Error(), diskMarker) {
		t.Fatal(err)
	}
	if _, err := os.Stat(publishedPath(repo, scope)); err != nil {
		t.Fatal(err)
	}
	_, err = repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err == nil || strings.Contains(err.Error(), diskMarker) {
		t.Fatalf("retry acknowledged publication while sync failed: %v", err)
	}
	other := contactArchive(t, "export-2", `{"id":"c2","display_name":"Grace","kind":"person"}`)
	_, err = repo.Stage(context.Background(), scope, bytes.NewReader(other), int64(len(other)))
	if !errors.Is(err, errJobScope) || strings.Contains(err.Error(), "Grace") || strings.Contains(err.Error(), diskMarker) {
		t.Fatalf("conflict %v", err)
	}
	persistDir = previous
	preview, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenRepository(repo.root, stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := reopened.Resume(context.Background(), scope)
	if err != nil || previewJSON(t, resumed) != previewJSON(t, preview) {
		t.Fatalf("reopen %v", err)
	}
	assertNoPlaintext(t, repo.root, raw)
}

func TestDurableRepositoryRootParentIsSynced(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "staging-root")
	previous := persistDir
	t.Cleanup(func() { persistDir = previous })
	var sawParent bool
	persistDir = func(dir string) error {
		if dir == parent {
			sawParent = true
		}
		return previous(dir)
	}
	if _, err := OpenRepository(root, stagingKey(7)); err != nil {
		t.Fatal(err)
	}
	if !sawParent {
		t.Fatal("new repository root was not persisted in its parent")
	}
	persistDir = func(dir string) error {
		if dir == parent {
			return errors.New("injected directory sync failure")
		}
		return previous(dir)
	}
	other := filepath.Join(parent, "staging-other")
	if _, err := OpenRepository(other, stagingKey(7)); err == nil {
		t.Fatal("repository opened without a durable root entry")
	}
	if _, err := OpenRepository(other, stagingKey(7)); err == nil {
		t.Fatal("retry acknowledged the repository while the parent sync failed")
	}
	persistDir = previous
	if _, err := OpenRepository(other, stagingKey(7)); err != nil {
		t.Fatal(err)
	}
}

func TestOpenRequiresExistingRepositoryParent(t *testing.T) {
	existing := t.TempDir()
	parent := filepath.Join(existing, "missing-parent")
	root := filepath.Join(parent, "staging")
	for attempt := 1; attempt <= 2; attempt++ {
		if _, err := OpenRepository(root, stagingKey(7)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("attempt %d: got %v, want missing parent", attempt, err)
		}
		if _, err := os.Stat(parent); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("attempt %d created the parent: %v", attempt, err)
		}
	}
	if err := os.Mkdir(parent, fsModeDir); err != nil {
		t.Fatal(err)
	}
	previous := persistDir
	t.Cleanup(func() { persistDir = previous })
	syncFailure := errors.New("parent sync failed")
	persistDir = func(dir string) error {
		if dir == parent {
			return syncFailure
		}
		return previous(dir)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if _, err := OpenRepository(root, stagingKey(7)); !errors.Is(err, syncFailure) {
			t.Fatalf("attempt %d returned %v, want the parent sync to keep failing", attempt, err)
		}
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("repository directory was not visible after the failed parent sync: %v", err)
	}
	persistDir = previous
	if _, err := OpenRepository(root, stagingKey(7)); err != nil {
		t.Fatalf("opening under a caller-provided parent: %v", err)
	}
}

func TestInstallationIDSurvivesReopenAndIsolatesDirectories(t *testing.T) {
	parent := t.TempDir()
	first, err := OpenRepository(filepath.Join(parent, "staging-a"), stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	id := first.InstallationID()
	if id == "" {
		t.Fatal("missing installation id")
	}
	reopened, err := OpenRepository(first.root, stagingKey(7))
	if err != nil || reopened.InstallationID() != id {
		t.Fatalf("reopen %q err %v", reopened.InstallationID(), err)
	}
	second, err := OpenRepository(filepath.Join(parent, "staging-b"), stagingKey(7))
	if err != nil || second.InstallationID() == "" || second.InstallationID() == id {
		t.Fatalf("other install %q err %v", second.InstallationID(), err)
	}
	if err := os.WriteFile(filepath.Join(first.root, fileInstallID), []byte("not-an-install-id\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenRepository(first.root, stagingKey(7)); err == nil || !strings.Contains(err.Error(), "installation identity") {
		t.Fatalf("corrupt identity opened: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(first.root, fileInstallID))
	if err != nil || string(raw) != "not-an-install-id\n" {
		t.Fatalf("invalid identity was replaced: %q err %v", raw, err)
	}
}

func TestProvisionDirectoryRetriesNestedAncestors(t *testing.T) {
	existing, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(existing, "new-install")
	data := filepath.Join(nested, "data")
	previous := persistDir
	t.Cleanup(func() { persistDir = previous })
	stopped := errors.New("ancestor sync stopped")
	persistDir = func(dir string) error {
		if dir == existing {
			if _, statErr := os.Stat(nested); statErr == nil {
				return stopped
			}
		}
		return previous(dir)
	}
	for range 2 {
		if err := ProvisionDirectory(data); !errors.Is(err, stopped) {
			t.Fatalf("visible anchor sync returned %v", err)
		}
	}
	if _, err := os.Stat(data); err != nil {
		t.Fatal("created data directory was not visible after the failed sync", err)
	}
	persistDir = func(dir string) error {
		if dir == nested {
			return stopped
		}
		return previous(dir)
	}
	for range 2 {
		if err := ProvisionDirectory(data); !errors.Is(err, stopped) {
			t.Fatalf("visible nested sync returned %v", err)
		}
	}
	synced := map[string]bool{}
	persistDir = func(dir string) error {
		synced[dir] = true
		if dir == filepath.Dir(existing) {
			t.Errorf("provision synced outside the anchor: %s", dir)
		}
		return previous(dir)
	}
	if err := ProvisionDirectory(data); err != nil {
		t.Fatal(err)
	}
	if !synced[existing] || !synced[nested] || !synced[data] {
		t.Fatalf("synced directories = %#v", synced)
	}
	above := filepath.Dir(existing)
	if synced[above] {
		t.Fatalf("synced the anchor parent %s", above)
	}
}

func TestProvisionDirectoryKeepsAnchorAcrossAliasAndChild(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(base, "new-install")
	data := filepath.Join(nested, "data")
	previous := persistDir
	t.Cleanup(func() { persistDir = previous })
	stopped := errors.New("ancestor sync stopped")
	persistDir = func(dir string) error {
		if dir == base {
			if _, statErr := os.Stat(nested); statErr == nil {
				return stopped
			}
		}
		return previous(dir)
	}
	if err := ProvisionDirectory(data); !errors.Is(err, stopped) {
		t.Fatalf("first provision returned %v", err)
	}
	alias := filepath.Join(t.TempDir(), "base-alias")
	if err := os.Symlink(base, alias); err != nil {
		t.Fatal(err)
	}
	if err := ProvisionDirectory(filepath.Join(alias, "new-install", "data")); !errors.Is(err, stopped) {
		t.Fatalf("symlink retry returned %v", err)
	}
	if err := ProvisionDirectory(filepath.Join(data, "child")); !errors.Is(err, stopped) {
		t.Fatalf("child retry returned %v", err)
	}
	if err := ProvisionDirectory(filepath.Join(nested, "sibling")); !errors.Is(err, stopped) {
		t.Fatalf("sibling retry returned %v", err)
	}
	other := filepath.Join(t.TempDir(), "elsewhere")
	if err := ProvisionDirectory(other); err != nil {
		t.Fatalf("unrelated directory returned %v", err)
	}
	if _, err := os.Stat(filepath.Join(base, fileProvisionList)); err != nil {
		t.Fatal(err)
	}
	synced := map[string]bool{}
	persistDir = func(dir string) error {
		synced[dir] = true
		return previous(dir)
	}
	if err := ProvisionDirectory(filepath.Join(alias, "new-install", "data", "child")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{base, nested, data, filepath.Join(data, "child")} {
		if !synced[dir] {
			t.Fatalf("synced %#v, missing %s", synced, dir)
		}
	}
	if synced[filepath.Dir(base)] || synced[filepath.Dir(alias)] {
		t.Fatalf("synced outside the recorded anchor: %#v", synced)
	}
}

func TestOpenRetriesVisibleLockAncestor(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "staging-locks")
	previous := persistDir
	t.Cleanup(func() { persistDir = previous })
	syncFailure := errors.New("root sync failed")
	persistDir = func(dir string) error {
		if dir == root {
			if _, err := os.Stat(filepath.Join(root, scopeLockDir)); err == nil {
				return syncFailure
			}
		}
		return previous(dir)
	}
	if _, err := OpenRepository(root, stagingKey(7)); !errors.Is(err, syncFailure) {
		t.Fatalf("open returned %v, want root sync failure after locks exists", err)
	}
	if _, err := OpenRepository(root, stagingKey(7)); !errors.Is(err, syncFailure) {
		t.Fatalf("retry returned %v, want the same root sync failure", err)
	}
	persistDir = previous
	if _, err := OpenRepository(root, stagingKey(7)); err != nil {
		t.Fatal(err)
	}
}

func TestDurableRejectsEmbeddedNUL(t *testing.T) {
	repo := newStagingRepo(t)
	raw := markerArchive(t)
	pairs := []Scope{
		{Owner: "alpha\x00beta", Job: "gamma"},
		{Owner: "alpha", Job: "beta\x00gamma"},
	}
	if repo.scopePath(pairs[0]) == repo.scopePath(pairs[1]) || bytes.Equal(scopeAAD(pairs[0]), scopeAAD(pairs[1])) {
		t.Fatal("owner and job encodings alias")
	}
	for _, scope := range pairs {
		_, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
		assertClosedError(t, err, ErrScope)
		if strings.Contains(err.Error(), "alpha") || strings.Contains(err.Error(), "gamma") {
			t.Fatalf("error leaked scope text: %v", err)
		}
		_, err = repo.Resume(context.Background(), scope)
		assertClosedError(t, err, ErrScope)
		if err := repo.Cancel(context.Background(), scope); !errors.Is(err, ErrScope) {
			t.Fatal(err)
		}
		if _, err := os.Stat(repo.scopePath(scope)); !os.IsNotExist(err) {
			t.Fatal("invalid scope created a directory")
		}
	}
	if _, err := repo.Stage(context.Background(), testScope(), bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
}

func syncBefore(order []string, parent, child string) bool {
	parentAt := -1
	childAt := -1
	for i, dir := range order {
		if dir == parent && parentAt < 0 {
			parentAt = i
		}
		if dir == child && childAt < 0 {
			childAt = i
		}
	}
	return parentAt >= 0 && childAt >= 0 && parentAt < childAt
}

func TestDurableResumeMissing(t *testing.T) {
	repo := newStagingRepo(t)
	_, err := repo.Resume(context.Background(), testScope())
	assertClosedError(t, err, ErrNotPublished)
	got, err := repo.Projection(context.Background(), testScope(), "contacts", diskSource)
	if err == nil || got != nil {
		t.Fatalf("projection %q err %v", got, err)
	}
	assertClosedError(t, err, ErrNotPublished)
}

func newStagingRepo(t *testing.T) *Repository {
	t.Helper()
	repo, err := OpenRepository(t.TempDir(), stagingKey(7))
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func stagingKey(fill byte) []byte {
	return bytes.Repeat([]byte{fill}, sha256.Size)
}

func testScope() Scope {
	return Scope{Owner: "owner-1", Job: "job-1"}
}

func markerArchive(t *testing.T) []byte {
	t.Helper()
	return contactArchive(t, diskExport, `{"id":"contact-marker-9f3c2a7b","display_name":"SyntheticMarkerAda9f3c2a7b","kind":"person"}`)
}

func stageMarker(t *testing.T, repo *Repository, scope Scope) (Preview, []byte) {
	t.Helper()
	raw := markerArchive(t)
	preview, err := repo.Stage(context.Background(), scope, bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return preview, raw
}

func publishedPath(repo *Repository, scope Scope) string {
	return filepath.Join(repo.scopePath(scope), filePublished)
}

func assertClosedError(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Fatalf("err %v want %v", err, target)
	}
	for _, hidden := range []string{diskMarker, diskSource, diskExport, "synthetic-system", "Grace"} {
		if strings.Contains(err.Error(), hidden) {
			t.Fatalf("error leaked %q: %v", hidden, err)
		}
	}
}

func assertNoPlaintext(t *testing.T, root string, archive []byte) {
	t.Helper()
	hidden := []string{diskMarker, diskSource, diskExport, "synthetic-system", "dataset-1", "GraceMarker9f3c2a7b"}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(archive) > 0 && bytes.Contains(body, archive) {
			t.Errorf("plaintext archive in %s", entry.Name())
		}
		for _, text := range hidden {
			if bytes.Contains(body, []byte(text)) {
				t.Errorf("%s contains %q", entry.Name(), text)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
