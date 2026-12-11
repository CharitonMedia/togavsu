package supervisor

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// ParseDump reads the table data and primary keys out of a plain pg_dump, the form every
// backup holds. keep picks the schema-qualified tables to return; nil keeps every table.
//
// It reads COPY ... FROM stdin blocks and "ALTER TABLE [ONLY] t ADD CONSTRAINT c PRIMARY
// KEY (...)" and "... FOREIGN KEY (...) REFERENCES p(...)" statements, and each column's
// DEFAULT from CREATE TABLE and ALTER COLUMN statements, which CarryDiff reads through
// the table's Defaults. Everything else in the dump (functions, views, grants) is skipped,
// with quoting and dollar quoting followed, so a function body that holds the word COPY
// never reads as data. pg_dump leaves generated columns out of COPY, and so does
// PsqlCarry.Read, so both sides carry the same columns.
//
// ponytail: ceiling: the kept tables' rows are held in memory. See PONYTAIL-DEBT.md, carry-over ceiling 1. trigger: a collection uses more than a quarter of the supervisor's memory limit.
func ParseDump(r io.Reader, keep func(table string) bool) (CarryData, error) {
	data := CarryData{}
	keys := map[string][]string{}
	fks := map[string][]CarryForeignKey{}
	defaults := map[string]CarryDefaults{}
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
		case hasWordPrefix(s, "CREATE"):
			if name, defs, ok := parseCreateTable(s); ok {
				defaults[name] = defs
			}
		case hasWordPrefix(s, "ALTER"):
			if name, key, ok := parsePrimaryKey(s); ok {
				keys[name] = key
			} else if name, fk, ok := parseForeignKey(s); ok {
				fks[name] = append(fks[name], fk)
			} else if name, col, def, ok := parseColumnDefault(s); ok {
				if defaults[name] == nil {
					defaults[name] = CarryDefaults{}
				}
				defaults[name][col] = def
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
		for _, fk := range fks[name] {
			if carryHasAll(t.Columns, fk.Columns) {
				t.ForeignKeys = append(t.ForeignKeys, fk)
			}
		}
		t.Defaults = defaults[name]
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

// parseAddConstraint reads `ALTER TABLE [ONLY] t ADD [CONSTRAINT c] ` and returns the
// table and what follows.
func parseAddConstraint(s string) (string, string, bool) {
	rest := strings.TrimSpace(s[len("ALTER"):])
	if !hasWordPrefix(rest, "TABLE") {
		return "", "", false
	}
	rest = strings.TrimSpace(rest[len("TABLE"):])
	if hasWordPrefix(rest, "ONLY") {
		rest = strings.TrimSpace(rest[len("ONLY"):])
	}
	name, rest, err := readQualified(rest)
	if err != nil {
		return "", "", false
	}
	rest = strings.TrimSpace(rest)
	if !hasWordPrefix(rest, "ADD") {
		return "", "", false
	}
	rest = strings.TrimSpace(rest[len("ADD"):])
	if hasWordPrefix(rest, "CONSTRAINT") {
		rest = strings.TrimSpace(rest[len("CONSTRAINT"):])
		_, after, err := readIdent(rest)
		if err != nil {
			return "", "", false
		}
		rest = strings.TrimSpace(after)
	}
	return name, rest, true
}

// readWords consumes the given keywords in order, each a whole word.
func readWords(s string, words ...string) (string, bool) {
	for _, w := range words {
		if !hasWordPrefix(s, w) {
			return "", false
		}
		s = strings.TrimSpace(s[len(w):])
	}
	return s, true
}

// parsePrimaryKey reads `ALTER TABLE [ONLY] t ADD CONSTRAINT c PRIMARY KEY (a, b);`.
func parsePrimaryKey(s string) (string, []string, bool) {
	name, rest, ok := parseAddConstraint(s)
	if !ok {
		return "", nil, false
	}
	if rest, ok = readWords(rest, "PRIMARY", "KEY"); !ok {
		return "", nil, false
	}
	cols, _, err := readIdentList(rest)
	if err != nil || len(cols) == 0 {
		return "", nil, false
	}
	return name, cols, true
}

// CarryForeignKey is one foreign key of a dumped table: Columns of the table refer to
// RefColumns of RefTable (schema-qualified, unquoted).
type CarryForeignKey struct {
	Columns    []string
	RefTable   string
	RefColumns []string
}

// parseForeignKey reads `ALTER TABLE [ONLY] t ADD CONSTRAINT c FOREIGN KEY (a) REFERENCES
// s.p(id) ...;`, which pg_dump writes across two lines. A REFERENCES with no column list
// refers to the parent's primary key, which the dump gives elsewhere; such a key is left
// out (pg_dump always writes the list).
func parseForeignKey(s string) (string, CarryForeignKey, bool) {
	name, rest, ok := parseAddConstraint(s)
	if !ok {
		return "", CarryForeignKey{}, false
	}
	if rest, ok = readWords(rest, "FOREIGN", "KEY"); !ok {
		return "", CarryForeignKey{}, false
	}
	cols, rest, err := readIdentList(rest)
	if err != nil || len(cols) == 0 {
		return "", CarryForeignKey{}, false
	}
	if rest, ok = readWords(strings.TrimSpace(rest), "REFERENCES"); !ok {
		return "", CarryForeignKey{}, false
	}
	ref, rest, err := readQualified(rest)
	if err != nil {
		return "", CarryForeignKey{}, false
	}
	refCols, _, err := readIdentList(strings.TrimSpace(rest))
	if err != nil || len(refCols) != len(cols) {
		return "", CarryForeignKey{}, false
	}
	return name, CarryForeignKey{Columns: cols, RefTable: ref, RefColumns: refCols}, true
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

// carryDefault is a column's DEFAULT as the dump declares it.
type carryDefault struct {
	known bool   // false when the default is an expression, such as now() or nextval(...)
	null  bool   // the default is NULL, or the column has none
	val   string // the literal's value; booleans as COPY writes them, t or f
	num   bool   // val is a number, compared by value so 0 matches 0.00
}

// holds reports whether a COPY field is what the column holds anyway: its default, or
// NULL when the default is unknown.
func (d carryDefault) holds(v string) bool {
	switch {
	case !d.known:
		return v == CarryNull
	case d.null || v == CarryNull:
		return d.null && v == CarryNull
	}
	u := carryUnescape(v)
	if u == d.val {
		return true
	}
	if d.num {
		a, err1 := strconv.ParseFloat(u, 64)
		b, err2 := strconv.ParseFloat(d.val, 64)
		return err1 == nil && err2 == nil && a == b
	}
	return false
}

// CarryDefaults are a table's column defaults by column. A column missing from it has an
// unknown default.
type CarryDefaults map[string]carryDefault

// parseCreateTable reads the column defaults of `CREATE [UNLOGGED] TABLE t (col type
// [DEFAULT expr] [NOT NULL], ..., CONSTRAINT c CHECK (...))`. A column with no DEFAULT
// defaults to NULL.
func parseCreateTable(s string) (string, CarryDefaults, bool) {
	rest := strings.TrimSpace(s[len("CREATE"):])
	if hasWordPrefix(rest, "UNLOGGED") {
		rest = strings.TrimSpace(rest[len("UNLOGGED"):])
	}
	rest, ok := readWords(rest, "TABLE")
	if !ok {
		return "", nil, false
	}
	name, rest, err := readQualified(rest)
	if err != nil {
		return "", nil, false
	}
	parts, ok := carrySplitList(strings.TrimSpace(rest))
	if !ok {
		return "", nil, false
	}
	defs := CarryDefaults{}
	for _, p := range parts {
		if p == "" || hasWordPrefix(p, "CONSTRAINT") || hasWordPrefix(p, "CHECK") {
			continue
		}
		col, def, err := readIdent(p)
		if err != nil {
			continue
		}
		defs[col] = carryColumnDefault(def)
	}
	return name, defs, true
}

// carryColumnDefault reads the default from what follows a column's name in CREATE TABLE.
func carryColumnDefault(def string) carryDefault {
	if carryTopWord(def, "IDENTITY") >= 0 {
		return carryDefault{}
	}
	i := carryTopWord(def, "DEFAULT")
	if i < 0 {
		return carryDefault{known: true, null: true}
	}
	return carryReadDefault(def[i+len("DEFAULT"):])
}

// parseColumnDefault reads `ALTER TABLE [ONLY] t ALTER COLUMN c SET DEFAULT expr;`, which
// pg_dump writes for a serial column, and `... ALTER COLUMN c ADD GENERATED ... AS
// IDENTITY`, whose default comes from a sequence.
func parseColumnDefault(s string) (string, string, carryDefault, bool) {
	rest, ok := readWords(s, "ALTER", "TABLE")
	if !ok {
		return "", "", carryDefault{}, false
	}
	if hasWordPrefix(rest, "ONLY") {
		rest = strings.TrimSpace(rest[len("ONLY"):])
	}
	name, rest, err := readQualified(rest)
	if err != nil {
		return "", "", carryDefault{}, false
	}
	if rest, ok = readWords(strings.TrimSpace(rest), "ALTER"); !ok {
		return "", "", carryDefault{}, false
	}
	if hasWordPrefix(rest, "COLUMN") {
		rest = strings.TrimSpace(rest[len("COLUMN"):])
	}
	col, rest, err := readIdent(rest)
	if err != nil {
		return "", "", carryDefault{}, false
	}
	rest = strings.TrimSpace(rest)
	if expr, ok := readWords(rest, "SET", "DEFAULT"); ok {
		return name, col, carryReadDefault(expr), true
	}
	if hasWordPrefix(rest, "ADD") && carryTopWord(rest, "IDENTITY") >= 0 {
		return name, col, carryDefault{}, true
	}
	return "", "", carryDefault{}, false
}

// carryReadDefault reads a DEFAULT expression, up to a NOT NULL or CONSTRAINT after it.
// Only a literal is known: NULL, a number, true or false, or a quoted string, each with
// an optional ::type cast. Anything else, such as now(), is unknown.
func carryReadDefault(expr string) carryDefault {
	for _, w := range []string{"NOT", "CONSTRAINT"} {
		if i := carryTopWord(expr, w); i >= 0 {
			expr = expr[:i]
		}
	}
	e := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(expr), ";"))
	var d carryDefault
	var rest string
	switch {
	case e == "":
		return carryDefault{}
	case e[0] == '\'':
		val, after, ok := carryReadString(e)
		if !ok {
			return carryDefault{}
		}
		d, rest = carryDefault{known: true, val: val}, after
	case carryIsWord(e, "NULL"):
		d, rest = carryDefault{known: true, null: true}, e[len("NULL"):]
	case carryIsWord(e, "true"):
		d, rest = carryDefault{known: true, val: "t"}, e[len("true"):]
	case carryIsWord(e, "false"):
		d, rest = carryDefault{known: true, val: "f"}, e[len("false"):]
	default:
		n := carryNumberLen(e)
		if n == 0 {
			return carryDefault{}
		}
		d, rest = carryDefault{known: true, val: e[:n], num: true}, e[n:]
	}
	rest = strings.TrimSpace(rest)
	if rest == "" {
		return d
	}
	if !strings.HasPrefix(rest, "::") {
		return carryDefault{}
	}
	for _, c := range rest {
		if !(c == ':' || c == ' ' || c == '.' || c == '"' || c == '(' || c == ')' || c == '[' || c == ']' || c == ',' || c < 128 && identByte(byte(c))) {
			return carryDefault{}
		}
	}
	if !d.null && !d.num && carryNumericType(rest[strings.LastIndex(rest, "::")+2:]) {
		if _, err := strconv.ParseFloat(d.val, 64); err == nil {
			d.num = true
		}
	}
	return d
}

// carryReadString reads a quoted SQL string, where a doubled quote stands for one, and
// returns its value and what follows.
func carryReadString(s string) (string, string, bool) {
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		if s[i] != '\'' {
			b.WriteByte(s[i])
			continue
		}
		if i+1 < len(s) && s[i+1] == '\'' {
			b.WriteByte('\'')
			i++
			continue
		}
		return b.String(), s[i+1:], true
	}
	return "", "", false
}

// carryNumberLen is the length of the number s starts with, such as -1, 2.50 or 1e10.
func carryNumberLen(s string) int {
	i := 0
	if i < len(s) && s[i] == '-' {
		i++
	}
	digits := 0
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' || s[i] == '.') {
		if s[i] != '.' {
			digits++
		}
		i++
	}
	if digits == 0 {
		return 0
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		k := j
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
		}
		if k > j {
			i = k
		}
	}
	return i
}

// carryNumericType reports whether a cast's type is a number type.
func carryNumericType(typ string) bool {
	typ = strings.ToLower(strings.TrimSpace(typ))
	if i := strings.IndexAny(typ, " ("); i >= 0 {
		typ = typ[:i]
	}
	switch typ {
	case "smallint", "integer", "bigint", "int", "int2", "int4", "int8", "numeric", "decimal", "real", "double", "float4", "float8":
		return true
	}
	return false
}

// carryIsWord reports whether s starts with the keyword word as a whole word.
func carryIsWord(s, word string) bool {
	return strings.EqualFold(s, word) || hasWordPrefix(s, word)
}

// carryTopWord returns where the keyword word first stands outside quotes and
// parentheses in s, or -1.
func carryTopWord(s, word string) int {
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				if i+1 < len(s) && s[i+1] == quote {
					i++
				} else {
					quote = 0
				}
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case depth == 0 && (i == 0 || !identByte(s[i-1])) && carryIsWord(s[i:], word):
			return i
		}
	}
	return -1
}

// carrySplitList splits "(a, b(c, d), 'e,f')" at its top-level commas.
func carrySplitList(s string) ([]string, bool) {
	if !strings.HasPrefix(s, "(") {
		return nil, false
	}
	depth := 0
	var quote byte
	start := 1
	var parts []string
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				if i+1 < len(s) && s[i+1] == quote {
					i++
				} else {
					quote = 0
				}
			}
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			depth++
		case c == ')':
			depth--
			if depth == 0 {
				return append(parts, strings.TrimSpace(s[start:i])), true
			}
		case c == ',' && depth == 1:
			parts = append(parts, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	return nil, false
}

// CarryDiff compares the database staff left (saved, from the safety backup) with the one
// the restore loaded (restored, read live) and returns one item per row that differs:
// rows only in saved are added, rows only in restored are deleted, and rows in both whose
// values differ are changed. A table missing from saved yields nothing: a later version
// that dropped a table is not staff deleting its rows.
//
// Rows are matched on the saved table's primary key, or on the whole row when it has none
// (or the restored table lacks a key column). Values are compared on columns both tables
// have. A saved column the restored table lacks (the restore went back to a version
// before it) counts as changed only when its value is not the column's default, since
// the migration that added the column filled every row with that default; staff's work
// saved there is listed, and Detail marks it waiting for an update that adds the column.
// A table ParseDump read no CREATE TABLE for has no defaults to judge by, so its newer
// columns are not compared. An item carries its whole saved row. Items come back in a
// fixed order: by table, then key.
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
	carryRelate(items, saved, restored)
	return items
}

// CarrySavedWalls reads the matter walls out of the safety backup's data: every
// core.practice_records row of kind "wall" (the rows the core loads its walls from, one
// per user a wall lets in), by the matter its document names. A matter with any wall row
// is in the map, with the users its rows name, sorted, even when none names a user. It
// reads every matter's wall, not only those the items name, so the wall of the matter a
// record names now (matter_now, known only when the list is read) is there too. Nil when
// the data has no core.practice_records table to read walls from. A wall identical in
// both backups leaves no row in the diff; this is what keeps it.
func CarrySavedWalls(saved CarryData) map[string]CarrySavedWall {
	t := saved["core.practice_records"]
	if t == nil {
		return nil
	}
	users := map[string][]string{}
	for _, row := range t.Rows {
		val := carryRowVal(t.Columns, row)
		if val("kind") != "wall" {
			continue
		}
		m := carryBodyField(val, "matter_id", "MatterID")
		if m == "" {
			continue
		}
		users[m] = append(users[m], carryBodyField(val, "user_id", "UserID"))
	}
	out := make(map[string]CarrySavedWall, len(users))
	for m, us := range users {
		out[m] = CarrySavedWall{Users: append([]string{}, carryUniq(us)...)}
	}
	return out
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
	defs := s.Defaults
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
		for i, c := range s.Columns {
			if j, ok := rIdx[c]; ok {
				if row[i] != other.vals[j] {
					fields = append(fields, c)
				}
			} else if defs != nil && !defs[c].holds(row[i]) {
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
		// Copies records how many restored rows read the same as each item, on the
		// columns a live check matches it on (the restored table is the live one now):
		// an added row is matched on the columns both tables have, so every restored row
		// of its group counts; a deleted row on every restored column, so only the
		// restored rows equal to it in full count.
		for i := nr; i < ns; i++ {
			row := sg[p].rows[i]
			it := carryNewItem(s, nil, carryOccurrence(row, i), CarryAdded, row, nil, nil, nil)
			it.Copies = &CarryCopies{Restored: nr}
			items = append(items, it)
		}
		for i := ns; i < nr; i++ {
			row := rg[p].rows[i]
			same := 0
			for _, other := range rg[p].rows {
				if slices.Equal(other, row) {
					same++
				}
			}
			it := carryNewItem(r, nil, carryOccurrence(row, i), CarryDeleted, nil, r.Columns, row, nil)
			it.Copies = &CarryCopies{Restored: same}
			items = append(items, it)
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
	it.MatterID = carryRowMatter(t.Name, val, it.RecordID)
	if it.Kind == "wall" && strings.HasSuffix(t.Name, "practice_records") {
		it.WallUser = carryBodyField(val, "user_id", "UserID")
	}
	if path, ok := carryStoreHistory[t.Name][it.Kind]; ok {
		it.History = true
		if of := carryBodyPath(val, path...); of != "" {
			it.RecordID = of
		}
	}
	return it
}

// carryStoreHistory are the document kinds of the practice and billing stores that hold
// history about another record, by table and kind: the path in the row's JSON document
// to the id of the record each row describes. They are the store's own copies of the
// core.audit_log and core.events rows its writes append (practice's history page reads
// the audit copies, its timeline the event copies), so like those tables they are not
// listed and they come back with that record. Their RecordID is that record's id, in the
// form the record's own item has. Other kinds stay listed: a close record and a
// conflict run are work of their own, and billing keeps no audit kind of its own.
var carryStoreHistory = map[string]map[string][]string{
	"core.practice_records": {
		"audit": {"Entry", "EntityID"},
		"event": {"RecordID"},
	},
	"core.billing_records": {
		"event": {"RecordID"},
	},
}

// carryBodyPath reads a string at path in the row's JSON document column (the columns
// carryBodyField reads), following nested objects: {"Entry":{"EntityID":"r1"}} holds
// r1 at Entry, EntityID.
func carryBodyPath(val func(string) string, path ...string) string {
	for _, c := range []string{"body", "data", "doc", "document", "payload"} {
		v := val(c)
		if !strings.HasPrefix(strings.TrimSpace(v), "{") {
			continue
		}
		raw := json.RawMessage(v)
		for _, n := range path {
			var doc map[string]json.RawMessage
			if json.Unmarshal(raw, &doc) != nil {
				return ""
			}
			if raw = doc[n]; raw == nil {
				return ""
			}
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return ""
		}
		return s
	}
	return ""
}

// carryRowMatter is the matter a row names itself: its matter_id column, its own id when
// it is a matter (a matters table, or a document of kind matter), or a matter_id field of
// its JSON document. id is the row's record id.
func carryRowMatter(table string, val func(string) string, id string) string {
	switch {
	case val("matter_id") != "":
		return val("matter_id")
	case val("kind") == "matter" || strings.HasSuffix(table, ".matters"):
		return id
	default:
		return carryBodyField(val, "matter_id", "MatterID")
	}
}

// carryRowVal reads a column of a COPY row as its value; NULL and a missing column read "".
func carryRowVal(cols, row []string) func(string) string {
	idx := carryIndex(cols)
	return func(c string) string {
		if i, ok := idx[c]; ok && i < len(row) && row[i] != CarryNull {
			return carryUnescape(row[i])
		}
		return ""
	}
}

// carryLinks are the core's links from a matter-scoped child to its parent that the
// schema declares no foreign key for, by core table name without its schema: column to
// parent table, also in core. Each was read from the migrations; nothing is guessed from
// a column name.
var carryLinks = map[string][][2]string{
	// file_id has no foreign key (2201_file_share_links).
	"core_file_share_links": {{"file_id", "files"}},
	// file_id and version_id are set once the upload is published (0600_files_store).
	"file_uploads":   {{"file_id", "files"}},
	"storage_alerts": {{"file_id", "files"}},
	// A calendar event's copy in an outside calendar (2260_calendar_sync).
	"calendar_event_copies": {{"event_id", "calendar_events"}},
	"calendar_sync_deleted": {{"event_id", "calendar_events"}},
	// payment_plan_occurrences' foreign key is two columns (plan_id, processor); the plan
	// alone names the matter. invoice_id has no foreign key (2220_payment_plans).
	"payment_plan_occurrences": {{"plan_id", "payment_plans"}},
	"payment_plan_invoices":    {{"invoice_id", "invoices"}},
	// time_entry_id and expense_id have no foreign key (0001_core_schema).
	"invoice_lines": {{"time_entry_id", "time_entries"}, {"expense_id", "expenses"}},
}

// carryKindLinks are the core's links with no foreign key whose parent table depends on
// another column of the row, by core table name without its schema: column, the column
// that names the parent's kind, that kind, and the parent table, also in core. A storage
// location or a storage move item names a file version or a rendition by object_id and
// says which in object_kind (0600_files_store), so it belongs to that object's file and
// matter.
var carryKindLinks = map[string][][4]string{
	"file_object_locations": {
		{"object_id", "object_kind", "version", "file_versions"},
		{"object_id", "object_kind", "rendition", "file_renditions"},
	},
	"storage_move_items": {
		{"object_id", "object_kind", "version", "file_versions"},
		{"object_id", "object_kind", "rendition", "file_renditions"},
	},
}

// carryLink is one single-column link from a child column to a parent table's column.
// A link with whenCol set holds only for a row whose whenCol reads when.
type carryLink struct {
	col, parent, parentCol string
	whenCol, when          string
}

// holds reports whether the link applies to the row val reads.
func (l carryLink) holds(val func(string) string) bool {
	return l.whenCol == "" || val(l.whenCol) == l.when
}

// carryMatterGraph finds the matter a row belongs to through its parents: foreign keys the dump
// declares and carryLinks. Side 0 is the saved data, side 1 the restored data. Parent rows
// are indexed by the referenced column the first time a table is looked up.
type carryMatterGraph struct {
	sides [2]CarryData
	links map[string][]carryLink
	index map[carryGraphIndex]map[string][]string
	// subjects lists, per side, the tables a history row's subject is looked for in
	// (carrySubjectTables), once the first subject is looked up.
	subjects *[2][]string
}

type carryGraphIndex struct {
	side       int
	table, col string
}

func newCarryGraph(saved, restored CarryData) *carryMatterGraph {
	return &carryMatterGraph{sides: [2]CarryData{saved, restored}, links: map[string][]carryLink{}, index: map[carryGraphIndex]map[string][]string{}}
}

// linksOf returns the table's single-column links: its foreign keys in column order (the
// saved table's, else the restored table's), then carryLinks.
func (r *carryMatterGraph) linksOf(table string) []carryLink {
	if l, ok := r.links[table]; ok {
		return l
	}
	t := r.sides[0][table]
	if t == nil || len(t.ForeignKeys) == 0 {
		if rt := r.sides[1][table]; rt != nil && len(rt.ForeignKeys) > 0 {
			t = rt
		}
	}
	var out []carryLink
	if t != nil {
		out = carryLinksFor(table, t.Columns, t.ForeignKeys)
	} else {
		out = carryLinksFor(table, nil, nil)
	}
	r.links[table] = out
	return out
}

// parent returns the row of table whose col holds the raw value v, from side or else the
// other side, with its columns.
func (r *carryMatterGraph) parent(side int, table, col, v string) ([]string, []string) {
	for _, s := range []int{side, 1 - side} {
		if row, cols := r.rowOn(s, table, col, v); row != nil {
			return row, cols
		}
	}
	return nil, nil
}

// rowOn returns the first row of table on side alone whose col holds the raw value v,
// with its columns.
func (r *carryMatterGraph) rowOn(side int, table, col, v string) ([]string, []string) {
	t := r.sides[side][table]
	if t == nil {
		return nil, nil
	}
	k := carryGraphIndex{side, table, col}
	idx, ok := r.index[k]
	if !ok {
		idx = map[string][]string{}
		if ci, has := carryIndex(t.Columns)[col]; has {
			for _, row := range t.Rows {
				if ci < len(row) && row[ci] != CarryNull {
					if _, dup := idx[row[ci]]; !dup {
						idx[row[ci]] = row
					}
				}
			}
		}
		r.index[k] = idx
	}
	if row, ok := idx[v]; ok {
		return row, t.Columns
	}
	return nil, nil
}

// matters returns the matters a row reaches through its parents, first found first, with
// no repeats. A parent that names a matter itself adds that matter, and its parents are
// followed too, to any depth: a row can name a matter the admin may see and point at a
// file on a walled one. Such a parent is followed once the rows that name no matter
// have been, so the matters found first, which MatterID and MatterFrom show, are those
// the nearest rows lead to. A parent in a matters table is its own matter, so a link
// straight to a matter needs no row. seen keeps each parent to one visit, so a cycle
// ends.
func (r *carryMatterGraph) matters(side int, table string, cols, row []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(m string) {
		for _, o := range out {
			if o == m {
				return
			}
		}
		out = append(out, m)
	}
	type node struct {
		table     string
		cols, row []string
	}
	var later []node
	var walk func(table string, cols, row []string)
	walk = func(table string, cols, row []string) {
		val := carryRowVal(cols, row)
		idx := carryIndex(cols)
		for _, l := range r.linksOf(table) {
			i, ok := idx[l.col]
			if !ok || i >= len(row) || row[i] == CarryNull || row[i] == "" || !l.holds(val) {
				continue
			}
			if strings.HasSuffix(l.parent, ".matters") && l.parentCol == "id" {
				add(val(l.col))
				continue
			}
			sk := l.parent + "\x00" + l.parentCol + "\x00" + row[i]
			if seen[sk] {
				continue
			}
			seen[sk] = true
			prow, pcols := r.parent(side, l.parent, l.parentCol, row[i])
			if prow == nil {
				continue
			}
			pval := carryRowVal(pcols, prow)
			if m := carryRowMatter(l.parent, pval, pval("id")); m != "" {
				add(m)
				later = append(later, node{l.parent, pcols, prow})
				continue
			}
			walk(l.parent, pcols, prow)
		}
	}
	walk(table, cols, row)
	for len(later) > 0 {
		n := later[0]
		later = later[1:]
		walk(n.table, n.cols, n.row)
	}
	return out
}

// carryRelate fills in matters the rows name only through their parents, and the matter a
// changed row had before it moved. An item whose row names no matter takes the first
// matter its parents reach, from the side its row came from; a second matter it reaches
// (a link between files on two matters) goes in MatterFrom, so the walls of both apply.
// A changed item whose restored row reaches another matter than the saved row records
// that matter in MatterFrom. MatterID and MatterFrom hold two matters at most, for
// display; Matters holds every one: those the saved and the restored rows name and those
// their parents reach, on both sides, even when the row names a matter itself, so the
// walls of all of them apply.
func carryRelate(items []CarryItem, saved, restored CarryData) {
	r := newCarryGraph(saved, restored)
	for i := range items {
		it := &items[i]
		carryRelateShown(r, it)
		// Every matter, MatterID and MatterFrom first: each side's own matter, then
		// every matter its parents reach.
		all := []string{it.MatterID, it.MatterFrom}
		for side, s := range [][2][]string{{it.SavedColumns, it.Saved}, {it.RestoredColumns, it.Restored}} {
			cols, row := s[0], s[1]
			if row == nil {
				continue
			}
			all = append(all, carryRowMatter(it.Table, carryRowVal(cols, row), it.RecordID))
			all = append(all, r.matters(side, it.Table, cols, row)...)
		}
		// An audit log or timeline row is on the matters of the record it describes and
		// of that record's parents, read from the saved and the restored data, whether or
		// not that record changed (carryover_subject.go).
		if ms, found := r.subjectMatters(*it); found {
			it.SubjectFound = true
			all = append(all, ms...)
		}
		it.Matters = nil
		for _, m := range all {
			if m != "" && !slices.Contains(it.Matters, m) {
				it.Matters = append(it.Matters, m)
			}
		}
	}
}

// carryRelateShown fills in MatterID and MatterFrom, the two matters an item shows.
func carryRelateShown(r *carryMatterGraph, it *CarryItem) {
	if it.MatterID == "" {
		side, cols, row := 0, it.SavedColumns, it.Saved
		if row == nil {
			side, cols, row = 1, it.RestoredColumns, it.Restored
		}
		if ms := r.matters(side, it.Table, cols, row); len(ms) > 0 {
			it.MatterID = ms[0]
			if len(ms) > 1 {
				it.MatterFrom = ms[1]
			}
		}
	}
	if it.Op != CarryChanged || it.Restored == nil {
		return
	}
	val := carryRowVal(it.RestoredColumns, it.Restored)
	from := carryRowMatter(it.Table, val, it.RecordID)
	if from == "" {
		if ms := r.matters(1, it.Table, it.RestoredColumns, it.Restored); len(ms) > 0 {
			from = ms[0]
		}
	}
	if from != "" && from != it.MatterID {
		it.MatterFrom = from
	}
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
