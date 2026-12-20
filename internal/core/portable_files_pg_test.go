package core

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
)

// TestPortableMyCaseBundleFilesIntoCreatedMatter drives the ordinary admin
// path through the running core with synthetic data: a MyCase documents
// bundle that carries the native cases export is uploaded, its source
// evidence is confirmed, and one files post creates the case's matter, links
// it by MyCase ID, and files the document at the root of that matter. The
// post carries only the csrf token and the intent: no matter or file is
// approved one at a time. A second post creates and files nothing more.
func TestPortableMyCaseBundleFilesIntoCreatedMatter(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const (
		dataset = "synthetic-bundle-dataset"
		title   = "Synthetic Joined Estate"
		body    = "synthetic joined letter"
	)
	// The fixture's practice area is named "Probate". The document sits in a
	// sub-folder of its case folder; folders below the case are not recreated.
	bundle := myCaseBundleZip(t, [][2]string{
		{"cases.csv", "Case/Matter Name,Practice Area,MyCase ID\n" + title + ",Probate,7001\nSynthetic Unmappable,Probate,case with spaces\n"},
		{"7001/Correspondence/Letter.txt", body},
	})
	matters := func() int { return d.count(`SELECT count(*) FROM matters`) }
	allFiles := func() int { return d.count(`SELECT count(*) FROM files`) }
	beforeMatters, beforeFiles := matters(), allFiles()

	upload, contentType := myCaseBundleUpload(t, d.admin.csrf, dataset, bundle)
	staged := d.admin.raw("POST", dashboard.PortableReviewPath, upload, "Content-Type", contentType, "X-CSRF-Token", "")
	if staged.code != http.StatusSeeOther || !strings.Contains(staged.loc, url.QueryEscape("Archive staged for review.")) {
		t.Fatalf("stage %d %s %s", staged.code, staged.loc, staged.body)
	}
	job := strings.Trim(strings.TrimPrefix(strings.Split(staged.loc, "?")[0], dashboard.PortableReviewPath), "/")
	if !validReviewJob(job) {
		t.Fatalf("job %q", job)
	}
	intake := sourceIntakeForm()
	intake.Set("csrf", d.admin.csrf)
	intake.Set("source_system", "mycase")
	intake.Set("dataset_id", dataset)
	for _, step := range []struct {
		path, notice string
		form         url.Values
	}{
		{sourcePath(job), "Independent evidence saved.", intake},
		{reviewPath(job), "Evidence review recorded.", sourceRevisionForm(d.admin.csrf, reviewRevision)},
		{confirmPath(job), "Source evidence confirmed.", sourceRevisionForm(d.admin.csrf, reviewRevision)},
	} {
		rec := d.admin.do("POST", step.path, step.form, "X-CSRF-Token", "")
		if rec.code != http.StatusSeeOther || !strings.Contains(rec.loc, url.QueryEscape(step.notice)) {
			t.Fatalf("%s: %d %s %s", step.path, rec.code, rec.loc, rec.body)
		}
	}
	if matters() != beforeMatters || allFiles() != beforeFiles {
		t.Fatal("staging or evidence confirmation wrote a matter or a file")
	}

	filesPath := dashboard.PortableReviewPath + "/" + job + "/files"
	post := url.Values{"csrf": {d.admin.csrf}, "intent": {"import_files"}}
	first := d.admin.do("POST", filesPath, post, "X-CSRF-Token", "")
	if first.code != http.StatusOK || !strings.Contains(first.body, "Matters created: <strong>1</strong>") ||
		!strings.Contains(first.body, "Files placed: <strong>1</strong>. Already placed by an earlier run: <strong>0</strong>. Not placed: <strong>0</strong>.") {
		t.Fatalf("files post %d %s %s", first.code, first.loc, first.body)
	}
	if matters() != beforeMatters+1 || allFiles() != beforeFiles+1 ||
		!strings.Contains(first.body, "matters:case with spaces") {
		t.Fatalf("after the files post matters=%d files=%d: %s", matters(), allFiles(), first.body)
	}
	var matter, area string
	if err := d.app.Pool.QueryRow(`SELECT id, practice_area_id FROM matters WHERE name = $1`, title).Scan(&matter, &area); err != nil {
		t.Fatal(err)
	}
	if area != d.area {
		t.Fatalf("matter practice area %s want %s", area, d.area)
	}
	var linked string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM portable_matter_mapping WHERE source_system = 'mycase' AND dataset_id = $1 AND source_matter_id = 'matters:7001'`, dataset).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != matter {
		t.Fatalf("MyCase ID 7001 links %s, not the created matter %s", linked, matter)
	}
	var fileID, versionID, fileMatter, folder, name, sum string
	if err := d.app.Pool.QueryRow(`SELECT file_id, version_id, matter_id, folder_id, display_name, sha256 FROM portable_document_provenance WHERE dataset_id = $1`, dataset).
		Scan(&fileID, &versionID, &fileMatter, &folder, &name, &sum); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256([]byte(body))
	if fileMatter != matter || folder != "" || name != "Letter.txt" || sum != hex.EncodeToString(want[:]) {
		t.Fatalf("filed at matter=%s folder=%q name=%q sha=%s", fileMatter, folder, name, sum)
	}
	if d.count(`SELECT count(*) FROM files WHERE id = $1 AND matter_id = $2`, fileID, matter) != 1 {
		t.Fatal("the file is not on the created matter")
	}
	if code, got := d.download(d.admin, fileID, versionID); code != http.StatusOK || string(got) != body {
		t.Fatalf("download %d %q", code, got)
	}

	again := d.admin.do("POST", filesPath, post, "X-CSRF-Token", "")
	if again.code != http.StatusOK || strings.Contains(again.body, `name="link.matters:7001"`) ||
		!strings.Contains(again.body, "Matters created: <strong>0</strong>. Already linked by an earlier run or upload: <strong>1</strong>.") ||
		!strings.Contains(again.body, "Files placed: <strong>0</strong>. Already placed by an earlier run: <strong>1</strong>. Not placed: <strong>0</strong>.") {
		t.Fatalf("repeat files post %d %s", again.code, again.body)
	}
	if matters() != beforeMatters+1 || allFiles() != beforeFiles+1 ||
		d.count(`SELECT count(*) FROM portable_matter_mapping WHERE dataset_id = $1`, dataset) != 1 ||
		d.count(`SELECT count(*) FROM portable_document_provenance WHERE dataset_id = $1`, dataset) != 1 {
		t.Fatal("the repeated post wrote another matter, link, or file")
	}
	if d.count(`SELECT count(*) FROM audit_log WHERE entity = 'portable_matter_mapping' AND entity_id = $1 AND field = 'source_mapping'`, matter) != 1 {
		t.Fatal("the mapping must be audited once across the initial import and retry")
	}
}

// myCaseBundleZip builds a synthetic MyCase documents bundle from member
// path and contents pairs, in order.
func myCaseBundleZip(t *testing.T, members [][2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, member := range members {
		part, err := w.Create(member[0])
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(member[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// myCaseBundleUpload is the review screen's upload form for a MyCase
// documents bundle.
func myCaseBundleUpload(t *testing.T, csrf, dataset string, bundle []byte) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for _, field := range [][2]string{{"csrf", csrf}, {"source_format", "mycase_documents"}, {"source_dataset_id", dataset}} {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreateFormFile("archive", "synthetic-bundle.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(bundle); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), writer.FormDataContentType()
}
