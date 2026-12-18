package portableimport

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/portableexport"
)

func TestContactShapeCompatibility(t *testing.T) {
	cases := []struct {
		name, line, disposition, code string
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
			name: "empty canonical name", line: `{"id":"c1","kind":"person","full_name":""}`, disposition: "inserted",
			want: []string{`"full_name":""`},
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
			record := findRecord(t, preview, "contacts", "c1")
			if record.Disposition != tc.disposition || preview.DomainWrites != 0 || preview.CommitAllowed {
				t.Fatalf("record %+v writes %d", record, preview.DomainWrites)
			}
			if tc.code != "" && !hasFinding(preview, tc.code, "contacts", "c1") {
				t.Fatalf("findings %#v", preview.Findings)
			}
			projection := string(jobProjection(store, "contacts", "c1"))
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
