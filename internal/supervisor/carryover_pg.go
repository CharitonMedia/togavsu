package supervisor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/ledgerseal"
)

// PsqlCarry is the live database side of carry-over, run through psql. URL is the core
// database with a role that can write every table (the admin URL pointed at the core
// database). Bin "" is "psql".
type PsqlCarry struct {
	Bin string
	URL string
}

var _ CarryDB = PsqlCarry{}

// carrySession is the session pg_dump sets up before it reads data, so COPY writes every
// value the way the dump did. TimeZone is left at the server default, as pg_dump leaves
// it. bytea_output is left at its default (hex), as pg_dump leaves it.
const carrySession = `SET client_encoding = 'UTF8';
SET DateStyle = ISO;
SET IntervalStyle = postgres;
SET extra_float_digits = 3;
SET standard_conforming_strings = on;
SET row_security = off;
SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
`

// carryCol is a live column. Identity is pg_attribute.attidentity ("a" always, "d" by
// default, "" none). Seq is the quoted name of the sequence the column owns, if any.
type carryCol struct {
	Name     string `json:"name"`
	Identity string `json:"identity"`
	Seq      string `json:"seq"`
}

type carryRelName struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

// carryRel is a live table as Apply needs it.
type carryRel struct {
	Schema  string         `json:"schema"`
	Name    string         `json:"name"`
	Kind    string         `json:"kind"`
	Columns []carryCol     `json:"columns"`
	Key     []string       `json:"key"`
	Refs    []carryRelName `json:"refs"`
}

func (r carryRel) full() string { return r.Schema + "." + r.Name }

func (r carryRel) quoted() string {
	return ledgerseal.QuoteIdent(r.Schema) + "." + ledgerseal.QuoteIdent(r.Name)
}

// only is the table with ONLY for an ordinary table, so rows of inheritance children
// are left alone, as pg_dump reads each table by itself. A partitioned table has no
// rows of its own and is read whole.
func (r carryRel) only() string {
	if r.Kind == "p" {
		return r.quoted()
	}
	return "ONLY " + r.quoted()
}

func (r carryRel) appendOnly() bool {
	if r.Schema != "core" {
		return false
	}
	for _, t := range ledgerseal.Tables {
		if t == r.Name {
			return true
		}
	}
	return false
}

func (r carryRel) columnNames() []string {
	out := make([]string, len(r.Columns))
	for i, c := range r.Columns {
		out[i] = c.Name
	}
	return out
}

func (r carryRel) column(name string) (carryCol, bool) {
	for _, c := range r.Columns {
		if c.Name == name {
			return c, true
		}
	}
	return carryCol{}, false
}

// carrySchemaSQL lists user tables as one JSON array. Generated columns are left out,
// as pg_dump leaves them out of COPY; dropped columns are gone.
const carrySchemaSQL = `SELECT coalesce(json_agg(t ORDER BY t.schema, t.name), '[]')
FROM (
  SELECT n.nspname AS schema, c.relname AS name, c.relkind::text AS kind,
    (SELECT coalesce(json_agg(json_build_object(
        'name', a.attname,
        'identity', a.attidentity::text,
        'seq', (SELECT quote_ident(sn.nspname) || '.' || quote_ident(s.relname)
                FROM pg_depend d
                JOIN pg_class s ON s.oid = d.objid AND s.relkind = 'S'
                JOIN pg_namespace sn ON sn.oid = s.relnamespace
                WHERE d.classid = 'pg_class'::regclass AND d.refclassid = 'pg_class'::regclass
                  AND d.refobjid = c.oid AND d.refobjsubid = a.attnum AND d.deptype IN ('a', 'i')
                LIMIT 1)
      ) ORDER BY a.attnum), '[]')
     FROM pg_attribute a
     WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = '') AS columns,
    (SELECT coalesce(json_agg(a.attname ORDER BY k.ord), '[]')
     FROM pg_constraint con
     CROSS JOIN LATERAL unnest(con.conkey) WITH ORDINALITY AS k(attnum, ord)
     JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
     WHERE con.conrelid = c.oid AND con.contype = 'p') AS key,
    (SELECT coalesce(json_agg(DISTINCT jsonb_build_object('schema', rn.nspname, 'name', rc.relname)), '[]')
     FROM pg_constraint f
     JOIN pg_class rc ON rc.oid = f.confrelid
     JOIN pg_namespace rn ON rn.oid = rc.relnamespace
     WHERE f.conrelid = c.oid AND f.contype = 'f') AS refs
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE c.relkind IN ('r', 'p')
    AND n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname NOT LIKE 'pg_toast%'
    AND n.nspname NOT LIKE 'pg_temp%'
) t;
`

func (p PsqlCarry) bin() string {
	if p.Bin == "" {
		return "psql"
	}
	return p.Bin
}

// run feeds script to one psql session and returns its output. Any error stops psql, so
// a transaction the script opened never commits. "-f -" reads the script from stdin and
// makes psql prefix each error with its line, which Apply maps back to a table.
func (p PsqlCarry) run(ctx context.Context, script string) (string, string, error) {
	if p.URL == "" {
		return "", "", fmt.Errorf("carry-over database URL: %w", ErrBadRequest)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, p.bin(), "-X", "-q", "--no-align", "--tuples-only", "-v", "ON_ERROR_STOP=1", "-f", "-", "--dbname", p.URL)
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (p PsqlCarry) rels(ctx context.Context) (map[string]carryRel, error) {
	out, stderr, err := p.run(ctx, carrySession+carrySchemaSQL)
	if err != nil {
		return nil, fmt.Errorf("carry-over schema: psql: %w: %s", err, carryPsqlError(stderr))
	}
	var list []carryRel
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &list); err != nil {
		return nil, fmt.Errorf("carry-over schema: %w", err)
	}
	rels := make(map[string]carryRel, len(list))
	for _, r := range list {
		rels[r.full()] = r
	}
	return rels, nil
}

// Schema returns every user table's columns and primary key.
func (p PsqlCarry) Schema(ctx context.Context) (map[string]CarryLiveTable, error) {
	rels, err := p.rels(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]CarryLiveTable, len(rels))
	for name, r := range rels {
		out[name] = CarryLiveTable{Columns: r.columnNames(), Key: append([]string{}, r.Key...), AppendOnly: r.appendOnly()}
	}
	return out, nil
}

func carryMarker() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "carry-" + hex.EncodeToString(b), nil
}

// carryCopyOut is the COPY that writes a table's rows as pg_dump does.
func carryCopyOut(r carryRel) string {
	return "COPY (SELECT " + carryColumnList(r.columnNames(), "") + " FROM " + r.only() + ") TO STDOUT;\n"
}

// carryColumnList quotes names and joins them, each prefixed with alias when set.
func carryColumnList(cols []string, alias string) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		if alias != "" {
			parts[i] = alias + "." + ledgerseal.QuoteIdent(c)
		} else {
			parts[i] = ledgerseal.QuoteIdent(c)
		}
	}
	return strings.Join(parts, ", ")
}

// carrySplit splits psql output into the blocks between marker lines. Every line in a
// block is kept, empty ones included: a one-column row holding an empty string is an empty line.
func carrySplit(out, marker string, n int) ([][]string, error) {
	lines := strings.Split(out, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	blocks := make([][]string, n)
	cur := -1
	done := false
	for _, line := range lines {
		if done {
			return nil, fmt.Errorf("carry-over read: output after the end marker")
		}
		if rest, ok := strings.CutPrefix(line, marker+" "); ok {
			if rest == "end" {
				done = true
				continue
			}
			i, err := strconv.Atoi(rest)
			if err != nil || i < 0 || i >= n {
				return nil, fmt.Errorf("carry-over read: bad marker %q", rest)
			}
			cur = i
			continue
		}
		if cur < 0 {
			return nil, fmt.Errorf("carry-over read: output before the first marker")
		}
		blocks[cur] = append(blocks[cur], line)
	}
	if !done {
		return nil, fmt.Errorf("carry-over read: output ended early")
	}
	return blocks, nil
}

// carryFields splits a COPY text line into n raw fields.
func carryFields(line string, n int) ([]string, error) {
	if n == 0 {
		if line != "" {
			return nil, fmt.Errorf("carry-over read: row %q for a table with no columns", line)
		}
		return []string{}, nil
	}
	f := strings.Split(line, "\t")
	if len(f) != n {
		return nil, fmt.Errorf("carry-over read: row has %d fields, want %d", len(f), n)
	}
	return f, nil
}

// Read returns the live rows of each named table that exists, in COPY text form, with
// pg_dump's session settings.
func (p PsqlCarry) Read(ctx context.Context, tables []string) (CarryData, error) {
	rels, err := p.rels(ctx)
	if err != nil {
		return nil, err
	}
	return p.read(ctx, rels, tables)
}

func (p PsqlCarry) read(ctx context.Context, rels map[string]carryRel, tables []string) (CarryData, error) {
	var want []carryRel
	seen := map[string]bool{}
	for _, name := range tables {
		r, ok := rels[name]
		if !ok || seen[name] {
			continue
		}
		seen[name] = true
		want = append(want, r)
	}
	data := CarryData{}
	if len(want) == 0 {
		return data, nil
	}
	marker, err := carryMarker()
	if err != nil {
		return nil, err
	}
	var s strings.Builder
	s.WriteString(carrySession)
	s.WriteString("BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;\n")
	for i, r := range want {
		fmt.Fprintf(&s, "\\echo %s %d\n", marker, i)
		s.WriteString(carryCopyOut(r))
	}
	fmt.Fprintf(&s, "\\echo %s end\n", marker)
	s.WriteString("COMMIT;\n")
	out, stderr, err := p.run(ctx, s.String())
	if err != nil {
		return nil, fmt.Errorf("carry-over read: psql: %w: %s", err, carryPsqlError(stderr))
	}
	blocks, err := carrySplit(out, marker, len(want))
	if err != nil {
		return nil, err
	}
	for i, r := range want {
		cols := r.columnNames()
		t := &CarryTable{Name: r.full(), Columns: cols, Key: append([]string{}, r.Key...), Rows: make([][]string, 0, len(blocks[i]))}
		for _, line := range blocks[i] {
			f, err := carryFields(line, len(cols))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", r.full(), err)
			}
			t.Rows = append(t.Rows, f)
		}
		data[r.full()] = t
	}
	return data, nil
}

// carryRowOf is the item's row as the restore loaded it when it has one, else as staff
// saved it.
func carryRowOf(it CarryItem) ([]string, []string) {
	if len(it.RestoredColumns) > 0 {
		return it.RestoredColumns, it.Restored
	}
	return it.SavedColumns, it.Saved
}

func carryIndex(cols []string) map[string]int {
	m := make(map[string]int, len(cols))
	for i, c := range cols {
		m[c] = i
	}
	return m
}

// carryCheckField refuses a raw field that would break a COPY data line.
func carryCheckField(v string) error {
	if strings.ContainsAny(v, "\t\n\r") {
		return fmt.Errorf("field holds a raw tab or line break: %w", ErrBadRequest)
	}
	return nil
}

func carryLine(fields []string) (string, error) {
	for _, f := range fields {
		if err := carryCheckField(f); err != nil {
			return "", err
		}
	}
	line := strings.Join(fields, "\t")
	if line == `\.` {
		return "", fmt.Errorf("row reads as the end of COPY data: %w", ErrBadRequest)
	}
	return line + "\n", nil
}

// carryTempName is a name for an extra temp table column that no live column has.
func carryTempName(cols []string, base string) string {
	used := map[string]bool{}
	for _, c := range cols {
		used[c] = true
	}
	name := base
	for used[name] {
		name += "_"
	}
	return name
}

// Rows returns the live row for each item's key, in the item's RestoredColumns order
// when it has them, else SavedColumns. A column the live table lacks reads as \N.
func (p PsqlCarry) Rows(ctx context.Context, items []CarryItem) (map[string][]string, error) {
	out := map[string][]string{}
	if len(items) == 0 {
		return out, nil
	}
	rels, err := p.rels(ctx)
	if err != nil {
		return nil, err
	}
	plan, err := buildCarryRows(rels, items)
	if err != nil {
		return nil, err
	}
	// Whole-row items: read the table and compare raw fields.
	if len(plan.whole) > 0 {
		var names []string
		for name := range plan.whole {
			names = append(names, name)
		}
		sort.Strings(names)
		data, err := p.read(ctx, rels, names)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			t := data[name]
			if t == nil {
				continue
			}
			live := carryIndex(t.Columns)
			for _, it := range plan.whole[name] {
				cols, row := carryRowOf(it)
				for _, lr := range t.Rows {
					if carryWholeMatch(cols, row, live, lr) {
						out[it.Key] = carryProject(cols, live, lr)
						break
					}
				}
			}
		}
	}
	if len(plan.groups) == 0 {
		return out, nil
	}
	stdout, stderr, err := p.run(ctx, plan.script)
	if err != nil {
		return nil, fmt.Errorf("carry-over rows: psql: %w: %s", err, carryPsqlError(stderr))
	}
	blocks, err := carrySplit(stdout, plan.marker, len(plan.groups))
	if err != nil {
		return nil, err
	}
	for gi, g := range plan.groups {
		live := carryIndex(g.rel.columnNames())
		for _, line := range blocks[gi] {
			f, err := carryFields(line, len(g.rel.Columns)+1)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", g.rel.full(), err)
			}
			i, err := strconv.Atoi(f[0])
			if err != nil || i < 0 || i >= len(g.items) {
				return nil, fmt.Errorf("%s: bad row index %q", g.rel.full(), f[0])
			}
			it := g.items[i]
			cols, _ := carryRowOf(it)
			out[it.Key] = carryProject(cols, live, f[1:])
		}
	}
	return out, nil
}

// carryWholeMatch reports whether a live row equals the item's row on every column both
// have.
func carryWholeMatch(cols, row []string, live map[string]int, lr []string) bool {
	shared := 0
	for i, c := range cols {
		j, ok := live[c]
		if !ok {
			continue
		}
		if i >= len(row) || lr[j] != row[i] {
			return false
		}
		shared++
	}
	return shared > 0
}

// carryProject is a live row in cols order, \N for a column the live table lacks.
func carryProject(cols []string, live map[string]int, lr []string) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		if j, ok := live[c]; ok {
			out[i] = lr[j]
		} else {
			out[i] = CarryNull
		}
	}
	return out
}

type carryRowsGroup struct {
	rel   carryRel
	key   []string
	items []CarryItem
}

type carryRowsPlan struct {
	script string
	marker string
	groups []carryRowsGroup
	whole  map[string][]CarryItem
}

// buildCarryRows builds the read of keyed items: per table and key, a temp table of the
// keys loaded by COPY and a join that writes each live row with the item's index. It runs
// in a transaction that rolls back.
func buildCarryRows(rels map[string]carryRel, items []CarryItem) (carryRowsPlan, error) {
	plan := carryRowsPlan{whole: map[string][]CarryItem{}}
	marker, err := carryMarker()
	if err != nil {
		return plan, err
	}
	plan.marker = marker
	index := map[string]int{}
	for _, it := range items {
		r, ok := rels[it.Table]
		if !ok {
			continue
		}
		if len(it.KeyColumns) == 0 {
			plan.whole[it.Table] = append(plan.whole[it.Table], it)
			continue
		}
		missing := false
		for _, k := range it.KeyColumns {
			if _, ok := r.column(k); !ok {
				missing = true
			}
		}
		if missing {
			// The live table has no such key column, so no live row holds this key.
			continue
		}
		sig := it.Table + "\x00" + strings.Join(it.KeyColumns, "\x00")
		gi, ok := index[sig]
		if !ok {
			gi = len(plan.groups)
			index[sig] = gi
			plan.groups = append(plan.groups, carryRowsGroup{rel: r, key: it.KeyColumns})
		}
		plan.groups[gi].items = append(plan.groups[gi].items, it)
	}
	var s strings.Builder
	s.WriteString(carrySession)
	s.WriteString("BEGIN;\n")
	for gi, g := range plan.groups {
		cols := g.rel.columnNames()
		idx := carryTempName(cols, "carry_item")
		tmp := fmt.Sprintf("carry_rows_%d", gi)
		fmt.Fprintf(&s, "CREATE TEMP TABLE %s ON COMMIT DROP AS SELECT 0::integer AS %s, %s FROM %s WITH NO DATA;\n",
			tmp, ledgerseal.QuoteIdent(idx), carryColumnList(g.key, ""), g.rel.quoted())
		fmt.Fprintf(&s, "COPY pg_temp.%s (%s, %s) FROM STDIN;\n", tmp, ledgerseal.QuoteIdent(idx), carryColumnList(g.key, ""))
		for i, it := range g.items {
			cols, row := carryRowOf(it)
			at := carryIndex(cols)
			fields := []string{strconv.Itoa(i)}
			for _, k := range g.key {
				j, ok := at[k]
				if !ok || j >= len(row) {
					return plan, fmt.Errorf("carry-over rows: %s item %s lacks key column %s: %w", it.Table, it.Key, k, ErrBadRequest)
				}
				fields = append(fields, row[j])
			}
			line, err := carryLine(fields)
			if err != nil {
				return plan, fmt.Errorf("carry-over rows: %s item %s: %w", it.Table, it.Key, err)
			}
			s.WriteString(line)
		}
		s.WriteString("\\.\n")
		var on []string
		for _, k := range g.key {
			q := ledgerseal.QuoteIdent(k)
			on = append(on, "carry_t."+q+" = carry_d."+q)
		}
		fmt.Fprintf(&s, "\\echo %s %d\n", marker, gi)
		fmt.Fprintf(&s, "COPY (SELECT carry_d.%s, %s FROM %s AS carry_t JOIN pg_temp.%s AS carry_d ON %s) TO STDOUT;\n",
			ledgerseal.QuoteIdent(idx), carryColumnList(cols, "carry_t"), g.rel.only(), tmp, strings.Join(on, " AND "))
	}
	fmt.Fprintf(&s, "\\echo %s end\n", marker)
	s.WriteString("ROLLBACK;\n")
	plan.script = s.String()
	return plan, nil
}

// carryScript writes a psql script and remembers which table each line belongs to.
type carryScript struct {
	b     strings.Builder
	line  int
	marks []carryMark
}

type carryMark struct {
	line  int
	table string
}

func (s *carryScript) add(text string) {
	s.b.WriteString(text)
	s.line += strings.Count(text, "\n")
}

func (s *carryScript) mark(table string) {
	s.marks = append(s.marks, carryMark{line: s.line + 1, table: table})
}

// tableAt is the table whose statements hold psql's line n.
func (s *carryScript) tableAt(n int) string {
	table := ""
	for _, m := range s.marks {
		if m.line <= n {
			table = m.table
		}
	}
	return table
}

type carryApplyPlan struct {
	script *carryScript
	// copies are the item keys loaded into each temp table, in data line order.
	copies map[string][]string
}

type carryWriteGroup struct {
	cols  []string // written columns, in saved order
	items []CarryItem
	op    string // "upsert" or "delete"
	key   []string
}

// buildCarryApply checks the items against the live tables and builds the one
// transaction that writes them. Nothing runs when it returns an error.
func buildCarryApply(rels map[string]carryRel, items []CarryItem) (carryApplyPlan, error) {
	plan := carryApplyPlan{script: &carryScript{}, copies: map[string][]string{}}
	type tableWork struct {
		rel     carryRel
		upserts []*carryWriteGroup
		deletes []*carryWriteGroup
		index   map[string]*carryWriteGroup
	}
	work := map[string]*tableWork{}
	for _, it := range items {
		r, ok := rels[it.Table]
		if !ok {
			return plan, fmt.Errorf("carry-over apply: item %s: table %s is not in the live database: %w", it.Key, it.Table, ErrBadRequest)
		}
		tw := work[it.Table]
		if tw == nil {
			tw = &tableWork{rel: r, index: map[string]*carryWriteGroup{}}
			work[it.Table] = tw
		}
		fail := func(format string, args ...any) error {
			return fmt.Errorf("carry-over apply: %s item %s: "+format+": %w", append([]any{it.Table, it.Key}, append(args, ErrBadRequest)...)...)
		}
		if r.appendOnly() && it.Op != CarryAdded {
			return plan, fail("%s row of an append-only table", it.Op)
		}
		switch it.Op {
		case CarryAdded, CarryChanged:
			if len(it.Saved) != len(it.SavedColumns) || len(it.SavedColumns) == 0 {
				return plan, fail("saved row has %d fields for %d columns", len(it.Saved), len(it.SavedColumns))
			}
			var cols []string
			for i, c := range it.SavedColumns {
				if _, ok := r.column(c); ok {
					cols = append(cols, c)
				} else if it.Saved[i] != CarryNull {
					return plan, fail("column %s holds a value and is not in the live table", c)
				}
			}
			if len(cols) == 0 {
				return plan, fail("no saved column is in the live table")
			}
			if len(r.Key) > 0 {
				have := carryIndex(cols)
				for _, k := range r.Key {
					if _, ok := have[k]; !ok {
						return plan, fail("saved row lacks key column %s", k)
					}
				}
			} else if it.Op == CarryChanged && !r.appendOnly() {
				return plan, fail("changed row of a table with no primary key")
			}
			sig := "u\x00" + it.Op + "\x00" + strings.Join(cols, "\x00")
			if r.appendOnly() || len(r.Key) > 0 {
				// Added and changed rows share one upsert.
				sig = "u\x00\x00" + strings.Join(cols, "\x00")
			}
			g := tw.index[sig]
			if g == nil {
				g = &carryWriteGroup{cols: cols, op: "upsert"}
				tw.index[sig] = g
				tw.upserts = append(tw.upserts, g)
			}
			g.items = append(g.items, it)
		case CarryDeleted:
			if len(it.Restored) != len(it.RestoredColumns) || len(it.RestoredColumns) == 0 {
				return plan, fail("restored row has %d fields for %d columns", len(it.Restored), len(it.RestoredColumns))
			}
			var key []string
			if len(it.KeyColumns) > 0 {
				have := carryIndex(it.RestoredColumns)
				for _, k := range it.KeyColumns {
					if _, ok := r.column(k); !ok {
						return plan, fail("key column %s is not in the live table", k)
					}
					if _, ok := have[k]; !ok {
						return plan, fail("restored row lacks key column %s", k)
					}
				}
				key = it.KeyColumns
			} else {
				for _, c := range it.RestoredColumns {
					if _, ok := r.column(c); ok {
						key = append(key, c)
					}
				}
				if len(key) == 0 {
					return plan, fail("no restored column is in the live table")
				}
			}
			whole := "k"
			if len(it.KeyColumns) == 0 {
				whole = "w"
			}
			sig := "d\x00" + whole + "\x00" + strings.Join(key, "\x00")
			g := tw.index[sig]
			if g == nil {
				g = &carryWriteGroup{op: "delete", key: key, cols: nil}
				if len(it.KeyColumns) == 0 {
					g.cols = key // whole-row match on these columns
				}
				tw.index[sig] = g
				tw.deletes = append(tw.deletes, g)
			}
			g.items = append(g.items, it)
		default:
			return plan, fail("unknown op %q", it.Op)
		}
	}
	var names []string
	for name := range work {
		names = append(names, name)
	}
	order := carryTopo(rels, names)
	s := plan.script
	s.add(carrySession)
	s.add("BEGIN;\n")
	n := 0
	temp := func(keys []CarryItem) string {
		name := fmt.Sprintf("carry_%d", n)
		n++
		for _, it := range keys {
			plan.copies[name] = append(plan.copies[name], it.Key)
		}
		return name
	}
	// Writes go parents first, so an added child finds its parent.
	for _, name := range order {
		tw := work[name]
		for _, g := range tw.upserts {
			s.mark(name)
			if err := carryUpsert(s, tw.rel, g, temp(g.items)); err != nil {
				return plan, err
			}
		}
	}
	// Deletes go children first, so a parent is deleted after the rows that point at it.
	for i := len(order) - 1; i >= 0; i-- {
		tw := work[order[i]]
		for _, g := range tw.deletes {
			s.mark(order[i])
			if err := carryDelete(s, tw.rel, g, temp(g.items)); err != nil {
				return plan, err
			}
		}
	}
	// A restore puts sequences back to the backup's values. Move each sequence a written
	// column owns past the rows written, so the core's next id does not collide.
	for _, name := range order {
		tw := work[name]
		if len(tw.upserts) == 0 {
			continue
		}
		done := map[string]bool{}
		for _, g := range tw.upserts {
			for _, c := range g.cols {
				col, _ := tw.rel.column(c)
				if col.Seq == "" || done[c] {
					continue
				}
				done[c] = true
				s.mark(name)
				s.add(fmt.Sprintf("SELECT setval(%s::regclass, carry_m.m) FROM (SELECT max(%s) AS m FROM %s) AS carry_m, %s AS carry_s WHERE carry_m.m > carry_s.last_value OR (carry_m.m = carry_s.last_value AND NOT carry_s.is_called);\n",
					carryLiteral(col.Seq), ledgerseal.QuoteIdent(c), tw.rel.quoted(), col.Seq))
			}
		}
	}
	s.mark("")
	s.add("COMMIT;\n")
	return plan, nil
}

// carryTakenMessage is the fixed text the apply script raises when an append-only row
// it carries was kept out by a different row holding the same unique values.
const carryTakenMessage = "carry-over row taken by a later row"

func carryLiteral(v string) string {
	return "'" + strings.ReplaceAll(v, "'", "''") + "'"
}

func carryUpsert(s *carryScript, r carryRel, g *carryWriteGroup, tmp string) error {
	list := carryColumnList(g.cols, "")
	s.add(fmt.Sprintf("CREATE TEMP TABLE %s ON COMMIT DROP AS SELECT %s FROM %s WITH NO DATA;\n", tmp, list, r.quoted()))
	s.add(fmt.Sprintf("COPY pg_temp.%s (%s) FROM STDIN;\n", tmp, list))
	for _, it := range g.items {
		at := carryIndex(it.SavedColumns)
		fields := make([]string, len(g.cols))
		for i, c := range g.cols {
			fields[i] = it.Saved[at[c]]
		}
		line, err := carryLine(fields)
		if err != nil {
			return fmt.Errorf("carry-over apply: %s item %s: %w", it.Table, it.Key, err)
		}
		s.add(line)
	}
	s.add("\\.\n")
	override := ""
	for _, c := range g.cols {
		if col, _ := r.column(c); col.Identity == "a" {
			override = " OVERRIDING SYSTEM VALUE"
		}
	}
	stmt := fmt.Sprintf("INSERT INTO %s (%s)%s SELECT %s FROM pg_temp.%s", r.quoted(), list, override, list, tmp)
	switch {
	case r.appendOnly():
		stmt += " ON CONFLICT DO NOTHING"
	case len(r.Key) > 0:
		inKey := carryIndex(r.Key)
		var set []string
		for _, c := range g.cols {
			col, _ := r.column(c)
			if _, ok := inKey[c]; ok || col.Identity == "a" {
				// An always-identity column can only be set to DEFAULT on update.
				continue
			}
			q := ledgerseal.QuoteIdent(c)
			set = append(set, q+" = EXCLUDED."+q)
		}
		stmt += " ON CONFLICT (" + carryColumnList(r.Key, "") + ")"
		if len(set) == 0 {
			stmt += " DO NOTHING"
		} else {
			stmt += " DO UPDATE SET " + strings.Join(set, ", ")
		}
	}
	s.add(stmt + ";\n")
	if r.appendOnly() {
		// ON CONFLICT DO NOTHING keeps a row already there, but a row staff saved after
		// the restore can hold the same unique values (a file's version number) and differ.
		// Then the carried row was never written, so the job stops and writes nothing.
		var same []string
		for _, c := range g.cols {
			q := ledgerseal.QuoteIdent(c)
			same = append(same, "carry_r."+q+"::text IS NOT DISTINCT FROM carry_t."+q+"::text")
		}
		s.add(fmt.Sprintf("DO $carry$ BEGIN IF EXISTS (SELECT 1 FROM pg_temp.%s AS carry_t WHERE NOT EXISTS (SELECT 1 FROM %s AS carry_r WHERE %s)) THEN RAISE EXCEPTION USING ERRCODE = 'P0001', MESSAGE = '%s'; END IF; END $carry$;\n",
			tmp, r.only(), strings.Join(same, " AND "), carryTakenMessage))
	}
	// The billing store fills its report projections (billing_unbilled, billing_aging) and
	// its search columns when it writes a record, and at start for every row whose indexed
	// is 0. A row written here went round the store, so it is marked for that refill.
	if col, ok := r.column("indexed"); ok && r.Name == "billing_records" && col.Identity == "" && len(r.Key) > 0 {
		var on []string
		for _, k := range r.Key {
			q := ledgerseal.QuoteIdent(k)
			on = append(on, "carry_t."+q+" = carry_w."+q)
		}
		s.add(fmt.Sprintf("UPDATE %s AS carry_t SET indexed = 0 FROM pg_temp.%s AS carry_w WHERE %s;\n", r.quoted(), tmp, strings.Join(on, " AND ")))
	}
	return nil
}

func carryDelete(s *carryScript, r carryRel, g *carryWriteGroup, tmp string) error {
	whole := g.cols != nil
	cols := g.key
	extra := []string{}
	idx := ""
	if whole {
		idx = carryTempName(r.columnNames(), "carry_item")
		extra = append(extra, idx)
	}
	all := append(append([]string{}, extra...), cols...)
	if whole {
		s.add(fmt.Sprintf("CREATE TEMP TABLE %s ON COMMIT DROP AS SELECT 0::integer AS %s, %s FROM %s WITH NO DATA;\n",
			tmp, ledgerseal.QuoteIdent(idx), carryColumnList(cols, ""), r.quoted()))
	} else {
		s.add(fmt.Sprintf("CREATE TEMP TABLE %s ON COMMIT DROP AS SELECT %s FROM %s WITH NO DATA;\n", tmp, carryColumnList(cols, ""), r.quoted()))
	}
	s.add(fmt.Sprintf("COPY pg_temp.%s (%s) FROM STDIN;\n", tmp, carryColumnList(all, "")))
	for i, it := range g.items {
		at := carryIndex(it.RestoredColumns)
		var fields []string
		if whole {
			fields = append(fields, strconv.Itoa(i))
		}
		for _, c := range cols {
			fields = append(fields, it.Restored[at[c]])
		}
		line, err := carryLine(fields)
		if err != nil {
			return fmt.Errorf("carry-over apply: %s item %s: %w", it.Table, it.Key, err)
		}
		s.add(line)
	}
	s.add("\\.\n")
	if !whole {
		// Primary key columns are never NULL, so = matches and can use the key's index.
		cmp := " = "
		if strings.Join(cols, "\x00") != strings.Join(r.Key, "\x00") {
			cmp = " IS NOT DISTINCT FROM "
		}
		var on []string
		for _, c := range cols {
			q := ledgerseal.QuoteIdent(c)
			on = append(on, "carry_t."+q+cmp+"carry_d."+q)
		}
		s.add(fmt.Sprintf("DELETE FROM %s AS carry_t USING pg_temp.%s AS carry_d WHERE %s;\n", r.only(), tmp, strings.Join(on, " AND ")))
		return nil
	}
	// No key: delete one matching row per item, one statement each, so two equal items
	// delete two equal rows. Values are compared as text, which works for every type.
	var on []string
	for _, c := range cols {
		q := ledgerseal.QuoteIdent(c)
		on = append(on, "carry_s."+q+"::text IS NOT DISTINCT FROM carry_d."+q+"::text")
	}
	for i := range g.items {
		s.add(fmt.Sprintf("DELETE FROM %s AS carry_t WHERE (carry_t.tableoid, carry_t.ctid) = (SELECT carry_s.tableoid, carry_s.ctid FROM %s AS carry_s, pg_temp.%s AS carry_d WHERE carry_d.%s = %d AND %s LIMIT 1);\n",
			r.only(), r.only(), tmp, ledgerseal.QuoteIdent(idx), i, strings.Join(on, " AND ")))
	}
	return nil
}

// carryTopo orders tables parents first along the live foreign keys among them. Tables
// in a cycle follow in name order.
func carryTopo(rels map[string]carryRel, names []string) []string {
	sort.Strings(names)
	in := map[string]bool{}
	for _, n := range names {
		in[n] = true
	}
	parents := map[string]map[string]bool{}
	children := map[string][]string{}
	for _, n := range names {
		parents[n] = map[string]bool{}
		for _, ref := range rels[n].Refs {
			p := ref.Schema + "." + ref.Name
			if p == n || !in[p] || parents[n][p] {
				continue
			}
			parents[n][p] = true
			children[p] = append(children[p], n)
		}
	}
	var out []string
	placed := map[string]bool{}
	for len(out) < len(names) {
		progressed := false
		for _, n := range names {
			if placed[n] {
				continue
			}
			ready := true
			for p := range parents[n] {
				if !placed[p] {
					ready = false
					break
				}
			}
			if ready {
				placed[n] = true
				out = append(out, n)
				progressed = true
			}
		}
		if !progressed {
			// A cycle: place the rest by name.
			for _, n := range names {
				if !placed[n] {
					placed[n] = true
					out = append(out, n)
				}
			}
		}
	}
	return out
}

var (
	carryErrState = regexp.MustCompile(`(?m)ERROR:\s+(?:([0-9A-Z]{5}):\s+)?(.*)$`)
	carryErrName  = regexp.MustCompile(`violates (unique|foreign key|check|not-null|exclusion) constraint "([A-Za-z0-9_.]+)"`)
	carryErrLine  = regexp.MustCompile(`psql:<stdin>:(\d+): ERROR`)
	carryErrCopy  = regexp.MustCompile(`COPY (carry_\d+), line (\d+)`)
)

// carryCommitTable records, in the same transaction as the rows, each job whose write
// committed, so a supervisor restarted mid-job reads whether it did instead of guessing
// from the live rows. It is never carried over.
const carryCommitTable = "core.togavsu_carry_commit"

// Apply writes the items in one transaction, with job's row in carryCommitTable. Any
// error rolls the whole transaction back; the error names the table, and the item when
// psql's report shows it.
func (p PsqlCarry) Apply(ctx context.Context, job string, items []CarryItem) error {
	if len(items) == 0 {
		return nil
	}
	if job == "" {
		return fmt.Errorf("carry-over apply: no job id: %w", ErrBadRequest)
	}
	rels, err := p.rels(ctx)
	if err != nil {
		return err
	}
	plan, err := buildCarryApply(rels, items)
	if err != nil {
		return err
	}
	script, ok := strings.CutSuffix(plan.script.b.String(), "COMMIT;\n")
	if !ok {
		return fmt.Errorf("carry-over apply: the script has no commit")
	}
	// Togavsu's database always has the core schema; the DO block only creates it for a
	// database without one, so no CREATE right is needed where it exists.
	script += "DO $carry$ BEGIN IF to_regnamespace('core') IS NULL THEN CREATE SCHEMA core; END IF; END $carry$;\n" +
		"CREATE TABLE IF NOT EXISTS " + carryCommitTable + " (job_id text PRIMARY KEY, committed_at timestamptz NOT NULL DEFAULT now());\n" +
		"INSERT INTO " + carryCommitTable + " (job_id) VALUES (" + carryLiteral(job) + ");\nCOMMIT;\n"
	_, stderr, err := p.run(ctx, script)
	if err == nil {
		return nil
	}
	return fmt.Errorf("carry-over apply%s: psql: %w: %s", plan.where(stderr), err, carryPsqlError(stderr))
}

// Committed reports whether job's write committed: its row is in carryCommitTable.
func (p PsqlCarry) Committed(ctx context.Context, job string) (bool, error) {
	out, stderr, err := p.run(ctx, "SELECT to_regclass("+carryLiteral(carryCommitTable)+") IS NOT NULL;\n")
	if err != nil {
		return false, fmt.Errorf("carry-over commit check: psql: %w: %s", err, carryPsqlError(stderr))
	}
	if strings.TrimSpace(out) != "t" {
		return false, nil
	}
	out, stderr, err = p.run(ctx, "SELECT count(*) FROM "+carryCommitTable+" WHERE job_id = "+carryLiteral(job)+";\n")
	if err != nil {
		return false, fmt.Errorf("carry-over commit check: psql: %w: %s", err, carryPsqlError(stderr))
	}
	return strings.TrimSpace(out) == "1", nil
}

// carryPsqlError says what kind of error psql reported without any of its text that
// can quote row values. PostgreSQL's messages and their DETAIL lines often quote the
// rejected value or the failing row, which is client data; the carry-over error is kept
// in the state file, returned by the API and sent by email. Only a constraint's name and
// a fixed description of the error kind are kept.
func carryPsqlError(stderr string) string {
	if strings.Contains(stderr, "connection to server") {
		return "the database connection failed"
	}
	m := carryErrState.FindStringSubmatch(stderr)
	if m == nil {
		if strings.TrimSpace(stderr) == "" {
			return "no error text"
		}
		return "the database refused the change"
	}
	msg := m[2]
	if strings.Contains(msg, carryTakenMessage) {
		return "a record saved after the restore already holds the same unique values, such as a file's version number, so a record couldn't be written"
	}
	if c := carryErrName.FindStringSubmatch(msg); c != nil {
		return "the change breaks the " + c[1] + " rule " + c[2]
	}
	for _, k := range []struct{ has, says string }{
		{"violates not-null constraint", "a required value is missing"},
		{"invalid input syntax", "a value has the wrong form for its column"},
		{"invalid input value for enum", "a value isn't one of its column's choices"},
		{"value too long", "a value is too long for its column"},
		{"out of range", "a value is out of range for its column"},
		{"does not exist", "a table or column the records need doesn't exist"},
		{"permission denied", "the database account isn't allowed to make this change"},
		{"deadlock detected", "the database found a deadlock"},
		{"could not serialize", "another change got in the way"},
		{"canceling statement", "the database stopped the statement"},
		{"connection", "the database connection failed"},
		{"password authentication", "the database refused the sign-in"},
	} {
		if strings.Contains(msg, k.has) {
			return k.says
		}
	}
	return "the database refused the change"
}

// where names the table and item psql's error report points at.
func (plan carryApplyPlan) where(stderr string) string {
	where := ""
	if m := carryErrLine.FindStringSubmatch(stderr); m != nil {
		n, _ := strconv.Atoi(m[1])
		if t := plan.script.tableAt(n); t != "" {
			where = " on " + t
		}
	}
	if m := carryErrCopy.FindStringSubmatch(stderr); m != nil {
		n, _ := strconv.Atoi(m[2])
		keys := plan.copies[m[1]]
		if n >= 1 && n <= len(keys) {
			where += " item " + keys[n-1]
		}
	}
	return where
}
