package coretest_test

import (
	"net/http"
	"testing"
)

// TestAutopayModulePaymentCancelsRetriesOfAFailedCharge: a module charge is declined, and
// the processor may retry it on its own. Staff then record a check that pays the invoice.
// The invoice no longer owes the charge, so its sync sends the module cancel_scheduled
// for the failed charge, as a stop does. While the module doesn't answer, nothing is
// settled and the invoice's work stays saved; the minute tick asks again, the module
// confirms, and the charge stays failed and settled. The processor's later retry then runs
// nothing, and nothing more is recorded.
func TestAutopayModulePaymentCancelsRetriesOfAFailedCharge(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-owed")
	invoice, balance := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].InvoiceID != invoice {
		t.Fatalf("scheduled: %+v", held)
	}
	sid := held[0].ID
	if r, _ := pp.RunScheduledInvoice(sid, false, "Synthetic card declined"); r.Code != http.StatusNoContent {
		t.Fatalf("failed event: %d %s", r.Code, r.Body)
	}
	ch := chargeOf(t, c, autopay, sid)
	if ch["status"] != "failed" {
		t.Fatalf("charge after the failed event: %v", ch)
	}
	cancels := func() int {
		n := 0
		for _, call := range scheduleCalls(pp, "cancel_scheduled") {
			if call.Input["scheduled_id"] == sid {
				n++
			}
		}
		return n
	}
	settled := func() int {
		return c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id = $1 AND status = 'failed' AND processor_settled`, ch["id"])
	}
	syncRows := func() int {
		return c.Count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id = $1`, invoice)
	}

	// Staff record a check for the whole balance while the module can't be reached.
	pp.SetUnavailable("cancel_scheduled", true)
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/payments", map[string]any{"contact_id": c.ClientContact, "matter_id": c.Open, "amount_cents": balance,
		"destination": "operating", "method": "check", "invoice_id": invoice})
	if cancels() != 1 {
		t.Fatalf("the paid invoice's sync sent no cancel_scheduled for the failed charge: %d calls", cancels())
	}
	if settled() != 0 || pp.ScheduledInvoices()[0].Status != "failed" || syncRows() != 1 {
		t.Fatalf("after an unanswered cancel: settled %d, module %+v, sync rows %d", settled(), pp.ScheduledInvoices(), syncRows())
	}

	// The minute tick asks again, and the module confirms the retries are cancelled.
	pp.SetUnavailable("cancel_scheduled", false)
	c.PollAutopay()
	if cancels() != 2 || pp.ScheduledInvoices()[0].Status != "cancelled" {
		t.Fatalf("the tick didn't cancel the failed charge's retries: %d calls, %+v", cancels(), pp.ScheduledInvoices())
	}
	if ch = chargeOf(t, c, autopay, sid); ch["status"] != "failed" || settled() != 1 || syncRows() != 0 {
		t.Fatalf("the failed charge after the confirmed cancel: %v, settled %d, sync rows %d", ch, settled(), syncRows())
	}

	// The processor's retry runs nothing, and nothing more is recorded.
	payments := c.Count(`SELECT count(*) FROM core.payments`)
	if _, ran := pp.RetryScheduledInvoice(sid); ran {
		t.Fatal("the processor retried a charge whose retries were cancelled")
	}
	c.PollAutopay()
	if c.Count(`SELECT count(*) FROM core.payments`) != payments || chargeOf(t, c, autopay, sid)["status"] != "failed" {
		t.Fatal("something was recorded for the failed charge after its retries were cancelled")
	}
	if got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil); got.JSON["status"] != "active" {
		t.Fatalf("autopay after the cancel: %s", got.Body)
	}
}
