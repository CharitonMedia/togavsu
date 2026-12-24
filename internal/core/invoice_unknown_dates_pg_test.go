package core

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

// TestInvoiceUnknownDateColumnsOnCore: core.invoices mirrors the markers for unknown sent
// and paid dates. Migration 2540 copies the unknown sent dates earlier imports recorded and
// leaves their paid dates unmarked.
func TestInvoiceUnknownDateColumnsOnCore(t *testing.T) {
	f := newFin(t)
	m, _ := f.matter("Mirror Dates Matter", "mirror@example.com", nil)
	paid := func(number string, dates map[string]any) string {
		t.Helper()
		item := map[string]any{
			"matter_id": m, "number": number, "issued_on": "2023-06-01", "status": "paid",
			"lines":          []any{map[string]any{"kind": "flat_fee", "description": "Fee", "amount_cents": 100_00}},
			"subtotal_cents": 100_00, "adjustment_cents": 0, "interest_cents": 0, "total_cents": 100_00,
			"amount_paid_cents": 100_00, "balance_due_cents": 0, "write_off_cents": 0,
		}
		for k, v := range dates {
			item[k] = v
		}
		r := f.atty.must(http.StatusCreated, "POST", "/api/v1/invoices:bulk", map[string]any{"items": []any{item}})
		return str(t, r.json["data"].([]any)[0].(map[string]any), "id")
	}
	unknown := paid("MIR-1", nil)
	known := paid("MIR-2", map[string]any{"sent_at": "2023-06-02", "paid_at": "2023-06-21"})
	want := func(step, id string, sent, paid int) {
		t.Helper()
		var gotSent, gotPaid int
		if err := f.app.Pool.QueryRow(`SELECT sent_at_unknown, paid_at_unknown FROM invoices WHERE id = $1`, id).Scan(&gotSent, &gotPaid); err != nil {
			t.Fatal(err)
		}
		if gotSent != sent || gotPaid != paid {
			t.Fatalf("%s: sent_at_unknown %d paid_at_unknown %d, want %d %d", step, gotSent, gotPaid, sent, paid)
		}
	}
	want("import", unknown, 1, 1)
	want("import", known, 0, 0)

	raw, err := os.ReadFile("../billing/migrations/2540_invoice_unknown_dates.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(raw), "-- +goose Down")
	if !ok {
		t.Fatal("migration 2540 has no down section")
	}
	for _, stmt := range []string{down, up} {
		if _, err := f.app.Pool.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	want("upgrade", unknown, 1, 0)
	want("upgrade", known, 0, 0)
}
