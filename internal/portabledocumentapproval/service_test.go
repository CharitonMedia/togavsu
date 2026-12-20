package portabledocumentapproval

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

const (
	profileID    = "profile-1"
	namespaceOK  = "synthetic.namespace"
	evidenceRef  = "evidence-1"
	revCurrent   = "rev-2"
	revNext      = "rev-3"
	verifiedSys  = "verified-system-9f3c2a7b"
	verifiedSet  = "verified-dataset-9f3c2a7b"
	secretBody   = "Synthetic document body 9f3c2a7b"
	secretName   = "Synthetic-Letter-9f3c.pdf"
	secretRaw    = "raw-evidence-secret-9f3c2a7b"
	objectSchema = `{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`
	savedAt      = "2026-12-16T15:30:00Z"
)

func TestApproveBindsTheStagedOriginalAndDestination(t *testing.T) {
	ctx := context.Background()
	matter, folder := destID(t, 1), destID(t, 2)
	raw := originalArchive(t, secretBody, "folder-1")
	fx := newFixture(t, raw, matter, folder)
	req := fx.request()
	revision, err := fx.approval.Revision(ctx, fx.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Revision = revision
	if _, err := fx.approval.Approve(ctx, fx.admin, Request{FirmID: fx.install, JobID: fx.job, ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent, MatterID: matter, FolderID: folder, DisplayName: secretName}); !errors.Is(err, ErrRevisionRequired) {
		t.Fatalf("missing revision: %v", err)
	}
	granted, err := fx.approval.Approve(ctx, fx.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(secretBody))
	if granted.Revision != revision || granted.CommitAllowed || granted.DomainWrites != 0 {
		t.Fatalf("grant flags %+v", granted)
	}
	if granted.FirmID != fx.install || granted.JobID != fx.job || granted.ArchiveDigest == "" || granted.ProfileID != profileID {
		t.Fatalf("scope %+v", granted)
	}
	if granted.EvidenceReference != evidenceRef || granted.EvidenceRevision != revCurrent || granted.SourceSystem != verifiedSys || granted.DatasetID != verifiedSet {
		t.Fatalf("binding %+v", granted)
	}
	if granted.SourceFileID != "file-1" || granted.SourceVersionID != "ver-1" || granted.OriginalSHA256 != hex.EncodeToString(sum[:]) || granted.SizeBytes != uint64(len(secretBody)) || granted.MediaType != "application/pdf" {
		t.Fatalf("original %+v", granted)
	}
	if granted.MatterID != matter || granted.FolderID != folder || granted.DisplayName != secretName {
		t.Fatalf("destination %+v", granted)
	}
	again, err := fx.approval.Approve(ctx, fx.admin, req)
	if err != nil || again.Revision != granted.Revision || again.DomainWrites != 0 || again.CommitAllowed {
		t.Fatalf("retry %+v %v", again, err)
	}
	checked, err := fx.approval.Revalidate(ctx, fx.admin, req)
	if err != nil || checked.Revision != revision || checked.CommitAllowed || checked.DomainWrites != 0 || checked.OriginalSHA256 != granted.OriginalSHA256 {
		t.Fatalf("revalidate %+v %v", checked, err)
	}
	if fx.gate.writes != 0 || fx.gate.calls < 1 {
		t.Fatalf("destination gate calls=%d writes=%d", fx.gate.calls, fx.gate.writes)
	}
	preview, err := fx.repo.Resume(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || preview.CommitAllowed || preview.DomainWrites != 0 {
		t.Fatalf("preview %+v %v", preview, err)
	}
	if containsPlaintext(t, fx.dir, secretBody) || containsPlaintext(t, fx.dir, secretName) || containsPlaintext(t, fx.dir, secretRaw) {
		t.Fatal("staging kept the original, the display name, or the evidence")
	}
	for _, row := range fx.rows(t) {
		if row.Entity != auditEntity {
			continue
		}
		if strings.Contains(row.NewValue, secretName) || strings.Contains(row.NewValue, secretBody) || strings.Contains(row.NewValue, matter) || strings.Contains(row.Reason, secretName) {
			t.Fatalf("audit carried the document %+v", row)
		}
		trace := parseTrace(t, row.NewValue)
		if trace["revision"] != revision || trace["profile"] != profileID || trace["evidence"] != evidenceRef || trace["evidence_revision"] != revCurrent || trace["binding"] == "" {
			t.Fatalf("audit trace %+v", trace)
		}
	}
	if countField(t, fx, "approval_intent") != 1 || countField(t, fx, "approval_published") != 1 {
		t.Fatal("retry wrote another audit row")
	}
}

func TestReplayAfterReopenDoesNotDuplicateAudit(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	req := fx.request()
	revision, err := fx.approval.Revision(ctx, fx.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Revision = revision
	t.Cleanup(func() { portableimport.SetDocumentApprovalBarrier(nil) })
	portableimport.SetDocumentApprovalBarrier(func() error { return errors.New("stopped") })
	if _, err := fx.approval.Approve(ctx, fx.admin, req); err == nil || strings.Contains(err.Error(), secretName) || strings.Contains(err.Error(), secretBody) {
		t.Fatalf("barrier: %v", err)
	}
	other := testPrincipal(t, 11)
	fx.user(other, domain.RoleAdmin, true)
	if _, err := fx.approval.Approve(ctx, other, req); !errors.Is(err, ErrConflict) {
		t.Fatalf("other administrator: %v", err)
	}
	if _, ok, err := fx.repo.DocumentApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job}); err != nil || ok {
		t.Fatalf("published during barrier ok=%v err=%v", ok, err)
	}
	pendingVolume := t.TempDir()
	if err := os.CopyFS(pendingVolume, os.DirFS(fx.dir)); err != nil {
		t.Fatal(err)
	}
	portableimport.SetDocumentApprovalBarrier(nil)
	reopened, err := portableimport.OpenRepository(fx.dir, fx.key)
	if err != nil {
		t.Fatal(err)
	}
	fx.repo = reopened
	fx.approval = fx.service(t)
	granted, err := fx.approval.Approve(ctx, fx.admin, req)
	if err != nil || granted.Revision != revision || granted.DomainWrites != 0 || granted.CommitAllowed || granted.DisplayName != secretName {
		t.Fatalf("reopen %+v %v", granted, err)
	}
	if countField(t, fx, "approval_intent") != 1 || countField(t, fx, "approval_published") != 1 {
		t.Fatalf("intent %d published %d", countField(t, fx, "approval_intent"), countField(t, fx, "approval_published"))
	}
	retained, err := portableimport.OpenRepository(pendingVolume, fx.key)
	if err != nil {
		t.Fatal(err)
	}
	retained.SetDocumentApprovalAbandon(func(context.Context, portableimport.Scope, portableimport.DocumentApproval) error {
		return errors.New("a published approval cannot be abandoned")
	})
	resolved := func(ctx context.Context, intentID, outcomeID string) (bool, error) {
		intent, err := fx.audit.Get(ctx, domain.ID(intentID))
		if err != nil {
			return false, err
		}
		outcome, err := fx.audit.Get(ctx, domain.ID(outcomeID))
		return err == nil && intent.Field == "approval_intent" && outcome.Field == "approval_published" && intent.EntityID == outcome.EntityID, err
	}
	scope := portableimport.Scope{Owner: fx.install, Job: fx.job}
	if err := retained.CancelWithApprovalHistory(ctx, scope, resolved, nil); err != nil {
		t.Fatalf("cancel with a pending seal and a published audit outcome: %v", err)
	}
	if _, err := retained.Resume(ctx, scope); !errors.Is(err, portableimport.ErrCancelled) {
		t.Fatalf("retained upload remained active: %v", err)
	}
}

func TestRevokedPendingApproverCanBeReplaced(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	req := fx.request()
	revision, err := fx.approval.Revision(ctx, fx.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Revision = revision
	t.Cleanup(func() { portableimport.SetDocumentApprovalBarrier(nil) })
	portableimport.SetDocumentApprovalBarrier(func() error { return errors.New("stopped") })
	if _, err := fx.approval.Approve(ctx, fx.admin, req); err == nil {
		t.Fatal("first approval unexpectedly completed")
	}
	portableimport.SetDocumentApprovalBarrier(nil)
	fx.user(fx.admin, domain.RoleAdmin, false)
	other := testPrincipal(t, 12)
	fx.user(other, domain.RoleAdmin, true)
	fx.repo, err = portableimport.OpenRepository(fx.dir, fx.key)
	if err != nil {
		t.Fatal(err)
	}
	fx.approval = fx.service(t)
	granted, err := fx.approval.Approve(ctx, other, req)
	if err != nil || granted.Revision != revision || granted.CommitAllowed || granted.DomainWrites != 0 {
		t.Fatalf("replacement %+v %v", granted, err)
	}
	if countField(t, fx, "approval_intent") != 2 || countField(t, fx, "approval_abandoned") != 1 || countField(t, fx, "approval_published") != 1 {
		t.Fatalf("intent %d abandoned %d published %d", countField(t, fx, "approval_intent"), countField(t, fx, "approval_abandoned"), countField(t, fx, "approval_published"))
	}
}

func TestRevokedPublishedApproverNeedsAFreshApproval(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	req := fx.approve(t)
	other := testPrincipal(t, 13)
	fx.user(other, domain.RoleAdmin, true)
	staff := other
	staff.Roles = []domain.Role{domain.RoleStaff}
	if _, err := fx.approval.Approve(ctx, staff, req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("staff takeover: %v", err)
	}
	if _, err := fx.approval.Approve(ctx, other, req); !errors.Is(err, ErrConflict) {
		t.Fatalf("active approver: %v", err)
	}
	fx.deactivate(fx.admin.UserID)
	if _, err := fx.approval.Revalidate(ctx, other, req); !errors.Is(err, ErrStale) || strings.Contains(err.Error(), secretName) {
		t.Fatalf("commit after revoke: %v", err)
	}
	granted, err := fx.approval.Approve(ctx, other, req)
	if err != nil || granted.Revision != req.Revision || granted.CommitAllowed || granted.DomainWrites != none {
		t.Fatalf("fresh approval %+v %v", granted, err)
	}
	stored, ok, err := fx.repo.DocumentApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || !ok || stored.AdministratorID != string(other.UserID) || stored.Revision != req.Revision {
		t.Fatalf("replacement seal ok=%v admin=%s err=%v", ok, stored.AdministratorID, err)
	}
	if countField(t, fx, "approval_intent") != 2 || countField(t, fx, "approval_published") != 2 || countField(t, fx, "approval_abandoned") != none {
		t.Fatalf("history intent %d published %d abandoned %d", countField(t, fx, "approval_intent"), countField(t, fx, "approval_published"), countField(t, fx, "approval_abandoned"))
	}
	if !auditActor(t, fx, "approval_published", fx.admin.UserID) || !auditActor(t, fx, "approval_published", other.UserID) {
		t.Fatal("old publication was dropped or the replacement has no actor")
	}
	reopened, err := portableimport.OpenRepository(fx.dir, fx.key)
	if err != nil {
		t.Fatal(err)
	}
	fx.repo = reopened
	fx.approval = fx.service(t)
	checked, err := fx.approval.Revalidate(ctx, other, req)
	if err != nil || checked.Revision != req.Revision || checked.CommitAllowed || checked.DomainWrites != none {
		t.Fatalf("reopen %+v %v", checked, err)
	}
}

func TestChangedReviewAbandonsTheUnpublishedIntent(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	req := fx.request()
	revision, err := fx.approval.Revision(ctx, fx.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Revision = revision
	t.Cleanup(func() { portableimport.SetDocumentApprovalBarrier(nil) })
	portableimport.SetDocumentApprovalBarrier(func() error { return errors.New("stopped") })
	if _, err := fx.approval.Approve(ctx, fx.admin, req); err == nil {
		t.Fatal("first approval unexpectedly completed")
	}
	portableimport.SetDocumentApprovalBarrier(nil)
	changed := req
	changed.MatterID = destID(t, 3)
	changed.Revision = ""
	fresh, err := fx.approval.Revision(ctx, fx.admin, changed)
	if err != nil || fresh == revision {
		t.Fatalf("fresh %s err %v", fresh, err)
	}
	changed.Revision = fresh
	granted, err := fx.approval.Approve(ctx, fx.admin, changed)
	if err != nil || granted.Revision != fresh || granted.MatterID != changed.MatterID || granted.CommitAllowed {
		t.Fatalf("changed review %+v %v", granted, err)
	}
	if _, err := fx.approval.Approve(ctx, fx.admin, changed); err != nil {
		t.Fatal(err)
	}
	if countField(t, fx, "approval_abandoned") != 1 || countField(t, fx, "approval_intent") != 2 || countField(t, fx, "approval_published") != 1 {
		t.Fatalf("abandoned %d intent %d published %d", countField(t, fx, "approval_abandoned"), countField(t, fx, "approval_intent"), countField(t, fx, "approval_published"))
	}
}

func TestAbandonFailureKeepsThePendingSeal(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	wrap := &blockingRecorder{base: fx.audit}
	svc, err := New(fx.repo, fx.users, fx.gate, wrap)
	if err != nil {
		t.Fatal(err)
	}
	fx.approval = svc
	req := fx.request()
	revision, err := fx.approval.Revision(ctx, fx.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Revision = revision
	t.Cleanup(func() { portableimport.SetDocumentApprovalBarrier(nil) })
	portableimport.SetDocumentApprovalBarrier(func() error { return errors.New("stopped") })
	if _, err := fx.approval.Approve(ctx, fx.admin, req); err == nil {
		t.Fatal("first approval unexpectedly completed")
	}
	portableimport.SetDocumentApprovalBarrier(nil)
	wrap.blockAbandoned = true
	changed := req
	changed.MatterID = destID(t, 4)
	changed.Revision, err = fx.approval.Revision(ctx, fx.admin, changed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.approval.Approve(ctx, fx.admin, changed); err == nil || !namedFile(fx.dir, "document-approval.pending") {
		t.Fatalf("abandon failure err=%v pending=%v", err, namedFile(fx.dir, "document-approval.pending"))
	}
	if countField(t, fx, "approval_abandoned") != none {
		t.Fatal("failed abandon wrote a terminal row")
	}
	wrap.blockAbandoned = false
	if _, err := fx.approval.Approve(ctx, fx.admin, changed); err != nil {
		t.Fatal(err)
	}
	if countField(t, fx, "approval_abandoned") != 1 || countField(t, fx, "approval_published") != 1 || namedFile(fx.dir, "document-approval.pending") {
		t.Fatalf("retry abandoned %d published %d pending %v", countField(t, fx, "approval_abandoned"), countField(t, fx, "approval_published"), namedFile(fx.dir, "document-approval.pending"))
	}
}

func TestCancelAndCleanupAbandonAPendingIntent(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	interruptApproval(t, fx)
	scope := portableimport.Scope{Owner: fx.install, Job: fx.job}
	if err := fx.repo.Cancel(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if namedFile(fx.dir, "document-approval.pending") || countField(t, fx, "approval_abandoned") != 1 || countField(t, fx, "approval_published") != none {
		t.Fatalf("cancel abandoned %d published %d pending %v", countField(t, fx, "approval_abandoned"), countField(t, fx, "approval_published"), namedFile(fx.dir, "document-approval.pending"))
	}
	if err := fx.repo.Cancel(ctx, scope); err != nil || countField(t, fx, "approval_abandoned") != 1 {
		t.Fatalf("repeat cancel err=%v abandoned %d", err, countField(t, fx, "approval_abandoned"))
	}

	kept := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 5), destID(t, 6))
	wrap := &blockingRecorder{base: kept.audit}
	svc, err := New(kept.repo, kept.users, kept.gate, wrap)
	if err != nil {
		t.Fatal(err)
	}
	kept.approval = svc
	interruptApproval(t, kept)
	wrap.blockAbandoned = true
	if _, err := kept.repo.Cleanup(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if !namedFile(kept.dir, "document-approval.pending") || countField(t, kept, "approval_abandoned") != none {
		t.Fatal("cleanup discarded a pending intent whose outcome could not be recorded")
	}
	wrap.blockAbandoned = false
	result, err := kept.repo.Cleanup(ctx, time.Now().Add(time.Hour))
	if err != nil || result.RemovedJobs == none || namedFile(kept.dir, "document-approval.pending") || countField(t, kept, "approval_abandoned") != 1 {
		t.Fatalf("cleanup result %+v err=%v abandoned %d", result, err, countField(t, kept, "approval_abandoned"))
	}
}

func TestRecoverPublishedSealDoesNotAbandonIt(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	req := fx.approve(t)
	if !removeNamed(fx.dir, "document-approval.audited") {
		t.Fatal("audited stamp missing")
	}
	checked, err := fx.approval.Revalidate(ctx, fx.admin, req)
	if err != nil || checked.Revision != req.Revision || checked.CommitAllowed {
		t.Fatalf("recover %+v %v", checked, err)
	}
	if countField(t, fx, "approval_abandoned") != none || countField(t, fx, "approval_published") != 1 {
		t.Fatalf("abandoned %d published %d", countField(t, fx, "approval_abandoned"), countField(t, fx, "approval_published"))
	}
}

func TestCancelAfterRecoveringInterruptedDocumentApproval(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	recorder := &blockingRecorder{base: fx.audit, blockPublished: true}
	svc, err := New(fx.repo, fx.users, fx.gate, recorder)
	if err != nil {
		t.Fatal(err)
	}
	req := fx.request()
	req.Revision, err = svc.Revision(ctx, fx.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, fx.admin, req); err == nil {
		t.Fatal("fixture recorded the approval outcome despite the interrupted write")
	}
	scope := portableimport.Scope{Owner: fx.install, Job: fx.job}
	if _, found, err := fx.repo.DocumentApproval(ctx, scope); err != nil || !found {
		t.Fatalf("interruption did not retain a published seal: %v", err)
	}
	resolved := func(ctx context.Context, intentID, outcomeID string) (bool, error) {
		intent, err := fx.audit.Get(ctx, domain.ID(intentID))
		if err != nil {
			return false, err
		}
		outcome, err := fx.audit.Get(ctx, domain.ID(outcomeID))
		if errors.Is(err, repository.ErrNotFound) {
			return false, nil
		}
		return err == nil && intent.Field == "approval_intent" && outcome.Field == "approval_published" && intent.EntityID == outcome.EntityID, err
	}
	if err := fx.repo.CancelWithApprovalHistory(ctx, scope, resolved, nil); !errors.Is(err, portableimport.ErrDocumentApprovalAuditPending) {
		t.Fatalf("cancel before recovering the outcome: %v", err)
	}
	recorder.blockPublished = false
	if err := svc.RecoverPublishedOutcome(ctx, fx.admin, scope); err != nil {
		t.Fatalf("recover the document audit outcome: %v", err)
	}
	if err := fx.repo.CancelWithApprovalHistory(ctx, scope, resolved, nil); err != nil {
		t.Fatalf("cancel after recovering the outcome: %v", err)
	}
	if _, err := fx.repo.Resume(ctx, scope); !errors.Is(err, portableimport.ErrCancelled) {
		t.Fatalf("cancelled archive remained available: %v", err)
	}
}

func TestUnreadablePendingSealKeepsItsIntent(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	req := interruptForRetry(t, fx)
	path := pendingPath(t, fx.dir)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.approval.Approve(ctx, fx.admin, req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unreadable pending: %v", err)
	}
	if err := fx.repo.Cancel(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job}); err == nil {
		t.Fatal("cancel removed an unreadable pending seal")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("unreadable pending seal was replaced or removed")
	}
	if countField(t, fx, "approval_intent") != 1 || countField(t, fx, "approval_published") != none || countField(t, fx, "approval_abandoned") != none {
		t.Fatalf("audit changed intent %d published %d abandoned %d", countField(t, fx, "approval_intent"), countField(t, fx, "approval_published"), countField(t, fx, "approval_abandoned"))
	}
	granted, err := fx.approval.Approve(ctx, fx.admin, req)
	if err != nil || granted.Revision != req.Revision || granted.CommitAllowed || granted.DomainWrites != none {
		t.Fatalf("retry %+v %v", granted, err)
	}
	if countField(t, fx, "approval_intent") != 1 || countField(t, fx, "approval_published") != 1 || countField(t, fx, "approval_abandoned") != none {
		t.Fatalf("retry audit intent %d published %d abandoned %d", countField(t, fx, "approval_intent"), countField(t, fx, "approval_published"), countField(t, fx, "approval_abandoned"))
	}
}

func TestDamagedPendingSealIsNotDiscarded(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	req := interruptForRetry(t, fx)
	path := pendingPath(t, fx.dir)
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("damaged-pending-seal"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.approval.Approve(ctx, fx.admin, req); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("damaged pending: %v", err)
	}
	damaged, err := os.ReadFile(path)
	if err != nil || string(damaged) != "damaged-pending-seal" {
		t.Fatal("damaged pending seal was discarded")
	}
	if countField(t, fx, "approval_intent") != 1 || countField(t, fx, "approval_published") != none || countField(t, fx, "approval_abandoned") != none {
		t.Fatalf("damaged audit intent %d published %d abandoned %d", countField(t, fx, "approval_intent"), countField(t, fx, "approval_published"), countField(t, fx, "approval_abandoned"))
	}
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	granted, err := fx.approval.Approve(ctx, fx.admin, req)
	if err != nil || granted.Revision != req.Revision || granted.CommitAllowed {
		t.Fatalf("restored retry %+v %v", granted, err)
	}
	if countField(t, fx, "approval_intent") != 1 || countField(t, fx, "approval_published") != 1 || countField(t, fx, "approval_abandoned") != none {
		t.Fatalf("restored audit intent %d published %d abandoned %d", countField(t, fx, "approval_intent"), countField(t, fx, "approval_published"), countField(t, fx, "approval_abandoned"))
	}
}

func TestRefuseHeldUnsupportedAndUnbound(t *testing.T) {
	matter, folder := destID(t, 1), destID(t, 2)
	held := newFixture(t, heldArchive(t, secretBody), matter, folder)
	heldErr := mustErr(t, approveErr(t, held))
	if denialReason(t, heldErr) != ReasonHeld || strings.Contains(heldErr.Error(), secretBody) {
		t.Fatalf("held: %v", heldErr)
	}
	unsupported := newFixture(t, versionTwoArchive(t, secretBody), matter, "")
	unsupportedErr := mustErr(t, approveErr(t, unsupported))
	if denialReason(t, unsupportedErr) != ReasonRejected {
		t.Fatalf("version 2: %v", unsupportedErr)
	}
	unbound := unboundFixture(t, originalArchive(t, secretBody, ""), matter)
	unboundErr := mustErr(t, approveErr(t, unbound))
	if denialReason(t, unboundErr) != ReasonUnverified {
		t.Fatalf("unbound: %v", unboundErr)
	}
}

func TestAlteredArchiveAndDestinationAreRefused(t *testing.T) {
	ctx := context.Background()
	matter, folder := destID(t, 1), destID(t, 2)
	otherMatter := destID(t, 3)
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), matter, folder)
	req := fx.approve(t)
	changed := req
	changed.MatterID = otherMatter
	changed.Revision = ""
	fresh, err := fx.approval.Revision(ctx, fx.admin, changed)
	if err != nil || fresh == req.Revision {
		t.Fatalf("fresh revision %s err %v", fresh, err)
	}
	changed.Revision = fresh
	if _, err := fx.approval.Approve(ctx, fx.admin, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed destination: %v", err)
	}
	if _, err := fx.approval.Revalidate(ctx, fx.admin, req); err != nil {
		t.Fatalf("original destination: %v", err)
	}
	staleDest := req
	staleDest.MatterID = otherMatter
	if _, err := fx.approval.Revalidate(ctx, fx.admin, staleDest); !errors.Is(err, ErrStale) {
		t.Fatalf("stale destination: %v", err)
	}
	renamed := req
	renamed.DisplayName = "Other-Letter-9f3c.pdf"
	if _, err := fx.approval.Revalidate(ctx, fx.admin, renamed); !errors.Is(err, ErrStale) {
		t.Fatalf("stale name: %v", err)
	}
	raw := originalArchive(t, secretBody+"-altered", "folder-1")
	otherJob := "job-2"
	fx.stage(t, otherJob, raw)
	fx.review(t, otherJob, raw)
	if _, err := fx.source.Confirm(ctx, fx.admin, portablesource.Confirmation{FirmID: fx.install, ProfileID: profileID, JobID: otherJob, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); err != nil {
		t.Fatal(err)
	}
	other := req
	other.JobID = otherJob
	if _, err := fx.approval.Revalidate(ctx, fx.admin, other); !errors.Is(err, ErrDenied) && !errors.Is(err, ErrStale) {
		t.Fatalf("altered archive: %v", err)
	}
	other.Revision = ""
	otherRevision, err := fx.approval.Revision(ctx, fx.admin, other)
	if err != nil || otherRevision == req.Revision {
		t.Fatalf("altered revision %s err %v", otherRevision, err)
	}
}

func TestWrongOwnerAndRevokedAuthority(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, originalArchive(t, secretBody, "folder-1"), destID(t, 1), destID(t, 2))
	req := fx.approve(t)
	staff := fx.admin
	staff.Roles = []domain.Role{domain.RoleStaff}
	if _, err := fx.approval.Revalidate(ctx, staff, req); !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), secretName) {
		t.Fatalf("staff: %v", err)
	}
	wrong := req
	wrong.FirmID = "other-install"
	if _, err := fx.approval.Revalidate(ctx, fx.admin, wrong); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("wrong owner: %v", err)
	}
	missing := req
	missing.JobID = "job-missing"
	if _, err := fx.approval.Revalidate(ctx, fx.admin, missing); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing scope: %v", err)
	}
	fx.gate.denyMatter = req.MatterID
	fx.gate.deny = domain.NotFound("matter")
	if _, err := fx.approval.Revalidate(ctx, fx.admin, req); !errors.Is(err, ErrDenied) || denialReason(t, err) != ReasonUnauthorized || strings.Contains(err.Error(), req.MatterID) {
		t.Fatalf("wall: %v", err)
	}
	fx.gate.denyMatter = ""
	fx.gate.deny = nil
	other := testPrincipal(t, 9)
	fx.user(other, domain.RoleAdmin, true)
	if _, err := fx.approval.Revalidate(ctx, other, req); err != nil {
		t.Fatal(err)
	}
	fx.deactivate(fx.admin.UserID)
	if _, err := fx.approval.Revalidate(ctx, other, req); !errors.Is(err, ErrStale) {
		t.Fatalf("revoked approver: %v", err)
	}
	stored, ok, err := fx.repo.DocumentApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || !ok || stored.Revision != req.Revision || stored.DisplayName != secretName {
		t.Fatalf("seal changed ok=%v err=%v", ok, err)
	}
	next := evidenceAt(fx.install, revNext)
	fx.user(fx.admin, domain.RoleAdmin, true)
	if err := fx.source.RegisterEvidence(ctx, fx.admin, next); err != nil {
		t.Fatal(err)
	}
	fx.approval = fx.service(t)
	if _, err := fx.approval.Revalidate(ctx, fx.admin, req); !errors.Is(err, ErrStale) {
		t.Fatalf("changed evidence: %v", err)
	}
}

func TestApprovalDoesNotImportAFileWriter(t *testing.T) {
	file := token.NewFileSet()
	parsed, err := parser.ParseDir(file, ".", func(info os.FileInfo) bool {
		return !strings.HasSuffix(info.Name(), "_test.go")
	}, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range parsed {
		for name, astFile := range pkg.Files {
			for _, imported := range astFile.Imports {
				path, err := strconv.Unquote(imported.Path.Value)
				if err != nil {
					t.Fatal(err)
				}
				switch path {
				case "github.com/CharitonMedia/togavsu/internal/files",
					"github.com/CharitonMedia/togavsu/internal/practice",
					"github.com/CharitonMedia/togavsu/internal/core":
					t.Fatalf("%s imports %s", name, path)
				}
			}
		}
	}
	source, err := os.ReadFile("service.go")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(source, []byte("Import(")) || bytes.Contains(source, []byte("ImportPortableOriginal")) {
		t.Fatal("approval calls a file writer")
	}
}

type fixture struct {
	t        *testing.T
	repo     *portableimport.Repository
	key      []byte
	dir      string
	install  string
	job      string
	admin    domain.Principal
	users    *directory
	audit    *audit.Service
	mem      *audit.Memory
	source   *portablesource.Service
	approval *Service
	gate     *destGate
	matter   string
	folder   string
	confirm  bool
	archive  []byte
}

func newFixture(t *testing.T, raw []byte, matter, folder string) *fixture {
	t.Helper()
	fx := &fixture{t: t, matter: matter, folder: folder, confirm: true, archive: raw}
	return prepare(t, fx, raw)
}

func unboundFixture(t *testing.T, raw []byte, matter string) *fixture {
	t.Helper()
	fx := &fixture{t: t, matter: matter, confirm: false, archive: raw}
	return prepare(t, fx, raw)
}

func prepare(t *testing.T, fx *fixture, raw []byte) *fixture {
	t.Helper()
	key := bytes.Repeat([]byte{7}, 32)
	dir := t.TempDir()
	repo, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	mem := audit.NewMemory()
	rec, err := audit.New(mem, nil)
	if err != nil {
		t.Fatal(err)
	}
	admin := testPrincipal(t, 4)
	users := &directory{users: map[domain.ID]domain.User{}}
	gate := &destGate{}
	fx.repo, fx.key, fx.dir, fx.install, fx.job = repo, key, dir, repo.InstallationID(), "job-1"
	fx.admin, fx.users, fx.audit, fx.mem, fx.gate = admin, users, rec, mem, gate
	fx.user(admin, domain.RoleAdmin, true)
	sourceGate, err := portablesource.NewInstallGate(users, fx.install)
	if err != nil {
		t.Fatal(err)
	}
	source, err := portablesource.New(repo, sourceGate, rec)
	if err != nil {
		t.Fatal(err)
	}
	fx.source = source
	fx.approval = fx.service(t)
	if err := source.RegisterProfile(context.Background(), admin, portableimport.Profile{FirmID: fx.install, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	if err := source.RegisterEvidence(context.Background(), admin, evidenceAt(fx.install, revCurrent)); err != nil {
		t.Fatal(err)
	}
	fx.stage(t, fx.job, raw)
	if !fx.confirm {
		return fx
	}
	fx.review(t, fx.job, raw)
	if _, err := source.Confirm(context.Background(), admin, portablesource.Confirmation{FirmID: fx.install, ProfileID: profileID, JobID: fx.job, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); err != nil {
		t.Fatal(err)
	}
	return fx
}

func (fx *fixture) service(t *testing.T) *Service {
	t.Helper()
	svc, err := New(fx.repo, fx.users, fx.gate, fx.audit)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func (fx *fixture) request() Request {
	return Request{
		FirmID: fx.install, JobID: fx.job, ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent,
		MatterID: fx.matter, FolderID: fx.folder, DisplayName: secretName,
	}
}

func (fx *fixture) approve(t *testing.T) Request {
	t.Helper()
	req := fx.request()
	revision, err := fx.approval.Revision(context.Background(), fx.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Revision = revision
	if _, err := fx.approval.Approve(context.Background(), fx.admin, req); err != nil {
		t.Fatal(err)
	}
	return req
}

func approveErr(t *testing.T, fx *fixture) error {
	t.Helper()
	req := fx.request()
	revision, err := fx.approval.Revision(context.Background(), fx.admin, req)
	if err != nil {
		return err
	}
	req.Revision = revision
	_, err = fx.approval.Approve(context.Background(), fx.admin, req)
	return err
}

func (fx *fixture) stage(t *testing.T, job string, raw []byte) {
	t.Helper()
	if _, err := fx.repo.Stage(context.Background(), portableimport.Scope{Owner: fx.install, Job: job}, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
}

func (fx *fixture) review(t *testing.T, job string, raw []byte) {
	t.Helper()
	payload := sha256.Sum256([]byte(secretRaw))
	archiveSum := sha256.Sum256(raw)
	err := fx.source.RecordEvidenceReview(context.Background(), fx.admin, portablesource.EvidenceReview{
		FirmID: fx.install, ProfileID: profileID, JobID: job, ArchiveSHA256: hex.EncodeToString(archiveSum[:]),
		Reference: evidenceRef, Revision: revCurrent, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet,
		PayloadSHA256: hex.EncodeToString(payload[:]),
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (fx *fixture) user(principal domain.Principal, role domain.Role, active bool) {
	roles, err := domain.MarshalRoles([]domain.Role{role})
	if err != nil {
		fx.t.Fatal(err)
	}
	fx.users.mu.Lock()
	fx.users.users[principal.UserID] = domain.User{Meta: domain.Meta{ID: principal.UserID}, Roles: roles, Active: active}
	fx.users.mu.Unlock()
}

func (fx *fixture) deactivate(id domain.ID) {
	fx.users.mu.Lock()
	user := fx.users.users[id]
	user.Active = false
	fx.users.users[id] = user
	fx.users.mu.Unlock()
}

func (fx *fixture) rows(t *testing.T) []domain.AuditEntry {
	t.Helper()
	rows, err := fx.mem.Rows(context.Background(), audit.RowQuery{})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

type destGate struct {
	mu         sync.Mutex
	calls      int
	writes     int
	denyMatter string
	deny       error
}

func (g *destGate) AuthorizeDestination(_ context.Context, _ domain.Principal, matterID, _ domain.ID) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	if g.deny != nil && (g.denyMatter == "" || string(matterID) == g.denyMatter) {
		return g.deny
	}
	return nil
}

type directory struct {
	mu    sync.Mutex
	users map[domain.ID]domain.User
}

func (d *directory) Get(_ context.Context, id domain.ID) (domain.User, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	user, ok := d.users[id]
	if !ok {
		return domain.User{}, repository.ErrNotFound
	}
	return user, nil
}

func testPrincipal(t *testing.T, node uint16) domain.Principal {
	t.Helper()
	id, err := domain.ComposeV7(1_767_225_600_000, node, 5)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Principal{UserID: id, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
}

func destID(t *testing.T, n uint64) string {
	t.Helper()
	id, err := domain.ComposeV7(1_767_225_600_000, 1, n)
	if err != nil {
		t.Fatal(err)
	}
	return string(id)
}

func evidenceAt(firm, revision string) portableimport.Evidence {
	return portableimport.Evidence{
		FirmID: firm, Reference: evidenceRef, Revision: revision, Namespace: namespaceOK,
		SourceSystem: verifiedSys, DatasetID: verifiedSet, Payload: []byte(secretRaw),
	}
}

func originalArchive(t *testing.T, body, folder string) []byte {
	t.Helper()
	folderJSON := "null"
	streams := map[string]string{
		"matters":       `{"id":"matter-1"}`,
		"files":         fileLine("file-1", "ver-1", folderJSON),
		"file_versions": versionLine("ver-1", "file-1", 1, body),
	}
	blobs := map[string]string{"documents/file-1/ver-1/original": body}
	if folder != "" {
		folderJSON = `{"entity":"folders","id":"` + folder + `"}`
		streams["files"] = fileLine("file-1", "ver-1", folderJSON)
		streams["folders"] = `{"id":"` + folder + `"}`
	}
	return buildArchive(t, streams, blobs)
}

func heldArchive(t *testing.T, body string) []byte {
	t.Helper()
	return buildArchive(t, map[string]string{
		"matters":       `{"id":"matter-1"}`,
		"files":         `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":{"withheld":"outside_scope"}}`,
		"file_versions": versionLine("ver-1", "file-1", 1, body),
	}, map[string]string{"documents/file-1/ver-1/original": body})
}

func versionTwoArchive(t *testing.T, body string) []byte {
	t.Helper()
	return buildArchive(t, map[string]string{
		"matters":       `{"id":"matter-1"}`,
		"files":         fileLine("file-1", "ver-2", "null"),
		"file_versions": versionLine("ver-2", "file-1", 2, body),
	}, map[string]string{"documents/file-1/ver-2/original": body})
}

func fileLine(id, current, folder string) string {
	return `{"id":"` + id + `","current_version":{"entity":"file_versions","id":"` + current + `"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":` + folder + `}`
}

func versionLine(id, fileID string, number int, body string) string {
	sum := sha256.Sum256([]byte(body))
	return fmt.Sprintf(`{"id":%q,"file":{"entity":"files","id":%q},"number":%d,"media_type":"application/pdf","size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":false}`, id, fileID, number, len(body), hex.EncodeToString(sum[:]), savedAt)
}

func buildArchive(t *testing.T, streams, blobs map[string]string) []byte {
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
	manifest := fmt.Sprintf(`{"format":"togavsu-portable-data","format_version":1,"export_id":"synthetic","application_version":"dev","created_at":%q,"completeness":"complete","source_system":%q,"source_dataset_id":%q,"entities":[%s]}`, savedAt, verifiedSys, verifiedSet, strings.Join(entities, ","))
	members := map[string]string{
		"manifest.json": manifest,
		"README.txt":    "Synthetic archive",
	}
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

func containsPlaintext(t *testing.T, root, secret string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr == nil && bytes.Contains(raw, []byte(secret)) {
			found = true
		}
		return nil
	})
	return found
}

func mustErr(t *testing.T, err error) error {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error")
	}
	return err
}

func denialReason(t *testing.T, err error) string {
	t.Helper()
	var denial Denial
	if !errors.As(err, &denial) {
		t.Fatalf("not a denial: %v", err)
	}
	return denial.Reason
}

func parseTrace(t *testing.T, value string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, part := range strings.Fields(value) {
		key, val, ok := strings.Cut(part, "=")
		if !ok || key == "" || val == "" {
			t.Fatalf("trace part %q in %q", part, value)
		}
		out[key] = val
	}
	return out
}

func countField(t *testing.T, fx *fixture, field string) int {
	t.Helper()
	n := 0
	for _, row := range fx.rows(t) {
		if row.Entity == auditEntity && row.Field == field {
			n++
		}
	}
	return n
}

func interruptApproval(t *testing.T, fx *fixture) {
	t.Helper()
	_ = interruptForRetry(t, fx)
}

func interruptForRetry(t *testing.T, fx *fixture) Request {
	t.Helper()
	req := fx.request()
	revision, err := fx.approval.Revision(context.Background(), fx.admin, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Revision = revision
	t.Cleanup(func() { portableimport.SetDocumentApprovalBarrier(nil) })
	portableimport.SetDocumentApprovalBarrier(func() error { return errors.New("stopped") })
	if _, err := fx.approval.Approve(context.Background(), fx.admin, req); err == nil {
		t.Fatal("approval unexpectedly completed")
	}
	portableimport.SetDocumentApprovalBarrier(nil)
	return req
}

func pendingPath(t *testing.T, root string) string {
	t.Helper()
	var found string
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry != nil && entry.Name() == "document-approval.pending" {
			found = path
		}
		return nil
	})
	if found == "" {
		t.Fatal("pending seal missing")
	}
	return found
}

func namedFile(root, name string) bool {
	found := false
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry != nil && entry.Name() == name {
			found = true
		}
		return nil
	})
	return found
}

func removeNamed(root, name string) bool {
	removed := false
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry != nil && entry.Name() == name {
			if os.Remove(path) == nil {
				removed = true
			}
		}
		return nil
	})
	return removed
}

func auditActor(t *testing.T, fx *fixture, field string, actor domain.ID) bool {
	t.Helper()
	for _, row := range fx.rows(t) {
		if row.Entity == auditEntity && row.Field == field && row.ActorID == actor {
			return true
		}
	}
	return false
}

type blockingRecorder struct {
	base           Recorder
	blockAbandoned bool
	blockPublished bool
}

func (b *blockingRecorder) Get(ctx context.Context, id domain.ID) (domain.AuditEntry, error) {
	return b.base.Get(ctx, id)
}

func (b *blockingRecorder) Record(ctx context.Context, principal domain.Principal, change audit.Change) (domain.AuditEntry, error) {
	if b.blockAbandoned && change.Field == "approval_abandoned" {
		return domain.AuditEntry{}, errors.New("abandoned stopped")
	}
	if b.blockPublished && change.Field == "approval_published" {
		return domain.AuditEntry{}, errors.New("publication stopped after sealing")
	}
	return b.base.Record(ctx, principal, change)
}
