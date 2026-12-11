package billing

import (
	"context"
	"fmt"
)

// PlainReport is a report other parts of the core print with the invoice PDF writer, so
// every PDF the core makes shares one renderer (PRD batch 3 section 7.8: the trust
// reconciliation report). It draws the firm block like an invoice, the title, label and
// value facts, then headed sections of text and tables.
type PlainReport struct {
	Title    string
	Facts    []ReportFact
	Sections []ReportSection
	// Footer prints at the bottom of every page beside the page count.
	Footer string
}

// ReportFact is one label and value line under the title.
type ReportFact struct {
	Label, Value string
}

// ReportSection is a heading, then its paragraphs, then its table when it has columns.
// Empty prints in place of the rows when there are none. Total is a bold last row.
type ReportSection struct {
	Heading string
	Text    []string
	Columns []ReportColumn
	Rows    [][]string
	Total   []string
	Empty   string
}

// ReportColumn is a table column: its heading, its share of the page width (the shares
// of a table add up to 1) and whether it lines up on the right, as amounts do.
type ReportColumn struct {
	Name  string
	Share float64
	Right bool
}

// RenderReportPDF draws r on US Letter pages with the invoice's fonts, colors and firm
// block. A table that runs past a page goes on with its column headings repeated.
func (s *Service) RenderReportPDF(ctx context.Context, r PlainReport) ([]byte, error) {
	L, err := loadLayout()
	if err != nil {
		return nil, err
	}
	firm := untab(s.setting(ctx, "firm.name"))
	logo := s.firmLogo(ctx)
	doc := &pdfDoc{}
	page := doc.page()
	width := L.Right - L.Margin

	y := L.Top - L.FirmSize
	if logo != nil {
		h := L.LogoMaxHeight
		w := h * float64(logo.width) / float64(logo.height)
		if w > L.LogoMaxWidth {
			w, h = L.LogoMaxWidth, L.LogoMaxWidth*float64(logo.height)/float64(logo.width)
		}
		page.imageAt(w, h, L.Margin, L.Top-h)
		y = L.Top - h - L.Gap - L.FirmSize
	}
	if firm != "" {
		var below bool
		for _, part := range capLines(fitLines(firm, fontBold, L.FirmSize, width), L.FirmLines, fontBold, L.FirmSize, width) {
			if below {
				y -= L.FirmSize + 2
			}
			below = true
			page.text(L.Margin, y, fontBold, L.FirmSize, inkColor, part)
		}
		y -= L.Line + L.Gap
	}
	for _, part := range wrapText(r.Title, fontBold, L.HeadingSize+4, width) {
		page.text(L.Margin, y, fontBold, L.HeadingSize+4, accentColor, part)
		y -= L.Line + 4
	}
	y -= L.Gap
	newPage := func() {
		page = doc.page()
		y = L.Top - L.SmallSize
		suffix := r.Title + " (continued)"
		if firm != "" {
			suffix = " · " + suffix
		}
		page.text(L.Margin, y, fontRegular, L.SmallSize, mutedColor, runningHeader(firm, suffix, L.SmallSize, width))
		y -= L.Section
	}
	room := func(need float64) {
		if y-need < L.BodyBottom {
			newPage()
		}
	}
	labelX := L.Margin + width*0.38
	for _, f := range r.Facts {
		lines := wrapText(f.Value, fontRegular, L.BodySize, L.Right-labelX)
		// A value that fits on a fresh page moves there whole; a longer one, such as a very
		// long account name, carries on line by line so no line runs into the footer.
		h := float64(len(lines)) * L.Line
		if h > L.Top-L.BodyBottom-L.Section*3 {
			h = L.Line
		}
		room(h)
		label := f.Label
		for _, part := range lines {
			room(L.Line)
			page.text(L.Margin, y, fontBold, L.BodySize, inkColor, label)
			label = ""
			page.text(labelX, y, fontRegular, L.BodySize, inkColor, part)
			y -= L.Line
		}
	}
	y -= L.Gap

	for _, sec := range r.Sections {
		room(L.Line*3 + L.Section)
		heading := func(title string) {
			page.text(L.Margin, y, fontBold, L.HeadingSize, accentColor, title)
			y -= L.HeadingDrop
			page.rule(L.Margin, y, L.Right, 0.75, accentColor)
			y -= L.Line + 1
		}
		heading(sec.Heading)
		for _, para := range sec.Text {
			for _, part := range wrapText(para, fontRegular, L.BodySize, width) {
				room(L.Line)
				page.text(L.Margin, y, fontRegular, L.BodySize, inkColor, part)
				y -= L.Line
			}
			y -= L.RowGap
		}
		if len(sec.Columns) == 0 {
			y -= L.Section - L.Line
			continue
		}
		xs := make([]float64, len(sec.Columns))
		ws := make([]float64, len(sec.Columns))
		x := L.Margin + L.Inset
		inner := width - 2*L.Inset
		for i, c := range sec.Columns {
			xs[i], ws[i] = x, inner*c.Share-L.Inset
			x += inner * c.Share
		}
		cell := func(i int, yy float64, f pdfFont, text string) {
			if sec.Columns[i].Right {
				page.textRight(xs[i]+ws[i], yy, f, L.BodySize, inkColor, text)
				return
			}
			page.text(xs[i], yy, f, L.BodySize, inkColor, text)
		}
		header := func() {
			page.rect(L.Margin, y-5, width, L.Line+6, bandColor)
			for i, c := range sec.Columns {
				if c.Right {
					page.textRight(xs[i]+ws[i], y, fontBold, L.SmallSize, inkColor, c.Name)
				} else {
					page.text(xs[i], y, fontBold, L.SmallSize, inkColor, c.Name)
				}
			}
			y -= L.Line + L.Gap
		}
		header()
		row := func(vals []string, f pdfFont) {
			wrapped := make([][]string, len(sec.Columns))
			var lines int
			for i := range sec.Columns {
				v := ""
				if i < len(vals) {
					v = vals[i]
				}
				if sec.Columns[i].Right {
					wrapped[i] = []string{v}
				} else {
					wrapped[i] = wrapText(v, f, L.BodySize, ws[i])
				}
				lines = max(lines, len(wrapped[i]))
			}
			if y-float64(lines)*L.Line < L.BodyBottom {
				newPage()
				heading(sec.Heading + " (continued)")
				header()
			}
			for n := range lines {
				// A row taller than a page keeps going on the next one, under the
				// section heading and column header again.
				if y-L.Line < L.BodyBottom {
					newPage()
					heading(sec.Heading + " (continued)")
					header()
				}
				for i := range sec.Columns {
					if n < len(wrapped[i]) {
						cell(i, y, f, wrapped[i][n])
					}
				}
				y -= L.Line
			}
			y -= L.RowGap - 3
		}
		if len(sec.Rows) == 0 && sec.Empty != "" {
			room(L.Line)
			page.text(xs[0], y, fontRegular, L.BodySize, mutedColor, sec.Empty)
			y -= L.Line
		}
		for _, vals := range sec.Rows {
			row(vals, fontRegular)
		}
		if len(sec.Total) > 0 {
			page.rule(L.Margin, y+L.Line-2, L.Right, 0.5, ruleColor)
			row(sec.Total, fontBold)
		}
		y -= L.Section - L.Line
	}

	for i, p := range doc.pages {
		p.rule(L.Margin, L.FooterY+L.Line, L.Right, 0.5, ruleColor)
		p.text(L.Margin, L.FooterY, fontRegular, L.SmallSize, mutedColor, r.Footer)
		p.textRight(L.Right, L.FooterY, fontRegular, L.SmallSize, mutedColor, fmt.Sprintf("Page %d of %d", i+1, len(doc.pages)))
	}
	return doc.bytes(logo)
}
