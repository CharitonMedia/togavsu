package files_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/files"
)

// Each upload of an unchanged MyCase bundle is a new archive with its own
// digest. With AnyUpload, as the migration's matter-file step sets it, a
// second verified upload replays the stored file when the source identity,
// the original, the name, and the destination match; the stored archive
// digest stays the first upload's. Without AnyUpload the single-document
// contract still refuses another archive, and with it a different original
// or name is still a conflict. The dataset ID has inner spaces, as an
// administrator may confirm one. Synthetic bytes only.
func TestPortableOriginalReplaysAcrossVerifiedUploads(t *testing.T) {
	e := files.OpenTestEnv(t)
	ctx := context.Background()
	firstArchive, secondArchive := shaHex([]byte("synthetic archive one")), shaHex([]byte("synthetic archive two"))
	first := files.PortableOriginal{
		Name: "Letter.pdf", MatterID: e.OpenMatter(), MediaType: "application/pdf",
		Size: int64(len(portableBody)), SHA256: shaHex([]byte(portableBody)),
		InstallationID: "install-1", SourceSystem: "mycase", DatasetID: "Firm Export",
		SourceFileID: "doc-synthetic", SourceVersionID: "ver-synthetic", ArchiveSHA256: firstArchive, AnyUpload: true,
	}
	stored, err := e.Service().ImportPortableOriginal(ctx, e.Staff(), first, strings.NewReader(portableBody))
	if err != nil || stored.Repeated {
		t.Fatalf("first upload %+v %v", stored, err)
	}
	notified := e.Notified()

	second := first
	second.ArchiveSHA256 = secondArchive
	again, err := e.Service().ImportPortableOriginal(ctx, e.Staff(), second, strings.NewReader(portableBody))
	if err != nil || !again.Repeated || again.File.ID != stored.File.ID {
		t.Fatalf("second upload %+v %v", again, err)
	}
	var archive string
	if err := e.Pool().QueryRowContext(ctx, `SELECT archive_sha256 FROM portable_document_provenance WHERE source_file_id = 'doc-synthetic'`).Scan(&archive); err != nil {
		t.Fatal(err)
	}
	if archive != firstArchive || e.Notified() != notified {
		t.Fatalf("replay rewrote provenance %s or notified again", archive)
	}

	strict := second
	strict.AnyUpload = false
	renamed := second
	renamed.Name = "Other.pdf"
	changed := second
	changed.SHA256, changed.Size = shaHex([]byte(portableChanged)), int64(len(portableChanged))
	for name, in := range map[string]files.PortableOriginal{"single-document contract": strict, "other name": renamed, "other original": changed} {
		if _, err := e.Service().ImportPortableOriginal(ctx, e.Staff(), in, strings.NewReader(portableChanged)); !errors.Is(err, files.ErrPortableConflict) {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if countRows(t, e, `SELECT count(*) FROM portable_document_provenance`) != 1 || countRows(t, e, `SELECT count(*) FROM files WHERE id = $1`, string(stored.File.ID)) != 1 {
		t.Fatal("a refused replay wrote a file or provenance")
	}
}
