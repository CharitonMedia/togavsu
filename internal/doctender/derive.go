package doctender

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// Derived documents (the staff portal's report and transcript PDFs). A recording's
// transcript, and a video's write-up, become PDFs of their own: new file records in
// the recording's matter and folder, linked to it, named after it. They are never
// processed into more derived files.

const (
	// sourceDocTender is a derived file's source; derivedHow is its versions' how.
	sourceDocTender = "doc-tender"
	derivedHow      = "conversion"
	// derivedLink is the files link from a derived file to its recording. Files has no
	// link kind of its own for a derived document; a PDF made from the recording is a
	// conversion of it.
	derivedLink = "conversion_of"
	// derivedCategory is the category a derived file takes when its recording has none.
	derivedCategory = "evidence_media"

	roleTranscript = "transcript"
	roleReport     = "report"
)

// summaryCap is the longest summary a derived document or a video's result carries.
const summaryCap = zero + 1000

// derivedVersion says a version belongs to a derived document. OnVersion must not
// queue it: a derived document is never read, labeled or turned into more documents.
//
// Integrator: in jobs.go OnVersion, first line:
//
//	if derivedVersion(ev) { return }
func derivedVersion(ev files.VersionCreated) bool {
	return ev.Source == sourceDocTender && ev.How == derivedHow
}

// derivedName is the recording's name with -report or -transcript before the date
// Doc Tender puts at the end of a name, or at the end when there is none, as a PDF.
func derivedName(parent, role string) string {
	stem := strings.TrimSuffix(path.Base(parent), path.Ext(parent))
	if m := reTrailingDate.FindStringSubmatchIndex(stem); m != nil {
		return stem[:m[zero]] + "-" + role + stem[m[zero]:] + ".pdf"
	}
	return stem + "-" + role + ".pdf"
}

// derivedNote marks a derived document's first version with its role, so a reprocess
// finds the same document again even after a person renames it.
func derivedNote(role string) string { return "doc-tender " + role }

// mediaSummary is the summary a recording's own result carries: a video's write-up
// Overview, capped at summaryCap characters. It is "" for anything else, and publish
// then keeps the label's summary.
//
// Integrator: in pipeline.go publish, before the transaction that calls insertResult:
//
//	if sum, err := s.mediaSummary(ctx, w); err != nil {
//		return err
//	} else if sum != "" {
//		l.Summary = sum
//	}
func (s *Service) mediaSummary(ctx context.Context, w *work) (string, error) {
	if w.kind != typeVideo {
		return "", nil
	}
	units, err := s.units(ctx, w.job.ID)
	if err != nil {
		return "", err
	}
	for _, u := range units {
		if u.Name == unitWriteUp && u.Status == unitPassed {
			return capText(markdownSection(u.Text, "Overview"), summaryCap), nil
		}
	}
	return "", nil
}

// deriveMedia makes a recording's derived documents once it is published: the
// transcript PDF for audio, Zoom and video, and the report PDF for a video whose
// write-up passed. A reprocess saves a new version of the same document when the
// content changed. A failure opens an extraction_failed item for the recording and
// leaves the recording as it is; it is not an error to the worker.
//
// Integrator: in pipeline.go runFile, replace the last line
//
//	return s.publish(ctx, w, c, byName["label"], byName["categorize"])
//
// with
//
//	if err := s.publish(ctx, w, c, byName["label"], byName["categorize"]); err != nil {
//		return err
//	}
//	return s.deriveMedia(ctx, w)
func (s *Service) deriveMedia(ctx context.Context, w *work) error {
	if (w.kind != typeAudio && w.kind != typeVideo) || w.file.Source == sourceDocTender {
		return nil
	}
	docs, err := s.derivedDocs(ctx, w)
	if err != nil || len(docs) == zero {
		return err
	}
	parent, err := s.d.Files.Get(ctx, s.d.System, w.file.ID)
	if err != nil {
		return err
	}
	for _, d := range docs {
		if err := s.saveDerived(ctx, w, parent, d); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return s.derivedFailed(ctx, w, d.role, err)
		}
	}
	return nil
}

// derivedDoc is one derived document ready to save.
type derivedDoc struct {
	role    string
	pdf     []byte
	text    string // the PDF's text, for search
	summary string
	what    string // what it is, for the result's name parts
}

// derivedDocs builds the documents a recording's passed units support.
func (s *Service) derivedDocs(ctx context.Context, w *work) ([]derivedDoc, error) {
	units, err := s.units(ctx, w.job.ID)
	if err != nil {
		return nil, err
	}
	var t *transcript
	var tUnit, wUnit *Unit
	for k := range units {
		u := &units[k]
		if u.Status != unitPassed {
			continue
		}
		switch u.Name {
		case "transcript":
			var got transcript
			if json.Unmarshal([]byte(u.Text), &got) == nil {
				t, tUnit = &got, u
			}
		case unitWriteUp:
			wUnit = u
		}
	}
	var out []derivedDoc
	if t != nil {
		out = append(out, transcriptDoc(w, *t, unitModel(tUnit)))
	}
	if w.kind == typeVideo && !zoomRecording(w.file) && wUnit != nil {
		interval, err := s.duration(ctx, "doctender.video_frame_interval")
		if err != nil {
			return nil, err
		}
		segment, err := s.duration(ctx, "doctender.video_segment")
		if err != nil {
			return nil, err
		}
		length := zeroDuration
		if t != nil {
			length = time.Duration(t.Duration * float64(secondUnit))
		}
		segs, _ := videoReads(units)
		out = append(out, reportDoc(w, wUnit.Text, segs, unitModel(wUnit), length, interval, segment))
	}
	return out, nil
}

// unitModel is the model a unit's accepted read came from, without the provider.
func unitModel(u *Unit) string {
	if u == nil {
		return ""
	}
	m := u.Model
	if u.CheckModel != "" && strings.HasPrefix(u.Method, methodCheckFallback) {
		m = u.CheckModel
	}
	if _, after, ok := strings.Cut(m, "/"); ok {
		m = after
	}
	return strings.Trim(m, "/ ")
}

// matterLine names the matter for a derived document's header.
func matterLine(m MatterInfo) string {
	return strings.TrimSpace(strings.TrimSpace(m.Number + " " + m.Name))
}

func transcriptDoc(w *work, t transcript, model string) derivedDoc {
	length := mss(t.Duration)
	head := [][2]string{{"Matter", matterLine(w.matter)}, {"Recording", w.file.Name}, {"Duration", length}, {"Transcribed by", model}}
	var b pdfText
	b.title("Transcript of " + w.file.Name)
	b.fields(head)
	b.gap()
	b.mono(transcriptLines(t))
	pdf, text := b.render()
	return derivedDoc{role: roleTranscript, pdf: pdf, text: text,
		summary: "Full time-stamped transcript of " + w.file.Name + " (0:00 to " + length + ").",
		what:    "Transcript of " + w.file.Name}
}

func reportDoc(w *work, writeUp, segments, model string, length, interval, segment time.Duration) derivedDoc {
	frames := zero
	if interval > zeroDuration {
		frames = int(length / interval)
	}
	head := [][2]string{{"Matter", matterLine(w.matter)}, {"Recording", w.file.Name}, {"Duration", mss(length.Seconds())},
		{"Source file", w.file.Name}, {"Frames reviewed", strconv.Itoa(frames)}, {"Prepared by", model}}
	var b pdfText
	b.title("Video report: " + w.file.Name)
	b.fields(head)
	b.gap()
	b.markdown(writeUp)
	b.gap()
	every := "1 frame per second"
	if interval != secondUnit {
		every = "1 frame every " + strconv.Itoa(int(interval/secondUnit)) + " seconds"
	}
	b.heading("Segment detail (" + every + ", " + plainDuration(segment) + " segments)")
	b.markdown(segments)
	pdf, text := b.render()
	return derivedDoc{role: roleReport, pdf: pdf, text: text, summary: capText(markdownSection(writeUp, "Overview"), summaryCap),
		what: "Video report of " + w.file.Name}
}

// plainDuration says a length the way the staff report does: "second", "2-minute".
func plainDuration(d time.Duration) string {
	switch {
	case d == secondUnit:
		return "second"
	case d%minuteUnit == zeroDuration && d >= minuteUnit:
		return strconv.Itoa(int(d/minuteUnit)) + "-minute"
	}
	return strconv.Itoa(int(d/secondUnit)) + "-second"
}

// capText cuts text to at most n characters at a word, without splitting a character.
func capText(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)[:n]
	cut := string(r)
	if k := strings.LastIndexAny(cut, " \n"); k > n/two {
		cut = cut[:k]
	}
	return strings.TrimSpace(cut)
}

// existingDerived finds the recording's derived document for a role.
func (s *Service) existingDerived(ctx context.Context, parent files.FileView, role string) (files.FileView, bool, error) {
	links, err := s.d.Files.Links(ctx, s.d.System, parent.ID)
	if err != nil {
		return files.FileView{}, false, err
	}
	for _, l := range links {
		if l.Relationship != derivedLink || l.ToFileID != parent.ID {
			continue
		}
		f, err := s.d.Files.Get(ctx, s.d.System, l.FromFileID)
		if err != nil || f.Source != sourceDocTender || f.TrashedAt != nil {
			continue
		}
		vs, err := s.d.Files.Versions(ctx, s.d.System, f.ID)
		if err != nil {
			return files.FileView{}, false, err
		}
		for _, v := range vs {
			if v.Number == one && v.Note == derivedNote(role) {
				return f, true, nil
			}
		}
	}
	return files.FileView{}, false, nil
}

// saveDerived creates the derived document, or saves a new version of the one an
// earlier pass made, and records its result.
func (s *Service) saveDerived(ctx context.Context, w *work, parent files.FileView, d derivedDoc) error {
	idOf := func(p *domain.ID) domain.ID {
		if p == nil {
			return ""
		}
		return *p
	}
	matter := idOf(parent.MatterID)
	f, found, err := s.existingDerived(ctx, parent, d.role)
	if err != nil {
		return err
	}
	var v files.VersionView
	if found {
		cur, err := s.d.Files.Version(ctx, s.d.System, f.ID, idOf(f.CurrentVersionID))
		if err != nil {
			return err
		}
		sum := sha256.Sum256(d.pdf)
		if cur.SHA256 == hex.EncodeToString(sum[:]) {
			return nil
		}
		if v, err = s.d.Files.SaveVersion(ctx, s.d.System, f.ID, bytes.NewReader(d.pdf), int64(len(d.pdf)),
			files.SaveOptions{How: derivedHow, MediaType: "application/pdf", Note: derivedNote(d.role)}); err != nil {
			return err
		}
	} else {
		name, err := s.d.Files.UniqueName(ctx, matter, derivedName(parent.Name, d.role))
		if err != nil {
			return err
		}
		nf := files.NewFile{Name: name, MatterID: matter, ContactID: idOf(parent.ContactID), FolderID: idOf(parent.FolderID),
			AttorneyOnly: parent.AttorneyOnly, SharedWithClient: parent.SharedWithClient, MediaType: "application/pdf",
			Source: sourceDocTender, How: derivedHow, Origin: "firm", Note: derivedNote(d.role)}
		if f, err = s.d.Files.Create(ctx, s.d.System, nf, bytes.NewReader(d.pdf), int64(len(d.pdf))); err != nil {
			return err
		}
		if v, err = s.d.Files.Version(ctx, s.d.System, f.ID, idOf(f.CurrentVersionID)); err != nil {
			return err
		}
	}
	category := ""
	if parent.CategoryID != nil {
		category = *parent.CategoryID
	} else {
		var n int
		if err := s.row(ctx, `SELECT COUNT(*) FROM doc_categories WHERE name = ?`, derivedCategory).Scan(&n); err != nil {
			return err
		}
		if n > zero {
			category = derivedCategory
		}
	}
	md := "# " + f.Name + "\n\n" + d.text + "\n"
	return s.tx(ctx, func(ctx context.Context) error {
		if !found {
			if _, err := s.d.Files.Link(ctx, s.d.System, f.ID, parent.ID, derivedLink); err != nil {
				return err
			}
			if category != "" {
				if _, err := s.d.Files.ApplyTender(ctx, s.d.System, f.ID, files.TenderUpdate{Category: category}); err != nil {
					return err
				}
			}
		}
		r, err := s.d.Files.AddRendition(ctx, s.d.System, f.ID, v.ID, "markdown", strings.NewReader(md), int64(len(md)))
		if err != nil {
			return err
		}
		return s.insertDerivedResult(ctx, w, f, v, d, category, r.ID)
	})
}

func (s *Service) insertDerivedResult(ctx context.Context, w *work, f files.FileView, v files.VersionView, d derivedDoc, category string, rendition domain.ID) error {
	id, err := s.id()
	if err != nil {
		return err
	}
	at := us(s.now())
	parts := map[string]any{"what_it_is": d.what, "doc_date": nil}
	if date := recordingDate(w.file.Name); date != "" {
		parts["doc_date"] = date
	}
	var cat any
	if category != "" {
		cat = category
	}
	matter := domain.ID("")
	if f.MatterID != nil {
		matter = *f.MatterID
	}
	conf := map[string]any{"derived_from": string(w.file.ID), "role": d.role}
	_, err = s.exec(ctx, `INSERT INTO doc_tender_results (id, created_at, updated_at, created_by, file_version_id, name_parts, summary, category, category_how,
critical_fields, matter_id, file_id, job_id, confidences, markdown_rendition_id, suggested_matter_id, name_set) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, at, at, string(s.d.System.UserID), v.ID, jsonText(parts), d.summary, cat, "derived", "[]", nullID(matter),
		f.ID, nil, jsonText(conf), nullID(rendition), nil, true)
	return err
}

// derivedFailed opens an extraction_failed item for the recording. The recording stays
// published and listed; the item says which derived document is missing.
func (s *Service) derivedFailed(ctx context.Context, w *work, role string, cause error) error {
	j := w.job
	if err := s.openException(ctx, j, "extraction_failed", "the "+role+" PDF could not be made: "+cause.Error(), map[string]any{"derived": role}); err != nil {
		return err
	}
	j.Status = StatusException
	return s.saveJob(ctx, *j)
}

// ---- a minimal text PDF writer ----

// ponytail: ceiling: the standard Type 1 fonts with WinAnsi encoding and no embedded
// font, so a character outside Latin-1 prints as a question mark (the Markdown copy
// keeps the full text). Upgrade path: embed a subset Unicode TrueType font with a
// ToUnicode map. trigger: a firm transcribes recordings in a script outside Latin-1.

// Letter paper in points, with the staff report's margins.
const (
	pageWide   = float64(zero + 612)
	pageTall   = float64(zero + 792)
	pageMargin = float64(zero + 54)
	fontUnits  = float64(zero + 1000)
	lineFactor = 1.3
	textSize   = float64(zero + 10)
	headSize   = float64(zero + 13)
	titleSize  = float64(zero + 16)
	monoSize   = float64(zero + 9)
	courierW   = zero + 600
	firstPrint = ' '
	lastPrint  = '~'
	latinStart = rune(zero) + 0xA0
	latinEnd   = rune(zero) + 0xFF
)

// The standard 14 fonts' widths (Adobe AFM) for the printable ASCII characters, space
// to tilde, in thousandths of the font size.
const (
	helveticaWidths = "278 278 355 556 556 889 667 191 333 333 389 584 278 333 278 278 556 556 556 556 556 556 556 556 556 556 278 278 584 584 584 556 1015 " +
		"667 667 722 722 667 611 778 722 278 500 667 556 833 722 778 667 778 722 667 611 722 667 944 667 667 611 278 278 278 469 556 333 " +
		"556 556 500 556 556 278 556 556 222 222 500 222 833 556 556 556 556 333 500 278 556 500 722 500 500 500 334 260 334 584"
	helveticaBoldWidths = "278 333 474 556 556 889 722 238 333 333 389 584 278 333 278 278 556 556 556 556 556 556 556 556 556 556 333 333 584 584 584 611 975 " +
		"722 722 722 722 667 611 778 722 278 556 722 611 833 722 778 667 778 722 667 611 722 667 944 667 667 611 333 278 333 584 556 333 " +
		"556 611 556 611 556 333 611 611 278 278 556 278 889 611 611 611 611 389 556 333 611 556 778 556 556 500 389 280 389 584"
)

type pdfFont struct {
	res    pdfName // resource name in the page
	base   pdfName // standard font name
	widths []int
}

func widthTable(s string) []int {
	var out []int
	for _, f := range strings.Fields(s) {
		n, _ := strconv.Atoi(f)
		out = append(out, n)
	}
	return out
}

var (
	fontRegular = pdfFont{"F1", "Helvetica", widthTable(helveticaWidths)}
	fontBold    = pdfFont{"F2", "Helvetica-Bold", widthTable(helveticaBoldWidths)}
	fontMono    = pdfFont{"F3", "Courier", nil}
	textFonts   = []pdfFont{fontRegular, fontBold, fontMono}
)

// width is a Latin-1 byte's width in thousandths; characters past ASCII take the
// widest common letter so a line never runs over.
func (f pdfFont) width(c byte) int {
	if f.widths == nil {
		return courierW
	}
	if c >= firstPrint && c <= lastPrint && int(c-firstPrint) < len(f.widths) {
		return f.widths[c-firstPrint]
	}
	return f.widths['M'-firstPrint]
}

// pdfChars maps text to the bytes the fonts draw (WinAnsi, read back as Latin-1):
// typographic quotes and dashes become ASCII, tabs spaces, anything else outside
// Latin-1 a question mark.
func pdfChars(s string) []byte {
	var out []byte
	for _, r := range s {
		switch r {
		case '\u2018', '\u2019', '\u201A', '\u2032':
			out = append(out, '\'')
		case '\u201C', '\u201D', '\u201E', '\u2033':
			out = append(out, '"')
		case '\u2013', '\u2014', '\u2212':
			out = append(out, '-')
		case '\u2026':
			out = append(out, "..."...)
		case '\u2022':
			out = append(out, '*')
		case '\t':
			out = append(out, "    "...)
		default:
			switch {
			case r >= firstPrint && r <= lastPrint:
				out = append(out, byte(r))
			case r >= latinStart && r <= latinEnd:
				out = append(out, byte(r))
			default:
				out = append(out, '?')
			}
		}
	}
	return out
}

// pdfLine is one line of a derived PDF.
type pdfLine struct {
	font  pdfFont
	size  float64
	text  []byte
	space float64 // extra space above the line, in points
}

// pdfText collects lines and lays them out on Letter pages.
type pdfText struct {
	lines []pdfLine
	plain strings.Builder
}

func (b *pdfText) add(font pdfFont, size float64, text string, space float64) {
	b.plain.WriteString(text + "\n")
	width := pageWide - float64(two)*pageMargin
	for k, para := range strings.Split(text, "\n") {
		sp := float64(zero)
		if k == zero {
			sp = space
		}
		for _, ln := range wrapLine(font, size, pdfChars(para), width) {
			b.lines = append(b.lines, pdfLine{font: font, size: size, text: ln, space: sp})
			sp = float64(zero)
		}
	}
}

func (b *pdfText) title(s string)   { b.add(fontBold, titleSize, s, float64(zero)) }
func (b *pdfText) heading(s string) { b.add(fontBold, headSize, s, textSize) }
func (b *pdfText) para(s string)    { b.add(fontRegular, textSize, s, float64(zero)) }
func (b *pdfText) mono(s string)    { b.add(fontMono, monoSize, s, float64(zero)) }
func (b *pdfText) gap()             { b.add(fontRegular, textSize, "", float64(zero)) }

// fields writes "Label: value" rows, skipping an empty value.
func (b *pdfText) fields(rows [][2]string) {
	for _, r := range rows {
		if strings.TrimSpace(r[one]) != "" {
			b.para(r[zero] + ": " + r[one])
		}
	}
}

// markdown writes a write-up: headings in bold, a table row as its cells separated
// by " | " (its rule row dropped), everything else as text.
func (b *pdfText) markdown(md string) {
	for _, ln := range strings.Split(md, "\n") {
		trimmed := strings.TrimSpace(ln)
		if m := reSectionHead.FindStringSubmatch(trimmed); m != nil {
			b.heading(strings.TrimSpace(m[two]))
			continue
		}
		if strings.HasPrefix(trimmed, "|") {
			cells := strings.Split(strings.Trim(trimmed, "|"), "|")
			rule := true
			for k := range cells {
				cells[k] = strings.TrimSpace(cells[k])
				if strings.Trim(cells[k], ":-") != "" {
					rule = false
				}
			}
			if !rule {
				b.para(strings.Join(cells, " | "))
			}
			continue
		}
		b.para(ln)
	}
}

// wrapLine breaks a line at spaces to fit width points; a word longer than a line is
// broken where it must be.
func wrapLine(font pdfFont, size float64, s []byte, width float64) [][]byte {
	limit := int(width / size * fontUnits)
	if len(s) == zero {
		return [][]byte{nil}
	}
	var out [][]byte
	for len(s) > zero {
		used, end, lastSpace := zero, zero, -one
		for end < len(s) {
			w := font.width(s[end])
			if used+w > limit && end > zero {
				break
			}
			if s[end] == ' ' {
				lastSpace = end
			}
			used += w
			end++
		}
		if end < len(s) && lastSpace > zero {
			end = lastSpace
		}
		out = append(out, bytes.TrimRight(s[:end], " "))
		s = bytes.TrimLeft(s[end:], " ")
	}
	return out
}

// render lays the lines out and returns the PDF and its plain text. Each line is its
// own text object, so a reader gets one line of text per line.
func (b *pdfText) render() ([]byte, string) {
	var w pdfWriter
	catalog, pagesN := w.reserve(), w.reserve()
	fonts := pdfDict{}
	for _, f := range textFonts {
		n := w.reserve()
		w.set(n, pdfDict{"Type": pdfName("Font"), "Subtype": pdfName("Type1"), "BaseFont": f.base, "Encoding": pdfName("WinAnsiEncoding")})
		fonts[f.res] = pdfRef{Num: n}
	}
	resources := pdfDict{"Font": fonts}
	var kids pdfArray
	var content bytes.Buffer
	flush := func() {
		n, c := w.reserve(), w.reserve()
		w.set(c, &pdfStream{Dict: pdfDict{}, Raw: append([]byte(nil), content.Bytes()...)})
		w.set(n, pdfDict{"Type": pdfName("Page"), "Parent": pdfRef{Num: pagesN}, "MediaBox": pdfArray{zero, zero, int(pageWide), int(pageTall)},
			"Resources": resources, "Contents": pdfRef{Num: c}})
		kids = append(kids, pdfRef{Num: n})
		content.Reset()
	}
	y := pageTall - pageMargin
	for _, ln := range b.lines {
		step := ln.size*lineFactor + ln.space
		if y-step < pageMargin && content.Len() > zero {
			flush()
			y = pageTall - pageMargin
			step = ln.size * lineFactor
		}
		y -= step
		if len(ln.text) == zero {
			continue
		}
		fmt.Fprintf(&content, "BT /%s %s Tf %s %s Td <%s> Tj ET\n", ln.font.res, pdfNum(ln.size), pdfNum(pageMargin), pdfNum(y), hex.EncodeToString(ln.text))
	}
	flush()
	w.set(pagesN, pdfDict{"Type": pdfName("Pages"), "Kids": kids, "Count": len(kids)})
	w.set(catalog, pdfDict{"Type": pdfName("Catalog"), "Pages": pdfRef{Num: pagesN}})
	return w.bytes(catalog), strings.TrimSpace(b.plain.String())
}

func pdfNum(v float64) string { return strconv.FormatFloat(v, 'f', two, sixtyFourBits) }
