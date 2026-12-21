package portableimport

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
	"github.com/CharitonMedia/togavsu/internal/portableexport"
)

func TestMixedManifestWarningsPreserveKnownCoverage(t *testing.T) {
	var archive parsedArchive
	archive.readManifestWarnings([]byte(`["unrecognized text",` +
		`"Only basic contact records are included. Related records and document bytes are omitted.",` +
		`{"code":"source_offline","detail":"unpublished raw text"}]`))
	preview := publicPreview(archive, nil, "inserted")
	if preview.ReviewBlocked || len(preview.Findings) != 2 ||
		!hasFinding(preview, "basic_contacts_only", "contacts", "") ||
		!hasFinding(preview, "source_offline", "contacts", "") {
		t.Fatalf("mixed manifest coverage warnings: %+v", preview.Findings)
	}
	assertHidden(t, preview, "unrecognized text", "unpublished raw text")
}

func TestContactShapeCompatibility(t *testing.T) {
	cases := []struct {
		name, line, disposition, code string
		id                            string
		want, absent                  []string
	}{
		{
			name: "display name", line: `{"id":"c1","display_name":"Ada","kind":"person"}`, disposition: "inserted",
			want: []string{`"full_name":"Ada"`}, absent: []string{`"display_name"`},
		},
		{
			name: "canonical", line: `{"id":"c1","kind":"organization","full_name":"Ada Firm","archived":true}`, disposition: "inserted",
			want: []string{`"full_name":"Ada Firm"`, `"archived":true`},
		},
		{
			name: "empty canonical name", line: `{"id":"c1","kind":"person","full_name":""}`, disposition: "held", code: "malformed_record",
		},
		{
			name: "padded canonical name", line: `{"id":"c1","kind":"person","full_name":" Ada "}`, disposition: "held", code: "malformed_record",
		},
		{
			name: "canonical tab and whitespace", line: `{"id":"c1","kind":"person","full_name":"Ada\tLovelace","given_name":"  Ada  ","middle_name":" \t ","source":"   "}`, disposition: "inserted",
			want: []string{`"full_name":"Ada\tLovelace"`, `"given_name":"  Ada  "`, `"middle_name":" \t "`, `"source":"   "`},
		},
		{
			name: "channel tab", line: `{"id":"c1","kind":"person","full_name":"Ada","emails":[{"id":"eml\t1","label":"work\tdesk","email":"ada.tab@example.test"}],"addresses":[{"id":"adr\t1","line1":"18\tQuay"}],"tags":[{"id":"tag\t1","tag":"synthetic\tintake"}]}`, disposition: "inserted",
			want: []string{`"id":"eml\t1"`, `"label":"work\tdesk"`, `"line1":"18\tQuay"`, `"tag":"synthetic\tintake"`},
		},
		{
			name: "custom field tab", line: `{"id":"c1","kind":"person","full_name":"Ada","custom_fields":[{"definition_id":"fld\t1","key":"intake\tnote","label":"Intake\tnote","type":"long_text","value":" tab\tline "}]}`, disposition: "inserted",
			want: []string{`"key":"intake\tnote"`, `"value":" tab\tline "`},
		},
		{
			name: "tabbed display name", line: `{"id":"c1","display_name":"Ada\tLovelace","kind":"person"}`,
			disposition: "held", code: "malformed_record", absent: []string{"Lovelace"},
		},
		{
			name: "whitespace display name", line: `{"id":"c1","display_name":"   ","kind":"person"}`,
			disposition: "held", code: "malformed_record",
		},
		{
			name: "carriage return name", line: `{"id":"c1","kind":"person","full_name":"Ada\rGrace"}`,
			disposition: "held", code: "malformed_record", absent: []string{"Grace"},
		},
		{
			name: "nul name", line: `{"id":"c1","kind":"person","full_name":"Ada\u0000Grace"}`,
			disposition: "held", code: "malformed_record", absent: []string{"Grace"},
		},
		{
			name: "sealed name", line: `{"id":"c1","kind":"person","full_name":"enc:v1:hidden"}`,
			disposition: "held", code: "malformed_record", absent: []string{"enc:v1:hidden"},
		},
		{
			name: "tabbed email", line: `{"id":"c1","kind":"person","full_name":"Ada","emails":[{"id":"e1","email":"ada\t@example.test"}]}`,
			disposition: "held", code: "malformed_record", absent: []string{"ada\t@example.test"},
		},
		{
			name: "padded custom key", line: `{"id":"c1","kind":"person","full_name":"Ada","custom_fields":[{"definition_id":"fld-1","key":" note","label":"Note","type":"text","value":"kept"}]}`,
			disposition: "held", code: "malformed_record", absent: []string{"kept"},
		},
		{
			name: "matching names", line: `{"id":"c1","display_name":"Ada","full_name":"Ada","kind":"person"}`, disposition: "inserted",
			want: []string{`"full_name":"Ada"`}, absent: []string{`"display_name"`},
		},
		{
			name: "contradictory names", line: `{"id":"c1","display_name":"Ada","full_name":"Grace","kind":"person"}`,
			disposition: "held", code: "malformed_record", absent: []string{"Ada", "Grace"},
		},
		{
			name: "blank display name", line: `{"id":"c1","display_name":"","kind":"person"}`,
			disposition: "held", code: "malformed_record",
		},
		{
			name: "missing name", line: `{"id":"c1","kind":"person"}`,
			disposition: "held", code: "malformed_record",
		},
		{
			name: "unknown field", line: `{"id":"c1","kind":"person","full_name":"Ada","nickname":"Ace"}`,
			disposition: "held", code: "unsupported_field", absent: []string{"Ace", "Ada"},
		},
		{
			name: "case alias cannot replace verified ID", line: `{"id":"c1","ID":"c2","kind":"person","full_name":"Ada"}`,
			disposition: "held", code: "unsupported_field", absent: []string{"c2", "Ada"},
		},
		{
			name: "duplicate nested channel key", line: `{"id":"c1","kind":"person","full_name":"Ada","emails":[{"id":"e1","email":"first@example.test","email":"second@example.test"}]}`,
			disposition: "held", code: "malformed_record", absent: []string{"first@example.test", "second@example.test"},
		},
		{
			name: "duplicate nested channel key with tabbed ID", line: `{"id":"cnt\tshape","kind":"person","full_name":"Ada","emails":[{"id":"e1","email":"first@example.test","email":"second@example.test"}]}`,
			id: "cnt\tshape", disposition: "held", code: "malformed_record", absent: []string{"first@example.test", "second@example.test"},
		},
		{
			name: "case alias in nested channel", line: `{"id":"c1","kind":"person","full_name":"Ada","emails":[{"id":"e1","Email":"ada@example.test"}]}`,
			disposition: "held", code: "unsupported_field", absent: []string{"ada@example.test"},
		},
		{
			name: "history and emails", line: `{"id":"c1","kind":"person","full_name":"Ada","history":{"reason":"unavailable_source"},"emails":[]}`,
			disposition: "held", code: "malformed_record", absent: []string{"unavailable_source"},
		},
		{
			name: "newline name", line: `{"id":"c1","kind":"person","full_name":"Ada\nGrace"}`,
			disposition: "held", code: "malformed_record", absent: []string{"Grace"},
		},
		{
			name: "multiline field", line: `{"id":"c1","kind":"person","full_name":"Ada","custom_fields":[{"definition_id":"fld-1","key":"note","label":"Note","type":"long_text","value":"First\r\nSecond"}]}`,
			disposition: "inserted", want: []string{`"full_name":"Ada"`, `First\r\nSecond`},
		},
		{
			name: "withheld field", line: `{"id":"c1","kind":"person","full_name":"Ada","custom_fields":[{"definition_id":"fld-1","key":"note","label":"Note","type":"text","withheld":{"reason":"outside_authorized_scope"}}]}`,
			disposition: "inserted", want: []string{`"reason":"outside_authorized_scope"`}, absent: []string{`"value"`},
		},
		{
			name: "contradictory field", line: `{"id":"c1","kind":"person","full_name":"Ada","custom_fields":[{"definition_id":"fld-1","key":"note","label":"Note","type":"text","value":"kept","withheld":{"reason":"outside_authorized_scope"}}]}`,
			disposition: "held", code: "malformed_record", absent: []string{"kept", "outside_authorized_scope"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := NewStore()
			preview := mustStage(t, store, contactArchive(t, "export-1", tc.line))
			id := tc.id
			if id == "" {
				id = "c1"
			}
			record := findRecord(t, preview, "contacts", id)
			if record.Disposition != tc.disposition || preview.DomainWrites != 0 || preview.CommitAllowed {
				t.Fatalf("record %+v writes %d", record, preview.DomainWrites)
			}
			if tc.code != "" && !hasFinding(preview, tc.code, "contacts", id) {
				t.Fatalf("findings %#v", preview.Findings)
			}
			projection := string(jobProjection(store, "contacts", id))
			if tc.disposition == "held" && projection != "" {
				t.Fatalf("held contact stored %s", projection)
			}
			for _, want := range tc.want {
				if !strings.Contains(projection, want) {
					t.Fatalf("projection %s missing %s", projection, want)
				}
			}
			text := projection + previewJSON(t, preview)
			for _, hidden := range tc.absent {
				if strings.Contains(text, hidden) {
					t.Fatalf("published %s in %s", hidden, text)
				}
			}
		})
	}
}

func TestContactsWriterProjectionKeepsMultiline(t *testing.T) {
	when := time.Date(2026, 7, 4, 8, 0, 0, 0, time.UTC)
	const note = "North line\r\nSouth line"
	var buf bytes.Buffer
	err := portableexport.WriteContacts(context.Background(), &buf, portableexport.ContactsRequest{
		ExportID: "exp-contact-shape", ApplicationVersion: "0.0.0-synthetic-shape",
		Source:    portableexport.SourceIdentity{System: "shape-synthetic", DatasetID: "dataset-shape-1"},
		CreatedAt: when,
		Contacts: []portableexport.Contact{{
			ID: "cnt-shape-1", Kind: "person", FullName: "Shape Person",
			CreatedAt: when, UpdatedAt: when, CreatedBy: "usr-shape",
			Emails: []portableexport.Email{{
				ID: "eml-shape", Label: "work", Primary: true, Email: "shape.person@example.test",
			}},
			CustomFields: []portableexport.CustomField{{
				DefinitionID: "fld-shape-note", Key: "intake_note", Label: "Intake note", Type: "long_text", Value: note,
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore()
	preview := mustStage(t, store, buf.Bytes())
	if preview.DomainWrites != 0 || preview.CommitAllowed || preview.Completeness != "partial" || preview.RecordShapeCheck != recordShapePassed {
		t.Fatalf("preview %+v", preview)
	}
	record := findRecord(t, preview, "contacts", "cnt-shape-1")
	if record.Disposition != "inserted" || len(preview.Coverage) != 1 || preview.Coverage[0].Ready != 1 || preview.Coverage[0].Held != 0 || preview.Coverage[0].Status != "ready" {
		t.Fatalf("record %+v coverage %+v", record, preview.Coverage)
	}
	projection := string(jobProjection(store, "contacts", "cnt-shape-1"))
	for _, want := range []string{`"full_name":"Shape Person"`, "shape.person@example.test", `North line\r\nSouth line`} {
		if !strings.Contains(projection, want) {
			t.Fatalf("projection dropped %s from %s", want, projection)
		}
	}
	if strings.Contains(previewJSON(t, preview), "North line") || strings.Contains(previewJSON(t, preview), "shape.person@example.test") {
		t.Fatal("preview published contact text")
	}
}

func TestContactsWriterPreservesTabsAndWhitespace(t *testing.T) {
	when := time.Date(2026, 8, 2, 9, 30, 0, 0, time.UTC)
	var buf bytes.Buffer
	err := portableexport.WriteContacts(context.Background(), &buf, portableexport.ContactsRequest{
		ExportID: "exp-contact-tabs", ApplicationVersion: "0.0.0-synthetic-tabs",
		Source:    portableexport.SourceIdentity{System: "tab-synthetic", DatasetID: "dataset-tab-1"},
		CreatedAt: when,
		Contacts: []portableexport.Contact{{
			ID: "cnt\tshape", Kind: "person", FullName: "Ada\tLovelace", GivenName: "  Ada  ", MiddleName: " \t ",
			AlsoKnownAs: "   ", Source: "   ", CreatedModuleID: "mod\tshape", CreatedWorkflowID: "   ",
			CreatedAt: when, UpdatedAt: when, CreatedBy: "usr\tshape",
			Emails: []portableexport.Email{{
				ID: "eml\tshape", Label: "work\tdesk", Primary: true, Email: "ada.tab@example.test",
			}},
			Phones: []portableexport.Phone{{
				ID: "phn\tshape", Label: "mobile\tdesk", Primary: true, PhoneE164: "+15555501770",
			}},
			Addresses: []portableexport.Address{{
				ID: "adr\tshape", Label: "office\tdesk", Primary: true, Line1: "18\tQuay", City: "North\tQuill",
			}},
			Tags: []portableexport.Tag{{ID: "tag\tshape", Tag: "synthetic\tintake"}},
			CustomFields: []portableexport.CustomField{{
				DefinitionID: "fld\tshape", Key: "intake\tnote", Label: "Intake\tnote", Type: "long_text", Value: " tab\tline ",
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	store := NewStore()
	preview := mustStage(t, store, buf.Bytes())
	record := findRecord(t, preview, "contacts", "cnt\tshape")
	if record.Disposition != "inserted" || preview.DomainWrites != 0 || preview.CommitAllowed || preview.RecordShapeCheck != recordShapePassed || preview.ReviewBlocked ||
		len(preview.Findings) != 2 || !hasFinding(preview, "omitted_dependency", "matter_parties", "") ||
		!hasFinding(preview, "unreconciled_source", "practice_records", "") {
		t.Fatalf("record %+v findings %#v writes %d", record, preview.Findings, preview.DomainWrites)
	}
	projection := string(jobProjection(store, "contacts", "cnt\tshape"))
	for _, want := range []string{
		`"full_name":"Ada\tLovelace"`, `"given_name":"  Ada  "`, `"middle_name":" \t "`, `"also_known_as":"   "`,
		`"source":"   "`, `"created_module_id":"mod\tshape"`, `"created_workflow_id":"   "`, `"created_by":"usr\tshape"`,
		`"id":"eml\tshape"`, `"label":"work\tdesk"`, `"label":"mobile\tdesk"`, `"line1":"18\tQuay"`,
		`"city":"North\tQuill"`, `"tag":"synthetic\tintake"`, `"key":"intake\tnote"`, `"value":" tab\tline "`,
	} {
		if !strings.Contains(projection, want) {
			t.Fatalf("projection dropped %s from %s", want, projection)
		}
	}
	if strings.Contains(previewJSON(t, preview), "Lovelace") || strings.Contains(previewJSON(t, preview), "ada.tab@example.test") {
		t.Fatal("preview published contact text")
	}
}

func TestStageContactFromDownloadArchive(t *testing.T) {
	var archive bytes.Buffer
	ctx := context.Background()
	contacts := []portabledata.ContactRecord{{ID: "c1", Kind: "person", FullName: "Synthetic 名"}}
	if err := portabledata.WriteContactsArchive(ctx, &archive, "synthetic", "dev", time.Now(), portabledata.ContactsArchiveSource{}, contacts); err != nil {
		t.Fatal(err)
	}
	preview := mustStage(t, NewStore(), archive.Bytes())
	if findRecord(t, preview, "contacts", "c1").Disposition != "inserted" {
		t.Fatalf("downloaded contact did not stage: %+v", preview.Findings)
	}
}
