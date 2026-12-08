package core

import (
	"database/sql"
	"errors"
	"net/http"
	"testing"
)

// TestExpenseMarkupUpgrade: a firm that stored a nonzero expense markup percent before
// markup became an option keeps marking up new expenses after the upgrade (migration
// 2050); a new firm starts with markup off; turning it off later stays off.
func TestExpenseMarkupUpgrade(t *testing.T) {
	f := newFin(t)
	enabled := func() string {
		t.Helper()
		var v string
		err := f.app.Pool.QueryRow(`SELECT value FROM core.settings WHERE key = 'billing.expense_markup_enabled'`).Scan(&v)
		if errors.Is(err, sql.ErrNoRows) {
			return "(not stored)"
		}
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	matter, _ := f.matter("Markup Upgrade Estate", "markup.upgrade@client.example", nil)
	expType := str(t, f.admin.must(http.StatusCreated, "POST", "/api/v1/expense-types", map[string]any{"name": "Upgrade copies"}).json, "id")
	newExpense := func() int64 {
		t.Helper()
		r := f.staff.must(http.StatusCreated, "POST", "/api/v1/expenses", map[string]any{
			"matter_id": matter, "incurred_on": "2026-12-01", "description": "copies",
			"amount_cents": 20_00, "expense_type_id": expType, "billable": true,
		})
		return num(t, r.json, "markup_percent")
	}

	// A new firm: markup is off, so a new expense bills at cost.
	if v := enabled(); v != "false" && v != "(not stored)" {
		t.Fatalf("new firm markup option = %q, want off", v)
	}
	if m := newExpense(); m != 0 {
		t.Fatalf("new firm expense markup = %d, want 0", m)
	}

	// The firm as it was before the upgrade: a stored 15% firm percent and no stored option.
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/billing.expense_markup_percent", map[string]any{"value": 15})
	super := f.superuser()
	if _, err := super.Exec(`DELETE FROM core.settings WHERE key = 'billing.expense_markup_enabled'`); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(`DELETE FROM core.schema_migrations WHERE owner = 'core' AND version = 2050`); err != nil {
		t.Fatal(err)
	}
	f.restart()
	if v := enabled(); v != "true" {
		t.Fatalf("upgraded firm markup option = %q, want true", v)
	}
	if m := newExpense(); m != 15 {
		t.Fatalf("upgraded firm expense markup = %d, want 15", m)
	}

	// The upgrade runs once: an admin who turns markup off keeps it off across a restart.
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/billing.expense_markup_enabled", map[string]any{"value": false})
	f.restart()
	if v := enabled(); v == "true" {
		t.Fatal("markup turned back on after a restart")
	}
	if m := newExpense(); m != 0 {
		t.Fatalf("expense markup after turning it off = %d, want 0", m)
	}
}
