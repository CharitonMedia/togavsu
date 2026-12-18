// Package portablepreview composes the contacts ZIP writer with the bounded
// stage preview. The tests stay outside both packages so this lane does not
// change either contract.
//
// WriteContacts publishes full_name and the rest of the contacts projection.
// Store.Stage accepts a contact as ready only when the object is id,
// display_name, and kind. These archives are therefore held, not imported.
// A passing run reproduces that mismatch. It is not clean-install acceptance
// and it is not commit acceptance.
package portablepreview

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/portableexport"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

const (
	exportID     = "exp-e75f52b1-quill"
	probeExport  = "exp-e75f52b1-reed"
	sourceSystem = "harbor-ledger-synthetic"
	datasetID    = "dataset-quill-1842"
	appVersion   = "0.0.0-synthetic-e75f52b1"
	personID     = "cnt-marigold-keene"
	orgID        = "cnt-quill-harbor-co"
	probeID      = "cnt-reed-osprey"
	intakeNote   = "Quay bell rang once.\nThe second line stays in the field."
	personEmail  = "marigold.keene@quill-harbor.test"
	orgEmail     = "desk@quill-harbor.test"
	personPhone  = "+15555501942"
	personStreet = "18 Quill Lane"
	personName   = "Marigold Keene"
	orgName      = "Quill Harbor Cooperative"
	probeName    = "Reed Osprey"
)

func TestContactsExportPreviewShapeBlocksReadyStaging(t *testing.T) {
	archive := writeArchive(t, contactsRequest())
	assertWriterArchive(t, archive)

	store := portableimport.NewStore()
	first := mustStage(t, store, archive)
	assertBlockedPreview(t, first)
	assertPreviewHidesFixture(t, first)

	again := mustStage(t, store, archive)
	assertBlockedPreview(t, again)
	if again.ContentDigest != first.ContentDigest || len(again.ContentDigest) != 64 {
		t.Fatalf("retry digest %q then %q", first.ContentDigest, again.ContentDigest)
	}
	if len(again.Records) != 2 {
		t.Fatalf("retry stored %d records", len(again.Records))
	}

	damaged := corruptArchive(t, archive)
	failed, err := stageArchive(store, damaged)
	if err == nil {
		t.Fatalf("corrupted archive staged: %+v", failed)
	}
	assertTextHidesFixture(t, err.Error())

	probe := writeArchive(t, probeRequest())
	if bytes.Equal(probe, archive) {
		t.Fatal("probe archive matched the staged archive")
	}
	refused, err := stageArchive(store, probe)
	if err == nil || !strings.Contains(err.Error(), "unverified staging job already has an archive") {
		t.Fatalf("different archive after corruption: %v preview %+v", err, refused)
	}
	assertTextHidesFixture(t, err.Error())
	if strings.Contains(err.Error(), probeName) || strings.Contains(err.Error(), probeID) {
		t.Fatalf("scope error included the refused archive: %s", err)
	}

	kept := mustStage(t, store, archive)
	assertBlockedPreview(t, kept)
	if kept.ContentDigest != first.ContentDigest {
		t.Fatal("corrupted archive replaced the current job")
	}
	for _, record := range kept.Records {
		if record.Identity.SourceID == probeID {
			t.Fatal("refused archive was merged into the current job")
		}
	}
}

func contactsRequest() portableexport.ContactsRequest {
	when := time.Date(2026, 3, 14, 11, 22, 0, 0, time.UTC)
	person := portableexport.Contact{
		ID: personID, Kind: "person", FullName: personName, GivenName: "Marigold", FamilyName: "Keene",
		CreatedAt: when, UpdatedAt: when, CreatedBy: "usr-harbor-clerk",
		Emails: []portableexport.Email{{
			ID: "eml-marigold-work", Label: "work", Primary: true, Email: personEmail, EffectiveFrom: "2024-06-01",
		}},
		Phones: []portableexport.Phone{{
			ID: "phn-marigold-work", Label: "work", Primary: true, PhoneE164: personPhone, EffectiveFrom: "2024-06-01",
		}},
		Addresses: []portableexport.Address{{
			ID: "adr-marigold-office", Label: "office", Primary: true,
			Line1: personStreet, City: "North Quill", Region: "QX", PostalCode: "00018", Country: "ZZ",
			EffectiveFrom: "2024-06-01",
		}},
		Tags: []portableexport.Tag{{ID: "tag-quay", Tag: "synthetic-intake"}},
		CustomFields: []portableexport.CustomField{{
			DefinitionID: "fld-quay-note", Key: "quay_note", Label: "Quay note", Type: "long_text", Value: intakeNote,
		}},
	}
	org := portableexport.Contact{
		ID: orgID, Kind: "organization", FullName: orgName, EntityType: "Cooperative",
		CreatedAt: when, UpdatedAt: when, CreatedBy: "usr-harbor-clerk",
		Emails: []portableexport.Email{{
			ID: "eml-harbor-desk", Label: "work", Primary: true, Email: orgEmail,
		}},
	}
	return request(exportID, person, org)
}

func probeRequest() portableexport.ContactsRequest {
	when := time.Date(2026, 3, 14, 11, 22, 0, 0, time.UTC)
	probe := portableexport.Contact{
		ID: probeID, Kind: "person", FullName: probeName,
		CreatedAt: when, UpdatedAt: when, CreatedBy: "usr-harbor-clerk",
	}
	return request(probeExport, probe)
}

func request(exportID string, contacts ...portableexport.Contact) portableexport.ContactsRequest {
	return portableexport.ContactsRequest{
		ExportID: exportID, ApplicationVersion: appVersion,
		Source:    portableexport.SourceIdentity{System: sourceSystem, DatasetID: datasetID},
		CreatedAt: time.Date(2026, 12, 18, 4, 15, 0, 0, time.UTC),
		Gaps:      []portableexport.CoverageCode{portableexport.CoverageSourceOffline},
		Contacts:  contacts,
	}
}

func writeArchive(t *testing.T, req portableexport.ContactsRequest) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := portableexport.WriteContacts(context.Background(), &buf, req); err != nil {
		t.Fatal(err)
	}
	if buf.Len() == 0 {
		t.Fatal("writer published no archive")
	}
	return buf.Bytes()
}

func assertWriterArchive(t *testing.T, archive []byte) {
	t.Helper()
	manifest := readMember(t, archive, "manifest.json")
	var doc struct {
		Format          string `json:"format"`
		FormatVersion   int    `json:"format_version"`
		ExportID        string `json:"export_id"`
		Completeness    string `json:"completeness"`
		SourceSystem    string `json:"source_system"`
		SourceDatasetID string `json:"source_dataset_id"`
		Entities        []struct {
			Name  string `json:"name"`
			Count int    `json:"count"`
		} `json:"entities"`
		Warnings []struct {
			Code   string `json:"code"`
			Detail string `json:"detail"`
		} `json:"warnings"`
	}
	if err := json.Unmarshal(manifest, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Format != "togavsu-portable-data" || doc.FormatVersion != 1 || doc.ExportID != exportID || doc.Completeness != "partial" {
		t.Fatalf("manifest header %+v", doc)
	}
	if doc.SourceSystem != sourceSystem || doc.SourceDatasetID != datasetID {
		t.Fatalf("manifest source %+v", doc)
	}
	if len(doc.Entities) != 1 || doc.Entities[0].Name != "contacts" || doc.Entities[0].Count != 2 {
		t.Fatalf("manifest entities %+v", doc.Entities)
	}
	warnings := map[string]string{}
	for _, warning := range doc.Warnings {
		warnings[warning.Code] = warning.Detail
	}
	if warnings["omitted_dependency"] != "matter_parties" || warnings["unreconciled_source"] != "practice_records" || warnings["source_offline"] != "requested contact source could not be read" {
		t.Fatalf("coverage warnings %+v", doc.Warnings)
	}

	rawLines := strings.Split(strings.TrimSuffix(string(readMember(t, archive, "data/contacts.jsonl")), "\n"), "\n")
	if len(rawLines) != 2 {
		t.Fatalf("jsonl lines %d", len(rawLines))
	}
	seen := map[string]struct{}{}
	var keptNote bool
	for _, line := range rawLines {
		var keys map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &keys); err != nil {
			t.Fatal(err)
		}
		if _, ok := keys["display_name"]; ok {
			t.Fatal("writer emitted display_name")
		}
		if _, ok := keys["full_name"]; !ok {
			t.Fatal("writer omitted full_name")
		}
		var contact struct {
			ID           string `json:"id"`
			Kind         string `json:"kind"`
			FullName     string `json:"full_name"`
			CustomFields []struct {
				Key   string `json:"key"`
				Value string `json:"value"`
			} `json:"custom_fields"`
		}
		if err := json.Unmarshal([]byte(line), &contact); err != nil {
			t.Fatal(err)
		}
		seen[contact.ID] = struct{}{}
		for _, field := range contact.CustomFields {
			if field.Key == "quay_note" && field.Value == intakeNote {
				keptNote = true
			}
		}
	}
	if _, ok := seen[personID]; !ok {
		t.Fatal("writer dropped the person")
	}
	if _, ok := seen[orgID]; !ok {
		t.Fatal("writer dropped the organization")
	}
	if !keptNote {
		t.Fatal("writer dropped the multiline custom field")
	}
	csv := string(readMember(t, archive, "data/contacts.csv"))
	if !strings.Contains(csv, "\""+strings.ReplaceAll(intakeNote, "\"", "\"\"")+"\"") {
		t.Fatal("csv did not quote the multiline custom field")
	}
}

func assertBlockedPreview(t *testing.T, preview portableimport.Preview) {
	t.Helper()
	if preview.DomainWrites != 0 || preview.CommitAllowed {
		t.Fatalf("domain writes %d commit %v", preview.DomainWrites, preview.CommitAllowed)
	}
	if preview.Authorization != "not_evaluated" || preview.SourceBinding != "unverified" {
		t.Fatalf("binding authorization %s source %s", preview.Authorization, preview.SourceBinding)
	}
	if preview.ExportID != exportID || preview.ClaimedSourceSystem != sourceSystem || preview.ClaimedSourceDatasetID != datasetID {
		t.Fatalf("identity export %s system %s dataset %s", preview.ExportID, preview.ClaimedSourceSystem, preview.ClaimedSourceDatasetID)
	}
	if preview.Completeness != "partial" || preview.DeclarationCheck != "passed" || preview.RecordShapeCheck != "findings" || preview.SchemaKeywords != "not_applied" || !preview.ReviewBlocked {
		t.Fatalf("flags completeness %s declaration %s shape %s keywords %s blocked %v", preview.Completeness, preview.DeclarationCheck, preview.RecordShapeCheck, preview.SchemaKeywords, preview.ReviewBlocked)
	}
	if preview.IgnoredTabularViews != 1 || preview.ExcludedModuleMembers != 0 {
		t.Fatalf("views %d modules %d", preview.IgnoredTabularViews, preview.ExcludedModuleMembers)
	}
	if len(preview.Coverage) != 1 {
		t.Fatalf("coverage %+v", preview.Coverage)
	}
	coverage := preview.Coverage[0]
	if coverage.Entity != "contacts" || coverage.Declared != 2 || coverage.Ready != 0 || coverage.Held != 2 || coverage.Status != "held" {
		t.Fatalf("coverage %+v", coverage)
	}
	if len(preview.Records) != 2 || len(preview.Findings) != 2 {
		t.Fatalf("records %d findings %d", len(preview.Records), len(preview.Findings))
	}
	for i, id := range []string{personID, orgID} {
		record := preview.Records[i]
		if record.Disposition == "inserted" || record.Disposition == "unchanged" {
			t.Fatal("archive staged a ready contact; replace this reproducer with acceptance assertions instead of treating that as clean-install or commit acceptance")
		}
		if record.Identity.Entity != "contacts" || record.Identity.SourceID != id || record.Disposition != "held" || record.Posting != "not_applicable" || record.PostingReason != "" || record.Reconciliation != "" {
			t.Fatalf("record %+v", record)
		}
		if len(record.ExportIDs) != 1 || record.ExportIDs[0] != exportID {
			t.Fatalf("export ids %+v", record.ExportIDs)
		}
		finding := preview.Findings[i]
		if finding.Code != "unsupported_field" || finding.Entity != "contacts" || finding.SourceID != id || finding.Message != "record has a field that is not staged" {
			t.Fatalf("finding %+v", finding)
		}
	}
}

func assertPreviewHidesFixture(t *testing.T, preview portableimport.Preview) {
	t.Helper()
	encoded, err := json.Marshal(preview)
	if err != nil {
		t.Fatal(err)
	}
	assertTextHidesFixture(t, string(encoded))
}

func assertTextHidesFixture(t *testing.T, text string) {
	t.Helper()
	for _, hidden := range []string{intakeNote, "Quay bell", personEmail, orgEmail, personPhone, personStreet, personName, orgName, probeName} {
		if strings.Contains(text, hidden) {
			t.Fatalf("published fixture text %q", hidden)
		}
	}
}

func stageArchive(store *portableimport.Store, raw []byte) (portableimport.Preview, error) {
	return store.Stage(context.Background(), bytes.NewReader(raw), int64(len(raw)))
}

func mustStage(t *testing.T, store *portableimport.Store, raw []byte) portableimport.Preview {
	t.Helper()
	preview, err := stageArchive(store, raw)
	if err != nil {
		t.Fatal(err)
	}
	return preview
}

func corruptArchive(t *testing.T, raw []byte) []byte {
	t.Helper()
	out := bytes.Clone(raw)
	signature := []byte{0x50, 0x4b, 0x05, 0x06}
	at := bytes.LastIndex(out, signature)
	if at < 0 {
		t.Fatal("archive has no end of central directory")
	}
	out[at] = 0
	if bytes.Equal(out, raw) {
		t.Fatal("corruption did not change the archive")
	}
	return out
}

func readMember(t *testing.T, raw []byte, name string) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range reader.File {
		if member.Name != name {
			continue
		}
		body, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		contents, err := io.ReadAll(body)
		closeErr := body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
		return contents
	}
	t.Fatalf("missing %s", name)
	return nil
}
