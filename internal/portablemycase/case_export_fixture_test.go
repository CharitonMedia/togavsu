package portablemycase

import (
	"context"
	"os"
	"testing"
)

func TestMyCaseDocumentBundleReadsExportedCaseTitle(t *testing.T) {
	// Bill4Time's MyCase export field map identifies Case/Matter Name as the
	// title column and MyCase ID as the project identity. The fixture uses a
	// subset of those export columns with invented values.
	// https://support.bill4time.com/hc/en-us/articles/360053694874-Migrate-Data-from-MyCase
	cases, err := os.ReadFile("testdata/mycase_cases_export.csv")
	if err != nil {
		t.Fatal(err)
	}
	archive := caseZip(t, [][2]string{
		{"cases.csv", string(cases)},
		{"7001/Letter.txt", "synthetic original"},
	})
	bundle, err := ReadCaseBundle(context.Background(), archive, archive.Size(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundle.Cases) != 1 || len(bundle.Documents) != 1 || bundle.Unmatched != 0 {
		t.Fatalf("cases=%d documents=%d unmatched=%d", len(bundle.Cases), len(bundle.Documents), bundle.Unmatched)
	}
	row := bundle.Cases[0]
	if row.ID != "7001" || row.Title != "Synthetic Estate" || row.PracticeArea != "Probate" ||
		row.BillingType == nil || *row.BillingType != "Hourly" ||
		bundle.Documents[0].CaseID != row.ID {
		t.Fatalf("case=%+v document=%+v", row, bundle.Documents[0])
	}
}
