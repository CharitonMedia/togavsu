package billing

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

var (
	fontRefRE  = regexp.MustCompile(`/(E\d+) (\d+) 0 R`)
	toUniRE    = regexp.MustCompile(`/ToUnicode (\d+) 0 R`)
	bfcharRE   = regexp.MustCompile(`<([0-9A-F]{4})> <([0-9A-F]+)>`)
	textLineRE = regexp.MustCompile(`(?m)^BT .* ET$`)
	textOpRE   = regexp.MustCompile(`/(F\d|E\d+) [\d.]+ Tf|\(((?:[^()\\]|\\.)*)\) Tj|<([0-9A-F]*)> Tj`)
)

// pdfObject is the body of object n, up to its endobj.
func pdfObject(pdf []byte, n string) string {
	i := bytes.Index(pdf, []byte("\n"+n+" 0 obj\n"))
	if i < 0 {
		return ""
	}
	body := pdf[i+len(n)+8:]
	return string(body[:bytes.Index(body, []byte("endobj"))])
}

// pdfUnicodeText is each text call the PDF draws, read back the way a PDF reader copies it:
// Helvetica strings as WinAnsi, embedded-font glyphs through the font's ToUnicode map.
func pdfUnicodeText(t *testing.T, pdf []byte) []string {
	t.Helper()
	maps := map[string]map[string]string{}
	for _, m := range fontRefRE.FindAllSubmatch(pdf, -1) {
		res := string(m[1])
		if maps[res] != nil {
			continue
		}
		tu := toUniRE.FindStringSubmatch(pdfObject(pdf, string(m[2])))
		if tu == nil {
			t.Fatalf("font %s has no ToUnicode map", res)
		}
		cmap := map[string]string{}
		for _, e := range bfcharRE.FindAllStringSubmatch(pdfObject(pdf, tu[1]), -1) {
			var units []uint16
			for i := 0; i+4 <= len(e[2]); i += 4 {
				v, _ := strconv.ParseUint(e[2][i:i+4], 16, 16)
				units = append(units, uint16(v))
			}
			cmap[e[1]] = string(utf16.Decode(units))
		}
		maps[res] = cmap
	}
	var out []string
	for _, line := range textLineRE.FindAll(pdf, -1) {
		var b strings.Builder
		font := ""
		for _, op := range textOpRE.FindAllSubmatch(line, -1) {
			switch {
			case op[1] != nil:
				font = string(op[1])
			case op[3] != nil:
				hex := string(op[3])
				for i := 0; i+4 <= len(hex); i += 4 {
					r, ok := maps[font][hex[i:i+4]]
					if !ok {
						t.Fatalf("glyph %s in %s has no ToUnicode entry", hex[i:i+4], font)
					}
					b.WriteString(r)
				}
			default:
				raw := op[2]
				for i := 0; i < len(raw); i++ {
					if raw[i] == '\\' && i+1 < len(raw) {
						i++
					}
					b.WriteRune(rune(raw[i]))
				}
			}
		}
		out = append(out, b.String())
	}
	return out
}

// Names and descriptions outside Latin-1 print in embedded Unicode fonts instead of "?":
// Greek and Chinese names, Latin Extended and Korean letters, and accented Latin-1 names that
// still print in Helvetica. Each embedded font is a subset TrueType font with Identity-H
// encoding and a ToUnicode map, so the text reads back exactly as entered.
func TestInvoicePDFPrintsNamesOutsideLatin1(t *testing.T) {
	f := newFx(t)
	matterName := "Παπαδόπουλος 王小明 Łukasz Wiśniewski 김민준"
	m, _ := f.matter(matterName, "hourly", 0, 0)
	rate, five := domain.Cents(250_00), 5
	day, desc := "2026-11-17", "Konferencja z klientem; 与客户会面; Συνάντηση; José Núñez; 雷\uF949"
	if _, err := f.svc.CreateTime(f.ctx, f.attorney, TimeInput{MatterID: &m.ID, WorkedOn: &day, Increments: &five,
		Description: &desc, ActivityTypeID: &f.activity, RateCents: &rate}); err != nil {
		t.Fatal(err)
	}
	inv := f.sent(m.ID)
	firm := "Νόμος 法律事务所 Ñandú & Søn"
	restore := overrideSettings(f.svc, settingOverride{"firm.name": firm, "firm.address": "Οδός Ερμού 12, Αθήνα"})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	got := pdfUnicodeText(t, pdf)
	// Joined with spaces, since the Bill To name wraps across two lines.
	text := strings.Join(got, " ")
	for _, want := range []string{firm, "Οδός Ερμού 12, Αθήνα", "Cora Client " + matterName, matterName, desc, "INVOICE", "Balance due"} {
		if !strings.Contains(text, want) {
			t.Fatalf("pdf lacks %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "?") {
		t.Fatalf("a character printed as ?:\n%s", text)
	}
	for _, want := range []string{"/Subtype /Type0", "/Encoding /Identity-H", "/Subtype /CIDFontType2", "/CIDToGIDMap ",
		"+NotoSans-Regular", "+NotoSans-Bold", "+NotoSansSC-Regular", "+NotoSansKR-Regular", "/FontFile2 "} {
		if !bytes.Contains(pdf, []byte(want)) {
			t.Fatalf("pdf lacks %q", want)
		}
	}
	// Latin-1 text stays in Helvetica: the accented name prints as a WinAnsi string.
	if !inOrder(pdfStrings(pdf), "INVOICE") || !strings.Contains(strings.Join(pdfStrings(pdf), "\n"), " José Núñez") {
		t.Fatalf("Latin-1 text left Helvetica:\n%s", strings.Join(pdfStrings(pdf), "\n"))
	}
	// The firm name is bold, and its Chinese letters, which have no bold cut, get an outline.
	if !bytes.Contains(pdf, []byte(" 2 Tr /E")) {
		t.Fatal("bold Chinese text is not stroked")
	}
}

// A Japanese name with a kanji Noto Sans SC lacks, 𠮷 in the surname 𠮷田, prints from the
// Noto Sans JP supplement and reads back as entered, not as ?田, in the firm name (bold), the
// Bill To name and the matter name.
func TestInvoicePDFPrintsJapaneseKanjiOutsideSC(t *testing.T) {
	f := newFx(t)
	const yoshida = "\U00020BB7田" // 𠮷田
	matterName := yoshida + " 太郎"
	m, _ := f.matter(matterName, "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-11-17", 5, nil)
	inv := f.sent(m.ID)
	firm := yoshida + "法律事務所"
	restore := overrideSettings(f.svc, settingOverride{"firm.name": firm})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	text := strings.Join(pdfUnicodeText(t, pdf), " ")
	for _, want := range []string{firm, "Cora Client " + matterName, matterName} {
		if !strings.Contains(text, want) {
			t.Fatalf("pdf lacks %q in:\n%s", want, text)
		}
	}
	if strings.Contains(text, "?") {
		t.Fatalf("a character printed as ?:\n%s", text)
	}
	if !bytes.Contains(pdf, []byte("+NotoSansJP-Regular")) {
		t.Fatal("pdf does not embed the Noto Sans JP supplement")
	}
}

// An invoice that only uses Latin-1 embeds no font: its text prints in the standard Helvetica.
func TestInvoicePDFLatin1EmbedsNoFont(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Quill estate", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 5, nil)
	inv := f.sent(m.ID)
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	if bytes.Contains(pdf, []byte("/Type0")) || bytes.Contains(pdf, []byte("/FontFile2")) || bytes.Contains(pdf, []byte("/E1")) {
		t.Fatal("a Latin-1 invoice embedded a font")
	}
}

// Right-aligned and wrapped text measure embedded glyphs at their own widths: a Chinese
// name is wider than the same count of "?" and wraps by character when it has no spaces.
func TestPDFTextWidthUsesEmbeddedGlyphs(t *testing.T) {
	name := "王小明王小明"
	if w, q := textWidth(name, fontRegular, 10), textWidth("??????", fontRegular, 10); w <= q {
		t.Fatalf("Chinese width %.2f is not wider than %.2f", w, q)
	}
	lines := wrapText(strings.Repeat("王", 40), fontRegular, 10, 100)
	if len(lines) < 4 {
		t.Fatalf("long Chinese text did not wrap: %q", lines)
	}
	for _, l := range lines {
		if textWidth(l, fontRegular, 10) > 100 {
			t.Fatalf("line %q is wider than the column", l)
		}
	}
	// A character no font has still prints as "?" at Helvetica's width.
	if got, want := textWidth("\U0001F600", fontRegular, 10), textWidth("?", fontRegular, 10); got != want {
		t.Fatalf("missing glyph width %.2f, want %.2f", got, want)
	}
}
