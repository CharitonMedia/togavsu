package billing

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestImportFinancialHistoryInvoices covers IMPORT-03: historical invoice import retains
// original invoice number, issued/due and known sent/paid dates, line items with time and
// expense source links, explicit supported-status mapping with preserved source_status,
// exact integer-cent reconciliation, and single replay of linked payments using actual
// received dates.
func TestImportFinancialHistoryInvoices(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	m, client := f.matter("Historical Invoice Estate", "hourly", 0, 250_00)
	rate := domain.Cents(250_00)
	te := f.logTime(f.attorney, m.ID, "2023-02-10", 6, &rate)
	ex := f.expense(m.ID, 75_00, 0)

	// 1. Historical paid invoice with time/expense links, due_on, sent_at, paid_at,
	// source_status, and two linked operating payments replayed once with actual dates.
	inv1Lines := []any{
		map[string]any{"kind": LineTime, "source_id": te.ID, "description": "Draft pleading", "amount_cents": 250_00},
		map[string]any{"kind": LineExpense, "source_id": ex.ID, "description": "Court filing fee", "amount_cents": 75_00},
	}
	inv1Pays := []any{
		map[string]any{"contact_id": client, "amount_cents": 200_00, "method": "check", "reference_number": "CHK-901", "received_on": "2023-03-10"},
		map[string]any{"amount_cents": 125_00, "method": "ach", "reference_number": "ACH-902", "received_on": "2023-03-25"},
	}
	code, body, _ := a.do(f.attorney, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id": m.ID, "number": "HIST-2023-101", "issued_on": "2023-03-01", "due_on": "2023-03-31",
				"sent_at": "2023-03-02T14:30:00Z", "paid_at": "2023-03-25",
				"status": StatusPaid, "source_status": "settled_in_full",
				"lines": inv1Lines, "payments": inv1Pays,
				"subtotal_cents": 325_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 325_00, "amount_paid_cents": 325_00, "balance_due_cents": 0, "write_off_cents": 0,
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("historical invoice import: %d %s", code, body)
	}
	rows := decodeMap(t, body)["data"].([]any)
	inv := rows[0].(map[string]any)
	invID := domain.ID(inv["id"].(string))
	if inv["number"] != "HIST-2023-101" || inv["issued_on"] != "2023-03-01" || inv["due_on"] != "2023-03-31" ||
		inv["sent_at"] != "2023-03-02T14:30:00Z" || inv["paid_at"] != "2023-03-25T00:00:00Z" ||
		inv["status"] != StatusPaid || inv["source_status"] != "settled_in_full" ||
		int64(inv["total_cents"].(float64)) != 325_00 ||
		int64(inv["amount_paid_cents"].(float64)) != 325_00 ||
		int64(inv["balance_due_cents"].(float64)) != 0 {
		t.Fatalf("unexpected imported invoice: %s", body)
	}
	// Linked time entry and expense are marked billed on the imported invoice.
	gotTE, err := f.svc.TimeEntry(f.ctx, f.attorney, te.ID)
	if err != nil || gotTE.InvoiceID != invID {
		t.Fatalf("time entry link = %+v (%v)", gotTE, err)
	}
	gotEx, err := f.svc.Expense(f.ctx, f.attorney, ex.ID)
	if err != nil || gotEx.InvoiceID != invID {
		t.Fatalf("expense link = %+v (%v)", gotEx, err)
	}
	// Linked payments were replayed exactly once with their actual received_on dates.
	pays, err := f.svc.Payments(f.ctx, f.attorney, PaymentFilter{InvoiceID: invID})
	if err != nil || len(pays) != 2 {
		t.Fatalf("expected 2 linked payments, got %d (%v)", len(pays), err)
	}
	var paySum domain.Cents
	seenDates := map[string]domain.Cents{}
	for _, p := range pays {
		paySum += p.AmountCents
		seenDates[p.ReceivedOn] = p.AmountCents
	}
	if paySum != 325_00 || seenDates["2023-03-10"] != 200_00 || seenDates["2023-03-25"] != 125_00 {
		t.Fatalf("linked payments mismatch: %+v", pays)
	}
	// Replaying another payment onto the already-paid invoice is refused.
	code, body, _ = a.do(f.staff, http.MethodPost, "/api/v1/payments", map[string]any{
		"contact_id": client, "matter_id": m.ID, "invoice_id": invID, "amount_cents": 10_00,
		"destination": DestOperating, "method": "cash", "received_on": "2023-03-26",
	})
	if code != http.StatusConflict {
		t.Fatalf("duplicate payment on paid invoice: %d %s", code, body)
	}

	// 1b. Same-day date-only paid_at alongside a timestamped sent_at is accepted.
	sameDayLines := []any{map[string]any{"kind": LineFlatFee, "description": "Same-day fee", "amount_cents": 80_00}}
	sameDayPays := []any{map[string]any{"amount_cents": 80_00, "method": "check", "reference_number": "CHK-SAME", "received_on": "2023-03-02"}}
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id": m.ID, "number": "HIST-2023-101B", "issued_on": "2023-03-02", "due_on": "2023-03-31",
				"sent_at": "2023-03-02T14:30:00Z", "paid_at": "2023-03-02", "status": StatusPaid,
				"lines": sameDayLines, "payments": sameDayPays,
				"subtotal_cents": 80_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 80_00, "amount_paid_cents": 80_00, "balance_due_cents": 0, "write_off_cents": 0,
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("same-day date-only paid_at import: %d %s", code, body)
	}

	// 2. Historical sent invoice mapped from source_status="partially_paid", then settled by
	// replaying a linked payment via POST /api/v1/payments with historical received_on.
	inv2Lines := []any{map[string]any{"kind": LineFlatFee, "description": "Historical fee", "amount_cents": 500_00}}
	inv2Pays := []any{
		map[string]any{"amount_cents": 200_00, "method": "check", "reference_number": "CHK-950", "received_on": "2023-04-10"},
	}
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id": m.ID, "number": "HIST-2023-102", "issued_on": "2023-04-01", "due_on": "2023-05-01",
				"sent_at": "2023-04-02", "status": StatusSent, "source_status": "partially_paid",
				"lines": inv2Lines, "payments": inv2Pays,
				"subtotal_cents": 500_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 500_00, "amount_paid_cents": 200_00, "balance_due_cents": 300_00, "write_off_cents": 0,
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("partially paid invoice import: %d %s", code, body)
	}
	inv2ID := domain.ID(decodeMap(t, body)["data"].([]any)[0].(map[string]any)["id"].(string))
	// Replay final payment on 2023-04-28: invoice settles to paid with paid_at on 2023-04-28.
	code, body, _ = a.do(f.staff, http.MethodPost, "/api/v1/payments", map[string]any{
		"contact_id": client, "matter_id": m.ID, "invoice_id": inv2ID, "amount_cents": 300_00,
		"destination": DestOperating, "method": "ach", "reference_number": "ACH-951", "received_on": "2023-04-28",
	})
	if code != http.StatusCreated {
		t.Fatalf("final historical payment: %d %s", code, body)
	}
	code, body, _ = a.do(f.attorney, http.MethodGet, "/api/v1/invoices/"+string(inv2ID), nil)
	if code != http.StatusOK {
		t.Fatalf("get settled invoice: %d %s", code, body)
	}
	inv2 := decodeMap(t, body)
	if inv2["status"] != StatusPaid || inv2["source_status"] != "partially_paid" ||
		inv2["paid_at"] != "2023-04-28T00:00:00Z" ||
		int64(inv2["amount_paid_cents"].(float64)) != 500_00 ||
		int64(inv2["balance_due_cents"].(float64)) != 0 {
		t.Fatalf("settled invoice mismatch: %s", body)
	}

	// 2b. Reverse-chronological payment replay derives paid_at from the latest payment date.
	inv2bLines := []any{map[string]any{"kind": LineFlatFee, "description": "Reverse-order replay fee", "amount_cents": 200_00}}
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id": m.ID, "number": "HIST-2023-102B", "issued_on": "2023-01-01", "due_on": "2023-01-31",
				"sent_at": "2023-01-02", "status": StatusSent, "lines": inv2bLines,
				"subtotal_cents": 200_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 200_00, "amount_paid_cents": 0, "balance_due_cents": 200_00, "write_off_cents": 0,
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("reverse-order invoice import: %d %s", code, body)
	}
	inv2bID := domain.ID(decodeMap(t, body)["data"].([]any)[0].(map[string]any)["id"].(string))
	code, body, _ = a.do(f.staff, http.MethodPost, "/api/v1/payments:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"contact_id": client, "matter_id": m.ID, "invoice_id": inv2bID, "amount_cents": 100_00,
				"destination": DestOperating, "method": "check", "reference_number": "REV-LATE", "received_on": "2023-01-20",
			},
			map[string]any{
				"contact_id": client, "matter_id": m.ID, "invoice_id": inv2bID, "amount_cents": 100_00,
				"destination": DestOperating, "method": "check", "reference_number": "REV-EARLY", "received_on": "2023-01-10",
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("reverse-chronological bulk payments: %d %s", code, body)
	}
	code, body, _ = a.do(f.attorney, http.MethodGet, "/api/v1/invoices/"+string(inv2bID), nil)
	if code != http.StatusOK || decodeMap(t, body)["paid_at"] != "2023-01-20T00:00:00Z" {
		t.Fatalf("reverse-chronological replay paid_at want 2023-01-20T00:00:00Z, got %d %s", code, body)
	}

	// 3. Refusals: payment total mismatch, unmapped status, paid_at before sent_at,
	// internal_transfer payment method — none write rows.
	beforeInvs, _ := f.svc.Invoices(f.ctx, f.attorney, InvoiceFilter{MatterID: m.ID})
	feeLine := []any{map[string]any{"kind": LineFlatFee, "description": "Fee", "amount_cents": 100_00}}
	shortPay := []any{map[string]any{"amount_cents": 90_00, "method": "check", "received_on": "2023-05-05"}}
	internalPay := []any{map[string]any{"amount_cents": 100_00, "method": MethodInternal, "received_on": "2023-05-05"}}
	badItems := []struct {
		name string
		item map[string]any
		want string
	}{
		{
			"payments sum mismatch",
			map[string]any{
				"matter_id": m.ID, "number": "BAD-1", "issued_on": "2023-05-01", "status": StatusPaid,
				"lines": feeLine, "payments": shortPay,
				"subtotal_cents": 100_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 100_00, "amount_paid_cents": 100_00, "balance_due_cents": 0, "write_off_cents": 0,
			},
			"reconcile",
		},
		{
			"unmapped status",
			map[string]any{
				"matter_id": m.ID, "number": "BAD-2", "issued_on": "2023-05-01", "status": "overdue",
				"lines": feeLine, "subtotal_cents": 100_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 100_00, "amount_paid_cents": 0, "balance_due_cents": 100_00, "write_off_cents": 0,
			},
			"status",
		},
		{
			"paid_at before sent_at",
			map[string]any{
				"matter_id": m.ID, "number": "BAD-3", "issued_on": "2023-05-01",
				"sent_at": "2023-05-10", "paid_at": "2023-05-09", "status": StatusPaid, "lines": feeLine,
				"subtotal_cents": 100_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 100_00, "amount_paid_cents": 100_00, "balance_due_cents": 0, "write_off_cents": 0,
			},
			"paid_at",
		},
		{
			"timestamped paid_at before timestamped sent_at on same day",
			map[string]any{
				"matter_id": m.ID, "number": "BAD-3B", "issued_on": "2023-05-01",
				"sent_at": "2023-05-10T14:30:00Z", "paid_at": "2023-05-10T14:00:00Z", "status": StatusPaid, "lines": feeLine,
				"subtotal_cents": 100_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 100_00, "amount_paid_cents": 100_00, "balance_due_cents": 0, "write_off_cents": 0,
			},
			"paid_at",
		},
		{
			"internal_transfer refused in invoice payments",
			map[string]any{
				"matter_id": m.ID, "number": "BAD-4", "issued_on": "2023-05-01", "status": StatusPaid,
				"lines": feeLine, "payments": internalPay,
				"subtotal_cents": 100_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 100_00, "amount_paid_cents": 100_00, "balance_due_cents": 0, "write_off_cents": 0,
			},
			"method",
		},
	}
	for _, tc := range badItems {
		code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{"items": []any{tc.item}})
		if code != http.StatusUnprocessableEntity || !strings.Contains(strings.ToLower(string(body)), tc.want) {
			t.Fatalf("%s: got %d %s, want 422 containing %q", tc.name, code, body, tc.want)
		}
	}
	afterInvs, _ := f.svc.Invoices(f.ctx, f.attorney, InvoiceFilter{MatterID: m.ID})
	if len(afterInvs) != len(beforeInvs) {
		t.Fatalf("rejected batches wrote invoices: before=%d after=%d", len(beforeInvs), len(afterInvs))
	}

	// 4. Historical apply-trust preserves effective_on on trust posting and invoice payment,
	// while the flat-fee apply endpoint still rejects unsupported effective_on.
	inv3Lines := []any{map[string]any{"kind": LineFlatFee, "description": "Trust-funded fee", "amount_cents": 150_00}}
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id": m.ID, "number": "HIST-2023-103", "issued_on": "2023-06-01", "due_on": "2023-06-30",
				"sent_at": "2023-06-01", "status": StatusSent, "lines": inv3Lines,
				"subtotal_cents": 150_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 150_00, "amount_paid_cents": 0, "balance_due_cents": 150_00, "write_off_cents": 0,
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("trust invoice import: %d %s", code, body)
	}
	inv3ID := domain.ID(decodeMap(t, body)["data"].([]any)[0].(map[string]any)["id"].(string))
	f.deposit(m.ID, client, 200_00)
	// paid_at is refused on a partial trust application or before sent_at.
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv3ID)+"/apply-trust", map[string]any{
		"client_id": client, "trust_account_id": f.account, "amount_cents": 50_00, "effective_on": "2023-06-15", "paid_at": "2023-06-16",
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "paid_at") {
		t.Fatalf("partial apply-trust with paid_at: got %d %s, want 422 on paid_at", code, body)
	}
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv3ID)+"/apply-trust", map[string]any{
		"client_id": client, "trust_account_id": f.account, "amount_cents": 150_00, "effective_on": "2023-06-15", "paid_at": "2023-05-31",
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "paid_at") {
		t.Fatalf("apply-trust with paid_at before sent_at: got %d %s, want 422 on paid_at", code, body)
	}
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv3ID)+"/apply-trust", map[string]any{
		"client_id": client, "trust_account_id": f.account, "amount_cents": 150_00, "effective_on": "2023-06-15", "paid_at": "2023-06-16",
	})
	if code != http.StatusOK {
		t.Fatalf("apply-trust with effective_on and paid_at: %d %s", code, body)
	}
	appliedPay := decodeMap(t, body)
	if appliedPay["received_on"] != "2023-06-15" {
		t.Fatalf("apply-trust payment lost effective_on: %s", body)
	}
	code, body, _ = a.do(f.attorney, http.MethodGet, "/api/v1/invoices/"+string(inv3ID), nil)
	if code != http.StatusOK || decodeMap(t, body)["paid_at"] != "2023-06-16T00:00:00Z" {
		t.Fatalf("trust-settled invoice lost distinct paid_at: %d %s", code, body)
	}

	// 4b. Imported sent invoice with unknown (omitted) sent_at can still be settled via
	// apply-trust with a historical paid_at earlier than today's import-time fallback.
	inv4Lines := []any{map[string]any{"kind": LineFlatFee, "description": "Unknown-sent trust fee", "amount_cents": 50_00}}
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id": m.ID, "number": "HIST-2023-104", "issued_on": "2023-04-01", "due_on": "2023-04-30",
				"status": StatusSent, "lines": inv4Lines,
				"subtotal_cents": 50_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 50_00, "amount_paid_cents": 0, "balance_due_cents": 50_00, "write_off_cents": 0,
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("unknown-sent trust invoice import: %d %s", code, body)
	}
	inv4ID := domain.ID(decodeMap(t, body)["data"].([]any)[0].(map[string]any)["id"].(string))
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/invoices/"+string(inv4ID)+"/apply-trust", map[string]any{
		"client_id": client, "trust_account_id": f.account, "amount_cents": 50_00, "effective_on": "2023-04-12", "paid_at": "2023-04-13",
	})
	if code != http.StatusOK || decodeMap(t, body)["received_on"] != "2023-04-12" {
		t.Fatalf("apply-trust on unknown-sent invoice: %d %s", code, body)
	}
	code, body, _ = a.do(f.attorney, http.MethodGet, "/api/v1/invoices/"+string(inv4ID), nil)
	if code != http.StatusOK || decodeMap(t, body)["paid_at"] != "2023-04-13T00:00:00Z" {
		t.Fatalf("unknown-sent trust-settled invoice lost paid_at: %d %s", code, body)
	}

	flatM, flatClient := f.matter("Flat Fee Unknown Field", billingFlat, 100_00, 0)
	f.deposit(flatM.ID, flatClient, 100_00)
	code, body, _ = a.do(f.attorney, http.MethodPost, "/api/v1/billing/flat-fees/"+string(flatM.ID)+"/apply", map[string]any{
		"client_id": flatClient, "trust_account_id": f.account, "amount_cents": 100_00, "effective_on": "2023-06-15",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("flat-fee apply with unsupported effective_on: got %d %s, want 400", code, body)
	}

	// Accountant cannot bulk-import paid invoices.
	acctLines := []any{map[string]any{"kind": LineFlatFee, "description": "Fee", "amount_cents": 10_00}}
	code, body, _ = a.do(f.accountant, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id": m.ID, "number": "ACCT-1", "issued_on": "2023-07-01", "status": StatusSent, "lines": acctLines,
				"subtotal_cents": 10_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 10_00, "amount_paid_cents": 0, "balance_due_cents": 10_00, "write_off_cents": 0,
			},
		},
	})
	if code != http.StatusForbidden {
		t.Fatalf("accountant invoice import: got %d %s, want 403", code, body)
	}
}

// TestPendingPaymentCompletionUsesCompletionDay verifies that an ordinary payment created
// pending without an explicit received_on keeps existing completion-time behavior when it
// completes on a later day (trust EffectiveOn stays empty so trust uses completion day, and
// invoice settlement uses completion time rather than creation day).
func TestPendingPaymentCompletionUsesCompletionDay(t *testing.T) {
	f := newFx(t)
	a := newAPI(t, f)
	f.now = time.Date(2026, 12, 22, 15, 0, 0, 0, time.UTC)
	m, client := f.matter("Delayed Completion Matter", "hourly", 0, 100_00)

	lines := []any{map[string]any{"kind": LineFlatFee, "description": "Work", "amount_cents": 100_00}}
	code, body, _ := a.do(f.attorney, http.MethodPost, "/api/v1/invoices:bulk", map[string]any{
		"items": []any{
			map[string]any{
				"matter_id": m.ID, "number": "DELAY-1", "issued_on": "2026-12-20", "due_on": "2027-01-20",
				"sent_at": "2026-12-20", "status": StatusSent, "lines": lines,
				"subtotal_cents": 100_00, "adjustment_cents": 0, "interest_cents": 0,
				"total_cents": 100_00, "amount_paid_cents": 0, "balance_due_cents": 100_00, "write_off_cents": 0,
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("seed invoice: %d %s", code, body)
	}
	invID := domain.ID(decodeMap(t, body)["data"].([]any)[0].(map[string]any)["id"].(string))

	// Create pending operating and trust payments on Dec 22 with NO explicit received_on.
	opPay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{
		ContactID: client, MatterID: m.ID, InvoiceID: invID, AmountCents: 100_00,
		Destination: DestOperating, Method: "card", Status: PayPending,
	})
	if err != nil {
		t.Fatalf("create pending operating payment: %v", err)
	}
	trPay, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{
		ContactID: client, MatterID: m.ID, TrustAccountID: f.account, AmountCents: 200_00,
		Destination: DestTrust, Method: "ach", Status: PayPending,
	})
	if err != nil {
		t.Fatalf("create pending trust payment: %v", err)
	}

	// Complete both on Dec 23.
	f.now = time.Date(2026, 12, 23, 16, 30, 0, 0, time.UTC)
	if _, err := f.svc.UpdatePaymentStatus(f.ctx, f.staff, opPay.ID, PayCompleted); err != nil {
		t.Fatalf("complete operating payment: %v", err)
	}
	doneTrust, err := f.svc.UpdatePaymentStatus(f.ctx, f.staff, trPay.ID, PayCompleted)
	if err != nil {
		t.Fatalf("complete trust payment: %v", err)
	}

	// Invoice settlement must use Dec 23 completion time, not Dec 22 creation day.
	inv, err := f.svc.invoice(f.ctx, invID)
	if err != nil || inv.PaidAt != f.now.UnixMicro() {
		t.Fatalf("pending operating completion paid_at = %d, want %d (%v)", inv.PaidAt, f.now.UnixMicro(), err)
	}
	// Trust deposit must NOT carry Dec 22 as an explicit EffectiveOn.
	var found bool
	for _, e := range f.trust.entries(f.ctx) {
		if e.ID == doneTrust.TrustEntryID {
			found = true
			if e.EffectiveOn != "" {
				t.Fatalf("pending trust completion forwarded EffectiveOn = %q, want empty", e.EffectiveOn)
			}
		}
	}
	if !found {
		t.Fatalf("trust entry %s not recorded", doneTrust.TrustEntryID)
	}
}
