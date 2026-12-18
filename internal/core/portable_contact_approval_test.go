package core

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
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
	approvalReadyName = "Ready <b>Name</b> One"
	approvalReadyHTML = "Ready &lt;b&gt;Name&lt;/b&gt; One"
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
	for _, hidden := range []string{"<b>Name</b>", approvalSSN, approvalMappedBy, approvalHeldID, approvalMappedID, reviewSystem, reviewDataset} {
		if strings.Contains(body, hidden) {
			t.Fatalf("page disclosed %q", hidden)
		}
	}
	for _, want := range []string{approvalReadyHTML, approvalNextName, approvalReadyID, approvalNextID, "<td>person</td>", "new</td>", "Sensitive identifier on file", "Approve every eligible contact", dashboard.PortableApprovalNone, "Commit is not available", "does not write firm records"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
	if strings.Count(body, "Sensitive identifier on file") != 1 {
		t.Fatal("sensitive identifier fact was not limited to the contact that has one")
	}
	if approveAllForm(t, body) == "" || strings.Contains(approveAllForm(t, body), "source_id") {
		t.Fatal("approve-all form posted source ids")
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
	if !strings.Contains(otherPage.Body.String(), dashboard.PortableReviewUnavailable) || strings.Contains(otherPage.Body.String(), approvalReadyID) || strings.Contains(otherPage.Body.String(), revision) {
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
	if previewRevision == revision || !strings.Contains(previewBody, `value="1" checked`) || strings.Contains(previewBody, `value="0" checked`) {
		t.Fatalf("preview revision %s body checked wrong", previewRevision)
	}
	if !strings.Contains(previewBody, approvalNextName) || !strings.Contains(previewBody, approvalReadyHTML) || strings.Contains(previewBody, "<b>Name</b>") || strings.Contains(previewBody, approvalSSN) {
		t.Fatal("preview hid the contact identity or disclosed the identifier")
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
	if !strings.Contains(storedPage, approvalNextName) || !strings.Contains(storedPage, approvalReadyHTML) || strings.Contains(storedPage, "<b>Name</b>") || strings.Contains(storedPage, approvalSSN) || strings.Contains(storedPage, ">Approve<") {
		t.Fatal("stored page hid the contact identity, disclosed the identifier, or offered an unbound approve button")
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
	if !strings.Contains(restartedBody, approvalNextName) || !strings.Contains(restartedBody, approvalReadyHTML) || strings.Contains(restartedBody, "<b>Name</b>") || strings.Contains(restartedBody, approvalSSN) {
		t.Fatal("restart hid the contact identity or disclosed the identifier")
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
	if strings.Contains(stopped.Header().Get("Location"), approvalReadyName) || strings.Contains(stopped.Header().Get("Location"), approvalReadyHTML) || strings.Contains(stopped.Header().Get("Location"), approvalSSN) {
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
	if !strings.Contains(pending, dashboard.PortableApprovalPending) || strings.Contains(pending, dashboard.PortableApprovalPublished) || !strings.Contains(pending, approvalReadyHTML) || strings.Contains(pending, approvalSSN) || strings.Contains(pending, "<b>Name</b>") {
		t.Fatalf("pending status disclosed or hid the contact")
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

func TestPortableContactApprovalLargeSelection(t *testing.T) {
	const count = 1500
	rh := newReviewHarness(t)
	bindContactApproval(t, rh)
	job := confirmReady(t, rh, approvalBulkArchive(t, count))
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, confirmPath(job), url.Values{"csrf": {reviewCSRF}}), "Source evidence confirmed.")
	body := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "").Body.String()
	firstID := approvalBulkID(1)
	lastID := approvalBulkID(count)
	for _, want := range []string{firstID, lastID, "Listed Contact 1", "Listed Contact 1499", "Sensitive Preview Person", "Sensitive identifier on file", "Approve every eligible contact"} {
		if !strings.Contains(body, want) {
			t.Fatalf("large page missing %q", want)
		}
	}
	if strings.Contains(body, approvalSSN) {
		t.Fatal("large page disclosed the identifier")
	}
	allForm := approveAllForm(t, body)
	if strings.Contains(allForm, "source_id") || len(allForm) > 64<<10 {
		t.Fatalf("approve-all form is not bounded: %d bytes", len(allForm))
	}
	revision := approvalRevision(t, allForm)
	ctx := context.Background()
	scope := approvalScope(t, rh, job)
	stale := url.Values{"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {strings.Repeat("ab", 32)}, "selection": {"all"}}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), stale), dashboard.PortableApprovalStale)
	tampered := url.Values{"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "selection": {"all"}, "source_id": {firstID}}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), tampered), dashboard.PortableApprovalRejected)
	if _, ok, err := rh.repo.ContactApproval(ctx, scope); err != nil || ok {
		t.Fatalf("rejected input stored a seal ok=%v err=%v", ok, err)
	}
	approved := url.Values{"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "selection": {"all"}}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), approved), dashboard.PortableApprovalStoredNotice)
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), approved), dashboard.PortableApprovalStoredNotice)
	stored, ok, err := rh.repo.ContactApproval(ctx, scope)
	if err != nil || !ok || stored.Revision != revision || len(stored.Contacts) != count {
		t.Fatalf("large seal ok=%v contacts %d revision match %v err=%v", ok, len(stored.Contacts), stored.Revision == revision, err)
	}
	resume, err := rh.repo.Resume(ctx, scope)
	if err != nil || resume.CommitAllowed || resume.DomainWrites != 0 {
		t.Fatalf("large preview writes %+v %v", resume, err)
	}
	subset := url.Values{"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "source_id": {firstID}}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), subset), dashboard.PortableApprovalStale)
}

func TestPortableContactApprovalLargeSubset(t *testing.T) {
	const count = 1500
	rh := newReviewHarness(t)
	bindContactApproval(t, rh)
	job := confirmReady(t, rh, approvalBulkArchive(t, count))
	csrf := url.Values{"csrf": {reviewCSRF}}
	confirmed := rh.postForm(reviewOwnerA, confirmPath(job), csrf)
	assertSafeRedirect(t, confirmed, "Source evidence confirmed.")
	body := rh.follow(reviewOwnerA, confirmed).Body.String()
	allRevision := approvalRevision(t, body)
	excluded := approvalBulkID(count)
	wide := url.Values{}
	for i := 1; i < count; i++ {
		wide.Add("source_id", approvalBulkID(i))
	}
	if len(wide.Encode()) <= 64<<10 {
		t.Fatal("uuid subset did not exceed 64 KiB")
	}
	if !strings.Contains(body, `src="/ui/static/portable-contact-selection.js"`) ||
		!strings.Contains(body, `name="offer_revision" value="`+allRevision+`"`) {
		t.Fatal("subset form is missing the mask script or offer revision")
	}
	mask := subsetMask(count - 1)
	form := url.Values{"csrf": {reviewCSRF}, "intent": {"preview"}, "revision": {allRevision}, "offer_revision": {allRevision}, "mask": {mask}}
	if len(form.Encode()) > 64<<10 {
		t.Fatalf("compact subset is %d bytes", len(form.Encode()))
	}
	form.Set("offer_revision", strings.Repeat("cd", 32))
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), form), dashboard.PortableApprovalStale)
	form.Set("offer_revision", allRevision)
	preview := rh.postForm(reviewOwnerA, approvalPath(job), form)
	if preview.Code != http.StatusOK {
		t.Fatalf("subset preview: status %d, notice %q", preview.Code, approvalMessage(preview))
	}
	previewBody := preview.Body.String()
	revision := approvalRevision(t, previewBody)
	_, rest, found := strings.Cut(previewBody, `name="offer_revision" value="`)
	offerRevision, _, closed := strings.Cut(rest, `"`)
	if !found || !closed || offerRevision != allRevision {
		t.Fatal("subset preview omitted or changed the rendered full-offer revision")
	}
	if revision == allRevision {
		t.Fatal("subset preview retained the full-selection revision")
	}
	if strings.Contains(preview.Body.String(), `value="1499" checked`) || !strings.Contains(preview.Body.String(), excluded) {
		t.Fatal("subset preview dropped the excluded contact or checked it")
	}
	staleMask := url.Values{"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {strings.Repeat("cd", 32)}, "offer_revision": {allRevision}, "mask": {mask}}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), staleMask), dashboard.PortableApprovalStale)
	if _, ok, err := rh.repo.ContactApproval(context.Background(), approvalScope(t, rh, job)); err != nil || ok {
		t.Fatalf("stale subset stored a seal ok=%v err=%v", ok, err)
	}
	form.Set("intent", "approve")
	form.Set("revision", revision)
	form.Set("offer_revision", offerRevision)
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), form), dashboard.PortableApprovalStoredNotice)
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), form), dashboard.PortableApprovalStoredNotice)
	stored, ok, err := rh.repo.ContactApproval(context.Background(), approvalScope(t, rh, job))
	if err != nil || !ok || stored.Revision != revision || len(stored.Contacts) != count-1 {
		t.Fatalf("subset seal: stored=%v contacts=%d err=%v", ok, len(stored.Contacts), err)
	}
	for _, contact := range stored.Contacts {
		if contact.SourceID == excluded {
			t.Fatal("excluded contact was approved")
		}
	}
	tampered := url.Values{"csrf": {reviewCSRF}, "intent": {"approve"}, "revision": {revision}, "mask": {mask}, "source_id": {excluded}}
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, approvalPath(job), tampered), dashboard.PortableApprovalRejected)
	kept, ok, err := rh.repo.ContactApproval(context.Background(), approvalScope(t, rh, job))
	if err != nil || !ok || kept.Revision != revision || len(kept.Contacts) != count-1 {
		t.Fatalf("tamper changed the seal: ok=%v contacts=%d err=%v", ok, len(kept.Contacts), err)
	}
}

func TestContactApprovalCSRFStopsBeforeTheSelection(t *testing.T) {
	job := strings.Repeat("ab", sha256.Size)
	path := dashboard.PortableReviewPath + "/" + job + "/contacts"
	body := "csrf=" + reviewCSRF + "&intent=approve&mask=ff"
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := urlencodedCSRF(req); got != reviewCSRF {
		t.Fatalf("csrf %q", got)
	}
	replayed, err := io.ReadAll(req.Body)
	if err != nil || string(replayed) != body {
		t.Fatalf("replay %q %v", replayed, err)
	}
	var read int
	rest := strings.Repeat("x", 1<<20)
	req = httptest.NewRequest(http.MethodPost, path, io.NopCloser(readerFunc(func(p []byte) (int, error) {
		if read >= len(rest) {
			return 0, io.EOF
		}
		n := copy(p, rest[read:])
		read += n
		return n, nil
	})))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if got := urlencodedCSRF(req); got != "" {
		t.Fatalf("missing csrf returned %q", got)
	}
	if read > contactApprovalCSRFBytes {
		t.Fatalf("csrf probe read %d bytes", read)
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func subsetMask(count int) string {
	raw := make([]byte, (count+7)>>3)
	for i := 0; i < count; i++ {
		raw[i>>3] |= 1 << (i & 7)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func approveAllForm(t *testing.T, body string) string {
	t.Helper()
	const start = `<form id="approve-all-contacts"`
	i := strings.Index(body, start)
	if i < 0 {
		t.Fatal("approve-all form missing")
	}
	rest := body[i:]
	j := strings.Index(rest, "</form>")
	if j < 0 {
		t.Fatal("approve-all form was not closed")
	}
	return rest[:j]
}

func approvalBulkID(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
}

func approvalBulkArchive(t *testing.T, count int) []byte {
	t.Helper()
	lines := make([]string, count)
	for n := 1; n <= count; n++ {
		if n == count {
			lines[n-1] = `{"id":"` + approvalBulkID(n) + `","kind":"person","full_name":"Sensitive Preview Person","archived":false,"ssn_ein":"` + approvalSSN + `"}`
			continue
		}
		lines[n-1] = fmt.Sprintf(`{"id":"%s","kind":"person","full_name":"Listed Contact %d","archived":false}`, approvalBulkID(n), n)
	}
	return approvalZip(t, lines)
}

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
	return approvalZip(t, []string{
		`{"id":"` + approvalReadyID + `","kind":"person","full_name":"` + approvalReadyName + `","archived":false,"ssn_ein":"` + approvalSSN + `"}`,
		`{"id":"` + approvalNextID + `","kind":"person","full_name":"` + approvalNextName + `","archived":false}`,
		`{"id":"` + approvalHeldID + `","display_name":"Ada","full_name":"Grace","kind":"person"}`,
		`{"id":"` + approvalMappedID + `","kind":"person","full_name":"Mapped Secret","archived":false,"created_by":"` + approvalMappedBy + `"}`,
	})
}

func approvalZip(t *testing.T, lines []string) []byte {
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
