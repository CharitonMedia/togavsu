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
