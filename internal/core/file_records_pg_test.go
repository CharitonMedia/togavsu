package core

import (
	"context"
	"crypto/ed25519"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

const recordRefusal = "This file is kept as a record and can't be changed or deleted."

// textingManifest is a texting module that files every text it receives.
func textingManifest(id string) string {
	return `id: ` + id + `
name: Synthetic Texting ` + id + `
version: "1.0.0"
author: Synthetic author
container:
  image: ghcr.io/example/` + id + `
  digest: sha256:5555555555555555555555555555555555555555555555555555555555555555
  port: 8080
permissions:
  - scope: files:read
  - scope: files:write
`
}

// TestFileRecordsOnTheCore is REC-01 to REC-04 on the running core with a real module
// token: a texting module files a received text as a record through
// modulekit.PublishFile, and a staff upload does the same with "record": true. No
// caller, admins included, can add a version, restore one, trash, purge or move the
// record to another matter, over HTTP or MCP; renaming and folder moves still work.
// Closing and reopening the matter works, deleting the matter is refused, a raw delete
// of the file is refused by the database guard, and the wall still applies to reading.
func TestFileRecordsOnTheCore(t *testing.T) {
	x := newExt(t)
	d := x.docs
	ctx := context.Background()
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("texting", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(textingManifest("texting")))); problem != "" {
		t.Fatalf("install: %s", problem)
	}
	x.approveOnTab("texting")
	token := x.rt.Last("texting").Secrets["togavsu_api_token"]
	mod := newClient(t, d.srv.URL)
	mod.bearer = token

	matter, _ := d.matter("Sample v. Placeholder", "avery.sample@client.example", nil)
	other, _ := d.matter("Example Law LLC general", "", nil)
	mod.must(http.StatusCreated, "POST", "/api/v1/files/publication-grants", map[string]any{"assignment": "matter", "matter_id": matter, "source": "importer"})

	// REC-01: the module path. The whole text, with its transmission details, is filed.
	text := []byte("From: +15555550100\nTo: +15555550199\nReceived: 2026-12-09T15:04:05Z\nMessage-ID: synthetic-0001\n\nSynthetic threatening text.\n")
	pub, err := modulekit.PublishFile(ctx, nil, d.srv.URL, token, "", modulekit.PublishFileRequest{
		Name: "text-2026-12-09-1504.txt", MatterID: matter, MediaType: "text/plain", Origin: "received", Record: true, Data: text,
	})
	if err != nil {
		t.Fatalf("module publish: %v", err)
	}
	if !pub.Record || pub.MatterID == nil || *pub.MatterID != matter {
		t.Fatalf("module record: %+v", pub)
	}
	modFile := "/api/v1/files/" + pub.ID
	if r := d.admin.must(http.StatusOK, "GET", modFile, nil); r.json["record"] != true {
		t.Fatalf("read back: %s", r.body)
	}
	if got := d.admin.must(http.StatusOK, "GET", modFile+"/versions/"+*pub.CurrentVersionID+"/download", nil); got.body != string(text) {
		t.Fatalf("filed text = %q", got.body)
	}
	// REC-01: the staff API path. An upload without the flag is not a record.
	staffRec := d.upload(d.staff, matter, "screenshot-text.txt", "text/plain", []byte("synthetic screenshot text\n"), map[string]any{"record": true})
	if staffRec["record"] != true {
		t.Fatalf("staff record: %v", staffRec)
	}
	plain := d.upload(d.staff, matter, "notes.txt", "text/plain", []byte("notes\n"), nil)
	if plain["record"] != false {
		t.Fatalf("plain upload: %v", plain)
	}
	if r := d.admin.do("PATCH", "/api/v1/files/"+str(t, plain, "id"), map[string]any{"record": true}); r.code != http.StatusBadRequest {
		t.Fatalf("PATCH record on a plain file: %d %s", r.code, r.body)
	}

	// REC-02: every change route is refused, admin included, with the plain sentence.
	stage := func(c *client) string {
		t.Helper()
		body := []byte("replacement\n")
		up := c.must(http.StatusCreated, "POST", "/api/v1/file-uploads", map[string]any{"file_name": "replacement.txt", "matter_id": matter, "size_bytes": len(body), "media_type": "text/plain"})
		id := str(t, up.json, "id")
		c.raw("PUT", "/api/v1/file-uploads/"+id, body, "Content-Type", "application/octet-stream", "Content-Range", "bytes 0-11/12")
		c.must(http.StatusOK, "POST", "/api/v1/file-uploads/"+id+"/complete", map[string]any{})
		return id
	}
	for _, f := range []string{pub.ID, str(t, staffRec, "id")} {
		path := "/api/v1/files/" + f
		v1 := str(t, d.admin.must(http.StatusOK, "GET", path, nil).json, "current_version_id")
		for name, c := range map[string]*client{"admin": d.admin, "attorney": d.atty, "staff": d.staff, "module": mod} {
			for _, call := range []struct {
				method, path string
				body         any
			}{
				{"POST", path + "/versions", map[string]any{"upload_id": stage(c)}},
				{"POST", path + "/versions/" + v1 + "/restore", map[string]any{}},
				{"POST", path + "/trash", map[string]any{}},
				{"PATCH", path, map[string]any{"matter_id": other}},
			} {
				r := c.do(call.method, call.path, call.body)
				if name == "module" && r.code == http.StatusForbidden {
					continue // these routes take no module service call at all
				}
				if r.code != http.StatusConflict || !strings.Contains(r.body, recordRefusal) {
					t.Fatalf("%s %s %s: %d %s", name, call.method, call.path, r.code, r.body)
				}
			}
		}
		name := str(t, d.admin.must(http.StatusOK, "GET", path, nil).json, "name")
		if r := d.admin.do("POST", path+"/purge", map[string]any{"confirm_name": name}); r.code != http.StatusConflict || !strings.Contains(r.body, recordRefusal) {
			t.Fatalf("admin purge: %d %s", r.code, r.body)
		}
		// The same through MCP with an admin token.
		adminTok := d.token(map[string]any{"name": "records admin", "owner_user_id": d.adminID, "scopes": []string{"files:read", "files:write"}})
		for _, call := range []struct {
			method, path string
			args         map[string]any
		}{
			{"POST", "/api/v1/files/{file_id}/trash", map[string]any{"path": map[string]any{"file_id": f}}},
			{"POST", "/api/v1/files/{file_id}/purge", map[string]any{"path": map[string]any{"file_id": f}, "body": map[string]any{"confirm_name": name}}},
			{"POST", "/api/v1/files/{file_id}/versions", map[string]any{"path": map[string]any{"file_id": f}, "body": map[string]any{"upload_id": stage(d.admin)}}},
			{"PATCH", "/api/v1/files/{file_id}", map[string]any{"path": map[string]any{"file_id": f}, "body": map[string]any{"matter_id": other}}},
		} {
			if r := mcpCall(adminTok, toolName(t, call.method, call.path), call.args); !strings.Contains(r.body, `"isError":true`) || !strings.Contains(r.body, recordRefusal) {
				t.Fatalf("MCP %s %s: %s", call.method, call.path, r.body)
			}
		}
		// Name and folder still change.
		d.staff.must(http.StatusOK, "POST", path+"/rename", map[string]any{"name": "2026-12-09 text from Avery Sample"})
		folders := d.staff.must(http.StatusOK, "GET", "/api/v1/folders?matter_id="+matter, nil)
		list, _ := folders.json["data"].([]any)
		if len(list) == 0 {
			t.Fatalf("no folders on the matter: %s", folders.body)
		}
		folder := list[len(list)-1].(map[string]any)["id"].(string)
		if r := d.staff.must(http.StatusOK, "POST", path+"/move", map[string]any{"folder_id": folder}); r.json["folder_id"] != folder {
			t.Fatalf("folder move: %s", r.body)
		}
		got := d.admin.must(http.StatusOK, "GET", path, nil).json
		if got["record"] != true || got["trashed_at"] != nil || got["matter_id"] != matter || got["current_version_id"] != v1 {
			t.Fatalf("record after refusals: %v", got)
		}
	}

	// REC-03: the matter closes and reopens as today; a raw matter delete is refused.
	if _, _, err := x.app.Practice.CloseMatter(ctx, x.adminP(), domain.ID(matter), practice.CloseInput{Reason: "synthetic close", Acknowledge: true, IdempotencyKey: "rec-close"}); err != nil {
		t.Fatalf("close: %v", err)
	}
	if r := d.admin.must(http.StatusOK, "GET", modFile, nil); r.json["record"] != true || r.json["trashed_at"] != nil {
		t.Fatalf("record on a closed matter: %s", r.body)
	}
	if _, err := x.app.Practice.ReopenMatter(ctx, x.adminP(), domain.ID(matter), "synthetic reopen"); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	// No core route deletes a matter; the files foreign key refuses a raw one, and if a
	// cascade were ever added the record guard would refuse the file's delete.
	if _, err := x.app.Pool.ExecContext(ctx, `DELETE FROM core.matters WHERE id = $1`, matter); err == nil || !strings.Contains(err.Error(), "files_matter_id_fkey") {
		t.Fatalf("raw matter delete: %v", err)
	}

	// REC-04: the database guard refuses a raw delete of the file and its version.
	if _, err := x.app.Pool.ExecContext(ctx, `DELETE FROM core.files WHERE id = $1`, pub.ID); err == nil || !strings.Contains(err.Error(), "kept as a record") {
		t.Fatalf("raw file delete: %v", err)
	}
	if _, err := x.app.Pool.ExecContext(ctx, `DELETE FROM core.file_versions WHERE file_id = $1`, pub.ID); err == nil || !strings.Contains(err.Error(), "kept as a record") {
		t.Fatalf("raw version delete: %v", err)
	}

	// Walls still apply to reading a record.
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(matter), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	if r := d.staff.do("GET", modFile, nil); r.code != http.StatusNotFound {
		t.Fatalf("staff outside the wall: %d %s", r.code, r.body)
	}
	if r := d.atty.must(http.StatusOK, "GET", modFile, nil); r.json["record"] != true {
		t.Fatalf("attorney on the wall: %s", r.body)
	}
}
