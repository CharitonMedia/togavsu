package core

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableapproval"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/web/static"
	"github.com/CharitonMedia/togavsu/web/templates/admin"
	dashtpl "github.com/CharitonMedia/togavsu/web/templates/dashboard"
	"github.com/CharitonMedia/togavsu/web/templates/shell"
)

const (
	approvalReadyName = "Ready Secret Name One"
	approvalNextName  = "Ready Secret Name Two"
	approvalSSN       = "ssn-secret-approval-9f3c"
	approvalMappedBy  = "usr-unmapped-secret"
	approvalReadyID   = "cnt-ready-1"
	approvalNextID    = "cnt-ready-2"
	approvalHeldID    = "cnt-held"
	approvalMappedID  = "cnt-unmapped"
)

func TestPortableContactApproval(t *testing.T) {
	rh := newReviewHarness(t)
	svc := bindContactApproval(t, rh)
	job := confirmReady(t, rh, approvalArchive(t))
	confirmed := rh.postForm(reviewOwnerA, confirmPath(job), url.Values{"csrf": {reviewCSRF}})
	assertSafeRedirect(t, confirmed, "Source evidence confirmed.")
	page := rh.follow(reviewOwnerA, confirmed)
	body := page.Body.String()
	for _, hidden := range []string{approvalSSN, approvalMappedBy, approvalHeldID, approvalMappedID, reviewSystem, reviewDataset} {
		if strings.Contains(body, hidden) {
			t.Fatalf("page disclosed %q", hidden)
		}
	}
	for _, want := range []string{approvalReadyID, approvalNextID, approvalReadyName, approvalNextName, dashboard.PortableApprovalNone, "Commit is not available", "does not write firm records"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
	revision := approvalRevision(t, body)
	ctx := context.Background()
	offer, err := svc.Offer(ctx, reviewPrincipal(reviewOwnerA), approvalSelection(t, rh, job))
	if err != nil || offer.Revision != revision || offer.CommitAllowed || offer.DomainWrites != 0 {
		t.Fatalf("offer %+v revision %s err %v", offer, revision, err)
	}
	if strings.Contains(body, ">Approve<") {
		t.Fatal("approval control was an unbound approve button")
	}

	denied := rh.postForm(reviewOwnerA, approvalPath(job), url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "source_id": {approvalMappedID},
	})
	assertSafeRedirect(t, denied, dashboard.PortableApprovalDenied)
	if _, ok, err := rh.repo.ContactApproval(ctx, approvalScope(t, rh, job)); err != nil || ok {
		t.Fatalf("denial stored a seal ok=%v err=%v", ok, err)
	}

	extra := url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "source_id": {approvalReadyID}, "firm_id": {"other-firm"},
	}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), extra), dashboard.PortableApprovalRejected)

	stale := url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {strings.Repeat("ab", 32)}, "source_id": {approvalReadyID},
	}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), stale), dashboard.PortableApprovalStale)

	unchecked := url.Values{"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "source_id": {approvalReadyID}}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), unchecked), dashboard.PortableApprovalStale)

	missingJob := strings.Repeat("cd", sha256.Size)
	other := rh.postForm(reviewOwnerB, approvalPath(job), url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "source_id": {approvalReadyID, approvalNextID},
	})
	unknown := rh.postForm(reviewOwnerA, approvalPath(missingJob), url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "source_id": {approvalReadyID},
	})
	if other.Header().Get("Location") == "" || approvalMessage(other) != approvalMessage(unknown) || approvalMessage(other) != dashboard.PortableReviewUnavailable {
		t.Fatalf("owner mismatch %s unknown %s", other.Header().Get("Location"), unknown.Header().Get("Location"))
	}
	otherPage := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerB, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(otherPage.Body.String(), dashboard.PortableReviewUnavailable) || strings.Contains(otherPage.Body.String(), approvalReadyID) || strings.Contains(otherPage.Body.String(), approvalReadyName) || strings.Contains(otherPage.Body.String(), revision) {
		t.Fatal("another administrator saw the contact approval")
	}

	preview := rh.postForm(reviewOwnerA, approvalPath(job), url.Values{
		"csrf": {reviewCSRF}, "intent": {"preview"}, "revision": {revision}, "source_id": {approvalNextID},
	})
	if preview.Code != http.StatusOK {
		t.Fatalf("preview %d %s", preview.Code, preview.Header().Get("Location"))
	}
	previewBody := preview.Body.String()
	previewRevision := approvalRevision(t, previewBody)
	if previewRevision == revision || !strings.Contains(previewBody, `value="`+approvalNextID+`" checked`) || strings.Contains(previewBody, `value="`+approvalReadyID+`" checked`) {
		t.Fatalf("preview revision %s body checked wrong", previewRevision)
	}
	if !strings.Contains(previewBody, approvalNextName) || strings.Contains(previewBody, approvalSSN) {
		t.Fatal("preview did not show the authorized contact summary or exposed a protected identifier")
	}
	approved := rh.postForm(reviewOwnerA, approvalPath(job), url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {previewRevision}, "source_id": {approvalNextID},
	})
	assertSafeRedirect(t, approved, dashboard.PortableApprovalStoredNotice)
	storedPage := rh.follow(reviewOwnerA, approved).Body.String()
	for _, want := range []string{dashboard.PortableApprovalPublished, previewRevision, approvalNextID, "Commit is not available", "does not write firm records"} {
		if !strings.Contains(storedPage, want) {
			t.Fatalf("stored page missing %q", want)
		}
	}
	if strings.Contains(storedPage, approvalSSN) || strings.Contains(storedPage, ">Approve<") {
		t.Fatal("stored page disclosed contact text or an unbound approve button")
	}
	stored, ok, err := rh.repo.ContactApproval(ctx, approvalScope(t, rh, job))
	if err != nil || !ok || stored.Revision != previewRevision || len(stored.Contacts) != 1 || stored.Contacts[0].SourceID != approvalNextID {
		t.Fatalf("seal ok=%v %+v err=%v", ok, stored.Contacts, err)
	}
	both := url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "source_id": {approvalReadyID, approvalNextID},
	}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), both), dashboard.PortableApprovalConflict)
	kept, ok, err := rh.repo.ContactApproval(ctx, approvalScope(t, rh, job))
	if err != nil || !ok || kept.Revision != previewRevision {
		t.Fatalf("conflict replaced the seal ok=%v revision %s err=%v", ok, kept.Revision, err)
	}
	resume, err := rh.repo.Resume(ctx, approvalScope(t, rh, job))
	if err != nil || resume.CommitAllowed || resume.DomainWrites != 0 {
		t.Fatalf("preview writes %+v %v", resume, err)
	}

	reg, err := settings.New(settings.NewMemory(), nopAuditor{})
	if err != nil {
		t.Fatal(err)
	}
	rawSetting, err := reg.Get(ctx, "migration.portable_staging_retention_hours")
	if err != nil || rawSetting != "24" {
		t.Fatalf("retention setting %q %v", rawSetting, err)
	}

	rh.users.mu.Lock()
	inactive := rh.users.users[reviewOwnerA]
	inactive.Active = false
	rh.users.users[reviewOwnerA] = inactive
	rh.users.mu.Unlock()
	lost := rh.postForm(reviewOwnerA, approvalPath(job), url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {previewRevision}, "source_id": {approvalNextID},
	})
	if approvalMessage(lost) != approvalMessage(other) || strings.Contains(lost.Header().Get("Location"), previewRevision) || strings.Contains(lost.Header().Get("Location"), approvalNextID) {
		t.Fatalf("authorization loss %s", lost.Header().Get("Location"))
	}
	lostPage := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if strings.Contains(lostPage.Body.String(), approvalNextID) || strings.Contains(lostPage.Body.String(), previewRevision) || strings.Contains(lostPage.Body.String(), approvalNextName) {
		t.Fatal("authorization loss still showed the approval")
	}
	rh.users.mu.Lock()
	inactive.Active = true
	rh.users.users[reviewOwnerA] = inactive
	rh.users.mu.Unlock()

	reopenedRepo, err := openPortableStaging(rh.dir, bytes.Repeat([]byte{9}, sha256.Size))
	if err != nil {
		t.Fatal(err)
	}
	rh.repo = reopenedRepo
	bindContactApproval(t, rh)
	restarted := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	restartedBody := restarted.Body.String()
	for _, want := range []string{dashboard.PortableApprovalPublished, previewRevision, approvalNextID, "Commit is not available"} {
		if !strings.Contains(restartedBody, want) {
			t.Fatalf("restart missing %q", want)
		}
	}
	if !strings.Contains(restartedBody, approvalNextName) || strings.Contains(restartedBody, approvalSSN) {
		t.Fatal("restart did not preserve authorized summary or hid the identifier incorrectly")
	}
}

func TestPortableContactApprovalAcceptsLargeSelection(t *testing.T) {
	rh := newReviewHarness(t)
	bindContactApproval(t, rh)
	var ids, lines []string
	for i := range 72 {
		id := fmt.Sprintf("contact-%02d-%s", i, strings.Repeat("x", 960))
		ids = append(ids, id)
		lines = append(lines, fmt.Sprintf(`{"id":%q,"kind":"person","full_name":"Synthetic Contact","archived":false}`, id))
	}
	job := confirmReady(t, rh, contactApprovalArchive(t, lines))
	csrf := url.Values{"csrf": {reviewCSRF}}
	confirmed := rh.postForm(reviewOwnerA, confirmPath(job), csrf)
	assertSafeRedirect(t, confirmed, "Source evidence confirmed.")
	revision := approvalRevision(t, rh.follow(reviewOwnerA, confirmed).Body.String())
	form := url.Values{"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "source_id": ids}
	if len(form.Encode()) <= 64<<10 {
		t.Fatal("fixture did not exceed the old form limit")
	}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), form), dashboard.PortableApprovalStoredNotice)
	stored, ok, err := rh.repo.ContactApproval(context.Background(), approvalScope(t, rh, job))
	if err != nil || !ok || len(stored.Contacts) != len(ids) {
		t.Fatalf("large approval: stored=%v contacts=%d err=%v", ok, len(stored.Contacts), err)
	}
}

func TestPortableContactApprovalPendingAndRace(t *testing.T) {
	rh := newReviewHarness(t)
	bindContactApproval(t, rh)
	job := confirmReady(t, rh, approvalArchive(t))
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, confirmPath(job), url.Values{"csrf": {reviewCSRF}}), "Source evidence confirmed.")
	body := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "").Body.String()
	revision := approvalRevision(t, body)
	form := url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision},
		"source_id": {approvalReadyID, approvalNextID},
	}
	t.Cleanup(func() { portableimport.SetContactApprovalBarrier(nil) })
	portableimport.SetContactApprovalBarrier(func() error { return errApprovalStopped })
	stopped := rh.postForm(reviewOwnerA, approvalPath(job), form)
	assertSafeRedirect(t, stopped, dashboard.PortableApprovalRejected)
	if strings.Contains(stopped.Header().Get("Location"), approvalReadyName) || strings.Contains(stopped.Header().Get("Location"), approvalSSN) {
		t.Fatal("stopped approval disclosed contact text")
	}
	portableimport.SetContactApprovalBarrier(nil)
	reopened, err := openPortableStaging(rh.dir, bytes.Repeat([]byte{9}, sha256.Size))
	if err != nil {
		t.Fatal(err)
	}
	rh.repo = reopened
	bindContactApproval(t, rh)
	pending := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "").Body.String()
	if !strings.Contains(pending, dashboard.PortableApprovalPending) || strings.Contains(pending, dashboard.PortableApprovalPublished) || !strings.Contains(pending, approvalReadyName) || strings.Contains(pending, approvalSSN) {
		t.Fatalf("pending status: %s", pending)
	}
	finished := rh.postForm(reviewOwnerA, approvalPath(job), form)
	assertSafeRedirect(t, finished, dashboard.PortableApprovalStoredNotice)
	published := rh.follow(reviewOwnerA, finished).Body.String()
	if !strings.Contains(published, dashboard.PortableApprovalPublished) || strings.Contains(published, dashboard.PortableApprovalPending) {
		t.Fatal("finished approval still looked pending")
	}

	rh = newReviewHarness(t)
	bindContactApproval(t, rh)
	job = confirmReady(t, rh, approvalArchive(t))
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, confirmPath(job), url.Values{"csrf": {reviewCSRF}}), "Source evidence confirmed.")
	body = rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "").Body.String()
	revision = approvalRevision(t, body)
	form = url.Values{
		"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision},
		"source_id": {approvalReadyID, approvalNextID},
	}
	var wg sync.WaitGroup
	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- rh.postForm(reviewOwnerA, approvalPath(job), form)
		}()
	}
	wg.Wait()
	close(results)
	for rec := range results {
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || strings.Contains(loc, approvalReadyName) || strings.Contains(loc, approvalSSN) {
			t.Fatalf("race redirect %d %s", rec.Code, loc)
		}
		message := approvalMessage(rec)
		if message != dashboard.PortableApprovalStoredNotice && message != dashboard.PortableApprovalConflict && message != dashboard.PortableApprovalRejected {
			t.Fatalf("race message %s", loc)
		}
	}
	ctx := context.Background()
	stored, ok, err := rh.repo.ContactApproval(ctx, approvalScope(t, rh, job))
	if err != nil || !ok || stored.Revision != revision || len(stored.Contacts) != 2 {
		t.Fatalf("race seal ok=%v contacts %d revision %s want %s err=%v", ok, len(stored.Contacts), stored.Revision, revision, err)
	}
	resume, err := rh.repo.Resume(ctx, approvalScope(t, rh, job))
	if err != nil || resume.CommitAllowed || resume.DomainWrites != 0 {
		t.Fatalf("race writes %+v %v", resume, err)
	}
}

var errApprovalStopped = errStoppedApproval{}

type errStoppedApproval struct{}

func (errStoppedApproval) Error() string { return "stopped" }

func bindContactApproval(t *testing.T, rh *reviewHarness) *portableapproval.Service {
	t.Helper()
	svc, err := portableapproval.New(rh.repo, rh.users, nil, rh.audit)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(settings.NewMemory(), nopAuditor{})
	if err != nil {
		t.Fatal(err)
	}
	dash, err := dashboard.New(dashboard.Deps{Store: dashboard.NewMemory(), Settings: reg})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := dashboard.NewHandler(dash, nil, rh.principal, func(*http.Request) string { return reviewCSRF }, static.FS, shell.FS, dashtpl.FS, admin.FS)
	if err != nil {
		t.Fatal(err)
	}
	handler.Portable = &portableReviewAdmin{app: &App{
		portableStaging: rh.repo, Audit: rh.audit, portableSource: rh.source, portableApproval: svc,
	}}
	rh.h = handler.Routes()
	return svc
}

func approvalSelection(t *testing.T, rh *reviewHarness, job string) portableapproval.Selection {
	t.Helper()
	admin := reviewPrincipal(reviewOwnerA)
	binding, err := rh.source.Recall(context.Background(), admin, rh.repo.InstallationID(), job)
	if err != nil {
		t.Fatal(err)
	}
	return portableapproval.Selection{
		FirmID: rh.repo.InstallationID(), JobID: job, ProfileID: binding.ProfileID,
		EvidenceReference: binding.EvidenceReference, EvidenceRevision: binding.EvidenceRevision,
	}
}

func approvalScope(t *testing.T, rh *reviewHarness, job string) portableimport.Scope {
	t.Helper()
	return portableimport.Scope{Owner: rh.repo.InstallationID(), Job: job}
}

func approvalPath(job string) string {
	return dashboard.PortableReviewPath + "/" + job + "/contacts"
}

func approvalRevision(t *testing.T, body string) string {
	t.Helper()
	const marker = `name="revision" value="`
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatalf("revision missing: %s", body)
	}
	rest := body[i+len(marker):]
	j := strings.Index(rest, `"`)
	if j != sha256.Size*2 {
		t.Fatalf("revision %q", rest[:min(j, 80)])
	}
	return rest[:j]
}

func approvalMessage(rec *httptest.ResponseRecorder) string {
	loc := rec.Header().Get("Location")
	u, err := url.Parse(loc)
	if err != nil {
		return ""
	}
	if msg := u.Query().Get("error"); msg != "" {
		return msg
	}
	return u.Query().Get("notice")
}

func approvalArchive(t *testing.T) []byte {
	t.Helper()
	lines := []string{
		`{"id":"` + approvalReadyID + `","kind":"person","full_name":"` + approvalReadyName + `","archived":false,"ssn_ein":"` + approvalSSN + `"}`,
		`{"id":"` + approvalNextID + `","kind":"person","full_name":"` + approvalNextName + `","archived":false}`,
		`{"id":"` + approvalHeldID + `","display_name":"Ada","full_name":"Grace","kind":"person"}`,
		`{"id":"` + approvalMappedID + `","kind":"person","full_name":"Mapped Secret","archived":false,"created_by":"` + approvalMappedBy + `"}`,
	}
	return contactApprovalArchive(t, lines)
}

func contactApprovalArchive(t *testing.T, lines []string) []byte {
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
	manifest, err := json.Marshal(map[string]any{
		"format": "togavsu-portable-data", "format_version": 1, "export_id": "exp-approval-synthetic",
		"application_version": "dev", "created_at": "2026-12-18T15:04:00Z", "completeness": "partial",
		"source_system": reviewSystem, "source_dataset_id": reviewDataset,
		"entities": []map[string]any{{"name": "contacts", "count": len(lines), "schema": "schemas/contacts.schema.json"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	members := []struct{ name, contents string }{
		{"manifest.json", string(manifest)},
		{"README.txt", "Synthetic portable archive\n"},
		{"schemas/contacts.schema.json", schema},
		{"data/contacts.jsonl", strings.Join(lines, "\n") + "\n"},
	}
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	var checksums strings.Builder
	for _, member := range members {
		entry, err := writer.Create(member.name)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.New()
		if _, err := io.WriteString(io.MultiWriter(entry, hash), member.contents); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&checksums, "%x  %s\n", hash.Sum(nil), member.name)
	}
	entry, err := writer.Create("checksums.sha256")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(entry, checksums.String()); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}
