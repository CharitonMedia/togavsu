package movein

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// readInvoices takes the invoices with money still owed. Each comes in as one balance,
// so the paid and void ones stay behind as a spreadsheet on their case.
func (b *builder) readInvoices() {
	var main *Match
	var checks []*Match
	for _, m := range b.Matches {
		switch {
		case m.List != ListInvoices:
		case main == nil && m.col("number") != nil:
			main = m
		default:
			checks = append(checks, m)
		}
	}
	if main == nil {
		// A report by client alone says what is owed but not on which invoice.
		for i, m := range checks {
			if i == 0 {
				main = m
			}
		}
		if main == nil {
			return
		}
		checks = checks[1:]
	}
	var sum int64
	settled, numbers := 0, map[string]bool{}
	byNumber := map[string]int64{}
	for i, row := range main.Rows {
		owed, known, bad := owedOn(main, row)
		number := main.get(row, "number")
		where := "Invoice " + number
		if number == "" {
			number = "OLD-" + strconv.Itoa(i+1)
			where = main.Name() + ", row " + strconv.Itoa(i+1)
		}
		if bad {
			b.fault("badowed", "Amounts owed that can't be read as money", true, where)
			continue
		}
		if !known {
			continue
		}
		switch first, _, _ := strings.Cut(fold(main.get(row, "status")), " "); first {
		case "void", "voided", "draft", "cancelled", "canceled", "written", "writeoff", "uncollectible":
			if owed != 0 {
				b.fault("voidinvoices", "Invoices marked draft, void or written off don't come in as money owed", false, where+", "+Dollars(owed))
			}
			owed = 0
		}
		if owed == 0 {
			settled++
			if got := b.cases.find(main.get(row, "case")); len(got) == 1 {
				b.keep(main, got[0], "Old invoices", row)
			}
			continue
		}
		if owed < 0 {
			b.fault("credit", "Invoices paid past their total. Togavsu can't bring in a credit, so these need a decision from you", true, where+", "+Dollars(owed))
			continue
		}
		sum += owed
		b.Plan.Old.Owed += owed
		b.Plan.Old.Invoices++
		byNumber[fold(number)] += owed
		if numbers[number] {
			was := number
			for n := 2; numbers[number]; n++ {
				number = was + "-" + strconv.Itoa(n)
			}
			b.fault("sameinvoice", "Two open invoices had the same number, so the second got a number of its own", false, was+", now "+number)
		}
		numbers[number] = true
		key, ok := b.caseFor(main.get(row, "case"), main.get(row, "client"), where+" has "+Dollars(owed)+" owed on it.")
		if !ok {
			b.fault("invoicenocase", "Open invoices with no case to go on", true, where+", "+Dollars(owed))
			continue
		}
		b.Plan.Invoices = append(b.Plan.Invoices, &Invoice{Key: "invoice|" + number, Number: number, Case: key,
			Date: day(main.get(row, "date"), main.col("date")), Due: day(main.get(row, "due"), main.col("due")), Owed: owed})
	}
	if settled > 0 {
		b.fault("settled", "Invoices with nothing owed don't come in as invoices. They are kept as a spreadsheet on their case", false, plural(settled, "invoice", "invoices"))
	}
	b.checkTotals(main, "owed", sum)
	for _, m := range checks {
		var other int64
		for i, row := range m.Rows {
			owed, known, bad := owedOn(m, row)
			if bad {
				b.fault("badowed", "Amounts owed that can't be read as money", true, m.Name()+", row "+strconv.Itoa(i+1))
			} else if known {
				other += owed
				if n := fold(m.get(row, "number")); n != "" && byNumber[n] != owed {
					b.fault("owedapart", "What is owed differs between your lists", true, fmt.Sprintf("Invoice %s: %s in %s, %s in %s", m.get(row, "number"), Dollars(byNumber[n]), main.Name(), Dollars(owed), m.Name()))
				}
			}
		}
		if other != sum && b.problems["owedapart"] == nil {
			b.fault("owedapart", "What is owed differs between your lists", true, fmt.Sprintf("%s adds up to %s and %s to %s", main.Name(), Dollars(sum), m.Name(), Dollars(other)))
		}
		b.Plan.OwedChecked = true
	}
}

// owedOn is what one row says is still owed, from its balance or from its total and
// what was paid.
func owedOn(m *Match, row []string) (owed int64, known, bad bool) {
	read := func(id string) (int64, bool) {
		v := m.get(row, id)
		if v == "" {
			return 0, false
		}
		c, ok := Cents(v)
		bad = bad || !ok
		return c, ok
	}
	if v, ok := read("owed"); ok || bad {
		return v, true, bad
	}
	total, ok := read("total")
	if !ok || m.col("paid") == nil && m.col("owed") != nil {
		return 0, ok && !bad, bad
	}
	paid, _ := read("paid")
	return total - paid, true, bad
}

// checkTotals holds a list's own closing line against the rows above it.
func (b *builder) checkTotals(m *Match, id string, sum int64) {
	c := m.col(id)
	if c == nil || m.Totals == nil {
		return
	}
	want, ok := Cents(m.Totals[c.Index])
	if !ok {
		return
	}
	if want != sum {
		b.fault("total|"+m.ID, "The total at the bottom of a list isn't what its rows add up to", true, fmt.Sprintf("%s: %s at the bottom, %s in the rows", m.Name(), Dollars(want), Dollars(sum)))
	}
	if id == "balance" {
		b.Plan.TrustChecked = true
	} else if id == "owed" {
		b.Plan.OwedChecked = true
	}
}

func (b *builder) readTime(m *Match) {
	billedCol, invoiceCol := m.col("billed"), m.col("invoice")
	if billedCol == nil && invoiceCol == nil {
		id := "unbilled|" + m.ID
		switch b.said[id] {
		case "yes":
		case "no":
			if len(m.Rows) > 0 {
				b.fault("timeout", "Time you said was billed already was left out", false, m.Name()+", "+plural(len(m.Rows), "entry", "entries"))
			}
			return
		default:
			q := Question{ID: id, Text: "Is all the time in " + m.Name() + " still to be billed?", Why: "Nothing in the list says which entries are on an invoice already.", Options: []Option{{"yes", "Yes, none of it is billed"}, {"no", "No, leave the time out"}}, Likely: 2, Mark: -1}
			sample(&q, m.Table, -1)
			b.ask(q)
		}
	}
	old := 0
	for i, row := range m.Rows {
		where := m.Name() + ", row " + strconv.Itoa(i+1)
		billed := invoiceCol != nil && row[invoiceCol.Index] != "" && row[invoiceCol.Index] != "0"
		if billedCol != nil {
			if v := fold(row[billedCol.Index]); v != "" {
				billed = billed || truth(v) || (strings.HasPrefix(v, "billed") || strings.HasPrefix(v, "invoiced") || v == "paid")
			}
		}
		if billed {
			old++
			if got := b.cases.find(m.get(row, "case")); len(got) == 1 {
				b.keep(m, got[0], "Old billed time", row)
			}
			continue
		}
		w := &Work{Date: day(m.get(row, "date"), m.col("date")), Text: m.get(row, "text"), Who: m.get(row, "who"), Rate: -1, Amount: -1}
		if h, ok := hundredths(m.get(row, "hours")); ok {
			w.Hundredths = h
		} else {
			b.fault("badhours", "Time entries whose hours can't be read", true, where)
			continue
		}
		if w.Date == "" {
			b.fault("badtimedate", "Time entries whose date can't be read", true, where)
			continue
		}
		if v := m.get(row, "billable"); v != "" {
			if yesNo(v) || v == "0" || v == "1" {
				w.NoCharge = truth(v) == strings.HasPrefix(fold(m.col("billable").Head), "non")
			} else {
				w.NoCharge = strings.HasPrefix(fold(v), "no") // non-billable, no charge, not billed
			}
		}
		bad := false
		money := func(id string) int64 {
			v := m.get(row, id)
			if v == "" {
				return -1
			}
			c, ok := Cents(v)
			if !ok || c < 0 {
				bad = true
				return -1
			}
			return c
		}
		w.Rate, w.Amount = money("rate"), money("amount")
		if bad {
			b.fault("badrate", "Time entries whose rate or amount can't be read as money", true, where)
			continue
		}
		if w.Amount < 0 && w.Rate >= 0 {
			w.Amount = (w.Hundredths*w.Rate + 50) / 100
		}
		if w.Text == "" {
			w.Text = "Time from the old program"
		}
		if v := b.extra(m, row); v != "" {
			w.Text += " (" + strings.ReplaceAll(v, "\n", ", ") + ")"
		}
		b.Plan.Old.TimeEntries++
		if !w.NoCharge {
			b.Plan.Old.Unbilled += max(w.Amount, 0)
		}
		key, ok := b.caseFor(m.get(row, "case"), "", "Unbilled time names it.")
		if !ok {
			b.fault("timenocase", "Unbilled time with no case to go on", true, where+", "+Dollars(max(w.Amount, 0)))
			continue
		}
		w.Case = key
		w.Key = "time|" + m.ID + "|" + strconv.Itoa(i)
		b.Plan.Time = append(b.Plan.Time, w)
	}
	if old > 0 {
		b.fault("billedtime", "Time already on an invoice doesn't come in again. It is kept as a spreadsheet on its case", false, plural(old, "entry", "entries"))
	}
}

type holding struct{ client, casekey string }

// readTrust works out what each client has in trust. When the export has both a report
// of balances and the deposits and payments behind it, the two are held against each
// other, client by client, and any difference stops the money.
func (b *builder) readTrust() {
	type source struct {
		name   string
		by     map[holding]int64
		total  int64
		ledger bool
	}
	var all []source
	for _, want := range []List{ListTrust, ListLedger} {
		for _, m := range b.Matches {
			if m.List != want {
				continue
			}
			s := source{name: m.Name(), by: map[holding]int64{}, ledger: want == ListLedger}
			var sum int64
			for i, row := range m.Rows {
				where := m.Name() + ", row " + strconv.Itoa(i+1)
				cents, ok := b.trustAmount(m, row)
				if !ok {
					b.fault("badtrust", "Trust amounts that can't be read as money", true, where)
					continue
				}
				s.total += cents
				h, ok := b.holder(m.get(row, "client"), m.get(row, "case"))
				if !ok {
					if cents != 0 {
						b.fault("trustnoclient", "Trust money whose client isn't in your lists", true, where+", "+Dollars(cents))
					}
					continue
				}
				s.by[h] += cents
				sum += cents
				if s.ledger && h.casekey != "" {
					b.keep(m, h.casekey, "Old trust ledger", row)
				}
			}
			if !s.ledger {
				b.checkTotals(m, "balance", sum)
			}
			all = append(all, s)
		}
	}
	if len(all) == 0 {
		return
	}
	byClient := func(s source) map[string]int64 {
		out := map[string]int64{}
		for h, c := range s.by {
			out[h.client] += c
		}
		return out
	}
	// The source that names cases places the money. Without one, the first does.
	main := 0
	named := func(s source) int {
		n := 0
		for h, c := range s.by {
			if h.casekey != "" && c != 0 {
				n++
			}
		}
		return n
	}
	for i := range all {
		if named(all[i]) > named(all[main]) {
			main = i
		}
	}
	first := byClient(all[main])
	b.Plan.Old.Trust = all[main].total
	for _, c := range first {
		if c != 0 {
			b.Plan.Old.TrustClients++
		}
	}
	var second map[string]int64
	for i, s := range all {
		if i == main {
			continue
		}
		b.Plan.TrustChecked = true
		other := byClient(s)
		if second == nil {
			second = other
		}
		for _, c := range sortedKeys(first, other) {
			if first[c] != other[c] {
				b.fault("trustapart", "A client's trust money differs between your lists, so no money goes in", true,
					fmt.Sprintf("%s: %s in %s, %s in %s", b.person[c].Name(), Dollars(first[c]), all[main].name, Dollars(other[c]), s.name))
			}
		}
	}
	var held []holding
	for h, c := range all[main].by {
		if c != 0 {
			held = append(held, h)
		}
	}
	slices.SortFunc(held, func(a, c holding) int {
		if n := strings.Compare(b.person[a.client].Name(), b.person[c.client].Name()); n != 0 {
			return n
		}
		return strings.Compare(a.client+a.casekey, c.client+c.casekey)
	})
	for _, h := range held {
		cents := all[main].by[h]
		name := b.person[h.client].Name()
		if cents < 0 {
			b.fault("negative", "A client shows less than nothing in trust. That has to be put right in the old program first", true, name+", "+Dollars(cents))
			continue
		}
		t := &Trust{Key: "trust|" + h.client + "|" + h.casekey, Client: h.client, Case: h.casekey, Cents: cents}
		if second != nil {
			v := second[h.client]
			t.Second = &v
		}
		if t.Case == "" {
			key, ok := b.trustCase(h.client, cents)
			if !ok {
				b.fault("trustnocase", "Trust money that still needs a case to sit on", true, name+", "+Dollars(cents))
				continue
			}
			t.Case = key
		}
		if !slices.Contains(b.caseBy[t.Case].Clients, t.Client) {
			b.caseBy[t.Case].Clients = append(b.caseBy[t.Case].Clients, t.Client)
		}
		b.Plan.Trust = append(b.Plan.Trust, t)
	}
}

func sortedKeys(ms ...map[string]int64) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range ms {
		for k := range m {
			if !seen[k] {
				seen[k] = true
				out = append(out, k)
			}
		}
	}
	slices.Sort(out)
	return out
}

// trustAmount is what one row adds to a client's balance.
func (b *builder) trustAmount(m *Match, row []string) (int64, bool) {
	read := func(id string) (int64, bool) {
		v := m.get(row, id)
		if v == "" || v == "-" {
			return 0, true
		}
		return Cents(v)
	}
	if m.List == ListTrust {
		return read("balance")
	}
	if m.col("in") != nil || m.col("out") != nil {
		in, ok := read("in")
		out, ok2 := read("out")
		if out < 0 { // some programs already show payments with a minus
			out = -out
		}
		return in - out, ok && ok2
	}
	v, ok := read("amount")
	if !ok || v < 0 {
		return v, ok
	}
	for _, w := range strings.Fields(fold(m.get(row, "type"))) {
		switch w {
		case "withdrawal", "payment", "debit", "disbursement", "transfer", "refund", "out", "paid", "check", "fee", "withdraw":
			return -v, true
		}
	}
	return v, true
}

// holder finds whose money a trust row is, and on which case when the row says.
func (b *builder) holder(client, ref string) (holding, bool) {
	h := holding{}
	if got := b.cases.find(ref); len(got) == 1 {
		h.casekey = got[0]
	}
	if who := b.people.find(client); len(who) == 1 {
		h.client = who[0]
		return h, true
	}
	if client != "" {
		// Some reports put the case where the client would be.
		if got := b.cases.find(client); len(got) == 1 && h.casekey == "" {
			h.casekey = got[0]
		}
	}
	if h.casekey != "" {
		if cs := b.caseBy[h.casekey].Clients; len(cs) > 0 {
			h.client = cs[0]
			return h, true
		}
	}
	return h, false
}

func (b *builder) trustCase(client string, cents int64) (string, bool) {
	id := "trust|" + client
	if v, ok := b.said[id]; ok && b.caseBy[v] != nil {
		return v, true
	}
	cases := b.casesOf(client)
	if len(cases) == 1 {
		return cases[0], true
	}
	open := slices.DeleteFunc(slices.Clone(cases), func(k string) bool { return b.caseBy[k].Status == "closed" })
	if len(open) == 1 {
		return open[0], true
	}
	name := b.person[client].Name()
	q := Question{ID: id, Mark: -1, Text: "Which case is " + name + "'s " + Dollars(cents) + " in trust for?", Why: "The list gives the client but not the case."}
	if len(open) > 0 {
		cases = open
	}
	if len(cases) == 0 {
		for _, c := range b.Plan.Cases {
			cases = append(cases, c.Key)
		}
		q.Why = name + " isn't the client on any case in your lists."
	}
	for _, k := range cases {
		q.Options = append(q.Options, Option{k, b.caseBy[k].Number + " " + b.caseBy[k].Name})
	}
	q.Likely = min(len(q.Options), 4)
	if len(q.Options) > 0 {
		b.ask(q)
	}
	return "", false
}
