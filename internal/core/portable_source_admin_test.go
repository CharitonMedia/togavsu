package core

import (
	"context"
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
	if !strings.Contains(body, "Record evidence review") || !strings.Contains(body, reviewEvidenceSecret) || !strings.Contains(body, "unverified") {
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

	early := rh.postForm(reviewOwnerA, confirmPath(job), url.Values{"csrf": {reviewCSRF}})
	assertSafeRedirect(t, early, dashboard.PortableSourceUnavailable)
	if strings.Contains(rh.follow(reviewOwnerA, early).Body.String(), "is confirmed") {
		t.Fatal("confirmation without review showed a confirmed upload")
	}

	noCSRF := rh.postForm(reviewOwnerA, reviewPath(job), url.Values{"evidence_payload": {reviewEvidenceSecret}})
	if noCSRF.Code != http.StatusForbidden || strings.Contains(noCSRF.Body.String(), reviewEvidenceSecret) || strings.Contains(noCSRF.Header().Get("Location"), reviewEvidenceSecret) {
		t.Fatalf("csrf: %d %s %s", noCSRF.Code, noCSRF.Header().Get("Location"), noCSRF.Body.String())
	}

	reviewed := rh.postForm(reviewOwnerA, reviewPath(job), url.Values{"csrf": {reviewCSRF}, "verified": {"true"}})
	assertSafeRedirect(t, reviewed, "Evidence review recorded.")
	reviewedPage := rh.follow(reviewOwnerA, reviewed).Body.String()
	if !strings.Contains(reviewedPage, "Confirm source evidence") || !strings.Contains(reviewedPage, reviewEvidenceSecret) || strings.Contains(reviewedPage, "is confirmed") {
		t.Fatalf("reviewed page: %s", reviewedPage)
	}

	other := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerB, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(other.Body.String(), dashboard.PortableReviewUnavailable) || strings.Contains(other.Body.String(), reviewEvidenceSecret) || strings.Contains(other.Body.String(), "Record evidence review") {
		t.Fatal("another administrator saw the evidence")
	}
	denied := rh.postForm(reviewOwnerB, confirmPath(job), url.Values{"csrf": {reviewCSRF}})
	assertSafeRedirect(t, denied, dashboard.PortableReviewUnavailable)

	rh.users.mu.Lock()
	inactive := rh.users.users[reviewOwnerA]
	inactive.Active = false
	rh.users.users[reviewOwnerA] = inactive
	rh.users.mu.Unlock()
	blocked := rh.postForm(reviewOwnerA, confirmPath(job), url.Values{"csrf": {reviewCSRF}})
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
	staleConfirm := rh.postForm(reviewOwnerA, confirmPath(job), url.Values{"csrf": {reviewCSRF}})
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
	recorded := rh.postForm(reviewOwnerA, reviewPath(job), url.Values{"csrf": {reviewCSRF}})
	assertSafeRedirect(t, recorded, "Evidence review recorded.")
	confirmed := rh.postForm(reviewOwnerA, confirmPath(job), url.Values{"csrf": {reviewCSRF}})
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
	if rec := rh.postForm(reviewOwnerA, reviewPath(second), url.Values{"csrf": {reviewCSRF}}); !strings.Contains(rec.Header().Get("Location"), "notice=") {
		t.Fatalf("mismatched review: %s", rec.Header().Get("Location"))
	}
	mismatch := rh.postForm(reviewOwnerA, confirmPath(second), url.Values{"csrf": {reviewCSRF}})
	assertSafeRedirect(t, mismatch, dashboard.PortableSourceMismatch)
	if strings.Contains(mismatch.Header().Get("Location"), reviewOtherDataset) || strings.Contains(rh.follow(reviewOwnerA, mismatch).Body.String(), "is confirmed") {
		t.Fatal("archive identity mismatch was confirmed or disclosed")
	}
	if strings.Contains(logs.String(), reviewEvidenceSecret) || strings.Contains(logs.String(), reviewNewerEvidence) || strings.Contains(logs.String(), reviewSecretWho) {
		t.Fatalf("log disclosed evidence: %s", logs.String())
	}
}

func TestPortableSourcePartialAuditRetry(t *testing.T) {
	store := &failOnceAudit{Memory: audit.NewMemory(), field: "source_association_published"}
	rh := newReviewHarnessStore(t, store)
	job := confirmReady(t, rh, syntheticArchive(t))
	first := rh.postForm(reviewOwnerA, confirmPath(job), url.Values{"csrf": {reviewCSRF}})
	assertSafeRedirect(t, first, dashboard.PortableSourceAudit)
	if strings.Contains(first.Header().Get("Location"), "notice=") || strings.Contains(first.Header().Get("Location"), reviewEvidenceSecret) {
		t.Fatalf("partial audit acknowledged confirmation: %s", first.Header().Get("Location"))
	}
	recovered := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(recovered.Body.String(), "is confirmed") || strings.Contains(recovered.Body.String(), ">Approve<") {
		t.Fatalf("recovered page: %s", recovered.Body.String())
	}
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
			results <- rh.postForm(user, confirmPath(job), url.Values{"csrf": {reviewCSRF}})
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

func confirmReady(t *testing.T, rh *reviewHarness, archive []byte) string {
	t.Helper()
	job := rh.stageJob(reviewOwnerA, archive)
	saved := rh.postForm(reviewOwnerA, sourcePath(job), sourceIntakeForm())
	assertSafeRedirect(t, saved, "Independent evidence saved.")
	reviewed := rh.postForm(reviewOwnerA, reviewPath(job), url.Values{"csrf": {reviewCSRF}})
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
