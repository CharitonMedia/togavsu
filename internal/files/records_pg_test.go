package files

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// refusedAsRecord reports whether err is the plain record refusal (REC-02).
func refusedAsRecord(err error) bool {
	var api *domain.APIError
	return errors.As(err, &api) && api.Code == domain.CodeConflict && api.Message == RecordRefusal
}

// stageUpload stages body as an upload through the HTTP routes and returns its id.
func stageUpload(t *testing.T, c apiClient, matter domain.ID, name, body string) domain.ID {
	t.Helper()
	var up Upload
	if _, err := c.json("POST", "/api/v1/file-uploads", UploadRequest{FileName: name, MatterID: matter, SizeBytes: int64(len(body)), MediaType: "text/plain"}, &up); err != nil {
		t.Fatal(err)
	}
	hdr := map[string]string{"Content-Type": "application/octet-stream", "Content-Range": "bytes 0-" + itoa(len(body)-1) + "/" + itoa(len(body))}
	if _, err := c.do("PUT", "/api/v1/file-uploads/"+string(up.ID), strings.NewReader(body), hdr, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.json("POST", "/api/v1/file-uploads/"+string(up.ID)+"/complete", map[string]any{}, nil); err != nil {
		t.Fatal(err)
	}
	return up.ID
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

// TestPGREC01StaffAPICreatesARecord is REC-01 on the staff API: publishFile and
// files:bulk take record true, the File answer shows it, a publish without it is not a
// record, and no later write can set or clear it.
func TestPGREC01StaffAPICreatesARecord(t *testing.T) {
	e := newEnv(t)
	srv := e.server(func(*http.Request) (domain.Principal, error) { return e.staff, nil })
	c := apiClient{t: t, url: srv.URL}
	var rec, plain FileView
	up := stageUpload(t, c, e.open, "text-from-avery.txt", "From +15555550100: synthetic message\n")
	if _, err := c.json("POST", "/api/v1/files", map[string]any{"upload_id": up, "record": true}, &rec); err != nil {
		t.Fatal(err)
	}
	if !rec.Record {
		t.Fatalf("published record = %+v", rec)
	}
	up = stageUpload(t, c, e.open, "notes.txt", "plain notes\n")
	if _, err := c.json("POST", "/api/v1/files", map[string]any{"upload_id": up}, &plain); err != nil {
		t.Fatal(err)
	}
	if plain.Record {
		t.Fatal("a publish without the flag made a record")
	}
	var got FileView
	if _, err := c.json("GET", "/api/v1/files/"+string(rec.ID), nil, &got); err != nil || !got.Record {
		t.Fatalf("read back record = %+v, %v", got, err)
	}
	// The flag is set only at creation: PATCH doesn't take it, either way.
	for _, f := range []FileView{rec, plain} {
		for _, v := range []bool{true, false} {
			if code, _ := c.json("PATCH", "/api/v1/files/"+string(f.ID), map[string]any{"record": v}, nil); code != http.StatusBadRequest {
				t.Fatalf("PATCH record %v on %s = %d", v, f.Name, code)
			}
		}
	}
	if _, err := c.json("GET", "/api/v1/files/"+string(plain.ID), nil, &got); err != nil || got.Record {
		t.Fatalf("plain file became a record: %+v %v", got, err)
	}
	// files:bulk takes the flag per item.
	a := stageUpload(t, c, e.open, "bulk-text.txt", "bulk synthetic text\n")
	b := stageUpload(t, c, e.open, "bulk-plain.txt", "bulk plain\n")
	var batch struct {
		Data []FileView `json:"data"`
	}
	if _, err := c.json("POST", "/api/v1/files:bulk", map[string]any{"items": []map[string]any{{"upload_id": a, "record": true}, {"upload_id": b}}}, &batch); err != nil {
		t.Fatal(err)
	}
	if len(batch.Data) != 2 || !batch.Data[0].Record || batch.Data[1].Record {
		t.Fatalf("bulk = %+v", batch.Data)
	}
}

// TestPGREC02EveryChangeToARecordIsRefused is REC-02: a new version (upload, editor,
// Doc Tender conversion), a restored version, trash, purge and a move to another matter
// are refused for staff, attorneys and admins, over the service and the HTTP routes,
// with the plain sentence. Rename, folder moves, status and sharing still work, and the
// wall still hides the record from someone outside it.
func TestPGREC02EveryChangeToARecordIsRefused(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	rec := e.create(e.staff, NewFile{Name: "text-2026-12-09.txt", MatterID: e.open, Record: true, Origin: "received"}, "From +15555550100: synthetic threat text\n")
	if !rec.Record {
		t.Fatal("Create did not keep the record flag")
	}
	v1 := *rec.CurrentVersionID
	for _, who := range []domain.Principal{e.staff, e.attorney, e.admin} {
		for _, how := range []string{"upload", "editor", "editor_run", "conversion", "grouping", "module"} {
			if _, err := e.svc.SaveVersion(ctx, who, rec.ID, strings.NewReader("edited"), 6, SaveOptions{How: how}); !refusedAsRecord(err) {
				t.Fatalf("%v save (%s) = %v", who.Roles, how, err)
			}
		}
		if _, err := e.svc.RestoreVersion(ctx, who, rec.ID, v1); !refusedAsRecord(err) {
			t.Fatalf("%v restore version = %v", who.Roles, err)
		}
		if _, err := e.svc.Trash(ctx, who, rec.ID); !refusedAsRecord(err) {
			t.Fatalf("%v trash = %v", who.Roles, err)
		}
		other := e.closed
		if _, err := e.svc.UpdateMetadata(ctx, who, rec.ID, Metadata{MatterID: &other}); !refusedAsRecord(err) {
			t.Fatalf("%v move matter = %v", who.Roles, err)
		}
	}
	if err := e.svc.Purge(ctx, e.admin, rec.ID, rec.Name); !refusedAsRecord(err) {
		t.Fatalf("admin purge = %v", err)
	}
	// The same refusals over HTTP, as an admin, with the sentence in the answer.
	srv := e.server(func(*http.Request) (domain.Principal, error) { return e.admin, nil })
	c := apiClient{t: t, url: srv.URL}
	f := "/api/v1/files/" + string(rec.ID)
	up := stageUpload(t, c, e.open, "replacement.txt", "replacement\n")
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{"POST", f + "/versions", map[string]any{"upload_id": up}},
		{"POST", f + "/versions/" + string(v1) + "/restore", map[string]any{}},
		{"POST", f + "/trash", map[string]any{}},
		{"POST", f + "/purge", map[string]any{"confirm_name": rec.Name}},
		{"PATCH", f, map[string]any{"matter_id": e.closed}},
	} {
		code, err := c.json(call.method, call.path, call.body, nil)
		if code != http.StatusConflict || err == nil || !strings.Contains(err.Error(), "kept as a record and can't be changed or deleted") {
			t.Fatalf("%s %s = %d %v", call.method, call.path, code, err)
		}
	}
	// The refused upload is still staged: nothing was taken from it.
	var staged Upload
	if _, err := c.json("GET", "/api/v1/file-uploads/"+string(up), nil, &staged); err != nil || staged.Status != "staged" {
		t.Fatalf("refused version upload = %+v %v", staged, err)
	}
	// Name, folder, status, category and sharing still change.
	renamed, err := e.svc.Rename(ctx, e.staff, rec.ID, "2026-12-09 text from Avery Sample")
	if err != nil || renamed.Name != "2026-12-09 text from Avery Sample.txt" {
		t.Fatalf("rename = %+v %v", renamed, err)
	}
	folders, err := e.svc.Folders(ctx, e.staff, e.open)
	if err != nil || len(folders) == 0 {
		t.Fatalf("folders = %v %v", folders, err)
	}
	if moved, err := e.svc.MoveToFolder(ctx, e.staff, rec.ID, folders[0].ID); err != nil || moved.FolderID == nil || *moved.FolderID != folders[0].ID {
		t.Fatalf("folder move = %+v %v", moved, err)
	}
	if _, err := e.svc.MarkStatus(ctx, e.staff, rec.ID, "filed"); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := e.svc.UpdateMetadata(ctx, e.staff, rec.ID, Metadata{SharedWithClient: &yes}); err != nil {
		t.Fatal(err)
	}
	vs, err := e.svc.Versions(ctx, e.admin, rec.ID)
	if err != nil || len(vs) != 1 || vs[0].ID != v1 {
		t.Fatalf("versions = %+v %v", vs, err)
	}
	got, err := e.svc.Get(ctx, e.admin, rec.ID)
	if err != nil || !got.Record || got.TrashedAt != nil || got.MatterID == nil || *got.MatterID != e.open || *got.CurrentVersionID != v1 {
		t.Fatalf("record after refusals = %+v %v", got, err)
	}
	// A record with no matter yet can be filed on one once; after that it stays.
	loose := e.create(e.admin, NewFile{Name: "unmatched-text.txt", ContactID: e.clientContact, Record: true}, "unmatched synthetic text\n")
	open := e.open
	if filed, err := e.svc.UpdateMetadata(ctx, e.admin, loose.ID, Metadata{MatterID: &open}); err != nil || filed.MatterID == nil || *filed.MatterID != e.open {
		t.Fatalf("filing a record on its first matter = %+v %v", filed, err)
	}
	walled := e.walled
	if _, err := e.svc.UpdateMetadata(ctx, e.admin, loose.ID, Metadata{MatterID: &walled}); !refusedAsRecord(err) {
		t.Fatalf("second matter move = %v", err)
	}
	// Walls still apply to reading a record.
	sealed := e.create(e.attorney, NewFile{Name: "walled-text.txt", MatterID: e.walled, Record: true}, "walled synthetic text\n")
	if _, err := e.svc.Get(ctx, e.outsider, sealed.ID); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("outsider reads a walled record: %v", err)
	}
	if got, err := e.svc.Get(ctx, e.staff, sealed.ID); err != nil || !got.Record {
		t.Fatalf("staff inside the wall = %+v %v", got, err)
	}
}

// TestPGREC04DatabaseGuardRefusesRawChanges is REC-04's database half: with the service
// out of the way, the guard from migration 2320 still refuses a raw delete of a record
// file or its version, a raw update of its content, matter, trash or purge marks or its
// flag, a second version row, and a TRUNCATE. A raw rename passes, and an ordinary file
// can't be made a record after the fact.
func TestPGREC04DatabaseGuardRefusesRawChanges(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	rec := e.create(e.staff, NewFile{Name: "guarded-text.txt", MatterID: e.open, Record: true}, "guarded synthetic text\n")
	plain := e.create(e.staff, NewFile{Name: "plain.txt", MatterID: e.open}, "plain\n")
	v1 := string(*rec.CurrentVersionID)
	refused := func(q string, args ...any) {
		t.Helper()
		_, err := e.pool.ExecContext(ctx, q, args...)
		if err == nil || !strings.Contains(err.Error(), "kept as a record") {
			t.Fatalf("%s: %v", q, err)
		}
	}
	refused(`DELETE FROM files WHERE id = $1`, rec.ID)
	refused(`UPDATE files SET current_version_id = $2 WHERE id = $1`, rec.ID, string(id(t)))
	refused(`UPDATE files SET record = false WHERE id = $1`, rec.ID)
	refused(`UPDATE files SET trashed_at = 1 WHERE id = $1`, rec.ID)
	refused(`UPDATE files SET purged_at = 1 WHERE id = $1`, rec.ID)
	refused(`UPDATE files SET matter_id = $2 WHERE id = $1`, rec.ID, e.closed)
	refused(`UPDATE files SET matter_id = NULL WHERE id = $1`, rec.ID)
	refused(`DELETE FROM file_versions WHERE id = $1`, v1)
	refused(`UPDATE file_versions SET sha256 = 'x' WHERE id = $1`, v1)
	refused(`INSERT INTO file_versions (id, created_at, updated_at, created_by, file_id, number, storage_backend_id, storage_key, size_bytes,
sha256, media_type, saved_by, saved_at, how, note, quarantined)
SELECT $2, created_at, updated_at, created_by, file_id, 2, storage_backend_id, storage_key, size_bytes, sha256, media_type, saved_by, saved_at, how, note, quarantined
FROM file_versions WHERE id = $1`, v1, string(id(t)))
	refused(`TRUNCATE file_versions CASCADE`)
	refused(`TRUNCATE files CASCADE`)
	if _, err := e.pool.ExecContext(ctx, `UPDATE files SET name = 'raw rename.txt' WHERE id = $1`, rec.ID); err != nil {
		t.Fatalf("raw rename of a record: %v", err)
	}
	if _, err := e.pool.ExecContext(ctx, `UPDATE files SET record = true WHERE id = $1`, plain.ID); err == nil || !strings.Contains(err.Error(), "Only a new file can be kept as a record") {
		t.Fatalf("raw flag on an old file: %v", err)
	}
	// An ordinary file is untouched by the guard.
	if _, err := e.pool.ExecContext(ctx, `UPDATE files SET trashed_at = 1 WHERE id = $1`, plain.ID); err != nil {
		t.Fatalf("ordinary trash: %v", err)
	}
	got, err := e.svc.Get(ctx, e.admin, rec.ID)
	if err != nil || !got.Record || string(*got.CurrentVersionID) != v1 {
		t.Fatalf("record after raw tries = %+v %v", got, err)
	}
}

// TestPGREC04PagesShowKeptAsRecord is REC-04's page half: the Files tab and the file
// page show "Kept as record", the record row has no Move to trash button and its page no
// Edit link, an ordinary file keeps both, and the upload panel offers the box that
// publishes with record true.
func TestPGREC04PagesShowKeptAsRecord(t *testing.T) {
	e := newEnv(t)
	rec := e.create(e.staff, NewFile{Name: "text-record.docx", MatterID: e.open, Record: true}, "synthetic text record")
	plain := e.create(e.staff, NewFile{Name: "draft-letter.docx", MatterID: e.open}, "synthetic draft")
	page := func(path string) string {
		t.Helper()
		h, err := NewHandler(e.svc, os.DirFS("../../web/templates/files"), func(*http.Request) (domain.Principal, error) { return e.admin, nil })
		if err != nil {
			t.Fatal(err)
		}
		srv := httptest.NewServer(h.Routes())
		defer srv.Close()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d %s", path, resp.StatusCode, b)
		}
		return string(b)
	}
	tab := page("/practice/matters/" + string(e.open) + "/files")
	row := func(f FileView) string {
		start := strings.Index(tab, `href="/files/`+string(f.ID)+`"`)
		if start < 0 {
			t.Fatalf("no row for %s", f.Name)
		}
		end := strings.Index(tab[start:], "</tr>")
		return tab[start : start+end]
	}
	if r := row(rec); !strings.Contains(r, "Kept as record") || strings.Contains(r, "/trash") {
		t.Fatalf("record row:\n%s", r)
	}
	if r := row(plain); strings.Contains(r, "Kept as record") || !strings.Contains(r, "/trash") {
		t.Fatalf("ordinary row:\n%s", r)
	}
	if !strings.Contains(tab, `id="keep-record"`) {
		t.Fatal("the upload panel has no Keep as a record box")
	}
	if js := page("/files/static/files.js"); !strings.Contains(js, "keep-record") || !strings.Contains(js, "pub.record = true") {
		t.Fatal("files.js doesn't publish the record flag")
	}
	if p := page("/files/" + string(rec.ID)); !strings.Contains(p, "Kept as record") || strings.Contains(p, "/edit") {
		t.Fatalf("record page:\n%s", p)
	}
	if p := page("/files/" + string(plain.ID)); strings.Contains(p, "Kept as record") || !strings.Contains(p, "/files/"+string(plain.ID)+"/edit") {
		t.Fatalf("ordinary page:\n%s", p)
	}
}

// TestPGREC01ClientCannotCreateARecord: the firm can never remove a record, so a client
// portal user can't create one, over publish or files:bulk. A plain publish still works.
func TestPGREC01ClientCannotCreateARecord(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.modules(map[string]bool{"client-portal": true})
	open := e.open
	portal := domain.Principal{
		Source: domain.SourceModule, ModuleID: "client-portal",
		UserID: e.client.UserID, Roles: []domain.Role{domain.RoleClient},
	}
	up := e.stage(portal, UploadRequest{FileName: "client-text.txt", MatterID: open}, "synthetic client upload\n")
	if _, err := e.svc.PublishUpload(ctx, portal, Publish{UploadID: up, MatterID: &open, Record: true}); !isCode(err, domain.CodeForbidden) || !strings.Contains(err.Error(), ClientRecordRefusal) {
		t.Fatalf("client publish with record = %v", err)
	}
	b := e.stage(portal, UploadRequest{FileName: "client-bulk.txt", MatterID: open}, "synthetic client bulk\n")
	if _, err := e.svc.PublishBatch(ctx, portal, []BulkItem{{UploadID: b, MatterID: &open, Record: true}}); err == nil {
		t.Fatal("client bulk with record was accepted")
	}
	var rows int
	if err := e.pool.QueryRowContext(ctx, `SELECT count(*) FROM files WHERE record`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("records after client tries = %d, %v", rows, err)
	}
	plain, err := e.svc.PublishUpload(ctx, portal, Publish{UploadID: up, MatterID: &open})
	if err != nil || plain.Record {
		t.Fatalf("client plain publish = %+v, %v", plain, err)
	}
}
