package coretest_test

import (
	"net/http"
	"strings"
	"testing"
)

// TestAutopayModuleStopAfterReplacementWaitsForTheScheduledCancel: an invoice's autopay
// charge is scheduled with the module on the client's first card. The client then pays
// with a new card with the box ticked, so the new card replaces the old one. The
// replacement marks the old autopay stopped and sends the module cancel_scheduled for the
// old card's scheduled charge, and the module doesn't answer. A stop of the old autopay
// then can't answer success while that charge can still run: it answers 409, again and
// again, while the cancel waits for the minute tick. Once a tick gets the module's
// confirmation, the charge moves to the new card and the stop succeeds.
func TestAutopayModuleStopAfterReplacementWaitsForTheScheduledCancel(t *testing.T) {
	c, pp := planModuleFixture(t)
	old := moduleAutopay(t, c, pp, "synthetic-module-charge-old-card")
	invoice, balance := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].InvoiceID != invoice || held[0].Status != "scheduled" {
		t.Fatalf("scheduled: %+v", held)
	}
	sid := held[0].ID
	cancels := func() int {
		n := 0
		for _, call := range scheduleCalls(pp, "cancel_scheduled") {
			if call.Input["scheduled_id"] == sid {
				n++
			}
		}
		return n
	}
	waiting := func() int {
		return c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id = $1 AND operation = 'cancel_scheduled' AND status = 'waiting'`, invoice)
	}

	// The new card replaces the old one while the module can't be reached for the cancel.
	pp.SetUnavailable("cancel_scheduled", true)
	fresh := moduleAutopay(t, c, pp, "synthetic-module-charge-new-card")
	if got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+old, nil); got.JSON["status"] != "stopped" || fresh == old {
		t.Fatalf("the new card didn't replace the old one: %s", got.Body)
	}
	if cancels() != 1 || waiting() != 1 || chargeOf(t, c, old, sid)["status"] != "scheduled" || pp.ScheduledInvoices()[0].Status != "scheduled" {
		t.Fatalf("after the replacement's unanswered cancel: %d calls, %d waiting, %+v", cancels(), waiting(), pp.ScheduledInvoices())
	}

	stop := "/api/v1/invoice-autopay/" + old + "/stop"
	refused := func(when string) {
		t.Helper()
		res := c.Client.Do("POST", stop, nil)
		if res.Code != http.StatusConflict || res.JSON["code"] != "autopay_cancel_failed" || !strings.Contains(res.Body, "could still collect it") {
			t.Fatalf("%s: a stop of the replaced autopay with its scheduled charge live: %d %s", when, res.Code, res.Body)
		}
		if waiting() != 1 || chargeOf(t, c, old, sid)["status"] != "scheduled" || c.Count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id = $1`, invoice) != 1 {
			t.Fatalf("%s: %d waiting, charge %v", when, waiting(), chargeOf(t, c, old, sid))
		}
	}
	refused("the second stop")

	// The stop leaves the waiting cancel to the minute tick, so asking again changes nothing.
	refused("the third stop")
	if cancels() != 1 {
		t.Fatalf("a stop sent the waiting cancel itself: %d calls", cancels())
	}

	// The module answers the next tick: the old card's charge is cancelled and the invoice
	// is scheduled on the new card.
	pp.SetUnavailable("cancel_scheduled", false)
	c.PollAutopay()
	if pp.ScheduledInvoices()[0].Status != "cancelled" || chargeOf(t, c, old, sid)["status"] != "cancelled" || waiting() != 0 {
		t.Fatalf("the tick didn't cancel the old card's charge: %+v", pp.ScheduledInvoices())
	}
	moved := autopayCharge(t, c, fresh, invoice)
	if moved == nil || moved["status"] != "scheduled" || int64(moved["amount_cents"].(float64)) != balance {
		t.Fatalf("the charge didn't move to the new card: %v", moved)
	}

	asked := cancels()
	c.Client.Must(http.StatusOK, "POST", stop, nil)
	if cancels() != asked || waiting() != 0 {
		t.Fatal("a stop with nothing left to cancel asked the module again")
	}
}
