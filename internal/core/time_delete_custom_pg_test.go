package core

import (
	"context"
	"net/http"
	"testing"
)

// Codex checkpoint on PR 134: deleting a time entry deletes its custom field values in the
// same transaction, so none are left keyed to an entry that no longer exists.
func TestReleaseDeleteTimeEntryClearsCustomFields(t *testing.T) {
	f := newFin(t)
	open, _ := f.matter("Estate of Deleted Time", "", nil)
	phase := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/custom-field-definitions", map[string]any{
		"record_type": "time_entry", "key": "phase", "label": "Phase", "field_type": "text"}).json, "id")
	entry := f.timeEntry(open, 3, 100_00)
	keep := f.timeEntry(open, 2, 100_00)
	for _, id := range []string{entry, keep} {
		f.staff.must(http.StatusOK, "PUT", "/api/v1/time-entries/"+id+"/custom-fields",
			map[string]any{"values": []map[string]any{{"definition_id": phase, "key": "phase", "value": "Discovery"}}})
	}
	values := func(id string) int {
		return f.count(`SELECT COUNT(*) FROM practice_records WHERE kind = 'value' AND id = $1`, phase+"|"+id)
	}
	if values(entry) != 1 || values(keep) != 1 {
		t.Fatalf("stored values: %d %d", values(entry), values(keep))
	}
	if r := f.staff.do("DELETE", "/api/v1/time-entries/"+entry, nil); r.code != http.StatusNoContent {
		t.Fatalf("delete time entry: %d %s", r.code, r.body)
	}
	if values(entry) != 0 {
		t.Fatal("the deleted entry's custom field value is still stored")
	}
	if values(keep) != 1 {
		t.Fatal("another entry's value was deleted")
	}
	if g := f.atty.must(http.StatusOK, "GET", "/api/v1/time-entries/"+keep, nil); len(g.json["custom_fields"].([]any)) == 0 {
		t.Fatalf("the kept entry lost its value: %s", g.body)
	}
	if n := f.count(`SELECT COUNT(*) FROM audit_log WHERE entity_id = $1 AND field = 'custom:phase'`, entry); n < 2 {
		t.Fatalf("audit rows for the value: %d", n)
	}
}

// Codex checkpoint on PR 134 (d483e7b2): an older expense stored as cost plus markup is
// rewritten as its flat amount at start, in billing_records and in core.expenses, which
// modules read.
func TestReleaseOlderExpenseFlattenedInCoreRows(t *testing.T) {
	f := newFin(t)
	open, _ := f.matter("Estate of Older Expense", "", nil)
	expType := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/expense-types", map[string]any{"name": "AI"}).json, "id")
	id := str(t, f.staff.must(http.StatusCreated, "POST", "/api/v1/expenses", map[string]any{"matter_id": open,
		"incurred_on": "2026-06-02", "description": "AI drafting", "amount_cents": 8_00, "expense_type_id": expType, "billable": true}).json, "id")
	ctx := context.Background()
	// Store it as the old code did: the cost and a 25 percent markup, in both places.
	if _, err := f.app.Pool.ExecContext(ctx, `UPDATE billing_records SET body = jsonb_set(jsonb_set(body::jsonb, '{AmountCents}', '800'), '{MarkupPercent}', '25')::text
WHERE kind = 'expense' AND id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.app.Pool.ExecContext(ctx, `UPDATE core.expenses SET amount_cents = 800, markup_percent = 25 WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := f.app.Billing.FlattenExpenses(ctx); err != nil {
		t.Fatal(err)
	}
	var amount int64
	var markup int
	if err := f.app.Pool.QueryRowContext(ctx, `SELECT amount_cents, markup_percent FROM core.expenses WHERE id = $1`, id).Scan(&amount, &markup); err != nil {
		t.Fatal(err)
	}
	if amount != 10_00 || markup != 0 {
		t.Fatalf("core.expenses after the rewrite: %d %d", amount, markup)
	}
	if f.count(`SELECT COUNT(*) FROM billing_records WHERE kind = 'expense' AND id = $1 AND (body::jsonb->>'AmountCents')::int = 1000 AND (body::jsonb->>'MarkupPercent')::int = 0`, id) != 1 {
		t.Fatal("billing_records keeps the cost and markup")
	}
	if g := f.staff.must(http.StatusOK, "GET", "/api/v1/expenses/"+id, nil); num(t, g.json, "amount_cents") != 10_00 {
		t.Fatalf("API amount: %s", g.body)
	}
}
