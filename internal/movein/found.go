package movein

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Export is everything the firm handed over, and what Togavsu already has that it can
// be read against.
type Export struct {
	Tables []*Table
	Docs   []Doc
	Staff  []string // names of the people who work here
	Areas  []string // kinds of cases Togavsu already has
	Today  time.Time
}

// Answers are what people said, by question. Hints are the bot's suggestions in the
// same form; they only choose which answer a person is shown first.
type Answers map[string]string

// Option is one answer a person can pick.
type Option struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// Question is something the files don't settle.
type Question struct {
	ID      string   `json:"id"`
	Text    string   `json:"text"`
	Why     string   `json:"why,omitempty"`
	Options []Option `json:"options"`
	// Likely is how many of the options, from the first, are worth a button. The rest
	// go in a list.
	Likely int    `json:"likely"`
	Pick   string `json:"pick,omitempty"` // the suggestion, if there is one
	By     string `json:"by,omitempty"`   // "bot" when the AI suggested it
	// A few rows for the person to look at. They never go to the AI.
	Head []string   `json:"head,omitempty"`
	Rows [][]string `json:"rows,omitempty"`
	Mark int        `json:"mark"` // the column in question, or -1
	// About is what the AI may be told of the question: no names and no values.
	About string `json:"-"`
}

// Problem is something that didn't fit, and what happens to it.
type Problem struct {
	ID    string   `json:"id"`
	Text  string   `json:"text"`
	Items []string `json:"items,omitempty"`
	// Money problems stop the balances until they are settled.
	Money bool `json:"money,omitempty"`
}

// Found is the whole reading of an export.
type Found struct {
	Matches   []*Match
	Questions []Question
	Problems  []Problem
	Plan      Plan
	Columns   int // columns that hold something
	Matched   int // of those, how many needed no one
}

// Money reports whether the plan brings any balances.
func (f *Found) Money() bool {
	return len(f.Plan.Trust)+len(f.Plan.Invoices)+len(f.Plan.Time) > 0
}

// Stopped are the problems that keep the balances out.
func (f *Found) Stopped() []Problem {
	var out []Problem
	for _, p := range f.Problems {
		if p.Money {
			out = append(out, p)
		}
	}
	return out
}

// Read works out what an export holds. It is a plain calculation: the same files and
// the same answers always give the same plan.
func Read(e Export, said, hints Answers) *Found {
	f := &Found{}
	r := &reader{Export: e, Found: f, said: said, hints: hints}
	staff := map[string]bool{}
	for _, n := range e.Staff {
		staff[nameKey(n)] = true
	}
	for _, t := range e.Tables {
		t := *t
		if v, ok := said["head|"+t.ID]; ok {
			t.SetHead(v == "yes")
		}
		m := &Match{Table: &t, Columns: columnsOf(&t)}
		f.Matches = append(f.Matches, m)
	}
	// What a column points to can only be seen once the lists it points to are known, so
	// the whole set is read twice.
	x := &context{staff: staff}
	for range 2 {
		for _, m := range f.Matches {
			m.order, m.ListSure = classify(m.Table, m.Columns, x)
			m.List = m.order[0]
			if v, ok := said["list|"+m.ID]; ok {
				m.List, m.ListSure = List(v), true
			} else if v, ok := hints["list|"+m.ID]; ok && !m.ListSure && v != "" {
				m.List = List(v)
			}
		}
		for _, m := range f.Matches {
			m.clear()
			matchColumns(m, said, hints, x)
		}
		x = &context{staff: staff, people: map[string]bool{}, cases: map[string]bool{}}
		for _, m := range f.Matches {
			x.learn(m)
		}
		for _, m := range f.Matches {
			if m.List != ListPeople && m.List != ListCompanies {
				m.clear()
				matchColumns(m, said, hints, x)
			}
		}
	}
	for _, m := range f.Matches {
		for _, c := range m.Columns {
			if c.Filled > 0 && m.List != ListOther {
				f.Columns++
				if c.Sure && c.By == "" || c.Field == "" {
					f.Matched++
				}
			}
		}
	}
	// A question about one list changes what the next ones mean, so they are asked in
	// order: what the lists are, then their columns, then the odd values in them.
	r.askLists()
	if len(f.Questions) == 0 {
		r.askColumns()
	}
	r.plan()
	if len(f.Questions) == 0 {
		f.Questions = r.later
	}
	return f
}

func (m *Match) clear() {
	for _, c := range m.Columns {
		c.Field, c.Sure, c.By = "", false, ""
	}
}

func (x *context) learn(m *Match) {
	add := func(set map[string]bool, v string) {
		if v != "" {
			set[v] = true
			if k := nameKey(v); k != "" {
				set[k] = true
			}
		}
	}
	for _, r := range m.Rows {
		switch m.List {
		case ListPeople, ListCompanies:
			add(x.people, m.get(r, "id"))
			add(x.people, m.get(r, "name"))
			if m.List == ListCompanies || m.get(r, "name") == "" && m.get(r, "last") == "" {
				add(x.people, m.get(r, "company"))
			}
			if l := m.get(r, "last"); l != "" {
				add(x.people, m.get(r, "first")+" "+l)
			}
		case ListCases:
			add(x.cases, m.get(r, "id"))
			add(x.cases, m.get(r, "number"))
			add(x.cases, m.get(r, "name"))
		}
	}
}

type reader struct {
	Export
	*Found
	said, hints Answers
	later       []Question
}

const sampleRows = 4

func sample(q *Question, t *Table, mark int) {
	q.Mark = mark
	q.Head = t.Head
	for _, row := range t.Rows {
		if mark >= 0 && row[mark] == "" {
			continue
		}
		q.Rows = append(q.Rows, row)
		if len(q.Rows) == sampleRows {
			break
		}
	}
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return commas(n) + " " + many
}

func commas(n int) string {
	return strings.TrimSuffix(strings.TrimPrefix(Dollars(int64(n)*100), "$"), ".00")
}

// shape tells the AI about a list without any of its values.
func shape(m *Match) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d rows.", len(m.Rows))
	for _, c := range m.Columns {
		fmt.Fprintf(&b, " Column %d", c.Index+1)
		if c.Head != "" && !m.HeadUnsure {
			fmt.Fprintf(&b, ", headed %q", clip(c.Head, 60))
		}
		fmt.Fprintf(&b, ": %s, filled in %d rows.", c.Kind, c.Filled)
	}
	return b.String()
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// Shape is what the AI is told of one list: the kinds of things in it, never a value.
func (m *Match) Shape() string { return shape(m) }

func (r *reader) askLists() {
	for _, m := range r.Matches {
		if m.HeadUnsure {
			q := Question{ID: "head|" + m.ID, Text: "Does " + m.Name() + " start with headings, or is its first row already a record?",
				Options: []Option{{"yes", "It's headings"}, {"no", "It's a record"}}, Likely: 2, Rows: [][]string{m.First}, Mark: -1}
			q.Pick = map[bool]string{true: "yes", false: "no"}[m.Head != nil]
			for _, row := range m.Rows[:min(len(m.Rows), 2)] {
				if !slices.Equal(row, m.First) {
					q.Rows = append(q.Rows, row)
				}
			}
			r.Questions = append(r.Questions, q)
			continue // what the list is can wait for that
		}
		if m.ListSure {
			continue
		}
		q := Question{ID: "list|" + m.ID, Text: "What is " + m.Name() + " a list of?", Likely: 3, Pick: string(m.List), About: shape(m)}
		if r.hints[q.ID] == string(m.List) {
			q.By = "bot"
		}
		for _, l := range append(slices.Clone(m.order), ListOther) {
			q.Options = append(q.Options, Option{string(l), listName(l)})
		}
		pickFirst(q.Options, q.Pick)
		sample(&q, m.Table, -1)
		r.Questions = append(r.Questions, q)
	}
}

// pickFirst moves the suggestion to the front.
func pickFirst(opts []Option, pick string) {
	if i := slices.IndexFunc(opts, func(o Option) bool { return o.Value == pick }); i > 0 {
		o := opts[i]
		copy(opts[1:i+1], opts[:i])
		opts[0] = o
	}
}

// matters is a leftover column a person should be asked about, since what it holds
// would be lost in a note: a name on a case, a date, an amount.
func matters(m *Match, c *Column) bool {
	if c.Filled == 0 || c.Head != "" && headingWord(c.Head) && c.Kind != KindPerson && c.Kind != KindOrg {
		return false
	}
	switch m.List {
	case ListCases:
		return c.Kind == KindPerson || c.Kind == KindOrg || c.Head == "" && (c.Kind == KindDate || c.Kind == KindStamp)
	case ListPeople, ListCompanies:
		return c.Head == "" && (c.Kind == KindDate || c.Kind == KindPerson)
	case ListInvoices, ListTime, ListTrust, ListLedger:
		return c.Kind == KindMoney
	}
	return false
}

func (r *reader) askColumns() {
	for _, m := range r.Matches {
		if m.List == ListOther {
			continue
		}
		for _, c := range m.Columns {
			f := fieldOf(m.List, c.Field)
			ask := f != nil && !c.Sure && (f.ask || f.need) && c.Filled > 0 || c.Field == "" && matters(m, c)
			if !ask {
				continue
			}
			where := c.Label() + " in " + m.Name()
			q := Question{ID: colKey(m.Table, c), Text: "What is " + where + "?", Pick: c.Field, By: c.By, Likely: 3,
				About: fmt.Sprintf("Column %d of a list of %s. %s", c.Index+1, m.List, shape(m))}
			if c.Filled < len(m.Rows) {
				q.Why = "It is filled in on " + commas(c.Filled) + " of " + plural(len(m.Rows), "row", "rows") + "."
			}
			type rated struct {
				Option
				n float64
			}
			var opts []rated
			for i := range lists[m.List] {
				g := &lists[m.List][i]
				if at := m.col(g.id); at != nil && at != c && at.Sure && !g.many || !slices.Contains(g.kinds, c.Kind) {
					continue
				}
				opts = append(opts, rated{Option{g.id, g.name}, score(c, m.List, g, nil) + bonus(g.ask || g.need, .3, 0)})
			}
			slices.SortStableFunc(opts, func(a, b rated) int {
				switch {
				case a.n > b.n:
					return -1
				case a.n < b.n:
					return 1
				}
				return 0
			})
			for _, o := range opts {
				q.Options = append(q.Options, o.Option)
			}
			pickFirst(q.Options, q.Pick)
			at := min(len(q.Options), 3)
			rest := []Option{{asNote, "Just keep it as a note"}, {leaveOut, "Leave it out"}}
			q.Options = slices.Insert(q.Options, at, rest...)
			q.Likely = at + len(rest)
			sample(&q, m.Table, c.Index)
			r.Questions = append(r.Questions, q)
		}
		r.askNeeded(m)
	}
}

// askNeeded asks which column holds something the list is no use without.
func (r *reader) askNeeded(m *Match) {
	has := func(ids ...string) bool {
		return slices.ContainsFunc(ids, func(id string) bool { return m.col(id) != nil })
	}
	missing := ""
	switch m.List {
	case ListPeople, ListCompanies:
		if !has("name", "last", "company") {
			missing = "name"
		}
	case ListCases:
		switch {
		case !has("name", "number"):
			missing = "name"
		case !has("client"):
			missing = "client"
		}
	case ListInvoices:
		switch {
		case !has("owed"):
			missing = "owed"
		case !has("case", "client"):
			missing = "case"
		}
	case ListLedger:
		switch {
		case !has("client", "case"):
			missing = "client"
		case !has("in", "out", "amount"):
			missing = "amount"
		}
	case ListTrust:
		switch {
		case !has("client", "case"):
			missing = "client"
		case !has("balance"):
			missing = "balance"
		}
	default:
		for _, f := range lists[m.List] {
			if f.need && !has(f.id) {
				missing = f.id
				break
			}
		}
	}
	if missing == "" {
		return
	}
	if slices.ContainsFunc(r.Questions, func(q Question) bool { return strings.HasPrefix(q.ID, "col|"+m.ID+"|") }) {
		return // those answers may settle it
	}
	f := fieldOf(m.List, missing)
	id := "need|" + m.ID + "|" + missing
	if r.said[id] == leaveOut {
		return
	}
	q := Question{ID: id, Text: "Which column in " + m.Name() + " is this: " + lowerFirst(f.name) + "?", Mark: -1,
		About: fmt.Sprintf("Which column of a list of %s holds %q? %s", m.List, f.name, shape(m))}
	for _, c := range m.Columns {
		if c.Filled == 0 || c.By == "person" || c.Sure && c.Field != "" {
			continue
		}
		q.Options = append(q.Options, Option{strconv.Itoa(c.Index), "Column " + strconv.Itoa(c.Index+1) + headOf(c)})
	}
	q.Options = append(q.Options, Option{leaveOut, "It isn't in there"})
	q.Likely = min(len(q.Options), 5)
	sample(&q, m.Table, -1)
	r.Questions = append(r.Questions, q)
}

func headOf(c *Column) string {
	if c.Head == "" {
		return ""
	}
	return ", " + c.Head
}

func lowerFirst(s string) string { return strings.ToLower(s[:1]) + s[1:] }

// Say turns one answer into the answers to keep. "Which column is it" becomes that
// column's own answer, so the list of matches and the questions never disagree.
func Say(said Answers, id, value string) Answers {
	out := Answers{}
	for k, v := range said {
		out[k] = v
	}
	if rest, ok := strings.CutPrefix(id, "need|"); ok && value != leaveOut {
		at := strings.LastIndex(rest, "|")
		if at > 0 {
			out["col|"+rest[:at]+"|"+value] = rest[at+1:]
		}
		return out
	}
	if strings.HasPrefix(id, "col|") {
		// One column at a time holds a field. The last answer wins.
		table := id[:strings.LastIndex(id, "|")+1]
		for k, v := range out {
			if k != id && v == value && strings.HasPrefix(k, table) && value != asNote && value != leaveOut && value != "email" && value != "phone" && value != "notes" {
				delete(out, k)
			}
		}
	}
	out[id] = value
	return out
}

// Fields are the things a column of a list can be, for the page's list of matches.
func Fields(l List) []Option {
	var out []Option
	for _, f := range lists[l] {
		out = append(out, Option{f.id, f.name})
	}
	return append(out, Option{asNote, "Kept as a note"}, Option{leaveOut, "Left out"})
}
