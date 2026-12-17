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
	"sort"
	"strings"
	"sync"
	"testing"
)

const (
	bigMinor     = "9007199254740993"
	documentBody = "DOCUMENT-BYTES-NOT-STAGED"
	csvBody      = "CSV-BODY-NOT-STAGED"
	schemaBody   = "SCHEMA-BODY-NOT-STAGED"
	moduleBody   = "MODULE-BODY-NOT-STAGED"
)

func TestStagePositiveCoreSet(t *testing.T) {
	raw := coreArchive(t, "export-1")
	first := NewStore()
	preview := mustStage(t, first, raw)
	assertNoCommit(t, preview)
	if preview.ReviewBlocked || len(preview.Findings) != 0 {
		t.Fatalf("findings %#v", preview.Findings)
	}
	if preview.Completeness != "complete" || preview.SourceSystem != "synthetic-system" || preview.SourceDatasetID != "dataset-1" {
		t.Fatalf("provenance %+v", preview)
	}
	if len(preview.Records) != 15 || len(first.records) != 15 {
		t.Fatalf("records %d stored %d", len(preview.Records), len(first.records))
	}
	for _, record := range preview.Records {
		if record.Disposition != "inserted" || len(record.ExportIDs) != 1 || record.ExportIDs[0] != "export-1" {
			t.Fatalf("disposition %+v", record)
		}
	}
	assertCoreProjection(t, preview)
	second := NewStore()
	again := mustStage(t, second, raw)
	if again.ContentDigest != preview.ContentDigest || again.ContentDigest != digestRecords(first.records) {
		t.Fatalf("digests %s %s %s", preview.ContentDigest, again.ContentDigest, digestRecords(first.records))
	}
	rerun := mustStage(t, first, raw)
	if rerun.ContentDigest != preview.ContentDigest || len(first.records) != 15 {
		t.Fatalf("rerun changed the store: %d %s", len(first.records), rerun.ContentDigest)
	}
	for _, record := range rerun.Records {
		if record.Disposition != "unchanged" || len(record.ExportIDs) != 1 {
			t.Fatalf("rerun disposition %+v", record)
		}
	}
	encoded := previewJSON(t, preview)
	for _, absent := range []string{documentBody, csvBody, schemaBody, "2026-12-17"} {
		if strings.Contains(encoded, absent) {
			t.Fatalf("preview contains %q", absent)
		}
	}
	if preview.IgnoredTabularViews[0] != "data/contacts.csv" || preview.SchemaValidation != schemaValidationNotApplied {
		t.Fatalf("coverage views %#v", preview.IgnoredTabularViews)
	}
}

func TestStageRerunRemembersDistinctExport(t *testing.T) {
	store := NewStore()
	first := mustStage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`))
	second := mustStage(t, store, contactArchive(t, "export-2", `{"kind":"person","display_name":"Ada","id":"c1"}`))
	if second.ContentDigest != first.ContentDigest || len(store.records) != 1 {
		t.Fatalf("stored %d digest changed", len(store.records))
	}
	record := findRecord(t, second, "contacts", "c1")
	if record.Disposition != "unchanged" || strings.Join(record.ExportIDs, ",") != "export-1,export-2" {
		t.Fatalf("export attempts %+v", record)
	}
	if second.ReviewBlocked {
		t.Fatalf("findings %#v", second.Findings)
	}
}

func TestStageConflictKeepsStoredProjection(t *testing.T) {
	store := NewStore()
	first := mustStage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`))
	second := mustStage(t, store, contactArchive(t, "export-2", `{"id":"c1","display_name":"Grace","kind":"person"}`))
	if second.ContentDigest != first.ContentDigest || !second.ReviewBlocked {
		t.Fatal("conflict changed the digest or stayed reviewable")
	}
	record := findRecord(t, second, "contacts", "c1")
	if record.Disposition != "conflict" || !strings.Contains(string(record.Projection), "Ada") || strings.Contains(string(record.Projection), "Grace") {
		t.Fatalf("projection %+v", record)
	}
	if !hasFinding(second, "conflicting_rerun", "contacts", "c1") || len(store.records) != 1 {
		t.Fatalf("findings %#v", second.Findings)
	}
}

func TestStageMissingDependency(t *testing.T) {
	raw := buildArchive(t, archiveOptions{streams: map[string]string{
		"invoices": jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-missing"},"number":"1001","issued_on":"2024-03-01","currency":"USD"}`),
	}})
	store := NewStore()
	preview := mustStage(t, store, raw)
	if len(store.records) != 0 || !preview.ReviewBlocked {
		t.Fatal("missing dependency was accepted")
	}
	record := findRecord(t, preview, "invoices", "invoice-1")
	if record.Disposition != "held" || !hasFinding(preview, "missing_dependency", "invoices", "invoice-1") {
		t.Fatalf("record %+v findings %#v", record, preview.Findings)
	}
	again := mustStage(t, store, raw)
	if len(store.records) != 0 || len(again.Records) != 1 {
		t.Fatalf("rerun stored %d records %d", len(store.records), len(again.Records))
	}
}

func TestStageMalformedAndUnsupported(t *testing.T) {
	cases := []struct {
		name, entity, line, code, absent string
	}{
		{"bad money", "invoice_lines", `{"id":"line-1","invoice":{"entity":"invoices","id":"invoice-1"},"description":"Fees","amount":{"minor_units":"01","currency":"USD"}}`, "malformed_record", "01"},
		{"bad date", "time_entries", `{"id":"time-1","matter":{"entity":"matters","id":"matter-1"},"work_date":"2024-02-31","minutes":15,"description":"Review"}`, "malformed_record", ""},
		{"self reversal", "trust_ledger", `{"id":"entry-1","account":{"entity":"trust_accounts","id":"trust-1"},"amount":{"minor_units":"-100","currency":"USD"},"kind":"reversal","effective_date":"2020-01-15","reversal_of":{"entity":"trust_ledger","id":"entry-1"}}`, "malformed_record", ""},
		{"paid to date", "invoices", `{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"USD","paid_to_date":"424242"}`, "unsupported_field", "424242"},
		{"sensitive field", "contacts", `{"id":"c1","display_name":"Ada","kind":"person","ssn":"999-00-1234"}`, "unsupported_field", "999-00-1234"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore()
			preview := mustStage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{tc.entity: jsonl(tc.line)}}))
			if len(store.records) != 0 || !hasFinding(preview, tc.code, tc.entity, "") {
				t.Fatalf("stored %d findings %#v", len(store.records), preview.Findings)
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
	if len(preview.Records) != 0 || len(store.records) != 0 || !preview.ReviewBlocked {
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
		"payments": jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"partial":true,"amount":{"minor_units":"434343","currency":"USD"}}`),
	}})
	store := NewStore()
	preview := mustStage(t, store, raw)
	if _, ok := store.records[Identity{"synthetic-system", "dataset-1", "payments", "payment-1"}.key()]; ok {
		t.Fatal("disclosed partial total was stored")
	}
	if !hasFinding(preview, "partial_payment_discloses_total", "payments", "payment-1") || strings.Contains(previewJSON(t, preview), "434343") {
		t.Fatalf("findings %#v", preview.Findings)
	}
	if len(store.records) != 2 {
		t.Fatalf("stored %d", len(store.records))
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
	if payment.Posting != "blocked" || payment.Reconciliation != "matched" || payment.PostingReason != "domain_commit_not_in_this_slice" || !strings.Contains(string(payment.Projection), `"minor_units":"10000"`) {
		t.Fatalf("payment %+v", payment)
	}
	if preview.DomainWrites != 0 || preview.CommitAllowed || len(store.records) != 6 {
		t.Fatalf("stored %d writes %d", len(store.records), preview.DomainWrites)
	}
	rerun := mustStage(t, store, raw)
	if len(store.records) != 6 || !allDisposition(rerun, "unchanged") {
		t.Fatal("rerun duplicated the payment")
	}
}

func TestStageReconciliationMismatch(t *testing.T) {
	store := NewStore()
	preview := mustStage(t, store, paymentArchive(t, "10000", "6000", "1000"))
	if !hasFinding(preview, "reconciliation_mismatch", "payments", "payment-1") {
		t.Fatalf("findings %#v", preview.Findings)
	}
	if _, ok := store.records[Identity{"synthetic-system", "dataset-1", "payments", "payment-1"}.key()]; ok {
		t.Fatal("unreconciled payment was stored")
	}
	assertNoCommit(t, preview)
}

func TestStageCrossMatterPayment(t *testing.T) {
	raw := buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts":            jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`),
		"matters":             jsonl(`{"id":"matter-1","title":"A","client":{"entity":"contacts","id":"c1"}}`, `{"id":"matter-2","title":"B","client":{"entity":"contacts","id":"c1"}}`),
		"invoices":            jsonl(`{"id":"invoice-2","matter":{"entity":"matters","id":"matter-2"},"number":"2000","issued_on":"2024-03-01","currency":"USD"}`),
		"payments":            jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"partial":true}`),
		"payment_allocations": jsonl(`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-2"},"amount":{"minor_units":"6000","currency":"USD"}}`),
	}})
	store := NewStore()
	preview := mustStage(t, store, raw)
	if !hasFinding(preview, "unsupported_posting", "payments", "payment-1") {
		t.Fatalf("findings %#v", preview.Findings)
	}
	if _, ok := store.records[Identity{"synthetic-system", "dataset-1", "payments", "payment-1"}.key()]; ok {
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
		if !hasFinding(preview, "missing_dependency", "file_versions", "ver-1") || !strings.Contains(findingMessage(preview, "missing_dependency"), "documents/file-1/ver-1/original") {
			t.Fatalf("findings %#v", preview.Findings)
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

func TestStageModuleMembersAreExcluded(t *testing.T) {
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{
		streams: map[string]string{"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`)},
		extra:   map[string]string{"modules/sample/data/rows.jsonl": moduleBody},
	}))
	if !hasFinding(preview, "module_data_excluded", "", "") || preview.ExcludedModulePaths[0] != "modules/sample/data/rows.jsonl" {
		t.Fatalf("findings %#v paths %#v", preview.Findings, preview.ExcludedModulePaths)
	}
	if strings.Contains(previewJSON(t, preview), moduleBody) || len(store.records) != 1 {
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

func TestStageMissingProvenanceDoesNotStore(t *testing.T) {
	store := NewStore()
	preview := mustStage(t, store, buildArchive(t, archiveOptions{
		omitProvenance: true,
		streams:        map[string]string{"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`)},
	}))
	if len(store.records) != 0 || !hasFinding(preview, "missing_provenance", "", "") || preview.SourceSystem != "" {
		t.Fatalf("stored %d preview %+v", len(store.records), preview.Findings)
	}
	record := findRecord(t, preview, "contacts", "c1")
	if record.Disposition != "held" || preview.Coverage[0].Status != "held" {
		t.Fatalf("record %+v coverage %+v", record, preview.Coverage)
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
		if !strings.Contains(string(findRecord(t, preview, "matters", "matter-1").Projection), "outside_scope") {
			t.Fatal("withheld reason was dropped")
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
	if preview.ReviewBlocked || len(preview.Records) != 0 || len(store.records) != 0 || preview.CommitAllowed {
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
	if err == nil || !strings.Contains(err.Error(), "duplicate record ID") || len(store.records) != 0 {
		t.Fatalf("err %v stored %d", err, len(store.records))
	}
}

func TestStageCancellation(t *testing.T) {
	raw := contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)
	store := NewStore()
	if _, err := stage(t, store, raw); err != nil {
		t.Fatal(err)
	}
	digest := digestRecords(store.records)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	reader := bytes.NewReader(raw)
	if _, err := store.Stage(ctx, reader, reader.Size()); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if digestRecords(store.records) != digest {
		t.Fatal("cancelled stage changed the store")
	}
	ctx, cancel = context.WithCancel(context.Background())
	wrapper := &cancelAfter{src: bytes.NewReader(raw), cancel: cancel}
	if _, err := store.Stage(ctx, wrapper, int64(len(raw))); !errors.Is(err, context.Canceled) {
		t.Fatalf("mid-read err %v", err)
	}
	if digestRecords(store.records) != digest || len(store.records) != 1 {
		t.Fatal("mid-read cancellation changed the store")
	}
}

func TestStageLimits(t *testing.T) {
	two := buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`, `{"id":"c2","display_name":"Grace","kind":"organization"}`),
	}})
	t.Run("records", func(t *testing.T) {
		store := NewStore()
		store.maxRecords = 1
		if _, err := stage(t, store, two); err == nil || !strings.Contains(err.Error(), "record limit") || len(store.records) != 0 {
			t.Fatalf("err %v stored %d", err, len(store.records))
		}
	})
	t.Run("store capacity", func(t *testing.T) {
		store := NewStore()
		mustStage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`))
		store.maxRecords = 1
		if _, err := stage(t, store, contactArchive(t, "export-2", `{"id":"c2","display_name":"Grace","kind":"person"}`)); err == nil || !strings.Contains(err.Error(), "record limit") {
			t.Fatal(err)
		}
		if len(store.records) != 1 {
			t.Fatalf("stored %d", len(store.records))
		}
	})
	t.Run("projection", func(t *testing.T) {
		store := NewStore()
		store.maxProjectionBytes = 1
		if _, err := stage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`)); err == nil || !strings.Contains(err.Error(), "projection limit") || len(store.records) != 0 {
			t.Fatalf("err %v stored %d", err, len(store.records))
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
			streams: map[string]string{"widgets": jsonl(`{"id":"widget-1"}`)},
			extra:   map[string]string{"modules/sample/data/rows.jsonl": moduleBody},
		})
		if _, err := stage(t, store, raw); err == nil || !strings.Contains(err.Error(), "finding limit") || len(store.records) != 0 {
			t.Fatalf("err %v stored %d", err, len(store.records))
		}
	})
	t.Run("attempts", func(t *testing.T) {
		store := NewStore()
		store.maxExportAttempts = 1
		first := mustStage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`))
		second := mustStage(t, store, contactArchive(t, "export-2", `{"id":"c1","display_name":"Ada","kind":"person"}`))
		record := findRecord(t, second, "contacts", "c1")
		if !hasFinding(second, "attempt_limit", "contacts", "c1") || len(record.ExportIDs) != 1 || second.ContentDigest != first.ContentDigest {
			t.Fatalf("record %+v findings %#v", record, second.Findings)
		}
	})
}

func TestStageBadArchiveDoesNotDropStore(t *testing.T) {
	store := NewStore()
	mustStage(t, store, contactArchive(t, "export-1", `{"id":"c1","display_name":"Ada","kind":"person"}`))
	_, err := stage(t, store, buildArchive(t, archiveOptions{streams: map[string]string{
		"contacts": jsonl(`{"id":"c1","display_name":"Ada","kind":"person"}`, `{"id":"c1","display_name":"Ada","kind":"person"}`),
	}}))
	if err == nil || len(store.records) != 1 {
		t.Fatalf("err %v stored %d", err, len(store.records))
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
	if len(store.records) != 1 {
		t.Fatalf("stored %d", len(store.records))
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
		"trust_accounts": jsonl(`{"id":"trust-1","name":"IOLTA","currency":"USD"}`),
		"trust_ledger":   jsonl(`{"id":"entry-1","account":{"entity":"trust_accounts","id":"trust-1"},"amount":{"minor_units":"100","currency":"USD"},"kind":"transfer","effective_date":"2020-01-15"}`),
	}}))
	if !hasFinding(preview, "unsupported_posting", "trust_ledger", "entry-1") || preview.DomainWrites != 0 {
		t.Fatalf("findings %#v", preview.Findings)
	}
}

func assertCoreProjection(t *testing.T, preview Preview) {
	t.Helper()
	var previous string
	for _, record := range preview.Records {
		if previous != "" && entityRank(previous) > entityRank(record.Identity.Entity) {
			t.Fatalf("unordered %s after %s", record.Identity.Entity, previous)
		}
		previous = record.Identity.Entity
	}
	line := findRecord(t, preview, "invoice_lines", "line-1")
	if !strings.Contains(string(line.Projection), bigMinor) {
		t.Fatalf("line %s", line.Projection)
	}
	payment := findRecord(t, preview, "payments", "payment-1")
	if payment.Posting != "blocked" || payment.PostingReason != "partial_payment" || payment.Reconciliation != "partial" || strings.Contains(string(payment.Projection), "minor_units") {
		t.Fatalf("payment %+v", payment)
	}
	entry := findRecord(t, preview, "trust_ledger", "entry-1")
	reversal := findRecord(t, preview, "trust_ledger", "entry-2")
	if !strings.Contains(string(entry.Projection), "2020-01-15") || !strings.Contains(string(reversal.Projection), "2020-02-01") {
		t.Fatalf("dates %s %s", entry.Projection, reversal.Projection)
	}
	if entry.Posting != "blocked" || entry.PostingReason != "ledger_append_not_in_this_slice" {
		t.Fatalf("ledger posting %+v", entry)
	}
	version := findRecord(t, preview, "file_versions", "ver-1")
	if !strings.Contains(string(version.Projection), "documents/file-1/ver-1/original") || version.Posting != "not_applicable" {
		t.Fatalf("version %+v", version)
	}
	file := findRecord(t, preview, "files", "file-1")
	if !strings.Contains(string(file.Projection), "outside_scope") || strings.Contains(string(file.Projection), `"id":"contact-hidden"`) {
		t.Fatalf("file %s", file.Projection)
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
			"contacts":            jsonl(`{"id":"contact-1","display_name":"Synthetic Client","kind":"person"}`, `{"id":"contact-2","display_name":"Synthetic Firm","kind":"organization"}`),
			"matters":             jsonl(`{"id":"matter-1","title":"Synthetic v. Example","client":{"entity":"contacts","id":"contact-1"}}`),
			"matter_parties":      jsonl(`{"id":"party-1","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","id":"contact-1"},"role":"client"}`),
			"notes":               jsonl(`{"id":"note-1","matter":{"entity":"matters","id":"matter-1"},"body":"Synthetic note"}`),
			"time_entries":        jsonl(`{"id":"time-1","matter":{"entity":"matters","id":"matter-1"},"work_date":"2024-02-03","minutes":90,"description":"Review"}`),
			"invoices":            jsonl(`{"id":"invoice-1","matter":{"entity":"matters","id":"matter-1"},"number":"1001","issued_on":"2024-03-01","currency":"USD"}`),
			"invoice_lines":       jsonl(`{"id":"line-1","invoice":{"entity":"invoices","id":"invoice-1"},"description":"Fees","amount":{"minor_units":"` + bigMinor + `","currency":"USD"}}`),
			"payments":            jsonl(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"partial":true,"effective_date":"2024-03-15"}`),
			"payment_allocations": jsonl(`{"id":"alloc-1","payment":{"entity":"payments","id":"payment-1"},"invoice":{"entity":"invoices","id":"invoice-1"},"amount":{"minor_units":"6000","currency":"USD"}}`),
			"trust_accounts":      jsonl(`{"id":"trust-1","name":"IOLTA","currency":"USD"}`),
			"trust_ledger": jsonl(
				`{"id":"entry-1","account":{"entity":"trust_accounts","id":"trust-1"},"amount":{"minor_units":"10000","currency":"USD"},"kind":"deposit","effective_date":"2020-01-15"}`,
				`{"id":"entry-2","account":{"entity":"trust_accounts","id":"trust-1"},"amount":{"minor_units":"-1000","currency":"USD"},"kind":"reversal","effective_date":"2020-02-01","reversal_of":{"entity":"trust_ledger","id":"entry-1"}}`,
			),
			"files":         jsonl(`{"id":"file-1","name":"retainer.pdf","matter":{"entity":"matters","id":"matter-1"},"contact":{"entity":"contacts","withheld":true,"reason":"outside_scope"}}`),
			"file_versions": jsonl(fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"sha256":%q,"size":%d,"mime":"application/pdf"}`, hash, len(documentBody))),
		},
		extra: map[string]string{
			"documents/file-1/ver-1/original": documentBody,
			"data/contacts.csv":               csvBody,
			"schemas/contacts.schema.json":    schemaBody,
		},
	})
}

func paymentArchive(t *testing.T, total, first, second string) []byte {
	t.Helper()
	payment := fmt.Sprintf(`{"id":"payment-1","matter":{"entity":"matters","id":"matter-1"},"partial":false,"amount":{"minor_units":%q,"currency":"USD"}}`, total)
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
	system, dataset, exportID, completeness string
	streams                                 map[string]string
	extra                                   map[string]string
	omitProvenance                          bool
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
		Name  string `json:"name"`
		Count uint64 `json:"count"`
	}
	names := make([]string, 0, len(opt.streams))
	for name := range opt.streams {
		names = append(names, name)
	}
	sort.Strings(names)
	entities := make([]entityCount, 0, len(names))
	for _, name := range names {
		entities = append(entities, entityCount{Name: name, Count: recordCount(opt.streams[name])})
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

func findingMessage(preview Preview, code string) string {
	for _, finding := range preview.Findings {
		if finding.Code == code {
			return finding.Message
		}
	}
	return ""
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
