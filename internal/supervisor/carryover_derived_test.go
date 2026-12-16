package supervisor

import (
	"strings"
	"testing"
)

// The review finding: replaying the delete of a billable time entry that no invoice
// bills yet met its billing_unbilled row, which points at it with ON DELETE CASCADE, and
// the delete guard failed the whole job. The guard leaves out a derived projection's row
// when its foreign key cleans it up, and still counts every other row.
func TestCarryRefCheckLetsDerivedRowsCascade(t *testing.T) {
	ref := func(del string) []carryFK {
		return []carryFK{{Schema: "core", Name: "billing_records", Columns: []string{"kind", "id"}, RefColumns: []string{"kind", "id"}, Del: del}}
	}
	rels := map[string]carryRel{
		"core.billing_records": {Schema: "core", Name: "billing_records", Kind: "r",
			Columns: []carryCol{{Name: "kind"}, {Name: "id"}, {Name: "body"}}, Key: []string{"kind", "id"}},
		// A derived table whose key cleans its rows up is left out of the check.
		"core.billing_unbilled": {Schema: "core", Name: "billing_unbilled", Kind: "r",
			Columns: []carryCol{{Name: "kind"}, {Name: "id"}}, FKs: ref("c")},
		// A derived table whose key would stop the delete still counts.
		"core.billing_aging": {Schema: "core", Name: "billing_aging", Kind: "r",
			Columns: []carryCol{{Name: "kind"}, {Name: "id"}}, FKs: ref("r")},
		// So does any other table, whatever its key does.
		"core.invoice_lines": {Schema: "core", Name: "invoice_lines", Kind: "r",
			Columns: []carryCol{{Name: "kind"}, {Name: "id"}}, FKs: ref("c")},
	}
	items := []CarryItem{{Key: "te-del", Table: "core.billing_records", Op: CarryDeleted, KeyColumns: []string{"kind", "id"},
		RestoredColumns: []string{"kind", "id", "body"}, Restored: []string{"time_entry", "t1", "{}"}}}
	plan, err := buildCarryApply(rels, items, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	script := plan.script.b.String()
	if strings.Contains(script, `FROM ONLY "core"."billing_unbilled" AS carry_c`) {
		t.Fatalf("script checks the derived table its key cleans up:\n%s", script)
	}
	for _, child := range []string{"billing_aging", "invoice_lines"} {
		if !strings.Contains(script, `FROM ONLY "core"."`+child+`" AS carry_c`) {
			t.Fatalf("script lacks the check of %s:\n%s", child, script)
		}
	}
	// The guard still runs before the delete, for every other foreign key.
	if i, j := strings.Index(script, carryPointedMessage), strings.Index(script, `DELETE FROM ONLY "core"."billing_records"`); i < 0 || j < 0 || i > j {
		t.Fatalf("guard missing or after the delete:\n%s", script)
	}
}

// Every derived table is one carry-over leaves out, so a carried delete never chooses
// its rows; only its foreign key's cleanup removes them.
func TestCarryDerivedTablesAreSkipped(t *testing.T) {
	for _, tbl := range carryDerived {
		if !CarrySkipped(tbl) {
			t.Fatalf("%s is derived but carried", tbl)
		}
	}
	for _, tbl := range []string{"core.sessions", "core.edit_locks", "core.trust_balance_checks", "core.mail_outbox", "core.core_idempotency"} {
		for _, d := range carryDerived {
			if d == tbl {
				t.Fatalf("%s records work nothing rebuilds and must stay guarded", tbl)
			}
		}
	}
}
