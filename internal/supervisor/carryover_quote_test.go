package supervisor

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// carryTestDollar matches a dollar-quote tag where one can start.
var carryTestDollar = regexp.MustCompile(`^\$([A-Za-z_][A-Za-z0-9_]*)?\$`)

func carryTestIdentByte(c byte) bool {
	return c == '_' || c == '$' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// carryTestLex reads sql the way psql and the server read it: string literals (with
// backslash escapes in E'...' strings), quoted identifiers, dollar-quoted bodies and, after
// a line ending FROM STDIN;, COPY data up to \. on its own line. It returns which bytes
// are inside one of those, and the dollar-quoted bodies, in order. A literal, identifier
// or body that never ends is an error.
func carryTestLex(sql string) (quoted []bool, bodies []string, err error) {
	quoted = make([]bool, len(sql))
	mark := func(from, to int) {
		for k := from; k < to; k++ {
			quoted[k] = true
		}
	}
	lineStart := 0
	inCopy := false
	for i := 0; i < len(sql); {
		if inCopy {
			end := strings.IndexByte(sql[i:], '\n')
			if end < 0 {
				return nil, nil, fmt.Errorf("COPY data never ends:\n%s", sql)
			}
			mark(i, i+end+1)
			if sql[i:i+end] == `\.` {
				inCopy = false
			}
			i += end + 1
			lineStart = i
			continue
		}
		c := sql[i]
		switch {
		case c == '\n':
			if strings.HasSuffix(sql[lineStart:i], "FROM STDIN;") {
				inCopy = true
			}
			i++
			lineStart = i
		case c == '\'':
			esc := i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e') && (i < 2 || !carryTestIdentByte(sql[i-2]))
			j := i + 1
			for {
				if j >= len(sql) {
					return nil, nil, fmt.Errorf("a literal never ends:\n%s", sql)
				}
				if esc && sql[j] == '\\' {
					j += 2
					continue
				}
				if sql[j] == '\'' {
					if j+1 < len(sql) && sql[j+1] == '\'' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			mark(i, j+1)
			i = j + 1
		case c == '"':
			j := i + 1
			for {
				if j >= len(sql) {
					return nil, nil, fmt.Errorf("an identifier never ends:\n%s", sql)
				}
				if sql[j] == '"' {
					if j+1 < len(sql) && sql[j+1] == '"' {
						j += 2
						continue
					}
					break
				}
				j++
			}
			mark(i, j+1)
			i = j + 1
		case c == '$' && (i == 0 || !carryTestIdentByte(sql[i-1])):
			tag := carryTestDollar.FindString(sql[i:])
			if tag == "" {
				i++
				continue
			}
			k := strings.Index(sql[i+len(tag):], tag)
			if k < 0 {
				return nil, nil, fmt.Errorf("a dollar quote never ends:\n%s", sql)
			}
			bodies = append(bodies, sql[i+len(tag):i+len(tag)+k])
			mark(i, i+len(tag)+k+len(tag))
			i += len(tag) + k + len(tag)
		default:
			i++
		}
	}
	return quoted, bodies, nil
}

// carryTestContained is an error when marker shows anywhere in sql outside a literal,
// a quoted identifier or a dollar-quoted body, at the top level or inside any body, or
// when a body (a DO block) ends anywhere but at its END. psql runs a backslash outside
// quotes as one of its commands, so at the top level a backslash outside quotes may only
// start an \echo line or be psql's \gset.
func carryTestContained(sql, marker string, top bool) error {
	quoted, bodies, err := carryTestLex(sql)
	if err != nil {
		return err
	}
	for at := 0; ; {
		i := strings.Index(sql[at:], marker)
		if i < 0 {
			break
		}
		if !quoted[at+i] {
			return fmt.Errorf("%q is outside quotes at byte %d:\n%s", marker, at+i, sql)
		}
		at += i + 1
	}
	if top {
		for i := 0; i < len(sql); i++ {
			if sql[i] != '\\' || quoted[i] {
				continue
			}
			line := sql[strings.LastIndexByte(sql[:i], '\n')+1:]
			if strings.HasPrefix(sql[i:], `\echo `) && strings.HasPrefix(line, `\echo `) || strings.HasPrefix(sql[i:], "\\gset\n") {
				continue
			}
			return fmt.Errorf("a backslash outside quotes at byte %d starts a psql command:\n%s", i, sql)
		}
	}
	for _, b := range bodies {
		if !strings.HasSuffix(strings.TrimSpace(b), "END") {
			return fmt.Errorf("a DO block ends early, before its END:\n%s\n\nscript:\n%s", b, sql)
		}
		if err := carryTestContained(b, marker, false); err != nil {
			return err
		}
	}
	return nil
}

// The checker itself catches a name that ends a fixed $carry$ block, a name outside
// quotes and a backslash command psql would run.
func TestCarryTestContainedCatchesBreakout(t *testing.T) {
	broken := []string{
		"DO $carry$ BEGIN PERFORM 'x$carry$EVIL'; END $carry$;\n",
		"DO $carry$ BEGIN PERFORM 1; END $carry$; SELECT EVIL;\n",
		"SELECT 'EVIL';\n\\! echo\n",
	}
	for _, sql := range broken {
		if err := carryTestContained(sql, "EVIL", true); err == nil {
			t.Fatalf("breakout not caught: %s", sql)
		}
	}
	if err := carryTestContained("DO $carry1$ BEGIN PERFORM 'x$carry$EVIL'; END $carry1$;\n", "EVIL", true); err != nil {
		t.Fatal(err)
	}
}

// carryTestEvilRels are tables whose names hold the dollar-quote tags carry-over uses, a
// backslash, quotes and what would end a statement, each marked EVIL.
func carryTestEvilRels() map[string]carryRel {
	parent := carryRel{Schema: `s$carry$EVIL\`, Name: `p$carry1$EVIL\';\q`, Kind: "r",
		Columns: []carryCol{{Name: `id$carry$EVIL\"`}, {Name: "name"}},
		Key:     []string{`id$carry$EVIL\"`}}
	child := carryRel{Schema: "app", Name: `c$carry$EVIL$$\`, Kind: "r",
		Columns: []carryCol{{Name: "id"}, {Name: "parent_id"}},
		Key:     []string{"id"},
		Refs:    []carryRelName{{Schema: parent.Schema, Name: parent.Name}}}
	return map[string]carryRel{parent.full(): parent, child.full(): child}
}

// A table, column, temp table or role name that holds $carry$, a backslash or a quote
// stays inside its quotes in every script carry-over sends through psql: no name can
// end a DO block early, end a literal or start a psql command.
func TestCarryScriptsKeepNamesQuoted(t *testing.T) {
	rels := carryTestEvilRels()
	var parent, child carryRel
	for _, r := range rels {
		if r.Schema == "app" {
			child = r
		} else {
			parent = r
		}
	}
	app := `app$carry$EVIL\'"`
	temp := `tmp$carry$EVIL\`

	// carryDo picks a tag the body lacks.
	if got := carryDo("BEGIN END"); got != "DO $carry$ BEGIN END $carry$;\n" {
		t.Fatalf("plain block %q", got)
	}
	if got := carryDo("BEGIN PERFORM '$carry$'; END"); !strings.HasPrefix(got, "DO $carry1$ ") || !strings.HasSuffix(got, " $carry1$;\n") {
		t.Fatalf("block %q", got)
	}
	if got := carryDo("BEGIN PERFORM '$carry$ $carry1$'; END"); !strings.HasPrefix(got, "DO $carry2$ ") {
		t.Fatalf("block %q", got)
	}

	pk := parent.Key[0]
	items := []CarryItem{
		{Key: "p-add", Table: parent.full(), Op: CarryAdded, KeyColumns: []string{pk}, SavedColumns: []string{pk, "name"}, Saved: []string{"3", "three"}},
		{Key: "p-chg", Table: parent.full(), Op: CarryChanged, KeyColumns: []string{pk}, SavedColumns: []string{pk, "name"}, Saved: []string{"1", "uno"},
			RestoredColumns: []string{pk, "name"}, Restored: []string{"1", "one"}},
		{Key: "p-del", Table: parent.full(), Op: CarryDeleted, KeyColumns: []string{pk},
			RestoredColumns: []string{pk, "name"}, Restored: []string{"2", "two"}},
		{Key: "c-add", Table: child.full(), Op: CarryAdded, KeyColumns: []string{"id"}, SavedColumns: []string{"id", "parent_id"}, Saved: []string{"5", "3"}},
	}
	plan, err := buildCarryApply(rels, items, nil, app)
	if err != nil {
		t.Fatal(err)
	}
	apply := plan.script.b.String()
	if !strings.Contains(apply, "DO $carry1$ ") || !strings.Contains(apply, "DO $carry2$ ") {
		t.Fatalf("the blocks naming these tables kept $carry$:\n%s", apply)
	}
	rows, err := buildCarryRows(rels, items, app)
	if err != nil {
		t.Fatal(err)
	}
	lookup, _, _, err := buildCarryLookup(rels, []CarryLookup{{Table: parent.full(), Column: pk, Values: []string{"1"}}}, app)
	if err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{
		"apply":        apply,
		"rows":         rows.script,
		"lookup":       lookup,
		"as owner":     carryAsSQL(parent, app, temp),
		"raise":        carryRaise("EXISTS (SELECT 1 FROM "+parent.only()+")", carryChangedMessage),
		"commit table": buildCarryCommitTable(app),
		"login roles":  buildCarryLoginRoles(app),
		"logins off":   buildCarryCut([]string{app}),
		"sessions":     buildCarryEnd([]string{app}),
		"logins on":    buildCarryRestore([]string{app}),
	}
	for name, sql := range scripts {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(sql, "EVIL") {
				t.Fatalf("no name made it into the script:\n%s", sql)
			}
			if err := carryTestContained(sql, "EVIL", true); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Written as the core's role, a sealed ledger table is locked in the strongest mode its
// INSERT right allows, and its sequence is moved as that role; the other tables are
// locked in EXCLUSIVE mode as their owners.
func TestCarryApplyScriptLocksLedgerAsApp(t *testing.T) {
	rels := carryTestRels()
	rels["core.audit_log"] = carryRel{Schema: "core", Name: "audit_log", Kind: "r",
		Columns: []carryCol{{Name: "id", Seq: "core.audit_log_id_seq"}, {Name: "msg"}}, Key: []string{"id"}}
	items := []CarryItem{
		{Key: "l-add", Table: "core.audit_log", Op: CarryAdded, SavedColumns: []string{"id", "msg"}, Saved: []string{"9", "m"}},
		{Key: "p-add", Table: "app.parent", Op: CarryAdded, SavedColumns: []string{"id", "name"}, Saved: []string{"3", "three"}},
	}
	plan, err := buildCarryApply(rels, items, nil, "togavsu_app")
	if err != nil {
		t.Fatal(err)
	}
	script := plan.script.b.String()
	asApp := `CASE WHEN o.rolname = 'togavsu_ledger_owner' THEN 'togavsu_app' ELSE o.rolname END`
	want := []string{
		`WHERE c.oid = '"app"."parent"'::regclass;`,
		"LOCK TABLE \"app\".\"parent\" IN EXCLUSIVE MODE NOWAIT;\nRESET ROLE;\n",
		asApp,
		`WHERE c.oid = '"core"."audit_log"'::regclass;`,
		"LOCK TABLE \"core\".\"audit_log\" IN ROW EXCLUSIVE MODE NOWAIT;\nRESET ROLE;\n",
		asApp,
		`WHERE c.oid = '"core"."audit_log"'::regclass;`,
		`SELECT setval('core.audit_log_id_seq'::regclass,`,
	}
	at := 0
	for _, w := range want {
		i := strings.Index(script[at:], w)
		if i < 0 {
			t.Fatalf("script lacks, in order:\n%s\n\nscript:\n%s", w, script)
		}
		at += i + len(w)
	}
	if strings.Contains(script, "THEN 'togavsu_ledger_owner'") || strings.Contains(script, "THEN NULL") {
		t.Fatalf("a statement runs as the ledger owner or the session role:\n%s", script)
	}
}
