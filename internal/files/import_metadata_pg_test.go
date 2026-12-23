package files

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// TestPGIMPORT06StagedFileImportMetadata covers IMPORT-06: authorized staged file
// imports (single publish and files:bulk) retain original source date, category,
// document type, and summary alongside the native immutable file/version and audit
// provenance; missing values and unavailable sources are explicit; client-facing
// permissions stay unchanged; and invalid/unauthorized imports are refused.
func TestPGIMPORT06StagedFileImportMetadata(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	srv := e.server(func(*http.Request) (domain.Principal, error) { return e.staff, nil })
	c := apiClient{t: t, url: srv.URL}

	// 1. Authorized staged upload + publish retaining all 4 historical metadata fields.
	payload := "synthetic historical deposition transcript bytes\n"
	up := stageUpload(t, c, e.open, "depo-2021.txt", payload)
	var pub FileView
	if _, err := c.json("POST", "/api/v1/files", map[string]any{
		"upload_id":     up,
		"matter_id":     e.open,
		"imported":      true,
		"source_date":   "2021-08-19",
		"category_id":   "discovery",
		"document_type": "Deposition Transcript",
		"summary":       "Synthetic deposition of Witness A.",
	}, &pub); err != nil {
		t.Fatal(err)
	}
	if pub.CategoryID == nil || *pub.CategoryID != "discovery" {
		t.Fatalf("native category_id = %v, want discovery", pub.CategoryID)
	}
	if !slices.Contains(pub.LockedFields, "category") {
		t.Fatalf("imported category should be locked, got locked_fields=%v", pub.LockedFields)
	}
	if pub.ImportMetadata == nil ||
		pub.ImportMetadata.SourceDate == nil || *pub.ImportMetadata.SourceDate != "2021-08-19" ||
		pub.ImportMetadata.CategoryID == nil || *pub.ImportMetadata.CategoryID != "discovery" ||
		pub.ImportMetadata.DocumentType == nil || *pub.ImportMetadata.DocumentType != "Deposition Transcript" ||
		pub.ImportMetadata.Summary == nil || *pub.ImportMetadata.Summary != "Synthetic deposition of Witness A." ||
		pub.ImportMetadata.SourceStatus != "available" ||
		pub.ImportMetadata.SourceUnavailableReason != nil ||
		len(pub.ImportMetadata.MissingFields) != 0 {
		t.Fatalf("published import_metadata = %+v", pub.ImportMetadata)
	}
	// Native immutable file version and download match the staged bytes.
	vs, err := e.svc.Versions(ctx, e.staff, pub.ID)
	if err != nil || len(vs) != 1 || vs[0].Number != 1 || vs[0].SHA256 != shaHex([]byte(payload)) || vs[0].SizeBytes != int64(len(payload)) {
		t.Fatalf("immutable versions = %+v %v", vs, err)
	}
	dl, err := e.svc.OpenVersion(ctx, e.staff, pub.ID, vs[0].ID, false)
	if err != nil {
		t.Fatal(err)
	}
	gotBytes, err := io.ReadAll(dl.Body)
	_ = dl.Close()
	if err != nil || string(gotBytes) != payload {
		t.Fatalf("downloaded bytes = %q (%v)", gotBytes, err)
	}
	// Audit provenance retains real importing actor and explicit import metadata entry.
	hist, err := e.svc.History(ctx, e.staff, pub.ID)
	if err != nil {
		t.Fatal(err)
	}
	var sawVersion, sawCategory, sawImportMeta bool
	for _, row := range hist {
		if row.ActorID == nil || *row.ActorID != e.staff.UserID {
			t.Fatalf("audit row lost real importing actor: %+v", row)
		}
		switch row.Field {
		case "version":
			sawVersion = true
		case "category":
			sawCategory = row.NewValue == "discovery"
		case "import_metadata":
			sawImportMeta = strings.Contains(row.NewValue, "source_date=2021-08-19") &&
				strings.Contains(row.NewValue, "category_id=discovery") &&
				strings.Contains(row.NewValue, "document_type=Deposition Transcript") &&
				strings.Contains(row.NewValue, "summary=present") &&
				strings.Contains(row.NewValue, "missing=none")
		}
	}
	if !sawVersion || !sawCategory || !sawImportMeta {
		t.Fatalf("audit history missing provenance rows: %+v", hist)
	}
	// Survives service reopen (database persistence).
	reopened := e.reopen()
	again, err := reopened.Get(ctx, e.staff, pub.ID)
	if err != nil || again.ImportMetadata == nil || *again.ImportMetadata.SourceDate != "2021-08-19" || *again.ImportMetadata.DocumentType != "Deposition Transcript" {
		t.Fatalf("after reopen = %+v (%v)", again, err)
	}
	// Doc Tender respects person-locked imported category.
	sys := domain.Principal{Source: domain.SourceSystem, UserID: e.admin.UserID}
	tender, err := e.svc.ApplyTender(ctx, sys, pub.ID, TenderUpdate{Category: "correspondence"})
	if err != nil || !slices.Contains(tender.Skipped, "category") || *tender.File.CategoryID != "discovery" {
		t.Fatalf("Doc Tender overwrote imported category: %+v (%v)", tender, err)
	}
	// Ordinary category edit changes mutable files.category without altering historical import_metadata.category_id.
	editedCat := "correspondence"
	edited, err := e.svc.UpdateMetadata(ctx, e.staff, pub.ID, Metadata{CategoryID: &editedCat})
	if err != nil || edited.CategoryID == nil || *edited.CategoryID != "correspondence" {
		t.Fatalf("UpdateMetadata category = %+v (%v)", edited, err)
	}
	if edited.ImportMetadata == nil || edited.ImportMetadata.CategoryID == nil || *edited.ImportMetadata.CategoryID != "discovery" || len(edited.ImportMetadata.MissingFields) != 0 {
		t.Fatalf("UpdateMetadata mutated historical import_metadata.category_id: %+v", edited.ImportMetadata)
	}
	// Adding a version must reject import metadata fields before consuming the staged upload.
	verUp := stageUpload(t, c, e.open, "v2.txt", "second version bytes\n")
	if code, _ := c.json("POST", "/api/v1/files/"+string(pub.ID)+"/versions", map[string]any{
		"upload_id": verUp, "imported": true, "source_date": "2022-02-02",
	}, nil); code != http.StatusBadRequest {
		t.Fatalf("addFileVersion with import metadata: got status %d, want 400", code)
	}
	if st := e.uploadStatus(verUp); st != "staged" {
		t.Fatalf("rejected addFileVersion consumed upload: status=%q", st)
	}

	// 2. Bulk staged import: partial missing values and explicit unavailable source.
	upPartial := stageUpload(t, c, e.open, "partial-legacy.txt", "partial legacy file\n")
	upUnavail := stageUpload(t, c, e.open, "unavail-legacy.txt", "placeholder bytes\n")
	var batch struct {
		Data []FileView `json:"data"`
	}
	if _, err := c.json("POST", "/api/v1/files:bulk", map[string]any{
		"items": []map[string]any{
			{
				"upload_id":   upPartial,
				"matter_id":   e.open,
				"imported":    true,
				"source_date": "2020-04-10T09:15:00-05:00",
			},
			{
				"upload_id":                 upUnavail,
				"matter_id":                 e.open,
				"imported":                  true,
				"source_status":             "unavailable",
				"source_unavailable_reason": "legacy DMS metadata export unavailable",
			},
		},
	}, &batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Data) != 2 {
		t.Fatalf("bulk count = %d", len(batch.Data))
	}
	partial := batch.Data[0]
	if partial.ImportMetadata == nil ||
		partial.ImportMetadata.SourceDate == nil || *partial.ImportMetadata.SourceDate != "2020-04-10T14:15:00Z" ||
		partial.ImportMetadata.CategoryID != nil || partial.ImportMetadata.DocumentType != nil || partial.ImportMetadata.Summary != nil ||
		partial.ImportMetadata.SourceStatus != "available" ||
		!slices.Equal(partial.ImportMetadata.MissingFields, []string{"category_id", "document_type", "summary"}) {
		t.Fatalf("partial import_metadata = %+v", partial.ImportMetadata)
	}
	// Later Doc Tender classification on an imported file with missing source category
	// updates native category_id but keeps import_metadata.category_id nil and missing.
	partialTender, err := e.svc.ApplyTender(ctx, sys, partial.ID, TenderUpdate{Category: "correspondence"})
	if err != nil || partialTender.File.CategoryID == nil || *partialTender.File.CategoryID != "correspondence" {
		t.Fatalf("ApplyTender on missing-category import = %+v (%v)", partialTender, err)
	}
	if partialTender.File.ImportMetadata == nil || partialTender.File.ImportMetadata.CategoryID != nil ||
		!slices.Equal(partialTender.File.ImportMetadata.MissingFields, []string{"category_id", "document_type", "summary"}) {
		t.Fatalf("ApplyTender overwrote missing historical category provenance: %+v", partialTender.File.ImportMetadata)
	}
	unavail := batch.Data[1]
	if unavail.ImportMetadata == nil ||
		unavail.ImportMetadata.SourceStatus != "unavailable" ||
		unavail.ImportMetadata.SourceUnavailableReason == nil ||
		*unavail.ImportMetadata.SourceUnavailableReason != "legacy DMS metadata export unavailable" ||
		!slices.Equal(unavail.ImportMetadata.MissingFields, []string{"source_date", "category_id", "document_type", "summary"}) {
		t.Fatalf("unavailable source import_metadata = %+v", unavail.ImportMetadata)
	}

	// 3. Client-facing permissions unchanged: shared imported file omits import_metadata
	// for client reads, and client portal users cannot publish imported metadata.
	sharedUp := stageUpload(t, c, e.open, "shared-import.txt", "shared historical file\n")
	var shared FileView
	if _, err := c.json("POST", "/api/v1/files", map[string]any{
		"upload_id":          sharedUp,
		"matter_id":          e.open,
		"shared_with_client": true,
		"imported":           true,
		"source_date":        "2022-01-05",
		"category_id":        "correspondence",
		"document_type":      "Client Letter",
		"summary":            "Internal firm summary.",
	}, &shared); err != nil {
		t.Fatal(err)
	}
	clientView, err := e.svc.Get(ctx, e.client, shared.ID)
	if err != nil {
		t.Fatalf("client reading shared file: %v", err)
	}
	if clientView.ImportMetadata != nil {
		t.Fatalf("client read exposed internal import_metadata: %+v", clientView.ImportMetadata)
	}
	clientHist, err := e.svc.History(ctx, e.client, shared.ID)
	if err != nil {
		t.Fatalf("client reading shared file history: %v", err)
	}
	for _, row := range clientHist {
		if row.Field == "import_metadata" {
			t.Fatalf("client history exposed internal import_metadata audit row: %+v", row)
		}
	}
	staffSharedHist, err := e.svc.History(ctx, e.staff, shared.ID)
	if err != nil {
		t.Fatalf("staff reading shared file history: %v", err)
	}
	var sawSharedImportMeta bool
	for _, row := range staffSharedHist {
		if row.Field == "import_metadata" {
			sawSharedImportMeta = true
		}
	}
	if !sawSharedImportMeta {
		t.Fatalf("staff history missing import_metadata audit row: %+v", staffSharedHist)
	}

	e.modules(map[string]bool{"client-portal": true})
	portal := domain.Principal{
		Source: domain.SourceModule, ModuleID: "client-portal",
		UserID: e.client.UserID, Roles: []domain.Role{domain.RoleClient},
	}
	open := e.open
	clientUp := e.stage(portal, UploadRequest{FileName: "client-attempt.txt", MatterID: open}, "client bytes\n")
	yes := true
	if _, err := e.svc.PublishUpload(ctx, portal, Publish{UploadID: clientUp, MatterID: &open, Imported: &yes, SourceDate: "2022-01-05"}); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("client publish with imported metadata = %v, want forbidden", err)
	}
	cat := "discovery"
	if _, err := e.svc.PublishUpload(ctx, portal, Publish{UploadID: clientUp, MatterID: &open, CategoryID: &cat}); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("client publish with category_id = %v, want forbidden", err)
	}

	// 4. Negative validation cases leave staged uploads intact and write nothing.
	badUp := stageUpload(t, c, e.open, "bad-meta.txt", "bad metadata test\n")
	for name, body := range map[string]map[string]any{
		"invalid source_date": {
			"upload_id": badUp, "matter_id": e.open, "imported": true, "source_date": "2021-02-30",
		},
		"unknown category_id": {
			"upload_id": badUp, "matter_id": e.open, "imported": true, "category_id": "nonexistent_category",
		},
		"unavailable without reason": {
			"upload_id": badUp, "matter_id": e.open, "imported": true, "source_status": "unavailable",
		},
		"available with unavailable reason": {
			"upload_id": badUp, "matter_id": e.open, "imported": true, "source_status": "available", "source_unavailable_reason": "should fail",
		},
		"imported false with metadata": {
			"upload_id": badUp, "matter_id": e.open, "imported": false, "document_type": "Motion",
		},
		"imported false with category_id": {
			"upload_id": badUp, "matter_id": e.open, "imported": false, "category_id": "discovery",
		},
		"ordinary publish with category_id": {
			"upload_id": badUp, "matter_id": e.open, "category_id": "discovery",
		},
		"missing upload_id": {
			"matter_id": e.open, "imported": true, "source_date": "2021-08-19",
		},
	} {
		if code, _ := c.json("POST", "/api/v1/files", body, nil); code != http.StatusBadRequest {
			t.Fatalf("%s: got status %d, want 400", name, code)
		}
	}
	if st := e.uploadStatus(badUp); st != "staged" {
		t.Fatalf("refused publish changed upload status to %q, want staged", st)
	}
	// PATCH cannot mutate import provenance fields (unknown fields are refused).
	if code, _ := c.json("PATCH", "/api/v1/files/"+string(pub.ID), map[string]any{"source_date": "2019-01-01"}, nil); code != http.StatusBadRequest {
		t.Fatalf("PATCH source_date = %d, want 400", code)
	}
}

// TestPGIMPORT06ConfiguredUploadLimitAndAccessControl is the focused synthetic
// metadata/upload case for IMPORT-06: verifies files.max_upload_bytes enforces the
// configured limit, supports raising the configured limit for required file sizes
// (including sizes above the 2 GiB default), publishes staged multi-chunk uploads
// with retained import metadata, and never weakens access control.
func TestPGIMPORT06ConfiguredUploadLimitAndAccessControl(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()

	// Configure a small synthetic limit first (128 bytes, 64-byte chunks).
	e.set("files.upload_chunk_bytes", "64")
	e.set("files.max_upload_bytes", "128")

	data := bytes.Repeat([]byte("synthetic-import-payload-"), 7) // 175 bytes > 128
	if _, err := e.svc.CreateUpload(ctx, e.staff, UploadRequest{
		FileName:  "large-exhibit.bin",
		MatterID:  e.open,
		SizeBytes: int64(len(data)),
		MediaType: "application/octet-stream",
	}); !isCode(err, domain.CodeValidation) {
		t.Fatalf("upload above configured 128-byte limit = %v, want validation error", err)
	}

	// Non-admin cannot raise files.max_upload_bytes.
	if _, err := e.reg.Set(ctx, "files.max_upload_bytes", "256", e.staff); !errors.Is(err, settings.ErrForbidden) {
		t.Fatalf("non-admin raising files.max_upload_bytes = %v, want settings.ErrForbidden", err)
	}

	// Admin raises files.max_upload_bytes to support the required synthetic size.
	e.set("files.max_upload_bytes", "256")

	// Multi-chunk staged upload + publish with historical import metadata succeeds.
	srv := e.server(func(*http.Request) (domain.Principal, error) { return e.staff, nil })
	c := apiClient{t: t, url: srv.URL}
	var up Upload
	if _, err := c.json("POST", "/api/v1/file-uploads", UploadRequest{
		FileName:  "large-exhibit.bin",
		MatterID:  e.open,
		SizeBytes: int64(len(data)),
		MediaType: "application/octet-stream",
		SHA256:    shaHex(data),
	}, &up); err != nil {
		t.Fatalf("create upload after raising limit: %v", err)
	}
	for off := 0; off < len(data); off += 64 {
		end := off + 64
		if end > len(data) {
			end = len(data)
		}
		hdr := map[string]string{
			"Content-Type":  "application/octet-stream",
			"Content-Range": "bytes " + itoa(off) + "-" + itoa(end-1) + "/" + itoa(len(data)),
		}
		if _, err := c.do("PUT", "/api/v1/file-uploads/"+string(up.ID), bytes.NewReader(data[off:end]), hdr, nil); err != nil {
			t.Fatalf("chunk at %d: %v", off, err)
		}
	}
	if _, err := c.json("POST", "/api/v1/file-uploads/"+string(up.ID)+"/complete", map[string]any{}, nil); err != nil {
		t.Fatalf("complete upload: %v", err)
	}
	var published FileView
	if _, err := c.json("POST", "/api/v1/files", map[string]any{
		"upload_id":     up.ID,
		"matter_id":     e.open,
		"imported":      true,
		"source_date":   "2023-03-10",
		"category_id":   "evidence_media",
		"document_type": "Exhibit Archive",
		"summary":       "Synthetic multi-chunk exhibit imported under configured limit.",
	}, &published); err != nil {
		t.Fatalf("publish under raised limit: %v", err)
	}
	if published.CategoryID == nil || *published.CategoryID != "evidence_media" ||
		published.ImportMetadata == nil || *published.ImportMetadata.SourceDate != "2023-03-10" ||
		len(published.ImportMetadata.MissingFields) != 0 {
		t.Fatalf("published metadata = %+v", published)
	}

	// Verify configuring a >2 GiB limit (5 GiB) allows declaring a 3 GiB upload without a 2 GiB cap.
	e.set("files.max_upload_bytes", "5368709120")
	bigUp, err := e.svc.CreateUpload(ctx, e.staff, UploadRequest{
		FileName:  "video-3gib.mp4",
		MatterID:  e.open,
		SizeBytes: 3 << 30,
		MediaType: "video/mp4",
	})
	if err != nil || bigUp.SizeBytes != 3<<30 {
		t.Fatalf("3 GiB upload under 5 GiB configured limit = %+v (%v)", bigUp, err)
	}

	// Access control remains intact under the raised limit.
	if _, err := e.svc.CreateUpload(ctx, e.accountant, UploadRequest{
		FileName: "acct.bin", MatterID: e.open, SizeBytes: 16,
	}); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("accountant upload under raised limit = %v, want forbidden", err)
	}
	if _, err := e.svc.CreateUpload(ctx, e.client, UploadRequest{
		FileName: "other-matter.bin", MatterID: e.second, SizeBytes: 16,
	}); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("client upload to unrelated matter = %v, want forbidden", err)
	}
	if _, err := e.svc.GetUpload(ctx, e.attorney, bigUp.ID); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("another user reading staff upload = %v, want not_found", err)
	}
}
