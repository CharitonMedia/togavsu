package practice

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

func TestContactsArchiveAuthorizationAndAudit(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("TMPDIR", tempDir)
	t.Setenv("TMP", tempDir)
	f := newContactFixture(t)
	ctx := context.Background()
	visible, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, FullName: "Archive Example", Archived: true})
	if err != nil {
		t.Fatal(err)
	}
	walled, err := f.svc.CreateContact(ctx, f.staff, ContactInput{Kind: KindPerson, FullName: "Archive Example behind wall"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.AddParty(ctx, f.staff, f.matter.ID, PartyInput{ContactID: walled.ID, Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.SetWall(ctx, f.admin, f.matter.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, f.svc)
	h.ApplicationVersion = "synthetic-build"
	const path = "/api/v1/contacts?format=zip&q=archive+example"
	handler := h.Routes()
	resp := httptest.NewRecorder()
	handler.ServeHTTP(resp, authReq(http.MethodGet, path, nil, f.staff))
	if resp.Code != http.StatusForbidden {
		t.Fatalf("staff response %d", resp.Code)
	}
	h.RefreshPrincipal = func(*http.Request) (domain.Principal, error) {
		if entries, err := os.ReadDir(tempDir); err != nil || len(entries) != 0 {
			t.Fatalf("archive left temporary files before authorization: %v (%v)", entries, err)
		}
		return domain.Principal{UserID: f.admin.UserID, Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}, nil
	}
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, authReq(http.MethodGet, path, nil, f.admin))
	if resp.Code != http.StatusForbidden || auditHas(f.db.Audits(), "contact_export", "download_zip") {
		t.Fatalf("revoked export response %d or unexpected audit", resp.Code)
	}
	h.RefreshPrincipal = nil
	resp = httptest.NewRecorder()
	handler.ServeHTTP(resp, authReq(http.MethodGet, path, nil, f.admin))
	if resp.Code != http.StatusOK || resp.Header().Get("Content-Type") != "application/zip" || resp.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("archive response %d: %s", resp.Code, resp.Body.String())
	}
	reader := bytes.NewReader(resp.Body.Bytes())
	header, err := portabledata.VerifyCoreSchemas(ctx, reader, reader.Size())
	if err != nil || header.ApplicationVersion != "synthetic-build" || header.Completeness != "partial" {
		t.Fatalf("archive header %+v, error %v", header, err)
	}
	archive, err := zip.NewReader(reader, reader.Size())
	if err != nil {
		t.Fatal(err)
	}
	records, err := archive.Open("data/contacts.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer records.Close()
	decoder := json.NewDecoder(records)
	var record portabledata.ContactRecord
	// Administrators can read walled contacts, and the contact service lists active rows first.
	for _, want := range []domain.Contact{walled, visible} {
		if err := decoder.Decode(&record); err != nil || record != portableContact(want) {
			t.Fatalf("unexpected record %+v: %v", record, err)
		}
	}
	if err := decoder.Decode(&record); err != io.EOF {
		t.Fatalf("archive should only include the two matching records, got %v", err)
	}
	if !auditHas(f.db.Audits(), "contact_export", "download_zip") {
		t.Fatal("missing archive audit entry")
	}
}

func TestContactsZIPBufferLimit(t *testing.T) {
	archive := contactsZIPBuffer{limit: 4}
	if n, err := archive.Write([]byte("1234")); n != 4 || err != nil {
		t.Fatalf("write at limit: %d, %v", n, err)
	}
	n, err := archive.Write([]byte("5"))
	var api *domain.APIError
	if n != 0 || !errors.As(err, &api) || api.HTTPStatus() != http.StatusRequestEntityTooLarge || archive.data.String() != "1234" {
		t.Fatalf("write past limit: %d, %v, buffer %q", n, err, archive.data.String())
	}
}
