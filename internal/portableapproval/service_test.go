package portableapproval

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablemycase"
	"github.com/CharitonMedia/togavsu/internal/portablesource"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

const (
	profileID   = "profile-1"
	namespaceOK = "synthetic.namespace"
	evidenceRef = "evidence-1"
	revCurrent  = "rev-2"
	revNext     = "rev-3"
	verifiedSys = "verified-system-9f3c2a7b"
	verifiedSet = "verified-dataset-9f3c2a7b"
	secretName  = "Synthetic"
	secretSSN   = "ssn-secret-9f3c2a7b"
	secretRaw   = "raw-evidence-secret-9f3c2a7b"
)

func TestApproveReadyContactBindsRevision(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	sel := fx.selection("c-ready")
	revision, err := fx.approval.Revision(ctx, fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = revision
	if _, err := fx.approval.Approve(ctx, fx.admin, Selection{FirmID: fx.install, JobID: fx.job, ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent, SourceIDs: []string{"c-ready"}}); !errors.Is(err, ErrRevisionRequired) {
		t.Fatalf("missing revision: %v", err)
	}
	granted, err := fx.approval.Approve(ctx, fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	if granted.Revision != revision || granted.CommitAllowed || granted.DomainWrites != 0 || granted.SensitiveContact {
		t.Fatalf("grant %+v", granted)
	}
	if granted.FormatVersion == "" || granted.SchemaSHA256 == "" || granted.TableVersion != "2150" {
		t.Fatalf("destination contract %+v", granted)
	}
	version, sum := portabledata.ContactsImportContract()
	if granted.FormatVersion != version || granted.SchemaSHA256 != sum {
		t.Fatalf("contract %s %s grant %s %s", version, sum, granted.FormatVersion, granted.SchemaSHA256)
	}
	if len(granted.Contacts) != 1 || granted.Contacts[0].SourceID != "c-ready" || granted.Contacts[0].ProjectionSHA256 == "" {
		t.Fatalf("contacts %+v", granted.Contacts)
	}
	again, err := fx.approval.Approve(ctx, fx.admin, sel)
	if err != nil || again.Revision != granted.Revision || again.DomainWrites != 0 {
		t.Fatalf("retry %+v %v", again, err)
	}
	checked, err := fx.approval.Revalidate(ctx, fx.admin, sel)
	if err != nil || checked.Revision != revision || checked.CommitAllowed || checked.DomainWrites != 0 {
		t.Fatalf("revalidate %+v %v", checked, err)
	}
	preview, err := fx.repo.Resume(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil {
		t.Fatal(err)
	}
	if preview.CommitAllowed || preview.DomainWrites != 0 || preview.SourceBinding != "unverified" || preview.Authorization != "not_evaluated" {
		t.Fatalf("preview flags %+v", preview)
	}
	if containsPlaintext(t, fx.dir, secretName) || containsPlaintext(t, fx.dir, secretRaw) {
		t.Fatal("staging kept contact or evidence text")
	}
	for _, row := range fx.rows(t) {
		if row.Entity != auditEntity {
			continue
		}
		if strings.Contains(row.NewValue, secretName) || strings.Contains(row.NewValue, "c-ready") || strings.Contains(row.Reason, secretName) || strings.Contains(row.NewValue, verifiedSet) {
			t.Fatalf("audit carried protected text %+v", row)
		}
		trace := parseTrace(t, row.NewValue)
		if trace["revision"] != revision || trace["profile"] != profileID || trace["evidence"] != evidenceRef || trace["evidence_revision"] != revCurrent || trace["binding"] == "" {
			t.Fatalf("audit trace %+v", trace)
		}
	}
	stale := sel
	stale.Revision = strings.Repeat("ab", 32)
	if _, err := fx.approval.Approve(ctx, fx.admin, stale); !errors.Is(err, ErrStale) {
		t.Fatalf("stale explicit revision: %v", err)
	}
}

func TestAuthorizationLossHidesPriorApproval(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	sel := fx.approveReady(t, "c-ready")
	staff := fx.admin
	staff.Roles = []domain.Role{domain.RoleStaff}
	missing := fx.selection("c-ready")
	missing.JobID = "job-missing"
	missing.Revision = sel.Revision
	_, staffErr := fx.approval.Revalidate(ctx, staff, sel)
	staffErr = mustErr(t, staffErr)
	lostBefore := fx.deactivate(fx.admin.UserID)
	_, lostErr := fx.approval.Revalidate(ctx, fx.admin, sel)
	lostErr = mustErr(t, lostErr)
	_, unknownErr := fx.approval.Revalidate(ctx, staff, missing)
	unknownErr = mustErr(t, unknownErr)
	if staffErr.Error() != lostErr.Error() || staffErr.Error() != unknownErr.Error() || !errors.Is(lostErr, ErrUnavailable) {
		t.Fatalf("staff %v lost %v unknown %v", staffErr, lostErr, unknownErr)
	}
	if strings.Contains(lostErr.Error(), sel.Revision) || strings.Contains(lostErr.Error(), secretName) || strings.Contains(lostErr.Error(), "c-ready") {
		t.Fatalf("loss revealed approval: %v", lostErr)
	}
	fx.activate(lostBefore)
	other := testPrincipal(t, 9)
	fx.user(other, domain.RoleAdmin, true)
	if _, err := fx.approval.Revalidate(ctx, other, sel); err != nil {
		t.Fatal(err)
	}
	fx.deactivate(fx.admin.UserID)
	if _, err := fx.approval.Revalidate(ctx, other, sel); !errors.Is(err, ErrStale) || strings.Contains(err.Error(), secretName) {
		t.Fatalf("approver loss: %v", err)
	}
	stored, ok, err := fx.repo.ContactApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || !ok || stored.Revision != sel.Revision {
		t.Fatalf("stored approval changed ok=%v err=%v", ok, err)
	}
}

func TestDriftBlocksRevalidation(t *testing.T) {
	ctx := context.Background()
	raw := archive(t, "export-1", contactLine("c-ready", secretName, ""))
	fx := newFixture(t, raw)
	version, sum := portabledata.ContactsImportContract()
	fx.contracts.contract = Contract{FormatVersion: version, SchemaSHA256: sum, TableVersion: "2150"}
	fx.approval = fx.serviceWithContract(t)
	sel := fx.approveReady(t, "c-ready")

	fx.contracts.contract.TableVersion = "2151"
	if _, err := fx.approval.Revalidate(ctx, fx.admin, sel); !errors.Is(err, ErrStale) {
		t.Fatalf("mapping drift: %v", err)
	}
	fresh, err := fx.approval.Revision(ctx, fx.admin, fx.selection("c-ready"))
	if err != nil || fresh == sel.Revision {
		t.Fatalf("fresh revision %s err %v", fresh, err)
	}
	replacement := fx.selection("c-ready")
	replacement.Revision = fresh
	granted, err := fx.approval.Approve(ctx, fx.admin, replacement)
	if err != nil || granted.TableVersion != "2151" || granted.Revision != fresh || granted.DomainWrites != 0 || granted.CommitAllowed {
		t.Fatalf("fresh approval %+v %v", granted, err)
	}
	refreshed, ok, err := fx.repo.ContactApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || !ok || refreshed.Revision != fresh || refreshed.TableVersion != "2151" || refreshed.AdministratorID != string(fx.admin.UserID) {
		t.Fatalf("stale refresh seal ok=%v %+v err=%v", ok, refreshed, err)
	}
	if countField(t, fx, "approval_intent") < 2 || countField(t, fx, "approval_published") < 2 {
		t.Fatal("stale refresh rewrote the earlier audit rows")
	}
	if _, err := fx.approval.Revalidate(ctx, fx.admin, sel); !errors.Is(err, ErrStale) {
		t.Fatalf("old revision still granted: %v", err)
	}

	next := evidenceAt(fx.install, revNext)
	if err := fx.source.RegisterEvidence(ctx, fx.admin, next); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.approval.Revalidate(ctx, fx.admin, replacement); !errors.Is(err, ErrStale) {
		t.Fatalf("evidence drift: %v", err)
	}
	other := archive(t, "export-2", contactLine("c-other", secretName, ""))
	otherJob := "job-2"
	fx.stage(t, otherJob, other)
	fx.reviewRevision(t, otherJob, revNext, other)
	if _, err := fx.source.Confirm(ctx, fx.admin, portablesource.Confirmation{FirmID: fx.install, ProfileID: profileID, JobID: otherJob, EvidenceReference: evidenceRef, EvidenceRevision: revNext}); err != nil {
		t.Fatal(err)
	}
	otherSel := Selection{FirmID: fx.install, JobID: otherJob, ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revNext, SourceIDs: []string{"c-other"}, Revision: replacement.Revision}
	if _, err := fx.approval.Revalidate(ctx, fx.admin, otherSel); !errors.Is(err, ErrStale) && !errors.Is(err, ErrDenied) {
		t.Fatalf("archive drift: %v", err)
	}
}

func TestOfferReadsTheStagedJobOnce(t *testing.T) {
	ctx := context.Background()
	for _, count := range []int{2, 8} {
		lines := make([]string, count)
		for i := range count {
			lines[i] = contactLine(fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1), secretName, "")
		}
		fx := newFixture(t, archive(t, "export-scale", lines...))
		var reads int
		restore := portableimport.SetPublishedBodyHook(func() { reads++ })
		offer, err := fx.approval.Offer(ctx, fx.admin, fx.selection())
		restore()
		if err != nil || len(offer.Eligible) != count || !offer.Current || offer.CommitAllowed || offer.DomainWrites != 0 {
			t.Fatalf("%d contacts: offer %+v err %v", count, offer, err)
		}
		if reads != 1 {
			t.Fatalf("%d contacts decrypted the staged job %d times", count, reads)
		}
		reads = 0
		restore = portableimport.SetPublishedBodyHook(func() { reads++ })
		one := fx.selection(fmt.Sprintf("00000000-0000-4000-8000-%012d", 1))
		revision, err := fx.approval.Revision(ctx, fx.admin, one)
		restore()
		if err != nil || revision == "" || reads != 1 {
			t.Fatalf("%d contacts: revision %s reads %d err %v", count, revision, reads, err)
		}
	}
}

func TestShownContactKeepsIdentifierValueOut(t *testing.T) {
	raw := []byte(`{"kind":"person","full_name":"Ada <b>Lovelace</b>","ssn_ein":"ssn-secret-value"}`)
	admin := domain.Principal{UserID: "admin", Roles: []domain.Role{domain.RoleAdmin}}
	shown := shownContact("c-1", "inserted", raw, sensitiveReadable(admin))
	if shown.Name != "Ada <b>Lovelace</b>" || shown.Kind != "person" || shown.Disposition != "inserted" || !shown.SensitiveOnFile {
		t.Fatalf("admin preview %+v", shown)
	}
	if strings.Contains(shown.Name, "ssn-secret-value") {
		t.Fatal("name carried the identifier")
	}
	staff := domain.Principal{UserID: "staff", Roles: []domain.Role{domain.RoleStaff}}
	hidden := shownContact("c-1", "inserted", raw, sensitiveReadable(staff))
	if hidden.SensitiveOnFile || strings.Contains(hidden.Name, "ssn-secret-value") {
		t.Fatalf("staff preview %+v", hidden)
	}
}

func TestOfferListsOnlyEligibleNewContacts(t *testing.T) {
	ctx := context.Background()
	raw := archive(t, "export-1",
		contactLine("c-held", "", "held"),
		`{"id":"c-map","kind":"person","full_name":"Mapped","archived":false,"created_by":"user-1"}`,
		contactLine("c-ready", secretName, ""),
		contactLine("c-next", secretName, ""),
	)
	fx := newFixture(t, raw)
	offer, err := fx.approval.Offer(ctx, fx.admin, fx.selection())
	if err != nil {
		t.Fatal(err)
	}
	if !offer.Current || offer.CommitAllowed || offer.DomainWrites != 0 || offer.StoredState != portableimport.ContactApprovalNone {
		t.Fatalf("offer %+v", offer)
	}
	if len(offer.Eligible) != 2 || offer.Eligible[0] != "c-next" || offer.Eligible[1] != "c-ready" {
		t.Fatalf("eligible %+v", offer.Eligible)
	}
	if offer.UnmappedContacts != 1 {
		t.Fatalf("unmapped contacts: %d", offer.UnmappedContacts)
	}
	one, err := fx.approval.Revision(ctx, fx.admin, fx.selection("c-ready", "c-next"))
	if err != nil || offer.Revision != one || len(offer.SourceIDs) != 2 {
		t.Fatalf("revision %s offer %s err %v", one, offer.Revision, err)
	}
	if _, err := fx.approval.Offer(ctx, fx.admin, fx.selection("c-held")); !errors.Is(err, ErrDenied) {
		t.Fatalf("held %v", err)
	}
	if _, err := fx.approval.Offer(ctx, fx.admin, fx.selection("c-map")); !errors.Is(err, ErrDenied) {
		t.Fatalf("unmapped %v", err)
	}
	subset, err := fx.approval.Offer(ctx, fx.admin, fx.selection("c-ready"))
	if err != nil || !subset.Current || subset.Revision == offer.Revision || len(subset.SourceIDs) != 1 || subset.SourceIDs[0] != "c-ready" {
		t.Fatalf("subset %+v %v", subset, err)
	}
	ready := fx.selection("c-ready")
	ready.Revision = subset.Revision
	if _, err := fx.approval.Approve(ctx, fx.admin, ready); err != nil {
		t.Fatal(err)
	}
	fx.reopen(t)
	stored, err := fx.approval.Offer(ctx, fx.admin, fx.selection())
	if err != nil || stored.StoredState != portableimport.ContactApprovalPublished || stored.StoredRevision != subset.Revision || len(stored.StoredSourceIDs) != 1 || stored.StoredSourceIDs[0] != "c-ready" || stored.CommitAllowed || stored.DomainWrites != 0 {
		t.Fatalf("reopened %+v %v", stored, err)
	}
}

func TestUnrelatedArchiveAnomaliesAllowContactApproval(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	selection := fx.selection("c-ready")
	bound, err := fx.approval.boundPreview(ctx, selection)
	if err != nil {
		t.Fatal(err)
	}
	shown, unmapped, err := fx.approval.eligibleShown(ctx, fx.admin, bound)
	if err != nil || len(shown) != 1 || len(unmapped) != 0 {
		t.Fatalf("baseline shown %v err %v", shown, err)
	}
	for _, code := range []string{"checksum_mismatch", "size_mismatch", "reconciliation_mismatch", "unreferenced_document", "malformed_record", "missing_dependency", "invalid_dependency"} {
		t.Run(code, func(t *testing.T) {
			withAnomaly := bound
			withAnomaly.preview.Findings = []portableimport.Finding{{Code: code, Entity: "file_versions", SourceID: "unrelated"}}
			shown, unmapped, err := fx.approval.eligibleShown(ctx, fx.admin, withAnomaly)
			if err != nil || len(shown) != 1 || len(unmapped) != 0 {
				t.Fatalf("shown %v err %v", shown, err)
			}
			if _, err := fx.approval.deriveFrom(ctx, selection, withAnomaly); err != nil {
				t.Fatalf("unrelated anomaly prevented approval: %v", err)
			}
		})
	}
}

func verifyArchiveAnomaly(t *testing.T, fx *fixture, entity string, want bool) {
	t.Helper()
	bound, err := fx.approval.boundPreview(context.Background(), fx.selection())
	if err != nil {
		t.Fatal(err)
	}
	found := slices.ContainsFunc(bound.preview.Findings, func(finding portableimport.Finding) bool {
		return finding.Entity == entity && (finding.Code == "missing_dependency" || finding.Code == "invalid_dependency" || finding.Code == "reconciliation_mismatch")
	})
	if found != want {
		t.Fatalf("blocking reference anomaly on %s = %t, want %t; findings: %+v", entity, found, want, bound.preview.Findings)
	}
}

func TestStagedWithholdingDoesNotMaskBrokenRequiredReference(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		eligible     bool
	}{
		{"absent required matter", `,"matter":{"entity":"matters","id":"missing"}`, false},
		{"broken reference with unsupported field", `,"matter":{"entity":"matters","id":"missing"},"primary":true`, false},
		{"reference with a noncanonical key", `,"matter":{"entity":"matters","ID":"missing"}`, false},
		{"omitted required reference", "", false},
		{"explicitly withheld matter", `,"matter":{"entity":"matters","withheld":true,"reason":"outside_scope"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			party := fmt.Sprintf(`{"id":"party-1","contact":{"entity":"contacts","withheld":true,"reason":"outside_scope"},"role":"client"%s}`, tc.fields)
			raw := archiveWithStreams(t, "export-1", map[string][]string{"matter_parties": {party}}, contactLine("c-ready", secretName, ""))
			fx := newFixture(t, raw)
			offer, err := fx.approval.Offer(context.Background(), fx.admin, fx.selection())
			if err != nil || !slices.Equal(offer.Eligible, []string{"c-ready"}) {
				t.Fatalf("eligible contacts %v, error %v", offer.Eligible, err)
			}
			verifyArchiveAnomaly(t, fx, "matter_parties", !tc.eligible)
		})
	}
}

func TestInvalidTrustReversalIsReportedWithoutBlockingContactApproval(t *testing.T) {
	const entry = `{"id":"entry-1","account":{"entity":"trust_accounts","id":"trust-1"},"amount":{"minor_units":"100","currency":"USD"},"kind":"reversal","effective_date":"2020-01-15","reversal_of":{"entity":"trust_ledger","id":"entry-1"}}`
	const otherAccountDeposit = `{"id":"entry-2","account":{"entity":"trust_accounts","id":"trust-2"},"amount":{"minor_units":"100","currency":"USD"},"kind":"deposit","effective_date":"2020-01-14"}`
	first := strings.Replace(entry, `"id":"entry-1"}}`, `"id":"entry-2"}}`, 1)
	second := strings.Replace(entry, `"id":"entry-1"`, `"id":"entry-2"`, 1)
	for _, tc := range []struct {
		name    string
		entries []string
	}{
		{"self reversal", []string{entry}},
		{"two reversals of the same deposit", []string{
			first,
			strings.Replace(first, `"id":"entry-1"`, `"id":"entry-3"`, 1),
			strings.Replace(otherAccountDeposit, "trust-2", "trust-1", 1),
		}},
		{"two reversals", []string{first, second}},
		{"reversal linked back by transfer", []string{first, strings.Replace(second, `"kind":"reversal"`, `"kind":"transfer"`, 1)}},
		{"reversal names an entry on a different account", []string{first, otherAccountDeposit}},
		{"reversal names a transfer on a different account", []string{first, strings.Replace(otherAccountDeposit, `"kind":"deposit"`, `"kind":"transfer"`, 1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entries := make([]string, len(tc.entries))
			for i, entry := range tc.entries {
				entries[i] = strings.TrimSuffix(entry, "}") + `,"client":{"entity":"contacts","id":"c-ready"},"matter":{"entity":"matters","id":"matter-1"},"user":{"entity":"users","withheld":true,"reason":"outside_scope"}}`
			}
			raw := archiveWithStreams(t, "export-1", map[string][]string{
				"matters":        {`{"id":"matter-1","title":"Synthetic matter","client":{"entity":"contacts","id":"c-ready"}}`},
				"trust_accounts": {`{"id":"trust-1","name":"IOLTA","currency":"USD"}`, `{"id":"trust-2","name":"Separate IOLTA","currency":"USD"}`},
				"trust_ledger":   entries,
			}, contactLine("c-ready", secretName, ""))
			fx := newFixture(t, raw)
			offer, err := fx.approval.Offer(context.Background(), fx.admin, fx.selection())
			if err != nil || !slices.Equal(offer.Eligible, []string{"c-ready"}) {
				t.Fatalf("invalid reversal blocked an independent contact: %v, error %v", offer.Eligible, err)
			}
			verifyArchiveAnomaly(t, fx, "trust_ledger", true)
		})
	}
}

func TestFinancialOwnershipRequiresReferencesOrWithholding(t *testing.T) {
	const expense = `{"id":"expense-1"`
	const ledger = `{"id":"entry-1","account":{"entity":"trust_accounts","id":"trust-1"},"amount":{"minor_units":"100","currency":"USD"},"kind":"deposit","effective_date":"2020-01-15"`
	const withheldMatter = `,"matter":{"entity":"matters","withheld":true,"reason":"outside_scope"}`
	const withheldClient = `,"client":{"entity":"contacts","withheld":true,"reason":"outside_scope"}`
	for _, tc := range []struct {
		name, entity, row string
		eligible          bool
	}{
		{"expense omitted matter", "expenses", expense + "}", false},
		{"expense null matter", "expenses", expense + `,"matter":null}`, false},
		{"expense withheld matter", "expenses", expense + withheldMatter + "}", true},
		{"trust entry omitted matter", "trust_ledger", ledger + withheldClient + "}", false},
		{"trust entry null client", "trust_ledger", ledger + withheldMatter + `,"client":null}`, false},
		{"trust entry withheld ownership", "trust_ledger", ledger + withheldMatter + withheldClient + `,"user":{"entity":"users","withheld":true,"reason":"outside_scope"}}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := archiveWithStreams(t, "export-1", map[string][]string{
				"trust_accounts": {`{"id":"trust-1","name":"IOLTA","currency":"USD"}`},
				tc.entity:        {tc.row},
			}, contactLine("c-ready", secretName, ""))
			fx := newFixture(t, raw)
			offer, err := fx.approval.Offer(context.Background(), fx.admin, fx.selection())
			if err != nil || !slices.Equal(offer.Eligible, []string{"c-ready"}) {
				t.Fatalf("eligible contacts %v, error %v", offer.Eligible, err)
			}
			verifyArchiveAnomaly(t, fx, tc.entity, !tc.eligible)
		})
	}
}

func TestMalformedContactFieldCollectionBlocksOnlyThatContact(t *testing.T) {
	const linked = `{"id":"c-link","kind":"person","full_name":"Synthetic linked contact","archived":false,"custom_fields":{"type":"contact","value":"contact-missing"}}`
	fx := newFixture(t, archive(t, "export-1", linked, contactLine("c-ready", secretName, "")))
	offer, err := fx.approval.Offer(context.Background(), fx.admin, fx.selection())
	if err != nil || !slices.Equal(offer.Eligible, []string{"c-ready"}) {
		t.Fatalf("malformed contact affected the wrong contact: %v, error %v", offer.Eligible, err)
	}
}
func TestContactLinkRequiresExistingTargetOrWithholding(t *testing.T) {
	for _, tc := range []struct {
		name, link string
		eligible   bool
	}{
		{"absent contact", `"value":"contact-missing"`, false},
		{"absent contact with duplicate metadata", `"value":"contact-missing","label":"Duplicate"`, false},
		{"omitted target", `"withheld":null`, false},
		{"null target", `"value":null`, false},
		{"empty target", `"value":""`, false},
		{"invalid target shape", `"value":123`, false},
		{"withheld contact", `"withheld":{"reason":"outside_scope"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			linked := fmt.Sprintf(`{"id":"c-link","kind":"person","full_name":"Synthetic linked contact","archived":false,"custom_fields":[{"definition_id":"related","key":"related","label":"Related contact","type":"contact",%s}]}`, tc.link)
			fx := newFixture(t, archive(t, "export-1", linked, contactLine("c-ready", secretName, "")))
			offer, err := fx.approval.Offer(context.Background(), fx.admin, fx.selection())
			if err != nil || !slices.Equal(offer.Eligible, []string{"c-ready"}) {
				t.Fatalf("eligible contacts %v, error %v", offer.Eligible, err)
			}
			verifyArchiveAnomaly(t, fx, "contacts", !tc.eligible)
			if !tc.eligible && slices.Contains(offer.Eligible, "c-link") {
				t.Fatal("contact with a broken source link was eligible")
			}
		})
	}
}

func TestNestedCustomContactLinkRequiresTargetOrWithholding(t *testing.T) {
	for _, tc := range []struct {
		name, link string
		eligible   bool
	}{
		{"missing target", `"value":"missing"`, false},
		{"withheld target", `"withheld":{"reason":"outside_scope"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			field := fmt.Sprintf(`{"definition_id":"related","key":"related","label":"Related contact","type":"contact",%s}`, tc.link)
			const matter = `{"id":"matter-1","title":"Synthetic matter","client":{"entity":"contacts","id":"c-ready"}`
			streamsByEntity := map[string]map[string][]string{
				"matters": {"matters": {matter + `,"custom_fields":[` + field + `]}`}},
				"time_entries": {
					"matters":      {matter + "}"},
					"time_entries": {`{"id":"time-1","matter":{"entity":"matters","id":"matter-1"},"work_date":"2026-01-01","minutes":30,"description":"Synthetic time","user":{"entity":"users","withheld":true,"reason":"outside_scope"},"custom_fields":[` + field + `]}`},
				},
				"expenses": {
					"matters":  {matter + "}"},
					"expenses": {`{"id":"expense-1","matter":{"entity":"matters","id":"matter-1"},"custom_fields":[` + field + `]}`},
				},
			}
			for entity, streams := range streamsByEntity {
				t.Run(entity, func(t *testing.T) {
					raw := archiveWithStreams(t, "export-1", streams, contactLine("c-ready", secretName, ""))
					fx := newFixture(t, raw)
					offer, err := fx.approval.Offer(context.Background(), fx.admin, fx.selection())
					if err != nil || !slices.Equal(offer.Eligible, []string{"c-ready"}) {
						t.Fatalf("eligible contacts %v, error %v", offer.Eligible, err)
					}
					verifyArchiveAnomaly(t, fx, entity, !tc.eligible)
				})
			}
		})
	}
}

func TestContactWithUnresolvedSourceFieldsCannotBeApproved(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1",
		`{"id":"c-unresolved","kind":"person","full_name":"Synthetic Contact","unresolved_source_fields":["archived","phones"]}`,
		contactLine("c-ready", secretName, ""),
	))
	offer, err := fx.approval.Offer(ctx, fx.admin, fx.selection())
	if err != nil || len(offer.Eligible) != 1 || offer.Eligible[0] != "c-ready" {
		t.Fatalf("offer %+v %v", offer, err)
	}
	if _, err := fx.approval.Revision(ctx, fx.admin, fx.selection("c-unresolved")); denial(t, err).Reason != ReasonUnmapped {
		t.Fatalf("unresolved contact approval: %v", err)
	}
}

func TestConflictingPrimaryChannelsCannotBeApproved(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1",
		`{"id":"c-email","kind":"person","full_name":"Synthetic Emails","emails":[{"id":"one","primary":true,"email":"first@example.test"},{"id":"two","primary":true,"email":"second@example.test"}]}`,
		`{"id":"c-phone","kind":"person","full_name":"Synthetic Phones","phones":[{"id":"one","primary":true,"phone_e164":"+15555501001"},{"id":"two","primary":true,"phone_e164":"+15555501002"}]}`,
		`{"id":"c-address","kind":"person","full_name":"Synthetic Addresses","addresses":[{"id":"one","primary":true,"line1":"First Street"},{"id":"two","primary":true,"line1":"Second Street"}]}`,
		`{"id":"c-ready","kind":"person","full_name":"Synthetic Ready","emails":[{"id":"one","primary":true,"email":"ready@example.test"}],"phones":[{"id":"one","primary":true,"phone_e164":"+15555501003"}],"addresses":[{"id":"one","primary":true,"line1":"Third Street","effective_to":"2026-01-01"}]}`,
	))
	offer, err := fx.approval.Offer(ctx, fx.admin, fx.selection())
	if err != nil || len(offer.Eligible) != 1 || offer.Eligible[0] != "c-ready" {
		t.Fatalf("eligible contacts = %v: %v", offer.Eligible, err)
	}
	for _, id := range []string{"c-email", "c-phone", "c-address"} {
		if _, err := fx.approval.Revision(ctx, fx.admin, fx.selection(id)); denial(t, err).Reason != ReasonUnmapped {
			t.Fatalf("contact %s with conflicting primaries: %v", id, err)
		}
	}
}

func TestMyCaseUnreadableContactFieldsBlockApproval(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ name, csv string }{
		{"repeated phones", "MyCase ID,First Name,Work Phone,Work Phone\nMC-1,Ada,555-0101,555-0102\n"},
		{"invalid archive status", "MyCase ID,First Name,Archived\nMC-1,Ada,\xff\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _, err := portablemycase.PreviewContactsExport(ctx, strings.NewReader(tc.csv), portablemycase.PreviewMeta{
				System: verifiedSys, DatasetID: verifiedSet, ExportID: "export-1",
				ApplicationVersion: "test", CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			})
			if err != nil {
				t.Fatal(err)
			}
			fx := newFixture(t, raw)
			_, err = fx.approval.Revision(ctx, fx.admin, fx.selection("contacts:MC-1"))
			if denial(t, err).Reason != ReasonUnmapped {
				t.Fatalf("unresolved MyCase contact approval: %v", err)
			}
		})
	}
}

func TestDenyHeldRejectedAndUnmapped(t *testing.T) {
	ctx := context.Background()
	raw := archive(t, "export-1",
		contactLine("c-held", "", "held"),
		`{"id":"c-map","kind":"person","full_name":"Mapped","created_by":"user-1"}`,
		contactLine("c-ready", secretName, ""),
	)
	fx := newFixture(t, raw)
	ready := fx.selection("c-ready")
	revision, err := fx.approval.Revision(ctx, fx.admin, ready)
	if err != nil {
		t.Fatal(err)
	}
	ready.Revision = revision
	if _, err := fx.approval.Approve(ctx, fx.admin, ready); err != nil {
		t.Fatal(err)
	}
	_, heldErr := fx.approval.Revision(ctx, fx.admin, fx.selection("c-held"))
	held := denial(t, heldErr)
	if held.Reason != ReasonHeld || held.SourceID != "c-held" {
		t.Fatalf("held %+v", held)
	}
	_, rejectedErr := fx.approval.Revision(ctx, fx.admin, fx.selection("matter-1"))
	rejected := denial(t, rejectedErr)
	if rejected.Reason != ReasonRejected || strings.Contains(rejected.Error(), "matter-1") {
		t.Fatalf("rejected %+v %q", rejected, rejected.Error())
	}
	_, unmappedErr := fx.approval.Revision(ctx, fx.admin, fx.selection("c-map"))
	unmapped := denial(t, unmappedErr)
	if unmapped.Reason != ReasonUnmapped || unmapped.SourceID != "c-map" || strings.Contains(unmapped.Error(), "user-1") {
		t.Fatalf("unmapped %+v", unmapped)
	}
	preview, err := fx.repo.Resume(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || preview.DomainWrites != 0 || preview.CommitAllowed {
		t.Fatalf("writes %+v %v", preview, err)
	}
}

func TestRetryAndReopenFinishOneApproval(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	sel := fx.selection("c-ready")
	revision, err := fx.approval.Revision(ctx, fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = revision
	t.Cleanup(func() { portableimport.SetContactApprovalBarrier(nil) })
	portableimport.SetContactApprovalBarrier(func() error { return errors.New("stopped") })
	if _, err := fx.approval.Approve(ctx, fx.admin, sel); err == nil || strings.Contains(err.Error(), secretName) {
		t.Fatalf("barrier: %v", err)
	}
	other := testPrincipal(t, 11)
	fx.user(other, domain.RoleAdmin, true)
	if _, err := fx.approval.Approve(ctx, other, sel); !errors.Is(err, ErrConflict) || strings.Contains(err.Error(), secretName) {
		t.Fatalf("other administrator: %v", err)
	}
	if _, ok, err := fx.repo.ContactApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job}); err != nil || ok {
		t.Fatalf("published during barrier ok=%v err=%v", ok, err)
	}
	portableimport.SetContactApprovalBarrier(nil)
	reopened, err := portableimport.OpenRepository(fx.dir, fx.key)
	if err != nil {
		t.Fatal(err)
	}
	fx.repo = reopened
	fx.approval = fx.serviceWithContract(t)
	granted, err := fx.approval.Approve(ctx, fx.admin, sel)
	if err != nil || granted.Revision != revision || granted.DomainWrites != 0 || granted.CommitAllowed {
		t.Fatalf("reopen %+v %v", granted, err)
	}
	intent, published := 0, 0
	for _, row := range fx.rows(t) {
		if row.Entity != auditEntity {
			continue
		}
		if strings.Contains(row.NewValue, secretName) || strings.Contains(row.Reason, secretName) {
			t.Fatalf("audit text %+v", row)
		}
		switch row.Field {
		case "approval_intent":
			intent++
		case "approval_published":
			published++
		}
	}
	if intent != 1 || published != 1 {
		t.Fatalf("intent %d published %d", intent, published)
	}
}

func TestNewApproverCanReplaceDeactivatedAdministratorsPendingApproval(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	sel := fx.selection("c-ready")
	var err error
	sel.Revision, err = fx.approval.Revision(ctx, fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { portableimport.SetContactApprovalBarrier(nil) })
	portableimport.SetContactApprovalBarrier(func() error { return errors.New("stopped") })
	if _, err := fx.approval.Approve(ctx, fx.admin, sel); err == nil {
		t.Fatal("first approval unexpectedly completed")
	}
	portableimport.SetContactApprovalBarrier(nil)
	fx.user(fx.admin, domain.RoleAdmin, false)
	other := testPrincipal(t, 11)
	fx.user(other, domain.RoleAdmin, true)

	fx.repo, err = portableimport.OpenRepository(fx.dir, fx.key)
	if err != nil {
		t.Fatal(err)
	}
	fx.approval = fx.serviceWithContract(t)
	if grant, err := fx.approval.Approve(ctx, other, sel); err != nil || grant.Revision != sel.Revision {
		t.Fatalf("replacement approval: %+v %v", grant, err)
	}
	if countField(t, fx, "approval_intent") != 2 || countField(t, fx, "approval_abandoned") != 1 || countField(t, fx, "approval_published") != 1 {
		t.Fatal("expected original intent, abandonment, and a separate publication")
	}
	for _, row := range fx.rows(t) {
		if row.Entity != auditEntity {
			continue
		}
		if row.Field == "approval_abandoned" && row.ActorID != fx.admin.UserID ||
			row.Field == "approval_published" && row.ActorID != other.UserID {
			t.Fatalf("incorrect approval attribution: %+v", row)
		}
	}
}

func TestConcurrentApproveAgrees(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	sel := fx.selection("c-ready")
	revision, err := fx.approval.Revision(ctx, fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = revision
	var wg sync.WaitGroup
	errCh := make(chan error, 8)
	revCh := make(chan string, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			granted, err := fx.approval.Approve(ctx, fx.admin, sel)
			errCh <- err
			revCh <- granted.Revision
		}()
	}
	wg.Wait()
	close(errCh)
	close(revCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
	for got := range revCh {
		if got != revision {
			t.Fatalf("revision %s", got)
		}
	}
}

func TestSensitiveContactStaysOutOfAudit(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", `{"id":"c-ssn","kind":"person","full_name":"Secret","ssn_ein":"`+secretSSN+`"}`))
	sel := fx.approveReady(t, "c-ssn")
	granted, err := fx.approval.Revalidate(ctx, fx.admin, sel)
	if err != nil || !granted.SensitiveContact || granted.DomainWrites != 0 {
		t.Fatalf("grant %+v %v", granted, err)
	}
	if containsPlaintext(t, fx.dir, secretSSN) {
		t.Fatal("ssn was stored in the clear")
	}
	for _, row := range fx.rows(t) {
		if strings.Contains(row.NewValue, secretSSN) || strings.Contains(row.OldValue, secretSSN) || strings.Contains(row.Reason, secretSSN) {
			t.Fatalf("audit carried ssn %+v", row)
		}
	}
	if !sensitiveAllowed(fx.admin) || sensitiveAllowed(domain.Principal{UserID: fx.admin.UserID, Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}) {
		t.Fatal("sensitive contact authority")
	}
}

func TestLiveApprovalRejectsADifferentSelection(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-a", "Ada", ""), contactLine("c-b", "Bea", "")))
	first := fx.approveReady(t, "c-a")
	other := fx.selection("c-b")
	revision, err := fx.approval.Revision(ctx, fx.admin, other)
	if err != nil {
		t.Fatal(err)
	}
	other.Revision = revision
	if _, err := fx.approval.Approve(ctx, fx.admin, other); !errors.Is(err, ErrConflict) {
		t.Fatalf("second contact: %v", err)
	}
	rival := testPrincipal(t, 12)
	fx.user(rival, domain.RoleAdmin, true)
	if _, err := fx.approval.Approve(ctx, rival, first); !errors.Is(err, ErrConflict) {
		t.Fatalf("other administrator: %v", err)
	}
	stored, ok, err := fx.repo.ContactApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || !ok || stored.Revision != first.Revision || stored.AdministratorID != string(fx.admin.UserID) {
		t.Fatalf("stored approval changed ok=%v revision=%s admin=%s err=%v", ok, stored.Revision, stored.AdministratorID, err)
	}
	checked, err := fx.approval.Revalidate(ctx, fx.admin, first)
	if err != nil || checked.Revision != first.Revision || checked.CommitAllowed || checked.DomainWrites != 0 {
		t.Fatalf("original grant %+v %v", checked, err)
	}
}

func TestApprovalRequiresPublishedSourceAudit(t *testing.T) {
	ctx := context.Background()
	raw := archive(t, "export-1", contactLine("c-ready", secretName, ""))
	fx := newFixture(t, raw)
	sel := fx.selection("c-ready")
	sel.JobID = "job-without-source-audit"
	fx.stage(t, sel.JobID, raw)
	fx.review(t, sel.JobID, raw)

	gate, err := portablesource.NewInstallGate(fx.users, fx.install)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &blockOutcome{base: fx.audit, block: true, blockField: "source_association_published"}
	source, err := portablesource.New(fx.repo, gate, recorder)
	if err != nil {
		t.Fatal(err)
	}
	_, err = source.Confirm(ctx, fx.admin, portablesource.Confirmation{
		FirmID: sel.FirmID, ProfileID: sel.ProfileID, JobID: sel.JobID,
		EvidenceReference: sel.EvidenceReference, EvidenceRevision: sel.EvidenceRevision,
	})
	if err == nil {
		t.Fatal("source confirmation acknowledged a missing outcome")
	}
	scope := portableimport.Scope{Owner: sel.FirmID, Job: sel.JobID}
	assoc, ok, err := fx.repo.Association(ctx, scope)
	if err != nil || !ok {
		t.Fatalf("source seal missing: %v", err)
	}
	if _, err := fx.audit.Get(ctx, domain.ID(assoc.OutcomeAuditID)); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("source outcome should be missing: %v", err)
	}
	sel.Revision, err = fx.approval.Revision(ctx, fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.approval.Approve(ctx, fx.admin, sel); err == nil || strings.Contains(err.Error(), secretName) || strings.Contains(err.Error(), verifiedSet) {
		t.Fatalf("approval accepted a dangling binding: %v", err)
	}
	if _, ok, err := fx.repo.ContactApproval(ctx, scope); err != nil || ok {
		t.Fatalf("approval seal was published without a source outcome: %v %v", ok, err)
	}
	if countField(t, fx, "approval_published") != 0 {
		t.Fatal("a dangling approval was stored")
	}
	if _, err := fx.audit.Get(ctx, domain.ID(assoc.OutcomeAuditID)); !errors.Is(err, repository.ErrNotFound) {
		t.Fatalf("source publication appeared before retry: %v", err)
	}
	retried, err := portablesource.New(fx.repo, gate, fx.audit)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := retried.Confirm(ctx, fx.admin, portablesource.Confirmation{
		FirmID: sel.FirmID, ProfileID: sel.ProfileID, JobID: sel.JobID,
		EvidenceReference: sel.EvidenceReference, EvidenceRevision: sel.EvidenceRevision,
	}); err != nil {
		t.Fatal(err)
	}
	published, err := fx.audit.Get(ctx, domain.ID(assoc.OutcomeAuditID))
	if err != nil || published.ActorID != fx.admin.UserID || !portablesource.MatchesPublishedAssociationAudit(published, assoc) {
		t.Fatalf("source retry did not keep the original actor: %+v %v", published.ActorID, err)
	}
	grant, err := fx.approval.Approve(ctx, fx.admin, sel)
	if err != nil || grant.Revision != sel.Revision || grant.CommitAllowed || grant.DomainWrites != 0 {
		t.Fatalf("approval after source retry: %+v %v", grant, err)
	}
	if _, err := fx.repo.Cleanup(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	outcome := rowByField(t, fx, "approval_published")
	trace := parseTrace(t, outcome.NewValue)
	if trace["binding"] != assoc.OutcomeAuditID || trace["profile"] != profileID || trace["evidence"] != evidenceRef || trace["evidence_revision"] != revCurrent || trace["revision"] != sel.Revision {
		t.Fatalf("trace %+v", trace)
	}
	kept, err := fx.audit.Get(ctx, domain.ID(trace["binding"]))
	if err != nil || kept.NewValue != published.NewValue {
		t.Fatalf("source publication did not survive cleanup: %v", err)
	}
	linked := parseTrace(t, kept.NewValue)
	if linked["system"] != verifiedSys || linked["dataset"] != verifiedSet || linked["profile"] != profileID || linked["revision"] != revCurrent {
		t.Fatalf("linked binding %+v", linked)
	}
	if strings.Contains(outcome.NewValue, verifiedSet) || strings.Contains(outcome.NewValue, secretRaw) || strings.Contains(outcome.NewValue, secretName) || strings.Contains(outcome.NewValue, "c-ready") {
		t.Fatal("approval trace copied protected text")
	}
}

func TestRevalidateRecoversLegacyApprovalIntent(t *testing.T) {
	for _, block := range []bool{false, true} {
		t.Run(fmt.Sprintf("pending=%t", block), func(t *testing.T) {
			ctx := context.Background()
			fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
			sel := fx.selection("c-ready")
			derived, err := fx.approval.derive(ctx, sel)
			if err != nil {
				t.Fatal(err)
			}
			sel.Revision = derived.revision
			approval := derived.approval
			legacy, err := json.Marshal(legacyApprovalAuditBinding{
				PreviewRevision:   sel.Revision,
				ArchiveDigest:     approval.ArchiveDigest,
				ProfileID:         approval.ProfileID,
				SourceSystem:      approval.SourceSystem,
				DatasetID:         approval.DatasetID,
				EvidenceReference: approval.EvidenceReference,
				EvidenceRevision:  approval.EvidenceRevision,
			})
			if err != nil {
				t.Fatal(err)
			}
			recorder := &blockOutcome{base: fx.audit, block: block, legacyIntent: string(legacy)}
			svc, err := New(fx.repo, fx.users, fx.contracts, recorder)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := svc.Approve(ctx, fx.admin, sel); (err != nil) != block {
				t.Fatalf("approve: %v", err)
			}
			repo, err := portableimport.OpenRepository(fx.dir, fx.key)
			if err != nil {
				t.Fatal(err)
			}
			svc, err = New(repo, fx.users, fx.contracts, fx.audit)
			if err != nil {
				t.Fatal(err)
			}
			if grant, err := svc.Revalidate(ctx, fx.admin, sel); err != nil || grant.Revision != sel.Revision {
				t.Fatalf("legacy revalidation: %+v %v", grant, err)
			}
			if countField(t, fx, "approval_published") != 1 || countField(t, fx, "approval_intent") != 1 {
				t.Fatal("expected exactly one publication and one intent after recovery")
			}
		})
	}
}

func TestRevalidateRecoversMissingOutcome(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	sel := fx.selection("c-ready")
	scope := portableimport.Scope{Owner: fx.install, Job: fx.job}
	reviewer := testPrincipal(t, 5)
	fx.user(reviewer, domain.RoleAdmin, true)
	revision, err := fx.approval.Revision(ctx, fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = revision
	blocked := &blockOutcome{base: fx.audit, block: true}
	svc, err := New(fx.repo, fx.users, fx.contracts, blocked)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(ctx, fx.admin, sel); err == nil || strings.Contains(err.Error(), secretName) {
		t.Fatalf("blocked outcome: %v", err)
	}
	stored, ok, err := fx.repo.ContactApproval(ctx, scope)
	if err != nil || !ok || stored.Revision != revision {
		t.Fatalf("seal after failed outcome ok=%v err=%v", ok, err)
	}
	if countField(t, fx, "approval_published") != 0 {
		t.Fatal("outcome row was stored")
	}
	reopened, err := portableimport.OpenRepository(fx.dir, fx.key)
	if err != nil {
		t.Fatal(err)
	}
	fx.repo = reopened
	svc, err = New(fx.repo, fx.users, fx.contracts, blocked)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Revalidate(ctx, reviewer, sel); err == nil {
		t.Fatal("revalidate returned a grant without the outcome")
	}
	if err := fx.repo.Cancel(ctx, scope); !errors.Is(err, portableimport.ErrApprovalAuditPending) {
		t.Fatalf("cancel with missing outcome: %v", err)
	}
	if result, err := fx.repo.Cleanup(ctx, time.Now().Add(time.Hour)); err != nil || result.RemovedJobs != 0 {
		t.Fatalf("cleanup with missing outcome: %+v %v", result, err)
	}
	checkedIntent := false
	result, err := fx.repo.CleanupHistorical(ctx, time.Now().Add(time.Hour), []portableimport.Scope{scope}, func(_ context.Context, id, _ string) (bool, error) {
		checkedIntent = id == stored.IntentAuditID
		return false, nil
	}, nil)
	if err != nil || result.RemovedJobs != 0 || !checkedIntent {
		t.Fatalf("historical scope with an active intent: %+v %v", result, err)
	}
	blocked.block = false
	granted, err := svc.Revalidate(ctx, reviewer, sel)
	if err != nil || granted.Revision != revision || granted.CommitAllowed || granted.DomainWrites != 0 {
		t.Fatalf("recovered grant %+v %v", granted, err)
	}
	if _, err := svc.Revalidate(ctx, reviewer, sel); err != nil {
		t.Fatal(err)
	}
	if countField(t, fx, "approval_published") != 1 || countField(t, fx, "approval_intent") != 1 {
		t.Fatalf("published %d intent %d", countField(t, fx, "approval_published"), countField(t, fx, "approval_intent"))
	}
	for _, row := range fx.rows(t) {
		if row.Field == "approval_published" && (string(row.ID) != stored.OutcomeAuditID || row.ActorID != fx.admin.UserID) {
			t.Fatalf("outcome id %s stored %s", row.ID, stored.OutcomeAuditID)
		}
	}
	if err := fx.repo.Cancel(ctx, scope); err != nil {
		t.Fatalf("cancel after recovery: %v", err)
	}
	if _, err := fx.repo.Resume(ctx, scope); !errors.Is(err, portableimport.ErrCancelled) {
		t.Fatalf("resume after cancellation: %v", err)
	}
}

func TestReplacingPendingSelectionClosesItsIntent(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1",
		contactLine("c-first", secretName, ""), contactLine("c-next", "Next contact", ""),
	))
	first := fx.selection("c-first")
	var err error
	first.Revision, err = fx.approval.Revision(ctx, fx.admin, first)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { portableimport.SetContactApprovalBarrier(nil) })
	portableimport.SetContactApprovalBarrier(func() error { return errors.New("stopped before publication") })
	_, err = fx.approval.Approve(ctx, fx.admin, first)
	portableimport.SetContactApprovalBarrier(nil)
	if err == nil {
		t.Fatal("approval unexpectedly published")
	}
	next := fx.selection("c-next")
	next.Revision, err = fx.approval.Revision(ctx, fx.admin, next)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.approval.Approve(ctx, fx.admin, next); err != nil {
		t.Fatal(err)
	}
	if countField(t, fx, "approval_abandoned") != 1 || countField(t, fx, "approval_published") != 1 {
		t.Fatal("the replacement did not close the previous intent")
	}
}

func TestApprovalRetryDoesNotReuseAbandonedPendingSeal(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	sel := fx.selection("c-ready")
	revision, err := fx.approval.Revision(ctx, fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = revision
	t.Cleanup(func() { portableimport.SetContactApprovalBarrier(nil) })
	portableimport.SetContactApprovalBarrier(func() error { return errors.New("stopped before publication") })
	_, err = fx.approval.Approve(ctx, fx.admin, sel)
	portableimport.SetContactApprovalBarrier(nil)
	if err == nil {
		t.Fatal("approval unexpectedly published")
	}
	scope := portableimport.Scope{Owner: fx.install, Job: fx.job}
	pending, state, err := fx.repo.ReadContactApprovalState(ctx, scope)
	if err != nil || state != portableimport.ContactApprovalPending {
		t.Fatalf("pending approval state %q: %v", state, err)
	}
	intent, err := fx.audit.Get(ctx, domain.ID(pending.IntentAuditID))
	if err != nil {
		t.Fatal(err)
	}
	// Cancellation recorded abandonment, then stopped before removing its seal.
	if _, err := fx.audit.Record(ctx, fx.admin, audit.Change{
		ID: domain.ID(pending.OutcomeAuditID), Entity: intent.Entity, EntityID: intent.EntityID,
		Field: "approval_abandoned", Old: pending.IntentAuditID, New: intent.NewValue,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.approval.Approve(ctx, fx.admin, sel); err != nil {
		t.Fatal(err)
	}
	published, found, err := fx.repo.ContactApproval(ctx, scope)
	if err != nil || !found || published.OutcomeAuditID == pending.OutcomeAuditID || countField(t, fx, "approval_published") != 1 {
		t.Fatalf("retry did not publish a new operation: %t, %v", found, err)
	}
}

func TestAbandonPendingContactApprovalAfterEvidenceChanges(t *testing.T) {
	for _, action := range []string{"cancel", "expire"} {
		t.Run(action, func(t *testing.T) {
			ctx := context.Background()
			fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
			sel := fx.selection("c-ready")
			revision, err := fx.approval.Revision(ctx, fx.admin, sel)
			if err != nil {
				t.Fatal(err)
			}
			sel.Revision = revision
			t.Cleanup(func() { portableimport.SetContactApprovalBarrier(nil) })
			portableimport.SetContactApprovalBarrier(func() error { return errors.New("stopped before publication") })
			_, err = fx.approval.Approve(ctx, fx.admin, sel)
			portableimport.SetContactApprovalBarrier(nil)
			if err == nil || countField(t, fx, "approval_intent") != 1 {
				t.Fatalf("approval did not leave an active intent: %v", err)
			}
			scope := portableimport.Scope{Owner: fx.install, Job: fx.job}
			assoc, ok, err := fx.repo.Association(ctx, scope)
			if err != nil || !ok {
				t.Fatalf("association unavailable: %t, %v", ok, err)
			}
			if err := fx.repo.SaveEvidence(ctx, portableimport.Evidence{
				FirmID: assoc.FirmID, Reference: assoc.EvidenceReference, Revision: "superseding-revision",
				Namespace: assoc.Namespace, SourceSystem: assoc.SourceSystem, DatasetID: assoc.DatasetID,
			}); err != nil {
				t.Fatal(err)
			}
			unresolved := func(context.Context, string, string) (bool, error) { return false, nil }
			if action == "cancel" {
				if err := fx.repo.CancelWithApprovalHistory(ctx, scope, unresolved, nil); err != nil {
					t.Fatal(err)
				}
			} else {
				result, err := fx.repo.CleanupHistorical(ctx, time.Now().Add(time.Hour), []portableimport.Scope{scope}, unresolved, nil)
				if err != nil || result.RemovedJobs != 1 {
					t.Fatalf("expired job was retained: %+v, %v", result, err)
				}
			}
			if countField(t, fx, "approval_abandoned") != 1 || countField(t, fx, "approval_published") != 0 {
				t.Fatal("cleanup did not close the pending approval as abandoned")
			}
		})
	}
}

func TestStaleRefreshRecoversPriorOutcome(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	version, sum := portabledata.ContactsImportContract()
	fx.contracts.contract = Contract{FormatVersion: version, SchemaSHA256: sum, TableVersion: "2150"}
	blocked := &blockOutcome{base: fx.audit, block: true}
	svc, err := New(fx.repo, fx.users, fx.contracts, blocked)
	if err != nil {
		t.Fatal(err)
	}
	sel := fx.selection("c-ready")
	revision, err := svc.Revision(ctx, fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = revision
	if _, err := svc.Approve(ctx, fx.admin, sel); err == nil || strings.Contains(err.Error(), secretName) {
		t.Fatalf("blocked outcome: %v", err)
	}
	stored, ok, err := fx.repo.ContactApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || !ok || stored.OutcomeAuditID == "" || stored.Revision != revision {
		t.Fatalf("first seal ok=%v %+v err=%v", ok, stored, err)
	}
	priorOutcome := stored.OutcomeAuditID
	replacementAdmin := testPrincipal(t, 5)
	fx.user(replacementAdmin, domain.RoleAdmin, true)
	fx.contracts.contract.TableVersion = "2151"
	fresh, err := svc.Revision(ctx, fx.admin, fx.selection("c-ready"))
	if err != nil || fresh == revision {
		t.Fatalf("fresh revision %s err %v", fresh, err)
	}
	replacement := fx.selection("c-ready")
	replacement.Revision = fresh
	if _, err := svc.Approve(ctx, replacementAdmin, replacement); err == nil {
		t.Fatal("refresh replaced the seal before the prior outcome was stored")
	}
	reopened, err := portableimport.OpenRepository(fx.dir, fx.key)
	if err != nil {
		t.Fatal(err)
	}
	fx.repo = reopened
	svc, err = New(fx.repo, fx.users, fx.contracts, blocked)
	if err != nil {
		t.Fatal(err)
	}
	kept, ok, err := fx.repo.ContactApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || !ok || kept.Revision != revision || kept.OutcomeAuditID != priorOutcome {
		t.Fatalf("seal after refused refresh ok=%v revision=%s outcome=%s err=%v", ok, kept.Revision, kept.OutcomeAuditID, err)
	}
	if countField(t, fx, "approval_published") != 0 {
		t.Fatal("prior outcome was stored while the recorder was blocked")
	}
	blocked.block = false
	cancelled, err := NewWithEvidence(fx.repo, fx.users, fx.contracts, blocked, func(context.Context, Selection) (func(), error) {
		return nil, ErrUnavailable
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cancelled.Revalidate(ctx, fx.admin, sel); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("cancelled approval revalidation: %v", err)
	}
	if countField(t, fx, "approval_published") != 0 {
		t.Fatal("cancelled upload recovered an approval publication")
	}
	stale, err := NewWithEvidence(fx.repo, fx.users, fx.contracts, blocked, func(context.Context, Selection) (func(), error) {
		return nil, ErrStale
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := stale.RecoverPublishedOutcome(ctx, replacementAdmin, portableimport.Scope{Owner: fx.install, Job: fx.job}); err != nil {
		t.Fatalf("record the sealed approval outcome without revalidation: %v", err)
	}
	if _, err := stale.Revalidate(ctx, fx.admin, sel); !errors.Is(err, ErrStale) {
		t.Fatalf("stale approval revalidation: %v", err)
	}
	if countField(t, fx, "approval_published") != 1 {
		t.Fatal("stale approval lost its interrupted publication audit")
	}
	granted, err := svc.Approve(ctx, replacementAdmin, replacement)
	if err != nil || granted.Revision != fresh || granted.TableVersion != "2151" || granted.CommitAllowed || granted.DomainWrites != 0 {
		t.Fatalf("refresh %+v %v", granted, err)
	}
	foundPrior := false
	for _, row := range fx.rows(t) {
		if row.Field == "approval_published" && string(row.ID) == priorOutcome {
			if row.ActorID != fx.admin.UserID {
				t.Fatalf("recovered outcome was attributed to %s", row.ActorID)
			}
			foundPrior = true
		}
	}
	if !foundPrior {
		t.Fatal("prior publication outcome was not recovered")
	}
	now, ok, err := fx.repo.ContactApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job})
	if err != nil || !ok || now.Revision != fresh || now.OutcomeAuditID == priorOutcome {
		t.Fatalf("refreshed seal ok=%v revision=%s outcome=%s err=%v", ok, now.Revision, now.OutcomeAuditID, err)
	}
	if _, err := svc.Revalidate(ctx, fx.admin, sel); !errors.Is(err, ErrStale) {
		t.Fatalf("old revision: %v", err)
	}
	checked, err := svc.Revalidate(ctx, fx.admin, replacement)
	if err != nil || checked.Revision != fresh || checked.DomainWrites != 0 {
		t.Fatalf("new grant %+v %v", checked, err)
	}
}

func TestOutcomeTraceSurvivesCleanup(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	sel := fx.approveReady(t, "c-ready")
	if _, err := fx.repo.Cleanup(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.repo.Resume(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job}); !errors.Is(err, portableimport.ErrNotPublished) && !errors.Is(err, portableimport.ErrCancelled) {
		t.Fatalf("staging remained: %v", err)
	}
	var outcome domain.AuditEntry
	for _, row := range fx.rows(t) {
		if row.Entity == auditEntity && row.Field == "approval_published" {
			outcome = row
			break
		}
	}
	if outcome.ID.IsZero() || outcome.ActorID != fx.admin.UserID {
		t.Fatalf("outcome %+v", outcome)
	}
	trace := parseTrace(t, outcome.NewValue)
	if trace["revision"] != sel.Revision || trace["profile"] != profileID || trace["evidence"] != evidenceRef || trace["evidence_revision"] != revCurrent {
		t.Fatalf("trace %+v", trace)
	}
	binding, err := fx.audit.Get(ctx, domain.ID(trace["binding"]))
	if err != nil {
		t.Fatal(err)
	}
	linked := parseTrace(t, binding.NewValue)
	if linked["profile"] != profileID || linked["system"] != verifiedSys || linked["dataset"] != verifiedSet || linked["evidence"] != evidenceRef || linked["revision"] != revCurrent {
		t.Fatalf("binding trace %+v", linked)
	}
	for _, row := range fx.rows(t) {
		blob := row.OldValue + "\n" + row.NewValue + "\n" + row.Reason
		if strings.Contains(blob, secretRaw) || strings.Contains(blob, secretName) || strings.Contains(blob, "c-ready") {
			t.Fatalf("audit leaked protected text in %s", row.Field)
		}
		if row.Entity == auditEntity && strings.Contains(blob, verifiedSet) {
			t.Fatalf("approval audit copied the dataset id: %s", row.NewValue)
		}
	}
}

func TestLegacyIntentRejectsTrailingData(t *testing.T) {
	ctx := context.Background()
	fx := newFixture(t, archive(t, "export-1", contactLine("c-ready", secretName, "")))
	derived, err := fx.approval.derive(ctx, fx.selection("c-ready"))
	if err != nil {
		t.Fatal(err)
	}
	approval := derived.approval
	approval.Revision = derived.revision
	raw, err := json.Marshal(legacyApprovalAuditBinding{
		PreviewRevision: approval.Revision, ArchiveDigest: approval.ArchiveDigest, ProfileID: approval.ProfileID,
		SourceSystem: approval.SourceSystem, DatasetID: approval.DatasetID, EvidenceReference: approval.EvidenceReference,
		EvidenceRevision: approval.EvidenceRevision,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !matchesApprovalIntent(string(raw)+" \n\t", "trace", approval) {
		t.Fatal("whitespace after a legacy intent was rejected")
	}
	for _, extra := range []string{`{"preview_revision":"other"}`, " trailing", "\nnot-json"} {
		if matchesApprovalIntent(string(raw)+extra, "trace", approval) {
			t.Fatal("legacy intent accepted trailing data")
		}
	}
	sel := fx.selection("c-ready")
	sealed, err := newOperation(approval, fx.admin)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fx.repo.PublishContactApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job}, sealed, func(phase string, got portableimport.ContactApproval) error {
		if phase != portableimport.ApprovalPhaseIntent {
			return errors.New("outcome stopped")
		}
		_, recordErr := fx.audit.Record(ctx, fx.admin, audit.Change{
			ID: domain.ID(got.IntentAuditID), Entity: auditEntity, EntityID: approvalEntityID(got.FirmID, got.JobID),
			Field: "approval_intent", New: string(raw) + `{"extra":true}`, Reason: "contact import approval",
		})
		return recordErr
	}, func() error { return nil }, nil)
	if err == nil {
		t.Fatal("trailing intent published an outcome")
	}
	fx.reopen(t)
	sel.Revision = approval.Revision
	if _, err := fx.approval.Revalidate(ctx, fx.admin, sel); err == nil || strings.Contains(err.Error(), secretName) || strings.Contains(err.Error(), verifiedSet) {
		t.Fatalf("revalidate accepted a malformed intent: %v", err)
	}
	if countField(t, fx, "approval_published") != 0 {
		t.Fatal("malformed intent produced a publication")
	}
}

func TestLegacyJSONIntentRecoversAcrossReopen(t *testing.T) {
	raw := archive(t, "export-1", contactLine("c-ready", secretName, ""))
	t.Run("completed", func(t *testing.T) {
		ctx := context.Background()
		fx := newFixture(t, raw)
		sel, sealed := fx.publishLegacy(t, fx.selection("c-ready"), false)
		fx.reopen(t)
		other := testPrincipal(t, 11)
		fx.user(other, domain.RoleAdmin, true)
		granted, err := fx.approval.Revalidate(ctx, other, sel)
		if err != nil || granted.Revision != sel.Revision || granted.CommitAllowed || granted.DomainWrites != 0 {
			t.Fatalf("grant %+v %v", granted, err)
		}
		if countField(t, fx, "approval_published") != 1 || countField(t, fx, "approval_intent") != 1 {
			t.Fatalf("published %d intent %d", countField(t, fx, "approval_published"), countField(t, fx, "approval_intent"))
		}
		intent := rowByField(t, fx, "approval_intent")
		outcome := rowByField(t, fx, "approval_published")
		if string(intent.ID) != sealed.IntentAuditID || !strings.HasPrefix(intent.NewValue, "{") || !strings.HasPrefix(outcome.NewValue, "{") {
			t.Fatalf("completed history was rewritten")
		}
		if _, err := fx.approval.Revalidate(ctx, other, sel); err != nil {
			t.Fatal(err)
		}
		if countField(t, fx, "approval_published") != 1 {
			t.Fatal("completed outcome was appended again")
		}
	})
	t.Run("pending", func(t *testing.T) {
		ctx := context.Background()
		fx := newFixture(t, raw)
		sel, sealed := fx.publishLegacy(t, fx.selection("c-ready"), true)
		fx.reopen(t)
		other := testPrincipal(t, 12)
		fx.user(other, domain.RoleAdmin, true)
		if _, err := fx.approval.Revalidate(ctx, other, sel); err != nil {
			t.Fatal(err)
		}
		outcome := rowByField(t, fx, "approval_published")
		if string(outcome.ID) != sealed.OutcomeAuditID || outcome.ActorID != fx.admin.UserID {
			t.Fatalf("outcome %+v stored %s", outcome, sealed.OutcomeAuditID)
		}
		if !strings.Contains(outcome.NewValue, "binding=") || strings.Contains(outcome.NewValue, verifiedSet) || strings.Contains(outcome.NewValue, secretName) || strings.Contains(outcome.NewValue, secretRaw) || strings.Contains(outcome.NewValue, "c-ready") {
			t.Fatal("recovered outcome was not the protected trace")
		}
		intent := rowByField(t, fx, "approval_intent")
		if !strings.HasPrefix(intent.NewValue, "{") || !strings.Contains(intent.NewValue, sealed.Revision) {
			t.Fatalf("intent was rewritten: %s", intent.NewValue)
		}
		if _, err := fx.approval.Revalidate(ctx, other, sel); err != nil || countField(t, fx, "approval_published") != 1 {
			t.Fatalf("second recovery err=%v count=%d", err, countField(t, fx, "approval_published"))
		}
	})
	t.Run("stale refresh", func(t *testing.T) {
		ctx := context.Background()
		fx := newFixture(t, raw)
		sel, sealed := fx.publishLegacy(t, fx.selection("c-ready"), true)
		other := testPrincipal(t, 13)
		fx.user(other, domain.RoleAdmin, true)
		fx.contracts.contract.TableVersion = "2151"
		fresh, err := fx.approval.Revision(ctx, other, fx.selection("c-ready"))
		if err != nil || fresh == sel.Revision {
			t.Fatalf("fresh %s err %v", fresh, err)
		}
		replacement := fx.selection("c-ready")
		replacement.Revision = fresh
		granted, err := fx.approval.Approve(ctx, other, replacement)
		if err != nil || granted.Revision != fresh || granted.DomainWrites != 0 {
			t.Fatalf("refresh %+v %v", granted, err)
		}
		var prior domain.AuditEntry
		for _, row := range fx.rows(t) {
			if row.Field == "approval_published" && string(row.ID) == sealed.OutcomeAuditID {
				prior = row
			}
		}
		if prior.ActorID != fx.admin.UserID {
			t.Fatalf("prior outcome %+v", prior)
		}
		intent := rowByID(t, fx, sealed.IntentAuditID)
		if !strings.HasPrefix(intent.NewValue, "{") {
			t.Fatalf("prior intent was rewritten: %s", intent.NewValue)
		}
	})
}

func TestApprovalSourcesDoNotImportWriters(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	set := token.NewFileSet()
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(set, name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			switch path {
			case "github.com/CharitonMedia/togavsu/internal/practice",
				"github.com/CharitonMedia/togavsu/internal/billing",
				"github.com/CharitonMedia/togavsu/internal/core":
				t.Fatalf("%s imports %s", name, path)
			}
		}
	}
}

type fixture struct {
	t         *testing.T
	repo      *portableimport.Repository
	key       []byte
	dir       string
	install   string
	job       string
	admin     domain.Principal
	users     *directory
	audit     *audit.Service
	mem       *audit.Memory
	source    *portablesource.Service
	approval  *Service
	contracts *contractStub
}

func TestPreviouslyStagedInvalidNameIsIneligible(t *testing.T) {
	fx := newFixture(t, archive(t, "export-1", contactLine("legacy", "Ada", ""), contactLine("ready", "Grace", "")))
	ctx := context.Background()
	bound, err := fx.approval.boundPreview(ctx, fx.selection())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", " Ada "} {
		// Keep the ready preview from the old staging rules and supply its saved projection.
		bound.projections["legacy"] = []byte(fmt.Sprintf(`{"id":"legacy","kind":"person","full_name":%q}`, name))
		shown, _, err := fx.approval.eligibleShown(ctx, fx.admin, bound)
		if err != nil || len(shown) != 1 || shown[0].SourceID != "ready" {
			t.Fatalf("offered contacts %+v, error %v", shown, err)
		}
		if _, err := fx.approval.deriveFrom(ctx, fx.selection("legacy"), bound); !errors.Is(err, ErrDenied) {
			t.Fatalf("legacy projection was not denied: %v", err)
		}
		if _, err := fx.approval.deriveFrom(ctx, fx.selection("ready"), bound); err != nil {
			t.Fatalf("valid contact was not eligible: %v", err)
		}
	}
}

func newFixture(t *testing.T, raw []byte) *fixture {
	return prepareFixture(t, raw, false)
}

func prepareFixture(t *testing.T, raw []byte, blockSourcePublication bool) *fixture {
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
	fx := &fixture{t: t, repo: repo, key: key, dir: dir, install: repo.InstallationID(), job: "job-1", admin: admin, users: users, audit: rec, mem: mem, contracts: &contractStub{}}
	fx.user(admin, domain.RoleAdmin, true)
	version, sum := portabledata.ContactsImportContract()
	fx.contracts.contract = Contract{FormatVersion: version, SchemaSHA256: sum, TableVersion: "2150"}
	gate, err := portablesource.NewInstallGate(users, fx.install)
	if err != nil {
		t.Fatal(err)
	}
	var sourceRecorder portablesource.Recorder = rec
	if blockSourcePublication {
		sourceRecorder = &blockField{base: rec, field: "source_association_published"}
	}
	source, err := portablesource.New(repo, gate, sourceRecorder)
	if err != nil {
		t.Fatal(err)
	}
	fx.source = source
	fx.approval = fx.serviceWithContract(t)
	if err := source.RegisterProfile(context.Background(), admin, portableimport.Profile{FirmID: fx.install, ID: profileID, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet}); err != nil {
		t.Fatal(err)
	}
	if err := source.RegisterEvidence(context.Background(), admin, evidenceAt(fx.install, revCurrent)); err != nil {
		t.Fatal(err)
	}
	fx.stage(t, fx.job, raw)
	fx.review(t, fx.job, raw)
	_, err = source.Confirm(context.Background(), admin, portablesource.Confirmation{FirmID: fx.install, ProfileID: profileID, JobID: fx.job, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent})
	if blockSourcePublication {
		if err == nil {
			t.Fatal("source publication was stored while the recorder was blocked")
		}
	} else if err != nil {
		t.Fatal(err)
	}
	return fx
}

func (fx *fixture) serviceWithContract(t *testing.T) *Service {
	t.Helper()
	svc, err := New(fx.repo, fx.users, fx.contracts, fx.audit)
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func (fx *fixture) selection(ids ...string) Selection {
	return Selection{FirmID: fx.install, JobID: fx.job, ProfileID: profileID, EvidenceReference: evidenceRef, EvidenceRevision: revCurrent, SourceIDs: ids}
}

func (fx *fixture) reopen(t *testing.T) {
	t.Helper()
	repo, err := portableimport.OpenRepository(fx.dir, fx.key)
	if err != nil {
		t.Fatal(err)
	}
	fx.repo = repo
	fx.approval = fx.serviceWithContract(t)
}

func (fx *fixture) publishLegacy(t *testing.T, sel Selection, blockOutcome bool) (Selection, portableimport.ContactApproval) {
	t.Helper()
	ctx := context.Background()
	derived, err := fx.approval.derive(ctx, sel)
	if err != nil {
		t.Fatal(err)
	}
	approval, err := newOperation(derived.approval, fx.admin)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = approval.Revision
	_, err = fx.repo.PublishContactApproval(ctx, portableimport.Scope{Owner: fx.install, Job: fx.job}, approval, func(phase string, got portableimport.ContactApproval) error {
		id := domain.ID(got.IntentAuditID)
		field := "approval_intent"
		if phase != portableimport.ApprovalPhaseIntent {
			if blockOutcome {
				return errors.New("outcome stopped")
			}
			id = domain.ID(got.OutcomeAuditID)
			field = "approval_published"
		}
		raw, marshalErr := json.Marshal(legacyApprovalAuditBinding{
			PreviewRevision: got.Revision, ArchiveDigest: got.ArchiveDigest, ProfileID: got.ProfileID,
			SourceSystem: got.SourceSystem, DatasetID: got.DatasetID, EvidenceReference: got.EvidenceReference,
			EvidenceRevision: got.EvidenceRevision,
		})
		if marshalErr != nil {
			return marshalErr
		}
		_, recordErr := fx.audit.Record(ctx, fx.admin, audit.Change{
			ID: id, Entity: auditEntity, EntityID: approvalEntityID(got.FirmID, got.JobID),
			Field: field, New: string(raw), Reason: "contact import approval",
		})
		return recordErr
	}, func() error { return nil }, nil)
	if blockOutcome {
		if err == nil {
			t.Fatal("legacy outcome was stored")
		}
	} else if err != nil {
		t.Fatal(err)
	}
	return sel, approval
}

func (fx *fixture) approveReady(t *testing.T, id string) Selection {
	t.Helper()
	sel := fx.selection(id)
	revision, err := fx.approval.Revision(context.Background(), fx.admin, sel)
	if err != nil {
		t.Fatal(err)
	}
	sel.Revision = revision
	if _, err := fx.approval.Approve(context.Background(), fx.admin, sel); err != nil {
		t.Fatal(err)
	}
	return sel
}

func (fx *fixture) stage(t *testing.T, job string, raw []byte) {
	t.Helper()
	if _, err := fx.repo.Stage(context.Background(), portableimport.Scope{Owner: fx.install, Job: job}, bytes.NewReader(raw), int64(len(raw))); err != nil {
		t.Fatal(err)
	}
}

func (fx *fixture) review(t *testing.T, job string, raw []byte) {
	t.Helper()
	fx.reviewRevision(t, job, revCurrent, raw)
}

func (fx *fixture) reviewRevision(t *testing.T, job, revision string, raw []byte) {
	t.Helper()
	payload := sha256.Sum256([]byte(secretRaw))
	archiveSum := sha256.Sum256(raw)
	err := fx.source.RecordEvidenceReview(context.Background(), fx.admin, portablesource.EvidenceReview{
		FirmID: fx.install, ProfileID: profileID, JobID: job, ArchiveSHA256: hex.EncodeToString(archiveSum[:]),
		Reference: evidenceRef, Revision: revision, Namespace: namespaceOK, SourceSystem: verifiedSys, DatasetID: verifiedSet,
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

func (fx *fixture) deactivate(id domain.ID) domain.User {
	fx.users.mu.Lock()
	defer fx.users.mu.Unlock()
	user := fx.users.users[id]
	user.Active = false
	fx.users.users[id] = user
	return user
}

func (fx *fixture) activate(user domain.User) {
	user.Active = true
	fx.users.mu.Lock()
	fx.users.users[user.ID] = user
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

type blockOutcome struct {
	base interface {
		Get(context.Context, domain.ID) (domain.AuditEntry, error)
		Record(context.Context, domain.Principal, audit.Change) (domain.AuditEntry, error)
		Rows(context.Context, audit.RowQuery) ([]domain.AuditEntry, error)
	}
	block        bool
	blockField   string
	legacyIntent string
}

func (b *blockOutcome) Get(ctx context.Context, id domain.ID) (domain.AuditEntry, error) {
	return b.base.Get(ctx, id)
}

func (b *blockOutcome) Rows(ctx context.Context, query audit.RowQuery) ([]domain.AuditEntry, error) {
	return b.base.Rows(ctx, query)
}

func (b *blockOutcome) Record(ctx context.Context, principal domain.Principal, change audit.Change) (domain.AuditEntry, error) {
	field := b.blockField
	if field == "" {
		field = "approval_published"
	}
	if b.block && change.Field == field {
		return domain.AuditEntry{}, errors.New("outcome stopped")
	}
	if b.legacyIntent != "" && change.Field == "approval_intent" {
		change.New = b.legacyIntent
	}
	return b.base.Record(ctx, principal, change)
}

type blockField struct {
	base interface {
		Get(context.Context, domain.ID) (domain.AuditEntry, error)
		Record(context.Context, domain.Principal, audit.Change) (domain.AuditEntry, error)
		Rows(context.Context, audit.RowQuery) ([]domain.AuditEntry, error)
	}
	field string
}

func (b *blockField) Get(ctx context.Context, id domain.ID) (domain.AuditEntry, error) {
	return b.base.Get(ctx, id)
}

func (b *blockField) Rows(ctx context.Context, query audit.RowQuery) ([]domain.AuditEntry, error) {
	return b.base.Rows(ctx, query)
}

func (b *blockField) Record(ctx context.Context, principal domain.Principal, change audit.Change) (domain.AuditEntry, error) {
	if change.Field == b.field {
		return domain.AuditEntry{}, errors.New("audit stopped")
	}
	return b.base.Record(ctx, principal, change)
}

func rowByField(t *testing.T, fx *fixture, field string) domain.AuditEntry {
	t.Helper()
	for _, row := range fx.rows(t) {
		if row.Field == field {
			return row
		}
	}
	t.Fatalf("missing %s", field)
	return domain.AuditEntry{}
}

func rowByID(t *testing.T, fx *fixture, id string) domain.AuditEntry {
	t.Helper()
	row, err := fx.audit.Get(context.Background(), domain.ID(id))
	if err != nil {
		t.Fatal(err)
	}
	return row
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

func countAny(t *testing.T, fx *fixture, field string) int {
	t.Helper()
	n := 0
	for _, row := range fx.rows(t) {
		if row.Field == field {
			n++
		}
	}
	return n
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

type contractStub struct {
	mu       sync.Mutex
	contract Contract
}

func (c *contractStub) ContactsContract(context.Context) (Contract, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.contract, nil
}

func testPrincipal(t *testing.T, node uint16) domain.Principal {
	t.Helper()
	id, err := domain.ComposeV7(1_767_225_600_000, node, 5)
	if err != nil {
		t.Fatal(err)
	}
	return domain.Principal{UserID: id, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
}

func evidenceAt(firm, revision string) portableimport.Evidence {
	return portableimport.Evidence{
		FirmID: firm, Reference: evidenceRef, Revision: revision, Namespace: namespaceOK,
		SourceSystem: verifiedSys, DatasetID: verifiedSet, Payload: []byte(secretRaw),
	}
}

func contactLine(id, name, mode string) string {
	switch mode {
	case "held":
		return `{"id":"` + id + `","display_name":"Ada","full_name":"Grace","kind":"person"}`
	default:
		return `{"id":"` + id + `","kind":"person","full_name":"` + name + `","archived":false}`
	}
}

func archive(t *testing.T, exportID string, lines ...string) []byte {
	t.Helper()
	return archiveWithStreams(t, exportID, nil, lines...)
}

func archiveWithStreams(t *testing.T, exportID string, streams map[string][]string, lines ...string) []byte {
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
	entities := []map[string]any{{"name": "contacts", "count": len(lines), "schema": "schemas/contacts.schema.json"}}
	for name, rows := range streams {
		entities = append(entities, map[string]any{"name": name, "count": len(rows), "schema": "schemas/" + name + ".schema.json"})
	}
	manifest, err := json.Marshal(map[string]any{
		"format": "togavsu-portable-data", "format_version": 1, "export_id": exportID,
		"application_version": "dev", "created_at": "2026-12-16T15:30:00Z", "completeness": "partial",
		"source_system": verifiedSys, "source_dataset_id": verifiedSet,
		"entities": entities,
	})
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Join(lines, "\n") + "\n"
	members := []struct{ name, contents string }{
		{"manifest.json", string(manifest)},
		{"README.txt", "Synthetic portable archive\n"},
		{"schemas/contacts.schema.json", schema},
		{"data/contacts.jsonl", body},
	}
	for name, rows := range streams {
		members = append(members, struct{ name, contents string }{"schemas/" + name + ".schema.json", `{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`},
			struct{ name, contents string }{"data/" + name + ".jsonl", strings.Join(rows, "\n") + "\n"})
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

func denial(t *testing.T, err error) Denial {
	t.Helper()
	var got Denial
	if !errors.As(err, &got) {
		t.Fatalf("got %v", err)
	}
	return got
}
