package doctender

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

func TestDocumentTypeLines(t *testing.T) {
	got, err := documentTypeLines("motion: Motion: any court\r\n\r\n letter : A letter \n")
	if err != nil || len(got) != 2 {
		t.Fatalf("%v %v", got, err)
	}
	var read []string
	for _, w := range got {
		d, err := w.apply(DocumentType{})
		if err != nil {
			t.Fatal(err)
		}
		read = append(read, d.Key+"="+d.Description)
	}
	if want := []string{"motion=Motion: any court", "letter=A letter"}; !reflect.DeepEqual(read, want) {
		t.Fatalf("read %v, want %v", read, want)
	}
	for _, bad := range []string{"", "  \n", "no colon here"} {
		if _, err := documentTypeLines(bad); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
}

func TestParseLabelsKeepsStructure(t *testing.T) {
	stored := jsonText(labelTags(Label{Status: "filed", Provenance: "court", Parties: []string{"Jordan Example"}, DocType: "Request for production",
		Discovery: &Discovery{Role: "ours", Phase: "request", Kind: "rfp"}, Unverified: []string{"case_number"}}))
	want := files.DocLabels{Status: "filed", Provenance: "court", Parties: []string{"Jordan Example"}, DocType: "Request for production",
		Discovery: &files.DocDiscovery{Role: "ours", Phase: "request", Kind: "rfp"}}
	if got := parseLabels(stored); !reflect.DeepEqual(got, want) {
		t.Fatalf("labels %+v, want %+v", got, want)
	}
	raw, err := json.Marshal(parseLabels(`{}`))
	if err != nil || string(raw) != `{"status":"","provenance":"","parties":[],"doc_type":"","discovery":null}` {
		t.Fatalf("empty labels %s %v", raw, err)
	}
}

// An admin loads the firm's list, edits it and retires types with no schema change;
// staff read it and can't change it.
func TestDocumentTypeCatalog(t *testing.T) {
	e := newEnv(t)
	h := e.handler(t)
	const api, tab = "/api/v1/doc-tender/document-types", "/admin/doc-tender/document-types"
	list := func(query string) []DocumentType {
		t.Helper()
		res := e.call(h, e.staff, "GET", api+query, "")
		var out struct {
			Data []DocumentType `json:"data"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || res.Code != http.StatusOK {
			t.Fatalf("list %d %s %v", res.Code, res.Body, err)
		}
		return out.Data
	}
	keys := func(rows []DocumentType) string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Key)
		}
		return strings.Join(out, " ")
	}
	if got := list(""); len(got) != 0 {
		t.Fatalf("a new install has types: %v", got)
	}

	// The settings page loads a whole list, or none of it.
	bad := e.form(h, e.admin, tab, "types="+url.QueryEscape("motion: Motions\nBad Key: no"))
	if bad.Code != http.StatusUnprocessableEntity || !strings.Contains(bad.Body.String(), "were not saved") || !strings.Contains(bad.Body.String(), "Bad Key: no") || len(list("")) != 0 {
		t.Fatalf("bad list = %d, now %v", bad.Code, list(""))
	}
	if res := e.form(h, e.admin, tab, "types="+url.QueryEscape("motion: Motions\nletter: Letters")); res.Code != http.StatusSeeOther {
		t.Fatalf("load list = %d %s", res.Code, res.Body)
	}
	if res := e.call(h, e.admin, "POST", api, `{"key":"affidavit","description":"Sworn statements"}`); res.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", res.Code, res.Body)
	}
	rows := list("")
	if keys(rows) != "affidavit letter motion" || !rows[0].Active || rows[0].Description != "Sworn statements" {
		t.Fatalf("types %+v", rows)
	}
	if page := e.call(h, e.admin, "GET", "/admin/doc-tender", "").Body.String(); !strings.Contains(page, "<code>affidavit</code>") {
		t.Fatal("the settings page doesn't list the type")
	}
	if res := e.call(h, e.admin, "POST", api, `{"key":"motion","description":"Again"}`); res.Code != http.StatusConflict {
		t.Fatalf("duplicate = %d", res.Code)
	}
	for _, body := range []string{`{"key":"Two Words","description":"x"}`, `{"key":"blank","description":" "}`} {
		if res := e.call(h, e.admin, "POST", api, body); res.Code < 400 || res.Code >= 500 || res.Code == http.StatusConflict {
			t.Fatalf("%s = %d", body, res.Code)
		}
	}
	for _, res := range []*httptest.ResponseRecorder{
		e.call(h, e.staff, "POST", api, `{"key":"x","description":"x"}`),
		e.call(h, e.staff, "PATCH", api+"/"+string(rows[0].ID), `{"active":false}`),
		e.form(h, e.staff, tab, "types=x:x"),
	} {
		if res.Code != http.StatusForbidden {
			t.Fatalf("staff changed the catalog: %d %s", res.Code, res.Body)
		}
	}

	// A type files use can't be renamed, only retired; it stays on them.
	motion := rows[2]
	f := e.upload(e.staff, e.open, "m.txt", "text/plain", []byte("synthetic motion"))
	if _, err := e.files.UpdateMetadata(e.ctx, e.staff, f.ID, files.Metadata{DocumentTypeID: &motion.Key}); err != nil {
		t.Fatal(err)
	}
	if res := e.call(h, e.admin, "PATCH", api+"/"+string(motion.ID), `{"key":"motions"}`); res.Code != http.StatusConflict {
		t.Fatalf("rename in use = %d", res.Code)
	}
	if res := e.call(h, e.admin, "PATCH", api+"/"+string(rows[1].ID), `{"key":"motion"}`); res.Code != http.StatusConflict {
		t.Fatalf("rename onto another key = %d", res.Code)
	}
	if res := e.call(h, e.admin, "PATCH", api+"/"+string(rows[1].ID), `{"key":"correspondence","description":"Any letter"}`); res.Code != http.StatusOK {
		t.Fatalf("rename unused = %d %s", res.Code, res.Body)
	}
	if res := e.form(h, e.admin, tab, "active=false&id="+string(motion.ID)); res.Code != http.StatusSeeOther {
		t.Fatalf("retire = %d %s", res.Code, res.Body)
	}
	if on, off := keys(list("?active=true")), keys(list("?active=false")); on != "affidavit correspondence" || off != "motion" {
		t.Fatalf("active %q, retired %q", on, off)
	}
	if got := e.get(e.staff, f.ID); got.DocumentTypeID == nil || *got.DocumentTypeID != "motion" {
		t.Fatalf("the file lost its retired type: %v", got.DocumentTypeID)
	}
	var changes int
	if err := e.pool.QueryRowContext(e.ctx, `SELECT COUNT(*) FROM audit_log WHERE entity = 'document_type' AND entity_id = $1`, string(motion.ID)).Scan(&changes); err != nil || changes != 2 {
		t.Fatalf("audit rows for the type = %d %v, want created and retired", changes, err)
	}
}

// The five stored labels reach getDocTenderResult and the file API with their structure,
// for firm staff only, and a token needs doc_tender:read.
func TestLabelsOnTheResultAndTheFile(t *testing.T) {
	e := newEnv(t)
	e.ai.set(func(f *fakeAI) {
		f.label["LABEL PROBE"] = Label{WhatItIs: "request for production", WhatItIsConfidence: 0.97, DocDateConfidence: 0.96, Summary: "Synthetic request.",
			Status: "filed", Provenance: "firm_generated", Parties: []string{"Jordan Example", "Riley Example"}, DocType: "Request for Production",
			Discovery: &Discovery{Role: "ours", Phase: "request", Kind: "rfp"}}
	})
	f := e.upload(e.staff, e.open, "probe.txt", "text/plain", []byte("LABEL PROBE\nJordan Example v. Riley Example\n"))
	e.drain()
	later := e.upload(e.staff, e.open, "later.txt", "text/plain", []byte("not processed yet"))
	want := map[string]any{"status": "filed", "provenance": "firm_generated", "parties": []any{"Jordan Example", "Riley Example"},
		"doc_type": "Request for Production", "discovery": map[string]any{"role": "ours", "phase": "request", "kind": "rfp"}}

	result, err := e.svc.FileResult(e.ctx, e.staff, f.ID)
	if err != nil {
		t.Fatal(err)
	}
	var shaped struct {
		Labels map[string]any `json:"labels"`
	}
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &shaped); err != nil || !reflect.DeepEqual(shaped.Labels, want) {
		t.Fatalf("result labels %v %v", shaped.Labels, err)
	}

	read := func(p domain.Principal, method, path, body string) map[string]any {
		t.Helper()
		fh, err := files.NewHandler(e.files, nil, func(*http.Request) (domain.Principal, error) { return p, nil })
		if err != nil {
			t.Fatal(err)
		}
		fh.Labels = e.svc.FileLabels
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		fh.Routes().ServeHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("%s %s = %d %s", method, path, rec.Code, rec.Body)
		}
		return out
	}
	path := "/api/v1/files/" + string(f.ID)
	token := e.staff
	token.Source, token.Scopes = domain.SourceAPIToken, []string{"files:read", "doc_tender:read"}
	for _, got := range []map[string]any{read(e.staff, "GET", path, ""), read(e.staff, "PATCH", path, `{"attorney_only":false}`), read(token, "GET", path, "")} {
		if !reflect.DeepEqual(got["doc_tender_labels"], want) {
			t.Fatalf("file labels %v", got["doc_tender_labels"])
		}
	}
	rows, _ := read(e.staff, "GET", "/api/v1/files?matter_id="+string(e.open), "")["data"].([]any)
	seen := map[string]any{}
	for _, r := range rows {
		row := r.(map[string]any)
		seen[row["id"].(string)] = row["doc_tender_labels"]
	}
	if len(rows) != 2 || !reflect.DeepEqual(seen[string(f.ID)], want) || seen[string(later.ID)] != nil {
		t.Fatalf("list labels %v", seen)
	}
	token.Scopes = []string{"files:read"}
	if got := read(token, "GET", path, ""); got["doc_tender_labels"] != nil {
		t.Fatalf("a token without doc_tender:read got labels: %v", got["doc_tender_labels"])
	}
	if got, err := e.svc.FileLabels(e.ctx, e.accountant, []domain.ID{f.ID}); err != nil || len(got) != 0 {
		t.Fatalf("accountant labels %v %v", got, err)
	}
}
