package bankstatement

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Mapping says which CSV columns hold what. It's saved per trust account as JSON and
// reused for that account's later imports (PRD 7.4). Columns are named by their header
// text, compared without case or outer spaces; with NoHeader they're "Column 1",
// "Column 2" and so on.
type Mapping struct {
	NoHeader   bool   `json:"no_header,omitempty"`
	Delimiter  string `json:"delimiter,omitempty"` // one character; empty is a comma
	DateFormat string `json:"date_format"`         // one of DateFormats
	Date       string `json:"date"`
	// Amount is one signed column. Debit and Credit are the other style: money out and
	// money in in separate columns, either sign accepted. Use one style or the other.
	Amount string `json:"amount,omitempty"`
	// Direction, used with Amount, is a column saying debit or credit (DR, CR,
	// withdrawal, deposit) for banks that print every amount without a sign.
	Direction string `json:"direction,omitempty"`
	// DecimalComma reads 1.500,00 as fifteen hundred: a comma decimal mark and points
	// between thousands.
	DecimalComma bool   `json:"decimal_comma,omitempty"`
	Debit        string `json:"debit,omitempty"`
	Credit       string `json:"credit,omitempty"`
	Description  string `json:"description,omitempty"`
	CheckNumber  string `json:"check_number,omitempty"`
	Reference    string `json:"reference,omitempty"`
}

// Validate checks the mapping is complete, in words a person can act on.
func (m Mapping) Validate() error {
	switch {
	case strings.TrimSpace(m.Date) == "":
		return errors.New("Pick the column that holds the date.")
	case canonicalDateFormat(m.DateFormat) == "":
		return errors.New("Pick the date format the file uses.")
	case m.Amount != "" && (m.Debit != "" || m.Credit != ""):
		return errors.New("Pick either one amount column or debit and credit columns, not both.")
	case m.Amount == "" && m.Debit == "" && m.Credit == "":
		return errors.New("Pick the amount column, or the debit and credit columns.")
	case m.Direction != "" && m.Amount == "":
		return errors.New("A debit or credit column goes with one amount column. Pick the amount column, or clear the debit or credit column.")
	}
	if _, err := m.delimiter(); err != nil {
		return err
	}
	return nil
}

func (m Mapping) delimiter() (rune, error) {
	switch m.Delimiter {
	case "", ",":
		return ',', nil
	case ";":
		return ';', nil
	case "\t", "tab":
		return '\t', nil
	case "|":
		return '|', nil
	}
	return 0, fmt.Errorf("The column separator %q isn't one Togavsu reads. Use a comma, semicolon, tab or bar.", m.Delimiter)
}

// columns returns each mapped field's name, in a fixed order, skipping unmapped ones.
func (m Mapping) columns() []string {
	var out []string
	for _, c := range []string{m.Date, m.Amount, m.Direction, m.Debit, m.Credit, m.Description, m.CheckNumber, m.Reference} {
		if strings.TrimSpace(c) != "" {
			out = append(out, c)
		}
	}
	return out
}

type record struct {
	line  int
	cells []string
}

func readCSV(data []byte, delim rune) ([]record, error) {
	r := csv.NewReader(strings.NewReader(decodeLoose(data)))
	r.Comma = delim
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	r.TrimLeadingSpace = true
	var out []record
	for {
		cells, err := r.Read()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			var pe *csv.ParseError
			if errors.As(err, &pe) {
				return nil, errAt(pe.StartLine, "The file can't be read as CSV (%v). Check that it's the bank's CSV download.", pe.Err)
			}
			return nil, err
		}
		line, _ := r.FieldPos(0)
		blank := true
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
			if cells[i] != "" {
				blank = false
			}
		}
		if !blank {
			out = append(out, record{line: line, cells: cells})
		}
	}
}

func columnName(i int) string { return "Column " + strconv.Itoa(i+1) }

func headerKey(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// ParseCSV reads a CSV statement with a saved mapping. account is the caller's key for
// the trust account (its id), which goes into each line's id with LineID. Rows above the
// header row, such as a bank's title lines, are skipped. After it, a row with no amount
// (a bank's opening balance line, say) is skipped and its file line listed in the
// statement's SkippedLines; every other row must be a whole transaction.
func ParseCSV(name string, data []byte, account string, m Mapping) (*File, error) {
	if strings.TrimSpace(account) == "" {
		return nil, errors.New("bankstatement: ParseCSV needs the account key")
	}
	if err := m.Validate(); err != nil {
		return nil, &ParseError{Msg: err.Error()}
	}
	delim, _ := m.delimiter()
	rows, err := readCSV(data, delim)
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	body := rows
	if m.NoHeader {
		width := 0
		for _, r := range rows {
			width = max(width, len(r.cells))
		}
		for i := 0; i < width; i++ {
			index[headerKey(columnName(i))] = i
		}
	} else {
		found := -1
		for k, r := range rows {
			idx := map[string]int{}
			for i, c := range r.cells {
				if _, dup := idx[headerKey(c)]; !dup {
					idx[headerKey(c)] = i
				}
			}
			all := true
			for _, c := range m.columns() {
				if _, ok := idx[headerKey(c)]; !ok {
					all = false
					break
				}
			}
			if all {
				found, index = k, idx
				break
			}
		}
		if found < 0 {
			return nil, errAt(0, "The file has no header row with the columns %s. Check the column mapping for this account.", quoteList(m.columns()))
		}
		body = rows[found+1:]
	}
	for _, c := range m.columns() {
		if _, ok := index[headerKey(c)]; !ok {
			return nil, errAt(0, "The file has no %q column. Check the column mapping for this account.", c)
		}
	}
	cell := func(r record, col string) string {
		if col == "" {
			return ""
		}
		i := index[headerKey(col)]
		if i >= len(r.cells) {
			return ""
		}
		return r.cells[i]
	}

	st := Statement{Lines: []Line{}}
	occurrences := map[string]int{}
	for _, r := range body {
		if cell(r, m.Amount) == "" && cell(r, m.Debit) == "" && cell(r, m.Credit) == "" {
			st.SkippedLines = append(st.SkippedLines, r.line)
			continue
		}
		raw := cell(r, m.Date)
		if raw == "" {
			return nil, errAt(r.line, "There's no date in the %q column.", m.Date)
		}
		posted, err := ParseDate(raw, m.DateFormat)
		if err != nil {
			return nil, errAt(r.line, "%s. Fix that line or change the date format in the column mapping.", err)
		}
		amount, err := csvAmount(r, m, cell)
		if err != nil {
			return nil, err
		}
		ln := Line{
			PostedOn:    posted,
			AmountCents: amount,
			Description: normalizeDescription(cell(r, m.Description)),
			CheckNumber: cell(r, m.CheckNumber),
			Reference:   cell(r, m.Reference),
			SourceLine:  r.line,
		}
		key := fmt.Sprintf("%q|%d|%q|%q|%q", posted.Format(time.DateOnly), amount, ln.Description, ln.CheckNumber, ln.Reference)
		ln.ID = LineID(account, posted, amount, ln.Description, ln.CheckNumber, ln.Reference, occurrences[key])
		occurrences[key]++
		st.Lines = append(st.Lines, ln)
	}
	return &File{Name: name, SHA256: SHA256(data), Size: len(data), Format: FormatCSV, LineCount: len(st.Lines), Statements: []Statement{st}}, nil
}

func csvAmount(r record, m Mapping, cell func(record, string) string) (int64, error) {
	if m.Amount != "" {
		c, err := parseAmount(cell(r, m.Amount), m.DecimalComma)
		if err != nil {
			return 0, errAt(r.line, "%s. Fix that line or check the column mapping.", capitalize(err.Error()))
		}
		if m.Direction == "" {
			return c, nil
		}
		if c < 0 {
			c = -c
		}
		switch direction(cell(r, m.Direction)) {
		case -1:
			return -c, nil
		case 1:
			return c, nil
		}
		return 0, errAt(r.line, "The %q column says %q, not debit or credit. Fix that line or check the column mapping.", m.Direction, cell(r, m.Direction))
	}
	read := func(col string) (int64, bool, error) {
		v := cell(r, col)
		if v == "" {
			return 0, false, nil
		}
		c, err := parseAmount(v, m.DecimalComma)
		if err != nil {
			return 0, false, errAt(r.line, "%s in the %q column. Fix that line or check the column mapping.", capitalize(err.Error()), col)
		}
		if c < 0 {
			c = -c
		}
		return c, c != 0, nil
	}
	debit, hasDebit, err := read(m.Debit)
	if err != nil {
		return 0, err
	}
	credit, hasCredit, err := read(m.Credit)
	if err != nil {
		return 0, err
	}
	switch {
	case hasDebit && hasCredit:
		return 0, errAt(r.line, "There's an amount in both the %q and %q columns. A line should have one or the other.", m.Debit, m.Credit)
	}
	return credit - debit, nil
}

// direction reads a debit or credit word: -1 for money out, 1 for money in, 0 for
// anything else.
func direction(s string) int {
	switch headerWords(s) {
	case "debit", "dr", "db", "d", "withdrawal", "debit card", "check", "payment":
		return -1
	case "credit", "cr", "c", "deposit":
		return 1
	}
	return 0
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func nonEmpty(ss ...string) []string {
	var out []string
	for _, s := range ss {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func quoteList(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = strconv.Quote(s)
	}
	if len(q) <= 1 {
		return strings.Join(q, "")
	}
	return strings.Join(q[:len(q)-1], ", ") + " and " + q[len(q)-1]
}

// Proposal is a suggested mapping for a CSV file, for the person to confirm.
type Proposal struct {
	Mapping Mapping `json:"mapping"`
	// Headers are the header row's column names, or Column 1 to Column N when the file
	// has no header row, for the mapping form's choices.
	Headers []string `json:"headers"`
	// Missing names the fields no column was found for: date, date format, amount.
	Missing []string `json:"missing,omitempty"`
	// Sample is the first few data rows, for a preview beside the form.
	Sample [][]string `json:"sample"`
}

// Header names banks use, best first. Headers are compared after headerWords.
var headerAliases = []struct {
	field   string
	aliases []string
}{
	{"date", []string{"posted date", "posting date", "post date", "date posted", "date", "transaction date", "trans date", "effective date", "value date", "booking date"}},
	{"amount", []string{"amount", "transaction amount", "amt", "net amount", "amount usd"}},
	{"debit", []string{"debit", "debits", "debit amount", "withdrawal", "withdrawals", "withdrawal amount", "money out", "paid out", "outflow"}},
	{"credit", []string{"credit", "credits", "credit amount", "deposit", "deposits", "deposit amount", "money in", "paid in", "inflow"}},
	{"direction", []string{"transaction type", "debit credit", "credit debit", "dr cr", "cr dr", "credit debit indicator", "debit credit indicator", "type"}},
	{"check", []string{"check number", "check #", "check no", "check num", "checknum", "check", "check or slip #", "cheque number", "chk #", "chk no", "serial number"}},
	{"reference", []string{"reference", "reference number", "reference #", "reference no", "ref", "ref #", "ref no", "bank reference", "transaction id", "transaction reference", "fitid", "confirmation number", "trace number"}},
	{"description", []string{"description", "transaction description", "payee", "name", "details", "narrative", "merchant", "memo", "transaction"}},
}

var nonWord = regexp.MustCompile(`[^a-z0-9#]+`)

// headerWords lowercases a header and turns punctuation into single spaces, so
// "Check No." and "check no" compare equal.
func headerWords(s string) string {
	return strings.TrimSpace(nonWord.ReplaceAllString(strings.ToLower(s), " "))
}

// ProposeMapping reads a CSV file's header row and suggests a mapping from common bank
// header names, with the date format that fits every date in the file. A file with no
// header row gets columns by position, guessed from the values.
func ProposeMapping(data []byte) (Proposal, error) {
	// SampleRows is how many data rows a Proposal shows beside the mapping form.
	const sampleRows = 5
	var p Proposal
	delim := sniffDelimiter(decodeLoose(data))
	p.Mapping.Delimiter = string(delim)
	if delim == ',' {
		p.Mapping.Delimiter = ""
	}
	rows, err := readCSV(data, delim)
	if err != nil {
		return p, err
	}
	if len(rows) == 0 {
		return p, errAt(0, "The file is empty.")
	}
	// The header is the first row naming a date and an amount column, wherever it is
	// (title rows above it may hold dates). Failing that, it's the last row above the
	// first data row, or the first row when no row is data, so the person still picks
	// from its names. A file that starts with data has none.
	header, firstData := -1, len(rows)
	var cols map[string]int
	for k, r := range rows {
		if c := matchHeaders(r.cells); c["date"] >= 0 && (c["amount"] >= 0 || c["debit"] >= 0 || c["credit"] >= 0) {
			header, cols = k, c
			break
		}
	}
	for k, r := range rows {
		if header < 0 && looksLikeData(r.cells) {
			firstData = k
			break
		}
	}
	if header < 0 && firstData > 0 {
		header = firstData - 1
		if firstData == len(rows) {
			header = 0
		}
		cols = matchHeaders(rows[header].cells)
	}
	var body []record
	if header >= 0 {
		p.Headers = append([]string(nil), rows[header].cells...)
		body = rows[header+1:]
	} else {
		p.Mapping.NoHeader = true
		body = rows
		width := 0
		for _, r := range body {
			width = max(width, len(r.cells))
		}
		for i := 0; i < width; i++ {
			p.Headers = append(p.Headers, columnName(i))
		}
		cols = guessColumns(body, width)
	}
	name := func(field string) string {
		if i := cols[field]; i >= 0 && i < len(p.Headers) {
			return p.Headers[i]
		}
		return ""
	}
	p.Mapping.Date = name("date")
	p.Mapping.Amount = name("amount")
	if p.Mapping.Amount == "" {
		p.Mapping.Debit, p.Mapping.Credit = name("debit"), name("credit")
	}
	p.Mapping.DecimalComma = decimalComma(body, cols["amount"], cols["debit"], cols["credit"])
	if p.Mapping.Amount != "" && cols["direction"] >= 0 && unsignedWithDirection(body, cols["amount"], cols["direction"]) {
		p.Mapping.Direction = name("direction")
	}
	p.Mapping.Description = name("description")
	p.Mapping.CheckNumber = name("check")
	p.Mapping.Reference = name("reference")
	if i := cols["date"]; i >= 0 {
		p.Mapping.DateFormat = sniffDateFormat(body, i)
	}
	if p.Mapping.Date == "" {
		p.Missing = append(p.Missing, "date")
	} else if p.Mapping.DateFormat == "" {
		p.Missing = append(p.Missing, "date format")
	}
	if p.Mapping.Amount == "" && p.Mapping.Debit == "" && p.Mapping.Credit == "" {
		p.Missing = append(p.Missing, "amount")
	}
	p.Sample = [][]string{}
	for _, r := range body[:min(len(body), sampleRows)] {
		row := make([]string, len(r.cells))
		for i, c := range r.cells {
			row[i] = maskCell(c, i < len(p.Headers) && accountHeader(p.Headers[i]))
		}
		p.Sample = append(p.Sample, row)
	}
	return p, nil
}

// accountHeader reports whether a column holds account or card numbers.
func accountHeader(h string) bool {
	w := " " + headerWords(h) + " "
	return strings.Contains(w, " account") || strings.Contains(w, " acct") || strings.Contains(w, " card ") || strings.Contains(w, " card no") || strings.Contains(w, " iban ")
}

// maskCell hides what may be an account or card number in the preview: every cell of
// an account column, and any cell of eight or more digits with only spaces, dashes or
// stars besides, keeping the last four digits.
func maskCell(c string, accountColumn bool) string {
	digits := ""
	for _, r := range c {
		switch {
		case r >= '0' && r <= '9':
			digits += string(r)
		case r == ' ' || r == '-' || r == '*' || r == 'x' || r == 'X':
		default:
			if !accountColumn {
				return c
			}
		}
	}
	if c == "" || (!accountColumn && len(digits) < 8) {
		return c
	}
	if len(digits) > 4 {
		return "****" + digits[len(digits)-4:]
	}
	return "****"
}

// decimalComma reports whether the amount columns read only with a comma decimal mark.
func decimalComma(body []record, cols ...int) bool {
	need := false
	for _, r := range body {
		for _, i := range cols {
			if i < 0 || i >= len(r.cells) || r.cells[i] == "" {
				continue
			}
			if _, err := parseAmount(r.cells[i], false); err == nil {
				continue
			}
			if _, err := parseAmount(r.cells[i], true); err != nil {
				return false
			}
			need = true
		}
	}
	return need
}

// unsignedWithDirection reports whether no amount carries a sign and every row's
// direction cell says debit or credit.
func unsignedWithDirection(body []record, amount, dir int) bool {
	seen := false
	for _, r := range body {
		if amount >= len(r.cells) || r.cells[amount] == "" {
			continue
		}
		if strings.ContainsAny(r.cells[amount], "-(\u2212") || dir >= len(r.cells) || direction(r.cells[dir]) == 0 {
			return false
		}
		seen = true
	}
	return seen
}

// matchHeaders maps each field to its column, -1 when none. A column goes to at most one
// field; fields earlier in headerAliases pick first.
func matchHeaders(cells []string) map[string]int {
	words := make([]string, len(cells))
	for i, c := range cells {
		words[i] = headerWords(c)
	}
	used := map[int]bool{}
	out := map[string]int{}
	for _, f := range headerAliases {
		out[f.field] = -1
	alias:
		for _, a := range f.aliases {
			for i, w := range words {
				if !used[i] && w == headerWords(a) {
					out[f.field] = i
					used[i] = true
					break alias
				}
			}
		}
	}
	return out
}

// looksLikeData reports whether a row has a cell that's a date in any known format.
func looksLikeData(cells []string) bool {
	for _, c := range cells {
		if anyDate(c) {
			return true
		}
	}
	return false
}

func anyDate(s string) bool {
	for _, f := range DateFormats {
		if _, err := ParseDate(s, f); err == nil {
			return true
		}
	}
	return false
}

// guessColumns picks columns for a file with no header: the first column where every
// value is a date, the first other column where every value is an amount and some have
// cents or a sign, and the column with the most letters as the description.
func guessColumns(body []record, width int) map[string]int {
	out := map[string]int{"date": -1, "amount": -1, "direction": -1, "debit": -1, "credit": -1, "check": -1, "reference": -1, "description": -1}
	every := func(i int, ok func(string) bool) bool {
		seen := false
		for _, r := range body {
			if i >= len(r.cells) || r.cells[i] == "" {
				continue
			}
			if !ok(r.cells[i]) {
				return false
			}
			seen = true
		}
		return seen
	}
	for i := 0; i < width && out["date"] < 0; i++ {
		if every(i, anyDate) {
			out["date"] = i
		}
	}
	for i := 0; i < width && out["amount"] < 0; i++ {
		money := false
		if i != out["date"] && every(i, func(s string) bool {
			_, err := ParseAmount(s)
			money = money || strings.ContainsAny(s, ".-($")
			return err == nil
		}) && money {
			out["amount"] = i
		}
	}
	best := 0
	for i := 0; i < width; i++ {
		if i == out["date"] || i == out["amount"] {
			continue
		}
		letters := 0
		for _, r := range body {
			if i < len(r.cells) {
				for _, c := range r.cells[i] {
					if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' {
						letters++
					}
				}
			}
		}
		if letters > best {
			best, out["description"] = letters, i
		}
	}
	return out
}

// sniffDateFormat returns the first of DateFormats that reads every value in the column,
// or "" when none does.
func sniffDateFormat(body []record, col int) string {
	for _, f := range DateFormats {
		ok, seen := true, false
		for _, r := range body {
			if col >= len(r.cells) || r.cells[col] == "" {
				continue
			}
			seen = true
			if _, err := ParseDate(r.cells[col], f); err != nil {
				ok = false
				break
			}
		}
		if ok && seen {
			return f
		}
	}
	return ""
}

// sniffDelimiter picks the separator that appears most in the first line that has one.
func sniffDelimiter(text string) rune {
	for _, line := range strings.Split(text, "\n") {
		best, count := ',', 0
		for _, d := range []rune{',', ';', '\t', '|'} {
			if n := strings.Count(line, string(d)); n > count {
				best, count = d, n
			}
		}
		if count > 0 {
			return best
		}
	}
	return ','
}
