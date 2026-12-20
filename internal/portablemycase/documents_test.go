package portablemycase

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"slices"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

type bundleMember struct{ name, body string }

func bundleZip(t *testing.T, members []bundleMember) []byte {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, member := range members {
		writer, err := archive.Create(member.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(writer, member.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func previewBundle(t *testing.T, raw []byte) ([]byte, Report) {
	t.Helper()
	archive, report, err := PreviewDocumentsBundle(context.Background(), bytes.NewReader(raw), int64(len(raw)), 1<<20, previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	return archive, report
}

func bundleFileID(path string) string {
	sum := sha256.Sum256([]byte(path))
	return bundleFilePrefix + hex.EncodeToString(sum[:])
}

func bundleDestination(t *testing.T, n uint64) string {
	t.Helper()
	id, err := domain.ComposeV7(1_767_225_600_000, 1, n)
	if err != nil {
		t.Fatal(err)
	}
	return string(id)
}

// Synthetic case IDs and bytes only. Files are grouped by the MyCase ID folder,
// nested files keep their case, and a file outside any case is kept and
// reported, not dropped.
func TestDocumentsBundleGroupsByCaseID(t *testing.T) {
	raw := bundleZip(t, []bundleMember{
		{"1001/Letter.pdf", "synthetic letter\x00\xff"},
		{"1001/Pleadings/2026/Answer.pdf", "synthetic answer"},
		{"1002/Notes.txt", "synthetic notes"},
		{"Loose.pdf", "synthetic loose"},
		{"Smith v Jones/Memo.pdf", "synthetic memo"},
	})
	archive, report := previewBundle(t, raw)
	if archive == nil || report.UploadProblem() != "" {
		t.Fatalf("bundle refused: %q %+v", report.UploadProblem(), report.Gaps)
	}
	ctx := context.Background()
	sources, err := portabledocuments.SourceMatters(ctx, bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(sources, []string{"matters:1001", "matters:1002"}) && !slices.Equal(sources, []string{"matters:1002", "matters:1001"}) {
		t.Fatalf("source matters %v", sources)
	}
	matter := bundleDestination(t, 1)
	handoff, err := portabledocuments.Plan(ctx, bytes.NewReader(archive), int64(len(archive)), portabledocuments.Mappings{
		Matters: []portabledocuments.Mapping{{SourceID: "matters:1001", DestinationID: matter}},
	})
	if err != nil {
		t.Fatal(err)
	}
	plans := map[string]portabledocuments.DocumentPlan{}
	for _, document := range handoff.Documents {
		plans[document.SourceID] = document
	}
	for _, path := range []string{"1001/Letter.pdf", "1001/Pleadings/2026/Answer.pdf"} {
		document := plans[bundleFileID(path)]
		if document.Disposition != portabledocuments.DispositionInserted || document.Matter.DestinationID != matter || document.Folder != (portabledocuments.Anchor{}) {
			t.Fatalf("%s: %+v", path, document)
		}
	}
	if plans[bundleFileID("1002/Notes.txt")].Matter.SourceID != "matters:1002" {
		t.Fatalf("1002: %+v", plans[bundleFileID("1002/Notes.txt")])
	}
	for _, path := range []string{"Loose.pdf", "Smith v Jones/Memo.pdf"} {
		document, ok := plans[bundleFileID(path)]
		if !ok || document.Matter.Withheld != portabledocuments.WithheldSourceUnknown || document.Matter.SourceID != "" {
			t.Fatalf("%s should be kept with an unknown matter: %+v", path, document)
		}
	}
	prep, err := portabledocuments.Prepare(ctx, bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := prep.OpenOriginal(ctx, bundleVersionPref+bundleFileID("1001/Letter.pdf")[len(bundleFilePrefix):])
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(reader)
	if closeErr := reader.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	if string(body) != "synthetic letter\x00\xff" {
		t.Fatal("bundle bytes changed")
	}
	store := portableimport.NewStore()
	mustStagePreview(t, store, archive)
	again, _ := previewBundle(t, raw)
	if again == nil {
		t.Fatal("same bundle refused on retry")
	}
	retried, err := portabledocuments.SourceMatters(ctx, bytes.NewReader(again), int64(len(again)))
	if err != nil || len(retried) != len(sources) {
		t.Fatalf("retry %v %v", retried, err)
	}
}

// A title-only download uses the folder list, prepared once. Only listed
// folders have a case; the folder name is matched exactly.
func TestDocumentsBundleFolderList(t *testing.T) {
	raw := bundleZip(t, []bundleMember{
		{bundleFolderList, "MyCase ID,Folder\n1001,Smith v Jones\n1002,Doe Estate\n"},
		{"Smith v Jones/Letter.pdf", "synthetic letter"},
		{"Doe Estate/Inventory/List.pdf", "synthetic list"},
		{"Unlisted Matter/Other.pdf", "synthetic other"},
	})
	archive, report := previewBundle(t, raw)
	if archive == nil {
		t.Fatalf("bundle refused: %+v", report.Gaps)
	}
	handoff, err := portabledocuments.Plan(context.Background(), bytes.NewReader(archive), int64(len(archive)), portabledocuments.Mappings{})
	if err != nil {
		t.Fatal(err)
	}
	matters := map[string]string{}
	for _, document := range handoff.Documents {
		matters[document.SourceID] = document.Matter.SourceID
	}
	if len(matters) != 3 {
		t.Fatalf("the folder list became a document or a file was dropped: %v", matters)
	}
	if matters[bundleFileID("Smith v Jones/Letter.pdf")] != "matters:1001" || matters[bundleFileID("Doe Estate/Inventory/List.pdf")] != "matters:1002" || matters[bundleFileID("Unlisted Matter/Other.pdf")] != "" {
		t.Fatalf("matters %v", matters)
	}
}

func TestDocumentsBundleRefusesUnsafeLayouts(t *testing.T) {
	for name, members := range map[string][]bundleMember{
		"climbs":        {{"1001/../1002/Letter.pdf", "x"}},
		"backslash":     {{`1001\Letter.pdf`, "x"}},
		"absolute":      {{"/1001/Letter.pdf", "x"}},
		"repeated":      {{"1001/Letter.pdf", "x"}, {"1001/Letter.pdf", "y"}},
		"bad list":      {{bundleFolderList, "Case,Folder\n1001,Smith\n"}, {"Smith/Letter.pdf", "x"}},
		"list repeated": {{bundleFolderList, "MyCase ID,Folder\n1001,Smith\n1002,Smith\n"}, {"Smith/Letter.pdf", "x"}},
	} {
		t.Run(name, func(t *testing.T) {
			raw := bundleZip(t, members)
			archive, report, err := PreviewDocumentsBundle(context.Background(), bytes.NewReader(raw), int64(len(raw)), 1<<20, previewMeta())
			if err == nil && (archive != nil || report.UploadProblem() == "") {
				t.Fatalf("unsafe bundle accepted: %+v", report.Gaps)
			}
		})
	}
	raw := bundleZip(t, []bundleMember{{"1001/Big.pdf", "0123456789"}})
	if _, _, err := PreviewDocumentsBundle(context.Background(), bytes.NewReader(raw), int64(len(raw)), 4, previewMeta()); err == nil {
		t.Fatal("decoded limit ignored")
	}
}
