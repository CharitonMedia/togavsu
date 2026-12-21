package files_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
)

func TestPortableHistoryOrderedOriginalsAndReplay(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	users := countRows(t, e, `SELECT count(*) FROM users`)
	notified := e.Notified()
	folder, err := e.Service().CreateFolder(ctx, e.Staff(), e.OpenMatter(), "History", 0)
	if err != nil {
		t.Fatal(err)
	}
	parts := []historyPart{
		{id: "ver-1", media: "application/pdf", body: "synthetic-history-v1"},
		{id: "ver-2", media: "text/plain; charset=utf-8", body: "synthetic-history-v2"},
		{id: "ver-3", media: "application/pdf", body: "synthetic-history-v3"},
	}
	body := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-3", parts, `,"attorney_only":false,"shared_with_client":false,"library":false`)
	id := portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-history"}
	req := importRequest(body, string(e.OpenMatter()), string(folder.ID), id, "History.pdf")
	got, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req)
	if err != nil {
		t.Fatal(err)
	}
	if got.Repeated || got.SourceFileID != "file-1" || got.SourceVersionID != "ver-3" || len(got.Versions) != 3 {
		t.Fatalf("imported %+v", got)
	}
	if got.VersionID != got.Versions[2].VersionID || got.SHA256 != shaHex([]byte(parts[2].body)) || got.SizeBytes != int64(len(parts[2].body)) {
		t.Fatalf("current %+v", got)
	}
	events := e.VersionNotifications()
	if len(events) != notified+1 || events[notified].FileID != got.FileID || events[notified].VersionID != got.VersionID || events[notified].Source != "importer" {
		t.Fatalf("expected one arrival for the current imported version: %+v", events)
	}
	if countRows(t, e, `SELECT count(*) FROM users`) != users {
		t.Fatal("history import synthesized a user")
	}
	if countRows(t, e, `SELECT count(*) FROM file_links`) != 0 || countRows(t, e, `SELECT count(*) FROM file_renditions`) != 0 || countRows(t, e, `SELECT count(*) FROM file_uploads`) != 0 {
		t.Fatal("history import wrote a link, rendition, or upload")
	}
	assertHistory(t, e, got, e.Staff(), folder.ID, parts, body)
	tender := e.Admin()
	tender.Source = domain.SourceSystem
	filed, err := e.Service().ApplyTender(ctx, tender, got.FileID, files.TenderUpdate{Name: "Tender History.pdf"})
	if err != nil || filed.File.Name != "Tender History.pdf" || filed.File.FolderID == nil || *filed.File.FolderID != folder.ID {
		t.Fatalf("Doc Tender filing: %+v %v", filed, err)
	}
	restoredReq := importRequest(repackPortableArchive(t, body), string(e.OpenMatter()), string(folder.ID), id, "History.pdf")
	restoredReq.Identity.InstallationID = "restored-installation"
	again, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), restoredReq)
	if err != nil {
		t.Fatal(err)
	}
	if e.Notified() != notified+1 {
		t.Fatal("replay emitted a duplicate arrival")
	}
	if !again.Repeated || again.FileID != got.FileID || again.VersionID != got.VersionID || len(again.Versions) != 3 {
		t.Fatalf("replay %+v", again)
	}
	for i := range got.Versions {
		if again.Versions[i].VersionID != got.Versions[i].VersionID || again.Versions[i].SHA256 != got.Versions[i].SHA256 {
			t.Fatalf("replay versions %+v", again.Versions)
		}
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != 1 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 1 || countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`) != 3 || countRows(t, e, `SELECT count(*) FROM file_versions WHERE file_id = $1`, string(got.FileID)) != 3 {
		t.Fatal("replay wrote another file or version")
	}
	otherMatter, originalMatter := e.SecondMatter(), e.OpenMatter()
	if _, err := e.Service().UpdateMetadata(ctx, e.Admin(), got.FileID, files.Metadata{MatterID: &otherMatter}); err != nil {
		t.Fatal(err)
	}
	returned, err := e.Service().UpdateMetadata(ctx, e.Admin(), got.FileID, files.Metadata{MatterID: &originalMatter})
	if err != nil || returned.FolderID != nil || slices.Contains(returned.LockedFields, "folder") {
		t.Fatalf("return to original matter should clear the folder without locking it: %+v %v", returned, err)
	}
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req); !errors.Is(err, files.ErrPortableConflict) {
		t.Fatalf("replay after a person's filing change: %v", err)
	}
}

func TestPortableHistoryConcurrentImport(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	parts := []historyPart{
		{id: "ver-1", media: "application/pdf", body: "synthetic-concurrent-v1"},
		{id: "ver-2", media: "application/pdf", body: "synthetic-concurrent-v2"},
	}
	body := historyArchive(t, "file-1", "matter-1", "", "ver-2", parts, "")
	id := portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-concurrent"}
	var wg sync.WaitGroup
	results := make([]portabledocuments.Imported, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(body, string(e.OpenMatter()), "", id, "Concurrent.pdf"))
		}(i)
	}
	wg.Wait()
	for i := range errs {
		if errs[i] != nil || results[i].FileID == "" || results[i].SourceVersionID != "ver-2" || len(results[i].Versions) != 2 {
			t.Fatalf("import %d %+v %v", i, results[i], errs[i])
		}
	}
	if results[0].FileID != results[1].FileID || results[0].VersionID != results[1].VersionID || results[0].Versions[0].VersionID != results[1].Versions[0].VersionID {
		t.Fatalf("concurrent imports diverged %+v %+v", results[0], results[1])
	}
	if results[0].Repeated && results[1].Repeated {
		t.Fatal("both imports reported a replay")
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != 1 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 1 || countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`) != 2 || countRows(t, e, `SELECT count(*) FROM file_versions`) != 2 {
		t.Fatal("concurrent import wrote more than one history")
	}
	if readVersion(t, e, e.Staff(), results[0].FileID, results[0].Versions[0].VersionID) != parts[0].body || readVersion(t, e, e.Staff(), results[0].FileID, results[0].VersionID) != parts[1].body {
		t.Fatal("concurrent import changed the originals")
	}
}

func TestPortableHistoryChangedInput(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	folder, err := e.Service().CreateFolder(ctx, e.Staff(), e.OpenMatter(), "History", 0)
	if err != nil {
		t.Fatal(err)
	}
	other, err := e.Service().CreateFolder(ctx, e.Staff(), e.OpenMatter(), "Elsewhere", 0)
	if err != nil {
		t.Fatal(err)
	}
	parts := []historyPart{
		{id: "ver-1", media: "application/pdf", body: "synthetic-change-v1"},
		{id: "ver-2", media: "text/plain", body: "synthetic-change-v2"},
	}
	body := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-2", parts, "")
	id := portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-change"}
	req := importRequest(body, string(e.OpenMatter()), string(folder.ID), id, "History.pdf")
	got, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req)
	if err != nil {
		t.Fatal(err)
	}
	renamed := req
	renamed.Review.DisplayName = "Other.pdf"
	moved := importRequest(body, string(e.OpenMatter()), string(other.ID), id, "History.pdf")
	changed := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-2", []historyPart{
		parts[0],
		{id: "ver-2", media: "text/plain", body: "synthetic-change-v2-edited"},
	}, "")
	replaced := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-2b", []historyPart{
		parts[0],
		{id: "ver-2b", media: "text/plain", body: parts[1].body},
	}, "")
	stampChanged := slices.Clone(parts)
	stampChanged[0].savedAt = historySavedAt(t, 0).Add(time.Hour)
	changedHistory := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-2", stampChanged, "")
	single := singleArchive(t, "file-1", "ver-2", "matter-1", "folder-1", parts[1].media, parts[1].body)
	cases := []portabledocuments.ImportRequest{
		renamed,
		moved,
		importRequest(changed, string(e.OpenMatter()), string(folder.ID), id, "History.pdf"),
		importRequest(replaced, string(e.OpenMatter()), string(folder.ID), id, "History.pdf"),
		importRequest(changedHistory, string(e.OpenMatter()), string(folder.ID), id, "History.pdf"),
		importRequest(single, string(e.OpenMatter()), string(folder.ID), id, "History.pdf"),
	}
	for i, next := range cases {
		if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), next); !errors.Is(err, files.ErrPortableConflict) {
			t.Fatalf("case %d: %v", i, err)
		}
	}
	if readVersion(t, e, e.Staff(), got.FileID, got.Versions[0].VersionID) != parts[0].body || readVersion(t, e, e.Staff(), got.FileID, got.VersionID) != parts[1].body {
		t.Fatal("changed input replaced an original")
	}
	var name, folderID string
	if err := e.Pool().QueryRowContext(ctx, `SELECT name, folder FROM files WHERE id = $1`, string(got.FileID)).Scan(&name, &folderID); err != nil || name != "History.pdf" || folderID != string(folder.ID) {
		t.Fatalf("destination changed %q %q %v", name, folderID, err)
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != 1 || countRows(t, e, `SELECT count(*) FROM file_versions`) != 2 || countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`) != 2 {
		t.Fatal("changed input wrote a file")
	}
}

func TestPortableHistoryAccess(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	folder, err := e.Service().CreateFolder(ctx, e.Staff(), e.OpenMatter(), "History", 0)
	if err != nil {
		t.Fatal(err)
	}
	missingMatter, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	parts := []historyPart{
		{id: "ver-1", media: "application/pdf", body: "synthetic-access-v1"},
		{id: "ver-2", media: "application/pdf", body: "synthetic-access-v2"},
	}
	body := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-2", parts, "")
	id := portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-access"}
	before := diskObjects(t, filepath.Join(e.Root(), "local"))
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
			_, err := portabledocuments.Import(ctx, e.Service(), tc.caller, importRequest(body, string(tc.matter), string(tc.folder), id, "History.pdf"))
			if !isCode(err, tc.code) {
				t.Fatalf("err %v", err)
			}
		})
	}
	restricted := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-2", parts, `,"attorney_only":true`)
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(restricted, string(e.OpenMatter()), string(folder.ID), id, "History.pdf")); err == nil {
		t.Fatal("restricted history was stored")
	}
	missing := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-2", []historyPart{parts[0], {id: parts[1].id, media: parts[1].media, body: parts[1].body, omit: true}}, "")
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(missing, string(e.OpenMatter()), string(folder.ID), id, "History.pdf")); err == nil {
		t.Fatal("missing original was stored")
	}
	gap := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-3", []historyPart{
		{id: "ver-1", number: 1, media: "application/pdf", body: parts[0].body},
		{id: "ver-3", number: 3, media: "application/pdf", body: parts[1].body},
	}, "")
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(gap, string(e.OpenMatter()), string(folder.ID), id, "History.pdf")); !errors.Is(err, portabledocuments.ErrRejected) {
		t.Fatalf("gap: %v", err)
	}
	notLast := historyArchive(t, "file-1", "matter-1", "folder-1", "ver-1", []historyPart{
		{id: "ver-1", number: 1, media: "application/pdf", body: parts[0].body},
		{id: "ver-2", number: 2, media: "application/pdf", body: parts[1].body},
	}, "")
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), importRequest(notLast, string(e.OpenMatter()), string(folder.ID), id, "History.pdf")); !errors.Is(err, portabledocuments.ErrRejected) {
		t.Fatalf("current not last: %v", err)
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != beforeFiles || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`) != 0 {
		t.Fatal("rejected history wrote a file")
	}
	if !slices.Equal(diskObjects(t, filepath.Join(e.Root(), "local")), before) {
		t.Fatal("rejected history left stored bytes")
	}
}

func TestPortableHistoryDigestAndPartialFailure(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	disableLocalBackendEncryption(t, e)
	before := diskObjects(t, filepath.Join(e.Root(), "local"))
	first := []byte("synthetic-boundary-v1")
	second := []byte("synthetic-boundary-v2")
	sum := sha256.Sum256([]byte("synthetic-history-archive"))
	base := files.PortableHistory{
		Name: "History.pdf", MatterID: e.OpenMatter(), ArchiveSHA256: hex.EncodeToString(sum[:]),
		InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-boundary", SourceFileID: "file-1",
		Versions: []files.PortableHistoryVersion{
			{MediaType: "application/pdf", Size: int64(len(first)), SHA256: shaHex(first), SourceVersionID: "ver-1", SourceVersionNumber: 1},
			{MediaType: "text/plain", Size: int64(len(second)), SHA256: shaHex(second), SourceVersionID: "ver-2", SourceVersionNumber: 2},
		},
	}
	t.Run("digest", func(t *testing.T) {
		_, err := e.Service().ImportPortableHistory(ctx, e.Staff(), base, func(id string) (io.ReadCloser, error) {
			if id == "ver-2" {
				return io.NopCloser(bytes.NewReader([]byte("not-the-declared-original"))), nil
			}
			return io.NopCloser(bytes.NewReader(first)), nil
		})
		if !isCode(err, "conflict") {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("later original", func(t *testing.T) {
		stopped := errors.New("stopped after earlier original")
		_, err := e.Service().ImportPortableHistory(ctx, e.Staff(), base, func(id string) (io.ReadCloser, error) {
			if id == "ver-2" {
				return errReadCloser{err: stopped}, nil
			}
			return io.NopCloser(bytes.NewReader(first)), nil
		})
		if !errors.Is(err, stopped) {
			t.Fatalf("err %v", err)
		}
	})
	if !slices.Equal(diskObjects(t, filepath.Join(e.Root(), "local")), before) || countRows(t, e, `SELECT count(*) FROM files`) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`) != 0 {
		t.Fatal("a failed later original left a file or object")
	}

	parts := []historyPart{
		{id: "ver-1", media: "application/pdf", body: string(first)},
		{id: "ver-2", media: "text/plain", body: string(second)},
	}
	archive := historyArchive(t, "file-1", "matter-1", "", "ver-2", parts, "")
	req := importRequest(archive, string(e.OpenMatter()), "", portabledocuments.Identity{InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-fault"}, "History.pdf")
	interrupted := errors.New("interrupted history")
	files.SetPortableImportFault(func() error {
		assertStagedOriginalsSealed(t, e, before, string(first), string(second))
		list, _, err := e.Service().List(context.Background(), e.Staff(), files.ListQuery{MatterID: e.OpenMatter()})
		if err != nil || len(list) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`) != 0 {
			t.Errorf("uncommitted history was visible: %d %v", len(list), err)
		}
		return interrupted
	})
	t.Cleanup(func() { files.SetPortableImportFault(nil) })
	if _, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req); !errors.Is(err, interrupted) {
		t.Fatalf("interrupt: %v", err)
	}
	if !slices.Equal(diskObjects(t, filepath.Join(e.Root(), "local")), before) || countRows(t, e, `SELECT count(*) FROM files`) != 0 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 {
		t.Fatal("interrupted history left a file or object")
	}
	if e.Notified() != 0 {
		t.Fatal("rolled-back import emitted an arrival")
	}
	files.SetPortableImportFault(nil)
	got, err := portabledocuments.Import(ctx, e.Service(), e.Staff(), req)
	if err != nil || got.Repeated || len(got.Versions) != 2 {
		t.Fatalf("retry %+v %v", got, err)
	}
	if readVersion(t, e, e.Staff(), got.FileID, got.Versions[0].VersionID) != string(first) || readVersion(t, e, e.Staff(), got.FileID, got.VersionID) != string(second) {
		t.Fatal("retry did not keep both originals")
	}
}

func TestPortableHistoryCancelRemovesStagedOriginal(t *testing.T) {
	e := files.OpenTestEnv(t)
	before := diskObjects(t, filepath.Join(e.Root(), "local"))
	filesBefore := countRows(t, e, `SELECT count(*) FROM files`)
	provenanceBefore := countRows(t, e, `SELECT count(*) FROM portable_document_provenance`)
	versionsBefore := countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`)
	auditsBefore := countRows(t, e, `SELECT count(*) FROM audit_log WHERE entity = 'file'`)
	first := []byte("synthetic-cancel-v1")
	second := []byte("synthetic-cancel-v2")
	sum := sha256.Sum256([]byte("synthetic-cancel-archive"))
	base := files.PortableHistory{
		Name: "History.pdf", MatterID: e.OpenMatter(), ArchiveSHA256: hex.EncodeToString(sum[:]),
		InstallationID: "install-1", SourceSystem: "synthetic", DatasetID: "dataset-cancel", SourceFileID: "file-1",
		Versions: []files.PortableHistoryVersion{
			{MediaType: "application/pdf", Size: int64(len(first)), SHA256: shaHex(first), SourceVersionID: "ver-1", SourceVersionNumber: 1},
			{MediaType: "text/plain", Size: int64(len(second)), SHA256: shaHex(second), SourceVersionID: "ver-2", SourceVersionNumber: 2},
		},
	}
	openFirst := func(id string) (io.ReadCloser, error) {
		if id != "ver-1" {
			t.Fatalf("opened %s before version 1 was stored", id)
		}
		return io.NopCloser(bytes.NewReader(first)), nil
	}
	t.Run("next original", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := e.Service().ImportPortableHistory(ctx, e.Staff(), base, func(id string) (io.ReadCloser, error) {
			if id == "ver-1" {
				return openFirst(id)
			}
			cancel()
			return nil, ctx.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	})
	t.Run("reader close", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		_, err := e.Service().ImportPortableHistory(ctx, e.Staff(), base, func(id string) (io.ReadCloser, error) {
			if id == "ver-1" {
				return openFirst(id)
			}
			return cancelClose{Reader: bytes.NewReader(second), cancel: cancel}, nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v", err)
		}
	})
	if !slices.Equal(diskObjects(t, filepath.Join(e.Root(), "local")), before) {
		t.Fatal("canceled import left a staged object")
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != filesBefore || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != provenanceBefore || countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`) != versionsBefore {
		t.Fatal("canceled import left a file or provenance row")
	}
	if countRows(t, e, `SELECT count(*) FROM audit_log WHERE entity = 'file'`) != auditsBefore {
		t.Fatal("canceled import left a file audit")
	}
	got, err := e.Service().ImportPortableHistory(context.Background(), e.Staff(), base, func(id string) (io.ReadCloser, error) {
		body := first
		if id == "ver-2" {
			body = second
		}
		return io.NopCloser(bytes.NewReader(body)), nil
	})
	if err != nil || got.Repeated || len(got.Versions) != 2 {
		t.Fatalf("retry %+v %v", got, err)
	}
	if readVersion(t, e, e.Staff(), got.File.ID, got.Versions[0].VersionID) != string(first) || readVersion(t, e, e.Staff(), got.File.ID, got.Versions[1].VersionID) != string(second) {
		t.Fatal("retry did not keep both originals")
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != filesBefore+1 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != provenanceBefore+1 || countRows(t, e, `SELECT count(*) FROM portable_document_version_provenance`) != versionsBefore+2 {
		t.Fatal("retry did not publish one history")
	}
}

type cancelClose struct {
	io.Reader
	cancel context.CancelFunc
}

func (c cancelClose) Close() error {
	c.cancel()
	return context.Canceled
}

func assertHistory(t *testing.T, e *files.TestEnv, got portabledocuments.Imported, actor domain.Principal, folder domain.ID, parts []historyPart, archive []byte) {
	t.Helper()
	ctx := context.Background()
	var name, source, origin, createdBy, folderID, matterID string
	var attorney, shared int
	var library bool
	err := e.Pool().QueryRowContext(ctx, `SELECT name, source, origin, attorney_only, shared_with_client, library, created_by, folder, matter_id FROM files WHERE id = $1`, string(got.FileID)).
		Scan(&name, &source, &origin, &attorney, &shared, &library, &createdBy, &folderID, &matterID)
	if err != nil {
		t.Fatal(err)
	}
	if name != "History.pdf" || source != "importer" || origin != "firm" || attorney != 0 || shared != 0 || library || createdBy != string(actor.UserID) || folderID != string(folder) || matterID != string(e.OpenMatter()) {
		t.Fatalf("file %s %s %s flags %d %d %t by %s folder %s", name, source, origin, attorney, shared, library, createdBy, folderID)
	}
	last := parts[len(parts)-1]
	archiveSum := sha256.Sum256(archive)
	var sourceVersion string
	var sourceNumber, provSize int64
	var provSHA, provMedia, provArchive, provVersion string
	if err := e.Pool().QueryRowContext(ctx, `SELECT source_version_id, source_version_number, version_id, sha256, size_bytes, media_type, archive_sha256 FROM portable_document_provenance WHERE file_id = $1`, string(got.FileID)).
		Scan(&sourceVersion, &sourceNumber, &provVersion, &provSHA, &provSize, &provMedia, &provArchive); err != nil {
		t.Fatal(err)
	}
	if sourceVersion != last.id || sourceNumber != int64(len(parts)) || provVersion != string(got.VersionID) || provSHA != shaHex([]byte(last.body)) || provSize != int64(len(last.body)) || provMedia != last.media || provArchive != hex.EncodeToString(archiveSum[:]) {
		t.Fatalf("header %s %d %s %s %d %s", sourceVersion, sourceNumber, provVersion, provSHA, provSize, provMedia)
	}
	rows, err := e.Pool().QueryContext(ctx, `SELECT source_version_id, source_version_number, version_id, sha256, size_bytes, media_type FROM portable_document_version_provenance WHERE file_id = $1 ORDER BY source_version_number`, string(got.FileID))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for i, part := range parts {
		var id, version, digest, media string
		var number, size int64
		if !rows.Next() {
			t.Fatalf("missing provenance row %d", i)
		}
		if err := rows.Scan(&id, &number, &version, &digest, &size, &media); err != nil {
			t.Fatal(err)
		}
		if id != part.id || number != int64(i+1) || version != string(got.Versions[i].VersionID) || digest != shaHex([]byte(part.body)) || size != int64(len(part.body)) || media != part.media {
			t.Fatalf("row %d %s %d %s %s %d %s", i, id, number, version, digest, size, media)
		}
		var storedNumber int
		var storedDigest, storedMedia, savedBy, how string
		var storedSize, savedAt int64
		if err := e.Pool().QueryRowContext(ctx, `SELECT number, sha256, size_bytes, media_type, saved_by, how, saved_at FROM file_versions WHERE id = $1`, version).Scan(&storedNumber, &storedDigest, &storedSize, &storedMedia, &savedBy, &how, &savedAt); err != nil {
			t.Fatal(err)
		}
		if want := historySavedAt(t, i); savedAt != want.UnixMicro() {
			t.Fatalf("version %d saved date %s, want %s", i+1, time.UnixMicro(savedAt), want)
		}
		if storedNumber != i+1 || storedDigest != digest || storedSize != size || storedMedia != media || savedBy != string(actor.UserID) || how != "upload" {
			t.Fatalf("version %d %s %d %s %s %s", storedNumber, storedDigest, storedSize, storedMedia, savedBy, how)
		}
		if readVersion(t, e, actor, got.FileID, domain.ID(version)) != part.body {
			t.Fatalf("version %d bytes differ", i+1)
		}
	}
	if rows.Next() {
		t.Fatal("extra provenance row")
	}
	var current string
	if err := e.Pool().QueryRowContext(ctx, `SELECT current_version_id FROM files WHERE id = $1`, string(got.FileID)).Scan(&current); err != nil || current != string(got.VersionID) {
		t.Fatalf("current %s %v", current, err)
	}
	if countRows(t, e, `SELECT count(*) FROM audit_log WHERE entity = 'file' AND entity_id = $1 AND field = 'name' AND actor_id = $2 AND source = $3`, string(got.FileID), string(actor.UserID), string(actor.Source)) != 1 {
		t.Fatal("name audit missing")
	}
	if countRows(t, e, `SELECT count(*) FROM audit_log WHERE entity = 'file' AND entity_id = $1 AND field = 'version' AND actor_id = $2 AND source = $3`, string(got.FileID), string(actor.UserID), string(actor.Source)) != len(parts) {
		t.Fatal("version audits missing")
	}
	if countRows(t, e, `SELECT count(*) FROM events WHERE record_type = 'file' AND record_id = $1 AND action = 'file.version_created'`, string(got.FileID)) != len(parts) {
		t.Fatal("version events missing")
	}
}

type historyPart struct {
	id, media, body string
	savedAt         time.Time
	number          int
	omit            bool
}

func historySavedAt(t *testing.T, index int) time.Time {
	t.Helper()
	first, err := time.Parse(time.RFC3339Nano, portableSavedAt)
	if err != nil {
		t.Fatal(err)
	}
	return first.AddDate(0, 0, index)
}

func historyArchive(t *testing.T, fileID, matterID, folderID, current string, parts []historyPart, extra string) []byte {
	t.Helper()
	versions := make([]string, len(parts))
	blobs := map[string]string{}
	for i, part := range parts {
		number := part.number
		if number == 0 {
			number = i + 1
		}
		savedAt := part.savedAt
		if savedAt.IsZero() {
			savedAt = historySavedAt(t, i)
		}
		versions[i] = fmt.Sprintf(`{"id":%q,"file":{"entity":"files","id":%q},"number":%d,"media_type":%q,"size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":false}`,
			part.id, fileID, number, part.media, len(part.body), shaHex([]byte(part.body)), savedAt.Format(time.RFC3339Nano))
		if !part.omit {
			blobs["documents/"+fileID+"/"+part.id+"/original"] = part.body
		}
	}
	folder := "null"
	streams := map[string]string{
		"matters":       `{"id":"` + matterID + `"}`,
		"file_versions": strings.Join(versions, "\n"),
	}
	if folderID != "" {
		folder = `{"entity":"folders","id":"` + folderID + `"}`
		streams["folders"] = `{"id":"` + folderID + `"}`
	}
	streams["files"] = fmt.Sprintf(`{"id":%q,"current_version":{"entity":"file_versions","id":%q},"matter":{"entity":"matters","id":%q},"contact":null,"folder":%s%s}`, fileID, current, matterID, folder, extra)
	return zipArchive(t, streams, blobs)
}

type errReadCloser struct{ err error }

func (r errReadCloser) Read([]byte) (int, error) { return 0, r.err }

func (errReadCloser) Close() error { return nil }
