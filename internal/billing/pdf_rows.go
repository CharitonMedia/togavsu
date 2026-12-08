package billing

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// printRow is one invoice line as the PDF prints it: a meta line (date and who did the work),
// the billing item text, and the Unit, Rate and Total columns.
type printRow struct {
	date, who, text   string
	unit, rate, total string
}

// pdfSection is one headed block of the line table, with its own subtotal.
type pdfSection struct {
	title    string
	rows     []printRow
	subtotal domain.Cents
}

// sectionOrder is the order line kinds print in, with their headings.
var sectionOrder = []struct{ kind, title string }{
	{LineTime, "Time"},
	{LineExpense, "Expenses"},
	{LineFlatFee, "Flat fees"},
	{LineAdjustment, "Adjustments"},
}

// legacyTime and legacyExpense read the description timeLine and expenseLine write, for a
// line drafted before lines carried a snapshot of their source.
var (
	legacyTime    = regexp.MustCompile(`(?s)^(\d{4}-\d{2}-\d{2}) (.*?): (.*) \((\d+\.\d{2}) h at (-?\d+\.\d{2})/h\)$`)
	legacyExpense = regexp.MustCompile(`(?s)^(\d{4}-\d{2}-\d{2}) (.*)$`)
)

// pdfSections groups the invoice lines by kind, in sectionOrder, skipping empty sections.
// A kind outside sectionOrder prints last under "Other".
func pdfSections(inv Invoice) []pdfSection {
	index := map[string]int{}
	var out []pdfSection
	for _, k := range sectionOrder {
		index[k.kind] = len(out)
		out = append(out, pdfSection{title: k.title})
	}
	for _, l := range inv.Lines {
		i, ok := index[l.Kind]
		if !ok {
			i, ok = index["other"]
			if !ok {
				i = len(out)
				index["other"] = i
				out = append(out, pdfSection{title: "Other"})
			}
		}
		out[i].rows = append(out[i].rows, pdfRow(l))
		if next, err := out[i].subtotal.Add(l.AmountCents); err == nil {
			out[i].subtotal = next
		}
	}
	kept := out[:0]
	for _, sec := range out {
		if len(sec.rows) > 0 {
			kept = append(kept, sec)
		}
	}
	return kept
}

// pdfRow splits one line into the PDF columns from what the invoice stored, never from the
// time entry or expense as it reads today, so a reprint matches what was sent. The date,
// person, and hours and rate come from the line's snapshot, each only while the line's text
// still carries it where timeLine or expenseLine put it: a detail someone removed when
// editing the line on the draft stays off the PDF. A line without a snapshot is read from
// its text; one that no longer has that shape prints its text alone.
func pdfRow(l Line) printRow {
	row := printRow{text: l.Description, total: dollars(l.AmountCents)}
	switch l.Kind {
	case LineTime:
		if l.On == "" {
			if m := legacyTime.FindStringSubmatch(l.Description); m != nil {
				row.date, row.who, row.text = longDate(m[1]), m[2], m[3]
				row.unit = m[4] + " h"
				if c, ok := parseCents(m[5]); ok {
					row.rate = dollars(c) + "/h"
				}
			}
			return row
		}
		text := l.Description
		if rest, ok := strings.CutPrefix(text, l.On+" "); ok {
			row.date, text = longDate(l.On), rest
		}
		if rest, ok := strings.CutPrefix(text, l.By+": "); ok && l.By != "" {
			row.who, text = l.By, rest
		}
		if rest, ok := strings.CutSuffix(text, timeSuffix(l.Minutes, l.RateCents)); ok {
			row.unit, row.rate, text = hours(l.Minutes)+" h", dollars(l.RateCents)+"/h", rest
		}
		row.text = text
	case LineExpense:
		row.unit = "1"
		if l.On == "" {
			if m := legacyExpense.FindStringSubmatch(l.Description); m != nil {
				row.date, row.text = longDate(m[1]), m[2]
			}
			return row
		}
		if rest, ok := strings.CutPrefix(l.Description, l.On+" "); ok {
			row.date, row.text = longDate(l.On), rest
		}
	case LineFlatFee:
		row.unit = "1"
	}
	return row
}

// parseCents reads "250.00" or "-1250.00" as cents.
func parseCents(s string) (domain.Cents, bool) {
	whole, frac, ok := strings.Cut(s, ".")
	if !ok || len(frac) != 2 {
		return 0, false
	}
	n, err := strconv.ParseInt(whole+frac, 10, 64)
	if err != nil {
		return 0, false
	}
	return domain.Cents(n), true
}

// dollars formats cents as "$1,250.00", or "-$25.00" for a credit.
func dollars(c domain.Cents) string {
	plain := money(c)
	sign := ""
	if strings.HasPrefix(plain, "-") {
		sign, plain = "-", plain[1:]
	}
	whole, frac, _ := strings.Cut(plain, ".")
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	return sign + "$" + b.String() + "." + frac
}

// longDate prints a firm date as "Nov 17, 2026". Anything else prints as stored.
func longDate(day string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return day
	}
	return t.Format("Jan 2, 2006")
}

// statusLabel prints an invoice status for the client: "sent" as "Sent".
func statusLabel(s string) string {
	s = strings.ReplaceAll(s, "_", " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

var usE164 = regexp.MustCompile(`^\+1(\d{3})(\d{3})(\d{4})$`)

// usPhone prints an E.164 US number as (660) 555-0100; anything else prints as stored.
func usPhone(e164 string) string {
	return usE164.ReplaceAllString(strings.TrimSpace(e164), "($1) $2-$3")
}

// mailingLines prints a contact's current mailing address: the primary current address, else
// one labeled mailing, else the first current one. Current means in effect on today, the
// firm-local date, the same rule clientEmails uses: started (EffectiveFrom) and not ended
// (EffectiveTo). A US address prints without its country.
func mailingLines(rows []domain.ContactAddress, today string) []string {
	var pick *domain.ContactAddress
	for i := range rows {
		r := &rows[i]
		if r.EffectiveTo != "" && r.EffectiveTo < today || r.EffectiveFrom != "" && r.EffectiveFrom > today ||
			strings.TrimSpace(r.Line1+r.City) == "" {
			continue
		}
		switch {
		case pick == nil, r.Primary && !pick.Primary,
			!pick.Primary && strings.EqualFold(r.Label, "mailing") && !strings.EqualFold(pick.Label, "mailing"):
			pick = r
		}
	}
	if pick == nil {
		return nil
	}
	cityLine := strings.TrimSpace(strings.Join(nonEmpty(pick.City, strings.TrimSpace(pick.Region+" "+pick.PostalCode)), ", "))
	country := strings.TrimSpace(pick.Country)
	switch strings.ToUpper(country) {
	case "", "US", "USA", "UNITED STATES", "UNITED STATES OF AMERICA":
		country = ""
	}
	return nonEmpty(strings.TrimSpace(pick.Line1), strings.TrimSpace(pick.Line2), cityLine, country)
}
