package portableimport

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
)

const (
	bigMinor      = "9007199254740993"
	documentBody  = "DOCUMENT-BYTES-NOT-STAGED"
	csvBody       = "CSV-BODY-NOT-STAGED"
	schemaBody    = "SCHEMA-BODY-NOT-STAGED"
	moduleBody    = "MODULE-BODY-NOT-STAGED"
	bundledSchema = `{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`
)

func TestStagePositiveCoreSet(t *testing.T) {
	raw := coreArchive(t, "export-1")
	first := NewStore()
	preview := mustStage(t, first, raw)
	assertNoCommit(t, preview)
	if len(preview.Findings) != 1 || !hasFinding(preview, "unsupported_entity", "users", "") {
		t.Fatalf("findings %#v", preview.Findings)
	}
	if preview.Completeness != "complete" || preview.ClaimedSourceSystem != "synthetic-system" || preview.ClaimedSourceDatasetID != "dataset-1" || preview.SourceBinding != sourceBindingUnverified {
		t.Fatalf("provenance %+v", preview)
	}
	if preview.DeclarationCheck != declarationPassed || preview.RecordShapeCheck != recordShapeFindings || preview.SchemaKeywords != schemaKeywordsNotApplied {
		t.Fatalf("evidence %+v", preview)
	}
	if len(preview.Records) != 16 || jobCount(first) != 15 {
		t.Fatalf("records %d stored %d", len(preview.Records), jobCount(first))
	}
	for _, record := range preview.Records {
		if record.Identity.Entity == "users" && record.Disposition == "held" {
			continue
		}
		if record.Disposition != "inserted" || len(record.ExportIDs) != 1 || record.ExportIDs[0] != "export-1" {
			t.Fatalf("disposition %+v", record)
		}
	}
	assertCoreProjection(t, first, preview)
	second := NewStore()
	again := mustStage(t, second, raw)
	if again.ContentDigest != preview.ContentDigest || again.ContentDigest != digestRecords(first.job.records) {
		t.Fatalf("digests %s %s %s", preview.ContentDigest, again.ContentDigest, digestRecords(first.job.records))
	}
	rerun := mustStage(t, first, raw)
	if rerun.ContentDigest != preview.ContentDigest || jobCount(first) != 15 {
		t.Fatalf("rerun changed the store: %d %s", jobCount(first), rerun.ContentDigest)
	}
	for _, record := range rerun.Records {
		if record.Identity.Entity == "users" && record.Disposition == "held" {
			continue
		}
		if record.Disposition != "unchanged" || len(record.ExportIDs) != 1 {
			t.Fatalf("rerun disposition %+v", record)
		}
	}
	assertHidden(t, preview, documentBody, csvBody, schemaBody, "2026-12-17", "documents/", "data/contacts.csv", "Synthetic Client")
	if preview.IgnoredTabularViews != 1 || preview.ExcludedModuleMembers != 0 {
		t.Fatalf("coverage views %d modules %d", preview.IgnoredTabularViews, preview.ExcludedModuleMembers)
	}
}

func TestStageSecondArchiveDoesNotMerge(t *testing.T) {
	store := NewStore()
	first := mustStage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`))
	for _, line := range []string{
		`{"kind":"person","display_name":"Ada","id":"c1"}`,
		`{"id":"c1","display_name":"Grace","kind":"person"}`,
	} {
		preview, err := stage(t, store, contactArchive(t, "export-2", line))
		if !errors.Is(err, errJobScope) || len(preview.Records) != 0 || preview.ContentDigest != "" {
			t.Fatalf("err %v preview %+v", err, preview)
		}
		if strings.Contains(err.Error(), "Ada") || strings.Contains(err.Error(), "Grace") {
			t.Fatalf("error exposed source text: %v", err)
		}
	}
	if jobCount(store) != 1 || !strings.Contains(string(jobProjection(store, "contacts", "c1")), "Ada") || first.ContentDigest != digestRecords(store.job.records) {
		t.Fatal("job changed or exposed the other archive")
	}
}

func TestStageMissingDependency(t *testing.T) {
	raw := buildArchive(t, archiveOptions{streams: map[string]string{
		"invoices": jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-missing"},"number":"1001","issued_on":"2024-03-01","currency":"USD"}`),
	}})
	store := NewStore()
	preview := mustStage(t, store, raw)
	if jobCount(store) != 0 || !preview.ReviewBlocked || preview.DeclarationCheck != declarationPassed || preview.RecordShapeCheck != recordShapeFindings {
		t.Fatal("missing dependency was accepted")
	}
	record := findRecord(t, preview, "invoices", "invoice-1")
	if record.Disposition != "held" || !hasFinding(preview, "missing_dependency", "invoices", "invoice-1") {
		t.Fatalf("record %+v findings %#v", record, preview.Findings)
	}
	assertHidden(t, preview, "matter-missing")
	again := mustStage(t, store, raw)
	if jobCount(store) != 0 || len(again.Records) != 1 {
		t.Fatalf("rerun stored %d records %d", jobCount(store), len(again.Records))
	}
}

func TestStageMalformedAndUnsupported(t *testing.T) {
	cases := []struct {
		name, entity, line, code, absent string
	}{
		{"bad money", "invoice_lines", `{"id":"line-1","invoice":{"entity":"invoices","id":"invoice-1"},"description":"Fees","amount":{"minor_units":"01","currency":"USD"}}`, "malformed_record", "01"},
		{"bad date", "time_entries", `{"id":"time-1","user":{"entity":"users","id":"user-1"},"matter":{"entity":"matters","id":"matter-1"},"work_date":"2024-02-31","minutes":15,"description":"Review"}`, "malformed_record", ""},
		{"self reversal", "trust_ledger", `{"id":"entry-1","user":{"entity":"users","id":"user-1"},"account":{"entity":"trust_accounts","id":"trust-1"},"amount":{"minor_units":"-100","currency":"USD"},"kind":"reversal","effective_date":"2020-01-15","reversal_of":{"entity":"trust_ledger","id":"entry-1"}}`, "malformed_record", ""},
		{"paid to date", "invoices", `{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"USD","paid_to_date":"424242"}`, "unsupported_field", "424242"},
		{"sensitive field", "contacts", `{"id":"c1","display_name":"Ada","kind":"person","ssn":"999-00-1234"}`, "unsupported_field", "999-00-1234"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore()
			preview := mustStage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{tc.entity: jsonl(tc.line)}}))
			if jobCount(store) != 0 || !hasFinding(preview, tc.code, tc.entity, "") || preview.DeclarationCheck != declarationPassed {
				t.Fatalf("stored %d findings %#v", jobCount(store), preview.Findings)
			}
			if tc.absent != "" && strings.Contains(previewJSON(t, preview), tc.absent) {
				t.Fatalf("preview kept %s", tc.absent)
			}
			assertNoCommit(t, preview)
		})
	}
}

func TestStageUnsupportedEntity(t *testing.T) {
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{
		"widgets": jsonl(`{"id":"widget-1","name":"Synthetic"}`),
	}}))
	if len(preview.Records) != 0 || jobCount(store) != 0 || !preview.ReviewBlocked {
		t.Fatal("unsupported entity was staged")
	}
	if !hasFinding(preview, "unsupported_entity", "widgets", "") || preview.Coverage[0].Status != "unsupported" || preview.Coverage[0].Held != 1 {
		t.Fatalf("coverage %+v findings %#v", preview.Coverage, preview.Findings)
	}
}

func TestStagePartialPaymentRejectsTotal(t *testing.T) {
	raw := buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"payments": jsonl(
			`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":true,"amount":{"minor_units":"434343","currency":"USD"}}`,
			`{"id":"payment-2","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"status":"completed","partial":true,"amount":{"minor_units":"434343","currency":"USD"}}`,
		),
	}})
	store := NewStore()
	preview := mustStage(t, store, raw)
	if jobProjection(store, "payments", "payment-1") != nil || jobProjection(store, "payments", "payment-2") != nil {
		t.Fatal("disclosed partial total was stored")
	}
	if !hasFinding(preview, "partial_payment_discloses_total", "payments", "payment-1") ||
		!hasFinding(preview, "partial_payment_discloses_total", "payments", "payment-2") ||
		strings.Contains(previewJSON(t, preview), "434343") {
		t.Fatalf("findings %#v", preview.Findings)
	}
	if jobCount(store) != 2 {
		t.Fatalf("stored %d", jobCount(store))
	}
}

func TestStageReconciliationMatchWithoutPosting(t *testing.T) {
	raw := paymentArchive(t, "10000", "6000", "4000")
	store := NewStore()
	preview := mustStage(t, store, raw)
	if preview.ReviewBlocked {
		t.Fatalf("findings %#v", preview.Findings)
	}
	payment := findRecord(t, preview, "payments", "payment-1")
	if payment.Posting != "blocked" || payment.Reconciliation != "allocations_match" || payment.PostingReason != "domain_commit_not_in_this_slice" || !strings.Contains(string(jobProjection(store, "payments", "payment-1")), `"minor_units":"10000"`) {
		t.Fatalf("payment %+v", payment)
	}
	assertHidden(t, preview, `"minor_units":"10000"`)
	if preview.DomainWrites != 0 || preview.CommitAllowed || jobCount(store) != 6 {
		t.Fatalf("stored %d writes %d", jobCount(store), preview.DomainWrites)
	}
	rerun := mustStage(t, store, raw)
	if jobCount(store) != 6 || !allDisposition(rerun, "unchanged") {
		t.Fatal("rerun duplicated the payment")
	}
}

func TestStageReconciliationMismatch(t *testing.T) {
	store := NewStore()
	preview := mustStage(t, store, paymentArchive(t, "10000", "6000", "1000"))
	if !hasFinding(preview, "reconciliation_mismatch", "payments", "payment-1") {
		t.Fatalf("findings %#v", preview.Findings)
	}
	if jobProjection(store, "payments", "payment-1") != nil {
		t.Fatal("unreconciled payment was stored")
	}
	assertNoCommit(t, preview)
}

func TestStageCrossMatterPayment(t *testing.T) {
	const validAmount = `{"minor_units":"6000","currency":"USD"}`
	for _, tc := range []struct{ name, amount, invoiceExtra string }{
		{"valid amount", validAmount, ""},
		{"duplicate currency", `{"minor_units":"6000","currency":"EUR","currency":"USD"}`, ""},
		{"invalid amount", `{"minor_units":"invalid","currency":"USD"}`, ""},
		{"held invoice", validAmount, `,"Currency":"USD"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkStageCrossMatterPayment(t, tc.amount, tc.invoiceExtra)
		})
	}
}

func checkStageCrossMatterPayment(t *testing.T, amount, invoiceExtra string) {
	t.Helper()
	raw := buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":            jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":             jsonl(`{"id":"matter-1","title":"A","client":{"entity":"contacts","id":"c1"}}`, `{"id":"matter-2","title":"B","client":{"entity":"contacts","id":"c1"}}`),
		"invoices":            jsonl(`{"id":"invoice-2","matter":{"entity":"matters","id":"matter-2"},"number":"2000","issued_on":"2024-03-01","currency":"USD"` + invoiceExtra + `}`),
		"payments":            jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":true}`),
		"payment_allocations": jsonl(`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-2"},"amount":` + amount + `}`),
	}})
	store := NewStore()
	preview := mustStage(t, store, raw)
	if !hasFinding(preview, "unsupported_posting", "payments", "payment-1") {
		t.Fatalf("findings %#v", preview.Findings)
	}
	if jobProjection(store, "payments", "payment-1") != nil {
		t.Fatal("cross-matter payment was accepted")
	}
	again := mustStage(t, store, raw)
	if len(again.Records) != len(preview.Records) {
		t.Fatal("rerun duplicated the preview rows")
	}
}

func TestStageFileFailures(t *testing.T) {
	body := []byte(documentBody)
	sum := sha256.Sum256(body)
	good := hex.EncodeToString(sum[:])
	version := func(hash string, size int) string {
		return jsonl(fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"sha256":%q,"size":%d,"mime":"application/pdf"}`, hash, size))
	}
	file := jsonl(`{"id":"file-1","name":"retainer.pdf","matter":{"entity":"matters","id":"matter-1"}}`)
	base := map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"files":    file,
	}
	t.Run("missing member", func(t *testing.T) {
		streams := mapsClone(base)
		streams["file_versions"] = version(good, len(body))
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams}))
		if !hasFinding(preview, "missing_dependency", "file_versions", "ver-1") {
			t.Fatalf("findings %#v", preview.Findings)
		}
		assertHidden(t, preview, "documents/file-1/ver-1/original")
	})
	t.Run("missing member and parent file", func(t *testing.T) {
		streams := mapsClone(base)
		delete(streams, "files")
		streams["file_versions"] = version(good, len(body))
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams}))
		var missingBytes, missingReference bool
		for _, finding := range preview.Findings {
			if finding.Code == "missing_dependency" && finding.Entity == "file_versions" && finding.SourceID == "ver-1" {
				missingBytes = missingBytes || finding.MissingDocumentBytes
				missingReference = missingReference || !finding.MissingDocumentBytes
			}
		}
		if !missingBytes || !missingReference {
			t.Fatalf("expected missing bytes and missing parent file findings: %+v", preview.Findings)
		}
	})
	t.Run("checksum", func(t *testing.T) {
		streams := mapsClone(base)
		streams["file_versions"] = version(strings.Repeat("ab", 32), len(body))
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams, extra: map[string]string{"documents/file-1/ver-1/original": documentBody}}))
		if !hasFinding(preview, "checksum_mismatch", "file_versions", "ver-1") {
			t.Fatalf("findings %#v", preview.Findings)
		}
	})
	t.Run("size", func(t *testing.T) {
		streams := mapsClone(base)
		streams["file_versions"] = version(good, len(body)-1)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams, extra: map[string]string{"documents/file-1/ver-1/original": documentBody}}))
		if !hasFinding(preview, "size_mismatch", "file_versions", "ver-1") {
			t.Fatalf("findings %#v", preview.Findings)
		}
	})
}

func TestStageUsesVerifiedManifestCompletenessForDocumentExclusions(t *testing.T) {
	const manifest = `{"format":"togavsu-portable-data","format_version":1,"export_id":"export-1","application_version":"dev","created_at":"2026-12-16T15:30:00Z","completeness":"complete","Completeness":"partial","entities":[{"name":"contacts","count":1,"schema":"schemas/contacts.schema.json"}],"exclusions":[{"entity":"documents","reason":"not_requested"}]}`
	raw := buildArchive(t, archiveOptions{
		streams: map[string]string{"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`)},
		extra:   map[string]string{"manifest.json": manifest},
	})
	if _, err := stage(t, NewStore(), raw); err == nil || !strings.Contains(err.Error(), "exclusions require partial archive coverage") {
		t.Fatalf("case-variant completeness changed the verified manifest: %v", err)
	}
}

func TestRefreshKeepsSealedContactsWithLegacyRenditionExclusions(t *testing.T) {
	raw := buildArchive(t, archiveOptions{
		completeness: "partial",
		streams:      map[string]string{"contacts": jsonl(`{"id":"c1","kind":"person","full_name":"Sealed Contact"}`)},
		exclusions:   json.RawMessage(`[{"entity":"file_renditions","id":"r1","reason":"unavailable"},{"entity":"file_renditions","id":"r1","reason":"unavailable"}]`),
	})
	body := durableBody{Snapshot: raw, Preview: Preview{Records: []StagedRecord{
		{Identity: Identity{Entity: "contacts", SourceID: "c1"}, Disposition: "inserted"},
	}}}
	for _, snapshot := range [][]byte{raw, buildArchive(t, archiveOptions{
		completeness: "partial",
		streams:      map[string]string{"contacts": jsonl(`{"id":"c1","kind":"person","full_name":"Sealed Contact"}`)},
		exclusions:   json.RawMessage(`[{"entity":"file_renditions","id":"r1"}]`),
	})} {
		body.Snapshot = snapshot
		body.Preview.Findings = nil
		if err := refreshStagedFindings(context.Background(), &body); err != nil {
			t.Fatal(err)
		}
		if findRecord(t, body.Preview, "contacts", "c1").Disposition != "inserted" ||
			!hasFinding(body.Preview, "diagnostic_rendition_exclusion", "file_renditions", "") {
			t.Fatalf("unexpected refreshed preview: %+v", body.Preview)
		}
	}
}

func TestTrustLedgerAmountsFollowEntryKind(t *testing.T) {
	for _, entry := range []decoded{
		{entity: "trust_ledger", trustKind: "deposit", amount: "-100"},
		{entity: "trust_ledger", trustKind: "withdrawal", amount: "100"},
		{entity: "trust_ledger", trustKind: "refund", amount: "100"},
		{entity: "trust_ledger", trustKind: "adjustment", amount: "0"},
	} {
		if got := financialReason(context.Background(), &entry, nil, nil, paymentAllocations{}); got != "reconciliation_mismatch" {
			t.Fatalf("%s of %s: %q", entry.trustKind, entry.amount, got)
		}
	}
}

func TestStageCanonicalDocumentRecords(t *testing.T) {
	const path = "documents/file-1/ver-1/original"
	sum := sha256.Sum256([]byte(documentBody))
	files := jsonl(`{"id":"file-1","arrived_name":"scan.txt","matter":{"entity":"matters","id":"matter-1"},"folder":{"withheld":"outside_scope"},"current_version":{"entity":"file_versions","id":"ver-1"},"attorney_only":false,"shared_with_client":false,"library":false}`)
	version := jsonl(fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"sha256":"%x","size_bytes":%d,"media_type":"text/plain; charset=utf-8","number":1,"saved_at":"2026-01-01T00:00:00Z","quarantined":false,"member":%q}`, sum, len(documentBody), path))
	streams := map[string]string{
		"contacts":      jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":       jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"files":         files,
		"file_versions": version,
	}
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{streams: streams, extra: map[string]string{path: documentBody}}))
	if findRecord(t, preview, "files", "file-1").Disposition != "inserted" ||
		findRecord(t, preview, "file_versions", "ver-1").Disposition != "inserted" {
		t.Fatalf("canonical document records were held: %+v", preview.Findings)
	}
	if file := string(jobProjection(store, "files", "file-1")); !strings.Contains(file, `"outside_scope"`) || !strings.Contains(file, `"current_version"`) {
		t.Fatalf("document references were lost: %s", file)
	}
	var projected fileVersionBody
	if err := json.Unmarshal(jobProjection(store, "file_versions", "ver-1"), &projected); err != nil ||
		projected.Number == nil || *projected.Number != 1 || projected.SavedAt != "2026-01-01T00:00:00Z" ||
		projected.Quarantined == nil || *projected.Quarantined || projected.MIME != "text/plain; charset=utf-8" || projected.Size != uint64(len(documentBody)) {
		t.Fatalf("file version metadata was lost: %+v, error %v", projected, err)
	}
	t.Run("signoff names a version belonging to a different file", func(t *testing.T) {
		report := mapsClone(streams)
		report["files"] += jsonl(`{"id":"file-other","name":"other.txt","matter":{"entity":"matters","id":"matter-1"}}`)
		report["trust_accounts"] = jsonl(
			`{"id":"account-1","name":"IOLTA","currency":"USD"}`,
			`{"id":"account-2","name":"Other IOLTA","currency":"USD"}`,
		)
		report["trust_reconciliations"] = jsonl(
			`{"id":"recon-other","account":{"entity":"trust_accounts","id":"account-2"}}`,
			`{"id":"recon-1","account":{"entity":"trust_accounts","id":"account-1"}}`,
			`{"id":"recon-2","account":{"entity":"trust_accounts","id":"account-1"}}`,
		)
		report["trust_reconciliation_signoffs"] = jsonl(
			`{"id":"signoff-1","action":"signoff","account":{"entity":"trust_accounts","id":"account-1"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"report_file":{"entity":"files","id":"file-other"},"report_version":{"entity":"file_versions","id":"ver-1"}}`,
			`{"id":"signoff-2","action":"signoff","account":{"entity":"trust_accounts","id":"account-1"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"report_file":{"entity":"files","id":"file-1"},"report_version":{"entity":"file_versions","id":"ver-1"}}`,
			`{"id":"reopen-self","action":"reopen","account":{"entity":"trust_accounts","id":"account-1"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"signoff":{"entity":"trust_reconciliation_signoffs","id":"reopen-self"},"next_reconciliation":{"entity":"trust_reconciliations","id":"recon-1"}}`,
			`{"id":"reopen-other-reconciliation","action":"reopen","account":{"entity":"trust_accounts","id":"account-1"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-2"},"signoff":{"entity":"trust_reconciliation_signoffs","id":"signoff-2"},"next_reconciliation":{"entity":"trust_reconciliations","id":"recon-1"}}`,
			`{"id":"reopen-other-account","action":"reopen","account":{"entity":"trust_accounts","id":"account-2"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"signoff":{"entity":"trust_reconciliation_signoffs","id":"signoff-2"},"next_reconciliation":{"entity":"trust_reconciliations","id":"recon-2"}}`,
			`{"id":"reopen-withheld-account","action":"reopen","account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"signoff":{"entity":"trust_reconciliation_signoffs","id":"signoff-2"},"next_reconciliation":{"entity":"trust_reconciliations","id":"recon-other"}}`,
			`{"id":"reopen-valid","action":"reopen","account":{"entity":"trust_accounts","id":"account-1"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"signoff":{"entity":"trust_reconciliation_signoffs","id":"signoff-2"},"next_reconciliation":{"entity":"trust_reconciliations","id":"recon-2"}}`,
			`{"id":"reopen-with-report","action":"reopen","account":{"entity":"trust_accounts","id":"account-1"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"signoff":{"entity":"trust_reconciliation_signoffs","id":"signoff-2"},"next_reconciliation":{"entity":"trust_reconciliations","id":"recon-2"},"report_file":{"entity":"files","id":"file-1"},"report_version":{"entity":"file_versions","id":"ver-1"}}`,
			`{"id":"signoff-with-next","action":"signoff","account":{"entity":"trust_accounts","id":"account-1"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-2"},"report_file":{"entity":"files","id":"file-1"},"report_version":{"entity":"file_versions","id":"ver-1"},"next_reconciliation":{"entity":"trust_reconciliations","id":"recon-1"}}`,
			`{"id":"reopen-same-version","action":"reopen","account":{"entity":"trust_accounts","id":"account-1"},"reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"signoff":{"entity":"trust_reconciliation_signoffs","id":"signoff-2"},"next_reconciliation":{"entity":"trust_reconciliations","id":"recon-1"}}`,
			`{"id":"reopen-withheld-original","action":"reopen","account":{"entity":"trust_accounts","id":"account-1"},"reconciliation":{"entity":"trust_reconciliations","withheld":true,"reason":"outside_scope"},"signoff":{"entity":"trust_reconciliation_signoffs","id":"signoff-2"},"next_reconciliation":{"entity":"trust_reconciliations","id":"recon-1"}}`,
		)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: report, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "signoff-1") ||
			!hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "reopen-self") ||
			!hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "reopen-other-reconciliation") ||
			!hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "reopen-other-account") ||
			!hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "reopen-withheld-account") ||
			hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "reopen-valid") ||
			!hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "reopen-with-report") ||
			!hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "signoff-with-next") ||
			!hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "reopen-same-version") ||
			!hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "reopen-withheld-original") ||
			hasFinding(preview, "invalid_dependency", "trust_reconciliation_signoffs", "signoff-2") ||
			findRecord(t, preview, "files", "file-1").Disposition != "inserted" {
			t.Fatalf("report file and version mismatch was missed: %+v", preview.Findings)
		}
	})

	t.Run("unassigned file is held for placement", func(t *testing.T) {
		unassigned := mapsClone(streams)
		unassigned["files"] = strings.Replace(files, `"matter":{"entity":"matters","id":"matter-1"},`, "", 1)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: unassigned, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "unsupported_field", "files", "file-1") ||
			hasFinding(preview, "missing_dependency", "files", "file-1") ||
			hasFinding(preview, "missing_dependency", "file_versions", "ver-1") {
			t.Fatalf("unassigned file was not held independently of archive integrity: %+v", preview.Findings)
		}
	})

	for _, tc := range []struct{ name, from, to, code string }{
		{"missing version target", `"id":"ver-1"`, `"id":"ver-missing"`, "missing_dependency"},
		{"null current version", `{"entity":"file_versions","id":"ver-1"}`, `null`, "malformed_record"},
		{"omitted current version", `,"current_version":{"entity":"file_versions","id":"ver-1"}`, ``, "malformed_record"},
		{"duplicate reference key", `"id":"ver-1"`, `"id":"ver-missing","id":"ver-1"`, "malformed_record"},
		{"mixed reference styles", `"id":"ver-1"`, `"id":"ver-1","withheld":null`, "malformed_record"},
		{"missing folder target", `{"withheld":"outside_scope"}`, `{"entity":"folders","id":"folder-1"}`, "missing_dependency"},
		{"invalid withheld reason", `"withheld":"outside_scope"`, `"withheld":"outside scope"`, "malformed_record"},
		{"attorney-only file", `"attorney_only":false`, `"attorney_only":true`, "unsupported_field"},
		{"client-shared file", `"shared_with_client":false`, `"shared_with_client":true`, "unsupported_field"},
		{"library file", `"library":false`, `"library":true`, "unsupported_field"},
		{"null access flag", `"attorney_only":false`, `"attorney_only":null`, "malformed_record"},
		{"string access flag", `"library":false`, `"library":"false"`, "malformed_record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badStreams := mapsClone(streams)
			badStreams["files"] = strings.Replace(files, tc.from, tc.to, 1)
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams, extra: map[string]string{path: documentBody}}))
			if !hasFinding(preview, tc.code, "files", "file-1") {
				t.Fatalf("invalid file was not held: %+v", preview.Findings)
			}
		})
	}
	t.Run("canonical withholding without a current version", func(t *testing.T) {
		badStreams := mapsClone(streams)
		badStreams["files"] = jsonl(`{"id":"file-1","name":"retainer.pdf","matter":{"entity":"matters","id":"matter-1"},"contact":{"withheld":"outside_scope"}}`)
		delete(badStreams, "file_versions")
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams}))
		if !hasFinding(preview, "malformed_record", "files", "file-1") {
			t.Fatalf("canonical file without a current version was accepted: %+v", preview.Findings)
		}
	})
	t.Run("resolved folder and inferred member", func(t *testing.T) {
		withFolder := mapsClone(streams)
		withFolder["files"] = strings.Replace(files, `{"withheld":"outside_scope"}`, `{"entity":"folders","id":"folder-1"}`, 1)
		withFolder["folders"] = jsonl(`{"id":"folder-1"}`)
		withFolder["file_versions"] = strings.Replace(version, fmt.Sprintf(`,"member":%q`, path), "", 1)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: withFolder, extra: map[string]string{path: documentBody}}))
		if findRecord(t, preview, "files", "file-1").Disposition != "inserted" ||
			findRecord(t, preview, "file_versions", "ver-1").Disposition != "inserted" {
			t.Fatalf("canonical file with existing folder and inferred member was held: %+v", preview.Findings)
		}
	})
	for _, tc := range []struct{ name, from, to, code string }{
		{"quarantine key casing", `"quarantined":false`, `"quarantined":true,"Quarantined":false`, "unsupported_field"},
		{"null member", fmt.Sprintf(`"member":%q`, path), `"member":null`, "malformed_record"},
		{"empty member", fmt.Sprintf(`"member":%q`, path), `"member":""`, "malformed_record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badStreams := mapsClone(streams)
			badStreams["file_versions"] = strings.Replace(version, tc.from, tc.to, 1)
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams, extra: map[string]string{path: documentBody}}))
			if !hasFinding(preview, tc.code, "file_versions", "ver-1") {
				t.Fatalf("invalid version was not held: %+v", preview.Findings)
			}
		})
	}
	t.Run("legacy version of canonical file", func(t *testing.T) {
		badStreams := mapsClone(streams)
		badStreams["file_versions"] = jsonl(fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"sha256":"%x","size":%d,"mime":"application/pdf"}`, sum, len(documentBody)))
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "malformed_record", "files", "file-1") || !hasFinding(preview, "malformed_record", "file_versions", "ver-1") {
			t.Fatalf("mixed file and version shapes were not held: %+v", preview.Findings)
		}
	})
	t.Run("Doc Tender exception on another file", func(t *testing.T) {
		withException := mapsClone(streams)
		withException["files"] += jsonl(`{"id":"other-file","name":"other.txt","matter":{"entity":"matters","id":"matter-1"}}`)
		withException["doc_tender_exceptions"] = jsonl(`{"id":"exception","file":{"entity":"files","id":"other-file"},"file_version":{"entity":"file_versions","id":"ver-1"}}`)
		withException["doc_tender_results"] = jsonl(`{"id":"result","file":{"entity":"files","id":"other-file"},"file_version":{"entity":"file_versions","id":"ver-1"}}`)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: withException, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "invalid_dependency", "doc_tender_exceptions", "exception") ||
			!hasFinding(preview, "invalid_dependency", "doc_tender_results", "result") {
			t.Fatalf("exception linked to another file's version: %+v", preview.Findings)
		}
	})
	t.Run("folder on another matter", func(t *testing.T) {
		withFolder := mapsClone(streams)
		withFolder["files"] = strings.Replace(files, `{"withheld":"outside_scope"}`, `{"entity":"folders","id":"folder-1"}`, 1)
		withFolder["matters"] += jsonl(`{"id":"other-matter","title":"Other matter","client":{"entity":"contacts","id":"c1"}}`)
		withFolder["folders"] = jsonl(`{"id":"folder-1","matter":{"entity":"matters","id":"other-matter"}}`)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: withFolder, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "invalid_dependency", "files", "file-1") {
			t.Fatalf("cross-matter folder was accepted: %+v", preview.Findings)
		}
	})
	t.Run("unsupported folder metadata", func(t *testing.T) {
		badStreams := mapsClone(streams)
		badStreams["files"] = strings.Replace(files, `{"withheld":"outside_scope"}`, `{"entity":"folders","id":"folder-1"}`, 1)
		badStreams["folders"] = jsonl(`{"id":"folder-1","matter":{"entity":"matters","id":"matter-missing"},"ID":"unrecognized-source-text"}`)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "unsupported_field", "folders", "folder-1") ||
			!hasFinding(preview, "missing_dependency", "folders", "folder-1") ||
			!hasFinding(preview, "invalid_dependency", "files", "file-1") {
			t.Fatalf("unsupported folder and contradictory file were not held: %+v", preview.Findings)
		}
		assertHidden(t, preview, "unrecognized-source-text")
	})
	t.Run("missing rendition bytes require an exclusion", func(t *testing.T) {
		const renditionPath = "documents/file-1/ver-1/renditions/rend-1"
		renditionStreams := mapsClone(streams)
		renditionStreams["file_renditions"] = jsonl(fmt.Sprintf(`{"id":"rend-1","file_version":{"entity":"file_versions","id":"ver-1"},"size_bytes":%d,"sha256":%q}`, len(documentBody), fmt.Sprintf("%x", sum)))
		options := archiveOptions{streams: renditionStreams, extra: map[string]string{path: documentBody}, completeness: "partial"}
		preview := mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "missing_dependency", "file_renditions", "rend-1") {
			t.Fatalf("missing rendition bytes were ignored: %+v", preview.Findings)
		}
		options.exclusions = json.RawMessage(`[{"entity":"file_renditions","id":"rend-1","reason":"unavailable"}]`)
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if hasFinding(preview, "missing_dependency", "file_renditions", "rend-1") {
			t.Fatalf("excluded rendition bytes were treated as missing: %+v", preview.Findings)
		}
		options.exclusions = json.RawMessage(`[{"entity":"file_versions","id":"ver-1","reason":"unavailable"}]`)
		options.extra = nil
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if hasFinding(preview, "missing_dependency", "file_renditions", "rend-1") {
			t.Fatalf("rendition did not inherit the version exclusion: %+v", preview.Findings)
		}
		options.extra = map[string]string{renditionPath: documentBody}
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "unexpected_document_bytes", "file_renditions", "rend-1") ||
			hasFinding(preview, "missing_dependency", "file_renditions", "rend-1") {
			t.Fatalf("excluded rendition bytes were misclassified: %+v", preview.Findings)
		}
		options.exclusions = nil
		options.extra = map[string]string{path: documentBody, renditionPath: documentBody + "x"}
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "checksum_mismatch", "file_renditions", "rend-1") {
			t.Fatalf("inconsistent rendition bytes were accepted: %+v", preview.Findings)
		}
		renditionStreams["file_renditions"] = jsonl(fmt.Sprintf(`{"id":"rend-1","file_version":{"entity":"file_versions","id":"ver-1"},"made_by":{"entity":"users","id":"missing-user"},"size_bytes":%d,"sha256":"%x"}`, len(documentBody), sum))
		options.extra = map[string]string{path: documentBody, renditionPath: documentBody}
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "missing_dependency", "file_renditions", "rend-1") {
			t.Fatalf("missing rendition creator was ignored: %+v", preview.Findings)
		}
		renditionStreams["file_renditions"] = jsonl(fmt.Sprintf(`{"id":"rend-1","file_version":{"entity":"file_versions","withheld":true,"reason":"outside_scope"},"member":%q,"size_bytes":%d,"sha256":"%x"}`, renditionPath, len(documentBody), sum))
		options.extra = map[string]string{path: documentBody}
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "missing_dependency", "file_renditions", "rend-1") {
			t.Fatalf("withheld version was mistaken for a rendition exclusion: %+v", preview.Findings)
		}
	})
	t.Run("duplicate rendition slot", func(t *testing.T) {
		renditionStreams := mapsClone(streams)
		rendition := func(id string) string {
			return fmt.Sprintf(`{"id":%q,"file_version":{"entity":"file_versions","id":"ver-1"},"kind":"preview","number":1,"size_bytes":%d,"sha256":"%x"}`, id, len(documentBody), sum)
		}
		renditionStreams["file_renditions"] = jsonl(rendition("first"), rendition("second"))
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
			streams: renditionStreams,
			extra: map[string]string{
				path: documentBody,
				"documents/file-1/ver-1/renditions/first":  documentBody,
				"documents/file-1/ver-1/renditions/second": documentBody,
			},
		}))
		if !hasFinding(preview, "invalid_dependency", "file_renditions", "first") ||
			!hasFinding(preview, "invalid_dependency", "file_renditions", "second") {
			t.Fatalf("duplicate renditions were accepted: %+v", preview.Findings)
		}
	})
	t.Run("resolved held links use one finding per stream", func(t *testing.T) {
		linkStreams := mapsClone(streams)
		linkStreams["files"] += jsonl(`{"id":"file-2","name":"second.txt","matter":{"entity":"matters","id":"matter-1"}}`,
			`{"id":"file-3","name":"third.txt","matter":{"entity":"matters","id":"matter-1"}}`)
		linkStreams["file_links"] = jsonl(
			`{"id":"link-1","from_file":{"entity":"files","id":"file-2"},"to_file":{"entity":"files","id":"file-1"},"kind":"photo_of"}`,
			`{"id":"link-2","from_file":{"entity":"files","id":"file-3"},"to_file":{"entity":"files","id":"file-1"},"kind":"photo_of"}`,
		)
		store := NewStore()
		store.maxFindings = 1
		preview := mustStage(t, store, buildArchive(t, archiveOptions{streams: linkStreams, extra: map[string]string{path: documentBody}}))
		if len(preview.Findings) != 1 || !hasFinding(preview, "unsupported_entity", "file_links", "") {
			t.Fatalf("expected one entity finding for the resolved links: %+v", preview.Findings)
		}
	})
	t.Run("missing original on unsupported version", func(t *testing.T) {
		badStreams := mapsClone(streams)
		badStreams["file_versions"] = strings.Replace(version, `"quarantined":false`, `"quarantined":false,"unsupported":true`, 1)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams}))
		if !hasFinding(preview, "unsupported_field", "file_versions", "ver-1") ||
			!hasFinding(preview, "missing_dependency", "file_versions", "ver-1") {
			t.Fatalf("shape failure hid the missing original: %+v", preview.Findings)
		}
	})
	t.Run("missing ownership references", func(t *testing.T) {
		badStreams := mapsClone(streams)
		badStreams["files"] = strings.Replace(files, `"id":"matter-1"`, `"id":"matter-missing"`, 1)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "missing_dependency", "files", "file-1") {
			t.Fatalf("dangling matter reference did not report a missing dependency: %+v", preview.Findings)
		}
	})
	t.Run("unattached library file", func(t *testing.T) {
		libraryStreams := mapsClone(streams)
		libraryStreams["files"] = jsonl(`{"id":"file-1","library":true,"current_version":{"entity":"file_versions","id":"ver-1"}}`)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: libraryStreams, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "unsupported_field", "files", "file-1") || hasFinding(preview, "missing_dependency", "files", "file-1") {
			t.Fatalf("library file was treated as a broken relationship: %+v", preview.Findings)
		}
	})
	t.Run("canonical version requires current version on legacy file", func(t *testing.T) {
		legacyStreams := mapsClone(streams)
		legacyStreams["files"] = jsonl(`{"id":"file-1","name":"scan.txt","matter":{"entity":"matters","id":"matter-1"}}`)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: legacyStreams, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "missing_dependency", "files", "file-1") {
			t.Fatalf("missing required current version was not reported: %+v", preview.Findings)
		}
	})
	t.Run("file saver metadata with included bytes", func(t *testing.T) {
		for _, saver := range []string{`{"entity":"users","id":"u1"}`, `{"withheld":"outside_scope"}`} {
			withSaver := mapsClone(streams)
			withSaver["users"] = jsonl(`{"id":"u1"}`)
			withSaver["file_versions"] = strings.Replace(version, `"saved_at":`, `"saved_by":`+saver+`,"saved_at":`, 1)
			store := NewStore()
			preview := mustStage(t, store, buildArchive(t, archiveOptions{
				streams: withSaver, extra: map[string]string{path: documentBody},
			}))
			var projection fileVersionBody
			if err := json.Unmarshal(jobProjection(store, "file_versions", "ver-1"), &projection); err != nil || projection.SavedBy == nil {
				t.Fatalf("saver reference was lost for %s: %+v, %v", saver, projection, err)
			}
			if projection.SavedBy.ID != "u1" && (!projection.SavedBy.Withheld || projection.SavedBy.Reason != "outside_scope") {
				t.Fatalf("saver or withholding reason was lost: %+v", projection.SavedBy)
			}
			if hasFinding(preview, "missing_dependency", "file_versions", "ver-1") ||
				findRecord(t, preview, "file_versions", "ver-1").Disposition != "inserted" {
				t.Fatalf("valid saver made the original unavailable: %+v", preview.Findings)
			}
		}
	})
	t.Run("full folder requires a matter", func(t *testing.T) {
		withFolders := mapsClone(streams)
		withFolders["folders"] = jsonl(
			`{"id":"null-matter","name":"Folder","matter":null}`,
			`{"id":"omitted-matter","name":"Folder"}`,
			`{"id":"withheld-matter","name":"Folder","matter":{"withheld":"outside_scope"}}`,
			`{"id":"id-only"}`,
		)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
			streams: withFolders, extra: map[string]string{path: documentBody},
		}))
		if !hasFinding(preview, "missing_dependency", "folders", "null-matter") ||
			!hasFinding(preview, "missing_dependency", "folders", "omitted-matter") ||
			hasFinding(preview, "missing_dependency", "folders", "withheld-matter") ||
			hasFinding(preview, "missing_dependency", "folders", "id-only") {
			t.Fatalf("unexpected folder findings: %+v", preview.Findings)
		}
	})
	t.Run("missing trash actor", func(t *testing.T) {
		for _, actor := range []string{"", `"trashed_by":null,`, `"trashed_by":{"entity":"users","id":"missing"},`} {
			trashed := mapsClone(streams)
			trashed["files"] = strings.Replace(files, `"attorney_only":`, `"trashed_at":"2026-01-01T00:00:00Z",`+actor+`"attorney_only":`, 1)
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
				streams: trashed, extra: map[string]string{path: documentBody},
			}))
			if !hasFinding(preview, "missing_dependency", "files", "file-1") {
				t.Fatalf("missing trash actor was accepted for %q: %+v", actor, preview.Findings)
			}
		}
	})
	t.Run("missing purge actor", func(t *testing.T) {
		purged := mapsClone(streams)
		purged["users"] = jsonl(`{"id":"u1"}`)
		purged["files"] = strings.Replace(files, `"attorney_only":`,
			`"trashed_at":"2026-01-01T00:00:00Z","trashed_by":{"entity":"users","id":"u1"},"purged_at":"2026-01-02T00:00:00Z","purged_by":{"entity":"users","id":"missing"},"attorney_only":`, 1)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
			streams: purged, extra: map[string]string{path: documentBody},
		}))
		if !hasFinding(preview, "missing_dependency", "files", "file-1") {
			t.Fatalf("missing purge actor was accepted: %+v", preview.Findings)
		}
	})
	t.Run("excluded version with missing saver", func(t *testing.T) {
		withSaver := mapsClone(streams)
		withSaver["file_versions"] = strings.Replace(version, `"saved_at":`, `"saved_by":{"entity":"users","id":"missing-user"},"saved_at":`, 1)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
			streams: withSaver, completeness: "partial",
			exclusions: json.RawMessage(`[{"entity":"file_versions","id":"ver-1","reason":"unavailable"}]`),
		}))
		if !hasFinding(preview, "missing_dependency", "file_versions", "ver-1") {
			t.Fatalf("missing saver of excluded version was ignored: %+v", preview.Findings)
		}
	})
	t.Run("excluded version with bytes", func(t *testing.T) {
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
			streams: streams, extra: map[string]string{path: documentBody}, completeness: "partial",
			exclusions: json.RawMessage(`[{"entity":"file_versions","id":"ver-1","reason":"quarantine"}]`),
		}))
		if !hasFinding(preview, "unexpected_document_bytes", "file_versions", "ver-1") {
			t.Fatalf("excluded version bytes were accepted: %+v", preview.Findings)
		}
	})
	for _, entity := range []string{"file_versions", "file_renditions"} {
		t.Run("exclusion names a missing "+entity+" record", func(t *testing.T) {
			raw := buildArchive(t, archiveOptions{
				streams: streams, extra: map[string]string{path: documentBody}, completeness: "partial",
				exclusions: json.RawMessage(fmt.Sprintf(`[{"entity":%q,"id":"missing","reason":"quarantine"}]`, entity)),
			})
			preview := mustStage(t, NewStore(), raw)
			if !hasFinding(preview, "missing_dependency", entity, "missing") {
				t.Fatalf("dangling exclusion was not reported: %+v", preview.Findings)
			}
		})
	}
	for _, tc := range []struct{ name, completeness, exclusions, message string }{
		{"null exclusion list", "partial", `null`, "invalid manifest exclusions"},
		{"exclusion without scope", "partial", `[{"id":"ver-1","reason":"quarantine"}]`, "requires an entity or source"},
		{"no exclusion reason", "partial", `[{"entity":"file_versions","id":"ver-1"}]`, "invalid document exclusion reason"},
		{"complete with exclusion", "complete", `[{"entity":"file_versions","id":"ver-1","reason":"quarantine"}]`, "require partial"},
		{"complete with unavailable documents", "complete", `[{"source":"documents","reason":"unavailable"}]`, "require partial"},
		{"duplicate version exclusions", "partial", `[{"entity":"file_versions","id":"ver-1","reason":"quarantine"},{"entity":"file_versions","id":"ver-1","reason":"quarantine"}]`, "duplicate file version exclusion"},
		{"scope exclusion with ID", "partial", `[{"entity":"documents","id":"ver-1","reason":"not_requested"}]`, "scope exclusion cannot name a record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildArchive(t, archiveOptions{streams: streams, completeness: tc.completeness, exclusions: json.RawMessage(tc.exclusions)})
			if _, err := stage(t, NewStore(), raw); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("invalid document exclusion was accepted: %v", err)
			}
		})
	}
	t.Run("complete within the requested scope", func(t *testing.T) {
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
			streams: map[string]string{"contacts": streams["contacts"]}, completeness: "complete",
			exclusions: json.RawMessage(`[{"source":"documents","reason":"not_requested"}]`),
		}))
		if findRecord(t, preview, "contacts", "c1").Disposition != "inserted" {
			t.Fatal("planned document omission held an unrelated contact")
		}
	})
	t.Run("unrelated namespaced exclusion", func(t *testing.T) {
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
			streams: streams, extra: map[string]string{path: documentBody}, completeness: "partial",
			exclusions: json.RawMessage(`[{"entity":"discovery.requests","reason":"unavailable"}]`),
		}))
		if findRecord(t, preview, "files", "file-1").Disposition != "inserted" {
			t.Fatal("namespaced exclusion held an unrelated document")
		}
	})
	t.Run("newer quarantine mark excludes rendition bytes", func(t *testing.T) {
		marked := mapsClone(streams)
		marked["file_quarantine_marks"] = jsonl(
			`{"id":"later","file_version":{"entity":"file_versions","id":"ver-1"},"created_at":"2026-01-03T00:00:00Z","quarantined":true}`,
			`{"id":"earlier","file_version":{"entity":"file_versions","id":"ver-1"},"created_at":"2026-01-02T00:00:00Z","quarantined":false}`,
		)
		marked["file_renditions"] = jsonl(fmt.Sprintf(`{"id":"rend-1","file_version":{"entity":"file_versions","id":"ver-1"},"size_bytes":%d,"sha256":"%x"}`, len(documentBody), sum))
		rendition := "documents/file-1/ver-1/renditions/rend-1"
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: marked, extra: map[string]string{path: documentBody, rendition: documentBody}}))
		if !hasFinding(preview, "unreferenced_document", "", "") ||
			!hasFinding(preview, "unexpected_document_bytes", "file_versions", "ver-1") ||
			!hasFinding(preview, "unexpected_document_bytes", "file_renditions", "rend-1") {
			t.Fatalf("quarantined document bytes were accepted: %+v", preview.Findings)
		}
	})
	t.Run("invalid quarantine marks cannot release an original", func(t *testing.T) {
		for _, mark := range []string{
			`{"id":"undated","file_version":{"entity":"file_versions","id":"ver-1"},"quarantined":false}`,
			`{"id":"before-save","file_version":{"entity":"file_versions","id":"ver-1"},"created_at":"2025-12-31T00:00:00Z","quarantined":false}`,
			`{"id":" padded ","file_version":{"entity":"file_versions","id":"ver-1"},"created_at":"2026-01-03T00:00:00Z","quarantined":false}`,
			`{"id":"malformed","file_version":{"entity":"file_versions","id":"ver-1"},"created_at":"2026-01-03T00:00:00Z","quarantined":"false"}`,
		} {
			marked := mapsClone(streams)
			marked["file_versions"] = strings.Replace(version, `"quarantined":false`, `"quarantined":true`, 1)
			marked["file_quarantine_marks"] = jsonl(mark)
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: marked, extra: map[string]string{path: documentBody}}))
			if !hasFinding(preview, "unexpected_document_bytes", "file_versions", "ver-1") {
				t.Fatalf("invalid quarantine mark released the original: %+v", preview.Findings)
			}
		}
	})
	t.Run("unsupported version cannot mask an invalid original path", func(t *testing.T) {
		invalid := mapsClone(streams)
		invalid["file_versions"] = jsonl(fmt.Sprintf(`{"id":"ver/1","file":{"entity":"files","id":"file-1"},"sha256":"%x","size_bytes":%d,"media_type":"text/plain","number":1,"saved_at":"2026-01-01T00:00:00Z","quarantined":false,"unsupported":true}`, sum, len(documentBody)))
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: invalid}))
		if !hasFinding(preview, "missing_dependency", "file_versions", "ver/1") {
			t.Fatalf("unsupported version masked the invalid original path: %+v", preview.Findings)
		}
	})
	t.Run("released original still requires bytes", func(t *testing.T) {
		marked := mapsClone(streams)
		marked["file_versions"] = strings.Replace(version, `"quarantined":false`, `"quarantined":true`, 1)
		marked["file_quarantine_marks"] = jsonl(`{"id":"release","file_version":{"entity":"file_versions","id":"ver-1"},"created_at":"2026-01-03T00:00:00Z","quarantined":false}`)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: marked, completeness: "partial"}))
		if !hasFinding(preview, "missing_dependency", "file_versions", "ver-1") {
			t.Fatalf("released version was accepted without original bytes: %+v", preview.Findings)
		}
		store := NewStore()
		preview = mustStage(t, store, buildArchive(t, archiveOptions{streams: marked, extra: map[string]string{path: documentBody}}))
		var projected fileVersionBody
		err := json.Unmarshal(jobProjection(store, "file_versions", "ver-1"), &projected)
		if err != nil || projected.Quarantined == nil || *projected.Quarantined {
			t.Fatalf("released version retained the quarantine flag: %+v, %v, findings %+v", projected, err, preview.Findings)
		}
	})
	t.Run("malformed canonical version requires current version", func(t *testing.T) {
		badStreams := mapsClone(streams)
		badStreams["files"] = jsonl(`{"id":"file-1","name":"retainer.pdf","matter":{"entity":"matters","id":"matter-1"}}`)
		badStreams["file_versions"] = strings.Replace(version, `"saved_at":"2026-01-01T00:00:00Z"`, `"saved_at":"unknown"`, 1)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "malformed_record", "files", "file-1") || !hasFinding(preview, "malformed_record", "file_versions", "ver-1") {
			t.Fatalf("file with malformed canonical history was accepted: %+v", preview.Findings)
		}
	})
	for _, tc := range []struct{ name, exclusions string }{
		{"excluded version without bytes", `[{"entity":"file_versions","id":"ver-1","reason":"quarantine"}]`},
		{"documents excluded by scope", `[{"entity":"documents","reason":"not_requested"}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
				streams: streams, completeness: "partial", exclusions: json.RawMessage(tc.exclusions),
			}))
			if !hasFinding(preview, "withheld_required_reference", "file_versions", "ver-1") || hasFinding(preview, "missing_dependency", "file_versions", "ver-1") {
				t.Fatalf("withheld version was not distinguished from missing data: %+v", preview.Findings)
			}
			if !hasFinding(preview, "withheld_required_reference", "files", "file-1") || hasFinding(preview, "missing_dependency", "files", "file-1") {
				t.Fatalf("file did not inherit explicit withholding: %+v", preview.Findings)
			}
		})
	}
	t.Run("withheld file reference still requires an original or exclusion", func(t *testing.T) {
		heldStreams := mapsClone(streams)
		heldVersion := strings.Replace(version, `"file":{"entity":"files","id":"file-1"}`, `"file":{"withheld":"outside_scope"}`, 1)
		heldStreams["file_versions"] = strings.Replace(heldVersion, `,"member":"documents/file-1/ver-1/original"`, "", 1)
		options := archiveOptions{streams: heldStreams, completeness: "partial"}
		preview := mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "missing_dependency", "file_versions", "ver-1") {
			t.Fatalf("withheld file reference masked missing original bytes: %+v", preview.Findings)
		}
		heldStreams["file_versions"] = strings.Replace(heldStreams["file_versions"], `"quarantined":false`, `"quarantined":false,"unsupported":true`, 1)
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "missing_dependency", "file_versions", "ver-1") {
			t.Fatalf("unsupported field masked missing original bytes: %+v", preview.Findings)
		}
		heldStreams["file_versions"] = strings.Replace(heldStreams["file_versions"], `,"unsupported":true`, "", 1)
		options.exclusions = json.RawMessage(`[{"entity":"file_versions","id":"ver-1","reason":"unavailable"}]`)
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "withheld_required_reference", "file_versions", "ver-1") ||
			hasFinding(preview, "missing_dependency", "file_versions", "ver-1") {
			t.Fatalf("explicit original exclusion was not honored: %+v", preview.Findings)
		}
		heldStreams["file_renditions"] = jsonl(fmt.Sprintf(`{"id":"rend-1","file_version":{"entity":"file_versions","id":"ver-1"},"size_bytes":%d,"sha256":"%x"}`, len(documentBody), sum))
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if hasFinding(preview, "missing_dependency", "file_renditions", "rend-1") {
			t.Fatalf("rendition did not inherit the excluded version: %+v", preview.Findings)
		}
		heldStreams["file_versions"] = strings.Replace(heldStreams["file_versions"], `"quarantined":false`, `"quarantined":false,"unsupported":true`, 1)
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "unsupported_field", "file_versions", "ver-1") ||
			hasFinding(preview, "missing_dependency", "file_renditions", "rend-1") {
			t.Fatalf("unsupported metadata masked explicit parent withholding: %+v", preview.Findings)
		}
		options.extra = map[string]string{"documents/file-1/ver-1/renditions/rend-1": documentBody}
		preview = mustStage(t, NewStore(), buildArchive(t, options))
		if !hasFinding(preview, "unreferenced_document", "", "") {
			t.Fatalf("rendition claimed bytes without a verified file reference: %+v", preview.Findings)
		}
	})
	for _, tc := range []struct {
		name, finding string
		members       map[string]string
	}{
		{"quarantined version without bytes", "withheld_required_reference", nil},
		{"quarantined version with bytes", "unexpected_document_bytes", map[string]string{path: documentBody}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quarantined := mapsClone(streams)
			quarantined["file_versions"] = strings.Replace(version, `"quarantined":false`, `"quarantined":true`, 1)
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: quarantined, extra: tc.members, completeness: "partial"}))
			if !hasFinding(preview, tc.finding, "file_versions", "ver-1") {
				t.Fatalf("quarantined version was not held: %+v", preview.Findings)
			}
		})
	}
	t.Run("current version belongs to another file", func(t *testing.T) {
		badStreams := mapsClone(streams)
		badStreams["files"] += strings.Replace(files, "file-1", "file-2", 1)
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "invalid_dependency", "files", "file-2") || findRecord(t, preview, "files", "file-1").Disposition != "inserted" {
			t.Fatalf("current version ownership was not enforced: %+v", preview.Findings)
		}
	})
	t.Run("legacy record with canonical null field", func(t *testing.T) {
		badStreams := mapsClone(streams)
		badStreams["files"] = jsonl(`{"id":"file-1","name":"retainer.pdf","matter":{"entity":"matters","id":"matter-1"}}`)
		badStreams["file_versions"] = jsonl(fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"sha256":"%x","size":%d,"mime":"application/pdf","quarantined":null}`, sum, len(documentBody)))
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams, extra: map[string]string{path: documentBody}}))
		if !hasFinding(preview, "malformed_record", "file_versions", "ver-1") {
			t.Fatalf("legacy record with canonical metadata was accepted: %+v", preview.Findings)
		}
	})
	for _, tc := range []struct{ name, timestamp string }{
		{"duplicate version number", "2026-01-01T00:00:00Z"},
		{"duplicate number on malformed version", "invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badStreams := mapsClone(streams)
			duplicate := strings.ReplaceAll(version, "ver-1", "ver-2")
			badStreams["file_versions"] += strings.Replace(duplicate, "2026-01-01T00:00:00Z", tc.timestamp, 1)
			members := map[string]string{path: documentBody, "documents/file-1/ver-2/original": documentBody}
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: badStreams, extra: members}))
			if !hasFinding(preview, "malformed_record", "file_versions", "ver-1") || !hasFinding(preview, "malformed_record", "file_versions", "ver-2") ||
				!hasFinding(preview, "malformed_record", "files", "file-1") {
				t.Fatalf("duplicate versions and their parent file were not held: %+v", preview.Findings)
			}
		})
	}
}

func TestStagingChecksReferencesOnUnpostedDocumentRecords(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"users":    jsonl(`{"id":"user-1"}`),
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"notes":    jsonl(`{"id":"note-1","author":{"entity":"users","id":"user-1"},"contact":{"entity":"contacts","id":"c1"},"body":"Synthetic note"}`),
		"note_tags": jsonl(
			`{"id":"tag-missing-note","note":{"entity":"notes","id":"missing"},"tag":"synthetic"}`,
			`{"id":"tag-resolved-note","note":{"entity":"notes","id":"note-1"},"tag":"synthetic"}`,
		),
		"file_links":      jsonl(`{"id":"link-1","from_file":{"entity":"files","id":"missing-a"},"to_file":{"entity":"files","id":"missing-b"},"kind":"email_attachment"}`),
		"file_renditions": jsonl(`{"id":"rend-1","file_version":{"entity":"file_versions","id":"missing-version"}}`),
	}}))
	if !hasFinding(preview, "missing_dependency", "file_links", "link-1") ||
		!hasFinding(preview, "missing_dependency", "file_renditions", "rend-1") {
		t.Fatalf("missing document dependencies were ignored: %+v", preview.Findings)
	}
	if !hasFinding(preview, "missing_dependency", "note_tags", "tag-missing-note") ||
		hasFinding(preview, "missing_dependency", "note_tags", "tag-resolved-note") {
		t.Fatalf("note tag dependencies were not checked: %+v", preview.Findings)
	}
	if !hasFinding(preview, "unsupported_field", "notes", "note-1") ||
		hasFinding(preview, "missing_dependency", "notes", "note-1") {
		t.Fatalf("contact-only note reported as a broken reference: %+v", preview.Findings)
	}
}

func TestStageModuleMembersAreExcluded(t *testing.T) {
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{
		streams: map[string]string{"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`)},
		extra:   map[string]string{"modules/sample/data/rows.jsonl": moduleBody},
	}))
	if !hasFinding(preview, "module_data_excluded", "", "") || preview.ExcludedModuleMembers != 1 {
		t.Fatalf("findings %#v count %d", preview.Findings, preview.ExcludedModuleMembers)
	}
	assertHidden(t, preview, moduleBody, "modules/sample/data/rows.jsonl")
	if jobCount(store) != 1 {
		t.Fatal("module payload was staged")
	}
}

func TestStageUnreferencedDocument(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{
		streams: map[string]string{"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`)},
		extra:   map[string]string{"documents/file-1/ver-1/original": documentBody},
	}))
	if !hasFinding(preview, "unreferenced_document", "", "") || strings.Contains(previewJSON(t, preview), documentBody) {
		t.Fatalf("findings %#v", preview.Findings)
	}
}

func TestStageUnverifiedClaimDoesNotBind(t *testing.T) {
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{
		omitProvenance: true,
		streams:        map[string]string{"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`)},
	}))
	if jobCount(store) != 1 || preview.SourceBinding != sourceBindingUnverified || preview.ClaimedSourceSystem != "" || preview.ReviewBlocked {
		t.Fatalf("stored %d preview %+v", jobCount(store), preview)
	}
	other, err := stage(t, store, buildArchive(t, archiveOptions{
		system: "other-system", dataset: "dataset-1",
		streams: map[string]string{"contacts": jsonl(`{"id":"c2","display_name":"Grace","kind":"person"}`)},
	}))
	if !errors.Is(err, errJobScope) || len(other.Records) != 0 || jobProjection(store, "contacts", "c2") != nil {
		t.Fatalf("err %v stored %d", err, jobCount(store))
	}
	if !strings.Contains(string(jobProjection(store, "contacts", "c1")), "Ada") {
		t.Fatal("first job was replaced")
	}
}

func TestStageWithheldReference(t *testing.T) {
	t.Run("required", func(t *testing.T) {
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
			"matters": jsonl(`{"id":"matter-1","title":"Hidden","client":{"entity":"contacts","withheld":true,"reason":"outside_scope"}}`),
		}}))
		if !hasFinding(preview, "withheld_required_reference", "matters", "matter-1") {
			t.Fatalf("findings %#v", preview.Findings)
		}
		if findRecord(t, preview, "matters", "matter-1").Disposition != "held" {
			t.Fatal("withheld matter was accepted")
		}
	})
	t.Run("hidden id", func(t *testing.T) {
		preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
			"matters": jsonl(`{"id":"matter-1","title":"Hidden","client":{"entity":"contacts","withheld":true,"reason":"outside_scope","id":"contact-secret"}}`),
		}}))
		if strings.Contains(previewJSON(t, preview), "contact-secret") || !hasFinding(preview, "malformed_record", "matters", "matter-1") {
			t.Fatalf("findings %#v", preview.Findings)
		}
	})
}

func TestStageExplicitEmptyCoverage(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  "",
	}}))
	if preview.ReviewBlocked {
		t.Fatalf("findings %#v", preview.Findings)
	}
	matters := coverage(t, preview, "matters")
	if matters.Declared != 0 || matters.Status != "ready" || coverage(t, preview, "contacts").Ready != 1 {
		t.Fatalf("coverage %+v", preview.Coverage)
	}
}

func TestStageEmptyArchive(t *testing.T) {
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{}))
	if preview.ReviewBlocked || len(preview.Records) != 0 || jobCount(store) != 0 || preview.CommitAllowed {
		t.Fatalf("preview %+v", preview)
	}
	again := mustStage(t, store, buildArchive(t, archiveOptions{}))
	if again.ContentDigest != preview.ContentDigest {
		t.Fatal("empty digest changed")
	}
}

func TestStageDuplicateIDRejected(t *testing.T) {
	store := NewStore()
	_, err := stage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`, `{"id":"c1","display_name":"Grace","kind":"person"}`),
	}}))
	if err == nil || !strings.Contains(err.Error(), "duplicate record ID") || jobCount(store) != 0 {
		t.Fatalf("err %v stored %d", err, jobCount(store))
	}
}

func TestStageCancellation(t *testing.T) {
	raw := contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)
	store := NewStore()
	if _, err := stage(t, store, raw); err != nil {
		t.Fatal(err)
	}
	digest := digestRecords(store.job.records)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := bytes.NewReader(raw)
	if _, err := store.Stage(ctx, reader, reader.Size()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if digestRecords(store.job.records) != digest {
		t.Fatal("cancelled stage changed the store")
	}
	ctx, cancel = context.WithCancel(context.Background())
	wrapper := &cancelAfter{src: bytes.NewReader(raw), cancel: cancel}
	if _, err := store.Stage(ctx, wrapper, int64(len(raw))); !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-read err %v", err)
	}
	if digestRecords(store.job.records) != digest || jobCount(store) != 1 {
		t.Fatal("mid-read cancellation changed the store")
	}
}

func TestStageLimits(t *testing.T) {
	two := buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`, `{"id":"c2","display_name":"Grace","kind":"organization"}`),
	}})
	t.Run("references on held records", func(t *testing.T) {
		store := NewStore()
		store.maxProjectionBytes = 64
		line := fmt.Sprintf(`{"id":"c1","kind":"person","full_name":"Held","unsupported":true,"custom_fields":[{"type":"contact","value":%q}]}`, strings.Repeat("target", 20))
		_, err := stage(t, store, contactArchive(t, "export-1", line))
		if err == nil || !strings.Contains(err.Error(), "projection limit") {
			t.Fatalf("held contact references were not counted against the staging budget: %v", err)
		}
	})
	t.Run("records", func(t *testing.T) {
		store := NewStore()
		store.maxRecords = 1
		if _, err := stage(t, store, two); err == nil || !strings.Contains(err.Error(), "record limit") || jobCount(store) != 0 {
			t.Fatalf("err %v stored %d", err, jobCount(store))
		}
	})
	t.Run("store capacity", func(t *testing.T) {
		store := NewStore()
		mustStage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`))
		store.maxRecords = 1
		if _, err := stage(t, store, contactArchive(t, "export-2", `{"id":"c2","display_name":"Grace","kind":"person"}`)); !errors.Is(err, errJobScope) {
			t.Fatal(err)
		}
		if jobCount(store) != 1 {
			t.Fatalf("stored %d", jobCount(store))
		}
	})
	t.Run("projection", func(t *testing.T) {
		store := NewStore()
		store.maxProjectionBytes = 1
		if _, err := stage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)); err == nil || !strings.Contains(err.Error(), "projection limit") || jobCount(store) != 0 {
			t.Fatalf("err %v stored %d", err, jobCount(store))
		}
	})
	t.Run("held stream identities count against the projection budget", func(t *testing.T) {
		store := NewStore()
		store.maxProjectionBytes = 300
		raw := buildArchive(t, archiveOptions{streams: map[string]string{
			"users": jsonl(fmt.Sprintf(`{"id":%q}`, " "+strings.Repeat("x", 200))),
		}})
		if _, err := stage(t, store, raw); err == nil || !strings.Contains(err.Error(), "projection limit") {
			t.Fatalf("expected held identity to exceed the staging budget, got %v", err)
		}
	})
	t.Run("projection includes repeated export IDs", func(t *testing.T) {
		const first = `{"id":"c1","display_name":"Ada","kind":"person"}`
		const second = `{"id":"c2","display_name":"Grace","kind":"person"}`
		exportID := strings.Repeat("x", 192)
		store := NewStore()
		store.maxProjectionBytes = 300
		mustStage(t, store, contactArchive(t, exportID, first))

		store = NewStore()
		store.maxProjectionBytes = 300
		two := buildArchive(t, archiveOptions{exportID: exportID, streams: map[string]string{"contacts": jsonl(first, second)}})
		if _, err := stage(t, store, two); err == nil || !strings.Contains(err.Error(), "projection limit") || jobCount(store) != 0 {
			t.Fatalf("err %v stored %d", err, jobCount(store))
		}
	})
	t.Run("members", func(t *testing.T) {
		store := NewStore()
		store.maxMembers = 2
		if _, err := stage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)); err == nil || !strings.Contains(err.Error(), "member limit") {
			t.Fatal(err)
		}
	})
	t.Run("findings", func(t *testing.T) {
		store := NewStore()
		store.maxFindings = 1
		raw := buildArchive(t, archiveOptions{
			streams: map[string]string{
				"widgets":  jsonl(`{"id":"widget-1"}`),
				"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
			},
			extra: map[string]string{"modules/sample/data/rows.jsonl": moduleBody},
		})
		preview := mustStage(t, store, raw)
		if len(preview.Findings) != 1 || preview.Findings[0].Code != "findings_truncated" ||
			coverage(t, preview, "contacts").Ready != 1 {
			t.Fatalf("finding limit changed contact eligibility: %+v", preview)
		}
	})
	t.Run("archive", func(t *testing.T) {
		store := NewStore()
		store.maxArchiveBytes = 8
		if _, err := stage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)); err == nil || !strings.Contains(err.Error(), "archive limit") || store.job != nil {
			t.Fatalf("err %v", err)
		}
	})
}

func TestStageBadArchiveDoesNotDropStore(t *testing.T) {
	store := NewStore()
	mustStage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`))
	_, err := stage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`, `{"id":"c1","display_name":"Ada","kind":"person"}`),
	}}))
	if err == nil || jobCount(store) != 1 {
		t.Fatalf("err %v stored %d", err, jobCount(store))
	}
}

func TestStageConcurrentRerun(t *testing.T) {
	raw := contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)
	store := NewStore()
	var group sync.WaitGroup
	errc := make(chan error, 8)
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := stage(t, store, raw)
			errc <- err
		}()
	}
	group.Wait()
	close(errc)
	for err := range errc {
		if err != nil {
			t.Fatal(err)
		}
	}
	if jobCount(store) != 1 {
		t.Fatalf("stored %d", jobCount(store))
	}
}

func TestStageChangedSourceUsesVerifiedSnapshot(t *testing.T) {
	first := contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)
	rest := contactArchive(t, "export-1", `{"id":"c1","display_name":"Grace","kind":"person"}`)
	source := &switchAfter{first: first, rest: rest}
	store := NewStore()
	reader := source
	preview, err := store.Stage(context.Background(), reader, int64(len(first)))
	if err != nil {
		t.Fatal(err)
	}
	if source.secondPass {
		t.Fatal("staging read the supplied source again after the snapshot")
	}
	if !strings.Contains(string(jobProjection(store, "contacts", "c1")), "Ada") || strings.Contains(string(jobProjection(store, "contacts", "c1")), "Grace") {
		t.Fatal("snapshot did not stay on the first read")
	}
	assertHidden(t, preview, "Grace")
}

func TestStageCancelBeforePublish(t *testing.T) {
	raw := contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)
	store := NewStore()
	ctx, cancel := context.WithCancel(context.Background())
	previous := beforePublish
	beforePublish = func(ctx context.Context) error {
		if store.mu.TryLock() {
			store.mu.Unlock()
			t.Fatal("publication lock was not held")
		}
		cancel()
		return ctx.Err()
	}
	t.Cleanup(func() { beforePublish = previous })
	reader := bytes.NewReader(raw)
	preview, err := store.Stage(ctx, reader, int64(len(raw)))
	if !errors.Is(err, context.Canceled) || store.job != nil || len(preview.Records) != 0 {
		t.Fatalf("err %v job %v", err, store.job != nil)
	}
}

func TestStageDeclarationCheckIsSeparate(t *testing.T) {
	store := NewStore()
	_, err := stage(t, store, buildArchive(t, archiveOptions{
		schema:  `{"type":"object","required":[],"properties":{"id":{"type":"string"}}}`,
		streams: map[string]string{"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`)},
	}))
	if err == nil || !strings.Contains(err.Error(), "must require id") || store.job != nil {
		t.Fatalf("err %v", err)
	}
	if strings.Contains(err.Error(), "Ada") {
		t.Fatal("declaration error included source text")
	}
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person","ssn":"999-00-1234"}`),
	}}))
	if preview.DeclarationCheck != declarationPassed || preview.RecordShapeCheck != recordShapeFindings {
		t.Fatalf("checks %s %s", preview.DeclarationCheck, preview.RecordShapeCheck)
	}
}

func TestPackageDoesNotImportDomainServices(t *testing.T) {
	out, err := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, "github.com/CharitonMedia/togavsu/internal/portableimport").CombinedOutput()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, out)
	}
	for _, forbidden := range []string{"internal/billing", "internal/trust", "internal/practice", "internal/core", "internal/audit", "database/sql"} {
		if strings.Contains(string(out), forbidden) {
			t.Fatalf("imports %s\n%s", forbidden, out)
		}
	}
}

func TestStageAllocationCurrencyMatchesInvoice(t *testing.T) {
	raw := buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":            jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":             jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices":            jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"EUR"}`),
		"payments":            jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":false,"amount":{"minor_units":"10000","currency":"USD"}}`),
		"payment_allocations": jsonl(`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":"10000","currency":"USD"}}`),
	}})
	store := NewStore()
	preview := mustStage(t, store, raw)
	payment := findRecord(t, preview, "payments", "payment-1")
	allocation := findRecord(t, preview, "payment_allocations", "alloc-1")
	if preview.CommitAllowed || !preview.ReviewBlocked || payment.Reconciliation == "allocations_match" || payment.Disposition != "held" || allocation.Disposition != "held" {
		t.Fatalf("payment %+v allocation %+v blocked %v", payment, allocation, preview.ReviewBlocked)
	}
	if !hasFinding(preview, "reconciliation_mismatch", "payments", "payment-1") || !hasFinding(preview, "reconciliation_mismatch", "payment_allocations", "alloc-1") {
		t.Fatalf("findings %#v", preview.Findings)
	}
	assertGenericFinding(t, preview, "USD", "EUR", "10000")
	if jobProjection(store, "payments", "payment-1") != nil || jobProjection(store, "payment_allocations", "alloc-1") != nil {
		t.Fatal("cross-currency payment was stored")
	}
}

func TestStagePartialCrossCurrencyStaysClosed(t *testing.T) {
	for _, tc := range []struct{ name, paymentExtra string }{{"canonical", ""}, {"held allocation", `,"Withheld":false`}} {
		t.Run(tc.name, func(t *testing.T) {
			checkStagePartialCrossCurrency(t, tc.paymentExtra)
		})
	}
}

func checkStagePartialCrossCurrency(t *testing.T, paymentExtra string) {
	t.Helper()
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":            jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":             jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices":            jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"EUR"}`),
		"payments":            jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":true}`),
		"payment_allocations": jsonl(`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"` + paymentExtra + `},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":"6000","currency":"USD"}}`),
	}}))
	payment := findRecord(t, preview, "payments", "payment-1")
	if preview.CommitAllowed || !preview.ReviewBlocked || payment.Disposition != "held" || payment.Reconciliation == "partial" ||
		jobProjection(store, "payments", "payment-1") != nil {
		t.Fatalf("partial payment %+v blocked %v", payment, preview.ReviewBlocked)
	}
}

func TestStageHoldReasonIsStable(t *testing.T) {
	orders := [][]string{
		{"matters", "invoices", "invoice_lines", "notes", "payments", "payment_allocations"},
		{"payment_allocations", "payments", "notes", "invoice_lines", "invoices", "matters"},
		{"invoice_lines", "notes", "payment_allocations", "matters", "payments", "invoices"},
		{"notes", "payments", "invoices", "matters", "invoice_lines", "payment_allocations"},
	}
	for _, order := range orders {
		open := map[string]*decoded{}
		for _, entity := range order {
			row := transitiveRow(entity)
			open[recordKey(row.entity, row.sourceID)] = row
		}
		held := map[string]*decoded{}
		if err := settle(context.Background(), open, held); err != nil {
			t.Fatal(err)
		}
		for _, entity := range order {
			row := held[recordKey(entity, transitiveRow(entity).sourceID)]
			want := "dependency_held"
			if entity == "matters" {
				want = "missing_dependency"
			}
			if row == nil || row.holdCode != want {
				t.Fatalf("order %v %s held as %v", order, entity, row)
			}
		}
		if len(open) != 0 {
			t.Fatalf("order %v left %d records open", order, len(open))
		}
	}
}

func TestStagePaymentsUseOnlyTheirAllocations(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices": jsonl(
			`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"USD"}`,
			`{"id":"invoice-2","matter":{"entity":"matters","id":"matter-1"},"number":"1002","issued_on":"2024-03-01","currency":"USD"}`,
		),
		"payments": jsonl(
			`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":false,"amount":{"minor_units":"1000","currency":"USD"}}`,
			`{"id":"payment-2","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":false,"amount":{"minor_units":"2000","currency":"USD"}}`,
		),
		"payment_allocations": jsonl(
			`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":"1000","currency":"USD"}}`,
			`{"id":"alloc-2","payment":{"entity":"payments","id":"payment-2"},"invoice":{"entity":"invoices","id":"invoice-2"},"amount":{"minor_units":"2000","currency":"USD"}}`,
		),
	}}))
	if preview.ReviewBlocked {
		t.Fatalf("findings %#v", preview.Findings)
	}
	for _, id := range []string{"payment-1", "payment-2"} {
		payment := findRecord(t, preview, "payments", id)
		if payment.Disposition != "inserted" || payment.Reconciliation != "allocations_match" {
			t.Fatalf("%s %+v", id, payment)
		}
	}
}

func TestStageHeldAllocationBlocksItsPayment(t *testing.T) {
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices": jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"USD"}`),
		"payments": jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":false,"amount":{"minor_units":"1000","currency":"USD"}}`),
		"payment_allocations": jsonl(
			`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":"600","currency":"USD"}}`,
			`{"id":"alloc-2","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-missing"},"amount":{"minor_units":"400","currency":"USD"}}`,
		),
	}}))
	payment := findRecord(t, preview, "payments", "payment-1")
	heldAlloc := findRecord(t, preview, "payment_allocations", "alloc-2")
	if preview.CommitAllowed || payment.Disposition != "held" || payment.Reconciliation == "allocations_match" || heldAlloc.Disposition != "held" {
		t.Fatalf("payment %+v allocation %+v", payment, heldAlloc)
	}
	if !hasFinding(preview, "missing_dependency", "payment_allocations", "alloc-2") || jobProjection(store, "payments", "payment-1") != nil {
		t.Fatal("held allocation was accepted into the payment")
	}
}

func TestStageMalformedAllocationBlocksOtherwiseBalancedPayment(t *testing.T) {
	for _, tc := range []struct{ name, payment, amount, finding string }{
		{"duplicate currency", `{"entity":"payments","id":"payment-1"}`, `{"minor_units":"200","currency":"EUR","currency":"USD"}`, "malformed_record"},
		{"case alias in payment reference", `{"entity":"payments","id":"payment-1","Withheld":false}`, `{"minor_units":"200","currency":"USD"}`, "unsupported_field"},
		{"duplicate nonidentity key", `{"entity":"payments","id":"payment-1","withheld":false,"withheld":false}`, `{"minor_units":"200","currency":"USD"}`, "malformed_record"},
		{"ambiguous payment identity", `{"entity":"payments","id":"payment-1","id":"payment-2"}`, `{"minor_units":"200","currency":"USD"}`, "malformed_record"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkStageMalformedAllocation(t, tc.payment, tc.amount, tc.finding)
		})
	}
}

func checkStageMalformedAllocation(t *testing.T, paymentRef, amount, finding string) {
	t.Helper()
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices": jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"USD"}`),
		"payments": jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":false,"amount":{"minor_units":"1000","currency":"USD"}}`),
		"payment_allocations": jsonl(
			`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":"1000","currency":"USD"}}`,
			`{"id":"alloc-2","payment":`+paymentRef+`,"invoice":{"entity":"invoices","id":"invoice-1"},"amount":`+amount+`}`,
		),
	}}))
	payment := findRecord(t, preview, "payments", "payment-1")
	if payment.Disposition != "held" || payment.Reconciliation == "allocations_match" || jobProjection(store, "payments", "payment-1") != nil {
		t.Fatalf("payment with a malformed allocation was accepted: %+v", payment)
	}
	if !hasFinding(preview, finding, "payment_allocations", "alloc-2") {
		t.Fatalf("missing allocation finding: %+v", preview.Findings)
	}
}

func TestStageCancelDoesNotPublish(t *testing.T) {
	raw := contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)
	store := NewStore()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	preview, err := store.Stage(ctx, bytes.NewReader(raw), int64(len(raw)))
	if !errors.Is(err, context.Canceled) || store.job != nil || len(preview.Records) != 0 || preview.ContentDigest != "" {
		t.Fatalf("err %v published %v records %d", err, store.job != nil, len(preview.Records))
	}
}

func TestAllocationWorkStaysLinear(t *testing.T) {
	small := allocationWork(t, 32)
	large := allocationWork(t, 64)
	if large > small*2+small/2 {
		t.Fatalf("doubling pairs examined %d then %d allocations", small, large)
	}
	if large < small {
		t.Fatalf("larger set examined fewer allocations: %d then %d", small, large)
	}
}

func allocationWork(t *testing.T, pairs int) int {
	t.Helper()
	open := map[string]*decoded{}
	open[recordKey("matters", "matter-1")] = &decoded{entity: "matters", sourceID: "matter-1"}
	for i := 0; i < pairs; i++ {
		paymentID := fmt.Sprintf("payment-%d", i)
		invoiceID := fmt.Sprintf("invoice-%d", i)
		allocID := fmt.Sprintf("alloc-%d", i)
		open[recordKey("invoices", invoiceID)] = &decoded{
			entity: "invoices", sourceID: invoiceID, currency: "USD", matterID: "matter-1",
			deps: []depRef{{entity: "matters", id: "matter-1"}},
		}
		open[recordKey("payments", paymentID)] = &decoded{
			entity: "payments", sourceID: paymentID, currency: "USD", amount: "100", matterID: "matter-1",
			deps: []depRef{{entity: "matters", id: "matter-1"}},
		}
		open[recordKey("payment_allocations", allocID)] = &decoded{
			entity: "payment_allocations", sourceID: allocID, paymentID: paymentID, invoiceID: invoiceID,
			currency: "USD", amount: "100",
			deps: []depRef{{entity: "payments", id: paymentID}, {entity: "invoices", id: invoiceID}},
		}
	}
	var checks int
	ctx := context.WithValue(context.Background(), allocationCountKey{}, &checks)
	if err := settle(ctx, open, map[string]*decoded{}); err != nil {
		t.Fatal(err)
	}
	if len(open) == 0 {
		t.Fatal("independent payments were held")
	}
	return checks
}

func TestStageConcurrentHeldAllocations(t *testing.T) {
	const count = 32
	lines := make([]string, count)
	for i := 0; i < count; i++ {
		lines[i] = fmt.Sprintf(`{"id":"alloc-%d","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":"1","currency":"USD"}}`, i)
	}
	raw := buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":            jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":             jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices":            jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"EUR"}`),
		"payments":            jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":false,"amount":{"minor_units":"100","currency":"USD"}}`),
		"payment_allocations": jsonl(lines...),
	}})
	shared := NewStore()
	var group sync.WaitGroup
	errc := make(chan error, 16)
	for i := 0; i < 8; i++ {
		group.Add(2)
		go func() {
			defer group.Done()
			errc <- checkHeldAllocationStage(NewStore(), raw)
		}()
		go func() {
			defer group.Done()
			errc <- checkHeldAllocationStage(shared, raw)
		}()
	}
	group.Wait()
	close(errc)
	for err := range errc {
		if err != nil {
			t.Fatal(err)
		}
	}
	if jobProjection(shared, "payments", "payment-1") != nil || jobCount(shared) != 3 {
		t.Fatalf("stored payment %t records %d", jobProjection(shared, "payments", "payment-1") != nil, jobCount(shared))
	}
}

func checkHeldAllocationStage(store *Store, raw []byte) error {
	preview, err := store.Stage(context.Background(), bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return err
	}
	if preview.CommitAllowed || !preview.ReviewBlocked || preview.DomainWrites != 0 {
		return fmt.Errorf("commit %v blocked %v writes %d", preview.CommitAllowed, preview.ReviewBlocked, preview.DomainWrites)
	}
	for _, record := range preview.Records {
		if record.Identity.Entity != "payments" && record.Identity.Entity != "payment_allocations" {
			continue
		}
		if record.Disposition != "held" || record.Reconciliation == "allocations_match" {
			return fmt.Errorf("%s %s %+v", record.Identity.Entity, record.Identity.SourceID, record)
		}
	}
	if !hasFinding(preview, "reconciliation_mismatch", "payments", "payment-1") || !hasFinding(preview, "reconciliation_mismatch", "payment_allocations", "alloc-0") {
		return fmt.Errorf("findings %#v", preview.Findings)
	}
	if jobProjection(store, "payments", "payment-1") != nil {
		return fmt.Errorf("cross-currency payment was stored")
	}
	return nil
}

func TestHeldAllocationRemovalStaysLinear(t *testing.T) {
	small := heldAllocationBytes(t, 128)
	large := heldAllocationBytes(t, 256)
	t.Logf("held allocation bytes 128=%d 256=%d", small, large)
	if large > small*2+small/2 {
		t.Fatalf("doubling held allocations allocated %d then %d bytes", small, large)
	}
	if large < small {
		t.Fatalf("larger held set allocated fewer bytes: %d then %d", small, large)
	}
}

func heldAllocationBytes(t *testing.T, count int) uint64 {
	t.Helper()
	open := heldAllocationRows(count)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	if err := settle(context.Background(), open, map[string]*decoded{}); err != nil {
		t.Fatal(err)
	}
	runtime.ReadMemStats(&after)
	if _, stillOpen := open[recordKey("payments", "payment-1")]; stillOpen {
		t.Fatal("cross-currency payment stayed open")
	}
	if held := len(open); held != 2 {
		t.Fatalf("held settlement left %d open rows", held)
	}
	return after.TotalAlloc - before.TotalAlloc
}

func heldAllocationRows(count int) map[string]*decoded {
	open := map[string]*decoded{}
	open[recordKey("matters", "matter-1")] = &decoded{entity: "matters", sourceID: "matter-1"}
	open[recordKey("invoices", "invoice-1")] = &decoded{
		entity: "invoices", sourceID: "invoice-1", currency: "EUR", matterID: "matter-1",
		deps: []depRef{{entity: "matters", id: "matter-1"}},
	}
	open[recordKey("payments", "payment-1")] = &decoded{
		entity: "payments", sourceID: "payment-1", currency: "USD", amount: "100", matterID: "matter-1",
		deps: []depRef{{entity: "matters", id: "matter-1"}},
	}
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("alloc-%d", i)
		open[recordKey("payment_allocations", id)] = &decoded{
			entity: "payment_allocations", sourceID: id, paymentID: "payment-1", invoiceID: "invoice-1",
			currency: "USD", amount: "1",
			deps: []depRef{{entity: "payments", id: "payment-1"}, {entity: "invoices", id: "invoice-1"}},
		}
	}
	return open
}

func TestSettleHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	open := map[string]*decoded{recordKey("notes", "note-1"): transitiveRow("notes")}
	held := map[string]*decoded{}
	if err := settle(ctx, open, held); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}

func TestStageCurrencyMismatch(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":      jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":       jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices":      jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"USD"}`),
		"invoice_lines": jsonl(`{"id":"line-1","invoice":{"entity":"invoices","id":"invoice-1"},"description":"Fees","amount":{"minor_units":"100","currency":"EUR"}}`),
	}}))
	if !hasFinding(preview, "reconciliation_mismatch", "invoice_lines", "line-1") {
		t.Fatalf("findings %#v", preview.Findings)
	}
}

func TestStageTransferIsNotPosted(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":       jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":        jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"users":          jsonl(`{"id":"user-1"}`),
		"trust_accounts": jsonl(`{"id":"trust-1","name":"IOLTA","currency":"USD"}`),
		"trust_ledger": jsonl(
			`{"id":"entry-1","user":{"entity":"users","id":"user-1"},"account":{"entity":"trust_accounts","id":"trust-1"},"amount":{"minor_units":"100","currency":"USD"},"kind":"transfer","effective_date":"2020-01-15"}`,
			`{"id":"entry-currency","user":{"entity":"users","id":"user-1"},"account":{"entity":"trust_accounts","id":"trust-1"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"amount":{"minor_units":"100","currency":"EUR"},"kind":"transfer","effective_date":"2020-01-15"}`,
			`{"id":"entry-2","user":{"entity":"users","id":"user-1"},"account":{"entity":"trust_accounts","id":"trust-1"},"amount":{"minor_units":"100","currency":"USD"},"kind":"transfer","effective_date":"2020-01-15","reversal_of":{"entity":"trust_ledger","id":"missing"}}`,
		),
	}}))
	if !hasFinding(preview, "unsupported_posting", "trust_ledger", "entry-1") || preview.DomainWrites != 0 {
		t.Fatalf("findings %#v", preview.Findings)
	}
	if !hasFinding(preview, "reconciliation_mismatch", "trust_ledger", "entry-currency") {
		t.Fatalf("held transfer concealed a known currency mismatch: %+v", preview.Findings)
	}
	if !hasFinding(preview, "missing_dependency", "trust_ledger", "entry-2") {
		t.Fatalf("held transfer concealed a broken ledger reference: %+v", preview.Findings)
	}
}

func TestHeldFinancialRecordsCheckOwnershipReferences(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":       jsonl(`{"id":"c1","kind":"person","full_name":"Synthetic Contact"}`),
		"matters":        jsonl(`{"id":"m1","title":"Synthetic Matter","client":{"entity":"contacts","id":"c1"}}`),
		"trust_accounts": jsonl(`{"id":"trust-1","name":"IOLTA","currency":"USD"}`, `{"id":"trust-held","name":"IOLTA","currency":"USD","unsupported":true}`),
		"trust_ledger": jsonl(
			`{"id":"entry-1","user":{"entity":"users","id":"user-1"},"account":{"entity":"trust_accounts","id":"trust-1"},"kind":"deposit","amount":{"minor_units":"100","currency":"USD"},"effective_date":"2020-01-15","matter":{"entity":"matters","id":"missing"},"client":{"entity":"contacts","id":"c1"}}`,
			`{"id":"entry-missing-user","account":{"entity":"trust_accounts","id":"trust-1"},"kind":"deposit","amount":{"minor_units":"100","currency":"USD"},"effective_date":"2020-01-15","matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","id":"missing"}}`,
			`{"id":"entry-withheld-user","account":{"entity":"trust_accounts","id":"trust-1"},"kind":"deposit","amount":{"minor_units":"100","currency":"USD"},"effective_date":"2020-01-15","matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"entry-mismatched-currency","account":{"entity":"trust_accounts","id":"trust-1"},"kind":"deposit","amount":{"minor_units":"100","currency":"EUR"},"effective_date":"2020-01-15","matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"entry-held-account-currency","account":{"entity":"trust_accounts","id":"trust-held"},"kind":"deposit","amount":{"minor_units":"100","currency":"EUR"},"effective_date":"2020-01-15","matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"entry-unsupported-currency","account":{"entity":"trust_accounts","id":"trust-1"},"kind":"deposit","amount":{"minor_units":"100","currency":"EUR"},"effective_date":"2020-01-15","matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","withheld":true,"reason":"outside_scope"},"unsupported":true}`,
			`{"id":"flat-fee-transfer","account":{"entity":"trust_accounts","id":"trust-1"},"kind":"transfer_to_operating","amount":{"minor_units":"-50","currency":"USD"},"effective_date":"2026-01-01","matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","withheld":true,"reason":"outside_scope"}}`,
		),
		"trust_flat_fee_applications": jsonl(
			`{"id":"flat-fee-missing","trust_entry":{"entity":"trust_ledger","id":"missing"},"matter":{"entity":"matters","id":"m1"}}`,
			`{"id":"flat-fee-deposit","trust_entry":{"entity":"trust_ledger","id":"entry-withheld-user"},"matter":{"entity":"matters","id":"m1"}}`,
			`{"id":"flat-fee-wrong-amount","trust_entry":{"entity":"trust_ledger","id":"flat-fee-transfer"},"matter":{"entity":"matters","id":"m1"},"amount":{"minor_units":"100","currency":"USD"}}`,
		),
		"trust_flags": jsonl(
			`{"id":"flag-missing-entry","trust_entry":{"entity":"trust_ledger","id":"missing"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"}}`,
			`{"id":"flag-resolved","trust_entry":{"entity":"trust_ledger","id":"entry-withheld-user"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"}}`,
			`{"id":"flag-client","scope":"client","trust_entry":{"entity":"trust_ledger","id":"entry-withheld-user"},"client":{"entity":"contacts","id":"c1"}}`,
			`{"id":"flag-account","scope":"account","trust_entry":{"entity":"trust_ledger","id":"entry-withheld-user"},"account":{"entity":"trust_accounts","id":"trust-1"}}`,
			`{"id":"flag-missing-account","scope":"account","trust_entry":{"entity":"trust_ledger","id":"entry-withheld-user"},"account":{"entity":"trust_accounts","id":"missing"}}`,
			`{"id":"flag-missing-resolver","scope":"client","status":"resolved","trust_entry":{"entity":"trust_ledger","id":"entry-withheld-user"},"client":{"entity":"contacts","id":"c1"},"resolved_by":null}`,
			`{"id":"flag-other-account","scope":"account","trust_entry":{"entity":"trust_ledger","id":"entry-withheld-user"},"account":{"entity":"trust_accounts","id":"trust-held"}}`,
		),
		"payment_refunds": jsonl(
			`{"id":"refund-missing","payment":{"entity":"payments","id":"missing"}}`,
			`{"id":"refund-resolved","payment":{"entity":"payments","id":"pay-resolved"},"trust_entry":{"entity":"trust_ledger","id":"entry-withheld-user"}}`,
			`{"id":"refund-missing-trust","payment":{"entity":"payments","id":"pay-resolved"},"trust_entry":{"entity":"trust_ledger","id":"missing"}}`,
			`{"id":"refund-withheld-trust","payment":{"entity":"payments","id":"pay-resolved"},"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"}}`,
		),
		"users": jsonl(
			`{"id":"user-1"}`,
			`{"id":"client-missing-contact","roles":["client"],"contact":{"entity":"contacts","id":"missing"}}`,
			`{"id":"client-no-contact","roles":["client"]}`,
			`{"id":"client-withheld-contact","roles":["client"],"contact":{"entity":"contacts","withheld":true,"reason":"outside_scope"}}`,
		),
		"notes": jsonl(`{"id":"note-missing-author","contact":{"entity":"contacts","id":"c1"},"author":{"entity":"users","id":"missing"},"body":"Synthetic note"}`),
		"payments": jsonl(
			`{"id":"pay-no-contact","matter":{"entity":"matters","id":"m1"},"amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"pay-withheld-contact","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","withheld":true,"reason":"outside_scope"},"partial":true}`,
			`{"id":"pay-null-contact","matter":{"entity":"matters","id":"m1"},"contact":null,"amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"pay-1","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"missing"},"amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"pay-invoice","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"missing"}}`,
			`{"id":"pay-trust","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"missing"}}`,
			`{"id":"pay-resolved","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"inv-1"},"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"}}`,
		),
		"invoices": jsonl(`{"id":"inv-1","matter":{"entity":"matters","id":"m1"},"number":"1001","issued_on":"2026-01-01","currency":"USD"}`),
		"time_entries": jsonl(
			`{"id":"time-null-user","matter":{"entity":"matters","id":"m1"},"user":null,"work_date":"2026-01-01","minutes":30,"description":"Synthetic time"}`,
			`{"id":"time-missing-user","matter":{"entity":"matters","id":"m1"},"user":{"entity":"users","id":"missing"}}`,
			`{"id":"time-resolved-user","matter":{"entity":"matters","id":"m1"},"user":{"entity":"users","id":"user-1"}}`,
			`{"id":"time-missing","user":{"entity":"users","id":"user-1"},"matter":{"entity":"matters","id":"m1"},"invoice":{"entity":"invoices","id":"missing"}}`,
			`{"id":"time-resolved","user":{"entity":"users","id":"user-1"},"matter":{"entity":"matters","id":"m1"},"invoice":{"entity":"invoices","id":"inv-1"}}`,
			`{"id":"time-withheld","user":{"entity":"users","id":"user-1"},"matter":{"entity":"matters","id":"m1"},"invoice":{"entity":"invoices","withheld":true,"reason":"outside_scope"}}`,
		),
		"expenses": jsonl(
			`{"id":"expense-1","matter":{"entity":"matters","id":"m1"},"invoice":{"entity":"invoices","id":"missing"}}`,
			`{"id":"expense-2","matter":{"entity":"matters","id":"m1"},"receipt":{"entity":"files","id":"missing"}}`,
		),
		"payment_allocations": jsonl(
			`{"id":"alloc-1","payment":{"entity":"payments","id":"pay-1"},"invoice":{"entity":"invoices","id":"inv-1"},"amount":{"minor_units":"100","currency":"USD"},"reversal_of":{"entity":"payment_allocations","id":"missing"}}`,
			`{"id":"alloc-self","payment":{"entity":"payments","withheld":true,"reason":"outside_scope"},"invoice":{"entity":"invoices","id":"inv-1"},"amount":{"minor_units":"100","currency":"USD"},"reversal_of":{"entity":"payment_allocations","id":"alloc-self"}}`,
		),
	}}))
	if !hasFinding(preview, "missing_dependency", "trust_ledger", "entry-1") ||
		!hasFinding(preview, "missing_dependency", "trust_ledger", "entry-missing-user") ||
		!hasFinding(preview, "withheld_required_reference", "trust_ledger", "entry-withheld-user") ||
		hasFinding(preview, "missing_dependency", "trust_ledger", "entry-withheld-user") ||
		!hasFinding(preview, "missing_dependency", "trust_flat_fee_applications", "flat-fee-missing") ||
		!hasFinding(preview, "missing_dependency", "trust_flags", "flag-missing-entry") ||
		!hasFinding(preview, "invalid_dependency", "trust_flat_fee_applications", "flat-fee-deposit") ||
		!hasFinding(preview, "unsupported_posting", "trust_ledger", "flat-fee-transfer") ||
		hasFinding(preview, "malformed_record", "trust_ledger", "flat-fee-transfer") ||
		!hasFinding(preview, "invalid_dependency", "trust_flat_fee_applications", "flat-fee-wrong-amount") ||
		hasFinding(preview, "missing_dependency", "trust_flags", "flag-resolved") ||
		hasFinding(preview, "missing_dependency", "trust_flags", "flag-client") ||
		hasFinding(preview, "missing_dependency", "trust_flags", "flag-account") ||
		!hasFinding(preview, "missing_dependency", "trust_flags", "flag-missing-account") ||
		!hasFinding(preview, "missing_dependency", "trust_flags", "flag-missing-resolver") ||
		!hasFinding(preview, "invalid_dependency", "trust_flags", "flag-other-account") ||
		!hasFinding(preview, "missing_dependency", "users", "client-missing-contact") ||
		!hasFinding(preview, "missing_dependency", "users", "client-no-contact") ||
		hasFinding(preview, "missing_dependency", "users", "client-withheld-contact") ||
		!hasFinding(preview, "invalid_dependency", "payment_allocations", "alloc-self") ||
		!hasFinding(preview, "reconciliation_mismatch", "trust_ledger", "entry-unsupported-currency") ||
		!hasFinding(preview, "reconciliation_mismatch", "trust_ledger", "entry-held-account-currency") ||
		!hasFinding(preview, "reconciliation_mismatch", "trust_ledger", "entry-mismatched-currency") ||
		!hasFinding(preview, "missing_dependency", "payments", "pay-1") ||
		!hasFinding(preview, "missing_dependency", "payments", "pay-no-contact") ||
		!hasFinding(preview, "withheld_required_reference", "payments", "pay-withheld-contact") ||
		hasFinding(preview, "missing_dependency", "payments", "pay-withheld-contact") ||
		!hasFinding(preview, "missing_dependency", "payments", "pay-null-contact") ||
		!hasFinding(preview, "missing_dependency", "payment_refunds", "refund-missing") ||
		hasFinding(preview, "missing_dependency", "payment_refunds", "refund-resolved") ||
		!hasFinding(preview, "missing_dependency", "payment_refunds", "refund-missing-trust") ||
		hasFinding(preview, "missing_dependency", "payment_refunds", "refund-withheld-trust") ||
		!hasFinding(preview, "missing_dependency", "notes", "note-missing-author") ||
		!hasFinding(preview, "missing_dependency", "time_entries", "time-null-user") ||
		!hasFinding(preview, "missing_dependency", "time_entries", "time-missing-user") ||
		hasFinding(preview, "missing_dependency", "time_entries", "time-resolved-user") ||
		!hasFinding(preview, "missing_dependency", "payments", "pay-invoice") ||
		!hasFinding(preview, "missing_dependency", "payments", "pay-trust") ||
		!hasFinding(preview, "unsupported_field", "payments", "pay-resolved") ||
		hasFinding(preview, "missing_dependency", "payments", "pay-resolved") ||
		!hasFinding(preview, "missing_dependency", "time_entries", "time-missing") ||
		!hasFinding(preview, "unsupported_field", "time_entries", "time-resolved") ||
		hasFinding(preview, "missing_dependency", "time_entries", "time-resolved") ||
		!hasFinding(preview, "unsupported_field", "time_entries", "time-withheld") ||
		hasFinding(preview, "missing_dependency", "time_entries", "time-withheld") ||
		!hasFinding(preview, "missing_dependency", "expenses", "expense-1") ||
		!hasFinding(preview, "missing_dependency", "expenses", "expense-2") ||
		!hasFinding(preview, "missing_dependency", "payment_allocations", "alloc-1") {
		t.Fatalf("held financial rows concealed broken ownership: %+v", preview.Findings)
	}
}

func TestWithheldAllocationKeepsKnownPaymentTotalsChecked(t *testing.T) {
	const withheld = "withheld_required_reference"
	const mismatch = "reconciliation_mismatch"
	for _, tc := range []struct {
		name, payment, want string
	}{
		{"partial payment", `"partial":true`, withheld},
		{"matching full payment", `"amount":{"minor_units":"100","currency":"USD"}`, withheld},
		{"different amount", `"amount":{"minor_units":"200","currency":"USD"}`, mismatch},
		{"different currency", `"amount":{"minor_units":"100","currency":"EUR"}`, mismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
				"contacts":            jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
				"matters":             jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
				"payments":            jsonl(`{"id":"p1","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},` + tc.payment + `}`),
				"payment_allocations": jsonl(`{"id":"a1","payment":{"entity":"payments","id":"p1"},"invoice":{"entity":"invoices","withheld":true,"reason":"outside_scope"},"amount":{"minor_units":"100","currency":"USD"}}`),
			}}))
			if !hasFinding(preview, withheld, "payment_allocations", "a1") ||
				!hasFinding(preview, tc.want, "payments", "p1") ||
				hasFinding(preview, mismatch, "payments", "p1") != (tc.want == mismatch) ||
				findRecord(t, preview, "payments", "p1").Disposition != "held" {
				t.Fatalf("expected %s for payment with withheld allocation: %+v", tc.want, preview.Findings)
			}
		})
	}
}

func TestWithheldInvoiceMatterDoesNotHideCurrencyConflict(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":            jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":             jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices":            jsonl(`{"id":"i1","matter":{"entity":"matters","withheld":true,"reason":"outside_scope"},"number":"1","issued_on":"2026-01-01","currency":"EUR"}`),
		"payments":            jsonl(`{"id":"p1","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"amount":{"minor_units":"100","currency":"USD"}}`),
		"payment_allocations": jsonl(`{"id":"a1","payment":{"entity":"payments","id":"p1"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"minor_units":"100","currency":"USD"}}`),
	}}))
	if !hasFinding(preview, "reconciliation_mismatch", "payments", "p1") {
		t.Fatalf("known invoice currency mismatch was missed: %+v", preview.Findings)
	}
}

func TestHeldBillingAndDeadlineReferences(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"users":    jsonl(`{"id":"user-1"}`),
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices": jsonl(`{"id":"i1","matter":{"entity":"matters","id":"m1"},"number":"1","issued_on":"2026-01-01","currency":"USD"}`),
		"invoice_lines": jsonl(
			`{"id":"line-time","invoice":{"entity":"invoices","id":"i1"},"kind":"time","time_entry":{"entity":"time_entries","id":"missing"}}`,
			`{"id":"line-expense","invoice":{"entity":"invoices","id":"i1"},"kind":"expense","expense":{"entity":"expenses","id":"missing"}}`,
			`{"id":"line-historical","invoice":{"entity":"invoices","id":"i1"},"kind":"time","time_entry":null}`,
			`{"id":"line-currency","invoice":{"entity":"invoices","id":"i1"},"kind":"time","amount":{"minor_units":"100","currency":"EUR"}}`,
			`{"id":"line-withheld","invoice":{"entity":"invoices","id":"i1"},"kind":"expense","expense":{"entity":"expenses","withheld":true,"reason":"outside_scope"}}`,
		),
		"calendar_events": jsonl(`{"id":"event-1","matter":{"entity":"matters","id":"m1"}}`),
		"calendar_event_attendees": jsonl(
			`{"id":"attendee-missing","event":{"entity":"calendar_events","id":"missing"},"user":{"entity":"users","id":"user-1"}}`,
			`{"id":"attendee-resolved","event":{"entity":"calendar_events","id":"event-1"},"user":{"entity":"users","id":"user-1"}}`,
		),
		"trust_replenishment_requests": jsonl(
			`{"id":"request-missing","matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"missing"}}`,
			`{"id":"request-resolved","matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i1"}}`,
		),
		"fee_agreements": jsonl(
			`{"id":"fee-missing","matter":{"entity":"matters","id":"missing"}}`,
			`{"id":"fee-resolved","matter":{"entity":"matters","id":"m1"}}`,
			`{"id":"fee-missing-signed-file","matter":{"entity":"matters","id":"m1"},"signed_file":{"entity":"files","id":"missing"}}`,
			`{"id":"fee-withheld-signed-file","matter":{"entity":"matters","id":"m1"},"signed_file":{"withheld":"outside_scope"}}`,
		),
		"payment_allocations": jsonl(
			`{"id":"cycle-a","payment":{"entity":"payments","withheld":true,"reason":"outside_scope"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"minor_units":"100","currency":"USD"},"reversal_of":{"entity":"payment_allocations","id":"cycle-b"}}`,
			`{"id":"cycle-b","payment":{"entity":"payments","withheld":true,"reason":"outside_scope"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"minor_units":"100","currency":"USD"},"reversal_of":{"entity":"payment_allocations","id":"cycle-a"}}`,
		),
		"deadlines": jsonl(
			`{"id":"deadline-missing","matter":{"entity":"matters","id":"missing"},"responsible_user":{"entity":"users","id":"user-1"}}`,
			`{"id":"deadline-resolved","matter":{"entity":"matters","id":"m1"},"responsible_user":{"entity":"users","id":"user-1"}}`,
			`{"id":"deadline-missing-user","matter":{"entity":"matters","id":"m1"},"responsible_user":{"entity":"users","id":"missing"}}`,
			`{"id":"deadline-done-missing","status":"done","matter":{"entity":"matters","id":"m1"},"responsible_user":{"entity":"users","id":"user-1"},"done_by":{"entity":"users","id":"missing"}}`,
			`{"id":"deadline-waived-withheld","status":"waived","matter":{"entity":"matters","id":"m1"},"responsible_user":{"entity":"users","id":"user-1"},"done_by":{"entity":"users","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"deadline-withheld-user","matter":{"entity":"matters","id":"m1"},"responsible_user":{"entity":"users","withheld":true,"reason":"outside_scope"}}`,
		),
	}}))
	if !hasFinding(preview, "missing_dependency", "invoice_lines", "line-time") ||
		!hasFinding(preview, "missing_dependency", "invoice_lines", "line-expense") ||
		hasFinding(preview, "missing_dependency", "invoice_lines", "line-historical") ||
		hasFinding(preview, "missing_dependency", "invoice_lines", "line-withheld") ||
		!hasFinding(preview, "reconciliation_mismatch", "invoice_lines", "line-currency") ||
		!hasFinding(preview, "missing_dependency", "calendar_event_attendees", "attendee-missing") ||
		hasFinding(preview, "missing_dependency", "calendar_event_attendees", "attendee-resolved") ||
		!hasFinding(preview, "missing_dependency", "trust_replenishment_requests", "request-missing") ||
		hasFinding(preview, "missing_dependency", "trust_replenishment_requests", "request-resolved") ||
		!hasFinding(preview, "missing_dependency", "fee_agreements", "fee-missing") ||
		hasFinding(preview, "missing_dependency", "fee_agreements", "fee-resolved") ||
		!hasFinding(preview, "missing_dependency", "fee_agreements", "fee-missing-signed-file") ||
		hasFinding(preview, "missing_dependency", "fee_agreements", "fee-withheld-signed-file") ||
		!hasFinding(preview, "invalid_dependency", "payment_allocations", "cycle-a") ||
		!hasFinding(preview, "invalid_dependency", "payment_allocations", "cycle-b") ||
		!hasFinding(preview, "missing_dependency", "deadlines", "deadline-missing") ||
		hasFinding(preview, "missing_dependency", "deadlines", "deadline-resolved") ||
		!hasFinding(preview, "missing_dependency", "deadlines", "deadline-missing-user") ||
		!hasFinding(preview, "missing_dependency", "deadlines", "deadline-done-missing") ||
		!hasFinding(preview, "withheld_required_reference", "deadlines", "deadline-waived-withheld") ||
		hasFinding(preview, "missing_dependency", "deadlines", "deadline-waived-withheld") ||
		!hasFinding(preview, "withheld_required_reference", "deadlines", "deadline-withheld-user") ||
		hasFinding(preview, "missing_dependency", "deadlines", "deadline-withheld-user") {
		t.Fatalf("held relationships were checked incorrectly: %+v", preview.Findings)
	}
}

func TestWithheldPaymentReferencesPreserveKnownMismatch(t *testing.T) {
	for _, ownership := range []string{
		`"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","withheld":true,"reason":"outside_scope"}`,
		`"matter":{"entity":"matters","withheld":true,"reason":"outside_scope"},"contact":{"entity":"contacts","id":"c1"}`,
	} {
		for _, total := range []string{"100", "200"} {
			t.Run(total, func(t *testing.T) {
				preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
					"contacts":            jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
					"matters":             jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
					"invoices":            jsonl(`{"id":"i1","matter":{"entity":"matters","id":"m1"},"number":"1","issued_on":"2026-01-01","currency":"USD"}`),
					"payments":            jsonl(fmt.Sprintf(`{"id":"p1",%s,"amount":{"minor_units":%q,"currency":"USD"}}`, ownership, total)),
					"payment_allocations": jsonl(`{"id":"a1","payment":{"entity":"payments","id":"p1"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"minor_units":"100","currency":"USD"}}`),
				}}))
				if !hasFinding(preview, "withheld_required_reference", "payments", "p1") ||
					hasFinding(preview, "reconciliation_mismatch", "payments", "p1") != (total == "200") {
					t.Fatalf("unexpected findings for withheld payer with total %s: %+v", total, preview.Findings)
				}
			})
		}
	}
}

func TestWithheldAllocationPaymentIdentityDoesNotBlockOtherPayments(t *testing.T) {
	for _, tc := range []struct {
		name, paymentRef, extra, invoiceCurrency string
		paymentMismatch, allocationMismatch      bool
	}{
		{"explicitly withheld", `{"entity":"payments","withheld":true,"reason":"outside_scope"}`, "", "USD", false, false},
		{"missing identity", `{"entity":"payments"}`, "", "USD", true, false},
		{"withheld alongside an unsupported field", `{"entity":"payments","withheld":true,"reason":"outside_scope"}`, `,"reversal_of":{"entity":"payment_allocations","id":"a0"}`, "USD", false, false},
		{"withheld with a known currency mismatch", `{"entity":"payments","withheld":true,"reason":"outside_scope"}`, "", "EUR", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
				"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
				"matters":  jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
				"invoices": jsonl(fmt.Sprintf(`{"id":"i1","matter":{"entity":"matters","id":"m1"},"number":"1","issued_on":"2026-01-01","currency":%q}`, tc.invoiceCurrency)),
				"payments": jsonl(`{"id":"p1","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","withheld":true,"reason":"outside_scope"},"partial":true}`),
				"payment_allocations": jsonl(
					`{"id":"a0","payment":{"entity":"payments","withheld":true,"reason":"outside_scope"},"invoice":{"entity":"invoices","withheld":true,"reason":"outside_scope"},"amount":{"minor_units":"100","currency":"USD"}}`,
					`{"id":"a1","payment":`+tc.paymentRef+`,"invoice":{"entity":"invoices","id":"i1"},"amount":{"minor_units":"100","currency":"USD"}`+tc.extra+`}`,
				),
			}}))
			if hasFinding(preview, "reconciliation_mismatch", "payments", "p1") != tc.paymentMismatch ||
				hasFinding(preview, "reconciliation_mismatch", "payment_allocations", "a1") != tc.allocationMismatch {
				t.Fatalf("unexpected findings for payment with separate allocation: %+v", preview.Findings)
			}
		})
	}
}

func TestHeldDependenciesPreserveKnownPaymentTotals(t *testing.T) {
	for _, tc := range []struct {
		name, payerExtra, invoiceExtra, invoiceCurrency, total, paymentExtra, allocationExtra string
		mismatch                                                                              bool
	}{
		{"held payer with a mismatch", `,"ssn":"unsupported"`, "", "USD", "200", "", "", true},
		{"held payer with matching totals", `,"ssn":"unsupported"`, "", "USD", "100", "", "", false},
		{"held invoice with matching totals", "", `,"paid_to_date":"100"`, "USD", "100", "", "", false},
		{"held invoice with a mismatch", "", `,"paid_to_date":"100"`, "USD", "200", "", "", true},
		{"held invoice with a conflicting currency", "", `,"paid_to_date":"100"`, "EUR", "100", "", "", true},
		{"held payment with a mismatch", "", "", "USD", "200", `,"invoice":{"entity":"invoices","id":"i1"}`, "", true},
		{"held payment with matching totals", "", "", "USD", "100", `,"invoice":{"entity":"invoices","id":"i1"}`, "", false},
		{"invalid invoice date with a conflicting currency", "", "", "EUR", "100", "", "", true},
		{"withheld reversal with matching totals", "", "", "USD", "100", "", `,"reversal_of":{"entity":"payment_allocations","withheld":true,"reason":"outside_scope"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			date := "2026-01-01"
			if tc.name == "invalid invoice date with a conflicting currency" {
				date = "invalid"
			}
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
				"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`,
					`{"id":"payer","display_name":"Grace","kind":"person"`+tc.payerExtra+`}`),
				"matters":             jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
				"invoices":            jsonl(fmt.Sprintf(`{"id":"i1","matter":{"entity":"matters","id":"m1"},"number":"1","issued_on":%q,"currency":%q%s}`, date, tc.invoiceCurrency, tc.invoiceExtra)),
				"payments":            jsonl(fmt.Sprintf(`{"id":"p1","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"payer"},"amount":{"minor_units":%q,"currency":"USD"}%s}`, tc.total, tc.paymentExtra)),
				"payment_allocations": jsonl(`{"id":"a1","payment":{"entity":"payments","id":"p1"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"minor_units":"100","currency":"USD"}` + tc.allocationExtra + `}`),
			}}))
			if hasFinding(preview, "reconciliation_mismatch", "payments", "p1") != tc.mismatch ||
				findRecord(t, preview, "payments", "p1").Disposition != "held" {
				t.Fatalf("unexpected payment findings: %+v", preview.Findings)
			}
		})
	}
}

func TestTrustDepositPaymentDoesNotRequireInvoiceAllocations(t *testing.T) {
	const deposit = `,"trust_entry":{"entity":"trust_ledger","id":"entry-1"},"destination":"trust"`
	for _, tc := range []struct {
		name, matter, client, total, extra string
		mismatch                           bool
	}{
		{"matching trust deposit", "m1", "c1", "100", deposit, false},
		{"matching effective date", "m1", "c1", "100", deposit + `,"status":"completed","effective_date":"2026-01-01"`, false},
		{"different effective date", "m1", "c1", "100", deposit + `,"status":"completed","effective_date":"2026-01-02"`, true},
		{"different amount", "m1", "c1", "200", deposit, true},
		{"different payer", "m1", "c2", "100", deposit, true},
		{"different matter", "m2", "c1", "100", deposit, true},
		{"withheld trust deposit", "m1", "c1", "100", `,"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"},"destination":"trust"`, false},
		{"pending without allocations", "m1", "c1", "100", `,"status":"pending"`, false},
		{"failed without allocations", "m1", "c1", "100", `,"status":"failed"`, false},
		{"transfer referencing a deposit", "m1", "c1", "100", `,"trust_entry":{"entity":"trust_ledger","id":"entry-1"},"destination":"operating","method":"internal_transfer","status":"completed"`, true},
		{"operating payment with conflicting unapplied currency", "m1", "c1", "100", `,"destination":"operating","unapplied":{"minor_units":"100","currency":"EUR"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
				"contacts":       jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`, `{"id":"c2","display_name":"Grace","kind":"person"}`),
				"matters":        jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`, `{"id":"m2","title":"Other synthetic matter","client":{"entity":"contacts","id":"c1"}}`),
				"users":          jsonl(`{"id":"user-1"}`),
				"trust_accounts": jsonl(`{"id":"trust-1","name":"IOLTA","currency":"USD"}`),
				"trust_ledger":   jsonl(`{"id":"entry-1","account":{"entity":"trust_accounts","id":"trust-1"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","id":"user-1"},"amount":{"minor_units":"100","currency":"USD"},"effective_date":"2026-01-01","kind":"deposit"}`),
				"payments":       jsonl(fmt.Sprintf(`{"id":"p1","matter":{"entity":"matters","id":%q},"contact":{"entity":"contacts","id":%q},"amount":{"minor_units":%q,"currency":"USD"}%s}`, tc.matter, tc.client, tc.total, tc.extra)),
			}}))
			if hasFinding(preview, "reconciliation_mismatch", "payments", "p1") != tc.mismatch {
				t.Fatalf("unexpected reconciliation at %s minor units: %+v", tc.total, preview.Findings)
			}
		})
	}
}

func TestTimerAndOperatingPaymentIntegrity(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"users":    jsonl(`{"id":"user-1"}`),
		"timers": jsonl(
			`{"id":"timer-missing","user":{"entity":"users","id":"missing"}}`,
			`{"id":"timer-resolved","user":{"entity":"users","id":"user-1"},"matter":null}`,
			`{"id":"timer-unknown-activity","user":{"entity":"users","id":"user-1"},"activity_type":{"entity":"activity_types","id":"missing"}}`,
			`{"id":"timer-stopped","stopped_at":"2026-01-01T01:00:00Z","user":{"entity":"users","id":"user-1"},"matter":null}`,
		),
		"invoices": jsonl(`{"id":"i1","matter":{"entity":"matters","id":"m1"},"number":"1","issued_on":"2026-01-01","currency":"USD"}`),
		"payments": jsonl(
			`{"id":"trust-missing-ledger","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"status":"completed","destination":"trust","partial":true}`,
			`{"id":"trust-withheld-ledger","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"status":"completed","destination":"trust","partial":true,"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"contact-only","matter":null,"contact":{"entity":"contacts","id":"c1"},"status":"completed","destination":"operating","amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"transfer","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i1"},"status":"completed","method":"internal_transfer","destination":"operating","amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"reversed-transfer","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i1"},"status":"reversed","method":"internal_transfer","destination":"operating","amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"synced-non-flat-fee","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i1"},"status":"reversed","method":"internal_transfer","destination":"operating","trust_synced":true,"amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"unallocated","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"status":"completed","destination":"operating","amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"excess","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"status":"completed","destination":"operating","unapplied_cents":"50","amount":{"minor_units":"150","currency":"USD"}}`,
		),
		"payment_allocations": jsonl(
			`{"id":"applied-transfer","payment":{"entity":"payments","id":"transfer"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"applied-reversed-transfer","payment":{"entity":"payments","id":"reversed-transfer"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"applied-excess","payment":{"entity":"payments","id":"excess"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"minor_units":"100","currency":"USD"}}`,
		),
	}}))
	if !hasFinding(preview, "missing_dependency", "timers", "timer-missing") ||
		hasFinding(preview, "missing_dependency", "timers", "timer-resolved") ||
		!hasFinding(preview, "missing_dependency", "timers", "timer-unknown-activity") ||
		!hasFinding(preview, "missing_dependency", "timers", "timer-stopped") ||
		!hasFinding(preview, "missing_dependency", "payments", "trust-missing-ledger") ||
		hasFinding(preview, "missing_dependency", "payments", "trust-withheld-ledger") ||
		hasFinding(preview, "missing_dependency", "payments", "contact-only") ||
		!hasFinding(preview, "missing_dependency", "payments", "synced-non-flat-fee") ||
		hasFinding(preview, "reconciliation_mismatch", "payments", "contact-only") ||
		!hasFinding(preview, "missing_dependency", "payments", "reversed-transfer") ||
		!hasFinding(preview, "missing_dependency", "payments", "transfer") ||
		hasFinding(preview, "reconciliation_mismatch", "payments", "unallocated") ||
		hasFinding(preview, "reconciliation_mismatch", "payments", "excess") {
		t.Fatalf("unexpected timer and payment findings: %+v", preview.Findings)
	}
}

func TestConflictReviewAndTrustRefundIntegrity(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":         jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`, `{"id":"c2","display_name":"Grace","kind":"person"}`),
		"matters":          jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"users":            jsonl(`{"id":"user-1"}`),
		"conflict_records": jsonl(`{"id":"conflict-1"}`),
		"conflict_reviews": jsonl(
			`{"id":"review-missing","matter":{"entity":"matters","id":"missing"},"conflict_record":{"entity":"conflict_records","id":"conflict-1"},"decided_by":{"entity":"users","id":"user-1"}}`,
			`{"id":"review-resolved","matter":{"entity":"matters","id":"m1"},"conflict_record":{"entity":"conflict_records","id":"conflict-1"},"decided_by":{"entity":"users","id":"user-1"}}`,
			`{"id":"review-no-subject","matter":{"entity":"matters","id":"m1"},"conflict_record":null,"decided_by":{"entity":"users","id":"user-1"}}`,
			`{"id":"review-contact","matter":{"entity":"matters","id":"m1"},"conflict_record":null,"contact":{"entity":"contacts","id":"c1"},"decided_by":{"entity":"users","id":"user-1"}}`,
		),
		"trust_accounts": jsonl(`{"id":"trust-1","name":"IOLTA","currency":"USD"}`),
		"trust_ledger": jsonl(
			`{"id":"deposit-1","kind":"deposit","account":{"entity":"trust_accounts","id":"trust-1"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","id":"user-1"},"effective_date":"2026-01-01","amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"refund-other","kind":"refund","account":{"entity":"trust_accounts","id":"trust-1"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c2"},"user":{"entity":"users","id":"user-1"},"effective_date":"2026-01-01","amount":{"currency":"USD","minor_units":"-100"}}`,
			`{"id":"reversal-short","kind":"reversal","reversal_of":{"entity":"trust_ledger","id":"deposit-1"},"account":{"entity":"trust_accounts","id":"trust-1"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","id":"user-1"},"effective_date":"2026-01-01","amount":{"currency":"USD","minor_units":"-50"}}`,
		),
		"payments": jsonl(`{"id":"p1","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"},"destination":"trust","amount":{"minor_units":"100","currency":"USD"}}`),
		"payment_refunds": jsonl(
			`{"id":"refund-other-owner","payment":{"entity":"payments","id":"p1"},"status":"completed","trust_entry":{"entity":"trust_ledger","id":"refund-other"}}`,
			`{"id":"refund-deposit","payment":{"entity":"payments","id":"p1"},"status":"completed","trust_entry":{"entity":"trust_ledger","id":"deposit-1"}}`,
			`{"id":"refund-missing","payment":{"entity":"payments","id":"p1"},"status":"completed","trust_entry":null}`,
			`{"id":"refund-withheld","payment":{"entity":"payments","id":"p1"},"status":"completed","trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"refund-pending","payment":{"entity":"payments","id":"p1"},"status":"pending"}`,
		),
	}}))
	if !hasFinding(preview, "missing_dependency", "conflict_reviews", "review-missing") ||
		hasFinding(preview, "missing_dependency", "conflict_reviews", "review-resolved") ||
		!hasFinding(preview, "missing_dependency", "conflict_reviews", "review-no-subject") ||
		hasFinding(preview, "missing_dependency", "conflict_reviews", "review-contact") ||
		!hasFinding(preview, "invalid_dependency", "payment_refunds", "refund-other-owner") ||
		!hasFinding(preview, "invalid_dependency", "trust_ledger", "reversal-short") ||
		!hasFinding(preview, "invalid_dependency", "payment_refunds", "refund-deposit") ||
		!hasFinding(preview, "missing_dependency", "payment_refunds", "refund-missing") ||
		hasFinding(preview, "missing_dependency", "payment_refunds", "refund-withheld") ||
		hasFinding(preview, "missing_dependency", "payment_refunds", "refund-pending") {
		t.Fatalf("unexpected findings: %+v", preview.Findings)
	}
}

func TestHeldContactChannelsAndTrustReconciliationsCheckReferences(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":          jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"contact_emails":    jsonl(`{"id":"email-missing","contact":{"entity":"contacts","id":"missing"}}`),
		"contact_phones":    jsonl(`{"id":"phone-missing","contact":{"entity":"contacts","id":"missing"}}`),
		"contact_addresses": jsonl(`{"id":"address-resolved","contact":{"entity":"contacts","id":"c1"}}`),
		"contact_tags":      jsonl(`{"id":"tag-missing","contact":{"entity":"contacts","id":"missing"}}`),
		"payment_plans":     jsonl(`{"id":"plan-1","processor":"lawpay","matter":{"entity":"matters","withheld":true,"reason":"outside_scope"},"payer_contact":{"entity":"contacts","id":"c1"}}`),
		"payment_plan_occurrences": jsonl(
			`{"id":"occurrence-missing","plan":{"entity":"payment_plans","id":"missing"}}`,
			`{"id":"paid-no-payment","status":"paid","plan":{"entity":"payment_plans","id":"plan-1"}}`,
			`{"id":"wrong-processor","status":"pending","processor":"another-processor","plan":{"entity":"payment_plans","id":"plan-1"}}`,
			`{"id":"taken-withheld-payment","status":"taken","plan":{"entity":"payment_plans","id":"plan-1"},"payment":{"entity":"payments","withheld":true,"reason":"outside_scope"}}`,
		),
		"trust_accounts": jsonl(`{"id":"account-1","name":"IOLTA","currency":"USD"}`),
		"trust_reconciliation_signoffs": jsonl(
			`{"id":"signoff-missing","reconciliation":{"entity":"trust_reconciliations","id":"missing"},"account":{"entity":"trust_accounts","id":"missing"}}`,
			`{"id":"signoff-no-report","action":"signoff","reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"account":{"entity":"trust_accounts","id":"account-1"}}`,
			`{"id":"signoff-unknown-action","action":"unknown","reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"account":{"entity":"trust_accounts","id":"account-1"}}`,
			`{"id":"signoff-withheld-report","action":"signoff","reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"account":{"entity":"trust_accounts","id":"account-1"},"report_file":{"withheld":"outside_scope"},"report_version":{"withheld":"outside_scope"}}`,
			`{"id":"signoff-missing-signer","action":"signoff","reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"account":{"entity":"trust_accounts","id":"account-1"},"report_file":{"withheld":"outside_scope"},"report_version":{"withheld":"outside_scope"},"signed_by":{"entity":"users","id":"missing-signer"}}`,
			`{"id":"reopen-no-evidence","action":"reopen","reconciliation":{"entity":"trust_reconciliations","id":"recon-1"},"account":{"entity":"trust_accounts","id":"account-1"}}`,
		),
		"payment_plan_invoices": jsonl(`{"id":"plan-invoice","plan":{"entity":"payment_plans","id":"missing"},"invoice":{"entity":"invoices","id":"missing"}}`),
		"trust_flag_parts":      jsonl(`{"id":"flag-part","flag":{"entity":"trust_flags","id":"missing"},"matter":{"entity":"matters","id":"missing"}}`),
		"trust_reconciliations": jsonl(
			`{"id":"recon-missing","account":{"entity":"trust_accounts","id":"missing"}}`,
			fmt.Sprintf(`{"id":"recon-invalid-date","account":{"entity":"trust_accounts","id":"account-1"},"statement_on":%q}`, strings.Repeat("1", 1<<10)),
			`{"id":"recon-1","account":{"entity":"trust_accounts","id":"account-1"}}`,
		),
	}}))
	if !hasFinding(preview, "missing_dependency", "contact_emails", "email-missing") ||
		!hasFinding(preview, "missing_dependency", "contact_phones", "phone-missing") ||
		hasFinding(preview, "missing_dependency", "contact_addresses", "address-resolved") ||
		!hasFinding(preview, "missing_dependency", "contact_tags", "tag-missing") ||
		!hasFinding(preview, "missing_dependency", "payment_plan_occurrences", "paid-no-payment") ||
		!hasFinding(preview, "invalid_dependency", "payment_plan_occurrences", "wrong-processor") ||
		hasFinding(preview, "missing_dependency", "payment_plan_occurrences", "taken-withheld-payment") ||
		!hasFinding(preview, "missing_dependency", "payment_plan_occurrences", "occurrence-missing") ||
		!hasFinding(preview, "missing_dependency", "trust_reconciliation_signoffs", "signoff-no-report") ||
		!hasFinding(preview, "missing_dependency", "trust_reconciliation_signoffs", "signoff-unknown-action") ||
		!hasFinding(preview, "missing_dependency", "trust_reconciliation_signoffs", "reopen-no-evidence") ||
		hasFinding(preview, "missing_dependency", "trust_reconciliation_signoffs", "signoff-withheld-report") ||
		!hasFinding(preview, "missing_dependency", "trust_reconciliation_signoffs", "signoff-missing") ||
		!hasFinding(preview, "missing_dependency", "trust_reconciliation_signoffs", "signoff-missing-signer") ||
		!hasFinding(preview, "invalid_statement_date", "trust_reconciliations", "recon-invalid-date") ||
		hasFinding(preview, "missing_dependency", "trust_reconciliations", "recon-invalid-date") ||
		!hasFinding(preview, "missing_dependency", "payment_plan_invoices", "plan-invoice") ||
		!hasFinding(preview, "missing_dependency", "trust_flag_parts", "flag-part") ||
		!hasFinding(preview, "missing_dependency", "trust_reconciliations", "recon-missing") {
		t.Fatalf("unexpected contact channel and trust findings: %+v", preview.Findings)
	}
}

func TestHeldPaymentMetadataCountsAgainstProjectionBudget(t *testing.T) {
	store := NewStore()
	store.maxProjectionBytes = 300
	line := fmt.Sprintf(`{"id":"p1","status":%q,"matter":{"entity":"matters","id":"missing"},"contact":{"entity":"contacts","id":"missing"}}`, strings.Repeat("x", 500))
	raw := buildArchive(t, archiveOptions{streams: map[string]string{"payments": jsonl(line)}})
	if _, err := stage(t, store, raw); err == nil || !strings.Contains(err.Error(), "projection limit") {
		t.Fatalf("expected held metadata to exceed projection budget, got %v", err)
	}
}

func TestReversedTrustAndDirectInvoicePaymentIntegrity(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"users":    jsonl(`{"id":"u1"}`),
		"matters":  jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices": jsonl(
			`{"id":"i1","number":"1001","issued_on":"2026-01-01","currency":"USD","matter":{"entity":"matters","id":"m1"}}`,
			`{"id":"i2","number":"1002","issued_on":"2026-01-01","currency":"EUR","matter":{"entity":"matters","id":"m1"}}`,
		),
		"trust_ledger": jsonl(
			`{"id":"deposit","kind":"deposit","account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","id":"u1"},"effective_date":"2026-01-01","amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"transfer","kind":"transfer_to_operating","account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","id":"u1"},"effective_date":"2026-01-01","amount":{"currency":"USD","minor_units":"-100"}}`,
			`{"id":"reversal","kind":"reversal","reversal_of":{"entity":"trust_ledger","id":"deposit"},"account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","id":"u1"},"effective_date":"2026-01-02","amount":{"currency":"EUR","minor_units":"-100"}}`,
		),
		"payments": jsonl(
			`{"id":"reversed","status":"reversed","destination":"trust","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"reversal_entry":{"entity":"trust_ledger","id":"deposit"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"reversed-synced","status":"reversed","destination":"trust","trust_synced":true,"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"transfer-mismatch","status":"completed","destination":"operating","method":"internal_transfer","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"transfer"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"currency":"USD","minor_units":"50"}}`,
			`{"id":"transfer-missing-invoice","status":"completed","destination":"operating","method":"internal_transfer","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"trust-wrong-kind","status":"completed","destination":"trust","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"transfer"},"partial":true}`,
			`{"id":"transfer-withheld-invoice","status":"completed","destination":"operating","method":"internal_transfer","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"transfer"},"invoice":{"entity":"invoices","withheld":true,"reason":"outside_scope"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"trust-allocated","status":"completed","destination":"trust","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"direct","status":"completed","destination":"operating","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"direct-with-allocations","status":"completed","destination":"operating","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i2"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"direct-unapplied-excess","status":"completed","destination":"operating","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"currency":"USD","minor_units":"100"},"unapplied":{"currency":"USD","minor_units":"200"}}`,
		),
		"payment_allocations": jsonl(
			`{"id":"alloc-deposit","payment":{"entity":"payments","id":"trust-allocated"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"alloc-direct","payment":{"entity":"payments","id":"direct-with-allocations"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"currency":"USD","minor_units":"100"}}`,
		),
	}}))
	if !hasFinding(preview, "invalid_dependency", "payments", "reversed") ||
		!hasFinding(preview, "missing_dependency", "payments", "reversed-synced") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "trust-allocated") ||
		!hasFinding(preview, "missing_dependency", "payments", "transfer-missing-invoice") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "trust-wrong-kind") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "transfer-mismatch") ||
		hasFinding(preview, "reconciliation_mismatch", "payments", "transfer-withheld-invoice") ||
		!hasFinding(preview, "invalid_dependency", "trust_ledger", "reversal") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "direct-with-allocations") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "direct-unapplied-excess") ||
		hasFinding(preview, "reconciliation_mismatch", "payments", "direct") {
		t.Fatalf("unexpected reversal and direct payment findings: %+v", preview.Findings)
	}
}

func TestHeldBankLedgerAndQuarantineReferences(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"trust_accounts":         jsonl(`{"id":"account-1","name":"IOLTA","currency":"USD"}`, `{"id":"account-2","name":"Second IOLTA","currency":"USD"}`),
		"trust_ledger_details":   jsonl(`{"id":"detail","trust_entry":{"entity":"trust_ledger","id":"missing"}}`),
		"bank_statement_imports": jsonl(`{"id":"statement","account":{"entity":"trust_accounts","id":"account-1"}}`),
		"bank_statement_lines": jsonl(
			`{"id":"line","account":{"entity":"trust_accounts","id":"account-1"},"import":{"entity":"bank_statement_imports","id":"statement"}}`,
			`{"id":"counterpart","account":{"entity":"trust_accounts","id":"account-1"},"import":{"entity":"bank_statement_imports","id":"statement"}}`,
			`{"id":"orphan","account":{"entity":"trust_accounts","id":"account-1"},"import":{"entity":"bank_statement_imports","id":"missing"}}`,
			`{"id":"other-account","account":{"entity":"trust_accounts","id":"account-2"},"import":{"entity":"bank_statement_imports","id":"statement"}}`,
		),
		"trust_matches": jsonl(
			`{"id":"missing-ledger","action":"match","account":{"entity":"trust_accounts","id":"account-1"},"ledger":{"entity":"trust_ledger","id":"missing"}}`,
			`{"id":"missing-line","action":"match","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"missing"}}`,
			`{"id":"two-members","action":"match","account":{"entity":"trust_accounts","id":"account-1"},"ledger":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"unmatch-member","action":"unmatch","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"orphan-unmatch","action":"unmatch","group_id":"missing-group","account":{"entity":"trust_accounts","id":"account-1"}}`,
			`{"id":"match","action":"match","group_id":"matched-group","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"match-counterpart","action":"match","group_id":"matched-group","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"counterpart"}}`,
			`{"id":"incomplete-match","action":"match","group_id":"incomplete-group","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"duplicate-member","action":"match","group_id":"incomplete-group","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"incomplete-unmatch","action":"unmatch","group_id":"incomplete-group","account":{"entity":"trust_accounts","id":"account-1"}}`,
			`{"id":"duplicate-line-a","action":"match","group_id":"duplicates","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"duplicate-line-b","action":"match","group_id":"duplicates","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"distinct-line","action":"match","group_id":"duplicates","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"counterpart"}}`,
			`{"id":"duplicate-unmatch-a","action":"unmatch","group_id":"withheld-account-group","account":{"entity":"trust_accounts","id":"account-1"}}`,
			`{"id":"unmatch","action":"unmatch","group_id":"matched-group","account":{"entity":"trust_accounts","id":"account-1"}}`,
			`{"id":"match-no-group","action":"match","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"match-withheld-account","action":"match","group_id":"withheld-account-group","account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"match-withheld-member","action":"match","group_id":"withheld-account-group","account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"},"ledger":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"mixed-1","action":"match","group_id":"mixed","account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"mixed-2","action":"match","group_id":"mixed","account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"},"bank_line":{"entity":"bank_statement_lines","id":"other-account"}}`,
			`{"id":"unmatch-withheld-account","action":"unmatch","group_id":"withheld-account-group","account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"cross-group-line","action":"match","group_id":"cross-group","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"line"}}`,
			`{"id":"cross-group-counterpart","action":"match","group_id":"cross-group","account":{"entity":"trust_accounts","id":"account-1"},"bank_line":{"entity":"bank_statement_lines","id":"counterpart"}}`,
			`{"id":"cross-account-unmatch","action":"unmatch","group_id":"cross-group","account":{"entity":"trust_accounts","id":"account-2"}}`,
		),
		"trust_evergreen":       jsonl(`{"id":"evergreen","matter":{"entity":"matters","id":"missing"}}`),
		"bank_csv_mappings":     jsonl(`{"id":"mapping","account":{"entity":"trust_accounts","id":"missing"}}`),
		"file_quarantine_marks": jsonl(`{"id":"mark","file_version":{"entity":"file_versions","id":"missing"}}`),
	}}))
	if !hasFinding(preview, "missing_dependency", "trust_ledger_details", "detail") ||
		!hasFinding(preview, "missing_dependency", "bank_statement_lines", "orphan") ||
		!hasFinding(preview, "invalid_dependency", "bank_statement_lines", "other-account") ||
		!hasFinding(preview, "missing_dependency", "trust_matches", "missing-ledger") ||
		!hasFinding(preview, "missing_dependency", "trust_matches", "missing-line") ||
		!hasFinding(preview, "missing_dependency", "trust_matches", "two-members") ||
		!hasFinding(preview, "missing_dependency", "trust_matches", "unmatch-member") ||
		!hasFinding(preview, "missing_dependency", "trust_matches", "orphan-unmatch") ||
		!hasFinding(preview, "invalid_dependency", "trust_matches", "cross-account-unmatch") ||
		hasFinding(preview, "missing_dependency", "trust_matches", "unmatch") ||
		!hasFinding(preview, "invalid_dependency", "trust_matches", "incomplete-match") ||
		!hasFinding(preview, "invalid_dependency", "trust_matches", "incomplete-unmatch") ||
		!hasFinding(preview, "invalid_dependency", "trust_matches", "mixed-1") ||
		!hasFinding(preview, "invalid_dependency", "trust_matches", "mixed-2") ||
		!hasFinding(preview, "missing_dependency", "trust_matches", "match-no-group") ||
		!hasFinding(preview, "invalid_dependency", "trust_matches", "unmatch-withheld-account") ||
		!hasFinding(preview, "invalid_dependency", "trust_matches", "duplicate-unmatch-a") ||
		!hasFinding(preview, "invalid_dependency", "trust_matches", "duplicate-line-a") ||
		hasFinding(preview, "missing_dependency", "bank_statement_lines", "line") ||
		!hasFinding(preview, "missing_dependency", "trust_evergreen", "evergreen") ||
		!hasFinding(preview, "missing_dependency", "bank_csv_mappings", "mapping") ||
		!hasFinding(preview, "missing_dependency", "file_quarantine_marks", "mark") {
		t.Fatalf("unexpected bank, ledger and quarantine findings: %+v", preview.Findings)
	}
}

func TestTrustPaymentsValidateKnownLinksWithPartialEvidence(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`, `{"id":"c2","display_name":"Bea","kind":"person"}`),
		"users":    jsonl(`{"id":"u1"}`),
		"matters": jsonl(
			`{"id":"m1","title":"First","client":{"entity":"contacts","id":"c1"}}`,
			`{"id":"m2","title":"Second","client":{"entity":"contacts","id":"c2"}}`,
		),
		"invoices":       jsonl(`{"id":"i2","number":"1002","issued_on":"2026-01-01","currency":"USD","matter":{"entity":"matters","id":"m2"}}`),
		"trust_accounts": jsonl(`{"id":"a1","name":"First IOLTA","currency":"USD"}`, `{"id":"a2","name":"Second IOLTA","currency":"USD"}`),
		"trust_ledger": jsonl(
			`{"id":"deposit","kind":"deposit","account":{"entity":"trust_accounts","id":"a1"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","id":"u1"},"effective_date":"2026-01-01","amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"reversal","kind":"reversal","reversal_of":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"},"account":{"entity":"trust_accounts","id":"a2"},"matter":{"entity":"matters","id":"m2"},"client":{"entity":"contacts","id":"c2"},"user":{"entity":"users","id":"u1"},"effective_date":"2026-01-02","amount":{"currency":"USD","minor_units":"-100"}}`,
		),
		"payments": jsonl(
			`{"id":"missing-account","status":"completed","destination":"trust","trust_account":{"entity":"trust_accounts","id":"missing"},"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"wrong-account","status":"completed","destination":"trust","account":{"entity":"trust_accounts","id":"a2"},"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"wrong-reversal","status":"reversed","destination":"trust","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"},"reversal_entry":{"entity":"trust_ledger","id":"reversal"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"partial-deposit","status":"completed","destination":"trust","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"partial":true}`,
			`{"id":"malformed-money","status":"completed","destination":"trust","matter":{"entity":"matters","id":"m2"},"contact":{"entity":"contacts","id":"c2"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"amount":{"currency":"USD","minor_units":"invalid"}}`,
			`{"id":"reversal-other-deposit","status":"reversed","destination":"trust","matter":{"entity":"matters","id":"m2"},"contact":{"entity":"contacts","id":"c2"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"reversal_entry":{"entity":"trust_ledger","id":"reversal"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"pending-missing-account","status":"pending","destination":"trust","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"reversal-wrong-amount","status":"reversed","destination":"trust","matter":{"entity":"matters","id":"m2"},"contact":{"entity":"contacts","id":"c2"},"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"},"reversal_entry":{"entity":"trust_ledger","id":"reversal"},"amount":{"currency":"USD","minor_units":"50"}}`,
			`{"id":"transfer-wrong-reversal","status":"reversed","method":"internal_transfer","destination":"operating","matter":{"entity":"matters","id":"m2"},"contact":{"entity":"contacts","id":"c2"},"invoice":{"entity":"invoices","id":"i2"},"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"},"reversal_entry":{"entity":"trust_ledger","id":"reversal"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"cash-reversal-without-original","status":"reversed","method":"cash","destination":"operating","matter":{"entity":"matters","id":"m2"},"contact":{"entity":"contacts","id":"c2"},"reversal_entry":{"entity":"trust_ledger","id":"reversal"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"operating-deposit","status":"completed","method":"cash","destination":"operating","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"missing-request","status":"completed","destination":"trust","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"deposit"},"replenishment_request":{"entity":"trust_replenishment_requests","id":"missing"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"withheld-plan","status":"completed","destination":"operating","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"payment_plan":{"withheld":"outside_scope"},"amount":{"currency":"USD","minor_units":"100"}}`,
		),
		"payment_allocations": jsonl(`{"id":"allocation","payment":{"entity":"payments","id":"partial-deposit"},"invoice":{"entity":"invoices","id":"i2"},"amount":{"currency":"USD","minor_units":"100"}}`),
	}}))
	if !hasFinding(preview, "missing_dependency", "payments", "missing-account") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "wrong-account") ||
		!hasFinding(preview, "invalid_dependency", "payments", "wrong-reversal") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "malformed-money") ||
		!hasFinding(preview, "invalid_dependency", "payments", "reversal-other-deposit") ||
		!hasFinding(preview, "missing_dependency", "payments", "pending-missing-account") ||
		!hasFinding(preview, "invalid_dependency", "payments", "reversal-wrong-amount") ||
		!hasFinding(preview, "invalid_dependency", "payments", "transfer-wrong-reversal") ||
		!hasFinding(preview, "missing_dependency", "payments", "cash-reversal-without-original") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "operating-deposit") ||
		!hasFinding(preview, "missing_dependency", "payments", "missing-request") ||
		hasFinding(preview, "missing_dependency", "payments", "withheld-plan") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "partial-deposit") {
		t.Fatalf("unexpected trust payment findings: %+v", preview.Findings)
	}
}

func TestHeldDocTenderRecordsCheckFileReferences(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"doc_tender_results":       jsonl(`{"id":"result","file_version":{"entity":"file_versions","withheld":true,"reason":"outside_scope"},"file":{"entity":"files","id":"missing-file"},"markdown_rendition":{"entity":"file_renditions","id":"missing-markdown"}}`),
		"doc_tender_exceptions":    jsonl(`{"id":"exception","file":{"entity":"files","id":"missing-file"}}`),
		"doc_tender_groups":        jsonl(`{"id":"group","output_file":{"entity":"files","id":"missing-output"}}`),
		"doc_tender_group_members": jsonl(`{"id":"member","group":{"entity":"doc_tender_groups","id":"group"},"file":{"entity":"files","id":"missing-file"}}`),
		"doc_tender_units":         jsonl(`{"id":"unit","file_version":{"entity":"file_versions","id":"missing-version"}}`),
	}}))
	if !hasFinding(preview, "missing_dependency", "doc_tender_results", "result") ||
		!hasFinding(preview, "missing_dependency", "doc_tender_exceptions", "exception") ||
		!hasFinding(preview, "missing_dependency", "doc_tender_units", "unit") ||
		!hasFinding(preview, "missing_dependency", "doc_tender_groups", "group") ||
		!hasFinding(preview, "missing_dependency", "doc_tender_group_members", "member") {
		t.Fatalf("missing Doc Tender references were ignored: %+v", preview.Findings)
	}
}

func TestBillingReferencesRejectOtherMatters(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters": jsonl(
			`{"id":"m1","title":"First","client":{"entity":"contacts","id":"c1"}}`,
			`{"id":"m2","title":"Second","client":{"entity":"contacts","id":"c1"}}`,
		),
		"invoices":                 jsonl(`{"id":"i1","number":"1001","issued_on":"2026-01-01","currency":"USD","matter":{"entity":"matters","id":"m1"}}`),
		"expenses":                 jsonl(`{"id":"expense-2","matter":{"entity":"matters","id":"m2"},"invoice":{"entity":"invoices","id":"i1"}}`),
		"invoice_lines":            jsonl(`{"id":"line-1","invoice":{"entity":"invoices","id":"i1"},"expense":{"entity":"expenses","id":"expense-2"},"description":"Charge","amount":{"currency":"USD","minor_units":"100"}}`),
		"time_entries":             jsonl(`{"id":"time-2","matter":{"entity":"matters","id":"m2"},"invoice":{"entity":"invoices","id":"i1"},"user":{"entity":"users","withheld":true,"reason":"outside_scope"}}`),
		"payment_plans":            jsonl(`{"id":"plan-2","matter":{"entity":"matters","id":"m2"},"payer_contact":{"entity":"contacts","id":"c1"}}`),
		"payment_plan_invoices":    jsonl(`{"id":"plan-invoice","plan":{"entity":"payment_plans","id":"plan-2"},"invoice":{"entity":"invoices","id":"i1"}}`),
		"files":                    jsonl(`{"id":"other-file","name":"Receipt","matter":{"entity":"matters","id":"m2"}}`),
		"fee_agreements":           jsonl(`{"id":"agreement","matter":{"entity":"matters","id":"m1"},"signed_file":{"entity":"files","id":"other-file"}}`),
		"payments":                 jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"amount":{"currency":"USD","minor_units":"100"}}`),
		"payment_plan_occurrences": jsonl(`{"id":"occurrence","status":"paid","plan":{"entity":"payment_plans","id":"plan-2"},"payment":{"entity":"payments","id":"payment-1"}}`),
	}}))
	if !hasFinding(preview, "invalid_dependency", "invoice_lines", "line-1") ||
		!hasFinding(preview, "invalid_dependency", "expenses", "expense-2") ||
		!hasFinding(preview, "invalid_dependency", "time_entries", "time-2") ||
		!hasFinding(preview, "invalid_dependency", "payment_plan_invoices", "plan-invoice") ||
		!hasFinding(preview, "invalid_dependency", "payment_plan_occurrences", "occurrence") ||
		!hasFinding(preview, "invalid_dependency", "fee_agreements", "agreement") {
		t.Fatalf("cross-matter references were not detected: %+v", preview.Findings)
	}
}

func TestDeclaredDocumentAndPaymentDependencies(t *testing.T) {
	streams := map[string]string{
		"contacts": jsonl(`{"id":"c1","kind":"person","full_name":"Synthetic Contact","archived":false}`),
		"matters": jsonl(
			`{"id":"m1","title":"First","client":{"entity":"contacts","id":"c1"}}`,
			`{"id":"m2","title":"Second","client":{"entity":"contacts","id":"c1"}}`,
		),
		"files":      jsonl(`{"id":"f1","name":"Synthetic","matter":{"entity":"matters","id":"m1"}}`),
		"file_links": jsonl(`{"id":"link","from_file":{"entity":"files","id":"f1"},"to_file":{"entity":"files","id":"f1"},"kind":"conversion_of"}`),
		"doc_tender_exceptions": jsonl(
			`{"id":"exception","status":"resolved","file":{"entity":"files","id":"f1"},"resolved_by":{"entity":"users","id":"missing-user"}}`,
			`{"id":"no-actor","status":"resolved","file":{"entity":"files","id":"f1"},"resolved_by":null}`,
			`{"id":"automatic","status":"resolved","file":{"entity":"files","id":"f1"},"resolution":"auto: provider recovered"}`,
		),
		"doc_tender_results": jsonl(
			`{"id":"result","file_version":{"entity":"file_versions","withheld":true,"reason":"outside_scope"},"matter":{"entity":"matters","id":"missing-matter"}}`,
			`{"id":"unknown-category","file_version":{"entity":"file_versions","withheld":true,"reason":"outside_scope"},"category":{"entity":"doc_categories","id":"missing"}}`,
			`{"id":"known-category","file_version":{"entity":"file_versions","withheld":true,"reason":"outside_scope"},"category":{"entity":"doc_categories","id":"report"}}`,
		),
		"doc_categories":               jsonl(`{"id":"report"}`),
		"payment_plans":                jsonl(`{"id":"plan","matter":{"entity":"matters","id":"m2"},"payer_contact":{"entity":"contacts","id":"c1"}}`),
		"trust_replenishment_requests": jsonl(`{"id":"request","matter":{"entity":"matters","id":"m2"},"client":{"entity":"contacts","id":"c1"}}`),
		"payments": jsonl(
			`{"id":"plan-payment","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"payment_plan":{"entity":"payment_plans","id":"plan"},"amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"trust-payment","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"replenishment_request":{"entity":"trust_replenishment_requests","id":"request"},"amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"operating-replenishment","status":"pending","destination":"operating","matter":{"entity":"matters","id":"m2"},"contact":{"entity":"contacts","id":"c1"},"replenishment_request":{"entity":"trust_replenishment_requests","id":"request"},"amount":{"minor_units":"100","currency":"USD"}}`,
		),
	}
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams}))
	for _, want := range []struct{ code, entity, id string }{
		{"invalid_dependency", "file_links", "link"},
		{"missing_dependency", "doc_tender_exceptions", "exception"},
		{"missing_dependency", "doc_tender_exceptions", "no-actor"},
		{"missing_dependency", "doc_tender_results", "result"},
		{"missing_dependency", "doc_tender_results", "unknown-category"},
		{"invalid_dependency", "payments", "plan-payment"},
		{"invalid_dependency", "payments", "trust-payment"},
		{"invalid_dependency", "payments", "operating-replenishment"},
	} {
		if !hasFinding(preview, want.code, want.entity, want.id) {
			t.Fatalf("missing finding %+v: %+v", want, preview.Findings)
		}
	}
	if hasFinding(preview, "missing_dependency", "doc_tender_results", "known-category") {
		t.Fatalf("an existing category was reported missing: %+v", preview.Findings)
	}
	if hasFinding(preview, "missing_dependency", "doc_tender_exceptions", "automatic") {
		t.Fatalf("an automatic resolution required a user: %+v", preview.Findings)
	}
}

func TestTrustEvidenceCannotBeReusedOrPredateItsDeposit(t *testing.T) {
	deposit := &decoded{entity: "trust_ledger", sourceID: "deposit", trustKind: "deposit", amount: "100", trustEffectiveDate: "2026-05-02"}
	reversal := &decoded{entity: "trust_ledger", sourceID: "reversal", amount: "-100", trustReversal: true,
		trustEffectiveDate: "2026-05-01", deps: []depRef{{"trust_ledger", "deposit"}}}
	first := &decoded{entity: "payments", sourceID: "first", paymentDestination: "trust", trustEntryID: "deposit"}
	second := &decoded{entity: "payments", sourceID: "second", paymentDestination: "trust", trustEntryID: "deposit"}
	open := map[string]*decoded{recordKey("trust_ledger", "deposit"): deposit, recordKey("payments", "first"): first}
	held := map[string]*decoded{recordKey("payments", "second"): second}
	markDuplicateBillingTrustEntries(open, held)
	if !invalidRequiredRelationship(first, open, held) || !invalidRequiredRelationship(second, open, held) {
		t.Fatal("shared trust deposit did not invalidate both payments")
	}
	operating := &decoded{entity: "payments", paymentDestination: "operating", paymentMethod: "cash",
		trustEntryID: "deposit", amount: "100", partial: true}
	if code, _ := paymentReason(context.Background(), operating, open, held, paymentAllocations{}); code != "reconciliation_mismatch" {
		t.Fatal("an operating payment with no explicit status accepted a trust deposit")
	}
	operating.paymentDestination = "trust"
	for _, status := range []string{"failed", "pending"} {
		operating.paymentStatus = status
		if code, _ := paymentReason(context.Background(), operating, open, held, paymentAllocations{}); code != "reconciliation_mismatch" {
			t.Fatalf("a %s payment accepted a posted trust deposit", status)
		}
	}
	if !invalidRequiredRelationship(reversal, open, held) {
		t.Fatal("reversal before its deposit passed")
	}
	firstRefund := &decoded{entity: "payment_refunds", refundStatus: "completed", trustEntryID: "refund"}
	secondRefund := &decoded{entity: "payment_refunds", refundStatus: "completed", trustEntryID: "refund"}
	markDuplicateBillingTrustEntries(map[string]*decoded{"first-refund": firstRefund, "second-refund": secondRefund}, nil)
	if !invalidRequiredRelationship(firstRefund, nil, nil) || !invalidRequiredRelationship(secondRefund, nil, nil) {
		t.Fatal("shared refund entry did not invalidate both refunds")
	}
	first.paymentStatus, second.paymentStatus = "reversed", "reversed"
	first.trustEntryID, second.trustEntryID = "original-first", "original-second"
	first.reversalEntryID, second.reversalEntryID = "same-reversal", "same-reversal"
	first.duplicateBillingTrustEntry, second.duplicateBillingTrustEntry = false, false
	markDuplicateBillingTrustEntries(open, held)
	if !first.duplicateBillingTrustEntry || !second.duplicateBillingTrustEntry {
		t.Fatal("shared reversal did not invalidate both payments")
	}
	reversal.trustEffectiveDate = deposit.trustEffectiveDate
	if invalidRequiredRelationship(reversal, open, held) {
		t.Fatal("same-day reversal failed")
	}
}

func TestCurrentVersionMustBeLatestIncludedVersion(t *testing.T) {
	firstNumber, latestNumber := uint64(1), uint64(2)
	file := &decoded{entity: "files", sourceID: "file", currentVersion: "first"}
	archive := parsedArchive{open: map[string]*decoded{
		recordKey("files", "file"):           file,
		recordKey("file_versions", "first"):  {entity: "file_versions", fileID: "file", versionNumber: &firstNumber, canonicalDoc: true},
		recordKey("file_versions", "latest"): {entity: "file_versions", fileID: "file", versionNumber: &latestNumber, canonicalDoc: true},
	}, held: make(map[string]*decoded)}
	archive.holdInconsistentDocumentVersions()
	preview := publicPreview(archive, nil, "inserted")
	if archive.held[recordKey("files", "file")] != file || !hasFinding(preview, "stale_current_version", "files", "file") ||
		file.brokenRef || hasFinding(preview, "missing_dependency", "files", "file") {
		t.Fatalf("stale current version was misclassified: %+v", preview.Findings)
	}
}

func TestDuplicateVersionNumbersBlockEvenWhenOriginalsAreWithheld(t *testing.T) {
	number := uint64(1)
	first := &decoded{entity: "file_versions", sourceID: "v1", fileID: "f1", versionNumber: &number, holdCode: "withheld_required_reference"}
	second := &decoded{entity: "file_versions", sourceID: "v2", fileID: "f1", versionNumber: &number, holdCode: "withheld_required_reference"}
	parsed := parsedArchive{held: map[string]*decoded{
		recordKey("file_versions", "v1"): first,
		recordKey("file_versions", "v2"): second,
	}}
	parsed.holdInconsistentDocumentVersions()
	for _, row := range []*decoded{first, second} {
		if !invalidRequiredRelationship(row, nil, parsed.held) {
			t.Fatalf("duplicate version number was masked by the withheld original on %s", row.sourceID)
		}
	}
}

func TestInvoiceSourceAndOperatingTransferEvidence(t *testing.T) {
	invoice := &decoded{entity: "invoices", sourceID: "invoice", matterID: "matter"}
	expense := &decoded{entity: "expenses", invoiceID: "other-invoice", matterID: "matter"}
	entry := &decoded{entity: "trust_ledger", trustKind: "withdrawal", amount: "-100", currency: "USD"}
	held := map[string]*decoded{
		recordKey("invoices", "invoice"):   invoice,
		recordKey("expenses", "expense"):   expense,
		recordKey("trust_ledger", "entry"): entry,
	}
	line := &decoded{entity: "invoice_lines", invoiceID: "invoice", deps: []depRef{{"expenses", "expense"}}}
	if !invalidRequiredRelationship(line, nil, held) {
		t.Fatal("accepted a source already on a different invoice")
	}
	invoice.invoiceStatus = "void"
	if invalidRequiredRelationship(line, nil, held) {
		t.Fatal("rejected a source reassigned after the old invoice was voided")
	}
	payment := &decoded{entity: "payments", paymentStatus: "completed", paymentDestination: "operating",
		paymentMethod: "cash", trustEntryID: "entry", invoiceID: "invoice", amount: "100", currency: "USD"}
	if code, _ := paymentReason(context.Background(), payment, nil, held, paymentAllocations{}); code != "reconciliation_mismatch" {
		t.Fatalf("accepted trust withdrawal as an operating payment: %q", code)
	}
	payment.paymentMethod, entry.trustKind = "internal_transfer", "transfer_to_operating"
	if code, _ := paymentReason(context.Background(), payment, nil, held, paymentAllocations{}); code != "" {
		t.Fatalf("rejected the operating payment's trust transfer: %q", code)
	}
}

func TestPartialArchiveDoesNotExcuseAnOrphanedUnmatch(t *testing.T) {
	orphan := &decoded{entity: "trust_matches", matchAction: "unmatch", matchGroupID: "missing", accountID: "a"}
	withheld := &decoded{entity: "trust_matches", matchAction: "unmatch", matchGroupWithheld: true, accountID: "a"}
	parsed := parsedArchive{completeness: "partial", held: map[string]*decoded{"orphan": orphan, "withheld": withheld}}
	parsed.requireOriginalMatchGroups()
	if !orphan.brokenRef || withheld.brokenRef {
		t.Fatalf("unexpected unmatch decisions: orphan=%t withheld=%t", orphan.brokenRef, withheld.brokenRef)
	}
}

func TestConflictAuditAndPlanPaymentReferences(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","kind":"person","full_name":"Synthetic Contact","archived":false}`),
		"matters":  jsonl(`{"id":"m1","title":"Synthetic matter","client":{"entity":"contacts","id":"c1"}}`),
		"core.conflict_audit_records": jsonl(
			`{"id":"audit","matter":{"entity":"matters","id":"missing"}}`,
			`{"id":"audit-contact","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"missing"}}`,
			`{"id":"audit-decider","matter":{"entity":"matters","id":"m1"},"contact_id":"c1","decided_by":"missing-user"}`,
			`{"id":"audit-unattributed","matter":{"entity":"matters","id":"m1"},"contact_id":"c1"}`,
		),
		"payment_plans": jsonl(`{"id":"plan","destination":"operating","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"},"down_payment":{"entity":"payments","id":"failed"}}`),
		"fee_items":     jsonl(`{"id":"fee","practice_area":{"entity":"practice_areas","id":"missing-area"}}`),
		"payments": jsonl(
			`{"id":"no-matter","destination":"operating","status":"completed","contact":{"entity":"contacts","id":"c1"},"payment_plan":{"entity":"payment_plans","id":"plan"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"failed","destination":"operating","status":"failed","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"payment_plan":{"entity":"payment_plans","id":"plan"},"amount":{"currency":"USD","minor_units":"100"}}`,
		),
		"payment_plan_occurrences": jsonl(
			`{"id":"paid","status":"paid","plan":{"entity":"payment_plans","id":"plan"},"payment":{"entity":"payments","id":"failed"}}`,
			`{"id":"taken","status":"taken","plan":{"entity":"payment_plans","withheld":true,"reason":"outside_scope"},"payment":{"entity":"payments","id":"failed"}}`,
		),
		"payment_refunds": jsonl(`{"id":"refund","status":"completed","payment":{"entity":"payments","id":"failed"},"amount":{"currency":"USD","minor_units":"100"}}`),
	}}))
	for _, want := range []struct{ code, entity, id string }{
		{"missing_dependency", "core.conflict_audit_records", "audit"},
		{"missing_dependency", "core.conflict_audit_records", "audit-contact"},
		{"missing_dependency", "core.conflict_audit_records", "audit-decider"},
		{"missing_dependency", "core.conflict_audit_records", "audit-unattributed"},
		{"missing_dependency", "fee_items", "fee"},
		{"invalid_dependency", "payment_plans", "plan"},
		{"missing_dependency", "payments", "no-matter"},
		{"invalid_dependency", "payment_plan_occurrences", "paid"},
		{"invalid_dependency", "payment_plan_occurrences", "taken"},
		{"invalid_dependency", "payment_refunds", "refund"},
	} {
		if !hasFinding(preview, want.code, want.entity, want.id) {
			t.Fatalf("missing finding %+v: %+v", want, preview.Findings)
		}
	}
}

func TestContradictoryBillingRelationships(t *testing.T) {
	held := map[string]*decoded{
		recordKey("payment_plans", "plan"):           {planDestination: "trust", matterID: "m1"},
		recordKey("invoices", "invoice"):             {matterID: "m1"},
		recordKey("payment_allocations", "reversal"): {allocationReversal: true, amount: "-100"},
	}
	for _, row := range []*decoded{
		{entity: "payment_plan_invoices", deps: []depRef{{"payment_plans", "plan"}, {"invoices", "invoice"}}},
		{entity: "payments", paymentDestination: "operating", matterID: "m1", deps: []depRef{{"payment_plans", "plan"}}},
		{entity: "trust_replenishment_requests", matterID: "m2", deps: []depRef{{"invoices", "invoice"}}},
		{entity: "payment_allocations", amount: "100", deps: []depRef{{"payment_allocations", "reversal"}}},
	} {
		if !invalidRequiredRelationship(row, nil, held) {
			t.Fatalf("accepted contradictory relationship for %s", row.entity)
		}
	}
}

func TestInvoiceDocumentsAndPaymentPlanIdentities(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","kind":"person","full_name":"Synthetic Contact","archived":false}`),
		"matters": jsonl(
			`{"id":"m1","title":"First","client":{"entity":"contacts","id":"c1"}}`,
			`{"id":"m2","title":"Second","client":{"entity":"contacts","id":"c1"}}`,
		),
		"invoices": jsonl(
			`{"id":"missing-file","matter":{"entity":"matters","id":"m1"},"document_of_record_file":{"entity":"files","id":"f1"}}`,
			`{"id":"missing-version","matter":{"entity":"matters","id":"m1"},"document_of_record_version":{"entity":"file_versions","id":"v1"}}`,
			`{"id":"unpinned","matter":{"entity":"matters","id":"m1"},"document_of_record_file":{"entity":"files","id":"record-file"}}`,
			`{"id":"void-invoice","status":"void","matter":{"entity":"matters","id":"m1"}}`,
		),
		"expenses":      jsonl(`{"id":"moved-expense","matter":{"entity":"matters","id":"m2"}}`),
		"files":         jsonl(`{"id":"record-file","name":"Invoice PDF","matter":{"entity":"matters","id":"m1"}}`),
		"invoice_lines": jsonl(`{"id":"historical-line","invoice":{"entity":"invoices","id":"void-invoice"},"expense":{"entity":"expenses","id":"moved-expense"}}`),
		"payment_plans": jsonl(
			`{"id":"plan-a","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"},"down_payment":{"entity":"payments","id":"missing-payment"}}`,
			`{"id":"plan-b","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"}}`,
		),
		"payments":                 jsonl(`{"id":"payment-b","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"payment_plan":{"entity":"payment_plans","id":"plan-b"},"amount":{"minor_units":"100","currency":"USD"}}`),
		"payment_plan_occurrences": jsonl(`{"id":"occurrence-a","status":"paid","plan":{"entity":"payment_plans","id":"plan-a"},"payment":{"entity":"payments","id":"payment-b"}}`),
	}}))
	for _, want := range []struct{ code, entity, id string }{
		{"missing_dependency", "invoices", "missing-file"},
		{"missing_dependency", "invoices", "missing-version"},
		{"missing_dependency", "invoices", "unpinned"},
		{"missing_dependency", "payment_plans", "plan-a"},
		{"invalid_dependency", "payment_plan_occurrences", "occurrence-a"},
	} {
		if !hasFinding(preview, want.code, want.entity, want.id) {
			t.Fatalf("missing finding %+v: %+v", want, preview.Findings)
		}
	}
	if hasFinding(preview, "invalid_dependency", "invoice_lines", "historical-line") {
		t.Fatalf("void invoice rejected a subsequently moved expense: %+v", preview.Findings)
	}
}

func TestOperatingPlanRequiresInvoiceLinksInCompleteArchive(t *testing.T) {
	streams := map[string]string{
		"contacts": jsonl(`{"id":"c1","kind":"person","full_name":"Synthetic Contact","archived":false}`),
		"matters":  jsonl(`{"id":"m1","title":"Synthetic matter","client":{"entity":"contacts","id":"c1"}}`),
		"payment_plans": jsonl(
			`{"id":"operating-plan","destination":"operating","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"}}`,
			`{"id":"trust-plan","destination":"trust","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"}}`,
			`{"id":"charged-plan","destination":"trust","status":"active","processor":"lawpay","down_payment_cents":"1000","down_payment":null,"matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"}}`,
			`{"id":"charged-default-processor","destination":"trust","status":"active","down_payment_cents":"1000","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"}}`,
			`{"id":"setup-failed","destination":"operating","status":"setup_failed","processor":"lawpay","down_payment_cents":1000,"matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"}}`,
			`{"id":"module-setup-failed","destination":"trust","status":"setup_failed","processor":"test-processor","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"}}`,
			`{"id":"missing-canceller","destination":"trust","status":"cancelled","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"},"cancelled_by":{"entity":"users","id":"missing"}}`,
			`{"id":"absent-canceller","destination":"trust","status":"cancelled","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"}}`,
			`{"id":"withheld-canceller","destination":"trust","status":"cancelled","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"},"cancelled_by":{"withheld":"outside_scope"}}`,
		),
	}
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams}))
	if !hasFinding(preview, "missing_dependency", "payment_plans", "operating-plan") ||
		!hasFinding(preview, "missing_dependency", "payment_plans", "charged-plan") ||
		!hasFinding(preview, "missing_dependency", "payment_plans", "charged-default-processor") ||
		!hasFinding(preview, "missing_dependency", "payment_plans", "module-setup-failed") ||
		!hasFinding(preview, "missing_dependency", "payment_plans", "missing-canceller") ||
		!hasFinding(preview, "missing_dependency", "payment_plans", "absent-canceller") ||
		hasFinding(preview, "missing_dependency", "payment_plans", "withheld-canceller") ||
		hasFinding(preview, "missing_dependency", "payment_plans", "trust-plan") {
		t.Fatalf("incorrect plan invoice link requirements: %+v", preview.Findings)
	}
	partial := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams, completeness: "partial"}))
	if hasFinding(partial, "missing_dependency", "payment_plans", "operating-plan") ||
		!hasFinding(partial, "missing_dependency", "payment_plans", "charged-plan") {
		t.Fatalf("partial archive must require charged payments but may omit invoice links: %+v", partial.Findings)
	}
	streams["invoices"] = jsonl(`{"id":"inv","number":"101","issued_on":"2026-01-01","currency":"USD","matter":{"entity":"matters","id":"m1"}}`)
	streams["payment_plan_invoices"] = jsonl(
		`{"id":"plan-link","plan":{"entity":"payment_plans","id":"operating-plan"},"invoice":{"entity":"invoices","id":"inv"}}`,
		`{"id":"setup-link","plan":{"entity":"payment_plans","id":"setup-failed"},"invoice":{"entity":"invoices","id":"inv"}}`,
	)
	linked := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams}))
	if !hasFinding(linked, "missing_dependency", "payment_plans", "setup-failed") {
		t.Fatalf("operating plan with failed setup did not require its charged down payment: %+v", linked.Findings)
	}
	if hasFinding(linked, "missing_dependency", "payment_plans", "operating-plan") {
		t.Fatalf("linked operating plan was reported missing its invoice: %+v", linked.Findings)
	}
}

func TestHeldCourtProfileVerificationActor(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"court_profiles": jsonl(
			`{"id":"dangling","verified":true,"verified_by":{"entity":"users","id":"missing"}}`,
			`{"id":"unattributed","verified":true}`,
			`{"id":"withheld","verified":true,"verified_by":{"entity":"users","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"draft","verified":false}`,
		),
	}}))
	if !hasFinding(preview, "unsupported_entity", "court_profiles", "") ||
		!hasFinding(preview, "missing_dependency", "court_profiles", "dangling") ||
		!hasFinding(preview, "missing_dependency", "court_profiles", "unattributed") ||
		hasFinding(preview, "missing_dependency", "court_profiles", "withheld") ||
		hasFinding(preview, "missing_dependency", "court_profiles", "draft") {
		t.Fatalf("incorrect court profile verification findings: %+v", preview.Findings)
	}
}

func TestPaymentReversalUsesKnownOriginalWhenPaymentReferenceIsWithheld(t *testing.T) {
	payment := &decoded{entity: "payments", paymentStatus: "reversed", paymentDestination: "trust", reversalEntryID: "reverse"}
	original := &decoded{trustKind: "adjustment"}
	held := map[string]*decoded{
		recordKey("trust_ledger", "reverse"):  {trustReversal: true, trustReversalOf: "original"},
		recordKey("trust_ledger", "original"): original,
	}
	if !invalidRequiredRelationship(payment, nil, held) {
		t.Fatal("trust payment accepted a reversal of an adjustment")
	}
	original.trustKind = "deposit"
	if invalidRequiredRelationship(payment, nil, held) {
		t.Fatal("trust payment rejected a reversal of a deposit")
	}
	payment.clientID, payment.matterID = "payer", "payer-matter"
	original.clientID, original.matterID = "other", "other-matter"
	if !invalidRequiredRelationship(payment, nil, held) {
		t.Fatal("trust payment accepted another client's deposit when the reversal omitted ownership")
	}
	original.clientID, original.matterID = payment.clientID, payment.matterID
	if invalidRequiredRelationship(payment, nil, held) {
		t.Fatal("trust payment rejected a deposit with matching ownership")
	}
}

func TestArchiveBillingCatalogsAndLineSources(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":       jsonl(`{"id":"c1","kind":"person","full_name":"Synthetic Contact"}`),
		"matters":        jsonl(`{"id":"m1","title":"Synthetic matter","client":{"entity":"contacts","id":"c1"}}`),
		"users":          jsonl(`{"id":"u1"}`),
		"activity_types": jsonl(`{"id":"research"}`),
		"expense_types":  jsonl(`{"id":"postage"}`),
		"time_entries": jsonl(
			`{"id":"time-missing","matter":{"entity":"matters","id":"m1"},"user":{"entity":"users","id":"u1"},"activity_type":{"entity":"activity_types","id":"missing"}}`,
			`{"id":"time-resolved","matter":{"entity":"matters","id":"m1"},"user":{"entity":"users","id":"u1"},"activity_type":{"entity":"activity_types","id":"research"}}`,
		),
		"expenses": jsonl(
			`{"id":"expense-missing","matter":{"entity":"matters","id":"m1"},"expense_type":{"entity":"expense_types","id":"missing"}}`,
			`{"id":"expense-resolved","matter":{"entity":"matters","id":"m1"},"expense_type":{"entity":"expense_types","id":"postage"}}`,
		),
		"invoices":      jsonl(`{"id":"i1","number":"1","issued_on":"2026-01-01","currency":"USD","matter":{"entity":"matters","id":"m1"}}`),
		"invoice_lines": jsonl(`{"id":"wrong-source","invoice":{"entity":"invoices","id":"i1"},"kind":"time","expense":{"entity":"expenses","id":"expense-resolved"},"amount":{"currency":"USD","minor_units":"100"}}`),
	}}))
	if !hasFinding(preview, "missing_dependency", "time_entries", "time-missing") ||
		hasFinding(preview, "missing_dependency", "time_entries", "time-resolved") ||
		!hasFinding(preview, "missing_dependency", "expenses", "expense-missing") ||
		hasFinding(preview, "missing_dependency", "expenses", "expense-resolved") ||
		!hasFinding(preview, "invalid_dependency", "invoice_lines", "wrong-source") {
		t.Fatalf("unexpected catalog or line source findings: %+v", preview.Findings)
	}
}

func TestCompletedRefundTotalAndCurrency(t *testing.T) {
	first := &decoded{entity: "payment_refunds", refundStatus: "completed", paymentID: "payment", amount: "60", currency: "USD"}
	second := &decoded{entity: "payment_refunds", refundStatus: "completed", paymentID: "payment", amount: "50", currency: "USD"}
	wrongCurrency := &decoded{entity: "payment_refunds", refundStatus: "completed", paymentID: "payment", amount: "10", currency: "EUR"}
	archive := parsedArchive{
		open: map[string]*decoded{recordKey("payments", "payment"): {amount: "100", currency: "USD", paymentDestination: "operating"}},
		held: map[string]*decoded{"first": first, "second": second, "wrong-currency": wrongCurrency},
	}
	archive.markExcessRefundTotals()
	for _, row := range archive.held {
		if !invalidRequiredRelationship(row, archive.open, archive.held) {
			t.Fatalf("accepted invalid refund: %+v", row)
		}
	}
}

func TestPlanRejectsUnattributedAndReusedPayments(t *testing.T) {
	payment := &decoded{entity: "payments", paymentStatus: "completed", paymentDestination: "operating"}
	plan := &decoded{entity: "payment_plans", sourceID: "plan", matterID: "matter", planDestination: "operating", deps: []depRef{{"payments", "payment"}}}
	first := &decoded{entity: "payment_plan_occurrences", postedOccurrence: true, deps: []depRef{{"payment_plans", "plan"}, {"payments", "payment"}}}
	second := &decoded{entity: "payment_plan_occurrences", postedOccurrence: true, deps: first.deps}
	archive := parsedArchive{
		open: map[string]*decoded{recordKey("payments", "payment"): payment},
		held: map[string]*decoded{recordKey("payment_plans", "plan"): plan, "first": first, "second": second},
	}
	if !invalidRequiredRelationship(plan, archive.open, archive.held) {
		t.Fatal("contact-only payment was accepted as a down payment")
	}
	payment.matterID = "matter"
	if invalidRequiredRelationship(plan, archive.open, archive.held) {
		t.Fatal("down payment with matching matter was rejected")
	}
	archive.markDuplicatePlanPayments()
	if !invalidRequiredRelationship(first, archive.open, archive.held) || !invalidRequiredRelationship(second, archive.open, archive.held) {
		t.Fatal("two installments were allowed to reuse one payment")
	}
	if !invalidRequiredRelationship(plan, archive.open, archive.held) {
		t.Fatal("a down payment was allowed to reuse an installment payment")
	}
}

func TestTrustEvidenceWhenPaymentFieldsAreOmitted(t *testing.T) {
	payment := &decoded{entity: "payments", paymentStatus: "completed", trustEntryID: "deposit"}
	refund := &decoded{entity: "payment_refunds", refundStatus: "completed", paymentID: "payment"}
	open := map[string]*decoded{
		recordKey("payments", "payment"):      payment,
		recordKey("trust_ledger", "deposit"):  {trustKind: "deposit"},
		recordKey("trust_ledger", "transfer"): {trustKind: "transfer", amount: "-100", currency: "USD"},
	}
	if !absentRequiredRecord(refund, open, nil) {
		t.Fatal("completed refund of a known trust deposit accepted without a trust entry")
	}
	operating := &decoded{entity: "payments", paymentStatus: "completed", paymentDestination: "operating", trustEntryID: "transfer", amount: "50", currency: "USD"}
	if code, _ := paymentReason(context.Background(), operating, open, nil, paymentAllocations{}); code != "reconciliation_mismatch" {
		t.Fatal("trust transfer amount mismatch passed when the method was omitted")
	}
}

func TestInferredTrustTransferAndDepositInvoiceRules(t *testing.T) {
	open := map[string]*decoded{
		recordKey("trust_ledger", "transfer"): {trustKind: "transfer", amount: "-100", currency: "USD"},
		recordKey("trust_ledger", "deposit"):  {trustKind: "deposit", amount: "100", currency: "USD"},
		recordKey("invoices", "invoice"):      {currency: "USD", matterID: "matter"},
	}
	transfer := &decoded{entity: "payments", paymentStatus: "completed", paymentDestination: "operating", trustEntryID: "transfer", partial: true}
	if !absentRequiredRecord(transfer, open, nil) {
		t.Fatal("known trust transfer accepted without an invoice")
	}
	transfer.paymentStatus = ""
	if !absentRequiredRecord(transfer, open, nil) {
		t.Fatal("the transfer ledger entry establishes that its invoice is required")
	}
	transfer.invoiceWithheld = true
	if absentRequiredRecord(transfer, open, nil) {
		t.Fatal("explicit invoice withholding was ignored")
	}
	transfer.invoiceWithheld = false
	transfer.invoiceID = "invoice"
	transfer.amount = "50"
	if code, _ := paymentReason(context.Background(), transfer, open, nil, paymentAllocations{}); code != "reconciliation_mismatch" {
		t.Fatal("transfer evidence without a status did not enforce the transfer amount")
	}
	inferred := &decoded{entity: "payments", paymentStatus: "completed", paymentDestination: "operating", accountID: "account", partial: true}
	if !absentRequiredRecord(inferred, open, nil) {
		t.Fatal("an operating payment naming a trust account needs an invoice and ledger evidence")
	}
	inferred.invoiceWithheld = true
	if !absentRequiredRecord(inferred, open, nil) {
		t.Fatal("withholding the invoice does not waive transfer ledger evidence")
	}
	open[recordKey("trust_ledger", "reversal")] = &decoded{trustReversal: true, trustReversalOf: "transfer", amount: "100"}
	reversed := &decoded{entity: "payments", paymentStatus: "reversed", paymentDestination: "operating", reversalEntryID: "reversal", trustEntryWithheld: true, partial: true}
	if !absentRequiredRecord(reversed, open, nil) {
		t.Fatal("reversed transfer accepted without an invoice when the reversal identified its original entry")
	}
	reversed.invoiceID, reversed.amount = "invoice", "50"
	if !invalidRequiredRelationship(reversed, open, nil) {
		t.Fatal("withholding the transfer reference hid a payment amount inconsistent with the original transfer")
	}
	reversed.amount = "100"
	if invalidRequiredRelationship(reversed, open, nil) {
		t.Fatal("the matching payment amount was rejected")
	}
	receipt := &decoded{entity: "payments", paymentStatus: "completed", trustEntryID: "deposit", invoiceID: "invoice", matterID: "matter", amount: "100", currency: "USD"}
	if code, _ := paymentReason(context.Background(), receipt, open, nil, paymentAllocations{}); code != "reconciliation_mismatch" {
		t.Fatal("known trust deposit accepted as a direct invoice payment")
	}
}

func TestDocTenderChecksRenditionFileWhenVersionIsWithheld(t *testing.T) {
	result := &decoded{entity: "doc_tender_results", fileID: "file-a", deps: []depRef{{"file_renditions", "rendition"}}}
	version := &decoded{fileID: "file-b"}
	held := map[string]*decoded{
		recordKey("file_renditions", "rendition"): {deps: []depRef{{"file_versions", "version"}}},
		recordKey("file_versions", "version"):     version,
	}
	if !invalidRequiredRelationship(result, nil, held) {
		t.Fatal("rendition belonged to another file")
	}
	version.fileID = "file-a"
	if invalidRequiredRelationship(result, nil, held) {
		t.Fatal("rendition of the known file was rejected")
	}
}

func TestTrustPlanAndRefundRequireSeparateLedgerReferences(t *testing.T) {
	payment := &decoded{entity: "payments", paymentStatus: "completed", partial: true}
	refund := &decoded{entity: "payment_refunds", refundStatus: "completed", paymentID: "payment"}
	archive := parsedArchive{held: map[string]*decoded{
		recordKey("payments", "payment"):   payment,
		recordKey("payment_plans", "plan"): {entity: "payment_plans", planDestination: "trust", deps: []depRef{{"payments", "payment"}}},
	}}
	archive.markPostedPayments()
	if !absentRequiredRecord(payment, archive.open, archive.held) {
		t.Fatal("trust down payment accepted without ledger evidence")
	}
	payment.trustEntryWithheld = true
	if absentRequiredRecord(payment, archive.open, archive.held) || !absentRequiredRecord(refund, archive.open, archive.held) {
		t.Fatal("payment withholding should neither require its entry nor waive refund evidence")
	}
	payment.trustFromRelatedRecord = false
	payment.deps = []depRef{{"trust_replenishment_requests", "request"}}
	if !absentRequiredRecord(refund, archive.open, archive.held) {
		t.Fatal("completed refund accepted without evidence for a trust replenishment payment")
	}
}

func TestCompletedRefundRequiresOriginalTrustDepositReference(t *testing.T) {
	payment := &decoded{entity: "payments", paymentDestination: "trust", partial: true}
	refund := &decoded{entity: "payment_refunds", refundStatus: "pending", paymentID: "payment", trustEntryWithheld: true}
	archive := parsedArchive{held: map[string]*decoded{
		recordKey("payments", "payment"):       payment,
		recordKey("payment_refunds", "refund"): refund,
	}}
	archive.markPostedPayments()
	if absentRequiredRecord(payment, nil, archive.held) {
		t.Fatal("pending refund should not establish that the payment posted")
	}
	refund.refundStatus = "completed"
	archive.markPostedPayments()
	if !absentRequiredRecord(payment, nil, archive.held) || absentRequiredRecord(refund, nil, archive.held) {
		t.Fatal("completed refund requires the payment's own trust deposit reference")
	}
	payment.paymentDestination = ""
	payment.trustFromRelatedRecord = false
	refund.trustEntryWithheld = false
	refund.trustEntryID = "refund-entry"
	archive.held[recordKey("trust_ledger", "refund-entry")] = &decoded{trustKind: "refund"}
	archive.markPostedPayments()
	if !absentRequiredRecord(payment, nil, archive.held) {
		t.Fatal("a trust refund must establish the need for the original deposit even without a payment destination")
	}
}

func TestPaidTrustInstallmentValidatesLedgerEvidenceInArchive(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","kind":"person","full_name":"Synthetic Contact"}`),
		"matters":  jsonl(`{"id":"m1","title":"Synthetic matter","client":{"entity":"contacts","id":"c1"}}`),
		"users":    jsonl(`{"id":"u1"}`),
		"trust_ledger": jsonl(
			`{"id":"withdrawal","kind":"withdrawal","account":{"entity":"trust_accounts","withheld":true,"reason":"outside_scope"},"matter":{"entity":"matters","id":"m1"},"client":{"entity":"contacts","id":"c1"},"user":{"entity":"users","id":"u1"},"effective_date":"2026-01-01","amount":{"currency":"USD","minor_units":"-100"}}`,
		),
		"payment_plans": jsonl(`{"id":"plan","destination":"trust","matter":{"entity":"matters","id":"m1"},"payer_contact":{"entity":"contacts","id":"c1"}}`),
		"payment_plan_occurrences": jsonl(
			`{"id":"occ-missing","status":"paid","plan":{"entity":"payment_plans","id":"plan"},"payment":{"entity":"payments","id":"missing-ledger"}}`,
			`{"id":"occ-withheld","status":"paid","plan":{"entity":"payment_plans","id":"plan"},"payment":{"entity":"payments","id":"withheld-ledger"},"amount_cents":200}`,
			`{"id":"occ-wrong","status":"paid","plan":{"entity":"payment_plans","id":"plan"},"payment":{"entity":"payments","id":"wrong-ledger"}}`,
		),
		"payments": jsonl(
			`{"id":"missing-ledger","partial":true,"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"}}`,
			`{"id":"withheld-ledger","partial":true,"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","withheld":true,"reason":"outside_scope"},"amount":{"minor_units":"100","currency":"USD"}}`,
			`{"id":"wrong-ledger","partial":true,"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_entry":{"entity":"trust_ledger","id":"withdrawal"}}`,
		),
	}}))
	if !hasFinding(preview, "missing_dependency", "payments", "missing-ledger") ||
		hasFinding(preview, "missing_dependency", "payments", "withheld-ledger") ||
		!hasFinding(preview, "invalid_dependency", "payment_plan_occurrences", "occ-withheld") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "wrong-ledger") {
		t.Fatalf("unexpected trust installment checks: %+v", preview.Findings)
	}
}

func TestFileLinksRequireMatchingKnownMatters(t *testing.T) {
	link := &decoded{entity: "file_links", deps: []depRef{{"files", "a"}, {"files", "b"}}}
	held := map[string]*decoded{
		recordKey("files", "a"): {matterID: "m1"},
		recordKey("files", "b"): {matterID: "m2"},
	}
	if !invalidRequiredRelationship(link, nil, held) {
		t.Fatal("cross-matter file link was accepted")
	}
}

func TestOperatingPlanAllocationRequiresSelectedInvoice(t *testing.T) {
	allocation := &decoded{entity: "payment_allocations", paymentID: "payment", invoiceID: "other"}
	archive := parsedArchive{completeness: "complete",
		open: map[string]*decoded{
			recordKey("payments", "payment"): {deps: []depRef{{"payment_plans", "plan"}}},
			"allocation":                     allocation,
		},
		held: map[string]*decoded{
			recordKey("payment_plans", "plan"): {entity: "payment_plans", sourceID: "plan", planDestination: "operating"},
			"link":                             {entity: "payment_plan_invoices", deps: []depRef{{"payment_plans", "plan"}, {"invoices", "selected"}}},
		},
	}
	archive.requireOperatingPlanInvoices()
	if !invalidRequiredRelationship(allocation, archive.open, archive.held) {
		t.Fatal("plan payment could be allocated to an unselected invoice")
	}
	allocation.invalidPlanInvoice = false
	archive.completeness = "partial"
	archive.held[recordKey("payment_plans", "plan")].matterID = "m1"
	archive.open[recordKey("invoices", "other")] = &decoded{matterID: "m2"}
	archive.requireOperatingPlanInvoices()
	if !invalidRequiredRelationship(allocation, archive.open, archive.held) {
		t.Fatal("partial archive accepted a plan allocation to another matter")
	}
}

func TestPostedTransferRequiresEvidenceWithoutExplicitStatus(t *testing.T) {
	payment := &decoded{entity: "payments", paymentMethod: "internal_transfer", postedByRelatedRecord: true, partial: true}
	if !absentRequiredRecord(payment, nil, nil) {
		t.Fatal("posted transfer accepted without invoice or ledger evidence")
	}
	payment.invoiceWithheld = true
	if !absentRequiredRecord(payment, nil, nil) {
		t.Fatal("invoice withholding masked the missing ledger entry")
	}
	payment.trustEntryWithheld = true
	if absentRequiredRecord(payment, nil, nil) {
		t.Fatal("explicit invoice and ledger withholding was ignored")
	}
}

func TestPaidOccurrencesEstablishPostedOwnershipEvenWithWithholding(t *testing.T) {
	first := &decoded{entity: "payments", paymentDestination: "trust", partial: true}
	second := &decoded{entity: "payments", paymentDestination: "trust", partial: true}
	archive := parsedArchive{held: map[string]*decoded{
		recordKey("payments", "first"):  first,
		recordKey("payments", "second"): second,
		"first-occurrence":              {entity: "payment_plan_occurrences", postedOccurrence: true, deps: []depRef{{"payments", "first"}}},
		"second-occurrence":             {entity: "payment_plan_occurrences", postedOccurrence: true, deps: []depRef{{"payments", "second"}}},
	}}
	archive.markPostedPayments()
	if !absentRequiredRecord(first, archive.open, archive.held) {
		t.Fatal("withheld plan masked a posted trust payment with no ledger entry")
	}
	first.trustEntryID, second.trustEntryID = "deposit", "deposit"
	markDuplicateBillingTrustEntries(archive.open, archive.held)
	if !first.duplicateBillingTrustEntry || !second.duplicateBillingTrustEntry {
		t.Fatal("payments without explicit statuses reused one trust deposit")
	}
}

func TestPostedCashPaymentWithTrustAccountRequiresDeposit(t *testing.T) {
	payment := &decoded{entity: "payments", accountID: "account", paymentMethod: "cash", paymentStatus: "completed", partial: true}
	if !absentRequiredRecord(payment, nil, nil) {
		t.Fatal("the payment's trust account establishes the need for a deposit")
	}
	payment.trustEntryWithheld = true
	if absentRequiredRecord(payment, nil, nil) {
		t.Fatal("an explicitly withheld deposit reference is allowed")
	}
	payment.accountID = ""
	payment.trustAccountWithheld = true
	payment.trustEntryWithheld = false
	if !absentRequiredRecord(payment, nil, nil) {
		t.Fatal("withholding a trust account does not waive the separate deposit reference")
	}
	payment.trustAccountWithheld = false
	payment.trustEntryID = "withdrawal"
	held := map[string]*decoded{recordKey("trust_ledger", "withdrawal"): {trustKind: "withdrawal"}}
	if code, _ := paymentReason(context.Background(), payment, nil, held, paymentAllocations{}); code != "reconciliation_mismatch" {
		t.Fatal("a cash receipt cannot reference a withdrawal")
	}
}

func TestStageChecksTrustEvidenceForCashPayments(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":       jsonl(`{"id":"c1","kind":"person","full_name":"Synthetic contact"}`),
		"matters":        jsonl(`{"id":"m1","title":"Synthetic matter","client":{"entity":"contacts","id":"c1"}}`),
		"trust_accounts": jsonl(`{"id":"account","name":"IOLTA","currency":"USD"}`),
		"payments": jsonl(
			`{"id":"replenishment","status":"completed","method":"cash","partial":true,"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"replenishment_request":{"entity":"trust_replenishment_requests","withheld":true,"reason":"outside_scope"}}`,
			`{"id":"operating","status":"completed","method":"cash","destination":"operating","partial":true,"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"trust_account":{"entity":"trust_accounts","id":"account"}}`,
			`{"id":"operating-withheld-request","status":"completed","method":"cash","destination":"operating","partial":true,"matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"replenishment_request":{"entity":"trust_replenishment_requests","withheld":true,"reason":"outside_scope"}}`,
		),
	}}))
	if !hasFinding(preview, "missing_dependency", "payments", "replenishment") ||
		!hasFinding(preview, "invalid_dependency", "payments", "operating") ||
		!hasFinding(preview, "invalid_dependency", "payments", "operating-withheld-request") {
		t.Fatalf("unexpected findings: %+v", preview.Findings)
	}
}

func TestFlatFeeApplicationsCannotReuseTransfer(t *testing.T) {
	first := &decoded{entity: "trust_flat_fee_applications", trustEntryID: "transfer"}
	second := &decoded{entity: "trust_flat_fee_applications", trustEntryID: "transfer"}
	payment := &decoded{entity: "payments", paymentStatus: "completed", trustEntryID: "transfer"}
	markDuplicateBillingTrustEntries(map[string]*decoded{"first": first, "second": second, "payment": payment}, nil)
	if !invalidRequiredRelationship(first, nil, nil) || !invalidRequiredRelationship(second, nil, nil) {
		t.Fatal("the same transfer was accepted for two flat-fee applications")
	}
	if payment.duplicateBillingTrustEntry {
		t.Fatal("a billing payment and flat-fee application can reference the same transfer")
	}
}

func TestReopenUsesAccountFromOriginalSignoffReconciliation(t *testing.T) {
	reopen := &decoded{entity: "trust_reconciliation_signoffs", accountID: "B", nextReconciliationID: "next",
		deps: []depRef{{"trust_reconciliation_signoffs", "signoff"}, {"trust_reconciliations", "next"}}}
	original := &decoded{accountID: "A"}
	held := map[string]*decoded{
		recordKey("trust_reconciliations", "original"):        original,
		recordKey("trust_reconciliations", "next"):            {accountID: "B"},
		recordKey("trust_reconciliation_signoffs", "signoff"): {reconciliationSigned: true, reconciliationID: "original"},
	}
	if !invalidRequiredRelationship(reopen, nil, held) {
		t.Fatal("a reopen cannot change the account from the original signoff")
	}
	original.accountID = "B"
	if invalidRequiredRelationship(reopen, nil, held) {
		t.Fatal("a reopen on the original account must be accepted")
	}
	next := held[recordKey("trust_reconciliations", "next")]
	original.statementOn, next.statementOn = "2026-01-31", "2026-02-28"
	if !invalidRequiredRelationship(reopen, nil, held) {
		t.Fatal("a reopen cannot change the reconciliation statement date")
	}
	next.statementOn = original.statementOn
	if invalidRequiredRelationship(reopen, nil, held) {
		t.Fatal("the next reconciliation for the same statement date was rejected")
	}
}

func TestReconciliationRejectsDuplicateSignoffs(t *testing.T) {
	first := &decoded{entity: "trust_reconciliation_signoffs", reconciliationSigned: true, reconciliationID: "recon"}
	second := &decoded{entity: "trust_reconciliation_signoffs", reconciliationSigned: true, reconciliationID: "recon"}
	archive := parsedArchive{held: map[string]*decoded{"first": first, "second": second}}
	archive.markDuplicateSignoffEvents()
	if !first.duplicateSignoffEvent || !second.duplicateSignoffEvent {
		t.Fatal("duplicate signoffs were accepted")
	}
}

func TestInvoiceDocumentMatterAndPaymentReversalStatus(t *testing.T) {
	doc := &decoded{entity: "invoices", matterID: "m1", currentVersion: "v1"}
	payment := &decoded{entity: "payments", paymentStatus: "completed", trustEntryID: "entry", reversalEntryID: "entry"}
	held := map[string]*decoded{
		recordKey("files", "f1"):           {matterID: "m2"},
		recordKey("file_versions", "v1"):   {fileID: "f1"},
		recordKey("trust_ledger", "entry"): {trustKind: "deposit"},
	}
	if !invalidRequiredRelationship(doc, nil, held) {
		t.Fatal("accepted invoice document from another matter")
	}
	if !invalidRequiredRelationship(payment, nil, held) {
		t.Fatal("accepted reversal evidence on a completed payment")
	}
	doc.matterID = "m2"
	payment.reversalEntryID = ""
	if invalidRequiredRelationship(doc, nil, held) || invalidRequiredRelationship(payment, nil, held) {
		t.Fatal("rejected consistent invoice or payment relationship")
	}
}

func TestDocTenderRenditionMustMatchTheResultVersion(t *testing.T) {
	result := &decoded{entity: "doc_tender_results", currentVersion: "v1", deps: []depRef{{entity: "file_renditions", id: "markdown"}}}
	rendition := &decoded{deps: []depRef{{entity: "file_versions", id: "v2"}}}
	held := map[string]*decoded{recordKey("file_renditions", "markdown"): rendition}
	if !invalidRequiredRelationship(result, nil, held) {
		t.Fatal("accepted a rendition of another version")
	}
	rendition.deps[0].id = "v1"
	rendition.rendition = &renditionMember{Kind: "pdf_preview"}
	if !invalidRequiredRelationship(result, nil, held) {
		t.Fatal("accepted a PDF preview as Markdown")
	}
	rendition.rendition.Kind = "markdown"
	if invalidRequiredRelationship(result, nil, held) {
		t.Fatal("rejected a rendition of the same version")
	}
}

func TestRefundAccountMustMatchPaymentWithWithheldLedgerEntry(t *testing.T) {
	payment := &decoded{accountID: "account-1", trustEntryWithheld: true}
	entry := &decoded{accountID: "account-2", trustKind: "refund"}
	held := map[string]*decoded{
		recordKey("payments", "payment"):    payment,
		recordKey("trust_ledger", "refund"): entry,
	}
	refund := &decoded{entity: "payment_refunds", refundStatus: "completed", paymentID: "payment", trustEntryID: "refund"}
	if !invalidRequiredRelationship(refund, nil, held) {
		t.Fatal("refund to a different trust account was accepted")
	}
	entry.accountID = payment.accountID
	if invalidRequiredRelationship(refund, nil, held) {
		t.Fatal("refund to the payment's trust account was rejected")
	}
	refund.amount, refund.currency = "100", "USD"
	entry.amount, entry.currency = "-500", "USD"
	if !invalidRequiredRelationship(refund, nil, held) {
		t.Fatal("refund with a different amount was accepted")
	}
	entry.amount = "-100"
	if invalidRequiredRelationship(refund, nil, held) {
		t.Fatal("matching refund amount was rejected")
	}
	payment.trustEntryID = "deposit"
	payment.trustEntryWithheld = false
	held[recordKey("trust_ledger", "deposit")] = &decoded{trustKind: "deposit", trustEffectiveDate: "2026-01-02"}
	entry.trustEffectiveDate = "2026-01-01"
	if !invalidRequiredRelationship(refund, nil, held) {
		t.Fatal("refund that predates the original deposit was accepted")
	}
	entry.trustEffectiveDate = "2026-01-02"
	if invalidRequiredRelationship(refund, nil, held) {
		t.Fatal("refund on the original deposit date was rejected")
	}
	payment.paymentDestination = "operating"
	if !invalidRequiredRelationship(refund, nil, held) {
		t.Fatal("operating payment refund accepted a trust ledger entry")
	}
}

func TestStageChecksStaffAndPracticeAreaReferencesOnHeldMatters(t *testing.T) {
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":         jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"user_profiles":    jsonl(`{"id":"profile","user":{"entity":"users","id":"missing"}}`),
		"practice_areas":   jsonl(`{"id":"area","name":"Probate"}`),
		"counties":         jsonl(`{"id":"county","name":"Synthetic County"}`),
		"referral_sources": jsonl(`{"id":"referral","contact":{"entity":"contacts","id":"missing"}}`),
		"matters": jsonl(`{"id":"matter","title":"Matter","client":{"entity":"contacts","id":"c1"},"responsible_attorney":{"entity":"users","id":"missing"}}`,
			`{"id":"assigned","title":"Assigned matter","client":{"entity":"contacts","id":"c1"},"assigned_staff":{"entity":"users","id":"missing"}}`,
			`{"id":"missing-area","title":"Matter","client":{"entity":"contacts","id":"c1"},"practice_area":{"entity":"practice_areas","id":"missing"}}`,
			`{"id":"known-area","title":"Matter","client":{"entity":"contacts","id":"c1"},"practice_area":{"entity":"practice_areas","id":"area"}}`,
			`{"id":"missing-county","title":"Matter","client":{"entity":"contacts","id":"c1"},"county":{"entity":"counties","id":"missing"}}`,
			`{"id":"known-county","title":"Matter","client":{"entity":"contacts","id":"c1"},"county":{"entity":"counties","id":"county"},"referral_source":{"entity":"referral_sources","id":"referral"}}`),
	}}))
	if !hasFinding(preview, "missing_dependency", "user_profiles", "profile") ||
		!hasFinding(preview, "missing_dependency", "matters", "matter") ||
		!hasFinding(preview, "missing_dependency", "matters", "assigned") ||
		!hasFinding(preview, "missing_dependency", "matters", "missing-area") ||
		!hasFinding(preview, "missing_dependency", "matters", "missing-county") ||
		!hasFinding(preview, "missing_dependency", "referral_sources", "referral") ||
		hasFinding(preview, "missing_dependency", "matters", "known-county") ||
		hasFinding(preview, "missing_dependency", "matters", "known-area") {
		t.Fatalf("unexpected staff or practice-area findings: %+v", preview.Findings)
	}
}

func TestStageReconcilesOriginalAllocationsForReversedPayment(t *testing.T) {
	streams := map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  jsonl(`{"id":"m1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices": jsonl(
			`{"id":"i1","number":"1001","issued_on":"2026-01-01","currency":"USD","matter":{"entity":"matters","id":"m1"}}`,
			`{"id":"i2","number":"1002","issued_on":"2026-01-01","currency":"USD","matter":{"entity":"matters","id":"m1"}}`,
		),
		"payments": jsonl(
			`{"id":"reversed","status":"reversed","destination":"operating","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"wrong-invoice","status":"completed","destination":"operating","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"unspecified-destination","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"partial-withheld","matter":{"entity":"matters","id":"m1"},"contact":{"entity":"contacts","id":"c1"},"partial":true}`,
		),
		"payment_allocations": jsonl(
			`{"id":"original","payment":{"entity":"payments","id":"reversed"},"invoice":{"entity":"invoices","id":"i1"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"undo","payment":{"entity":"payments","id":"reversed"},"invoice":{"entity":"invoices","id":"i1"},"reversal_of":{"entity":"payment_allocations","id":"original"},"amount":{"currency":"USD","minor_units":"-100"}}`,
			`{"id":"wrong-allocation","payment":{"entity":"payments","id":"wrong-invoice"},"invoice":{"entity":"invoices","id":"i2"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"wrong-without-destination","payment":{"entity":"payments","id":"unspecified-destination"},"invoice":{"entity":"invoices","id":"i2"},"amount":{"currency":"USD","minor_units":"100"}}`,
			`{"id":"withheld-allocation","payment":{"entity":"payments","id":"partial-withheld"},"invoice":{"entity":"invoices","withheld":true,"reason":"outside_scope"},"amount":{"currency":"USD","minor_units":"100"},"effective_date":"2026-01-01"}`,
		),
	}
	preview := mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams}))
	if hasFinding(preview, "reconciliation_mismatch", "payments", "reversed") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "unspecified-destination") ||
		hasFinding(preview, "reconciliation_mismatch", "payments", "partial-withheld") ||
		!hasFinding(preview, "reconciliation_mismatch", "payments", "wrong-invoice") {
		t.Fatalf("unexpected allocation findings: %+v", preview.Findings)
	}
	streams["payment_allocations"] += jsonl(`{"id":"duplicate","payment":{"entity":"payments","id":"reversed"},"invoice":{"entity":"invoices","id":"i1"},"reversal_of":{"entity":"payment_allocations","id":"original"},"amount":{"currency":"USD","minor_units":"-100"}}`)
	preview = mustStage(t, NewStore(), buildArchive(t, archiveOptions{streams: streams}))
	if !hasFinding(preview, "invalid_dependency", "payment_allocations", "undo") ||
		!hasFinding(preview, "invalid_dependency", "payment_allocations", "duplicate") {
		t.Fatalf("duplicate reversals were not rejected: %+v", preview.Findings)
	}
}

func TestAllocationReversalRequiresMatchingPaymentAndInvoice(t *testing.T) {
	original := &decoded{paymentID: "pay-1", invoiceID: "invoice-1"}
	held := map[string]*decoded{recordKey("payment_allocations", "original"): original}
	reversal := &decoded{
		entity: "payment_allocations", sourceID: "reversal",
		deps: []depRef{{entity: "payment_allocations", id: "original"}},
	}
	for _, tc := range []struct {
		payment, invoice string
		invalid          bool
	}{{"pay-1", "invoice-1", false}, {"pay-2", "invoice-1", true}, {"pay-1", "invoice-2", true}} {
		reversal.paymentID, reversal.invoiceID = tc.payment, tc.invoice
		if got := invalidRequiredRelationship(reversal, nil, held); got != tc.invalid {
			t.Errorf("reversal of %s/%s invalid = %t, want %t", tc.payment, tc.invoice, got, tc.invalid)
		}
	}
	original.amount, original.currency = "100", "USD"
	reversal.paymentID, reversal.invoiceID, reversal.currency = original.paymentID, original.invoiceID, original.currency
	reversal.amount = "100"
	if !invalidRequiredRelationship(reversal, nil, held) {
		t.Fatal("a positive reversal increased the original allocation")
	}
	reversal.amount = "-100"
	if invalidRequiredRelationship(reversal, nil, held) {
		t.Fatal("an equal and opposite reversal was rejected")
	}
}

func TestPaymentAllocationHoldReasonIsIndependentOfOrder(t *testing.T) {
	payment := &decoded{sourceID: "payment", partial: true}
	dependency := &decoded{entity: "payment_allocations", holdCode: "dependency_held"}
	reversal := &decoded{entity: "payment_allocations", holdCode: "unsupported_posting"}
	for _, items := range [][]*decoded{{dependency, reversal}, {reversal, dependency}} {
		allocations := paymentAllocations{held: map[string]*allocBucket{
			payment.sourceID: {items: items},
		}}
		code, _ := paymentReason(context.Background(), payment, nil, nil, allocations)
		if code != "unsupported_posting" {
			t.Fatalf("payment hold = %q, want unsupported_posting", code)
		}
	}
}

func TestContactLinkIntegrityDoesNotCascadeHolds(t *testing.T) {
	store := NewStore()
	store.maxFindings = 1
	var rows []string
	for i := range 100 {
		rows = append(rows, fmt.Sprintf(`{"id":"c-%03d","kind":"person","full_name":"Synthetic Contact","custom_fields":[{"definition_id":"related","key":"related","label":"Related","type":"contact","value":"c-%03d"}]}`, i, i+1))
	}
	preview := mustStage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{"contacts": jsonl(rows...)}}))
	if len(preview.Findings) != 1 || !hasFinding(preview, "missing_dependency", "contacts", "c-099") {
		t.Fatalf("one absent contact target produced extra holds: %+v", preview.Findings)
	}
}

func assertCoreProjection(t *testing.T, store *Store, preview Preview) {
	t.Helper()
	var previous string
	for _, record := range preview.Records {
		if previous != "" && entityRank(previous) > entityRank(record.Identity.Entity) {
			t.Fatalf("unordered %s after %s", record.Identity.Entity, previous)
		}
		previous = record.Identity.Entity
	}
	if !strings.Contains(string(jobProjection(store, "invoice_lines", "line-1")), bigMinor) {
		t.Fatal("internal line dropped the exact amount")
	}
	payment := findRecord(t, preview, "payments", "payment-1")
	if payment.Posting != "blocked" || payment.PostingReason != "partial_payment" || payment.Reconciliation != "partial" || strings.Contains(string(jobProjection(store, "payments", "payment-1")), "minor_units") {
		t.Fatalf("payment %+v", payment)
	}
	if !strings.Contains(string(jobProjection(store, "trust_ledger", "entry-1")), "2020-01-15") || !strings.Contains(string(jobProjection(store, "trust_ledger", "entry-2")), "2020-02-01") {
		t.Fatal("internal ledger dropped the source effective date")
	}
	var ledger trustEntryBody
	if err := json.Unmarshal(jobProjection(store, "trust_ledger", "entry-1"), &ledger); err != nil ||
		ledger.Client.ID != "contact-1" || ledger.Matter.ID != "matter-1" {
		t.Fatalf("internal ledger ownership: %+v, error %v", ledger, err)
	}
	entry := findRecord(t, preview, "trust_ledger", "entry-1")
	if entry.Posting != "blocked" || entry.PostingReason != "ledger_append_not_in_this_slice" {
		t.Fatalf("ledger posting %+v", entry)
	}
	version := findRecord(t, preview, "file_versions", "ver-1")
	if version.Posting != "not_applicable" || !strings.Contains(string(jobProjection(store, "file_versions", "ver-1")), "documents/file-1/ver-1/original") {
		t.Fatalf("version %+v", version)
	}
	file := jobProjection(store, "files", "file-1")
	if !strings.Contains(string(file), "outside_scope") || strings.Contains(string(file), `"id":"contact-hidden"`) {
		t.Fatalf("file %s", file)
	}
	for _, entity := range []string{"invoices", "invoice_lines", "payment_allocations"} {
		for _, record := range preview.Records {
			if record.Identity.Entity == entity && (record.Posting != "blocked" || record.PostingReason != "domain_commit_not_in_this_slice") {
				t.Fatalf("%s posting %+v", entity, record)
			}
		}
	}
}

func coreArchive(t *testing.T, exportID string) []byte {
	t.Helper()
	sum := sha256.Sum256([]byte(documentBody))
	hash := hex.EncodeToString(sum[:])
	return buildArchive(t, archiveOptions{
		exportID: exportID,
		streams: map[string]string{
			"users":               jsonl(`{"id":"user-1"}`),
			"contacts":            jsonl(`{"id":"contact-1","display_name":"Synthetic Client","kind":"person"}`, `{"id":"contact-2","display_name":"Synthetic Firm","kind":"organization"}`),
			"matters":             jsonl(`{"id":"matter-1","title":"Synthetic v. Example","client":{"entity":"contacts","id":"contact-1"}}`),
			"matter_parties":      jsonl(`{"id":"party-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"contact-1"},"role":"client"}`),
			"notes":               jsonl(`{"id":"note-1","author":{"entity":"users","id":"user-1"},"matter":{"entity":"matters","id":"matter-1"},"body":"Synthetic note"}`),
			"time_entries":        jsonl(`{"id":"time-1","user":{"entity":"users","id":"user-1"},"matter":{"entity":"matters","id":"matter-1"},"work_date":"2024-02-03","minutes":90,"description":"Review"}`),
			"invoices":            jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"USD"}`),
			"invoice_lines":       jsonl(`{"id":"line-1","invoice":{"entity":"invoices","id":"invoice-1"},"description":"Fees","amount":{"minor_units":"` + bigMinor + `","currency":"USD"}}`),
			"payments":            jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"contact-1"},"partial":true,"effective_date":"2024-03-15"}`),
			"payment_allocations": jsonl(`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":"6000","currency":"USD"}}`),
			"trust_accounts":      jsonl(`{"id":"trust-1","name":"IOLTA","currency":"USD"}`),
			"trust_ledger": jsonl(
				`{"id":"entry-1","user":{"entity":"users","id":"user-1"},"account":{"entity":"trust_accounts","id":"trust-1"},"client":{"entity":"contacts","id":"contact-1"},"matter":{"entity":"matters","id":"matter-1"},"amount":{"minor_units":"10000","currency":"USD"},"kind":"deposit","effective_date":"2020-01-15"}`,
				`{"id":"entry-2","user":{"entity":"users","id":"user-1"},"account":{"entity":"trust_accounts","id":"trust-1"},"client":{"entity":"contacts","id":"contact-1"},"matter":{"entity":"matters","id":"matter-1"},"amount":{"minor_units":"-10000","currency":"USD"},"kind":"reversal","effective_date":"2020-02-01","reversal_of":{"entity":"trust_ledger","id":"entry-1"}}`,
			),
			"files":         jsonl(`{"id":"file-1","name":"retainer.pdf","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","withheld":true,"reason":"outside_scope"}}`),
			"file_versions": jsonl(fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"sha256":%q,"size":%d,"mime":"application/pdf"}`, hash, len(documentBody))),
		},
		extra: map[string]string{
			"documents/file-1/ver-1/original": documentBody,
			"data/contacts.csv":               csvBody,
			"schemas/marker.txt":              schemaBody,
		},
	})
}

func paymentArchive(t *testing.T, total, first, second string) []byte {
	t.Helper()
	payment := fmt.Sprintf(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"c1"},"partial":false,"amount":{"minor_units":%q,"currency":"USD"}}`, total)
	return buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":  jsonl(`{"id":"matter-1","title":"Synthetic","client":{"entity":"contacts","id":"c1"}}`),
		"invoices": jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"USD"}`),
		"payments": jsonl(payment),
		"payment_allocations": jsonl(
			fmt.Sprintf(`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":%q,"currency":"USD"}}`, first),
			fmt.Sprintf(`{"id":"alloc-2","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":%q,"currency":"USD"}}`, second),
		),
	}})
}

type archiveOptions struct {
	system, dataset, exportID, completeness, schema string
	streams                                         map[string]string
	extra                                           map[string]string
	omitProvenance                                  bool
	exclusions                                      json.RawMessage
}

func contactArchive(t *testing.T, exportID, line string) []byte {
	t.Helper()
	return buildArchive(t, archiveOptions{exportID: exportID, streams: map[string]string{"contacts": jsonl(line)}})
}

func buildArchive(t *testing.T, opt archiveOptions) []byte {
	t.Helper()
	if opt.exportID == "" {
		opt.exportID = "export-1"
	}
	if opt.completeness == "" {
		opt.completeness = "complete"
	}
	if !opt.omitProvenance {
		if opt.system == "" {
			opt.system = "synthetic-system"
		}
		if opt.dataset == "" {
			opt.dataset = "dataset-1"
		}
	}
	type entityCount struct {
		Name   string `json:"name"`
		Count  uint64 `json:"count"`
		Schema string `json:"schema"`
	}
	names := make([]string, 0, len(opt.streams))
	for name := range opt.streams {
		names = append(names, name)
	}
	sort.Strings(names)
	schemaText := bundledSchema
	if opt.schema != "" {
		schemaText = opt.schema
	}
	entities := make([]entityCount, 0, len(names))
	for _, name := range names {
		entities = append(entities, entityCount{Name: name, Count: recordCount(opt.streams[name]), Schema: "schemas/" + name + ".schema.json"})
	}
	manifest := map[string]any{
		"format": "togavsu-portable-data", "format_version": 1, "export_id": opt.exportID,
		"application_version": "dev", "created_at": "2026-12-16T15:30:00Z", "completeness": opt.completeness,
		"entities": entities,
	}
	if !opt.omitProvenance {
		manifest["source_system"] = opt.system
		manifest["source_dataset_id"] = opt.dataset
	}
	if opt.exclusions != nil {
		manifest["exclusions"] = opt.exclusions
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	members := map[string]string{"manifest.json": string(encoded), "README.txt": "Synthetic portable archive"}
	for name, body := range opt.streams {
		members["data/"+name+".jsonl"] = body
	}
	for path, body := range opt.extra {
		members[path] = body
	}
	for _, name := range names {
		members["schemas/"+name+".schema.json"] = schemaText
	}
	var buffer bytes.Buffer
	var checksums strings.Builder
	archive := zip.NewWriter(&buffer)
	paths := make([]string, 0, len(members))
	for path := range members {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		writeMember(t, archive, path, members[path])
		fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256([]byte(members[path])), path)
	}
	writeMember(t, archive, "checksums.sha256", checksums.String())
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func writeMember(t *testing.T, archive *zip.Writer, name, value string) {
	t.Helper()
	header := &zip.FileHeader{Name: name, Method: zip.Deflate}
	header.SetMode(0o600)
	writer, err := archive.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, value); err != nil {
		t.Fatal(err)
	}
}

func jsonl(rows ...string) string {
	if len(rows) == 0 {
		return ""
	}
	return strings.Join(rows, "\n") + "\n"
}

func recordCount(body string) uint64 {
	var count uint64
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) != "" {
			count++
		}
	}
	return count
}

func stage(t *testing.T, store *Store, raw []byte) (Preview, error) {
	t.Helper()
	reader := bytes.NewReader(raw)
	return store.Stage(context.Background(), reader, int64(len(raw)))
}

func mustStage(t *testing.T, store *Store, raw []byte) Preview {
	t.Helper()
	preview, err := stage(t, store, raw)
	if err != nil {
		t.Fatal(err)
	}
	return preview
}

func assertNoCommit(t *testing.T, preview Preview) {
	t.Helper()
	if preview.DomainWrites != 0 || preview.CommitAllowed || preview.Authorization != authorizationNotEvaluated {
		t.Fatalf("writes %d commit %v authorization %s", preview.DomainWrites, preview.CommitAllowed, preview.Authorization)
	}
}

func findRecord(t *testing.T, preview Preview, entity, id string) StagedRecord {
	t.Helper()
	for _, record := range preview.Records {
		if record.Identity.Entity == entity && record.Identity.SourceID == id {
			return record
		}
	}
	t.Fatalf("missing %s %s", entity, id)
	return StagedRecord{}
}

func hasFinding(preview Preview, code, entity, id string) bool {
	for _, finding := range preview.Findings {
		if finding.Code == code && (entity == "" || finding.Entity == entity) && (id == "" || finding.SourceID == id) {
			return true
		}
	}
	return false
}

func transitiveRow(entity string) *decoded {
	switch entity {
	case "matters":
		return &decoded{entity: entity, sourceID: "matter-1", deps: []depRef{{entity: "contacts", id: "missing"}}}
	case "invoices":
		return &decoded{entity: entity, sourceID: "invoice-1", currency: "USD", matterID: "matter-1", deps: []depRef{{entity: "matters", id: "matter-1"}}}
	case "invoice_lines":
		return &decoded{entity: entity, sourceID: "line-1", currency: "EUR", invoiceID: "invoice-1", deps: []depRef{{entity: "invoices", id: "invoice-1"}}}
	case "notes":
		return &decoded{entity: entity, sourceID: "note-1", deps: []depRef{{entity: "matters", id: "matter-1"}}}
	case "payments":
		return &decoded{entity: entity, sourceID: "payment-1", currency: "USD", matterID: "matter-1", deps: []depRef{{entity: "matters", id: "matter-1"}}}
	case "payment_allocations":
		return &decoded{entity: entity, sourceID: "alloc-1", currency: "USD", paymentID: "payment-1", invoiceID: "invoice-1", deps: []depRef{{entity: "payments", id: "payment-1"}, {entity: "invoices", id: "invoice-1"}}}
	default:
		return &decoded{entity: entity, sourceID: "row-1"}
	}
}

func assertGenericFinding(t *testing.T, preview Preview, hidden ...string) {
	t.Helper()
	for _, finding := range preview.Findings {
		for _, text := range hidden {
			if strings.Contains(finding.Message, text) {
				t.Fatalf("finding message %q contains %q", finding.Message, text)
			}
		}
	}
}

func jobCount(store *Store) int {
	if store.job == nil {
		return 0
	}
	return len(store.job.records)
}

func jobProjection(store *Store, entity, id string) []byte {
	if store.job == nil {
		return nil
	}
	row, ok := store.job.records[Identity{entity, id}.key()]
	if !ok {
		return nil
	}
	return row.projection
}

func assertHidden(t *testing.T, preview Preview, hidden ...string) {
	t.Helper()
	body := previewJSON(t, preview)
	for _, text := range hidden {
		if strings.Contains(body, text) {
			t.Fatalf("caller-visible preview contains %q", text)
		}
	}
}

type switchAfter struct {
	first, rest []byte
	sawZero     bool
	secondPass  bool
}

func (s *switchAfter) ReadAt(p []byte, off int64) (int, error) {
	src := s.first
	if s.sawZero && off == 0 {
		src = s.rest
		s.secondPass = true
	}
	if off < 0 || off >= int64(len(src)) {
		return 0, io.EOF
	}
	n := copy(p, src[off:])
	if off == 0 {
		s.sawZero = true
	}
	return n, nil
}

func coverage(t *testing.T, preview Preview, entity string) EntityCoverage {
	t.Helper()
	for _, row := range preview.Coverage {
		if row.Entity == entity {
			return row
		}
	}
	t.Fatalf("missing coverage %s", entity)
	return EntityCoverage{}
}

func allDisposition(preview Preview, want string) bool {
	for _, record := range preview.Records {
		if record.Disposition != want {
			return false
		}
	}
	return true
}

func previewJSON(t *testing.T, preview Preview) string {
	t.Helper()
	body, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func mapsClone(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

type cancelAfter struct {
	src    io.ReaderAt
	cancel context.CancelFunc
	once   sync.Once
}

func (c *cancelAfter) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.src.ReadAt(p, off)
	c.once.Do(c.cancel)
	return n, err
}
