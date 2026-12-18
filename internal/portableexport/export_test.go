package portableexport

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

func TestWriteContactsVerifiesStableProjection(t *testing.T) {
	req := sampleRequest()
	originalEmail := req.Contacts[0].Emails[0].Email
	var first, second bytes.Buffer
	if err := WriteContacts(context.Background(), &first, req); err != nil {
		t.Fatal(err)
	}
	if err := WriteContacts(context.Background(), &second, req); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Bytes(), second.Bytes()) {
		t.Fatal("same projection produced different archives")
	}
	if req.Contacts[0].Emails[0].Email != originalEmail || req.Contacts[0].ID != "contact-b" {
		t.Fatal("writer mutated the caller projection")
	}
	blob := first.Bytes()
	header := verifyArchive(t, blob)
	if header.Completeness != "partial" || header.ExportID != "synthetic-contacts" || header.CreatedAt.Nanosecond() != 125_000_000 {
		t.Fatalf("header: %+v", header)
	}
	files := unzip(t, blob)
	for _, name := range []string{"manifest.json", "README.txt", "schemas/contacts.schema.json", "data/contacts.jsonl", "data/contacts.csv", "checksums.sha256"} {
		if _, ok := files[name]; !ok {
			t.Fatalf("missing %s", name)
		}
	}
	if _, ok := files["data/matters.jsonl"]; ok {
		t.Fatal("contacts writer published a matters stream")
	}
	if files["schemas/contacts.schema.json"] != contactSchema {
		t.Fatal("bundled schema bytes drifted")
	}
	if !strings.Contains(files["README.txt"], "TOGAVBK1") || !strings.Contains(files["checksums.sha256"], "  ") {
		t.Fatal("readme or checksum format is wrong")
	}
	var manifest manifestDoc
	if err := json.Unmarshal([]byte(files["manifest.json"]), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.FormatVersion != 1 || manifest.Entities[0].Count != 2 || manifest.Entities[0].Schema != schemaPath {
		t.Fatalf("manifest entities: %+v", manifest.Entities)
	}
	if !warningCodes(manifest)["omitted_dependency"] || !warningCodes(manifest)["unreconciled_source"] {
		t.Fatalf("warnings: %+v", manifest.Warnings)
	}
	lines := strings.Split(strings.TrimSuffix(files["data/contacts.jsonl"], "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], `{"id":"contact-a"`) {
		t.Fatalf("jsonl order: %q", lines)
	}
	var row struct {
		ID        string `json:"id"`
		CreatedAt string `json:"created_at"`
		Emails    []struct {
			ID      string `json:"id"`
			Primary bool   `json:"primary"`
			Email   string `json:"email"`
		} `json:"emails"`
		SSN    string           `json:"ssn_ein"`
		Custom []map[string]any `json:"custom_fields"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &row); err != nil {
		t.Fatal(err)
	}
	if row.CreatedAt != "2024-05-06T13:08:09Z" || row.SSN != "idn-sample-7" || row.Emails[0].ID != "email-a" || row.Emails[0].Primary {
		t.Fatalf("row: %+v", row)
	}
	var withheld bool
	for _, field := range row.Custom {
		if field["definition_id"] == "field-hidden" {
			withheld = true
			if _, ok := field["value"]; ok {
				t.Fatal("withheld custom field kept a value")
			}
		}
		if field["definition_id"] == "field-other" && field["value"] != "contact-b" {
			t.Fatalf("authorized contact link: %#v", field)
		}
	}
	if !withheld {
		t.Fatal("missing withheld custom field")
	}
	if strings.Contains(files["data/contacts.csv"], "idn-sample-7") || !strings.Contains(files["data/contacts.csv"], `"'=Example, Person"`) || !strings.Contains(files["data/contacts.csv"], "ada@example.com") || strings.Contains(files["data/contacts.csv"], "other@example.com") {
		t.Fatalf("csv projection: %s", files["data/contacts.csv"])
	}
	if !strings.Contains(files["data/contacts.csv"], "'+16605550100") || strings.Contains(files["data/contacts.csv"], "+16605550199") {
		t.Fatal("csv primary phone was not the authorized primary")
	}
	if strings.Contains(string(blob), "contact-walled") || strings.Contains(string(blob), sealPrefix) {
		t.Fatal("archive published a withheld id or sealed value")
	}
}

func TestWriteContactsPartialCoverage(t *testing.T) {
	req := sampleRequest()
	req.Categories = []string{"contacts", "documents", "caller-secret-category"}
	req.Gaps = []CoverageCode{CoverageSourceOffline}
	req.Contacts[1].HistoryUnavailable = true
	req.Contacts[1].Identifier = Identifier{Plain: "idn-hidden-unavailable", Unavailable: true}
	var buf bytes.Buffer
	if err := WriteContacts(context.Background(), &buf, req); err != nil {
		t.Fatal(err)
	}
	files := unzip(t, buf.Bytes())
	header := verifyArchive(t, buf.Bytes())
	if header.Completeness != "partial" {
		t.Fatal(header.Completeness)
	}
	if _, ok := files["data/matters.jsonl"]; ok {
		t.Fatal("unsupported category became a stream")
	}
	var manifest manifestDoc
	if err := json.Unmarshal([]byte(files["manifest.json"]), &manifest); err != nil {
		t.Fatal(err)
	}
	codes := warningCodes(manifest)
	for _, code := range []string{"unsupported_category", "source_offline", "unavailable_contact_history", "unavailable_identifier"} {
		if !codes[code] {
			t.Fatalf("missing %s in %+v", code, manifest.Warnings)
		}
	}
	for _, warning := range manifest.Warnings {
		if warning.Code == "unsupported_category" && warning.Detail != "documents" && warning.Detail != "other" {
			t.Fatalf("warning copied caller text: %+v", warning)
		}
	}
	var sawDocuments bool
	for _, exclusion := range manifest.Exclusions {
		if exclusion.Source == "documents" {
			sawDocuments = true
		}
	}
	if sawDocuments || strings.Contains(buf.String(), "caller-secret-category") || strings.Contains(buf.String(), "idn-hidden-unavailable") || strings.Contains(files["data/contacts.jsonl"], "email-z") {
		t.Fatal("requested documents were excluded, or hidden text was published")
	}
	if !strings.Contains(files["data/contacts.jsonl"], `"history":{"reason":"unavailable_source"}`) {
		t.Fatal("unavailable history was not explicit")
	}
}

func TestWriteContactsOmitsRedactedIdentifier(t *testing.T) {
	req := sampleRequest()
	req.Contacts[1].Identifier = Identifier{Plain: "idn-redacted-sample", Included: false}
	var buf bytes.Buffer
	if err := WriteContacts(context.Background(), &buf, req); err != nil {
		t.Fatal(err)
	}
	verifyArchive(t, buf.Bytes())
	if strings.Contains(buf.String(), "idn-redacted-sample") || strings.Contains(buf.String(), "unavailable_identifier") {
		t.Fatal("redacted identifier changed coverage or leaked")
	}
}

func TestWriteContactsEmptyStream(t *testing.T) {
	req := sampleRequest()
	req.Contacts = nil
	var buf bytes.Buffer
	if err := WriteContacts(context.Background(), &buf, req); err != nil {
		t.Fatal(err)
	}
	header := verifyArchive(t, buf.Bytes())
	files := unzip(t, buf.Bytes())
	if header.Completeness != "partial" || files["data/contacts.jsonl"] != "" {
		t.Fatalf("empty stream: %q %s", files["data/contacts.jsonl"], header.Completeness)
	}
	if !strings.HasPrefix(files["data/contacts.csv"], "id,kind,") {
		t.Fatal("empty csv lost its header")
	}
}

func TestWriteContactsCancellationPublishesNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var buf bytes.Buffer
	if err := WriteContacts(ctx, &buf, sampleRequest()); !errors.Is(err, context.Canceled) || buf.Len() != 0 {
		t.Fatalf("write: %v bytes=%d", err, buf.Len())
	}
}

func TestWriteContactsFailedWrite(t *testing.T) {
	if err := WriteContacts(context.Background(), failWriter{err: errors.New("disk full")}, sampleRequest()); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatal(err)
	}
	writer := partialWriter{}
	if err := WriteContacts(context.Background(), &writer, sampleRequest()); err == nil || !strings.Contains(err.Error(), "short write") || writer.n != 1 {
		t.Fatalf("short write: %v n=%d", err, writer.n)
	}
}

func TestWriteContactsRejectsUnpublishableInput(t *testing.T) {
	cases := []struct {
		name string
		edit func(*ContactsRequest)
		want error
		text string
	}{
		{name: "duplicate", edit: func(r *ContactsRequest) { r.Contacts = append(r.Contacts, r.Contacts[0]) }, want: errDuplicate},
		{name: "sealed identifier", edit: func(r *ContactsRequest) {
			r.Contacts[0].Identifier = Identifier{Plain: "enc:v1:AAAA", Included: true}
		}, want: errSealed},
		{name: "sealed name", edit: func(r *ContactsRequest) { r.Contacts[0].FullName = "enc:v1:AAAA" }, want: errSealed},
		{name: "secret field", edit: func(r *ContactsRequest) {
			r.Contacts[0].CustomFields = []CustomField{{DefinitionID: "field-secret", Key: "ssn_ein_ciphertext", Label: "SSN", Type: "text", Value: "x"}}
		}, want: errSecret},
		{name: "bad kind", edit: func(r *ContactsRequest) { r.Contacts[0].Kind = "firm" }, text: "kind"},
		{name: "bad date", edit: func(r *ContactsRequest) { r.Contacts[0].DateOfBirth = "May 4" }, text: "date"},
		{name: "empty export", edit: func(r *ContactsRequest) { r.ExportID = "" }, text: "export_id"},
		{name: "unknown gap", edit: func(r *ContactsRequest) { r.Gaps = []CoverageCode{"hidden-gap-token"} }, text: "coverage gap"},
		{name: "bad phone", edit: func(r *ContactsRequest) { r.Contacts[0].Phones[0].PhoneE164 = "660-555-0100" }, text: "phone"},
		{name: "missing source", edit: func(r *ContactsRequest) { r.Source.DatasetID = "" }, text: "source_dataset_id"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := sampleRequest()
			tc.edit(&req)
			var buf bytes.Buffer
			err := WriteContacts(context.Background(), &buf, req)
			if err == nil || buf.Len() != 0 {
				t.Fatalf("err=%v bytes=%d", err, buf.Len())
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			if tc.text != "" && !strings.Contains(err.Error(), tc.text) {
				t.Fatal(err)
			}
			if strings.Contains(err.Error(), "hidden-gap-token") {
				t.Fatal(err)
			}
		})
	}
}

func TestCommandVerifiesWrittenArchive(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteContacts(context.Background(), &buf, sampleRequest()); err != nil {
		t.Fatal(err)
	}
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "archive.zip")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "run", "./cmd/verify-portable-integrity", "-archive", path, "-core-schemas")
	cmd.Dir = filepath.Join(filepath.Dir(file), "..", "..")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("verifier: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("Declared completeness: partial.")) || !bytes.Contains(out, []byte("Bundled core schema declarations verified.")) {
		t.Fatalf("verifier output: %s", out)
	}
}

func sampleRequest() ContactsRequest {
	when := time.Date(2024, 5, 6, 7, 8, 9, 0, time.FixedZone("CST", -6*3600))
	ada := Contact{
		ID: "contact-a", Kind: "person", FullName: "=Example, Person", GivenName: "Example", FamilyName: "Person",
		Archived: true, CreatedAt: when, UpdatedAt: when, CreatedBy: "user-1",
		Emails: []Email{
			{ID: "email-z", Label: "work", Primary: true, Email: "ada@example.com", EffectiveFrom: "2020-01-01"},
			{ID: "email-a", Label: "other", Email: "other@example.com", EffectiveFrom: "2020-01-01"},
		},
		Phones: []Phone{
			{ID: "phone-z", Label: "work", Primary: true, PhoneE164: "+16605550100", EffectiveFrom: "2020-01-01"},
			{ID: "phone-a", Label: "home", PhoneE164: "+16605550199", EffectiveFrom: "2020-01-01"},
		},
		Addresses:  []Address{{ID: "addr-1", Label: "office", Primary: true, Line1: "1 Main", City: "Kirksville", Region: "MO", PostalCode: "63501", Country: "US", EffectiveFrom: "2020-01-01"}},
		Tags:       []Tag{{ID: "tag-1", Tag: "client"}},
		Identifier: Identifier{Plain: "idn-sample-7", Included: true},
		CustomFields: []CustomField{
			{DefinitionID: "field-other", Key: "other_contact", Label: "Other contact", Type: "contact", Value: "contact-b"},
			{DefinitionID: "field-hidden", Key: "related_contact", Label: "Related contact", Type: "contact", Withheld: true},
			{DefinitionID: "field-employer", Key: "employer", Label: "Employer", Type: "text", Value: "Example Firm"},
		},
	}
	other := Contact{
		ID: "contact-b", Kind: "organization", FullName: "Other Org", EntityType: "LLC",
		CreatedAt: when, UpdatedAt: when, CreatedBy: "user-1",
		Emails: []Email{{ID: "email-b", Label: "work", Primary: false, Email: "late@example.com"}},
		Phones: []Phone{{ID: "phone-b", Label: "work", Primary: true, PhoneE164: "+16605550101"}},
	}
	return ContactsRequest{
		ExportID: "synthetic-contacts", ApplicationVersion: "dev",
		Source:    SourceIdentity{System: "sample-system", DatasetID: "dataset-sample-1"},
		CreatedAt: time.Date(2026, 12, 16, 9, 30, 0, 125_000_000, time.FixedZone("CST", -6*3600)),
		Contacts:  []Contact{other, ada},
	}
}

func TestWriteContactsKeepsMultilineCustomFields(t *testing.T) {
	req := sampleRequest()
	const note = "First line\r\nSecond line"
	req.Contacts[1].CustomFields = append(req.Contacts[1].CustomFields, CustomField{
		DefinitionID: "field-note", Key: "intake_note", Label: "Intake note", Type: "long_text", Value: note,
	})
	var buf bytes.Buffer
	if err := WriteContacts(context.Background(), &buf, req); err != nil {
		t.Fatal(err)
	}
	verifyArchive(t, buf.Bytes())
	files := unzip(t, buf.Bytes())
	if strings.Contains(files["data/contacts.jsonl"], "\r\nSecond") {
		t.Fatal("jsonl record was split by a custom-field newline")
	}
	if !strings.Contains(files["data/contacts.jsonl"], `First line\r\nSecond line`) {
		t.Fatal("jsonl dropped the multiline custom field")
	}
	if !strings.Contains(files["data/contacts.csv"], "\"First line\r\nSecond line\"") {
		t.Fatalf("csv did not quote the multiline field: %s", files["data/contacts.csv"])
	}
	sealed := sampleRequest()
	sealed.Contacts[1].CustomFields = append(sealed.Contacts[1].CustomFields, CustomField{
		DefinitionID: "field-note", Key: "intake_note", Label: "Intake note", Type: "long_text", Value: "First line\nenc:v1:sealed-note",
	})
	buf.Reset()
	if err := WriteContacts(context.Background(), &buf, sealed); !errors.Is(err, errSealed) || buf.Len() != 0 {
		t.Fatalf("sealed multiline value: %v bytes=%d", err, buf.Len())
	}
}

func TestWriteContactsRejectsDocumentsOnlyBeforeContactInput(t *testing.T) {
	req := sampleRequest()
	req.Categories = []string{"documents"}
	req.Contacts[0].ID = "sentinel-hidden-id"
	req.Contacts[0].FullName = "sentinel-hidden-name"
	req.Contacts[0].Kind = "not-a-kind"
	var buf bytes.Buffer
	err := WriteContacts(context.Background(), &buf, req)
	if !errors.Is(err, errScope) || buf.Len() != 0 || strings.Contains(err.Error(), "sentinel-hidden") {
		t.Fatalf("err=%v bytes=%d", err, buf.Len())
	}
}

func TestWriteContactsPreservesCallerSourceIdentity(t *testing.T) {
	first := sampleRequest()
	second := sampleRequest()
	second.ExportID = "export-sample-other"
	second.CreatedAt = first.CreatedAt.Add(time.Hour)
	var a, b bytes.Buffer
	if err := WriteContacts(context.Background(), &a, first); err != nil {
		t.Fatal(err)
	}
	if err := WriteContacts(context.Background(), &b, second); err != nil {
		t.Fatal(err)
	}
	left := manifestOf(t, a.Bytes())
	right := manifestOf(t, b.Bytes())
	if left.SourceSystem != "sample-system" || left.SourceDatasetID != "dataset-sample-1" {
		t.Fatalf("source: %+v", left)
	}
	if left.SourceSystem != right.SourceSystem || left.SourceDatasetID != right.SourceDatasetID {
		t.Fatalf("source changed across exports: %+v %+v", left, right)
	}
	if left.SourceDatasetID == left.ExportID || right.SourceDatasetID == right.ExportID {
		t.Fatal("source dataset id was copied from the export id")
	}
}

func TestWriteContactsHiddenValuesDoNotChangeBytes(t *testing.T) {
	left := sampleRequest()
	right := sampleRequest()
	left.Contacts[0].HistoryUnavailable = true
	left.Contacts[0].Emails[0].Email = "history-hidden-left@example.test"
	right.Contacts[0].HistoryUnavailable = true
	right.Contacts[0].Emails = nil
	right.Contacts[0].Phones = nil
	left.Contacts[1].Identifier = Identifier{Plain: "hidden-plain-alpha", Included: false}
	right.Contacts[1].Identifier = Identifier{Plain: "enc:v1:hidden-plain-beta", Included: false}
	left.Contacts[1].CustomFields[1].Value = "link-hidden-alpha"
	right.Contacts[1].CustomFields[1].Value = "link-hidden-beta"
	var a, b bytes.Buffer
	if err := WriteContacts(context.Background(), &a, left); err != nil {
		t.Fatal(err)
	}
	if err := WriteContacts(context.Background(), &b, right); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Fatal("unauthorized values changed the archive")
	}
	text := a.String()
	for _, hidden := range []string{"history-hidden-left", "hidden-plain-alpha", "hidden-plain-beta", "link-hidden-alpha", "link-hidden-beta", sealPrefix} {
		if strings.Contains(text, hidden) {
			t.Fatalf("published %s", hidden)
		}
	}
	verifyArchive(t, a.Bytes())
}

func verifyArchive(t *testing.T, blob []byte) portabledata.ManifestHeader {
	t.Helper()
	reader := bytes.NewReader(blob)
	if err := portabledata.VerifyIntegrity(context.Background(), reader, reader.Size()); err != nil {
		t.Fatal(err)
	}
	reader = bytes.NewReader(blob)
	if _, err := portabledata.VerifyManifestHeader(context.Background(), reader, reader.Size()); err != nil {
		t.Fatal(err)
	}
	reader = bytes.NewReader(blob)
	if _, err := portabledata.VerifyCoreRecordStreams(context.Background(), reader, reader.Size()); err != nil {
		t.Fatal(err)
	}
	reader = bytes.NewReader(blob)
	if _, err := portabledata.VerifyCoreInventory(context.Background(), reader, reader.Size()); err != nil {
		t.Fatal(err)
	}
	reader = bytes.NewReader(blob)
	header, err := portabledata.VerifyCoreSchemas(context.Background(), reader, reader.Size())
	if err != nil {
		t.Fatal(err)
	}
	return header
}

func manifestOf(t *testing.T, blob []byte) manifestDoc {
	t.Helper()
	files := unzip(t, blob)
	var manifest manifestDoc
	if err := json.Unmarshal([]byte(files["manifest.json"]), &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest
}

func unzip(t *testing.T, blob []byte) map[string]string {
	t.Helper()
	archive, err := zip.NewReader(bytes.NewReader(blob), int64(len(blob)))
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]string, len(archive.File))
	for _, member := range archive.File {
		input, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(input)
		input.Close()
		if err != nil {
			t.Fatal(err)
		}
		out[member.Name] = string(body)
	}
	return out
}

func warningCodes(manifest manifestDoc) map[string]bool {
	out := make(map[string]bool, len(manifest.Warnings))
	for _, warning := range manifest.Warnings {
		out[warning.Code] = true
	}
	return out
}

type failWriter struct{ err error }

func (w failWriter) Write([]byte) (int, error) { return 0, w.err }

type partialWriter struct{ n int }

func (w *partialWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.n = 1
	return 1, nil
}
