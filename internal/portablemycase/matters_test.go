package portablemycase

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
)

// Synthetic rows only. The headers are the native cases.csv headers a
// header-only inspection confirmed: Case/Matter Name, Practice Area, MyCase ID.
const nativeCases = "Case/Matter Name,Practice Area,MyCase ID,Open Date\n" +
	"Synthetic Estate Matter,Synthetic Probate,5001,2024-01-02\n" +
	"  Padded Synthetic Title  , Synthetic Family ,5002,\n" +
	",Synthetic Probate,5003,\n" +
	"Untitled Area Case,,5004,\n" +
	"\"Two\nLines\",Synthetic Probate,5005,\n"

func TestPreviewCasesExportStagesNativeTitleAndPracticeArea(t *testing.T) {
	archive, report, err := PreviewCasesExport(context.Background(), strings.NewReader(nativeCases), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	if problem := report.UploadProblem(); problem != "" {
		t.Fatalf("upload problem %q", problem)
	}
	assertStagedMatter(t, archive, "matters:5001", map[string]string{"title": "Synthetic Estate Matter", "practice_area": "Synthetic Probate"})
	assertStagedMatter(t, archive, "matters:5002", map[string]string{"title": "Padded Synthetic Title", "practice_area": "Synthetic Family"})
	assertStagedMatter(t, archive, "matters:5003", map[string]string{"practice_area": "Synthetic Probate"})
	assertStagedMatter(t, archive, "matters:5004", map[string]string{"title": "Untitled Area Case"})
	assertStagedMatter(t, archive, "matters:5005", map[string]string{"practice_area": "Synthetic Probate"})
	assertArchiveHides(t, archive, "2024-01-02", "Two\nLines", "opened_on")
	if gapCount(report, gapTitle, "5003") != 1 || gapCount(report, gapTitleInvalid, "5005") != 1 || gapCount(report, gapPracticeArea, "5004") != 1 {
		t.Fatalf("gaps %+v", report.Gaps)
	}
	for _, id := range []string{"5001", "5002", "5003", "5004", "5005"} {
		if gapCount(report, gapClient, id) != 1 || gapCount(report, gapParty, id) != 1 {
			t.Fatalf("client and party gaps for %s: %+v", id, report.Gaps)
		}
	}
	if hasGap(report, gapTitle, "5001") || hasGap(report, gapPracticeArea, "5001") {
		t.Fatalf("complete case reported a gap: %+v", report.Gaps)
	}

	// The staged matter rules accept the shape: a titled case is held only for
	// its withheld client, never as a malformed record.
	store := portableimport.NewStore()
	staged := mustStagePreview(t, store, archive)
	assertNoDomainWrite(t, staged)
	for _, id := range []string{"matters:5001", "matters:5002", "matters:5004"} {
		if !hasStagedFinding(staged, "withheld_required_reference", "matters", id) || hasStagedFinding(staged, "malformed_record", "matters", id) {
			t.Fatalf("matter %s findings %+v", id, staged.Findings)
		}
	}
	if !hasStagedFinding(staged, "malformed_record", "matters", "matters:5003") {
		t.Fatalf("untitled matter was not held: %+v", staged.Findings)
	}

	matters, err := portabledocuments.StagedMatters(context.Background(), bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	want := []portabledocuments.StagedMatter{
		{SourceID: "matters:5001", Title: "Synthetic Estate Matter", PracticeArea: "Synthetic Probate", ClientUnavailable: true},
		{SourceID: "matters:5002", Title: "Padded Synthetic Title", PracticeArea: "Synthetic Family", ClientUnavailable: true},
		{SourceID: "matters:5003", PracticeArea: "Synthetic Probate", ClientUnavailable: true, MyCaseTitleMissing: true},
		{SourceID: "matters:5004", Title: "Untitled Area Case", ClientUnavailable: true},
		{SourceID: "matters:5005", PracticeArea: "Synthetic Probate", ClientUnavailable: true, MyCaseTitleMissing: true},
	}
	if len(matters) != len(want) {
		t.Fatalf("staged matters %+v", matters)
	}
	for i := range want {
		if matters[i] != want[i] {
			t.Fatalf("staged matter %d %+v want %+v", i, matters[i], want[i])
		}
	}
}

// Only the verified header text maps. A variant spelling stays unresolved
// evidence and no title or practice area is staged from it.
func TestPreviewCasesExportKeepsVariantTitleHeadersUnresolved(t *testing.T) {
	const csv = "case/matter name,PRACTICE AREA,MyCase ID\nVariant Title,Variant Area,5101\n"
	archive, report, err := PreviewCasesExport(context.Background(), strings.NewReader(csv), previewMeta())
	if err != nil {
		t.Fatal(err)
	}
	assertStagedMatter(t, archive, "matters:5101", nil)
	assertArchiveHides(t, archive, "Variant Title", "Variant Area")
	if !hasGap(report, gapTitle, "5101") || !hasGap(report, gapPracticeArea, "5101") || !hasFindingKind(report, kindUnresolvedCol) {
		t.Fatalf("report %+v", report)
	}
}

// A bundle that carries the native cases export at its root stages each case
// with its name and practice area, keeps a case with files but no row by its
// MyCase ID, keeps a case with a row but no files, and files nothing from
// cases.csv itself.
func TestDocumentsBundleJoinsNativeCasesExport(t *testing.T) {
	raw := bundleZip(t, []bundleMember{
		{"cases.csv", "Case/Matter Name,Practice Area,MyCase ID\nSynthetic Lease Review,Synthetic Real Estate,1001\nSynthetic Rowless Files,Synthetic Real Estate,1003\n"},
		{"1001/Lease.pdf", "synthetic lease"},
		{"1002/Notes.txt", "synthetic notes"},
	})
	archive, report := previewBundle(t, raw)
	if archive == nil || report.UploadProblem() != "" {
		t.Fatalf("bundle refused: %q %+v", report.UploadProblem(), report.Gaps)
	}
	assertStagedMatter(t, archive, "matters:1001", map[string]string{"title": "Synthetic Lease Review", "practice_area": "Synthetic Real Estate"})
	assertStagedMatter(t, archive, "matters:1002", nil)
	assertStagedMatter(t, archive, "matters:1003", map[string]string{"title": "Synthetic Rowless Files", "practice_area": "Synthetic Real Estate"})
	if !hasGap(report, gapTitle, "1002") || hasGap(report, gapTitle, "1001") {
		t.Fatalf("gaps %+v", report.Gaps)
	}
	ctx := context.Background()
	handoff, err := portabledocuments.Plan(ctx, bytes.NewReader(archive), int64(len(archive)), portabledocuments.Mappings{})
	if err != nil {
		t.Fatal(err)
	}
	if len(handoff.Documents) != 2 {
		t.Fatalf("cases.csv became a document or a file was dropped: %+v", handoff.Documents)
	}
	for _, document := range handoff.Documents {
		if document.SourceID == bundleFileID("", "cases.csv") {
			t.Fatal("cases.csv was filed")
		}
	}
	matters, err := portabledocuments.StagedMatters(ctx, bytes.NewReader(archive), int64(len(archive)))
	if err != nil || len(matters) != 3 || matters[0].Title != "Synthetic Lease Review" || matters[1].Title != "" {
		t.Fatalf("staged matters %+v %v", matters, err)
	}
	store := portableimport.NewStore()
	mustStagePreview(t, store, archive)

	repeated := bundleZip(t, []bundleMember{
		{"cases.csv", "Case/Matter Name,Practice Area,MyCase ID\nA,B,1001\nC,D,1001\n"},
		{"1001/Lease.pdf", "synthetic lease"},
	})
	if _, report := previewBundle(t, repeated); report.UploadProblem() == "" {
		t.Fatal("a repeated MyCase ID in cases.csv was accepted")
	}
}
