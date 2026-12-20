package core

import (
	"archive/zip"
	"bytes"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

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
	again := postMyCaseBundle(t, d, dataset, [][2]string{
		{"7001/Correspondence/Letter.txt", "first synthetic original"},
		{"7001/Second.txt", "second synthetic original"},
		{"7002/NoMapping.txt", "unmatched synthetic original"},
	})
	if again.code != http.StatusOK || !strings.Contains(again.body, "Documents filed: 1. Already filed: 1. Skipped: 1.") {
		t.Fatalf("split import: %d %s %s", again.code, again.loc, again.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != before+1 ||
		d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 2 {
		t.Fatal("the split import must reuse the matter and add only the new matched file")
	}

	conflict := postMyCaseBundle(t, d, dataset, [][2]string{
		{"cases.csv", "MyCase ID,Case/Matter Name,Practice Area\n7001,Unrelated Case,Probate\n"},
		{"7001/Unrelated.txt", "must not be filed into the existing matter"},
	})
	if conflict.code != http.StatusOK || !strings.Contains(conflict.body, "The case details differ from the linked matter.") ||
		d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 2 {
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
