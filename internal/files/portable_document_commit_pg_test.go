package files_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentapproval"
	"github.com/CharitonMedia/togavsu/internal/portabledocumentcommit"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

const (
	profileID    = "profile-1"
	namespaceOK  = "synthetic.namespace"
	evidenceRef  = "evidence-1"
	revCurrent   = "rev-2"
	revNext      = "rev-3"
	verifiedSys  = "verified-system-9f3c2a7b"
	verifiedSet  = "verified-dataset-9f3c2a7b"
	originalBody = "synthetic-original-bytes-9f3c2a7b"
	displayName  = "Letter.pdf"
	secretRaw    = "raw-evidence-secret-9f3c2a7b"
	objectSchema = `{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`
	savedAt      = "2026-12-16T15:30:00Z"
	sourceFile   = "file-1"
	sourceVer    = "ver-1"
)

func TestCommitWritesTheApprovedOriginal(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	kept := w.env.Create(w.admin, "kept.pdf", w.env.OpenMatter(), "kept-bytes")
	req := w.approve(t)
	grant, err := w.approval.Revalidate(ctx, w.admin, approvalFrom(w, req))
	if err != nil || grant.CommitAllowed || grant.DomainWrites != 0 {
		t.Fatalf("grant %+v %v", grant, err)
	}
	filesBefore := count(t, w.pool, `SELECT count(*) FROM files`)
	first, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Repeated || first.Revision != req.Revision || first.SourceFileID != sourceFile || first.SourceVersionID != sourceVer || first.SHA256 != commitSHA([]byte(originalBody)) || first.SizeBytes != int64(len(originalBody)) {
		t.Fatalf("commit %+v", first)
	}
	assertCommittedOriginal(t, w, first)
	if committedVersion(t, w, w.admin, kept.ID, *kept.CurrentVersionID) != "kept-bytes" {
		t.Fatal("existing file changed")
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != filesBefore+1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
		t.Fatal("commit wrote an unexpected file or provenance row")
	}
	if count(t, w.pool, `SELECT count(*) FROM file_links`) != 0 || count(t, w.pool, `SELECT count(*) FROM file_renditions`) != 0 {
		t.Fatal("commit wrote a link or rendition")
	}
	audits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file' AND entity_id = $1 AND field = 'version'`, string(first.FileID))
	if audits != 1 {
		t.Fatalf("version audit rows %d", audits)
	}
	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID || again.SHA256 != first.SHA256 {
		t.Fatalf("retry %+v %v", again, err)
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != filesBefore+1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
		t.Fatal("retry wrote another file or provenance row")
	}
	if count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file' AND entity_id = $1 AND field = 'version'`, string(first.FileID)) != audits {
		t.Fatal("retry wrote another file audit")
	}
	still, err := w.approval.Revalidate(ctx, w.admin, approvalFrom(w, req))
	if err != nil || still.CommitAllowed || still.DomainWrites != 0 {
		t.Fatalf("approval became a writer %+v %v", still, err)
	}
}

func TestCommitRefusesWithoutAWrite(t *testing.T) {
	ctx := context.Background()
	t.Run("absent", func(t *testing.T) {
		w := newWorld(t)
		_, err := w.commit.Commit(ctx, w.admin, portabledocumentcommit.Request{FirmID: w.install, JobID: "job-1", Revision: commitSHA([]byte("missing"))})
		if reason(t, err) != portabledocumentapproval.ReasonUnverified {
			t.Fatalf("absent approval: %v", err)
		}
		assertNoFile(t, w)
	})
	t.Run("stale revision", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		req.Revision = commitSHA([]byte("other-revision"))
		if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, portabledocumentapproval.ErrStale) {
			t.Fatalf("stale revision: %v", err)
		}
		assertNoFile(t, w)
	})
	t.Run("stale evidence", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		if err := w.source.RegisterEvidence(ctx, w.admin, evidenceAt(w.install, revNext)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, portabledocumentapproval.ErrStale) {
			t.Fatalf("stale evidence: %v", err)
		}
		assertNoFile(t, w)
	})
	t.Run("lost authority", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		other := w.insertAdmin(t)
		if _, err := w.pool.ExecContext(ctx, `UPDATE users SET active = 0 WHERE id = $1`, string(w.admin.UserID)); err != nil {
			t.Fatal(err)
		}
		if _, err := w.commit.Commit(ctx, other, req); !errors.Is(err, portabledocumentapproval.ErrStale) {
			t.Fatalf("revoked approver: %v", err)
		}
		assertNoFile(t, w)
	})
	t.Run("wrong firm", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		req.FirmID = "other-firm"
		if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, portabledocumentcommit.ErrUnavailable) {
			t.Fatalf("wrong firm: %v", err)
		}
		assertNoFile(t, w)
	})
	t.Run("wrong job", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		req.JobID = "job-missing"
		if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, portabledocumentcommit.ErrUnavailable) {
			t.Fatalf("wrong job: %v", err)
		}
		assertNoFile(t, w)
	})
	t.Run("wrong destination", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		if _, err := w.pool.ExecContext(ctx, `DELETE FROM folders WHERE id = $1`, string(w.folder)); err != nil {
			t.Fatal(err)
		}
		got, err := w.commit.Commit(ctx, w.admin, req)
		err = mustCommitErr(t, got, err)
		if reason(t, err) != portabledocumentapproval.ReasonRejected && reason(t, err) != portabledocumentapproval.ReasonUnauthorized {
			t.Fatalf("wrong destination: %v", err)
		}
		assertNoFile(t, w)
	})
	t.Run("staff", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		if _, err := w.commit.Commit(ctx, w.env.Staff(), req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
			t.Fatalf("staff: %v", err)
		}
		assertNoFile(t, w)
	})
	t.Run("cancelled", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		if err := w.repo.Cancel(ctx, portableimport.Scope{Owner: w.install, Job: "job-1"}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, portabledocumentcommit.ErrUnavailable) {
			t.Fatalf("cancelled: %v", err)
		}
		assertNoFile(t, w)
	})
}

func TestCommitUnauthorizedIsUniform(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	staff := w.env.Staff()
	absent := portabledocumentcommit.Request{FirmID: w.install, JobID: "job-1", Revision: commitSHA([]byte("missing"))}
	stale := portabledocumentcommit.Request{FirmID: w.install, JobID: "job-1", Revision: commitSHA([]byte("other-revision"))}
	for _, req := range []portabledocumentcommit.Request{absent, stale} {
		if _, err := w.commit.Commit(ctx, staff, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrStale) {
			t.Fatalf("unauthorized before approval: %v", err)
		}
	}
	workflow := w.admin
	workflow.PublicWorkflowID = "public-step"
	for _, ask := range []portabledocumentcommit.Request{absent, stale} {
		if _, err := w.commit.Commit(ctx, workflow, ask); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrStale) {
			t.Fatalf("public workflow before approval: %v", err)
		}
	}
	req := w.approve(t)
	if _, err := w.commit.Commit(ctx, staff, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrStale) {
		t.Fatalf("unauthorized with approval: %v", err)
	}
	wrong := req
	wrong.Revision = commitSHA([]byte("other-revision"))
	if _, err := w.commit.Commit(ctx, staff, wrong); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrStale) {
		t.Fatalf("unauthorized stale revision: %v", err)
	}
	workflow = w.admin
	workflow.PublicWorkflowID = "public-step"
	if _, err := w.commit.Commit(ctx, workflow, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrStale) {
		t.Fatalf("public workflow with approval: %v", err)
	}
	workflowStale := req
	workflowStale.Revision = commitSHA([]byte("other-revision"))
	if _, err := w.commit.Commit(ctx, workflow, workflowStale); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || errors.Is(err, portabledocumentapproval.ErrStale) {
		t.Fatalf("public workflow stale revision: %v", err)
	}
	if _, err := w.pool.ExecContext(ctx, `UPDATE users SET active = 0 WHERE id = $1`, string(w.admin.UserID)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) {
		t.Fatalf("inactive caller: %v", err)
	}
	assertNoFile(t, w)
}

func TestCommitCallbackCancellationLeavesNoBytes(t *testing.T) {
	w := newWorld(t)
	req := w.approve(t)
	before := storedObjects(t, w.env.Root())
	ctx, cancel := context.WithCancel(context.Background())
	portabledocumentcommit.SetAuthorizationBarrier(cancel)
	t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
	if _, err := w.commit.Commit(ctx, w.admin, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled callback: %v", err)
	}
	assertNoFile(t, w)
	if storedObjects(t, w.env.Root()) != before {
		t.Fatal("cancelled callback left stored bytes")
	}
}

func TestCommitAuthorizedReplayWritesNothing(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	first, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	filesBefore := count(t, w.pool, `SELECT count(*) FROM files`)
	provenanceBefore := count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`)
	auditsBefore := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
	objectsBefore := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local")))
	again, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID || again.SHA256 != first.SHA256 {
		t.Fatalf("replay %+v %v", again, err)
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != filesBefore || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != provenanceBefore || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != auditsBefore {
		t.Fatal("authorized replay wrote a file, provenance row, or file audit")
	}
	if len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))) != objectsBefore {
		t.Fatal("authorized replay stored more bytes")
	}
	if committedVersion(t, w, w.admin, again.FileID, again.VersionID) != originalBody {
		t.Fatal("authorized replay changed the original bytes")
	}
}

// A caller deactivated after its request was authorized still finishes that
// request: the stored replay, the replay after losing a concurrent insert, and
// the conflict for a different original all answer as they would for an active
// caller, and nothing extra is written. A request that starts after the
// deactivation is refused.
func TestCommitCallerRevokedMidRequestFinishes(t *testing.T) {
	ctx := context.Background()
	t.Run("stored provenance", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		first, err := w.commit.Commit(ctx, w.admin, req)
		if err != nil {
			t.Fatal(err)
		}
		other := w.insertAdmin(t)
		filesBefore := count(t, w.pool, `SELECT count(*) FROM files`)
		provenanceBefore := count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`)
		auditsBefore := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
		objectsBefore := len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local")))
		// The caller is deactivated after its request was authorized and
		// before the replay's transaction. Nothing waits on its user row.
		portabledocumentcommit.SetBeforeWrite(func() error {
			_, err := w.pool.ExecContext(context.Background(), `UPDATE users SET active = 0 WHERE id = $1`, string(other.UserID))
			return err
		})
		t.Cleanup(func() { portabledocumentcommit.SetBeforeWrite(nil) })
		again, err := w.commit.Commit(ctx, other, req)
		portabledocumentcommit.SetBeforeWrite(nil)
		if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
			t.Fatalf("replay authorized at its start: %+v %v", again, err)
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != filesBefore || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != provenanceBefore || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != auditsBefore {
			t.Fatal("the replay wrote a file, provenance row, or file audit")
		}
		if len(committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))) != objectsBefore {
			t.Fatal("the replay stored more bytes")
		}
		// A new request by the deactivated caller is refused.
		if got, err := w.commit.Commit(ctx, other, req); !errors.Is(err, portabledocumentapproval.ErrUnavailable) || got != (portabledocumentcommit.Result{}) {
			t.Fatalf("a new request after deactivation: %+v %v", got, err)
		}
		if committedVersion(t, w, w.admin, first.FileID, first.VersionID) != originalBody {
			t.Fatal("the replay changed the original bytes")
		}
	})
	t.Run("concurrent fallback", func(t *testing.T) {
		w := newWorld(t)
		if req := w.approve(t); req.Revision == "" {
			t.Fatal("approval missing")
		}
		other := w.insertAdmin(t)
		release := make(chan struct{})
		started := make(chan struct{})
		var once sync.Once
		files.SetPortableImportFault(func() error {
			once.Do(func() { close(started) })
			select {
			case <-release:
				return nil
			case <-time.After(5 * time.Second):
				return errors.New("the competing import did not reach the provenance lock")
			}
		})
		t.Cleanup(func() { files.SetPortableImportFault(nil) })
		type outcome struct {
			imported files.PortableImported
			err      error
		}
		adminDone := make(chan outcome, 1)
		otherDone := make(chan outcome, 1)
		go func() {
			imported, err := w.env.Service().ImportPortableOriginal(context.Background(), w.admin, w.replayOriginal(w.admin), bytes.NewReader([]byte(originalBody)))
			adminDone <- outcome{imported, err}
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("the first import did not reach its inserted row")
		}
		go func() {
			imported, err := w.env.Service().ImportPortableOriginal(context.Background(), other, w.replayOriginal(other), bytes.NewReader([]byte(originalBody)))
			otherDone <- outcome{imported, err}
		}()
		waitForLock(t, w.pool, "%INSERT INTO portable_document_provenance%")
		if _, err := w.pool.ExecContext(ctx, `UPDATE users SET active = 0 WHERE id = $1`, string(other.UserID)); err != nil {
			t.Fatal(err)
		}
		close(release)
		admin := <-adminDone
		if admin.err != nil || admin.imported.Repeated || admin.imported.File.ID == "" {
			t.Fatalf("authorized import: %+v %v", admin.imported, admin.err)
		}
		loser := <-otherDone
		if loser.err != nil || !loser.imported.Repeated || loser.imported.File.ID != admin.imported.File.ID {
			t.Fatalf("concurrent replay authorized at its start: %+v %v", loser.imported, loser.err)
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file' AND field = 'version'`) != 1 {
			t.Fatal("concurrent replay wrote a second file, provenance row, or file audit")
		}
		if committedVersion(t, w, w.admin, admin.imported.File.ID, *admin.imported.File.CurrentVersionID) != originalBody {
			t.Fatal("concurrent replay changed the original bytes")
		}
	})
	t.Run("concurrent different provenance", func(t *testing.T) {
		w := newWorld(t)
		if req := w.approve(t); req.Revision == "" {
			t.Fatal("approval missing")
		}
		other := w.insertAdmin(t)
		release := make(chan struct{})
		started := make(chan struct{})
		var once sync.Once
		files.SetPortableImportFault(func() error {
			once.Do(func() { close(started) })
			select {
			case <-release:
				return nil
			case <-time.After(5 * time.Second):
				return errors.New("the competing import did not reach the provenance lock")
			}
		})
		t.Cleanup(func() { files.SetPortableImportFault(nil) })
		type outcome struct {
			imported files.PortableImported
			err      error
		}
		adminDone := make(chan outcome, 1)
		otherDone := make(chan outcome, 1)
		go func() {
			imported, err := w.env.Service().ImportPortableOriginal(context.Background(), w.admin, w.replayOriginal(w.admin), bytes.NewReader([]byte(originalBody)))
			adminDone <- outcome{imported, err}
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("the first import did not reach its inserted row")
		}
		otherBody := "different-synthetic-bytes-9f3c2a7b"
		go func() {
			imported, err := w.env.Service().ImportPortableOriginal(context.Background(), other, w.replayBody(other, otherBody), bytes.NewReader([]byte(otherBody)))
			otherDone <- outcome{imported, err}
		}()
		waitForLock(t, w.pool, "%INSERT INTO portable_document_provenance%")
		if _, err := w.pool.ExecContext(ctx, `UPDATE users SET active = 0 WHERE id = $1`, string(other.UserID)); err != nil {
			t.Fatal(err)
		}
		close(release)
		admin := <-adminDone
		if admin.err != nil || admin.imported.Repeated || admin.imported.File.ID == "" {
			t.Fatalf("authorized import: %+v %v", admin.imported, admin.err)
		}
		loser := <-otherDone
		if !errors.Is(loser.err, files.ErrPortableConflict) || errors.Is(loser.err, portabledocumentapproval.ErrUnavailable) || loser.imported.File.ID != "" {
			t.Fatalf("different provenance authorized at its start: %+v %v", loser.imported, loser.err)
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
			t.Fatal("different provenance wrote a second file")
		}
		if committedVersion(t, w, w.admin, admin.imported.File.ID, *admin.imported.File.CurrentVersionID) != originalBody {
			t.Fatal("different provenance changed the stored original")
		}
	})
}

func TestCommitReplayAlertWaitsForTheLock(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		hurt func(t *testing.T, root string, object domain.ID)
	}{
		{name: "missing", hurt: removeStoredObject},
		{name: "corrupt", hurt: corruptStoredObject},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			req := w.approve(t)
			first, err := w.commit.Commit(ctx, w.admin, req)
			if err != nil {
				t.Fatal(err)
			}
			tc.hurt(t, w.env.Root(), first.VersionID)
			w.pool.SetMaxOpenConns(1)
			t.Cleanup(func() { w.pool.SetMaxOpenConns(0) })
			limited, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			started := time.Now()
			_, err = w.commit.Commit(limited, w.admin, req)
			if time.Since(started) > 4*time.Second || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("replay stalled: %v after %s", err, time.Since(started))
			}
			if !errors.Is(err, portabledocumentcommit.ErrConflict) {
				t.Fatalf("replay: %v", err)
			}
			alerts, alertErr := w.env.Service().Alerts(ctx, w.admin)
			if alertErr != nil {
				t.Fatal(alertErr)
			}
			if len(alerts) != 1 || alerts[0].FileID != first.FileID || alerts[0].ObjectID != first.VersionID {
				t.Fatalf("alerts %+v", alerts)
			}
			if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
				t.Fatal("failed replay wrote another file or provenance row")
			}
			objects := committedDiskObjects(t, filepath.Join(w.env.Root(), "local"))
			if tc.name == "missing" && len(objects) != 0 {
				t.Fatalf("missing replay left stored bytes: %v", objects)
			}
			if tc.name == "corrupt" && len(objects) != 1 {
				t.Fatalf("corrupt replay stored extra bytes: %v", objects)
			}
		})
	}
}

func TestCommitHoldsExclusionThroughWrite(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	scope := portableimport.Scope{Owner: w.install, Job: "job-1"}
	finished := make(chan error, 1)
	entered := make(chan struct{})
	restore := portableimport.SetLockWaitObserver(func() { close(entered) })
	t.Cleanup(restore)
	portabledocumentcommit.SetBeforeWrite(func() error {
		go func() {
			finished <- w.repo.Cancel(context.Background(), scope)
		}()
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			return errors.New("cancellation did not reach the exclusion")
		}
		busy, err := w.repo.ExclusionBusy(scope)
		if err != nil || !busy {
			return fmt.Errorf("exclusion was not held when cancellation arrived: %v %v", busy, err)
		}
		return nil
	})
	t.Cleanup(func() { portabledocumentcommit.SetBeforeWrite(nil) })
	files.SetPortableImportFault(func() error {
		select {
		case err := <-finished:
			return fmt.Errorf("cancellation finished during the write: %v", err)
		default:
		}
		busy, err := w.repo.ExclusionBusy(scope)
		if err != nil || !busy {
			return fmt.Errorf("exclusion dropped during the write: %v %v", busy, err)
		}
		return nil
	})
	t.Cleanup(func() { files.SetPortableImportFault(nil) })
	got, err := w.commit.Commit(ctx, w.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation did not finish after the write released the exclusion")
	}
	if committedVersion(t, w, w.admin, got.FileID, got.VersionID) != originalBody {
		t.Fatal("the waited cancellation changed the original bytes")
	}
}

// authorityChange is one change to a person's account or role that a
// request already authorized in its preflight does not read again.
type authorityChange struct {
	name  string
	query string
}

var authorityChanges = []authorityChange{
	{name: "deactivated", query: `UPDATE users SET active = 0 WHERE id = $1`},
	{name: "admin role removed", query: `UPDATE users SET roles = '["staff"]' WHERE id = $1`},
	{name: "password change required", query: `UPDATE users SET must_change_password = 1 WHERE id = $1`},
}

func changeAuthority(w *world, change authorityChange, id domain.ID) error {
	_, err := w.pool.ExecContext(context.Background(), change.query, string(id))
	return err
}

// The caller and the original approver are both decided once, in the
// request's preflight. A change to the original approver's account or role
// that lands while the request runs, whether the approver is the caller or
// someone else, lets that request finish: before the write, inside the file
// transaction, and on a stored replay. Nothing waits on the approver's user
// row. A request that starts after the change is refused in preflight with
// nothing written: stale when the approver is someone else, the uniform
// unavailable answer when the approver is the caller.
func TestCommitApproverAuthorityChangedMidRequestFinishes(t *testing.T) {
	ctx := context.Background()
	for _, change := range authorityChanges {
		for _, same := range []bool{false, true} {
			who := "other caller"
			if same {
				who = "approver is the caller"
			}
			refusedNext := func(t *testing.T, w *world, caller domain.Principal, req portabledocumentcommit.Request) {
				t.Helper()
				stored := count(t, w.pool, `SELECT count(*) FROM files`)
				fileAudits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
				got, err := w.commit.Commit(ctx, caller, req)
				want := portabledocumentapproval.ErrStale
				if same {
					want = portabledocumentapproval.ErrUnavailable
				}
				if !errors.Is(err, want) || got != (portabledocumentcommit.Result{}) {
					t.Fatalf("a new request after the approver changed: %+v %v", got, err)
				}
				if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits {
					t.Fatal("the new request wrote a file or a file audit")
				}
			}
			callerFor := func(t *testing.T, w *world) domain.Principal {
				t.Helper()
				if same {
					return w.admin
				}
				return w.insertAdmin(t)
			}
			t.Run(who+"/"+change.name+"/before the write", func(t *testing.T) {
				w := newWorld(t)
				req := w.approve(t)
				caller := callerFor(t, w)
				portabledocumentcommit.SetBeforeWrite(func() error { return changeAuthority(w, change, w.admin.UserID) })
				t.Cleanup(func() { portabledocumentcommit.SetBeforeWrite(nil) })
				got, err := w.commit.Commit(ctx, caller, req)
				portabledocumentcommit.SetBeforeWrite(nil)
				if err != nil || got.Repeated || got.FileID == "" {
					t.Fatalf("commit authorized in its preflight: %+v %v", got, err)
				}
				if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
					t.Fatal("the commit did not store exactly one original")
				}
				refusedNext(t, w, caller, req)
			})
			t.Run(who+"/"+change.name+"/inside the file transaction", func(t *testing.T) {
				w := newWorld(t)
				req := w.approve(t)
				caller := callerFor(t, w)
				var once sync.Once
				files.SetPortableImportFault(func() error {
					var err error
					once.Do(func() { err = changeAuthority(w, change, w.admin.UserID) })
					return err
				})
				t.Cleanup(func() { files.SetPortableImportFault(nil) })
				got, err := w.commit.Commit(ctx, caller, req)
				files.SetPortableImportFault(nil)
				if err != nil || got.Repeated || got.FileID == "" {
					t.Fatalf("commit authorized in its preflight: %+v %v", got, err)
				}
				if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
					t.Fatal("the commit did not store exactly one original")
				}
				refusedNext(t, w, caller, req)
			})
			t.Run(who+"/"+change.name+"/stored replay", func(t *testing.T) {
				w := newWorld(t)
				req := w.approve(t)
				first, err := w.commit.Commit(ctx, w.admin, req)
				if err != nil || first.Repeated {
					t.Fatalf("first commit: %+v %v", first, err)
				}
				caller := callerFor(t, w)
				stored := count(t, w.pool, `SELECT count(*) FROM files`)
				provenance := count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`)
				fileAudits := count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
				portabledocumentcommit.SetAuthorizationBarrier(func() {
					if err := changeAuthority(w, change, w.admin.UserID); err != nil {
						t.Error(err)
					}
				})
				t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
				again, err := w.commit.Commit(ctx, caller, req)
				portabledocumentcommit.SetAuthorizationBarrier(nil)
				if err != nil || !again.Repeated || again.FileID != first.FileID || again.VersionID != first.VersionID {
					t.Fatalf("replay authorized in its preflight: %+v %v", again, err)
				}
				if count(t, w.pool, `SELECT count(*) FROM files`) != stored || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != provenance ||
					count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != fileAudits {
					t.Fatal("the replay wrote a file, provenance row, or file audit")
				}
				refusedNext(t, w, caller, req)
			})
		}
	}
}

// The file transaction does not lock the original approver's user row, so a
// change to it does not wait for the commit, and the commit does not wait for
// a change that holds that row.
func TestCommitDoesNotHoldTheApproverRow(t *testing.T) {
	ctx := context.Background()
	t.Run("a change does not wait for the commit", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		other := w.insertAdmin(t)
		portabledocumentcommit.SetAuthorizationBarrier(func() {
			done := make(chan error, 1)
			go func() {
				_, err := w.pool.ExecContext(context.Background(), `UPDATE users SET active = 0 WHERE id = $1`, string(w.admin.UserID))
				done <- err
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Error(err)
				}
			case <-time.After(5 * time.Second):
				t.Error("the approver's deactivation waited for the open commit")
			}
		})
		t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
		got, err := w.commit.Commit(ctx, other, req)
		portabledocumentcommit.SetAuthorizationBarrier(nil)
		if err != nil || got.Repeated {
			t.Fatalf("commit authorized in its preflight: %+v %v", got, err)
		}
		if committedVersion(t, w, other, got.FileID, got.VersionID) != originalBody {
			t.Fatal("the authorized commit did not keep the original bytes")
		}
	})
	t.Run("the commit does not wait for a held row", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		other := w.insertAdmin(t)
		tx, err := w.pool.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		portabledocumentcommit.SetBeforeWrite(func() error {
			_, err := tx.ExecContext(ctx, `UPDATE users SET active = 0 WHERE id = $1`, string(w.admin.UserID))
			return err
		})
		t.Cleanup(func() { portabledocumentcommit.SetBeforeWrite(nil) })
		done := make(chan error, 1)
		go func() {
			_, err := w.commit.Commit(context.Background(), other, req)
			done <- err
		}()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("commit with the approver row held: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the commit waited on the approver's held row")
		}
		portabledocumentcommit.SetBeforeWrite(nil)
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
			t.Fatal("the commit did not store exactly one original")
		}
	})
}

func TestCommitAuthorizationLockSerializesDestination(t *testing.T) {
	ctx := context.Background()
	t.Run("waits until the file commit", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		finished := make(chan error, 1)
		portabledocumentcommit.SetAuthorizationBarrier(func() {
			go func() {
				_, err := w.pool.ExecContext(context.Background(), `UPDATE folders SET matter_id = $1 WHERE id = $2`, string(w.env.WalledMatter()), string(w.folder))
				finished <- err
			}()
			waitForLock(t, w.pool, "UPDATE folders SET matter_id%")
			if count(t, w.pool, `SELECT count(*) FROM files`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 0 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != 0 {
				t.Fatal("the file transaction was visible while the folder change waited")
			}
		})
		t.Cleanup(func() { portabledocumentcommit.SetAuthorizationBarrier(nil) })
		got, err := w.commit.Commit(ctx, w.admin, req)
		if err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-finished:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("folder change did not finish after the file commit")
		}
		if committedVersion(t, w, w.admin, got.FileID, got.VersionID) != originalBody {
			t.Fatal("the authorized commit did not keep the original bytes")
		}
		var matter string
		if err := w.pool.QueryRowContext(ctx, `SELECT matter_id FROM folders WHERE id = $1`, string(w.folder)).Scan(&matter); err != nil {
			t.Fatal(err)
		}
		if matter != string(w.env.WalledMatter()) || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 {
			t.Fatalf("folder change did not apply after the authorized commit: matter %s", matter)
		}
	})
	t.Run("wins and rolls the file back", func(t *testing.T) {
		w := newWorld(t)
		req := w.approve(t)
		tx, err := w.pool.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, `SELECT id FROM folders WHERE id = $1 FOR UPDATE`, string(w.folder)); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() {
			_, err := w.commit.Commit(context.Background(), w.admin, req)
			done <- err
		}()
		waitForLock(t, w.pool, "%portable_auth_folder%")
		if _, err := tx.ExecContext(ctx, `UPDATE folders SET matter_id = $1 WHERE id = $2`, string(w.env.WalledMatter()), string(w.folder)); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		err = <-done
		if reason(t, err) != portabledocumentapproval.ReasonRejected {
			t.Fatalf("folder change that committed first: %v", err)
		}
		assertNoFile(t, w)
	})
}

func TestCommitRollbackKeepsRecoveredAudit(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	scope := portableimport.Scope{Owner: w.install, Job: "job-1"}
	stored, ok, err := w.repo.DocumentApproval(ctx, scope)
	if err != nil || !ok || stored.OutcomeAuditID == "" {
		t.Fatalf("approval %+v ok=%v %v", stored, ok, err)
	}
	if _, err := w.pool.ExecContext(ctx, `DELETE FROM audit_log WHERE id = $1`, stored.OutcomeAuditID); err != nil {
		t.Fatal(err)
	}
	if !removeName(t, w.dir, "document-approval.audited") {
		t.Fatal("approval stamp was not stored")
	}
	files.SetPortableImportFault(func() error { return errors.New("rollback fault") })
	t.Cleanup(func() { files.SetPortableImportFault(nil) })
	if _, err := w.commit.Commit(ctx, w.admin, req); err == nil {
		t.Fatal("faulted commit succeeded")
	}
	assertNoFile(t, w)
	if count(t, w.pool, `SELECT count(*) FROM audit_log WHERE id = $1`, stored.OutcomeAuditID) != 1 {
		t.Fatal("recovered approval audit was rolled back with the file")
	}
	if !nameExists(w.dir, "document-approval.audited") {
		t.Fatal("audited stamp was not written after the audit commit")
	}
}

func TestCommitRejectsEnclosingTransaction(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	err := audit.WithTx(ctx, w.pool, func(ctx context.Context) error {
		_, err := w.commit.Commit(ctx, w.admin, req)
		if !errors.Is(err, portabledocumentcommit.ErrUnavailable) {
			t.Fatalf("enclosing transaction: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	assertNoFile(t, w)
}

func TestCommitOverlappingUploadsDoNotDeadlock(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	first := w.approve(t)
	secondBody := "synthetic-original-bytes-second-9f3c2a7b"
	secondArchive := originalArchiveFor(t, "file-2", "ver-2", secondBody)
	if err := w.source.RegisterEvidence(ctx, w.admin, portableimport.Evidence{
		FirmID: w.install, Reference: "evidence-2", Revision: revCurrent, Namespace: namespaceOK,
		SourceSystem: verifiedSys, DatasetID: verifiedSet, Payload: []byte(secretRaw),
	}); err != nil {
		t.Fatal(err)
	}
	w.stageReferenced(t, "job-2", "evidence-2", secondArchive)
	second := w.approveJob(t, "job-2", "evidence-2", "Second.pdf")
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	files.SetPortableImportFault(func() error {
		arrived <- struct{}{}
		select {
		case <-release:
			return nil
		case <-time.After(5 * time.Second):
			return errors.New("the other commit did not reach its inserted rows")
		}
	})
	t.Cleanup(func() { files.SetPortableImportFault(nil) })
	type outcome struct {
		result portabledocumentcommit.Result
		err    error
	}
	done := make(chan outcome, 2)
	for _, req := range []portabledocumentcommit.Request{first, second} {
		go func(req portabledocumentcommit.Request) {
			result, err := w.commit.Commit(context.Background(), w.admin, req)
			done <- outcome{result, err}
		}(req)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("a commit did not insert its file before taking the authorization lock")
		}
	}
	close(release)
	results := make([]portabledocumentcommit.Result, 0, 2)
	for i := 0; i < 2; i++ {
		select {
		case got := <-done:
			if got.err != nil {
				t.Fatalf("overlapping commit: %v", got.err)
			}
			results = append(results, got.result)
		case <-time.After(5 * time.Second):
			t.Fatal("overlapping commit did not finish")
		}
	}
	if results[0].FileID == "" || results[0].FileID == results[1].FileID || results[0].Repeated || results[1].Repeated {
		t.Fatalf("results %+v %+v", results[0], results[1])
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != 2 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 2 {
		t.Fatal("overlapping commits did not store both originals")
	}
	seen := map[string]bool{}
	for _, got := range results {
		body := committedVersion(t, w, w.admin, got.FileID, got.VersionID)
		seen[body] = true
	}
	if !seen[originalBody] || !seen[secondBody] {
		t.Fatalf("stored bytes %+v", seen)
	}
}

func TestCommitConcurrentReplay(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	req := w.approve(t)
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]portabledocumentcommit.Result, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = w.commit.Commit(ctx, w.admin, req)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range errs {
		if errs[i] != nil {
			t.Fatalf("commit %d: %v", i, errs[i])
		}
	}
	if results[0].FileID == "" || results[0].FileID != results[1].FileID || results[0].SHA256 != results[1].SHA256 {
		t.Fatalf("results %+v %+v", results[0], results[1])
	}
	if count(t, w.pool, `SELECT count(*) FROM files`) != 1 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 1 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file' AND field = 'version'`) != 1 {
		t.Fatal("concurrent commit duplicated a row")
	}
	if committedVersion(t, w, w.admin, results[0].FileID, results[0].VersionID) != originalBody {
		t.Fatal("concurrent commit stored different bytes")
	}
}

type world struct {
	t        *testing.T
	env      *files.TestEnv
	pool     *sql.DB
	repo     *portableimport.Repository
	approval *portabledocumentapproval.Service
	commit   *portabledocumentcommit.Service
	source   *portablesource.Service
	ids      *identity.Service
	admin    domain.Principal
	install  string
	system   string
	dataset  string
	dir      string
	folder   domain.ID
	archive  []byte
}

// newWorld builds the synthetic firm. extra migrations, such as Doc Tender's,
// are applied with the core and files migrations.
func newWorld(t *testing.T, extra ...db.Migration) *world {
	t.Helper()
	return newSourceWorld(t, verifiedSys, verifiedSet, extra...)
}

// newSourceWorld is newWorld with the verified source system and dataset that
// the profile, evidence, archive, and approval name.
func newSourceWorld(t *testing.T, system, dataset string, extra ...db.Migration) *world {
	t.Helper()
	ctx := context.Background()
	env := files.OpenTestEnv(t, extra...)
	key := bytes.Repeat([]byte{7}, 32)
	dir := t.TempDir()
	repo, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := audit.New(audit.NewPostgres(env.Pool()), nil)
	if err != nil {
		t.Fatal(err)
	}
	users := pgDirectory{pool: env.Pool()}
	approval, err := portabledocumentapproval.New(repo, users, destinationGate{files: env.Service()}, rec)
	if err != nil {
		t.Fatal(err)
	}
	gate, err := portablesource.NewInstallGate(users, repo.InstallationID())
	if err != nil {
		t.Fatal(err)
	}
	source, err := portablesource.New(repo, gate, rec)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := portabledocumentcommit.New(repo, approval, env.Service())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.Pool().ExecContext(ctx, `ALTER TABLE users ADD COLUMN IF NOT EXISTS must_change_password INTEGER NOT NULL DEFAULT 0`); err != nil {
		t.Fatal(err)
	}
	folder, err := env.Service().CreateFolder(ctx, env.Admin(), env.OpenMatter(), "Imported", 0)
	if err != nil {
		t.Fatal(err)
	}
	raw := sourceArchiveFor(t, system, dataset, sourceFile, sourceVer, originalBody)
	reg, err := settings.New(settings.NewMemory(), quietSettings{})
	if err != nil {
		t.Fatal(err)
	}
	ids, err := identity.New(identity.Deps{
		Users: identity.NewPG(env.Pool()).Users(), Sessions: identity.NewPG(env.Pool()).Sessions(), Passwords: identity.NewPG(env.Pool()).Passwords(),
		TOTP: identity.NewPG(env.Pool()).TOTP(), Recovery: identity.NewPG(env.Pool()).Recovery(), Tokens: identity.NewPG(env.Pool()).Tokens(),
		Audit: rec, Settings: reg, Key: key, Now: env.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := &world{
		t: t, env: env, pool: env.Pool(), repo: repo, approval: approval, commit: writer, source: source, ids: ids,
		install: repo.InstallationID(), system: system, dataset: dataset, dir: dir, folder: folder.ID, archive: raw,
	}
	// The administrator signs in: every signed-in caller in these tests holds
	// a real browser session row, as a request from the browser does.
	w.admin = w.signIn(t, env.Admin())
	if err := source.RegisterProfile(ctx, w.admin, portableimport.Profile{FirmID: w.install, ID: profileID, Namespace: namespaceOK, SourceSystem: system, DatasetID: dataset}); err != nil {
		t.Fatal(err)
	}
	if err := source.RegisterEvidence(ctx, w.admin, sourceEvidenceAt(w.install, revCurrent, system, dataset)); err != nil {
		t.Fatal(err)
	}
	w.stage(t, "job-1", raw)
	return w
}

func (w *world) stage(t *testing.T, job string, raw []byte) {
	t.Helper()
	ctx := context.Background()
	scope := portableimport.Scope{Owner: w.install, Job: job}
	if _, err := w.repo.Stage(ctx, scope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	payload := sha256.Sum256([]byte(secretRaw))
	if err := w.source.RecordEvidenceReview(ctx, w.admin, portablesource.EvidenceReview{
		FirmID: w.install, ProfileID: profileID, JobID: job, ArchiveSHA256: hex.EncodeToString(sum[:]),
		Reference: evidenceRef, Revision: revCurrent, Namespace: namespaceOK, SourceSystem: w.system, DatasetID: w.dataset,
		PayloadSHA256: hex.EncodeToString(payload[:]),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.source.Confirm(ctx, w.admin, portablesource.Confirmation{FirmID: w.install, ProfileID: profileID, JobID: job, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); err != nil {
		t.Fatal(err)
	}
}

func (w *world) stageReferenced(t *testing.T, job, reference string, raw []byte) {
	t.Helper()
	ctx := context.Background()
	scope := portableimport.Scope{Owner: w.install, Job: job}
	if _, err := w.repo.Stage(ctx, scope, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	payload := sha256.Sum256([]byte(secretRaw))
	if err := w.source.RecordEvidenceReview(ctx, w.admin, portablesource.EvidenceReview{
		FirmID: w.install, ProfileID: profileID, JobID: job, ArchiveSHA256: hex.EncodeToString(sum[:]),
		Reference: reference, Revision: revCurrent, Namespace: namespaceOK, SourceSystem: w.system, DatasetID: w.dataset,
		PayloadSHA256: hex.EncodeToString(payload[:]),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.source.Confirm(ctx, w.admin, portablesource.Confirmation{FirmID: w.install, ProfileID: profileID, JobID: job, EvidenceReference: reference, EvidenceRevision: revCurrent}); err != nil {
		t.Fatal(err)
	}
}

func (w *world) approve(t *testing.T) portabledocumentcommit.Request {
	t.Helper()
	ctx := context.Background()
	ask := portabledocumentapproval.Request{
		FirmID: w.install, JobID: "job-1", ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent,
		MatterID: string(w.env.OpenMatter()), FolderID: string(w.folder), DisplayName: displayName,
	}
	revision, err := w.approval.Revision(ctx, w.admin, ask)
	if err != nil {
		t.Fatal(err)
	}
	ask.Revision = revision
	if _, err := w.approval.Approve(ctx, w.admin, ask); err != nil {
		t.Fatal(err)
	}
	return portabledocumentcommit.Request{FirmID: w.install, JobID: "job-1", Revision: revision}
}

func (w *world) approveJob(t *testing.T, job, reference, name string) portabledocumentcommit.Request {
	t.Helper()
	ctx := context.Background()
	ask := portabledocumentapproval.Request{
		FirmID: w.install, JobID: job, ProfileID: profileID, EvidenceReference: reference, EvidenceRevision: revCurrent,
		MatterID: string(w.env.OpenMatter()), FolderID: string(w.folder), DisplayName: name,
	}
	revision, err := w.approval.Revision(ctx, w.admin, ask)
	if err != nil {
		t.Fatal(err)
	}
	ask.Revision = revision
	if _, err := w.approval.Approve(ctx, w.admin, ask); err != nil {
		t.Fatal(err)
	}
	return portabledocumentcommit.Request{FirmID: w.install, JobID: job, Revision: revision}
}

func (w *world) replayBody(caller domain.Principal, body string) files.PortableOriginal {
	in := w.replayOriginal(caller)
	sum := sha256.Sum256([]byte(body))
	in.Size = int64(len(body))
	in.SHA256 = hex.EncodeToString(sum[:])
	return in
}

// replayOriginal is the approved original as the commit hands it to the file
// service, with a BeforeCommit that decides the destination's placement the
// way the commit does: the folder's row locked and read. The caller is the
// principal the import runs as; like the commit, the callback reads neither
// the caller's nor the approver's user row.
func (w *world) replayOriginal(_ domain.Principal) files.PortableOriginal {
	archive := sha256.Sum256(w.archive)
	body := sha256.Sum256([]byte(originalBody))
	matter := w.env.OpenMatter()
	folder := w.folder
	svc := w.env.Service()
	return files.PortableOriginal{
		Name: displayName, MatterID: matter, FolderID: folder, MediaType: "application/pdf",
		Size: int64(len(originalBody)), SHA256: hex.EncodeToString(body[:]),
		InstallationID: w.install, SourceSystem: w.system, DatasetID: w.dataset,
		SourceFileID: sourceFile, SourceVersionID: sourceVer, ArchiveSHA256: hex.EncodeToString(archive[:]),
		BeforeCommit: func(ctx context.Context) error {
			placed, err := svc.LockPortableDestination(ctx, matter, folder)
			if err != nil {
				return err
			}
			if !placed {
				return portabledocumentapproval.Denial{Reason: portabledocumentapproval.ReasonRejected}
			}
			return nil
		},
	}
}

func approvalFrom(w *world, req portabledocumentcommit.Request) portabledocumentapproval.Request {
	return portabledocumentapproval.Request{
		FirmID: req.FirmID, JobID: req.JobID, ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent,
		MatterID: string(w.env.OpenMatter()), FolderID: string(w.folder), DisplayName: displayName, Revision: req.Revision,
	}
}

type pgDirectory struct {
	pool *sql.DB
}

func (d pgDirectory) Get(ctx context.Context, id domain.ID) (domain.User, error) {
	var row domain.User
	var got, createdBy string
	var created, updated int64
	var active, mustChange int
	err := audit.Conn(ctx, d.pool).QueryRowContext(ctx, `SELECT id, created_at, updated_at, created_by, name, email, roles, active, must_change_password, default_hourly_rate_cents FROM users WHERE id = $1`, string(id)).
		Scan(&got, &created, &updated, &createdBy, &row.Name, &row.Email, &row.Roles, &active, &mustChange, &row.DefaultHourlyRateCents)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.User{}, repository.ErrNotFound
	}
	if err != nil {
		return domain.User{}, err
	}
	row.ID = domain.ID(got)
	row.CreatedBy = domain.ID(createdBy)
	row.Active = active == 1
	row.MustChangePassword = mustChange == 1
	return row, nil
}

type destinationGate struct {
	files *files.Service
}

func (g destinationGate) AuthorizeDestination(ctx context.Context, principal domain.Principal, matterID, folderID domain.ID) error {
	return g.files.AuthorizePortableDestination(ctx, principal, matterID, folderID)
}

// insertAdmin adds another active administrator and signs them in.
func (w *world) insertAdmin(t *testing.T) domain.Principal {
	t.Helper()
	id, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.pool.ExecContext(context.Background(), `INSERT INTO users (id, created_at, updated_at, created_by, name, email, roles, active, default_hourly_rate_cents, bar_number, bar_state)
		SELECT $1, created_at, updated_at, created_by, 'Other Admin', $2, roles, 1, default_hourly_rate_cents, '', '' FROM users WHERE id = $3`, string(id), string(id)+"@example.invalid", string(w.admin.UserID))
	if err != nil {
		t.Fatal(err)
	}
	return w.signIn(t, domain.Principal{UserID: id})
}

// signIn stores a browser session for user through the identity session
// store, as sign-in does, with the default eight hour lifetime measured on
// the file service's clock, and returns the principal identity's own session
// check gives for that cookie: the user's stored roles, the session id, and
// SourceUI.
func (w *world) signIn(t *testing.T, user domain.Principal) domain.Principal {
	t.Helper()
	p, _ := w.signInFor(t, user, 8*time.Hour, 8*time.Hour)
	return p
}

// signInFor is signIn with an explicit absolute and idle lifetime. It also
// returns the raw cookie value, so a test can ask identity whether the
// session is still live.
func (w *world) signInFor(t *testing.T, user domain.Principal, absolute, idle time.Duration) (domain.Principal, string) {
	t.Helper()
	ctx := context.Background()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	raw := hex.EncodeToString(secret)
	sum := sha256.Sum256([]byte(raw))
	id, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	now := w.env.Now().UTC()
	row := domain.Session{
		Meta:   domain.Meta{ID: id, CreatedAt: now, UpdatedAt: now, CreatedBy: user.UserID},
		UserID: user.UserID, TokenHash: "s:" + hex.EncodeToString(sum[:]),
		ExpiresAt: now.Add(absolute), IdleExpiresAt: now.Add(idle),
	}
	if err := identity.NewPG(w.pool).Sessions().Insert(ctx, row); err != nil {
		t.Fatal(err)
	}
	caller, err := w.ids.Recheck(ctx, identity.Presented{SessionToken: raw})
	if err != nil {
		t.Fatalf("the new session does not authenticate: %v", err)
	}
	if caller.Principal.SessionID != id || caller.Principal.UserID != user.UserID || caller.Principal.Source != domain.SourceUI {
		t.Fatalf("session principal %+v", caller.Principal)
	}
	return caller.Principal, raw
}

type quietSettings struct{}

func (quietSettings) SettingChanged(context.Context, settings.Change) error { return nil }

func evidenceAt(firm, revision string) portableimport.Evidence {
	return sourceEvidenceAt(firm, revision, verifiedSys, verifiedSet)
}

func sourceEvidenceAt(firm, revision, system, dataset string) portableimport.Evidence {
	return portableimport.Evidence{
		FirmID: firm, Reference: evidenceRef, Revision: revision, Namespace: namespaceOK,
		SourceSystem: system, DatasetID: dataset, Payload: []byte(secretRaw),
	}
}

func assertCommittedOriginal(t *testing.T, w *world, got portabledocumentcommit.Result) {
	t.Helper()
	ctx := context.Background()
	var name, source, origin, createdBy, folderID, matterID string
	var attorney, shared int
	var library bool
	var contact sql.NullString
	err := w.pool.QueryRowContext(ctx, `SELECT name, source, origin, attorney_only, shared_with_client, library, contact_id, created_by, folder, matter_id FROM files WHERE id = $1`, string(got.FileID)).
		Scan(&name, &source, &origin, &attorney, &shared, &library, &contact, &createdBy, &folderID, &matterID)
	if err != nil {
		t.Fatal(err)
	}
	if name != displayName || source != "importer" || origin != "firm" || attorney != 0 || shared != 0 || library || contact.Valid || createdBy != string(w.admin.UserID) || folderID != string(w.folder) || matterID != string(w.env.OpenMatter()) {
		t.Fatalf("file name=%s source=%s origin=%s flags=%d %d %t contact=%v by=%s folder=%s matter=%s", name, source, origin, attorney, shared, library, contact.Valid, createdBy, folderID, matterID)
	}
	var number int
	var digest, savedBy, how, media string
	var size int64
	if err := w.pool.QueryRowContext(ctx, `SELECT number, sha256, size_bytes, saved_by, how, media_type FROM file_versions WHERE id = $1`, string(got.VersionID)).Scan(&number, &digest, &size, &savedBy, &how, &media); err != nil {
		t.Fatal(err)
	}
	if number != 1 || digest != got.SHA256 || size != int64(len(originalBody)) || savedBy != string(w.admin.UserID) || how != "upload" || media != "application/pdf" {
		t.Fatalf("version %d %s %d %s %s %s", number, digest, size, savedBy, how, media)
	}
	var install, system, dataset, sourceFileID, sourceVersion, provSHA, provBy, provMatter, provFolder, provName, archive string
	var provNumber, provSize int64
	if err := w.pool.QueryRowContext(ctx, `SELECT installation_id, source_system, dataset_id, source_file_id, source_version_id, source_version_number, sha256, size_bytes, created_by, matter_id, folder_id, display_name, archive_sha256 FROM portable_document_provenance WHERE file_id = $1`, string(got.FileID)).
		Scan(&install, &system, &dataset, &sourceFileID, &sourceVersion, &provNumber, &provSHA, &provSize, &provBy, &provMatter, &provFolder, &provName, &archive); err != nil {
		t.Fatal(err)
	}
	if install != w.install || system != w.system || dataset != w.dataset || sourceFileID != sourceFile || sourceVersion != sourceVer || provNumber != 1 || provSHA != got.SHA256 || provSize != int64(len(originalBody)) || provBy != string(w.admin.UserID) || provMatter != string(w.env.OpenMatter()) || provFolder != string(w.folder) || provName != displayName || archive != commitSHA(w.archive) {
		t.Fatalf("provenance install=%s system=%s dataset=%s file=%s version=%s number=%d sha=%s size=%d by=%s matter=%s folder=%s name=%s archive=%s", install, system, dataset, sourceFileID, sourceVersion, provNumber, provSHA, provSize, provBy, provMatter, provFolder, provName, archive)
	}
	var auditActor, auditSource string
	if err := w.pool.QueryRowContext(ctx, `SELECT actor_id, source FROM audit_log WHERE entity = 'file' AND entity_id = $1 AND field = 'version'`, string(got.FileID)).Scan(&auditActor, &auditSource); err != nil {
		t.Fatal(err)
	}
	if auditActor != string(w.admin.UserID) || auditSource != string(w.admin.Source) {
		t.Fatalf("audit %s %s", auditActor, auditSource)
	}
	if committedVersion(t, w, w.admin, got.FileID, got.VersionID) != originalBody {
		t.Fatal("stored bytes differ")
	}
}

func assertNoFile(t *testing.T, w *world) {
	t.Helper()
	if count(t, w.pool, `SELECT count(*) FROM files`) != 0 || count(t, w.pool, `SELECT count(*) FROM portable_document_provenance`) != 0 || count(t, w.pool, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != 0 {
		t.Fatal("refused commit wrote a file, provenance row, or file audit")
	}
}

func committedVersion(t *testing.T, w *world, p domain.Principal, fileID, versionID domain.ID) string {
	t.Helper()
	d, err := w.env.Service().OpenVersion(context.Background(), p, fileID, versionID, false)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	body, err := io.ReadAll(d.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func waitForLock(t *testing.T, pool *sql.DB, queryLike string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var waiting bool
		err := pool.QueryRowContext(context.Background(), `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid() AND wait_event_type = 'Lock' AND query LIKE $1
		)`, queryLike).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("competing change did not wait on the authorization lock: %s", queryLike)
}

func count(t *testing.T, pool *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustCommitErr(t *testing.T, _ portabledocumentcommit.Result, err error) error {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	return err
}

func storedObjectPath(t *testing.T, root string, object domain.ID) string {
	t.Helper()
	var path string
	err := filepath.WalkDir(filepath.Join(root, "local"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == string(object) {
			path = p
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if path == "" {
		t.Fatalf("object %s is not stored", object)
	}
	return path
}

func removeStoredObject(t *testing.T, root string, object domain.ID) {
	t.Helper()
	if err := os.Remove(storedObjectPath(t, root, object)); err != nil {
		t.Fatal(err)
	}
}

func corruptStoredObject(t *testing.T, root string, object domain.ID) {
	t.Helper()
	path := storedObjectPath(t, root, object)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) == 0 {
		t.Fatal("stored object is empty")
	}
	body[0] ^= 0xff
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func storedObjects(t *testing.T, root string) int {
	t.Helper()
	n := 0
	err := filepath.WalkDir(filepath.Join(root, "local"), func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			n++
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func reason(t *testing.T, err error) string {
	t.Helper()
	var denial portabledocumentapproval.Denial
	if !errors.As(err, &denial) {
		t.Fatalf("not a denial: %v", err)
		return ""
	}
	return denial.Reason
}

func originalArchive(t *testing.T, body string) []byte {
	t.Helper()
	return originalArchiveFor(t, sourceFile, sourceVer, body)
}

func originalArchiveFor(t *testing.T, fileID, versionID, body string) []byte {
	t.Helper()
	return sourceArchiveFor(t, verifiedSys, verifiedSet, fileID, versionID, body)
}

// sourceArchiveFor is originalArchiveFor from the named source system and
// dataset.
func sourceArchiveFor(t *testing.T, system, dataset, fileID, versionID, body string) []byte {
	t.Helper()
	folder := `{"entity":"folders","id":"folder-1"}`
	streams := map[string]string{
		"matters":       `{"id":"matter-1"}`,
		"folders":       `{"id":"folder-1"}`,
		"files":         `{"id":"` + fileID + `","current_version":{"entity":"file_versions","id":"` + versionID + `"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":` + folder + `}`,
		"file_versions": versionLine(versionID, fileID, body),
	}
	return buildSourceArchive(t, system, dataset, streams, map[string]string{"documents/" + fileID + "/" + versionID + "/original": body})
}

func versionLine(id, fileID, body string) string {
	sum := sha256.Sum256([]byte(body))
	return fmt.Sprintf(`{"id":%q,"file":{"entity":"files","id":%q},"number":1,"media_type":"application/pdf","size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":false}`, id, fileID, len(body), hex.EncodeToString(sum[:]), savedAt)
}

func buildSourceArchive(t *testing.T, system, dataset string, streams, blobs map[string]string) []byte {
	t.Helper()
	names := make([]string, 0, len(streams))
	for name := range streams {
		names = append(names, name)
	}
	slices.Sort(names)
	entities := make([]string, 0, len(names))
	for _, name := range names {
		entities = append(entities, fmt.Sprintf(`{"name":%q,"count":1,"schema":"schemas/%s.schema.json"}`, name, name))
	}
	manifest := fmt.Sprintf(`{"format":"togavsu-portable-data","format_version":1,"export_id":"synthetic","application_version":"dev","created_at":%q,"completeness":"complete","source_system":%q,"source_dataset_id":%q,"entities":[%s]}`, savedAt, system, dataset, strings.Join(entities, ","))
	members := map[string]string{"manifest.json": manifest, "README.txt": "Synthetic archive"}
	for name, body := range streams {
		members["data/"+name+".jsonl"] = body + "\n"
		members["schemas/"+name+".schema.json"] = objectSchema
	}
	for name, body := range blobs {
		members[name] = body
	}
	order := make([]string, 0, len(members))
	for name := range members {
		order = append(order, name)
	}
	slices.Sort(order)
	var buffer bytes.Buffer
	var checksums strings.Builder
	archive := zip.NewWriter(&buffer)
	for _, name := range order {
		body := members[name]
		writer, err := archive.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, body); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(body))
		fmt.Fprintf(&checksums, "%x  %s\n", sum, name)
	}
	writer, err := archive.Create("checksums.sha256")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, checksums.String()); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func commitSHA(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func committedDiskObjects(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	info, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
		return nil
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func removeName(t *testing.T, root, name string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Name() != name {
			return nil
		}
		if os.Remove(path) == nil {
			found = true
		}
		return nil
	})
	return found
}

func nameExists(root, name string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && entry.Name() == name {
			found = true
		}
		return nil
	})
	return found
}
