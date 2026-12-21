package billing

import (
	"bytes"
	"compress/zlib"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pdffont"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// pdfLayout is the invoice page design in PDF points on US Letter: margins, columns, line
// spacing and font sizes. It is a fixed page design shipped with the code, like the app stylesheet,
// not a firm setting; the firm's name, contact lines, logo and terms come from the registry.
// FirmLines is the most lines the firm name takes at the top of the first page, so a very
// long name can't push the body off it.
// UnitX, RateX and Right are the right edges of the Unit, Rate and Total columns (Total is
// inset by Inset); ItemWidth is the width the billing item text wraps to.
type pdfLayout struct {
	Top           float64 `json:"top"`
	Margin        float64 `json:"margin"`
	Right         float64 `json:"right"`
	Inset         float64 `json:"inset"`
	LogoMaxWidth  float64 `json:"logo_max_width"`
	LogoMaxHeight float64 `json:"logo_max_height"`
	HeaderX       float64 `json:"header_x"`
	MatterX       float64 `json:"matter_x"`
	UnitX         float64 `json:"unit_x"`
	RateX         float64 `json:"rate_x"`
	ItemWidth     float64 `json:"item_width"`
	TotalsX       float64 `json:"totals_x"`
	BodyBottom    float64 `json:"body_bottom"`
	FooterY       float64 `json:"footer_y"`
	Line          float64 `json:"line"`
	SmallLine     float64 `json:"small_line"`
	Gap           float64 `json:"gap"`
	Section       float64 `json:"section"`
	RowGap        float64 `json:"row_gap"`
	TitleSize     float64 `json:"title_size"`
	FirmSize      float64 `json:"firm_size"`
	HeadingSize   float64 `json:"heading_size"`
	BodySize      float64 `json:"body_size"`
	SmallSize     float64 `json:"small_size"`
	HeadingDrop   float64 `json:"heading_drop"`
	BalanceGap    float64 `json:"balance_gap"`
	FirmLines     int     `json:"firm_lines"`
}

//go:embed pdf_layout.json
var pdfLayoutJSON []byte

var loadLayout = sync.OnceValues(func() (pdfLayout, error) {
	var l pdfLayout
	dec := json.NewDecoder(bytes.NewReader(pdfLayoutJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return pdfLayout{}, fmt.Errorf("billing: pdf layout: %w", err)
	}
	return l, nil
})

// Colors of the page: body text, labels and meta lines, the header band and row rules.
var (
	inkColor    = rgb{0.13, 0.15, 0.19}
	mutedColor  = rgb{0.42, 0.45, 0.50}
	accentColor = rgb{0.12, 0.23, 0.37}
	bandColor   = rgb{0.94, 0.95, 0.96}
	ruleColor   = rgb{0.84, 0.86, 0.88}
)

// renderPDF draws the invoice on US Letter pages: the firm's logo and contact details, the
// invoice block, the matter and client, the lines in headed Time, Expenses, Flat fees and
// Adjustments sections with subtotals, the totals, and the payment terms on every page.
// Latin-1 text prints in the standard Helvetica fonts; every other character comes from the
// Unicode fonts internal/pdffont embeds. The logo is drawn when it is a JPEG or PNG.
func (s *Service) renderPDF(ctx context.Context, inv Invoice) ([]byte, error) {
	clients, err := s.billingClients(ctx, inv.MatterID)
	if err != nil {
		return nil, err
	}
	return s.renderPDFForClients(ctx, inv, clients)
}

func (s *Service) renderPDFForClients(ctx context.Context, inv Invoice, clients []practice.BillingClient) ([]byte, error) {
	L, err := loadLayout()
	if err != nil {
		return nil, err
	}
	firm := untab(s.setting(ctx, "firm.name"))
	if firm == "" {
		firm = "Invoice"
	}
	logo := s.firmLogo(ctx)
	doc := &pdfDoc{}
	page := doc.page()

	// Firm block, top left: logo, name, then each contact line the firm has filled in.
	first := page
	y := L.Top - L.FirmSize

	// Compute the running header once; a long invoice number may span many pages.
	continuedHeader := runningHeader(firm, " · Invoice "+inv.Number+" (continued)", L.SmallSize, L.Right-L.Margin)
	newPage := func() {
		page = doc.page()
		y = L.Top - L.SmallSize
		page.text(L.Margin, y, fontRegular, L.SmallSize, mutedColor, continuedHeader)
		y -= L.Section
	}
	// room is how every block below the header makes space: when the needed points below y
	// would pass the body bottom, it starts a continued page and runs cont there (a table
	// repeats its column header), and reports that it did. A block calls it before each
	// line, or before a group it keeps together; with no need given, y itself must be on the
	// body.
	room := func(cont func(), need ...float64) bool {
		var h float64
		for _, n := range need {
			h += n
		}
		if y-h >= L.BodyBottom {
			return false
		}
		newPage()
		if cont != nil {
			cont()
		}
		return true
	}
	// keep is the room a group of lines of height h asks for: the whole group when it fits
	// on a fresh page, so it moves there in one piece, and one line otherwise.
	keep := func(h, line float64) float64 {
		if h <= L.Top-L.BodyBottom-L.Section*3 {
			return h
		}
		return line
	}

	if logo != nil {
		h := L.LogoMaxHeight
		w := h * float64(logo.width) / float64(logo.height)
		if w > L.LogoMaxWidth {
			w, h = L.LogoMaxWidth, L.LogoMaxWidth*float64(logo.height)/float64(logo.width)
		}
		page.imageAt(w, h, L.Margin, L.Top-h)
		y = L.Top - h - L.Gap - L.FirmSize
	}
	// The firm block keeps left of the invoice block: a long name or contact line wraps
	// within that column instead of running under the invoice details.
	firmWidth := L.HeaderX - L.Gap - L.Margin
	var below bool
	for _, line := range capLines(fitLines(firm, fontBold, L.FirmSize, firmWidth), L.FirmLines, fontBold, L.FirmSize, firmWidth) {
		if below {
			y -= L.FirmSize + 2
		}
		below = true
		page.text(L.Margin, y, fontBold, L.FirmSize, inkColor, line)
	}
	y -= L.Line + 2
	// Every contact line prints in full: the address first, then the phone, email and
	// website, each wrapped whole so a long email address stays usable. A block too tall for
	// the page carries onto a continued page like the body does.
	var address, others []string
	for _, key := range []string{"firm.address", "firm.phone", "firm.email", "firm.website"} {
		v := untab(s.setting(ctx, key))
		if key == "firm.phone" {
			v = usPhone(v)
		}
		var lines []string
		for _, line := range strings.Split(v, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				lines = append(lines, line)
			}
		}
		if len(lines) == 0 {
			continue
		}
		if key == "firm.address" {
			for _, line := range lines {
				address = append(address, fitLines(line, fontRegular, L.SmallSize+0.5, firmWidth)...)
			}
			continue
		}
		others = append(others, fitLines(strings.Join(lines, " "), fontRegular, L.SmallSize+0.5, firmWidth)...)
	}
	for _, part := range append(address, others...) {
		room(nil)
		page.text(L.Margin, y, fontRegular, L.SmallSize+0.5, mutedColor, part)
		y -= L.SmallLine
	}

	// Invoice block, top right.
	hy := L.Top - L.TitleSize*0.75
	first.textRight(L.Right, hy, fontBold, L.TitleSize, accentColor, "INVOICE")
	hy -= L.TitleSize*0.5 + L.Line
	// The values sit in a column right of the widest label, and a value too long for it, such
	// as a long invoice number, wraps onto more lines instead of running into its label.
	meta := []struct{ label, value string }{{"Number", inv.Number}, {"Date", longDate(inv.IssuedOn)}, {"Due", longDate(inv.DueOn)}, {"Status", statusLabel(inv.Status)}}
	var labelWidth float64
	for _, kv := range meta {
		labelWidth = max(labelWidth, textWidth(kv.label, fontRegular, L.SmallSize))
	}
	valueWidth := L.Right - L.HeaderX - labelWidth - L.Gap
	// The block keeps to the body like every other block: a value too long for the first
	// page carries on at the top right of the next, beside the firm block or alone.
	at := slices.Index(doc.pages, first)
	for _, kv := range meta {
		label := kv.label
		for _, part := range fitLines(kv.value, fontBold, L.BodySize, valueWidth) {
			if hy < L.BodyBottom {
				if at++; at == len(doc.pages) {
					newPage()
				}
				hy = L.Top - L.SmallSize - L.Section
			}
			on := doc.pages[at]
			on.text(L.HeaderX, hy, fontRegular, L.SmallSize, mutedColor, label)
			label = ""
			on.textRight(L.Right, hy, fontBold, L.BodySize, inkColor, part)
			hy -= L.Line
		}
	}
	// The body starts below whichever of the two blocks ends lower on the later page.
	switch mine := slices.Index(doc.pages, page); {
	case at > mine:
		page, y = doc.pages[at], hy
	case at == mine:
		y = min(y, hy)
	}
	y -= L.Gap
	page.rule(L.Margin, y, L.Right, 0.75, ruleColor)
	y -= L.Section

	// Bill to, left; matter, right. The two columns go down row by row through room, so a
	// long client list or matter name carries on to the next page in step.
	type cell struct {
		f    pdfFont
		size float64
		c    rgb
		text string
		drop float64
	}
	var left, right []cell
	groups := map[int]int{} // first row of each client: its row count
	today := s.today(ctx)
	if len(clients) > 0 {
		left = append(left, cell{fontBold, L.SmallSize, mutedColor, "BILL TO", L.Line + 1})
		width := L.MatterX - L.Margin - L.Gap
		for _, client := range clients {
			if client.Name == "" {
				continue
			}
			start := len(left)
			for _, part := range wrapText(client.Name, fontBold, L.BodySize, width) {
				left = append(left, cell{fontBold, L.BodySize, inkColor, part, L.Line})
			}
			for _, line := range mailingLines(client.Addresses, today) {
				for _, part := range wrapText(line, fontRegular, L.BodySize, width) {
					left = append(left, cell{fontRegular, L.BodySize, inkColor, part, L.Line})
				}
			}
			groups[start] = len(left) - start
		}
	}
	right = append(right, cell{fontBold, L.SmallSize, mutedColor, "MATTER", L.Line + 1})
	for _, part := range fitLines(inv.MatterNum, fontBold, L.BodySize, L.Right-L.MatterX) {
		right = append(right, cell{fontBold, L.BodySize, inkColor, part, L.Line})
	}
	for _, part := range wrapText(inv.MatterName, fontRegular, L.BodySize, L.Right-L.MatterX) {
		right = append(right, cell{fontRegular, L.BodySize, inkColor, part, L.Line})
	}
	// Place the rows first, then draw each column top to bottom, so the page reads Bill To
	// and then Matter, as it always has.
	type spot struct {
		p *pdfPage
		y float64
	}
	spots := make([]spot, max(len(left), len(right)))
	for i := range spots {
		// A client's name and address stay together when they fit on one page.
		room(nil, keep(float64(groups[i])*L.Line, L.Line))
		spots[i] = spot{page, y}
		var drop float64
		for _, cells := range [][]cell{left, right} {
			if i < len(cells) {
				drop = max(drop, cells[i].drop)
			}
		}
		y -= drop
	}
	for _, col := range []struct {
		x     float64
		cells []cell
	}{{L.Margin, left}, {L.MatterX, right}} {
		for i, c := range col.cells {
			spots[i].p.text(col.x, spots[i].y, c.f, c.size, c.c, c.text)
		}
	}
	y -= L.Section - 4

	// Line table. A new page repeats the column header and the section heading.
	totalX := L.Right - L.Inset
	itemX := L.Margin + L.Inset
	header := func() {
		page.rect(L.Margin, y-5, L.Right-L.Margin, L.Line+6, bandColor)
		page.text(itemX, y, fontBold, L.SmallSize, inkColor, "Billing item")
		page.textRight(L.UnitX, y, fontBold, L.SmallSize, inkColor, "Unit")
		page.textRight(L.RateX, y, fontBold, L.SmallSize, inkColor, "Rate")
		page.textRight(totalX, y, fontBold, L.SmallSize, inkColor, "Total")
		y -= L.Line + L.Gap + 4
	}
	heading := func(title string) {
		page.text(itemX, y, fontBold, L.HeadingSize, accentColor, title)
		y -= L.HeadingDrop
		page.rule(L.Margin, y, L.Right, 0.75, accentColor)
		y -= L.Line + 1
	}
	room(nil, L.Line*4+L.Gap+4+L.Section)
	header()
	for _, sec := range pdfSections(inv) {
		room(header, L.Line*3+L.Section)
		heading(sec.title)
		ruled := false
		for _, row := range sec.rows {
			meta := strings.Join(nonEmpty(row.date, row.who), " · ")
			lines := wrapText(row.text, fontRegular, L.BodySize, L.ItemWidth)
			var metaLines []string
			if meta != "" {
				metaLines = wrapText(meta, fontRegular, L.SmallSize, L.ItemWidth)
			}
			// A row that fits on a fresh page moves there whole; a longer one starts here
			// and continues on the next page line by line.
			height := float64(len(lines))*L.Line + float64(len(metaLines))*L.SmallLine + L.RowGap
			continued := func() {
				header()
				heading(sec.title + " (continued)")
			}
			if !room(continued, keep(height, L.Line)) && ruled {
				page.rule(itemX, y+L.Line-2, L.Right-L.Inset, 0.4, ruleColor)
			}
			page.textRight(L.UnitX, y, fontRegular, L.BodySize, inkColor, row.unit)
			page.textRight(L.RateX, y, fontRegular, L.BodySize, inkColor, row.rate)
			page.textRight(totalX, y, fontRegular, L.BodySize, inkColor, row.total)
			for _, part := range lines {
				room(continued, L.Line)
				page.text(itemX, y, fontRegular, L.BodySize, inkColor, part)
				y -= L.Line
			}
			for _, part := range metaLines {
				room(continued, L.SmallLine)
				page.text(itemX, y-1, fontRegular, L.SmallSize, mutedColor, part)
				y -= L.SmallLine
			}
			y -= L.RowGap
			ruled = true
		}
		page.rule(L.TotalsX, y+L.Line-2, L.Right-L.Inset, 0.4, ruleColor)
		page.textRight(L.RateX, y, fontBold, L.SmallSize+0.5, mutedColor, sec.title+" subtotal")
		page.textRight(totalX, y, fontBold, L.BodySize, inkColor, dollars(sec.subtotal))
		y -= L.Section + L.Gap
	}

	// Totals.
	type total struct {
		label, amount string
		strong        bool
	}
	totals := []total{{"Subtotal", dollars(inv.SubtotalCents), false}}
	if !isZero(int64(inv.AdjustmentCents)) {
		totals = append(totals, total{"Adjustment", dollars(inv.AdjustmentCents), false})
	}
	if !isZero(int64(inv.InterestCents)) {
		totals = append(totals, total{"Late interest", dollars(inv.InterestCents), false})
	}
	totals = append(totals, total{"Total", dollars(inv.TotalCents), true}, total{"Paid", dollars(inv.AmountPaidCents), false})
	if !isZero(int64(inv.WriteOffCents)) {
		totals = append(totals, total{"Written off", dollars(inv.WriteOffCents), false})
	}
	room(nil, float64(len(totals)+2)*L.Line)
	y += L.Gap
	for _, row := range totals {
		f := fontRegular
		if row.strong {
			page.rule(L.TotalsX, y+L.Line-2, L.Right-L.Inset, 0.75, ruleColor)
			f = fontBold
		}
		page.text(L.TotalsX+L.Inset, y, f, L.BodySize, inkColor, row.label)
		page.textRight(totalX, y, f, L.BodySize, inkColor, row.amount)
		y -= L.Line + 2
	}
	y -= L.BalanceGap
	page.rect(L.TotalsX, y-7, L.Right-L.TotalsX, L.HeadingSize+12, bandColor)
	page.text(L.TotalsX+L.Inset, y, fontBold, L.HeadingSize+0.5, accentColor, "Balance due")
	page.textRight(totalX, y, fontBold, L.HeadingSize+0.5, accentColor, dollars(inv.BalanceDueCents))
	y -= L.Section + L.Gap

	if inv.ClientMessage != "" {
		for _, part := range wrapText(inv.ClientMessage, fontRegular, L.BodySize, L.Right-L.Margin) {
			room(nil)
			page.text(L.Margin, y, fontRegular, L.BodySize, inkColor, part)
			y -= L.Line
		}
	}

	// Footer on every page: the payment terms and the page count.
	terms := fmt.Sprintf("Payment is due within %d days of the invoice date.", s.settingInt(ctx, "billing.payment_terms_days"))
	// The page count line keeps right of the terms: a number too long to fit there is cut
	// with "..." in the footer, since the invoice details print it in full.
	termsEnd := L.Margin + textWidth(terms, fontRegular, L.SmallSize) + L.Gap
	footerNumbers := map[float64]string{}
	for i, p := range doc.pages {
		p.rule(L.Margin, L.FooterY+L.Line, L.Right, 0.5, ruleColor)
		p.text(L.Margin, L.FooterY, fontRegular, L.SmallSize, mutedColor, terms)
		count := fmt.Sprintf(" · Page %d of %d", i+1, len(doc.pages))
		width := L.Right - termsEnd - textWidth(count, fontRegular, L.SmallSize)
		number, ok := footerNumbers[width]
		if !ok {
			number = elide("Invoice "+inv.Number, fontRegular, L.SmallSize, width)
			footerNumbers[width] = number
		}
		p.textRight(L.Right, L.FooterY, fontRegular, L.SmallSize, mutedColor, number+count)
	}
	return doc.bytes(logo)
}

// firmLogo loads the logo file named by firm.logo_file_id. No setting, no reader, or a file
// that is not a JPEG or PNG prints no logo.
func (s *Service) firmLogo(ctx context.Context) *pdfImage {
	id := domain.ID(strings.TrimSpace(s.setting(ctx, "firm.logo_file_id")))
	if id.IsZero() || s.d.Logo == nil {
		return nil
	}
	raw, err := s.d.Logo(ctx, id)
	if err != nil {
		return nil
	}
	img, err := parseLogo(raw)
	if err != nil {
		return nil
	}
	return &img
}

func nonEmpty(parts ...string) []string {
	out := parts[:0]
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

// wrapText breaks s into lines no wider than width at the font and size. A word wider than
// the line is broken by character.
func wrapText(s string, f pdfFont, size, width float64) []string {
	var out []string
	for _, para := range strings.Split(s, "\n") {
		line := ""
		for _, w := range strings.Fields(para) {
			if textWidth(w, f, size) > width {
				if line != "" {
					out = append(out, line)
					line = ""
				}
				pieces := breakWord(w, f, size, width)
				out = append(out, pieces[:len(pieces)-1]...)
				w = pieces[len(pieces)-1]
			}
			if line != "" && textWidth(line+" "+w, f, size) > width {
				out = append(out, line)
				line = ""
			}
			if line != "" {
				line += " "
			}
			line += w
		}
		out = append(out, line)
	}
	return out
}

type rgb struct{ r, g, b float64 }

type pdfFont int

const (
	fontRegular pdfFont = iota
	fontBold
)

// pdfFonts holds the advance widths, in 1/1000 em, of Helvetica and Helvetica-Bold for every
// Latin-1 character from space to ÿ, as WinAnsiEncoding draws them, from the standard Adobe
// font metrics. The C1 control codes print nothing and measure 0. Font metrics, not firm
// settings.
type pdfFonts struct {
	Regular []int `json:"regular"`
	Bold    []int `json:"bold"`
}

//go:embed pdf_fonts.json
var pdfFontsJSON []byte

var loadFonts = sync.OnceValue(func() pdfFonts {
	var f pdfFonts
	dec := json.NewDecoder(bytes.NewReader(pdfFontsJSON))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil || len(f.Regular) != len(f.Bold) || len(f.Regular) <= int('ÿ'-' ') {
		panic(fmt.Sprintf("billing: pdf font metrics: %v", err))
	}
	return f
})

// breakWord cuts a word wider than width into pieces that each fit, at least one character
// to a piece. It measures each character once, as printed: a letter and the accents that
// follow it are one character, never split, and measure as the glyph they compose into.
func breakWord(w string, f pdfFont, size, width float64) []string {
	var out []string
	// pos is the width measured so far and from is where the current piece starts in it.
	var start int
	var pos, from float64
	for i := 0; i < len(w); {
		j := clusterEnd(w, i)
		cw := textWidth(w[i:j], f, size)
		if pos+cw-from > width && i > start {
			out = append(out, w[start:i])
			start, from = i, pos
		}
		pos += cw
		i = j
	}
	return append(out, w[start:])
}

// elide cuts s to fit width, whole characters only, and ends it in "..." when anything
// was cut. Text that fits comes back unchanged.
func elide(s string, f pdfFont, size, width float64) string {
	if textWidth(s, f, size) <= width {
		return s
	}
	return cutMark(s, f, size, width)
}

// cutMark is as much of s as fits width with "..." after it, whole characters only. It always
// ends in "...", so a reader can see that text was left out.
func cutMark(s string, f pdfFont, size, width float64) string {
	const dots = "..."
	room := width - textWidth(dots, f, size)
	var cut int
	var used float64
	for i := 0; i < len(s); {
		j := clusterEnd(s, i)
		used += textWidth(s[i:j], f, size)
		if used > room {
			break
		}
		cut = j
		i = j
	}
	return strings.TrimRight(s[:cut], " ") + dots
}

// capLines keeps the first most of lines. When lines run longer, the last one kept ends in
// "..." so the reader can see the text goes on. A header drawn from it keeps a fixed
// height, however long the firm's settings are. lines itself is left as it was.
func capLines(lines []string, most int, f pdfFont, size, width float64) []string {
	var kept []string
	for _, line := range lines {
		if len(kept) >= most {
			break
		}
		kept = append(kept, line)
	}
	if len(kept) == len(lines) || len(kept) == 0 {
		return kept
	}
	last := len(kept) - 1
	kept[last] = cutMark(kept[last], f, size, width)
	return kept
}

// runningHeader is the one small line at the top of every continued page: the firm name
// and suffix, with the name cut short when the whole line won't fit, so the line never
// wraps and the body below keeps its room.
func runningHeader(firm, suffix string, size, width float64) string {
	// A one-line name that fits prints exactly as entered, as it always has.
	if one := firm + suffix; !strings.Contains(firm, "\n") && textWidth(one, fontRegular, size) <= width {
		return one
	}
	firm = strings.Join(strings.Fields(firm), " ")
	name := elide(firm, fontRegular, size, width-textWidth(suffix, fontRegular, size))
	return elide(strings.TrimSpace(name+suffix), fontRegular, size, width)
}

// clusterEnd is the byte offset just past the character that starts at i in w, as printed:
// its first rune and every combining accent or conjoining Hangul jamo after it. It is the
// cluster pdffont.Split draws, so measuring and wrapping never split what prints as one glyph.
func clusterEnd(w string, i int) int {
	return pdffont.ClusterEnd(w, i)
}

// fitLines is s on one line, exactly as written, when it fits in width, and wrapped
// otherwise. Header lines go through it so a name that fits prints unchanged.
func fitLines(s string, f pdfFont, size, width float64) []string {
	if !strings.Contains(s, "\n") && textWidth(s, f, size) <= width {
		return []string{s}
	}
	return wrapText(s, f, size, width)
}

// untab turns each tab in a firm setting into a space once, before anything measures or
// prints it, so the text measures as wide as it prints.
func untab(s string) string {
	return strings.ReplaceAll(s, "\t", " ")
}

// textWidth is the printed width of s in points.
func textWidth(s string, f pdfFont, size float64) float64 {
	fonts := loadFonts()
	widths := fonts.Regular
	if f == fontBold {
		widths = fonts.Bold
	}
	var units int
	// Measure what text prints: the same runs, so a letter and accents composed into one
	// glyph measure as that glyph, and a character no font has as its "?".
	for _, run := range pdffont.Split(s, f == fontBold) {
		if run.Font != nil {
			units += run.Width()
			continue
		}
		for _, r := range run.Text {
			if r >= ' ' && r <= 'ÿ' && !unicode.IsControl(r) {
				units += widths[r-' ']
			}
		}
	}
	return float64(units) * size / 1000
}

// pdfDoc is the pages of one PDF and the embedded fonts they draw with.
type pdfDoc struct {
	pages []*pdfPage
	fonts pdffont.Set
}

type pdfPage struct {
	doc   *pdfDoc
	buf   bytes.Buffer
	image bool
}

func (d *pdfDoc) page() *pdfPage {
	p := &pdfPage{doc: d}
	d.pages = append(d.pages, p)
	return p
}

// latin1 maps text to WinAnsi bytes and escapes PDF string delimiters.
func latin1(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '(' || r == ')' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r):
		case r <= unicode.MaxLatin1:
			b.WriteByte(byte(r))
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

// text draws s at x, y. Latin-1 runs print in Helvetica (F1, F2) as before; other runs print
// in the embedded fonts (E1, E2, ...) as glyph ids. Bold text in a font with no bold cut gets
// a thin outline stroke in the same color.
func (p *pdfPage) text(x, y float64, f pdfFont, size float64, c rgb, s string) {
	if s == "" {
		return
	}
	runs := pdffont.Split(s, f == fontBold)
	if len(runs) == 1 && runs[0].Font == nil {
		fmt.Fprintf(&p.buf, "BT %.3f %.3f %.3f rg /F%d %.1f Tf %.2f %.2f Td (%s) Tj ET\n", c.r, c.g, c.b, int(f)+1, size, x, y, latin1(runs[0].Text))
		return
	}
	fmt.Fprintf(&p.buf, "BT %.3f %.3f %.3f rg %.2f %.2f Td", c.r, c.g, c.b, x, y)
	for _, r := range runs {
		if r.Font == nil {
			fmt.Fprintf(&p.buf, " /F%d %.1f Tf (%s) Tj", int(f)+1, size, latin1(r.Text))
			continue
		}
		for _, encoded := range p.doc.fonts.Use(r) {
			if r.FakeBold {
				fmt.Fprintf(&p.buf, " %.3f %.3f %.3f RG %.3f w 2 Tr /%s %.1f Tf %s Tj 0 Tr", c.r, c.g, c.b, size*0.03, encoded.Resource, size, encoded.Codes)
				continue
			}
			fmt.Fprintf(&p.buf, " /%s %.1f Tf %s Tj", encoded.Resource, size, encoded.Codes)
		}
	}
	p.buf.WriteString(" ET\n")
}

// textRight right-aligns s at x by its measured width.
func (p *pdfPage) textRight(x, y float64, f pdfFont, size float64, c rgb, s string) {
	p.text(x-textWidth(s, f, size), y, f, size, c, s)
}

func (p *pdfPage) rule(x1, y, x2, width float64, c rgb) {
	fmt.Fprintf(&p.buf, "%.3f %.3f %.3f RG %.2f w %.2f %.2f m %.2f %.2f l S\n", c.r, c.g, c.b, width, x1, y, x2, y)
}

func (p *pdfPage) rect(x, y, w, h float64, c rgb) {
	fmt.Fprintf(&p.buf, "%.3f %.3f %.3f rg %.2f %.2f %.2f %.2f re f\n", c.r, c.g, c.b, x, y, w, h)
}

func (p *pdfPage) imageAt(w, h, x, y float64) {
	p.image = true
	fmt.Fprintf(&p.buf, "q %.2f 0 0 %.2f %.2f %.2f cm /Im1 Do Q\n", w, h, x, y)
}

func (d *pdfDoc) bytes(logo *pdfImage) ([]byte, error) {
	var out bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	stream := func(dict string, data []byte) {
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n<< %s /Length %d >>\nstream\n", len(offsets), dict, len(data))
		out.Write(data)
		out.WriteString("\nendstream\nendobj\n")
	}
	out.WriteString("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	// 1 catalog, 2 pages, 3 and 4 fonts, 5 image and 6 its alpha mask (or placeholders),
	// then content+page pairs, then the embedded fonts.
	n := len(d.pages)
	kids := make([]string, n)
	for i := range d.pages {
		kids[i] = fmt.Sprintf("%d 0 R", 8+2*i)
	}
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj(fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n))
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica-Bold /Encoding /WinAnsiEncoding >>")
	if logo != nil {
		mask := ""
		if logo.alpha != nil {
			mask = " /SMask 6 0 R"
		}
		stream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /%s /BitsPerComponent 8 /Filter /%s%s",
			logo.width, logo.height, logo.space, logo.filter, mask), logo.data)
		if logo.alpha != nil {
			stream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 8 /Filter /FlateDecode",
				logo.width, logo.height), logo.alpha)
		} else {
			obj("null")
		}
	} else {
		obj("null")
		obj("null")
	}
	// The embedded fonts follow the pages.
	fontObjs, fontRes, err := d.fonts.Objects(7 + 2*n)
	if err != nil {
		return nil, err
	}
	for _, p := range d.pages {
		content := p.buf.Bytes()
		offsets = append(offsets, out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n<< /Length %d >>\nstream\n", len(offsets), len(content))
		out.Write(content)
		out.WriteString("endstream\nendobj\n")
		res := "/Font << /F1 3 0 R /F2 4 0 R"
		if fontRes != "" {
			res += " " + fontRes
		}
		res += " >>"
		if p.image && logo != nil {
			res += " /XObject << /Im1 5 0 R >>"
		}
		obj(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Resources << %s >> /Contents %d 0 R >>", res, len(offsets)))
	}
	for _, o := range fontObjs {
		if o.Stream != nil {
			stream(o.Dict, o.Stream)
		} else {
			obj(o.Dict)
		}
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, off := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, xref)
	return out.Bytes(), nil
}

// pdfImage is a logo ready to embed: a JPEG's own bytes under DCTDecode, or a PNG's pixels
// under FlateDecode with an alpha mask when it has transparency.
type pdfImage struct {
	width, height int
	space, filter string
	data, alpha   []byte
}

// maxLogoPixels bounds the PNG a logo decodes, so a huge upload cannot exhaust memory.
const maxLogoPixels = 4096 * 4096

// parseLogo reads a JPEG or PNG logo with the standard library decoders.
func parseLogo(b []byte) (pdfImage, error) {
	if cfg, err := jpeg.DecodeConfig(bytes.NewReader(b)); err == nil {
		space := "DeviceRGB"
		switch cfg.ColorModel {
		case color.GrayModel:
			space = "DeviceGray"
		case color.CMYKModel:
			space = "DeviceCMYK"
		}
		return pdfImage{width: cfg.Width, height: cfg.Height, space: space, filter: "DCTDecode", data: b}, nil
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return pdfImage{}, errors.New("billing: logo is not a JPEG or PNG")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > maxLogoPixels {
		return pdfImage{}, errors.New("billing: logo is too large")
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return pdfImage{}, err
	}
	return flateImage(img)
}

// flateImage writes an image's pixels as zlib-compressed RGB, with a gray alpha mask when any
// pixel is not opaque.
func flateImage(img image.Image) (pdfImage, error) {
	r := img.Bounds()
	w, h := r.Dx(), r.Dy()
	pix := make([]byte, 0, w*h*3)
	alpha := make([]byte, 0, w*h)
	opaque := true
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			pix = append(pix, c.R, c.G, c.B)
			alpha = append(alpha, c.A)
			opaque = opaque && c.A == 0xff
		}
	}
	data, err := deflate(pix)
	if err != nil {
		return pdfImage{}, err
	}
	out := pdfImage{width: w, height: h, space: "DeviceRGB", filter: "FlateDecode", data: data}
	if !opaque {
		if out.alpha, err = deflate(alpha); err != nil {
			return pdfImage{}, err
		}
	}
	return out, nil
}

func deflate(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw := zlib.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
