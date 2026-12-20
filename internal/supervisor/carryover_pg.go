package supervisor

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/ledgerseal"
)

// PsqlCarry is the live database side of carry-over, run through psql. URL is the core
// database with a role that can write every table (the admin URL pointed at the core
// database). Bin "" is "psql". App is the core's application role (the user of
// DATABASE_URL): Apply writes a sealed ledger table, which ledgerseal.Owner owns, as
// App, the role the core writes it as, since the ledger triggers read core tables the
// ledger owner can't. "" when the core logs in as the admin role itself; then those
// writes run as the admin, as the core's do.
//
// AppURL is the core's login URL on the same database (DATABASE_URL pointed at it).
// Every session that can run a module's code (the write, and every read that loads
// saved values into columns typed like a table's, so a module's trigger, domain check,
// default or cast fires) logs in with it, never as the admin: module code that leaves
// the role it runs as (RESET ROLE) reaches only the core's role, as it does when the
// core runs a module's migrations and reads. "" when the core logs in as the admin role
// itself; then those sessions use URL, and there is no role above the core's to keep
// them from. Reads of the catalog, of pg_stat_activity (a role that isn't a superuser
// can't see another role's application_name), of the rows the safety data is compared
// with, and the turning off and on of logins always use URL.
//
// FieldKey reads the field key, which opens a module's database password (sealed in
// core.modules): a write of a module's records signs in as the module (carryover_waves.go).
type PsqlCarry struct {
	Bin      string
	URL      string
	App      string
	AppURL   string
	FieldKey func(context.Context) ([]byte, error)
}

var _ CarryDB = PsqlCarry{}

// CarryAppRole is the role for PsqlCarry.App: the user of databaseURL when it differs
// from the admin's, else "" (the core logs in as the admin role).
func CarryAppRole(adminURL, databaseURL string) (string, error) {
	return restoreOwner(adminURL, databaseURL)
}

// CarryAppURL is the URL for PsqlCarry.AppURL: databaseURL pointed at the core
// database, when its user differs from the admin's, else "" (the core logs in as the
// admin role, and carry-over uses the admin URL throughout).
func CarryAppURL(adminURL, databaseURL string) (string, error) {
	app, err := CarryAppRole(adminURL, databaseURL)
	if err != nil || app == "" {
		return "", err
	}
	name, err := databaseName(databaseURL)
	if err != nil {
		return "", err
	}
	return withDatabase(databaseURL, name)
}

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
// Default is the column's DEFAULT expression as pg_get_expr writes it, or its domain's
// when the column declares none; nil for neither.
type carryCol struct {
	Name     string  `json:"name"`
	Identity string  `json:"identity"`
	Seq      string  `json:"seq"`
	Default  *string `json:"default"`
}

type carryRelName struct {
	Schema string `json:"schema"`
	Name   string `json:"name"`
}

// carryFK is a foreign key of a live table: its columns, the table it points at
// (Schema.Name) and the columns there, and its ON DELETE action (pg_constraint
// confdeltype: "a" no action, "r" restrict, "c" cascade, "n" set null, "d" set default).
type carryFK struct {
	Schema     string   `json:"schema"`
	Name       string   `json:"name"`
	Columns    []string `json:"columns"`
	RefColumns []string `json:"ref_columns"`
	Del        string   `json:"del"`
}

func (f carryFK) ref() string { return f.Schema + "." + f.Name }

// carryRel is a live table as Apply needs it. Owner is the role that owns it, and
// OwnerSuper whether that role is a superuser.
type carryRel struct {
	Schema     string         `json:"schema"`
	Name       string         `json:"name"`
	Kind       string         `json:"kind"`
	Columns    []carryCol     `json:"columns"`
	Key        []string       `json:"key"`
	Refs       []carryRelName `json:"refs"`
	FKs        []carryFK      `json:"fks"`
	Owner      string         `json:"owner"`
	OwnerSuper bool           `json:"owner_super"`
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

// carrySchemaSQL lists user tables as one JSON object: "tables" holds them, "me" is the
// role the session signed in as. Generated columns are left out, as pg_dump leaves them
// out of COPY; dropped columns are gone.
const carrySchemaSQL = `SELECT json_build_object('me', session_user::text, 'tables', (SELECT coalesce(json_agg(t ORDER BY t.schema, t.name), '[]')
FROM (
  SELECT n.nspname AS schema, c.relname AS name, c.relkind::text AS kind,
    (SELECT coalesce(json_agg(json_build_object(
        'name', a.attname,
        'identity', a.attidentity::text,
        'default', coalesce(
            (SELECT pg_get_expr(ad.adbin, ad.adrelid) FROM pg_attrdef ad
             WHERE ad.adrelid = c.oid AND ad.adnum = a.attnum),
            (SELECT ty.typdefault FROM pg_type ty WHERE ty.oid = a.atttypid AND ty.typtype = 'd')),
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
     WHERE f.conrelid = c.oid AND f.contype = 'f') AS refs,
    (SELECT coalesce(json_agg(json_build_object(
        'schema', rn.nspname, 'name', rc.relname, 'del', f.confdeltype::text,
        'columns', (SELECT json_agg(a.attname ORDER BY k.ord)
                    FROM unnest(f.conkey) WITH ORDINALITY AS k(attnum, ord)
                    JOIN pg_attribute a ON a.attrelid = f.conrelid AND a.attnum = k.attnum),
        'ref_columns', (SELECT json_agg(a.attname ORDER BY k.ord)
                    FROM unnest(f.confkey) WITH ORDINALITY AS k(attnum, ord)
                    JOIN pg_attribute a ON a.attrelid = f.confrelid AND a.attnum = k.attnum)
      ) ORDER BY f.conname), '[]')
     FROM pg_constraint f
     JOIN pg_class rc ON rc.oid = f.confrelid
     JOIN pg_namespace rn ON rn.oid = rc.relnamespace
     WHERE f.conrelid = c.oid AND f.contype = 'f') AS fks,
    o.rolname AS owner, o.rolsuper AS owner_super
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
  JOIN pg_roles o ON o.oid = c.relowner
  WHERE c.relkind IN ('r', 'p')
    AND n.nspname NOT IN ('pg_catalog', 'information_schema')
    AND n.nspname NOT LIKE 'pg_toast%'
    AND n.nspname NOT LIKE 'pg_temp%'
) t));
`

func (p PsqlCarry) bin() string {
	if p.Bin == "" {
		return "psql"
	}
	return p.Bin
}

// run feeds script to one psql session and returns its output. Any error stops psql, so
// a transaction the script opened never commits. "-f -" reads the script from stdin and
// makes psql prefix each error with its line, which Apply maps back to a table. It runs
// on URL, the admin's session: only scripts that run no module code use it.
func (p PsqlCarry) run(ctx context.Context, script string) (string, string, error) {
	return p.runOn(ctx, p.URL, script)
}

// runApp is run in a session logged in as the core's role (AppURL), for a script that
// can run a module's code; on URL when AppURL is "" (the core logs in as the admin).
func (p PsqlCarry) runApp(ctx context.Context, script string) (string, string, error) {
	if p.AppURL != "" {
		return p.runOn(ctx, p.AppURL, script)
	}
	return p.run(ctx, script)
}

func (p PsqlCarry) runOn(ctx context.Context, url, script string) (string, string, error) {
	if url == "" {
		return "", "", fmt.Errorf("carry-over database URL: %w", ErrBadRequest)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, p.bin(), "-X", "-q", "--no-align", "--tuples-only", "-v", "ON_ERROR_STOP=1", "-f", "-", "--dbname", url)
	cmd.Stdin = strings.NewReader(script)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (p PsqlCarry) rels(ctx context.Context) (map[string]carryRel, error) {
	rels, _, err := p.schema(ctx)
	return rels, err
}

// schema reads every user table, and the role the admin's session signs in as.
func (p PsqlCarry) schema(ctx context.Context) (map[string]carryRel, string, error) {
	out, stderr, err := p.run(ctx, carrySession+carrySchemaSQL)
	if err != nil {
		return nil, "", fmt.Errorf("carry-over schema: psql: %w: %s", err, carryPsqlError(stderr))
	}
	var doc struct {
		Me     string     `json:"me"`
		Tables []carryRel `json:"tables"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &doc); err != nil {
		return nil, "", fmt.Errorf("carry-over schema: %w", err)
	}
	rels := make(map[string]carryRel, len(doc.Tables))
	for _, r := range doc.Tables {
		rels[r.full()] = r
	}
	return rels, doc.Me, nil
}

// Schema returns every user table's columns and primary key.
func (p PsqlCarry) Schema(ctx context.Context) (map[string]CarryLiveTable, error) {
	rels, err := p.rels(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]CarryLiveTable, len(rels))
	for name, r := range rels {
		out[name] = CarryLiveTable{Columns: r.columnNames(), Key: append([]string{}, r.Key...), AppendOnly: r.appendOnly(), Defaults: r.defaults()}
	}
	return out, nil
}

// defaults reads each column's default as the dump side does (carryReadDefault): a
// literal is known, an expression such as now() or nextval(...) and an identity column
// are not, and a column with no default defaults to NULL.
func (r carryRel) defaults() CarryDefaults {
	defs := make(CarryDefaults, len(r.Columns))
	for _, c := range r.Columns {
		switch {
		case c.Identity != "":
			defs[c.Name] = carryDefault{}
		case c.Default == nil:
			defs[c.Name] = carryDefault{known: true, null: true}
		default:
			defs[c.Name] = carryReadDefault(*c.Default)
		}
	}
	return defs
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

// carryLiveColumns is the column order Rows answers an item's live row in: carryRowOf's
// columns, then each saved column they lack, in saved order. A bring-back writes every
// saved column the live table has, and a column the restore had no place for, one an
// update added since, can hold work staff saved after that update, so the conflict check
// reads it too. carryRowOf's columns come first, so a reader that knows only those finds
// them where it did.
func carryLiveColumns(it CarryItem) []string {
	cols, _ := carryRowOf(it)
	have := carryIndex(cols)
	out := append([]string{}, cols...)
	for _, c := range it.SavedColumns {
		if _, ok := have[c]; !ok {
			have[c] = len(out)
			out = append(out, c)
		}
	}
	return out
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

// Rows returns the live row for each item's key, in carryLiveColumns order: the item's
// RestoredColumns when it has them, else SavedColumns, then the saved columns the
// restored row lacks. A column the live table lacks reads as \N. An item with no
// KeyColumns is found by its whole row, and its row ends with one more field: how many
// live rows read the same (carryCopiesOf). A module Togavsu can't sign in as leaves its
// items unread, named in the *CarryUnreadError returned with the other rows.
func (p PsqlCarry) Rows(ctx context.Context, items []CarryItem) (map[string][]string, error) {
	out := map[string][]string{}
	if len(items) == 0 {
		return out, nil
	}
	rels, me, err := p.schema(ctx)
	if err != nil {
		return nil, err
	}
	plan, err := buildCarryRows(rels, items, p.App)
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
			// Every copy is counted, not only the first: the checks compare how many
			// identical rows are live with how many the item expects (carryCopiesOf).
			for _, it := range plan.whole[name] {
				cols, row := carryRowOf(it)
				var first []string
				n := 0
				for _, lr := range t.Rows {
					if carryWholeMatch(cols, row, live, lr) {
						if n == 0 {
							first = lr
						}
						n++
					}
				}
				if n > 0 {
					out[it.Key] = append(carryProject(carryLiveColumns(it), live, first), strconv.Itoa(n))
				}
			}
		}
	}
	if len(plan.groups) == 0 {
		return out, nil
	}
	// The keys are loaded into columns typed like the table's, which can run a module's
	// domain checks, so a module's table is read in a session signed in as the module,
	// and every other in one logged in as the core's role (runAs), never as the admin.
	var tables []carryRel
	for _, g := range plan.groups {
		tables = append(tables, g.rel)
	}
	o, err := p.owners(ctx, me, tables)
	if err != nil {
		return nil, err
	}
	byOwner := map[string][]CarryItem{}
	for _, g := range plan.groups {
		who := o.reader(g.rel)
		byOwner[who] = append(byOwner[who], g.items...)
	}
	var owners []string
	for who := range byOwner {
		owners = append(owners, who)
	}
	sort.Strings(owners)
	// A module Togavsu can't sign in as (a disabled module's login is off) leaves only
	// the items of that module's tables unread; the rest are read as usual
	// (carryover_unread.go).
	unread := &CarryUnreadError{}
	locked := carryHooksOf(ctx).locked
	for _, who := range owners {
		role := carryRole{ledger: p.App}
		if who != "" {
			role = carryRole{module: true}
			if !o.modules[who].Login && !slices.Contains(locked, who) {
				unread.add(byOwner[who], carryModuleOffReason)
				continue
			}
		}
		part, err := buildCarryRowsAs(rels, byOwner[who], role)
		if err != nil {
			return nil, err
		}
		if err := p.rowsOf(ctx, o, who, part, out); err != nil {
			if reason := carrySignInRefused(err); who != "" && reason != "" {
				unread.add(byOwner[who], reason)
				continue
			}
			return nil, err
		}
	}
	if len(unread.Items) > 0 {
		return out, unread
	}
	return out, nil
}

// rowsOf runs the keyed read plan in who's session and adds each live row it finds to
// out, by item key.
func (p PsqlCarry) rowsOf(ctx context.Context, o carryOwners, who string, plan carryRowsPlan, out map[string][]string) error {
	stdout, stderr, err := p.runAs(ctx, o, who, plan.script)
	if err != nil {
		err = fmt.Errorf("carry-over rows: psql: %w: %s", err, carryPsqlError(stderr))
		if reason := carrySignInReason(stderr); reason != "" {
			return &carrySignInError{reason: reason, err: err}
		}
		return err
	}
	blocks, err := carrySplit(stdout, plan.marker, len(plan.groups))
	if err != nil {
		return err
	}
	for gi, g := range plan.groups {
		live := carryIndex(g.rel.columnNames())
		for _, line := range blocks[gi] {
			f, err := carryFields(line, len(g.rel.Columns)+1)
			if err != nil {
				return fmt.Errorf("%s: %w", g.rel.full(), err)
			}
			i, err := strconv.Atoi(f[0])
			if err != nil || i < 0 || i >= len(g.items) {
				return fmt.Errorf("%s: bad row index %q", g.rel.full(), f[0])
			}
			it := g.items[i]
			out[it.Key] = carryProject(carryLiveColumns(it), live, f[1:])
		}
	}
	return nil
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
func buildCarryRows(rels map[string]carryRel, items []CarryItem, app string) (carryRowsPlan, error) {
	return buildCarryRowsAs(rels, items, carryRole{ledger: app})
}

// buildCarryRowsAs is buildCarryRows for a session whose statements run as role says.
func buildCarryRowsAs(rels map[string]carryRel, items []CarryItem, role carryRole) (carryRowsPlan, error) {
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
		// The keys are typed like the live columns, so loading them can run a module's
		// domain checks: that and the read run as the table's owner (carryAsSQL), or in a
		// session signed in as the module that owns it.
		s.WriteString(role.as(g.rel))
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
		s.WriteString(role.reset())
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
	// scratch is the quoted schema the write's work tables go in, "" for temp tables.
	// A transaction that touched a temp table can't be prepared for a two phase commit,
	// so a session of a write in steps makes ordinary unlogged tables in a schema its
	// role may create in, inside its transaction, and drops them before it prepares:
	// no other session ever sees them. made lists them, in order.
	scratch string
	made    []string
}

// carryScratchPrefix starts the name of every work table a write in steps makes, so a
// name can't meet a table the schema keeps.
const carryScratchPrefix = "togavsu_"

// createAs is the start of a CREATE TABLE ... AS for the work table name, up to AS.
func (s *carryScript) createAs(name string) string {
	if s.scratch == "" {
		return "CREATE TEMP TABLE " + name + " ON COMMIT DROP"
	}
	s.made = append(s.made, name)
	return "CREATE UNLOGGED TABLE " + s.tmp(name)
}

// createCols is the CREATE TABLE of the work table name with the column list defs.
func (s *carryScript) createCols(name, defs string) string {
	if s.scratch == "" {
		return "CREATE TEMP TABLE " + name + " (" + defs + ") ON COMMIT DROP"
	}
	s.made = append(s.made, name)
	return "CREATE UNLOGGED TABLE " + s.tmp(name) + " (" + defs + ")"
}

// tmp is the qualified name of the work table name.
func (s *carryScript) tmp(name string) string {
	if s.scratch == "" {
		return "pg_temp." + name
	}
	return s.scratch + "." + carryScratchPrefix + name
}

// dropScratch is the statement that drops every work table made in scratch, "" for none.
func (s *carryScript) dropScratch() string {
	if s.scratch == "" || len(s.made) == 0 {
		return ""
	}
	names := make([]string, len(s.made))
	for i, n := range s.made {
		names[i] = s.tmp(n)
	}
	return "DROP TABLE " + strings.Join(names, ", ") + ";\n"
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
	// split is where, in the script, the part a module's session runs once its login is
	// cut again begins: just after the locks and the line that reports the session's
	// process id (carryPart.marker). 0 when the script has no such line.
	split int
}

// carryPart is one psql session of a write: the items it writes, the statements run
// as role says, and the reference checks it runs for deletes another session makes
// (foreign). own reports whether a table belongs to the session, so it may lock and
// read it: nil for every table. marker, when set, is reported with the session's
// process id once the locks are held (carryApplyPlan.split). scratch, when set, is the
// quoted schema the session's work tables go in (carryScript.scratch).
type carryPart struct {
	items   []CarryItem
	role    carryRole
	own     func(carryRel) bool
	foreign []carryForeignCheck
	marker  string
	scratch string
	storage map[string]carryStorageCheck
}

// carryForeignCheck is a reference check one session runs for a delete another session
// makes in the same wave: no row of child may point, through fk, at a row of the parent
// being deleted. The parent belongs to another owner, so its key values come as data
// (values, one row per deleted item, keys naming the items), read from the rows the
// restore left; the session never reads the parent table.
type carryForeignCheck struct {
	child  carryRel
	fk     carryFK
	values [][]string
	keys   []string
}

func (b carryPart) owns(r carryRel) bool { return b.own == nil || b.own(r) }

// carryMarkerLines are the lines that report a session's process id on stderr, after
// marker, once psql reaches them.
func carryMarkerLines(marker string) string {
	return "SELECT pg_backend_pid() AS carry_pid \\gset\n\\warn " + marker + " :carry_pid\n"
}

type carryWriteGroup struct {
	cols  []string // written columns, in saved order
	items []CarryItem
	op    string // "upsert" or "delete"
	key   []string
}

// buildCarryApply checks the items against the live tables and builds the one
// transaction that writes them. Nothing runs when it returns an error.
//
// Modules keep their database logins while the cores are stopped, so the transaction
// guards itself against them. It locks every table it writes, and every table that
// points at a table it deletes from, in EXCLUSIVE mode (readers go on, writers wait),
// then checks that every item's live row still reads as expected (carryCheck): forced
// holds the live row the admin chose to replace, by item key; any other item must read
// as the restore left it. Before a delete it checks that no row still points at a row
// being deleted (carryRefCheck). Each write runs as the role that owns its table
// (carryAsSQL; app for a sealed ledger table), so a trigger a module defines in its schema
// runs with the module's rights, never the superuser's. Every statement that reads or
// locks a table runs as that table's owner too, so the script needs no right of its
// session role on a table, and Apply runs it logged in as the core's role.
func buildCarryApply(rels map[string]carryRel, items []CarryItem, forced map[string]carryLive, app string) (carryApplyPlan, error) {
	return buildCarryPart(rels, carryPart{items: items, role: carryRole{ledger: app}}, forced)
}

// buildCarryPart builds the transaction of one session of a write (buildCarryApply
// for a write in one session). It locks the tables it writes and the tables it owns
// that point at one it deletes from, checks its items, runs the reference checks it
// owes other sessions, writes, and ends with COMMIT, which the caller may replace.
func buildCarryPart(rels map[string]carryRel, sess carryPart, forced map[string]carryLive) (carryApplyPlan, error) {
	items, role := sess.items, sess.role
	plan := carryApplyPlan{script: &carryScript{scratch: sess.scratch}, copies: map[string][]string{}}
	// A trust replay record is only ever written where no live row holds its key, so its
	// check below is always the absent one (carryover_idem.go).
	if err := carryIdemForced(items, forced); err != nil {
		return plan, err
	}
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
		if carryPortableAudit(it) {
			if _, ok := rels["core.portable_recovered_audit"]; !ok {
				return plan, fail("missing portable import audit classification table")
			}
		}
		if portableImportReservation(it.Table) {
			if _, override := forced[it.Key]; override {
				return plan, fail("cannot replace an existing portable import reservation")
			}
			conflictChange := carryMyCaseConflictChange(it)
			if it.Op != CarryAdded && !conflictChange {
				return plan, fail("cannot replace an existing portable import reservation")
			}
			if conflictChange {
				if _, ok := r.column("case_conflict"); !ok {
					return plan, fail("cannot replace an existing portable import reservation")
				}
			}
			identity, ok := rels["core.portable_installation_identity"]
			if !ok || !carryHasAll(identity.columnNames(), []string{"singleton", "provisional", "registration_recovery"}) {
				return plan, fail(carryPortableIdentityPending)
			}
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
			if (r.appendOnly() || len(r.Key) > 0) && it.Table != "core.mycase_matter_mapping" {
				// MyCase mapping inserts and conflict updates use different statements.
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
	var objects []CarryObject
	var versions []string
	for _, it := range items {
		if checked, ok := sess.storage[it.Key]; ok {
			objects = append(objects, checked.object)
			versions = append(versions, carryLiteral(checked.version))
		}
	}
	s := plan.script
	s.add(carrySession)
	if len(objects) > 0 {
		// Read the revisions with a fresh snapshot after taking the locks.
		s.add("BEGIN ISOLATION LEVEL READ COMMITTED;\n")
	} else {
		s.add("BEGIN;\n")
	}
	// NOWAIT only applies to the explicit table locks below. PostgreSQL's
	// foreign-key checks can wait on a row locked by a prepared transaction.
	s.add("SET LOCAL lock_timeout = '" + strconv.FormatInt(domain.CarryoverWriteLockLimit.Milliseconds(), 10) + "ms';\n")
	// Lock first, so no module writes between the checks and the writes.
	locks := map[string]bool{}
	for _, name := range names {
		locks[name] = true
		if len(work[name].deletes) == 0 {
			continue
		}
		// A table this session owns that points at one it deletes from is locked too. A
		// table of another owner is checked in that owner's session (carryForeignCheck);
		// the module that owns it has its login turned off for the whole job.
		for child, cr := range rels {
			for _, ref := range cr.Refs {
				if ref.Schema+"."+ref.Name == name && sess.owns(cr) {
					locks[child] = true
				}
			}
		}
	}
	if len(objects) > 0 {
		for _, table := range []string{"core.storage_backends", carryLocationTable} {
			if _, ok := rels[table]; !ok {
				return plan, fmt.Errorf("carry-over apply: storage table %s is missing", table)
			}
			if _, locked := locks[table]; !locked {
				// The destination check only reads this table. Keep FK readers
				// compatible with it in another session of a staged write.
				locks[table] = false
			}
		}
	}
	var locked []string
	for name := range locks {
		locked = append(locked, name)
	}
	sort.Strings(locked)
	s.mark("")
	// Each table is locked as its owner (carryAsSQL), the role its writes run as, one at a
	// time in name order. NOWAIT: a module holding one of these tables in an open
	// transaction fails the write at once (nothing written) instead of keeping the cores
	// stopped behind it.
	for _, name := range locked {
		r := rels[name]
		mode := "EXCLUSIVE"
		if !locks[name] {
			mode = "SHARE"
		} else if role.ledger != "" && !role.module && r.appendOnly() {
			// A sealed ledger table is locked as app, which holds only SELECT and INSERT
			// on it, and INSERT allows no lock stronger than ROW EXCLUSIVE. That mode still
			// keeps out anything that would change the table's definition. A carried row
			// there is only ever added, and a row another writer adds first with the same
			// unique values fails the job through the taken check (carryTakenMessage), with
			// nothing written.
			mode = "ROW EXCLUSIVE"
		}
		s.add(role.as(r))
		s.add("LOCK TABLE " + r.quoted() + " IN " + mode + " MODE NOWAIT;\n")
		s.add(role.reset())
	}
	if sess.marker != "" {
		// A module's session reports here, holding its locks, so its login can be turned
		// off again and its other sessions ended before the checks run.
		s.add(carryMarkerLines(sess.marker))
		plan.split = s.b.Len()
	}
	if len(objects) > 0 {
		query := "ARRAY(SELECT version FROM (" + carryStorageQuery(objects) + ") AS checked ORDER BY n)"
		s.add(carryRaise(query+" IS DISTINCT FROM ARRAY["+strings.Join(versions, ",")+"]::text[]", carryStorageChanged))
	}
	if err := carryCheck(s, &plan, rels, items, forced, role); err != nil {
		return plan, err
	}
	for i, fc := range sess.foreign {
		if err := carryRefCheckForeign(s, &plan, fc, i); err != nil {
			return plan, err
		}
	}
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
			if err := carryUpsert(s, tw.rel, g, temp(g.items), role); err != nil {
				return plan, err
			}
		}
	}
	// Deletes go children first, so a parent is deleted after the rows that point at it.
	for i := len(order) - 1; i >= 0; i-- {
		tw := work[order[i]]
		for _, g := range tw.deletes {
			s.mark(order[i])
			if err := carryDelete(s, rels, tw.rel, g, temp(g.items), sess); err != nil {
				return plan, err
			}
		}
	}
	// A restore puts sequences back to the backup's values. Move each sequence a written
	// column owns past the rows written, so the core's next id does not collide. The
	// table's owner owns the sequence. A sealed ledger table's sequence is moved as app,
	// the role that writes the table, since the session can't become ledgerseal.Owner;
	// Togavsu's sealed tables are keyed by text ids and own no sequence.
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
				s.add(role.as(tw.rel))
				s.add(fmt.Sprintf("SELECT setval(%s::regclass, carry_m.m) FROM (SELECT max(%s) AS m FROM %s) AS carry_m, %s AS carry_s WHERE carry_m.m > carry_s.last_value OR (carry_m.m = carry_s.last_value AND NOT carry_s.is_called);\n",
					carryLiteral(col.Seq), ledgerseal.QuoteIdent(c), tw.rel.quoted(), col.Seq))
				s.add(role.reset())
			}
		}
	}
	s.mark("")
	s.add(s.dropScratch())
	s.add("COMMIT;\n")
	return plan, nil
}

// carryChangedMessage is the fixed text the apply script raises when an item's live row
// no longer reads as the job expected: a module, or anything else that kept writing
// while the cores were stopped, changed it after the job checked it.
const carryChangedMessage = "carry-over row changed before the write"

// carryPointedMessage is the fixed text the apply script raises when a row it would
// delete is still pointed at through a foreign key by a row the job doesn't delete.
const carryPointedMessage = "carry-over row still referenced by a newer row"

// carryDo is a DO block that runs body. The body is quoted with a dollar-quote tag that
// does not occur in it ($carry$, else $carry1$, $carry2$ and so on), so no name or value
// written into the body can end the block early, for the server or for psql, which
// reads dollar quotes the same way and runs no backslash command inside one.
func carryDo(body string) string {
	tag := "$carry$"
	for i := 1; strings.Contains(body, tag); i++ {
		tag = "$carry" + strconv.Itoa(i) + "$"
	}
	return "DO " + tag + " " + body + " " + tag + ";\n"
}

// carryRaise is a DO block that raises msg when cond holds.
func carryRaise(cond, msg string) string {
	return carryDo(fmt.Sprintf("BEGIN IF %s THEN RAISE EXCEPTION USING ERRCODE = 'P0001', MESSAGE = %s; END IF; END", cond, carryLiteral(msg)))
}

// carryAsSQL switches the session, for the rest of the transaction or until RESET ROLE, to
// the role that owns r, and lets that role read the named temp tables. For a table
// ledgerseal.Owner owns it switches to ledger instead ("" keeps the session role). A
// superuser keeps the session role. The owner is read from the catalog inside the
// transaction when the statement runs; every statement after the locks reads it again.
func carryAsSQL(r carryRel, ledger string, temps ...string) string {
	var grants strings.Builder
	for _, t := range temps {
		fmt.Fprintf(&grants, "    EXECUTE format('GRANT SELECT ON pg_temp.%%I TO %%I', %s, carry_o);\n", carryLiteral(t))
	}
	return carryDo(fmt.Sprintf(`DECLARE carry_o name; BEGIN
  SELECT %s INTO carry_o
    FROM pg_class c JOIN pg_roles o ON o.oid = c.relowner WHERE c.oid = %s::regclass;
  IF carry_o IS NOT NULL AND NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = carry_o AND rolsuper) THEN
%s    EXECUTE format('SET LOCAL ROLE %%I', carry_o);
  END IF;
END`, carryOwnerSQL("o", ledger), carryLiteral(r.quoted()), grants.String()))
}

// carryOwnerSQL is the SQL for the role a table owned by the pg_roles row alias runs as:
// that role, or ledger for ledgerseal.Owner (NULL, the session role, when ledger is "").
func carryOwnerSQL(alias, ledger string) string {
	as := "NULL"
	if ledger != "" {
		as = carryLiteral(ledger)
	}
	return fmt.Sprintf("CASE WHEN %s.rolname = %s THEN %s ELSE %s.rolname END", alias, carryLiteral(ledgerseal.Owner), as, alias)
}

// carryRole is how a script's session takes on a table's owner. A core session switches
// with carryAsSQL (ledger is the role a sealed ledger table is written as). A module
// session is signed in as the module, which owns every table it writes, so it never
// switches and never resets: there is no other role to go back to.
type carryRole struct {
	ledger string
	module bool
}

// as is the statement that makes the session act as r's owner, "" in a module session.
func (c carryRole) as(r carryRel, temps ...string) string {
	if c.module {
		return ""
	}
	return carryAsSQL(r, c.ledger, temps...)
}

// reset undoes as, "" in a module session.
func (c carryRole) reset() string {
	if c.module {
		return ""
	}
	return "RESET ROLE;\n"
}

// carryWant is what an item's live row has to read inside the write: absent, or
// present with cols holding vals. A keyed item is found by key; a whole-row item by its
// row. A counted whole-row item (carryCounted) has to read as exactly count live rows
// holding vals in cols, so a copy added or removed since the job checked it fails the
// write.
type carryWant struct {
	key, keyVals []string
	cols, vals   []string
	absent       bool
	counted      bool
	count        int
}

// carryWantOf works out what an item has to read, the way the conflict check does
// (carryConflict): a forced item reads as the live row the admin saw (forced), an added
// item is absent, and a changed or deleted item reads as the restore left it, on the
// columns the live table has (billing_records.indexed aside, which the billing store
// sets). ok is false when there is nothing to check.
func carryWantOf(r carryRel, it CarryItem, forced map[string]carryLive) (w carryWant, ok bool, err error) {
	live := func(c string) bool {
		_, has := r.column(c)
		return has
	}
	rowCols, row := carryRowOf(it)
	was, isForced := forced[it.Key]
	if len(it.KeyColumns) == 0 {
		// Rows finds a whole-row item by the columns its row shares with the live table.
		for i, c := range rowCols {
			if live(c) && i < len(row) {
				w.cols = append(w.cols, c)
				w.vals = append(w.vals, row[i])
			}
		}
		w.absent = it.Op == CarryAdded
		if isForced {
			w.absent = !was.found
		}
		// Copies are counted: a forced item against the count the admin saw, any other
		// against the count it expects (CarryCopies.Live, set by evaluate). Every item
		// of one value in the job expects the same count, so they are counted together.
		counted := carryCounted(it, r.Key)
		switch {
		case isForced:
			if n, ok := carryCopiesOf(it, was.row, was.found); ok {
				w.counted, w.count = true, n
			} else if counted {
				return w, false, fmt.Errorf("carry-over apply: %s item %s: the live row the admin chose holds no count of its copies: %w", it.Table, it.Key, ErrBadRequest)
			}
		case counted && it.Copies == nil:
			return w, false, fmt.Errorf("carry-over apply: %s item %s: no count of the copies its table holds: %w", it.Table, it.Key, ErrBadRequest)
		case counted:
			w.counted, w.count = true, it.Copies.Live
		}
		return w, len(w.cols) > 0, nil
	}
	at := carryIndex(rowCols)
	missing := false
	for _, k := range it.KeyColumns {
		j, has := at[k]
		if !has || j >= len(row) {
			return w, false, fmt.Errorf("carry-over apply: %s item %s lacks key column %s: %w", it.Table, it.Key, k, ErrBadRequest)
		}
		if !live(k) {
			missing = true
		}
		w.key = append(w.key, k)
		w.keyVals = append(w.keyVals, row[j])
	}
	var srcCols, srcVals []string
	switch {
	case isForced && !was.found, !isForced && it.Op == CarryAdded:
		w.absent = true
	case isForced:
		srcCols, srcVals = carryLiveColumns(it), was.row
	default:
		srcCols, srcVals = it.RestoredColumns, it.Restored
	}
	if missing {
		// The live table has no such key column, so no live row holds this key.
		if w.absent {
			return w, false, nil
		}
		return w, false, fmt.Errorf("carry-over apply: %s item %s: a key column is not in the live table: %w", it.Table, it.Key, ErrBadRequest)
	}
	for i, c := range srcCols {
		if i >= len(srcVals) {
			break
		}
		if !live(c) || carryUnread(it.Table, c) {
			continue
		}
		w.cols = append(w.cols, c)
		w.vals = append(w.vals, srcVals[i])
	}
	return w, true, nil
}

// carryCheck writes, for each table, the check that every item's live row still reads
// as expected (carryWantOf). Expected values are loaded through COPY into a temp table
// typed like the live columns, and both sides are compared as text, so a value is
// compared in the form Rows reads it: a value written differently but read the same
// passes. Any item that differs raises carryChangedMessage, so nothing is written.
func carryCheck(s *carryScript, plan *carryApplyPlan, rels map[string]carryRel, items []CarryItem, forced map[string]carryLive, role carryRole) error {
	type group struct {
		rel   carryRel
		want  carryWant
		items []CarryItem
		rows  [][]string
	}
	var groups []*group
	index := map[string]*group{}
	for _, it := range items {
		r := rels[it.Table]
		w, ok, err := carryWantOf(r, it, forced)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		how := strconv.FormatBool(w.absent)
		if w.counted {
			how = "counted"
		}
		sig := strings.Join([]string{it.Table, how, strings.Join(w.key, "\x01"), strings.Join(w.cols, "\x01")}, "\x00")
		g := index[sig]
		if g == nil {
			g = &group{rel: r, want: w}
			index[sig] = g
			groups = append(groups, g)
		}
		g.items = append(g.items, it)
		row := append(append([]string{}, w.keyVals...), w.vals...)
		if w.counted {
			row = append(row, strconv.Itoa(w.count))
		}
		g.rows = append(g.rows, row)
	}
	for gi, g := range groups {
		tmp := fmt.Sprintf("carry_check_%d", gi)
		var sel, names, cond []string
		for i, k := range g.want.key {
			name := fmt.Sprintf("carry_k%d", i)
			sel = append(sel, ledgerseal.QuoteIdent(k)+" AS "+name)
			names = append(names, name)
			cond = append(cond, "carry_t."+ledgerseal.QuoteIdent(k)+" = carry_d."+name)
		}
		for i, c := range g.want.cols {
			name := fmt.Sprintf("carry_v%d", i)
			sel = append(sel, ledgerseal.QuoteIdent(c)+" AS "+name)
			names = append(names, name)
			cond = append(cond, "carry_t."+ledgerseal.QuoteIdent(c)+"::text IS NOT DISTINCT FROM carry_d."+name+"::text")
		}
		if g.want.counted {
			// carry_n is the number of live copies the item expects; no live column is
			// named like the carry_k and carry_v columns beside it in this temp table.
			sel = append(sel, "0::bigint AS carry_n")
			names = append(names, "carry_n")
		}
		s.mark(g.rel.full())
		// The expected values are typed like the live columns, so loading and comparing
		// them can run a module's domain checks: the check runs as the table's owner.
		s.add(role.as(g.rel))
		s.add(fmt.Sprintf("%s AS SELECT %s FROM %s WITH NO DATA;\n", s.createAs(tmp), strings.Join(sel, ", "), g.rel.quoted()))
		s.add(fmt.Sprintf("COPY %s (%s) FROM STDIN;\n", s.tmp(tmp), strings.Join(names, ", ")))
		for i, row := range g.rows {
			line, err := carryLine(row)
			if err != nil {
				return fmt.Errorf("carry-over apply: %s item %s: %w", g.items[i].Table, g.items[i].Key, err)
			}
			s.add(line)
			plan.copies[tmp] = append(plan.copies[tmp], g.items[i].Key)
		}
		s.add("\\.\n")
		if g.want.counted {
			// Copies of a row with no key are counted: the live table must hold exactly
			// the number each item expects, so a copy added or removed since the job
			// checked it stops the write.
			s.add(carryRaise(fmt.Sprintf("EXISTS (SELECT 1 FROM %s AS carry_d WHERE (SELECT count(*) FROM %s AS carry_t WHERE %s) <> carry_d.carry_n)",
				s.tmp(tmp), g.rel.only(), strings.Join(cond, " AND ")), carryChangedMessage))
			s.add(role.reset())
			continue
		}
		found := fmt.Sprintf("EXISTS (SELECT 1 FROM %s AS carry_t WHERE %s)", g.rel.only(), strings.Join(cond, " AND "))
		if !g.want.absent {
			found = "NOT " + found
		}
		s.add(carryRaise(fmt.Sprintf("EXISTS (SELECT 1 FROM %s AS carry_d WHERE %s)", s.tmp(tmp), found), carryChangedMessage))
		s.add(role.reset())
	}
	return nil
}

// carryDerived are the core tables that only project other rows, which the core fills
// again from the rows they copy: the billing report projections (billing_unbilled and
// billing_aging, one row per billing record, dropped with it by ON DELETE CASCADE), the
// version counters of those projections, the trust balance cache (RebuildBalances writes
// it from the ledger) and the Files search text (written from a file's newest Markdown
// copy). Carry-over leaves them out (carrySkip), so a carried delete can never choose
// their rows, and a row there that points at a deleted row is cleanup the foreign key
// was made to do, not work staff saved. The other tables carrySkip leaves out are not
// on this list: sessions, sign-in secrets, edit locks, saved requests, outboxes,
// delivery cursors and the trust balance checks still owed record something that
// happened, which nothing rebuilds, so a delete that one of their rows points at is still
// refused. Matched on the schema-qualified name.
var carryDerived = []string{
	"core.billing_aging",
	"core.billing_projection_versions",
	"core.billing_unbilled",
	"core.file_search_text",
	"core.trust_balance_cache",
}

// carryRefChildren are the foreign keys that a check before a delete from r must look
// through: every live table's key that points at r, whatever its ON DELETE action,
// except a derived table's (carryDerived) whose key cleans its row up (ON DELETE CASCADE
// or SET NULL): replaying the delete of a billable time entry that no invoice bills yet
// drops its billing_unbilled row as the core's delete does. A derived row whose key
// would stop the delete (RESTRICT, NO ACTION, SET DEFAULT) still counts. Sorted by child
// table, then by the key's place on it.
func carryRefChildren(rels map[string]carryRel, r carryRel) []carryRefChild {
	var names []string
	for name := range rels {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []carryRefChild
	for _, name := range names {
		child := rels[name]
		for _, fk := range child.FKs {
			if fk.ref() != r.full() || len(fk.Columns) == 0 || len(fk.Columns) != len(fk.RefColumns) {
				continue
			}
			if (fk.Del == "c" || fk.Del == "n") && slices.Contains(carryDerived, child.full()) {
				continue
			}
			out = append(out, carryRefChild{child: child, fk: fk})
		}
	}
	return out
}

// carryRefChild is a table that points at another through fk.
type carryRefChild struct {
	child carryRel
	fk    carryFK
}

// carryRefCheck writes the check, run just before a delete, that no row of a table the
// session owns points through a foreign key (carryRefChildren) at a row the delete
// removes. Deletes run children first, so a child the job deletes too is gone by then;
// in a table that points at itself, a row the same delete removes doesn't count. A row
// that points there raises carryPointedMessage, so nothing is written and nothing
// cascades. A table of another owner is checked in that owner's session
// (carryRefCheckForeign), against the key values as data, so no session reads a table
// of another owner and no statement here changes role.
func carryRefCheck(s *carryScript, rels map[string]carryRel, r carryRel, g *carryWriteGroup, tmp string, sess carryPart) {
	for _, rc := range carryRefChildren(rels, r) {
		if !sess.owns(rc.child) {
			continue
		}
		carryRefCheckLocal(s, r, g, tmp, rc)
	}
}

// carryRefCheckLocal is carryRefCheck for one child table of the same owner: it reads the
// key values the child points at from the live rows being deleted and looks for a child
// row that holds one of them.
func carryRefCheckLocal(s *carryScript, r carryRel, g *carryWriteGroup, tmp string, rc carryRefChild) {
	var match, self []string
	if g.cols != nil {
		for _, c := range g.key {
			q := ledgerseal.QuoteIdent(c)
			match = append(match, "carry_t."+q+"::text IS NOT DISTINCT FROM carry_d."+q+"::text")
		}
	} else {
		cmp := " = "
		if strings.Join(g.key, "\x00") != strings.Join(r.Key, "\x00") {
			cmp = " IS NOT DISTINCT FROM "
		}
		for _, c := range g.key {
			q := ledgerseal.QuoteIdent(c)
			match = append(match, "carry_t."+q+cmp+"carry_d."+q)
			self = append(self, "carry_c."+q+cmp+"carry_e."+q)
		}
	}
	selfSQL := ""
	if len(self) > 0 && rc.child.full() == r.full() {
		selfSQL = " AND NOT EXISTS (SELECT 1 FROM " + s.tmp(tmp) + " AS carry_e WHERE " + strings.Join(self, " AND ") + ")"
	}
	var parent, cond []string
	for i := range rc.fk.Columns {
		parent = append(parent, fmt.Sprintf("carry_t.%s AS carry_p%d", ledgerseal.QuoteIdent(rc.fk.RefColumns[i]), i))
		cond = append(cond, fmt.Sprintf("carry_c.%s = carry_k.carry_p%d", ledgerseal.QuoteIdent(rc.fk.Columns[i]), i))
	}
	s.add(carryRaise(fmt.Sprintf("EXISTS (SELECT 1 FROM %s AS carry_c JOIN (SELECT %s FROM %s AS carry_t JOIN %s AS carry_d ON %s) AS carry_k ON %s%s)",
		rc.child.only(), strings.Join(parent, ", "), r.only(), s.tmp(tmp), strings.Join(match, " AND "), strings.Join(cond, " AND "), selfSQL), carryPointedMessage))
}

// carryRefCheckForeign writes, in the session of a child table's owner, the reference
// check for a delete another session makes from a parent table of another owner: the key
// values the child may point at, read from the rows the restore left (the parent's
// session checks inside its write that the live rows still read so), are loaded by COPY
// into a temp table of text, and a child row that holds one of them raises
// carryPointedMessage. Values are compared as text, the form they were read in. The
// session never reads the parent table, and no statement changes role.
func carryRefCheckForeign(s *carryScript, plan *carryApplyPlan, fc carryForeignCheck, n int) error {
	tmp := fmt.Sprintf("carry_ref_%d", n)
	var cols, cond []string
	for i := range fc.fk.Columns {
		name := fmt.Sprintf("carry_p%d", i)
		cols = append(cols, name)
		cond = append(cond, fmt.Sprintf("carry_c.%s::text = carry_k.%s", ledgerseal.QuoteIdent(fc.fk.Columns[i]), name))
	}
	s.mark(fc.child.full())
	defs := make([]string, len(cols))
	for i, c := range cols {
		defs[i] = c + " text"
	}
	s.add(s.createCols(tmp, strings.Join(defs, ", ")) + ";\n")
	s.add(fmt.Sprintf("COPY %s (%s) FROM STDIN;\n", s.tmp(tmp), strings.Join(cols, ", ")))
	for i, row := range fc.values {
		line, err := carryLine(row)
		if err != nil {
			return fmt.Errorf("carry-over apply: %s item %s: %w", fc.fk.ref(), fc.keys[i], err)
		}
		s.add(line)
		plan.copies[tmp] = append(plan.copies[tmp], fc.keys[i])
	}
	s.add("\\.\n")
	s.add(carryRaise(fmt.Sprintf("EXISTS (SELECT 1 FROM %s AS carry_c JOIN %s AS carry_k ON %s)",
		fc.child.only(), s.tmp(tmp), strings.Join(cond, " AND ")), carryPointedMessage))
	return nil
}

// carryTakenMessage is the fixed text the apply script raises when an append-only row
// it carries was kept out by a different row holding the same unique values.
const carryTakenMessage = "carry-over row taken by a later row"

// carryLiteral quotes v as an SQL string literal. A value that holds a backslash is
// written as an escape string (E'...') with each backslash doubled, so it reads the same
// whatever standard_conforming_strings says, to the server and to psql, which reads the
// script before the server does: no backslash in it can end the literal or start a
// psql command.
func carryLiteral(v string) string {
	q := strings.ReplaceAll(v, "'", "''")
	if strings.Contains(v, `\`) {
		return "E'" + strings.ReplaceAll(q, `\`, `\\`) + "'"
	}
	return "'" + q + "'"
}

// carryUpsert writes an upsert group as the table's owner (app for a sealed ledger table;
// carryAsSQL): the rows go into a temp table typed like the live columns, so even that load
// runs a module's domain checks with the module's rights; then the insert and what
// follows it, and the role is reset.
func carryUpsert(s *carryScript, r carryRel, g *carryWriteGroup, tmp string, role carryRole) error {
	list := carryColumnList(g.cols, "")
	s.add(role.as(r))
	if portableImportReservation(r.full()) {
		// A generated provisional identity can be finalized by carry-over
		// just as it can by staging an upload. Keep its legacy candidate and
		// finalize before any carried receipt becomes visible to Core.
		s.add(`UPDATE core.portable_installation_identity SET provisional = FALSE
			WHERE singleton AND provisional AND NOT registration_recovery;
`)
		// A missing identity or pending registration proof still needs Core.
		s.add(carryRaise(`NOT EXISTS (SELECT 1 FROM core.portable_installation_identity
			WHERE singleton AND NOT provisional AND NOT registration_recovery FOR SHARE)`, carryPortableIdentityPending))
	}
	s.add(fmt.Sprintf("%s AS SELECT %s FROM %s WITH NO DATA;\n", s.createAs(tmp), list, r.quoted()))
	s.add(fmt.Sprintf("COPY %s (%s) FROM STDIN;\n", s.tmp(tmp), list))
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
	stmt := fmt.Sprintf("INSERT INTO %s (%s)%s SELECT %s FROM %s", r.quoted(), list, override, list, s.tmp(tmp))
	switch {
	case r.appendOnly():
		stmt += " ON CONFLICT DO NOTHING"
	case r.full() == "core.mycase_matter_mapping":
		// Added mappings use INSERT. A changed mapping passed the locked
		// restored-row comparison and may only reinstate a saved block.
		if g.items[0].Op == CarryChanged {
			stmt += ` ON CONFLICT ("dataset_id", "case_id") DO UPDATE SET "case_conflict" = TRUE`
		}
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
	if slices.ContainsFunc(g.items, carryPortableAudit) {
		// Both tables are writable by the core role in this transaction.
		// Mark only inserted rows. A matching audit already in the backup
		// retains its original classification.
		s.add("WITH imported_audit AS (" + stmt + " RETURNING id, entity) " +
			"INSERT INTO core.portable_recovered_audit (audit_id) SELECT id FROM imported_audit " +
			"WHERE entity LIKE 'portable!_import!_%' ESCAPE '!' " +
			"OR entity IN ('portable_contact_approval', 'portable_document_approval') ON CONFLICT DO NOTHING;\n")
	} else {
		s.add(stmt + ";\n")
	}
	if r.appendOnly() {
		// ON CONFLICT DO NOTHING keeps a row already there, but a row staff saved after
		// the restore can hold the same unique values (a file's version number) and differ.
		// Then the carried row was never written, so the job stops and writes nothing.
		var same []string
		for _, c := range g.cols {
			q := ledgerseal.QuoteIdent(c)
			same = append(same, "carry_r."+q+"::text IS NOT DISTINCT FROM carry_t."+q+"::text")
		}
		s.add(carryRaise(fmt.Sprintf("EXISTS (SELECT 1 FROM %s AS carry_t WHERE NOT EXISTS (SELECT 1 FROM %s AS carry_r WHERE %s))",
			s.tmp(tmp), r.only(), strings.Join(same, " AND ")), carryTakenMessage))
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
		s.add(fmt.Sprintf("UPDATE %s AS carry_t SET indexed = 0 FROM %s AS carry_w WHERE %s;\n", r.quoted(), s.tmp(tmp), strings.Join(on, " AND ")))
	}
	s.add(role.reset())
	return nil
}

// carryDelete writes a delete group: the keys go into a temp table as the table's owner
// (carryAsSQL, or the module's session; the load can run a module's domain checks), the
// check that no row of a table the session owns points at a row being deleted runs
// (carryRefCheck), and the deletes run as the owner again, and the role is reset.
func carryDelete(s *carryScript, rels map[string]carryRel, r carryRel, g *carryWriteGroup, tmp string, sess carryPart) error {
	role := sess.role
	whole := g.cols != nil
	cols := g.key
	extra := []string{}
	idx := ""
	if whole {
		idx = carryTempName(r.columnNames(), "carry_item")
		extra = append(extra, idx)
	}
	all := append(append([]string{}, extra...), cols...)
	s.add(role.as(r))
	if whole {
		s.add(fmt.Sprintf("%s AS SELECT 0::integer AS %s, %s FROM %s WITH NO DATA;\n",
			s.createAs(tmp), ledgerseal.QuoteIdent(idx), carryColumnList(cols, ""), r.quoted()))
	} else {
		s.add(fmt.Sprintf("%s AS SELECT %s FROM %s WITH NO DATA;\n", s.createAs(tmp), carryColumnList(cols, ""), r.quoted()))
	}
	s.add(fmt.Sprintf("COPY %s (%s) FROM STDIN;\n", s.tmp(tmp), carryColumnList(all, "")))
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
	s.add(role.reset())
	carryRefCheck(s, rels, r, g, tmp, sess)
	s.add(role.as(r))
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
		s.add(fmt.Sprintf("DELETE FROM %s AS carry_t USING %s AS carry_d WHERE %s;\n", r.only(), s.tmp(tmp), strings.Join(on, " AND ")))
		s.add(role.reset())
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
		s.add(fmt.Sprintf("DELETE FROM %s AS carry_t WHERE (carry_t.tableoid, carry_t.ctid) = (SELECT carry_s.tableoid, carry_s.ctid FROM %s AS carry_s, %s AS carry_d WHERE carry_d.%s = %d AND %s LIMIT 1);\n",
			r.only(), r.only(), s.tmp(tmp), ledgerseal.QuoteIdent(idx), i, strings.Join(on, " AND ")))
	}
	s.add(role.reset())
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
	carryErrCopy  = regexp.MustCompile(`COPY (?:` + carryScratchPrefix + `)?(carry_(?:check_|ref_)?\d+), line (\d+)`)
)

// carryCommitTable records, in the same transaction as the rows, each job whose write
// committed, so a supervisor restarted mid-job reads whether it did instead of guessing
// from the live rows. It is never carried over.
const carryCommitTable = "core.togavsu_carry_commit"

// buildCarryCommitTable makes carryCommitTable when it is missing, and lets app write
// commit records and read them in a backup. Togavsu's database has the core schema; the DO
// block only creates it, and lets app use it, for a database without one. It reads no
// table and names no value from the database, so it runs no module code.
func buildCarryCommitTable(app string) string {
	grantSchema, grantTable := "", ""
	if app != "" {
		grantSchema = " GRANT USAGE ON SCHEMA core TO " + ledgerseal.QuoteIdent(app) + ";"
		grantTable = "GRANT SELECT, INSERT ON " + carryCommitTable + " TO " + ledgerseal.QuoteIdent(app) + ";\n"
	}
	return carrySession +
		carryDo("BEGIN IF to_regnamespace('core') IS NULL THEN CREATE SCHEMA core;"+grantSchema+" END IF; END") +
		"CREATE TABLE IF NOT EXISTS " + carryCommitTable + " (job_id text PRIMARY KEY, committed_at timestamptz NOT NULL DEFAULT now());\n" +
		grantTable
}

// Apply writes the items in one transaction, with job's row in carryCommitTable. The
// transaction locks the tables it writes, checks each item against forced (the live
// rows the admin chose to replace) or the restored row, refuses a delete that a row it
// keeps still points at, and writes each table as its owner (buildCarryApply). Any
// error rolls the whole transaction back; the error names the table, and the item when
// psql's report shows it. A job that writes a module's records, or whose delete a
// module's rows may point at, is written in steps instead, one session per owner, each
// module's signed in as the module, committed together (applyStaged); each step has a
// record of its job's commit (carryWaveRecord).
func (p PsqlCarry) Apply(ctx context.Context, job string, items []CarryItem, forced map[string]carryLive) error {
	if len(items) == 0 {
		return nil
	}
	if job == "" {
		return fmt.Errorf("carry-over apply: no job id: %w", ErrBadRequest)
	}
	sw, err := p.planStaged(ctx, items, forced, carryHooksOf(ctx).locked)
	if err != nil {
		return err
	}
	if sw.staged {
		return p.applyStaged(ctx, job, items, forced, sw)
	}
	rels := sw.rels
	storage, _ := ctx.Value(carryStorageKey{}).(map[string]carryStorageCheck)
	plan, err := buildCarryPart(rels, carryPart{items: items, role: carryRole{ledger: p.App}, storage: storage}, forced)
	if err != nil {
		return err
	}
	script, ok := strings.CutSuffix(plan.script.b.String(), "COMMIT;\n")
	if !ok {
		return fmt.Errorf("carry-over apply: the script has no commit")
	}
	// The commit table is made, and opened to app, in the admin's session first: the
	// write's session, logged in as app, may have no right to create it, and a table an
	// earlier write made as the admin is the admin's. Every write before the insert reset
	// its role, so the commit row is written as the session role.
	if _, stderr, err := p.run(ctx, buildCarryCommitTable(p.App)); err != nil {
		return fmt.Errorf("carry-over apply: commit record table: psql: %w: %s", err, carryPsqlError(stderr))
	}
	script += "INSERT INTO " + carryCommitTable + " (job_id) VALUES (" + carryLiteral(job) + ");\nCOMMIT;\n"
	// The session is named for the job, so when its answer is lost Committed can see
	// whether the transaction is still open before it reads the commit record. Module
	// code runs in it (triggers, domain checks, defaults), so it logs in as the core's
	// role (runApp), never as the admin.
	_, stderr, err := p.runApp(ctx, "SET application_name = "+carryLiteral(carryWriteName(job))+";\n"+script)
	if err == nil {
		return nil
	}
	if strings.Contains(stderr, carryLockBusyMessage) {
		err = errors.Join(ErrCarryLockBusy, err)
	}
	return fmt.Errorf("carry-over apply%s: psql: %w: %s", plan.where(stderr), err, carryPsqlError(stderr))
}

// ErrCarryLockBusy is a write that found a table it writes held by another open
// transaction, such as a module's. Nothing was written; the job may try again.
var ErrCarryLockBusy = errors.New("a table was in use by another writer")

// carryLockBusyMessage is the text PostgreSQL gives when LOCK TABLE ... NOWAIT finds
// the table held (SQLSTATE 55P03).
const carryLockBusyMessage = "could not obtain lock on relation"

// carryWriteName is the application_name of the session that writes job.
func carryWriteName(job string) string {
	return "togavsu-carry-" + job
}

// ErrCarryWriteOpen is a commit check that found the job's write session still in the
// database: its transaction may still commit, so no outcome can be recorded yet.
var ErrCarryWriteOpen = errors.New("the write's database session has not ended yet")

// Committed reports whether job's write committed: its row is in carryCommitTable. job
// is a job's id, or a step's record (carryWaveRecord). A write whose answer was lost can
// still be committing, so the record is read only once the database shows no session of
// that write left and no transaction it prepared (ErrCarryWriteOpen until then); after
// that the transaction has ended one way or the other and the record settles it.
func (p PsqlCarry) Committed(ctx context.Context, job string) (bool, error) {
	name := carryWriteName(job)
	open, err := p.openWrite(ctx, name)
	if err != nil {
		return false, fmt.Errorf("carry-over commit check: %w", err)
	}
	if open {
		return false, ErrCarryWriteOpen
	}
	// A prepared transaction of the write can still commit or roll back: no outcome
	// is read while one is left (EndPrepared settles them).
	gids, err := p.prepared(ctx, name)
	if err != nil {
		return false, fmt.Errorf("carry-over commit check: %w", err)
	}
	if len(gids) > 0 {
		return false, ErrCarryWriteOpen
	}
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
	if strings.Contains(msg, carryPortableIdentityPending) {
		return carryPortableIdentityPending
	}
	if strings.Contains(msg, carryTakenMessage) {
		return "a record saved after the restore already holds the same unique values, such as a file's version number, so a record couldn't be written"
	}
	if strings.Contains(msg, carryStorageChanged) {
		return "a file's storage configuration changed while Togavsu was verifying or bringing it back. Try again to check its contents at the current destination"
	}
	if strings.Contains(msg, carryChangedMessage) {
		return "a record changed while Togavsu was bringing records back, so nothing was written"
	}
	if strings.Contains(msg, carryLockBusyMessage) {
		return "a module was writing to the same records at that moment, so nothing was written"
	}
	if strings.Contains(msg, carryPointedMessage) {
		return "a record saved after the restore still points to one being removed, so nothing was written"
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

const carryPortableIdentityPending = "portable imports can be brought back once the restored database has established its import identity"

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
