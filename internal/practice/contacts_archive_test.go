package practice

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

func TestContactsArchiveAuthorizationAndAudit(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)
	t.Setenv("TMP", tempDir)
	f := newContactFixture(t)
	ctx := context.Background()
	visible, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, FullName: "Archive Example", Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	client, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, FullName: "Archive Example client"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddParty(ctx, f.staff, f.matter.ID, PartyInput{ContactID: client.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, f.svc)
	h.ApplicationVersion = "synthetic-build"
	const path = "/api/v1/contacts?format=zip&q=archive+example"
	handler := h.Routes()
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, authReq(http.MethodGet, path, nil, f.staff))
	if resp.Code != http.StatusForbidden {
		t.Fatalf("staff response %d", resp.Code)
	}
	h.RefreshPrincipal = func(*http.Request) (domain.Principal, error) {
		if entries, err := os.ReadDir(tempDir); err != nil || len(entries) != 0 {
			t.Fatalf("archive left temporary files before authorization: %v (%v)", entries, err)
		}
		return domain.Principal{UserID: f.admin.UserID, Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}, nil
	}
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, authReq(http.MethodGet, path, nil, f.admin))
	if resp.Code != http.StatusForbidden || auditHas(f.db.Audits(), "contact_export", "download_zip") {
		t.Fatalf("revoked export response %d or unexpected audit", resp.Code)
	}
	h.RefreshPrincipal = nil
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, authReq(http.MethodGet, path, nil, f.admin))
	if resp.Code != http.StatusOK || resp.Header().Get("Content-Type") != "application/zip" || resp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("archive response %d: %s", resp.Code, resp.Body.String())
	}
	reader := bytes.NewReader(resp.Body.Bytes())
	header, err := portabledata.VerifyCoreSchemas(ctx, reader, reader.Size())
	if err != nil || header.ApplicationVersion != "synthetic-build" || header.Completeness != "partial" {
		t.Fatalf("archive header %+v, error %v", header, err)
	}
	archive, err := zip.NewReader(reader, reader.Size())
	if err != nil {
		t.Fatal(err)
	}
	records, err := archive.Open("data/contacts.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer records.Close()
	decoder := json.NewDecoder(records)
	var record portabledata.ContactRecord
	// The contact service lists active rows first.
	for _, want := range []domain.Contact{client, visible} {
		if err := decoder.Decode(&record); err != nil || record != portableContact(want) {
			t.Fatalf("unexpected record %+v: %v", record, err)
		}
	}
	if err := decoder.Decode(&record); err != io.EOF {
		t.Fatalf("archive should only include the two matching records, got %v", err)
	}
	if !auditHas(f.db.Audits(), "contact_export", "download_zip") {
		t.Fatal("missing archive audit entry")
	}
}

func TestContactsDownloadsCommittedSnapshotAfterRollback(t *testing.T) {
	for _, format := range []string{"zip", "csv"} {
		t.Run(format, func(t *testing.T) {
			testContactsDownloadSnapshot(t, format, false)
		})
	}
	t.Run("csv access revoked while waiting", func(t *testing.T) {
		testContactsDownloadSnapshot(t, "csv", true)
	})
}

func testContactsDownloadSnapshot(t *testing.T, format string, revoke bool) {
	t.Helper()
	ctx := context.Background()
	store, err := OpenDurable(ctx, requirePG(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin)
	putUser(t, store.Memory, admin, "Export Admin")
	row, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Committed contact"})
	if err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, svc)
	var revoked atomic.Bool
	h.RefreshPrincipal = func(r *http.Request) (domain.Principal, error) {
		if revoked.Load() {
			return domain.Principal{}, domain.Forbidden("Access revoked.")
		}
		return h.principal(r)
	}
	handler := h.Routes()
	pending, finish := store.Begin(ctx)
	var rollbackOnce sync.Once
	rollback := func() { rollbackOnce.Do(func() { _ = finish(errors.New("roll back test mutation")) }) }
	defer rollback()
	if _, err := svc.UpdateContact(pending, admin, row.ID, ContactInput{Kind: KindPerson, FullName: "Temporary contact"}); err != nil {
		t.Fatal(err)
	}
	waiting := make(chan struct{})
	var observed sync.Once
	restore := SetMutationWaitObserver(func() { observed.Do(func() { close(waiting) }) })
	defer restore()
	result := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, authReq(http.MethodGet, "/api/v1/contacts?format="+format+"&q=committed", nil, admin))
		result <- response
	}()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not wait for the pending mutation")
	}
	revoked.Store(revoke)
	rollback()
	select {
	case response := <-result:
		if revoke {
			if response.Code != http.StatusForbidden || response.Header().Get("Content-Disposition") != "" ||
				strings.Contains(response.Body.String(), row.FullName) || auditHas(store.Memory.Audits(), "contact_export", "download") {
				t.Fatalf("revoked request received a download or a success audit, status %d", response.Code)
			}
			return
		}
		if response.Code != http.StatusOK {
			t.Fatalf("download response %d: %s", response.Code, response.Body.String())
		}
		if format == "csv" {
			records, err := csv.NewReader(response.Body).ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			if len(records) != 2 || len(records[1]) < 3 || records[1][0] != string(row.ID) || records[1][2] != row.FullName {
				t.Fatalf("downloaded unexpected rows: %v", records)
			}
			return
		}
		reader := bytes.NewReader(response.Body.Bytes())
		archive, err := zip.NewReader(reader, reader.Size())
		if err != nil {
			t.Fatal(err)
		}
		records, err := archive.Open("data/contacts.jsonl")
		if err != nil {
			t.Fatal(err)
		}
		defer records.Close()
		var got portabledata.ContactRecord
		if err := json.NewDecoder(records).Decode(&got); err != nil || got != portableContact(row) {
			t.Fatalf("exported record %+v: %v", got, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("download did not finish after rollback")
	}
}

func TestContactsZIPKeepsPracticeChangesInAnOuterTransaction(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin)
	putUser(t, store.Memory, admin, "Export Admin")
	row, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Original contact"})
	if err != nil {
		t.Fatal(err)
	}
	handler := testHandler(t, svc).Routes()
	const changed = "Updated contact"
	if err := audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		// This releases the practice mutation lock, but PostgreSQL still
		// holds the edit in the enclosing transaction until the ZIP returns.
		if _, err := svc.UpdateContact(txCtx, admin, row.ID, ContactInput{Kind: KindPerson, FullName: changed}); err != nil {
			return err
		}
		exportCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		response := httptest.NewRecorder()
		req := authReq(http.MethodGet, "/api/v1/contacts?format=zip", nil, admin)
		handler.ServeHTTP(response, req.WithContext(exportCtx))
		if response.Code != http.StatusOK {
			t.Errorf("archive response %d: %s", response.Code, response.Body.String())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	got, err := svc.GetContact(ctx, admin, row.ID)
	if err != nil || got.FullName != changed {
		t.Fatalf("export replaced the live contact: %q, %v", got.FullName, err)
	}
}

func TestPracticeCommitFailurePreservesOuterEdit(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail func(context.Context, *Durable, *Service, domain.Principal, domain.ID) error
	}{
		{"audit-only export", func(ctx context.Context, store *Durable, svc *Service, p domain.Principal, id domain.ID) error {
			return store.transactAuditSnapshot(ctx, svc, func(ctx context.Context, local *Service) error {
				return recordSyntheticExport(ctx, local, p, id)
			})
		}},
		{"ordinary practice transaction", func(ctx context.Context, store *Durable, svc *Service, p domain.Principal, id domain.ID) error {
			return store.Transact(ctx, svc, func(ctx context.Context, local *Service) error {
				return recordSyntheticExport(ctx, local, p, id)
			})
		}},
		{"standalone practice write", func(ctx context.Context, _ *Durable, svc *Service, p domain.Principal, id domain.ID) error {
			return recordSyntheticExport(ctx, svc, p, id)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkPracticeCommitFailurePreservesOuterEdit(t, tc.fail, false)
			if tc.name != "audit-only export" {
				t.Run("outer rollback", func(t *testing.T) {
					checkPracticeCommitFailurePreservesOuterEdit(t, tc.fail, true)
				})
			}
		})
	}
}

func recordSyntheticExport(ctx context.Context, svc *Service, p domain.Principal, id domain.ID) error {
	return svc.record(ctx, p, []change{{
		Entity: "contact_export", EntityID: id, Field: "synthetic", New: "attempted export", SkipEvent: true,
	}})
}

func checkPracticeCommitFailurePreservesOuterEdit(t *testing.T, fail func(context.Context, *Durable, *Service, domain.Principal, domain.ID) error, rollback bool) {
	t.Helper()
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin)
	putUser(t, store.Memory, admin, "Export Admin")
	row, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Original contact"})
	if err != nil {
		t.Fatal(err)
	}
	hit := Hit{ID: tid(22), MatchedID: row.ID, Decision: DecisionClear}
	if err := store.AppendRun(ctx, ConflictRun{ID: tid(21), Hits: []Hit{hit}}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE FUNCTION fail_export_commit() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'synthetic export commit failure'; END $$`,
		`CREATE CONSTRAINT TRIGGER fail_export_commit AFTER INSERT ON practice_records
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
			WHEN (NEW.kind = 'audit' AND NEW.body::jsonb -> 'Entry' ->> 'Entity' = 'contact_export')
			EXECUTE FUNCTION fail_export_commit()`,
	} {
		if _, err := pool.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	const changed = "Updated contact"
	var finishErr error
	if rollback {
		finishErr = errors.New("roll back joined practice writes")
	}
	if err := audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		if _, err := svc.UpdateContact(txCtx, admin, row.ID, ContactInput{Kind: KindPerson, FullName: changed}); err != nil {
			return err
		}
		hit.Decision = DecisionNoGo
		if err := store.SaveHit(txCtx, hit); err != nil {
			return err
		}
		discarded := hit
		discarded.Decision = DecisionEscalate
		if err := store.Memory.SaveHit(txCtx, discarded); err != nil {
			return err
		}
		snapshot := NewMemory()
		if err := overlayPending(snapshot, store.pending, make(map[[2]string]int64)); err != nil {
			return err
		}
		if _, persisted, ok := snapshot.FindHit(hit.ID); !ok || persisted.Decision != DecisionNoGo {
			t.Fatalf("tracked write used the mutable live decision: %+v", persisted)
		}
		if err := store.Memory.SaveHit(txCtx, hit); err != nil {
			return err
		}
		if err := fail(ctx, store, svc, admin, row.ID); !audit.CommitOutcomeUnknown(err) {
			t.Errorf("expected a deferred commit error, got %v", err)
		}
		got, err := svc.GetContact(ctx, admin, row.ID)
		if err != nil || got.FullName != changed {
			t.Errorf("contact before outer transaction finished = %q, %v", got.FullName, err)
		}
		_, latest, ok := store.FindHit(hit.ID)
		if !ok || latest.Decision != DecisionNoGo {
			t.Errorf("conflict decision before outer transaction finished = %+v", latest)
		}
		return finishErr
	}); !errors.Is(err, finishErr) {
		t.Fatalf("outer transaction returned %v, want %v", err, finishErr)
	}
	wantName, wantDecision := changed, DecisionNoGo
	if rollback {
		wantName, wantDecision = row.FullName, DecisionClear
	}
	got, err := svc.GetContact(ctx, admin, row.ID)
	if err != nil || got.FullName != wantName {
		t.Fatalf("contact after outer transaction finished = %q, %v, want %q", got.FullName, err, wantName)
	}
	_, latest, ok := store.FindHit(hit.ID)
	if !ok || latest.Decision != wantDecision {
		t.Fatalf("conflict decision after outer transaction finished = %+v, want %v", latest, wantDecision)
	}
}

func TestArchiveContactCannotPersistPendingRename(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin)
	putUser(t, store.Memory, admin, "Export Admin")
	contact, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Original contact"})
	if err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("roll back the pending rename")
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		if _, err := svc.UpdateContact(txCtx, admin, contact.ID, ContactInput{Kind: KindPerson, FullName: "Pending rename"}); err != nil {
			return err
		}
		store.wmu.Lock()
		err := store.recoverCommit(ctx, false, nil, "")
		store.wmu.Unlock()
		if err != nil {
			return err
		}
		archiveCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, err = svc.ArchiveContact(archiveCtx, admin, contact.ID)
		var conflict *domain.APIError
		if !errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict {
			t.Errorf("archive while rename is pending returned %v, want conflict", err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rename returned %v, want rollback", err)
	}
	if _, err := svc.ArchiveContact(ctx, admin, contact.ID); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Contact(ctx, contact.ID)
	if err != nil || got.FullName != contact.FullName || !got.Archived {
		t.Fatalf("stored contact after retry = %+v, error %v", got, err)
	}
}

func TestIndependentMutationsWaitForJoinedPracticeWrites(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin, domain.RoleAttorney)
	putUser(t, store.Memory, admin, "Export Admin")
	area := makeArea(t, svc, admin, "Probate")
	matter, err := makeMatterErr(svc, admin, area, "Conflict check")
	if err != nil {
		t.Fatal(err)
	}
	contact, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Avery Chapman"})
	if err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("roll back the pending rename")
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		if _, err := svc.UpdateContact(txCtx, admin, contact.ID, ContactInput{Kind: KindPerson, FullName: "Morgan Fisher"}); err != nil {
			return err
		}
		if _, err := svc.AddEmail(txCtx, admin, contact.ID, "work", "first@example.test", "", true); err != nil {
			return err
		}
		if _, err := svc.CreateMatter(txCtx, admin, MatterInput{Name: "Pending matter", PracticeAreaID: area, BillingType: BillingHourly}); err != nil {
			return err
		}
		store.wmu.Lock()
		err := store.recoverCommit(ctx, false, nil, "")
		store.wmu.Unlock()
		if err != nil {
			return err
		}
		_, err = svc.RunConflictCheck(ctx, admin, matter.ID, contact.FullName)
		var conflict *domain.APIError
		if !errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict {
			t.Errorf("conflict check while rename is pending returned %v, want conflict", err)
		}
		_, err = svc.AddEmail(ctx, admin, contact.ID, "work", "second@example.test", "", true)
		if !errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict {
			t.Errorf("email change during joined write returned %v, want conflict", err)
		}
		_, err = makeMatterErr(svc, admin, area, "Independent matter")
		if !errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict {
			t.Errorf("matter creation during joined write returned %v, want conflict", err)
		}
		updated, err := svc.GetContact(txCtx, admin, contact.ID)
		if err != nil || updated.FullName != "Morgan Fisher" {
			t.Errorf("joined transaction read name %q, error %v", updated.FullName, err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rename returned %v, want rollback", err)
	}
	run, err := svc.RunConflictCheck(ctx, admin, matter.ID, contact.FullName)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range run.Hits {
		if hit.MatchedID == contact.ID && hit.Name == contact.FullName {
			return
		}
	}
	t.Fatalf("conflict check omitted the stored contact: %+v", run.Hits)
}

func TestIndependentRetryCannotReplayUncommittedContact(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin)
	putUser(t, store.Memory, admin, "Export Admin")
	input := ContactInput{Kind: KindPerson, FullName: "Test contact", IdempotencyKey: "joined-contact"}
	committedInput := ContactInput{Kind: KindPerson, FullName: "Committed contact", IdempotencyKey: "committed-contact"}
	committed, err := svc.CreateContact(ctx, admin, committedInput)
	if err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("roll back the contact")
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		if _, err := svc.CreateContact(txCtx, admin, input); err != nil {
			return err
		}
		store.wmu.Lock()
		err := store.recoverCommit(ctx, false, nil, "")
		store.wmu.Unlock()
		if err != nil {
			return err
		}
		replayed, err := svc.CreateContact(ctx, admin, committedInput)
		if err != nil || replayed.ID != committed.ID {
			t.Errorf("committed retry returned %q, error %v", replayed.ID, err)
		}
		if err := store.EnsureMarkers(ctx, []string{"Pending-safe marker"}, svc.clock(), admin.UserID, func() (domain.ID, error) {
			return tid(29), nil
		}); err != nil {
			return err
		}
		_, err = svc.CreateContact(ctx, admin, input)
		var conflict *domain.APIError
		if !errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict {
			t.Errorf("independent replay returned %v, want conflict", err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("joined create returned %v, want rollback", err)
	}
	if _, err := svc.CreateContact(ctx, admin, input); err != nil {
		t.Fatalf("key was not released on rollback: %v", err)
	}
	if _, ok := store.MarkerByLabel("Pending-safe marker"); !ok {
		t.Fatal("marker was not materialized during unrelated joined write")
	}
}

func TestCompletedPracticeWorkCanFinishDuringUnrelatedJoinedWrite(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin)
	putUser(t, store.Memory, admin, "Export Admin")
	row, err := svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Original contact"})
	if err != nil {
		t.Fatal(err)
	}
	hit := Hit{ID: tid(24), MatchedID: row.ID, Decision: DecisionNoGo}
	if err := store.AppendRun(ctx, ConflictRun{ID: tid(23), Hits: []Hit{hit}}); err != nil {
		t.Fatal(err)
	}
	var replay string
	_, hold, err := svc.idemBegin(ctx, admin, "completed-action", "test", "", nil, &replay)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.abort()
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		if _, err := svc.UpdateContact(txCtx, admin, row.ID, ContactInput{Kind: KindPerson, FullName: "Pending edit"}); err != nil {
			return err
		}
		if err := store.PutTrust(ctx, domain.TrustBalance{Meta: domain.Meta{ID: tid(25)}, BalanceCents: 500}); err != nil {
			return err
		}
		invoice := domain.Invoice{Meta: domain.Meta{ID: tid(26)}, BalanceDueCents: 700}
		if err := store.PutInvoice(ctx, invoice); err != nil {
			return err
		}
		if err := svc.SetRecordsCustomWithForwarding(ctx, admin, nil, func(context.Context) error {
			return nil
		}); err != nil {
			return err
		}
		hit.NoGo = &NoGoResult{}
		if err := store.SaveHit(ctx, hit); err != nil {
			return err
		}
		return hold.finish(ctx, "completed")
	})
	if err != nil {
		t.Fatal(err)
	}
	replayed, _, err := svc.idemBegin(ctx, admin, "completed-action", "test", "", nil, &replay)
	if err != nil || !replayed || replay != "completed" {
		t.Fatalf("completed response replay = %q, replayed %t, error %v", replay, replayed, err)
	}
}

func TestMixedCustomBatchRevalidatesRolledBackMatterArea(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin, domain.RoleAttorney)
	putUser(t, store.Memory, admin, "Export Admin")
	committedArea := makeArea(t, svc, admin, "Probate")
	otherArea := makeArea(t, svc, admin, "Other area")
	matter, err := makeMatterErr(svc, admin, committedArea, "Matter for mixed batch")
	if err != nil {
		t.Fatal(err)
	}
	field, err := svc.CreateField(ctx, admin, FieldDef{
		RecordType: RecordMatter, Label: "Area-specific note", FieldType: FieldText,
		PracticeAreaIDs: []domain.ID{otherArea},
	})
	if err != nil {
		t.Fatal(err)
	}
	var target CustomTarget
	rollback := errors.New("roll back the matter area")
	err = audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		edited := matter
		edited.PracticeAreaID = otherArea
		if err := store.UpdateMatter(txCtx, edited); err != nil {
			return err
		}
		var err error
		target, err = svc.CustomTargetFor(txCtx, admin, RecordMatter, matter.ID)
		if err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) || target.Area != otherArea {
		t.Fatalf("stale target = %+v, transaction error %v", target, err)
	}
	items := []CustomWrite{{
		Target: target, Values: []CustomInput{{DefinitionID: field.ID, Value: "only for the other area"}},
	}}
	if err := svc.SetRecordsCustom(ctx, admin, items); err == nil {
		t.Fatal("core-only batch accepted a rolled-back matter area")
	}
	for _, recordType := range []string{RecordTimeEntry, RecordExpense} {
		field, err := svc.CreateField(ctx, admin, FieldDef{
			RecordType: recordType, Label: "Billing area note", FieldType: FieldText,
			PracticeAreaIDs: []domain.ID{otherArea},
		})
		if err != nil {
			t.Fatal(err)
		}
		billingTarget := CustomTarget{RecordType: recordType, RecordID: tid(27), MatterID: matter.ID, Area: target.Area}
		if err := svc.SetRecordCustom(ctx, admin, billingTarget, []CustomInput{{DefinitionID: field.ID, Value: "only for the other area"}}); err == nil {
			t.Fatalf("%s accepted a rolled-back matter area", recordType)
		}
	}
	forwarded := false
	err = svc.SetRecordsCustomWithForwarding(ctx, admin, items, func(context.Context) error {
		forwarded = true
		return nil
	})
	if err == nil || forwarded {
		t.Fatalf("stale custom target forwarded = %t, error %v", forwarded, err)
	}

	field, err = svc.CreateField(ctx, admin, FieldDef{
		RecordType: RecordMatter, Label: "Stored-area note", FieldType: FieldText,
		PracticeAreaIDs: []domain.ID{committedArea},
	})
	if err != nil {
		t.Fatal(err)
	}
	items[0].Values = []CustomInput{{DefinitionID: field.ID, Value: "accepted"}}
	releaseNoGo, err := store.reserveNoGo(ctx, tid(98))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.decideConflict(ctx, admin, tid(98), DecisionClear, "competing decision"); !isCode(err, domain.CodeConflict) {
		t.Errorf("competing conflict decision admitted during No-Go: %v", err)
	}
	if err := store.Transact(ctx, svc, func(ctx context.Context, local *Service) error {
		_, err := local.decideConflict(ctx, admin, tid(98), DecisionEscalate, "competing private decision")
		return err
	}); !isCode(err, domain.CodeConflict) {
		t.Errorf("private transaction admitted a competing conflict decision during No-Go: %v", err)
	}
	if err := audit.WithTx(ctx, pool, func(txCtx context.Context) error {
		_, err := svc.CreateContact(txCtx, admin, ContactInput{Kind: KindPerson, FullName: "Joined contact"})
		return err
	}); !isCode(err, domain.CodeConflict) {
		t.Errorf("joined write admitted during No-Go: %v", err)
	}
	forwarded = false
	err = svc.SetRecordsCustomWithForwarding(ctx, admin, items, func(context.Context) error {
		forwarded = true
		return nil
	})
	releaseNoGo()
	unitCtx, done := store.Begin(ctx)
	_, nestedErr := store.reserveNoGo(unitCtx, tid(98))
	if err := done(nestedErr); !errors.Is(err, ErrTransactionOpen) {
		t.Errorf("nested No-Go returned %v, want transaction already open", err)
	}
	var conflict *domain.APIError
	if forwarded || !errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict {
		t.Fatalf("mixed batch during No-Go forwarded = %t, error %v", forwarded, err)
	}
	err = svc.SetRecordsCustomWithForwarding(ctx, admin, items, func(context.Context) error {
		release, err := store.reserveNoGo(ctx, tid(98))
		if err == nil {
			release()
			t.Fatal("No-Go was admitted while mixed forwarding was in progress")
		}
		edited := matter
		edited.PracticeAreaID = otherArea
		var conflict *domain.APIError
		if err := store.UpdateMatter(ctx, edited); !errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict {
			t.Errorf("competing matter edit returned %v, want conflict", err)
		}
		if _, err := svc.RetireField(ctx, admin, field.ID); !errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict {
			t.Errorf("competing field retirement returned %v, want conflict", err)
		}
		mutationRan := false
		err = simple(ctx, store, func() error {
			mutationRan = true
			return nil
		}, put("matter", matter.ID, edited))
		if mutationRan || !errors.As(err, &conflict) || conflict.HTTPStatus() != http.StatusConflict {
			t.Errorf("reserved write ran = %t, error %v", mutationRan, err)
		}
		_, err = svc.CreateContact(ctx, admin, ContactInput{Kind: KindPerson, FullName: "Unrelated contact"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	got := store.Values(matter.ID)
	if len(got) != 1 || got[0].Value != "accepted" {
		t.Fatalf("correct-area value did not commit: %+v", got)
	}
	for _, lostReply := range []bool{false, true} {
		key := "mixed-success"
		if lostReply {
			key = "mixed-lost-reply"
		}
		var sends int
		replyLost := errors.New("synthetic reply lost after commit")
		response := map[string]int{"updated": 1}
		first, err := svc.Idempotent(ctx, admin, key, "mixed-custom-test", items, func(finish func(context.Context, any) error) (any, error) {
			err := svc.SetRecordsCustomWithForwardingAndComplete(ctx, admin, items, func(context.Context) error {
				sends++
				return nil
			}, response, finish)
			if err != nil {
				return nil, err
			}
			if lostReply {
				store.wmu.Lock()
				recoveryErr := store.recoverCommit(ctx, false, nil, "")
				store.wmu.Unlock()
				if recoveryErr != nil {
					return nil, recoveryErr
				}
				return nil, replyLost
			}
			return response, nil
		})
		if lostReply && !errors.Is(err, replyLost) || !lostReply && (err != nil || string(first) != `{"updated":1}`) {
			t.Fatalf("first keyed call (lost reply %t): %s, %v", lostReply, first, err)
		}
		replayed, err := svc.Idempotent(ctx, admin, key, "mixed-custom-test", items, func(func(context.Context, any) error) (any, error) {
			t.Fatal("a committed batch forwarded again")
			return nil, nil
		})
		if err != nil || string(replayed) != `{"updated":1}` || sends != 1 {
			t.Fatalf("replay (lost reply %t): %s, sent %d, %v", lostReply, replayed, sends, err)
		}
	}
}

func TestMatterMutationAndReplayCommitTogether(t *testing.T) {
	ctx := context.Background()
	pool := requirePG(t)
	store, err := OpenDurable(ctx, pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := NewWithSettings(store)
	if err != nil {
		t.Fatal(err)
	}
	admin := person(tid(9), domain.RoleAdmin, domain.RoleAttorney)
	putUser(t, store.Memory, admin, "Export Admin")
	area := makeArea(t, svc, admin, "Probate")
	matter, err := makeMatterErr(svc, admin, area, "Matter to archive")
	if err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`CREATE FUNCTION fail_archive_replay() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'synthetic replay failure'; END $$`,
		`CREATE CONSTRAINT TRIGGER fail_archive_replay AFTER INSERT ON practice_records
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.kind = 'idem')
			EXECUTE FUNCTION fail_archive_replay()`,
	} {
		if _, err := pool.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	var replay map[string]any
	_, hold, err := svc.idemBegin(ctx, admin, "atomic-archive", "archive_matter", string(matter.ID), nil, &replay)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.abort()
	_, err = svc.matterMutationReplay(ctx, admin, matter.ID, hold, func(ctx context.Context) error {
		_, err := svc.ArchiveMatter(ctx, admin, matter.ID)
		return err
	})
	if !audit.CommitOutcomeUnknown(err) {
		t.Fatalf("expected rejected archive replay commit, got %v", err)
	}
	got, err := store.Matter(ctx, matter.ID)
	if err != nil || got.Archived {
		t.Fatalf("archive after replay rollback = %t, error %v", got.Archived, err)
	}
}

func TestArchiveMatterReplayRequiresCurrentWritePermission(t *testing.T) {
	f := newContactFixture(t)
	handler := &Handler{Svc: f.svc}
	archive := func(p domain.Principal) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/matters/"+string(f.matter.ID)+"/archive", nil)
		req.SetPathValue("matter_id", string(f.matter.ID))
		req.Header.Set("Idempotency-Key", "archive-role-change")
		rec := httptest.NewRecorder()
		handler.archiveMatterJSON(rec, req, p)
		return rec
	}
	if rec := archive(f.attorney); rec.Code != http.StatusOK {
		t.Fatalf("initial archive returned %d: %s", rec.Code, rec.Body.String())
	}
	if rec := archive(person(f.attorney.UserID, domain.RoleClient)); rec.Code == http.StatusOK {
		t.Fatal("a former attorney could replay the staff archive response")
	}
}

func TestContactsZIPBufferLimit(t *testing.T) {
	archive := contactsZIPBuffer{limit: 4}
	if n, err := archive.Write([]byte("1234")); n != 4 || err != nil {
		t.Fatalf("write at limit: %d, %v", n, err)
	}
	n, err := archive.Write([]byte("5"))
	var api *domain.APIError
	if n != 0 || !errors.As(err, &api) || api.HTTPStatus() != http.StatusRequestEntityTooLarge || archive.data.String() != "1234" {
		t.Fatalf("write past limit: %d, %v, buffer %q", n, err, archive.data.String())
	}
}
