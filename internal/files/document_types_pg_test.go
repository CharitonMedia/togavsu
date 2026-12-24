package files

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// docType adds one document type straight to the catalog, which Doc Tender's settings own.
func (e *env) docType(key string, active int) domain.ID {
	e.t.Helper()
	typeID := id(e.t)
	if _, err := e.pool.ExecContext(context.Background(), `INSERT INTO document_types (id, created_at, updated_at, created_by, name, description, active)
VALUES ($1, 1, 1, $2, $3, 'Synthetic type', $4)`, string(typeID), string(domain.SystemUserID), key, active); err != nil {
		e.t.Fatal(err)
	}
	return typeID
}

func (e *env) typeClient(who domain.Principal) apiClient {
	return apiClient{t: e.t, url: e.server(func(*http.Request) (domain.Principal, error) { return who, nil }).URL}
}

// Staff set, change and clear a file's document type through the file edit API. Only an
// active catalog value is taken, each change is in the history, and imported source text
// is untouched.
func TestPGStaffSetADocumentType(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.docType("motion", 1)
	e.docType("letter", 1)
	e.docType("old_form", 0)
	f := e.create(e.staff, NewFile{Name: "filing.txt", MatterID: e.open, Imported: true, SourceDate: "2021-08-19", DocumentType: "Motion (scanned)"}, "synthetic filing")
	if f.DocumentTypeID != nil {
		t.Fatalf("imported text became a catalog type: %v", *f.DocumentTypeID)
	}
	path := "/api/v1/files/" + string(f.ID)
	staff := e.typeClient(e.staff)
	for _, want := range []string{"motion", "letter", ""} {
		var patched, read map[string]any
		if _, err := staff.json("PATCH", path, map[string]any{"document_type_id": want}, &patched); err != nil {
			t.Fatal(err)
		}
		if _, err := staff.json("GET", path, nil, &read); err != nil {
			t.Fatal(err)
		}
		var value any
		if want != "" {
			value = want
		}
		for _, got := range []map[string]any{patched, read} {
			raw, present := got["document_type_id"]
			if !present || raw != value {
				t.Fatalf("document_type_id = %v (present %v), want %v", raw, present, value)
			}
			if meta, _ := got["import_metadata"].(map[string]any); meta["document_type"] != "Motion (scanned)" {
				t.Fatalf("source type text = %v", got["import_metadata"])
			}
		}
	}
	h, err := e.svc.History(ctx, e.staff, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	var changes []string
	for _, x := range h {
		if x.Field == "document_type_id" {
			changes = append(changes, x.OldValue+">"+x.NewValue)
		}
	}
	if !slices.Equal(changes, []string{">motion", "motion>letter", "letter>"}) {
		t.Fatalf("type history = %v", changes)
	}

	for _, bad := range []string{"no_such_type", "old_form"} {
		if _, err := e.svc.UpdateMetadata(ctx, e.staff, f.ID, Metadata{DocumentTypeID: &bad}); !isCode(err, domain.CodeValidation) {
			t.Fatalf("type %s = %v", bad, err)
		}
	}
	motion := "motion"
	shared := e.create(e.staff, NewFile{Name: "shared.pdf", MatterID: e.open, SharedWithClient: true, FinancialClass: "receipt"}, "synthetic")
	for _, who := range []domain.Principal{e.client, e.accountant} {
		if _, err := e.svc.UpdateMetadata(ctx, who, shared.ID, Metadata{DocumentTypeID: &motion}); !isCode(err, domain.CodeForbidden) {
			t.Fatalf("%v set a type: %v", who.Roles, err)
		}
	}

	// A type retired after it was set stays on the file through other edits.
	if _, err := e.svc.UpdateMetadata(ctx, e.staff, shared.ID, Metadata{DocumentTypeID: &motion}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.ExecContext(ctx, `UPDATE document_types SET active = 0 WHERE name = 'motion'`); err != nil {
		t.Fatal(err)
	}
	if got, err := e.svc.Rename(ctx, e.staff, shared.ID, "renamed.pdf"); err != nil || got.DocumentTypeID == nil || *got.DocumentTypeID != "motion" {
		t.Fatalf("after a rename = %+v %v", got, err)
	}
}

// Setting a type is a metadata edit: the stored bytes, versions and Markdown rendition
// stay exactly as they were.
func TestPGDocumentTypeChangesNoContent(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.docType("motion", 1)
	f := e.create(e.staff, NewFile{Name: "brief.txt", MatterID: e.open}, "synthetic brief bytes")
	md := "# Brief\n\nsynthetic markdown\n"
	if _, err := e.svc.AddRendition(ctx, e.staff, f.ID, *f.CurrentVersionID, "markdown", strings.NewReader(md), int64(len(md))); err != nil {
		t.Fatal(err)
	}
	type content struct {
		Bytes, Markdown string
		Versions        []VersionView
		Renditions      []RenditionView
		Name            string
		Current         domain.ID
	}
	read := func() content {
		t.Helper()
		got, err := e.svc.Get(ctx, e.staff, f.ID)
		if err != nil {
			t.Fatal(err)
		}
		c := content{Name: got.Name, Current: *got.CurrentVersionID}
		if c.Versions, err = e.svc.Versions(ctx, e.staff, f.ID); err != nil {
			t.Fatal(err)
		}
		if c.Renditions, err = e.svc.Renditions(ctx, e.staff, f.ID); err != nil {
			t.Fatal(err)
		}
		if len(c.Versions) != 1 || len(c.Renditions) != 1 {
			t.Fatalf("%d versions, %d renditions", len(c.Versions), len(c.Renditions))
		}
		body, err := e.svc.OpenForProcessing(ctx, e.staff, f.ID, c.Current)
		if err != nil {
			t.Fatal(err)
		}
		defer body.Close()
		raw, err := io.ReadAll(body.Body)
		if err != nil {
			t.Fatal(err)
		}
		copied, err := e.svc.OpenRendition(ctx, e.staff, f.ID, c.Renditions[0].ID, false)
		if err != nil {
			t.Fatal(err)
		}
		defer copied.Close()
		text, err := io.ReadAll(copied.Body)
		if err != nil {
			t.Fatal(err)
		}
		c.Bytes, c.Markdown = string(raw), string(text)
		return c
	}
	before := read()
	saved := len(e.versions)
	motion := "motion"
	if got, err := e.svc.UpdateMetadata(ctx, e.staff, f.ID, Metadata{DocumentTypeID: &motion}); err != nil || got.DocumentTypeID == nil {
		t.Fatalf("set type = %+v %v", got, err)
	}
	if after := read(); !reflect.DeepEqual(before, after) {
		t.Fatalf("content changed:\n%+v\n%+v", before, after)
	}
	if len(e.versions) != saved {
		t.Fatal("setting a type announced a new version")
	}
}

// GET /files filters by category, document type and attorney-only, alone and together,
// across pages; a category or type can be named by key or by catalog id.
func TestPGFileListFilters(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	motionID := e.docType("motion", 1)
	e.docType("letter", 1)
	add := func(name, category, docType string, only bool) domain.ID {
		t.Helper()
		f := e.create(e.attorney, NewFile{Name: name, MatterID: e.open, AttorneyOnly: only}, "synthetic "+name)
		if _, err := e.svc.UpdateMetadata(ctx, e.attorney, f.ID, Metadata{CategoryID: &category, DocumentTypeID: &docType}); err != nil {
			t.Fatal(err)
		}
		return f.ID
	}
	a := add("a.txt", "discovery", "motion", false)
	b := add("b.txt", "discovery", "letter", true)
	c := add("c.txt", "court_filing", "motion", true)
	d := add("d.txt", "", "", false)
	var discoveryID string
	if err := e.pool.QueryRowContext(ctx, `SELECT id FROM doc_categories WHERE name = 'discovery'`).Scan(&discoveryID); err != nil {
		t.Fatal(err)
	}
	staff := e.typeClient(e.staff)
	list := func(query string) []domain.ID {
		t.Helper()
		var out []domain.ID
		cursor := ""
		for {
			var got struct {
				Data []FileView `json:"data"`
				Page struct {
					Next *string `json:"next_cursor"`
				} `json:"page"`
			}
			if _, err := staff.json("GET", "/api/v1/files?limit=1&matter_id="+string(e.open)+query+cursor, nil, &got); err != nil {
				t.Fatal(err)
			}
			for _, f := range got.Data {
				out = append(out, f.ID)
			}
			if got.Page.Next == nil {
				return out
			}
			cursor = "&cursor=" + *got.Page.Next
		}
	}
	for query, want := range map[string][]domain.ID{
		"":                                      {a, b, c, d},
		"&category_id=discovery":                {a, b},
		"&category_id=" + discoveryID:           {a, b},
		"&document_type_id=motion":              {a, c},
		"&document_type_id=" + string(motionID): {a, c},
		"&attorney_only=true":                   {b, c},
		"&attorney_only=false":                  {a, d},
		"&category_id=discovery&document_type_id=motion&attorney_only=false": {a},
		"&category_id=reference":         {},
		"&document_type_id=no_such_type": {},
	} {
		got := list(query)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%q = %v, want %v", query, got, want)
		}
	}
}

// The file page offers staff the active types with the current one chosen, a retired
// current type included, and shows everyone else the type as text.
func TestPGFilePageDocumentType(t *testing.T) {
	e := newEnv(t)
	f := e.create(e.staff, NewFile{Name: "shared.pdf", MatterID: e.open, SharedWithClient: true}, "synthetic")
	labels := DocLabels{Status: "filed", Provenance: "court", Parties: []string{"Jordan Example", "Riley Example"}, DocType: "Motion to Compel",
		Discovery: &DocDiscovery{Role: "ours", Phase: "request", Kind: "rfp"}}
	page := func(who domain.Principal) string {
		t.Helper()
		h, err := NewHandler(e.svc, os.DirFS("../../web/templates/files"), func(*http.Request) (domain.Principal, error) { return who, nil })
		if err != nil {
			t.Fatal(err)
		}
		h.Labels = func(_ context.Context, p domain.Principal, ids []domain.ID) (map[domain.ID]DocLabels, error) {
			if !domain.FirmPerson(p) {
				return nil, nil
			}
			return map[domain.ID]DocLabels{f.ID: labels}, nil
		}
		rec := httptest.NewRecorder()
		h.Routes().ServeHTTP(rec, httptest.NewRequest("GET", "/files/"+string(f.ID), nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("file page = %d %s", rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	if body := page(e.staff); !strings.Contains(body, "No document types yet") || strings.Contains(body, "data-document-type") {
		t.Fatalf("page with an empty catalog:\n%s", body)
	}
	e.docType("motion", 1)
	e.docType("letter", 1)
	e.docType("old_form", 0)
	motion, category := "motion", "discovery"
	if _, err := e.svc.UpdateMetadata(context.Background(), e.staff, f.ID, Metadata{DocumentTypeID: &motion, CategoryID: &category}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.ExecContext(context.Background(), `UPDATE document_types SET active = 0 WHERE name = 'motion'`); err != nil {
		t.Fatal(err)
	}
	body := page(e.staff)
	for _, want := range []string{`data-document-type="/api/v1/files/` + string(f.ID) + `"`, `<option value="motion" title="Synthetic type" selected>`, `<option value="letter"`,
		"Doc Tender output", "discovery (set by staff)", "filed", "court", "Jordan Example; Riley Example", "Motion to Compel", "rfp, request, ours"} {
		if !strings.Contains(body, want) {
			t.Fatalf("staff file page lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, `value="old_form"`) {
		t.Fatal("the page offers a retired type the file doesn't have")
	}
	body = page(e.client)
	if strings.Contains(body, "data-document-type") || strings.Contains(body, "Doc Tender output") || !strings.Contains(body, "<dd>motion</dd>") {
		t.Fatalf("client file page:\n%s", body)
	}
}
