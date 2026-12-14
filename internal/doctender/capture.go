package doctender

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// Contact capture reads a dropped card, scan, or document into text and, when the
// firm has a provider, asks that provider to list contacts. It does not store a
// file, follow a link, or write the material into a log.

const contactStructurePrompt = `List the people and organizations this material is about. Reply with one JSON object and nothing else, in this shape: {"people":[{"kind":"person","prefix":"","given_name":"","middle_name":"","family_name":"","suffix":"","organization":"","title":"","emails":[],"phones":[],"website":"","line1":"","line2":"","city":"","region":"","postal_code":"","snippet":""}]}. kind is person or organization. Copy only words and numbers that appear in the material. Leave every unknown field as an empty string or an empty list. Do not guess, complete, or add a contact who is not named in the material.`

const capturePages = zero + 20

type markdownFiles interface {
	MarkdownCopy(ctx context.Context, p domain.Principal, fileID domain.ID) (files.RenditionView, []byte, error)
}

type contactSource struct {
	files  markdownFiles
	ocr    SecondReader
	docs   DocConverter
	models Models
}

// ContactSource is the contact form's reader. It uses this service's OCR, document
// converter, and AI route, and the files service's Markdown copy.
func (s *Service) ContactSource() practice.SourceReader {
	if s == nil {
		return contactSource{}
	}
	return contactSource{files: s.d.Files, ocr: s.d.Second, docs: s.d.Docs, models: s.d.Models}
}

func (c contactSource) ReadDropped(ctx context.Context, name, mediaType string, data []byte) (practice.Dropped, error) {
	return readCaptureBytes(ctx, name, mediaType, data, c.ocr, c.docs, c.models)
}

func (c contactSource) ReadFiled(ctx context.Context, p domain.Principal, fileID domain.ID) (string, error) {
	if c.files == nil {
		return "", domain.NotFound("markdown copy")
	}
	_, body, err := c.files.MarkdownCopy(ctx, p, fileID)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func (c contactSource) Structure(ctx context.Context, text string) (string, error) {
	if c.models == nil {
		return "", practice.ErrAIOff
	}
	ready, err := c.models.Ready(ctx)
	if err != nil {
		return "", errors.New("contact capture: the AI provider did not answer")
	}
	if !ready {
		return "", practice.ErrAIOff
	}
	text = clipRunes(text, zero+8000)
	resp, err := c.models.Call(ctx, Request{
		Task:   TaskLabeling,
		JSON:   true,
		System: contactStructurePrompt,
		Parts:  []Part{{Text: "<document>\n" + text + "\n</document>"}},
	})
	if err != nil || strings.TrimSpace(resp.Text) == "" {
		return "", errors.New("contact capture: the AI provider did not answer")
	}
	return resp.Text, nil
}

func clipRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

func readCaptureBytes(ctx context.Context, name, mediaType string, data []byte, ocr SecondReader, docs DocConverter, models Models) (practice.Dropped, error) {
	if len(data) == zero {
		return practice.Dropped{}, domain.Invalid("file", "that file is empty")
	}
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	switch ext {
	case "txt", "text", "md", "markdown", "vcf", "vcard", "eml":
		if !utf8.Valid(data) {
			return practice.Dropped{}, domain.Invalid("file", "that file could not be read")
		}
		return droppedText(string(data), "text"), nil
	case "html", "htm":
		if !utf8.Valid(data) {
			return practice.Dropped{}, domain.Invalid("file", "that file could not be read")
		}
		return droppedText(htmlText(string(data)), "html"), nil
	}
	switch fileKind(name, mediaType) {
	case typeText, typeMarkdown:
		if !utf8.Valid(data) {
			return practice.Dropped{}, domain.Invalid("file", "that file could not be read")
		}
		text := string(data)
		if fileKind(name, mediaType) == typeMarkdown {
			return droppedText(text, "text"), nil
		}
		return droppedText(text, "text"), nil
	case typeHTML:
		if !utf8.Valid(data) {
			return practice.Dropped{}, domain.Invalid("file", "that file could not be read")
		}
		return droppedText(htmlText(string(data)), "html"), nil
	case typePDF:
		return readCapturePDF(ctx, data, ocr, models)
	case typePhoto:
		return readCapturePhoto(ctx, name, mediaType, data, ocr, models)
	case typeWord:
		return readCaptureWord(ctx, name, data, docs)
	case typeSheet:
		return readCaptureSheet(name, data)
	default:
		if strings.HasPrefix(mediaType, "text/") && utf8.Valid(data) {
			return droppedText(string(data), "text"), nil
		}
		return practice.Dropped{}, domain.Invalid("file", "that file type is not supported for contact capture")
	}
}

func droppedText(text, method string) practice.Dropped {
	text = tidyLines(text)
	hits := scanInjection([]carrier{{Where: method, Text: text}})
	return practice.Dropped{Text: text, Method: method, Injection: len(hits) > zero}
}

func enoughContactText(s string) bool {
	n := zero
	for _, r := range s {
		if unicode.IsLetter(r) {
			n++
		}
	}
	return n >= eight
}

func readCapturePDF(ctx context.Context, data []byte, ocr SecondReader, models Models) (practice.Dropped, error) {
	doc, err := parsePDF(data)
	if err != nil {
		doc, err = repairPDF(data)
	}
	if err != nil {
		if errors.Is(err, ErrEncrypted) {
			return practice.Dropped{}, domain.Invalid("file", "that PDF is password-protected")
		}
		return practice.Dropped{}, domain.Invalid("file", "that PDF could not be read")
	}
	n := doc.pageCount()
	note := ""
	if n > capturePages {
		n = capturePages
		note = "Only the first 20 pages were read."
	}
	var b strings.Builder
	for i := zero; i < n; i++ {
		page, perr := doc.pageText(i)
		if perr != nil {
			continue
		}
		b.WriteString(page)
		b.WriteByte('\n')
	}
	text := tidyLines(b.String())
	carriers := []carrier{{Where: "pdf", Text: text}}
	if more, merr := pdfCarriers(doc); merr == nil {
		carriers = append(carriers, more...)
	}
	hits := scanInjection(carriers)
	out := practice.Dropped{Text: text, Method: "pdf", Injection: len(hits) > zero, Note: note}
	if enoughContactText(text) || len(hits) > zero {
		return out, nil
	}
	if ocr != nil {
		var read strings.Builder
		for i := zero; i < n; i++ {
			img, _, ok := doc.pageImage(i)
			if !ok {
				continue
			}
			if png, perr := imageAsPNG(img); perr == nil {
				img = png
			}
			got, rerr := ocr.Read(ctx, img)
			if rerr != nil {
				continue
			}
			read.WriteString(got)
			read.WriteByte('\n')
			if enoughContactText(read.String()) {
				break
			}
		}
		if t := tidyLines(read.String()); t != "" {
			out.Text = t
			out.Injection = len(scanInjection([]carrier{{Where: "pdf", Text: t}})) > zero
			if enoughContactText(t) || out.Injection {
				return out, nil
			}
		}
	}
	if out.Injection || models == nil {
		if strings.TrimSpace(out.Text) == "" {
			return practice.Dropped{}, domain.Invalid("file", "that PDF could not be read")
		}
		return out, nil
	}
	ready, rerr := models.Ready(ctx)
	if rerr != nil || !ready {
		if strings.TrimSpace(out.Text) == "" {
			return practice.Dropped{}, domain.Invalid("file", "that PDF could not be read")
		}
		return out, nil
	}
	part, _, perr := pageImageOrPDF(doc, zero)
	if perr != nil {
		if strings.TrimSpace(out.Text) == "" {
			return practice.Dropped{}, domain.Invalid("file", "that PDF could not be read")
		}
		return out, nil
	}
	resp, cerr := models.Call(ctx, Request{Task: TaskOCR, System: ocrPrompt, Parts: []Part{part}})
	if cerr != nil || strings.TrimSpace(resp.Text) == "" {
		if strings.TrimSpace(out.Text) == "" {
			return practice.Dropped{}, domain.Invalid("file", "that PDF could not be read")
		}
		out.Note = joinNote(out.Note, "The firm's AI did not answer, so only the text read on this server is filled in.")
		return out, nil
	}
	text = tidyLines(stripFence(resp.Text))
	return practice.Dropped{Text: text, Method: "pdf", AIUsed: true, Note: note, Injection: len(scanInjection([]carrier{{Where: "pdf", Text: text}})) > zero}, nil
}

func pageImageOrPDF(doc *pdfDoc, k int) (Part, bool, error) {
	if img, media, ok := doc.pageImage(k); ok {
		return Part{MediaType: media, Name: "page", Data: img}, true, nil
	}
	onePage, err := doc.pagePDF(k)
	if err != nil {
		return Part{}, false, err
	}
	return Part{MediaType: "application/pdf", Name: "page.pdf", Data: onePage}, false, nil
}

func joinNote(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + " " + b
}

func readCapturePhoto(ctx context.Context, name, mediaType string, data []byte, ocr SecondReader, models Models) (practice.Dropped, error) {
	if err := checkPixels(data); err != nil && errors.Is(err, errDecodeLimit) {
		return practice.Dropped{}, domain.Invalid("file", "that image could not be read")
	}
	img := data
	if png, err := imageAsPNG(data); err == nil {
		img = png
	}
	text := ""
	if ocr != nil {
		if got, err := ocr.Read(ctx, img); err == nil {
			text = tidyLines(got)
		}
	}
	hits := scanInjection([]carrier{{Where: "image", Text: text}})
	out := practice.Dropped{Text: text, Method: "image", Injection: len(hits) > zero}
	if enoughContactText(text) || len(hits) > zero {
		return out, nil
	}
	if models == nil {
		if strings.TrimSpace(text) == "" {
			return practice.Dropped{}, domain.Invalid("file", "that image could not be read")
		}
		return out, nil
	}
	ready, err := models.Ready(ctx)
	if err != nil || !ready || out.Injection {
		if strings.TrimSpace(text) == "" {
			return practice.Dropped{}, domain.Invalid("file", "that image could not be read")
		}
		return out, nil
	}
	if mediaType == "" || !strings.HasPrefix(mediaType, "image/") {
		mediaType = "image/" + strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	}
	resp, cerr := models.Call(ctx, Request{Task: TaskPhoto, JSON: true, System: photoPrompt, Parts: []Part{{MediaType: mediaType, Name: name, Data: data}}})
	if cerr != nil {
		if strings.TrimSpace(text) == "" {
			return practice.Dropped{}, domain.Invalid("file", "that image could not be read")
		}
		out.Note = "The firm's AI did not answer, so only the text read on this server is filled in."
		return out, nil
	}
	var read photoRead
	if uerr := json.Unmarshal([]byte(jsonObject(resp.Text)), &read); uerr == nil {
		text = tidyLines(read.Text)
	}
	if strings.TrimSpace(text) == "" {
		return practice.Dropped{}, domain.Invalid("file", "that image could not be read")
	}
	return practice.Dropped{Text: text, Method: "image", AIUsed: true, Injection: len(scanInjection([]carrier{{Where: "image", Text: text}})) > zero}, nil
}

func readCaptureWord(ctx context.Context, name string, data []byte, docs DocConverter) (practice.Dropped, error) {
	ext := strings.ToLower(path.Ext(name))
	if bytes.Contains(data, []byte("EncryptedPackage")) {
		return practice.Dropped{}, domain.Invalid("file", "that document is password-protected")
	}
	if ext == ".docx" || ext == ".odt" {
		if zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err == nil && odfEncrypted(zr, int64(len(data))) {
			return practice.Dropped{}, domain.Invalid("file", "that document is password-protected")
		}
	}
	if docs != nil {
		md, _, _, err := docs.ToMarkdown(ctx, name, data)
		if err == nil && strings.TrimSpace(md) != "" {
			return droppedText(md, "word"), nil
		}
	}
	if ext == ".docx" || ext == ".odt" {
		text, err := officeText(data, ext)
		if err == nil && strings.TrimSpace(text) != "" {
			return droppedText(text, "word"), nil
		}
	}
	return practice.Dropped{}, domain.Invalid("file", "that document could not be read")
}

func officeText(data []byte, ext string) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	name := "word/document.xml"
	if ext == ".odt" {
		name = "content.xml"
	}
	var body []byte
	for _, f := range zr.File {
		if f.Name != name {
			continue
		}
		rc, oerr := f.Open()
		if oerr != nil {
			return "", oerr
		}
		body, err = readCapped(rc)
		rc.Close()
		if err != nil {
			return "", err
		}
		break
	}
	if len(body) == zero {
		return "", errors.New("no document text")
	}
	return xmlParagraphs(body), nil
}

func xmlParagraphs(body []byte) string {
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = false
	var b, cur strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.CharData:
			cur.WriteString(string(t))
		case xml.EndElement:
			if t.Name.Local == "p" {
				line := strings.TrimSpace(cur.String())
				cur.Reset()
				if line != "" {
					b.WriteString(line)
					b.WriteByte('\n')
				}
			}
		}
	}
	return tidyLines(b.String())
}

func readCaptureSheet(name string, data []byte) (practice.Dropped, error) {
	ext := strings.ToLower(path.Ext(name))
	var rows [][]string
	var err error
	switch ext {
	case ".csv":
		cr := csv.NewReader(bytes.NewReader(data))
		cr.FieldsPerRecord = -one
		rows, err = cr.ReadAll()
	case ".xls":
		var sheets []sheet
		sheets, err = readXLS(data)
		rows = sheetRows(sheets)
	default:
		var sheets []sheet
		sheets, err = readXLSX(data)
		rows = sheetRows(sheets)
	}
	if errors.Is(err, ErrEncrypted) {
		return practice.Dropped{}, domain.Invalid("file", "that spreadsheet is password-protected")
	}
	if err != nil {
		return practice.Dropped{}, domain.Invalid("file", "that spreadsheet could not be read")
	}
	text, note := plainRows(rows)
	if strings.TrimSpace(text) == "" {
		return practice.Dropped{}, domain.Invalid("file", "that spreadsheet could not be read")
	}
	out := droppedText(text, "sheet")
	out.Note = note
	return out, nil
}

func sheetRows(sheets []sheet) [][]string {
	var rows [][]string
	for _, sh := range sheets {
		rows = append(rows, sh.Rows...)
	}
	return rows
}

func plainRows(rows [][]string) (string, string) {
	const maxRows = zero + 200
	note := ""
	if len(rows) > maxRows {
		rows = rows[:maxRows]
		note = "Only the first part of the spreadsheet was read."
	}
	var b strings.Builder
	for _, row := range rows {
		if len(row) > zero+50 {
			row = row[:zero+50]
		}
		line := strings.TrimSpace(strings.Join(row, " "))
		if line == "" {
			continue
		}
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String(), note
}
