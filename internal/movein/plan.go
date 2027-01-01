package movein

import (
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Plan is every record that would go into Togavsu, with the keys that tie them together.
type Plan struct {
	People   []*Person
	Cases    []*Case
	Events   []*Event
	Notes    []*Note
	Docs     []*CaseDoc
	Kept     []*Kept
	Trust    []*Trust
	Invoices []*Invoice
	Time     []*Work
	Areas    []string
	// DocsListed is how many documents the old program says there are, 0 when it
	// doesn't say.
	DocsListed int
	// Checked names what each money total was held against besides its own list.
	TrustChecked, OwedChecked bool
	// Old is what the lists themselves add up to, counted apart from what is going in,
	// so a record that found no place shows as a difference.
	Old Totals
}

// Person is a person or a company.
type Person struct {
	Key                          string
	Org                          bool
	First, Middle, Last, Suffix  string
	Company                      string
	Emails, Phones               []string
	Street, Street2, City, State string
	ZIP                          string
	Birthday, TaxID, TaxKind     string
	Notes                        string
	ids                          []string
}

// Name is the person as shown in lists.
func (p *Person) Name() string {
	if p.Org {
		return p.Company
	}
	return strings.Join(strings.Fields(p.First+" "+p.Middle+" "+p.Last+" "+p.Suffix), " ")
}

// Case is one matter.
type Case struct {
	Key, Number, Name   string
	Clients             []string // people's keys, the first is the main client
	Other, Area, Status string
	Opened, Closed      string
	Limitations         string
	Attorney            string
	Court, CourtNumber  string
	Notes               string
	ids                 []string
}

// Event is a calendar date still to come.
type Event struct {
	Key, Case, Title, Place, Notes string
	Start, End                     time.Time // in the firm's own time, with no zone
	AllDay                         bool
}

// Note is one note on a case.
type Note struct{ Key, Case, Date, Subject, Text, Author string }

// CaseDoc is a document and the case it goes on.
type CaseDoc struct {
	Key, Case, Path, Name string
	Size                  int64
}

// Kept is old history Togavsu has no record for, saved as a spreadsheet on its case.
type Kept struct {
	Key, Case, Name string
	Head            []string
	Rows            [][]string
}

// Trust is what one client has in trust on one case.
type Trust struct {
	Key, Client, Case string
	Cents             int64
	// Second is the same client's total from another list, when there is one.
	Second *int64
}

// Invoice is an invoice with money still owed on it.
type Invoice struct {
	Key, Number, Case, Date, Due string
	Owed                         int64
}

// Work is time that hasn't been billed.
type Work struct {
	Key, Case, Date, Text, Who string
	Hundredths                 int64 // hours
	Rate, Amount               int64 // cents, -1 when the list doesn't say
	NoCharge                   bool
}

// Totals are the figures that are read back and compared.
type Totals struct {
	People, Cases, Open, Events, Notes, Docs int
	Trust, Owed, Unbilled                    int64
	TrustClients, Invoices, TimeEntries      int
}

// Totals adds up a plan.
func (p *Plan) Totals() Totals {
	t := Totals{People: len(p.People), Cases: len(p.Cases), Events: len(p.Events), Notes: len(p.Notes), Docs: len(p.Docs), Invoices: len(p.Invoices), TimeEntries: len(p.Time)}
	for _, c := range p.Cases {
		if c.Status != "closed" {
			t.Open++
		}
	}
	clients := map[string]bool{}
	for _, v := range p.Trust {
		t.Trust += v.Cents
		clients[v.Client] = true
	}
	t.TrustClients = len(clients)
	for _, v := range p.Invoices {
		t.Owed += v.Owed
	}
	for _, v := range p.Time {
		if !v.NoCharge && v.Amount > 0 {
			t.Unbilled += v.Amount
		}
	}
	return t
}

type index struct {
	byID, byName map[string][]string
}

func (x *index) add(m map[string][]string, k, key string) {
	if k != "" && !slices.Contains(m[k], key) {
		m[k] = append(m[k], key)
	}
}

func (x *index) find(v string) []string {
	if v == "" {
		return nil
	}
	if got := x.byID[v]; len(got) > 0 {
		return got
	}
	return x.byName[nameKey(v)]
}

type builder struct {
	*reader
	people, cases index
	person        map[string]*Person
	caseBy        map[string]*Case
	problems      map[string]*Problem
	order         []string
	kept          map[string]*Kept
	asked         map[string]bool
}

func (r *reader) plan() {
	b := &builder{reader: r, person: map[string]*Person{}, caseBy: map[string]*Case{}, problems: map[string]*Problem{}, kept: map[string]*Kept{}, asked: map[string]bool{},
		people: index{map[string][]string{}, map[string][]string{}}, cases: index{map[string][]string{}, map[string][]string{}}}
	each := func(fn func(m *Match), ls ...List) {
		for _, l := range ls {
			for _, m := range r.Matches {
				if m.List == l {
					fn(m)
				}
			}
		}
	}
	each(b.readPeople, ListPeople, ListCompanies)
	each(b.readCases, ListCases)
	each(b.readEvents, ListEvents)
	each(b.readNotes, ListNotes)
	b.readDocs()
	b.readInvoices()
	each(b.readTime, ListTime)
	b.readTrust()
	each(func(m *Match) {
		if len(m.Rows) > 0 {
			b.fault("other", "Lists that were left out", false, m.Name()+", "+plural(len(m.Rows), "row", "rows"))
		}
	}, ListOther)
	for _, k := range b.order {
		r.Problems = append(r.Problems, *b.problems[k])
	}
	for _, v := range b.kept {
		r.Plan.Kept = append(r.Plan.Kept, v)
	}
	slices.SortFunc(r.Plan.Kept, func(a, b *Kept) int { return strings.Compare(a.Key, b.Key) })
}

func (b *builder) fault(id, text string, money bool, item string) {
	p := b.problems[id]
	if p == nil {
		p = &Problem{ID: id, Text: text, Money: money}
		b.problems[id] = p
		b.order = append(b.order, id)
	}
	if item != "" {
		p.Items = append(p.Items, item)
	}
}

func rowKey(l, id, name string) string { return l + "|" + id + "|" + name }

// extra gathers the columns with no place of their own into a note, and keeps ID
// numbers out of it, since a note isn't sealed the way an ID field is.
func (b *builder) extra(m *Match, row []string) string {
	var out []string
	for _, c := range m.Columns {
		v := row[c.Index]
		if v == "" || c.Field != "" && c.Field != asNote {
			continue
		}
		if c.Kind == KindSSN || c.Kind == KindEIN || private(c.Head) {
			b.fault("private", "Columns that look like ID or account numbers had no safe place to go, so they were left out", false, "")
			if p := b.problems["private"]; !slices.Contains(p.Items, c.Label()+" in "+m.Name()) {
				p.Items = append(p.Items, c.Label()+" in "+m.Name())
			}
			continue
		}
		label := c.Head
		if label == "" {
			label = "Column " + strconv.Itoa(c.Index+1)
		}
		out = append(out, label+": "+v)
	}
	return strings.Join(out, "\n")
}

func private(head string) bool {
	w := " " + fold(head) + " "
	return slices.ContainsFunc([]string{" ssn ", " social ", " license ", " licence ", " passport ", " account number ", " routing ", " card ", " password ", " pin "}, func(s string) bool { return strings.Contains(w, s) })
}

func splitPerson(p *Person, name string) {
	suffixes := map[string]string{"jr": "Jr.", "sr": "Sr.", "ii": "II", "iii": "III", "iv": "IV"}
	take := func(words []string) []string {
		if n := len(words); n > 1 {
			if s, ok := suffixes[strings.ToLower(strings.Trim(words[n-1], ".,"))]; ok {
				p.Suffix = s
				return words[:n-1]
			}
		}
		return words
	}
	if last, rest, ok := strings.Cut(name, ","); ok {
		words := take(strings.Fields(strings.ReplaceAll(rest, ",", " ")))
		if len(words) == 0 { // "Alice Mercer, Jr."
			splitPerson(p, last+" "+strings.ReplaceAll(rest, ",", " "))
			return
		}
		p.Last = strings.Join(take(strings.Fields(last)), " ")
		p.First, p.Middle = words[0], strings.Join(words[1:], " ")
		return
	}
	words := take(strings.Fields(name))
	switch len(words) {
	case 0:
	case 1:
		p.Last = words[0]
	default:
		p.First, p.Last = words[0], words[len(words)-1]
		p.Middle = strings.Join(words[1:len(words)-1], " ")
	}
}

func (b *builder) readPeople(m *Match) {
	for i, row := range m.Rows {
		id := m.get(row, "id")
		p := &Person{}
		if v := m.get(row, "last"); v != "" || m.get(row, "first") != "" {
			p.First, p.Middle, p.Last = m.get(row, "first"), m.get(row, "middle"), v
			if p.Last == "" {
				p.First, p.Last = "", p.First
			}
		} else if v := m.get(row, "name"); v != "" && (m.List != ListCompanies || m.get(row, "company") == "") {
			if reOrg.MatchString(v) || m.List == ListCompanies {
				p.Org, p.Company = true, v
			} else {
				splitPerson(p, v)
			}
		}
		var notes []string
		company := m.get(row, "company")
		switch {
		case company == "":
		case m.List == ListCompanies || p.Last == "" && !p.Org:
			p.Org, p.Company = true, company
			if v := m.get(row, "name"); v != "" && v != company {
				notes = append(notes, "Main contact: "+v)
			}
		case company != p.Company:
			notes = append(notes, "Company: "+company)
		}
		b.Plan.Old.People++
		if p.Name() == "" {
			b.fault("noname", "Rows in the lists of people had no name, so they were left out", false, m.Name()+", row "+strconv.Itoa(i+1))
			continue
		}
		for _, c := range m.cols("email") {
			for _, v := range strings.FieldsFunc(row[c.Index], func(r rune) bool { return r == ';' || r == ',' || r == ' ' }) {
				if reEmail.MatchString(v) {
					p.Emails = addOnce(p.Emails, v)
				} else {
					notes = append(notes, "Email: "+v)
					b.fault("email", "Email addresses that aren't complete went into a note on the person", false, p.Name())
				}
			}
		}
		for _, c := range m.cols("phone") {
			if v := row[c.Index]; v != "" {
				if tel, ok := e164(v); ok {
					p.Phones = addOnce(p.Phones, tel)
					if _, ext, ok := strings.Cut(strings.ToLower(v), "x"); ok {
						notes = append(notes, "Extension"+strings.TrimLeft(ext, " t.")+" on "+v)
					}
				} else {
					notes = append(notes, "Phone: "+v)
					b.fault("phone", "Phone numbers that aren't complete went into a note on the person", false, p.Name()+", "+v)
				}
			}
		}
		p.Street, p.Street2, p.City, p.State, p.ZIP = m.get(row, "street"), m.get(row, "street2"), m.get(row, "city"), m.get(row, "state"), m.get(row, "zip")
		if v := m.get(row, "birthday"); v != "" {
			if d := day(v, m.col("birthday")); d != "" && !p.Org {
				p.Birthday = d
			} else {
				notes = append(notes, "Birthday: "+v)
			}
		}
		if v := m.get(row, "taxid"); v != "" {
			switch n := digits(v); {
			case strings.ContainsAny(v, "xX*") || n != 9:
				b.fault("taxid", "Social Security or tax numbers that aren't whole were left out", false, p.Name())
			default:
				p.TaxID = onlyDigits(v)
				p.TaxKind = map[bool]string{true: "ein", false: "ssn"}[p.Org || reEIN.MatchString(v)]
			}
		}
		for _, c := range m.cols("notes") {
			if v := row[c.Index]; v != "" {
				notes = append(notes, v)
			}
		}
		if v := b.extra(m, row); v != "" {
			notes = append(notes, v)
		}
		p.Notes = strings.Join(notes, "\n")
		if id != "" {
			p.ids = []string{id}
		}
		if old := b.same(p); old != nil {
			merge(old, p)
			b.Plan.Old.People-- // the same person on two lists
			b.people.add(b.people.byID, id, old.Key)
			continue
		}
		p.Key = rowKey("person", id, nameKey(p.Name()))
		for n := 2; b.person[p.Key] != nil; n++ {
			p.Key = rowKey("person", id, nameKey(p.Name())+" "+strconv.Itoa(n))
		}
		b.addPerson(p, id)
	}
}

func (b *builder) addPerson(p *Person, id string) {
	b.person[p.Key] = p
	b.Plan.People = append(b.Plan.People, p)
	b.people.add(b.people.byID, id, p.Key)
	b.people.add(b.people.byName, nameKey(p.Name()), p.Key)
	if !p.Org && p.First != "" {
		b.people.add(b.people.byName, nameKey(p.First+" "+p.Last), p.Key)
	}
}

// same finds the person already read from another list: the same name with the same
// number, email, phone or birthday.
func (b *builder) same(p *Person) *Person {
	for _, k := range b.people.byName[nameKey(p.Name())] {
		o := b.person[k]
		if o.Org != p.Org || fold(o.Name()) != fold(p.Name()) {
			continue
		}
		if overlap(o.ids, p.ids) || overlap(o.Emails, p.Emails) || overlap(o.Phones, p.Phones) || p.Birthday != "" && p.Birthday == o.Birthday ||
			len(p.Emails)+len(p.Phones)+len(p.ids) == 0 && p.Birthday == "" && p.Street == o.Street {
			return o
		}
	}
	return nil
}

func overlap(a, b []string) bool {
	return slices.ContainsFunc(a, func(s string) bool { return slices.Contains(b, s) })
}

func merge(o, p *Person) {
	for _, v := range p.Emails {
		o.Emails = addOnce(o.Emails, v)
	}
	for _, v := range p.Phones {
		o.Phones = addOnce(o.Phones, v)
	}
	if o.Street == "" {
		o.Street, o.Street2, o.City, o.State, o.ZIP = p.Street, p.Street2, p.City, p.State, p.ZIP
	}
	if o.Birthday == "" {
		o.Birthday = p.Birthday
	}
	if o.TaxID == "" {
		o.TaxID, o.TaxKind = p.TaxID, p.TaxKind
	}
	if p.Notes != "" && !strings.Contains(o.Notes, p.Notes) {
		o.Notes = strings.TrimSpace(o.Notes + "\n" + p.Notes)
	}
	o.ids = append(o.ids, p.ids...)
}

func addOnce(s []string, v string) []string {
	if slices.ContainsFunc(s, func(o string) bool { return strings.EqualFold(o, v) }) {
		return s
	}
	return append(s, v)
}

func onlyDigits(v string) string {
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, v)
}

func e164(v string) (string, bool) {
	main := strings.ToLower(v)
	if i := strings.Index(main, "x"); i > 0 {
		main = main[:i]
	}
	d := onlyDigits(main)
	switch {
	case strings.HasPrefix(strings.TrimSpace(v), "+") && len(d) >= 8 && len(d) <= 15 && d[0] != '0':
		return "+" + d, true
	case len(d) == 10 && d[0] >= '2':
		return "+1" + d, true
	case len(d) == 11 && d[0] == '1':
		return "+" + d, true
	}
	return "", false
}

func day(v string, c *Column) string {
	t, _, ok := parseDate(v, c != nil && c.days)
	if !ok {
		return ""
	}
	return t.Format(time.DateOnly)
}

// whoever finds the people a cell names, and adds the ones no list had.
func (b *builder) whoever(v, where string) []string {
	if v == "" {
		return nil
	}
	if got := b.people.find(v); len(got) == 1 {
		return got
	} else if len(got) > 1 {
		b.fault("twopeople", "More than one person goes by the same name, so nobody was linked", false, v+", on "+where)
		return nil
	}
	parts := splitNames(v)
	if len(parts) > 1 {
		var out []string
		for _, p := range parts {
			out = append(out, b.whoever(p, where)...)
		}
		return out
	}
	if digits(v) > 0 && !strings.Contains(v, " ") {
		b.fault("lostperson", "Cases point to a person who isn't in any list", false, where+", number "+v)
		return nil
	}
	p := &Person{}
	if reOrg.MatchString(v) {
		p.Org, p.Company = true, v
	} else {
		splitPerson(p, v)
	}
	p.Key = rowKey("person", "", nameKey(p.Name()))
	if p.Name() == "" || b.person[p.Key] != nil {
		return nil
	}
	b.addPerson(p, "")
	b.Plan.Old.People++
	b.fault("newperson", "People named on a case but missing from the lists of people were added by name", false, p.Name())
	return []string{p.Key}
}

func (b *builder) status(m *Match, row []string) string {
	closedOn := m.get(row, "closed") != ""
	c := m.col("status")
	if c == nil || row[c.Index] == "" {
		if closedOn {
			return "closed"
		}
		return "open"
	}
	v := row[c.Index]
	if yesNo(v) {
		h := fold(c.Head)
		if (strings.Contains(h, "closed") || strings.Contains(h, "archived") || strings.Contains(h, "inactive")) == truth(v) {
			return "closed"
		}
		return "open"
	}
	w := fold(v)
	if said, ok := b.said["status|"+w]; ok {
		return said
	}
	switch first := strings.Split(w, " ")[0]; first {
	case "open", "active", "pending", "current", "opened":
		return "open"
	case "closed", "inactive", "archived", "complete", "completed", "settled", "close":
		return "closed"
	case "hold", "on", "onhold", "suspended":
		return "on_hold"
	case "lead", "prospect", "prospective", "potential", "intake":
		return "prospect"
	}
	n := 0
	for _, x := range c.vals {
		if fold(x) == w {
			n++
		}
	}
	b.ask(Question{ID: "status|" + w, Text: fmt.Sprintf("Are cases marked %q open or closed?", v), Why: plural(n, "case is", "cases are") + " marked that way.", Mark: -1, Likely: 4, Pick: "open",
		About:   fmt.Sprintf("A case status label %q: open, on_hold, closed or prospect?", clip(v, 40)),
		Options: []Option{{"open", "Open"}, {"closed", "Closed"}, {"on_hold", "On hold"}, {"prospect", "Not a client yet"}}})
	if closedOn {
		return "closed"
	}
	return "open"
}

func (b *builder) ask(q Question) {
	if b.asked[q.ID] {
		return
	}
	b.asked[q.ID] = true
	if v := b.hints[q.ID]; v != "" && slices.ContainsFunc(q.Options, func(o Option) bool { return o.Value == v }) {
		q.Pick, q.By = v, "bot"
		pickFirst(q.Options, v)
	}
	b.later = append(b.later, q)
}

// area is the kind of case under the name the firm will use here.
func (b *builder) area(m *Match, v string) string {
	if v == "" {
		return ""
	}
	for _, a := range b.Areas {
		if fold(a) == fold(v) {
			return a
		}
	}
	if said, ok := b.said["area|"+v]; ok {
		if said == "keep" {
			return v
		}
		return said
	}
	// A code like "EP-VA" means nothing to someone new, so it is asked about once.
	if len(v) <= 6 && v == strings.ToUpper(v) {
		n := 0
		for _, x := range m.col("area").vals {
			if x == v {
				n++
			}
		}
		q := Question{ID: "area|" + v, Text: fmt.Sprintf("What kind of case is %q?", v), Why: plural(n, "case is", "cases are") + " marked that way.", Mark: -1,
			About: fmt.Sprintf("A law firm's label for a kind of case, %q. Which of its kinds of cases is it?", v)}
		for _, a := range b.Areas {
			q.Options = append(q.Options, Option{a, a})
		}
		q.Options = slices.Insert(q.Options, min(len(q.Options), 4), Option{"keep", "Keep " + strconv.Quote(v)})
		q.Likely = min(len(q.Options), 5)
		b.ask(q)
	}
	return v
}

func (b *builder) readCases(m *Match) {
	numbers := map[string]bool{}
	for _, c := range b.Plan.Cases {
		numbers[c.Number] = true
	}
	for i, row := range m.Rows {
		c := &Case{Number: m.get(row, "number"), Name: m.get(row, "name"), Other: m.get(row, "other"), Court: m.get(row, "court"), CourtNumber: m.get(row, "courtnumber"), Attorney: m.get(row, "attorney")}
		id := m.get(row, "id")
		if c.Number == "" {
			c.Number = id
		}
		if c.Number == "" {
			c.Number = "OLD-" + fmt.Sprintf("%04d", i+1)
		}
		if c.Name == "" {
			c.Name = m.get(row, "client")
		}
		if c.Name == "" {
			c.Name = c.Number
		}
		if numbers[c.Number] {
			was := c.Number
			for n := 2; numbers[c.Number]; n++ {
				c.Number = was + "-" + strconv.Itoa(n)
			}
			b.fault("samenumber", "Two cases had the same number, so the second got a number of its own", false, c.Name+", now "+c.Number)
		}
		numbers[c.Number] = true
		c.Key = rowKey("case", c.Number, "")
		c.Status = b.status(m, row)
		b.Plan.Old.Cases++
		if c.Status != "closed" {
			b.Plan.Old.Open++
		}
		if v := m.get(row, "area"); v != "" {
			c.Area = b.area(m, v)
			if c.Area != "" && !slices.Contains(b.Plan.Areas, c.Area) {
				b.Plan.Areas = append(b.Plan.Areas, c.Area)
			}
		}
		c.Opened, c.Closed, c.Limitations = day(m.get(row, "opened"), m.col("opened")), day(m.get(row, "closed"), m.col("closed")), day(m.get(row, "limitations"), m.col("limitations"))
		if c.Status != "closed" && c.Closed != "" {
			b.fault("closedopen", "Cases marked open have a closing date. They came in as open, with that date in a note", false, c.Name)
			c.Notes, c.Closed = "Closed in the old program on "+c.Closed, ""
		}
		where := c.Number + " " + c.Name
		now := b.Today.Format(time.DateOnly)
		if c.Opened == "" || c.Status == "closed" && c.Closed == "" {
			b.fault("nodate", "Togavsu needs the day a case was opened, and closed. These cases didn't say, so they get the day you bring them in", false, where)
			if c.Opened == "" {
				if c.Opened = now; c.Closed != "" {
					c.Opened = c.Closed
				}
			}
			if c.Status == "closed" && c.Closed == "" {
				c.Closed = now
			}
		}
		if c.Closed != "" && c.Closed < c.Opened {
			b.fault("backwards", "Cases were closed before they were opened. Both dates are in a note, and the closing date is used", false, where)
			c.Notes, c.Opened = strings.TrimSpace(c.Notes+"\nOpened in the old program on "+c.Opened+", closed on "+c.Closed), c.Closed
		}
		c.Clients = b.whoever(m.get(row, "client"), where)
		if len(c.Clients) == 0 && m.col("client") != nil {
			b.fault("noclient", "Cases name no client. They come in without one, and you can add the client on the case", false, where)
		}
		for _, col := range m.cols("notes") {
			if v := row[col.Index]; v != "" {
				c.Notes = strings.TrimSpace(c.Notes + "\n" + v)
			}
		}
		if v := b.extra(m, row); v != "" {
			c.Notes = strings.TrimSpace(c.Notes + "\n" + v)
		}
		b.caseBy[c.Key] = c
		b.Plan.Cases = append(b.Plan.Cases, c)
		b.cases.add(b.cases.byID, id, c.Key)
		b.cases.add(b.cases.byID, m.get(row, "number"), c.Key)
		b.cases.add(b.cases.byName, nameKey(c.Name), c.Key)
		b.cases.add(b.cases.byName, nameKey(c.Number+" "+c.Name), c.Key)
	}
}

// caseFor finds the case a row is about, from what it says of the case and the client.
// The person is asked about what can't be told, once for each name.
func (b *builder) caseFor(v, client, what string) (string, bool) {
	got := b.cases.find(v)
	if len(got) == 1 {
		return got[0], true
	}
	if v == "" && client == "" {
		return "", false
	}
	id := "case|" + v + "|" + client
	if said, ok := b.said[id]; ok {
		return said, said != "" && said != leaveOut && b.caseBy[said] != nil
	}
	who := b.people.find(client)
	if len(who) != 1 && v != "" {
		who = b.people.find(v)
	}
	options := got
	if len(options) == 0 && len(who) == 1 {
		options = b.casesOf(who[0])
		if len(options) == 1 {
			return options[0], true
		}
		if open := slices.DeleteFunc(slices.Clone(options), func(k string) bool { return b.caseBy[k].Status == "closed" }); len(open) == 1 {
			return open[0], true
		}
	}
	name := v
	if name == "" {
		name = client
	}
	q := Question{ID: id, Text: "Which case is " + strconv.Quote(clip(name, 80)) + "?", Why: what, Mark: -1, Likely: min(len(options), 4)}
	add := func(k string) {
		c := b.caseBy[k]
		q.Options = append(q.Options, Option{k, c.Number + " " + c.Name})
	}
	for _, k := range options {
		add(k)
	}
	for _, c := range b.Plan.Cases {
		if !slices.Contains(options, c.Key) {
			add(c.Key)
		}
	}
	q.Options = slices.Insert(q.Options, q.Likely, Option{leaveOut, "Leave it out"})
	q.Likely++
	if len(b.Plan.Cases) > 0 {
		b.ask(q)
	}
	return "", false
}

func (b *builder) casesOf(person string) []string {
	var out []string
	for _, c := range b.Plan.Cases {
		if slices.Contains(c.Clients, person) {
			out = append(out, c.Key)
		}
	}
	return out
}

// keep puts a row of old history on its case as part of a spreadsheet.
func (b *builder) keep(m *Match, caseKey, name string, row []string) {
	k := "kept|" + caseKey + "|" + name
	v := b.kept[k]
	if v == nil {
		v = &Kept{Key: k, Case: caseKey, Name: name}
		for _, c := range m.Columns {
			h := c.Head
			if h == "" {
				if f := fieldOf(m.List, c.Field); f != nil {
					h = f.name
				} else {
					h = "Column " + strconv.Itoa(c.Index+1)
				}
			}
			v.Head = append(v.Head, h)
		}
		b.kept[k] = v
	}
	v.Rows = append(v.Rows, row)
}

func (b *builder) readEvents(m *Match) {
	old := 0
	for i, row := range m.Rows {
		c := m.col("start")
		if c == nil {
			return
		}
		at, clock, ok := parseDate(row[c.Index], c.days)
		if !ok {
			if row[c.Index] != "" {
				b.Plan.Old.Events++
				b.fault("baddate", "Calendar rows whose date can't be read were left out", false, m.Name()+", row "+strconv.Itoa(i+1))
			}
			continue
		}
		withClock := func(day time.Time, v string) (time.Time, bool) {
			for _, l := range []string{"3:04 PM", "3:04PM", "15:04", "15:04:05", "3:04:05 PM"} {
				if t, err := time.Parse(l, strings.ToUpper(strings.ReplaceAll(v, ".", ""))); err == nil {
					return day.Truncate(24 * time.Hour).Add(time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute), true
				}
			}
			return day, false
		}
		if v := m.get(row, "startclock"); v != "" {
			if t, ok := withClock(at, v); ok {
				at, clock = t, true
			}
		}
		e := &Event{Start: at, Title: m.get(row, "title"), Place: m.get(row, "place"), AllDay: !clock || truth(m.get(row, "allday"))}
		if c := m.col("end"); c != nil {
			if t, _, ok := parseDate(row[c.Index], c.days); ok {
				e.End = t
			}
		}
		if v := m.get(row, "endclock"); v != "" {
			day := e.End
			if day.IsZero() {
				day = at
			}
			if t, ok := withClock(day, v); ok {
				e.End = t
			}
		}
		if e.End.Before(e.Start) {
			e.End = time.Time{}
		}
		ref := m.get(row, "case")
		if at.Before(b.Today.Truncate(24 * time.Hour)) {
			old++
			if got := b.cases.find(ref); len(got) == 1 {
				b.keep(m, got[0], "Old calendar dates", row)
			}
			continue
		}
		b.Plan.Old.Events++
		e.Case, _ = b.caseFor(ref, "", "A calendar date names it.")
		if e.Case == leaveOut {
			continue
		}
		if e.Title == "" {
			e.Title = "From the old calendar"
		}
		var notes []string
		for _, c := range m.cols("notes") {
			if v := row[c.Index]; v != "" {
				notes = append(notes, v)
			}
		}
		if v := b.extra(m, row); v != "" {
			notes = append(notes, v)
		}
		e.Notes = strings.Join(notes, "\n")
		e.Key = "event|" + e.Start.Format(time.RFC3339) + "|" + e.Case + "|" + fold(e.Title)
		if !slices.ContainsFunc(b.Plan.Events, func(o *Event) bool { return o.Key == e.Key }) {
			b.Plan.Events = append(b.Plan.Events, e)
		} else {
			b.Plan.Old.Events-- // the same date twice
		}
	}
	if old > 0 {
		b.fault("olddates", "Calendar dates already past don't go on the calendar. They are kept as a spreadsheet on their case", false, plural(old, "date", "dates"))
	}
}

func (b *builder) readNotes(m *Match) {
	for i, row := range m.Rows {
		n := &Note{Subject: m.get(row, "subject"), Text: m.get(row, "text"), Author: m.get(row, "author"), Date: day(m.get(row, "date"), m.col("date"))}
		if n.Text == "" {
			n.Text = n.Subject
		}
		if n.Text == "" {
			continue
		}
		b.Plan.Old.Notes++
		if v := b.extra(m, row); v != "" {
			n.Text += "\n" + v
		}
		ok := false
		if n.Case, ok = b.caseFor(m.get(row, "case"), "", "Notes name it."); !ok {
			b.fault("notenocase", "Notes with no case to go on were left out", false, m.Name()+", row "+strconv.Itoa(i+1))
			continue
		}
		n.Key = "note|" + m.ID + "|" + strconv.Itoa(i)
		b.Plan.Notes = append(b.Plan.Notes, n)
	}
}

func (b *builder) readDocs() {
	listed := map[string][]listedDoc{} // by file name, as the old program's list has them
	count := map[string]int{}
	for _, m := range b.Matches {
		if m.List != ListDocs {
			continue
		}
		for _, row := range m.Rows {
			at := docPath(m, row)
			name := fold(path.Base(at))
			if name == "" {
				continue
			}
			b.Plan.DocsListed++
			count[name]++
			l := listedDoc{path: at}
			if got := b.cases.find(m.get(row, "case")); len(got) == 1 {
				l.key = got[0]
			}
			listed[name] = append(listed[name], l)
		}
	}
	b.Plan.Old.Docs = max(b.Plan.DocsListed, len(b.Docs))
	folders := map[string]string{}
	for _, d := range b.Docs {
		name := fold(path.Base(d.Path))
		key, folder := b.folderCase(d.Path, folders)
		count[name]--
		if key == "" {
			could := closest(listed[name], d.Path)
			if len(could) == 1 {
				key = could[0]
			} else if len(could) > 1 {
				if key = b.askDoc(d, could); key == "" {
					continue
				}
			}
		}
		if key == "" {
			if folder == "" {
				b.fault("loosedocs", "Documents that aren't in a folder for a case were left out", false, d.Path)
			} else if b.said["folder|"+folder] == leaveOut {
				b.fault("leftdocs", "Documents you left out", false, d.Path)
			} else {
				b.fault("lostdocs", "Documents in folders that match no case wait for your answer", false, d.Path)
				b.askFolder(folder)
			}
			continue
		}
		b.Plan.Docs = append(b.Plan.Docs, &CaseDoc{Key: "doc|" + d.Path, Case: key, Path: d.Path, Name: path.Base(d.Path), Size: d.Size})
	}
	if b.Plan.DocsListed > 0 {
		for _, m := range b.Matches {
			if m.List != ListDocs {
				continue
			}
			for _, row := range m.Rows {
				if name := fold(path.Base(docPath(m, row))); count[name] > 0 {
					count[name]--
					b.fault("missingdocs", "Documents are on the old program's list but weren't in what you handed over", false, m.get(row, "file"))
				}
			}
		}
	}
}

// listedDoc is one line of the old program's list of documents. Its key is empty when the
// line names no one case.
type listedDoc struct{ path, key string }

// docPath is where the list says a document is, with its folder when that has a column.
func docPath(m *Match, row []string) string {
	p := strings.ReplaceAll(m.get(row, "file"), `\`, "/")
	if f := m.get(row, "folder"); f != "" && !strings.Contains(p, "/") && p != "" {
		p = strings.ReplaceAll(f, `\`, "/") + "/" + p
	}
	return p
}

// closest is the cases on the lines whose folders agree best with where a document is,
// reading back from its name. Two cases can each have a scan.pdf.
func closest(lines []listedDoc, at string) []string {
	ends := func(a, b []string) int {
		n := 0
		for n < len(a) && n < len(b) && fold(a[len(a)-1-n]) == fold(b[len(b)-1-n]) {
			n++
		}
		return n
	}
	best, keys := 0, []string(nil)
	for _, l := range lines {
		n := ends(strings.Split(l.path, "/"), strings.Split(at, "/"))
		if n > best {
			best, keys = n, nil
		}
		if n == best && !slices.Contains(keys, l.key) {
			keys = append(keys, l.key)
		}
	}
	if len(keys) == 1 && keys[0] == "" {
		return nil
	}
	return keys
}

// askDoc asks which of several cases a document is on, and gives the case once answered.
func (b *builder) askDoc(d Doc, could []string) string {
	id := "doc|" + d.Path
	said := b.said[id]
	if b.caseBy[said] != nil {
		return said
	}
	if said == leaveOut {
		b.fault("leftdocs", "Documents you left out", false, d.Path)
		return ""
	}
	b.fault("samedocs", "Documents whose name is on the old program's list for more than one case wait for your answer", false, d.Path)
	n := 0
	for k := range b.asked {
		if strings.HasPrefix(k, "doc|") {
			n++
		}
	}
	if n >= maxFolders {
		return ""
	}
	q := Question{ID: id, Text: "Which case does the document " + strconv.Quote(d.Path) + " belong to?", Why: "The old program's list has a document with that name on more than one case.", Mark: -1, Likely: 1,
		Options: []Option{{leaveOut, "Leave it out"}}}
	for _, k := range could {
		if c := b.caseBy[k]; c != nil {
			q.Options = append(q.Options, Option{c.Key, c.Number + " " + c.Name})
		}
	}
	b.ask(q)
	return ""
}

// folderCase reads a document's folders, the closest one first, for the case they name.
func (b *builder) folderCase(p string, seen map[string]string) (key, folder string) {
	dirs := strings.Split(path.Dir(p), "/")
	for i := len(dirs) - 1; i >= 0; i-- {
		d := strings.Join(dirs[:i+1], "/")
		if d == "." {
			break
		}
		got, ok := seen[d]
		if !ok {
			got = b.caseNamed(dirs[i])
			if v, said := b.said["folder|"+d]; said && b.caseBy[v] != nil {
				got = v
			}
			seen[d] = got
		}
		if got != "" {
			return got, d
		}
	}
	if d := path.Dir(p); d != "." {
		// The folder asked about is the one under any single folder the export is in.
		if len(dirs) > 1 && b.oneRoot() {
			return "", strings.Join(dirs[:2], "/")
		}
		return "", dirs[0]
	}
	return "", ""
}

func (b *builder) oneRoot() bool {
	root := ""
	for _, d := range b.Docs {
		r, _, ok := strings.Cut(d.Path, "/")
		if !ok || root != "" && r != root {
			return false
		}
		root = r
	}
	return true
}

func (b *builder) caseNamed(folder string) string {
	if got := b.cases.find(folder); len(got) == 1 {
		return got[0]
	}
	f := " " + fold(folder) + " "
	hit := ""
	for _, c := range b.Plan.Cases {
		n := fold(c.Number)
		if len(n) >= 3 && strings.Contains(f, " "+n+" ") {
			if hit != "" {
				return ""
			}
			hit = c.Key
		}
	}
	if hit != "" {
		return hit
	}
	if who := b.people.find(folder); len(who) == 1 {
		if cs := b.casesOf(who[0]); len(cs) == 1 {
			return cs[0]
		}
	}
	return ""
}

const maxFolders = 12 // folders asked about one by one; past this a list says what to rename

func (b *builder) askFolder(folder string) {
	id := "folder|" + folder
	if b.asked[id] {
		return
	}
	n := 0
	for k := range b.asked {
		if strings.HasPrefix(k, "folder|") {
			n++
		}
	}
	if n >= maxFolders || len(b.Plan.Cases) == 0 {
		return
	}
	files := 0
	for _, d := range b.Docs {
		if strings.HasPrefix(d.Path, folder+"/") {
			files++
		}
	}
	q := Question{ID: id, Text: "Which case does the folder " + strconv.Quote(path.Base(folder)) + " belong to?", Why: "It holds " + plural(files, "document", "documents") + ".", Mark: -1, Likely: 1,
		Options: []Option{{leaveOut, "Leave it out"}}}
	for _, c := range b.Plan.Cases {
		q.Options = append(q.Options, Option{c.Key, c.Number + " " + c.Name})
	}
	b.ask(q)
}
