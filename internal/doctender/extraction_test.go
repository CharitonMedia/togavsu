package doctender

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"strings"
	"testing"
	"time"
)

// ---- PDF pages: a usable text layer is accepted as it is ----

func TestUsableLayer(t *testing.T) {
	prose := strings.Repeat("The hearing is moved to Monday, 2026-10-15, at 9:00. ", 3)
	for _, c := range []struct {
		name string
		text string
		want bool
	}{
		{"prose", prose, true},
		{"short", "PAGE 2 OF 3", false},
		{"empty", "", false},
		{"symbols", strings.Repeat("\u25a0\u25cf\u2605\u2663 ", 60), false},
		{"mostly symbols", strings.Repeat("ab \u25a0\u25cf\u2605\u2663\u2660 ", 40), false},
		{"accents", strings.Repeat("caf\u00e9 na\u00efve r\u00e9sum\u00e9 ok ", 12), true},
	} {
		if got := usableLayer(c.text); got != c.want {
			t.Fatalf("%s: usableLayer = %v, want %v", c.name, got, c.want)
		}
	}
}

// A page whose text layer is usable is published from the layer: no model reads it.
func TestTextLayerPageIsAcceptedWithoutOCR(t *testing.T) {
	e := newEnv(t)
	line := "NOTICE OF HEARING. The hearing in this matter is moved to Monday, 2026-10-15, at nine in the morning."
	f := e.upload(e.staff, e.open, "notice.pdf", "application/pdf", textPDF(line, line))
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished {
		t.Fatalf("job %s %s %+v", j.Status, j.LastError, e.openExceptions(f.ID))
	}
	u := e.unitsFor(e.jobFor(f.ID).ID)[0]
	if u.Status != unitPassed || u.Method != "text_layer" || u.CheckMethod != "usable_text" || u.Model != "" || !strings.Contains(u.Text, "NOTICE OF HEARING") {
		t.Fatalf("page unit %+v", u)
	}
	if n := e.ai.callCount("ocr"); n != 0 {
		t.Fatalf("%d OCR calls for a page with a usable text layer", n)
	}
}

// ---- damaged PDFs: a repair pass before damaged ----

func TestRepairPDF(t *testing.T) {
	good := textPDF("REPAIRED PAGE ONE")
	read := func(t *testing.T, doc *pdfDoc) string {
		t.Helper()
		text, err := doc.pageText(0)
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	// Junk before the header (a mail header, a byte order mark).
	junk := append([]byte("From: scanner@example.test\r\n\r\n"), good...)
	if _, err := parsePDF(junk); err == nil {
		t.Fatal("setup: a PDF with junk before its header parsed without repair")
	}
	if doc, err := repairPDF(junk); err != nil || !strings.Contains(read(t, doc), "REPAIRED PAGE ONE") {
		t.Fatalf("junk header: %v", err)
	}
	// A page tree that points nowhere: the pages are found by their own objects.
	var b pdfText
	b.para("FIRST LOOSE PAGE")
	data, _ := b.render()
	broken := bytes.Replace(data, []byte("/Pages 2 0 R"), []byte("/Pages 0 0 R"), 1)
	if bytes.Equal(broken, data) {
		t.Fatal("setup: no page tree reference to break")
	}
	if _, err := parsePDF(broken); err == nil {
		t.Fatal("setup: a PDF with no page tree parsed without repair")
	}
	if doc, err := repairPDF(broken); err != nil || doc.pageCount() != 1 || !strings.Contains(read(t, doc), "FIRST LOOSE PAGE") {
		t.Fatalf("loose pages: %v", err)
	}
	// A content stream that lost its endstream ends at its endobj.
	lost := bytes.Replace(data, []byte("\nendstream"), nil, 1)
	if _, err := parsePDF(lost); err == nil {
		t.Fatal("setup: a stream with no end parsed without repair")
	}
	if doc, err := repairPDF(lost); err != nil || !strings.Contains(read(t, doc), "FIRST LOOSE PAGE") {
		t.Fatalf("lost endstream: %v", err)
	}
	// A file cut off before any page, or with no header at all, stays damaged.
	for name, bad := range map[string][]byte{"cut": damagedPDF(), "no header": []byte("just some text, not a PDF")} {
		if _, err := repairPDF(bad); err == nil {
			t.Fatalf("%s: repaired", name)
		}
	}
}

// A damaged PDF the repair pass rescues is read page by page; one it cannot rescue is a
// damaged item, and the file stays listed and downloadable.
func TestDamagedPDFIsRepairedOrStaysAvailable(t *testing.T) {
	e := newEnv(t)
	line := "REPAIRED EXHIBIT. The witness statement taken on 2026-10-01 runs to one page and is signed by the witness."
	fixable := append([]byte("%junk before the header\n"), textPDF(line, line)...)
	fixable = append([]byte("garbage "), fixable...)
	ok := e.upload(e.staff, e.open, "rescued.pdf", "application/pdf", fixable)
	bad := e.upload(e.staff, e.open, "cut.pdf", "application/pdf", damagedPDF())
	e.drain()
	if j := e.jobFor(ok.ID); j.Status != StatusPublished {
		t.Fatalf("rescued: %s %s %+v", j.Status, j.LastError, e.openExceptions(ok.ID))
	}
	if _, md := e.markdown(e.attorney, ok.ID); !strings.Contains(md, "REPAIRED EXHIBIT") {
		t.Fatalf("rescued markdown:\n%s", md)
	}
	ex := e.openExceptions(bad.ID)
	if len(ex) != 1 || ex[0].Kind != "damaged" || !strings.Contains(ex[0].Detail, "repair pass") {
		t.Fatalf("cut: %+v", ex)
	}
	if _, err := e.files.OpenVersion(e.ctx, e.attorney, bad.ID, *bad.CurrentVersionID, false); err != nil {
		t.Fatalf("damaged file not downloadable: %v", err)
	}
}

// ---- spreadsheets: .xls (BIFF8) ----

func biffRecord(id uint16, body []byte) []byte {
	out := binary.LittleEndian.AppendUint16(nil, id)
	out = binary.LittleEndian.AppendUint16(out, uint16(len(body)))
	return append(out, body...)
}

func biffCell(row, col uint16) []byte {
	b := binary.LittleEndian.AppendUint16(nil, row)
	b = binary.LittleEndian.AppendUint16(b, col)
	return binary.LittleEndian.AppendUint16(b, 0) // ixfe
}

// biffWorkbook is a BIFF8 Workbook stream: globals with a shared string table and one
// worksheet with a shared string, a number, an RK number, a formula with a string
// result, a boolean, and an inline label. pass adds a FILEPASS record.
func biffWorkbook(pass bool) []byte {
	bof := func(kind uint16) []byte {
		b := binary.LittleEndian.AppendUint16(nil, 0x0600)
		b = binary.LittleEndian.AppendUint16(b, kind)
		return biffRecord(0x0809, append(b, make([]byte, 12)...))
	}
	str16 := func(s string) []byte { // a BIFF8 long string, one byte per character
		b := binary.LittleEndian.AppendUint16(nil, uint16(len(s)))
		return append(append(b, 0), s...)
	}
	var sst []byte
	sst = binary.LittleEndian.AppendUint32(sst, 2)
	sst = binary.LittleEndian.AppendUint32(sst, 2)
	sst = append(sst, str16("Item")...)
	// The second string is split by a CONTINUE record, which repeats the option byte.
	second := "Rent paid"
	sst = binary.LittleEndian.AppendUint16(sst, uint16(len(second)))
	sst = append(sst, 0)
	sst = append(sst, second[:4]...)
	cont := append([]byte{0}, second[4:]...)
	sheetName := "Ledger"
	boundBody := func(pos uint32) []byte {
		b := binary.LittleEndian.AppendUint32(nil, pos)
		b = append(b, 0, 0, byte(len(sheetName)), 0)
		return append(b, sheetName...)
	}
	globals := func(pos uint32) []byte {
		var g []byte
		g = append(g, bof(0x0005)...)
		if pass {
			g = append(g, biffRecord(0x002F, []byte{0, 0})...)
		}
		g = append(g, biffRecord(0x0085, boundBody(pos))...)
		g = append(g, biffRecord(0x00FC, sst)...)
		g = append(g, biffRecord(0x003C, cont)...)
		return append(g, biffRecord(0x000A, nil)...)
	}
	pos := uint32(len(globals(0)))
	var sh []byte
	sh = append(sh, bof(0x0010)...)
	sh = append(sh, biffRecord(0x00FD, binary.LittleEndian.AppendUint32(biffCell(0, 0), 0))...)                        // Item
	sh = append(sh, biffRecord(0x0204, append(biffCell(0, 1), str16("Amount")...))...)                                 // LABEL
	sh = append(sh, biffRecord(0x00FD, binary.LittleEndian.AppendUint32(biffCell(1, 0), 1))...)                        // Rent paid
	sh = append(sh, biffRecord(0x0203, binary.LittleEndian.AppendUint64(biffCell(1, 1), math.Float64bits(1250.5)))...) // NUMBER
	sh = append(sh, biffRecord(0x027E, binary.LittleEndian.AppendUint32(biffCell(2, 1), 90<<2|2))...)                  // RK integer 90
	formula := append(biffCell(2, 0), 0, 0, 0, 0, 0, 0, 0xFF, 0xFF)
	formula = append(formula, make([]byte, 6)...)
	sh = append(sh, biffRecord(0x0006, formula)...)
	sh = append(sh, biffRecord(0x0207, str16("Fees"))...)
	sh = append(sh, biffRecord(0x0205, append(biffCell(3, 0), 1, 0))...) // TRUE
	sh = append(sh, biffRecord(0x000A, nil)...)
	return append(globals(pos), sh...)
}

func TestReadXLS(t *testing.T) {
	data := cfbNamed(t, "Workbook", biffWorkbook(false), true)
	sheets, err := readXLS(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(sheets) != 1 || sheets[0].Name != "Ledger" {
		t.Fatalf("sheets %+v", sheets)
	}
	want := [][]string{{"Item", "Amount"}, {"Rent paid", "1250.5"}, {"Fees", "90"}, {"TRUE"}}
	got := sheets[0].Rows
	if len(got) != len(want) {
		t.Fatalf("rows %q", got)
	}
	for k := range want {
		if strings.Join(got[k], "|") != strings.Join(want[k], "|") {
			t.Fatalf("row %d %q, want %q", k, got[k], want[k])
		}
	}
	if _, err := readXLS(cfbNamed(t, "Workbook", biffWorkbook(true), true)); err != ErrEncrypted {
		t.Fatalf("FILEPASS: %v, want ErrEncrypted", err)
	}
	if _, err := readXLS(cfbNamed(t, "Book", biffWorkbook(false), true)); err == nil || !strings.Contains(err.Error(), "Excel 5 or older") {
		t.Fatalf("an Excel 5 book: %v", err)
	}
	cut := biffWorkbook(false)
	if _, err := readXLS(cfbNamed(t, "Workbook", cut[:len(cut)-9], true)); err == nil {
		t.Fatal("a cut workbook read")
	}
}

// An .xls is read into the Markdown copy; a password-protected one is an exception.
func TestXLSIsReadAndALockedOneIsAnException(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "ledger.xls", "application/vnd.ms-excel", cfbNamed(t, "Workbook", biffWorkbook(false), true))
	locked := e.upload(e.staff, e.open, "locked.xls", "application/vnd.ms-excel", cfbNamed(t, "Workbook", biffWorkbook(true), true))
	e.drain()
	if j := e.jobFor(f.ID); j.Status != StatusPublished {
		t.Fatalf("ledger.xls: %s %s %+v", j.Status, j.LastError, e.openExceptions(f.ID))
	}
	_, md := e.markdown(e.attorney, f.ID)
	if !strings.Contains(md, "| Rent paid | 1250.5 |") || !strings.Contains(md, "| Fees | 90 |") {
		t.Fatalf("ledger markdown:\n%s", md)
	}
	ex := e.openExceptions(locked.ID)
	if len(ex) != 1 || ex[0].Kind != "password_protected" {
		t.Fatalf("locked.xls: %+v", ex)
	}
}

// ---- photos: EXIF ----

// exifTIFF is a little-endian TIFF with Make, Model, DateTime, an EXIF directory with
// DateTimeOriginal, and a GPS directory.
func exifTIFF() []byte {
	le := binary.LittleEndian
	type entry struct {
		tag, kind uint16
		count     uint32
		data      []byte // value bytes; inline when four or fewer
	}
	ascii := func(tag uint16, s string) entry {
		return entry{tag, 2, uint32(len(s) + 1), append([]byte(s), 0)}
	}
	rationals := func(tag uint16, v ...[2]uint32) entry {
		var b []byte
		for _, r := range v {
			b = le.AppendUint32(b, r[0])
			b = le.AppendUint32(b, r[1])
		}
		return entry{tag, 5, uint32(len(v)), b}
	}
	long := func(tag uint16, v uint32) entry { return entry{tag, 4, 1, le.AppendUint32(nil, v)} }
	// Lay out three directories one after another, each followed by its data.
	var out []byte
	out = append(out, "II*\x00"...)
	out = le.AppendUint32(out, 8)
	write := func(entries []entry) {
		base := len(out)
		dataAt := base + 2 + len(entries)*12 + 4
		var data []byte
		out = le.AppendUint16(out, uint16(len(entries)))
		for _, en := range entries {
			out = le.AppendUint16(out, en.tag)
			out = le.AppendUint16(out, en.kind)
			out = le.AppendUint32(out, en.count)
			if len(en.data) <= 4 {
				out = append(out, append(en.data, make([]byte, 4-len(en.data))...)...)
				continue
			}
			out = le.AppendUint32(out, uint32(dataAt+len(data)))
			data = append(data, en.data...)
		}
		out = le.AppendUint32(out, 0)
		out = append(out, data...)
	}
	// IFD0's size is fixed, so the next directories' offsets are known in advance.
	ifd0 := []entry{ascii(0x010F, "Apple"), ascii(0x0110, "iPhone 15"), ascii(0x0132, "2026:10:02 09:00:00"), long(0x8769, 0), long(0x8825, 0)}
	size := func(es []entry) int {
		n := 2 + len(es)*12 + 4
		for _, en := range es {
			if len(en.data) > 4 {
				n += len(en.data)
			}
		}
		return n
	}
	exifIFD := []entry{ascii(0x9003, "2026:10:01 14:03:22")}
	gps := []entry{ascii(1, "N"), rationals(2, [2]uint32{40, 1}, [2]uint32{11, 1}, [2]uint32{3624, 100}),
		ascii(3, "W"), rationals(4, [2]uint32{92, 1}, [2]uint32{34, 1}, [2]uint32{5952, 100})}
	exifAt := 8 + size(ifd0)
	ifd0[3], ifd0[4] = long(0x8769, uint32(exifAt)), long(0x8825, uint32(exifAt+size(exifIFD)))
	write(ifd0)
	write(exifIFD)
	write(gps)
	return out
}

// jpegWithEXIF is a small JPEG with the EXIF segment right after its start marker.
func jpegWithEXIF(t *testing.T, c color.RGBA) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for y := 0; y < 64; y++ {
		for x := 0; x < 64; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	body := append([]byte("Exif\x00\x00"), exifTIFF()...)
	seg := append([]byte{0xFF, 0xE1}, binary.BigEndian.AppendUint16(nil, uint16(len(body)+2))...)
	seg = append(seg, body...)
	raw := buf.Bytes()
	return append(append(append([]byte{}, raw[:2]...), seg...), raw[2:]...)
}

func TestReadEXIF(t *testing.T) {
	x := readEXIF(jpegWithEXIF(t, color.RGBA{255, 0, 0, 255}))
	if x.Taken != "2026-10-01 14:03:22" || x.Camera != "Apple iPhone 15" || x.Place != "40.19340, -92.58320" {
		t.Fatalf("exif %+v", x)
	}
	if got := x.line(); got != "Taken 2026-10-01 14:03:22. Camera: Apple iPhone 15. Location: 40.19340, -92.58320." {
		t.Fatalf("line %q", got)
	}
	// The TIFF on its own reads the same; no EXIF, junk, or a cut segment reads as none.
	if readEXIF(exifTIFF()) != x {
		t.Fatal("a bare TIFF reads differently")
	}
	for name, data := range map[string][]byte{"png": pngOf(t), "junk": []byte("not an image"), "cut": jpegWithEXIF(t, color.RGBA{0, 0, 255, 255})[:40], "empty": nil} {
		if got := readEXIF(data); got != (exifFacts{}) {
			t.Fatalf("%s: %+v", name, got)
		}
	}
	if (exifFacts{}).line() != "" {
		t.Fatal("empty facts make a line")
	}
}

func pngOf(t *testing.T) []byte {
	t.Helper()
	return letterLeasePhotos()[0]
}

// A photo keeps its EXIF date, camera and place, in the read and in its description;
// it is accepted on a usable read, with no second model.
func TestPhotoKeepsEXIF(t *testing.T) {
	e := newEnv(t)
	f := e.upload(e.staff, e.open, "IMG_2001.jpg", "image/jpeg", jpegWithEXIF(t, color.RGBA{255, 0, 0, 255}))
	e.drain()
	e.clock.advance(10 * minuteUnit)
	e.drain()
	u := e.unitsFor(e.jobFor(f.ID).ID)[0]
	var r photoRead
	if err := json.Unmarshal([]byte(u.Text), &r); err != nil || u.Status != unitPassed {
		t.Fatalf("photo unit %s %q %v", u.Status, u.Text, err)
	}
	if r.Taken != "2026-10-01 14:03:22" || r.Camera != "Apple iPhone 15" || r.Place != "40.19340, -92.58320" ||
		!strings.Contains(r.Description, "Taken 2026-10-01 14:03:22. Camera: Apple iPhone 15. Location: 40.19340, -92.58320.") {
		t.Fatalf("photo read %+v", r)
	}
	if u.CheckModel != "" || e.ai.callCount("photo") != 1 {
		t.Fatalf("check model %q, %d photo calls", u.CheckModel, e.ai.callCount("photo"))
	}
}

// ---- video helpers ----

func TestVideoWriteUpHelpers(t *testing.T) {
	for in, want := range map[string]string{
		"At t=5s the door opens.":                "At 0:05 the door opens.",
		"t=65s\u2013t=70s: talking":              "1:05-1:10: talking",
		"t=120s onward the car leaves":           "2:00 onward the car leaves",
		"**t=3s** a flash":                       "0:03 a flash",
		"from t=7 s to the end, t=9s-12s quiet.": "from 0:07 to the end, 0:09-0:12 quiet.",
	} {
		if got := convertTMarks(in); got != want {
			t.Fatalf("convertTMarks(%q) = %q, want %q", in, got, want)
		}
	}
	raw := "**Overview**\nA stop \u2014 then a search.\n**## Key moments**\n### **Detail**\n**Chronological account**"
	got := postprocessWriteUp(raw)
	for _, want := range []string{"## Overview", "A stop, then a search.", "## Key moments", "### Detail", "## Chronological account"} {
		if !strings.Contains(got, want) {
			t.Fatalf("postprocess misses %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "**") || strings.Contains(got, "\u2014") {
		t.Fatalf("postprocess left markup:\n%s", got)
	}
	md := "## Overview: the stop\nOne paragraph.\n### Aside\nMore.\n## Key moments\nTable."
	if got := markdownSection(md, "Overview"); got != "One paragraph.\n### Aside\nMore." {
		t.Fatalf("Overview section %q", got)
	}
	if markdownSection(md, "Gaps and inconsistencies") != "" {
		t.Fatal("a missing section was found")
	}
	if got := evenly([]int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19}, 5); len(got) != 5 || got[0] != 0 || got[4] != 19 {
		t.Fatalf("evenly %v", got)
	}
	if got := evenly([]int{1, 2}, 10); len(got) != 2 {
		t.Fatalf("evenly short %v", got)
	}
	if recordingDate("example-0001-bodycam-2026-10-01.mp4") != "2026-10-01" || recordingDate("clip.mp4") != "" {
		t.Fatal("recordingDate")
	}
	frames := []Frame{{At: 120 * time.Second}, {At: 239 * time.Second}}
	if p := segmentPrompt(frames, time.Second); !strings.Contains(p, "2 still frames extracted at 1 frame(s) per second") || !strings.Contains(p, "t=120s to t=239s") {
		t.Fatalf("segment prompt %q", p)
	}
	if p := writeUpPrompt(185, "2026-10-01"); !strings.Contains(p, "ONE continuous 3:05 video, recorded 2026-10-01") {
		t.Fatalf("write-up prompt %q", p[:120])
	}
}

// The final attempt on a scanned page tries the local reader first: a usable read is
// accepted as it is. A read that is not usable goes on to the second vision model.
func TestFinalAttemptFallsBackToTheLocalReaderThenTheSecondModel(t *testing.T) {
	e := newEnv(t)
	e.set("doctender.retry_schedule", `["0s","0s","0s","0s","0s","0s"]`)
	long := renderPage([]string{"EXHIBIT SCAN LONG PAGE", "PLAINTIFF EXHIBIT FOR HEARING", "ON THE MOTION TO WITHDRAW", "SYNTHETIC RECORD ONLY", "NOTHING HERE IS A REAL RECORD"})
	pdf, err := imagesToPDF([][]byte{long})
	if err != nil {
		t.Fatal(err)
	}
	e.ai.set(func(f *fakeAI) { f.failOCR["EXHIBIT SCAN"] = 100 })
	f := e.upload(e.staff, e.open, "long-scan.pdf", "application/pdf", pdf)
	short := e.upload(e.staff, e.open, "short-scan.pdf", "application/pdf", scannedPDF(t, 1))
	e.drain()
	u := e.unitsFor(e.jobFor(f.ID).ID)[0]
	if u.Status != unitPassed || u.Method != methodCheckFallback+":"+e.deps.Second.Name() || u.CheckMethod != "usable_text" || !strings.Contains(u.Text, "SYNTHETIC RECORD ONLY") {
		t.Fatalf("long page: %s %s %s %q", u.Status, u.Method, u.CheckMethod, u.Text)
	}
	s := e.unitsFor(e.jobFor(short.ID).ID)[0]
	if s.Status != unitPassed || s.Method != methodCheckFallback+":ocr" || !strings.Contains(s.CheckResult, e.deps.Second.Name()+": no usable text") || !strings.Contains(s.Model, "fast") {
		t.Fatalf("short page: %s %s %s %q", s.Status, s.Method, s.Model, s.CheckResult)
	}
}
