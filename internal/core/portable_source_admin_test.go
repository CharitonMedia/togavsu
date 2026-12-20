package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

const (
	reviewEvidenceSecret = "independent-evidence-secret-9f3c"
	reviewNewerEvidence  = "newer-evidence-secret-9f3c"
	reviewProfileID      = "profile-synthetic-1"
	reviewEvidenceRef    = "evidence-synthetic-1"
	reviewRevision       = "rev-1"
	reviewRevisionNext   = "rev-2"
	reviewNamespace      = "synthetic.namespace"
	reviewOtherDataset   = "other-dataset-secret-77"
	reviewOtherProfile   = "profile-changed-secret"
	reviewOtherFirm      = "other-firm-secret"
)

func TestPortableSourceConfirmation(t *testing.T) {
	rh := newReviewHarness(t)
	logs := &strings.Builder{}
	log.SetOutput(logs)
	defer log.SetOutput(os.Stderr)
	job := rh.stageJob(reviewOwnerA, syntheticArchive(t))
	admin := reviewPrincipal(reviewOwnerA)

	flags := sourceIntakeForm()
	flags.Set("verified", "1")
	flags.Set("approved", "1")
	flags.Set("firm_id", reviewOtherFirm)
	flags.Set("archive_sha256", "abc123secret-digest")
	flags.Set("source_binding", "associated")
	saved := rh.postForm(reviewOwnerA, sourcePath(job), flags)
	assertSafeRedirect(t, saved, "Independent evidence saved.")
	page := rh.follow(reviewOwnerA, saved)
	body := page.Body.String()
	if !strings.Contains(body, `name="evidence_revision" value="`+reviewRevision+`"`) || !strings.Contains(body, "Record evidence review") || !strings.Contains(body, reviewEvidenceSecret) || !strings.Contains(body, "unverified") {
		t.Fatalf("stored evidence: %s", body)
	}
	if strings.Contains(body, "Confirm source evidence") || strings.Contains(body, ">Approve<") || strings.Contains(body, "is confirmed") {
		t.Fatal("intake confirmed or approved the upload")
	}
	for _, secret := range []string{reviewSystem, reviewDataset, reviewSecretWho, reviewSecretID, reviewOtherFirm, "abc123secret-digest"} {
		if strings.Contains(body, secret) {
			t.Fatalf("page disclosed %q", secret)
		}
	}
	if _, ok, err := rh.repo.Profile(context.Background(), reviewOtherFirm, reviewProfileID); err != nil || ok {
		t.Fatalf("client firm was stored: ok=%v err=%v", ok, err)
	}
	if _, ok, err := rh.repo.Profile(context.Background(), rh.repo.InstallationID(), reviewProfileID); err != nil || !ok {
		t.Fatalf("installation profile missing: ok=%v err=%v", ok, err)
	}

	early := rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
	assertSafeRedirect(t, early, dashboard.PortableSourceUnavailable)
	if strings.Contains(rh.follow(reviewOwnerA, early).Body.String(), "is confirmed") {
		t.Fatal("confirmation without review showed a confirmed upload")
	}

	noCSRF := rh.postForm(reviewOwnerA, reviewPath(job), url.Values{"evidence_payload": {reviewEvidenceSecret}})
	if noCSRF.Code != http.StatusForbidden || strings.Contains(noCSRF.Body.String(), reviewEvidenceSecret) || strings.Contains(noCSRF.Header().Get("Location"), reviewEvidenceSecret) {
		t.Fatalf("csrf: %d %s %s", noCSRF.Code, noCSRF.Header().Get("Location"), noCSRF.Body.String())
	}

	reviewForm := sourceRevisionForm(reviewCSRF, reviewRevision)
	reviewForm.Set("verified", "true")
	reviewed := rh.postForm(reviewOwnerA, reviewPath(job), reviewForm)
	assertSafeRedirect(t, reviewed, "Evidence review recorded.")
	reviewedPage := rh.follow(reviewOwnerA, reviewed).Body.String()
	if !strings.Contains(reviewedPage, "Confirm source evidence") || !strings.Contains(reviewedPage, reviewEvidenceSecret) || strings.Contains(reviewedPage, "is confirmed") {
		t.Fatalf("reviewed page: %s", reviewedPage)
	}

	other := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerB, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(other.Body.String(), dashboard.PortableReviewUnavailable) || strings.Contains(other.Body.String(), reviewEvidenceSecret) || strings.Contains(other.Body.String(), "Record evidence review") {
		t.Fatal("another administrator saw the evidence")
	}
	denied := rh.postForm(reviewOwnerB, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
	assertSafeRedirect(t, denied, dashboard.PortableReviewUnavailable)

	rh.users.mu.Lock()
	inactive := rh.users.users[reviewOwnerA]
	inactive.Active = false
	rh.users.users[reviewOwnerA] = inactive
	rh.users.mu.Unlock()
	blocked := rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
	assertSafeRedirect(t, blocked, dashboard.PortableSourceUnavailable)
	rh.users.mu.Lock()
	inactive.Active = true
	rh.users.users[reviewOwnerA] = inactive
	rh.users.mu.Unlock()

	changed := sourceIntakeForm()
	changed.Set("profile_id", reviewOtherProfile)
	conflict := rh.postForm(reviewOwnerA, sourcePath(job), changed)
	assertSafeRedirect(t, conflict, dashboard.PortableSourceConflict)
	if strings.Contains(conflict.Header().Get("Location"), reviewOtherProfile) {
		t.Fatal("conflict redirect contained the profile id")
	}

	if err := rh.source.RegisterEvidence(context.Background(), admin, portableimport.Evidence{
		FirmID: rh.repo.InstallationID(), Reference: reviewEvidenceRef, Revision: reviewRevisionNext,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset,
		Payload: []byte(reviewNewerEvidence),
	}); err != nil {
		t.Fatal(err)
	}
	stalePage := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "").Body.String()
	if !strings.Contains(stalePage, "no longer current") || strings.Contains(stalePage, reviewEvidenceSecret) || strings.Contains(stalePage, reviewNewerEvidence) || strings.Contains(stalePage, "is confirmed") {
		t.Fatalf("stale page: %s", stalePage)
	}
	staleConfirm := rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
	assertSafeRedirect(t, staleConfirm, dashboard.PortableSourceStale)
	if strings.Contains(staleConfirm.Header().Get("Location"), reviewRevision) || strings.Contains(staleConfirm.Header().Get("Location"), reviewRevisionNext) {
		t.Fatal("stale redirect contained a revision")
	}
	newer := url.Values{"csrf": {reviewCSRF}, "evidence_revision": {reviewRevisionNext}, "evidence_payload": {reviewNewerEvidence}}
	replaced := rh.postForm(reviewOwnerA, sourcePath(job), newer)
	assertSafeRedirect(t, replaced, "Independent evidence saved.")
	replacedPage := rh.follow(reviewOwnerA, replaced).Body.String()
	if !strings.Contains(replacedPage, reviewNewerEvidence) || strings.Contains(replacedPage, reviewEvidenceSecret) || strings.Contains(replacedPage, "is confirmed") || !strings.Contains(replacedPage, "Record evidence review") {
		t.Fatalf("replaced evidence: %s", replacedPage)
	}
	oldForm := sourceRevisionForm(reviewCSRF, reviewRevision)
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, reviewPath(job), oldForm), dashboard.PortableSourceStale)
	newForm := sourceRevisionForm(reviewCSRF, reviewRevisionNext)
	recorded := rh.postForm(reviewOwnerA, reviewPath(job), newForm)
	assertSafeRedirect(t, recorded, "Evidence review recorded.")
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, confirmPath(job), oldForm), dashboard.PortableSourceStale)
	confirmed := rh.postForm(reviewOwnerA, confirmPath(job), newForm)
	assertSafeRedirect(t, confirmed, "Source evidence confirmed.")
	finalPage := rh.follow(reviewOwnerA, confirmed).Body.String()
	for _, want := range []string{"is confirmed", "associated", "not_evaluated", "Commit is not available", reviewNewerEvidence} {
		if !strings.Contains(finalPage, want) {
			t.Fatalf("missing %q\n%s", want, finalPage)
		}
	}
	if strings.Contains(finalPage, ">Approve<") || strings.Contains(finalPage, "Confirm source evidence") || strings.Contains(finalPage, reviewSystem) || strings.Contains(finalPage, reviewEvidenceSecret) {
		t.Fatal("confirmed page offered approval or disclosed protected text")
	}
	binding, err := rh.source.Recall(context.Background(), admin, rh.repo.InstallationID(), job)
	if err != nil || binding.CommitAllowed || binding.DomainWrites != 0 || binding.Authorization != "not_evaluated" || binding.SourceBinding != "associated" || binding.EvidenceRevision != reviewRevisionNext {
		t.Fatalf("binding %+v %v", binding, err)
	}

	second := rh.stageJob(reviewOwnerA, syntheticArchive(t))
	mismatched := sourceIntakeForm()
	mismatched.Set("profile_id", "profile-other")
	mismatched.Set("evidence_reference", "evidence-other")
	mismatched.Set("dataset_id", reviewOtherDataset)
	if rec := rh.postForm(reviewOwnerA, sourcePath(second), mismatched); rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "notice=") {
		t.Fatalf("mismatched intake: %s", rec.Header().Get("Location"))
	}
	if rec := rh.postForm(reviewOwnerA, reviewPath(second), sourceRevisionForm(reviewCSRF, reviewRevision)); !strings.Contains(rec.Header().Get("Location"), "notice=") {
		t.Fatalf("mismatched review: %s", rec.Header().Get("Location"))
	}
	mismatch := rh.postForm(reviewOwnerA, confirmPath(second), sourceRevisionForm(reviewCSRF, reviewRevision))
	assertSafeRedirect(t, mismatch, dashboard.PortableSourceMismatch)
	if strings.Contains(mismatch.Header().Get("Location"), reviewOtherDataset) || strings.Contains(rh.follow(reviewOwnerA, mismatch).Body.String(), "is confirmed") {
		t.Fatal("archive identity mismatch was confirmed or disclosed")
	}
	if strings.Contains(logs.String(), reviewEvidenceSecret) || strings.Contains(logs.String(), reviewNewerEvidence) || strings.Contains(logs.String(), reviewSecretWho) {
		t.Fatalf("log disclosed evidence: %s", logs.String())
	}
}

func TestPortableAdminSourceConfirmationFeedsContactApproval(t *testing.T) {
	ctx := context.Background()
	rh := newReviewHarness(t)
	admin := reviewPrincipal(reviewOwnerA)
	// Source user IDs require a destination mapping. Use an archive with
	// no creator claim so the contact is eligible for approval.
	archive := rewriteContactLine(t, syntheticArchive(t), func(line []byte) []byte {
		var contact map[string]json.RawMessage
		if err := json.Unmarshal(line, &contact); err != nil {
			t.Fatal(err)
		}
		delete(contact, "created_by")
		line, err := json.Marshal(contact)
		if err != nil {
			t.Fatal(err)
		}
		return append(line, '\n')
	})
	job := confirmReady(t, rh, archive)
	sel := portableapproval.Selection{
		FirmID: rh.repo.InstallationID(), JobID: job, ProfileID: reviewProfileID,
		EvidenceReference: reviewEvidenceRef, EvidenceRevision: reviewRevision,
		SourceIDs: []string{reviewSecretID},
	}
	approvals, err := portableapproval.New(rh.repo, rh.users, nil, rh.audit)
	if err != nil {
		t.Fatal(err)
	}
	if revision, err := approvals.Revision(ctx, admin, sel); !errors.Is(err, portableapproval.ErrDenied) || revision != "" {
		t.Fatalf("review without source confirmation yielded an approval revision: %v", err)
	}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision)), "Source evidence confirmed.")
	sel.Revision, err = approvals.Revision(ctx, admin, sel)
	if err != nil || sel.Revision == "" {
		var denial portableapproval.Denial
		if errors.As(err, &denial) {
			t.Fatalf("confirmed upload didn't yield a revision: %s", denial.Reason)
		}
		t.Fatalf("confirmed upload didn't yield a revision: %v", err)
	}
	grant, err := approvals.Approve(ctx, admin, sel)
	if err != nil || grant.Revision != sel.Revision || grant.DomainWrites != 0 || grant.CommitAllowed ||
		len(grant.Contacts) != 1 || grant.Contacts[0].SourceID != reviewSecretID {
		t.Fatalf("confirmed upload didn't yield the expected contacts-only approval: %v", err)
	}
	if checked, err := approvals.Revalidate(ctx, admin, sel); err != nil || checked.Revision != sel.Revision {
		t.Fatalf("approval for unchanged source evidence did not revalidate: %v", err)
	}
	if err := rh.source.RegisterEvidence(ctx, admin, portableimport.Evidence{
		FirmID: sel.FirmID, Reference: reviewEvidenceRef, Revision: reviewRevisionNext,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset,
		Payload: []byte(reviewNewerEvidence),
	}); err != nil {
		t.Fatal(err)
	}
	if checked, err := approvals.Revalidate(ctx, admin, sel); err == nil || checked.Revision != "" {
		t.Fatal("approval revalidated after its source evidence was superseded")
	}
}

func TestPortableSourceRejectsUndisplayableEvidence(t *testing.T) {
	rh := newReviewHarness(t)
	job := rh.stageJob(reviewOwnerA, syntheticArchive(t))
	for _, payload := range []string{"evidence\x00payload", string([]byte{0xff})} {
		form := sourceIntakeForm()
		form.Set("evidence_payload", payload)
		assertSafeRedirect(t, rh.postForm(reviewOwnerA, sourcePath(job), form), dashboard.PortableSourceRejected)
	}
	form := sourceIntakeForm()
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, sourcePath(job), form), "Independent evidence saved.")

	ctx := context.Background()
	scope := portableimport.Scope{Owner: rh.repo.InstallationID(), Job: job}
	value, ok, err := rh.repo.ReadSourceMarker(ctx, scope, portableimport.SourceIntakeMarker)
	if err != nil || !ok || string(value) != reviewProfileID+"\n"+reviewEvidenceRef+"\n"+reviewRevision {
		t.Fatalf("private intake marker missing: %v %v", ok, err)
	}
	rows, err := rh.audit.Rows(ctx, audit.RowQuery{Entity: "portable_import_stage", EntityID: domain.ID(job), Field: sourceIntakeField})
	if err != nil || len(rows) != 1 || rows[0].NewValue != "recorded" {
		t.Fatalf("staging audit marker: %+v %v", rows, err)
	}

	admin := reviewPrincipal(reviewOwnerA)
	if err := rh.source.RegisterEvidence(ctx, admin, portableimport.Evidence{
		FirmID: scope.Owner, Reference: reviewEvidenceRef, Revision: reviewRevisionNext,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset,
		Payload: []byte("evidence\x00payload"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := rh.repo.WriteSourceMarker(ctx, scope, portableimport.SourceIntakeMarker,
		[]byte(reviewProfileID+"\n"+reviewEvidenceRef+"\n"+reviewRevisionNext), func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	page := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if strings.Contains(page.Body.String(), "Record evidence review") {
		t.Fatal("review action offered for evidence the page cannot show")
	}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, reviewPath(job), sourceRevisionForm(reviewCSRF, reviewRevision)), dashboard.PortableSourceUnavailable)
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision)), dashboard.PortableSourceUnavailable)
}

func TestPortableSourcePartialAuditRetry(t *testing.T) {
	store := &failOnceAudit{Memory: audit.NewMemory(), field: "source_association_published"}
	rh := newReviewHarnessStore(t, store)
	job := confirmReady(t, rh, syntheticArchive(t))
	first := rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
	assertSafeRedirect(t, first, dashboard.PortableSourceAudit)
	if strings.Contains(first.Header().Get("Location"), "notice=") || strings.Contains(first.Header().Get("Location"), reviewEvidenceSecret) {
		t.Fatalf("partial audit acknowledged confirmation: %s", first.Header().Get("Location"))
	}
	recovered := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(recovered.Body.String(), "is confirmed") || strings.Contains(recovered.Body.String(), ">Approve<") {
		t.Fatalf("recovered page: %s", recovered.Body.String())
	}
}

func TestCancelWaitsForIntakeRetry(t *testing.T) {
	rh := newReviewHarness(t)
	job := confirmReady(t, rh, syntheticArchive(t))
	markerRead, resumeSave, cancelWaiting := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unpause := sync.OnceFunc(func() { close(resumeSave) })
	defer unpause()
	sourceMarkerGate = func() {
		close(markerRead)
		<-resumeSave
	}
	restoreObserver := portableimport.SetUploadLockObserver(sync.OnceFunc(func() { close(cancelWaiting) }))
	t.Cleanup(func() {
		sourceMarkerGate = func() {}
		restoreObserver()
	})
	saveDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { saveDone <- rh.postForm(reviewOwnerA, sourcePath(job), sourceIntakeForm()) }()
	<-markerRead
	cancelDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		cancelDone <- rh.postForm(reviewOwnerA, dashboard.PortableReviewPath+"/"+job+"/cancel", url.Values{"csrf": {reviewCSRF}})
	}()
	select {
	case <-cancelWaiting:
	case rec := <-cancelDone:
		unpause()
		<-saveDone
		t.Fatalf("cancellation did not wait for the intake retry: %s", rec.Header().Get("Location"))
	}
	unpause()
	assertSafeRedirect(t, <-saveDone, "Independent evidence saved.")
	assertSafeRedirect(t, <-cancelDone, "Review cancelled.")
}

func TestPortableSourceRaceAndRetention(t *testing.T) {
	rh := newReviewHarness(t)
	job := confirmReady(t, rh, syntheticArchive(t))
	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 3)
	for _, user := range []string{reviewOwnerA, reviewOwnerA, reviewOwnerB} {
		wg.Add(1)
		go func(user string) {
			defer wg.Done()
			results <- rh.postForm(user, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
		}(user)
	}
	wg.Wait()
	close(results)
	for rec := range results {
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || strings.Contains(loc, reviewEvidenceSecret) || strings.Contains(loc, reviewSystem) {
			t.Fatalf("race redirect: %d %s", rec.Code, loc)
		}
		if !strings.Contains(loc, "Source+evidence+confirmed") && !strings.Contains(loc, url.QueryEscape(dashboard.PortableReviewUnavailable)) && !strings.Contains(loc, url.QueryEscape(dashboard.PortableSourceConflict)) && !strings.Contains(loc, url.QueryEscape(dashboard.PortableSourceAudit)) {
			t.Fatalf("race redirect was not a fixed result: %s", loc)
		}
	}
	page := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(page.Body.String(), "is confirmed") || strings.Contains(page.Body.String(), ">Approve<") {
		t.Fatalf("race page: %s", page.Body.String())
	}
	admin := reviewPrincipal(reviewOwnerA)
	binding, err := rh.source.Recall(context.Background(), admin, rh.repo.InstallationID(), job)
	if err != nil || binding.CommitAllowed || binding.DomainWrites != 0 || binding.AdministratorID != reviewOwnerA {
		t.Fatalf("binding %+v %v", binding, err)
	}

	reg, err := settings.New(settings.NewMemory(), nopAuditor{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := reg.Get(context.Background(), "migration.portable_staging_retention_hours")
	if err != nil || raw != "24" {
		t.Fatalf("retention setting %q %v", raw, err)
	}
	app := &App{portableStaging: rh.repo, Settings: reg}
	if err := app.sweepPortableStaging(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	kept := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(kept.Body.String(), "is confirmed") {
		t.Fatal("retention sweep removed a fresh confirmed upload")
	}
	if err := app.sweepPortableStaging(context.Background(), time.Now().AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	expired := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if strings.Contains(expired.Body.String(), "is confirmed") || strings.Contains(expired.Body.String(), reviewEvidenceSecret) {
		t.Fatal("expired upload still presented confirmed evidence")
	}
}

func TestLegacyOwnerScopeKeepsReviewAndCancel(t *testing.T) {
	rh := newReviewHarness(t)
	ctx := context.Background()
	job, err := newOpaqueJob()
	if err != nil {
		t.Fatal(err)
	}
	archive := syntheticArchive(t)
	scope := portableimport.Scope{Owner: reviewOwnerA, Job: job}
	if _, err := rh.repo.Stage(ctx, scope, bytes.NewReader(archive), int64(len(archive))); err != nil {
		t.Fatal(err)
	}
	unattributed := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(unattributed.Body.String(), dashboard.PortableReviewUnavailable) || strings.Contains(unattributed.Body.String(), dashboard.PortableSourceEarlier) {
		t.Fatal("legacy upload was shown before its uploader was attributed")
	}
	if _, err := rh.audit.Record(ctx, reviewPrincipal(reviewOwnerA), audit.Change{
		Entity: "portable_import_stage", EntityID: domain.ID(job), Field: "state", New: "staged",
	}); err != nil {
		t.Fatal(err)
	}
	page := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	body := page.Body.String()
	if page.Code != http.StatusOK || !strings.Contains(body, dashboard.PortableSourceEarlier) || !strings.Contains(body, "Reload") || !strings.Contains(body, "Cancel review") {
		t.Fatalf("legacy page: %d %s", page.Code, body)
	}
	if strings.Contains(body, "Save independent evidence") || strings.Contains(body, "Confirm source evidence") || strings.Contains(body, ">Approve<") || strings.Contains(body, "Save newer evidence revision") {
		t.Fatal("legacy upload offered evidence confirmation")
	}
	for _, secret := range reviewSecrets(archive) {
		if strings.Contains(body, secret) {
			t.Fatalf("legacy page disclosed %q", secret)
		}
	}
	reloaded := rh.postForm(reviewOwnerA, dashboard.PortableReviewPath+"/"+job+"/reload", url.Values{"csrf": {reviewCSRF}})
	if reloaded.Code != http.StatusSeeOther || !strings.Contains(reloaded.Header().Get("Location"), "notice=") {
		t.Fatalf("legacy reload: %s", reloaded.Header().Get("Location"))
	}
	unknown := strings.Repeat("ab", sha256.Size)
	missing := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+unknown, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	other := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerB, string(domain.RoleAdmin), nil, "")
	if reviewCard(missing.Body.String()) == "" || reviewCard(missing.Body.String()) != reviewCard(other.Body.String()) || !strings.Contains(other.Body.String(), dashboard.PortableReviewUnavailable) {
		t.Fatal("wrong owner could distinguish the legacy upload")
	}
	denied := rh.postForm(reviewOwnerB, dashboard.PortableReviewPath+"/"+job+"/cancel", url.Values{"csrf": {reviewCSRF}})
	assertSafeRedirect(t, denied, dashboard.PortableReviewUnavailable)
	if _, err := rh.repo.Resume(ctx, scope); err != nil {
		t.Fatal("wrong-owner cancel changed the legacy upload")
	}
	blocked := rh.postForm(reviewOwnerA, sourcePath(job), sourceIntakeForm())
	assertSafeRedirect(t, blocked, dashboard.PortableSourceEarlier)
	if _, ok, err := rh.repo.Profile(ctx, rh.repo.InstallationID(), reviewProfileID); err != nil || ok {
		t.Fatalf("legacy intake stored a profile: ok=%v err=%v", ok, err)
	}
	cancelled := rh.postForm(reviewOwnerA, dashboard.PortableReviewPath+"/"+job+"/cancel", url.Values{"csrf": {reviewCSRF}})
	if cancelled.Code != http.StatusSeeOther || !strings.Contains(cancelled.Header().Get("Location"), "notice=") {
		t.Fatalf("legacy cancel: %s", cancelled.Header().Get("Location"))
	}
	after := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(after.Body.String(), dashboard.PortableReviewCancelled) {
		t.Fatalf("legacy cancelled page: %s", after.Body.String())
	}
}

func TestConfirmedUploadKeepsOriginalRevision(t *testing.T) {
	rh := newReviewHarness(t)
	ctx := context.Background()
	job := confirmReady(t, rh, syntheticArchive(t))
	admin := reviewPrincipal(reviewOwnerA)
	install := rh.repo.InstallationID()
	confirmed := rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
	assertSafeRedirect(t, confirmed, "Source evidence confirmed.")
	if err := rh.source.RegisterEvidence(ctx, admin, portableimport.Evidence{
		FirmID: install, Reference: reviewEvidenceRef, Revision: reviewRevisionNext,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset,
		Payload: []byte(reviewNewerEvidence),
	}); err != nil {
		t.Fatal(err)
	}
	body := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "").Body.String()
	for _, want := range []string{"is confirmed", "associated", "not_evaluated", "Commit is not available", reviewEvidenceSecret} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q\n%s", want, body)
		}
	}
	for _, absent := range []string{reviewNewerEvidence, "Save newer evidence revision", "no longer current", ">Approve<", "Confirm source evidence"} {
		if strings.Contains(body, absent) {
			t.Fatalf("confirmed page offered %q", absent)
		}
	}
	const replacement = "third-evidence-secret-9f3c"
	rejected := rh.postForm(reviewOwnerA, sourcePath(job), url.Values{
		"csrf": {reviewCSRF}, "evidence_revision": {"rev-3"}, "evidence_payload": {replacement},
	})
	assertSafeRedirect(t, rejected, dashboard.PortableSourceConflict)
	if strings.Contains(rejected.Header().Get("Location"), replacement) || strings.Contains(rejected.Header().Get("Location"), reviewRevisionNext) {
		t.Fatalf("replacement redirect: %s", rejected.Header().Get("Location"))
	}
	current, ok, err := rh.repo.CurrentEvidenceRevision(ctx, install, reviewEvidenceRef)
	if err != nil || !ok || current != reviewRevisionNext {
		t.Fatalf("current revision %q ok=%v err=%v", current, ok, err)
	}
	if _, stored, err := rh.repo.Evidence(ctx, install, reviewEvidenceRef, "rev-3"); err != nil || stored {
		t.Fatalf("bound upload stored a replacement: ok=%v err=%v", stored, err)
	}
	binding, err := rh.source.Recall(ctx, admin, install, job)
	if err != nil || binding.EvidenceRevision != reviewRevision || binding.CommitAllowed || binding.DomainWrites != 0 || binding.Authorization != "not_evaluated" {
		t.Fatalf("binding %+v %v", binding, err)
	}
	rows, err := rh.audit.Rows(ctx, audit.RowQuery{Entity: "portable_import_stage", EntityID: domain.ID(job), Field: "source_intake"})
	if err != nil || len(rows) == 0 || rows[len(rows)-1].NewValue != "recorded" {
		t.Fatalf("intake marker changed: %+v %v", rows, err)
	}
	again := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "").Body.String()
	if !strings.Contains(again, "is confirmed") || !strings.Contains(again, reviewEvidenceSecret) || strings.Contains(again, replacement) || strings.Contains(again, "Save newer evidence revision") {
		t.Fatalf("status after rejected replacement: %s", again)
	}
}

func TestIntakePublicationSerializesWithConfirmation(t *testing.T) {
	rh := newReviewHarness(t)
	ctx := context.Background()
	job := confirmReady(t, rh, syntheticArchive(t))
	install := rh.repo.InstallationID()
	who := reviewPrincipal(reviewOwnerA)
	key := bytes.Repeat([]byte{9}, sha256.Size)
	repoA, err := openPortableStaging(rh.dir, key)
	if err != nil {
		t.Fatal(err)
	}
	repoB, err := openPortableStaging(rh.dir, key)
	if err != nil {
		t.Fatal(err)
	}
	svcA, err := openPortableSource(repoA, rh.audit, rh.users)
	if err != nil {
		t.Fatal(err)
	}
	svcB, err := openPortableSource(repoB, rh.audit, rh.users)
	if err != nil {
		t.Fatal(err)
	}
	contender := &portableReviewAdmin{app: &App{portableStaging: repoA, Audit: rh.audit, portableSource: svcA}}
	confirmer := &portableReviewAdmin{app: &App{portableStaging: repoB, Audit: rh.audit, portableSource: svcB}}

	held := make(chan struct{})
	release := make(chan struct{})
	sourceConfirmGate = func() {
		close(held)
		<-release
	}
	busy := make(chan struct{})
	restoreBusy := portableimport.SetUploadLockObserver(func() { close(busy) })
	t.Cleanup(func() {
		sourceConfirmGate = func() {}
		restoreBusy()
	})

	confirmDone := make(chan error, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, confirmPath(job), nil)
		req.PostForm = sourceRevisionForm(reviewCSRF, reviewRevision)
		req.SetPathValue("job", job)
		confirmDone <- confirmer.ConfirmSourceEvidence(req, who, job)
	}()
	<-held
	saveDone := make(chan error, 1)
	go func() {
		form := sourceIntakeForm()
		form.Set("profile_id", "profile-racer")
		form.Set("evidence_reference", "evidence-racer")
		form.Set("evidence_revision", "rev-racer")
		form.Set("evidence_payload", "racer-evidence-secret")
		req := httptest.NewRequest(http.MethodPost, sourcePath(job), strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("job", job)
		saveDone <- contender.SaveSourceEvidence(req, who, job)
	}()
	select {
	case <-busy:
	case err := <-saveDone:
		t.Fatalf("contender did not reach the upload exclusion: %v", err)
	case err := <-confirmDone:
		t.Fatalf("confirmation finished without the contender waiting: %v", err)
	}
	select {
	case err := <-confirmDone:
		t.Fatalf("confirmation finished while the reviewed upload still held the exclusion: %v", err)
	default:
	}
	close(release)
	if err := <-confirmDone; err != nil {
		t.Fatalf("reviewed confirmation: %v", err)
	}
	if err := <-saveDone; !conflictMessage(err) {
		t.Fatalf("delayed intake: %v", err)
	}

	rows, err := rh.audit.Rows(ctx, audit.RowQuery{Entity: "portable_import_stage", EntityID: domain.ID(job), Field: "source_intake"})
	if err != nil || len(rows) == 0 || rows[len(rows)-1].NewValue != "recorded" {
		t.Fatalf("marker changed before the stale attempt: %+v %v", rows, err)
	}
	if err := rh.source.RegisterEvidence(ctx, who, portableimport.Evidence{
		FirmID: install, Reference: reviewEvidenceRef, Revision: reviewRevisionNext,
		Namespace: reviewNamespace, SourceSystem: reviewSystem, DatasetID: reviewDataset,
		Payload: []byte(reviewNewerEvidence),
	}); err != nil {
		t.Fatal(err)
	}
	newer := url.Values{"csrf": {reviewCSRF}, "evidence_revision": {"rev-3"}, "evidence_payload": {"third-evidence-secret-9f3c"}}
	req := httptest.NewRequest(http.MethodPost, sourcePath(job), strings.NewReader(newer.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetPathValue("job", job)
	if err := contender.SaveSourceEvidence(req, who, job); !conflictMessage(err) {
		t.Fatalf("newer revision after confirmation: %v", err)
	}
	rows, err = rh.audit.Rows(ctx, audit.RowQuery{Entity: "portable_import_stage", EntityID: domain.ID(job), Field: "source_intake"})
	if err != nil || len(rows) == 0 || rows[len(rows)-1].NewValue != "recorded" {
		t.Fatalf("marker %+v %v", rows, err)
	}
	reopenedRepo, err := openPortableStaging(rh.dir, key)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := openPortableSource(reopenedRepo, rh.audit, rh.users)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := reopened.Recall(ctx, who, install, job)
	if err != nil || binding.EvidenceRevision != reviewRevision || binding.EvidenceReference != reviewEvidenceRef || binding.CommitAllowed || binding.DomainWrites != 0 {
		t.Fatalf("reopened binding %+v %v", binding, err)
	}
	reloaded := rh.postForm(reviewOwnerA, dashboard.PortableReviewPath+"/"+job+"/reload", url.Values{"csrf": {reviewCSRF}})
	if reloaded.Code != http.StatusSeeOther || !strings.Contains(reloaded.Header().Get("Location"), "notice=") {
		t.Fatalf("reload: %s", reloaded.Header().Get("Location"))
	}
	body := rh.follow(reviewOwnerA, reloaded).Body.String()
	if !strings.Contains(body, "is confirmed") || !strings.Contains(body, reviewEvidenceSecret) || strings.Contains(body, "racer-evidence-secret") || strings.Contains(body, "Save newer evidence revision") || strings.Contains(body, ">Approve<") {
		t.Fatal("confirmed page changed after the delayed intake")
	}
}

func conflictMessage(err error) bool {
	var api *domain.APIError
	return errors.As(err, &api) && api.Message == dashboard.PortableSourceConflict
}

func confirmReady(t *testing.T, rh *reviewHarness, archive []byte) string {
	t.Helper()
	job := rh.stageJob(reviewOwnerA, archive)
	saved := rh.postForm(reviewOwnerA, sourcePath(job), sourceIntakeForm())
	assertSafeRedirect(t, saved, "Independent evidence saved.")
	reviewed := rh.postForm(reviewOwnerA, reviewPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
	assertSafeRedirect(t, reviewed, "Evidence review recorded.")
	return job
}

func (rh *reviewHarness) stageJob(user string, archive []byte) string {
	rh.t.Helper()
	rec := rh.upload(user, archive)
	if rec.Code != http.StatusSeeOther {
		rh.t.Fatalf("stage: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	job := strings.Trim(strings.TrimPrefix(strings.Split(rec.Header().Get("Location"), "?")[0], dashboard.PortableReviewPath), "/")
	if !validReviewJob(job) {
		rh.t.Fatalf("job %q", job)
	}
	return job
}

func (rh *reviewHarness) follow(user string, rec *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	rh.t.Helper()
	return rh.do(http.MethodGet, rec.Header().Get("Location"), user, string(domain.RoleAdmin), nil, "")
}

func sourceRevisionForm(csrf, revision string) url.Values {
	return url.Values{"csrf": {csrf}, "evidence_revision": {revision}}
}

func sourceIntakeForm() url.Values {
	return url.Values{
		"csrf": {reviewCSRF}, "profile_id": {reviewProfileID}, "namespace": {reviewNamespace},
		"source_system": {reviewSystem}, "dataset_id": {reviewDataset},
		"evidence_reference": {reviewEvidenceRef}, "evidence_revision": {reviewRevision},
		"evidence_payload": {reviewEvidenceSecret},
	}
}

func sourcePath(job string) string {
	return dashboard.PortableReviewPath + "/" + job + "/source"
}

func reviewPath(job string) string {
	return sourcePath(job) + "/review"
}

func confirmPath(job string) string {
	return sourcePath(job) + "/confirm"
}

func reviewPrincipal(id domain.ID) domain.Principal {
	return domain.Principal{UserID: id, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
}

func assertSafeRedirect(t *testing.T, rec *httptest.ResponseRecorder, message string) {
	t.Helper()
	loc := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther || !strings.Contains(loc, url.QueryEscape(message)) {
		t.Fatalf("redirect %d %s, want %q", rec.Code, loc, message)
	}
	for _, secret := range []string{reviewEvidenceSecret, reviewNewerEvidence, reviewSystem, reviewDataset, reviewSecretWho, reviewSecretID, reviewOtherDataset, reviewOtherProfile, reviewOtherFirm, "abc123secret-digest"} {
		if secret != "" && (strings.Contains(loc, secret) || strings.Contains(loc, url.QueryEscape(secret))) {
			t.Fatalf("redirect disclosed %q: %s", secret, loc)
		}
	}
}

type failOnceAudit struct {
	*audit.Memory
	mu     sync.Mutex
	field  string
	failed bool
}

func (s *failOnceAudit) Append(ctx context.Context, row domain.AuditEntry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.failed && row.Field == s.field {
		s.failed = true
		return os.ErrClosed
	}
	return s.Memory.Append(ctx, row)
}
