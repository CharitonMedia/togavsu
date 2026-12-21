package portablemycase

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
)

// caseZip builds a ZIP with ordered members so document order stays
// deterministic.
func caseZip(t *testing.T, members [][2]string) *bytes.Reader {
	t.Helper()
	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, member := range members {
		writeZip(t, archive, member[0], member[1], 0)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(buffer.Bytes())
}

func readBundle(t *testing.T, archive *bytes.Reader) CaseBundle {
	t.Helper()
	bundle, err := ReadCaseBundle(context.Background(), archive, archive.Size(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	return bundle
}

func TestReadCaseBundleReportsConflictingClientIDsAndKeepsDocuments(t *testing.T) {
	bundle := readBundle(t, caseZip(t, [][2]string{
		{"people.csv", "MyCase ID,First Name,Last Name,Case Link IDs\n901,Avery,Example,7001\n901,Alex,Example,7002\n902,Sam,Example,7002\n"},
		{"7001/Letter.txt", "first original"},
	}))
	if !bundle.InvalidClientLinks || len(bundle.Documents) != 1 || len(bundle.ClientLinks["7001"]) != 0 {
		t.Fatalf("conflicting client stopped the file transfer or kept an ambiguous link: %+v", bundle)
	}
	if got := bundle.ClientLinks["7002"]; len(got) != 1 || got[0].SourceID != "contacts:902" {
		t.Fatalf("remaining client links = %+v", got)
	}
}

func TestReadCaseBundleUsesSavedMyCaseFolderTitles(t *testing.T) {
	bundle := readBundle(t, caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Example Estate,Probate\n7002,Another Matter,Probate\n"},
		{"Mycase-docs-backup/Cases/E/Example Estate/Correspondence/Letter.txt", "saved original"},
		{"Cases/Another Matter/Notes.txt", "case folder original"},
		{"Cases/E/EXAMPLE ESTATE/Receipt.txt", "alphabetical folder original"},
	}))
	got := make(map[string]string)
	for _, document := range bundle.Documents {
		got[document.CaseID+"/"+document.RelativePath] = string(document.Body)
	}
	if bundle.Unmatched != 0 || len(got) != 3 || got["7001/Correspondence/Letter.txt"] != "saved original" ||
		got["7002/Notes.txt"] != "case folder original" || got["7001/Receipt.txt"] != "alphabetical folder original" {
		t.Fatalf("MyCase backup mappings = %+v", got)
	}
}

// A folder listed in togavsu-case-folders.csv belongs to the mapped MyCase ID,
// never to the folder's own name.
func TestReadCaseBundleListedFolderTakesMappedID(t *testing.T) {
	archive := caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"togavsu-case-folders.csv", "MyCase ID,Folder\n7001,Estate Papers\n"},
		{"Estate Papers/Letter.txt", "first synthetic original"},
	})
	bundle := readBundle(t, archive)
	if len(bundle.Cases) != 1 || bundle.Cases[0].ID != "7001" ||
		bundle.Cases[0].Title != "Synthetic Estate" || bundle.Cases[0].PracticeArea != "Probate" {
		t.Fatalf("cases %+v", bundle.Cases)
	}
	if len(bundle.Documents) != 1 || bundle.Documents[0].CaseID != "7001" ||
		bundle.Documents[0].RelativePath != "Letter.txt" || string(bundle.Documents[0].Body) != "first synthetic original" {
		t.Fatalf("documents %+v", bundle.Documents)
	}
	if bundle.Unmatched != 0 {
		t.Fatalf("unmatched %d", bundle.Unmatched)
	}
}

// A mixed archive can name one folder by case title and list it in the CSV
// while naming another by its exact MyCase ID. Only the listed folder takes
// the mapped ID; the unlisted folder stands for its own exact ID.
func TestReadCaseBundleMixedFoldersFallBackToExactCaseID(t *testing.T) {
	archive := caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n7002,Synthetic Trust,Trusts\n"},
		{"togavsu-case-folders.csv", "MyCase ID,Folder\n7001,Estate Papers\n"},
		{"Estate Papers/Letter.txt", "listed folder original"},
		{"7002/Deed.txt", "unlisted folder original"},
	})
	bundle := readBundle(t, archive)
	if len(bundle.Cases) != 2 {
		t.Fatalf("cases %+v", bundle.Cases)
	}
	if bundle.Unmatched != 0 {
		t.Fatalf("unmatched %d", bundle.Unmatched)
	}
	if len(bundle.Documents) != 2 {
		t.Fatalf("documents %+v", bundle.Documents)
	}
	byCase := map[string]string{}
	for _, document := range bundle.Documents {
		byCase[document.CaseID] = document.RelativePath
	}
	if byCase["7001"] != "Letter.txt" || byCase["7002"] != "Deed.txt" {
		t.Fatalf("documents by case %+v", byCase)
	}
}

// An unlisted folder that is not an exact case ID, and a file with no case
// folder at all, are counted as unmatched instead of being filed.
func TestReadCaseBundleUnlistedFolderOutsideExactIDsIsUnmatched(t *testing.T) {
	archive := caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"togavsu-case-folders.csv", "MyCase ID,Folder\n7001,Estate Papers\n"},
		{"Estate Papers/Letter.txt", "listed folder original"},
		{" 7002 /Deed.txt", "padded folder original"},
		{"loose.txt", "root level original"},
	})
	bundle := readBundle(t, archive)
	if len(bundle.Documents) != 1 || bundle.Documents[0].CaseID != "7001" {
		t.Fatalf("documents %+v", bundle.Documents)
	}
	if bundle.Unmatched != 2 {
		t.Fatalf("unmatched %d", bundle.Unmatched)
	}
}

// A padded or spaced MyCase ID in cases.csv fails exact validation; the ID is
// never silently repaired.
func TestReadCaseBundleRejectsPaddedCaseID(t *testing.T) {
	for _, id := range []string{" 7001", "7001 ", " 7001 "} {
		archive := caseZip(t, [][2]string{
			{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n" + id + ",Synthetic Estate,Probate\n"},
			{"7001/Letter.txt", "synthetic original"},
		})
		_, err := ReadCaseBundle(context.Background(), archive, archive.Size(), 1<<20)
		if err == nil || !strings.Contains(err.Error(), "missing or repeated MyCase ID") {
			t.Fatalf("id %q: err %v", id, err)
		}
	}
}

// The folder list keeps the same exact-ID rule for the IDs it names.
func TestReadCaseBundleRejectsPaddedFolderListID(t *testing.T) {
	archive := caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"togavsu-case-folders.csv", "MyCase ID,Folder\n 7001,Estate Papers\n"},
		{"Estate Papers/Letter.txt", "synthetic original"},
	})
	_, err := ReadCaseBundle(context.Background(), archive, archive.Size(), 1<<20)
	if err == nil || !strings.Contains(err.Error(), "invalid MyCase case folder list") {
		t.Fatalf("err %v", err)
	}
}

// The native Open Date header is verified but the value encoding is not, so
// the reader keeps the cell only when it already is the YYYY-MM-DD date the
// normal matter input accepts. Another form is kept as rejected so the import
// reports it; it is never reformatted, and an absent cell stays distinct from
// a rejected one.
func TestReadCaseBundleKeepsPlainOpenDateOnly(t *testing.T) {
	archive := caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n" +
			"7001,Synthetic Estate,Probate,2026-01-02\n" +
			"7002,Synthetic Trust,Trusts,01/02/2026\n" +
			"7003,Synthetic Appeal,Appellate,\n"},
	})
	bundle := readBundle(t, archive)
	if len(bundle.Cases) != 3 {
		t.Fatalf("cases %+v", bundle.Cases)
	}
	if bundle.Cases[0].OpenDate != "2026-01-02" || bundle.Cases[0].OpenDateRejected != "" {
		t.Fatalf("the plain open date was not kept: %+v", bundle.Cases[0])
	}
	if bundle.Cases[1].OpenDate != "" || bundle.Cases[1].OpenDateRejected != "01/02/2026" {
		t.Fatalf("a rejected open date was not kept for review: %+v", bundle.Cases[1])
	}
	if bundle.Cases[2].OpenDate != "" || bundle.Cases[2].OpenDateRejected != "" {
		t.Fatalf("an empty open date was kept or marked rejected: %+v", bundle.Cases[2])
	}
}

// A repeated Open Date header is ambiguous, like the other mapped matter
// columns, and fails the read instead of picking one.
func TestReadCaseBundleRejectsRepeatedOpenDateColumn(t *testing.T) {
	archive := caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date,Open Date\n7001,Synthetic Estate,Probate,2026-01-02,2026-01-03\n"},
	})
	_, err := ReadCaseBundle(context.Background(), archive, archive.Size(), 1<<20)
	if err == nil || !strings.Contains(err.Error(), "repeats a matter column") {
		t.Fatalf("err %v", err)
	}
}

// The Case Closed cell verifies against the TRUE and FALSE literals in any
// letter case; any
// other nonempty cell is kept as rejected so the import reports the row's
// lifecycle instead of guessing it. The Closed Date cell follows the Open
// Date rule.
func TestReadCaseBundleKeepsVerifiedClosedStateOnly(t *testing.T) {
	archive := caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date\n" +
			"7001,Synthetic Estate,Probate,TRUE,2026-01-02\n" +
			"7002,Synthetic Appeal,Appellate,false,\n" +
			"7003,Synthetic Trust,Trusts,MAYBE,02/01/2026\n" +
			"7004,Synthetic Deed,Probate,,\n"},
	})
	bundle := readBundle(t, archive)
	if len(bundle.Cases) != 4 {
		t.Fatalf("cases %+v", bundle.Cases)
	}
	if !bundle.Cases[0].Closed || bundle.Cases[0].ClosedDate != "2026-01-02" ||
		bundle.Cases[0].ClosedRejected != "" || bundle.Cases[0].ClosedDateRejected != "" {
		t.Fatalf("a verified closed row was not kept: %+v", bundle.Cases[0])
	}
	// An explicit FALSE cell states the lifecycle just as TRUE does: the row
	// says the case is not closed, which is not an omitted cell.
	if bundle.Cases[1].Closed || bundle.Cases[1].ClosedRejected != "" ||
		bundle.Cases[1].ClosedDate != "" || bundle.Cases[1].ClosedDateRejected != "" {
		t.Fatalf("a verified FALSE row was altered: %+v", bundle.Cases[1])
	}
	// A rejected cell verifies nothing and states no lifecycle.
	if bundle.Cases[2].Closed || bundle.Cases[2].ClosedRejected != "MAYBE" ||
		bundle.Cases[2].ClosedDate != "" || bundle.Cases[2].ClosedDateRejected != "02/01/2026" {
		t.Fatalf("an unverifiable lifecycle cell was not kept for review: %+v", bundle.Cases[2])
	}
	if bundle.Cases[3].Closed || bundle.Cases[3].ClosedRejected != "" ||
		bundle.Cases[3].ClosedDate != "" || bundle.Cases[3].ClosedDateRejected != "" {
		t.Fatalf("an empty lifecycle cell was kept or marked rejected: %+v", bundle.Cases[3])
	}
}

// A repeated Case Closed or Closed Date header is ambiguous, like the other
// mapped matter columns, and fails the read instead of picking one.
func TestReadCaseBundleRejectsRepeatedClosedColumns(t *testing.T) {
	for _, member := range [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Case Closed,Case Closed\n7001,Synthetic Estate,TRUE,TRUE\n"},
		{"cases.csv", "MyCase ID,Case/Matter Name,Closed Date,Closed Date\n7001,Synthetic Estate,2026-01-02,2026-01-03\n"},
	} {
		archive := caseZip(t, [][2]string{member})
		_, err := ReadCaseBundle(context.Background(), archive, archive.Size(), 1<<20)
		if err == nil || !strings.Contains(err.Error(), "repeats a matter column") {
			t.Fatalf("%s: err %v", member[0], err)
		}
	}
}

// A quoted field may contain a newline. The record bound must measure the
// whole logical record, not split it at that embedded newline.
func TestReadCaseBundleKeepsQuotedEmbeddedNewline(t *testing.T) {
	archive := caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n" +
			"7001,\"Synthetic\nEstate\",Probate\n" +
			"7002,Synthetic Trust,Trusts\n"},
	})
	bundle := readBundle(t, archive)
	if len(bundle.Cases) != 2 || bundle.Cases[0].Title != "Synthetic\nEstate" || bundle.Cases[1].ID != "7002" {
		t.Fatalf("cases %+v", bundle.Cases)
	}
}

// The record bound rejects one oversized quoted record even when its extra
// bytes are spread across several physical lines.
func TestReadCaseBundleRejectsOversizedQuotedRecord(t *testing.T) {
	half := maxCaseCSVRecord/2 + 16
	body := "MyCase ID,Case/Matter Name\n7001,\"" +
		strings.Repeat("x", half) + "\n" + strings.Repeat("y", half) + "\",Probate\n"
	archive := caseZip(t, [][2]string{{"cases.csv", body}})
	_, err := ReadCaseBundle(context.Background(), archive, archive.Size(), 2<<20)
	if err == nil || !strings.Contains(err.Error(), "record exceeds size limit") {
		t.Fatalf("err %v", err)
	}
}

func TestReadCaseBundleRejectsTooManyColumns(t *testing.T) {
	body := "MyCase ID,Case/Matter Name" + strings.Repeat(",", maxCaseCSVFields) + "\n"
	archive := caseZip(t, [][2]string{{"cases.csv", body}})
	_, err := ReadCaseBundle(context.Background(), archive, archive.Size(), 1<<20)
	if err == nil || !strings.Contains(err.Error(), "record exceeds column limit") {
		t.Fatalf("err %v", err)
	}
}

// The folder mapping retains no more rows than the bundle's member ceiling.
func TestReadCaseBundleCapsFolderRows(t *testing.T) {
	var rows strings.Builder
	rows.WriteString("MyCase ID,Folder\n")
	for i := range myCaseBundleMembers + 1 {
		rows.WriteString("7001,F")
		rows.WriteString(strconv.Itoa(i))
		rows.WriteString("\n")
	}
	archive := caseZip(t, [][2]string{{"togavsu-case-folders.csv", rows.String()}})
	_, err := ReadCaseBundle(context.Background(), archive, archive.Size(), 1<<20)
	if err == nil || !strings.Contains(err.Error(), "folder list exceeds row limit") {
		t.Fatalf("err %v", err)
	}
}

func TestReadCaseBundleHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	archive := caseZip(t, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name\n7001,Synthetic Estate\n"},
	})
	_, err := ReadCaseBundle(ctx, archive, archive.Size(), 1<<20)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
}
