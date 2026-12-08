package billing

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

var tjString = regexp.MustCompile(`\(((?:[^()\\]|\\.)*)\) Tj`)

// pdfStrings is every string the PDF prints, in drawing order, decoded from WinAnsi.
func pdfStrings(pdf []byte) []string {
	var out []string
	for _, m := range tjString.FindAllSubmatch(pdf, -1) {
		var b strings.Builder
		raw := m[1]
		for i := 0; i < len(raw); i++ {
			if raw[i] == '\\' && i+1 < len(raw) {
				i++
			}
			b.WriteRune(rune(raw[i]))
		}
		out = append(out, b.String())
	}
	return out
}

// inOrder reports whether each want appears among got, in that order.
func inOrder(got []string, want ...string) bool {
	i := 0
	for _, g := range got {
		if i < len(want) && g == want[i] {
			i++
		}
	}
	return i == len(want)
}

// pngLogo is a small PNG with a transparent corner.
func pngLogo(t *testing.T) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, 24, 12))
	for y := 0; y < 12; y++ {
		for x := 0; x < 24; x++ {
			if x > 4 {
				img.Set(x, y, color.NRGBA{0x1f, 0x3b, 0x5e, 0xff})
			}
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The invoice PDF prints Billing item, Unit, Rate and Total columns, groups time and expense
// lines under their own headings with subtotals, prints money with "$" and thousands
// separators and dates as "Nov 17, 2026", and renders without a logo.
func TestInvoicePDFSectionsAndFormats(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Quill estate", "hourly", 0, 0)
	rate, five := domain.Cents(250_00), 5
	for _, e := range []struct{ day, desc string }{{"2026-11-17", "Research and case preparation"}, {"2026-11-18", "Client conference"}} {
		day, desc := e.day, e.desc
		if _, err := f.svc.CreateTime(f.ctx, f.attorney, TimeInput{MatterID: &m.ID, WorkedOn: &day, Increments: &five,
			Description: &desc, ActivityTypeID: &f.activity, RateCents: &rate}); err != nil {
			t.Fatal(err)
		}
	}
	day, desc, amount, none := "2026-11-29", "Filing and copying", domain.Cents(1_250_00), 0
	if _, err := f.svc.CreateExpense(f.ctx, f.staff, ExpenseInput{MatterID: &m.ID, IncurredOn: &day, Description: &desc,
		AmountCents: &amount, ExpenseTypeID: &f.expType, MarkupPercent: &none}); err != nil {
		t.Fatal(err)
	}
	inv := f.sent(m.ID)
	restore := overrideSettings(f.svc, settingOverride{"firm.name": "Dewey, Cheatum, and Howe", "firm.address": "123 Main St.",
		"firm.phone": "+16605550142", "firm.email": "billing@dch.example"})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	if bytes.Contains(pdf, []byte("/XObject")) || bytes.Contains(pdf, []byte("/Im1")) {
		t.Fatal("no logo is configured, so none is drawn")
	}
	got := pdfStrings(pdf)
	text := strings.Join(got, "\n")
	for _, want := range []string{"Dewey, Cheatum, and Howe", "123 Main St.", "(660) 555-0142", "billing@dch.example", "INVOICE",
		inv.Number, longDate(inv.IssuedOn), longDate(inv.DueOn), "Sent", "Cora Client Quill estate",
		"Nov 17, 2026 · Ada Attorney", "Nov 29, 2026", "Payment is due within 30 days of the invoice date.", "Invoice " + inv.Number + " · Page 1 of 1"} {
		if !strings.Contains(text, want) {
			t.Fatalf("pdf lacks %q in:\n%s", want, text)
		}
	}
	if longDate(inv.IssuedOn) != "Jun 15, 2026" {
		t.Fatalf("header date: %q", longDate(inv.IssuedOn))
	}
	if regexp.MustCompile(`\d{4}-\d{2}-\d{2}`).MatchString(text) {
		t.Fatalf("an ISO date is printed:\n%s", text)
	}
	if strings.Contains(text, "Description") || strings.Contains(text, " h at ") {
		t.Fatalf("old line layout printed:\n%s", text)
	}
	if !inOrder(got, "Billing item", "Unit", "Rate", "Total",
		"Time", "0.50 h", "$250.00/h", "$125.00", "Time subtotal", "$250.00",
		"Expenses", "1", "$1,250.00", "Filing and copying", "Expenses subtotal", "$1,250.00",
		"Subtotal", "$1,500.00", "Total", "$1,500.00", "Paid", "$0.00", "Balance due", "$1,500.00") {
		t.Fatalf("sections out of order:\n%s", text)
	}
	// Draft order between same-day-created entries is not fixed, so check each time line
	// lands between the Time heading and its subtotal.
	for _, line := range []string{"Research and case preparation", "Client conference"} {
		if !inOrder(got, "Time", line, "Time subtotal") || inOrder(got, "Time subtotal", line) {
			t.Fatalf("%q printed outside the Time section:\n%s", line, text)
		}
	}
	if inOrder(got, "Expenses", "Research and case preparation") || inOrder(got, "Time subtotal", "Client conference") {
		t.Fatalf("a time line printed outside the Time section:\n%s", text)
	}
}

// The PDF reads a line's date, person, hours and rate from the snapshot the line took when
// it was drafted, and only while the line's text still carries each one: a detail removed by
// editing the line stays off the PDF. Flat fees and adjustments get their own sections; an
// empty section is omitted.
func TestInvoicePDFRows(t *testing.T) {
	f := newFx(t)
	// The expense carries a markup, which needs the firm's markup setting on, and its
	// line shows the cost and percent as when the firm shows markup on invoices.
	defer markupOn(f.svc)()
	m, _ := f.matter("Rows", "hourly", 0, 0)
	te := f.logTime(f.attorney, m.ID, "2026-11-17", 5, nil)
	ex := f.expense(m.ID, 10_00, 10)
	timed, err := f.svc.timeLine(f.ctx, te)
	if err != nil {
		t.Fatal(err)
	}
	spent, err := expenseLine(ex, true)
	if err != nil {
		t.Fatal(err)
	}
	if timed.On != "2026-11-17" || timed.By != "Ada Attorney" || timed.Minutes != 30 || timed.RateCents != 250_00 || spent.On != "2026-06-02" {
		t.Fatalf("snapshot: %+v %+v", timed, spent)
	}
	edit := func(l Line, text string) Line { l.Description = text; return l }
	inv := Invoice{Lines: []Line{
		timed,
		edit(timed, "2026-11-17 Ada Attorney: Revised pleading (0.50 h at 250.00/h)"),
		edit(timed, "2026-11-17 Revised pleading (0.50 h at 250.00/h)"),
		edit(timed, "Edited by staff"),
		spent,
		edit(spent, "Edited expense"),
		{Kind: LineFlatFee, Description: "Will package", AmountCents: 3_000_00},
		{Kind: LineAdjustment, Description: "Courtesy credit", AmountCents: -50_00},
	}}
	secs := pdfSections(inv)
	var titles []string
	for _, s := range secs {
		titles = append(titles, s.title)
	}
	if strings.Join(titles, ",") != "Time,Expenses,Flat fees,Adjustments" {
		t.Fatalf("sections: %v", titles)
	}
	for i, want := range []printRow{
		{date: "Nov 17, 2026", who: "Ada Attorney", text: "Draft pleading", unit: "0.50 h", rate: "$250.00/h", total: "$125.00"},
		{date: "Nov 17, 2026", who: "Ada Attorney", text: "Revised pleading", unit: "0.50 h", rate: "$250.00/h", total: "$125.00"},
		{date: "Nov 17, 2026", text: "Revised pleading", unit: "0.50 h", rate: "$250.00/h", total: "$125.00"},
		{text: "Edited by staff", total: "$125.00"},
	} {
		if r := secs[0].rows[i]; r != want {
			t.Fatalf("time row %d: %+v, want %+v", i, r, want)
		}
	}
	if r := secs[1].rows[0]; r != (printRow{date: "Jun 2, 2026", text: "Court filing fee ($10.00 plus 10%)", unit: "1", total: "$11.00"}) {
		t.Fatalf("expense row: %+v", r)
	}
	if r := secs[1].rows[1]; r != (printRow{text: "Edited expense", unit: "1", total: "$11.00"}) {
		t.Fatalf("edited expense row: %+v", r)
	}
	// A line drafted before the snapshot is read from its text alone.
	old := Line{Kind: LineTime, SourceID: te.ID, Description: "2026-11-17 Ada Attorney: Draft pleading (0.50 h at 250.00/h)", AmountCents: 125_00}
	if r := pdfRow(old); r != secs[0].rows[0] {
		t.Fatalf("pre-snapshot line: %+v", r)
	}
	if r := pdfRow(edit(old, "Edited by staff")); r != (printRow{text: "Edited by staff", total: "$125.00"}) {
		t.Fatalf("pre-snapshot edited line: %+v", r)
	}
	if secs[2].subtotal != 3_000_00 || secs[2].rows[0].total != "$3,000.00" || secs[3].rows[0].total != "-$50.00" || secs[3].rows[0].unit != "" {
		t.Fatalf("flat fee and adjustment: %+v %+v", secs[2], secs[3])
	}
	if got := pdfSections(Invoice{Lines: []Line{{Kind: LineFlatFee, Description: "Fee", AmountCents: 1}}}); len(got) != 1 || got[0].title != "Flat fees" {
		t.Fatalf("empty sections are omitted: %+v", got)
	}
	for in, want := range map[domain.Cents]string{0: "$0.00", 5: "$0.05", 999_99: "$999.99", 1_000_00: "$1,000.00", 1_234_567_89: "$1,234,567.89", -1_250_00: "-$1,250.00"} {
		if got := dollars(in); got != want {
			t.Fatalf("dollars(%d) = %q, want %q", in, got, want)
		}
	}
	if longDate("2026-11-17") != "Nov 17, 2026" || longDate("") != "" || longDate("soon") != "soon" {
		t.Fatal("longDate")
	}
	if usPhone("+16605550142") != "(660) 555-0142" || usPhone("+442071234567") != "+442071234567" {
		t.Fatal("usPhone")
	}
}

// A PNG logo is drawn with its transparency; a file that is not an image prints no logo.
func TestInvoicePDFPNGLogo(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Logo", "hourly", 0, 0)
	f.logTime(f.attorney, m.ID, "2026-06-01", 2, nil)
	inv := f.sent(m.ID)
	logo := pngLogo(t)
	f.svc.d.Logo = func(context.Context, domain.ID) ([]byte, error) { return logo, nil }
	restore := overrideSettings(f.svc, settingOverride{"firm.logo_file_id": string(f.id())})
	defer restore()
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	for _, want := range []string{"/Width 24 /Height 12 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode /SMask 6 0 R", "/DeviceGray", "/XObject << /Im1 5 0 R >>"} {
		if !bytes.Contains(pdf, []byte(want)) {
			t.Fatalf("pdf lacks %q", want)
		}
	}
	logo = []byte("not an image")
	pdf, _, err = f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil || bytes.Contains(pdf, []byte("/Im1")) {
		t.Fatalf("a bad logo file still renders, without the logo: %v", err)
	}
	checkXref(t, pdf)
}

// A long invoice breaks across pages, repeating the column header and the section heading.
func TestInvoicePDFPageBreaks(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Long", "hourly", 0, 0)
	for i := 0; i < 45; i++ {
		f.logTime(f.attorney, m.ID, "2026-06-01", 5, nil)
	}
	inv := f.sent(m.ID)
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	got := pdfStrings(pdf)
	if strings.Count(strings.Join(got, "\n"), "Billing item") < 2 || !inOrder(got, "Time", "Time (continued)", "Time subtotal", "Balance due") {
		t.Fatalf("page break did not repeat the header:\n%s", strings.Join(got, "\n"))
	}
	pages := bytes.Count(pdf, []byte("/Type /Page /Parent"))
	last := fmt.Sprintf("Invoice %s · Page %d of %d", inv.Number, pages, pages)
	if pages < 2 || !inOrder(got, fmt.Sprintf("Invoice %s · Page 1 of %d", inv.Number, pages), last) {
		t.Fatalf("page count footer:\n%s", strings.Join(got, "\n"))
	}
}

// Bill To prints each client's name and current mailing address, preferring the primary
// address over an older or non-primary one, and leaves the matter name to the Matter block.
func TestInvoicePDFBillToMailingAddress(t *testing.T) {
	f := newFx(t)
	m, client := f.matter("Quill estate", "hourly", 0, 0)
	for _, a := range []domain.ContactAddress{
		{Line1: "9 Old Rd.", City: "Macon", Region: "MO", PostalCode: "63552", Primary: true, EffectiveTo: "2025-01-01"},
		{Label: "home", Line1: "55 Side St.", City: "Kirksville", Region: "MO", PostalCode: "63501"},
		{Label: "mailing", Line1: "PO Box 12", Line2: "Attn: Cora", City: "Kirksville", Region: "MO", PostalCode: "63501", Country: "US", Primary: true},
	} {
		a.ID, a.ContactID = f.id(), client
		if err := f.pm.InsertAddress(f.ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	rate, five, day, desc := domain.Cents(250_00), 5, "2026-11-17", "Research"
	if _, err := f.svc.CreateTime(f.ctx, f.attorney, TimeInput{MatterID: &m.ID, WorkedOn: &day, Increments: &five,
		Description: &desc, ActivityTypeID: &f.activity, RateCents: &rate}); err != nil {
		t.Fatal(err)
	}
	inv := f.sent(m.ID)
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := pdfStrings(pdf)
	if !inOrder(got, "BILL TO", "Cora Client Quill estate", "PO Box 12", "Attn: Cora", "Kirksville, MO 63501", "MATTER") {
		t.Fatalf("bill to block:\n%s", strings.Join(got, "\n"))
	}
	text := strings.Join(got, "\n")
	for _, not := range []string{"9 Old Rd.", "55 Side St.", "US"} {
		if strings.Contains(text, "\n"+not+"\n") {
			t.Fatalf("bill to printed %q:\n%s", not, text)
		}
	}
}

// Bill To uses the same current-address rule as the invoice email: an address dated to start
// later does not print yet, and one whose end date is still ahead is still in effect.
func TestMailingLinesInEffectToday(t *testing.T) {
	today := "2026-11-17"
	rows := []domain.ContactAddress{
		{Line1: "1 Future Ln.", City: "Macon", Region: "MO", PostalCode: "63552", Primary: true, EffectiveFrom: "2026-12-01"},
		{Line1: "2 Ending Ave.", City: "Kirksville", Region: "MO", PostalCode: "63501", EffectiveFrom: "2026-01-01", EffectiveTo: "2026-12-31"},
		{Line1: "3 Gone St.", City: "Kirksville", Region: "MO", PostalCode: "63501", Primary: true, EffectiveTo: "2026-11-16"},
	}
	got := strings.Join(mailingLines(rows, today), " | ")
	if got != "2 Ending Ave. | Kirksville, MO 63501" {
		t.Fatalf("mailing lines on %s: %q", today, got)
	}
	got = strings.Join(mailingLines(rows, "2026-12-01"), " | ")
	if got != "1 Future Ln. | Macon, MO 63552" {
		t.Fatalf("mailing lines once the new address starts: %q", got)
	}
}

// A description taller than a page continues on the next page instead of running off the
// bottom, and a long unbroken word wraps in linear time.
func TestInvoicePDFLongRowContinues(t *testing.T) {
	f := newFx(t)
	m, _ := f.matter("Long", "hourly", 0, 0)
	rate, five, day := domain.Cents(250_00), 5, "2026-11-17"
	desc := strings.Repeat("WWWW ", 400) + "LASTWORD"
	if _, err := f.svc.CreateTime(f.ctx, f.attorney, TimeInput{MatterID: &m.ID, WorkedOn: &day, Increments: &five,
		Description: &desc, ActivityTypeID: &f.activity, RateCents: &rate}); err != nil {
		t.Fatal(err)
	}
	inv := f.sent(m.ID)
	pdf, _, err := f.svc.InvoicePDF(f.ctx, f.staff, inv.ID)
	if err != nil {
		t.Fatal(err)
	}
	checkXref(t, pdf)
	got := pdfStrings(pdf)
	first, cont, last := -1, -1, -1
	for i, g := range got {
		switch {
		case first < 0 && strings.HasPrefix(g, "WWWW"):
			first = i
		case g == "Time (continued)":
			cont = i
		case strings.HasSuffix(g, "LASTWORD"):
			last = i
		}
	}
	if first < 0 || cont < first || last < cont || !inOrder(got[last:], "Time subtotal") {
		t.Fatalf("long row did not continue on a new page:\n%s", strings.Join(got, "\n"))
	}
	for _, y := range regexp.MustCompile(`(-?[0-9.]+) Td \(`).FindAllSubmatch(pdf, -1) {
		var v float64
		fmt.Sscan(string(y[1]), &v)
		if v < 0 {
			t.Fatalf("text drawn below the page at y=%v", v)
		}
	}

	long := strings.Repeat("x", 20000)
	lines := wrapText(long, fontRegular, 10, 286)
	if len(lines) < 2 || strings.Join(lines, "") != long {
		t.Fatalf("long word wrap lost text: %d lines", len(lines))
	}
	for i, l := range lines {
		if w := textWidth(l, fontRegular, 10); w > 286 {
			t.Fatalf("line %d is %.1fpt wide, past the 286pt column", i, w)
		}
	}
}
