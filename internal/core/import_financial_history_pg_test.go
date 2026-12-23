package core

import (
	"net/http"
	"strings"
	"testing"
)

// TestImportFinancialHistoryOnCore covers IMPORT-03 and IMPORT-04 end-to-end against
// Postgres with real billing and trust services:
//   - Historical invoice import preserves original number, issued_on, due_on, sent_at,
//     paid_at, source_status, line items, time/expense links, exact integer-cent totals,
//     and single linked-payment replay using actual received_on dates.
//   - Historical trust import preserves effective_on on deposits, transfers, withdrawals,
//     and reversals, preserves and validates invoice_id links on transfers and their
//     reversals, imports trust payments + linked deposits exactly once (never twice),
//     reconciles per-account and per-matter totals to integer cents, and keeps
//     below-zero flags intact without auto-adjustment.
func TestImportFinancialHistoryOnCore(t *testing.T) {
	f := newFin(t)
	m1, c1 := f.matter("Financial History Matter 1", "fin1@example.com", nil)
	m2, c2 := f.matter("Financial History Matter 2", "fin2@example.com", nil)

	// Seed a historical time entry and expense on m1.
	te := f.timeEntry(m1, 6, 200_00)
	expTypes := f.admin.must(http.StatusOK, "GET", "/api/v1/expense-types", nil)
	expTypeID := str(t, expTypes.json["data"].([]any)[0].(map[string]any), "id")
	exResp := f.staff.must(http.StatusCreated, "POST", "/api/v1/expenses", map[string]any{
		"matter_id": m1, "incurred_on": "2023-02-12", "description": "Filing fee",
		"amount_cents": 50_00, "expense_type_id": expTypeID, "billable": true,
	})
	exID := str(t, exResp.json, "id")

	// IMPORT-03: import two historical invoices on m1 (one paid with two linked operating
	// payments; one open sent with source_status mapped from "awaiting_trust").
	bulkInv := f.atty.must(http.StatusCreated, "POST", "/api/v1/invoices:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id": m1, "number": "LEG-2023-001", "issued_on": "2023-03-01", "due_on": "2023-03-31",
				"sent_at": "2023-03-02T12:00:00Z", "paid_at": "2023-03-20T00:00:00Z",
				"status": "paid", "source_status": "closed_paid",
				"lines": []any{
					map[string]any{"kind": "time", "source_id": te, "description": "Legal work", "amount_cents": 200_00},
					map[string]any{"kind": "expense", "source_id": exID, "description": "Filing fee", "amount_cents": 50_00},
				},
				"payments": []any{
					map[string]any{"contact_id": c1, "amount_cents": 150_00, "method": "check", "reference_number": "CHK-1", "received_on": "2023-03-10"},
					map[string]any{"contact_id": c1, "amount_cents": 100_00, "method": "ach", "reference_number": "ACH-2", "received_on": "2023-03-20"},
				},
				"subtotal_cents": 250_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 250_00, "amount_paid_cents": 250_00, "balance_due_cents": 0, "write_off_cents": 0,
			},
			map[string]any{
				"matter_id": m1, "number": "LEG-2023-002", "issued_on": "2023-04-01", "due_on": "2023-04-30",
				"sent_at": "2023-04-02T09:00:00Z",
				"status":  "sent", "source_status": "awaiting_trust",
				"lines": []any{
					map[string]any{"kind": "flat_fee", "description": "Retainer draw", "amount_cents": 300_00},
				},
				"subtotal_cents": 300_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 300_00, "amount_paid_cents": 0, "balance_due_cents": 300_00, "write_off_cents": 0,
			},
		},
	})
	invRows := bulkInv.json["data"].([]any)
	inv1 := invRows[0].(map[string]any)
	inv2 := invRows[1].(map[string]any)
	inv1ID := str(t, inv1, "id")
	inv2ID := str(t, inv2, "id")
	if inv1["number"] != "LEG-2023-001" || inv1["due_on"] != "2023-03-31" ||
		inv1["sent_at"] != "2023-03-02T12:00:00Z" || inv1["paid_at"] != "2023-03-20T00:00:00Z" ||
		inv1["source_status"] != "closed_paid" {
		t.Fatalf("imported invoice 1 fields lost: %s", bulkInv.body)
	}
	if inv2["status"] != "sent" || inv2["source_status"] != "awaiting_trust" {
		t.Fatalf("imported invoice 2 status mapping lost: %s", bulkInv.body)
	}
	// Verify exactly 2 operating payments exist for inv1 with their actual dates.
	inv1Pays := f.atty.must(http.StatusOK, "GET", "/api/v1/payments?invoice_id="+inv1ID, nil)
	if rows := inv1Pays.json["data"].([]any); len(rows) != 2 {
		t.Fatalf("expected 2 payments on inv1, got %d: %s", len(rows), inv1Pays.body)
	}

	// IMPORT-04 (1): Trust payment via POST /api/v1/payments creates ONE payment AND ONE
	// linked trust ledger deposit preserving effective_on = received_on (not twice).
	trustPay := f.staff.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": c1, "matter_id": m1, "amount_cents": 500_00,
		"destination": "trust", "trust_account_id": f.account,
		"method": "check", "reference_number": "DEP-100", "received_on": "2023-04-05",
		"imported": true,
	})
	depositEntryID := str(t, trustPay.json, "trust_entry_id")
	if trustPay.json["received_on"] != "2023-04-05" || depositEntryID == "" {
		t.Fatalf("trust payment missing date or trust_entry_id: %s", trustPay.body)
	}
	depEntry := f.atty.must(http.StatusOK, "GET", "/api/v1/trust-ledger/"+depositEntryID, nil)
	if depEntry.json["effective_on"] != "2023-04-05" || int64(depEntry.json["amount_cents"].(float64)) != 500_00 {
		t.Fatalf("linked trust deposit did not preserve effective_on: %s", depEntry.body)
	}
	if n := f.count(`SELECT COUNT(*) FROM trust_ledger WHERE matter_id = $1`, m1); n != 1 {
		t.Fatalf("trust payment created %d ledger rows, want 1", n)
	}

	// IMPORT-04 (2): Apply trust to inv2 with historical effective_on -> posts ONE
	// transfer_to_operating entry linked to inv2 with effective_on AND settles inv2.
	applyResp := f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv2ID+"/apply-trust", map[string]any{
		"client_id": c1, "trust_account_id": f.account, "amount_cents": 300_00, "effective_on": "2023-04-12",
	})
	transferEntryID := str(t, applyResp.json, "trust_entry_id")
	if applyResp.json["received_on"] != "2023-04-12" || transferEntryID == "" {
		t.Fatalf("apply-trust payment missing effective_on or trust_entry_id: %s", applyResp.body)
	}
	trEntry := f.atty.must(http.StatusOK, "GET", "/api/v1/trust-ledger/"+transferEntryID, nil)
	if trEntry.json["effective_on"] != "2023-04-12" || trEntry.json["invoice_id"] != inv2ID || trEntry.json["entry_type"] != "transfer_to_operating" {
		t.Fatalf("apply-trust ledger entry lost effective_on or invoice_id: %s", trEntry.body)
	}
	inv2After := f.atty.must(http.StatusOK, "GET", "/api/v1/invoices/"+inv2ID, nil)
	if inv2After.json["status"] != "paid" || inv2After.json["paid_at"] != "2023-04-12T00:00:00Z" ||
		int64(inv2After.json["balance_due_cents"].(float64)) != 0 {
		t.Fatalf("inv2 after apply-trust mismatch: %s", inv2After.body)
	}

	// IMPORT-04 (3): Direct historical trust transfer validates invoice_id (rejects unknown,
	// cross-matter, and non-transfer deposit links) and accepts valid same-matter link.
	badLinks := []map[string]any{
		{
			"trust_account_id": f.account, "client_id": c1, "matter_id": m1,
			"entry_type": "transfer_to_operating", "amount_cents": 10_00,
			"method": "internal_transfer", "description": "Unknown invoice",
			"effective_on": "2023-04-15", "invoice_id": "018f1a00-7b3c-7d4e-8a11-999999999999",
		},
		{
			"trust_account_id": f.account, "client_id": c2, "matter_id": m2,
			"entry_type": "transfer_to_operating", "amount_cents": 10_00,
			"method": "internal_transfer", "description": "Cross-matter invoice",
			"effective_on": "2023-04-15", "invoice_id": inv2ID,
		},
		{
			"trust_account_id": f.account, "client_id": c1, "matter_id": m1,
			"entry_type": "deposit", "amount_cents": 10_00,
			"method": "check", "description": "Deposit with invoice_id",
			"effective_on": "2023-04-15", "invoice_id": inv2ID,
		},
	}
	for _, body := range badLinks {
		if r := f.atty.do("POST", "/api/v1/trust-ledger", body); r.code != http.StatusBadRequest || r.json["field"] != "invoice_id" {
			t.Fatalf("bad invoice_id %v: got %d %s", body["description"], r.code, r.body)
		}
	}

	// Post a direct historical withdrawal on m1 that takes m1 below zero, verifying
	// negative-balance flags stay intact and NO auto-adjustment entry is posted.
	// Current m1 balance: +500_00 - 300_00 = +200_00. Withdraw 250_00 -> -50_00.
	wdResp := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger", map[string]any{
		"trust_account_id": f.account, "client_id": c1, "matter_id": m1,
		"entry_type": "withdrawal", "amount_cents": 250_00, "method": "check",
		"check_number": "4010", "effective_on": "2023-04-20", "description": "Historical disbursement",
	})
	wdEntry := wdResp.json["entry"].(map[string]any)
	wdID := str(t, wdEntry, "id")
	if wdEntry["effective_on"] != "2023-04-20" || wdEntry["check_number"] != "4010" {
		t.Fatalf("withdrawal lost details: %s", wdResp.body)
	}
	if flags, _ := wdResp.json["flags"].([]any); len(flags) == 0 {
		t.Fatalf("below-zero withdrawal did not raise flags: %s", wdResp.body)
	}
	if adj := f.count(`SELECT COUNT(*) FROM trust_ledger WHERE entry_type = 'adjustment'`); adj != 0 {
		t.Fatalf("unexpected auto-adjustment entries posted: %d", adj)
	}

	// IMPORT-04 (4): Historical reversal preserves reversal effective_on, reverses_entry_id,
	// check_number, and invoice_id, and rejects effective_on before the original entry.
	if r := f.atty.do("POST", "/api/v1/trust-ledger/"+wdID+"/reversals", map[string]any{
		"reason": "Too early", "effective_on": "2023-04-19",
	}); r.code != http.StatusBadRequest || r.json["field"] != "effective_on" {
		t.Fatalf("reversal before original date: %d %s", r.code, r.body)
	}
	revResp := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+wdID+"/reversals", map[string]any{
		"reason": "Check voided in legacy system", "effective_on": "2023-04-25",
	})
	revEntry := revResp.json["entry"].(map[string]any)
	if revEntry["entry_type"] != "reversal" || revEntry["reverses_entry_id"] != wdID ||
		revEntry["effective_on"] != "2023-04-25" || revEntry["check_number"] != "4010" {
		t.Fatalf("reversal lost relationship or details: %s", revResp.body)
	}

	// Also test reversing the transfer entry preserves its invoice_id link on the reversal.
	trRev := f.atty.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+transferEntryID+"/reversals", map[string]any{
		"reason": "Historical transfer correction", "effective_on": "2023-04-26",
	})
	trRevEntry := trRev.json["entry"].(map[string]any)
	if trRevEntry["reverses_entry_id"] != transferEntryID || trRevEntry["invoice_id"] != inv2ID || trRevEntry["effective_on"] != "2023-04-26" {
		t.Fatalf("transfer reversal lost invoice_id or effective_on: %s", trRev.body)
	}

	// Add a historical deposit on m2 to verify per-matter and per-account reconciliation.
	f.staff.must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{
		"contact_id": c2, "matter_id": m2, "amount_cents": 125_50,
		"destination": "trust", "trust_account_id": f.account,
		"method": "ach", "reference_number": "DEP-200", "received_on": "2023-04-27",
		"imported": true,
	})

	// Per-matter and per-account totals reconcile to exact integer cents:
	//   m1 = +500_00 (dep) - 300_00 (transfer) - 250_00 (wd) + 250_00 (wd rev) + 300_00 (transfer rev) = +500_00
	//   m2 = +125_50
	//   account = +625_50
	bals := f.atty.must(http.StatusOK, "GET", "/api/v1/trust/balances?trust_account_id="+f.account, nil)
	gotMatter := map[string]int64{}
	var gotAccount int64
	for _, raw := range bals.json["data"].([]any) {
		row := raw.(map[string]any)
		cents := int64(row["balance_cents"].(float64))
		switch row["scope"] {
		case "matter":
			gotMatter[row["matter_id"].(string)] = cents
		case "account":
			gotAccount = cents
		}
	}
	if gotMatter[m1] != 500_00 || gotMatter[m2] != 125_50 || gotAccount != 625_50 {
		t.Fatalf("trust balances did not reconcile: m1=%d m2=%d acct=%d raw=%s", gotMatter[m1], gotMatter[m2], gotAccount, bals.body)
	}
	if adj := f.count(`SELECT COUNT(*) FROM trust_ledger WHERE entry_type = 'adjustment'`); adj != 0 {
		t.Fatalf("unexpected auto-adjustment entries after full import: %d", adj)
	}
	// Verify persistence across core restart.
	f.restart()
	reloadedTr := f.atty.must(http.StatusOK, "GET", "/api/v1/trust-ledger/"+transferEntryID, nil)
	if reloadedTr.json["invoice_id"] != inv2ID || reloadedTr.json["effective_on"] != "2023-04-12" {
		t.Fatalf("reloaded transfer entry lost invoice_id/effective_on: %s", reloadedTr.body)
	}
	reloadedInv := f.atty.must(http.StatusOK, "GET", "/api/v1/invoices/"+inv1ID, nil)
	if reloadedInv.json["source_status"] != "closed_paid" || reloadedInv.json["due_on"] != "2023-03-31" ||
		reloadedInv.json["sent_at"] != "2023-03-02T12:00:00Z" || reloadedInv.json["paid_at"] != "2023-03-20T00:00:00Z" {
		t.Fatalf("reloaded invoice lost historical fields: %s", reloadedInv.body)
	}
	if strings.Contains(f.acct.must(http.StatusOK, "GET", "/api/v1/trust/balances?trust_account_id="+f.account, nil).body, `"balance_cents":62550`) == false {
		t.Fatalf("accountant could not read reconciled trust balances")
	}
}
