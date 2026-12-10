package bankstatement

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// ParseOFX reads an OFX 1.x (SGML), OFX 2.x (XML), QFX or QBO file. Format comes from
// the file name's extension (.qfx, .qbo) and is ofx otherwise. Every bank or credit
// card statement in the file is returned with its account, in file order.
func ParseOFX(name string, data []byte) (*File, error) {
	text, err := decodeOFX(data)
	if err != nil {
		return nil, err
	}
	start := indexFold(text, "<OFX>")
	if start < 0 {
		return nil, errAt(0, "The file isn't an OFX, QFX or QBO statement. Download the statement again in one of those formats or as CSV.")
	}
	root, err := parseTree(text[start:], lineAt(text, start))
	if err != nil {
		return nil, err
	}
	format := DetectFormat(name, data)
	if format == FormatCSV {
		format = FormatOFX
	}
	f := &File{Name: name, SHA256: SHA256(data), Size: len(data), Format: format}
	for _, n := range root.findAll("STMTRS", "CCSTMTRS") {
		st, err := readStatement(n)
		if err != nil {
			return nil, err
		}
		f.LineCount += len(st.Lines)
		f.Statements = append(f.Statements, st)
	}
	if len(f.Statements) == 0 {
		return nil, errAt(0, "The file has no bank or credit card statement in it. Check that you downloaded the account's transactions.")
	}
	return f, nil
}

var (
	xmlEncoding = regexp.MustCompile(`(?i)<\?xml[^>]*encoding\s*=\s*["']([^"']+)["']`)
	sgmlField   = regexp.MustCompile(`(?im)^\s*(ENCODING|CHARSET)\s*:\s*(\S*)\s*$`)
)

// decodeOFX turns the file into a UTF-8 string using its header's character set: the
// XML declaration's encoding for OFX 2.x, ENCODING and CHARSET for OFX 1.x.
func decodeOFX(data []byte) (string, error) {
	b, bom := unBOM(data)
	if bom {
		return string(b), nil
	}
	headEnd := indexFold(string(b), "<OFX>")
	if headEnd < 0 {
		headEnd = len(b)
	}
	head := string(b[:headEnd])
	charset := ""
	if m := xmlEncoding.FindStringSubmatch(head); m != nil {
		charset = m[1]
	} else {
		fields := map[string]string{}
		for _, m := range sgmlField.FindAllStringSubmatch(head, -1) {
			fields[strings.ToUpper(m[1])] = m[2]
		}
		charset = fields["CHARSET"]
		if strings.EqualFold(strings.ReplaceAll(fields["ENCODING"], "-", ""), "UTF8") {
			charset = "UTF-8"
		}
	}
	switch strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(charset), "-", ""), "_", "")) {
	case "UTF8":
		if utf8.Valid(b) {
			return string(b), nil
		}
		// Some banks label Windows-1252 text UTF-8.
		return decodeCP1252(b), nil
	case "", "NONE", "USASCII", "ASCII":
		return decodeLoose(b), nil
	case "1252", "WINDOWS1252", "CP1252":
		return decodeCP1252(b), nil
	case "88591", "ISO88591", "LATIN1", "ISO885915":
		return decodeLatin1(b), nil
	}
	return "", errAt(0, "The file uses the character set %q, which Togavsu can't read. Download the statement again, or save it as UTF-8 or Windows-1252.", charset)
}

// node is one OFX element. A leaf has a value; an aggregate has children.
type node struct {
	name     string
	value    string
	children []*node
	line     int
}

// parseTree builds the element tree for both dialects. SGML leaves have no end tag, so
// a leaf ends when it has a value and the next tag starts or an enclosing aggregate
// closes. An end tag closes every open element down to its match; one with no match is
// ignored. A start tag whose name is already open closes that element first.
func parseTree(s string, line int) (*node, error) {
	root := &node{name: "#root"}
	stack := []*node{root}
	for i := 0; i < len(s); {
		if s[i] != '<' {
			j := strings.IndexByte(s[i:], '<')
			if j < 0 {
				j = len(s) - i
			}
			text := s[i : i+j]
			if v := strings.TrimSpace(decodeEntities(text)); v != "" {
				top := stack[len(stack)-1]
				if top.value != "" {
					top.value += " "
				}
				top.value += v
			}
			line += countLines(text)
			i += j
			continue
		}
		if strings.HasPrefix(s[i:], "<!--") {
			j := strings.Index(s[i:], "-->")
			if j < 0 {
				return nil, errAt(line, "A comment isn't closed with -->. The file may be cut off; download it again.")
			}
			line += countLines(s[i : i+j+3])
			i += j + 3
			continue
		}
		j := strings.IndexByte(s[i:], '>')
		if j < 0 {
			return nil, errAt(line, "A tag isn't closed with >. The file may be cut off; download it again.")
		}
		tag := s[i+1 : i+j]
		tagLine := line
		line += countLines(tag)
		i += j + 1
		if strings.HasPrefix(tag, "?") || strings.HasPrefix(tag, "!") {
			continue
		}
		selfClose := strings.HasSuffix(tag, "/")
		tag = strings.TrimSuffix(tag, "/")
		closing := strings.HasPrefix(tag, "/")
		tag = strings.TrimPrefix(tag, "/")
		name := strings.ToUpper(strings.TrimSpace(tag))
		if k := strings.IndexAny(name, " \t\r\n"); k >= 0 {
			name = name[:k]
		}
		if name == "" {
			return nil, errAt(tagLine, "There's an empty tag. The file may be damaged; download it again.")
		}
		if closing {
			for k := len(stack) - 1; k > 0; k-- {
				if stack[k].name == name {
					stack = stack[:k]
					break
				}
			}
			continue
		}
		if top := stack[len(stack)-1]; top != root && top.value != "" && len(top.children) == 0 {
			stack = stack[:len(stack)-1]
		}
		// No OFX element holds another of its own name, so an open one with this name
		// was left unclosed: close it, so a second STMTTRN isn't read as part of the
		// first and lost.
		for k := len(stack) - 1; k > 0; k-- {
			if stack[k].name == name {
				stack = stack[:k]
				break
			}
		}
		n := &node{name: name, line: tagLine}
		parent := stack[len(stack)-1]
		parent.children = append(parent.children, n)
		if !selfClose {
			stack = append(stack, n)
		}
	}
	return root, nil
}

func countLines(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' || (s[i] == '\r' && (i+1 == len(s) || s[i+1] != '\n')) {
			n++
		}
	}
	return n
}

func lineAt(s string, offset int) int { return 1 + countLines(s[:offset]) }

// find returns the nearest descendant with the name, breadth first.
func (n *node) find(name string) *node {
	queue := append([]*node(nil), n.children...)
	for len(queue) > 0 {
		c := queue[0]
		queue = queue[1:]
		if c.name == name {
			return c
		}
		queue = append(queue, c.children...)
	}
	return nil
}

// findAll returns descendants with any of the names in document order, not looking
// inside a match.
func (n *node) findAll(names ...string) []*node {
	var out []*node
	var walk func(*node)
	walk = func(p *node) {
		for _, c := range p.children {
			matched := false
			for _, name := range names {
				if c.name == name {
					matched = true
				}
			}
			if matched {
				out = append(out, c)
			} else {
				walk(c)
			}
		}
	}
	walk(n)
	return out
}

// text returns a descendant leaf's value and the node, or "" and nil.
func (n *node) text(name string) (string, *node) {
	if c := n.find(name); c != nil {
		return c.value, c
	}
	return "", nil
}

func readStatement(n *node) (Statement, error) {
	var st Statement
	from := n.find("BANKACCTFROM")
	kind := ""
	if from == nil {
		from = n.find("CCACCTFROM")
		kind = "CREDITCARD"
	}
	if from == nil {
		return st, errAt(n.line, "The statement has no account (BANKACCTFROM or CCACCTFROM). Download the statement again.")
	}
	number, _ := from.text("ACCTID")
	if strings.TrimSpace(number) == "" {
		return st, errAt(from.line, "The statement's account has no ACCTID. Download the statement again.")
	}
	if kind == "" {
		kind, _ = from.text("ACCTTYPE")
	}
	bankID, _ := from.text("BANKID")
	st.Account = newAccount(kind, bankID, number)
	st.Currency, _ = n.text("CURDEF")
	st.Currency = strings.ToUpper(st.Currency)

	if bal := n.find("LEDGERBAL"); bal != nil {
		amt, amtNode := bal.text("BALAMT")
		if amtNode == nil || amt == "" {
			return st, errAt(bal.line, "The ledger balance (LEDGERBAL) has no BALAMT.")
		}
		cents, err := parseOFXAmount(amt)
		if err != nil {
			return st, errAt(amtNode.line, "The ledger balance %q isn't a number.", amt)
		}
		b := &Balance{AmountCents: cents}
		if v, dn := bal.text("DTASOF"); dn != nil && v != "" {
			day, _, err := parseOFXDate(v)
			if err != nil {
				return st, errAt(dn.line, "The ledger balance date (DTASOF) %s.", err)
			}
			b.AsOf = day
		}
		st.LedgerBalance = b
	}

	list := n.find("BANKTRANLIST")
	if list == nil {
		st.Lines = []Line{}
		return st, nil
	}
	var err error
	if st.Start, err = optionalDate(list, "DTSTART", "statement start date"); err != nil {
		return st, err
	}
	if st.End, err = optionalDate(list, "DTEND", "statement end date"); err != nil {
		return st, err
	}

	st.Lines = []Line{}
	seen := map[string]int{}
	for _, t := range list.findAll("STMTTRN") {
		ln, err := readTransaction(t)
		if err != nil {
			return st, err
		}
		if k, dup := seen[ln.ID]; dup {
			prev := st.Lines[k]
			prev.SourceLine = ln.SourceLine
			if prev != ln {
				return st, errAt(ln.SourceLine, "This transaction has the same id (FITID) as the one on line %d, but a different date, amount or description. Ask the bank for a corrected file, or download the statement as CSV and import that.", st.Lines[k].SourceLine)
			}
			st.Duplicates++
			continue
		}
		seen[ln.ID] = len(st.Lines)
		st.Lines = append(st.Lines, ln)
	}
	st.Lines = applyCorrections(st.Lines)
	return st, nil
}

// applyCorrections applies REPLACE and DELETE lines whose target FITID is in the same
// statement: the target goes, a REPLACE line takes its place, and a DELETE line goes
// too. Corrections of lines not in the statement are left for the caller.
func applyCorrections(lines []Line) []Line {
	byID := map[string]bool{}
	for _, l := range lines {
		byID[l.ID] = true
	}
	drop := map[string]bool{}
	for i, l := range lines {
		if l.Corrects == "" || !byID[l.Corrects] || l.Corrects == l.ID {
			continue
		}
		drop[l.Corrects] = true
		if l.CorrectAction == "DELETE" {
			drop[l.ID] = true
		} else {
			lines[i].Corrects, lines[i].CorrectAction = "", ""
		}
	}
	if len(drop) == 0 {
		return lines
	}
	out := lines[:0]
	for _, l := range lines {
		if !drop[l.ID] {
			out = append(out, l)
		}
	}
	return out
}

func optionalDate(n *node, tag, what string) (t time.Time, err error) {
	v, dn := n.text(tag)
	if dn == nil || v == "" {
		return t, nil
	}
	day, _, perr := parseOFXDate(v)
	if perr != nil {
		return t, errAt(dn.line, "The %s (%s) %s.", what, tag, perr)
	}
	return day, nil
}

func readTransaction(t *node) (Line, error) {
	ln := Line{SourceLine: t.line}
	id, idNode := t.text("FITID")
	if idNode == nil || id == "" {
		return ln, errAt(t.line, "The transaction has no FITID, so Togavsu can't tell it from others. Download the statement again.")
	}
	ln.ID = id
	posted, pn := t.text("DTPOSTED")
	if pn == nil || posted == "" {
		return ln, errAt(t.line, "The transaction has no posted date (DTPOSTED).")
	}
	day, _, err := parseOFXDate(posted)
	if err != nil {
		return ln, errAt(pn.line, "The posted date (DTPOSTED) %s.", err)
	}
	ln.PostedOn = day
	amt, an := t.text("TRNAMT")
	if an == nil || amt == "" {
		return ln, errAt(t.line, "The transaction has no amount (TRNAMT).")
	}
	if ln.AmountCents, err = parseOFXAmount(amt); err != nil {
		return ln, errAt(an.line, "The amount (TRNAMT) %q isn't a number.", amt)
	}
	ln.Type, _ = t.text("TRNTYPE")
	ln.Type = strings.ToUpper(ln.Type)
	ln.Name, _ = t.text("NAME") // nearest NAME: the transaction's own, else PAYEE's
	ln.Memo, _ = t.text("MEMO")
	ln.CheckNumber, _ = t.text("CHECKNUM")
	ln.Reference, _ = t.text("REFNUM")
	ln.Corrects, _ = t.text("CORRECTFITID")
	if ln.Corrects != "" {
		ln.CorrectAction, _ = t.text("CORRECTACTION")
		ln.CorrectAction = strings.ToUpper(ln.CorrectAction)
		if ln.CorrectAction != "REPLACE" && ln.CorrectAction != "DELETE" {
			return ln, errAt(t.line, "The transaction's CORRECTACTION %q isn't REPLACE or DELETE.", ln.CorrectAction)
		}
	}
	ln.Description = describe(ln.Name, ln.Memo)
	return ln, nil
}

// describe joins NAME and MEMO, leaving out a memo that repeats the name.
func describe(name, memo string) string {
	name, memo = normalizeDescription(name), normalizeDescription(memo)
	switch {
	case memo == "" || strings.Contains(name, memo):
		return name
	case name == "" || strings.HasPrefix(memo, name):
		return memo
	}
	return name + " " + memo
}

// indexFold is strings.Index ignoring ASCII case. It works on bytes, so the offset fits
// the original string even when it isn't valid UTF-8, which strings.ToUpper would change
// the length of.
func indexFold(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		match := true
		for j := 0; j < len(sub); j++ {
			a, b := s[i+j], sub[j]
			if 'a' <= a && a <= 'z' {
				a -= 'a' - 'A'
			}
			if 'a' <= b && b <= 'z' {
				b -= 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
