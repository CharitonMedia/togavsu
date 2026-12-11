package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/ledgerseal"
)

// The matter a record belongs to through its parents, as the live database has it now.
//
// A row with no matter of its own (a file's version, a share link, an invoice line) takes
// its matter from the rows it points to. CarryDiff works that out from the dumps, so
// MatterID is the matter the parents had when the safety backup was taken. Staff may
// move a parent to another matter after the restore; the record would then come back on
// that matter. evaluate follows the same links through the live rows and reports every
// such matter: the first as MatterNow, all of them as MattersNow, so the core's walls
// and its expect check cover each one. A link row whose two files moved to two other
// matters is on both. A row that names a matter itself is followed too: a module's row
// can name a matter the admin may see and point at a file staff moved to a walled one.

// CarryLookup asks for the live rows of Table whose Column holds one of Values. Each
// value is a raw COPY text field, as the dump and Rows write it.
type CarryLookup struct {
	Table  string
	Column string
	Values []string
}

// CarryLookupRows is one lookup's answer: the live table's columns, and the first live
// row found for each value, by the raw value.
type CarryLookupRows struct {
	Columns []string
	Rows    map[string][]string
}

// CarryLookupResult is what Lookup read: every live table's foreign keys, and one
// answer per lookup, in order.
type CarryLookupResult struct {
	ForeignKeys map[string][]CarryForeignKey
	Found       []CarryLookupRows
}

// carryLinksFor is a table's single-column links: its foreign keys in the order of
// their first column in cols, then carryLinks, then carryKindLinks.
func carryLinksFor(table string, cols []string, fks []CarryForeignKey) []carryLink {
	var out []carryLink
	pos := carryIndex(cols)
	fks = append([]CarryForeignKey(nil), fks...)
	sort.SliceStable(fks, func(i, j int) bool { return pos[fks[i].Columns[0]] < pos[fks[j].Columns[0]] })
	for _, fk := range fks {
		if len(fk.Columns) == 1 && len(fk.RefColumns) == 1 {
			out = append(out, carryLink{col: fk.Columns[0], parent: fk.RefTable, parentCol: fk.RefColumns[0]})
		}
	}
	if schema, name, ok := strings.Cut(table, "."); ok && schema == "core" {
		for _, l := range carryLinks[name] {
			out = append(out, carryLink{col: l[0], parent: "core." + l[1], parentCol: "id"})
		}
		for _, l := range carryKindLinks[name] {
			out = append(out, carryLink{col: l[0], parent: "core." + l[3], parentCol: "id", whenCol: l[1], when: l[2]})
		}
	}
	return out
}

// carryLiveStart is a row to follow: its table, and its columns and raw values.
type carryLiveStart struct {
	table     string
	cols, row []string
}

// carryLiveMatters returns, for each start row, the matters its parents reach in the
// live database now, with no repeats. It follows the links carryMatterGraph follows (the
// live foreign keys and carryLinks), to any depth, with one Lookup for the foreign keys
// and then one per step for every start at once. A parent that names a matter itself
// adds that matter and is followed on, since a row on a matter the admin may see can
// point at a file on a walled one; each start visits a parent once, so a cycle ends. A
// link straight to a matters table names the matter. tables gives the live columns, for
// ordering a table's foreign keys as the dump side does.
func carryLiveMatters(ctx context.Context, db CarryDB, tables map[string]CarryLiveTable, starts []carryLiveStart) ([][]string, error) {
	out := make([][]string, len(starts))
	if len(starts) == 0 {
		return out, nil
	}
	first, err := db.Lookup(ctx, nil)
	if err != nil {
		return nil, err
	}
	links := map[string][]carryLink{}
	linksOf := func(table string) []carryLink {
		l, ok := links[table]
		if !ok {
			l = carryLinksFor(table, tables[table].Columns, first.ForeignKeys[table])
			links[table] = l
		}
		return l
	}
	add := func(s int, m string) {
		for _, o := range out[s] {
			if o == m {
				return
			}
		}
		out[s] = append(out[s], m)
	}
	type node struct {
		start     int
		table     string
		cols, row []string
	}
	type ask struct {
		start int
		link  carryLink
		v     string
	}
	seen := make([]map[string]bool, len(starts))
	frontier := make([]node, len(starts))
	for i, s := range starts {
		seen[i] = map[string]bool{}
		frontier[i] = node{i, s.table, s.cols, s.row}
	}
	for len(frontier) > 0 {
		var asks []ask
		var want []CarryLookup
		at := map[[2]string]int{}
		vals := map[[2]string]map[string]bool{}
		for _, n := range frontier {
			val := carryRowVal(n.cols, n.row)
			idx := carryIndex(n.cols)
			for _, l := range linksOf(n.table) {
				i, ok := idx[l.col]
				if !ok || i >= len(n.row) || n.row[i] == CarryNull || n.row[i] == "" || !l.holds(val) {
					continue
				}
				if strings.HasSuffix(l.parent, ".matters") && l.parentCol == "id" {
					add(n.start, val(l.col))
					continue
				}
				sk := l.parent + "\x00" + l.parentCol + "\x00" + n.row[i]
				if seen[n.start][sk] {
					continue
				}
				seen[n.start][sk] = true
				asks = append(asks, ask{n.start, l, n.row[i]})
				k := [2]string{l.parent, l.parentCol}
				w, ok := at[k]
				if !ok {
					w = len(want)
					at[k] = w
					want = append(want, CarryLookup{Table: l.parent, Column: l.parentCol})
					vals[k] = map[string]bool{}
				}
				if !vals[k][n.row[i]] {
					vals[k][n.row[i]] = true
					want[w].Values = append(want[w].Values, n.row[i])
				}
			}
		}
		if len(want) == 0 {
			break
		}
		res, err := db.Lookup(ctx, want)
		if err != nil {
			return nil, err
		}
		var next []node
		for _, a := range asks {
			w := at[[2]string{a.link.parent, a.link.parentCol}]
			if w >= len(res.Found) {
				continue
			}
			f := res.Found[w]
			prow, ok := f.Rows[a.v]
			if !ok {
				continue
			}
			pval := carryRowVal(f.Columns, prow)
			if m := carryRowMatter(a.link.parent, pval, pval("id")); m != "" {
				add(a.start, m)
			}
			// A parent that names a matter is followed on as well: it can point at a
			// file staff moved to a walled matter.
			next = append(next, node{a.start, a.link.parent, f.Columns, prow})
		}
		frontier = next
	}
	return out, nil
}

// carryLiveMattersNow adds to have, in order and with no repeats, every matter in ms the
// item would belong to through its parents in the live database that is neither
// MatterID nor MatterFrom (whose walls the core checks already). ms are the matters
// carryLiveMatters found for one of its rows.
func carryLiveMattersNow(it CarryItem, have, ms []string) []string {
	for _, m := range ms {
		if m != "" && m != it.MatterID && m != it.MatterFrom && !slices.Contains(have, m) {
			have = append(have, m)
		}
	}
	return have
}

// carryMattersNow is, by item key, every matter each item's record belongs to in the
// live database now, beyond MatterID: first the matter its live row names, when that
// isn't MatterID, then every matter its parents lead to that is neither MatterID nor
// MatterFrom. The parents are followed even for a row that names a matter itself: a
// module's row can name matter A and point at a file staff moved from A to a walled
// matter B after the restore, and that row is on B too. A link whose two files staff
// moved to two other matters is on both, so every one of their walls is checked. An item
// with none has no entry. rows are the live rows Rows read for items. evaluate lists the
// first as matter_now and all of them as matters_now; recheck works them out again once
// the cores have stopped, so a parent staff moved in the moment before is caught. An
// audit log or timeline row is also on the matters its subject, the record it
// describes, is on now and those that record's parents lead to (carrySubjectsNow), even
// when that record isn't among items; found lists by key the history rows whose subject
// the live database holds.
func carryMattersNow(ctx context.Context, db CarryDB, schema map[string]CarryLiveTable, items []CarryItem, rows map[string][]string) (map[string][]string, map[string]bool, error) {
	out := make(map[string][]string, len(items))
	var starts []carryLiveStart
	var startAt []int
	for i, it := range items {
		row, found := rows[it.Key]
		if found {
			// Rows answers in the item's column order, not the live table's.
			cols, _ := carryRowOf(it)
			if m := carryRowMatter(it.Table, carryRowVal(cols, row), it.RecordID); m != "" && m != it.MatterID {
				out[it.Key] = []string{m}
			}
		}
		for _, s := range carryParentRows(it, row, found) {
			starts = append(starts, s)
			startAt = append(startAt, i)
		}
	}
	// A history row's subject: the matter its live row names, then its parents.
	subs, subAt, subFound, err := carrySubjectsNow(ctx, db, schema, items)
	if err != nil {
		return nil, nil, err
	}
	for k, s := range subs {
		it := items[subAt[k]]
		val := carryRowVal(s.cols, s.row)
		if m := carryRowMatter(s.table, val, val("id")); m != "" {
			if now := carryLiveMattersNow(it, out[it.Key], []string{m}); len(now) > 0 {
				out[it.Key] = now
			}
		}
		starts = append(starts, s)
		startAt = append(startAt, subAt[k])
	}
	if len(starts) == 0 {
		return out, subFound, nil
	}
	ms, err := carryLiveMatters(ctx, db, schema, starts)
	if err != nil {
		return nil, nil, err
	}
	for k, m := range ms {
		it := items[startAt[k]]
		if now := carryLiveMattersNow(it, out[it.Key], m); len(now) > 0 {
			out[it.Key] = now
		}
	}
	return out, subFound, nil
}

// carryNowsKey is the matters an item belongs to now, sorted and joined by commas, as
// the core sends them back in expect: "" for none, the one matter for one.
func carryNowsKey(nows []string) string {
	return strings.Join(carryUniq(nows), ",")
}

// carrySameNows reports whether two lists of matters now hold the same matters.
func carrySameNows(a, b []string) bool {
	return slices.Equal(carryUniq(a), carryUniq(b))
}

// carryLiveFKSQL lists every live foreign key as one JSON array, ordered by table and
// constraint name, as pg_dump orders them. A partition's copy of its parent's key is left
// out, as pg_dump leaves it out.
const carryLiveFKSQL = `SELECT coalesce(json_agg(json_build_object(
    'table', n.nspname || '.' || c.relname,
    'columns', (SELECT json_agg(a.attname ORDER BY k.ord)
                FROM unnest(f.conkey) WITH ORDINALITY AS k(attnum, ord)
                JOIN pg_attribute a ON a.attrelid = f.conrelid AND a.attnum = k.attnum),
    'ref_table', rn.nspname || '.' || rc.relname,
    'ref_columns', (SELECT json_agg(a.attname ORDER BY k.ord)
                    FROM unnest(f.confkey) WITH ORDINALITY AS k(attnum, ord)
                    JOIN pg_attribute a ON a.attrelid = f.confrelid AND a.attnum = k.attnum)
  ) ORDER BY n.nspname, c.relname, f.conname), '[]')
FROM pg_constraint f
JOIN pg_class c ON c.oid = f.conrelid
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_class rc ON rc.oid = f.confrelid
JOIN pg_namespace rn ON rn.oid = rc.relnamespace
WHERE f.contype = 'f' AND f.conparentid = 0 AND c.relkind IN ('r', 'p')
  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
  AND n.nspname NOT LIKE 'pg_toast%'
  AND n.nspname NOT LIKE 'pg_temp%';
`

type carryLiveFK struct {
	Table      string   `json:"table"`
	Columns    []string `json:"columns"`
	RefTable   string   `json:"ref_table"`
	RefColumns []string `json:"ref_columns"`
}

func carryParseFKs(out string) (map[string][]CarryForeignKey, error) {
	var list []carryLiveFK
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &list); err != nil {
		return nil, fmt.Errorf("carry-over foreign keys: %w", err)
	}
	fks := map[string][]CarryForeignKey{}
	for _, f := range list {
		if len(f.Columns) == 0 || len(f.Columns) != len(f.RefColumns) {
			continue
		}
		fks[f.Table] = append(fks[f.Table], CarryForeignKey{Columns: f.Columns, RefTable: f.RefTable, RefColumns: f.RefColumns})
	}
	return fks, nil
}

// Lookup reads the live foreign keys and, for each lookup, the live rows whose column
// holds one of its values: one psql session for the foreign keys alone, or two (the
// schema, then one read-only transaction) with lookups. A value is compared as the
// column's type; one that type can't read matches nothing. A table or column that isn't
// live gives no rows. The foreign keys alone are read from the catalog in the admin's
// session; a read with lookups runs in a session logged in as the core's role, and the
// lookups on a module's tables in a session signed in as that module.
func (p PsqlCarry) Lookup(ctx context.Context, want []CarryLookup) (CarryLookupResult, error) {
	res := CarryLookupResult{Found: make([]CarryLookupRows, len(want))}
	if len(want) == 0 {
		out, stderr, err := p.run(ctx, carrySession+carryLiveFKSQL)
		if err != nil {
			return res, fmt.Errorf("carry-over foreign keys: psql: %w: %s", err, carryPsqlError(stderr))
		}
		res.ForeignKeys, err = carryParseFKs(out)
		return res, err
	}
	rels, me, err := p.schema(ctx)
	if err != nil {
		return res, err
	}
	var tables []carryRel
	for _, w := range want {
		if r, ok := rels[w.Table]; ok {
			tables = append(tables, r)
		}
	}
	o, err := p.owners(ctx, me, tables)
	if err != nil {
		return res, err
	}
	// The values are cast into columns typed like the table's, which can run a module's
	// domain checks and casts, so a module's table is read in a session signed in as the
	// module, and every other in one logged in as the core's role (runAs). The core's
	// read also reads the foreign keys.
	owners := []string{""}
	for _, r := range tables {
		if who := o.reader(r); who != "" && !slices.Contains(owners, who) {
			owners = append(owners, who)
		}
	}
	for _, who := range owners {
		role := carryRole{ledger: p.App}
		if who != "" {
			role = carryRole{module: true}
		}
		only := func(r carryRel) bool { return o.reader(r) == who }
		if err := p.lookupOf(ctx, o, who, rels, want, role, only, &res); err != nil {
			return res, err
		}
	}
	return res, nil
}

// lookupOf runs the lookups on the tables only picks in who's session, and adds what it
// finds to res; the core's session ("") also reads the foreign keys.
func (p PsqlCarry) lookupOf(ctx context.Context, o carryOwners, who string, rels map[string]carryRel, want []CarryLookup, role carryRole, only func(carryRel) bool, res *CarryLookupResult) error {
	script, marker, read, err := buildCarryLookupAs(rels, want, role, only)
	if err != nil {
		return err
	}
	if who != "" && len(read) == 0 {
		return nil
	}
	stdout, stderr, err := p.runAs(ctx, o, who, script)
	if err != nil {
		return fmt.Errorf("carry-over lookup: psql: %w: %s", err, carryPsqlError(stderr))
	}
	blocks, err := carrySplit(stdout, marker, len(read)+1)
	if err != nil {
		return err
	}
	if who == "" {
		if res.ForeignKeys, err = carryParseFKs(strings.Join(blocks[len(read)], "\n")); err != nil {
			return err
		}
	}
	for bi, wi := range read {
		r := rels[want[wi].Table]
		cols := r.columnNames()
		found := CarryLookupRows{Columns: cols, Rows: map[string][]string{}}
		for _, line := range blocks[bi] {
			f, err := carryFields(line, len(cols)+1)
			if err != nil {
				return fmt.Errorf("%s: %w", r.full(), err)
			}
			i, err := strconv.Atoi(f[0])
			if err != nil || i < 0 || i >= len(want[wi].Values) {
				return fmt.Errorf("%s: bad value index %q", r.full(), f[0])
			}
			if _, dup := found.Rows[want[wi].Values[i]]; !dup {
				found.Rows[want[wi].Values[i]] = f[1:]
			}
		}
		res.Found[wi] = found
	}
	return nil
}

// buildCarryLookup builds the lookup script. Per lookup on a live table and column, the
// values go into a text temp table by COPY; those the column's type reads are cast into
// a temp table of that type (named by psql's \gset, so no value is ever cast that the
// type refuses), and a join writes each live row with the value's index. The foreign
// keys come last. read lists the lookups the script reads, by index in want; the
// foreign keys are block len(read).
func buildCarryLookup(rels map[string]carryRel, want []CarryLookup, app string) (script, marker string, read []int, err error) {
	return buildCarryLookupAs(rels, want, carryRole{ledger: app}, nil)
}

// buildCarryLookupAs is buildCarryLookup for a session whose statements run as role
// says, reading only the lookups on tables only picks (nil: every table).
func buildCarryLookupAs(rels map[string]carryRel, want []CarryLookup, role carryRole, only func(carryRel) bool) (script, marker string, read []int, err error) {
	if marker, err = carryMarker(); err != nil {
		return "", "", nil, err
	}
	var s strings.Builder
	s.WriteString(carrySession)
	s.WriteString("BEGIN ISOLATION LEVEL REPEATABLE READ;\n")
	for wi, w := range want {
		r, ok := rels[w.Table]
		if !ok || len(w.Values) == 0 || (only != nil && !only(r)) {
			continue
		}
		if _, ok := r.column(w.Column); !ok {
			continue
		}
		bi := len(read)
		read = append(read, wi)
		raw := fmt.Sprintf("carry_look_raw_%d", bi)
		typed := fmt.Sprintf("carry_look_%d", bi)
		fmt.Fprintf(&s, "CREATE TEMP TABLE %s (carry_idx integer, carry_v text) ON COMMIT DROP;\n", raw)
		fmt.Fprintf(&s, "COPY pg_temp.%s (carry_idx, carry_v) FROM STDIN;\n", raw)
		for i, v := range w.Values {
			line, err := carryLine([]string{strconv.Itoa(i), v})
			if err != nil {
				return "", "", nil, fmt.Errorf("carry-over lookup: %s.%s: %w", w.Table, w.Column, err)
			}
			s.WriteString(line)
		}
		s.WriteString("\\.\n")
		col := ledgerseal.QuoteIdent(w.Column)
		// The cast and its check can run a module's domain checks: they and the join run
		// as the table's owner (carryAs), or in a session signed in as the module.
		s.WriteString(role.as(r, raw))
		fmt.Fprintf(&s, "CREATE TEMP TABLE %s ON COMMIT DROP AS SELECT 0::integer AS carry_idx, carry_t.%s AS carry_v FROM %s AS carry_t WITH NO DATA;\n", typed, col, r.quoted())
		fmt.Fprintf(&s, "SELECT format_type(a.atttypid, a.atttypmod) AS carry_type FROM pg_attribute a WHERE a.attrelid = 'pg_temp.%s'::regclass AND a.attname = 'carry_v' \\gset\n", typed)
		fmt.Fprintf(&s, "INSERT INTO pg_temp.%s SELECT r.carry_idx, CAST(r.carry_v AS :carry_type) FROM pg_temp.%s AS r WHERE pg_input_is_valid(r.carry_v, :'carry_type');\n", typed, raw)
		fmt.Fprintf(&s, "\\echo %s %d\n", marker, bi)
		fmt.Fprintf(&s, "COPY (SELECT DISTINCT ON (carry_d.carry_idx) carry_d.carry_idx, %s FROM %s AS carry_t JOIN pg_temp.%s AS carry_d ON carry_t.%s = carry_d.carry_v ORDER BY carry_d.carry_idx) TO STDOUT;\n",
			carryColumnList(r.columnNames(), "carry_t"), r.only(), typed, col)
		s.WriteString(role.reset())
	}
	fmt.Fprintf(&s, "\\echo %s %d\n", marker, len(read))
	s.WriteString(carryLiveFKSQL)
	fmt.Fprintf(&s, "\\echo %s end\n", marker)
	s.WriteString("ROLLBACK;\n")
	return s.String(), marker, read, nil
}

// carryParentRows are the item's rows to follow to their parents: the row a bring-back
// would write (Saved), and the live row when there is one and it reads otherwise. A row
// is followed even when it names a matter itself, since a parent it points at can be on
// another matter now; the dump side follows such rows too (carryRelate). live is the
// live row in the item's column order (carryRowOf), as Rows answers it.
func carryParentRows(it CarryItem, live []string, found bool) []carryLiveStart {
	var out []carryLiveStart
	if it.Saved != nil {
		out = append(out, carryLiveStart{it.Table, it.SavedColumns, it.Saved})
	}
	if found {
		cols, _ := carryRowOf(it)
		if !carrySameRow(cols, it.SavedColumns, live, it.Saved) {
			out = append(out, carryLiveStart{it.Table, cols, live})
		}
	}
	return out
}

// carrySameRow reports whether two rows read the same, columns and values.
func carrySameRow(ac, bc, a, b []string) bool {
	return slices.Equal(ac, bc) && slices.Equal(a, b)
}
