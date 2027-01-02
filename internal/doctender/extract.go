package doctender

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// File kinds by extraction method (PRD 8.21 step 2).
const (
	typeText        = "text"
	typeMarkdown    = "markdown"
	typeHTML        = "html"
	typeWord        = "word"
	typeSheet       = "spreadsheet"
	typePDF         = "pdf"
	typePhoto       = "photo"
	typeAudio       = "audio"
	typeVideo       = "video"
	typeUnsupported = "unsupported"
)

var extKinds = map[string]string{
	"txt": typeText, "text": typeText, "md": typeMarkdown, "markdown": typeMarkdown, "html": typeHTML, "htm": typeHTML,
	"docx": typeWord, "doc": typeWord, "odt": typeWord, "rtf": typeWord,
	"xlsx": typeSheet, "xls": typeSheet, "csv": typeSheet,
	"pdf": typePDF,
	"jpg": typePhoto, "jpeg": typePhoto, "png": typePhoto, "gif": typePhoto, "heic": typePhoto, "tif": typePhoto, "tiff": typePhoto, "webp": typePhoto,
	"wav": typeAudio, "mp3": typeAudio, "m4a": typeAudio, "aac": typeAudio, "ogg": typeAudio, "flac": typeAudio, "opus": typeAudio,
	"mp4": typeVideo, "mov": typeVideo, "avi": typeVideo, "mkv": typeVideo, "webm": typeVideo, "m4v": typeVideo,
}

func fileKind(name, mediaType string) string {
	ext := strings.ToLower(strings.TrimPrefix(path.Ext(name), "."))
	if k, ok := extKinds[ext]; ok {
		return k
	}
	switch {
	case strings.HasPrefix(mediaType, "image/"):
		return typePhoto
	case strings.HasPrefix(mediaType, "audio/"):
		return typeAudio
	case strings.HasPrefix(mediaType, "video/"):
		return typeVideo
	case mediaType == "application/pdf":
		return typePDF
	case strings.HasPrefix(mediaType, "text/"):
		return typeText
	}
	return typeUnsupported
}

// work is one file being processed.
type work struct {
	job     *Job
	file    files.FileView
	version files.VersionView
	data    []byte
	kind    string
	pdf     *pdfDoc
	matter  MatterInfo
	// edit is a new version of a file Doc Tender already published: it is never renamed
	// or recategorized (PRD 8.21 "Edits").
	edit bool
	// tmp is a copy of the file on disk for ffmpeg, made once per run (mediaPath)
	// and removed when the run ends (cleanup).
	tmp  string
	done func()
}

// mediaPath is the file on disk for ffmpeg, copied the first time it is asked for.
func (w *work) mediaPath() (string, error) {
	if w.tmp == "" {
		p, done, err := tempCopy(w.file.Name, w.data)
		if err != nil {
			return "", err
		}
		w.tmp, w.done = p, done
	}
	return w.tmp, nil
}

func (w *work) cleanup() {
	if w.done != nil {
		w.done()
		w.tmp, w.done = "", nil
	}
}

// precheck is a step-1 finding that stops the file before any model call.
type precheck struct {
	Kind   string
	Detail string
}

// plan opens the file and lists its units in order. A password-protected, damaged or
// unsupported file returns a precheck instead (PRD 8.21 step 1).
func (s *Service) plan(ctx context.Context, w *work) ([]unitSpec, *precheck, error) {
	switch w.kind {
	case typeText, typeMarkdown, typeHTML:
		if !utf8.Valid(w.data) {
			return nil, &precheck{"damaged", "the text is not valid UTF-8"}, nil
		}
		return []unitSpec{s.textUnit(w)}, nil, nil
	case typeSheet:
		return s.sheetUnits(w)
	case typeWord:
		return s.wordUnits(w)
	case typePDF:
		doc, err := parsePDF(w.data)
		if err != nil && !errors.Is(err, ErrEncrypted) {
			// The page count could not be read: try a repair pass before giving up.
			if fixed, rerr := repairPDF(w.data); rerr == nil {
				doc, err = fixed, nil
			} else if errors.Is(rerr, ErrEncrypted) {
				err = rerr
			}
		}
		if errors.Is(err, ErrEncrypted) {
			return nil, &precheck{"password_protected", "the PDF is password-protected"}, nil
		}
		if err != nil {
			return nil, &precheck{"damaged", err.Error() + " (a repair pass could not rescue it)"}, nil
		}
		w.pdf = doc
		var out []unitSpec
		for k := zero; k < doc.pageCount(); k++ {
			out = append(out, s.pageUnit(w, k))
		}
		return out, nil, nil
	case typePhoto:
		if err := checkPixels(w.data); errors.Is(err, errDecodeLimit) {
			return nil, &precheck{"damaged", err.Error()}, nil
		}
		return []unitSpec{s.photoUnit(w)}, nil, nil
	case typeAudio:
		audio, pre, err := s.recordingAudio(ctx, w, false)
		if pre != nil || err != nil {
			return nil, pre, err
		}
		return []unitSpec{s.transcriptUnit(w, audio, func(ctx context.Context) (audioChunks, *precheck, error) {
			return s.recordingAudio(ctx, w, true)
		})}, nil, nil
	case typeVideo:
		return s.videoUnits(ctx, w)
	}
	return nil, &precheck{"unsupported_format", "Doc Tender does not read " + strings.TrimPrefix(path.Ext(w.file.Name), ".") + " files"}, nil
}

func pageName(k int) string { return "page " + strconv.Itoa(k+one) }

// textUnit reads text, Markdown and HTML as they are. Its check is that the bytes read
// are the version's bytes (the SHA-256 was verified on open) and decode as UTF-8.
func (s *Service) textUnit(w *work) unitSpec {
	return unitSpec{Name: "text", Run: func(ctx context.Context, _ bool) (unitWork, error) {
		text := string(w.data)
		method := "read_as_is"
		if w.kind == typeHTML {
			text, method = htmlText(text), "html_text"
		}
		return unitWork{Text: text, Method: method, CheckMethod: "sha256_utf8", CheckResult: "verified " + w.version.SHA256, Passed: utf8.ValidString(text)}, nil
	}}
}

var (
	reScript = regexp.MustCompile(`(?is)<(script|style)[^>]*>.*?</(script|style)>`)
	reBlock  = regexp.MustCompile(`(?i)</?(p|div|br|li|tr|h[1-6]|table|section|article)[^>]*>`)
	reTag    = regexp.MustCompile(`(?s)<[^>]+>`)
)

func htmlText(s string) string {
	s = reScript.ReplaceAllString(s, "")
	s = reBlock.ReplaceAllString(s, "\n")
	s = reTag.ReplaceAllString(s, "")
	return tidyLines(html.UnescapeString(s))
}

// ---- spreadsheets: one Markdown table per sheet; the row and column counts are a note ----

type sheet struct {
	Name string
	Rows [][]string
	// DeclaredRows and DeclaredCols are the file's own counts, read independently.
	DeclaredRows, DeclaredCols int
	// CurrencyLimit lists distinct number display limits in a stable order.
	CurrencyLimit string
}

func (s *Service) sheetUnits(w *work) ([]unitSpec, *precheck, error) {
	var sheets []sheet
	switch strings.ToLower(path.Ext(w.file.Name)) {
	case ".csv":
		// Rows of different lengths are common in bank and ledger exports, so they parse.
		cr := csv.NewReader(bytes.NewReader(w.data))
		cr.FieldsPerRecord = -one
		rows, err := cr.ReadAll()
		if err != nil {
			return nil, &precheck{"damaged", "the CSV does not parse: " + err.Error()}, nil
		}
		lines, cols := csvExtent(w.data)
		sheets = []sheet{{Name: "Sheet 1", Rows: rows, DeclaredRows: lines, DeclaredCols: cols}}
	case ".xls":
		var err error
		sheets, err = readXLS(w.data)
		switch {
		case errors.Is(err, ErrEncrypted):
			return nil, &precheck{"password_protected", "the workbook is password-protected"}, nil
		case errors.Is(err, errDecodeLimit):
			return nil, &precheck{"damaged", err.Error()}, nil
		case err != nil:
			return nil, &precheck{"damaged", "the workbook does not open: " + err.Error()}, nil
		}
	default:
		var err error
		sheets, err = readXLSX(w.data)
		if err != nil {
			return nil, &precheck{"damaged", "the workbook does not open: " + err.Error()}, nil
		}
	}
	var out []unitSpec
	for k := range sheets {
		sh := sheets[k]
		out = append(out, unitSpec{Name: "sheet " + strconv.Itoa(k+one), Run: func(ctx context.Context, _ bool) (unitWork, error) {
			// A sheet that reads always passes; the row and column counts are only a note.
			table := markdownTable(sh.Rows)
			gotRows, gotCols := tableShape(table)
			text := "## " + sh.Name + "\n\n" + table
			result := fmt.Sprintf("rows %d/%d columns %d/%d", gotRows, sh.DeclaredRows, gotCols, sh.DeclaredCols)
			result = withConversionLimit(result, sheetOriginalText(sh.Rows), text)
			if sh.CurrencyLimit != "" {
				if result != "" {
					result += "; "
				}
				result += sh.CurrencyLimit
			}
			return unitWork{
				Text: text, Method: "sheet_table", CheckMethod: "row_column_counts",
				CheckResult: result, Passed: true,
			}, nil
		}})
	}
	if len(out) == 0 {
		return nil, &precheck{"damaged", "the workbook has no sheets"}, nil
	}
	return out, nil, nil
}

func cellText(c string) string {
	c = strings.ReplaceAll(c, "|", `\|`)
	return strings.Join(strings.Fields(c), " ")
}

// markdownTable renders rows; the first row is the header.
func markdownTable(rows [][]string) string {
	cols := zero
	for _, r := range rows {
		cols = max(cols, len(r))
	}
	if len(rows) == 0 || cols == zero {
		return ""
	}
	var b strings.Builder
	line := func(r []string) {
		b.WriteString("|")
		for c := zero; c < cols; c++ {
			v := ""
			if c < len(r) {
				v = cellText(r[c])
			}
			b.WriteString(" " + v + " |")
		}
		b.WriteString("\n")
	}
	line(rows[zero])
	b.WriteString("|" + strings.Repeat(" --- |", cols) + "\n")
	for _, r := range rows[one:] {
		line(r)
	}
	return b.String()
}

// tableShape counts a rendered table's data rows (with its header) and columns.
func tableShape(table string) (rows, cols int) {
	for k, l := range strings.Split(strings.TrimSpace(table), "\n") {
		if k == one || l == "" {
			continue
		}
		rows++
		n := strings.Count(strings.ReplaceAll(l, `\|`, ""), "|") - one
		cols = max(cols, n)
	}
	return rows, cols
}

func readXLSX(data []byte) ([]sheet, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	read := func(name string) ([]byte, error) {
		f, err := zr.Open(name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return readCapped(f)
	}
	formats := readXLSXFormats(zr)
	var shared []string
	if raw, err := read("xl/sharedStrings.xml"); err == nil {
		var sst struct {
			SI []struct {
				T string `xml:"t"`
				R []struct {
					T string `xml:"t"`
				} `xml:"r"`
			} `xml:"si"`
		}
		if err := xml.Unmarshal(raw, &sst); err != nil {
			return nil, err
		}
		for _, si := range sst.SI {
			t := si.T
			for _, r := range si.R {
				t += r.T
			}
			shared = append(shared, t)
		}
	}
	wbRaw, err := read("xl/workbook.xml")
	if err != nil {
		return nil, err
	}
	var wb struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
			RID  string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := xml.Unmarshal(wbRaw, &wb); err != nil {
		return nil, err
	}
	targets := map[string]string{}
	if raw, err := read("xl/_rels/workbook.xml.rels"); err == nil {
		var rels struct {
			R []struct {
				ID     string `xml:"Id,attr"`
				Target string `xml:"Target,attr"`
			} `xml:"Relationship"`
		}
		if err := xml.Unmarshal(raw, &rels); err != nil {
			return nil, err
		}
		for _, r := range rels.R {
			targets[r.ID] = path.Join("xl", strings.TrimPrefix(r.Target, "/xl/"))
		}
	}
	var out []sheet
	for k, sh := range wb.Sheets {
		name := targets[sh.RID]
		if name == "" {
			name = fmt.Sprintf("xl/worksheets/sheet%d.xml", k+one)
		}
		raw, err := read(name)
		if err != nil {
			return nil, err
		}
		var ws struct {
			Dim struct {
				Ref string `xml:"ref,attr"`
			} `xml:"dimension"`
			Rows []struct {
				R     string `xml:"r,attr"`
				Cells []struct {
					Ref    string `xml:"r,attr"`
					Type   string `xml:"t,attr"`
					Style  string `xml:"s,attr"`
					V      string `xml:"v"`
					Inline string `xml:"is>t"`
				} `xml:"c"`
			} `xml:"sheetData>row"`
		}
		if err := xml.Unmarshal(raw, &ws); err != nil {
			return nil, err
		}
		cur := sheet{Name: sh.Name}
		var unappliedCurrency, storedNumbers bool
		if cur.DeclaredRows, cur.DeclaredCols, err = sheetExtent(raw, ws.Dim.Ref); err != nil {
			return nil, err
		}
		// Every padded row and cell counts toward the sheet's cell cap, checked before
		// it is built: a cell at ZZZZZZZ1 or a row at r="100000000" is refused at once.
		budget := sheetCellCap()
		grid := func(rows, cols int) int64 { return int64(rows) * int64(max(cols, one)) }
		widest := zero
		next := one // the sheet's own row number for a row with no r
		for _, r := range ws.Rows {
			idx := next
			if n, err := strconv.Atoi(r.R); err == nil && n >= one {
				idx = n
			}
			next = idx + one
			if len(r.Cells) == zero {
				// A row with only formatting adds nothing to the table.
				continue
			}
			if grid(idx, widest) > budget {
				return nil, fmt.Errorf("%w: sheet %q reaches row %d", errDecodeLimit, sh.Name, idx)
			}
			var row []string
			pos := zero
			for _, c := range r.Cells {
				// A cell may leave out its reference; it then follows the cell before it.
				col := pos
				if n := columnIndex(c.Ref); n >= zero {
					col = n
				}
				pos = col + one
				if grid(max(idx, len(cur.Rows)+one), max(widest, pos)) > budget {
					return nil, fmt.Errorf("%w: sheet %q reaches column %d", errDecodeLimit, sh.Name, pos)
				}
				for len(row) < col {
					row = append(row, "")
				}
				v := c.V
				switch c.Type {
				case "s":
					if n, err := strconv.Atoi(c.V); err == nil && n < len(shared) {
						v = shared[n]
					}
				case "inlineStr":
					v = c.Inline
				default:
					if (c.Type == "" || c.Type == "n") && sheetNumericValue(c.V) {
						code := formats.code(c.Style)
						v = formatSheetNumber(c.V, code)
						if sheetNumberFormatUnresolved(formats, c.Style) {
							storedNumbers = true
						} else if sheetNumericValue(v) && sheetFormatHasCurrency(code) {
							// An expanded exponent can still be a bare number.
							unappliedCurrency = true
						}
					}
				}
				if col < len(row) {
					row[col] = v
				} else {
					row = append(row, v)
				}
			}
			// Rows the sheet skips (1, 3, 7) stay as empty rows, so each row keeps its place.
			for len(cur.Rows) < idx-one {
				cur.Rows = append(cur.Rows, nil)
			}
			cur.Rows = append(cur.Rows, row)
			widest = max(widest, len(row))
		}
		if grid(len(cur.Rows), widest) > budget {
			return nil, fmt.Errorf("%w: sheet %q is %d rows by %d columns", errDecodeLimit, sh.Name, len(cur.Rows), widest)
		}
		var limits []string
		if unappliedCurrency {
			limits = append(limits, "conversion limit: currency formatting was stored with the workbook but not applied")
		}
		if storedNumbers {
			limits = append(limits, storedNumberLimit)
		}
		cur.CurrencyLimit = strings.Join(limits, "; ")
		out = append(out, cur)
	}
	return out, nil
}

// sheetExtent is the check's own count of a worksheet's rows and columns. It comes from
// the sheet's <dimension> ref (A1:C7 is 7 rows by 3 columns), which the writing program
// records apart from the cells. A sheet with no dimension has no count of its own, so the
// XML is read a second time token by token, apart from the parse that builds the table.
// Excel records an empty sheet as A1, which reads as no rows.
func sheetExtent(raw []byte, dim string) (rows, cols int, err error) {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	inData, rowIdx, pos, cells := false, zero, zero, zero
	attr := func(t xml.StartElement, name string) string {
		for _, a := range t.Attr {
			if a.Name.Local == name {
				return a.Value
			}
		}
		return ""
	}
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return zero, zero, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case t.Name.Local == "sheetData":
				inData = true
			case inData && t.Name.Local == "row":
				rowIdx++
				if n, err := strconv.Atoi(attr(t, "r")); err == nil && n >= one {
					rowIdx = n
				}
				pos = zero
			case inData && t.Name.Local == "c":
				col := pos
				if n := columnIndex(attr(t, "r")); n >= zero {
					col = n
				}
				pos = col + one
				cells++
				rows, cols = max(rows, rowIdx), max(cols, pos)
			}
		case xml.EndElement:
			if t.Name.Local == "sheetData" {
				inData = false
			}
		}
	}
	end := strings.ReplaceAll(dim, "$", "")
	if k := strings.LastIndexByte(end, ':'); k >= zero {
		end = end[k+one:]
	}
	r, c := refRow(end), columnIndex(end)+one
	if r < one || c < one || (cells == zero && !strings.Contains(dim, ":")) {
		return rows, cols, nil
	}
	return r, c, nil
}

// refRow reads the row of a cell reference such as C7 (from 1), or 0 when it has none.
func refRow(ref string) int {
	k := strings.IndexFunc(ref, unicode.IsDigit)
	if k < zero {
		return zero
	}
	n, err := strconv.Atoi(ref[k:])
	if err != nil {
		return zero
	}
	return n
}

// csvExtent is the check's own count of a CSV's records and widest record, read from the
// bytes apart from the CSV parser. It follows quotes, so a quoted comma or line break is
// not a new column or row, and skips empty lines as the parser does.
func csvExtent(data []byte) (rows, cols int) {
	inQuote, content, fields := false, false, one
	end := func() {
		if content {
			rows++
			cols = max(cols, fields)
		}
		content, fields = false, one
	}
	for _, b := range data {
		switch {
		case b == '"':
			inQuote, content = !inQuote, true
		case inQuote:
			content = true
		case b == ',':
			fields++
			content = true
		case b == '\n':
			end()
		case b == '\r':
		default:
			content = true
		}
	}
	end()
	return rows, cols
}

// columnIndex reads the column of a cell reference such as C7 (from 0).
// A reference past any real sheet saturates at math.MaxInt32 rather than overflowing,
// so the sheet's cell cap refuses it.
func columnIndex(ref string) int {
	n, letters := zero, int('Z'-'A'+1)
	for _, r := range ref {
		if r < 'A' || r > 'Z' {
			break
		}
		if n > math.MaxInt32/letters {
			return math.MaxInt32
		}
		n = n*letters + int(r-'A'+1)
	}
	return n - one
}

// ---- Word-family documents: wordcraft-cli; a usable conversion is accepted ----

func (s *Service) wordUnits(w *work) ([]unitSpec, *precheck, error) {
	ext := strings.ToLower(path.Ext(w.file.Name))
	locked := &precheck{"password_protected", "the document is password-protected"}
	// A password-protected DOCX is not a zip: Word wraps it in a compound file with an
	// EncryptedPackage stream. It is checked first, so it is not flagged as damaged.
	if ext == ".docx" || ext == ".odt" || ext == ".doc" {
		if _, ok := cfbStream(w.data, "EncryptedPackage"); ok || (bytes.HasPrefix(w.data, cfbMagic) && bytes.Contains(w.data, []byte("EncryptedPackage"))) {
			return nil, locked, nil
		}
	}
	if ext == ".docx" || ext == ".odt" {
		zr, err := zip.NewReader(bytes.NewReader(w.data), int64(len(w.data)))
		if err != nil {
			return nil, &precheck{"damaged", "the document does not open: " + err.Error()}, nil
		}
		if odfEncrypted(zr, int64(len(w.data))) {
			return nil, locked, nil
		}
	}
	return []unitSpec{{Name: "document", Run: func(ctx context.Context, _ bool) (unitWork, error) {
		if s.d.Docs == nil {
			return unitWork{Method: "wordcraft-cli"}, errors.New("wordcraft-cli is not available in this core")
		}
		md, words, pages, err := s.d.Docs.ToMarkdown(ctx, w.file.Name, w.data)
		if err != nil {
			return unitWork{Method: "wordcraft-cli"}, err
		}
		// A conversion that succeeds passes. The word and page counts are kept as a
		// note on the unit; they never pass or fail it. The original bytes stay as
		// stored; conversion limits are reported beside the extracted text.
		gotWords := len(strings.Fields(stripMarkdown(md)))
		result := fmt.Sprintf("converted: words %d (converter says %d) pages %d", gotWords, words, pages)
		if ownWords, ownPages, known := documentCounts(ext, w.data); known {
			result += fmt.Sprintf("; the document says %d words, %d pages", ownWords, ownPages)
		}
		result = withConversionLimit(result, officeVisibleText(w.data), md)
		return unitWork{Text: md, Method: "wordcraft-cli", CheckMethod: "converted", CheckResult: result, Passed: true}, nil
	}}}, nil, nil
}

// documentCounts reads a document's own word and page counts: DOCX and ODT from their
// properties, DOC from its OLE SummaryInformation, RTF from its \info group or, when
// it has none, from an in-package read of its text.
func documentCounts(ext string, data []byte) (words, pages int, ok bool) {
	switch ext {
	case ".doc":
		return docCounts(data)
	case ".rtf":
		return rtfCounts(data)
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return zero, zero, false
	}
	name := "docProps/app.xml"
	if ext == ".odt" {
		name = "meta.xml"
	}
	f, err := zr.Open(name)
	if err != nil {
		return zero, zero, false
	}
	defer f.Close()
	raw, err := readCapped(f)
	if err != nil {
		return zero, zero, false
	}
	if ext == ".odt" {
		m := regexp.MustCompile(`meta:word-count="(\d+)"`).FindSubmatch(raw)
		p := regexp.MustCompile(`meta:page-count="(\d+)"`).FindSubmatch(raw)
		if m == nil {
			return zero, zero, false
		}
		words, _ = strconv.Atoi(string(m[one]))
		if p != nil {
			pages, _ = strconv.Atoi(string(p[one]))
		}
		return words, pages, true
	}
	var app struct {
		Words *int `xml:"Words"`
		Pages int  `xml:"Pages"`
	}
	if err := xml.Unmarshal(raw, &app); err != nil || app.Words == nil {
		return zero, zero, false
	}
	return *app.Words, app.Pages, true
}

var reMarkdownMarks = regexp.MustCompile(`[#*_>\x60|]+`)

func stripMarkdown(md string) string { return reMarkdownMarks.ReplaceAllString(md, " ") }

// ---- PDF pages ----

// ocrPrompt asks the OCR model for one page as Markdown.
const ocrPrompt = "Transcribe this document page to clean GitHub-flavored Markdown. Preserve headings, tables, form fields, stamps, and signature/notary blocks exactly as written. Do not summarize or add commentary. Output ONLY the Markdown."

// A text layer is worth keeping as it is when it has at least layerMinChars
// characters that are not spacing, and at least layerMinRatio of all its characters
// are ASCII letters, digits, spacing or common punctuation. This is the staff
// portal's _is_usable_text(text, 100, 0.6); a garbled or mostly empty layer fails it.
const (
	layerMinChars = zero + 100
	layerMinRatio = 0.6
)

const layerPunct = ".,;:!?'\"`()[]{}<>-_/\\|@#$%&*+=~^"

// usableLayer reports whether text is usable, for a PDF's text layer and
// for a Tesseract read.
func usableLayer(text string) bool {
	if text == "" {
		return false
	}
	total, solid, good := zero, zero, zero
	for _, r := range text {
		total++
		space := unicode.IsSpace(r)
		if !space {
			solid++
		}
		switch {
		case r < utf8.RuneSelf && (space || unicode.IsLetter(r) || unicode.IsDigit(r)):
			good++
		case strings.ContainsRune(layerPunct, r):
			good++
		}
	}
	return solid >= layerMinChars && float64(good)/float64(total) >= layerMinRatio
}

func layerResult(text string) string {
	solid := zero
	for _, r := range text {
		if !unicode.IsSpace(r) {
			solid++
		}
	}
	return fmt.Sprintf("usable text, %d characters", solid)
}

// pagePart is what a model or Tesseract is given for one page: the page's own image
// when it is a scan this reader can decode, or the page as a one-page PDF.
func (w *work) pagePart(k int) (Part, bool, error) {
	if img, mediaType, ok := w.pdf.pageImage(k); ok {
		return Part{MediaType: mediaType, Name: pageName(k), Data: img}, true, nil
	}
	onePage, err := w.pdf.pagePDF(k)
	if err != nil {
		return Part{}, false, err
	}
	return Part{MediaType: "application/pdf", Name: fmt.Sprintf("page-%d.pdf", k+one), Data: onePage}, false, nil
}

// pageUnit reads one PDF page. A page with a usable text
// layer is kept as it is, with no model call and no second read. Any other page goes
// to the OCR model, and the answer is accepted when the model answers. On the final
// attempt, after the retries, the page goes to Tesseract (kept when its read is usable
// text) and then to the second vision model.
func (s *Service) pageUnit(w *work, k int) unitSpec {
	return unitSpec{Name: pageName(k), Tasks: []string{TaskOCR}, Run: func(ctx context.Context, fallback bool) (unitWork, error) {
		layer, lerr := w.pdf.pageText(k)
		if errors.Is(lerr, errDecodeLimit) {
			return unitWork{}, lerr
		}
		if lerr == nil && usableLayer(layer) {
			return unitWork{Text: layer, Method: "text_layer", CheckMethod: "usable_text", CheckResult: layerResult(layer), Passed: true}, nil
		}
		part, image, err := w.pagePart(k)
		if err != nil {
			return unitWork{}, err
		}
		var notes []string
		if fallback && image && s.d.Second != nil {
			text, err := s.d.Second.Read(ctx, part.Data)
			switch {
			case err == nil && usableLayer(text):
				return unitWork{Text: text, Method: s.d.Second.Name(), CheckMethod: "usable_text", CheckResult: layerResult(text), Passed: true}, nil
			case err != nil:
				notes = append(notes, s.d.Second.Name()+": "+err.Error())
			default:
				notes = append(notes, s.d.Second.Name()+": no usable text")
			}
		}
		text, model, err := s.ocrRead(ctx, w, k, part, fallback)
		if err != nil {
			if len(notes) > zero {
				err = fmt.Errorf("%s; %w", strings.Join(notes, "; "), err)
			}
			return unitWork{Method: "ocr", Model: model}, err
		}
		result := "the model answered"
		if len(notes) > zero {
			result = strings.Join(notes, "; ") + "; " + result
		}
		return unitWork{Text: text, Method: "ocr", Model: model, CheckMethod: "answered", CheckResult: result, Passed: true}, nil
	}}
}

// ocrRead has the OCR model read one page; second picks the second vision model.
func (s *Service) ocrRead(ctx context.Context, w *work, k int, part Part, second bool) (string, string, error) {
	resp, err := s.d.Models.Call(ctx, Request{Task: TaskOCR, Check: second, System: ocrPrompt,
		Parts: []Part{{Text: fmt.Sprintf("Page %d of %d.", k+one, w.pdf.pageCount())}, part}, FileID: w.file.ID, MatterID: w.job.MatterID})
	return tidyLines(stripFence(resp.Text)), resp.Provider + "/" + resp.Model, err
}

// stripFence drops a ``` fence a model wraps its whole answer in.
func stripFence(s string) string {
	t := strings.TrimSpace(s)
	if !strings.HasPrefix(t, "```") || !strings.HasSuffix(t, "```") || len(t) < len("``````") {
		return s
	}
	t = strings.TrimSuffix(t, "```")
	if k := strings.IndexByte(t, '\n'); k >= zero {
		return strings.TrimSpace(t[k+one:])
	}
	return ""
}

// ---- photos ----

const photoPrompt = `Describe this photo for a law firm's file. Answer with JSON: {"description": "what it shows", "text": "every word of text visible in it, line by line, exactly"}.`

// photoRead is a photo's description and the text in it. Taken, Camera and Place come
// from the photo's own EXIF data, not from a model.
type photoRead struct {
	Description string `json:"description"`
	Text        string `json:"text"`
	Taken       string `json:"taken,omitempty"`
	Camera      string `json:"camera,omitempty"`
	Place       string `json:"place,omitempty"`
}

func (s *Service) photoUnit(w *work) unitSpec {
	return unitSpec{Name: "photo", Tasks: []string{TaskPhoto}, Run: func(ctx context.Context, fallback bool) (unitWork, error) {
		return s.readPhoto(ctx, w.file.ID, w.job.MatterID, w.file.Name, w.version.MediaType, w.data, fallback)
	}}
}

// readPhoto describes one photo: the vision model's answer is
// kept when it is readable JSON with a description. On the final attempt the photo
// goes to Tesseract (kept when it reads usable text) and then to the second vision
// model. The photo's EXIF date, camera and location are added to whatever is kept.
func (s *Service) readPhoto(ctx context.Context, fileID, matter domain.ID, name, mediaType string, data []byte, fallback bool) (unitWork, error) {
	if mediaType == "" || !strings.HasPrefix(mediaType, "image/") {
		mediaType = "image/" + strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	}
	exif := readEXIF(data)
	var notes []string
	if fallback && s.d.Second != nil {
		img := data
		if png, err := imageAsPNG(data); err == nil {
			img = png
		}
		text, err := s.d.Second.Read(ctx, img)
		switch {
		case err == nil && usableLayer(text):
			read := withEXIF(photoRead{Description: "A photo with text in it. The text was read by " + s.d.Second.Name() + ".", Text: tidyLines(text)}, exif)
			return unitWork{Text: jsonText(read), Method: s.d.Second.Name(), CheckMethod: "usable_text", CheckResult: layerResult(text), Passed: true}, nil
		case err != nil:
			notes = append(notes, s.d.Second.Name()+": "+err.Error())
		default:
			notes = append(notes, s.d.Second.Name()+": no usable text")
		}
	}
	resp, err := s.d.Models.Call(ctx, Request{Task: TaskPhoto, Check: fallback, System: photoPrompt, JSON: true,
		Parts: []Part{{MediaType: mediaType, Name: name, Data: data}}, FileID: fileID, MatterID: matter})
	model := resp.Provider + "/" + resp.Model
	if err != nil {
		if len(notes) > zero {
			err = fmt.Errorf("%s; %w", strings.Join(notes, "; "), err)
		}
		return unitWork{Method: "vision", Model: model}, err
	}
	var read photoRead
	if err := json.Unmarshal([]byte(jsonObject(resp.Text)), &read); err != nil || strings.TrimSpace(read.Description) == "" {
		return unitWork{Method: "vision", Model: model, CheckMethod: "readable_answer", CheckResult: "the answer had no description"}, nil
	}
	read.Description = strings.TrimSpace(read.Description)
	read.Text = tidyLines(read.Text)
	read = withEXIF(read, exif)
	return unitWork{Text: jsonText(read), Method: "vision", Model: model, CheckMethod: "readable_answer", CheckResult: "description read", Passed: true}, nil
}

// withEXIF adds the photo's own date, camera and location to a read, and names them at
// the end of the description so the label and the Markdown copy carry them.
func withEXIF(r photoRead, x exifFacts) photoRead {
	r.Taken, r.Camera, r.Place = x.Taken, x.Camera, x.Place
	if line := x.line(); line != "" {
		r.Description = strings.TrimSpace(r.Description + " " + line)
	}
	return r
}

// jsonObject trims a model answer to its outermost JSON object.
func jsonObject(s string) string {
	start, end := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if start < zero || end < start {
		return s
	}
	return s[start : end+one]
}

// ---- audio ----

type transcript struct {
	Duration float64   `json:"duration"`
	Segments []Segment `json:"segments"`
	Note     string    `json:"note,omitempty"`
}

var reExplained = regexp.MustCompile(`(?i)^\s*[\[(]\s*(silence|silent|music|pause|no speech|inaudible|noise|hold|break|recording paused)[^\])]*[\])]\s*$`)

// coverage is the transcript check: timestamps run the whole recording with no
// unexplained gap longer than maxGap. A segment that says why it is silent explains it.
func coverage(t transcript, maxGap time.Duration) (bool, string) {
	segs := append([]Segment(nil), t.Segments...)
	sort.Slice(segs, func(a, b int) bool { return segs[a].Start < segs[b].Start })
	limit := maxGap.Seconds()
	covered := float64(zero)
	for _, sg := range segs {
		if sg.Start-covered > limit {
			return false, fmt.Sprintf("unexplained gap %s to %s", hms(covered), hms(sg.Start))
		}
		if sg.End > covered {
			covered = sg.End
		}
	}
	if t.Duration-covered > limit {
		return false, fmt.Sprintf("unexplained gap %s to %s", hms(covered), hms(t.Duration))
	}
	return true, fmt.Sprintf("covered %s of %s", hms(covered), hms(t.Duration))
}

func hms(secs float64) string {
	d := time.Duration(secs * float64(secondUnit)).Round(secondUnit)
	h := d / hourUnit
	m := (d % hourUnit) / minuteUnit
	sec := (d % minuteUnit) / secondUnit
	return fmt.Sprintf("%02d:%02d:%02d", h, m, sec)
}

// mediaDuration reads a recording's length: natively for WAV, otherwise with ffprobe.
func (s *Service) mediaDuration(ctx context.Context, name string, data []byte) (time.Duration, error) {
	if d, err := wavDuration(data); err == nil {
		return d, nil
	}
	if strings.EqualFold(path.Ext(name), ".avi") {
		if v, err := readAVI(data); err == nil {
			return v.total, nil
		}
	}
	if s.d.Media == nil {
		return zeroDuration, errors.New("no media tool to read this recording's length")
	}
	p, cleanup, err := tempCopy(name, data)
	if err != nil {
		return zeroDuration, err
	}
	defer cleanup()
	return s.d.Media.Duration(ctx, p)
}

func tempCopy(name string, data []byte) (string, func(), error) {
	f, err := os.CreateTemp("", "doctender-*"+path.Ext(name))
	if err != nil {
		return "", nil, err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(f.Name())
		return "", nil, errors.Join(werr, cerr)
	}
	return f.Name(), func() { _ = os.Remove(f.Name()) }, nil
}

// audioChunks hands a recording to transcription in pieces that each fit one request
// (wire().TranscriptionRequestBytes, under the providers' upload limit), one piece at
// a time, so a long recording is never sent or held whole.
type audioChunks struct {
	none   bool          // the recording has no sound track
	name   string        // the file name sent with each piece
	media  string        // the pieces' media type
	length time.Duration // the recording's length, when known
	step   time.Duration // each piece's length; zero sends the recording as one piece
	read   func(ctx context.Context, from time.Duration) ([]byte, error)
}

func wholeAudio(name, media string, data []byte, length time.Duration) audioChunks {
	return audioChunks{name: name, media: media, length: length, read: func(context.Context, time.Duration) ([]byte, error) { return data, nil }}
}

// wavChunks cuts a WAV held in memory into pieces of at most window, each small enough
// for one request. A WAV that fits one request is sent whole.
func wavChunks(name string, wav []byte, window time.Duration, takes speechFacts) (audioChunks, error) {
	var f wavFormat
	var pcm []byte
	err := riffChunks(wav, "WAVE", func(id string, body []byte) error {
		switch id {
		case "fmt ":
			return binary.Read(bytes.NewReader(body), binary.LittleEndian, &f)
		case "data":
			pcm = body
		}
		return nil
	})
	if err != nil || f.ByteRate == uint32(zero) || f.BlockAlign == uint16(zero) {
		return audioChunks{}, errors.New("not a PCM WAV")
	}
	rate := float64(f.ByteRate)
	length := time.Duration(float64(len(pcm)) / rate * float64(secondUnit))
	limit := takes.limit
	if int64(len(wav)) <= limit {
		return wholeAudio(name, "audio/wav", wav, length), nil
	}
	// Each piece is a WAV of its own: its header counts against the request size too.
	room := limit - int64(len(wavBytes(f, nil)))
	step := min(window, time.Duration(float64(room)/rate*float64(secondUnit)))
	if step <= zeroDuration {
		return audioChunks{}, errors.New("the transcription request size is too small for this recording's sound")
	}
	align := int(f.BlockAlign)
	at := func(d time.Duration) int { return min(len(pcm), int(d.Seconds()*rate)/align*align) }
	return audioChunks{name: name, media: "audio/wav", length: length, step: step, read: func(_ context.Context, from time.Duration) ([]byte, error) {
		return wavBytes(f, pcm[at(from):at(from+step)]), nil
	}}, nil
}

// recordingAudio is how an audio file goes to transcription: a WAV cut in memory, any
// other recording that fits one request as it is, and a longer one in pieces that
// ffmpeg cuts from the file one at a time.
func (s *Service) recordingAudio(ctx context.Context, w *work, check bool) (audioChunks, *precheck, error) {
	takes := s.speechFacts(ctx, check)
	window, err := s.speechWindow(ctx, takes)
	if err != nil {
		return audioChunks{}, nil, err
	}
	if audio, err := wavChunks(w.file.Name, w.data, window, takes); err == nil {
		return audio, nil, nil
	}
	if takes.reads(w.file.Name, len(w.data)) {
		return wholeAudio(w.file.Name, w.version.MediaType, w.data, zeroDuration), nil, nil
	}
	if s.d.Media == nil {
		return audioChunks{}, &precheck{"unsupported_format", "the recording is larger than one transcription request takes, or of another kind, and this core has no ffmpeg to convert it"}, nil
	}
	return s.ffmpegAudio(ctx, w, window, takes, strings.TrimSuffix(w.file.Name, path.Ext(w.file.Name))+".wav")
}

// speechWindow is the longest piece of a recording for one request. A provider that takes a
// whole recording gets it whole.
func (s *Service) speechWindow(ctx context.Context, takes speechFacts) (time.Duration, error) {
	if takes.whole {
		return time.Duration(math.MaxInt64), nil
	}
	return s.duration(ctx, "doctender.audio_check_window")
}

// ffmpegAudio reads the file's length and sound track with ffmpeg and cuts the sound
// one piece per request, each when it is sent.
func (s *Service) ffmpegAudio(ctx context.Context, w *work, window time.Duration, takes speechFacts, name string) (audioChunks, *precheck, error) {
	p, err := w.mediaPath()
	if err != nil {
		return audioChunks{}, nil, err
	}
	length, err := s.d.Media.Duration(ctx, p)
	if pre, err := mediaTrouble(ctx, err, w.file.Name); pre != nil || err != nil {
		return audioChunks{}, pre, err
	}
	has, err := s.d.Media.HasAudio(ctx, p)
	if pre, err := mediaTrouble(ctx, err, w.file.Name); pre != nil || err != nil {
		return audioChunks{}, pre, err
	}
	if !has {
		return audioChunks{none: true, length: length}, nil, nil
	}
	// ffmpeg writes mono 16-bit PCM at the speech rate, plus a header of its own.
	rate := float64(wire().SpeechSampleRate * two)
	room := takes.limit - int64(len(wavBytes(wavFormat{}, nil)))
	step := min(window, time.Duration(float64(room)/rate*float64(secondUnit)))
	return audioChunks{name: name, media: "audio/wav", length: length, step: step, read: func(ctx context.Context, from time.Duration) ([]byte, error) {
		p, err := w.mediaPath()
		if err != nil {
			return nil, err
		}
		return s.d.Media.Audio(ctx, p, from, step)
	}}, nil, nil
}

// mediaTrouble sorts a media tool's error. A missing or unrunnable ffmpeg is not the
// file's fault: the file is held as unsupported, saying so, until ffmpeg is installed
// and the item retried. A stopped run is retried. Only ffmpeg's own refusal of the
// file marks it damaged.
func mediaTrouble(ctx context.Context, err error, name string) (*precheck, error) {
	var exit *exec.ExitError
	switch {
	case err == nil:
		return nil, nil
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
		return &precheck{"unsupported_format", name + " was not read: this core's ffmpeg is missing or cannot run (" + err.Error() + "). The file is not damaged; install ffmpeg, then use Retry."}, nil
	case ctx.Err() != nil:
		return nil, err
	case errors.As(err, &exit):
		return &precheck{"damaged", name + " does not open: " + err.Error()}, nil
	}
	return nil, err
}

// heard is one transcription pass over every piece: the segments on the recording's
// own clock, and the model that heard each piece.
type heard struct {
	segments []Segment
	models   []string
}

func (h heard) model() string {
	var out []string
	for _, m := range h.models {
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return strings.Join(out, "+")
}

// transcribe runs one pass, a piece at a time, putting each piece's segments on the
// recording's clock.
func (s *Service) transcribe(ctx context.Context, w *work, audio audioChunks, check, compared bool) (heard, error) {
	var h heard
	part := zero
	for from := zeroDuration; ; from += audio.step {
		data, err := audio.read(ctx, from)
		if err != nil {
			return h, err
		}
		resp, err := s.d.Models.Call(ctx, Request{Task: TaskTranscription, Check: check, Compared: compared, Parts: []Part{{MediaType: audio.media, Name: audio.name, Data: data}},
			FileID: w.file.ID, MatterID: w.job.MatterID})
		if err != nil {
			return h, err
		}
		h.models = append(h.models, resp.Provider+"/"+resp.Model)
		part++
		for _, sg := range resp.Segments {
			if sg.Speaker != "" && (from > zeroDuration || audio.step > zeroDuration && audio.step < audio.length) {
				// The provider names the voices of each piece afresh.
				sg.Speaker = fmt.Sprintf("%s (part %d)", sg.Speaker, part)
			}
			sg.Start += from.Seconds()
			sg.End += from.Seconds()
			h.segments = append(h.segments, sg)
		}
		if audio.step <= zeroDuration || from+audio.step >= audio.length {
			return h, nil
		}
	}
}

// transcriptUnit transcribes a recording and accepts the transcript when it covers
// the recording: timestamps run its whole length with no unexplained gap longer than
// doctender.audio_max_gap. There is no second transcription to compare against. On the
// final attempt the second transcription model hears it, where one is set and answers,
// and otherwise the model hears it once more.
// again prepares the recording for that second model, which can take it in another form.
func (s *Service) transcriptUnit(w *work, audio audioChunks, again func(context.Context) (audioChunks, *precheck, error)) unitSpec {
	return unitSpec{Name: "transcript", Tasks: []string{TaskTranscription}, Run: func(ctx context.Context, fallback bool) (unitWork, error) {
		maxGap, err := s.duration(ctx, "doctender.audio_max_gap")
		if err != nil {
			return unitWork{}, err
		}
		length := audio.length
		if length <= zeroDuration {
			if length, err = s.mediaDuration(ctx, w.file.Name, w.data); err != nil {
				return unitWork{Method: "speech_to_text"}, err
			}
		}
		if audio.none {
			t := transcript{Duration: length.Seconds(), Note: "The recording has no audio track."}
			return unitWork{Text: jsonText(t), Method: "speech_to_text", CheckMethod: "no_audio_track", CheckResult: "no audio track", Passed: true}, nil
		}
		hears := audio
		if fallback {
			second, pre, err := again(ctx)
			if err != nil {
				return unitWork{Method: "speech_to_text"}, err
			}
			if pre == nil {
				hears = second
			}
		}
		heard, err := s.transcribe(ctx, w, hears, fallback, false)
		if fallback && err != nil && ctx.Err() == nil {
			// No second listener is set, or it can't answer now.
			heard, err = s.transcribe(ctx, w, audio, false, false)
		}
		model := heard.model()
		if err != nil {
			return unitWork{Method: "speech_to_text", Model: model}, err
		}
		t := transcript{Duration: length.Seconds(), Segments: heard.segments}
		ok, result := coverage(t, maxGap)
		return unitWork{Text: jsonText(t), Method: "speech_to_text", Model: model, CheckMethod: "coverage", CheckResult: result, Passed: ok}, nil
	}}
}

// transcriptLines prints a transcript: one line per
// segment, [hh:mm:ss] then the speaker, if known, then what was said.
func transcriptLines(t transcript) string {
	var b strings.Builder
	if t.Note != "" {
		b.WriteString(t.Note + "\n")
	}
	segs := append([]Segment(nil), t.Segments...)
	sort.SliceStable(segs, func(a, c int) bool { return segs[a].Start < segs[c].Start })
	for _, sg := range segs {
		line := "[" + hms(sg.Start) + "] "
		if sg.Speaker != "" {
			line += sg.Speaker + ": "
		}
		b.WriteString(line + strings.Join(strings.Fields(sg.Text), " ") + "\n")
	}
	return strings.TrimSpace(b.String())
}

// ---- video: frames a segment at a time, the transcript, then one write-up ----

// screenFrame is what a video stretch shows. A stretch read as one segment is one
// screenFrame at the segment's start, its description the segment's account.
type screenFrame struct {
	At          float64 `json:"at"`
	Description string  `json:"description"`
	Text        string  `json:"text"`
}

// unitWriteUp is the video's unified write-up, read after the frames and transcript.
const unitWriteUp = "write-up"

// fallbackFrames is how many evenly spaced frames of a segment the second vision model
// sees on the final attempt.
const fallbackFrames = zero + 10

// videoUnits reads a video: the sound for the transcript,
// then one unit per doctender.video_segment of frames (one frame every
// doctender.video_frame_interval, 120 frames for two minutes) each read in one vision
// call, then one write-up of the whole recording. A Zoom recording gets the transcript
// only.
func (s *Service) videoUnits(ctx context.Context, w *work) ([]unitSpec, *precheck, error) {
	interval, err := s.duration(ctx, "doctender.video_frame_interval")
	if err != nil {
		return nil, nil, err
	}
	segment, err := s.duration(ctx, "doctender.video_segment")
	if err != nil {
		return nil, nil, err
	}
	wavName := strings.TrimSuffix(w.file.Name, path.Ext(w.file.Name)) + ".wav"
	var sound func(ctx context.Context, check bool) (audioChunks, *precheck, error)
	var total time.Duration
	var frames func(ctx context.Context, from, to time.Duration, each func(Frame) error) error
	var avi *aviVideo
	if strings.EqualFold(path.Ext(w.file.Name), ".avi") {
		avi, _ = readAVI(w.data)
	}
	switch {
	case avi != nil:
		total = avi.total
		sound = func(ctx context.Context, check bool) (audioChunks, *precheck, error) {
			if avi.audio == nil {
				return audioChunks{none: true, length: total}, nil, nil
			}
			takes := s.speechFacts(ctx, check)
			window, err := s.speechWindow(ctx, takes)
			if err != nil {
				return audioChunks{}, nil, err
			}
			audio, err := wavChunks(wavName, avi.audio, window, takes)
			if err != nil {
				return audioChunks{}, &precheck{"damaged", "the video's sound track does not open: " + err.Error()}, nil
			}
			return audio, nil, nil
		}
		frames = func(_ context.Context, from, to time.Duration, each func(Frame) error) error {
			return avi.frames(from, to, interval, each)
		}
	case s.d.Media == nil:
		return nil, &precheck{"unsupported_format", "this core has no video reader for " + w.file.Name}, nil
	default:
		sound = func(ctx context.Context, check bool) (audioChunks, *precheck, error) {
			takes := s.speechFacts(ctx, check)
			window, err := s.speechWindow(ctx, takes)
			if err != nil {
				return audioChunks{}, nil, err
			}
			return s.ffmpegAudio(ctx, w, window, takes, wavName)
		}
		frames = func(ctx context.Context, from, to time.Duration, each func(Frame) error) error {
			p, err := w.mediaPath()
			if err != nil {
				return err
			}
			return s.d.Media.Frames(ctx, p, from, to-from, interval, each)
		}
	}
	audio, pre, err := sound(ctx, false)
	if pre != nil || err != nil {
		return nil, pre, err
	}
	if avi == nil {
		total = audio.length
	}
	specs := []unitSpec{s.transcriptUnit(w, audio, func(ctx context.Context) (audioChunks, *precheck, error) { return sound(ctx, true) })}
	if zoomRecording(w.file) {
		return specs, nil, nil
	}
	n := zero
	for from := zeroDuration; from < total; from += segment {
		n++
		specs = append(specs, s.segmentUnit(w, n, from, min(from+segment, total), interval, frames))
	}
	specs = append(specs, s.writeUpUnit(w, total))
	return specs, nil, nil
}

// zoomRecording is a Zoom meeting recording: transcript only, no frames or write-up.
func zoomRecording(f files.FileView) bool { return strings.EqualFold(f.Source, "zoom") }

// segmentUnit reads one stretch of a video: every frame in it, in order and labeled
// with its second from the start of the recording, in one vision call. On the final
// attempt the second vision model reads ten evenly spaced frames of the stretch.
func (s *Service) segmentUnit(w *work, n int, from, to, interval time.Duration,
	frames func(ctx context.Context, from, to time.Duration, each func(Frame) error) error) unitSpec {
	return unitSpec{Name: "frames " + hms(from.Seconds()), Tasks: []string{TaskPhoto}, Run: func(ctx context.Context, fallback bool) (unitWork, error) {
		var got []Frame
		if err := frames(ctx, from, to, func(f Frame) error { got = append(got, f); return nil }); err != nil {
			return unitWork{Method: "vision_segment"}, err
		}
		heading := fmt.Sprintf("Segment %d (%s to %s)", n, mss(from.Seconds()), mss(to.Seconds()))
		if len(got) == zero {
			out := []screenFrame{{At: from.Seconds(), Description: heading + "\n\nNo frames in this stretch."}}
			return unitWork{Text: jsonText(out), Method: "vision_segment", CheckMethod: "answered", CheckResult: "no frames", Passed: true}, nil
		}
		system := segmentPrompt(got, interval)
		if fallback {
			got = evenly(got, fallbackFrames)
			system = fmt.Sprintf("These are frames from one video segment, in order, covering %s to %s (absolute times from the start of the recording). Describe the setting, people and actions factually.",
				mss(got[zero].At.Seconds()), mss(got[len(got)-one].At.Seconds()))
		}
		var parts []Part
		for _, f := range got {
			name := "frame.png"
			if f.MediaType == "image/jpeg" {
				name = "frame.jpg"
			}
			parts = append(parts, Part{Text: fmt.Sprintf("t=%ds", int(math.Round(f.At.Seconds())))}, Part{MediaType: f.MediaType, Name: name, Data: f.Data})
		}
		resp, err := s.d.Models.Call(ctx, Request{Task: TaskPhoto, Check: fallback, System: system, Parts: parts, FileID: w.file.ID, MatterID: w.job.MatterID})
		model := resp.Provider + "/" + resp.Model
		if err != nil {
			return unitWork{Method: "vision_segment", Model: model}, err
		}
		text := convertTMarks(stripFence(resp.Text))
		if strings.TrimSpace(text) == "" {
			return unitWork{Method: "vision_segment", Model: model, CheckMethod: "answered", CheckResult: "the answer was empty"}, nil
		}
		out := []screenFrame{{At: from.Seconds(), Description: heading + "\n\n" + strings.TrimSpace(text)}}
		return unitWork{Text: jsonText(out), Method: "vision_segment", Model: model, CheckMethod: "answered",
			CheckResult: fmt.Sprintf("%d frames read", len(got)), Passed: true}, nil
	}}
}

// segmentPrompt asks the vision model to describe one segment's frames in order.
func segmentPrompt(got []Frame, interval time.Duration) string {
	first, last := int(math.Round(got[zero].At.Seconds())), int(math.Round(got[len(got)-one].At.Seconds()))
	fps := float64(secondUnit) / float64(interval)
	return fmt.Sprintf("The following are %d still frames extracted at %g frame(s) per second, in chronological order, from one continuous video segment covering t=%ds to t=%ds. "+
		"Treat them as one time sequence, not separate images. Describe the setting, the people or subjects, and any actions or notable changes over time. "+
		"If a distinct action begins and ends, state the approximate start and stop seconds using the frame labels. Be concrete and factual; do not speculate beyond what is visible.",
		len(got), fps, first, last)
}

// evenly picks k items spanning the list, the first and last included.
func evenly[T any](items []T, k int) []T {
	n := len(items)
	if n <= k || k <= zero {
		return items
	}
	if k == one {
		return []T{items[(n-one)/two]}
	}
	den := k - one
	var out []T
	prev := -one
	for i := zero; i < k; i++ {
		idx := (i*(n-one)*two + den) / (two * den)
		if idx != prev {
			out = append(out, items[idx])
			prev = idx
		}
	}
	return out
}

// mss is seconds from the start of a recording as m:ss (minutes may pass 59).
func mss(secs float64) string {
	n := int(math.Round(math.Max(secs, float64(zero))))
	return fmt.Sprintf("%d:%02d", n/sixty, n%sixty)
}

const sixty = zero + 60

// sixtyFourBits is float64's size for strconv.
const sixtyFourBits = zero + 64

// BIFF8 string option flags: two-byte characters, an extended (phonetic) block, rich text runs.
const (
	xlsNone = byte(zero)
	xlsWide = byte(zero) + 1
	xlsExt  = byte(zero) + 4
	xlsRich = byte(zero) + 8
)

var reTMark = regexp.MustCompile(`(?i)\bt=\s*(\d+)(?:\s*s\b)?(?:\s*([\x{2013}\x{2014}\-])\s*(?:t=\s*)?(\d+)(?:\s*s\b)?)?(\s+onward\b)?`)

// convertTMarks turns every t= time a vision answer gives into m:ss, and drops bold
// markers.
func convertTMarks(text string) string {
	out := reTMark.ReplaceAllStringFunc(text, func(m string) string {
		g := reTMark.FindStringSubmatch(m)
		a, _ := strconv.Atoi(g[one])
		switch {
		case g[three] != "":
			b, _ := strconv.Atoi(g[three])
			return mss(float64(a)) + "-" + mss(float64(b))
		case g[four] != "":
			return mss(float64(a)) + " onward"
		}
		return mss(float64(a))
	})
	return strings.ReplaceAll(out, "**", "")
}

// writeUpSections are the write-up's sections, in order.
var writeUpSections = []string{"Overview", "Chronological account", "Key moments", "Gaps and inconsistencies"}

// writeUpPrompt asks for a video's write-up in writeUpSections order. The
// recording's length and date are its only substitutions.
func writeUpPrompt(length float64, recorded string) string {
	when := ""
	if recorded != "" {
		when = ", recorded " + recorded
	}
	return "You are preparing a factual evidence write-up of ONE continuous " + mss(length) + " video" + when + " for an attorney. " +
		"Below are (1) visual descriptions of every 2-minute segment, times in minutes:seconds from the start " +
		"of the recording, and (2) the full time-stamped audio transcript, times in hh:mm:ss from the start of " +
		"the same recording. Both count from the same zero; 00:07:57 in the transcript is 7:57 in the video. " +
		"Write every time as m:ss.\n" +
		"Write ONE unified account of the entire video. Use plain markdown headings (## Heading), no bold on " +
		"headings. Sections:\n" +
		"## Overview: one paragraph: what the recording is, date, duration, who is present, what happens overall.\n" +
		"## Chronological account: the full sequence from 0:00 to the end in order, merging what is seen with " +
		"what is said at the same time. Each paragraph starts with its time range. Put the spoken content in " +
		"the paragraph for the time it was spoken; do not describe video only. Cover every phase.\n" +
		"## Key moments: a table Time | Event | Source (video, audio, or both). Include every legally " +
		"significant statement or event: arrests, rights advisements, consent or refusal, admissions and " +
		"denials, any description of force, resistance or weapons, searches and consent statements, custody " +
		"and release statements, warrants, threats, and transport.\n" +
		"## Gaps and inconsistencies: where visual and audio accounts conflict, garbled or uncertain " +
		"transcription, likely misidentification of seats or people (camera views may switch), and what the " +
		"video does not show.\n" +
		"Be factual. Do not speculate beyond the record. Quote short spoken phrases only where wording " +
		"matters. Do not use em dashes."
}

// writeUpUnit writes one unified account of the whole video from the segments and the
// transcript read before it. It is accepted when it has an Overview. A segment or
// transcript that could not be read is named as such in what the model is given.
func (s *Service) writeUpUnit(w *work, total time.Duration) unitSpec {
	return unitSpec{Name: unitWriteUp, Tasks: []string{TaskLabeling}, Run: func(ctx context.Context, fallback bool) (unitWork, error) {
		units, err := s.units(ctx, w.job.ID)
		if err != nil {
			return unitWork{}, err
		}
		segments, said := videoReads(units)
		body := "(1) visual descriptions of every 2-minute segment\n\n" + segments + "\n\n(2) full time-stamped audio transcript\n\n" + said
		resp, err := s.d.Models.Call(ctx, Request{Task: TaskLabeling, Check: fallback, System: writeUpPrompt(total.Seconds(), recordingDate(w.file.Name)),
			Parts: []Part{{Text: body}}, FileID: w.file.ID, MatterID: w.job.MatterID})
		model := resp.Provider + "/" + resp.Model
		if err != nil {
			return unitWork{Method: "write_up", Model: model}, err
		}
		text := convertTMarks(postprocessWriteUp(stripFence(resp.Text)))
		if markdownSection(text, "Overview") == "" {
			return unitWork{Method: "write_up", Model: model, CheckMethod: "has_overview", CheckResult: "the write-up has no Overview"}, nil
		}
		return unitWork{Text: text, Method: "write_up", Model: model, CheckMethod: "has_overview", CheckResult: "write-up with an Overview", Passed: true}, nil
	}}
}

// videoReads is what a video's units read: the segment accounts in order, and the
// transcript as lines. A unit that did not pass is named as unread.
func videoReads(units []Unit) (segments, said string) {
	var parts []string
	said = "(the transcript could not be read)"
	for _, u := range units {
		switch {
		case u.Name == "transcript" && u.Status == unitPassed:
			var t transcript
			if json.Unmarshal([]byte(u.Text), &t) == nil {
				said = transcriptLines(t)
				if said == "" {
					said = "(no speech in the recording)"
				}
			}
		case strings.HasPrefix(u.Name, "frames "):
			if u.Status != unitPassed {
				parts = append(parts, "## Segment at "+strings.TrimPrefix(u.Name, "frames ")+"\n\n(this stretch could not be read)")
				continue
			}
			var fs []screenFrame
			_ = json.Unmarshal([]byte(u.Text), &fs)
			for _, f := range fs {
				parts = append(parts, "## "+f.Description)
			}
		}
	}
	if len(parts) == zero {
		return "(no frames)", said
	}
	return strings.Join(parts, "\n\n"), said
}

var reTrailingDate = regexp.MustCompile(`-(\d{4}-\d{2}-\d{2})$`)

// recordingDate is the date at the end of a recording's name, as Doc Tender names
// files, or "".
func recordingDate(name string) string {
	stem := strings.TrimSuffix(path.Base(name), path.Ext(name))
	if m := reTrailingDate.FindStringSubmatch(stem); m != nil {
		return m[one]
	}
	return ""
}

var (
	reBareBold    = regexp.MustCompile(`^\s*\*\*([^*]+)\*\*\s*$`)
	reHeadLine    = regexp.MustCompile(`^(\s*)(#{1,6})\s*(.*)$`)
	reEmDash      = regexp.MustCompile("[ \t]*\u2014[ \t]*")
	reSectionHead = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
)

// postprocessWriteUp unwraps heading markup and replaces an em dash with a comma.
func postprocessWriteUp(text string) string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = reEmDash.ReplaceAllString(line, ", ")
		bare := reBareBold.FindStringSubmatch(line)
		line = strings.ReplaceAll(line, "**", "")
		if bare != nil {
			inner := strings.TrimSpace(bare[one])
			if m := reHeadLine.FindStringSubmatch(inner); m != nil && strings.TrimSpace(m[three]) != "" {
				line = m[two] + " " + strings.TrimSpace(m[three])
			} else if slices.Contains(writeUpSections, inner) {
				line = "## " + inner
			} else {
				line = inner
			}
		} else if m := reHeadLine.FindStringSubmatch(line); m != nil && strings.TrimSpace(m[three]) != "" {
			line = m[one] + m[two] + " " + strings.TrimSpace(m[three])
		}
		out = append(out, line)
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// markdownSection is the body under a heading named title (before any ":"), deeper
// headings included, up to the next heading at its level or above.
func markdownSection(md, title string) string {
	var buf []string
	on, level := false, zero
	want := strings.ToLower(title)
	for _, ln := range strings.Split(md, "\n") {
		if m := reSectionHead.FindStringSubmatch(strings.TrimSpace(ln)); m != nil {
			lvl := len(m[one])
			name, _, _ := strings.Cut(m[two], ":")
			if on {
				if lvl <= level {
					break
				}
				buf = append(buf, ln)
				continue
			}
			if strings.ToLower(strings.TrimSpace(name)) == want {
				on, level = true, lvl
			}
			continue
		}
		if on {
			buf = append(buf, ln)
		}
	}
	return strings.TrimSpace(strings.Join(buf, "\n"))
}

// ---- agreement ----

// words normalizes text for comparison: lower case letters and digits only.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// similarity is 1 minus the word-level edit distance over the longer text's length.
func similarity(a, b string) float64 {
	wa, wb := words(a), words(b)
	n := max(len(wa), len(wb))
	if n == zero {
		return float64(one)
	}
	prev := make([]int, len(wb)+one)
	cur := make([]int, len(wb)+one)
	for j := range prev {
		prev[j] = j
	}
	for i := one; i <= len(wa); i++ {
		cur[zero] = i
		for j := one; j <= len(wb); j++ {
			cost := one
			if wa[i-one] == wb[j-one] {
				cost = zero
			}
			cur[j] = min(prev[j]+one, cur[j-one]+one, prev[j-one]+cost)
		}
		prev, cur = cur, prev
	}
	return float64(one) - float64(prev[len(wb)])/float64(n)
}

// odfEncrypted reports an OpenDocument package whose manifest lists encryption data,
// which is how a password-protected ODT stays a zip. The read is bounded by the size
// of the file itself.
func odfEncrypted(zr *zip.Reader, limit int64) bool {
	for _, f := range zr.File {
		if f.Name != "META-INF/manifest.xml" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return false
		}
		defer rc.Close()
		body, err := io.ReadAll(io.LimitReader(rc, limit))
		return err == nil && bytes.Contains(body, []byte("encryption-data"))
	}
	return false
}

// ---- legacy Excel workbooks (.xls, BIFF8) ----

// BIFF8 record types this reader uses (MS-XLS 2.3). They are facts of the format.
const (
	xlsBOF        = uint16(zero) + 0x0809
	xlsEOF        = uint16(zero) + 0x000A
	xlsFilePass   = uint16(zero) + 0x002F
	xlsBoundSheet = uint16(zero) + 0x0085
	xlsSST        = uint16(zero) + 0x00FC
	xlsContinue   = uint16(zero) + 0x003C
	xlsLabelSST   = uint16(zero) + 0x00FD
	xlsLabel      = uint16(zero) + 0x0204
	xlsNumber     = uint16(zero) + 0x0203
	xlsRK         = uint16(zero) + 0x027E
	xlsMulRK      = uint16(zero) + 0x00BD
	xlsFormula    = uint16(zero) + 0x0006
	xlsString     = uint16(zero) + 0x0207
	xlsBoolErr    = uint16(zero) + 0x0205
	xlsBIFF8      = uint16(zero) + 0x0600
	xlsHeader     = zero + 4
	xlsCellHead   = zero + 6
	xlsHundred    = float64(zero) + 100
	xlsSheetType  = zero + 5 // BOUNDSHEET8's dt byte
	xlsResultHigh = zero + 6 // a FORMULA result whose bytes 6 and 7 are 0xFFFF is not a number
	xlsRKInt      = uint32(zero) + 2
	xlsRKCents    = uint32(zero) + 1
	xlsRKFlags    = uint32(zero) + 3
)

// xlsRecord is one BIFF record: its type and body.
type xlsRecord struct {
	id   uint16
	body []byte
}

// xlsRecords reads records from off until an EOF record or the end of the stream.
func xlsRecords(stream []byte, off int) ([]xlsRecord, error) {
	var out []xlsRecord
	for off+xlsHeader <= len(stream) {
		id := binary.LittleEndian.Uint16(stream[off:])
		n := int(binary.LittleEndian.Uint16(stream[off+two:]))
		if off+xlsHeader+n > len(stream) {
			return out, errors.New("a record runs past the end of the workbook")
		}
		out = append(out, xlsRecord{id, stream[off+xlsHeader : off+xlsHeader+n]})
		off += xlsHeader + n
		if id == xlsEOF {
			return out, nil
		}
	}
	return out, nil
}

// xlsChunks reads BIFF data that may run on into CONTINUE records: a string's
// characters that cross into the next record start again with an options byte.
type xlsChunks struct {
	chunks [][]byte
	ci, at int
}

func (r *xlsChunks) next() bool {
	for r.ci < len(r.chunks) && r.at >= len(r.chunks[r.ci]) {
		r.ci, r.at = r.ci+one, zero
	}
	return r.ci < len(r.chunks)
}

func (r *xlsChunks) bytes(n int) ([]byte, error) {
	out := make([]byte, zero, n)
	for len(out) < n {
		if !r.next() {
			return nil, errors.New("a string runs past the end of the workbook")
		}
		c := r.chunks[r.ci]
		take := min(n-len(out), len(c)-r.at)
		out = append(out, c[r.at:r.at+take]...)
		r.at += take
	}
	return out, nil
}

func (r *xlsChunks) u16() (uint16, error) {
	b, err := r.bytes(two)
	if err != nil {
		return uint16(zero), err
	}
	return binary.LittleEndian.Uint16(b), nil
}

func (r *xlsChunks) u32() (uint32, error) {
	b, err := r.bytes(four)
	if err != nil {
		return uint32(zero), err
	}
	return binary.LittleEndian.Uint32(b), nil
}

// str reads an XLUnicodeRichExtendedString (MS-XLS 2.5.293).
func (r *xlsChunks) str() (string, error) {
	cch, err := r.u16()
	if err != nil {
		return "", err
	}
	opt, err := r.bytes(one)
	if err != nil {
		return "", err
	}
	wide, ext, rich := opt[zero]&xlsWide != xlsNone, opt[zero]&xlsExt != xlsNone, opt[zero]&xlsRich != xlsNone
	runs, extLen := uint16(zero), uint32(zero)
	if rich {
		if runs, err = r.u16(); err != nil {
			return "", err
		}
	}
	if ext {
		if extLen, err = r.u32(); err != nil {
			return "", err
		}
	}
	var units []uint16
	for left := int(cch); left > zero; {
		if !r.next() {
			return "", errors.New("a string runs past the end of the workbook")
		}
		if r.at == zero && r.ci > zero && len(units) > zero {
			// The characters run on into a CONTINUE record, which repeats the width flag.
			wide = r.chunks[r.ci][zero]&xlsWide != xlsNone
			r.at = one
			continue
		}
		per := one
		if wide {
			per = two
		}
		n := min(left, (len(r.chunks[r.ci])-r.at)/per)
		if n == zero {
			return "", errors.New("a string's characters are cut")
		}
		b, _ := r.bytes(n * per)
		for k := zero; k < n; k++ {
			if wide {
				units = append(units, binary.LittleEndian.Uint16(b[k*two:]))
			} else {
				units = append(units, uint16(b[k]))
			}
		}
		left -= n
	}
	if _, err := r.bytes(int(runs)*four + int(extLen)); err != nil {
		return "", err
	}
	return string(utf16.Decode(units)), nil
}

// xlsShortString reads a ShortXLUnicodeString (sheet names): one length byte.
func xlsShortString(b []byte) string {
	if len(b) < two {
		return ""
	}
	n, wide := int(b[zero]), b[one]&xlsWide != xlsNone
	b = b[two:]
	if !wide {
		return string(latin1(b[:min(n, len(b))]))
	}
	var units []uint16
	for k := zero; k < n && k*two+one < len(b); k++ {
		units = append(units, binary.LittleEndian.Uint16(b[k*two:]))
	}
	return string(utf16.Decode(units))
}

// xlsLongString reads an XLUnicodeString in one record (LABEL, STRING).
func xlsLongString(b []byte) string {
	r := &xlsChunks{chunks: [][]byte{b}}
	cch, err := r.u16()
	if err != nil {
		return ""
	}
	opt, err := r.bytes(one)
	if err != nil {
		return ""
	}
	if opt[zero]&xlsWide == xlsNone {
		raw, _ := r.bytes(min(int(cch), len(b)-three))
		return string(latin1(raw))
	}
	raw, _ := r.bytes(min(int(cch)*two, (len(b)-three)/two*two))
	var units []uint16
	for k := zero; k+one < len(raw); k += two {
		units = append(units, binary.LittleEndian.Uint16(raw[k:]))
	}
	return string(utf16.Decode(units))
}

func latin1(b []byte) []rune {
	out := make([]rune, len(b))
	for k, c := range b {
		out[k] = rune(c)
	}
	return out
}

// rkNumber decodes an RK value (MS-XLS 2.5.217).
func rkNumber(rk uint32) float64 {
	var v float64
	if rk&xlsRKInt != uint32(zero) {
		v = float64(int32(rk) >> two)
	} else {
		v = math.Float64frombits(uint64(rk&^xlsRKFlags) << (eight * four))
	}
	if rk&xlsRKCents != uint32(zero) {
		v /= xlsHundred
	}
	return v
}

func xlsNumberText(v float64) string { return strconv.FormatFloat(v, 'f', -one, sixtyFourBits) }

// readXLS reads a legacy Excel (BIFF8) workbook's worksheets as tables. A workbook
// with a FILEPASS record is password-protected and returns ErrEncrypted.
func readXLS(data []byte) ([]sheet, error) {
	stream, ok := cfbStream(data, "Workbook")
	if !ok {
		if _, old := cfbStream(data, "Book"); old {
			return nil, errors.New("this is an Excel 5 or older workbook, which Doc Tender does not read")
		}
		return nil, errors.New("not an Excel workbook")
	}
	globals, err := xlsRecords(stream, zero)
	if err != nil {
		return nil, err
	}
	if len(globals) == zero || globals[zero].id != xlsBOF || len(globals[zero].body) < two {
		return nil, errors.New("the workbook has no beginning record")
	}
	if v := binary.LittleEndian.Uint16(globals[zero].body); v != xlsBIFF8 {
		return nil, errors.New("this is an Excel 5 or older workbook, which Doc Tender does not read")
	}
	type bound struct {
		name string
		pos  int
	}
	var sheets []bound
	var shared []string
	for k, rec := range globals {
		switch rec.id {
		case xlsFilePass:
			return nil, ErrEncrypted
		case xlsBoundSheet:
			if len(rec.body) < xlsCellHead+two {
				continue
			}
			// Only worksheets (type 0); chart and macro sheets have no cells to read.
			if rec.body[xlsSheetType] != byte(zero) {
				continue
			}
			sheets = append(sheets, bound{xlsShortString(rec.body[xlsCellHead:]), int(binary.LittleEndian.Uint32(rec.body))})
		case xlsSST:
			chunks := [][]byte{rec.body}
			for _, c := range globals[k+one:] {
				if c.id != xlsContinue {
					break
				}
				chunks = append(chunks, c.body)
			}
			r := &xlsChunks{chunks: chunks}
			if _, err := r.u32(); err != nil {
				return nil, err
			}
			unique, err := r.u32()
			if err != nil {
				return nil, err
			}
			for n := uint32(zero); n < unique; n++ {
				s, err := r.str()
				if err != nil {
					return nil, err
				}
				shared = append(shared, s)
			}
		}
	}
	var out []sheet
	budget := sheetCellCap()
	for _, b := range sheets {
		if b.pos < zero || b.pos >= len(stream) {
			return nil, fmt.Errorf("sheet %q starts past the end of the workbook", b.name)
		}
		recs, err := xlsRecords(stream, b.pos)
		if err != nil {
			return nil, err
		}
		cells := map[[2]int]string{}
		rows, cols := zero, zero
		put := func(r, c int, v string) error {
			rows, cols = max(rows, r+one), max(cols, c+one)
			if int64(rows)*int64(cols) > budget {
				return fmt.Errorf("%w: sheet %q reaches row %d, column %d", errDecodeLimit, b.name, rows, cols)
			}
			cells[[2]int{r, c}] = v
			return nil
		}
		pending := [2]int{-one, -one}
		for _, rec := range recs {
			body := rec.body
			if rec.id != xlsString && rec.id != xlsContinue {
				pending = [2]int{-one, -one}
			}
			if len(body) < four {
				continue
			}
			row, col := int(binary.LittleEndian.Uint16(body)), int(binary.LittleEndian.Uint16(body[two:]))
			var v string
			switch rec.id {
			case xlsLabelSST:
				if len(body) < xlsCellHead+four {
					continue
				}
				if n := int(binary.LittleEndian.Uint32(body[xlsCellHead:])); n < len(shared) {
					v = shared[n]
				}
			case xlsLabel:
				v = xlsLongString(body[xlsCellHead:])
			case xlsNumber:
				if len(body) < xlsCellHead+eight {
					continue
				}
				v = xlsNumberText(math.Float64frombits(binary.LittleEndian.Uint64(body[xlsCellHead:])))
			case xlsRK:
				if len(body) < xlsCellHead+four {
					continue
				}
				v = xlsNumberText(rkNumber(binary.LittleEndian.Uint32(body[xlsCellHead:])))
			case xlsMulRK:
				// ixfe and RK pairs, six bytes each, then the last column (two bytes).
				for k, c := four, col; k+xlsCellHead+two <= len(body); k, c = k+xlsCellHead, c+one {
					if err := put(row, c, xlsNumberText(rkNumber(binary.LittleEndian.Uint32(body[k+two:])))); err != nil {
						return nil, err
					}
				}
				continue
			case xlsBoolErr:
				if len(body) < xlsCellHead+two {
					continue
				}
				switch {
				case body[xlsCellHead+one] != byte(zero):
					v = "#ERROR"
				case body[xlsCellHead] != byte(zero):
					v = "TRUE"
				default:
					v = "FALSE"
				}
			case xlsFormula:
				if len(body) < xlsCellHead+eight {
					continue
				}
				res := body[xlsCellHead : xlsCellHead+eight]
				if res[xlsResultHigh] == math.MaxUint8 && res[xlsResultHigh+one] == math.MaxUint8 {
					switch res[zero] {
					case byte(zero): // a string, in the STRING record that follows
						pending = [2]int{row, col}
						continue
					case byte(one):
						v = "FALSE"
						if res[two] != byte(zero) {
							v = "TRUE"
						}
					case byte(two):
						v = "#ERROR"
					default:
						continue
					}
				} else {
					v = xlsNumberText(math.Float64frombits(binary.LittleEndian.Uint64(res)))
				}
			case xlsString:
				if pending[zero] < zero {
					continue
				}
				row, col, v = pending[zero], pending[one], xlsLongString(body)
				pending = [2]int{-one, -one}
			default:
				continue
			}
			if err := put(row, col, v); err != nil {
				return nil, err
			}
		}
		cur := sheet{Name: b.name, DeclaredRows: rows, DeclaredCols: cols}
		for r := zero; r < rows; r++ {
			var line []string
			for c := zero; c < cols; c++ {
				line = append(line, cells[[2]int{r, c}])
			}
			for len(line) > zero && line[len(line)-one] == "" {
				line = line[:len(line)-one]
			}
			cur.Rows = append(cur.Rows, line)
		}
		out = append(out, cur)
	}
	return out, nil
}

// SpreadsheetSheet is one sheet of a workbook, as ReadSpreadsheet returns it.
type SpreadsheetSheet struct {
	Name string
	Rows [][]string
}

// ReadSpreadsheet reads an .xlsx file's sheets as the text their cells show, for a
// caller that reads them as lists instead of as a document.
func ReadSpreadsheet(data []byte) ([]SpreadsheetSheet, error) {
	sheets, err := readXLSX(data)
	if err != nil {
		return nil, err
	}
	out := make([]SpreadsheetSheet, 0, len(sheets))
	for _, s := range sheets {
		out = append(out, SpreadsheetSheet{Name: s.Name, Rows: s.Rows})
	}
	return out, nil
}
