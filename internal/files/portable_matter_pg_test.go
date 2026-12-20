package files_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
)

type matterFile struct {
	id, matter, name, body string
}

func TestPortableMatterFilesFollowStoredMapping(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	src := files.PortableSource{InstallationID: "install-1", SourceSystem: "mycase", DatasetID: "dataset-1"}
	if err := e.Service().RecordPortableMatterMapping(ctx, e.Staff(), src, "matter-1", e.OpenMatter()); err != nil {
		t.Fatal(err)
	}
	if err := e.Service().RecordPortableMatterMapping(ctx, e.Staff(), src, "matter-2", e.SecondMatter()); err != nil {
		t.Fatal(err)
	}
	retained := src
	retained.InstallationID = "retained-synthetic-install"
	if err := e.Service().RecordPortableMatterMapping(ctx, e.Staff(), retained, "matter-1", e.OpenMatter()); err != nil {
		t.Fatalf("recording the same mapping again: %v", err)
	}
	if err := e.Service().RecordPortableMatterMapping(ctx, e.Staff(), retained, "matter-1", e.SecondMatter()); !errors.Is(err, files.ErrPortableConflict) {
		t.Fatalf("reassigned source matter: %v", err)
	}
	if err := e.Service().RecordPortableMatterMapping(ctx, e.Staff(), src, "matter-3", e.OpenMatter()); !errors.Is(err, files.ErrPortableConflict) {
		t.Fatalf("second source matter for one matter: %v", err)
	}
	stored, err := e.Service().PortableMatterMappings(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].SourceMatterID != "matter-1" || stored[0].MatterID != e.OpenMatter() || stored[1].SourceMatterID != "matter-2" || stored[1].MatterID != e.SecondMatter() {
		t.Fatalf("stored mappings %+v", stored)
	}

	archive := matterFilesArchive(t, []matterFile{
		{id: "file-a", matter: "matter-1", name: "Letter.pdf", body: "synthetic-a"},
		{id: "file-b", matter: "matter-2", name: "Memo.pdf", body: "synthetic-b"},
		{id: "file-c", matter: "matter-9", name: "Orphan.pdf", body: "synthetic-c"},
		{id: "file-d", matter: "matter-1", body: "synthetic-d"},
	})
	req := matterFilesRequest(archive, src, stored)
	filesBefore := countRows(t, e, `SELECT count(*) FROM files`)
	notified := e.Notified()

	got, err := portabledocuments.PlaceMatterFiles(ctx, e.Service(), e.Staff(), req)
	if err != nil {
		t.Fatal(err)
	}
	placed := placedBySource(got)
	if len(placed) != 2 || placed["file-a"].MatterID != e.OpenMatter() || placed["file-b"].MatterID != e.SecondMatter() || placed["file-a"].Repeated || placed["file-b"].Repeated {
		t.Fatalf("placed %+v", got.Placed)
	}
	if !slices.Equal(got.NotPlaced, []portabledocuments.UnplacedFile{
		{SourceFileID: "file-c", SourceMatterID: "matter-9", Reason: portabledocuments.PlaceUnmappedMatter},
		{SourceFileID: "file-d", SourceMatterID: "matter-1", Reason: portabledocuments.PlaceName},
	}) {
		t.Fatalf("not placed %+v", got.NotPlaced)
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != filesBefore+2 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 2 {
		t.Fatal("placement wrote the wrong number of files")
	}
	if countRows(t, e, `SELECT count(*) FROM portable_document_provenance WHERE source_file_id IN ('file-c','file-d')`) != 0 {
		t.Fatal("an unplaced file was written")
	}
	if e.Notified() != notified+2 {
		t.Fatal("each placed file should arrive once through the normal save path")
	}
	if readVersion(t, e, e.Staff(), placed["file-a"].FileID, currentVersion(t, e, placed["file-a"].FileID)) != "synthetic-a" {
		t.Fatal("placed bytes differ from the archive")
	}
	var matter, name, folder string
	if err := e.Pool().QueryRowContext(ctx, `SELECT matter_id, display_name, folder_id FROM portable_document_provenance WHERE source_file_id = 'file-b'`).Scan(&matter, &name, &folder); err != nil {
		t.Fatal(err)
	}
	if matter != string(e.SecondMatter()) || name != "Memo.pdf" || folder != "" {
		t.Fatalf("file-b filed at %s %q %q", matter, name, folder)
	}

	again, err := portabledocuments.PlaceMatterFiles(ctx, e.Service(), e.Staff(), req)
	if err != nil {
		t.Fatal(err)
	}
	replayed := placedBySource(again)
	if len(replayed) != 2 || !replayed["file-a"].Repeated || !replayed["file-b"].Repeated ||
		replayed["file-a"].FileID != placed["file-a"].FileID || replayed["file-b"].FileID != placed["file-b"].FileID {
		t.Fatalf("retry %+v", again.Placed)
	}
	if !slices.Equal(again.NotPlaced, got.NotPlaced) {
		t.Fatalf("retry not placed %+v", again.NotPlaced)
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != filesBefore+2 || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 2 || e.Notified() != notified+2 {
		t.Fatal("retry wrote another file or arrival")
	}
}

func TestPortableMatterFilesUnmappedAndRefused(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	archive := matterFilesArchive(t, []matterFile{
		{id: "file-a", matter: "matter-1", name: "Letter.pdf", body: "synthetic-a"},
		{id: "file-b", matter: "matter-2", name: "Memo.pdf", body: "synthetic-b"},
	})
	unmapped := files.PortableSource{InstallationID: "install-1", SourceSystem: "mycase", DatasetID: "dataset-empty"}
	stored, err := e.Service().PortableMatterMappings(ctx, unmapped)
	if err != nil || len(stored) != 0 {
		t.Fatalf("mappings %+v %v", stored, err)
	}
	filesBefore := countRows(t, e, `SELECT count(*) FROM files`)
	got, err := portabledocuments.PlaceMatterFiles(ctx, e.Service(), e.Staff(), matterFilesRequest(archive, unmapped, stored))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Placed) != 0 || !slices.Equal(got.NotPlaced, []portabledocuments.UnplacedFile{
		{SourceFileID: "file-a", SourceMatterID: "matter-1", Reason: portabledocuments.PlaceUnmappedMatter},
		{SourceFileID: "file-b", SourceMatterID: "matter-2", Reason: portabledocuments.PlaceUnmappedMatter},
	}) {
		t.Fatalf("unmapped run %+v", got)
	}
	if countRows(t, e, `SELECT count(*) FROM files`) != filesBefore || countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 0 {
		t.Fatal("an unmapped file was written")
	}

	second := files.PortableSource{InstallationID: "install-1", SourceSystem: "mycase", DatasetID: "dataset-second"}
	if err := e.Service().RecordPortableMatterMapping(ctx, e.Staff(), second, "matter-1", e.OpenMatter()); err != nil {
		t.Fatal(err)
	}
	// Togavsu has no matter walls: any staff member may map to an existing matter.
	if err := e.Service().RecordPortableMatterMapping(ctx, e.SecondStaff(), second, "matter-2", e.SecondMatter()); err != nil {
		t.Fatalf("second staff on an existing matter: %v", err)
	}
	if err := e.Service().RecordPortableMatterMapping(ctx, e.Client(), second, "matter-x", e.SecondMatter()); !isCode(err, domain.CodeForbidden) {
		t.Fatalf("client recorded a mapping: %v", err)
	}
	missingMatter, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Service().RecordPortableMatterMapping(ctx, e.Staff(), second, "matter-x", missingMatter); !isCode(err, domain.CodeNotFound) {
		t.Fatalf("mapping to a missing matter: %v", err)
	}
	stored, err = e.Service().PortableMatterMappings(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 {
		t.Fatalf("stored mappings %+v", stored)
	}
	// A request naming a matter that does not exist places nothing there.
	missing := []files.PortableMatterMapping{stored[0], {SourceMatterID: "matter-2", MatterID: missingMatter}}
	got, err = portabledocuments.PlaceMatterFiles(ctx, e.Service(), e.SecondStaff(), matterFilesRequest(archive, second, missing))
	if err != nil {
		t.Fatal(err)
	}
	placed := placedBySource(got)
	if len(placed) != 1 || placed["file-a"].MatterID != e.OpenMatter() {
		t.Fatalf("second staff placed %+v", got.Placed)
	}
	if !slices.Equal(got.NotPlaced, []portabledocuments.UnplacedFile{{SourceFileID: "file-b", SourceMatterID: "matter-2", Reason: portabledocuments.PlaceForbidden}}) {
		t.Fatalf("second staff not placed %+v", got.NotPlaced)
	}
	if countRows(t, e, `SELECT count(*) FROM files WHERE matter_id = $1`, string(missingMatter)) != 0 {
		t.Fatal("a file was filed on a missing matter")
	}
	if _, err := portabledocuments.PlaceMatterFiles(ctx, e.Service(), e.Client(), matterFilesRequest(archive, second, stored)); err == nil {
		t.Fatal("a client placed migrated files")
	}
}

func matterFilesRequest(archive []byte, src files.PortableSource, stored []files.PortableMatterMapping) portabledocuments.MatterFilesRequest {
	mappings := make([]portabledocuments.Mapping, len(stored))
	for i, row := range stored {
		mappings[i] = portabledocuments.Mapping{SourceID: row.SourceMatterID, DestinationID: string(row.MatterID)}
	}
	return portabledocuments.MatterFilesRequest{
		Archive:  bytes.NewReader(archive),
		Size:     int64(len(archive)),
		Identity: portabledocuments.Identity{InstallationID: src.InstallationID, SourceSystem: src.SourceSystem, DatasetID: src.DatasetID},
		Matters:  mappings,
	}
}

func placedBySource(got portabledocuments.MatterFiles) map[string]portabledocuments.PlacedFile {
	out := make(map[string]portabledocuments.PlacedFile, len(got.Placed))
	for _, file := range got.Placed {
		out[file.SourceFileID] = file
	}
	return out
}

func currentVersion(t *testing.T, e *files.TestEnv, file domain.ID) domain.ID {
	t.Helper()
	var version string
	if err := e.Pool().QueryRowContext(context.Background(), `SELECT current_version_id FROM files WHERE id = $1`, string(file)).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return domain.ID(version)
}

// matterFilesArchive builds one synthetic archive with a single-version
// document per entry. An empty name leaves the name field out.
func matterFilesArchive(t *testing.T, entries []matterFile) []byte {
	t.Helper()
	var matters, fileLines, versionLines []string
	blobs := map[string]string{}
	for _, f := range entries {
		if !slices.Contains(matters, f.matter) {
			matters = append(matters, f.matter)
		}
		name := ""
		if f.name != "" {
			name = fmt.Sprintf(`"name":%q,`, f.name)
		}
		version := f.id + "-v1"
		fileLines = append(fileLines, fmt.Sprintf(`{"id":%q,%s"current_version":{"entity":"file_versions","id":%q},"matter":{"entity":"matters","id":%q},"contact":null,"folder":null}`,
			f.id, name, version, f.matter))
		versionLines = append(versionLines, fmt.Sprintf(`{"id":%q,"file":{"entity":"files","id":%q},"number":1,"media_type":"application/pdf","size_bytes":%d,"sha256":%q,"saved_at":%q,"quarantined":false}`,
			version, f.id, len(f.body), shaHex([]byte(f.body)), portableSavedAt))
		blobs["documents/"+f.id+"/"+version+"/original"] = f.body
	}
	slices.Sort(matters)
	matterLines := make([]string, len(matters))
	for i, id := range matters {
		matterLines[i] = fmt.Sprintf(`{"id":%q}`, id)
	}
	return zipArchive(t, map[string]string{
		"matters":       strings.Join(matterLines, "\n"),
		"files":         strings.Join(fileLines, "\n"),
		"file_versions": strings.Join(versionLines, "\n"),
	}, blobs)
}
