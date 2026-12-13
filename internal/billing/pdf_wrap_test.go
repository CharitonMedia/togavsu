package billing

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

var tdRE = regexp.MustCompile(`([-0-9.]+) ([-0-9.]+) Td`)

// placedText is one text call: where it starts and what it reads back as.
type placedText struct {
	x, y float64
	text string
}

// pdfPlacedText pairs each text call's start point with its text, in drawing order.
func pdfPlacedText(t *testing.T, pdf []byte) []placedText {
	t.Helper()
	texts := pdfUnicodeText(t, pdf)
	lines := textLineRE.FindAll(pdf, -1)
	if len(lines) != len(texts) {
		t.Fatalf("%d text lines, %d texts", len(lines), len(texts))
	}
	out := make([]placedText, len(lines))
	for i, line := range lines {
		m := tdRE.FindSubmatch(line)
		if m == nil {
			t.Fatalf("text without a position: %s", line)
		}
		x, _ := strconv.ParseFloat(string(m[1]), 64)
		y, _ := strconv.ParseFloat(string(m[2]), 64)
		out[i] = placedText{x, y, texts[i]}
	}
	return out
}

// A firm name too long for the left header column wraps inside it, so it never runs under
// the invoice block on the right; a long contact line wraps the same way.
func TestInvoicePDFLongFirmNameWraps(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Wrap", "hourly", 0, 0)
	for i := 0; i < 45; i++ {
		f.logTime(f.attorney, m.ID, "2026-06-01", 5, nil)
	}
	inv := f.sent(m.ID)
	firm := strings.Repeat("法律事务所", 6)
	address := strings.Repeat("北京市朝阳区建国路", 6)
	restore := overrideSettings(f.svc, settingOverride{"firm.name": firm, "firm.address": address})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	L, _ := loadLayout()
	column := L.HeaderX - L.Gap - L.Margin
	for _, c := range []struct {
		whole string
		f     pdfFont
		size  float64
	}{{firm, fontBold, L.FirmSize}, {address, fontRegular, L.SmallSize + 0.5}} {
		var parts []string
		var ys []float64
		for _, p := range pdfPlacedText(t, pdf) {
			if p.x == L.Margin && p.text != "" && strings.Contains(c.whole, p.text) {
				parts = append(parts, p.text)
				ys = append(ys, p.y)
				if w := textWidth(p.text, c.f, c.size); w > column {
					t.Fatalf("%q is %.1fpt wide, past the %.1fpt firm column", p.text, w, column)
				}
			}
		}
		if len(parts) < 2 || strings.Join(parts, "") != c.whole {
			t.Fatalf("%q did not wrap whole: %q", c.whole, parts)
		}
		for i := 1; i < len(ys); i++ {
			if ys[i] >= ys[i-1] {
				t.Fatalf("wrapped lines overlap at y %v", ys)
			}
		}
	}
	// The header of a continued page stays one line inside the page.
	checkContinuedHeader(t, pdf, firm, " · Invoice "+inv.Number+" (continued)")
}

// checkContinuedHeader checks the small line at the top of every continued page: one line
// inside the page width that reads whole, or that keeps the suffix whole after a firm name
// cut short with "...". It returns how many continued pages have it.
func checkContinuedHeader(t *testing.T, pdf []byte, firm, suffix string) int {
	t.Helper()
	L, _ := loadLayout()
	placed := pdfPlacedText(t, pdf)
	var pages int
	for i, p := range placed {
		if p.x != L.Margin || p.y != L.Top-L.SmallSize {
			continue
		}
		pages++
		if w := textWidth(p.text, fontRegular, L.SmallSize); w > L.Right-L.Margin {
			t.Fatalf("continued-page header is %.1fpt wide, past the %.1fpt page", w, L.Right-L.Margin)
		}
		whole := strings.TrimSpace(firm + suffix)
		if p.text != whole && !(strings.HasSuffix(p.text, "..."+suffix) && strings.HasPrefix(firm, strings.TrimSuffix(p.text, "..."+suffix))) {
			t.Fatalf("continued-page header reads %q", p.text)
		}
		if i+1 < len(placed) && placed[i+1].x == L.Margin && placed[i+1].y == p.y-L.SmallLine {
			t.Fatalf("continued-page header wrapped onto %q", placed[i+1].text)
		}
	}
	if pages == 0 {
		t.Fatal("no continued-page header")
	}
	return pages
}

// A firm name or contact line that fits prints exactly as written, spacing included.
func TestInvoicePDFHeaderKeepsSpacing(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Spacing", "hourly", 0, 0)
	for range 45 {
		f.logTime(f.attorney, m.ID, "2026-06-01", 5, nil)
	}
	inv := f.sent(m.ID)
	firm, address := "Smith  &  Jones", "12  Main St."
	restore := overrideSettings(f.svc, settingOverride{"firm.name": firm, "firm.address": address})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := pdfStrings(pdf); !inOrder(got, firm, address) {
		t.Fatalf("header spacing changed:\n%s", strings.Join(got, "\n"))
	}
	// The continued-page header keeps the name exactly as entered when it fits.
	L, _ := loadLayout()
	want := firm + " · Invoice " + inv.Number + " (continued)"
	var pages int
	for _, p := range pdfPlacedText(t, pdf) {
		if p.x == L.Margin && p.y == L.Top-L.SmallSize {
			pages++
			if p.text != want {
				t.Fatalf("continued-page header reads %q, want %q", p.text, want)
			}
		}
	}
	if pages == 0 {
		t.Fatal("no continued page; the invoice should run past one page")
	}
}

// A long word of decomposed accented letters breaks by the composed glyph's width, so no
// piece runs past the column and no piece starts with a stray accent.
func TestBreakWordMeasuresComposedAccents(t *testing.T) {
	word := strings.Repeat("e\u0301", 400)
	pieces := wrapText(word, fontRegular, 10, 286)
	if len(pieces) < 2 || strings.Join(pieces, "") != word {
		t.Fatalf("break lost text: %d pieces", len(pieces))
	}
	for i, p := range pieces {
		if w := textWidth(p, fontRegular, 10); w > 286 {
			t.Fatalf("piece %d is %.2fpt wide, past the 286pt column", i, w)
		}
		if strings.HasPrefix(p, "\u0301") {
			t.Fatalf("piece %d starts with a combining accent", i)
		}
	}
}

// Conjoining Hangul jamo measure as the syllable they print as, and a long word of them
// breaks only between syllables, never between a leading consonant and its vowel or final.
func TestWrapKeepsHangulJamoTogether(t *testing.T) {
	for _, f := range []pdfFont{fontRegular, fontBold} {
		for _, c := range []struct{ jamo, syllable string }{{"\u1100\u1161", "가"}, {"\u1100\u1161\u11A8", "각"}} {
			if got, want := textWidth(c.jamo, f, 10), textWidth(c.syllable, f, 10); got != want || want <= 0 {
				t.Fatalf("font %d: %+q is %.2fpt wide, %s is %.2fpt", f, c.jamo, got, c.syllable, want)
			}
		}
		word := strings.Repeat("\u1100\u1161\u11A8", 400)
		for _, pieces := range [][]string{wrapText(word, f, 10, 286), breakWord(word, f, 10, 7)} {
			if len(pieces) < 2 || strings.Join(pieces, "") != word {
				t.Fatalf("font %d: break lost text: %d pieces", f, len(pieces))
			}
			for i, p := range pieces {
				if !strings.HasPrefix(p, "\u1100\u1161\u11A8") || len(p)%len("\u1100\u1161\u11A8") != 0 {
					t.Fatalf("font %d: piece %d splits a syllable: %+q", f, i, p)
				}
			}
		}
		for i, p := range wrapText(word, f, 10, 286) {
			if w := textWidth(p, f, 10); w > 286 {
				t.Fatalf("font %d: piece %d is %.2fpt wide, past the 286pt column", f, i, w)
			}
		}
	}
}

// A table row taller than a page continues on the next pages under the section heading and
// column header again, and no line prints below the body; a long firm name wraps.
func TestReportPDFTallRowContinues(t *testing.T) {
	f := newFx(t)
	firm := strings.Repeat("法律事务所", 12)
	restore := overrideSettings(f.svc, settingOverride{"firm.name": firm})
	defer restore()
	desc := strings.Repeat("与客户会面讨论案件", 500) + "完"
	r := PlainReport{
		Title:  "Tall row",
		Footer: "Synthetic report",
		Sections: []ReportSection{{
			Heading: "Charges",
			Columns: []ReportColumn{{Name: "Description", Share: 0.8}, {Name: "Amount", Share: 0.2, Right: true}},
			Rows:    [][]string{{"First", "$1.00"}, {desc, "$2.00"}, {"Last", "$3.00"}},
			Total:   []string{"Total", "$6.00"},
		}},
	}
	pdf, err := f.svc.RenderReportPDF(f.ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	L, _ := loadLayout()
	if pages := bytes.Count(pdf, []byte("/Type /Page /Parent")); pages < 3 {
		t.Fatalf("tall row fit on %d pages", pages)
	}
	placed := pdfPlacedText(t, pdf)
	var got, descParts, firmParts []string
	firstPage := true
	for _, p := range placed {
		got = append(got, p.text)
		if p.y != L.FooterY && p.y < L.BodyBottom {
			t.Fatalf("%q printed at y=%v, below the body", p.text, p.y)
		}
		if p.text != "" && strings.Contains(desc, p.text) {
			descParts = append(descParts, p.text)
		}
		if p.text == r.Title {
			firstPage = false
		}
		if firstPage && p.x == L.Margin && p.text != "" && strings.Contains(firm, p.text) {
			if w := textWidth(p.text, fontBold, L.FirmSize); w > L.Right-L.Margin {
				t.Fatalf("firm line is %.1fpt wide", w)
			}
			firmParts = append(firmParts, p.text)
		}
	}
	if strings.Join(descParts, "") != desc {
		t.Fatalf("tall row lost text")
	}
	if len(firmParts) < 2 || strings.Join(firmParts, "") != firm {
		t.Fatalf("firm name did not wrap whole: %q", firmParts)
	}
	checkContinuedHeader(t, pdf, firm, " · Tall row (continued)")
	if !inOrder(got, "Charges", "Description", "First", "Charges (continued)", "Description", "Charges (continued)", "Description", "Last", "Total") {
		t.Fatalf("tall row did not repeat the heading and header:\n%s", strings.Join(got, "\n"))
	}
}

// checkOversizedFirm checks a PDF drawn with a firm name far too long for any header: the
// name takes at most the layout's firm lines on the first page and ends in "...", each
// continued page has its one-line header, and nothing but the footer prints below the body.
func checkOversizedFirm(t *testing.T, pdf []byte, firm, suffix string) {
	t.Helper()
	L, _ := loadLayout()
	pages := bytes.Count(pdf, []byte("/Type /Page /Parent"))
	if pages < 2 {
		t.Fatalf("drew %d page; the test needs a continued page", pages)
	}
	var firmLines int
	var cut bool
	for _, p := range pdfPlacedText(t, pdf) {
		if p.y != L.FooterY && (p.y < L.BodyBottom || p.y > L.Top) {
			t.Fatalf("%q printed at y=%v, outside the body", p.text, p.y)
		}
		if p.x == L.Margin && p.y != L.Top-L.SmallSize && p.text != "" && strings.Contains(firm, strings.TrimSuffix(p.text, "...")) {
			firmLines++
			cut = cut || strings.HasSuffix(p.text, "...")
		}
	}
	if firmLines != L.FirmLines || !cut {
		t.Fatalf("firm name took %d lines (cut short: %v); the layout gives it %d", firmLines, cut, L.FirmLines)
	}
	if n := checkContinuedHeader(t, pdf, firm, suffix); n != pages-1 {
		t.Fatalf("%d continued-page headers on %d pages", n, pages)
	}
}

// A firm name far longer than any header keeps its lines at the top of the first page, an
// address far longer than a page prints in full and carries on, every continued page keeps
// its body room under a one-line header, and the rows and totals all print inside the body.
func TestInvoicePDFOversizedFirmName(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Oversized", "hourly", 0, 0)
	for i := 0; i < 45; i++ {
		f.logTime(f.attorney, m.ID, "2026-06-01", 5, nil)
	}
	inv := f.sent(m.ID)
	firm := strings.TrimSpace(strings.Repeat("Hargrove Whitfield Abernathy and Pemberton ", 120))
	address := strings.TrimSpace(strings.Repeat("1200 Long Street Suite 4\n", 60))
	restore := overrideSettings(f.svc, settingOverride{
		"firm.name": firm, "firm.address": address,
		"firm.email": "billing@example.test", "firm.website": "https://example.test",
	})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	checkOversizedFirm(t, pdf, firm, " · Invoice "+inv.Number+" (continued)")
	// Every address line prints, uncut, carrying onto a continued page when the block is
	// taller than the first page, and the email and website still follow it.
	var printed []string
	for _, p := range pdfPlacedText(t, pdf) {
		if strings.HasPrefix(p.text, "1200 Long Street") {
			printed = append(printed, p.text)
		}
	}
	if len(printed) != 60 || slices.ContainsFunc(printed, func(s string) bool { return s != "1200 Long Street Suite 4" }) {
		t.Fatalf("address printed %d lines %q; want all 60 in full", len(printed), printed)
	}
	if got := pdfStrings(pdf); !inOrder(got, "billing@example.test", "https://example.test") {
		t.Fatal("email or website pushed out by the address")
	}
	if got := pdfStrings(pdf); !inOrder(got, "Total") {
		t.Fatal("totals missing")
	}
}

// The report renderer keeps the same limits for a firm name far longer than any header.
func TestReportPDFOversizedFirmName(t *testing.T) {
	f := newFx(t)
	firm := strings.TrimSpace(strings.Repeat("Hargrove Whitfield Abernathy and Pemberton ", 120))
	restore := overrideSettings(f.svc, settingOverride{"firm.name": firm})
	defer restore()
	rows := make([][]string, 120)
	for i := range rows {
		rows[i] = []string{"Conference with client", "$1.00"}
	}
	r := PlainReport{
		Title:  "Long firm",
		Footer: "Synthetic report",
		Sections: []ReportSection{{
			Heading: "Charges",
			Columns: []ReportColumn{{Name: "Description", Share: 0.8}, {Name: "Amount", Share: 0.2, Right: true}},
			Rows:    rows,
			Total:   []string{"Total", "$120.00"},
		}},
	}
	pdf, err := f.svc.RenderReportPDF(f.ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	checkOversizedFirm(t, pdf, firm, " · Long firm (continued)")
	if got := pdfStrings(pdf); !inOrder(got, "Charges", "Total") {
		t.Fatal("report body missing")
	}
}

// Latin-1 text measures with the Helvetica widths WinAnsiEncoding draws, so a header full
// of accented capitals wraps before it reaches the invoice block.
func TestTextWidthUsesWinAnsiWidths(t *testing.T) {
	for _, c := range []struct {
		s     string
		f     pdfFont
		units float64
	}{
		{strings.Repeat("Á", 40), fontBold, 40 * 722},
		{"Á", fontRegular, 667},
		{"é", fontRegular, 556},
		{"©", fontRegular, 737},
		{"×", fontBold, 584},
		{"·", fontRegular, 278},
		{"¦", fontBold, 280},
	} {
		if got, want := textWidth(c.s, c.f, 15), c.units*15/1000; math.Abs(got-want) > 1e-9 {
			t.Errorf("%q measures %.2fpt, Helvetica draws it %.2fpt", c.s, got, want)
		}
	}
}

// capLines marks every cut with "...", even when the last line kept and the next would fit
// side by side, and leaves the lines it was given unchanged.
func TestCapLinesMarksEveryCut(t *testing.T) {
	lines := []string{"12 Main St.", "Suite 4", "Kirksville", "MO 63501"}
	got := capLines(lines, 2, fontRegular, 9, 300)
	if len(got) != 2 || got[0] != "12 Main St." || got[1] != "Suite 4..." {
		t.Fatalf("capLines gave %q", got)
	}
	if lines[1] != "Suite 4" {
		t.Fatalf("capLines changed its input: %q", lines)
	}
	if got := capLines(lines, 4, fontRegular, 9, 300); len(got) != 4 || got[3] != "MO 63501" {
		t.Fatalf("lines that fit changed: %q", got)
	}
}

// A billing email wider than the firm column wraps whole inside the contact block, so the
// printed address is still the one to write to.
func TestInvoicePDFWrapsLongEmail(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Long email", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 1, nil)
	inv := f.sent(m.ID)
	email := "billing@internationalcommerciallitigationanddisputeresolution.litigationgroup.example"
	restore := overrideSettings(f.svc, settingOverride{"firm.email": email})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	L, _ := loadLayout()
	var printed string
	var lines int
	for _, p := range pdfPlacedText(t, pdf) {
		if rest := email[len(printed):]; p.x < L.HeaderX && p.text != "" && (printed != "" || strings.HasPrefix(p.text, "billing@")) && strings.HasPrefix(rest, p.text) {
			printed += p.text
			lines++
		}
	}
	if printed != email || lines < 2 {
		t.Fatalf("email printed as %q over %d lines; want %q wrapped", printed, lines, email)
	}
}

// A long client list carries the Bill To block onto the next page under the continued
// header, instead of running through the footer.
func TestInvoicePDFBillToCarriesOnToNextPage(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Many clients", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 1, nil)
	name := strings.Repeat("国际商业诉讼", 5)
	var names []string
	for i := range 12 {
		given := fmt.Sprintf("%s%d", name, i)
		c, err := f.ps.CreateContact(f.ctx, f.staff, practice.ContactInput{Kind: "person", GivenName: given, FamilyName: "李"})
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, given)
		if _, err := f.ps.AddParty(f.ctx, f.staff, m.ID, practice.PartyInput{ContactID: c.ID, Role: "client"}); err != nil {
			t.Fatal(err)
		}
		a := domain.ContactAddress{Line1: fmt.Sprintf("%d Long Street", 100+i), City: "Kirksville", Region: "MO", PostalCode: "63501", Primary: true}
		a.ID, a.ContactID = f.id(), c.ID
		if err := f.pm.InsertAddress(f.ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	inv := f.sent(m.ID)
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	L, _ := loadLayout()
	var printed string
	for _, p := range pdfPlacedText(t, pdf) {
		printed += p.text
		billTo := strings.Contains(p.text, "Long Street") || strings.Contains(p.text, "Kirksville") || strings.ContainsRune(p.text, '国')
		if billTo && p.y < L.BodyBottom {
			t.Errorf("%q at y=%.1f runs into the footer (body ends at %.1f)", p.text, p.y, L.BodyBottom)
		}
	}
	for _, n := range names {
		if !strings.Contains(printed, n) {
			t.Errorf("client %q missing", n)
		}
	}
	// Clients come in no fixed order, so look for any client's address after the first
	// continued-page header.
	cont, last := -1, -1
	for i, s := range pdfStrings(pdf) {
		if strings.HasSuffix(s, " · Invoice "+inv.Number+" (continued)") && cont < 0 {
			cont = i
		}
		if strings.HasSuffix(s, " Long Street") {
			last = i
		}
	}
	if cont < 0 || last < cont {
		t.Fatal("no client's address is on a continued page")
	}
}

// Every block below the header makes room the same way, so oversized CJK text in each of
// them (client names, the matter name, line items, the client message) carries onto
// continued pages and nothing but the footer is drawn below the body.
func TestInvoicePDFEveryBlockCarriesOn(t *testing.T) {
	f := newFx(t)
	han := func(n int) string { return strings.Repeat("国际商业诉讼法律事务所", n) }
	matterName := han(140)
	m, _ := f.matter(matterName, "hourly", 0, 0)
	var clients []string
	for i := range 6 {
		given := fmt.Sprintf("%s%d", han(8), i)
		c, err := f.ps.CreateContact(f.ctx, f.staff, practice.ContactInput{Kind: "person", GivenName: given, FamilyName: "李"})
		if err != nil {
			t.Fatal(err)
		}
		clients = append(clients, given)
		if _, err := f.ps.AddParty(f.ctx, f.staff, m.ID, practice.PartyInput{ContactID: c.ID, Role: "client"}); err != nil {
			t.Fatal(err)
		}
		a := domain.ContactAddress{Line1: han(4), City: "Kirksville", Region: "MO", PostalCode: "63501", Primary: true}
		a.ID, a.ContactID = f.id(), c.ID
		if err := f.pm.InsertAddress(f.ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	desc, day, five := han(60), "2026-06-01", 5
	for range 4 {
		if _, err := f.svc.CreateTime(f.ctx, f.attorney, TimeInput{MatterID: &m.ID, WorkedOn: &day, Increments: &five,
			Description: &desc, ActivityTypeID: &f.activity}); err != nil {
			t.Fatal(err)
		}
	}
	inv := f.sent(m.ID)
	message := han(150)
	if _, err := f.svc.UpdateInvoice(f.ctx, f.staff, inv.ID, InvoicePatch{ClientMessage: &message}); err != nil {
		t.Fatal(err)
	}
	restore := overrideSettings(f.svc, settingOverride{"firm.name": han(30), "firm.address": han(30)})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	L, _ := loadLayout()
	// Read the body in order, leaving out each page's footer and continued-page header and
	// every character that isn't Han or a digit (table headers, "(continued)" headings), so a
	// block that carries onto the next page still reads as one unbroken run.
	var all strings.Builder
	for _, p := range pdfPlacedText(t, pdf) {
		if p.y != L.FooterY && p.y < L.BodyBottom {
			t.Errorf("%.20q at y=%.1f is below the body (it ends at %.1f)", p.text, p.y, L.BodyBottom)
		}
		if p.y == L.FooterY || (p.x == L.Margin && p.y == L.Top-L.SmallSize) {
			continue
		}
		for _, r := range p.text {
			if unicode.Is(unicode.Han, r) || unicode.IsDigit(r) {
				all.WriteRune(r)
			}
		}
	}
	for _, want := range append([]string{matterName, desc, message}, clients...) {
		if !strings.Contains(all.String(), want) {
			t.Errorf("%d-rune text starting %.20q is missing or out of order", len([]rune(want)), want)
		}
	}
	if pages := checkContinuedHeader(t, pdf, han(30), " · Invoice "+inv.Number+" (continued)"); pages < 3 {
		t.Fatalf("%d continued pages; the oversized blocks should need more", pages)
	}
}

// A long invoice number wraps inside the value column right of the labels, so it never runs
// into its Number label, and the whole number still prints.
func TestInvoicePDFLongNumberWraps(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Long number", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 1, nil)
	inv := f.sent(m.ID)
	inv.Number = strings.Repeat("国际商业诉讼法律事务所", 2) + "-0001"
	pdf, err := f.svc.renderPDF(f.ctx, inv)
	if err != nil {
		t.Fatal(err)
	}
	L, _ := loadLayout()
	var labelWidth float64
	for _, label := range []string{"Number", "Date", "Due", "Status"} {
		labelWidth = max(labelWidth, textWidth(label, fontRegular, L.SmallSize))
	}
	var printed string
	var lines int
	for _, p := range pdfPlacedText(t, pdf) {
		if p.x < L.HeaderX || p.y < L.BodyBottom || !strings.HasPrefix(inv.Number[len(printed):], p.text) || p.text == "" {
			continue
		}
		if p.x < L.HeaderX+labelWidth+L.Gap {
			t.Errorf("number part %q starts at x=%.1f, inside the label column that ends at %.1f", p.text, p.x, L.HeaderX+labelWidth+L.Gap)
		}
		printed += p.text
		lines++
	}
	if printed != inv.Number || lines < 2 {
		t.Fatalf("number printed as %q over %d lines; want %q wrapped", printed, lines, inv.Number)
	}
}

// A tab in the firm name or address turns into a space before it is measured or printed.
// A tab measures narrower than the space it prints as, so a tabbed address that would just
// fit by its tabs wraps by the width it prints at instead of running past the firm column.
func TestInvoicePDFTabsPrintAsSpaces(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Tabs", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 1, nil)
	inv := f.sent(m.ID)
	L, _ := loadLayout()
	size, firmWidth := L.SmallSize+0.5, L.HeaderX-L.Gap-L.Margin
	words := []string{"Main"}
	for textWidth(strings.Join(words, " "), fontRegular, size) <= firmWidth {
		words = append(words, "Main")
	}
	address := strings.Join(words, "\t")
	if textWidth(address, fontRegular, size) > firmWidth {
		t.Skip("a tab measures as wide as a space here, so there is nothing to show")
	}
	restore := overrideSettings(f.svc, settingOverride{"firm.address": address})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	var printed []string
	for _, p := range pdfPlacedText(t, pdf) {
		if p.x == L.Margin && strings.HasPrefix(p.text, "Main") {
			printed = append(printed, p.text)
			if w := textWidth(p.text, fontRegular, size); w > firmWidth {
				t.Errorf("address line %q is %.1fpt wide, past the %.1fpt firm column", p.text, w, firmWidth)
			}
		}
	}
	if got := strings.Join(printed, " "); got != strings.Join(words, " ") {
		t.Fatalf("address printed as %q", got)
	}
}

// A stored invoice number too long for the first page carries on to the top right of the
// next page instead of running below the body, and the footer cuts it short with "..." so
// the page count never runs into the payment terms.
func TestInvoicePDFHugeNumberKeepsToTheBody(t *testing.T) {
	for _, tc := range []struct {
		name   string
		prefix string
	}{{"footer", strings.Repeat("国", 40)}, {"carries on", strings.Repeat("国际商业诉讼法律事务所", 60)}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFx(t)
			m, _ := f.matter("Huge number", "hourly", 0, 0)
			f.logTime(f.attorney, m.ID, "2026-06-01", 1, nil)
			inv := f.sent(m.ID)
			inv.Number = tc.prefix + "-0001"
			pdf, err := f.svc.renderPDF(f.ctx, inv)
			if err != nil {
				t.Fatal(err)
			}
			checkXref(t, pdf)
			L, _ := loadLayout()
			terms := ""
			var printed string
			for _, p := range pdfPlacedText(t, pdf) {
				if p.y == L.FooterY {
					if strings.HasPrefix(p.text, "Payment") {
						terms = p.text
						continue
					}
					if end := L.Margin + textWidth(terms, fontRegular, L.SmallSize); terms == "" || p.x < end {
						t.Errorf("footer %q starts at x=%.1f, inside the terms that end at %.1f", p.text, p.x, end)
					}
					if !strings.Contains(p.text, "...") || !strings.Contains(p.text, "Page ") {
						t.Errorf("footer %q does not cut the number and keep the page count", p.text)
					}
					continue
				}
				if p.y < L.BodyBottom {
					t.Errorf("%q printed at y=%.1f, below the body", p.text, p.y)
				}
				if p.x >= L.HeaderX && strings.HasPrefix(inv.Number[len(printed):], p.text) && p.text != "" {
					printed += p.text
				}
			}
			if printed != inv.Number {
				t.Errorf("invoice details print the number as %q; want it in full", printed)
			}
		})
	}
}

// A report fact too tall for one page, such as a very long trust account name, carries on
// line by line instead of running into the footer.
func TestReportPDFTallFactContinues(t *testing.T) {
	f := newFx(t)
	name := strings.Repeat("信托账户", 425)
	r := PlainReport{
		Title:  "Tall fact",
		Footer: "Synthetic report",
		Facts:  []ReportFact{{Label: "Account", Value: name}, {Label: "After", Value: "Last"}},
	}
	pdf, err := f.svc.RenderReportPDF(f.ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	L, _ := loadLayout()
	if pages := bytes.Count(pdf, []byte("/Type /Page /Parent")); pages < 2 {
		t.Fatalf("tall fact fit on %d pages", pages)
	}
	var value string
	for _, p := range pdfPlacedText(t, pdf) {
		if p.y != L.FooterY && p.y < L.BodyBottom {
			t.Errorf("%q printed at y=%.1f, below the body", p.text, p.y)
		}
		if strings.HasPrefix(name[len(value):], p.text) && p.text != "" && p.y != L.FooterY {
			value += p.text
		}
	}
	if value != name {
		t.Errorf("account name printed %d of %d bytes", len(value), len(name))
	}
}

func TestInvoicePDFLongMatterNumberWrapsAndContinues(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Matter number pagination", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 1, nil)
	inv := f.sent(m.ID)
	inv.MatterNum = strings.Repeat("国际商业诉讼法律事务所", 150) + "-0001"
	pdf, err := f.svc.renderPDF(f.ctx, inv)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	L, _ := loadLayout()
	var printed strings.Builder
	var previousY float64
	continued := false
	for _, p := range pdfPlacedText(t, pdf) {
		if p.x != L.MatterX || p.text == "" || !strings.HasPrefix(inv.MatterNum[printed.Len():], p.text) {
			continue
		}
		if p.y < L.BodyBottom || p.x+textWidth(p.text, fontBold, L.BodySize) > L.Right+0.01 {
			t.Fatalf("matter number outside column/body: %q at %.2f %.2f", p.text, p.x, p.y)
		}
		if previousY != 0 && p.y > previousY {
			continued = true
		}
		previousY = p.y
		printed.WriteString(p.text)
	}
	if printed.String() != inv.MatterNum || !continued {
		t.Fatalf("matter number incomplete or did not paginate: %d/%d bytes, continued=%v", printed.Len(), len(inv.MatterNum), continued)
	}
}
