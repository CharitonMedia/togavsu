package doctender

import (
	"errors"
	"image/color"
	"io"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/files"
)

// workFor rebuilds the published file's work as runFile holds it after publish.
func (e *env) workFor(f files.FileView, kind string) *work {
	e.t.Helper()
	j := e.jobFor(f.ID)
	cur := e.get(e.system, f.ID)
	v, err := e.files.Version(e.ctx, e.system, f.ID, *cur.CurrentVersionID)
	if err != nil {
		e.t.Fatal(err)
	}
	m, err := e.svc.d.Matters.Matter(e.ctx, *cur.MatterID)
	if err != nil {
		e.t.Fatal(err)
	}
	return &work{job: &j, file: cur, version: v, kind: kind, matter: m}
}

// derivedOf lists a recording's derived documents by role, with their PDF text.
func (e *env) derivedOf(parent files.FileView) map[string]files.FileView {
	e.t.Helper()
	links, err := e.files.Links(e.ctx, e.attorney, parent.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[string]files.FileView{}
	for _, l := range links {
		if l.Relationship != derivedLink || l.ToFileID != parent.ID {
			e.t.Fatalf("unexpected link %+v", l)
		}
		f := e.get(e.attorney, l.FromFileID)
		vs, err := e.files.Versions(e.ctx, e.attorney, f.ID)
		if err != nil {
			e.t.Fatal(err)
		}
		role := strings.TrimPrefix(vs[0].Note, "doc-tender ")
		if _, dup := out[role]; dup {
			e.t.Fatalf("two %s documents", role)
		}
		out[role] = f
	}
	return out
}

// pdfTextOf downloads a file as the attorney and reads its PDF text.
func (e *env) pdfTextOf(f files.FileView) string {
	e.t.Helper()
	dl, err := e.files.OpenVersion(e.ctx, e.attorney, f.ID, *f.CurrentVersionID, false)
	if err != nil {
		e.t.Fatalf("%s is not downloadable: %v", f.Name, err)
	}
	data, err := io.ReadAll(dl.Body)
	_ = dl.Close()
	if err != nil {
		e.t.Fatal(err)
	}
	doc, err := parsePDF(data)
	if err != nil {
		e.t.Fatalf("%s does not parse: %v", f.Name, err)
	}
	var b strings.Builder
	for k := 0; k < doc.pageCount(); k++ {
		text, err := doc.pageText(k)
		if err != nil {
			e.t.Fatal(err)
		}
		b.WriteString(text + "\n")
	}
	return b.String()
}

func (e *env) versionCount(f files.FileView) int {
	e.t.Helper()
	vs, err := e.files.Versions(e.ctx, e.attorney, f.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	return len(vs)
}

// A video gets a report PDF and a transcript PDF: new files in its matter and folder,
// linked to it, named after it, with their own results. They keep the recording's
// attorney-only setting but are never shared with the client until a person shares
// them, even when the recording is. Doing it again changes nothing; a changed write-up
// saves a new version of the report only.
func TestDeriveVideoMakesReportAndTranscript(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "frames.avi", "video/x-msvideo", framesAVI([]color.RGBA{{255, 0, 0, 255}, {0, 255, 0, 255}, {0, 0, 255, 255}}))
	e.drain()
	if _, err := e.pool.ExecContext(e.ctx, `UPDATE files SET shared_with_client = 1 WHERE id = $1`, string(f.ID)); err != nil {
		t.Fatal(err)
	}
	w := e.workFor(f, typeVideo)
	if err := e.svc.deriveMedia(e.ctx, w); err != nil {
		t.Fatal(err)
	}
	parent := e.get(e.attorney, f.ID)
	docs := e.derivedOf(parent)
	if len(docs) != 2 {
		t.Fatalf("derived %v, want a report and a transcript", docs)
	}
	for role, d := range docs {
		if d.Name != derivedName(parent.Name, role) || d.Extension != "pdf" || d.Source != sourceDocTender {
			t.Fatalf("%s: name %q extension %q source %q", role, d.Name, d.Extension, d.Source)
		}
		if *d.MatterID != *parent.MatterID || (d.FolderID == nil) != (parent.FolderID == nil) || (d.FolderID != nil && *d.FolderID != *parent.FolderID) {
			t.Fatalf("%s: not in the recording's matter and folder", role)
		}
		if !parent.SharedWithClient || d.AttorneyOnly != parent.AttorneyOnly || d.SharedWithClient {
			t.Fatalf("%s: attorney only %v shared %v; recording attorney only %v shared %v", role, d.AttorneyOnly, d.SharedWithClient, parent.AttorneyOnly, parent.SharedWithClient)
		}
		if (parent.CategoryID == nil) != (d.CategoryID == nil) || parent.CategoryID != nil && *d.CategoryID != *parent.CategoryID {
			t.Fatalf("%s: category %v, want the recording's %v", role, d.CategoryID, parent.CategoryID)
		}
		var summary string
		var nameSet bool
		if err := e.pool.QueryRowContext(e.ctx, `SELECT summary, name_set FROM doc_tender_results WHERE file_id = $1`, string(d.ID)).Scan(&summary, &nameSet); err != nil {
			t.Fatalf("%s: no result: %v", role, err)
		}
		if !nameSet || summary == "" {
			t.Fatalf("%s: result summary %q name_set %v", role, summary, nameSet)
		}
		if _, md := e.markdown(e.attorney, d.ID); !strings.Contains(md, d.Name) {
			t.Fatalf("%s: search copy\n%s", role, md)
		}
	}
	report := e.pdfTextOf(docs[roleReport])
	for _, want := range []string{"Video report: " + parent.Name, "Matter: ", "Duration: 0:03", "Frames reviewed: 3", "Prepared by: gpt-6.1-sol",
		"Overview", "A short test video of colored frames, first 0:00: a solid red frame.", "Key moments", "Time | Event | Source",
		"Segment detail (1 frame per second, 2-minute segments)", "0:02: a solid blue frame"} {
		if !strings.Contains(report, want) {
			t.Fatalf("report PDF misses %q:\n%s", want, report)
		}
	}
	transcriptText := e.pdfTextOf(docs[roleTranscript])
	for _, want := range []string{"Transcript of " + parent.Name, "Transcribed by: whisper-test", "[00:00:00] Speaker 1: steady tone"} {
		if !strings.Contains(transcriptText, want) {
			t.Fatalf("transcript PDF misses %q:\n%s", want, transcriptText)
		}
	}
	// The video's own summary is the write-up's Overview.
	if sum, err := e.svc.mediaSummary(e.ctx, w); err != nil || sum != "A short test video of colored frames, first 0:00: a solid red frame." {
		t.Fatalf("summary %q %v", sum, err)
	}
	// Again: nothing new.
	if err := e.svc.deriveMedia(e.ctx, e.workFor(f, typeVideo)); err != nil {
		t.Fatal(err)
	}
	again := e.derivedOf(parent)
	for role, d := range again {
		if d.ID != docs[role].ID || e.versionCount(d) != 1 {
			t.Fatalf("%s was made again", role)
		}
	}
	// A changed write-up (a reprocess) saves a new version of the report alone.
	if _, err := e.pool.ExecContext(e.ctx, `UPDATE doc_tender_units SET text = $1 WHERE job_id = $2 AND unit = $3`,
		"## Overview\n\nA corrected account.\n\n## Key moments\n\nNone.", string(w.job.ID), unitWriteUp); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.deriveMedia(e.ctx, e.workFor(f, typeVideo)); err != nil {
		t.Fatal(err)
	}
	if n := e.versionCount(docs[roleReport]); n != 2 {
		t.Fatalf("report versions %d, want 2", n)
	}
	if n := e.versionCount(docs[roleTranscript]); n != 1 {
		t.Fatalf("transcript versions %d, want 1", n)
	}
	if !strings.Contains(e.pdfTextOf(e.get(e.attorney, docs[roleReport].ID)), "A corrected account.") {
		t.Fatal("the new report version does not carry the new write-up")
	}
}

// Audio and Zoom get the transcript PDF only; a derived document is never a parent.
func TestDeriveAudioAndZoomGetTheTranscriptOnly(t *testing.T) {
	e := newEnv(t)
	audio := e.upload(e.staff, e.open, "call.wav", "audio/wav", toneWAV(onFor(4)))
	zoom := e.uploadFrom(e.staff, e.open, "meeting.avi", "video/x-msvideo", "zoom", framesAVI([]color.RGBA{{255, 0, 0, 255}, {0, 0, 255, 255}}))
	e.drain()
	for _, c := range []struct {
		f    files.FileView
		kind string
	}{{audio, typeAudio}, {zoom, typeVideo}} {
		w := e.workFor(c.f, c.kind)
		if err := e.svc.deriveMedia(e.ctx, w); err != nil {
			t.Fatal(err)
		}
		docs := e.derivedOf(e.get(e.attorney, c.f.ID))
		if len(docs) != 1 || docs[roleTranscript].ID == "" {
			t.Fatalf("%s: derived %v, want the transcript only", c.f.Name, docs)
		}
		text := e.pdfTextOf(docs[roleTranscript])
		if !strings.Contains(text, "[00:00:00] Speaker 1: steady tone") {
			t.Fatalf("%s transcript:\n%s", c.f.Name, text)
		}
		var summary string
		if err := e.pool.QueryRowContext(e.ctx, `SELECT summary FROM doc_tender_results WHERE file_id = $1`, string(docs[roleTranscript].ID)).Scan(&summary); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(summary, "Full time-stamped transcript of ") || !strings.Contains(summary, "(0:00 to ") {
			t.Fatalf("%s summary %q", c.f.Name, summary)
		}
		if sum, err := e.svc.mediaSummary(e.ctx, w); err != nil || sum != "" {
			t.Fatalf("%s: summary %q %v, want the label's", c.f.Name, sum, err)
		}
		// The transcript PDF as a parent makes nothing.
		d := docs[roleTranscript]
		dw := &work{job: w.job, file: d, kind: c.kind, matter: w.matter}
		if err := e.svc.deriveMedia(e.ctx, dw); err != nil {
			t.Fatal(err)
		}
		if links, _ := e.files.Links(e.ctx, e.attorney, d.ID); len(links) != 1 {
			t.Fatalf("a derived document was derived from: %+v", links)
		}
	}
}

// A write-up that failed leaves the report out; the transcript is still made, and
// the video keeps its exception.
func TestDeriveWithoutAWriteUpMakesTheTranscriptOnly(t *testing.T) {
	e := newEnv(t)
	e.set("doctender.retry_schedule", `["0s","0s","0s","0s","0s","0s"]`)
	e.ai.set(func(f *fakeAI) { f.failWriteUp = true })
	f := e.upload(e.staff, e.open, "frames.avi", "video/x-msvideo", framesAVI([]color.RGBA{{255, 0, 0, 255}}))
	e.drain()
	w := e.workFor(f, typeVideo)
	if err := e.svc.deriveMedia(e.ctx, w); err != nil {
		t.Fatal(err)
	}
	docs := e.derivedOf(e.get(e.attorney, f.ID))
	if len(docs) != 1 || docs[roleTranscript].ID == "" {
		t.Fatalf("derived %v, want the transcript only", docs)
	}
	if sum, err := e.svc.mediaSummary(e.ctx, w); err != nil || sum != "" {
		t.Fatalf("summary %q %v", sum, err)
	}
}

// A derived document that cannot be made opens an extraction_failed item on the
// recording, which stays listed and downloadable.
func TestDerivedFailureIsAnException(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "call.wav", "audio/wav", toneWAV(onFor(2)))
	e.drain()
	w := e.workFor(f, typeAudio)
	if err := e.svc.derivedFailed(e.ctx, w, roleTranscript, errors.New("the store is full")); err != nil {
		t.Fatal(err)
	}
	ex := e.openExceptions(f.ID)
	if len(ex) != 1 || ex[0].Kind != "extraction_failed" || !strings.Contains(ex[0].Detail, "the transcript PDF could not be made: the store is full") {
		t.Fatalf("exceptions %+v", ex)
	}
	if j := e.jobFor(f.ID); j.Status != StatusException {
		t.Fatalf("job %s", j.Status)
	}
	if _, err := e.files.OpenVersion(e.ctx, e.attorney, f.ID, *f.CurrentVersionID, false); err != nil {
		t.Fatalf("recording not downloadable: %v", err)
	}
}

func TestDerivedNamesAndVersions(t *testing.T) {
	for _, c := range []struct{ parent, role, want string }{
		{"example-2026-0001-bodycam-2026-10-01.mp4", roleReport, "example-2026-0001-bodycam-report-2026-10-01.pdf"},
		{"example-2026-0001-bodycam-2026-10-01.mp4", roleTranscript, "example-2026-0001-bodycam-transcript-2026-10-01.pdf"},
		{"call.wav", roleTranscript, "call-transcript.pdf"},
		{"clip-2026-10.mov", roleReport, "clip-2026-10-report.pdf"},
	} {
		if got := derivedName(c.parent, c.role); got != c.want {
			t.Fatalf("derivedName(%q, %q) = %q, want %q", c.parent, c.role, got, c.want)
		}
	}
	for _, c := range []struct {
		ev   files.VersionCreated
		want bool
	}{
		{files.VersionCreated{Source: sourceDocTender, How: derivedHow}, true},
		{files.VersionCreated{Source: "upload", How: derivedHow}, false},
		{files.VersionCreated{Source: sourceDocTender, How: "upload"}, false},
		{files.VersionCreated{Source: "zoom", How: "upload"}, false},
	} {
		if got := derivedVersion(c.ev); got != c.want {
			t.Fatalf("derivedVersion(%+v) = %v", c.ev, got)
		}
	}
	if got := capText(strings.Repeat("word ", 400), summaryCap); len(got) > summaryCap || !strings.HasSuffix(got, "word") {
		t.Fatalf("capped to %d characters ending %q", len(got), got[len(got)-8:])
	}
	if got := capText("short", summaryCap); got != "short" {
		t.Fatalf("capText short %q", got)
	}
}

// The text PDF writer: its lines read back through Doc Tender's own PDF reader, long
// text wraps inside the margins and runs onto more pages, and characters outside the
// fonts are replaced, not dropped.
func TestTextPDFRoundTrip(t *testing.T) {
	var b pdfText
	b.title("Transcript of call.wav")
	b.fields([][2]string{{"Matter", "2026-0001 Example"}, {"Empty", " "}})
	b.para(strings.Repeat("The officer asked for the license and registration. ", 40))
	var lines []string
	for k := 0; k < 120; k++ {
		lines = append(lines, "[00:00:01] Speaker 1: \u201cquoted\u201d \u2014 caf\u00e9 \u65e5\u672c")
	}
	b.mono(strings.Join(lines, "\n"))
	b.markdown("## Key moments\n\n| Time | Event |\n|---|---|\n| 0:05 | arrest |")
	data, plain := b.render()
	doc, err := parsePDF(data)
	if err != nil {
		t.Fatal(err)
	}
	if doc.pageCount() < 2 {
		t.Fatalf("%d pages, want the transcript to run onto more", doc.pageCount())
	}
	var all strings.Builder
	for k := 0; k < doc.pageCount(); k++ {
		text, err := doc.pageText(k)
		if err != nil {
			t.Fatal(err)
		}
		all.WriteString(text + "\n")
	}
	got := all.String()
	for _, want := range []string{"Transcript of call.wav", "Matter: 2026-0001 Example", "[00:00:01] Speaker 1: \"quoted\" - caf\u00e9 ??",
		"Key moments", "Time | Event", "0:05 | arrest"} {
		if !strings.Contains(got, want) {
			t.Fatalf("PDF text misses %q:\n%s", want, got[:min(len(got), 2000)])
		}
	}
	if strings.Contains(got, "Empty:") || strings.Contains(got, "|---") {
		t.Fatalf("an empty field or a table rule was written:\n%s", got[:600])
	}
	if strings.Count(got, "Speaker 1:") != 120 || !strings.Contains(plain, "\u201cquoted\u201d") {
		t.Fatalf("lines lost: %d", strings.Count(got, "Speaker 1:"))
	}
	limit := int((pageWide - 2*pageMargin) / textSize * fontUnits)
	for _, ln := range wrapLine(fontRegular, textSize, pdfChars(strings.Repeat("wide WWW words ", 60)), pageWide-2*pageMargin) {
		w := 0
		for _, c := range ln {
			w += fontRegular.width(c)
		}
		if w > limit {
			t.Fatalf("a wrapped line is %d wide, limit %d", w, limit)
		}
	}
	if got := wrapLine(fontMono, monoSize, []byte(strings.Repeat("x", 300)), pageWide-2*pageMargin); len(got) < 3 {
		t.Fatalf("an unbroken word was not split: %d lines", len(got))
	}
}
