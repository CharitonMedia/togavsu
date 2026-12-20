package portablemycase

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"slices"
	"strings"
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

// bundleFileID is the documented source file id: for a file in a case, the
// SHA-256 of the MyCase case ID and the path below the case folder; for a
// file with no case, of its whole path. It is computed here from the
// contract, not with the code under test.
func bundleFileID(caseID, path string) string {
	identity := "unfiled\x00" + path
	if caseID != "" {
		identity = "case\x00" + caseID + "\x00" + path[strings.Index(path, "/")+1:]
	}
	sum := sha256.Sum256([]byte(identity))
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

func TestDocumentsBundleRefusesDirectoryWithPayload(t *testing.T) {
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	payload := []byte("synthetic document")
	header := &zip.FileHeader{
		Name: "1001/Disguised.txt", Method: zip.Store,
		CompressedSize64: uint64(len(payload)), UncompressedSize64: uint64(len(payload)),
	}
	header.SetMode(os.ModeDir | 0o755)
	member, err := archive.CreateRaw(header)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := member.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	body, report := previewBundle(t, buffer.Bytes())
	if body != nil || report.UploadProblem() == "" {
		t.Fatal("a directory entry discarded document bytes")
	}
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
		document := plans[bundleFileID("1001", path)]
		if document.Disposition != portabledocuments.DispositionInserted || document.Matter.DestinationID != matter || document.Folder != (portabledocuments.Anchor{}) {
			t.Fatalf("%s: %+v", path, document)
		}
	}
	if plans[bundleFileID("1002", "1002/Notes.txt")].Matter.SourceID != "matters:1002" {
		t.Fatalf("1002: %+v", plans[bundleFileID("1002", "1002/Notes.txt")])
	}
	for _, path := range []string{"Loose.pdf", "Smith v Jones/Memo.pdf"} {
		document, ok := plans[bundleFileID("", path)]
		if !ok || document.Matter.Withheld != portabledocuments.WithheldSourceUnknown || document.Matter.SourceID != "" {
			t.Fatalf("%s should be kept with an unknown matter: %+v", path, document)
		}
	}
	prep, err := portabledocuments.Prepare(ctx, bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := prep.OpenOriginal(ctx, bundleVersionPref+bundleFileID("1001", "1001/Letter.pdf")[len(bundleFilePrefix):])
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
	if matters[bundleFileID("1001", "Smith v Jones/Letter.pdf")] != "matters:1001" || matters[bundleFileID("1002", "Doe Estate/Inventory/List.pdf")] != "matters:1002" || matters[bundleFileID("", "Unlisted Matter/Other.pdf")] != "" {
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

// A file's source id is its resolved MyCase case ID and its path below the
// case folder, in Unicode NFC. The case folder's own name is not part of it:
// the same case downloaded into a folder named by MyCase ID and into one named
// by title, in another bundle, names the same file, so a later upload
// replays it. The same title folder mapped to two different cases in two
// split bundles names two files. Synthetic paths and IDs only.
func TestDocumentsBundleIdentityFollowsResolvedCase(t *testing.T) {
	byID := bundleDocuments(t, bundleZip(t, []bundleMember{
		{"7001/Docs/Letter.pdf", "synthetic letter"},
		{"7003/Lettr\u00e9.pdf", "synthetic accent"},
	}))
	byTitle := bundleDocuments(t, bundleZip(t, []bundleMember{
		{bundleFolderList, "MyCase ID,Folder\n7001,Estate of Doe\n7003,Caf\u00e9 Matter\n"},
		{"Estate of Doe/Docs/Letter.pdf", "synthetic letter"},
		// A ZIP tool that stores decomposed names: the folder and the file
		// name are NFD here and NFC in the list and in the ID-folder bundle.
		{"Cafe\u0301 Matter/Lettre\u0301.pdf", "synthetic accent"},
	}))
	letter := bundleFileID("7001", "7001/Docs/Letter.pdf")
	accent := bundleFileID("7003", "7003/Lettr\u00e9.pdf")
	for _, docs := range []map[string]bundleDocument{byID, byTitle} {
		if docs[letter].matter != "matters:7001" || docs[accent].matter != "matters:7003" || len(docs) != 2 {
			t.Fatalf("the case folder's name changed the source id: %+v", docs)
		}
		if docs[accent].name != "Lettr\u00e9.pdf" {
			t.Fatalf("display name %q is not NFC", docs[accent].name)
		}
	}

	// Split bundles: each folder list maps the same title folder to a
	// different case, so the same relative path names two source files.
	first := bundleDocuments(t, bundleZip(t, []bundleMember{
		{bundleFolderList, "MyCase ID,Folder\n7001,Estate\n"},
		{"Estate/Letter.pdf", "synthetic first estate"},
	}))
	second := bundleDocuments(t, bundleZip(t, []bundleMember{
		{bundleFolderList, "MyCase ID,Folder\n7002,Estate\n"},
		{"Estate/Letter.pdf", "synthetic second estate"},
	}))
	firstID, secondID := bundleFileID("7001", "Estate/Letter.pdf"), bundleFileID("7002", "Estate/Letter.pdf")
	if firstID == secondID || first[firstID].matter != "matters:7001" || second[secondID].matter != "matters:7002" || len(first) != 1 || len(second) != 1 {
		t.Fatalf("split bundles: first %+v second %+v", first, second)
	}
	// A file with no case keeps a separate namespace: the same path at the
	// root of a bundle is not the case file.
	loose := bundleDocuments(t, bundleZip(t, []bundleMember{{"Letter.pdf", "synthetic loose"}}))
	if _, ok := loose[bundleFileID("", "Letter.pdf")]; !ok || len(loose) != 1 {
		t.Fatalf("loose file %+v", loose)
	}
}

// Two members of one bundle that name the same source file refuse the
// bundle, whether they differ only in Unicode normalization or reach the same
// case through two spellings of its listed folder.
func TestDocumentsBundleRefusesOneSourceFileTwice(t *testing.T) {
	for name, members := range map[string][]bundleMember{
		"name in NFC and NFD":   {{"1001/Lettr\u00e9.pdf", "x"}, {"1001/Lettre\u0301.pdf", "y"}},
		"folder in NFC and NFD": {{bundleFolderList, "MyCase ID,Folder\n1001,Caf\u00e9\n"}, {"Caf\u00e9/Letter.pdf", "x"}, {"Cafe\u0301/Letter.pdf", "y"}},
	} {
		t.Run(name, func(t *testing.T) {
			raw := bundleZip(t, members)
			archive, report, err := PreviewDocumentsBundle(context.Background(), bytes.NewReader(raw), int64(len(raw)), 1<<20, previewMeta())
			if err != nil || archive != nil || !slices.ContainsFunc(report.Gaps, func(gap Gap) bool { return gap.Code == gapBundleDuplicate }) {
				t.Fatalf("one source file twice: archive=%t err=%v gaps=%+v", archive != nil, err, report.Gaps)
			}
		})
	}
}

type bundleDocument struct{ matter, name string }

// bundleDocuments converts raw and returns each document's source matter and
// display name by source file id.
func bundleDocuments(t *testing.T, raw []byte) map[string]bundleDocument {
	t.Helper()
	archive, report := previewBundle(t, raw)
	if archive == nil {
		t.Fatalf("bundle refused: %+v", report.Gaps)
	}
	handoff, err := portabledocuments.Plan(context.Background(), bytes.NewReader(archive), int64(len(archive)), portabledocuments.Mappings{})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bundleDocument{}
	for _, document := range handoff.Documents {
		out[document.SourceID] = bundleDocument{matter: document.Matter.SourceID}
	}
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	opened, err := reader.Open(bundleFiles)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	decoder := json.NewDecoder(opened)
	for decoder.More() {
		var row struct{ ID, Name string }
		if err := decoder.Decode(&row); err != nil {
			t.Fatal(err)
		}
		document := out[row.ID]
		document.name = row.Name
		out[row.ID] = document
	}
	return out
}
