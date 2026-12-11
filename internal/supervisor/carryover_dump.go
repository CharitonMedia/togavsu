package supervisor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
)

// ParseDump reads the table data and primary keys out of a plain pg_dump, the form every
// backup holds. keep picks the schema-qualified tables to return; nil keeps every table.
//
// It reads COPY ... FROM stdin blocks and "ALTER TABLE [ONLY] t ADD CONSTRAINT c PRIMARY
// KEY (...)" statements. Everything else in the dump (functions, views, grants) is skipped,
// with quoting and dollar quoting followed, so a function body that holds the word COPY
// never reads as data. pg_dump leaves generated columns out of COPY, and so does
// PsqlCarry.Read, so both sides carry the same columns.
//
// ponytail: ceiling: the kept tables' rows are held in memory. See PONYTAIL-DEBT.md, carry-over ceiling 1. trigger: a collection uses more than a quarter of the supervisor's memory limit.
func ParseDump(r io.Reader, keep func(table string) bool) (CarryData, error) {
	data := CarryData{}
	keys := map[string][]string{}
	br := bufio.NewReaderSize(r, 1<<20)
	var stmt strings.Builder
	var sc sqlScan
	line := 0
	for {
		text, err := br.ReadString('\n')
		if text == "" && err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, fmt.Errorf("read dump: %w", err)
		}
		line++
		text = strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
		if stmt.Len() == 0 && !sc.open() {
			trimmed := strings.TrimSpace(text)
			if trimmed == "" || strings.HasPrefix(trimmed, "--") {
				continue
			}
		}
		stmt.WriteString(text)
		stmt.WriteByte('\n')
		if !sc.line(text) {
			if err != nil {
				break
			}
			continue
		}
		s := strings.TrimSpace(stmt.String())
		stmt.Reset()
		switch {
		case hasWordPrefix(s, "COPY"):
			name, cols, perr := parseCopyHeader(s)
			if perr != nil {
				return nil, fmt.Errorf("dump line %d: %w", line, perr)
			}
			var t *CarryTable
			if keep == nil || keep(name) {
				t = &CarryTable{Name: name, Columns: cols}
			}
			n, rerr := readCopyRows(br, t, len(cols))
			line += n
			if rerr != nil {
				return nil, fmt.Errorf("dump table %s near line %d: %w", name, line, rerr)
			}
			if t != nil {
				if prev, ok := data[name]; ok {
					prev.Rows = append(prev.Rows, t.Rows...)
				} else {
					data[name] = t
				}
			}
		case hasWordPrefix(s, "ALTER"):
			if name, key, ok := parsePrimaryKey(s); ok {
				keys[name] = key
			}
		}
		if err != nil {
			break
		}
	}
	if sc.open() {
		return nil, errors.New("dump ends inside a quoted string")
	}
	for name, t := range data {
		if k, ok := keys[name]; ok && carryHasAll(t.Columns, k) {
			t.Key = k
		}
	}
	return data, nil
}

// readCopyRows reads COPY text rows up to the "\." line. t nil skips them.
func readCopyRows(br *bufio.Reader, t *CarryTable, n int) (int, error) {
	lines := 0
	for {
		text, err := br.ReadString('\n')
		if text == "" && err != nil {
			if errors.Is(err, io.EOF) {
				return lines, errors.New("COPY data has no end marker")
			}
			return lines, err
		}
		lines++
		text = strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
		if text == `\.` {
			return lines, nil
		}
		if t != nil {
			fields := strings.Split(text, "\t")
			if len(fields) != n {
				return lines, fmt.Errorf("row has %d fields, want %d", len(fields), n)
			}
			t.Rows = append(t.Rows, fields)
		}
		if err != nil {
			return lines, errors.New("COPY data has no end marker")
		}
	}
}

// sqlScan follows quoting across the lines of one SQL statement so a ';' inside a string,
// a quoted identifier, a dollar-quoted body or a comment never ends it.
type sqlScan struct {
	quote  byte   // '\'' or '"' while inside one
	dollar string // the open dollar tag, such as "$$" or "$_$"
	escape bool   // inside an E'...' string, where backslash escapes
	block  int    // depth of /* */ comments
}

func (s *sqlScan) open() bool { return s.quote != 0 || s.dollar != "" || s.block > 0 }

// line scans one line and reports whether a statement ended on it (a ';' outside quotes).
func (s *sqlScan) line(text string) bool {
	ended := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		switch {
		case s.block > 0:
			if c == '*' && i+1 < len(text) && text[i+1] == '/' {
				s.block--
				i++
			} else if c == '/' && i+1 < len(text) && text[i+1] == '*' {
				s.block++
				i++
			}
		case s.dollar != "":
			if strings.HasPrefix(text[i:], s.dollar) {
				i += len(s.dollar) - 1
				s.dollar = ""
			}
		case s.quote != 0:
			if s.escape && c == '\\' {
				i++
			} else if c == s.quote {
				if i+1 < len(text) && text[i+1] == s.quote {
					i++
				} else {
					s.quote, s.escape = 0, false
				}
			}
		case c == '-' && i+1 < len(text) && text[i+1] == '-':
			return ended
		case c == '/' && i+1 < len(text) && text[i+1] == '*':
			s.block++
			i++
		case c == '\'':
			s.quote = c
			s.escape = i > 0 && (text[i-1] == 'E' || text[i-1] == 'e') && (i < 2 || !identByte(text[i-2]))
		case c == '"':
			s.quote = c
		case c == '$':
			if tag, ok := dollarTag(text[i:]); ok && (i == 0 || !identByte(text[i-1])) {
				s.dollar = tag
				i += len(tag) - 1
			}
		case c == ';':
			ended = true
		}
	}
	return ended
}

// dollarTag returns the dollar-quote tag that starts s, such as "$$" or "$body$".
func dollarTag(s string) (string, bool) {
	for j := 1; j < len(s); j++ {
		c := s[j]
		if c == '$' {
			return s[:j+1], true
		}
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || j > 1 && c >= '0' && c <= '9') {
			return "", false
		}
	}
	return "", false
}

func identByte(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func hasWordPrefix(s, word string) bool {
	return len(s) > len(word) && strings.EqualFold(s[:len(word)], word) && !identByte(s[len(word)])
}

// parseCopyHeader reads `COPY schema.table (a, "B") FROM stdin;`.
func parseCopyHeader(s string) (string, []string, error) {
	rest := strings.TrimSpace(s[len("COPY"):])
	name, rest, err := readQualified(rest)
	if err != nil {
		return "", nil, fmt.Errorf("COPY header: %w", err)
	}
	rest = strings.TrimSpace(rest)
	if !strings.HasPrefix(rest, "(") {
		return "", nil, fmt.Errorf("COPY header for %s has no column list", name)
	}
	cols, rest, err := readIdentList(rest)
	if err != nil {
		return "", nil, fmt.Errorf("COPY header for %s: %w", name, err)
	}
	if !strings.EqualFold(strings.Join(strings.Fields(rest), " "), "FROM stdin;") {
		return "", nil, fmt.Errorf("COPY header for %s does not read FROM stdin", name)
	}
	return name, cols, nil
}

// parsePrimaryKey reads `ALTER TABLE [ONLY] t ADD CONSTRAINT c PRIMARY KEY (a, b);`.
func parsePrimaryKey(s string) (string, []string, bool) {
	rest := strings.TrimSpace(s[len("ALTER"):])
	if !hasWordPrefix(rest, "TABLE") {
		return "", nil, false
	}
	rest = strings.TrimSpace(rest[len("TABLE"):])
	if hasWordPrefix(rest, "ONLY") {
		rest = strings.TrimSpace(rest[len("ONLY"):])
	}
	name, rest, err := readQualified(rest)
	if err != nil {
		return "", nil, false
	}
	rest = strings.TrimSpace(rest)
	if !hasWordPrefix(rest, "ADD") {
		return "", nil, false
	}
	rest = strings.TrimSpace(rest[len("ADD"):])
	if hasWordPrefix(rest, "CONSTRAINT") {
		rest = strings.TrimSpace(rest[len("CONSTRAINT"):])
		_, after, err := readIdent(rest)
		if err != nil {
			return "", nil, false
		}
		rest = strings.TrimSpace(after)
	}
	if !hasWordPrefix(rest, "PRIMARY") {
		return "", nil, false
	}
	rest = strings.TrimSpace(rest[len("PRIMARY"):])
	if !hasWordPrefix(rest, "KEY") {
		return "", nil, false
	}
	rest = strings.TrimSpace(rest[len("KEY"):])
	cols, _, err := readIdentList(rest)
	if err != nil || len(cols) == 0 {
		return "", nil, false
	}
	return name, cols, true
}

// readQualified reads schema.table and returns it unquoted as "schema.table".
func readQualified(s string) (string, string, error) {
	first, rest, err := readIdent(s)
	if err != nil {
		return "", "", err
	}
	if !strings.HasPrefix(rest, ".") {
		return "", "", fmt.Errorf("table %q has no schema", first)
	}
	second, rest, err := readIdent(rest[1:])
	if err != nil {
		return "", "", err
	}
	return first + "." + second, rest, nil
}

// readIdent reads one identifier, quoted or not. A plain identifier keeps its case as
// written: pg_dump writes names that need no quoting in lower case already.
func readIdent(s string) (string, string, error) {
	if s == "" {
		return "", "", errors.New("missing name")
	}
	if s[0] == '"' {
		var b strings.Builder
		for i := 1; i < len(s); i++ {
			if s[i] == '"' {
				if i+1 < len(s) && s[i+1] == '"' {
					b.WriteByte('"')
					i++
					continue
				}
				return b.String(), s[i+1:], nil
			}
			b.WriteByte(s[i])
		}
		return "", "", errors.New("unterminated quoted name")
	}
	i := 0
	for i < len(s) && identByte(s[i]) {
		i++
	}
	if i == 0 {
		return "", "", fmt.Errorf("unexpected %q", s[:1])
	}
	return s[:i], s[i:], nil
}

// readIdentList reads "(a, "B", c)" and returns the names and what follows.
func readIdentList(s string) ([]string, string, error) {
	if !strings.HasPrefix(s, "(") {
		return nil, "", errors.New("missing (")
	}
	rest := strings.TrimSpace(s[1:])
	var out []string
	for {
		name, after, err := readIdent(rest)
		if err != nil {
			return nil, "", err
		}
		out = append(out, name)
		after = strings.TrimSpace(after)
		switch {
		case strings.HasPrefix(after, ","):
			rest = strings.TrimSpace(after[1:])
		case strings.HasPrefix(after, ")"):
			return out, after[1:], nil
		default:
			return nil, "", errors.New("bad column list")
		}
	}
}

func carryHasAll(cols, want []string) bool {
	idx := carryIndex(cols)
	for _, w := range want {
		if _, ok := idx[w]; !ok {
			return false
		}
	}
	return true
}

// CarryDiff compares the database staff left (saved, from the safety backup) with the one
// the restore loaded (restored, read live) and returns one item per row that differs:
// rows only in saved are added, rows only in restored are deleted, and rows in both whose
// values differ are changed. A table missing from saved yields nothing: a later version
// that dropped a table is not staff deleting its rows.
//
// Rows are matched on the saved table's primary key, or on the whole row when it has none
// (or the restored table lacks a key column). Values are compared only on columns both
// tables have, so a column the newer version added does not turn every row into a change;
// an item still carries its whole saved row, and Detail marks it waiting when a column
// that holds a value has no place in the restored table. Items come back in a fixed
// order: by table, then key.
func CarryDiff(saved, restored CarryData) []CarryItem {
	names := make([]string, 0, len(saved))
	for name := range saved {
		names = append(names, name)
	}
	sort.Strings(names)
	var items []CarryItem
	for _, name := range names {
		items = append(items, carryDiffTable(saved[name], restored[name])...)
	}
	return items
}

func carryDiffTable(s, r *CarryTable) []CarryItem {
	if s == nil {
		return nil
	}
	if r == nil {
		r = &CarryTable{Name: s.Name, Columns: s.Columns}
	}
	key := s.Key
	if len(key) == 0 || !carryHasAll(r.Columns, key) {
		key = nil
	}
	common := make([]string, 0, len(s.Columns))
	rIdx := carryIndex(r.Columns)
	for _, c := range s.Columns {
		if _, ok := rIdx[c]; ok {
			common = append(common, c)
		}
	}
	sIdx := carryIndex(s.Columns)
	if key == nil {
		return carryDiffWhole(s, r, common, sIdx, rIdx)
	}
	type rowRef struct {
		vals []string
		key  []string
	}
	keyOf := func(row []string, idx map[string]int) []string {
		out := make([]string, len(key))
		for i, k := range key {
			out[i] = row[idx[k]]
		}
		return out
	}
	rRows := make(map[string]rowRef, len(r.Rows))
	for _, row := range r.Rows {
		k := keyOf(row, rIdx)
		rRows[strings.Join(k, "\x00")] = rowRef{row, k}
	}
	seen := make(map[string]bool, len(s.Rows))
	var items []CarryItem
	for _, row := range s.Rows {
		k := keyOf(row, sIdx)
		jk := strings.Join(k, "\x00")
		seen[jk] = true
		other, ok := rRows[jk]
		if !ok {
			items = append(items, carryNewItem(s, key, k, CarryAdded, row, nil, nil, nil))
			continue
		}
		var fields []string
		for _, c := range common {
			if row[sIdx[c]] != other.vals[rIdx[c]] {
				fields = append(fields, c)
			}
		}
		if len(fields) > 0 {
			items = append(items, carryNewItem(s, key, k, CarryChanged, row, r.Columns, other.vals, fields))
		}
	}
	for jk, other := range rRows {
		if !seen[jk] {
			items = append(items, carryNewItem(r, key, other.key, CarryDeleted, nil, r.Columns, other.vals, nil))
		}
	}
	sortCarryItems(items)
	return items
}

// carryDiffWhole diffs a table with no usable key: a row is its own key, and repeated rows
// are counted so two identical rows and one read as one added row.
func carryDiffWhole(s, r *CarryTable, common []string, sIdx, rIdx map[string]int) []CarryItem {
	proj := func(row []string, idx map[string]int) string {
		var b strings.Builder
		for _, c := range common {
			b.WriteString(row[idx[c]])
			b.WriteByte(0)
		}
		return b.String()
	}
	type group struct{ rows [][]string }
	sg, rg := map[string]*group{}, map[string]*group{}
	var order []string
	for _, row := range s.Rows {
		p := proj(row, sIdx)
		if sg[p] == nil {
			sg[p] = &group{}
			order = append(order, p)
		}
		sg[p].rows = append(sg[p].rows, row)
	}
	for _, row := range r.Rows {
		p := proj(row, rIdx)
		if rg[p] == nil {
			rg[p] = &group{}
			if sg[p] == nil {
				order = append(order, p)
			}
		}
		rg[p].rows = append(rg[p].rows, row)
	}
	var items []CarryItem
	for _, p := range order {
		var ns, nr int
		if g := sg[p]; g != nil {
			ns = len(g.rows)
		}
		if g := rg[p]; g != nil {
			nr = len(g.rows)
		}
		for i := nr; i < ns; i++ {
			row := sg[p].rows[i]
			items = append(items, carryNewItem(s, nil, carryOccurrence(row, i), CarryAdded, row, nil, nil, nil))
		}
		for i := ns; i < nr; i++ {
			row := rg[p].rows[i]
			items = append(items, carryNewItem(r, nil, carryOccurrence(row, i), CarryDeleted, nil, r.Columns, row, nil))
		}
	}
	sortCarryItems(items)
	return items
}

// carryOccurrence keys the nth copy of a whole-row key apart from the first.
func carryOccurrence(row []string, n int) []string {
	if n == 0 {
		return row
	}
	return append(append([]string{}, row...), "#"+strconv.Itoa(n))
}

// carryNewItem builds an item. t is the table the row came from (saved for added and
// changed, restored for deleted); key is nil when the whole row is the key.
func carryNewItem(t *CarryTable, key, keyVals []string, op string, saved, restoredCols, restored, fields []string) CarryItem {
	it := CarryItem{
		Key:        CarryKey(t.Name, keyVals),
		Table:      t.Name,
		Op:         op,
		History:    CarryHistory(t.Name),
		Mirror:     CarryMirror(t.Name),
		KeyColumns: append([]string(nil), key...),
		Fields:     fields,
	}
	if saved != nil {
		it.SavedColumns = append([]string(nil), t.Columns...)
		it.Saved = saved
	}
	if restored != nil {
		it.RestoredColumns = append([]string(nil), restoredCols...)
		it.Restored = restored
	}
	row, cols := saved, t.Columns
	if row == nil {
		row, cols = restored, restoredCols
	}
	idx := carryIndex(cols)
	val := func(c string) string {
		if i, ok := idx[c]; ok && row[i] != CarryNull {
			return carryUnescape(row[i])
		}
		return ""
	}
	it.Kind = val("kind")
	switch {
	case len(key) == 1:
		it.RecordID = carryUnescape(keyVals[0])
	case len(key) > 1 && carryHasAll(key, []string{"id"}):
		it.RecordID = val("id")
	case len(key) > 1:
		parts := make([]string, len(keyVals))
		for i, v := range keyVals {
			parts[i] = carryUnescape(v)
		}
		it.RecordID = strings.Join(parts, "|")
	default:
		it.RecordID = val("id")
	}
	switch {
	case val("matter_id") != "":
		it.MatterID = val("matter_id")
	case it.Kind == "matter" || strings.HasSuffix(t.Name, ".matters"):
		it.MatterID = it.RecordID
	default:
		it.MatterID = carryBodyField(val, "matter_id", "MatterID")
	}
	if it.Kind == "wall" && strings.HasSuffix(t.Name, "practice_records") {
		it.WallUser = carryBodyField(val, "user_id", "UserID")
	}
	return it
}

// carryBodyField reads a string field of the row's JSON document column (body, data,
// doc, document or payload) under any of names. The practice and billing stores write
// their documents with Go's field names (MatterID); other tables use snake case.
func carryBodyField(val func(string) string, names ...string) string {
	for _, c := range []string{"body", "data", "doc", "document", "payload"} {
		v := val(c)
		if !strings.HasPrefix(strings.TrimSpace(v), "{") {
			continue
		}
		var doc map[string]json.RawMessage
		if json.Unmarshal([]byte(v), &doc) != nil {
			return ""
		}
		for _, n := range names {
			var s string
			if raw, ok := doc[n]; ok && json.Unmarshal(raw, &s) == nil && s != "" {
				return s
			}
		}
		return ""
	}
	return ""
}

func sortCarryItems(items []CarryItem) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].RecordID != items[j].RecordID {
			return items[i].RecordID < items[j].RecordID
		}
		return items[i].Key < items[j].Key
	})
}

// carryUnescape turns a COPY text field into its value (not for NULL).
func carryUnescape(v string) string {
	if !strings.Contains(v, `\`) {
		return v
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c != '\\' || i+1 == len(v) {
			b.WriteByte(c)
			continue
		}
		i++
		switch d := v[i]; d {
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'v':
			b.WriteByte('\v')
		case 'x':
			j := i + 1
			for j < len(v) && j < i+3 && strings.IndexByte("0123456789abcdefABCDEF", v[j]) >= 0 {
				j++
			}
			if n, err := strconv.ParseUint(v[i+1:j], 16, 8); err == nil && j > i+1 {
				b.WriteByte(byte(n))
				i = j - 1
			} else {
				b.WriteByte(d)
			}
		default:
			if d >= '0' && d <= '7' {
				j := i
				for j < len(v) && j < i+3 && v[j] >= '0' && v[j] <= '7' {
					j++
				}
				n, _ := strconv.ParseUint(v[i:j], 8, 8)
				b.WriteByte(byte(n))
				i = j - 1
			} else {
				b.WriteByte(d)
			}
		}
	}
	return b.String()
}
