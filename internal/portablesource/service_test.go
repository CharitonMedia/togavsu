package portablesource

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

const (
	firmName    = "Synthetic Firm"
	otherFirm   = "Other Firm"
	profileID   = "profile-1"
	namespaceOK = "synthetic.namespace"
	namespaceNo = "other.namespace"
	evidenceRef = "evidence-1"
	revCurrent  = "rev-2"
	revOld      = "rev-1"
	revNext     = "rev-3"
	jobOne      = "job-1"
	jobTwo      = "job-2"
	rawEvidence = "raw-evidence-secret-9f3c2a7b"
	claimedSys  = "claimed-system"
	claimedSet  = "claimed-dataset"
	verifiedSys = "verified-system-9f3c2a7b"
	verifiedSet = "verified-dataset-9f3c2a7b"
)

func TestConfirmBindsDigestFromEvidence(t *testing.T) {
	ctx := context.Background()
	repo, _, dir := newRepo(t)
	rec := newAudit(t)
	svc, _ := newService(t, repo, firmName, rec.svc)
	admin := testAdmin(t)
	if err := svc.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	registerFixtureEvidence(t, svc, admin, evidence(revCurrent))
	raw := syntheticArchive(t, "export-1", verifiedSys, verifiedSet)
	stageJob(t, repo, firmName, jobOne, raw)
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	otherEvidence := evidence("rev-9")
	otherEvidence.Reference = "evidence-2"
	if err := svc.RegisterEvidence(ctx, admin, otherEvidence); err != nil {
		t.Fatal(err)
	}
	otherConfirm := confirm(jobOne, "rev-9")
	otherConfirm.EvidenceReference = otherEvidence.Reference
	_, revisionErr := svc.Confirm(ctx, admin, otherConfirm)
	_, foreignErr := svc.Confirm(ctx, admin, Confirmation{FirmID: otherFirm, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent})
	if !errors.Is(revisionErr, ErrUnavailable) || revisionErr.Error() != foreignErr.Error() || strings.Contains(revisionErr.Error(), rawEvidence) {
		t.Fatalf("revision %v foreign %v", revisionErr, foreignErr)
	}
	got, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	wantDigest := fmt.Sprintf("%x", sum)
	if got.ArchiveDigest != wantDigest || got.SourceSystem != verifiedSys || got.DatasetID != verifiedSet || got.AdministratorID != string(admin.UserID) {
		t.Fatalf("binding %+v", got)
	}
	if got.FirmID != firmName || got.ProfileID != profileID || got.Namespace != namespaceOK || got.EvidenceReference != evidenceRef || got.EvidenceRevision != revCurrent {
		t.Fatalf("binding %+v", got)
	}
	if got.SourceBinding != sourceBindingAssociated || got.Authorization != authorizationNotEvaluated || got.CommitAllowed || got.DomainWrites != 0 {
		t.Fatalf("closed flags %+v", got)
	}
	preview, err := repo.Resume(ctx, portableimport.Scope{Owner: firmName, Job: jobOne})
	if err != nil {
		t.Fatal(err)
	}
	if preview.SourceBinding != "unverified" || preview.CommitAllowed || preview.ClaimedSourceSystem != verifiedSys || preview.ClaimedSourceDatasetID != verifiedSet {
		t.Fatalf("preview stayed a claim: %+v", preview)
	}
	rows, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || !auditPair(rows, wantDigest) {
		t.Fatalf("audit %+v", rows)
	}
	if plaintext(t, dir, rawEvidence) || plaintext(t, dir, verifiedSys) || plaintext(t, dir, claimedSys) {
		t.Fatal("sealed directory contained evidence or source text")
	}
	other := syntheticArchive(t, "export-2", verifiedSys, verifiedSet)
	stageJob(t, repo, firmName, jobTwo, other)
	token := admin
	token.Source = domain.SourceAPIToken
	if _, err := svc.Confirm(ctx, token, confirm(jobTwo, revCurrent)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("review for the first upload authorized the second: %v", err)
	}
	reviewStagedEvidence(t, svc, admin, firmName, jobTwo, evidence(revCurrent))
	otherProfile := portableimport.Profile{FirmID: firmName, ID: "other-profile", Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}
	if err := svc.RegisterProfile(ctx, admin, otherProfile); err != nil {
		t.Fatal(err)
	}
	otherRequest := confirm(jobTwo, revCurrent)
	otherRequest.ProfileID = otherProfile.ID
	if _, err := svc.Confirm(ctx, token, otherRequest); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("review for the first profile authorized a different one: %v", err)
	}
	second, err := svc.Confirm(ctx, token, confirm(jobTwo, revCurrent))
	if err != nil {
		t.Fatal(err)
	}
	if second.ArchiveDigest == got.ArchiveDigest || second.JobID != jobTwo || second.CommitAllowed {
		t.Fatalf("second upload %+v", second)
	}
}

func TestConfirmRequiresManualReviewOfExactEvidence(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	rec := newAudit(t)
	svc, _ := newService(t, repo, firmName, rec.svc)
	admin := testAdmin(t)
	if err := svc.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	registered := evidence(revCurrent)
	if err := svc.RegisterEvidence(ctx, admin, registered); err != nil {
		t.Fatal(err)
	}
	raw := syntheticArchive(t, "export-1", verifiedSys, verifiedSet)
	stageJob(t, repo, firmName, jobOne, raw)
	request := confirm(jobOne, revCurrent)
	if _, err := svc.Confirm(ctx, admin, request); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("confirmation without review returned %v", err)
	}
	review := reviewFor(registered, profileID, jobOne, fmt.Sprintf("%x", sha256.Sum256(raw)))
	wrongArchive := review
	wrongArchive.ArchiveSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("different archive")))
	if err := svc.RecordEvidenceReview(ctx, admin, wrongArchive); !errors.Is(err, ErrMismatch) {
		t.Fatalf("review with wrong archive digest returned %v", err)
	}
	original := review
	review.PayloadSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("different source material")))
	if err := svc.RecordEvidenceReview(ctx, admin, review); !errors.Is(err, ErrMismatch) {
		t.Fatalf("mismatched review returned %v", err)
	}
	if err := svc.RecordEvidenceReview(ctx, admin, original); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Confirm(ctx, admin, request); err != nil {
		t.Fatal(err)
	}
	rows, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: "portable_import_evidence_review"})
	if err != nil || len(rows) != 1 || rows[0].ActorID != admin.UserID || rows[0].NewValue != revCurrent {
		t.Fatalf("review audit %+v: %v", rows, err)
	}
}

func TestConfirmRejectsConflictingArchiveOrProfileSource(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	rec := newAudit(t)
	svc, _ := newService(t, repo, firmName, rec.svc)
	admin := testAdmin(t)
	prepare(t, svc, admin)
	incompatible := evidence(revNext)
	incompatible.Reference = "other-reference"
	incompatible.DatasetID = claimedSet
	if err := svc.RegisterEvidence(ctx, admin, incompatible); err != nil {
		t.Fatal(err)
	}
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", claimedSys, claimedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	stageJob(t, repo, firmName, jobTwo, syntheticArchive(t, "export-2", verifiedSys, claimedSet))
	second := confirm(jobTwo, revNext)
	second.EvidenceReference = incompatible.Reference
	for _, req := range []Confirmation{confirm(jobOne, revCurrent), second} {
		if _, err := svc.Confirm(ctx, admin, req); !errors.Is(err, ErrMismatch) {
			t.Fatalf("%s confirmation returned %v, want source mismatch", req.JobID, err)
		}
	}
	rows, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity})
	if err != nil || len(rows) != 0 {
		t.Fatalf("mismatches produced association audit rows: %+v, %v", rows, err)
	}
}

func TestEvidenceNamespaceMismatchDoesNotReadTheArchive(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	counter := &digestCounter{Store: repo}
	svc, _ := newService(t, counter, firmName, newAudit(t).svc)
	admin := testAdmin(t)
	if err := svc.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	mismatched := evidence(revCurrent)
	mismatched.Namespace = namespaceNo
	if err := svc.RegisterEvidence(ctx, admin, mismatched); err != nil {
		t.Fatal(err)
	}
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	_, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent))
	if !errors.Is(err, ErrMismatch) || counter.n != 0 {
		t.Fatalf("err %v digest reads %d", err, counter.n)
	}
	if _, ok, readErr := repo.Association(ctx, portableimport.Scope{Owner: firmName, Job: jobOne}); readErr != nil || ok {
		t.Fatalf("association stored on mismatch ok %v err %v", ok, readErr)
	}
	if strings.Contains(err.Error(), namespaceNo) || strings.Contains(err.Error(), rawEvidence) {
		t.Fatal(err)
	}
}

func TestCrossScopeAndNonAdminRevealNothing(t *testing.T) {
	ctx := context.Background()
	admin := testAdmin(t)
	store := &touchStore{}
	gate := &allowFirm{firm: firmName}
	svc, err := New(store, gate, newAudit(t).svc)
	if err != nil {
		t.Fatal(err)
	}
	staff := admin
	staff.Roles = []domain.Role{domain.RoleStaff}
	module := admin
	module.Source = domain.SourceModule
	module.ModuleID = "synthetic-module"
	password := admin
	password.MustChangePassword = true
	for _, principal := range []domain.Principal{staff, module, password, {}} {
		_, err := svc.Confirm(ctx, principal, confirm(jobOne, revCurrent))
		if !errors.Is(err, ErrUnavailable) || store.n != 0 || gate.n != 0 {
			t.Fatalf("principal %+v err %v store %d gate %d", principal.Roles, err, store.n, gate.n)
		}
	}
	_, err = svc.Confirm(ctx, admin, Confirmation{FirmID: otherFirm, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent})
	if !errors.Is(err, ErrUnavailable) || store.n != 0 || gate.n != 1 {
		t.Fatalf("cross firm err %v store %d gate %d", err, store.n, gate.n)
	}
	if strings.Contains(err.Error(), otherFirm) || strings.Contains(err.Error(), rawEvidence) || strings.Contains(err.Error(), verifiedSet) {
		t.Fatal(err)
	}

	repo, _, _ := newRepo(t)
	live, _ := newService(t, repo, firmName, newAudit(t).svc)
	if err := live.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	registerFixtureEvidence(t, live, admin, evidence(revCurrent))
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	_, missing := live.Confirm(ctx, admin, confirm("missing-job", revCurrent))
	_, foreign := live.Confirm(ctx, admin, Confirmation{FirmID: otherFirm, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent})
	if !errors.Is(missing, ErrUnavailable) || !errors.Is(foreign, ErrUnavailable) || missing.Error() != foreign.Error() {
		t.Fatalf("missing %v foreign %v", missing, foreign)
	}
	if strings.Contains(missing.Error(), claimedSys) || strings.Contains(foreign.Error(), verifiedSys) {
		t.Fatal("denial included source text")
	}
}

func TestReplayAndReopenKeepTheAssociation(t *testing.T) {
	ctx := context.Background()
	repo, key, dir := newRepo(t)
	rec := newAudit(t)
	svc, _ := newService(t, repo, firmName, rec.svc)
	admin := testAdmin(t)
	prepare(t, svc, admin)
	raw := syntheticArchive(t, "export-1", verifiedSys, verifiedSet)
	stageJob(t, repo, firmName, jobOne, raw)
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	first, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent))
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent))
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("replay %+v want %+v", second, first)
	}
	rows, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity})
	if err != nil || len(rows) != 2 || !auditPair(rows, first.ArchiveDigest) {
		t.Fatalf("rows %+v err %v", rows, err)
	}
	reopened, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	withoutAudit, _ := newService(t, reopened, firmName, newAudit(t).svc)
	if _, err := withoutAudit.Recall(ctx, admin, firmName, jobOne); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("a retained seal without its audit intent was accepted: %v", err)
	}
	again, _ := newService(t, reopened, firmName, rec.svc)
	recalled, err := again.Recall(ctx, admin, firmName, jobOne)
	if err != nil {
		t.Fatal(err)
	}
	if recalled != first || recalled.CommitAllowed || recalled.DomainWrites != 0 {
		t.Fatalf("reopen %+v", recalled)
	}
}

func TestSupersededEvidenceAndConflictDoNotRelink(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	svc, _ := newService(t, repo, firmName, newAudit(t).svc)
	admin := testAdmin(t)
	if err := svc.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	registerFixtureEvidence(t, svc, admin, evidence(revOld))
	registerFixtureEvidence(t, svc, admin, evidence(revCurrent))
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revOld))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revOld)); !errors.Is(err, ErrSuperseded) {
		t.Fatal(err)
	}
	if _, ok, err := repo.Association(ctx, portableimport.Scope{Owner: firmName, Job: jobOne}); err != nil || ok {
		t.Fatalf("superseded wrote ok %v err %v", ok, err)
	}
	got, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent))
	if err != nil {
		t.Fatal(err)
	}
	other := testAdmin(t)
	otherID, err := domain.ComposeV7(1_767_225_600_000, 9, 9)
	if err != nil {
		t.Fatal(err)
	}
	other.UserID = otherID
	if _, err := svc.Confirm(ctx, other, confirm(jobOne, revCurrent)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	next := evidence(revNext)
	registerFixtureEvidence(t, svc, admin, next)
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, next)
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revNext)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	recalled, err := svc.Recall(ctx, admin, firmName, jobOne)
	if err != nil || recalled != got || recalled.EvidenceRevision != revCurrent {
		t.Fatalf("relinked %+v err %v", recalled, err)
	}
}

func TestRegistrationAuditsBeforePublicationAndDeduplicatesRetry(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	admin := testAdmin(t)
	profile := portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}
	broken, _ := newService(t, repo, firmName, failRecorder{})
	if err := broken.RegisterProfile(ctx, admin, profile); err == nil {
		t.Fatal("profile registration succeeded without audit")
	}
	if err := broken.RegisterEvidence(ctx, admin, evidence(revOld)); err == nil {
		t.Fatal("evidence registration succeeded without audit")
	}
	if _, ok, err := repo.Profile(ctx, firmName, profileID); err != nil || ok {
		t.Fatalf("profile became visible: found %v, err %v", ok, err)
	}
	if _, ok, err := repo.CurrentEvidenceRevision(ctx, firmName, evidenceRef); err != nil || ok {
		t.Fatalf("evidence became current: found %v, err %v", ok, err)
	}

	rec := newAudit(t)
	svc, _ := newService(t, repo, firmName, rec.svc)
	for attempt := 0; attempt < 2; attempt++ {
		if err := svc.RegisterProfile(ctx, admin, profile); err != nil {
			t.Fatal(err)
		}
		if err := svc.RegisterEvidence(ctx, admin, evidence(revOld)); err != nil {
			t.Fatal(err)
		}
	}
	registerFixtureEvidence(t, svc, admin, evidence(revCurrent))
	rows, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: "portable_import_evidence", Field: "registration_published"})
	if err != nil || len(rows) != 2 {
		t.Fatalf("evidence publication rows %+v, err %v", rows, err)
	}
	for _, row := range rows {
		if row.ActorID != admin.UserID || (row.NewValue == revCurrent && row.OldValue != revOld) ||
			strings.Contains(row.NewValue, rawEvidence) {
			t.Fatalf("incorrect evidence audit row: %+v", row)
		}
	}
	rows, err = rec.mem.Rows(ctx, audit.RowQuery{Entity: "portable_import_profile", Field: "registration_published"})
	if err != nil || len(rows) != 1 || rows[0].ActorID != admin.UserID {
		t.Fatalf("profile publication rows %+v, err %v", rows, err)
	}
}

func TestEvidenceOutcomeMustRecoverBeforeConfirmationOrSupersession(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	rec := newAudit(t)
	recorder := &outcomeGate{inner: rec.svc, field: "registration_published"}
	svc, _ := newService(t, repo, firmName, recorder)
	admin := testAdmin(t)
	if err := svc.RegisterEvidence(ctx, admin, evidence("revision\nsecond")); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("registration accepted a revision with a predecessor delimiter: %v", err)
	}
	if err := svc.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	recorder.fail = true
	if err := svc.RegisterEvidence(ctx, admin, evidence(revCurrent)); err == nil {
		t.Fatal("registration acknowledged the failed outcome")
	}
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("confirmation without the evidence outcome: %v", err)
	}
	if err := svc.RegisterEvidence(ctx, admin, evidence(revNext)); !errors.Is(err, ErrConflict) {
		t.Fatalf("supersession without the evidence outcome: %v", err)
	}
	if err := repo.CheckEvidenceReplacement(ctx, evidence(revNext)); !errors.Is(err, portableimport.ErrAssociationConflict) {
		t.Fatalf("peer publication preflight missed the pending primary outcome: %v", err)
	}
	recorder.fail = false
	registerFixtureEvidence(t, svc, admin, evidence(revCurrent))
	if err := repo.CheckEvidenceReplacement(ctx, evidence(revNext)); err != nil {
		t.Fatalf("peer publication still blocked after the exact retry: %v", err)
	}
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent)); err != nil {
		t.Fatal(err)
	}
	registerFixtureEvidence(t, svc, admin, evidence(revNext))
}

func TestAuditFailureLeavesNoAssociation(t *testing.T) {
	ctx := context.Background()
	repo, _, dir := newRepo(t)
	rec := newAudit(t)
	svc, _ := newService(t, repo, firmName, &outcomeGate{inner: rec.svc, fail: true, field: auditFieldIntent})
	admin := testAdmin(t)
	prepare(t, svc, admin)
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	_, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent))
	if err == nil || !strings.Contains(err.Error(), "audit failed") {
		t.Fatal(err)
	}
	if _, ok, readErr := repo.Association(ctx, portableimport.Scope{Owner: firmName, Job: jobOne}); readErr != nil || ok {
		t.Fatalf("stored ok %v err %v", ok, readErr)
	}
	if _, err := svc.Recall(ctx, admin, firmName, jobOne); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	if namedFile(t, dir, fileBindingName) {
		t.Fatal("audit failure published a binding")
	}
}

func TestPublicationFailureRecoversAcrossRestart(t *testing.T) {
	ctx := context.Background()
	repo, key, dir := newRepo(t)
	rec := newAudit(t)
	admin := testAdmin(t)
	svc, _ := newService(t, repo, firmName, rec.svc)
	prepare(t, svc, admin)
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	t.Cleanup(func() { portableimport.SetRecoveryBarriers(nil, nil) })
	portableimport.SetRecoveryBarriers(func() error { return errors.New("publish stopped") }, nil)
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent)); err == nil || !strings.Contains(err.Error(), "publish stopped") {
		t.Fatal(err)
	}
	rows, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity})
	if err != nil || len(rows) != 1 || rows[0].Field != auditFieldIntent || !strings.Contains(rows[0].NewValue, "outcome=intent") || strings.Contains(rows[0].NewValue, rawEvidence) {
		t.Fatalf("intent %+v err %v", rows, err)
	}
	intentID := rows[0].ID
	intentValue := rows[0].NewValue
	if _, err := svc.Recall(ctx, admin, firmName, jobOne); err == nil {
		t.Fatal("recall acknowledged an unpublished association")
	}
	if namedFile(t, dir, fileBindingName) || !namedFile(t, dir, filePendingName) {
		t.Fatal("pending operation was dropped or published")
	}
	portableimport.SetRecoveryBarriers(nil, nil)
	reopened, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := newService(t, reopened, firmName, rec.svc)
	recoveryAdmin := admin
	recoveryAdmin.UserID, err = domain.ComposeV7(1_767_225_600_000, 4, 6)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.Confirm(ctx, recoveryAdmin, confirm(jobOne, revCurrent)); !errors.Is(err, ErrConflict) {
		t.Fatalf("ordinary confirmation took over a pending job: %v", err)
	}
	if _, err := again.TakeOverConfirmation(ctx, recoveryAdmin, confirm(jobOne, revCurrent)); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("another administrator was approved without a job grant: %v", err)
	}
	got, err := again.Confirm(ctx, admin, confirm(jobOne, revCurrent))
	if err != nil || got.CommitAllowed || got.EvidenceRevision != revCurrent || got.AdministratorID != string(admin.UserID) {
		t.Fatalf("recovered %+v err %v", got, err)
	}
	rows, err = rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity})
	if err != nil || len(rows) != 2 || !auditPair(rows, got.ArchiveDigest) {
		t.Fatalf("recovered audit %+v err %v", rows, err)
	}
	for _, row := range rows {
		if row.ID == intentID && row.NewValue != intentValue {
			t.Fatalf("intent row changed: %s", row.NewValue)
		}
		if row.Field == auditFieldPublished && row.ActorID != admin.UserID {
			t.Fatalf("outcome attributed to %s, want %s", row.ActorID, admin.UserID)
		}
	}
	if _, err := again.Confirm(ctx, admin, confirm(jobOne, revCurrent)); err != nil {
		t.Fatal(err)
	}
	rows, err = rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity})
	if err != nil || len(rows) != 2 {
		t.Fatalf("retry wrote more audit rows: %+v err %v", rows, err)
	}
}

func TestConfirmationRechecksAdministratorBeforePublication(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	installID := repo.InstallationID()
	reviewer := testAdmin(t)
	confirmer := reviewer
	var err error
	confirmer.UserID, err = domain.ComposeV7(1_767_225_600_000, 4, 8)
	if err != nil {
		t.Fatal(err)
	}
	roles, err := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	users := &userMap{users: map[domain.ID]domain.User{
		reviewer.UserID:  {Meta: domain.Meta{ID: reviewer.UserID}, Roles: roles, Active: true},
		confirmer.UserID: {Meta: domain.Meta{ID: confirmer.UserID}, Roles: roles, Active: true},
	}}
	gate, err := NewInstallGate(users, installID)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(repo, gate, newAudit(t).svc)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RegisterProfile(ctx, reviewer, portableimport.Profile{
		FirmID: installID, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet,
	}); err != nil {
		t.Fatal(err)
	}
	registered := evidence(revCurrent)
	registered.FirmID = installID
	registerFixtureEvidence(t, svc, reviewer, registered)
	stageJob(t, repo, installID, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, reviewer, installID, jobOne, registered)
	t.Cleanup(func() { portableimport.SetRecoveryBarriers(nil, nil) })
	paused := false
	portableimport.SetRecoveryBarriers(func() error {
		paused = true
		user := users.users[confirmer.UserID]
		user.Active = false
		users.users[confirmer.UserID] = user
		return nil
	}, nil)
	request := Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}
	if _, err := svc.Confirm(ctx, confirmer, request); !errors.Is(err, ErrUnavailable) || !paused {
		t.Fatalf("confirmation paused %v, returned %v", paused, err)
	}
	if _, ok, err := repo.Association(ctx, portableimport.Scope{Owner: installID, Job: jobOne}); err != nil || ok {
		t.Fatalf("revoked administrator published a binding: found %v, err %v", ok, err)
	}
}

func TestDemotedReviewerDoesNotAuthorizeAnotherAdministrator(t *testing.T) {
	ctx := context.Background()
	repo, key, dir := newRepo(t)
	installID := repo.InstallationID()
	rec := newAudit(t)
	reviewer := testAdmin(t)
	confirmer := reviewer
	var err error
	confirmer.UserID, err = domain.ComposeV7(1_767_225_600_000, 4, 11)
	if err != nil {
		t.Fatal(err)
	}
	adminRoles, err := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	staffRoles, err := domain.MarshalRoles([]domain.Role{domain.RoleStaff})
	if err != nil {
		t.Fatal(err)
	}
	users := &userMap{users: map[domain.ID]domain.User{
		reviewer.UserID:  {Meta: domain.Meta{ID: reviewer.UserID}, Roles: adminRoles, Active: true},
		confirmer.UserID: {Meta: domain.Meta{ID: confirmer.UserID}, Roles: adminRoles, Active: true},
	}}
	gate, err := NewInstallGate(users, installID)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(repo, gate, rec.svc)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RegisterProfile(ctx, reviewer, portableimport.Profile{
		FirmID: installID, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet,
	}); err != nil {
		t.Fatal(err)
	}
	registered := evidence(revCurrent)
	registered.FirmID = installID
	registerFixtureEvidence(t, svc, reviewer, registered)
	stageJob(t, repo, installID, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	stageJob(t, repo, installID, jobTwo, syntheticArchive(t, "export-2", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, reviewer, installID, jobOne, registered)
	original, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: "portable_import_evidence_review"})
	if err != nil || len(original) != 1 || original[0].ActorID != reviewer.UserID {
		t.Fatalf("review audit %+v err %v", original, err)
	}
	request := Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}
	demoted := users.users[reviewer.UserID]
	demoted.Roles = staffRoles
	users.users[reviewer.UserID] = demoted
	if _, err := svc.Confirm(ctx, confirmer, request); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("demoted reviewer authorized another administrator: %v", err)
	}
	disabled := demoted
	disabled.Roles = adminRoles
	disabled.Active = false
	users.users[reviewer.UserID] = disabled
	reopened, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	again, err := New(reopened, gate, rec.svc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := again.Confirm(ctx, confirmer, request); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("disabled reviewer authorized confirmation after reopen: %v", err)
	}
	if _, ok, err := reopened.Association(ctx, portableimport.Scope{Owner: installID, Job: jobOne}); err != nil || ok {
		t.Fatalf("revoked review published a binding: found %v, err %v", ok, err)
	}
	reviewStagedEvidence(t, again, confirmer, installID, jobOne, registered)
	reviews, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: "portable_import_evidence_review"})
	if err != nil || len(reviews) != 2 {
		t.Fatalf("fresh review rewrote history: %+v err %v", reviews, err)
	}
	kept := false
	for _, row := range reviews {
		if row.ID == original[0].ID && row.ActorID == reviewer.UserID && row.NewValue == original[0].NewValue {
			kept = true
		}
	}
	if !kept {
		t.Fatalf("original review changed: %+v", reviews)
	}
	got, err := again.Confirm(ctx, confirmer, request)
	if err != nil || got.CommitAllowed || got.Authorization != authorizationNotEvaluated || got.EvidenceRevision != revCurrent {
		t.Fatalf("fresh review %+v err %v", got, err)
	}
	if _, err := again.Confirm(ctx, confirmer, Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobTwo, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("fresh review authorized a different upload: %v", err)
	}
	recalled, err := again.Recall(ctx, confirmer, installID, jobOne)
	if err != nil || recalled.ArchiveDigest != got.ArchiveDigest || recalled.CommitAllowed {
		t.Fatalf("completed binding changed %+v err %v", recalled, err)
	}
}

func TestTakeoverRechecksExactJobGrantBeforePublication(t *testing.T) {
	ctx := context.Background()
	repo, _, dir := newRepo(t)
	installID := repo.InstallationID()
	rec := newAudit(t)
	initiator := testAdmin(t)
	replacement := initiator
	var err error
	replacement.UserID, err = domain.ComposeV7(1_767_225_600_000, 4, 12)
	if err != nil {
		t.Fatal(err)
	}
	adminRoles, err := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	users := &userMap{users: map[domain.ID]domain.User{
		initiator.UserID:   {Meta: domain.Meta{ID: initiator.UserID}, Roles: adminRoles, Active: true},
		replacement.UserID: {Meta: domain.Meta{ID: replacement.UserID}, Roles: adminRoles, Active: true},
	}}
	gate, err := NewInstallGate(users, installID)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(repo, gate, rec.svc)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RegisterProfile(ctx, initiator, portableimport.Profile{
		FirmID: installID, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet,
	}); err != nil {
		t.Fatal(err)
	}
	registered := evidence(revCurrent)
	registered.FirmID = installID
	registerFixtureEvidence(t, svc, initiator, registered)
	stageJob(t, repo, installID, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, initiator, installID, jobOne, registered)
	attempt := 0
	closed := false
	t.Cleanup(func() { portableimport.SetRecoveryBarriers(nil, nil) })
	portableimport.SetRecoveryBarriers(func() error {
		attempt++
		if attempt == 1 {
			return errors.New("publish stopped")
		}
		closed = true
		return nil
	}, nil)
	request := Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}
	if _, err := svc.Confirm(ctx, initiator, request); err == nil || !strings.Contains(err.Error(), "publish stopped") {
		t.Fatal(err)
	}
	intent := auditFieldValues(t, rec.mem, auditFieldIntent)
	operationID := ""
	for _, part := range strings.Fields(intent) {
		if strings.HasPrefix(part, "operation=") {
			operationID = strings.TrimPrefix(part, "operation=")
		}
	}
	if operationID == "" {
		t.Fatal(intent)
	}
	grant := operationGrant{
		install: installID, owner: installID, job: jobOne, operation: operationID,
		actor: replacement.UserID, users: users, closed: &closed,
	}
	granted, err := New(repo, grant, rec.svc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := granted.TakeOverConfirmation(ctx, replacement, request); !errors.Is(err, ErrUnavailable) || !closed {
		t.Fatalf("takeover after the grant lapsed: closed %v err %v", closed, err)
	}
	if namedFile(t, dir, fileBindingName) || !namedFile(t, dir, filePendingName) {
		t.Fatal("lapsed takeover published or dropped the pending operation")
	}
	if auditFieldValues(t, rec.mem, auditFieldIntent) != intent {
		t.Fatal("intent row was rewritten")
	}
	if _, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity, Field: auditFieldPublished}); err != nil || auditCount(t, rec.mem, auditFieldPublished) != 0 {
		t.Fatal(err)
	}
}

func TestPendingTakeoverRequiresExplicitSameJobAuthority(t *testing.T) {
	ctx := context.Background()
	repo, key, dir := newRepo(t)
	installID := repo.InstallationID()
	rec := newAudit(t)
	initiator := testAdmin(t)
	replacement := initiator
	var err error
	replacement.UserID, err = domain.ComposeV7(1_767_225_600_000, 4, 8)
	if err != nil {
		t.Fatal(err)
	}
	staffID, err := domain.ComposeV7(1_767_225_600_000, 4, 9)
	if err != nil {
		t.Fatal(err)
	}
	adminRoles, err := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	staffRoles, err := domain.MarshalRoles([]domain.Role{domain.RoleStaff})
	if err != nil {
		t.Fatal(err)
	}
	users := &userMap{users: map[domain.ID]domain.User{
		initiator.UserID:   {Meta: domain.Meta{ID: initiator.UserID}, Roles: adminRoles, Active: true},
		replacement.UserID: {Meta: domain.Meta{ID: replacement.UserID}, Roles: adminRoles, Active: true},
		staffID:            {Meta: domain.Meta{ID: staffID}, Roles: staffRoles, Active: true},
	}}
	gate, err := NewInstallGate(users, installID)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := New(repo, gate, rec.svc)
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RegisterProfile(ctx, initiator, portableimport.Profile{FirmID: installID, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	registerFixtureEvidence(t, svc, initiator, portableimport.Evidence{
		FirmID: installID, Reference: evidenceRef, Revision: revCurrent, Namespace: namespaceOK,
		SourceSystem: verifiedSys, DatasetID: verifiedSet, Payload: []byte(rawEvidence),
	})
	stageJob(t, repo, installID, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, initiator, installID, jobOne, evidence(revCurrent))
	request := Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}
	if _, err := svc.TakeOverConfirmation(ctx, replacement, request); !errors.Is(err, ErrConflict) {
		t.Fatalf("takeover without a pending confirmation: %v", err)
	}
	t.Cleanup(func() { portableimport.SetRecoveryBarriers(nil, nil) })
	portableimport.SetRecoveryBarriers(func() error { return errors.New("publish stopped") }, nil)
	if _, err := svc.Confirm(ctx, initiator, Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); err == nil {
		t.Fatal("publish was acknowledged")
	}
	rows, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity})
	if err != nil || len(rows) != 1 || rows[0].ActorID != initiator.UserID || rows[0].Field != auditFieldIntent {
		t.Fatalf("intent %+v err %v", rows, err)
	}
	intentValue := rows[0].NewValue
	users.users[initiator.UserID] = domain.User{Meta: domain.Meta{ID: initiator.UserID}, Roles: adminRoles, Active: false}
	if _, err := svc.Confirm(ctx, initiator, Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("inactive initiator: %v", err)
	}
	staff := replacement
	staff.UserID = staffID
	staff.Roles = []domain.Role{domain.RoleStaff}
	if _, err := svc.TakeOverConfirmation(ctx, staff, request); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("staff: %v", err)
	}
	if _, err := svc.Confirm(ctx, replacement, Confirmation{FirmID: otherFirm, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("other firm: %v", err)
	}
	if namedFile(t, dir, fileBindingName) || !namedFile(t, dir, filePendingName) {
		t.Fatal("rejected takeover changed the pending operation")
	}
	closed, err := New(repo, nameGate{firm: installID}, rec.svc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := closed.TakeOverConfirmation(ctx, replacement, Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("takeover without explicit job authority: %v", err)
	}
	portableimport.SetRecoveryBarriers(nil, nil)
	reopened, err := portableimport.OpenRepository(dir, key)
	if err != nil || reopened.InstallationID() != installID {
		t.Fatalf("reopen id %q err %v", reopened.InstallationID(), err)
	}
	ordinary, err := New(reopened, gate, rec.svc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ordinary.TakeOverConfirmation(ctx, replacement, Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("ordinary administrator took over the job: %v", err)
	}
	operationID := ""
	for _, part := range strings.Fields(intentValue) {
		if strings.HasPrefix(part, "operation=") {
			operationID = strings.TrimPrefix(part, "operation=")
		}
	}
	if operationID == "" {
		t.Fatal("intent did not name the pending operation")
	}
	granted, err := New(reopened, operationGrant{
		install: installID, owner: installID, job: jobOne, operation: operationID, actor: replacement.UserID, users: users,
	}, rec.svc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := granted.TakeOverConfirmation(ctx, replacement, request); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("takeover accepted a review from the revoked administrator: %v", err)
	}
	reviewStagedEvidence(t, granted, replacement, installID, jobOne, evidence(revCurrent))
	got, err := granted.TakeOverConfirmation(ctx, replacement, Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent})
	if err != nil || got.CommitAllowed || got.AdministratorID != string(initiator.UserID) || got.FirmID != installID {
		t.Fatalf("recovered %+v err %v", got, err)
	}
	published := readNamed(t, dir, fileBindingName)
	rows, err = rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity})
	if err != nil || len(rows) != 2 {
		t.Fatalf("audit %+v err %v", rows, err)
	}
	for _, row := range rows {
		if row.Field == auditFieldIntent && (row.ActorID != initiator.UserID || row.NewValue != intentValue) {
			t.Fatalf("intent changed: actor %s value %s", row.ActorID, row.NewValue)
		}
		if row.Field == auditFieldPublished && row.ActorID != replacement.UserID {
			t.Fatalf("recovery actor %s", row.ActorID)
		}
	}
	if _, err := granted.Confirm(ctx, replacement, Confirmation{FirmID: installID, ProfileID: profileID, JobID: jobOne, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent}); !errors.Is(err, ErrConflict) {
		t.Fatalf("published binding changed: %v", err)
	}
	if !bytes.Equal(published, readNamed(t, dir, fileBindingName)) {
		t.Fatal("published bytes changed")
	}
}

func TestInstallGateMatchesFirmBeforeUserLookup(t *testing.T) {
	ctx := context.Background()
	admin := testAdmin(t)
	roles, err := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	spy := &userSpy{user: domain.User{Meta: domain.Meta{ID: admin.UserID}, Roles: roles, Active: true}}
	const installID = "0123456789abcdef0123456789abcdef"
	gate, err := NewInstallGate(spy, installID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewInstallGate(nil, installID); err == nil {
		t.Fatal("missing user directory was accepted")
	}
	if _, err := NewInstallGate(spy, ""); err == nil {
		t.Fatal("empty installation identity was accepted")
	}
	if _, err := NewInstallGate(spy, "Renamed Firm"); err == nil {
		t.Fatal("firm display name was accepted as the installation identity")
	}
	if err := gate.Allows(ctx, admin, otherFirm); !errors.Is(err, ErrUnavailable) || spy.calls != 0 {
		t.Fatalf("err %v calls %d", err, spy.calls)
	}
	if err := gate.Allows(ctx, admin, installID); err != nil || spy.calls != 1 {
		t.Fatalf("err %v calls %d", err, spy.calls)
	}
	takeover, ok := gate.(interface {
		AllowsTakeover(context.Context, domain.Principal, string, string, string, string) error
	})
	if !ok {
		t.Fatal("installation gate does not expose takeover")
	}
	if err := takeover.AllowsTakeover(ctx, admin, installID, installID, jobOne, "operation"); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
	spy.user.Active = false
	if err := gate.Allows(ctx, admin, installID); !errors.Is(err, ErrUnavailable) {
		t.Fatal(err)
	}
}

func TestConfirmationCarriesNoProvenanceInputs(t *testing.T) {
	if _, err := New(nil, nil, nil); err == nil {
		t.Fatal("missing audit and firm access were accepted")
	}
	fields := map[string]bool{}
	typ := reflect.TypeOf(Confirmation{})
	for i := 0; i < typ.NumField(); i++ {
		fields[typ.Field(i).Name] = true
	}
	for _, name := range []string{"FirmID", "ProfileID", "JobID", "EvidenceReference", "EvidenceRevision"} {
		if !fields[name] {
			t.Fatalf("missing %s", name)
		}
		delete(fields, name)
	}
	if len(fields) != 0 {
		t.Fatalf("confirmation accepts %v", fields)
	}
}

func TestConcurrentRegistrationWaitsForTheEvidenceLock(t *testing.T) {
	ctx := context.Background()
	repo, key, dir := newRepo(t)
	rec := newAudit(t)
	admin := testAdmin(t)
	svc, _ := newService(t, repo, firmName, rec.svc)
	if err := svc.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	registerFixtureEvidence(t, svc, admin, evidence(revOld))
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revOld))
	reopened, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := newService(t, reopened, firmName, rec.svc)
	held := make(chan struct{})
	release := make(chan struct{})
	var holdOnce sync.Once
	var releaseOnce sync.Once
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		portableimport.SetRecoveryBarriers(nil, nil)
	})
	portableimport.SetRecoveryBarriers(func() error {
		holdOnce.Do(func() { close(held) })
		<-release
		return nil
	}, nil)
	confirmDone := make(chan error, 1)
	go func() {
		_, err := svc.Confirm(ctx, admin, confirm(jobOne, revOld))
		confirmDone <- err
	}()
	<-held
	registerDone := make(chan error, 1)
	go func() {
		registerDone <- other.RegisterEvidence(ctx, admin, evidence(revCurrent))
	}()
	select {
	case err := <-registerDone:
		t.Fatalf("registration proceeded while confirmation held the evidence lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-confirmDone; err != nil {
		t.Fatal(err)
	}
	if err := <-registerDone; err != nil {
		t.Fatal(err)
	}
	got, err := svc.Recall(ctx, admin, firmName, jobOne)
	if err != nil || got.EvidenceRevision != revOld || got.CommitAllowed {
		t.Fatalf("binding %+v err %v", got, err)
	}
	current, ok, err := reopened.CurrentEvidenceRevision(ctx, firmName, evidenceRef)
	if err != nil || !ok || current != revCurrent {
		t.Fatalf("current %s ok %v err %v", current, ok, err)
	}
}

func TestConfirmRejectsRevisionAdvancedBeforePublication(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	admin := testAdmin(t)
	svc, _ := newService(t, repo, firmName, newAudit(t).svc)
	if err := svc.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	registerFixtureEvidence(t, svc, admin, evidence(revOld))
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revOld))
	held := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		portableimport.SetRecoveryBarriers(nil, nil)
	})
	portableimport.SetRecoveryBarriers(nil, func() error {
		close(held)
		<-release
		return nil
	})
	registerDone := make(chan error, 1)
	go func() {
		registerDone <- svc.RegisterEvidence(ctx, admin, evidence(revCurrent))
	}()
	<-held
	confirmDone := make(chan error, 1)
	go func() {
		_, err := svc.Confirm(ctx, admin, confirm(jobOne, revOld))
		confirmDone <- err
	}()
	select {
	case err := <-confirmDone:
		t.Fatalf("confirmation proceeded while registration held the evidence lock: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(release) })
	if err := <-registerDone; err != nil {
		t.Fatal(err)
	}
	if err := <-confirmDone; !errors.Is(err, ErrSuperseded) {
		t.Fatal(err)
	}
	if _, ok, err := repo.Association(ctx, portableimport.Scope{Owner: firmName, Job: jobOne}); err != nil || ok {
		t.Fatalf("superseded confirmation stored ok %v err %v", ok, err)
	}
}

func TestInterruptedRegistrationRetriesAcrossRestart(t *testing.T) {
	ctx := context.Background()
	repo, key, dir := newRepo(t)
	admin := testAdmin(t)
	svc, _ := newService(t, repo, firmName, newAudit(t).svc)
	if err := svc.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	registerFixtureEvidence(t, svc, admin, evidence(revOld))
	t.Cleanup(func() { portableimport.SetRecoveryBarriers(nil, nil) })
	portableimport.SetRecoveryBarriers(nil, func() error { return errors.New("current pointer stopped") })
	if err := svc.RegisterEvidence(ctx, admin, evidence(revCurrent)); err == nil || !strings.Contains(err.Error(), "current pointer stopped") {
		t.Fatal(err)
	}
	current, ok, err := repo.CurrentEvidenceRevision(ctx, firmName, evidenceRef)
	if err != nil || !ok || current != revOld {
		t.Fatalf("current %s ok %v err %v", current, ok, err)
	}
	portableimport.SetRecoveryBarriers(nil, nil)
	reopened, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := newService(t, reopened, firmName, newAudit(t).svc)
	registerFixtureEvidence(t, again, admin, evidence(revCurrent))
	current, ok, err = reopened.CurrentEvidenceRevision(ctx, firmName, evidenceRef)
	if err != nil || !ok || current != revCurrent {
		t.Fatalf("retried current %s ok %v err %v", current, ok, err)
	}
	if err := again.RegisterEvidence(ctx, admin, evidence(revOld)); !errors.Is(err, ErrSuperseded) {
		t.Fatal(err)
	}
	current, ok, err = reopened.CurrentEvidenceRevision(ctx, firmName, evidenceRef)
	if err != nil || !ok || current != revCurrent {
		t.Fatalf("superseded retry moved current to %s ok %v err %v", current, ok, err)
	}
}

func TestStalePendingIntentIsNotRewritten(t *testing.T) {
	ctx := context.Background()
	repo, key, dir := newRepo(t)
	rec := newAudit(t)
	admin := testAdmin(t)
	svc, _ := newService(t, repo, firmName, rec.svc)
	prepare(t, svc, admin)
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	t.Cleanup(func() { portableimport.SetRecoveryBarriers(nil, nil) })
	portableimport.SetRecoveryBarriers(func() error { return errors.New("publish stopped") }, nil)
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent)); err == nil || !strings.Contains(err.Error(), "publish stopped") {
		t.Fatal(err)
	}
	intent := auditFieldValues(t, rec.mem, auditFieldIntent)
	if !strings.Contains(intent, "revision="+revCurrent) || !strings.Contains(intent, "outcome=intent") {
		t.Fatal(intent)
	}
	portableimport.SetRecoveryBarriers(nil, nil)
	reopened, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := newService(t, reopened, firmName, rec.svc)
	registerFixtureEvidence(t, again, admin, evidence(revNext))
	reviewStagedEvidence(t, again, admin, firmName, jobOne, evidence(revNext))
	if _, err := again.Confirm(ctx, admin, confirm(jobOne, revCurrent)); !errors.Is(err, ErrSuperseded) {
		t.Fatal(err)
	}
	abandoned := auditFieldValues(t, rec.mem, auditFieldAbandoned)
	if !strings.Contains(abandoned, "outcome=abandoned") || !strings.Contains(abandoned, "revision="+revCurrent) || strings.Contains(abandoned, rawEvidence) {
		t.Fatal(abandoned)
	}
	if auditFieldValues(t, rec.mem, auditFieldIntent) != intent {
		t.Fatal("intent row was rewritten before the current revision was confirmed")
	}
	got, err := again.Confirm(ctx, admin, confirm(jobOne, revNext))
	if err != nil || got.EvidenceRevision != revNext || got.CommitAllowed {
		t.Fatalf("binding %+v err %v", got, err)
	}
	rows, err := rec.mem.Rows(ctx, audit.RowQuery{Entity: auditEntity, Field: auditFieldIntent})
	if err != nil {
		t.Fatal(err)
	}
	var kept bool
	for _, row := range rows {
		if row.NewValue == intent {
			kept = true
		}
	}
	if !kept {
		t.Fatalf("original intent row changed: %+v", rows)
	}
	if auditCount(t, rec.mem, auditFieldPublished) != 1 || !strings.Contains(auditFieldValues(t, rec.mem, auditFieldPublished), "revision="+revNext) {
		t.Fatal("published outcome was not limited to the current revision")
	}
}

func TestRecallDoesNotRecordOutcomeBeforeScopeSync(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	rec := newAudit(t)
	admin := testAdmin(t)
	recorder := &outcomeGate{inner: rec.svc, fail: true}
	svc, err := New(repo, &allowFirm{firm: firmName}, recorder)
	if err != nil {
		t.Fatal(err)
	}
	prepare(t, svc, admin)
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent)); err == nil || !strings.Contains(err.Error(), "audit failed") {
		t.Fatal(err)
	}
	if auditCount(t, rec.mem, auditFieldPublished) != 0 {
		t.Fatal("published outcome was recorded when the outcome audit failed")
	}
	restore := portableimport.SetScopeSyncFailureForTest(errors.New("sync stopped"))
	defer restore()
	if _, err := svc.Recall(ctx, admin, firmName, jobOne); err == nil || !strings.Contains(err.Error(), "sync stopped") {
		t.Fatal(err)
	}
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent)); err == nil || !strings.Contains(err.Error(), "sync stopped") {
		t.Fatal(err)
	}
	if auditCount(t, rec.mem, auditFieldPublished) != 0 {
		t.Fatal("published outcome was recorded before the directory sync")
	}
	restore()
	recorder.fail = false
	got, err := svc.Recall(ctx, admin, firmName, jobOne)
	if err != nil || got.CommitAllowed || got.EvidenceRevision != revCurrent {
		t.Fatalf("recovered %+v err %v", got, err)
	}
	if auditCount(t, rec.mem, auditFieldPublished) != 1 || auditCount(t, rec.mem, auditFieldIntent) != 1 {
		t.Fatal("audit pair was not idempotent after sync")
	}
}

func auditCount(t *testing.T, mem *audit.Memory, field string) int {
	t.Helper()
	rows, err := mem.Rows(context.Background(), audit.RowQuery{Entity: auditEntity, Field: field})
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

func TestRetainedBindingWithActiveAbandonmentRequiresNewConfirmation(t *testing.T) {
	ctx := context.Background()
	repo, _, _ := newRepo(t)
	rec := newAudit(t)
	admin := testAdmin(t)
	recorder := &outcomeGate{inner: rec.svc, fail: true}
	svc, err := New(repo, &allowFirm{firm: firmName}, recorder)
	if err != nil {
		t.Fatal(err)
	}
	prepare(t, svc, admin)
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent)); err == nil {
		t.Fatal("fixture recorded the outcome during the interrupted confirmation")
	}
	scope := portableimport.Scope{Owner: firmName, Job: jobOne}
	retained, ok, err := repo.Association(ctx, scope)
	if err != nil || !ok {
		t.Fatalf("fixture did not retain the published seal: %v", err)
	}
	abandoned, err := AssociationAuditChange(portableimport.AssociationPhaseAbandoned, retained)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec.svc.Record(ctx, admin, abandoned); err != nil {
		t.Fatal(err)
	}
	recorder.fail = false
	if _, err := svc.Recall(ctx, admin, firmName, jobOne); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("recall treated an abandoned seal as confirmed: %v", err)
	}
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent)); err != nil {
		t.Fatalf("fresh confirmation could not replace the abandoned seal: %v", err)
	}
	fresh, ok, err := repo.Association(ctx, scope)
	if err != nil || !ok || fresh.OutcomeAuditID == retained.OutcomeAuditID || auditCount(t, rec.mem, auditFieldPublished) != 1 {
		t.Fatalf("fresh confirmation did not record a new publication: %v", err)
	}
}

func TestOutcomeFailureIsNotAcknowledged(t *testing.T) {
	ctx := context.Background()
	repo, _, dir := newRepo(t)
	rec := newAudit(t)
	admin := testAdmin(t)
	gate := &allowFirm{firm: firmName}
	recorder := &outcomeGate{inner: rec.svc, fail: true}
	svc, err := New(repo, gate, recorder)
	if err != nil {
		t.Fatal(err)
	}
	prepare(t, svc, admin)
	stageJob(t, repo, firmName, jobOne, syntheticArchive(t, "export-1", verifiedSys, verifiedSet))
	reviewStagedEvidence(t, svc, admin, firmName, jobOne, evidence(revCurrent))
	if _, err := svc.Confirm(ctx, admin, confirm(jobOne, revCurrent)); err == nil || !strings.Contains(err.Error(), "audit failed") {
		t.Fatal(err)
	}
	if !namedFile(t, dir, fileBindingName) {
		t.Fatal("published association was removed after the outcome audit failed")
	}
	if _, err := svc.Recall(ctx, admin, firmName, jobOne); err == nil {
		t.Fatal("recall acknowledged an association whose outcome audit is missing")
	}
	intent := auditFieldValues(t, rec.mem, auditFieldIntent)
	recorder.fail = false
	got, err := svc.Recall(ctx, admin, firmName, jobOne)
	if err != nil || got.CommitAllowed || got.EvidenceRevision != revCurrent {
		t.Fatalf("recovered %+v err %v", got, err)
	}
	if auditFieldValues(t, rec.mem, auditFieldIntent) != intent {
		t.Fatal("intent audit row was rewritten")
	}
	if !strings.Contains(auditFieldValues(t, rec.mem, auditFieldPublished), "outcome=published") {
		t.Fatal("published outcome was not recorded")
	}
}

func auditPair(rows []domain.AuditEntry, digest string) bool {
	var intent, published bool
	for _, row := range rows {
		if strings.Contains(row.NewValue, rawEvidence) || strings.Contains(row.NewValue, claimedSys) || !strings.Contains(row.NewValue, digest) || !strings.Contains(row.NewValue, verifiedSys) {
			return false
		}
		switch row.Field {
		case auditFieldIntent:
			intent = strings.Contains(row.NewValue, "outcome=intent")
		case auditFieldPublished:
			published = strings.Contains(row.NewValue, "outcome=published")
		}
	}
	return intent && published
}

func auditFieldValues(t *testing.T, mem *audit.Memory, field string) string {
	t.Helper()
	rows, err := mem.Rows(context.Background(), audit.RowQuery{Entity: auditEntity, Field: field})
	if err != nil || len(rows) != 1 {
		t.Fatalf("field %s rows %+v err %v", field, rows, err)
	}
	return rows[0].NewValue
}

type outcomeGate struct {
	inner Recorder
	fail  bool
	field string
}

func (o *outcomeGate) Get(ctx context.Context, id domain.ID) (domain.AuditEntry, error) {
	return o.inner.Get(ctx, id)
}

func (o *outcomeGate) Rows(ctx context.Context, query audit.RowQuery) ([]domain.AuditEntry, error) {
	return o.inner.Rows(ctx, query)
}

func (o *outcomeGate) Record(ctx context.Context, who domain.Principal, change audit.Change) (domain.AuditEntry, error) {
	field := o.field
	if field == "" {
		field = auditFieldPublished
	}
	if o.fail && change.Field == field {
		return domain.AuditEntry{}, errors.New("outcome audit stopped")
	}
	return o.inner.Record(ctx, who, change)
}

func prepare(t *testing.T, svc *Service, admin domain.Principal) {
	t.Helper()
	ctx := context.Background()
	if err := svc.RegisterProfile(ctx, admin, portableimport.Profile{FirmID: firmName, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	registerFixtureEvidence(t, svc, admin, evidence(revCurrent))
}

func evidence(revision string) portableimport.Evidence {
	return portableimport.Evidence{
		FirmID: firmName, Reference: evidenceRef, Revision: revision, Namespace: namespaceOK,
		SourceSystem: verifiedSys, DatasetID: verifiedSet, Payload: []byte(rawEvidence),
	}
}

func reviewFor(evidence portableimport.Evidence, profile, job, digest string) EvidenceReview {
	return EvidenceReview{
		FirmID: evidence.FirmID, Reference: evidence.Reference, Revision: evidence.Revision,
		ProfileID: profile, JobID: job, ArchiveSHA256: digest,
		Namespace: evidence.Namespace, SourceSystem: evidence.SourceSystem, DatasetID: evidence.DatasetID,
		PayloadSHA256: fmt.Sprintf("%x", sha256.Sum256(evidence.Payload)),
	}
}

func reviewStagedEvidence(t *testing.T, svc *Service, admin domain.Principal, firm, job string, evidence portableimport.Evidence) {
	t.Helper()
	ctx := context.Background()
	digest, err := svc.store.PublishedDigest(ctx, portableimport.Scope{Owner: firm, Job: job})
	if err != nil {
		t.Fatal(err)
	}
	evidence.FirmID = firm
	if err := svc.RecordEvidenceReview(ctx, admin, reviewFor(evidence, profileID, job, digest)); err != nil {
		t.Fatal(err)
	}
}

func registerFixtureEvidence(t *testing.T, svc *Service, admin domain.Principal, evidence portableimport.Evidence) {
	t.Helper()
	ctx := context.Background()
	if err := svc.RegisterEvidence(ctx, admin, evidence); err != nil {
		t.Fatal(err)
	}
}

func confirm(job, revision string) Confirmation {
	return Confirmation{FirmID: firmName, ProfileID: profileID, JobID: job, EvidenceReference: evidenceRef, EvidenceRevision: revision}
}

func newRepo(t *testing.T) (*portableimport.Repository, []byte, string) {
	t.Helper()
	key := bytes.Repeat([]byte{7}, 32)
	dir := t.TempDir()
	repo, err := portableimport.OpenRepository(dir, key)
	if err != nil {
		t.Fatal(err)
	}
	return repo, key, dir
}

func newService(t *testing.T, store Store, firm string, rec Recorder) (*Service, *allowFirm) {
	t.Helper()
	gate := &allowFirm{firm: firm}
	svc, err := New(store, gate, rec)
	if err != nil {
		t.Fatal(err)
	}
	return svc, gate
}

type recordedAudit struct {
	mem *audit.Memory
	svc *audit.Service
}

func newAudit(t *testing.T) recordedAudit {
	t.Helper()
	mem := audit.NewMemory()
	svc, err := audit.New(mem, nil)
	if err != nil {
		t.Fatal(err)
	}
	return recordedAudit{mem: mem, svc: svc}
}

func testAdmin(t *testing.T) domain.Principal {
	t.Helper()
	id, err := domain.ComposeV7(1_767_225_600_000, 4, 5)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Principal{UserID: id, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
}

func stageJob(t *testing.T, repo *portableimport.Repository, firm, job string, raw []byte) {
	t.Helper()
	if _, err := repo.Stage(context.Background(), portableimport.Scope{Owner: firm, Job: job}, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
}

func readNamed(t *testing.T, root, name string) []byte {
	t.Helper()
	var found []byte
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && entry.Name() == name && found == nil {
			found, err = os.ReadFile(path)
		}
		return err
	})
	if found == nil {
		t.Fatalf("missing %s", name)
	}
	return found
}

type nameGate struct{ firm string }

func (g nameGate) Allows(_ context.Context, _ domain.Principal, firmID string) error {
	if firmID != g.firm {
		return ErrUnavailable
	}
	return nil
}

type userMap struct {
	users map[domain.ID]domain.User
}

func (m *userMap) Get(_ context.Context, id domain.ID) (domain.User, error) {
	user, ok := m.users[id]
	if !ok {
		return domain.User{}, repository.ErrNotFound
	}
	return user, nil
}

type allowFirm struct {
	firm string
	n    int
}

func (g *allowFirm) Allows(_ context.Context, _ domain.Principal, firmID string) error {
	g.n++
	if firmID != g.firm {
		return ErrUnavailable
	}
	return nil
}

type operationGrant struct {
	install, owner, job, operation string
	actor                          domain.ID
	users                          *userMap
	// closed is set when a test revokes the exact-job grant after authorization
	// has already succeeded. A nil pointer leaves the grant open.
	closed *bool
}

func (g operationGrant) Allows(ctx context.Context, principal domain.Principal, firmID string) error {
	if firmID != g.install {
		return ErrUnavailable
	}
	user, err := g.users.Get(ctx, principal.UserID)
	if err != nil || !user.Active || user.ID != principal.UserID {
		return ErrUnavailable
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return ErrUnavailable
	}
	stored := domain.Principal{UserID: user.ID, Roles: roles}
	if !stored.HasRole(domain.RoleAdmin) {
		return ErrUnavailable
	}
	return nil
}

func (g operationGrant) AllowsTakeover(ctx context.Context, principal domain.Principal, installID, owner, jobID, operationID string) error {
	if g.closed != nil && *g.closed {
		return ErrUnavailable
	}
	if principal.UserID != g.actor || installID != g.install || owner != g.owner || jobID != g.job || operationID != g.operation {
		return ErrUnavailable
	}
	return g.Allows(ctx, principal, installID)
}

type touchStore struct{ n int }

func (s *touchStore) bump() error {
	s.n++
	return errors.New("protected record was read")
}

func (s *touchStore) PublishedDigest(context.Context, portableimport.Scope) (string, error) {
	return "", s.bump()
}
func (s *touchStore) Profile(context.Context, string, string) (portableimport.Profile, bool, error) {
	return portableimport.Profile{}, false, s.bump()
}
func (s *touchStore) SaveProfileWithAudit(context.Context, portableimport.Profile, func(bool) error) error {
	return s.bump()
}
func (s *touchStore) Evidence(context.Context, string, string, string) (portableimport.Evidence, bool, error) {
	return portableimport.Evidence{}, false, s.bump()
}
func (s *touchStore) SaveEvidenceWithAudit(context.Context, portableimport.Evidence, func(bool, string) error) error {
	return s.bump()
}
func (s *touchStore) Association(context.Context, portableimport.Scope) (portableimport.Association, bool, error) {
	return portableimport.Association{}, false, s.bump()
}
func (s *touchStore) ConfirmBinding(context.Context, portableimport.Scope, string, string, portableimport.Association, func(string, portableimport.Association) error, func(portableimport.Association) error, func() error, ...func(portableimport.Association) (bool, error)) (portableimport.Association, error) {
	return portableimport.Association{}, s.bump()
}

type digestCounter struct {
	Store
	n int
}

func (d *digestCounter) PublishedDigest(ctx context.Context, scope portableimport.Scope) (string, error) {
	d.n++
	return d.Store.PublishedDigest(ctx, scope)
}

type failRecorder struct{}

func (failRecorder) Record(context.Context, domain.Principal, audit.Change) (domain.AuditEntry, error) {
	return domain.AuditEntry{}, errors.New("audit store closed")
}

func (failRecorder) Get(context.Context, domain.ID) (domain.AuditEntry, error) {
	return domain.AuditEntry{}, repository.ErrNotFound
}

func (failRecorder) Rows(context.Context, audit.RowQuery) ([]domain.AuditEntry, error) {
	return nil, errors.New("audit store closed")
}

type userSpy struct {
	user  domain.User
	calls int
}

func (u *userSpy) Get(_ context.Context, id domain.ID) (domain.User, error) {
	u.calls++
	if id != u.user.ID {
		return domain.User{}, domain.NotFound("user")
	}
	return u.user, nil
}

const (
	fileBindingName = "binding"
	filePendingName = "binding.pending"
)

func plaintext(t *testing.T, root, secret string) bool {
	t.Helper()
	if root == "" {
		t.Fatal("missing repository directory")
	}
	found := false
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(raw, []byte(secret)) {
			found = true
		}
		return nil
	})
	return found
}

func namedFile(t *testing.T, root, name string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() && entry.Name() == name {
			found = true
		}
		return nil
	})
	return found
}

func syntheticArchive(t *testing.T, exportID, system, dataset string) []byte {
	t.Helper()
	const schema = `{
  "type": "object",
  "required": ["id", "kind", "full_name", "archived"],
  "properties": {
    "id": {"type": "string"},
    "kind": {"type": "string"},
    "full_name": {"type": "string"},
    "archived": {"type": "boolean"}
  }
}`
	record := "{\"id\":\"c1\",\"kind\":\"person\",\"full_name\":\"Synthetic\",\"archived\":false}\n"
	manifest, err := json.Marshal(map[string]any{
		"format": "togavsu-portable-data", "format_version": 1, "export_id": exportID,
		"application_version": "dev", "created_at": "2026-12-16T15:30:00Z", "completeness": "partial",
		"source_system": system, "source_dataset_id": dataset,
		"entities": []map[string]any{{"name": "contacts", "count": 1, "schema": "schemas/contacts.schema.json"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	members := []struct{ name, body string }{
		{"manifest.json", string(manifest)},
		{"README.txt", "Synthetic portable archive\n"},
		{"schemas/contacts.schema.json", schema},
		{"data/contacts.jsonl", record},
	}
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	var checksums strings.Builder
	for _, member := range members {
		writer, err := archive.Create(member.name)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.New()
		if _, err := io.WriteString(io.MultiWriter(writer, hash), member.body); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&checksums, "%x  %s\n", hash.Sum(nil), member.name)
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
