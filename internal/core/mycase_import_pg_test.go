package core

import (
	"archive/zip"
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
)

func TestDirectMyCaseImportFilesIntoMatchingMatter(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-mycase"
	before := d.count(`SELECT count(*) FROM matters`)
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Correspondence/Letter.txt", "first synthetic original"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 1. Existing matters reused: 0. Documents filed: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter, file, version string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	if err := d.app.Pool.QueryRow(`SELECT file_id, version_id FROM core.portable_document_provenance
		WHERE matter_id = $1 AND folder_id = '' AND display_name = 'Letter.txt'`, matter).Scan(&file, &version); err != nil {
		t.Fatal(err)
	}
	if code, got := d.download(d.admin, file, version); code != http.StatusOK || string(got) != "first synthetic original" {
		t.Fatalf("download: %d %q", code, got)
	}
	const opaque = "\xff\x00\x80\x89raw\x1f"
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7001/Correspondence/Letter.txt", "first synthetic original"},
		{"7001/Raw.bin", opaque},
		{"7001/Empty", ""},
		{"7001/Second.txt", "second synthetic original"},
		{"7002/NoMapping.txt", "unmatched synthetic original"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Documents filed: 3. Already filed: 1. Skipped: 1.") {
		t.Fatalf("split import: %d %s %s", again.code, again.loc, again.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+1 ||
		d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 4 {
		t.Fatal("the split import must reuse the matter and add only the new matched file")
	}

	for name, want := range map[string]string{"Raw.bin": opaque, "Empty": ""} {
		if err := d.app.Pool.QueryRow(`SELECT file_id, version_id FROM core.portable_document_provenance
			WHERE matter_id = $1 AND folder_id = '' AND display_name = $2`, matter, name).Scan(&file, &version); err != nil {
			t.Fatal(err)
		}
		if code, got := d.download(d.admin, file, version); code != http.StatusOK || string(got) != want {
			t.Fatalf("download %s: %d %q", name, code, got)
		}
	}

	conflict := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Unrelated Case,Probate\n"},
		{"7001/Unrelated.txt", "must not be filed into the existing matter"},
	})
	if conflict.code != http.StatusOK || !strings.Contains(conflict.body, "The case details differ from the linked matter.") ||
		d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 4 {
		t.Fatalf("conflicting import: %d %s %s", conflict.code, conflict.loc, conflict.body)
	}
}

// The native Open Date cell the bundle reader kept reaches the matter
// unchanged through the normal create input.
func TestDirectMyCaseImportKeepsPlainOpenDate(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-opendate"
	r := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n7001,Synthetic Estate,Probate,2026-01-02\n"},
	})
	if r.code != http.StatusOK || !strings.Contains(r.body, "Matters created: 1. Existing matters reused: 0.") {
		t.Fatalf("import: %d %s %s", r.code, r.loc, r.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	var opened string
	if err := d.app.Pool.QueryRow(`SELECT opened_on FROM matters WHERE id = $1`, matter).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if opened != "2026-01-02" {
		t.Fatalf("opened_on %q: the native open date was not preserved", opened)
	}
}

// Until the installation identity is settled the direct import refuses at
// entry: a provisional identity can still be replaced, and a registration
// recovery still pending has not confirmed the provenance namespace the
// matter link and file records keep.
func TestDirectMyCaseImportRefusesUnsettledIdentity(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-unsettled"
	settled := func(provisional, recovery bool) {
		t.Helper()
		res, err := d.app.Pool.Exec(`UPDATE core.portable_installation_identity
			SET provisional = $1, registration_recovery = $2 WHERE singleton`, provisional, recovery)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("identity rows affected %d: %v", n, err)
		}
	}
	before := d.count(`SELECT count(*) FROM matters`)
	for _, flags := range [2][2]bool{{true, false}, {false, true}} {
		settled(flags[0], flags[1])
		r := postMyCaseBundle(t, d, dataset, [][2]string{
			{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
			{"7001/Letter.txt", "synthetic original"},
		})
		if r.code != http.StatusNotFound {
			t.Fatalf("provisional=%t recovery=%t: %d %s %s", flags[0], flags[1], r.code, r.loc, r.body)
		}
	}
	if d.count(`SELECT count(*) FROM matters`) != before ||
		d.count(`SELECT count(*) FROM core.mycase_matter_mapping WHERE dataset_id = $1`, dataset) != 0 {
		t.Fatal("the refused import must not create matters or mappings")
	}
	settled(false, false)
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Letter.txt", "synthetic original"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Matters created: 1. Existing matters reused: 0. Documents filed: 1.") {
		t.Fatalf("settled import: %d %s %s", again.code, again.loc, again.body)
	}
}

// The matter's live attributes are mutable; the comparison uses the source
// facts frozen with the mapping at creation. A matter renamed in Togavsu
// still matches the case that created it.
func TestDirectMyCaseImportComparesFrozenSourceFacts(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-frozen-facts"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	var title, area, opened string
	if err := d.app.Pool.QueryRow(`SELECT source_title, source_practice_area, source_opened_on FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&title, &area, &opened); err != nil {
		t.Fatal(err)
	}
	if title != "Synthetic Estate" || area != "Probate" || opened != "" {
		t.Fatalf("frozen facts %q %q %q: the mapping did not freeze the source facts", title, area, opened)
	}
	if _, err := d.app.Pool.Exec(`UPDATE core.matters SET name = 'Renamed locally' WHERE id = $1`, matter); err != nil {
		t.Fatal(err)
	}
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Existing matters reused: 1.") ||
		strings.Contains(again.body, "case details differ") {
		t.Fatalf("renamed matter re-import: %d %s %s", again.code, again.loc, again.body)
	}
}

// A mapping created before the source-fact freeze, or carried over without
// the frozen columns, has empty frozen facts: the comparison skips them and
// the row reuses its matter instead of falsely conflicting.
func TestDirectMyCaseImportOldRowsSkipUnfrozenFacts(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-unfrozen"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	if _, err := d.app.Pool.Exec(`UPDATE core.mycase_matter_mapping
		SET source_title = '', source_practice_area = '', source_opened_on = ''
		WHERE dataset_id = $1 AND case_id = '7001'`, dataset); err != nil {
		t.Fatal(err)
	}
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Different Name,Family\n"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Existing matters reused: 1.") ||
		strings.Contains(again.body, "case details differ") {
		t.Fatalf("unfrozen row re-import: %d %s %s", again.code, again.loc, again.body)
	}
}

// Two originals with the same content: both are filed, and the duplicate-
// content warning is an issue on the result, not a skip or an error. A
// warning does not change the counts.
func TestDirectMyCaseImportSurfacesDuplicateContentWarnings(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-duplicate-content"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Letter.txt", "shared synthetic content"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Documents filed: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	var firstFile string
	if err := d.app.Pool.QueryRow(`SELECT file_id FROM core.portable_document_provenance
		WHERE matter_id = $1 AND display_name = 'Letter.txt'`, matter).Scan(&firstFile); err != nil {
		t.Fatal(err)
	}
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7001/Copy.txt", "shared synthetic content"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Documents filed: 1.") ||
		strings.Contains(again.body, "Skipped: 1.") || !strings.Contains(again.body, "Copy.txt") ||
		!strings.Contains(again.body, firstFile) {
		t.Fatalf("duplicate import: %d %s %s", again.code, again.loc, again.body)
	}
	if d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 2 {
		t.Fatal("the duplicate-content copy must be filed, not skipped")
	}
}

// A case conflict persists for the exact dataset and case: a later
// documents-only ZIP cannot import the case's documents into the unresolved
// case, and another differing row keeps the case unresolved. A subsequent
// matching source case row confirms the case and files its documents again
// without adopting the differing facts.
func TestDirectMyCaseImportKeepsCaseConflictAcrossUploads(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-persisted-conflict"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Letter.txt", "first synthetic original"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	before := d.count(`SELECT count(*) FROM matters`)
	conflict := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Unrelated Case,Probate\n"},
		{"7001/Unrelated.txt", "must not be filed into the existing matter"},
	})
	if conflict.code != http.StatusOK || !strings.Contains(conflict.body, "The case details differ from the linked matter.") {
		t.Fatalf("conflicting import: %d %s %s", conflict.code, conflict.loc, conflict.body)
	}
	conflicted := func() bool {
		t.Helper()
		var flag bool
		if err := d.app.Pool.QueryRow(`SELECT case_conflict FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&flag); err != nil {
			t.Fatal(err)
		}
		return flag
	}
	if !conflicted() {
		t.Fatal("the conflict was not persisted on the mapping")
	}

	// A documents-only ZIP reloads the mapping without meeting the
	// conflicting case row: the persisted flag must keep the case's
	// documents out of the linked matter.
	docsOnly := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7001/Second.txt", "must not be filed while the case is unresolved"},
	})
	if docsOnly.code != http.StatusOK || !strings.Contains(docsOnly.body, "Skipped: 1.") ||
		!strings.Contains(docsOnly.body, "stays unresolved") {
		t.Fatalf("documents-only import: %d %s %s", docsOnly.code, docsOnly.loc, docsOnly.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != before ||
		d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 1 {
		t.Fatal("an unresolved case must not create a matter or file a document")
	}

	// Another differing row keeps the case unresolved.
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Still Unrelated,Probate\n"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "The case details differ from the linked matter.") {
		t.Fatalf("second conflicting import: %d %s %s", again.code, again.loc, again.body)
	}
	if !conflicted() {
		t.Fatal("a differing row cleared the persisted conflict")
	}

	partial := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,,Probate\n"},
		{"7001/Partial.txt", "must stay unfiled without the original case title"},
	})
	if partial.code != http.StatusOK || !strings.Contains(partial.body, "Documents filed: 0.") || !conflicted() {
		t.Fatalf("partial case row: %d %s %s", partial.code, partial.loc, partial.body)
	}

	// A subsequent matching source case row confirms the case: the flag
	// clears, the matter is reused, and this import's documents are filed.
	// The differing facts are never adopted.
	corrected := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Third.txt", "filed once the case is confirmed"},
	})
	if corrected.code != http.StatusOK || !strings.Contains(corrected.body, "Existing matters reused: 1.") ||
		!strings.Contains(corrected.body, "Documents filed: 1.") {
		t.Fatalf("correcting import: %d %s %s", corrected.code, corrected.loc, corrected.body)
	}
	if conflicted() {
		t.Fatal("a matching source row did not clear the persisted conflict")
	}
	var title string
	if err := d.app.Pool.QueryRow(`SELECT source_title FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&title); err != nil {
		t.Fatal(err)
	}
	if title != "Synthetic Estate" {
		t.Fatalf("frozen source title %q: the correction must not adopt new facts", title)
	}
	if d.count(`SELECT count(*) FROM matters`) != before ||
		d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 2 {
		t.Fatal("the confirmed case must reuse its matter and file only the new document")
	}

	// The same case ID in another dataset is unaffected: the conflict is
	// scoped to the exact dataset and case.
	other := postMyCaseBundle(t, d, "synthetic-other-dataset", [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Unrelated Case,Probate\n"},
	})
	if other.code != http.StatusOK || !strings.Contains(other.body, "Matters created: 1.") {
		t.Fatalf("other dataset import: %d %s %s", other.code, other.loc, other.body)
	}
}

func TestDirectMyCaseImportFilesDocumentsDespiteRejectedOpenDate(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-rejected-opendate"
	before := d.count(`SELECT count(*) FROM matters`)
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n" +
			"7001,Synthetic Estate,Probate,01/02/2026\n" +
			"7002,Synthetic Trust,Probate,2026-01-02\n"},
		{"7001/Rejected.txt", "filed despite an unreadable opening date"},
		{"7002/Deed.txt", "filed into the dated matter"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 2.") ||
		!strings.Contains(first.body, "Documents filed: 2.") || !strings.Contains(first.body, "Skipped: 0.") ||
		!strings.Contains(first.body, "not a YYYY-MM-DD date") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+2 {
		t.Fatal("both cases must be created, including the case with an unreadable date")
	}
	var unknownOpened string
	if err := d.app.Pool.QueryRow(`SELECT m.opened_on FROM core.matters m
		JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
		WHERE link.dataset_id = $1 AND link.case_id = '7001'`, dataset).Scan(&unknownOpened); err != nil {
		t.Fatal(err)
	}
	if unknownOpened != "" {
		t.Fatalf("the import invented an opening date: %q", unknownOpened)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7002'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	var opened string
	if err := d.app.Pool.QueryRow(`SELECT opened_on FROM matters WHERE id = $1`, matter).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if opened != "2026-01-02" {
		t.Fatalf("opened_on %q: the dated matter lost its source date", opened)
	}

	// The rejected date is reported without withholding files from the linked matter.
	second := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n7002,Synthetic Trust,Probate,02/01/2026\n"},
		{"7002/Second.txt", "filed despite the rejected opening date"},
	})
	if second.code != http.StatusOK || !strings.Contains(second.body, "Existing matters reused: 1.") ||
		!strings.Contains(second.body, "Documents filed: 1.") || !strings.Contains(second.body, "Skipped: 0.") ||
		!strings.Contains(second.body, "not a YYYY-MM-DD date") {
		t.Fatalf("re-import with a rejected date: %d %s %s", second.code, second.loc, second.body)
	}
	var flag bool
	if err := d.app.Pool.QueryRow(`SELECT case_conflict FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7002'`, dataset).Scan(&flag); err != nil {
		t.Fatal(err)
	}
	if flag {
		t.Fatal("a rejected date row must not set the persisted conflict")
	}
	if err := d.app.Pool.QueryRow(`SELECT opened_on FROM matters WHERE id = $1`, matter).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	if opened != "2026-01-02" {
		t.Fatalf("opened_on %q: a rejected date must not replace the matter's date", opened)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+2 {
		t.Fatal("the re-import must not create another matter")
	}

	// The date warning leaves no persisted conflict behind: a later row
	// with a verifiable date still reuses the matter and files its documents.
	third := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n7002,Synthetic Trust,Probate,2026-01-02\n"},
		{"7002/Third.txt", "filed once the row states a verifiable date"},
	})
	if third.code != http.StatusOK || !strings.Contains(third.body, "Existing matters reused: 1.") ||
		!strings.Contains(third.body, "Documents filed: 1.") {
		t.Fatalf("re-import with a verifiable date: %d %s %s", third.code, third.loc, third.body)
	}
}

// N identical originals under distinct paths on one matter: every file is
// filed and counted, but each file adds at most one duplicate diagnostic
// instead of one per visible existing match.
func TestDirectMyCaseImportBoundsDuplicateContentIssues(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-duplicate-bound"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Letter.txt", "shared synthetic content"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Documents filed: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7001/Copy-A.txt", "shared synthetic content"},
		{"7001/Copy-B.txt", "shared synthetic content"},
		{"7001/Copy-C.txt", "shared synthetic content"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Documents filed: 3.") ||
		!strings.Contains(again.body, "already filed on this matter as file") {
		t.Fatalf("duplicate import: %d %s %s", again.code, again.loc, again.body)
	}
	if got := strings.Count(again.body, "<tr><td>7001</td>"); got != 3 {
		t.Fatalf("the import reported %d issue rows for 3 files, want one per file: %s", got, again.body)
	}
	if d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 4 {
		t.Fatal("every identical original must be filed")
	}
}

func TestDirectMyCaseImportFilesClosedCasesWithoutReopening(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-closed-rows"
	before := d.count(`SELECT count(*) FROM matters`)
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date,Open Date\n" +
			"7001,Synthetic Estate,Probate,TRUE,2026-01-02,2025-01-02\n" +
			"7002,Synthetic Appeal,Probate,MAYBE,,\n" +
			"7003,Synthetic Trust,Probate,FALSE,02/01/2026,\n" +
			"7004,Synthetic Deed,Probate,FALSE,2026-01-02,\n" +
			"7005,Synthetic Open,Probate,FALSE,,\n" +
			"7006,Synthetic No Close Date,Probate,TRUE,,\n"},
		{"7001/Closed.txt", "filed into the closed matter"},
		{"7005/Open.txt", "filed into the created matter"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 5.") ||
		!strings.Contains(first.body, "Documents filed: 2.") || !strings.Contains(first.body, "Skipped: 0.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	for _, want := range []string{
		"has no closing date",
		"Case Closed cell is not TRUE or FALSE",
		"Closed Date is not a YYYY-MM-DD date",
		"has a Closed Date without a closed status",
	} {
		if !strings.Contains(first.body, want) {
			t.Fatalf("import did not report %q: %d %s %s", want, first.code, first.loc, first.body)
		}
	}
	if d.count(`SELECT count(*) FROM matters`) != before+5 {
		t.Fatal("only the case with an unreadable status should be withheld")
	}
	if d.count(`SELECT count(*) FROM core.mycase_matter_mapping WHERE dataset_id = $1`, dataset) != 5 {
		t.Fatal("expected mappings for five cases")
	}

	var status, closedOn string
	if err := d.app.Pool.QueryRow(`SELECT m.status, m.closed_on FROM core.matters m
		JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
		WHERE link.dataset_id = $1 AND link.case_id = '7001'`, dataset).Scan(&status, &closedOn); err != nil {
		t.Fatal(err)
	}
	if status != "closed" || closedOn != "2026-01-02" {
		t.Fatalf("imported lifecycle: status %q, closed on %q", status, closedOn)
	}

	// A linked case reported closed also withholds documents on later uploads.
	second := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date\n7005,Synthetic Open,Probate,TRUE,2026-02-02\n"},
		{"7005/Second.txt", "must not be filed into the existing matter"},
	})
	if second.code != http.StatusOK || !strings.Contains(second.body, "Existing matters reused: 0.") ||
		!strings.Contains(second.body, "Documents filed: 0.") ||
		!strings.Contains(second.body, "the linked Togavsu matter is open") {
		t.Fatalf("linked closed row re-import: %d %s %s", second.code, second.loc, second.body)
	}
	filesOnly := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7005/Third.txt", "must remain unfiled after the closed case was seen"},
	})
	if filesOnly.code != http.StatusOK || !strings.Contains(filesOnly.body, "Documents filed: 0.") {
		t.Fatalf("closed case files-only import: %d %s %s", filesOnly.code, filesOnly.loc, filesOnly.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+5 {
		t.Fatal("the re-import must not create another matter")
	}
}

// The source case's closure state and date freeze with the mapping, the
// same as the other source facts. A different date warns while a different
// closure state conflicts. An identical export still replays after a local edit.
func TestDirectMyCaseImportFreezesSourceClosure(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-frozen-closure"
	const closedRow = "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date,Open Date\n" +
		"7001,Synthetic Estate,Probate,TRUE,2026-01-02,2025-01-02\n"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", closedRow},
		{"7001/Closed.txt", "filed into the closed matter"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 1.") ||
		!strings.Contains(first.body, "Documents filed: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	var closed *bool
	var closedOn string
	if err := d.app.Pool.QueryRow(`SELECT source_closed, source_closed_on FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&closed, &closedOn); err != nil {
		t.Fatal(err)
	}
	if closed == nil || !*closed || closedOn != "2026-01-02" {
		t.Fatalf("frozen closure %v %q: the mapping did not freeze the source lifecycle", closed, closedOn)
	}

	// A local edit to the matter does not change the frozen source facts:
	// the identical export still replays and files its new document.
	if _, err := d.app.Pool.Exec(`UPDATE core.matters SET name = 'Renamed locally' WHERE id = $1`, matter); err != nil {
		t.Fatal(err)
	}
	replay := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", closedRow},
		{"7001/Second.txt", "filed on the replay"},
	})
	if replay.code != http.StatusOK || !strings.Contains(replay.body, "Existing matters reused: 1.") ||
		!strings.Contains(replay.body, "Documents filed: 1.") {
		t.Fatalf("replay after a local edit: %d %s %s", replay.code, replay.loc, replay.body)
	}

	// Different source dates produce a warning and leave the matter unchanged.
	differing := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date,Open Date\n" +
			"7001,Synthetic Estate,Probate,TRUE,2026-06-06,2025-02-02\n"},
		{"7001/Different.txt", "filed even when the dates differ"},
	})
	if differing.code != http.StatusOK || !strings.Contains(differing.body, "The source dates differ") ||
		!strings.Contains(differing.body, "Existing matters reused: 1.") || !strings.Contains(differing.body, "Documents filed: 1.") {
		t.Fatalf("differing dates: %d %s %s", differing.code, differing.loc, differing.body)
	}
	contradiction := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed\n7001,Synthetic Estate,Probate,FALSE\n"},
		{"7001/Open.txt", "cannot file while the closure status contradicts the source"},
	})
	if contradiction.code != http.StatusOK || !strings.Contains(contradiction.body, "The case details differ") ||
		!strings.Contains(contradiction.body, "Documents filed: 0.") {
		t.Fatalf("differing closure state: %d %s %s", contradiction.code, contradiction.loc, contradiction.body)
	}

	omitted := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Open Date\n7001,Synthetic Estate,Probate,2025-01-02\n"},
		{"7001/Omitted.txt", "must not be filed without the frozen closure facts"},
	})
	if omitted.code != http.StatusOK || !strings.Contains(omitted.body, "Documents filed: 0.") {
		t.Fatalf("omitted closure facts: %d %s %s", omitted.code, omitted.loc, omitted.body)
	}

	// The identical export matches the frozen lifecycle again: the case is
	// confirmed and this import's document is filed.
	corrected := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", closedRow},
		{"7001/Third.txt", "filed once the row matches the frozen lifecycle"},
	})
	if corrected.code != http.StatusOK || !strings.Contains(corrected.body, "Existing matters reused: 1.") ||
		!strings.Contains(corrected.body, "Documents filed: 1.") {
		t.Fatalf("confirming import: %d %s %s", corrected.code, corrected.loc, corrected.body)
	}
	var keptOn string
	if err := d.app.Pool.QueryRow(`SELECT source_closed_on FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&keptOn); err != nil {
		t.Fatal(err)
	}
	if keptOn != "2026-01-02" {
		t.Fatalf("frozen closed date %q: the differing row was adopted", keptOn)
	}

	badDate := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date,Open Date\n" +
			"7001,Synthetic Estate,Probate,TRUE,02/01/2026,2025-01-02\n"},
		{"7001/DateWarning.txt", "filed into the matched closed matter"},
	})
	if badDate.code != http.StatusOK || !strings.Contains(badDate.body, "Documents filed: 1.") ||
		!strings.Contains(badDate.body, "Closed Date is not a YYYY-MM-DD date") {
		t.Fatalf("closing-date warning: %d %s %s", badDate.code, badDate.loc, badDate.body)
	}
}

// An explicitly supplied FALSE closure state freezes like TRUE: a later row
// stating the opposite lifecycle contradicts the frozen fact and withholds
// its documents. A row that omits the cell states nothing: it neither
// conflicts with a frozen FALSE nor changes an unblocked mapping. A mapping
// that froze no state is not compared against a stating row.
func TestDirectMyCaseImportDistinguishesOmittedFromFalseClosure(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-false-closure"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed\n" +
			"7001,Synthetic Estate,Probate,FALSE\n" +
			"7002,Synthetic Appeal,Probate,\n"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 2.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var falseState *bool
	var falseOn string
	if err := d.app.Pool.QueryRow(`SELECT source_closed, source_closed_on FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&falseState, &falseOn); err != nil {
		t.Fatal(err)
	}
	if falseState == nil || *falseState || falseOn != "" {
		t.Fatalf("frozen closure %v %q: an explicit FALSE cell must freeze FALSE", falseState, falseOn)
	}
	var omitted *bool
	if err := d.app.Pool.QueryRow(`SELECT source_closed FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7002'`, dataset).Scan(&omitted); err != nil {
		t.Fatal(err)
	}
	if omitted != nil {
		t.Fatalf("frozen closure %v: an omitted cell must freeze nothing", *omitted)
	}

	// 7001's matter is closed locally so the lifecycle conflict below comes
	// from the frozen state, not from the matter's live status.
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	if _, err := d.app.Pool.Exec(`UPDATE core.matters SET status = 'closed', closed_on = '2026-01-02' WHERE id = $1`, matter); err != nil {
		t.Fatal(err)
	}
	todo := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date\n" +
			"7001,Synthetic Estate,Probate,TRUE,2026-01-02\n"},
		{"7001/Closed.txt", "must not be filed while the lifecycle differs"},
	})
	if todo.code != http.StatusOK || !strings.Contains(todo.body, "The case details differ from the linked matter.") ||
		!strings.Contains(todo.body, "Existing matters reused: 0.") || !strings.Contains(todo.body, "Documents filed: 0.") {
		t.Fatalf("contradicting closure row: %d %s %s", todo.code, todo.loc, todo.body)
	}

	// A row restating the frozen FALSE confirms the case and files.
	restated := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed\n" +
			"7001,Synthetic Estate,Probate,FALSE\n"},
		{"7001/Open.txt", "filed once the row matches the frozen lifecycle"},
	})
	if restated.code != http.StatusOK || !strings.Contains(restated.body, "Existing matters reused: 1.") ||
		!strings.Contains(restated.body, "Documents filed: 1.") {
		t.Fatalf("restating import: %d %s %s", restated.code, restated.loc, restated.body)
	}

	// An omitted cell states nothing: it neither conflicts with the frozen
	// FALSE nor withholds documents.
	omitting := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n" +
			"7001,Synthetic Estate,Probate\n"},
		{"7001/Again.txt", "filed although the row omits the lifecycle cell"},
	})
	if omitting.code != http.StatusOK || !strings.Contains(omitting.body, "Existing matters reused: 1.") ||
		!strings.Contains(omitting.body, "Documents filed: 1.") ||
		strings.Contains(omitting.body, "case details differ") {
		t.Fatalf("omitting import: %d %s %s", omitting.code, omitting.loc, omitting.body)
	}

	// 7002 froze no lifecycle state: a later FALSE row is not a comparison.
	stating := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed\n" +
			"7002,Synthetic Appeal,Probate,FALSE\n"},
		{"7002/Letter.txt", "filed although the frozen state is empty"},
	})
	if stating.code != http.StatusOK || !strings.Contains(stating.body, "Existing matters reused: 1.") ||
		!strings.Contains(stating.body, "Documents filed: 1.") {
		t.Fatalf("stating import: %d %s %s", stating.code, stating.loc, stating.body)
	}
}

func TestDirectMyCaseImportFilesClosedMattersWithIncompleteDates(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-closed-timeline"
	before := d.count(`SELECT count(*) FROM matters`)
	r := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area,Case Closed,Closed Date,Open Date\n" +
			"7001,Synthetic Estate,Probate,TRUE,2026-01-02,\n" +
			"7002,Synthetic Appeal,Probate,TRUE,2020-01-02,2021-01-02\n" +
			"7003,Synthetic Trust,Probate,FALSE,,2026-01-02\n"},
		{"7001/Closed.txt", "filed into the closed matter"},
		{"7002/Closed.txt", "filed into the closed matter"},
		{"7003/Open.txt", "filed into the open matter"},
	})
	if r.code != http.StatusOK || !strings.Contains(r.body, "Matters created: 3.") ||
		!strings.Contains(r.body, "Documents filed: 3.") || !strings.Contains(r.body, "Skipped: 0.") {
		t.Fatalf("import: %d %s %s", r.code, r.loc, r.body)
	}
	if !strings.Contains(r.body, "before its Open Date") {
		t.Fatalf("import did not report the reversed date: %s", r.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+3 {
		t.Fatal("all cases must be created regardless of dates")
	}
	for _, want := range []struct{ id, opened, closed string }{
		{"7001", "", "2026-01-02"},
		{"7002", "2021-01-02", ""},
	} {
		var state, opened, closed string
		if err := d.app.Pool.QueryRow(`SELECT m.status, m.opened_on, m.closed_on FROM core.matters m
			JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
			WHERE link.dataset_id = $1 AND link.case_id = $2`, dataset, want.id).Scan(&state, &opened, &closed); err != nil {
			t.Fatal(err)
		}
		if state != "closed" || opened != want.opened || closed != want.closed {
			t.Fatalf("case %s: status %q, opening date %q, closing date %q", want.id, state, opened, closed)
		}
	}
	var status string
	if err := d.app.Pool.QueryRow(`SELECT m.status FROM core.matters m
		JOIN core.mycase_matter_mapping link ON link.matter_id = m.id
		WHERE link.dataset_id = $1 AND link.case_id = '7003'`, dataset).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "open" {
		t.Fatalf("sibling matter status %q", status)
	}
}

// The case_conflict transition is audited in the same transaction as the
// flag: the TRUE set and the FALSE clear each leave one row carrying the
// import's actor and the old and new flag values.
func TestDirectMyCaseImportAuditsCaseConflictTransitions(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-conflict-audit"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}
	var actor string
	if err := d.app.Pool.QueryRow(`SELECT actor_id FROM core.audit_log
		WHERE entity = 'mycase_matter_mapping' AND field = 'source_mapping' AND entity_id = $1`, matter).Scan(&actor); err != nil {
		t.Fatal(err)
	}
	if actor == "" {
		t.Fatal("the source mapping audit carries no actor")
	}
	conflict := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Unrelated Case,Probate\n"},
	})
	if conflict.code != http.StatusOK || !strings.Contains(conflict.body, "The case details differ") {
		t.Fatalf("conflicting import: %d %s %s", conflict.code, conflict.loc, conflict.body)
	}
	corrected := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
	})
	if corrected.code != http.StatusOK || !strings.Contains(corrected.body, "Existing matters reused: 1.") {
		t.Fatalf("correcting import: %d %s %s", corrected.code, corrected.loc, corrected.body)
	}
	var flag bool
	if err := d.app.Pool.QueryRow(`SELECT case_conflict FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&flag); err != nil {
		t.Fatal(err)
	}
	if flag {
		t.Fatal("the correcting import did not clear the conflict")
	}
	rows, err := d.app.Pool.Query(`SELECT old_value, new_value, actor_id FROM core.audit_log
		WHERE entity = 'mycase_matter_mapping' AND field = 'case_conflict' AND entity_id = $1`, matter)
	if err != nil {
		t.Fatal(err)
	}
	var set, clear int
	for rows.Next() {
		var old, newValue, rowActor string
		if err := rows.Scan(&old, &newValue, &rowActor); err != nil {
			_ = rows.Close()
			t.Fatal(err)
		}
		if rowActor != actor {
			t.Errorf("case_conflict audit actor %q: the transition must carry the import's actor %q", rowActor, actor)
		}
		switch old + "->" + newValue {
		case "false->true":
			set++
		case "true->false":
			clear++
		default:
			t.Errorf("case_conflict audit row %q -> %q", old, newValue)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		t.Fatal(err)
	}
	_ = rows.Close()
	if set != 1 || clear != 1 {
		t.Fatalf("case_conflict audit rows: %d set, %d clear", set, clear)
	}
}

// Two overlapping uploads of one dataset serialize across both phases: while
// the first upload is between its matter transaction and its filing loop, a
// second upload of the same dataset waits on the dataset's advisory lock and
// cannot persist a conflict in between. The first upload's filing decision
// then matches the state it read; the second decides under the state the
// first left behind.
func TestDirectMyCaseImportSerializesOverlappingDatasetUploads(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-overlap"
	first := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Synthetic Estate,Probate\n"},
		{"7001/Letter.txt", "first synthetic original"},
	})
	if first.code != http.StatusOK || !strings.Contains(first.body, "Documents filed: 1.") {
		t.Fatalf("import: %d %s %s", first.code, first.loc, first.body)
	}
	var matter string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&matter); err != nil {
		t.Fatal(err)
	}

	between := make(chan struct{})
	release := make(chan struct{})
	queued := make(chan bool, 1)
	var once sync.Once
	myCaseBetweenPhases = func(ctx context.Context, _ string) {
		once.Do(func() {
			close(between)
			<-release
			// Wait for the second upload to queue on the dataset lock. The
			// bounded wait keeps a missing lock a test failure, not a hang.
			ok := false
			for range 500 {
				var waiting int
				if err := d.app.Pool.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted`).Scan(&waiting); err != nil {
					break
				}
				if waiting > 0 {
					ok = true
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			queued <- ok
		})
	}
	t.Cleanup(func() { myCaseBetweenPhases = nil })

	aDone := make(chan resp, 1)
	go func() {
		aDone <- postMyCaseBundle(t, d, dataset, [][2]string{
			{"7001/Second.txt", "second synthetic original"},
		})
	}()
	select {
	case <-between:
		// The first upload's matter transaction has committed and it still
		// holds the dataset lock, between its two phases.
	case r := <-aDone:
		t.Fatalf("the first upload finished before its phase boundary: %d %s %s", r.code, r.loc, r.body)
	case <-time.After(30 * time.Second):
		t.Fatal("the first upload never reached its phase boundary")
	}
	bDone := make(chan resp, 1)
	go func() {
		bDone <- postMyCaseBundle(t, d, dataset, [][2]string{
			{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Unrelated Case,Probate\n"},
			{"7001/Unrelated.txt", "must not be filed into the existing matter"},
		})
	}()
	close(release)
	a := <-aDone
	if a.code != http.StatusOK || !strings.Contains(a.body, "Documents filed: 1.") {
		t.Fatalf("first upload: %d %s %s", a.code, a.loc, a.body)
	}
	if !<-queued {
		t.Fatal("the second upload never queued on the dataset lock while the first held it between its phases")
	}
	b := <-bDone
	if b.code != http.StatusOK || !strings.Contains(b.body, "The case details differ") || !strings.Contains(b.body, "Skipped: 1.") {
		t.Fatalf("second upload: %d %s %s", b.code, b.loc, b.body)
	}
	var flag bool
	if err := d.app.Pool.QueryRow(`SELECT case_conflict FROM core.mycase_matter_mapping WHERE dataset_id = $1 AND case_id = '7001'`, dataset).Scan(&flag); err != nil {
		t.Fatal(err)
	}
	if !flag {
		t.Fatal("the conflicting second upload did not persist the conflict")
	}
	if got := d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter); got != 2 {
		t.Fatalf("files on the matter: %d, want the seeded original and the first upload's document only", got)
	}
	if n := d.count(`SELECT count(*) FROM core.portable_document_provenance WHERE matter_id = $1 AND display_name = 'Unrelated.txt'`, matter); n != 0 {
		t.Fatal("the conflicting second upload filed its document")
	}
}

func postMyCaseBundle(t *testing.T, d *docs, dataset string, members [][2]string) resp {
	t.Helper()
	var archive bytes.Buffer
	z := zip.NewWriter(&archive)
	for _, member := range members {
		part, err := z.Create(member[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(member[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("csrf", d.admin.csrf); err != nil {
		t.Fatal(err)
	}
	if err := form.WriteField("source_dataset_id", dataset); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("archive", "mycase.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(archive.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return d.admin.raw("POST", dashboard.MyCaseImportPath, body.Bytes(), "Content-Type", form.FormDataContentType(), "X-CSRF-Token", "")
}
