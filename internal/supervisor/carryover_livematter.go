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

// Live lookups: the live rows of a table whose column holds given values, and the live
// foreign keys. evaluate reads the live location rows of carried file versions and
// renditions through them (carryover_companions.go). carryLinksFor is the list of links
// CarryDiff follows to the matter a row belongs to through its parents.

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
		// as the table's owner (carryAsSQL), or in a session signed in as the module.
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
