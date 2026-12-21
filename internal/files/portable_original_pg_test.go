package files_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
)

const portableBody = "synthetic-portable-original"
const portableChanged = "synthetic-portable-original-changed"
const portableSavedAt = "2026-12-16T15:30:00Z"

func TestPortableOriginalBytesProvenanceAndReplay(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	users := countRows(t, e, `SELECT count(*) FROM users`)
	kept := e.Create(e.Staff(), "kept.pdf", e.OpenMatter(), "kept-bytes")
	notified := e.Notified()
	if notified < 1 {
		t.Fatal("create did not notify")
	}
	folder, err := e.Service().CreateFolder(ctx, e.Staff(), e.OpenMatter(), "Imported", 0)
	if err != nil {
		t.Fatal(err)
	}
	id := portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-1"}
	body := singleArchive(t, "file-1", "ver-1", "matter-1", "folder-1", "application/pdf", portableBody)
	rejected := importRequest(body, string(e.OpenMatter()), string(folder.ID), id, "Letter.pdf")
	rejected.Mappings.Matters = append(rejected.Mappings.Matters, portabledocuments.Mapping{SourceID: "matter-1", DestinationID: string(e.SecondMatter())})
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), rejected); !errors.Is(err, portabledocuments.ErrRejected) {
		t.Fatalf("contradictory mapping: %v", err)
	}
	missing := importRequest(body, string(e.OpenMatter()), string(folder.ID), id, "Letter.pdf")
	missing.Mappings = portabledocuments.Mappings{}
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), missing); !errors.Is(err, portabledocuments.ErrRejected) {
		t.Fatalf("missing mapping: %v", err)
	}
	if countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 || countRows(t, e, `SELECT count(*) FROM files`) != 1 {
		t.Fatal("invalid mapping wrote a file")
	}

	req := importRequest(body, string(e.OpenMatter()), string(folder.ID), id, "Letter.pdf")
	got, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Repeated || got.SourceFileID != "file-1" || got.SourceVersionID != "ver-1" || got.SHA256 != shaHex([]byte(portableBody)) || got.SizeBytes != int64(len(portableBody)) {
		t.Fatalf("imported %+v", got)
	}
	events := e.VersionNotifications()
	if len(events) != notified+1 || events[notified].FileID != got.FileID || events[notified].VersionID != got.VersionID || events[notified].Source != "importer" {
		t.Fatalf("expected one arrival for the current imported version: %+v", events)
	}
	if countRows(t, e, `SELECT count(*) FROM users`) != users {
		t.Fatal("import synthesized a user")
	}
	if countRows(t, e, `SELECT count(*) FROM file_links`) != 0 || countRows(t, e, `SELECT count(*) FROM file_renditions`) != 0 || countRows(t, e, `SELECT count(*) FROM file_uploads`) != 0 {
		t.Fatal("import wrote a link, rendition, or upload")
	}
	assertOriginal(t, e, got, e.Staff(), folder.ID, portableBody)
	keptBody := readVersion(t, e, e.Staff(), kept.ID, *kept.CurrentVersionID)
	if keptBody != "kept-bytes" {
		t.Fatalf("existing file changed: %q", keptBody)
	}

	tender := e.Admin()
	tender.Source = domain.SourceSystem
	filed, err := e.Service().ApplyTender(ctx, tender, got.FileID, files.TenderUpdate{Name: "Tender Letter.pdf"})
	if err != nil || filed.File.Name != "Tender Letter.pdf" || filed.File.FolderID == nil || *filed.File.FolderID != folder.ID {
		t.Fatalf("Doc Tender filing: %+v %v", filed, err)
	}
	restoredReq := importRequest(repackPortableArchive(t, body), string(e.OpenMatter()), string(folder.ID), id, "Letter.pdf")
	restoredReq.Identity.InstallationID = "restored-installation"
	again, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), restoredReq)
	if err != nil {
		t.Fatal(err)
	}
	if e.Notified() != notified+1 {
		t.Fatal("replay emitted a duplicate arrival")
	}
	if !again.Repeated || again.FileID != got.FileID || again.VersionID != got.VersionID {
		t.Fatalf("replay %+v", again)
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != 2 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 1 || countRows(t, e, `SELECT count(*) FROM file_versions WHERE file_id = $1`, string(got.FileID)) != 1 || countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`) != 0 {
		t.Fatal("replay wrote another file or version")
	}
	if readVersion(t, e, e.Staff(), got.FileID, got.VersionID) != portableBody || readVersion(t, e, e.Staff(), kept.ID, *kept.CurrentVersionID) != "kept-bytes" {
		t.Fatal("replay changed bytes")
	}

	stampChanged := singleArchiveAt(t, "file-1", "ver-1", "matter-1", "folder-1", "application/pdf", portableBody, "2026-12-17T15:30:00Z")
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(stampChanged, string(e.OpenMatter()), string(folder.ID), id, "Letter.pdf")); !errors.Is(err, files.ErrPortableConflict) {
		t.Fatalf("changed source save time: %v", err)
	}

	renamed := req
	renamed.Review.DisplayName = "Other.pdf"
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), renamed); !errors.Is(err, files.ErrPortableConflict) {
		t.Fatalf("changed name: %v", err)
	}
	var name string
	if err := e.Pool().QueryRowContext(ctx, `SELECT name FROM files WHERE id = $1`, string(got.FileID)).Scan(&name); err != nil || name != "Tender Letter.pdf" {
		t.Fatalf("name changed to %q (%v)", name, err)
	}

	changed := singleArchive(t, "file-1", "ver-1", "matter-1", "folder-1", "application/pdf", portableChanged)
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(changed, string(e.OpenMatter()), string(folder.ID), id, "Letter.pdf")); !errors.Is(err, files.ErrPortableConflict) {
		t.Fatalf("changed source: %v", err)
	}
	if readVersion(t, e, e.Staff(), got.FileID, got.VersionID) != portableBody || countRows(t, e, `SELECT count(*) FROM files`) != 2 {
		t.Fatal("changed source replaced the file")
	}

	token := e.Staff()
	token.Source = domain.SourceAPIToken
	apiBody := singleArchive(t, "file-api", "ver-api", "matter-1", "folder-1", "application/pdf", "synthetic-api-original")
	api, err := portabledocuments.Import(ctx, e.Service(), token, importRequest(apiBody, string(e.OpenMatter()), string(folder.ID), portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-api"}, "Api.pdf"))
	if err != nil || api.Repeated || api.FileID == got.FileID {
		t.Fatalf("api token import %+v %v", api, err)
	}
	var actor, source string
	if err := e.Pool().QueryRowContext(ctx, `SELECT actor_id, source FROM audit_log WHERE entity = 'file' AND entity_id = $1 AND field = 'version'`, string(api.FileID)).Scan(&actor, &source); err != nil {
		t.Fatal(err)
	}
	if actor != string(e.Staff().UserID) || source != string(domain.SourceAPIToken) {
		t.Fatalf("audit actor %s %s", actor, source)
	}
	if _, err := e.Service().Rename(ctx, e.Staff(), got.FileID, "Person renamed.pdf"); err != nil {
		t.Fatal(err)
	}
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req); !errors.Is(err, files.ErrPortableConflict) {
		t.Fatalf("replay after a person's filing change: %v", err)
	}
}

func TestPortableOriginalAccess(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	folder, err := e.Service().CreateFolder(ctx, e.Staff(), e.OpenMatter(), "Imported", 0)
	if err != nil {
		t.Fatal(err)
	}
	missingMatter, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	body := singleArchive(t, "file-1", "ver-1", "matter-1", "folder-1", "application/pdf", portableBody)
	id := portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-1"}
	beforeFiles := countRows(t, e, `SELECT count(*) FROM files`)
	cases := []struct {
		name   string
		caller domain.Principal
		matter domain.ID
		folder domain.ID
		code   string
	}{
		{name: "missing matter", caller: e.SecondStaff(), matter: missingMatter, folder: folder.ID, code: "not_found"},
		{name: "client", caller: e.Client(), matter: e.OpenMatter(), folder: folder.ID, code: "forbidden"},
		{name: "accountant", caller: e.Accountant(), matter: e.OpenMatter(), folder: folder.ID, code: "forbidden"},
		{name: "module", caller: domain.Principal{UserID: e.Staff().UserID, Roles: e.Staff().Roles, Source: domain.SourceModule, ModuleID: "synthetic-module"}, matter: e.OpenMatter(), folder: folder.ID, code: "forbidden"},
		{name: "public", caller: domain.Principal{UserID: e.Staff().UserID, Roles: e.Staff().Roles, Source: domain.SourceUI, PublicWorkflowID: "public-step"}, matter: e.OpenMatter(), folder: folder.ID, code: "forbidden"},
		{name: "system", caller: domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceSystem}, matter: e.OpenMatter(), folder: folder.ID, code: "forbidden"},
		{name: "wrong folder", caller: e.Staff(), matter: e.SecondMatter(), folder: folder.ID, code: "validation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := portabledocuments.Import(ctx, e.Service(), tc.caller, importRequest(body, string(tc.matter), string(tc.folder), id, "Letter.pdf"))
			if !isCode(err, tc.code) {
				t.Fatalf("err %v", err)
			}
		})
	}
	if countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 || countRows(t, e, `SELECT count(*) FROM files`) != beforeFiles {
		t.Fatal("rejected access wrote a file")
	}
}

func TestPortableOriginalInterruptedWrite(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	disableLocalBackendEncryption(t, e)
	before := diskObjects(t, filepath.Join(e.Root(), "local"))
	body := singleArchive(t, "file-1", "ver-1", "matter-1", "", "application/pdf", portableBody)
	req := importRequest(body, string(e.OpenMatter()), "", portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-1"}, "Letter.pdf")
	interrupted := errors.New("interrupted write")
	files.SetPortableImportFault(func() error {
		assertStagedOriginalsSealed(t, e, before, portableBody)
		list, _, err := e.Service().List(context.Background(), e.Staff(), files.ListQuery{MatterID: e.OpenMatter()})
		if err != nil || len(list) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 {
			t.Errorf("uncommitted import was visible: %d %v", len(list), err)
		}
		return interrupted
	})
	t.Cleanup(func() { files.SetPortableImportFault(nil) })
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req); !errors.Is(err, interrupted) {
		t.Fatalf("interrupt: %v", err)
	}
	if !slices.Equal(diskObjects(t, filepath.Join(e.Root(), "local")), before) {
		t.Fatalf("failed write left bytes: %v", diskObjects(t, filepath.Join(e.Root(), "local")))
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 {
		t.Fatal("failed write left a row")
	}
	if e.Notified() != 0 {
		t.Fatal("rolled-back import emitted an arrival")
	}
	files.SetPortableImportFault(nil)
	got, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req)
	if err != nil || got.Repeated {
		t.Fatalf("retry %+v %v", got, err)
	}
	if readVersion(t, e, e.Staff(), got.FileID, got.VersionID) != portableBody || countRows(t, e, `SELECT count(*) FROM files`) != 1 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 1 {
		t.Fatal("retry did not leave exactly one original")
	}
}

func disableLocalBackendEncryption(t *testing.T, e *files.TestEnv) {
	t.Helper()
	var id domain.ID
	if err := e.Pool().QueryRow(`SELECT id FROM storage_backends WHERE kind = 'local_disk' AND is_default = 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	encrypt := false
	if _, err := e.Service().UpdateBackend(context.Background(), e.Admin(), id, files.BackendWrite{Encryption: &encrypt}); err != nil {
		t.Fatal(err)
	}
}

func assertStagedOriginalsSealed(t *testing.T, e *files.TestEnv, before []string, originals ...string) {
	t.Helper()
	var seen int
	for _, name := range diskObjects(t, filepath.Join(e.Root(), "local")) {
		if slices.Contains(before, name) {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, original := range originals {
			if bytes.Contains(raw, []byte(original)) {
				t.Fatal("an uncommitted portable original was written in plaintext")
			}
		}
		seen++
	}
	if seen != len(originals) {
		t.Fatalf("found %d staged objects, want %d", seen, len(originals))
	}
}

func TestPortableImportsKeepOriginalsWhenCommitReturnsAnError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		versions int
	}{
		{"single original", 1},
		{"version history", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := files.OpenTestEnv(t)
			ctx := context.Background()
			for _, query := range []string{
				`CREATE FUNCTION test_fail_file_commit() RETURNS trigger LANGUAGE plpgsql AS $$
					BEGIN RAISE EXCEPTION 'synthetic commit failure'; END $$`,
				`CREATE CONSTRAINT TRIGGER test_fail_file_commit AFTER INSERT ON files
					DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION test_fail_file_commit()`,
			} {
				if _, err := e.Pool().ExecContext(ctx, query); err != nil {
					t.Fatal(err)
				}
			}
			root := filepath.Join(e.Root(), "local")
			before := len(diskObjects(t, root))
			body := singleArchive(t, "file-1", "ver-1", "matter-1", "", "application/pdf", portableBody)
			if tc.versions == 2 {
				body = historyArchive(t, "file-1", "matter-1", "", "ver-2", []historyPart{
					{id: "ver-1", media: "application/pdf", body: portableBody},
					{id: "ver-2", media: "application/pdf", body: portableChanged},
				}, "")
			}
			req := importRequest(body, string(e.OpenMatter()), "", portabledocuments.Identity{
				InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-commit-error",
			}, "Letter.pdf")
			_, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req)
			if !audit.CommitOutcomeUnknown(err) || !strings.Contains(err.Error(), "synthetic commit failure") {
				t.Fatalf("expected commit error, got %v", err)
			}
			if got := len(diskObjects(t, root)) - before; got != tc.versions {
				t.Fatalf("retained %d originals after commit error, want %d", got, tc.versions)
			}
			if countRows(t, e, `SELECT count(*) FROM files`) != 0 {
				t.Fatal("synthetic transaction should have rolled back")
			}
		})
	}
}

func TestPortableOriginalStorageBoundary(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	before := diskObjects(t, filepath.Join(e.Root(), "local"))
	payload := []byte("synthetic-boundary")
	sum := sha256.Sum256(payload)
	base := files.PortableOriginal{
		Name: "Boundary.pdf", MatterID: e.OpenMatter(), MediaType: "application/pdf",
		InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-1",
		SourceFileID: "file-1", SourceVersionID: "ver-1", ArchiveSHA256: hex.EncodeToString(sum[:]),
	}
	t.Run("digest", func(t *testing.T) {
		in := base
		in.Size = int64(len(payload))
		in.SHA256 = strings.Repeat("ab", 32)
		_, err := e.Service().ImportPortableOriginal(ctx, e.Staff(), in, bytes.NewReader(payload))
		if !isCode(err, "conflict") {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("size", func(t *testing.T) {
		in := base
		in.Size = int64(len(payload) + 1)
		in.SHA256 = hex.EncodeToString(sum[:])
		_, err := e.Service().ImportPortableOriginal(ctx, e.Staff(), in, bytes.NewReader(payload))
		if err == nil {
			t.Fatal("short original was stored")
		}
	})
	t.Run("authorization lost after storing bytes", func(t *testing.T) {
		in := base
		in.Size = int64(len(payload))
		in.SHA256 = hex.EncodeToString(sum[:])
		denied := domain.Forbidden("test actor lost access")
		in.AuthorizeCommit = func(txCtx context.Context) error {
			if audit.Tx(txCtx, e.Pool()) == nil {
				t.Fatal("authorization check ran outside the file transaction")
			}
			if slices.Equal(diskObjects(t, filepath.Join(e.Root(), "local")), before) {
				t.Fatal("authorization check ran before storing the original")
			}
			return denied
		}
		_, err := e.Service().ImportPortableOriginal(ctx, e.Staff(), in, bytes.NewReader(payload))
		if !errors.Is(err, denied) {
			t.Fatalf("authorization lost during import: %v", err)
		}
	})
	t.Run("canceled after storing bytes", func(t *testing.T) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		files.SetPortableImportFault(func() error {
			cancel()
			return context.Canceled
		})
		t.Cleanup(func() { files.SetPortableImportFault(nil) })
		in := base
		in.Size = int64(len(payload))
		in.SHA256 = hex.EncodeToString(sum[:])
		_, err := e.Service().ImportPortableOriginal(ctx, e.Staff(), in, bytes.NewReader(payload))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled import: %v", err)
		}
	})
	if !slices.Equal(diskObjects(t, filepath.Join(e.Root(), "local")), before) || countRows(t, e, `SELECT count(*) FROM files`) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 {
		t.Fatal("rejected bytes left a file or object")
	}
}

func TestPortableOriginalParameterizedMedia(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	const declared = "text/plain; charset=utf-8"
	const text = "synthetic-parameterized-text"
	id := portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-text"}
	body := singleArchive(t, "file-text", "ver-text", "matter-1", "", declared, text)
	req := importRequest(body, string(e.OpenMatter()), "", id, "Note.txt")
	got, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req)
	if err != nil || got.Repeated {
		t.Fatalf("import %+v %v", got, err)
	}
	var stored string
	if err := e.Pool().QueryRowContext(ctx, `SELECT media_type FROM file_versions WHERE id = $1`, string(got.VersionID)).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != declared || readVersion(t, e, e.Staff(), got.FileID, got.VersionID) != text {
		t.Fatalf("stored media %q body changed", stored)
	}
	again, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req)
	if err != nil || !again.Repeated || again.FileID != got.FileID || again.VersionID != got.VersionID {
		t.Fatalf("replay %+v %v", again, err)
	}
	if err := e.Pool().QueryRowContext(ctx, `SELECT media_type FROM portable_document_provenance WHERE file_id = $1`, string(got.FileID)).Scan(&stored); err != nil || stored != declared {
		t.Fatalf("provenance media %q %v", stored, err)
	}

	malformed := singleArchive(t, "file-bad", "ver-bad", "matter-1", "", "text", text)
	before := countRows(t, e, `SELECT count(*) FROM portable_document_provenance`)
	filesBefore := countRows(t, e, `SELECT count(*) FROM files`)
	badID := id
	badID.DatasetID = "dataset-bad"
	_, err = portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(malformed, string(e.OpenMatter()), "", badID, "Bad.txt"))
	if err == nil {
		t.Fatal("malformed media type was stored")
	}
	if countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != before || countRows(t, e, `SELECT count(*) FROM files`) != filesBefore {
		t.Fatal("malformed media type wrote a file")
	}
}

func TestPortableOriginalRejectsDeclaredAccess(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	beforeBytes := diskObjects(t, filepath.Join(e.Root(), "local"))
	audits := countRows(t, e, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
	cases := []struct {
		name  string
		files string
	}{
		{name: "attorney-only", files: `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":null,"attorney_only":true}`},
		{name: "client-share", files: `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":null,"shared_with_client":true}`},
		{name: "ambiguous", files: `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":null,"attorney_only":"yes"}`},
		{name: "null-attorney", files: `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":null,"attorney_only":null}`},
		{name: "null-share", files: `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":null,"shared_with_client":null}`},
		{name: "null-library", files: `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":null,"library":null}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := zipArchive(t, map[string]string{
				"matters": `{"id":"matter-1"}`,
				"files":   tc.files,
				"file_versions": fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"number":1,"media_type":"application/pdf","size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":false}`,
					len(portableBody), shaHex([]byte(portableBody)), portableSavedAt),
			}, map[string]string{"documents/file-1/ver-1/original": portableBody})
			_, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(body, string(e.OpenMatter()), "", portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-" + tc.name}, "Secret.pdf"))
			if err == nil {
				t.Fatal("restricted source was stored")
			}
		})
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 {
		t.Fatal("restricted source wrote a file or provenance")
	}
	if countRows(t, e, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != audits {
		t.Fatal("restricted source wrote a success audit")
	}
	if !slices.Equal(diskObjects(t, filepath.Join(e.Root(), "local")), beforeBytes) {
		t.Fatal("restricted source left stored bytes")
	}
}

func TestPortableOriginalAllowsExplicitFalse(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	body := zipArchive(t, map[string]string{
		"matters": `{"id":"matter-1"}`,
		"files":   `{"id":"file-1","current_version":{"entity":"file_versions","id":"ver-1"},"matter":{"entity":"matters","id":"matter-1"},"contact":null,"folder":null,"attorney_only":false,"shared_with_client":false,"library":false}`,
		"file_versions": fmt.Sprintf(`{"id":"ver-1","file":{"entity":"files","id":"file-1"},"number":1,"media_type":"application/pdf","size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":false}`,
			len(portableBody), shaHex([]byte(portableBody)), portableSavedAt),
	}, map[string]string{"documents/file-1/ver-1/original": portableBody})
	got, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(body, string(e.OpenMatter()), "", portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-false"}, "Open.pdf"))
	if err != nil || got.Repeated {
		t.Fatalf("explicit false %+v %v", got, err)
	}
	var attorney, shared int
	var library bool
	if err := e.Pool().QueryRowContext(ctx, `SELECT attorney_only, shared_with_client, library FROM files WHERE id = $1`, string(got.FileID)).Scan(&attorney, &shared, &library); err != nil {
		t.Fatal(err)
	}
	if attorney != 0 || shared != 0 || library || countRows(t, e, `SELECT count(*) FROM files`) != 1 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 1 {
		t.Fatal("explicit false did not import as an ordinary file")
	}
	if readVersion(t, e, e.Staff(), got.FileID, got.VersionID) != portableBody {
		t.Fatal("explicit false changed the original bytes")
	}
}

func TestPortableOriginalDestinationRejectsMedia(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	beforeBytes := diskObjects(t, filepath.Join(e.Root(), "local"))
	payload := []byte("synthetic-destination-media")
	sum := sha256.Sum256(payload)
	base := files.PortableOriginal{
		Name: "Note.txt", MatterID: e.OpenMatter(), Size: int64(len(payload)), SHA256: hex.EncodeToString(sum[:]),
		InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-dest",
		SourceFileID: "file-1", SourceVersionID: "ver-1", ArchiveSHA256: hex.EncodeToString(sum[:]),
	}
	for _, media := range []string{"text", "attachment; filename=x"} {
		in := base
		in.MediaType = media
		if _, err := e.Service().ImportPortableOriginal(ctx, e.Staff(), in, bytes.NewReader(payload)); err == nil {
			t.Fatalf("stored %q", media)
		}
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 || countRows(t, e, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != 0 {
		t.Fatal("rejected media type wrote a destination")
	}
	if !slices.Equal(diskObjects(t, filepath.Join(e.Root(), "local")), beforeBytes) {
		t.Fatal("rejected media type left stored bytes")
	}
}

func assertOriginal(t *testing.T, e *files.TestEnv, got portabledocuments.Imported, actor domain.Principal, folder domain.ID, body string) {
	t.Helper()
	ctx := context.Background()
	var name, source, origin, createdBy, folderID, matterID string
	var contact sqlNull
	var attorney, shared int
	var library bool
	err := e.Pool().QueryRowContext(ctx, `SELECT name, source, origin, attorney_only, shared_with_client, library, contact_id, created_by, folder, matter_id FROM files WHERE id = $1`, string(got.FileID)).
		Scan(&name, &source, &origin, &attorney, &shared, &library, &contact, &createdBy, &folderID, &matterID)
	if err != nil {
		t.Fatal(err)
	}
	if name != "Letter.pdf" || source != "importer" || origin != "firm" || attorney != 0 || shared != 0 || library || contact.valid || createdBy != string(actor.UserID) || folderID != string(folder) || matterID != string(e.OpenMatter()) {
		t.Fatalf("file name=%s source=%s origin=%s flags=%d %d %t contact=%v by=%s folder=%s matter=%s", name, source, origin, attorney, shared, library, contact.valid, createdBy, folderID, matterID)
	}
	var number int
	var digest, savedBy, how, media string
	var size, savedAt int64
	if err := e.Pool().QueryRowContext(ctx, `SELECT number, sha256, size_bytes, saved_by, how, media_type, saved_at FROM file_versions WHERE id = $1`, string(got.VersionID)).Scan(&number, &digest, &size, &savedBy, &how, &media, &savedAt); err != nil {
		t.Fatal(err)
	}
	if got := time.UnixMicro(savedAt).UTC().Format(time.RFC3339Nano); got != portableSavedAt {
		t.Fatalf("saved date %s, want %s", got, portableSavedAt)
	}
	if number != 1 || digest != got.SHA256 || size != int64(len(body)) || savedBy != string(actor.UserID) || how != "upload" || media != "application/pdf" {
		t.Fatalf("version %d %s %d %s %s %s", number, digest, size, savedBy, how, media)
	}
	var sourceFile, sourceVersion, provSHA, provBy, provMatter, provFolder, provName string
	var provNumber, provSize int64
	if err := e.Pool().QueryRowContext(ctx, `SELECT source_file_id, source_version_id, source_version_number, sha256, size_bytes, created_by, matter_id, folder_id, display_name FROM portable_document_provenance WHERE file_id = $1`, string(got.FileID)).
		Scan(&sourceFile, &sourceVersion, &provNumber, &provSHA, &provSize, &provBy, &provMatter, &provFolder, &provName); err != nil {
		t.Fatal(err)
	}
	if sourceFile != "file-1" || sourceVersion != "ver-1" || provNumber != 1 || provSHA != got.SHA256 || provSize != int64(len(body)) || provBy != string(actor.UserID) || provMatter != string(e.OpenMatter()) || provFolder != string(folder) || provName != "Letter.pdf" {
		t.Fatalf("provenance %s %s %d %s %d %s", sourceFile, sourceVersion, provNumber, provSHA, provSize, provName)
	}
	var auditActor, auditSource string
	if err := e.Pool().QueryRowContext(ctx, `SELECT actor_id, source FROM audit_log WHERE entity = 'file' AND entity_id = $1 AND field = 'version'`, string(got.FileID)).Scan(&auditActor, &auditSource); err != nil {
		t.Fatal(err)
	}
	if auditActor != string(actor.UserID) || auditSource != string(actor.Source) {
		t.Fatalf("audit %s %s", auditActor, auditSource)
	}
	if readVersion(t, e, actor, got.FileID, got.VersionID) != body {
		t.Fatal("stored bytes differ")
	}
}

type sqlNull struct {
	valid bool
}

func (n *sqlNull) Scan(value any) error {
	n.valid = value != nil
	return nil
}

func readVersion(t *testing.T, e *files.TestEnv, p domain.Principal, fileID, versionID domain.ID) string {
	t.Helper()
	d, err := e.Service().OpenVersion(context.Background(), p, fileID, versionID, false)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	body, err := io.ReadAll(d.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func countRows(t *testing.T, e *files.TestEnv, query string, args ...any) int {
	t.Helper()
	var n int
	if err := e.Pool().QueryRowContext(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func diskObjects(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

func importRequest(body []byte, matter, folder string, id portabledocuments.Identity, name string) portabledocuments.ImportRequest {
	mappings := portabledocuments.Mappings{Matters: []portabledocuments.Mapping{{SourceID: "matter-1", DestinationID: matter}}}
	review := portabledocuments.Review{Confirmed: true, DisplayName: name, MatterID: matter, FolderID: folder}
	if folder != "" {
		mappings.Folders = []portabledocuments.Mapping{{SourceID: "folder-1", DestinationID: folder}}
	}
	return portabledocuments.ImportRequest{Archive: bytes.NewReader(body), Size: int64(len(body)), Mappings: mappings, Identity: id, Review: review}
}

func singleArchive(t *testing.T, fileID, versionID, matterID, folderID, media, body string) []byte {
	t.Helper()
	return singleArchiveAt(t, fileID, versionID, matterID, folderID, media, body, portableSavedAt)
}

func singleArchiveAt(t *testing.T, fileID, versionID, matterID, folderID, media, body, savedAt string) []byte {
	t.Helper()
	folder := "null"
	streams := map[string]string{
		"matters": `{"id":"` + matterID + `"}`,
		"files":   `{"id":"` + fileID + `","current_version":{"entity":"file_versions","id":"` + versionID + `"},"matter":{"entity":"matters","id":"` + matterID + `"},"contact":null,"folder":null}`,
		"file_versions": fmt.Sprintf(`{"id":%q,"file":{"entity":"files","id":%q},"number":1,"media_type":%q,"size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":false}`,
			versionID, fileID, media, len(body), shaHex([]byte(body)), savedAt),
	}
	if folderID != "" {
		folder = `{"entity":"folders","id":"` + folderID + `"}`
		streams["folders"] = `{"id":"` + folderID + `"}`
		streams["files"] = `{"id":"` + fileID + `","current_version":{"entity":"file_versions","id":"` + versionID + `"},"matter":{"entity":"matters","id":"` + matterID + `"},"contact":null,"folder":` + folder + `}`
	}
	blobs := map[string]string{"documents/" + fileID + "/" + versionID + "/original": body}
	return zipArchive(t, streams, blobs)
}

func zipArchive(t *testing.T, streams, blobs map[string]string) []byte {
	t.Helper()
	members := map[string]string{
		"manifest.json": portableManifest(streams),
		"README.txt":    "Synthetic archive",
	}
	for name, body := range streams {
		members["data/"+name+".jsonl"] = body
		members["schemas/"+name+".schema.json"] = `{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}`
	}
	for name, body := range blobs {
		members[name] = body
	}
	var buffer bytes.Buffer
	var checksums strings.Builder
	archive := zip.NewWriter(&buffer)
	for name, body := range members {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetMode(0o600)
		writer, err := archive.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, body); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&checksums, "%s  %s\n", shaHex([]byte(body)), name)
	}
	header := &zip.FileHeader{Name: "checksums.sha256", Method: zip.Deflate}
	header.SetMode(0o600)
	writer, err := archive.CreateHeader(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(writer, checksums.String()); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func repackPortableArchive(t *testing.T, body []byte) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, member := range reader.File {
		if err := archive.Copy(member); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.SetComment("Repacked for a new upload"); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func jsonlCount(body string) int {
	n := 0
	for _, line := range strings.Split(body, "\n") {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func portableManifest(streams map[string]string) string {
	names := make([]string, 0, len(streams))
	for name := range streams {
		names = append(names, name)
	}
	slices.Sort(names)
	entities := make([]string, 0, len(names))
	for _, name := range names {
		entities = append(entities, fmt.Sprintf(`{"name":%q,"count":%d,"schema":"schemas/%s.schema.json"}`, name, jsonlCount(streams[name]), name))
	}
	return fmt.Sprintf(`{"format":"togavsu-portable-data","format_version":1,"export_id":"synthetic","application_version":"dev","created_at":%q,"completeness":"complete","entities":[%s]}`, portableSavedAt, strings.Join(entities, ","))
}

func shaHex(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

func isCode(err error, code string) bool {
	var api *domain.APIError
	return errors.As(err, &api) && api.Code == code
}
