package core

import (
	"net/http"
	"strings"
	"testing"
)

// TestTrustEntriesLinkInvoiceOnCore: the trust screens link an entry to its own invoice for
// staff who can read it, show nothing for an unlinked entry, and drop the link when the
// invoice is not on the entry's matter. Balances and the ledger do not change.
func TestTrustEntriesLinkInvoiceOnCore(t *testing.T) {
	f := newFin(t)
	m1, c1 := f.matter("Trust Link Matter 1", "link1@example.com", nil)
	m2, _ := f.matter("Trust Link Matter 2", "link2@example.com", nil)
	invoice := func(matter, number string) string {
		t.Helper()
		r := f.atty.must(http.StatusCreated, "POST", "/api/v1/invoices:bulk", map[string]any{"items": []any{map[string]any{
			"matter_id": matter, "number": number, "issued_on": "2023-04-01", "sent_at": "2023-04-02", "status": "sent",
			"lines":          []any{map[string]any{"kind": "flat_fee", "description": "Fee", "amount_cents": 300_00}},
			"subtotal_cents": 300_00, "adjustment_cents": 0, "interest_cents": 0, "total_cents": 300_00,
			"amount_paid_cents": 0, "balance_due_cents": 300_00, "write_off_cents": 0,
		}}})
		return str(t, r.json["data"].([]any)[0].(map[string]any), "id")
	}
	linked, other := invoice(m1, "LINK-1"), invoice(m1, "LINK-2")
	f.post(f.staff, m1, c1, "deposit", 500_00)
	link := `<a href="/billing/invoices/` + linked + `">LINK-1</a>`
	pages := []string{"/trust/ledger", "/trust/matters/" + m1}
	for _, path := range pages {
		if page := f.staff.must(http.StatusOK, "GET", path, nil).body; strings.Contains(page, `href="/billing/invoices/`+linked) || strings.Contains(page, `href="/billing/invoices/`+other) {
			t.Fatalf("%s links an unlinked entry to an invoice:\n%s", path, page)
		}
	}

	f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+linked+"/apply-trust", map[string]any{
		"client_id": c1, "trust_account_id": f.account, "amount_cents": 300_00})
	for _, path := range pages {
		for name, who := range map[string]*client{"attorney": f.atty, "staff": f.staff, "accountant": f.acct} {
			page := who.must(http.StatusOK, "GET", path, nil).body
			if strings.Count(page, link) != 1 || strings.Contains(page, `href="/billing/invoices/`+other) {
				t.Fatalf("%s for %s: want one link to LINK-1 and none to LINK-2:\n%s", path, name, page)
			}
		}
	}

	balances := func() (int, int) {
		return f.count(`SELECT COALESCE(SUM(amount_cents), 0) FROM trust_ledger WHERE matter_id = $1`, m1), f.count(`SELECT COUNT(*) FROM trust_ledger`)
	}
	if sum, rows := balances(); sum != 200_00 || rows != 2 {
		t.Fatalf("trust ledger: %d cents in %d entries, want 20000 in 2", sum, rows)
	}
	inv := f.atty.must(http.StatusOK, "GET", "/api/v1/invoices/"+linked, nil)
	if inv.json["status"] != "paid" || num(t, inv.json, "amount_paid_cents") != 300_00 || num(t, inv.json, "balance_due_cents") != 0 {
		t.Fatalf("invoice after apply-trust: %s", inv.body)
	}

	// An invoice that is not on the entry's matter is not linked.
	if _, err := f.app.Pool.Exec(`UPDATE invoices SET matter_id = $1 WHERE id = $2`, m2, linked); err != nil {
		t.Fatal(err)
	}
	for _, path := range pages {
		if page := f.staff.must(http.StatusOK, "GET", path, nil).body; strings.Contains(page, `href="/billing/invoices/`) {
			t.Fatalf("%s links an invoice on another matter:\n%s", path, page)
		}
	}
	if sum, rows := balances(); sum != 200_00 || rows != 2 {
		t.Fatalf("trust ledger changed: %d cents in %d entries", sum, rows)
	}
}
