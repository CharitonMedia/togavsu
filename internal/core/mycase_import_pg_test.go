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
