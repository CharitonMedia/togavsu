// Package madefirm is a made-up law firm, and its records as three different programs
// might export them. Tests move it in. Nothing in it is anyone's.
package madefirm

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"math/rand/v2"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/movein"
)

// Styles are the three: with plain headings and record numbers, with odd headings and
// names instead of numbers, and with no headings at all in files whose names say nothing.
var Styles = []string{"plain", "odd", "bare"}

// Today is the day the firm moves.
var Today = time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)

// Person is someone in the firm's old program.
type Person struct{ ID, First, Last, Email, Phone, Street, City, ZIP, Born string }

// Case is one of its cases.
type Case struct {
	ID, Number, Name, Client, Area, Status, Opened, Closed, Other, Lawyer string
	Person                                                                int
}

// Firm is everything the old program holds.
type Firm struct {
	People    []Person
	Companies [][]string // id, name, phone, email
	Cases     []Case
	Trust     map[int]int64 // by case
	Owed      map[int][3]int64
	Hours     []Time
}

// Time is one entry of work.
type Time struct {
	Case         int
	Hundredths   int64
	Rate, Amount int64
	Billed       bool
}

// Make makes the firm. It is the same one every time.
func Make() Firm {
	r := rand.New(rand.NewPCG(7, 7))
	firsts := strings.Fields("Alice Marcus Joan Peter Nora Walter Denise Owen Clara Victor Helen Raymond Tina Luis Priya Gordon Beverly Calvin Irene Douglas Maya Stuart Lorna Felix Gwen Harold Wanda Trevor Selma Ivan")
	lasts := strings.Fields("Mercer Ellery Abbott Farrow Whitlock Ostrander Pruitt Lindqvist Hadley Bexley Corwin Delacroix Fenwick Garrity Holloway Ingram Jessup Kittredge Langford Maddox Norwood Ogilvie Pemberton Quimby Ravenel Satterlee Thackeray Underhill Vandermeer Wexford")
	f := Firm{Trust: map[int]int64{}, Owed: map[int][3]int64{}}
	for i := range 40 {
		p := Person{ID: fmt.Sprint(5001 + i*3), First: firsts[i%len(firsts)], Last: lasts[(i*7+i/30)%len(lasts)]}
		p.Email = strings.ToLower(p.First+"."+p.Last) + "@example.test"
		p.Phone = fmt.Sprintf("(660) 555-%04d", 1000+i*37)
		p.Street = fmt.Sprintf("%d %s Street", 100+i*3, lasts[(i+4)%len(lasts)])
		p.City, p.ZIP = []string{"Kirksville", "Macon", "Edina"}[i%3], []string{"63501", "63552", "63537"}[i%3]
		p.Born = time.Date(1940+i, time.Month(1+i%12), 1+i%27, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
		f.People = append(f.People, p)
	}
	for i, n := range []string{"Ostrander Farms LLC", "Hadley Feed Company", "First Bank of Edina", "Bexley Holdings Inc"} {
		f.Companies = append(f.Companies, []string{fmt.Sprint(9001 + i), n, fmt.Sprintf("(660) 555-%04d", 9000+i), fmt.Sprintf("office%d@example.test", i)})
	}
	areas := []string{"Divorce", "Estate Planning", "Probate", "Criminal Defense", "Real Estate"}
	lawyers := []string{"Dana Whitfield", "Sam Lane"}
	for i := range 48 {
		who := i % 40
		opened := time.Date(2021+i%6, time.Month(1+i%12), 1+i%28, 0, 0, 0, 0, time.UTC)
		c := Case{ID: fmt.Sprint(70010 + i*11), Number: fmt.Sprintf("%d-%04d", opened.Year(), 100+i), Person: who, Area: areas[i%5], Opened: opened.Format("2006-01-02"), Lawyer: lawyers[i%2], Status: "Open"}
		p := f.People[who]
		c.Client = p.First + " " + p.Last
		c.Name = p.Last + " " + map[string]string{"Divorce": "divorce", "Estate Planning": "will and plan", "Probate": "probate", "Criminal Defense": "defense", "Real Estate": "closing"}[c.Area]
		if i%4 == 3 {
			c.Status, c.Closed = "Closed", opened.AddDate(0, 7, 3).Format("2006-01-02")
		}
		if i%3 == 0 {
			c.Other = []string{"Rhett Colburn", "Mavis Tully", "Quentin Ashby", "Blythe Sorrell"}[i/3%4]
		}
		f.Cases = append(f.Cases, c)
		if c.Status == "Open" && i%3 == 0 {
			f.Trust[i] = int64(50000 + r.IntN(900000))
		}
		if c.Status == "Open" && i%5 < 2 {
			total := int64(20000 + r.IntN(300000))
			paid := int64(r.IntN(int(total)))
			f.Owed[i] = [3]int64{total, paid, total - paid}
		}
	}
	for i := range 60 {
		c := i * 5 % 48
		if f.Cases[c].Status != "Open" {
			c = 0
		}
		h := int64(10 * (1 + r.IntN(30)))
		rate := []int64{20000, 25000, 9500}[i%3]
		f.Hours = append(f.Hours, Time{c, h, rate, h * rate / 100, i%4 == 0})
	}
	return f
}

func csvOf(rows [][]string) []byte {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	_ = w.WriteAll(rows)
	return b.Bytes()
}

func plain(c int64) string { return strings.NewReplacer("$", "", ",", "").Replace(movein.Dollars(c)) }

func reDate(s, layout string) string {
	if s == "" {
		return ""
	}
	t, _ := time.Parse("2006-01-02", s)
	return t.Format(layout)
}

// Export writes the firm in one of the styles: plain, odd or bare.
func (f Firm) Export(style string) map[string][]byte {
	out := map[string][]byte{}
	head := func(h ...string) [][]string {
		if style == "bare" {
			return nil
		}
		return [][]string{h}
	}
	lastFirst := func(p Person) string { return p.Last + ", " + p.First }
	var people, companies, cases, events, invoices, hours, trust, ledger [][]string
	switch style {
	case "plain":
		people = head("ID", "First Name", "Last Name", "Email", "Cell Phone", "Address", "City", "State", "Zip Code", "Birthday", "Referred By")
		companies = head("ID", "Company Name", "Phone", "Email")
		cases = head("Case ID", "Case Number", "Case Name", "Client ID", "Practice Area", "Case Status", "Open Date", "Close Date", "Opposing Party", "Lead Attorney")
		events = head("Event Title", "Start Date", "End Date", "Case Number", "Location")
		invoices = head("Invoice Number", "Case Number", "Invoice Date", "Due Date", "Total", "Amount Paid", "Balance Due", "Status")
		hours = head("Date", "User", "Case Number", "Duration", "Rate", "Amount", "Description", "Billed")
		trust = head("Client", "Case Number", "Trust Balance")
		ledger = head("Date", "Client", "Case Number", "Deposit", "Withdrawal", "Description")
	case "odd":
		people = head("Cntct", "E-mail addr", "Cell #", "Mail to", "Twn", "ST", "Post Cd", "Born")
		companies = head("Biz", "Tel.", "E-mail addr")
		cases = head("Ref", "Re:", "Party", "Kind", "Stage", "Began", "Ended", "Adv.", "Handling")
		events = head("What", "When", "Matter ref", "Where")
		invoices = head("Inv#", "Ref", "Billed on", "Gross", "Rcvd", "Open bal")
		hours = head("Worked", "Who", "Ref", "Hrs", "Per hr", "Ext", "Narr", "Inv#")
		trust = head("Name", "Held")
		ledger = nil
	}
	for _, p := range f.People {
		switch style {
		case "plain":
			people = append(people, []string{p.ID, p.First, p.Last, p.Email, p.Phone, p.Street, p.City, "MO", p.ZIP, reDate(p.Born, "01/02/2006"), "a neighbor"})
		case "odd":
			people = append(people, []string{lastFirst(p), p.Email, strings.NewReplacer("(", "", ") ", ".", "-", ".").Replace(p.Phone), p.Street, p.City, "MO", p.ZIP, reDate(p.Born, "Jan 2, 2006")})
		case "bare":
			people = append(people, []string{p.ID, p.First, p.Last, p.Email, p.Phone, p.Street, p.City, "MO", p.ZIP, p.Born})
		}
	}
	for _, c := range f.Companies {
		if style == "odd" {
			companies = append(companies, c[1:])
		} else {
			companies = append(companies, c)
		}
	}
	for i, c := range f.Cases {
		p := f.People[c.Person]
		switch style {
		case "plain":
			cases = append(cases, []string{c.ID, c.Number, c.Name, p.ID, c.Area, c.Status, reDate(c.Opened, "01/02/2006"), reDate(c.Closed, "01/02/2006"), c.Other, c.Lawyer})
		case "odd":
			cases = append(cases, []string{c.Number, c.Name, lastFirst(p), c.Area, map[string]string{"Open": "Active", "Closed": "Archived"}[c.Status], reDate(c.Opened, "Jan 2, 2006"), reDate(c.Closed, "Jan 2, 2006"), c.Other, c.Lawyer})
		case "bare":
			cases = append(cases, []string{c.ID, c.Number, c.Name, p.ID, c.Area, c.Status, c.Opened, c.Closed, c.Other})
		}
		if i%4 == 0 { // half of them past, half still to come
			at := Today.AddDate(0, 0, i*2-40).Add(time.Duration(9+i%6) * time.Hour)
			title := []string{"Hearing", "Deposition of a witness", "Client meeting"}[i/4%3]
			switch style {
			case "plain":
				events = append(events, []string{title, at.Format("01/02/2006 3:04 PM"), at.Add(time.Hour).Format("01/02/2006 3:04 PM"), c.Number, "Courthouse"})
			case "odd":
				events = append(events, []string{title, at.Format("Jan 2, 2006 3:04 PM"), c.Number, "Courthouse"})
			case "bare":
				events = append(events, []string{title, at.Format("2006-01-02 15:04"), at.Add(time.Hour).Format("2006-01-02 15:04"), c.Number, "Courthouse"})
			}
		}
		if v, ok := f.Owed[i]; ok {
			n := fmt.Sprint(20100 + i)
			switch style {
			case "plain":
				invoices = append(invoices, []string{n, c.Number, "11/02/2026", "12/02/2026", movein.Dollars(v[0]), movein.Dollars(v[1]), movein.Dollars(v[2]), "Sent"})
			case "odd":
				invoices = append(invoices, []string{n, c.Number, "Nov 2, 2026", plain(v[0]), plain(v[1]), plain(v[2])})
			case "bare":
				invoices = append(invoices, []string{n, c.Number, "2026-11-02", "2026-12-02", plain(v[0]), plain(v[1]), plain(v[2])})
			}
		}
		if v, ok := f.Trust[i]; ok {
			switch style {
			case "plain":
				trust = append(trust, []string{p.First + " " + p.Last, c.Number, movein.Dollars(v)})
				ledger = append(ledger, []string{"03/05/2026", p.First + " " + p.Last, c.Number, movein.Dollars(v + 12345), "", "Deposit from client"}, []string{"04/09/2026", p.First + " " + p.Last, c.Number, "", movein.Dollars(12345), "Filing fee"})
			case "odd":
				trust = append(trust, []string{lastFirst(p), plain(v)})
			case "bare":
				trust = append(trust, []string{p.First + " " + p.Last, plain(v)})
			}
		}
	}
	for i, h := range f.Hours {
		c := f.Cases[h.Case]
		d := Today.AddDate(0, 0, -i-3)
		hh := plain(h.Hundredths)
		text := []string{"Reviewed the file and drafted a letter", "Phone call with the client about next steps", "Prepared for the hearing"}[i%3]
		switch style {
		case "plain":
			hours = append(hours, []string{d.Format("01/02/2006"), c.Lawyer, c.Number, hh, movein.Dollars(h.Rate), movein.Dollars(h.Amount), text, map[bool]string{true: "Yes", false: "No"}[h.Billed]})
		case "odd":
			hours = append(hours, []string{d.Format("Jan 2, 2006"), c.Lawyer, c.Number, hh, plain(h.Rate), plain(h.Amount), text, map[bool]string{true: "20100", false: ""}[h.Billed]})
		case "bare":
			if !h.Billed {
				hours = append(hours, []string{d.Format("2006-01-02"), c.Number, hh, plain(h.Rate), plain(h.Amount), text})
			}
		}
	}
	var held int64
	for _, v := range f.Trust {
		held += v
	}
	names := map[string][]string{
		"plain": {"clients.csv", "companies.csv", "cases.csv", "events.csv", "invoices.csv", "time_entries.csv", "trust_account_summary.csv", "trust_activity.csv"},
		"odd":   {"People.csv", "Biz.csv", "Jobs.csv", "Diary.csv", "AR aging.csv", "WIP.csv", "Escrow.csv", ""},
		"bare":  {"export1.csv", "export2.csv", "export3.csv", "export4.csv", "export5.csv", "export6.csv", "export7.csv", ""},
	}[style]
	if style == "plain" { // a report with its title over it and its total under it
		trust = append([][]string{{"Trust Account Summary"}, {"As of January 4, 2027"}, {""}}, append(trust, []string{"Total", "", movein.Dollars(held)})...)
	}
	for i, rows := range [][][]string{people, companies, cases, events, invoices, hours, trust, ledger} {
		if names[i] != "" {
			out[names[i]] = csvOf(rows)
		}
	}
	for i, c := range f.Cases {
		folder := c.Number + " " + c.Name
		if style != "plain" {
			folder = c.Name + " (" + c.Number + ")"
		}
		for n := range 1 + i%3 {
			out[fmt.Sprintf("Documents/%s/Letter %d.txt", folder, n+1)] = []byte(fmt.Sprintf("Letter %d on a made-up case, %s.\n", n+1, c.Number))
		}
	}
	return out
}

func (f Firm) Want() movein.Totals {
	t := movein.Totals{People: len(f.People) + len(f.Companies), Cases: len(f.Cases), TrustClients: len(f.Trust), Invoices: len(f.Owed)}
	for i, c := range f.Cases {
		t.Docs += 1 + i%3
		if c.Status == "Open" {
			t.Open++
		}
		if i%4 == 0 && i*2-40 >= 0 {
			t.Events++
		}
	}
	for _, v := range f.Trust {
		t.Trust += v
	}
	for _, v := range f.Owed {
		t.Owed += v[2]
	}
	for _, h := range f.Hours {
		if !h.Billed {
			t.TimeEntries++
			t.Unbilled += h.Amount
		}
	}
	return t
}

// What a person at the made-up firm would say, by what the question is about.
// Answer is what someone at the firm would say to a question, "" when it is one they
// weren't ready for.
func (f Firm) Answer(style string, q movein.Question) string {
	if strings.HasPrefix(q.ID, "trust|") { // a client with two open cases
		for i := range f.Trust {
			if c := f.Cases[i]; strings.Contains(q.Text, c.Client) {
				return "case|" + c.Number + "|"
			}
		}
	}
	if strings.HasPrefix(q.ID, "head|") {
		return map[bool]string{true: "no", false: "yes"}[style == "bare"]
	}
	return personSays[style][q.ID]
}

var personSays = map[string]map[string]string{
	"plain": {},
	"odd": {"col|Biz.csv|0": "company", "col|People.csv|0": "name", "list|People.csv": "people", "list|Biz.csv": "companies", "list|Jobs.csv": "cases", "list|Diary.csv": "events", "list|AR aging.csv": "invoices", "list|WIP.csv": "time", "list|Escrow.csv": "trust",
		"col|Jobs.csv|2": "client", "col|Jobs.csv|3": "area", "col|Jobs.csv|4": "status", "col|Jobs.csv|5": "opened", "col|Jobs.csv|6": "closed", "col|Jobs.csv|7": "other", "col|Jobs.csv|8": "attorney",
		"col|People.csv|7": "birthday", "col|AR aging.csv|3": "total", "col|AR aging.csv|4": "paid", "col|AR aging.csv|5": "owed", "col|WIP.csv|4": "rate", "col|WIP.csv|5": "amount", "col|WIP.csv|7": "invoice", "col|Escrow.csv|1": "balance"},
	"bare": {"list|export1.csv": "people", "list|export2.csv": "companies", "list|export3.csv": "cases", "list|export4.csv": "events", "list|export5.csv": "invoices", "list|export6.csv": "time", "list|export7.csv": "trust",
		"col|export3.csv|8": "other", "col|export5.csv|4": "total", "col|export5.csv|5": "paid", "col|export5.csv|6": "owed", "col|export7.csv|1": "balance", "unbilled|export6.csv": "yes"},
}
