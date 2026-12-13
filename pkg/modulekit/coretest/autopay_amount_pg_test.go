package coretest_test

import (
	"net/http"
	"testing"
	"time"
)

// TestAutopayModulePaidWithoutAmountPostsNothing: a module reports a held charge paid
// with no amount_cents, or with zero or less. The event doesn't confirm how much was
// collected, so the core refuses it with 400 and records nothing: no payment, no trust
// deposit, no event row, and the charge stays scheduled, so the module's corrected report
// is still recorded once. A report with the scheduled amount then posts the charge once.
func TestAutopayModulePaidWithoutAmountPostsNothing(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-no-amount")
	invoice, _ := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	charge := held[len(held)-1]
	if charge.InvoiceID != invoice {
		t.Fatalf("schedule: %+v", held)
	}
	const tx = "synthetic-no-amount-tx"
	deposits := func() int {
		return c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1`, tx)
	}
	for _, tc := range []struct {
		name   string
		amount any
	}{
		{"absent", nil},
		{"zero", 0},
		{"below zero", -charge.AmountCents},
	} {
		data := map[string]any{"kind": "autopay", "plan_id": nil, "recurring_id": nil, "autopay_id": autopay, "invoice_id": invoice, "scheduled_id": charge.ID,
			"provider_occurrence_id": "occ-" + charge.ID, "due_on": charge.ScheduledFor, "attempts": 1, "transaction_id": tx, "paid_at": time.Now().UTC().Format(time.RFC3339)}
		if tc.amount != nil {
			data["amount_cents"] = tc.amount
		}
		if r, _ := pp.PushEvent("plan.occurrence_paid", data); r.Code != http.StatusBadRequest {
			t.Fatalf("%s: push answered %d %s", tc.name, r.Code, r.Body)
		}
		if ch := chargeOf(t, c, autopay, charge.ID); ch["status"] != "scheduled" || ch["payment_id"] != nil || deposits() != 0 {
			t.Fatalf("%s: a paid report without a positive amount recorded money: %v, %d deposits", tc.name, ch, deposits())
		}
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, charge.ID, charge.ScheduledFor, tx, charge.AmountCents)
	if ch := chargeOf(t, c, autopay, charge.ID); ch["status"] != "paid" || deposits() != 1 {
		t.Fatalf("the report with the amount: %v, %d deposits", ch, deposits())
	}
}
