package coretest_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestAutopayModuleReplacementCancelsRetriesOfAFailedCharge: a module charge on the
// client's first card is declined, and the processor may retry it on its own. The client
// then pays with a new card with the box ticked, so the new card replaces the old one. The
// replacement sends the module cancel_scheduled for the old card's failed charge; while
// the module doesn't answer, nothing is settled and the invoice's work stays saved.
// Stopping the old autopay again doesn't return early: it asks again and is refused while
// the module doesn't answer. The minute tick asks again and the module confirms. The
// processor's later retry then runs nothing, and the failed invoice gets no new charge on
// the new card.
func TestAutopayModuleReplacementCancelsRetriesOfAFailedCharge(t *testing.T) {
	c, pp := planModuleFixture(t)
	old := moduleAutopay(t, c, pp, "synthetic-module-charge-old-card")
	invoice, _ := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].InvoiceID != invoice {
		t.Fatalf("scheduled: %+v", held)
	}
	sid := held[0].ID
	if r, _ := pp.RunScheduledInvoice(sid, false, "Synthetic card declined"); r.Code != http.StatusNoContent {
		t.Fatalf("failed event: %d %s", r.Code, r.Body)
	}
	ch := chargeOf(t, c, old, sid)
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
	schedules := len(scheduleCalls(pp, "schedule_invoice"))

	// The new card replaces the old one while the module can't be reached for the cancel.
	pp.SetUnavailable("cancel_scheduled", true)
	fresh := moduleAutopay(t, c, pp, "synthetic-module-charge-new-card")
	if got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+old, nil); got.JSON["status"] != "stopped" || fresh == old {
		t.Fatalf("the new card didn't replace the old one: %s", got.Body)
	}
	if cancels() != 1 {
		t.Fatalf("the replacement sent no cancel_scheduled for the old card's failed charge: %d calls", cancels())
	}
	if settled() != 0 || pp.ScheduledInvoices()[0].Status != "failed" || syncRows() != 1 {
		t.Fatalf("after an unanswered cancel: settled %d, module %+v, sync rows %d", settled(), pp.ScheduledInvoices(), syncRows())
	}

	// Stopping the old autopay again asks again; the module still doesn't answer.
	stop := "/api/v1/invoice-autopay/" + old + "/stop"
	res := c.Client.Do("POST", stop, nil)
	if res.Code != http.StatusConflict || res.JSON["code"] != "autopay_cancel_failed" || !strings.Contains(res.Body, "could still collect it") {
		t.Fatalf("a second stop of the replaced autopay with the retries unconfirmed: %d %s", res.Code, res.Body)
	}
	if cancels() != 2 || settled() != 0 || syncRows() != 1 {
		t.Fatalf("after the second stop: %d calls, settled %d, sync rows %d", cancels(), settled(), syncRows())
	}

	// The minute tick asks again, and the module confirms the retries are cancelled.
	pp.SetUnavailable("cancel_scheduled", false)
	c.PollAutopay()
	if cancels() != 3 || pp.ScheduledInvoices()[0].Status != "cancelled" {
		t.Fatalf("the tick didn't cancel the old card's retries: %d calls, %+v", cancels(), pp.ScheduledInvoices())
	}
	if ch = chargeOf(t, c, old, sid); ch["status"] != "failed" || settled() != 1 || syncRows() != 0 {
		t.Fatalf("the failed charge after the confirmed cancel: %v, settled %d, sync rows %d", ch, settled(), syncRows())
	}

	// The processor's retry on the old card runs nothing, and nothing more is recorded.
	payments := c.Count(`SELECT count(*) FROM core.payments`)
	if _, ran := pp.RetryScheduledInvoice(sid); ran {
		t.Fatal("the processor retried the old card's failed charge after the new card replaced it")
	}
	c.PollAutopay()
	if c.Count(`SELECT count(*) FROM core.payments`) != payments || chargeOf(t, c, old, sid)["status"] != "failed" {
		t.Fatal("something was recorded for the old card's failed charge after its retries were cancelled")
	}

	// The failed invoice gets no new charge on the new card.
	if len(scheduleCalls(pp, "schedule_invoice")) != schedules || len(pp.ScheduledInvoices()) != 1 || autopayCharge(t, c, fresh, invoice) != nil {
		t.Fatalf("the replacement started a new charge for the failed invoice: %+v", pp.ScheduledInvoices())
	}

	// With the retries confirmed cancelled, a stop of the old autopay changes nothing.
	c.Client.Must(http.StatusOK, "POST", stop, nil)
	if cancels() != 3 {
		t.Fatal("a stop with nothing left to cancel asked the module again")
	}
}
