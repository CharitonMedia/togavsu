package billing

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"
	"testing"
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
	// The header of a continued page wraps inside the page too.
	checkContinuedHeader(t, pdf, firm+" · Invoice "+inv.Number+" (continued)")
}

// checkContinuedHeader finds the lines of header, the small line at the top of each
// continued page, and checks that they read back whole and stay inside the page width.
func checkContinuedHeader(t *testing.T, pdf []byte, header string) {
	t.Helper()
	L, _ := loadLayout()
	var parts []string
	for _, p := range pdfPlacedText(t, pdf) {
		// The header starts at the top of the second page and its lines follow one another.
		if len(parts) == 0 && (p.x != L.Margin || p.y != L.Top-L.SmallSize) {
			continue
		}
		if p.x != L.Margin || !strings.Contains(header, p.text) {
			break
		}
		if w := textWidth(p.text, fontRegular, L.SmallSize); w > L.Right-L.Margin {
			t.Fatalf("continued-page header line is %.1fpt wide, past the %.1fpt page", w, L.Right-L.Margin)
		}
		parts = append(parts, p.text)
	}
	if len(parts) == 0 || strings.Join(parts, " ") != header && strings.Join(parts, "") != header {
		t.Fatalf("continued-page header did not wrap whole: %q", parts)
	}
}

// A firm name or contact line that fits prints exactly as written, spacing included.
func TestInvoicePDFHeaderKeepsSpacing(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Spacing", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 5, nil)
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
	checkContinuedHeader(t, pdf, firm+" · Tall row (continued)")
	if !inOrder(got, "Charges", "Description", "First", "Charges (continued)", "Description", "Charges (continued)", "Description", "Last", "Total") {
		t.Fatalf("tall row did not repeat the heading and header:\n%s", strings.Join(got, "\n"))
	}
}
