package core

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portableexport"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/web/static"
	"github.com/CharitonMedia/togavsu/web/templates/admin"
	dashtpl "github.com/CharitonMedia/togavsu/web/templates/dashboard"
	"github.com/CharitonMedia/togavsu/web/templates/shell"
)

const (
	reviewCSRF      = "csrf-token-ok"
	reviewOwnerA    = "user-admin-a"
	reviewOwnerB    = "user-admin-b"
	reviewSecretID  = "src-secret-quay-8841"
	reviewSecretWho = "Quay Secret Person"
	reviewSecretAlt = "OTHER-SECRET-DISPLAY-8841"
	reviewExportID  = "exp-secret-export-8841"
	reviewDataset   = "dataset-secret-77"
	reviewSystem    = "secret-system-marker"
	reviewGarbage   = "NOT-A-ZIP-SECRET-PAYLOAD-8841"
)

func TestEvidenceHistoryFollowsPublishedPredecessors(t *testing.T) {
	history := evidenceHistory{previous: map[string][]string{
		"revision A": nil,
		"revision C": {"revision A"},
		"revision B": nil,
	}}
	if !history.stale("revision A") || !history.stale("revision B") || !history.stale("revision C") {
		t.Fatal("a fork must not authorize any already published revision")
	}
	delete(history.previous, "revision A")
	if !history.stale("revision A") {
		t.Fatal("a missing publication cannot erase a recorded supersession")
	}
	history.previous["revision D"] = []string{"revision C", "revision B"}
	if history.stale("revision D") || !history.stale("revision C") || !history.stale("revision B") {
		t.Fatal("the new publication must supersede both branches")
	}
}

func TestPublicReviewOmitsProtectedAggregates(t *testing.T) {
	preview := portableimport.Preview{
		ClaimedSourceSystem: reviewSystem, ClaimedSourceDatasetID: reviewDataset, ExportID: reviewExportID,
		SourceBinding: "unverified", Completeness: "partial", DeclarationCheck: "passed",
		RecordShapeCheck: "findings", SchemaKeywords: "not_applied", Authorization: "not_evaluated",
		ContentDigest: "abc123secret-digest", ReviewBlocked: true,
		Records: []portableimport.StagedRecord{{
			Identity: portableimport.Identity{Entity: "contacts", SourceID: reviewSecretID},
		}},
		Findings: []portableimport.Finding{{
			Code: "malformed_record", Entity: "contacts", SourceID: reviewSecretID,
			Message: "record does not match the staged shape",
		}, {
			Code: "leaked", SourceID: reviewSecretWho, Message: reviewSecretWho,
		}},
		Coverage: []portableimport.EntityCoverage{{Entity: "contacts", Declared: 4, Ready: 3, Held: 1}},
	}
	page := publicReview("abc", preview)
	raw, err := json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{reviewSecretID, reviewSecretWho, reviewExportID, reviewDataset, reviewSystem, "abc123secret-digest", "contacts"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("review JSON disclosed %q: %s", secret, raw)
		}
	}
	if !page.ProtectedWithheld || page.CommitAllowed || page.DomainWrites != 0 || page.Authorization != "not_evaluated" {
		t.Fatalf("status %+v", page)
	}
	preview.Findings = []portableimport.Finding{{Code: "reconciliation_mismatch", Entity: "invoices", SourceID: reviewSecretAlt}}
	if changed := publicReview("abc", preview); !reflect.DeepEqual(changed, page) {
		t.Fatalf("review exposes record-level differences: %+v vs %+v", page, changed)
	}
	preview.Findings = nil
	preview.ReviewBlocked = false
	preview.RecordShapeCheck = "passed"
	if clean := publicReview("abc", preview); !reflect.DeepEqual(clean, page) {
		t.Fatalf("review exposes whether protected findings exist: %+v vs %+v", clean, page)
	}
	preview.ReviewBlocked = true
	preview.Findings = append(preview.Findings,
		portableimport.Finding{Code: "module_data_excluded", Message: reviewSecretWho},
		portableimport.Finding{Code: "unsupported_entity", Entity: reviewSecretID, Message: reviewSecretAlt},
	)
	page = publicReview("abc", preview)
	if !page.ModuleDataExcluded || !page.UnsupportedTypes {
		t.Fatalf("review omits archive-level exceptions: %+v", page)
	}
	raw, err = json.Marshal(page)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{reviewSecretID, reviewSecretWho, reviewSecretAlt} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("archive-level status disclosed %q: %s", secret, raw)
		}
	}
}

func TestPortableAnomalyPaginationKeepsLaterFindings(t *testing.T) {
	const count = 129
	findings := make([]portableimport.Finding, count)
	for i := range findings {
		findings[i] = portableimport.Finding{Code: "missing_dependency", Entity: "files", SourceRow: uint64(i + 1), MissingDocumentBytes: true}
	}
	// Converted matters contribute separate mapping findings. Their redundant
	// shape findings must not consume a page of their own.
	hidden := make([]portableimport.Finding, count)
	for i := range hidden {
		hidden[i] = portableimport.Finding{Code: "malformed_record", Entity: "matters", SourceArea: "matters"}
	}
	var first dashboard.PortableReviewPage
	paginatePortableAnomalies(&first, "1", hidden, findings[:100], findings[100:])
	if len(first.Anomalies) != count-1 || first.Anomalies[0].Row != 1 || first.AnomalyNext != 2 {
		t.Fatalf("filtered findings took space on the first page: %+v", first)
	}
	var page dashboard.PortableReviewPage
	paginatePortableAnomalies(&page, "2", hidden, findings[:100], findings[100:])
	if len(page.Anomalies) != 1 || page.Anomalies[0].Row != count || page.AnomalyPrevious != 1 || page.AnomalyNext != 0 ||
		!strings.Contains(page.Anomalies[0].FollowUp, "upload it manually") {
		t.Fatalf("unexpected second page: %+v", page)
	}
}

func TestPortableAnomaliesDescribeActionsWithoutSourceValues(t *testing.T) {
	findings := []portableimport.Finding{
		{Code: "missing_dependency", Entity: "file_versions", SourceRow: 7, SourceID: reviewSecretID, Message: reviewSecretWho},
		{Code: "unreferenced_document", Entity: reviewSecretAlt},
		{Code: "unsupported_entity", Entity: "users"},
		{Code: "malformed_record", Entity: "contacts", SourceArea: "companies", SourceRow: 3},
	}
	items := portableAnomalies(findings)
	if len(items) != 4 || items[0].Stream != "file_versions" || items[0].Row != 7 ||
		items[0].FollowUp == "" || items[1].Stream != "" || !strings.Contains(items[1].FollowUp, "Upload") ||
		items[2].Stream != "users" || items[2].Row != 0 ||
		items[3].Stream != "MyCase companies CSV" || items[3].Row != 3 {
		t.Fatalf("unexpected anomaly list: %+v", items)
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{reviewSecretID, reviewSecretWho, reviewSecretAlt} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("anomaly list exposed a source value: %s", raw)
		}
	}
}

func TestPortableStagingCleanupRemovesFailedAndExpiredUploads(t *testing.T) {
	rh := newReviewHarness(t)
	ctx := context.Background()
	reg, err := settings.New(settings.NewMemory(), nopAuditor{})
	if err != nil {
		t.Fatal(err)
	}
	app := &App{portableStaging: rh.repo, Settings: reg}
	archive := syntheticArchive(t)
	var scopes []portableimport.Scope
	for range 2 {
		job, err := newOpaqueJob()
		if err != nil {
			t.Fatal(err)
		}
		scope := portableimport.Scope{Owner: reviewOwnerA, Job: job}
		if _, err := rh.repo.Stage(ctx, scope, bytes.NewReader(archive), int64(len(archive))); err != nil {
			t.Fatal(err)
		}
		scopes = append(scopes, scope)
	}
	disconnected, cancel := context.WithCancel(ctx)
	cancel()
	cancelFailedPortableUpload(disconnected, rh.repo, scopes[0])
	if _, err := rh.repo.Resume(ctx, scopes[0]); !errors.Is(err, portableimport.ErrCancelled) {
		t.Fatalf("stage survived a failed upload cleanup: %v", err)
	}
	if err := app.sweepPortableStaging(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := rh.repo.Resume(ctx, scopes[1]); err != nil {
		t.Fatalf("cleanup deleted a recent stage: %v", err)
	}
	if err := app.sweepPortableStaging(ctx, time.Now().AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	for _, scope := range scopes {
		if _, err := rh.repo.Resume(ctx, scope); !errors.Is(err, portableimport.ErrNotPublished) {
			t.Fatalf("expired staging is still present: %v", err)
		}
	}
}

func TestPortableReviewCancellationRetriesCleanup(t *testing.T) {
	rh := newReviewHarness(t)
	staged := rh.upload(reviewOwnerA, syntheticArchive(t))
	if staged.Code != http.StatusSeeOther {
		t.Fatalf("stage: %d %s", staged.Code, staged.Header().Get("Location"))
	}
	job := strings.Trim(strings.TrimPrefix(strings.Split(staged.Header().Get("Location"), "?")[0], dashboard.PortableReviewPath), "/")
	if !validReviewJob(job) {
		t.Fatalf("job %q", job)
	}
	var pending string
	err := filepath.WalkDir(filepath.Join(rh.dir, portableImportDir), func(path string, entry os.DirEntry, err error) error {
		if err == nil && entry.Name() == "published" && !entry.IsDir() {
			pending = filepath.Join(filepath.Dir(path), "pending")
		}
		return err
	})
	if err != nil || pending == "" {
		t.Fatalf("staged snapshot not found: %v", err)
	}
	if err := os.Mkdir(pending, 0o700); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(pending, "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cancelPath := dashboard.PortableReviewPath + "/" + job + "/cancel"
	form := url.Values{"csrf": {reviewCSRF}}
	failed := rh.postForm(reviewOwnerA, cancelPath, form)
	if strings.Contains(failed.Header().Get("Location"), "notice=") {
		t.Fatalf("cancel acknowledged failed cleanup: %s", failed.Header().Get("Location"))
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	retried := rh.postForm(reviewOwnerA, cancelPath, form)
	if !strings.Contains(retried.Header().Get("Location"), "notice=") {
		t.Fatalf("retry did not acknowledge cleanup: %s", retried.Header().Get("Location"))
	}
	if _, err := os.Stat(pending); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("retry left pending staging behind: %v", err)
	}
}

func TestPortableReviewScreen(t *testing.T) {
	rh := newReviewHarness(t)
	logs := bytes.Buffer{}
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	before := multipartTemps()

	if rec := rh.do(http.MethodGet, dashboard.PortableReviewPath, "", "", nil, ""); rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "/login") {
		t.Fatalf("signed-out GET: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	if rec := rh.do(http.MethodGet, dashboard.PortableReviewPath, reviewOwnerA, string(domain.RoleAttorney), nil, ""); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "have access to this page") {
		t.Fatalf("attorney GET: %d %s", rec.Code, rec.Body.String())
	}
	if rec := rh.do(http.MethodGet, dashboard.PortableReviewPath, "user-client", string(domain.RoleClient), nil, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("client GET: %d", rec.Code)
	}

	blank := rh.do(http.MethodGet, dashboard.PortableReviewPath, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	blankBody := blank.Body.String()
	if blank.Code != http.StatusOK || !strings.Contains(blankBody, "Stage for review") || !strings.Contains(blankBody, "Approval does not write firm records.") {
		t.Fatalf("upload screen: %d %s", blank.Code, blankBody)
	}
	if strings.Contains(blankBody, "Save independent evidence") || strings.Contains(blankBody, "Confirm source evidence") || strings.Contains(blankBody, ">Approve<") {
		t.Fatal("upload screen offers a closed action")
	}

	archive := contradict(t, syntheticArchive(t))
	staged := rh.upload(reviewOwnerA, archive)
	if staged.Code != http.StatusSeeOther {
		t.Fatalf("stage: %d %s", staged.Code, staged.Body.String())
	}
	loc := staged.Header().Get("Location")
	job := strings.Trim(strings.TrimPrefix(strings.Split(loc, "?")[0], dashboard.PortableReviewPath), "/")
	if !validReviewJob(job) {
		t.Fatalf("job %q from %s", job, loc)
	}
	page := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	body := page.Body.String()
	if page.Code != http.StatusOK {
		t.Fatal(body)
	}
	for _, want := range []string{"Review status", "not_evaluated", "This summary omits record details", "validate the export", "Commit is not available", "Cancel review", "Reload", reviewCSRF} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q\n%s", want, body)
		}
	}
	if strings.Contains(body, "record does not match the staged shape") ||
		strings.Contains(body, "Archive format notices") ||
		strings.Contains(body, "excludes module data") ||
		strings.Contains(body, "manifest declares a data type") {
		t.Fatal("page disclosed a protected exception")
	}
	for _, secret := range reviewSecrets(archive) {
		if strings.Contains(body, secret) {
			t.Fatalf("page disclosed %q", secret)
		}
	}
	if strings.Contains(body, ">Approve<") || strings.Contains(body, "Confirm source evidence") || strings.Contains(body, "Record evidence review") {
		t.Fatal("approval or confirmation is offered before evidence is reviewed")
	}
	if !strings.Contains(body, "Save independent evidence") || !strings.Contains(body, "Archive labels, archive metadata, and checkboxes are not verification.") {
		t.Fatal("staged upload is missing independent evidence intake")
	}
	preview, err := rh.repo.Resume(context.Background(), portableimport.Scope{Owner: rh.repo.InstallationID(), Job: job})
	if err != nil {
		t.Fatal(err)
	}
	if preview.ContentDigest == "" || strings.Contains(body, preview.ContentDigest) || strings.Contains(body, preview.ExportID) {
		t.Fatal("protected preview fields were rendered")
	}
	if preview.CommitAllowed || preview.DomainWrites != 0 {
		t.Fatal("staging opened a commit")
	}

	reloaded := rh.postForm(reviewOwnerA, dashboard.PortableReviewPath+"/"+job+"/reload", url.Values{"csrf": {reviewCSRF}})
	if reloaded.Code != http.StatusSeeOther || !strings.Contains(reloaded.Header().Get("Location"), "notice=") {
		t.Fatalf("reload: %d %s", reloaded.Code, reloaded.Header().Get("Location"))
	}
	again := rh.do(http.MethodGet, reloaded.Header().Get("Location"), reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(again.Body.String(), "Review reloaded.") || strings.Contains(again.Body.String(), reviewSecretID) {
		t.Fatalf("reloaded page: %s", again.Body.String())
	}

	unknownJob := strings.Repeat("ab", sha256.Size)
	missing := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+unknownJob, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	other := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerB, string(domain.RoleAdmin), nil, "")
	if missing.Code != http.StatusOK || other.Code != http.StatusOK || reviewCard(missing.Body.String()) == "" || reviewCard(missing.Body.String()) != reviewCard(other.Body.String()) {
		t.Fatalf("cross-owner review differs\nmissing %d %s\nother %d %s", missing.Code, reviewCard(missing.Body.String()), other.Code, reviewCard(other.Body.String()))
	}
	if !strings.Contains(other.Body.String(), dashboard.PortableReviewUnavailable) || strings.Contains(other.Body.String(), reviewSecretID) || strings.Contains(other.Body.String(), "record does not match") {
		t.Fatal("cross-owner response was not the generic unavailable page")
	}
	denied := rh.postForm(reviewOwnerB, dashboard.PortableReviewPath+"/"+job+"/cancel", url.Values{"csrf": {reviewCSRF}})
	if denied.Code != http.StatusSeeOther || !strings.Contains(denied.Header().Get("Location"), url.QueryEscape(dashboard.PortableReviewUnavailable)) {
		t.Fatalf("cross-owner cancel: %d %s", denied.Code, denied.Header().Get("Location"))
	}
	if _, err := rh.repo.Resume(context.Background(), portableimport.Scope{Owner: rh.repo.InstallationID(), Job: job}); err != nil {
		t.Fatal("cross-owner cancel changed the owner's review")
	}

	noCSRF := rh.uploadRaw(reviewOwnerA, archive, "")
	if noCSRF.Code != http.StatusForbidden {
		t.Fatalf("missing csrf: %d %s", noCSRF.Code, noCSRF.Body.String())
	}
	badForm := rh.postForm(reviewOwnerA, dashboard.PortableReviewPath+"/"+job+"/reload", url.Values{"csrf": {"nope"}})
	if badForm.Code != http.StatusForbidden {
		t.Fatalf("bad csrf: %d", badForm.Code)
	}

	garbage := rh.upload(reviewOwnerA, []byte(reviewGarbage))
	if garbage.Code != http.StatusSeeOther || !strings.Contains(garbage.Header().Get("Location"), url.QueryEscape(dashboard.PortableReviewRejected)) || strings.Contains(garbage.Header().Get("Location"), reviewGarbage) {
		t.Fatalf("garbage: %s", garbage.Header().Get("Location"))
	}
	tooBig := bytes.Repeat([]byte(reviewGarbage), 8)
	tooBig = append(tooBig, bytes.Repeat([]byte{'x'}, int(portableArchiveMax)+1-len(tooBig))...)
	over := rh.upload(reviewOwnerA, tooBig)
	if over.Code != http.StatusSeeOther || !strings.Contains(over.Header().Get("Location"), url.QueryEscape(dashboard.PortableReviewTooLarge)) || strings.Contains(over.Header().Get("Location"), reviewGarbage) {
		t.Fatalf("oversize: %s", over.Header().Get("Location"))
	}

	cancelled := rh.postForm(reviewOwnerA, dashboard.PortableReviewPath+"/"+job+"/cancel", url.Values{"csrf": {reviewCSRF}})
	if cancelled.Code != http.StatusSeeOther || !strings.Contains(cancelled.Header().Get("Location"), "notice=") {
		t.Fatalf("cancel: %d %s", cancelled.Code, cancelled.Header().Get("Location"))
	}
	after := rh.do(http.MethodGet, dashboard.PortableReviewPath+"/"+job, reviewOwnerA, string(domain.RoleAdmin), nil, "")
	if !strings.Contains(after.Body.String(), dashboard.PortableReviewCancelled) || strings.Contains(after.Body.String(), reviewSecretWho) {
		t.Fatalf("cancelled page: %s", after.Body.String())
	}
	failedReload := rh.postForm(reviewOwnerA, dashboard.PortableReviewPath+"/"+job+"/reload", url.Values{"csrf": {reviewCSRF}})
	if !strings.Contains(failedReload.Header().Get("Location"), url.QueryEscape(dashboard.PortableReviewCancelled)) {
		t.Fatalf("reload after cancel: %s", failedReload.Header().Get("Location"))
	}

	rows, err := rh.audit.Rows(context.Background(), audit.RowQuery{Entity: "portable_import_stage", EntityID: domain.ID(job)})
	if err != nil {
		t.Fatal(err)
	}
	wantStates := map[string]bool{"stage_requested": true, "staged": true, "cancel_requested": true, "cancelled": true}
	for _, row := range rows {
		if !wantStates[row.NewValue] || row.ActorID != reviewOwnerA || row.Role != string(domain.RoleAdmin) || row.Source != string(domain.SourceUI) || row.Field != "state" || row.CreatedAt.IsZero() {
			t.Fatalf("unexpected stage audit entry: %+v", row)
		}
		delete(wantStates, row.NewValue)
	}
	if len(wantStates) != 0 {
		t.Fatalf("missing stage audit entries: %v", wantStates)
	}

	if treeHas(t, filepath.Join(rh.dir, portableImportDir), reviewSecretWho) || treeHas(t, filepath.Join(rh.dir, portableImportDir), reviewGarbage) {
		t.Fatal("staging directory holds plaintext archive text")
	}
	for name := range multipartTemps() {
		if _, ok := before[name]; !ok {
			t.Fatalf("multipart spilled to %s", name)
		}
	}
	if strings.Contains(logs.String(), reviewSecretWho) || strings.Contains(logs.String(), reviewGarbage) || strings.Contains(logs.String(), reviewSecretID) {
		t.Fatalf("log disclosed archive text: %s", logs.String())
	}
}

func TestNativeMyCaseUploadsEnterEncryptedReview(t *testing.T) {
	const dataset = "synthetic-dataset"
	const contactName = "Synthetic Native Contact"
	const companyName = "Synthetic Native Organization"
	const heldCompany = "Synthetic Organization With Unmapped Phones"
	const heldMobileCompany = "Synthetic Organization With Unmapped Mobile"
	const heldPluralCompany = "Synthetic Organization With Work Phones"
	contactCSV := []byte("MyCase ID,First Name,Work Phone,Work Phone\nMC-1," + contactName + ",555-0101,555-0102\n")
	genericPhoneCSV := []byte("MyCase ID,First Name,Phone\nMC-5," + contactName + ",555-0105\n")
	paddedPhoneCSV := []byte("MyCase ID,First Name,Work Phone \nMC-6," + contactName + ",555-0106\n")
	paddedArchivedCSV := []byte("MyCase ID,First Name,Archived \nMC-7," + contactName + ",yes\n")
	caseCSV := []byte("MyCase ID,Open Date\nMC-2,01/01/2026\n")
	backup := singleMyCaseZIP(t, "companies.csv", "MyCase ID,Company,Work Phone,Work Phone,Phone (Mobile),Work Phones,Automobile,Archivist\n"+
		"MC-3,"+companyName+",,,,,Sedan,Ada\n"+
		"MC-4,"+heldCompany+",555-0103,555-0104,,,,\n"+
		"MC-5,"+heldMobileCompany+",,,555-0105,,,\n"+
		"MC-6,"+heldPluralCompany+",,,,555-0106,,\n")

	for _, tc := range []struct {
		name, format, entity string
		sourceIDs            []string
		data                 []byte
	}{
		{"duplicate work phone", "mycase_contacts", "contacts", []string{"contacts:MC-1"}, contactCSV},
		{"generic phone", "mycase_contacts", "contacts", []string{"contacts:MC-5"}, genericPhoneCSV},
		{"padded work phone", "mycase_contacts", "contacts", []string{"contacts:MC-6"}, paddedPhoneCSV},
		{"padded archive status", "mycase_contacts", "contacts", []string{"contacts:MC-7"}, paddedArchivedCSV},
		{"phone number alias", "mycase_contacts", "contacts", []string{"contacts:MC-8"}, []byte("MyCase ID,First Name,Phone Number\nMC-8," + contactName + ",555-0108\n")},
		{"archive question alias", "mycase_contacts", "contacts", []string{"contacts:MC-9"}, []byte("MyCase ID,First Name,Archived?\nMC-9," + contactName + ",yes\n")},
		{"numbered phone alias", "mycase_contacts", "contacts", []string{"contacts:MC-10"}, []byte("MyCase ID,First Name,Phone1\nMC-10," + contactName + ",555-0110\n")},
		{"joined work phone alias", "mycase_contacts", "contacts", []string{"contacts:MC-11"}, []byte("MyCase ID,First Name,WorkPhone\nMC-11," + contactName + ",555-0111\n")},
		{"joined archive alias", "mycase_contacts", "contacts", []string{"contacts:MC-12"}, []byte("MyCase ID,First Name,IsArchived\nMC-12," + contactName + ",yes\n")},
		{"numbered tel alias", "mycase_contacts", "contacts", []string{"contacts:MC-13"}, []byte("MyCase ID,First Name,Tel1\nMC-13," + contactName + ",555-0113\n")},
		{"cell number alias", "mycase_contacts", "contacts", []string{"contacts:MC-14"}, []byte("MyCase ID,First Name,Cell Number\nMC-14," + contactName + ",555-0114\n")},
		{"joined work cell", "mycase_contacts", "contacts", []string{"contacts:MC-15"}, []byte("MyCase ID,First Name,WorkCell\nMC-15," + contactName + ",555-0115\n")},
		{"joined office tel", "mycase_contacts", "contacts", []string{"contacts:MC-16"}, []byte("MyCase ID,First Name,OfficeTel\nMC-16," + contactName + ",555-0116\n")},
		{"joined fax number", "mycase_contacts", "contacts", []string{"contacts:MC-17"}, []byte("MyCase ID,First Name,FaxNumber\nMC-17," + contactName + ",555-0117\n")},
		{"cellular phone wording", "mycase_contacts", "contacts", []string{"contacts:MC-18"}, []byte("MyCase ID,First Name,Cellular Phone\nMC-18," + contactName + ",555-0118\n")},
		{"parenthesized phone type", "mycase_contacts", "contacts", []string{"contacts:MC-19"}, []byte("MyCase ID,First Name,Phone (Mobile)\nMC-19," + contactName + ",555-0119\n")},
		{"archive flag with value hints", "mycase_contacts", "contacts", []string{"contacts:MC-20"}, []byte("MyCase ID,First Name,Archived (Yes/No)\nMC-20," + contactName + ",Yes\n")},
		{"plural phone label", "mycase_contacts", "contacts", []string{"contacts:MC-21"}, []byte("MyCase ID,First Name,Phones\nMC-21," + contactName + ",555-0121\n")},
		{"cases", "mycase_cases", "matters", []string{"matters:MC-2"}, caseCSV},
		{"companies backup", "mycase_backup", "contacts", []string{"companies:MC-3", "companies:MC-4", "companies:MC-5", "companies:MC-6"}, backup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rh := newReviewHarness(t)
			bindContactApproval(t, rh)
			req := multipartRequest(t, dashboard.PortableReviewPath, reviewCSRF, tc.data,
				[2]string{"source_format", tc.format}, [2]string{"source_dataset_id", dataset})
			req.AddCookie(&http.Cookie{Name: "session", Value: "ok"})
			req.Header.Set("X-Test-User", reviewOwnerA)
			req.Header.Set("X-Test-Role", string(domain.RoleAdmin))
			rec := httptest.NewRecorder()
			rh.h.ServeHTTP(rec, req)
			assertSafeRedirect(t, rec, "Archive staged for review.")
			job := strings.Trim(strings.TrimPrefix(strings.Split(rec.Header().Get("Location"), "?")[0], dashboard.PortableReviewPath), "/")
			scope := portableimport.Scope{Owner: rh.repo.InstallationID(), Job: job}
			preview, err := rh.repo.Resume(context.Background(), scope)
			if err != nil || preview.ClaimedSourceSystem != "mycase" || preview.ClaimedSourceDatasetID != dataset ||
				preview.SourceBinding != "unverified" || preview.Completeness != "partial" || preview.DomainWrites != 0 || preview.CommitAllowed {
				t.Fatalf("native preview %+v, error %v", preview, err)
			}
			if len(preview.Records) != len(tc.sourceIDs) {
				t.Fatalf("unexpected staged records: %+v", preview.Records)
			}
			for i, record := range preview.Records {
				if record.Identity.Entity != tc.entity || record.Identity.SourceID != tc.sourceIDs[i] {
					t.Fatalf("unexpected staged record: %+v", record)
				}
			}
			snapshot, _, err := rh.repo.OpenSnapshot(context.Background(), scope)
			if err != nil {
				t.Fatal(err)
			}
			archive, err := zip.NewReader(bytes.NewReader(snapshot), int64(len(snapshot)))
			if err != nil {
				t.Fatal(err)
			}
			manifest, err := archive.Open("manifest.json")
			if err != nil {
				t.Fatal(err)
			}
			defer manifest.Close()
			var doc struct {
				SourceUploadSHA256 string `json:"source_upload_sha256"`
			}
			if err := json.NewDecoder(manifest).Decode(&doc); err != nil || doc.SourceUploadSHA256 != fmt.Sprintf("%x", sha256.Sum256(tc.data)) {
				t.Fatalf("staging did not preserve the native input digest: %+v %v", doc, err)
			}
			if treeHas(t, filepath.Join(rh.dir, portableImportDir), contactName) || treeHas(t, filepath.Join(rh.dir, portableImportDir), companyName) {
				t.Fatal("native data appeared in plaintext staging")
			}
			if tc.entity == "contacts" {
				intake := sourceIntakeForm()
				intake.Set("source_system", "mycase")
				intake.Set("dataset_id", dataset)
				assertSafeRedirect(t, rh.postForm(reviewOwnerA, sourcePath(job), intake), "Independent evidence saved.")
				fields := sourceRevisionForm(reviewCSRF, reviewRevision)
				assertSafeRedirect(t, rh.postForm(reviewOwnerA, reviewPath(job), fields), "Evidence review recorded.")
				confirmed := rh.postForm(reviewOwnerA, confirmPath(job), fields)
				assertSafeRedirect(t, confirmed, "Source evidence confirmed.")
				page := rh.follow(reviewOwnerA, confirmed).Body.String()
				if tc.format == "mycase_contacts" && (!strings.Contains(page, "No eligible new contacts") || strings.Contains(page, contactName)) {
					t.Fatal("unmapped source fields did not hold the contact for approval")
				}
				if tc.format == "mycase_backup" && (!strings.Contains(page, companyName) || !strings.Contains(page, "Approve every eligible contact")) {
					t.Fatal("valid company missing from contact approval after evidence confirmation")
				}
				if tc.format == "mycase_backup" && (strings.Contains(page, heldCompany) || strings.Contains(page, heldMobileCompany) || strings.Contains(page, heldPluralCompany) ||
					strings.Contains(page, "555-0103") || strings.Contains(page, "555-0105") || strings.Contains(page, "555-0106") ||
					!strings.Contains(page, "Contacts with source fields this importer cannot map: <strong>3</strong>")) {
					t.Fatal("company with unresolved phones was not excluded from contact approval")
				}
			}
		})
	}
}

func TestNativeMyCaseReviewIncludesUnmappedPhoneRow(t *testing.T) {
	upload := portableUpload{
		format: "mycase_contacts", datasetID: "synthetic-dataset",
		body: []byte("MyCase ID,First Name,Work Phone\nMC-1,Ada,555-0101\n"),
	}
	_, source, err := upload.canonicalArchive(context.Background(), "job")
	if err != nil {
		t.Fatal(err)
	}
	items := portableAnomalies(source.Findings)
	if len(items) != 1 || items[0].Stream != "MyCase contacts CSV" || items[0].Row != 1 {
		t.Fatalf("unmapped phone source location missing: %+v", items)
	}
}

func TestNativeMyCaseUploadRejectsRowsLostInConversion(t *testing.T) {
	for _, badRow := range []string{"MC-2\n", "\"Unclosed CSV\n"} {
		raw := "MyCase ID,First Name\nMC-1,Ada\n" + badRow
		upload := portableUpload{format: "mycase_contacts", datasetID: "synthetic-dataset", body: []byte(raw)}
		archive, _, err := upload.canonicalArchive(context.Background(), "job")
		if len(archive) != 0 || err == nil || !strings.Contains(err.Error(), "does not match its header") {
			t.Fatalf("damaged CSV produced a preview: %d bytes, error %v", len(archive), err)
		}
	}
}

func TestNativeMyCaseUploadRejectsAmbiguousIdentitiesAndNames(t *testing.T) {
	for _, tc := range []struct{ name, csv, message string }{
		{"duplicate ID", "MyCase ID,First Name\nMC-1,Ada\nMC-1,Another\nMC-2,Valid\n", "usable, unique source IDs"},
		{"missing ID", "MyCase ID,First Name\n,Ada\nMC-2,Valid\n", "usable, unique source IDs"},
		{"missing ID column", "First Name,Last Name\nAda,Synthetic\n", "usable, unique source IDs"},
		{"padded duplicate ID header", "MyCase ID,MyCase ID ,First Name\nMC-1,MC-2,Ada\n", "usable, unique source IDs"},
		{"duplicate name header", "MyCase ID,First Name,Last Name,Last Name\nMC-1,Ada,One,Two\n", "name is ambiguous or unreadable"},
		{"duplicate name header with different casing and whitespace", "MyCase ID,First Name,Last Name,last  name \nMC-1,Ada,One,Two\n", "name is ambiguous or unreadable"},
		{"invalid name", "MyCase ID,First Name,Last Name\nMC-1,Ada,\xff\n", "name is ambiguous or unreadable"},
		{"line break in name", "MyCase ID,First Name\nMC-1,\"Ada\nSynthetic\"\nMC-2,Valid\n", "name contains unsupported text"},
		{"NUL in name part", "MyCase ID,First Name,Middle Name\nMC-1,Ada,A\x00B\nMC-2,Valid,\n", "name contains unsupported text"},
		{"blank name", "MyCase ID,First Name\nMC-1,\nMC-2,Valid\n", "must have a nonblank name"},
		{"whitespace name", "MyCase ID,First Name,Last Name\nMC-1, ,\t\n", "must have a nonblank name"},
		{"missing name column", "MyCase ID\nMC-1\n", "must have a nonblank name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upload := portableUpload{format: "mycase_contacts", datasetID: "synthetic-dataset", body: []byte(tc.csv)}
			archive, _, err := upload.canonicalArchive(context.Background(), "job")
			if len(archive) != 0 || err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("invalid CSV produced a preview: %d bytes, error %v", len(archive), err)
			}
		})
	}
}

func TestNativeMyCaseBackupShowsMissingContactsArea(t *testing.T) {
	backup := singleMyCaseZIP(t, "companies.csv", "MyCase ID,Company\nMC-1,Valid Ltd\n")
	upload := portableUpload{format: "mycase_backup", datasetID: "synthetic-dataset", body: backup}
	_, source, err := upload.canonicalArchive(context.Background(), "job")
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range source.Findings {
		if finding.Code == "native_area_absent" && finding.SourceArea == "contacts" && finding.SourceRow == 0 {
			return
		}
	}
	t.Fatalf("missing contacts area was not reported: %+v", source.Findings)
}

func TestNativeMyCaseBackupRejectsInvalidCompanyNames(t *testing.T) {
	for _, tc := range []struct{ name, cell, problem string }{
		{"blank", "", "must have a nonblank name"},
		{"NUL", "Invalid\x00Ltd", "name contains unsupported text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backup := singleMyCaseZIP(t, "companies.csv", "MyCase ID,Company\nMC-1,"+tc.cell+"\nMC-2,Valid Ltd\n")
			upload := portableUpload{format: "mycase_backup", datasetID: "synthetic-dataset", body: backup}
			archive, _, err := upload.canonicalArchive(context.Background(), "job")
			if len(archive) != 0 || err == nil || !strings.Contains(err.Error(), tc.problem) {
				t.Fatalf("invalid company name produced a preview: %d bytes, error %v", len(archive), err)
			}
		})
	}
}

func TestNativeMyCaseCasesRejectUnreadableID(t *testing.T) {
	upload := portableUpload{format: "mycase_cases", datasetID: "synthetic-dataset", body: []byte("MyCase ID,Open Date\nMC-1,01/01/2026\n\xff,01/02/2026\n")}
	archive, _, err := upload.canonicalArchive(context.Background(), "job")
	if len(archive) != 0 || err == nil || !strings.Contains(err.Error(), "usable, unique source IDs") {
		t.Fatalf("unreadable ID produced a preview: %d bytes, error %v", len(archive), err)
	}
}

func TestNativeMyCaseBackupKeepsContactsWithMalformedCaseRow(t *testing.T) {
	var backup bytes.Buffer
	writer := zip.NewWriter(&backup)
	for _, member := range []struct{ name, content string }{
		{"people.csv", "MyCase ID,First Name\nMC-1,Ada\n"},
		{"cases.csv", "MyCase ID,Open Date\nMC-2\n"},
	} {
		file, err := writer.Create(member.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(file, member.content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	upload := portableUpload{format: "mycase_backup", datasetID: "synthetic-dataset", body: backup.Bytes()}
	archive, source, err := upload.canonicalArchive(context.Background(), "job")
	if err != nil || len(archive) == 0 || len(source.Rows) != 1 {
		t.Fatalf("malformed case row prevented contact staging: %v", err)
	}
	for _, finding := range source.Findings {
		if finding.Code == "unreadable_csv" && finding.SourceArea == "matters" && finding.SourceRow == 1 {
			return
		}
	}
	t.Fatalf("missing case anomaly: %+v", source.Findings)
}

func TestNativeMyCaseBackupRejectsUnrelatedZIP(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		body          []byte
	}{
		{"flat", "no supported MyCase records", singleMyCaseZIP(t, "notes.txt", "Unrelated content")},
		{"nested", dashboard.PortableReviewRejected, singleMyCaseZIP(t, "data/people.csv", "MyCase ID,First Name\nMC-1,Ada\n")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upload := portableUpload{format: "mycase_backup", datasetID: "synthetic-dataset", body: tc.body}
			archive, _, err := upload.canonicalArchive(context.Background(), "job")
			if len(archive) != 0 || err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("unrelated ZIP produced a preview: %d bytes, error %v", len(archive), err)
			}
		})
	}
}

func singleMyCaseZIP(t *testing.T, name, contents string) []byte {
	t.Helper()
	var backup bytes.Buffer
	writer := zip.NewWriter(&backup)
	part, err := writer.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, contents); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return backup.Bytes()
}

func TestNativeMyCaseUploadRejectsMissingDataset(t *testing.T) {
	upload := portableUpload{format: "mycase_contacts", body: []byte("MyCase ID,First Name\nMC-1,Ada\n")}
	if archive, _, err := upload.canonicalArchive(context.Background(), "job"); err == nil || len(archive) != 0 {
		t.Fatalf("missing dataset created an archive: %d bytes, error %v", len(archive), err)
	}
}

func TestPortableUploadCSRFReplaysWithoutSpool(t *testing.T) {
	raw := []byte("SYNTHETIC-CSRF-ARCHIVE-8841")
	req := multipartRequest(t, dashboard.PortableReviewPath, reviewCSRF, raw)
	before := multipartTemps()
	if got := receiptFormCSRF(req); got != reviewCSRF {
		t.Fatalf("csrf %q", got)
	}
	got, err := readPortableUpload(req, portableArchiveMax)
	if err != nil || !bytes.Equal(got.body, raw) {
		t.Fatalf("replayed archive %q %v", got.body, err)
	}
	if req.MultipartForm != nil {
		t.Fatal("multipart form kept a parsed file")
	}
	for name := range multipartTemps() {
		if _, ok := before[name]; !ok {
			t.Fatalf("csrf probe spilled %s", name)
		}
	}
}

type nopAuditor struct{}

func (nopAuditor) SettingChanged(context.Context, settings.Change) error { return nil }

type reviewHarness struct {
	t      *testing.T
	dir    string
	repo   *portableimport.Repository
	audit  *audit.Service
	users  *reviewDirectory
	source *portablesource.Service
	h      http.Handler
}

type reviewDirectory struct {
	mu    sync.Mutex
	users map[domain.ID]domain.User
}

func (d *reviewDirectory) Get(_ context.Context, id domain.ID) (domain.User, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	user, ok := d.users[id]
	if !ok {
		return domain.User{}, repository.ErrNotFound
	}
	return user, nil
}

func newReviewHarness(t *testing.T) *reviewHarness {
	t.Helper()
	return newReviewHarnessStore(t, audit.NewMemory())
}

func newReviewHarnessStore(t *testing.T, store audit.Store) *reviewHarness {
	t.Helper()
	dir := t.TempDir()
	repo, err := openPortableStaging(dir, bytes.Repeat([]byte{9}, sha256.Size))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(settings.NewMemory(), nopAuditor{})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := dashboard.New(dashboard.Deps{Store: dashboard.NewMemory(), Settings: reg})
	if err != nil {
		t.Fatal(err)
	}
	aud, err := audit.New(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	roles, err := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	if err != nil {
		t.Fatal(err)
	}
	users := &reviewDirectory{users: map[domain.ID]domain.User{
		reviewOwnerA: {Meta: domain.Meta{ID: reviewOwnerA}, Active: true, Roles: roles},
		reviewOwnerB: {Meta: domain.Meta{ID: reviewOwnerB}, Active: true, Roles: roles},
	}}
	source, err := openPortableSource(repo, aud, users)
	if err != nil {
		t.Fatal(err)
	}
	rh := &reviewHarness{t: t, dir: dir, repo: repo, audit: aud, users: users, source: source}
	handler, err := dashboard.NewHandler(svc, nil, rh.principal, func(*http.Request) string { return reviewCSRF }, static.FS, shell.FS, dashtpl.FS, admin.FS)
	if err != nil {
		t.Fatal(err)
	}
	handler.Portable = &portableReviewAdmin{app: &App{portableStaging: repo, Audit: aud, portableSource: source}}
	rh.h = handler.Routes()
	return rh
}

func (rh *reviewHarness) principal(r *http.Request) (domain.Principal, error) {
	if _, err := r.Cookie("session"); err != nil {
		return domain.Principal{}, domain.Unauthenticated("sign in is required")
	}
	role := domain.Role(r.Header.Get("X-Test-Role"))
	if role == "" {
		role = domain.RoleAdmin
	}
	id := domain.ID(r.Header.Get("X-Test-User"))
	if id == "" {
		id = reviewOwnerA
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		token := r.Header.Get("X-CSRF-Token")
		ct := r.Header.Get("Content-Type")
		if token == "" && r.URL.Path == dashboard.PortableReviewPath && strings.HasPrefix(ct, "multipart/form-data") {
			token = receiptFormCSRF(r)
		}
		if token == "" && strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
			if err := r.ParseForm(); err != nil {
				return domain.Principal{}, domain.Invalid("body", "invalid or oversized form body")
			}
			token = r.Form.Get("csrf")
		}
		if token != reviewCSRF {
			return domain.Principal{}, domain.Forbidden("CSRF token is required")
		}
	}
	return domain.Principal{UserID: id, Roles: []domain.Role{role}, Source: domain.SourceUI}, nil
}

func (rh *reviewHarness) do(method, path, user, role string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if user != "" {
		req.AddCookie(&http.Cookie{Name: "session", Value: "ok"})
		req.Header.Set("X-Test-User", user)
		req.Header.Set("X-Test-Role", role)
	}
	rec := httptest.NewRecorder()
	rh.h.ServeHTTP(rec, req)
	return rec
}

func (rh *reviewHarness) upload(user string, raw []byte) *httptest.ResponseRecorder {
	return rh.uploadRaw(user, raw, reviewCSRF)
}

func (rh *reviewHarness) uploadRaw(user string, raw []byte, csrf string) *httptest.ResponseRecorder {
	req := multipartRequest(rh.t, dashboard.PortableReviewPath, csrf, raw)
	req.AddCookie(&http.Cookie{Name: "session", Value: "ok"})
	req.Header.Set("X-Test-User", user)
	req.Header.Set("X-Test-Role", string(domain.RoleAdmin))
	rec := httptest.NewRecorder()
	rh.h.ServeHTTP(rec, req)
	return rec
}

func (rh *reviewHarness) postForm(user, path string, form url.Values) *httptest.ResponseRecorder {
	return rh.do(http.MethodPost, path, user, string(domain.RoleAdmin), strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
}

func multipartRequest(t *testing.T, path, csrf string, raw []byte, controls ...[2]string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	if csrf != "" {
		if err := writer.WriteField("csrf", csrf); err != nil {
			t.Fatal(err)
		}
	}
	for _, field := range controls {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreateFormFile("archive", "synthetic.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func syntheticArchive(t *testing.T) []byte {
	t.Helper()
	when := time.Date(2026, 12, 18, 4, 15, 0, 0, time.UTC)
	var buf bytes.Buffer
	err := portableexport.WriteContacts(context.Background(), &buf, portableexport.ContactsRequest{
		ExportID: reviewExportID, ApplicationVersion: "0.0.0-synthetic-review",
		CreatedAt: when,
		Source:    portableexport.SourceIdentity{System: reviewSystem, DatasetID: reviewDataset},
		Contacts: []portableexport.Contact{{
			ID: reviewSecretID, Kind: "person", FullName: reviewSecretWho,
			CreatedAt: when, UpdatedAt: when, CreatedBy: "usr-synthetic",
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func contradict(t *testing.T, raw []byte) []byte {
	t.Helper()
	return rewriteContactLine(t, raw, func(line []byte) []byte {
		needle := []byte(`"full_name":"` + reviewSecretWho + `"`)
		if !bytes.Contains(line, needle) {
			t.Fatalf("jsonl missing name: %s", line)
		}
		return bytes.Replace(line, needle, []byte(`"display_name":"`+reviewSecretAlt+`",`+string(needle)), 1)
	})
}

func rewriteContactLine(t *testing.T, raw []byte, edit func([]byte) []byte) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	members := map[string][]byte{}
	for _, member := range reader.File {
		body, err := readZip(member)
		if err != nil {
			t.Fatal(err)
		}
		members[member.Name] = body
	}
	members["data/contacts.jsonl"] = edit(members["data/contacts.jsonl"])
	delete(members, "checksums.sha256")
	names := make([]string, 0, len(members))
	for name := range members {
		names = append(names, name)
	}
	sortStrings(names)
	var sums strings.Builder
	for _, name := range names {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(members[name]), name)
	}
	members["checksums.sha256"] = []byte(sums.String())
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for _, name := range append(names, "checksums.sha256") {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(0o644)
		writer, err := archive.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(members[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func readZip(member *zip.File) ([]byte, error) {
	body, err := member.Open()
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(body)
}

func sortStrings(values []string) {
	for i := 0; i < len(values); i++ {
		for j := i + 1; j < len(values); j++ {
			if values[j] < values[i] {
				values[i], values[j] = values[j], values[i]
			}
		}
	}
}

func reviewCard(body string) string {
	const start = `<h2 id="review-missing">`
	i := strings.Index(body, start)
	if i < 0 {
		return ""
	}
	rest := body[i:]
	j := strings.Index(rest, "</section>")
	if j < 0 {
		return rest
	}
	return rest[:j]
}

func reviewSecrets(archive []byte) []string {
	return []string{reviewSecretID, reviewSecretWho, reviewSecretAlt, reviewExportID, reviewDataset, reviewSystem, reviewGarbage}
}

func multipartTemps() map[string]struct{} {
	out := map[string]struct{}{}
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "multipart-") {
			out[entry.Name()] = struct{}{}
		}
	}
	return out
}

func treeHas(t *testing.T, root, marker string) bool {
	t.Helper()
	found := false
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(body, []byte(marker)) {
			found = true
		}
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return found
}
