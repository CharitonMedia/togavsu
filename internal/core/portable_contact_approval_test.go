package core

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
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
	confirmed := rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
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
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision)), "Source evidence confirmed.")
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
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision)), "Source evidence confirmed.")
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
	assertSafeRedirect(t, rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision)), "Source evidence confirmed.")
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
	confirmed := rh.postForm(reviewOwnerA, confirmPath(job), sourceRevisionForm(reviewCSRF, reviewRevision))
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

func TestPortableContactApprovalRealAuthSubset(t *testing.T) {
	const count = 1500
	ctx := context.Background()
	ids := newApprovalIdentity(t)
	login, err := ids.Login(ctx, "ada@example.test", "correct-horse-battery")
	if err != nil || login.SessionToken == "" || login.CSRFToken == "" || login.User.ID.IsZero() {
		t.Fatal(login, err)
	}
	dir := t.TempDir()
	repo, err := openPortableStaging(dir, bytes.Repeat([]byte{9}, sha256.Size))
	if err != nil {
		t.Fatal(err)
	}
	aud, err := audit.New(audit.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	roles, err := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	users := &reviewDirectory{users: map[domain.ID]domain.User{
		login.User.ID: {Meta: domain.Meta{ID: login.User.ID}, Active: true, Roles: roles},
	}}
	source, err := openPortableSource(repo, aud, users)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := portableapproval.New(repo, users, nil, aud)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{Identity: ids}
	reg, err := settings.New(settings.NewMemory(), nopAuditor{})
	if err != nil {
		t.Fatal(err)
	}
	dash, err := dashboard.New(dashboard.Deps{Store: dashboard.NewMemory(), Settings: reg})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := dashboard.NewHandler(dash, nil, func(r *http.Request) (domain.Principal, error) {
		if r.Method == http.MethodPost && portableContactForm(r.URL.Path) && r.PostForm != nil {
			t.Fatal("approval auth parsed the form before the handler")
		}
		caller, err := app.authenticateRequest(r, false)
		if err != nil {
			return domain.Principal{}, err
		}
		if portableContactForm(r.URL.Path) && r.PostForm != nil {
			t.Fatal("authenticateRequest parsed the approval form")
		}
		return caller.Principal, nil
	}, func(*http.Request) string { return login.CSRFToken }, static.FS, shell.FS, dashtpl.FS, admin.FS)
	if err != nil {
		t.Fatal(err)
	}
	handler.Portable = &portableReviewAdmin{app: &App{
		portableStaging: repo, Audit: aud, portableSource: source, portableApproval: approval,
	}}
	routes := handler.Routes()
	session := &http.Cookie{Name: sessionCookie, Value: login.SessionToken}

	staged := authDo(routes, multipartRequest(t, dashboard.PortableReviewPath, login.CSRFToken, approvalBulkArchive(t, count)), session)
	if staged.Code != http.StatusSeeOther {
		t.Fatalf("stage %d %s %s", staged.Code, staged.Header().Get("Location"), staged.Body.String())
	}
	job := strings.Trim(strings.TrimPrefix(strings.Split(staged.Header().Get("Location"), "?")[0], dashboard.PortableReviewPath), "/")
	intake := sourceIntakeForm()
	intake.Set("csrf", login.CSRFToken)
	for _, step := range []struct {
		path, notice string
		form         url.Values
	}{
		{sourcePath(job), "Independent evidence saved.", intake},
		{reviewPath(job), "Evidence review recorded.", sourceRevisionForm(login.CSRFToken, reviewRevision)},
		{confirmPath(job), "Source evidence confirmed.", sourceRevisionForm(login.CSRFToken, reviewRevision)},
	} {
		rec := authForm(routes, step.path, step.form, session)
		if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), url.QueryEscape(step.notice)) {
			t.Fatalf("%s: %d %s", step.path, rec.Code, rec.Header().Get("Location"))
		}
	}
	page := authForm(routes, dashboard.PortableReviewPath+"/"+job, nil, session)
	if page.Code != http.StatusOK {
		t.Fatalf("review %d", page.Code)
	}
	shown := renderedSelectionFormFrom(t, page.Body.String())
	if shown.OfferRevision == "" || shown.Revision == "" {
		t.Fatal("review page omitted a rendered revision")
	}
	excluded := shown.Picks[len(shown.Picks)-1]
	checked := make([]int, 0, len(shown.Picks)-1)
	wide := url.Values{}
	for _, pick := range shown.Picks {
		if pick.Index == excluded.Index {
			continue
		}
		checked = append(checked, pick.Index)
		wide.Add("source_id", pick.ID)
	}
	if len(wide.Encode()) <= dashboard.PortableApprovalFormBytes {
		t.Fatal("uuid subset fits in the approval body budget")
	}
	previewForm := shown.values("preview", browserSelectionMask(len(shown.Picks), checked))
	if len(previewForm.Encode()) > dashboard.PortableApprovalFormBytes {
		t.Fatalf("compact request is %d bytes", len(previewForm.Encode()))
	}
	preview := authForm(routes, approvalPath(job), previewForm, session)
	if preview.Code != http.StatusOK {
		t.Fatalf("preview %d %s", preview.Code, preview.Header().Get("Location"))
	}
	previewed := renderedSelectionFormFrom(t, preview.Body.String())
	if previewed.OfferRevision != shown.OfferRevision {
		t.Fatal("subset preview changed the rendered full offer revision")
	}
	if previewed.Revision == "" || previewed.Revision == previewed.OfferRevision {
		t.Fatal("subset revision is not distinct from the full offer revision")
	}
	var selected []string
	var previewChecked []int
	for _, pick := range previewed.Picks {
		if pick.Index == excluded.Index {
			if pick.Checked || pick.ID != excluded.ID {
				t.Fatalf("excluded contact rendered as %+v", pick)
			}
			continue
		}
		if !pick.Checked {
			t.Fatalf("preview left %s unchecked", pick.ID)
		}
		previewChecked = append(previewChecked, pick.Index)
		selected = append(selected, pick.ID)
	}
	if len(selected) != count-1 {
		t.Fatalf("previewed selection %d", len(selected))
	}
	approveForm := previewed.values("approve", browserSelectionMask(len(previewed.Picks), previewChecked))
	if len(approveForm.Encode()) > dashboard.PortableApprovalFormBytes {
		t.Fatalf("approval request is %d bytes", len(approveForm.Encode()))
	}
	reject := func(form url.Values, why string) {
		t.Helper()
		rec := authForm(routes, approvalPath(job), form, session)
		if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), url.QueryEscape(dashboard.PortableApprovalStale)) {
			t.Fatalf("%s: %d %s", why, rec.Code, rec.Header().Get("Location"))
		}
	}
	staleRevision := previewed.values("approve", approveForm.Get("mask"))
	staleRevision.Set("revision", strings.Repeat("cd", 32))
	reject(staleRevision, "stale revision")
	editedOffer := previewed.values("approve", approveForm.Get("mask"))
	editedOffer.Set("offer_revision", strings.Repeat("ab", 32))
	reject(editedOffer, "edited offer revision")
	clearedOffer := previewed.values("approve", approveForm.Get("mask"))
	clearedOffer.Set("offer_revision", "")
	reject(clearedOffer, "empty offer revision")
	editedSelection := previewed.values("approve", browserSelectionMask(len(previewed.Picks), previewChecked[1:]))
	reject(editedSelection, "edited selection")
	if _, ok, err := repo.ContactApproval(ctx, portableimport.Scope{Owner: repo.InstallationID(), Job: job}); err != nil || ok {
		t.Fatalf("rejected approval stored a seal ok=%v err=%v", ok, err)
	}
	approved := authForm(routes, approvalPath(job), approveForm, session)
	if approved.Code != http.StatusSeeOther || !strings.Contains(approved.Header().Get("Location"), url.QueryEscape(dashboard.PortableApprovalStoredNotice)) {
		t.Fatalf("approve %d %s", approved.Code, approved.Header().Get("Location"))
	}
	stored, ok, err := repo.ContactApproval(ctx, portableimport.Scope{Owner: repo.InstallationID(), Job: job})
	if err != nil || !ok || stored.Revision != previewed.Revision || len(stored.Contacts) != len(selected) {
		t.Fatalf("seal ok=%v contacts %d revision match %v err=%v", ok, len(stored.Contacts), stored.Revision == previewed.Revision, err)
	}
	for i, contact := range stored.Contacts {
		if contact.SourceID != selected[i] {
			t.Fatalf("seal %s previewed %s", contact.SourceID, selected[i])
		}
	}
}

type renderedPick struct {
	Index   int
	ID      string
	Checked bool
}

type renderedSelectionForm struct {
	CSRF, Revision, OfferRevision string
	Picks                         []renderedPick
}

func (f renderedSelectionForm) values(intent, mask string) url.Values {
	return url.Values{
		"csrf": {f.CSRF}, "revision": {f.Revision}, "offer_revision": {f.OfferRevision},
		"intent": {intent}, "mask": {mask},
	}
}

// browserSelectionMask is the formdata handler in portable-contact-selection.js.
// Bit i of the ordered checkboxes is set when that box is checked, and the
// bytes are raw base64url. The script removes the pick fields before the post.
func browserSelectionMask(count int, picks []int) string {
	raw := make([]byte, (count+7)>>3)
	for _, index := range picks {
		raw[index>>3] |= 1 << (index & 7)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func renderedSelectionFormFrom(t *testing.T, body string) renderedSelectionForm {
	t.Helper()
	const start = `<form id="approve-selected-contacts"`
	i := strings.Index(body, start)
	if i < 0 {
		t.Fatal("selection form missing")
	}
	form := body[i:]
	if j := strings.Index(form, "</form>"); j >= 0 {
		form = form[:j]
	}
	if !strings.Contains(body, `src="/ui/static/portable-contact-selection.js"`) {
		t.Fatal("selection script missing")
	}
	out := renderedSelectionForm{
		CSRF: hiddenInput(t, form, "csrf"), Revision: hiddenInput(t, form, "revision"),
		OfferRevision: hiddenInput(t, form, "offer_revision"),
	}
	re := regexp.MustCompile(`name="pick" value="([0-9]+)"( checked)?> <code>([^<]*)</code>`)
	for _, match := range re.FindAllStringSubmatch(form, -1) {
		n, err := strconv.Atoi(match[1])
		if err != nil {
			t.Fatal(err)
		}
		out.Picks = append(out.Picks, renderedPick{
			Index: n, ID: html.UnescapeString(match[3]), Checked: match[2] != "",
		})
	}
	if len(out.Picks) == 0 {
		t.Fatal("selection form has no contacts")
	}
	return out
}

func hiddenInput(t *testing.T, form, name string) string {
	t.Helper()
	marker := `<input type="hidden" name="` + name + `" value="`
	i := strings.Index(form, marker)
	if i < 0 {
		t.Fatalf("hidden %s missing", name)
	}
	rest := form[i+len(marker):]
	j := strings.Index(rest, `"`)
	if j < 0 {
		t.Fatalf("hidden %s unclosed", name)
	}
	return html.UnescapeString(rest[:j])
}

func checkedApprovalIDs(t *testing.T, body string) []string {
	t.Helper()
	idRe := regexp.MustCompile(`00000000-0000-4000-8000-[0-9]{12}`)
	var ordered []string
	seen := map[string]struct{}{}
	for _, id := range idRe.FindAllString(body, -1) {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		ordered = append(ordered, id)
	}
	var selected []string
	for _, match := range regexp.MustCompile(`name="pick" value="([0-9]+)" checked`).FindAllStringSubmatch(body, -1) {
		n, err := strconv.Atoi(match[1])
		if err != nil || n < 0 || n >= len(ordered) {
			t.Fatalf("pick %q of %d", match[1], len(ordered))
		}
		selected = append(selected, ordered[n])
	}
	return selected
}

func selectedContains(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

func authForm(routes http.Handler, path string, form url.Values, session *http.Cookie) *httptest.ResponseRecorder {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(http.MethodGet, path, body)
	if form != nil {
		req = httptest.NewRequest(http.MethodPost, path, body)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return authDo(routes, req, session)
}

func authDo(routes http.Handler, req *http.Request, session *http.Cookie) *httptest.ResponseRecorder {
	req.AddCookie(session)
	rec := httptest.NewRecorder()
	routes.ServeHTTP(rec, req)
	return rec
}

type approvalResetMail struct{}

func (approvalResetMail) SendPasswordReset(string, string) error { return nil }

func newApprovalIdentity(t *testing.T) *identity.Service {
	t.Helper()
	aud, err := audit.New(audit.NewMemory(), func() time.Time { return time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC) })
	if err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(settings.NewMemory(), aud)
	if err != nil {
		t.Fatal(err)
	}
	mem := identity.NewMemory()
	svc, err := identity.New(identity.Deps{
		Users: mem.Users(), Sessions: mem.Sessions(), Passwords: mem.Passwords(),
		TOTP: mem.TOTP(), Recovery: mem.Recovery(), Tokens: mem.Tokens(),
		Audit: aud, Settings: reg, Key: bytes.Repeat([]byte{7}, 32), Now: func() time.Time {
			return time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
		}, Mail: approvalResetMail{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Setup(context.Background(), identity.SetupInput{
		FirmName: "Synthetic Firm", TimeZone: "UTC", AdminName: "Ada Admin",
		AdminEmail: "ada@example.test", Password: "correct-horse-battery", BackupPassphrase: "backup-passphrase",
	}); err != nil {
		t.Fatal(err)
	}
	return svc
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
