package core

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
	"github.com/CharitonMedia/togavsu/internal/portableimport"
	"github.com/CharitonMedia/togavsu/internal/portablemycase"
)

func TestPortableFilesPreservesMatterStagingDecisions(t *testing.T) {
	rows := []portabledocuments.StagedMatter{
		{SourceID: "ready"},
		{SourceID: "mycase-client", ClientUnavailable: true},
		{SourceID: "malformed", ClientUnavailable: true},
		{SourceID: "other-hold", ClientUnavailable: true},
		{SourceID: "missing"},
	}
	preview := portableimport.Preview{
		ClaimedSourceSystem: "mycase",
		Records: []portableimport.StagedRecord{
			{Identity: portableimport.Identity{Entity: "matters", SourceID: "ready"}, Disposition: "inserted"},
			{Identity: portableimport.Identity{Entity: "matters", SourceID: "mycase-client"}, Disposition: "held"},
			{Identity: portableimport.Identity{Entity: "matters", SourceID: "malformed"}, Disposition: "held"},
			{Identity: portableimport.Identity{Entity: "matters", SourceID: "other-hold"}, Disposition: "held"},
		},
		Findings: []portableimport.Finding{
			{Entity: "matters", SourceID: "mycase-client", Code: "withheld_required_reference"},
			{Entity: "matters", SourceID: "malformed", Code: "malformed_record"},
			{Entity: "matters", SourceID: "other-hold", Code: "withheld_required_reference"},
			{Entity: "matters", SourceID: "other-hold", Code: "unsupported_field"},
		},
	}
	for _, system := range []string{"mycase", "other"} {
		holds := applyMatterStaging(rows, preview, system)
		eligible := matterLinkSources(rows, holds)
		for _, row := range rows {
			wantRejected := row.SourceID != "ready" && (row.SourceID != "mycase-client" || system != "mycase")
			if row.Rejected != wantRejected {
				t.Errorf("%s matter %s: rejected = %t, want %t", system, row.SourceID, row.Rejected, wantRejected)
			}
			if _, canLink := eligible[row.SourceID]; canLink == wantRejected {
				t.Errorf("%s matter %s: link eligible = %t, want %t", system, row.SourceID, canLink, !wantRejected)
			}
		}
	}
}

// A link the administrator asks for and that is refused keeps that case out
// of the whole run, and only that case. Upload one files case 7001 into the
// matter it creates. Upload two of the same dataset asks to move 7001 to
// another matter, which conflicts with the stored link, and to link 7002 to a
// matter that does not exist. 7001's new file is not filed into its stored
// matter, 7002 gets no new matter, and 7003 is created and filed as usual.
// Synthetic data only.
func TestPortableFilesRefusedLinksExcludeOnlyTheirCases(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-refused-links"
	first := stageConfirmedUpload(t, d, "mycase_documents", dataset, myCaseBundleZip(t, [][2]string{
		{"cases.csv", "Case/Matter Name,Practice Area,MyCase ID\nSynthetic Linked Estate,Probate,7001\n"},
		{"7001/First.txt", "synthetic first letter"},
	}))
	if rec := postMatterFiles(d, first, nil); rec.code != http.StatusOK || !strings.Contains(rec.body, "Files placed: <strong>1</strong>") {
		t.Fatalf("first upload %d %s %s", rec.code, rec.loc, rec.body)
	}
	var stored string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM portable_matter_mapping WHERE dataset_id = $1 AND source_matter_id = 'matters:7001'`, dataset).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	other, _ := d.matter("Synthetic Other Matter", "other-client@firm.example", nil)
	missing := "019b0000-0000-7000-8000-000000000001"
	matters := func() int { return d.count(`SELECT count(*) FROM matters`) }
	onStored := func() int { return d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, stored) }
	beforeMatters, beforeStored := matters(), onStored()

	second := stageConfirmedUpload(t, d, "mycase_documents", dataset, myCaseBundleZip(t, [][2]string{
		{"cases.csv", "Case/Matter Name,Practice Area,MyCase ID\nSynthetic Linked Estate,Probate,7001\nSynthetic Refused New,Probate,7002\nSynthetic Kept,Probate,7003\n"},
		{"7001/Second.txt", "synthetic second letter"},
		{"7002/Refused.txt", "synthetic refused letter"},
		{"7003/Kept.txt", "synthetic kept letter"},
	}))
	rec := postMatterFiles(d, second, url.Values{"link.matters:7001": {other}, "link.matters:7002": {missing}})
	if rec.code != http.StatusOK || !strings.Contains(rec.body, "Matter links saved: <strong>0</strong>. Not saved: <strong>2</strong>.") ||
		!strings.Contains(rec.body, "Matters created: <strong>1</strong>") ||
		!strings.Contains(rec.body, "Files placed: <strong>1</strong>. Already placed by an earlier run: <strong>0</strong>. Not placed: <strong>2</strong>.") ||
		strings.Count(rec.body, "The matter link you asked for in this run was not saved") != 2 {
		t.Fatalf("refused links %d %s", rec.code, rec.body)
	}
	if onStored() != beforeStored || d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, other) != 0 {
		t.Fatal("a case whose link change was refused was filed into its stored or requested matter")
	}
	if matters() != beforeMatters+1 || d.count(`SELECT count(*) FROM portable_matter_mapping WHERE dataset_id = $1 AND source_matter_id = 'matters:7002'`, dataset) != 0 {
		t.Fatal("a case whose link was refused got a new matter")
	}
	var kept string
	if err := d.app.Pool.QueryRow(`SELECT matter_id FROM portable_matter_mapping WHERE dataset_id = $1 AND source_matter_id = 'matters:7003'`, dataset).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, kept) != 1 {
		t.Fatal("the unaffected case was not filed")
	}
	if d.count(`SELECT count(*) FROM portable_matter_mapping WHERE dataset_id = $1 AND source_matter_id = 'matters:7001' AND matter_id = $2`, dataset, stored) != 1 {
		t.Fatal("the stored link changed")
	}
}

// An archive whose file version declares a digest its original does not
// have, with every checksum consistent, stages with a held finding and its
// evidence can be confirmed. The matter and file step refuses it before any
// write: no matter, mapping, or file, although its matters stream stages a
// case with a name and an exact practice area. Synthetic data only.
func TestPortableFilesIntegrityPreflightWritesNothing(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-integrity"
	bundle := myCaseBundleZip(t, [][2]string{
		{"cases.csv", "Case/Matter Name,Practice Area,MyCase ID\nSynthetic Held Estate,Probate,7101\n"},
		{"7101/Letter.txt", "synthetic held letter"},
	})
	sum := sha256.Sum256(bundle)
	archive, report, err := portablemycase.PreviewDocumentsBundle(context.Background(), bytes.NewReader(bundle), int64(len(bundle)), 1<<20, portablemycase.PreviewMeta{
		System: "mycase", DatasetID: dataset, ExportID: "synthetic-export", ApplicationVersion: "synthetic",
		CreatedAt: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), SourceUploadSHA256: hex.EncodeToString(sum[:]),
	})
	if err != nil || archive == nil {
		t.Fatalf("convert %v %+v", err, report.Gaps)
	}
	other := sha256.Sum256([]byte("synthetic other bytes"))
	held := rewriteArchiveMember(t, archive, "data/file_versions.jsonl", func(body []byte) []byte {
		line := string(body)
		start := strings.Index(line, `"sha256":"`) + len(`"sha256":"`)
		return []byte(line[:start] + hex.EncodeToString(other[:]) + line[start+len(other)*2:])
	})
	job := stageConfirmedUpload(t, d, "portable_zip", dataset, held)
	matters, files := d.count(`SELECT count(*) FROM matters`), d.count(`SELECT count(*) FROM files`)
	rec := postMatterFiles(d, job, nil)
	if rec.code != http.StatusSeeOther || !strings.Contains(rec.loc, url.QueryEscape(dashboard.PortableFilesRejected)) {
		t.Fatalf("held archive %d %s %s", rec.code, rec.loc, rec.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != matters || d.count(`SELECT count(*) FROM files`) != files ||
		d.count(`SELECT count(*) FROM portable_matter_mapping WHERE dataset_id = $1`, dataset) != 0 {
		t.Fatal("a refused archive left a matter, mapping, or file behind")
	}

	// The document validator can verify these bytes, but staging refuses
	// the conflicting legacy metadata on an otherwise canonical version.
	malformed := rewriteArchiveMember(t, archive, "data/file_versions.jsonl", func(body []byte) []byte {
		return bytes.Replace(body, []byte(`"size_bytes":`), []byte(`"size":0,"size_bytes":`), 1)
	})
	job = stageConfirmedUpload(t, d, "portable_zip", dataset, malformed)
	rec = postMatterFiles(d, job, nil)
	if rec.code != http.StatusOK ||
		!strings.Contains(rec.body, "Files placed: <strong>0</strong>. Already placed by an earlier run: <strong>0</strong>. Not placed: <strong>1</strong>.") ||
		d.count(`SELECT count(*) FROM files`) != files {
		t.Fatalf("held version was not preserved: %d %s %s", rec.code, rec.loc, rec.body)
	}
}

func TestPortableFilesPreflightChecksOrphansWithoutFilesStream(t *testing.T) {
	archive := syntheticArchive(t)
	if _, hasFiles, err := preflightMatterFiles(context.Background(), archive); err != nil || hasFiles {
		t.Fatalf("ordinary archive without files: hasFiles=%t, err=%v", hasFiles, err)
	}
	orphan := rewriteArchiveMember(t, archive, "documents/file-1/version-1/original", func([]byte) []byte {
		return []byte("synthetic orphan")
	})
	if hasFiles, hasDocuments, err := archiveDocumentContents(bytes.NewReader(orphan), int64(len(orphan))); err != nil || hasFiles || !hasDocuments {
		t.Fatalf("orphan fixture: hasFiles=%t, hasDocuments=%t, err=%v", hasFiles, hasDocuments, err)
	}
	if _, _, err := preflightMatterFiles(context.Background(), orphan); err == nil {
		t.Fatal("orphaned document bytes passed preflight")
	}
}

func TestPortableFilesLinksCasesBeforeTheirDocumentsArrive(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-cases-before-files"
	matter, _ := d.matter("Synthetic Existing Matter", "case-client@firm.example", nil)
	before := d.count(`SELECT count(*) FROM matters`)
	job := stageConfirmedUpload(t, d, "mycase_cases", dataset,
		[]byte("Case/Matter Name,Practice Area,MyCase ID\nSynthetic Existing Matter,Probate,7401\n"))
	page := d.admin.do("GET", dashboard.PortableReviewPath+"/"+job, nil)
	if page.code != http.StatusOK || !strings.Contains(page.body, `name="link.matters:7401"`) {
		t.Fatalf("cases-only link offer: %d %s", page.code, page.body)
	}
	rec := postMatterFiles(d, job, url.Values{"link.matters:7401": {matter}})
	if rec.code != http.StatusOK || d.count(`SELECT count(*) FROM matters`) != before ||
		d.count(`SELECT count(*) FROM portable_matter_mapping WHERE dataset_id = $1 AND source_matter_id = 'matters:7401' AND matter_id = $2`, dataset, matter) != 1 {
		t.Fatalf("cases-only link: %d %s", rec.code, rec.body)
	}
	bundle := stageConfirmedUpload(t, d, "mycase_documents", dataset, myCaseBundleZip(t, [][2]string{
		{"cases.csv", "Case/Matter Name,Practice Area,MyCase ID\n,Probate,7401\n"},
		{"7401/Letter.txt", "synthetic linked original"},
	}))
	rec = postMatterFiles(d, bundle, nil)
	if rec.code != http.StatusOK || d.count(`SELECT count(*) FROM matters`) != before ||
		d.count(`SELECT count(*) FROM files WHERE matter_id = $1`, matter) != 1 {
		t.Fatalf("documents for linked case with missing title: %d %s", rec.code, rec.body)
	}
}

// Uploading the same case again is a new archive with a new digest. A dataset
// ID with inner spaces stages, confirms, and imports under that same ID. The
// second upload carries the case in a folder named by title through the
// folder list instead of by MyCase ID; the file below the case folder is the
// same source file, so the step replays it and writes nothing. The stored
// archive digest stays the first upload's. Synthetic data only.
func TestPortableMyCaseReuploadReplaysUnderASpacedDataset(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "Synthetic Firm Export"
	first := stageConfirmedUpload(t, d, "mycase_documents", dataset, myCaseBundleZip(t, [][2]string{
		{"cases.csv", "Case/Matter Name,Practice Area,MyCase ID\nSynthetic Spaced Estate,Probate,7201\n"},
		{"7201/Correspondence/Letter.txt", "synthetic spaced letter"},
	}))
	if rec := postMatterFiles(d, first, nil); rec.code != http.StatusOK || !strings.Contains(rec.body, "Files placed: <strong>1</strong>. Already placed by an earlier run: <strong>0</strong>. Not placed: <strong>0</strong>.") {
		t.Fatalf("first upload %d %s %s", rec.code, rec.loc, rec.body)
	}
	var archive string
	if err := d.app.Pool.QueryRow(`SELECT archive_sha256 FROM portable_document_provenance WHERE dataset_id = $1`, dataset).Scan(&archive); err != nil {
		t.Fatal(err)
	}
	matters, files := d.count(`SELECT count(*) FROM matters`), d.count(`SELECT count(*) FROM files`)

	second := stageConfirmedUpload(t, d, "mycase_documents", dataset, myCaseBundleZip(t, [][2]string{
		{"togavsu-case-folders.csv", "MyCase ID,Folder\n7201,Synthetic Spaced Estate\n"},
		{"Synthetic Spaced Estate/Correspondence/Letter.txt", "synthetic spaced letter"},
	}))
	rec := postMatterFiles(d, second, nil)
	if rec.code != http.StatusOK || !strings.Contains(rec.body, "Files placed: <strong>0</strong>. Already placed by an earlier run: <strong>1</strong>. Not placed: <strong>0</strong>.") {
		t.Fatalf("second upload %d %s", rec.code, rec.body)
	}
	var kept string
	if err := d.app.Pool.QueryRow(`SELECT archive_sha256 FROM portable_document_provenance WHERE dataset_id = $1`, dataset).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if kept != archive || d.count(`SELECT count(*) FROM matters`) != matters || d.count(`SELECT count(*) FROM files`) != files {
		t.Fatal("the second upload wrote a matter or file, or rewrote provenance")
	}
}

// Evidence superseded after confirmation stops the step under the evidence
// and scope exclusion, before any write. Synthetic data only.
func TestPortableFilesRefuseSupersededEvidence(t *testing.T) {
	d := newDocs(t, func(c *Config) { c.NoBackground = true })
	const dataset = "synthetic-superseded"
	job := stageConfirmedUpload(t, d, "mycase_documents", dataset, myCaseBundleZip(t, [][2]string{
		{"cases.csv", "Case/Matter Name,Practice Area,MyCase ID\nSynthetic Superseded Estate,Probate,7301\n"},
		{"7301/Letter.txt", "synthetic superseded letter"},
	}))
	repo := d.app.PortableStaging()
	if err := repo.SaveEvidence(context.Background(), portableimport.Evidence{
		FirmID: repo.InstallationID(), Reference: uploadEvidenceRef(job), Revision: "rev-2",
		Namespace: reviewNamespace, SourceSystem: "mycase", DatasetID: dataset,
	}); err != nil {
		t.Fatal(err)
	}
	matters, files := d.count(`SELECT count(*) FROM matters`), d.count(`SELECT count(*) FROM files`)
	rec := postMatterFiles(d, job, nil)
	if rec.code != http.StatusSeeOther || !strings.Contains(rec.loc, url.QueryEscape(dashboard.PortableFilesUnconfirmed)) {
		t.Fatalf("superseded evidence %d %s %s", rec.code, rec.loc, rec.body)
	}
	if d.count(`SELECT count(*) FROM matters`) != matters || d.count(`SELECT count(*) FROM files`) != files ||
		d.count(`SELECT count(*) FROM portable_matter_mapping WHERE dataset_id = $1`, dataset) != 0 {
		t.Fatal("superseded evidence wrote a matter, mapping, or file")
	}
}

// uploadEvidenceRef gives each upload its own evidence reference.
func uploadEvidenceRef(job string) string {
	return "evidence-" + job
}

// stageConfirmedUpload uploads archive in format under dataset, then saves,
// reviews, and confirms its source evidence, and returns the job.
func stageConfirmedUpload(t *testing.T, d *docs, format, dataset string, archive []byte) string {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for _, field := range [][2]string{{"csrf", d.admin.csrf}, {"source_format", format}, {"source_dataset_id", dataset}} {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			t.Fatal(err)
		}
	}
	part, err := writer.CreateFormFile("archive", "synthetic-upload.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(archive); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	staged := d.admin.raw("POST", dashboard.PortableReviewPath, buf.Bytes(), "Content-Type", writer.FormDataContentType(), "X-CSRF-Token", "")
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
	intake.Set("evidence_reference", uploadEvidenceRef(job))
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
	return job
}

// postMatterFiles posts the matter and file step for job with extra fields.
func postMatterFiles(d *docs, job string, extra url.Values) resp {
	form := url.Values{"csrf": {d.admin.csrf}, "intent": {"import_files"}}
	for key, values := range extra {
		form[key] = values
	}
	return d.admin.do("POST", dashboard.PortableReviewPath+"/"+job+"/files", form, "X-CSRF-Token", "")
}

// rewriteArchiveMember returns archive with name's bytes changed by change
// and checksums.sha256 recomputed, so every checksum stays consistent.
func rewriteArchiveMember(t *testing.T, archive []byte, name string, change func([]byte) []byte) []byte {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatal(err)
	}
	members := map[string][]byte{}
	headers := map[string]zip.FileHeader{}
	for _, member := range reader.File {
		opened, err := member.Open()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(opened)
		if closeErr := opened.Close(); err != nil || closeErr != nil {
			t.Fatal(err, closeErr)
		}
		members[member.Name] = body
		headers[member.Name] = member.FileHeader
	}
	members[name] = change(members[name])
	names := make([]string, 0, len(members))
	var checksums strings.Builder
	for member := range members {
		if member != "checksums.sha256" {
			names = append(names, member)
		}
	}
	sort.Strings(names)
	for _, member := range names {
		fmt.Fprintf(&checksums, "%x  %s\n", sha256.Sum256(members[member]), member)
	}
	members["checksums.sha256"] = []byte(checksums.String())
	names = append(names, "checksums.sha256")
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	for _, member := range names {
		header := headers[member]
		fresh := zip.FileHeader{Name: member, Method: header.Method, Modified: header.Modified}
		part, err := writer.CreateHeader(&fresh)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(members[member]); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
