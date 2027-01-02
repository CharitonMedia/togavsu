package movein

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// List is what one table is a list of.
type List string

const (
	ListPeople    List = "people"
	ListCompanies List = "companies"
	ListCases     List = "cases"
	ListEvents    List = "events"
	ListNotes     List = "notes"
	ListInvoices  List = "invoices"
	ListTime      List = "time"
	ListTrust     List = "trust"
	ListLedger    List = "ledger"
	ListDocs      List = "documents"
	ListOther     List = "other"
)

// ListNames is every kind of list, in the order a person is offered them.
var ListNames = []struct {
	List List
	Name string
}{
	{ListPeople, "People"}, {ListCompanies, "Companies"}, {ListCases, "Cases"}, {ListEvents, "Calendar dates"}, {ListNotes, "Notes"},
	{ListInvoices, "Invoices and what is owed"}, {ListTime, "Time entries"}, {ListTrust, "Trust balances"}, {ListLedger, "Trust deposits and payments"},
	{ListDocs, "A list of documents"}, {ListOther, "Something else. Leave it out"},
}

func listName(l List) string {
	for _, v := range ListNames {
		if v.List == l {
			return v.Name
		}
	}
	return string(l)
}

// field is one thing a list can hold.
type field struct {
	id    string
	name  string  // what a person calls it
	words string  // headings that mean it, separated by |
	kinds []Kind  // what its values look like; a column of another kind is never it
	bare  float64 // how well the kind alone says it, with no heading
	many  bool    // more than one column may hold it
	need  bool    // the list is no use without it
	ask   bool    // a guess at it is always put to a person
}

var (
	nameKinds = []Kind{KindPerson, KindOrg, KindShort, KindWord, KindLong}
	refKinds  = []Kind{KindPerson, KindOrg, KindShort, KindWord, KindID, KindNumber, KindCase, KindLong}
	textKinds = []Kind{KindShort, KindLong, KindWord, KindPerson, KindOrg, KindCase, KindStreet, KindID, KindNumber, KindFile}
	dateKinds = []Kind{KindDate, KindStamp}
	cashKinds = []Kind{KindMoney, KindNumber, KindID}
	idKinds   = []Kind{KindID, KindNumber, KindCase, KindWord}
	wordKinds = []Kind{KindWord, KindShort, KindPerson, KindOrg, KindYesNo, KindCase}
)

var lists = map[List][]field{
	ListPeople: {
		{id: "id", name: "Their number in the old program", words: "id|contact id|client id|person id|unique id|record id|contact number|client number", kinds: idKinds, bare: .8},
		{id: "first", name: "First name", words: "first name|first|given name|forename|fname|firstname", kinds: []Kind{KindWord, KindShort, KindPerson}},
		{id: "middle", name: "Middle name", words: "middle name|middle|middle initial|mi", kinds: []Kind{KindWord, KindShort}},
		{id: "last", name: "Last name", words: "last name|last|surname|family name|lname|lastname", kinds: []Kind{KindWord, KindShort, KindPerson}},
		{id: "name", name: "Full name", words: "name|full name|contact name|client name|display name|contact|client|person|party", kinds: nameKinds, bare: .85, need: true},
		{id: "company", name: "Company", words: "company|company name|organization|organisation|employer|business|business name|firm", kinds: nameKinds, bare: .7},
		{id: "email", name: "Email", words: "email|email address|e mail|primary email|work email|home email|secondary email", kinds: []Kind{KindEmail}, bare: .95, many: true},
		{id: "phone", name: "Phone", words: "phone|phone number|cell|cell phone|mobile|mobile phone|home phone|work phone|primary phone|telephone|tel|other phone", kinds: []Kind{KindPhone}, bare: .95, many: true},
		{id: "street", name: "Street", words: "street|address|address 1|address line 1|street address|mailing address|home address|address1|home street", kinds: []Kind{KindStreet, KindShort, KindLong}, bare: .9},
		{id: "street2", name: "Address, second line", words: "address 2|address line 2|address2|street 2|suite|unit|apt", kinds: textKinds},
		{id: "city", name: "City", words: "city|town|home city", kinds: []Kind{KindWord, KindShort, KindPerson}},
		{id: "state", name: "State", words: "state|province|state province|home state", kinds: []Kind{KindState}, bare: .95},
		{id: "zip", name: "ZIP code", words: "zip|zip code|postal code|zipcode|postcode|zip postal code", kinds: []Kind{KindZIP, KindID, KindNumber, KindCase}, bare: .9},
		{id: "birthday", name: "Birthday", words: "birthday|birth date|date of birth|dob|birthdate", kinds: dateKinds, ask: true},
		{id: "taxid", name: "Social Security or tax number", words: "ssn|social security number|social security|ein|tax id|taxpayer id|tax number", kinds: []Kind{KindSSN, KindEIN, KindID}, bare: .95},
		{id: "notes", name: "Notes", words: "notes|note|comments|comment|private notes|description", kinds: textKinds, many: true},
	},
	ListCases: {
		{id: "id", name: "Its number in the old program", words: "id|case id|matter id|unique id|record id", kinds: idKinds, bare: .8},
		{id: "number", name: "Case number in the office", words: "number|case number|matter number|file number|file no|case no|matter no|display number|case|matter", kinds: []Kind{KindCase, KindID, KindNumber, KindWord}, bare: .8},
		{id: "name", name: "Case name", words: "name|case name|matter name|matter|case|case matter name|title|description|matter description|case title|re|in re|regarding|caption|style", kinds: textKinds, bare: .6, need: true},
		{id: "client", name: "The client", words: "client|clients|client name|client id|contact|contacts|contact name|billing contact|primary client|customer|contact id|billing client", kinds: refKinds, ask: true, need: true},
		{id: "other", name: "The other side", words: "opposing party|other side|adverse party|opponent|defendant|respondent|opposing parties|adverse", kinds: nameKinds, ask: true},
		{id: "area", name: "Kind of case", words: "practice area|area|type|case type|matter type|area of law|category|kind", kinds: append([]Kind{KindWord}, textKinds...), ask: true},
		{id: "status", name: "Open or closed", words: "status|case status|matter status|state|open closed|active|closed|archived", kinds: wordKinds, ask: true},
		{id: "opened", name: "Date opened", words: "open date|opened|date opened|opened on|opened date|start date|created|created at|date created|created date|creation date", kinds: dateKinds},
		{id: "closed", name: "Date closed", words: "close date|closed|date closed|closed on|closed date|end date|archived on", kinds: dateKinds},
		{id: "limitations", name: "Statute of limitations", words: "statute of limitations|sol|sol date|statute of limitations date|limitations date|limitation date", kinds: dateKinds, ask: true},
		{id: "attorney", name: "Attorney", words: "attorney|lead attorney|responsible attorney|lawyer|assigned to|originating attorney|attorney name|case manager", kinds: []Kind{KindPerson, KindWord, KindShort}, ask: true},
		{id: "court", name: "Court", words: "court|venue|jurisdiction|county|court name", kinds: textKinds},
		{id: "courtnumber", name: "The court's case number", words: "court case number|docket number|docket|cause number|court number|docket no|court case no|cause no", kinds: []Kind{KindCase, KindID, KindShort}},
		{id: "notes", name: "Notes", words: "notes|note|comments|case description|details|summary", kinds: textKinds, many: true},
	},
	ListEvents: {
		{id: "title", name: "What it is", words: "title|event|event name|name|subject|summary|event title|what|description", kinds: textKinds, need: true, bare: .7},
		{id: "start", name: "Date, or when it starts", words: "start|date|start date|start time|begins|when|starts|start date time|event date|starts at|due date|due", kinds: dateKinds, need: true, bare: .7},
		{id: "startclock", name: "Time it starts", words: "start time|time|from|begin time", kinds: []Kind{KindClock}, bare: .7},
		{id: "end", name: "When it ends", words: "end|end date|ends|end time|end date time|ends at", kinds: dateKinds, bare: .5},
		{id: "endclock", name: "Time it ends", words: "end time|to|finish time|until", kinds: []Kind{KindClock}, bare: .5},
		{id: "allday", name: "All day", words: "all day|all day event|is all day", kinds: []Kind{KindYesNo}, bare: .6},
		{id: "case", name: "The case", words: "case|matter|case name|matter name|matter number|case number|matter id|case id|file number", kinds: refKinds},
		{id: "place", name: "Place", words: "location|place|where|address", kinds: textKinds},
		{id: "notes", name: "Notes", words: "notes|description|details|comments", kinds: textKinds, many: true},
	},
	ListNotes: {
		{id: "case", name: "The case", words: "case|matter|case name|matter name|matter number|case number|matter id|case id|regarding|file number", kinds: refKinds, need: true},
		{id: "date", name: "Date", words: "date|note date|created|created at|date created|entered", kinds: dateKinds, bare: .9},
		{id: "subject", name: "Subject", words: "subject|title|note subject|topic|name", kinds: textKinds},
		{id: "text", name: "The note", words: "note|text|body|notes|detail|details|content|description|message|note body", kinds: textKinds, need: true},
		{id: "author", name: "Who wrote it", words: "author|user|created by|by|written by|staff|entered by", kinds: []Kind{KindPerson, KindWord, KindShort}},
	},
	ListInvoices: {
		{id: "number", name: "Invoice number", words: "number|invoice|invoice number|invoice id|invoice no|bill number|bill|bill no|id", kinds: []Kind{KindID, KindNumber, KindCase, KindWord}, bare: .8, need: true},
		{id: "case", name: "The case", words: "case|matter|case name|matter name|matter number|case number|matter id|case id|file number", kinds: refKinds},
		{id: "client", name: "The client", words: "client|client name|contact|contact name|bill to|billed to|customer|client id|billing contact", kinds: refKinds},
		{id: "date", name: "Invoice date", words: "date|invoice date|issued|issue date|issued on|date issued|sent|bill date|created", kinds: dateKinds, bare: .6},
		{id: "due", name: "Date due", words: "due|due date|due on|date due|payment due", kinds: dateKinds, bare: .5},
		{id: "total", name: "Invoice total", words: "total|amount|invoice total|invoice amount|total amount|billed|total billed|amount billed", kinds: cashKinds, ask: true},
		{id: "paid", name: "Paid so far", words: "paid|amount paid|payments|paid amount|total paid|received|paid to date|amount received", kinds: cashKinds, ask: true},
		{id: "owed", name: "Still owed", words: "balance|owed|due|amount due|balance due|outstanding|amount owed|total due|outstanding balance|unpaid|open balance|remaining|balance owed", kinds: cashKinds, ask: true, need: true},
		{id: "status", name: "Status", words: "status|invoice status|state|bill status", kinds: wordKinds},
	},
	ListTime: {
		{id: "date", name: "Date of the work", words: "date|date worked|worked on|entry date|activity date|time entry date|work date|service date", kinds: dateKinds, need: true, bare: .9},
		{id: "case", name: "The case", words: "case|matter|case name|matter name|matter number|case number|matter id|case id|file number", kinds: refKinds, need: true},
		{id: "hours", name: "Hours", words: "hours|duration|quantity|time|qty|units|billable hours|hrs|time hours|duration hours", kinds: []Kind{KindNumber, KindMoney, KindClock}, need: true, bare: .8},
		{id: "rate", name: "Hourly rate", words: "rate|hourly rate|price|billing rate|rate per hour", kinds: cashKinds, ask: true},
		{id: "amount", name: "Amount", words: "amount|total|billable amount|value|total amount|fee|fees|extended amount", kinds: cashKinds, ask: true},
		{id: "text", name: "What was done", words: "description|note|notes|activity description|details|narrative|work|task|billing description|comments", kinds: textKinds, bare: .6},
		{id: "who", name: "Who did the work", words: "user|attorney|timekeeper|staff|lawyer|by|user name|billed by|person|employee|professional|assigned to", kinds: []Kind{KindPerson, KindWord, KindShort}, bare: .5},
		{id: "billed", name: "Already billed", words: "billed|invoiced|is billed|status|invoice status|billing status|bill status|on invoice", kinds: wordKinds, ask: true},
		{id: "invoice", name: "Invoice it is on", words: "invoice|invoice number|invoice id|bill|bill number", kinds: []Kind{KindID, KindNumber, KindCase, KindWord, KindZIP}, ask: true},
		{id: "billable", name: "Billable or not", words: "billable|is billable|non billable|nonbillable|chargeable", kinds: append(slices.Clip(wordKinds), KindNumber, KindID)},
	},
	ListTrust: {
		{id: "client", name: "The client", words: "client|client name|contact|contact name|name|customer|client id|account holder", kinds: refKinds, need: true},
		{id: "case", name: "The case", words: "case|matter|case name|matter name|matter number|case number|matter id|case id|file number", kinds: refKinds},
		{id: "balance", name: "In trust now", words: "balance|trust balance|amount|current balance|ending balance|funds|total|trust|trust funds|funds in trust|available|closing balance|held|amount held", kinds: cashKinds, need: true, ask: true},
	},
	ListLedger: {
		{id: "date", name: "Date", words: "date|transaction date|entry date|posted|date entered|posted on", kinds: dateKinds, need: true, bare: .9},
		{id: "client", name: "The client", words: "client|client name|contact|contact name|name|customer|client id", kinds: refKinds, need: true},
		{id: "case", name: "The case", words: "case|matter|case name|matter name|matter number|case number|matter id|case id|file number", kinds: refKinds},
		{id: "in", name: "Money in", words: "deposit|deposits|credit|credits|in|funds in|money in|received|receipts|deposit amount", kinds: cashKinds, ask: true},
		{id: "out", name: "Money out", words: "withdrawal|withdrawals|debit|debits|out|funds out|money out|disbursement|disbursements|payment|payments|withdrawal amount", kinds: cashKinds, ask: true},
		{id: "amount", name: "Amount, in or out", words: "amount|transaction amount|total|value", kinds: cashKinds, ask: true},
		{id: "type", name: "Deposit or payment", words: "type|transaction type|kind|transaction|entry type", kinds: wordKinds},
		{id: "running", name: "Balance after it", words: "balance|running balance|balance after|client balance|matter balance|ending balance", kinds: cashKinds},
		{id: "text", name: "What it was for", words: "description|memo|details|note|notes|payee|paid to|source|from to", kinds: textKinds, many: true},
	},
	ListDocs: {
		{id: "file", name: "File name", words: "file|file name|filename|document|document name|name|title", kinds: []Kind{KindFile, KindShort, KindLong, KindWord, KindCase}, need: true, bare: .95},
		{id: "case", name: "The case", words: "case|matter|case name|matter name|matter number|case number|matter id|case id|file number", kinds: refKinds},
		{id: "folder", name: "Folder", words: "folder|path|folder name|location|directory", kinds: textKinds},
	},
}

func init() {
	lists[ListCompanies] = slices.Clone(lists[ListPeople])
	for i := range lists[ListCompanies] {
		f := &lists[ListCompanies][i]
		switch f.id {
		case "company":
			f.need, f.bare, f.words = true, .85, f.words+"|name|full name|client name|contact name|client"
		case "name":
			f.need, f.bare, f.words = false, 0, "main contact|contact person|contact|primary contact"
		}
	}
	for _, fields := range lists {
		for _, f := range fields {
			for _, w := range strings.Split(f.words, "|") {
				columnWords[w] = true
			}
		}
	}
}

var columnWords = map[string]bool{}

func headingWord(s string) bool {
	w := fold(s)
	if columnWords[w] {
		return true
	}
	// "Case Link 2", "Client Name *" and the like: a known heading with more around it.
	trimmed := strings.TrimRight(w, " 0123456789")
	return trimmed != w && columnWords[trimmed]
}

// fileWords are names programs and people give these lists.
var fileWords = map[List]string{
	ListPeople: "client|clients|contact|contacts|people|person|persons", ListCompanies: "company|companies|organizations|businesses", ListCases: "case|cases|matter|matters|files",
	ListEvents: "event|events|calendar|appointments|deadlines|docket", ListNotes: "note|notes", ListInvoices: "invoice|invoices|receivable|receivables|bills|aging|ar",
	ListTime: "time|timesheet|hours|activities|unbilled|wip", ListTrust: "trust|iolta|retainer|retainers", ListLedger: "trust|iolta|ledger|transactions|activity",
	ListDocs: "document|documents|docs|files",
}

// Column is one column of a list and what it was taken to be.
type Column struct {
	Index  int
	Head   string
	Kind   Kind
	Filled int
	rows   int
	Field  string // "" when it fits nothing
	Sure   bool
	By     string // "person", "bot" or "" for the code's own match
	vals   []string
	days   bool // day before month
	few    []string
}

// Match is one table with what it was taken to be.
type Match struct {
	*Table
	List     List
	ListSure bool
	Columns  []*Column
	order    []List // what it could be, likeliest first
}

// Label is the column as a person would point at it.
func (c *Column) Label() string {
	if c.Head != "" {
		return `"` + c.Head + `"`
	}
	return "column " + strconv.Itoa(c.Index+1)
}

func (m *Match) col(id string) *Column {
	for _, c := range m.Columns {
		if c.Field == id {
			return c
		}
	}
	return nil
}

func (m *Match) cols(id string) []*Column {
	var out []*Column
	for _, c := range m.Columns {
		if c.Field == id {
			out = append(out, c)
		}
	}
	return out
}

func (m *Match) get(row []string, id string) string {
	if c := m.col(id); c != nil {
		return row[c.Index]
	}
	return ""
}

func fieldOf(l List, id string) *field {
	for i := range lists[l] {
		if lists[l][i].id == id {
			return &lists[l][i]
		}
	}
	return nil
}

const fewLabels = 25 // a column with no more different values than this is a set of labels

func columnsOf(t *Table) []*Column {
	out := make([]*Column, t.width)
	for i := range out {
		c := &Column{Index: i}
		if t.Head != nil {
			c.Head = t.Head[i]
		}
		seen := map[string]bool{}
		for _, r := range t.Rows {
			if v := r[i]; v != "" {
				c.vals = append(c.vals, v)
				if !seen[v] && len(seen) <= fewLabels {
					seen[v] = true
					c.few = append(c.few, v)
				}
			}
		}
		c.Filled, c.rows = len(c.vals), len(t.Rows)
		if len(seen) > fewLabels || len(c.vals) > 8 && len(seen)*2 > len(c.vals) {
			c.few = nil
		}
		c.Kind = kindOf(c.vals)
		if c.Kind == KindDate || c.Kind == KindStamp {
			c.days = dayFirst(c.vals)
		}
		out[i] = c
	}
	return out
}

// headFit is how well a heading names a field, 0 to 1.
func headFit(head string, f *field) float64 {
	w := fold(head)
	if w == "" {
		return 0
	}
	best := 0.0
	for i, s := range strings.Split(f.words, "|") {
		switch {
		case w == s:
			best = max(best, 1-float64(i)*.002)
		case strings.HasPrefix(w, s+" ") || strings.HasSuffix(w, " "+s):
			best = max(best, .45+.25*float64(len(s))/float64(len(w)))
		case strings.Contains(" "+w+" ", " "+s+" "):
			best = max(best, .4)
		case best < .5 && shortFor(w, s):
			best = .5
		}
	}
	return best
}

// shortFor reports a heading cut short the way people do: "Inv" for invoice, "Rcvd" for
// received, "Cntct" for contact.
func shortFor(head, word string) bool {
	a, b := strings.Fields(head), strings.Fields(word)
	if len(a) != len(b) {
		return false
	}
	cut := false
	for i := range a {
		if a[i] == b[i] {
			continue
		}
		if len(a[i]) < 3 || a[i][0] != b[i][0] || len(a[i]) >= len(b[i]) {
			return false
		}
		rest := b[i]
		for _, r := range a[i] {
			at := strings.IndexRune(rest, r)
			if at < 0 {
				return false
			}
			rest = rest[at+1:]
		}
		cut = true
	}
	return cut
}

// score is how well a column fits a field, 0 to 1, from its heading and its contents.
func score(c *Column, l List, f *field, seen *context) float64 {
	h := headFit(c.Head, f)
	if c.Kind == KindBlank {
		if h > .9 {
			return .7
		}
		return 0
	}
	if !slices.Contains(f.kinds, c.Kind) {
		return 0
	}
	b := content(c, l, f, seen)
	switch {
	case h >= .9:
		return min(1, .82*h+.18*b)
	case h > 0:
		return .55*h + .5*b
	case c.Head != "":
		return b * .8 // the heading says something, and not this
	}
	return b
}

// context is what the other lists hold, so a column can be known by what it points to.
type context struct {
	people, cases map[string]bool // names and numbers a person or a case goes by
	staff         map[string]bool
}

func (x *context) staffSet() map[string]bool {
	if x == nil {
		return nil
	}
	return x.staff
}

func (x *context) peopleSet() map[string]bool {
	if x == nil {
		return nil
	}
	return x.people
}

func (x *context) casesSet() map[string]bool {
	if x == nil {
		return nil
	}
	return x.cases
}

// ownNumber is a list's own running number in its first column, which only looks like a
// reference to another list because both count from one.
func ownNumber(c *Column) bool {
	return c.Index == 0 && (c.Kind == KindID || c.Kind == KindNumber) && unique(c.vals)
}

func (x *context) hits(set map[string]bool, c *Column) float64 {
	if x == nil || len(set) == 0 || c.Filled == 0 {
		return 0
	}
	n := 0
	for _, v := range c.vals {
		if set[v] || set[nameKey(v)] {
			n++
			continue
		}
		for _, part := range splitNames(v) {
			if set[nameKey(part)] {
				n++
				break
			}
		}
	}
	return float64(n) / float64(c.Filled)
}

// splitNames takes apart a cell that names several people.
func splitNames(v string) []string {
	sep := ";"
	switch {
	case strings.Contains(v, ";"):
	case strings.Contains(v, "\n"):
		sep = "\n"
	case strings.Contains(v, "|"):
		sep = "|"
	case strings.Count(v, ",") >= 1 && !strings.Contains(strings.TrimSpace(strings.SplitN(v, ",", 2)[1]), ",") && !allFull(strings.Split(v, ",")):
		return []string{v} // Last, First
	default:
		sep = ","
	}
	var out []string
	for _, p := range strings.Split(v, sep) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func allFull(parts []string) bool {
	for _, p := range parts {
		if len(strings.Fields(p)) < 2 {
			return false
		}
	}
	return true
}

var (
	statusWords = wordSet(`open closed active inactive archived pending complete completed prospect lead on-hold hold settled`)
	areaWords   = []string{"divorce", "estate", "probate", "family", "criminal", "bankruptcy", "injury", "business", "real", "custody", "immigration", "civil", "employment", "tax", "elder", "veteran", "adoption", "guardian", "traffic", "litigation", "corporate", "trust", "planning", "defense", "compensation", "disability"}
)

func shareOf(c *Column, ok func(string) bool) float64 {
	if c.Filled == 0 {
		return 0
	}
	n := 0
	for _, v := range c.vals {
		if ok(v) {
			n++
		}
	}
	return float64(n) / float64(c.Filled)
}

// content is how well the values alone say a column is this field.
func content(c *Column, l List, f *field, x *context) float64 {
	status := func() float64 {
		if c.few == nil {
			return 0
		}
		return shareOf(c, func(v string) bool { return statusWords[strings.Split(fold(v), " ")[0]] })
	}
	switch f.id {
	case "id":
		if c.Kind == KindCase || c.Kind == KindWord || !unique(c.vals) {
			return 0
		}
		return f.bare * bonus(c.Index == 0, 1, .8)
	case "number":
		if !unique(c.vals) || l == ListInvoices && x.hits(x.casesSet(), c) > .5 {
			return 0
		}
		if c.Kind == KindCase {
			return .9
		}
		return .6
	case "first", "last":
		if c.Kind != KindWord && c.Kind != KindShort || c.few != nil && len(c.vals) > 8 {
			return 0
		}
		given := shareOf(c, func(v string) bool { return givenNames[strings.ToLower(strings.Split(v, " ")[0])] })
		if (f.id == "first") == (given > .5) {
			return .5 + .4*max(given, 1-given)
		}
		return 0
	case "city":
		if c.few != nil || c.Filled > 0 && !unique(c.vals) {
			return .55
		}
		return 0
	case "taxid":
		return f.bare * shareOf(c, func(v string) bool { return digits(v) == 9 || reSSN.MatchString(v) })
	case "birthday":
		return .85 * shareOf(c, func(v string) bool { t, _, ok := parseDate(v, c.days); return ok && t.Year() < 2008 })
	case "client":
		if c.few != nil && x.hits(x.staffSet(), c) > .5 || l == ListCases && ownNumber(c) {
			return 0
		}
		if hit := x.hits(x.peopleSet(), c); hit > 0 {
			return .9 * hit
		}
		if l == ListTrust && c.Kind == KindPerson {
			return .7
		}
		return 0
	case "case":
		if ownNumber(c) {
			return 0
		}
		return .9 * x.hits(x.casesSet(), c)
	case "other":
		if c.Kind != KindPerson && c.Kind != KindOrg || c.few != nil && c.Filled > 8 && 2*c.Filled > c.rows {
			return 0
		}
		return .5 * (1 - x.hits(x.peopleSet(), c))
	case "attorney", "who", "author":
		if x.hits(x.staffSet(), c) > .5 {
			return .9
		}
		if c.Kind == KindPerson && c.few != nil && len(c.few) <= 6 && c.Filled > 6 {
			return .6 * float64(c.Filled) / float64(c.rows) // nearly every case has one
		}
		return 0
	case "area":
		if c.few == nil || status() > .5 {
			return 0
		}
		return .85 * shareOf(c, func(v string) bool {
			return slices.ContainsFunc(areaWords, func(w string) bool { return strings.Contains(strings.ToLower(v), w) })
		})
	case "status", "billed":
		if f.id == "billed" {
			if c.few == nil {
				return 0
			}
			return .6 * shareOf(c, func(v string) bool {
				return strings.Contains(strings.ToLower(v), "bill") || strings.Contains(strings.ToLower(v), "invoice")
			})
		}
		return .9 * status()
	case "invoice":
		if c.Kind == KindWord || distinct(c.vals) == 1 && c.Filled > 8 && c.Head == "" {
			return 0
		}
		return .6
	case "hours":
		if c.Kind == KindClock || !hoursLike(c.vals) {
			return 0
		}
		return f.bare
	case "name":
		if l == ListCases && c.few != nil && c.Filled > 8 {
			return 0
		}
		if (l == ListPeople || l == ListCompanies) && c.Kind != KindPerson {
			return .2
		}
		if l == ListCases && distinct(c.vals) < .6 {
			return .3
		}
		return f.bare
	case "company":
		if c.Kind != KindOrg {
			return 0
		}
		return f.bare
	case "notes", "text", "title", "subject":
		if c.Kind == KindLong {
			return max(f.bare, .6)
		}
		if f.id == "text" && l == ListNotes || f.bare == 0 || c.few != nil && c.Filled > 8 {
			return 0
		}
		return f.bare * .9
	case "street", "zip":
		if c.Kind != f.kinds[0] {
			return 0
		}
	case "opened", "closed", "total", "paid", "owed", "balance", "in", "out", "amount", "running", "rate":
		return 0 // told apart by how the columns add up, in relate
	}
	return f.bare
}

func distinct(vals []string) float64 {
	if len(vals) == 0 {
		return 0
	}
	seen := map[string]bool{}
	for _, v := range vals {
		seen[v] = true
	}
	return float64(len(seen)) / float64(len(vals))
}

func bonus(ok bool, yes, no float64) float64 {
	if ok {
		return yes
	}
	return no
}

const (
	sureAt  = .7
	guessAt = .4
)

// classify ranks what a table could be a list of.
func classify(t *Table, cols []*Column, x *context) (order []List, sure bool) {
	type rated struct {
		list List
		n    float64
	}
	var all []rated
	fileName := " " + fold(strings.TrimSuffix(t.File[strings.LastIndex(t.File, "/")+1:], ".csv")+" "+t.Sheet) + " "
	for _, v := range ListNames {
		l := v.List
		if l == ListOther {
			continue
		}
		n := 0.0
		for _, w := range strings.Split(fileWords[l], "|") {
			if strings.Contains(fileName, " "+w+" ") {
				n += 1.2
				break
			}
		}
		got := assign(cols, l, x)
		for i, f := range lists[l] {
			if s := got[i].score; s >= guessAt {
				w := .5
				if f.need {
					w = 1.1
				}
				n += w * s
			} else if f.need && !(l == ListPeople && f.id == "name" && got[1].score >= guessAt) {
				n -= 1.2
			}
		}
		n += signs(cols, l, x)
		all = append(all, rated{l, n})
	}
	slices.SortStableFunc(all, func(a, b rated) int { return cmp.Compare(b.n, a.n) })
	for _, r := range all {
		order = append(order, r.list)
	}
	return order, all[0].n >= 1.8 && all[0].n-all[1].n >= .45
}

// signs are whole-table marks that no single column shows.
func signs(cols []*Column, l List, x *context) float64 {
	count := map[Kind]int{}
	hours := false
	for _, c := range cols {
		count[c.Kind]++
		hours = hours || (c.Kind == KindNumber || c.Kind == KindMoney) && hoursLike(c.vals) && c.Filled > 0
	}
	money := count[KindMoney]
	dates := count[KindDate] + count[KindStamp]
	contact := count[KindEmail] + count[KindPhone]
	head := func(words ...string) bool {
		return slices.ContainsFunc(cols, func(c *Column) bool { return slices.Contains(words, fold(c.Head)) })
	}
	n := 0.0
	switch l {
	case ListPeople, ListCompanies:
		if contact == 0 {
			n--
		} else {
			n += 1.2
		}
		orgs, persons := 0.0, 0.0
		for _, c := range cols {
			if c.Kind == KindOrg {
				orgs = max(orgs, float64(c.Filled))
			}
			if c.Kind == KindPerson || headFit(c.Head, fieldOf(ListPeople, "first")) > .9 || c.Kind == KindWord && shareOf(c, func(v string) bool { return givenNames[strings.ToLower(v)] }) > .5 {
				persons = max(persons, float64(c.Filled))
			}
		}
		if (l == ListCompanies) == (orgs > persons) {
			n += .6
		} else {
			n -= .6
		}
		n -= float64(money) * .5
	case ListCases:
		n -= float64(contact) * .4
		n -= float64(money) * .5
		for _, c := range cols {
			if content(c, l, fieldOf(l, "status"), x) > .6 || content(c, l, fieldOf(l, "area"), x) > .6 {
				n += .6
			}
		}
	case ListEvents:
		n -= float64(money)
		n += float64(min(count[KindStamp]+count[KindClock], 2)) * .8
	case ListNotes:
		n += float64(min(count[KindLong], 1)) * .9
		n -= float64(money+contact) * .6
	case ListInvoices:
		if money == 0 {
			n -= 2
		}
		if money >= 2 {
			n += .5
		}
		if money >= 3 && !hours {
			n += .5
		}
		if head("invoice", "invoice number", "invoice no", "bill number", "invoice date", "amount due", "balance due") {
			n += 1
		}
		if hours {
			n -= .8
		}
	case ListTime:
		if !hours {
			n -= 1.5
		} else {
			n += .8
		}
		if count[KindLong]+count[KindShort] > 0 {
			n += .2
		}
	case ListTrust:
		if money != 1 || dates > 1 {
			n--
		}
		if dates == 0 && money == 1 && len(cols) <= 5 {
			n += .8
		}
	case ListLedger:
		if money == 0 || dates == 0 {
			n -= 1.5
		}
		if head("deposit", "deposits", "withdrawal", "withdrawals", "running balance", "debit", "credit") {
			n += 1.5
		}
		if hours {
			n -= .6
		}
	case ListDocs:
		if count[KindFile] == 0 {
			n -= 1.5
		} else {
			n += 1.5
		}
	}
	return n
}

type picked struct {
	col   *Column
	score float64
	next  float64 // the runner-up, for how sure this is
}

// assign gives each field of a list its best column, best fits first. The result lines
// up with lists[l].
func assign(cols []*Column, l List, x *context) []picked {
	fields := lists[l]
	type pair struct {
		f int
		c *Column
		s float64
	}
	var pairs []pair
	for i := range fields {
		for _, c := range cols {
			if s := score(c, l, &fields[i], x); s >= guessAt {
				pairs = append(pairs, pair{i, c, s})
			}
		}
	}
	slices.SortStableFunc(pairs, func(a, b pair) int { return cmp.Compare(b.s, a.s) })
	out := make([]picked, len(fields))
	used := map[*Column]bool{}
	for _, p := range pairs {
		if out[p.f].col != nil {
			out[p.f].next = max(out[p.f].next, bonus(used[p.c], 0, p.s))
			continue
		}
		if used[p.c] {
			continue
		}
		out[p.f].col, out[p.f].score, used[p.c] = p.c, p.s, true
	}
	return out
}

// matchColumns settles every column of m, in this order: what a person said, what the
// headings and values show, then how the columns relate to one another.
func matchColumns(m *Match, said map[string]string, hints map[string]string, x *context) {
	var free []*Column
	for _, c := range m.Columns {
		if v, ok := said[colKey(m.Table, c)]; ok {
			c.By, c.Sure = "person", true
			if v == asNote || v == leaveOut || fieldOf(m.List, v) != nil {
				c.Field = v
				continue
			}
			c.By, c.Sure = "", false
		}
		if c.Filled > 0 || c.Head != "" {
			free = append(free, c)
		}
	}
	taken := func(id string) bool { f := fieldOf(m.List, id); return m.col(id) != nil && !f.many }
	for i, p := range assign(free, m.List, x) {
		f := &lists[m.List][i]
		if p.col == nil || taken(f.id) {
			continue
		}
		p.col.Field = f.id
		p.col.Sure = p.score >= sureAt && (p.score-p.next >= .08 || p.score >= .95 && p.next < p.score) || !f.ask && p.score >= .5
	}
	for _, c := range free {
		if c.Field != "" {
			continue
		}
		for i := range lists[m.List] {
			f := &lists[m.List][i]
			if f.many && score(c, m.List, f, x) >= .6 {
				c.Field, c.Sure = f.id, true
				break
			}
		}
	}
	relate(m)
	for _, c := range free {
		v, ok := hints[colKey(m.Table, c)]
		if !ok || c.Sure || v == leaveOut {
			continue
		}
		if f := fieldOf(m.List, v); v == asNote || f != nil && slices.Contains(f.kinds, c.Kind) && !taken(v) {
			c.Field, c.By = v, "bot"
		}
	}
}

// relate tells apart columns of the same kind by how they stand to each other: the
// later of two dates, the amount that is the total less what was paid.
func relate(m *Match) {
	left := func(kinds []Kind) []*Column {
		var out []*Column
		for _, c := range m.Columns {
			if c.Field == "" && c.Filled > 0 && c.By == "" && slices.Contains(kinds, c.Kind) {
				out = append(out, c)
			}
		}
		return out
	}
	set := func(c *Column, id string, sure bool) { c.Field, c.Sure = id, sure }
	cash := func(r []string, c *Column) int64 { v, _ := Cents(r[c.Index]); return v }
	holds := func(ok func(r []string) bool) bool {
		good := 0
		for _, r := range m.Rows {
			if ok(r) {
				good++
			}
		}
		return len(m.Rows) > 0 && float64(good) >= .98*float64(len(m.Rows))
	}
	// The one stretch of words left over is the words the list should have.
	words := map[List]string{ListTime: "text", ListEvents: "title", ListNotes: "text", ListCases: "name"}[m.List]
	if words != "" && m.col(words) == nil {
		if t := left([]Kind{KindShort, KindLong}); len(t) == 1 {
			set(t[0], words, true)
		}
	}
	money := left([]Kind{KindMoney})
	switch m.List {
	case ListCases:
		d := left(dateKinds)
		if m.col("opened") == nil && m.col("closed") == nil && len(d) >= 2 {
			a, b := d[0], d[1]
			if a.Filled < b.Filled {
				a, b = b, a
			}
			ordered := holds(func(r []string) bool {
				x, _, ok := parseDate(r[a.Index], a.days)
				y, _, ok2 := parseDate(r[b.Index], b.days)
				return !ok || !ok2 || !y.Before(x)
			})
			if ordered && b.Filled < len(m.Rows) {
				set(a, "opened", true)
				set(b, "closed", true)
			}
		} else if m.col("opened") == nil && len(d) == 1 && d[0].Filled == len(m.Rows) {
			set(d[0], "opened", false)
		}
	case ListEvents:
		d := left(dateKinds)
		if s := m.col("start"); s != nil && m.col("end") == nil && len(d) == 1 {
			before := holds(func(r []string) bool {
				x, _, ok := parseDate(r[s.Index], s.days)
				y, _, ok2 := parseDate(r[d[0].Index], d[0].days)
				return !ok || !ok2 || !y.Before(x)
			})
			if before {
				set(d[0], "end", true)
			}
		}
	case ListInvoices:
		total, paid, owed := fieldOf(m.List, "total"), fieldOf(m.List, "paid"), fieldOf(m.List, "owed")
		could := func(c *Column, f *field) bool { // free, or matched to f already
			return c.Kind == KindMoney && c.Filled > 0 && (c.Field == f.id || c.Field == "" && c.By == "") && (m.col(f.id) == nil || c.Field == f.id)
		}
		for _, t := range m.Columns {
			for _, p := range m.Columns {
				for _, o := range m.Columns {
					if t == p || t == o || p == o || !could(t, total) || !could(p, paid) || !could(o, owed) {
						continue
					}
					// Total less paid is owed. Paid and owed swap places without breaking the
					// sum, so a heading or a person has to settle those two. An order people
					// use only suggests it.
					named := p.By == "person" || o.By == "person" ||
						headFit(p.Head, paid)+headFit(o.Head, owed) > 0 && headFit(p.Head, owed)+headFit(o.Head, paid) == 0
					if (named || t.Index < p.Index && p.Index < o.Index) && holds(func(r []string) bool { return cash(r, t)-cash(r, p) == cash(r, o) }) {
						set(t, total.id, true)
						set(p, paid.id, named)
						set(o, owed.id, named)
					}
				}
			}
		}
		if m.col("owed") == nil && len(money) == 1 && m.col("total") == nil {
			set(money[0], "owed", false)
		}
	case ListTime:
		h := m.col("hours")
		if h == nil {
			break
		}
		for _, r1 := range left(cashKinds) {
			for _, a := range left(cashKinds) {
				if r1 == a || m.col("rate") != nil || m.col("amount") != nil {
					continue
				}
				if holds(func(r []string) bool {
					hh, ok := hundredths(r[h.Index])
					d := hh*cash(r, r1) - cash(r, a)*100
					return ok && d >= -50 && d <= 50
				}) {
					set(r1, "rate", true)
					set(a, "amount", true)
				}
			}
		}
	case ListTrust:
		if len(money) == 1 && m.col("balance") == nil {
			set(money[0], "balance", m.Head == nil)
		}
	}
}

// hundredths reads hours as hundredths of an hour: 1.25, or 1:15.
func hundredths(v string) (int64, bool) {
	if h, mm, ok := strings.Cut(v, ":"); ok {
		a, err := strconv.ParseInt(h, 10, 32)
		b, err2 := strconv.ParseInt(strings.SplitN(mm, ":", 2)[0], 10, 32)
		if err != nil || err2 != nil || b*100%60 != 0 {
			return 0, false
		}
		return a*100 + b*100/60, true
	}
	c, ok := Cents(strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(strings.ToLower(v)), "h"), " hr"))
	return c, ok && c >= 0
}

func colKey(t *Table, c *Column) string { return "col|" + t.ID + "|" + strconv.Itoa(c.Index) }

// What a person can say of a column besides naming its field.
const (
	asNote   = "note"
	leaveOut = "out"
)

// ColumnID names a column for an answer about it.
func ColumnID(m *Match, c *Column) string { return colKey(m.Table, c) }
