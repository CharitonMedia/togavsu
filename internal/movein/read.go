// Package movein reads the files a firm exports from its old program and works out what
// they hold: which list each file is, what each column means, which records belong
// together, and what the totals are. It never needs the old program's own column names.
// A file may have headings, odd headings or none, and what it can't tell from the
// contents it returns as a question for a person. It talks to no network, no database
// and no AI.
package movein

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Table is one list: a CSV file, or one sheet of a workbook.
type Table struct {
	ID    string // stable across runs over the same file names
	File  string
	Sheet string
	Head  []string // nil when the first row is already a record
	Rows  [][]string
	// HeadUnsure means the first row could be headings or a record. Head then holds the
	// best guess, and a person is asked.
	HeadUnsure bool
	First      []string // the row that was judged, for that question
	// Totals is a closing row that gives the list's own totals. It is not a record.
	Totals []string
	width  int
}

// Name is what a person calls the list.
func (t *Table) Name() string {
	if t.Sheet != "" {
		return t.File + ", sheet " + t.Sheet
	}
	return t.File
}

// Doc is one document file: where it was in the export, and its size.
type Doc struct {
	Path string
	Size int64
}

// Sheet is one sheet of a workbook, as the core's spreadsheet reader returns it.
type Sheet struct {
	Name string
	Rows [][]string
}

// Workbook reads an .xlsx file.
type Workbook func(data []byte) ([]Sheet, error)

// ErrUnreadable is a file that says it is a list and can't be read as one.
var ErrUnreadable = errors.New("movein: the file can't be read as a list")

// IsList reports whether a file name is one of the kinds this package reads as a list.
func IsList(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".csv", ".tsv", ".xlsx":
		return true
	}
	return false
}

// Junk reports files that no one means to hand over.
func Junk(name string) bool {
	base := path.Base(name)
	return strings.HasPrefix(base, "._") || strings.HasPrefix(name, "__MACOSX/") || strings.Contains(name, "/__MACOSX/") ||
		base == ".DS_Store" || strings.EqualFold(base, "thumbs.db") || strings.EqualFold(base, "desktop.ini")
}

const (
	maxTitleRows  = 12 // a report may open with its name, the firm and the dates
	sampleForHead = 200
)

// ReadList reads one list file into its tables.
func ReadList(name string, data []byte, book Workbook) ([]*Table, error) {
	var sheets []Sheet
	if strings.EqualFold(path.Ext(name), ".xlsx") {
		if book == nil {
			return nil, ErrUnreadable
		}
		var err error
		if sheets, err = book(data); err != nil {
			return nil, errors.Join(ErrUnreadable, err)
		}
		if len(sheets) == 1 {
			sheets[0].Name = ""
		}
	} else {
		rows, err := readDelimited(data)
		if err != nil {
			return nil, err
		}
		sheets = []Sheet{{Rows: rows}}
	}
	var out []*Table
	for _, s := range sheets {
		if t := newTable(name, s.Name, s.Rows); t != nil {
			out = append(out, t)
		}
	}
	return out, nil
}

func readDelimited(data []byte) ([][]string, error) {
	text := decode(data)
	if strings.Contains(text, "\x00") {
		return nil, ErrUnreadable
	}
	r := csv.NewReader(strings.NewReader(text))
	r.Comma = delimiter(text)
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	rows, err := r.ReadAll()
	if err != nil {
		return nil, errors.Join(ErrUnreadable, err)
	}
	return rows, nil
}

// decode turns the encodings spreadsheet programs write into UTF-8.
func decode(data []byte) string {
	if b, ok := bytes.CutPrefix(data, []byte{0xEF, 0xBB, 0xBF}); ok {
		data = b
	}
	if len(data) >= 2 && (data[0] == 0xFF && data[1] == 0xFE || data[0] == 0xFE && data[1] == 0xFF) {
		little := data[0] == 0xFF
		units := make([]uint16, 0, len(data)/2)
		for i := 2; i+1 < len(data); i += 2 {
			if little {
				units = append(units, uint16(data[i])|uint16(data[i+1])<<8)
			} else {
				units = append(units, uint16(data[i])<<8|uint16(data[i+1]))
			}
		}
		return string(utf16.Decode(units))
	}
	if utf8.Valid(data) {
		return string(data)
	}
	// Windows-1252, which older programs and Excel for Windows still write.
	var b strings.Builder
	for _, c := range data {
		if c >= 0x80 && c < 0xA0 {
			b.WriteRune(cp1252[c-0x80])
		} else {
			b.WriteRune(rune(c))
		}
	}
	return b.String()
}

var cp1252 = [32]rune{'€', '�', '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', '�', 'Ž', '�',
	'�', '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', '�', 'ž', 'Ÿ'}

// delimiter is the character that splits the first lines most evenly.
func delimiter(text string) rune {
	lines := strings.SplitN(text, "\n", 21)
	best, most := ',', 0
	for _, d := range []rune{',', '\t', ';', '|'} {
		counts := map[int]int{}
		for _, l := range lines[:min(len(lines), 20)] {
			if n := strings.Count(l, string(d)); n > 0 {
				counts[n]++
			}
		}
		for n, lines := range counts {
			if n*lines > most {
				best, most = d, n*lines
			}
		}
	}
	return best
}

// newTable trims the sheet, sets aside its title and totals rows, and decides whether
// the first row holds headings. nil means there is nothing in it.
func newTable(file, sheet string, raw [][]string) *Table {
	var rows [][]string
	width := 0
	for _, r := range raw {
		row := make([]string, len(r))
		last := 0
		for i, c := range r {
			row[i] = strings.TrimSpace(strings.ReplaceAll(c, "\u00a0", " "))
			if row[i] != "" {
				last = i + 1
			}
		}
		if last == 0 {
			continue
		}
		rows = append(rows, row[:last])
		width = max(width, last)
	}
	if len(rows) == 0 {
		return nil
	}
	// Title rows fill far fewer cells than the list under them.
	usual := usualWidth(rows)
	start := 0
	for start < len(rows)-1 && start < maxTitleRows && filled(rows[start]) <= 2 && usual > 2 && filled(rows[start]) < usual {
		start++
	}
	if start == len(rows)-1 || start == maxTitleRows {
		start = 0
	}
	rows = rows[start:]
	for i := range rows {
		for len(rows[i]) < width {
			rows[i] = append(rows[i], "")
		}
	}
	t := &Table{ID: file, File: file, Sheet: sheet, width: width, First: rows[0]}
	if sheet != "" {
		t.ID += "#" + sheet
	}
	head, sure := headings(rows)
	t.HeadUnsure = !sure && len(rows) > 1
	if head {
		t.Head, rows = rows[0], rows[1:]
	}
	if n := len(rows); n > 2 && isTotalRow(rows[n-1]) {
		t.Totals, rows = rows[n-1], rows[:n-1]
	}
	t.Rows = slices.DeleteFunc(rows, func(r []string) bool { return head && slices.Equal(r, t.Head) })
	return t
}

// SetHead is a person's answer on the first row.
func (t *Table) SetHead(isHead bool) {
	t.HeadUnsure = false
	if isHead == (t.Head != nil) {
		return
	}
	if isHead {
		t.Head, t.Rows = t.Rows[0], t.Rows[1:]
		return
	}
	t.Rows, t.Head = append([][]string{t.Head}, t.Rows...), nil
}

func filled(row []string) int {
	n := 0
	for _, c := range row {
		if c != "" {
			n++
		}
	}
	return n
}

func usualWidth(rows [][]string) int {
	counts := map[int]int{}
	best, most := 0, 0
	for _, r := range rows {
		n := filled(r)
		counts[n]++
		if counts[n] > most || counts[n] == most && n > best {
			best, most = n, counts[n]
		}
	}
	return best
}

func isTotalRow(row []string) bool {
	for _, c := range row {
		if c == "" {
			continue
		}
		w := fold(c)
		return w == "total" || w == "totals" || w == "grand total" || w == "report total" || strings.HasPrefix(w, "total ")
	}
	return false
}

// headings decides whether rows[0] names the columns. A cell that is itself a date, an
// amount, an address or a number like the ones under it means the row is a record. Words
// over columns of typed values, or several words people use for columns, mean headings.
func headings(rows [][]string) (head, sure bool) {
	first := rows[0]
	known, same, apart := 0, 0, 0
	body := rows[1:min(len(rows), sampleForHead)]
	for i, c := range first {
		if c == "" {
			continue
		}
		if headingWord(c) {
			known++
		}
		var vals []string
		for _, r := range body {
			if r[i] != "" {
				vals = append(vals, r[i])
			}
		}
		if k := kindOf(vals); k.typed() {
			if kindOf([]string{c}) == k || slices.Contains(vals, c) {
				same++
			} else {
				apart++
			}
		}
	}
	n := filled(first)
	switch {
	case same > 0 && known*2 < n:
		return false, true
	case known*2 >= n && n > 0 && same == 0:
		return true, true
	case apart >= 2 && known > 0, apart >= 3:
		return true, true
	case apart > 0 && same == 0:
		return true, false
	case known > 0 && same == 0:
		return true, false
	case len(rows) > 1 && same == 0:
		return false, false
	}
	return false, true
}

// Unzip calls each for every file in an export, folders and the files an operating
// system adds left out. Zips inside it are opened one level down, since some programs
// put each case's documents in a zip of its own.
func Unzip(r io.ReaderAt, size int64, each func(name string, size int64, open func() (io.ReadCloser, error)) error) error {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return errors.Join(ErrUnreadable, err)
	}
	for _, f := range zr.File {
		name := cleanPath(f.Name)
		if f.FileInfo().IsDir() || name == "" || Junk(name) {
			continue
		}
		if err := each(name, int64(f.UncompressedSize64), f.Open); err != nil {
			return err
		}
	}
	return nil
}

// cleanPath keeps a path inside the export: forward slashes, no root, no dot-dot.
func cleanPath(name string) string {
	name = path.Clean("/" + strings.ReplaceAll(name, `\`, "/"))
	return strings.TrimPrefix(name, "/")
}
