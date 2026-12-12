package coretest_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// Invoice autopay through a processor module that provides payment.plans.v1 (batch 3
// PRD 5.7 and 5.8): the client ticks the box on a module portal payment, the module's
// charge becomes the source, and each invoice is scheduled with schedule_invoice on that
// module and recorded from its occurrence events.

const moduleChargeCap = 500000

// moduleAutopay has the client pay a trust deposit through the selected module with the
// autopay box ticked, and the module record the charge. It returns the autopay id.
func moduleAutopay(t *testing.T, c *coretest.Core, pp *coretest.PlanProcessor, charge string) string {
	t.Helper()
	init := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": c.Open})
	offer, _ := init.JSON["autopay"].(map[string]any)
	if offer == nil || offer["offered"] != true || init.JSON["processor"] == "lawpay" || init.JSON["trust_account_id"] == nil {
		t.Fatalf("no autopay box with the module: %s", init.Body)
	}
	before := c.Count(`SELECT count(*) FROM core.invoice_autopay`)
	start := c.Client.Must(http.StatusCreated, "POST", "/api/v1/payments/processor-initializations", map[string]any{"processor_module_id": init.JSON["processor"],
		"contact_id": init.JSON["contact_id"], "matter_id": c.Open, "amount_cents": 5000, "destination": "trust", "trust_account_id": init.JSON["trust_account_id"],
		"autopay": true, "autopay_cap_cents": moduleChargeCap, "autopay_authorization_text": offer["authorization_text"]})
	if start.JSON["autopay"] != true {
		t.Fatalf("initialization without the box: %s", start.Body)
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay`) != before {
		t.Fatal("autopay turned on before the module charged")
	}
	if r := pp.Pay(start, charge); r.Code != http.StatusCreated {
		t.Fatalf("module payment: %d %s", r.Code, r.Body)
	}
	list := c.Client.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay?status=active&matter_id="+c.Open, nil)
	rows, _ := list.JSON["data"].([]any)
	if len(rows) != 1 {
		t.Fatalf("autopay after the module payment: %s", list.Body)
	}
	row := rows[0].(map[string]any)
	if row["source_charge_id"] != charge || row["processor"] != "synthetic-plans" || row["authorization_text"] != offer["authorization_text"] {
		t.Fatalf("autopay source: %v", row)
	}
	return row["id"].(string)
}

// sendModuleInvoice sends an invoice on the open matter and returns its id and balance.
func sendModuleInvoice(t *testing.T, c *coretest.Core, increments int) (string, int64) {
	t.Helper()
	c.Attorney.Must(http.StatusCreated, "POST", "/api/v1/time-entries", map[string]any{"matter_id": c.Open, "worked_on": time.Now().UTC().Format(time.DateOnly),
		"increments": increments, "description": "Synthetic drafting", "activity_type_id": c.Activity, "billable": true, "rate_cents": 30000})
	drafts := c.Attorney.Must(http.StatusCreated, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": c.Open})
	id := drafts.JSON["data"].([]any)[0].(map[string]any)["id"].(string)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/approve", nil)
	sent := c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "file"})
	return id, int64(sent.JSON["balance_due_cents"].(float64))
}

// chargeOf is the autopay's charge with the module's scheduled id, as the core shows it.
func chargeOf(t *testing.T, c *coretest.Core, autopay, scheduled string) map[string]any {
	t.Helper()
	got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil)
	charges, _ := got.JSON["charges"].([]any)
	for _, raw := range charges {
		if ch := raw.(map[string]any); ch["scheduled_id"] == scheduled {
			return ch
		}
	}
	t.Fatalf("no charge %s: %s", scheduled, got.Body)
	return nil
}

// autopayCharge is the autopay's newest charge for invoice, as the core shows it.
func autopayCharge(t *testing.T, c *coretest.Core, autopay, invoice string) map[string]any {
	t.Helper()
	got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil)
	charges, _ := got.JSON["charges"].([]any)
	for _, raw := range charges {
		if ch := raw.(map[string]any); ch["invoice_id"] == invoice {
			return ch
		}
	}
	return nil
}

func scheduleCalls(pp *coretest.PlanProcessor, op string) []coretest.PlanCall {
	var out []coretest.PlanCall
	for _, call := range pp.Calls() {
		if call.Operation == op {
			out = append(out, call)
		}
	}
	return out
}

// TestAutopayModuleSchedulesAndRecords: a sent invoice is scheduled on the module from the
// source charge; a paid charge is recorded once as a trust deposit, a repeat event_id
// records nothing, a failed one stays failed, and the client's stop cancels what is
// still scheduled.
func TestAutopayModuleSchedulesAndRecords(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-1")

	first, balance := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].InvoiceID != first || held[0].AmountCents != balance || held[0].SourceChargeID != "synthetic-module-charge-1" ||
		held[0].AutopayID != autopay || held[0].MatterID != c.Open || held[0].ScheduledFor <= time.Now().UTC().Format(time.DateOnly) {
		t.Fatalf("scheduled on the module: %+v for %d", held, balance)
	}
	ch := autopayCharge(t, c, autopay, first)
	if ch == nil || ch["status"] != "scheduled" || ch["processor"] != "synthetic-plans" || ch["scheduled_id"] != held[0].ID {
		t.Fatalf("core's charge: %v", ch)
	}
	if c.Count(`SELECT count(*) FROM core.events WHERE action = 'payments.autopay_scheduled'`) != 1 {
		t.Fatal("no payments.autopay_scheduled event")
	}

	r, ev := pp.RunScheduledInvoice(held[0].ID, true, "")
	if r.Code != http.StatusNoContent {
		t.Fatalf("paid event: %d %s", r.Code, r.Body)
	}
	tx := held[0].ID + "-tx"
	if again := c.PushContractEvent("synthetic-plans", ev); again.Code != http.StatusNoContent {
		t.Fatalf("repeat event: %d %s", again.Code, again.Body)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND source = 'synthetic-plans' AND status = 'completed' AND destination = 'trust'`, tx); n != 1 {
		t.Fatalf("payments for the paid charge: %d", n)
	}
	if ch = autopayCharge(t, c, autopay, first); ch["status"] != "paid" || ch["lawpay_transaction_id"] != tx || ch["payment_id"] == nil {
		t.Fatalf("charge after the paid event: %v", ch)
	}

	second, _ := sendModuleInvoice(t, c, 5)
	held = pp.ScheduledInvoices()
	if len(held) != 2 || held[1].InvoiceID != second {
		t.Fatalf("second invoice: %+v", held)
	}
	if r, _ := pp.RunScheduledInvoice(held[1].ID, false, "Synthetic card expired"); r.Code != http.StatusNoContent {
		t.Fatalf("failed event: %d %s", r.Code, r.Body)
	}
	ch = autopayCharge(t, c, autopay, second)
	// The core keeps fixed words, never the module's own reason (PLN-13).
	if ch["status"] != "failed" || ch["failure_reason"] != "The payment module reported the charge failed." {
		t.Fatalf("charge after the failed event: %v", ch)
	}
	inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+second, nil)
	if inv.JSON["balance_due_cents"].(float64) <= 0 || c.Count(`SELECT count(*) FROM core.events WHERE action = 'payments.autopay_failed'`) != 1 {
		t.Fatalf("failed charge: invoice %s", inv.Body)
	}
	// A failed charge's invoice isn't scheduled again, even when it changes.
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+second+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	if len(pp.ScheduledInvoices()) != 2 {
		t.Fatal("a failed charge's invoice was scheduled again")
	}

	third, _ := sendModuleInvoice(t, c, 4)
	held = pp.ScheduledInvoices()
	if len(held) != 3 || held[2].InvoiceID != third || held[2].Status != "scheduled" {
		t.Fatalf("third invoice: %+v", held)
	}
	c.Client.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)
	if held = pp.ScheduledInvoices(); held[2].Status != "cancelled" {
		t.Fatalf("after stop: %+v", held)
	}
	if ch = autopayCharge(t, c, autopay, third); ch["status"] != "cancelled" {
		t.Fatalf("charge after stop: %v", ch)
	}
	if pp.Refused() != 0 {
		t.Fatalf("calls refused: %d", pp.Refused())
	}
	// No card, bank or grant text is kept outside the secret store.
	for _, call := range pp.Calls() {
		for k := range call.Input {
			if strings.Contains(k, "token") || strings.Contains(k, "card") {
				t.Fatalf("call carried %s", k)
			}
		}
	}
}

// TestAutopayModuleCancelAnswers: a cancel the module can't confirm keeps the charge
// scheduled and shows it to staff; nothing more is scheduled for the invoice until staff
// mark it checked. already_charged leaves the charge for its event, and unknown ids are
// refused.
func TestAutopayModuleCancelAnswers(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-2")
	invoice, _ := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()

	// outcome_unknown on the client's stop.
	pp.FailNext("cancel_scheduled", "outcome_unknown")
	stop := c.Client.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)
	if stop.Code != http.StatusBadGateway || stop.JSON["code"] != "autopay_cancel_failed" || !strings.Contains(stop.Body, "Autopay is still on") {
		t.Fatalf("stop with an unclear cancel: %d %s", stop.Code, stop.Body)
	}
	ch := autopayCharge(t, c, autopay, invoice)
	if ch["status"] != "scheduled" || ch["attention_code"] != "cancel_unknown" || !strings.Contains(ch["attention"].(string), "couldn't say whether this charge ran") {
		t.Fatalf("charge after an unclear cancel: %v", ch)
	}
	if got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil); got.JSON["status"] != "active" {
		t.Fatalf("autopay after an unclear cancel: %s", got.Body)
	}
	// The invoice changes; nothing more is scheduled while staff need to check.
	calls := len(pp.Calls())
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	if len(pp.Calls()) != calls {
		t.Fatal("the core called the module for a charge staff need to check")
	}
	// The page shows it, and the client can't mark it checked.
	if page := c.Attorney.Must(http.StatusOK, "GET", "/billing/autopay/"+autopay, nil); !strings.Contains(page.Body, "Mark as checked") {
		t.Fatal("the autopay page has no Mark as checked")
	}
	checked := "/api/v1/invoice-autopay/" + autopay + "/charges/" + ch["id"].(string) + "/checked"
	if r := c.Client.Do("POST", checked, nil); r.Code < 400 {
		t.Fatalf("client marked a charge checked: %d", r.Code)
	}
	// Staff check it: the charge stays with the module and is compared with the invoice,
	// which changed, so it is cancelled and scheduled again for the new balance.
	got := c.Attorney.Must(http.StatusOK, "POST", checked, nil)
	if c.Count(`SELECT count(*) FROM core.events WHERE action = 'invoice_autopay.charge_checked'`) != 1 {
		t.Fatalf("no checked event: %s", got.Body)
	}
	held = pp.ScheduledInvoices()
	if len(held) != 2 || held[0].Status != "cancelled" || held[1].Status != "scheduled" || held[1].AmountCents != held[0].AmountCents-100 {
		t.Fatalf("after the check: %+v", held)
	}

	// not_found: the module lost the charge. It stays scheduled for staff to check, and a
	// second stop doesn't ask the module again.
	lost := held[1].ID
	pp.DropScheduledInvoice(lost)
	if stop = c.Client.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil); stop.Code != http.StatusBadGateway {
		t.Fatalf("stop with a lost charge: %d %s", stop.Code, stop.Body)
	}
	ch = chargeOf(t, c, autopay, lost)
	if ch["status"] != "scheduled" || ch["attention_code"] != "cancel_not_found" || !strings.Contains(ch["attention"].(string), "didn't know this charge") {
		t.Fatalf("charge after not_found: %v", ch)
	}
	calls = len(pp.Calls())
	if stop = c.Client.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil); stop.Code != http.StatusConflict || len(pp.Calls()) != calls {
		t.Fatalf("second stop: %d %s", stop.Code, stop.Body)
	}
	got = c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+ch["id"].(string)+"/checked", nil)
	if ch = chargeOf(t, c, autopay, lost); ch["status"] != "cancelled" || ch["attention_code"] != nil {
		t.Fatalf("lost charge after the check: %v", ch)
	}
	// Checked, the invoice gets a new schedule; the client's stop then cancels it.
	held = pp.ScheduledInvoices()
	if len(held) != 2 || held[1].Status != "scheduled" || held[1].ID == lost {
		t.Fatalf("after the second check: %+v", held)
	}
	c.Client.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)

	// already_charged: the module ran the charge before the cancel came, so the stop
	// leaves it for the event, which records it.
	autopay = moduleAutopay(t, c, pp, "synthetic-module-charge-3")
	next, _ := sendModuleInvoice(t, c, 3)
	held = pp.ScheduledInvoices()
	last := held[len(held)-1]
	if last.InvoiceID != next {
		t.Fatalf("next invoice: %+v", held)
	}
	pp.FailNext("cancel_scheduled", "already_charged")
	c.Client.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)
	if ch = autopayCharge(t, c, autopay, next); ch["status"] != "scheduled" {
		t.Fatalf("already charged after stop: %v", ch)
	}
	if r, _ := pp.RunScheduledInvoice(last.ID, true, ""); r.Code != http.StatusNoContent {
		t.Fatalf("event after already_charged: %d %s", r.Code, r.Body)
	}
	if ch = autopayCharge(t, c, autopay, next); ch["status"] != "paid" {
		t.Fatalf("already charged after its event: %v", ch)
	}

	// An unknown autopay id answers not_found and records nothing. (A scheduled id the
	// core never recorded for a known autopay is set aside; see
	// TestAutopayModuleSetsAsideChargesItDoesntHold.)
	if r, _ := pp.PushEvent("plan.occurrence_paid", map[string]any{"kind": "autopay", "plan_id": nil, "recurring_id": nil, "autopay_id": "synthetic-unknown-autopay", "invoice_id": next,
		"scheduled_id": "synthetic-unknown", "provider_occurrence_id": "occ-unknown", "due_on": last.ScheduledFor, "amount_cents": 100, "attempts": 1,
		"transaction_id": "synthetic-unknown-tx", "paid_at": time.Now().UTC().Format(time.RFC3339)}); r.Code != http.StatusNotFound {
		t.Fatalf("unknown autopay id: %d %s", r.Code, r.Body)
	}
	if r := c.Attorney.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/charges/synthetic-unknown/checked", nil); r.Code != http.StatusNotFound {
		t.Fatalf("unknown charge checked: %d %s", r.Code, r.Body)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-unknown-tx'`) != 0 {
		t.Fatal("an unknown charge was recorded")
	}
}

// TestAutopayModuleStopCancelsRetriesOfAFailedCharge: the processor may retry a failed
// module charge on its own, and the module reports a retry it collects as a later paid
// occurrence. Turning autopay off sends the module cancel_scheduled for the failed charge
// too. While the module doesn't confirm the retries are cancelled, the stop is refused
// with 409 and autopay stays on; once it confirms, autopay is off and the charge stays
// failed and settled.
func TestAutopayModuleStopCancelsRetriesOfAFailedCharge(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-retry")
	invoice, _ := sendModuleInvoice(t, c, 10)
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
	calls := func(status string) int {
		return c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE operation = 'cancel_scheduled' AND charge_id = $1 AND status = $2`, ch["id"], status)
	}
	stop := "/api/v1/invoice-autopay/" + autopay + "/stop"

	// The module can't say whether the processor's retries are cancelled, or doesn't
	// answer: autopay stays on, and the call is answered so the next stop asks again.
	for i, code := range []string{"outcome_unknown", "unavailable"} {
		pp.FailNext("cancel_scheduled", code)
		res := c.Client.Do("POST", stop, nil)
		if res.Code != http.StatusConflict || res.JSON["code"] != "autopay_cancel_failed" || !strings.Contains(res.Body, "may still try it again") ||
			!strings.Contains(res.Body, "autopay is still on") {
			t.Fatalf("a stop the module didn't confirm the retries' cancel for (%s): %d %s", code, res.Code, res.Body)
		}
		if cancels() != i+1 {
			t.Fatalf("cancel_scheduled calls for the failed charge after %s: %d", code, cancels())
		}
		if got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil); got.JSON["status"] != "active" {
			t.Fatalf("autopay was turned off while the processor could still retry its failed charge: %s", got.Body)
		}
		if calls("answered") != i+1 || calls("waiting") != 0 {
			t.Fatalf("the unconfirmed cancel call: answered %d, waiting %d", calls("answered"), calls("waiting"))
		}
		if pp.ScheduledInvoices()[0].Status != "failed" {
			t.Fatalf("the module cancelled the retries it refused to: %+v", pp.ScheduledInvoices())
		}
	}

	// The stop again: the module confirms the retries are cancelled, so autopay is off.
	c.Client.Must(http.StatusOK, "POST", stop, nil)
	if cancels() != 3 || pp.ScheduledInvoices()[0].Status != "cancelled" {
		t.Fatalf("the module didn't cancel the failed charge's retries: %d calls, %+v", cancels(), pp.ScheduledInvoices())
	}
	if got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil); got.JSON["status"] != "stopped" {
		t.Fatalf("autopay after a confirmed cancel: %s", got.Body)
	}
	if ch = chargeOf(t, c, autopay, sid); ch["status"] != "failed" ||
		c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id = $1 AND status = 'failed' AND processor_settled`, ch["id"]) != 1 {
		t.Fatalf("the failed charge after the confirmed cancel: %v", ch)
	}
	if calls("answered") != 3 || calls("waiting") != 0 {
		t.Fatalf("cancel calls: answered %d, waiting %d", calls("answered"), calls("waiting"))
	}
}

// TestAutopayModuleCancelAnswerNamesTheCharge: a cancel_scheduled answer of "cancelled"
// that names another scheduled id, or none, counts as no answer. The charge stays
// scheduled, autopay stays on, and the invoice gets no new schedule while the first
// charge may still be live.
func TestAutopayModuleCancelAnswerNamesTheCharge(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-name")
	invoice, _ := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].Status != "scheduled" {
		t.Fatalf("scheduled: %+v", held)
	}
	for i, answer := range []map[string]any{{"scheduled_id": "synthetic-other-charge", "status": "cancelled"}, {"status": "cancelled"}} {
		if i > 0 {
			// Let this stop send a fresh cancel rather than the waiting one again.
			if c.Count(`WITH u AS (UPDATE core.invoice_autopay_module_calls SET status = 'abandoned' WHERE operation = 'cancel_scheduled' AND status = 'waiting' RETURNING 1) SELECT count(*) FROM u`) != 1 {
				t.Fatal("the cancel isn't waiting")
			}
		}
		pp.AnswerNext("cancel_scheduled", answer)
		if stop := c.Client.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil); stop.Code == http.StatusOK {
			t.Fatalf("stop on a cancel answer naming %v: %d %s", answer["scheduled_id"], stop.Code, stop.Body)
		}
		if ch := autopayCharge(t, c, autopay, invoice); ch["status"] != "scheduled" {
			t.Fatalf("charge after a cancel answer naming %v: %v", answer["scheduled_id"], ch)
		}
		if got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil); got.JSON["status"] != "active" {
			t.Fatalf("autopay after a cancel answer naming %v: %s", answer["scheduled_id"], got.Body)
		}
		if c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE operation = 'cancel_scheduled' AND status = 'answered' AND outcome = 'cancelled'`) != 0 {
			t.Fatal("a cancel answer for another charge was taken as the cancel")
		}
	}
	// The invoice changes: the waiting cancel goes again with its request_id, and no second
	// schedule goes out while the first charge stands.
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	schedules := 0
	for _, call := range pp.Calls() {
		if call.Operation == "schedule_invoice" {
			schedules++
		}
	}
	if schedules != 1 {
		t.Fatalf("a second schedule went out: %+v", pp.Calls())
	}
	if held = pp.ScheduledInvoices(); len(held) != 1 || held[0].Status != "scheduled" {
		t.Fatalf("module's charges: %+v", held)
	}
}

// TestAutopayModuleStaysWithItsModule: a lost schedule_invoice answer is sent again with
// the same request_id to the autopay's module, even after payments.processor changes; a
// push from another module is refused; and when the module loses its setup the autopay
// says so, refuses changes, schedules nothing and treats nothing as cancelled.
func TestAutopayModuleStaysWithItsModule(t *testing.T) {
	c, first := planModuleFixture(t)
	autopay := moduleAutopay(t, c, first, "synthetic-module-charge-4")

	// The module can't answer while the invoice is sent, so the call waits.
	first.SetUnavailable("schedule_invoice", true)
	invoice, _ := sendModuleInvoice(t, c, 10)
	if autopayCharge(t, c, autopay, invoice) != nil || len(first.ScheduledInvoices()) != 0 || len(scheduleCalls(first, "schedule_invoice")) == 0 {
		t.Fatal("an unanswered call was recorded, or never sent")
	}
	// payments.processor changes while the call waits.
	second := installPlanProcessor(t, c, "synthetic-plans-two")
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "synthetic-plans-two"})
	first.SetUnavailable("schedule_invoice", false)
	// The timed retry sends the same request_id to the autopay's module and records the
	// charge with it.
	c.PollAutopay()
	calls := scheduleCalls(first, "schedule_invoice")
	for _, call := range calls {
		if call.RequestID != calls[0].RequestID {
			t.Fatalf("a retry used a new request_id: %+v", calls)
		}
	}
	if len(calls) < 2 || len(second.Calls()) != 0 || len(first.ScheduledInvoices()) != 1 {
		t.Fatalf("schedule calls: %+v, second module %d", calls, len(second.Calls()))
	}
	// A lost answer is sent again with the same request_id too, and the module's event
	// for the charge is recorded.
	held := first.ScheduledInvoices()[0]
	if ch := autopayCharge(t, c, autopay, invoice); ch == nil || ch["status"] != "scheduled" || ch["processor"] != "synthetic-plans" || ch["scheduled_id"] != held.ID {
		t.Fatalf("charge after the retry: %v", ch)
	}
	if r, _ := first.RunScheduledInvoice(held.ID, true, ""); r.Code != http.StatusNoContent {
		t.Fatalf("paid event: %d %s", r.Code, r.Body)
	}
	if ch := autopayCharge(t, c, autopay, invoice); ch["status"] != "paid" {
		t.Fatalf("charge after its event: %v", ch)
	}

	// New invoices still go to the autopay's module, not the selected one.
	next, _ := sendModuleInvoice(t, c, 5)
	if got := first.ScheduledInvoices(); len(got) != 2 || got[1].InvoiceID != next || len(second.Calls()) != 0 {
		t.Fatalf("after the setting changed: %+v", got)
	}
	nextID := first.ScheduledInvoices()[1].ID
	// The selected module can't report on a charge scheduled with the first.
	if r, _ := second.PushEvent("plan.occurrence_paid", map[string]any{"kind": "autopay", "plan_id": nil, "recurring_id": nil, "autopay_id": autopay, "invoice_id": next,
		"scheduled_id": nextID, "provider_occurrence_id": "second-occ", "due_on": time.Now().UTC().Format(time.DateOnly), "amount_cents": 100, "attempts": 1,
		"transaction_id": "second-tx", "paid_at": time.Now().UTC().Format(time.RFC3339)}); r.Code != http.StatusForbidden {
		t.Fatalf("push from the other module: %d %s", r.Code, r.Body)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'second-tx'`) != 0 {
		t.Fatal("the other module's push was recorded")
	}

	// The first module loses its setup.
	c.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/synthetic-plans/disable", nil)
	got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil)
	if got.JSON["status"] != "active" || !strings.Contains(got.JSON["attention"].(string), "payment module, synthetic-plans, can't be reached") {
		t.Fatalf("autopay with an unreachable module: %s", got.Body)
	}
	if ch := autopayCharge(t, c, autopay, next); ch["status"] != "scheduled" || !strings.Contains(ch["attention"].(string), "can't be reached") {
		t.Fatalf("charge with an unreachable module: %v", ch)
	}
	if !strings.Contains(c.Attorney.Must(http.StatusOK, "GET", "/billing/autopay/"+autopay, nil).Body, "synthetic-plans, can&#39;t be reached") {
		t.Fatal("the autopay page doesn't say the module can't be reached")
	}
	before := len(first.Calls())
	stop := c.Client.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)
	if stop.Code != http.StatusConflict || stop.JSON["code"] != "module_unreachable" || len(first.Calls()) != before {
		t.Fatalf("stop with an unreachable module: %d %s", stop.Code, stop.Body)
	}
	sendModuleInvoice(t, c, 3)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+next+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	if len(first.Calls()) != before || len(second.Calls()) != 0 {
		t.Fatal("the core called a module for an autopay whose module can't be reached")
	}
	if ch := autopayCharge(t, c, autopay, next); ch["status"] != "scheduled" {
		t.Fatalf("an unreachable module's charge was treated as cancelled: %v", ch)
	}
	// A new autopay on the selected module can't replace this one until it is reachable.
	init := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": c.Open})
	offer, _ := init.JSON["autopay"].(map[string]any)
	if offer == nil || offer["offered"] != true {
		t.Fatalf("no box with the second module: %s", init.Body)
	}
	r := c.Client.Do("POST", "/api/v1/payments/processor-initializations", map[string]any{"processor_module_id": "synthetic-plans-two", "contact_id": init.JSON["contact_id"],
		"matter_id": c.Open, "amount_cents": 5000, "destination": "trust", "trust_account_id": init.JSON["trust_account_id"],
		"autopay": true, "autopay_cap_cents": moduleChargeCap, "autopay_authorization_text": offer["authorization_text"]})
	if r.Code != http.StatusConflict || r.JSON["code"] != "module_unreachable" {
		t.Fatalf("replacing an autopay whose module can't be reached: %d %s", r.Code, r.Body)
	}
	// A push while the module lacks its setup is refused; once it's back, the retry of the
	// same event is recorded.
	push, ev := first.RunScheduledInvoice(nextID, true, "")
	if push.Code == http.StatusNoContent || c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1`, nextID+"-tx") != 0 {
		t.Fatalf("push without the setup: %d %s", push.Code, push.Body)
	}
	c.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/synthetic-plans/enable", nil)
	if again := c.PushContractEvent("synthetic-plans", ev); again.Code != http.StatusNoContent {
		t.Fatalf("retried push: %d %s", again.Code, again.Body)
	}
	if ch := autopayCharge(t, c, autopay, next); ch["status"] != "paid" {
		t.Fatalf("charge after the retried push: %v", ch)
	}
}

// TestAutopayModuleSentWhileDisabledIsScheduledWhenBack: an invoice sent while the
// autopay's module is disabled gets no call, but its work stays saved, as a sent invoice,
// through every poll while the module is off; once the module is enabled again, the next
// poll schedules the invoice on it, once.
func TestAutopayModuleSentWhileDisabledIsScheduledWhenBack(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-wait")

	c.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/synthetic-plans/disable", nil)
	invoice, balance := sendModuleInvoice(t, c, 10)
	waiting := func() int {
		return c.Count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id = $1 AND sent`, invoice)
	}
	if len(scheduleCalls(pp, "schedule_invoice")) != 0 || autopayCharge(t, c, autopay, invoice) != nil {
		t.Fatal("the core called a disabled module, or recorded a charge for it")
	}
	if waiting() != 1 {
		t.Fatal("the invoice sent while the module was disabled lost its work")
	}
	// A poll while the module is still off calls nothing and keeps the work.
	c.PollAutopay()
	if len(scheduleCalls(pp, "schedule_invoice")) != 0 || waiting() != 1 {
		t.Fatal("a poll while the module was disabled called it or dropped the work")
	}

	c.Admin.Must(http.StatusOK, "POST", "/api/v1/modules/synthetic-plans/enable", nil)
	c.PollAutopay()
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].InvoiceID != invoice || held[0].AmountCents != balance || held[0].AutopayID != autopay || held[0].Status != "scheduled" {
		t.Fatalf("scheduled after the module came back: %+v for %d", held, balance)
	}
	if ch := autopayCharge(t, c, autopay, invoice); ch == nil || ch["status"] != "scheduled" || ch["scheduled_id"] != held[0].ID {
		t.Fatalf("core's charge after the module came back: %v", ch)
	}
	if waiting() != 0 {
		t.Fatal("the invoice's work stayed after it was scheduled")
	}
	// Another poll schedules nothing more.
	c.PollAutopay()
	if len(pp.ScheduledInvoices()) != 1 || len(scheduleCalls(pp, "schedule_invoice")) != 1 {
		t.Fatalf("the invoice was scheduled again: %+v", pp.ScheduledInvoices())
	}
}

// TestAutopayModulePushCantSendAnotherModulesCall: an occurrence event can be the first
// word of a schedule_invoice answer that never reached the core, so the core sends that
// call again before it answers the event. A second module that pushes an occurrence naming
// the first module's autopay and invoice, while the first module's schedule call for that
// invoice waits, must not get that call sent: the first module gets no call, the call
// stays waiting, no charge is recorded and the push is refused. The first module's own
// retry then schedules the invoice once.
func TestAutopayModulePushCantSendAnotherModulesCall(t *testing.T) {
	c, first := planModuleFixture(t)
	autopay := moduleAutopay(t, c, first, "synthetic-module-charge-cross")
	first.SetUnavailable("schedule_invoice", true)
	invoice, _ := sendModuleInvoice(t, c, 10)
	waiting := scheduleCalls(first, "schedule_invoice")
	if len(waiting) == 0 || len(first.ScheduledInvoices()) != 0 || c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id = $1 AND status = 'waiting'`, invoice) != 1 {
		t.Fatal("no waiting schedule call for the invoice")
	}
	first.SetUnavailable("schedule_invoice", false)
	second := installPlanProcessor(t, c, "synthetic-plans-two")

	calls := len(first.Calls())
	autopayPush(t, second, http.StatusForbidden, true, autopay, invoice, "synthetic-second-scheduled", time.Now().UTC().Format(time.DateOnly), "synthetic-second-tx", 100)
	if len(first.Calls()) != calls || len(first.ScheduledInvoices()) != 0 || len(second.Calls()) != 0 {
		t.Fatalf("another module's push sent a call: first %d calls after %d, %d scheduled; second %d", len(first.Calls()), calls, len(first.ScheduledInvoices()), len(second.Calls()))
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id = $1 AND status = 'waiting' AND request_id = $2`, invoice, waiting[0].RequestID) != 1 ||
		c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id = $1`, invoice) != 0 ||
		c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-second-tx'`) != 0 {
		t.Fatal("another module's push changed the first module's call, charges or payments")
	}

	// The first module's own retry sends its call with its request_id and records the charge.
	c.PollAutopay()
	held := first.ScheduledInvoices()
	if len(held) != 1 || held[0].InvoiceID != invoice || callsWith(first, "schedule_invoice", waiting[0].RequestID) != len(scheduleCalls(first, "schedule_invoice")) {
		t.Fatalf("the first module's retry: %+v", held)
	}
	if ch := autopayCharge(t, c, autopay, invoice); ch == nil || ch["status"] != "scheduled" || ch["scheduled_id"] != held[0].ID {
		t.Fatalf("charge after the retry: %v", ch)
	}
}

// TestAutopayModuleWalls: only the client in their own session can tick the box, walls
// apply to reads and the checked action, and a module without the setup can't push.
func TestAutopayModuleWalls(t *testing.T) {
	c, pp := planModuleFixture(t)
	init := c.Client.Must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": c.Open})
	offer, _ := init.JSON["autopay"].(map[string]any)
	body := map[string]any{"processor_module_id": "synthetic-plans", "contact_id": c.ClientContact, "matter_id": c.Open, "amount_cents": 5000, "destination": "trust",
		"trust_account_id": init.JSON["trust_account_id"], "autopay": true, "autopay_cap_cents": moduleChargeCap, "autopay_authorization_text": offer["authorization_text"]}
	if r := c.Attorney.Do("POST", "/api/v1/payments/processor-initializations", body); r.Code != http.StatusForbidden {
		t.Fatalf("staff ticked the box: %d %s", r.Code, r.Body)
	}
	agent := c.AgentToken(coretest.Attorney, "payments:write", "trust:write")
	if r := agent.Do("POST", "/api/v1/payments/processor-initializations", body); r.Code != http.StatusForbidden {
		t.Fatalf("agent ticked the box: %d %s", r.Code, r.Body)
	}
	body["autopay_authorization_text"] = "Synthetic other words"
	if r := c.Client.Do("POST", "/api/v1/payments/processor-initializations", body); r.Code != http.StatusConflict || r.JSON["code"] != "autopay_terms_changed" {
		t.Fatalf("changed words: %d %s", r.Code, r.Body)
	}
	if c.Count(`SELECT count(*) FROM billing_records WHERE kind = 'processor_initialization'`) != 0 {
		t.Fatal("a refused box authorized the processor")
	}

	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-5")
	invoice, _ := sendModuleInvoice(t, c, 10)
	pp.FailNext("cancel_scheduled", "outcome_unknown")
	c.Client.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)
	ch := autopayCharge(t, c, autopay, invoice)
	c.Wall(c.Open, c.Attorney, c.Client)
	if r := c.Staff.Do("GET", "/api/v1/invoice-autopay/"+autopay, nil); r.Code != http.StatusNotFound {
		t.Fatalf("staff outside the wall read: %d", r.Code)
	}
	if r := c.Staff.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+ch["id"].(string)+"/checked", nil); r.Code != http.StatusNotFound {
		t.Fatalf("staff outside the wall marked checked: %d %s", r.Code, r.Body)
	}
	c.Handle("synthetic-not-plans", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	install2d(t, c, "synthetic-not-plans", []string{"contracts:provide", "payments:write"}, "")
	held := pp.ScheduledInvoices()[0]
	if r := c.ModuleClient("synthetic-not-plans").Do("POST", "/api/v1/modules/contracts/payment.plans.v1/events", map[string]any{"contract": "payment.plans.v1", "event": "plan.occurrence_paid",
		"event_id": "01900000-0000-7000-8000-000000000002", "occurred_at": time.Now().UTC().Format(time.RFC3339), "data": map[string]any{"kind": "autopay", "plan_id": nil, "recurring_id": nil,
			"autopay_id": autopay, "invoice_id": invoice, "scheduled_id": held.ID, "provider_occurrence_id": "x", "due_on": held.ScheduledFor, "amount_cents": held.AmountCents,
			"attempts": 1, "transaction_id": "synthetic-not-plans-tx", "paid_at": time.Now().UTC().Format(time.RFC3339)}}); r.Code != http.StatusForbidden {
		t.Fatalf("push from a module without the setup: %d %s", r.Code, r.Body)
	}
	if c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-not-plans-tx'`) != 0 {
		t.Fatal("a push from a module without the setup was recorded")
	}
	// Inside the wall, the attorney marks it checked.
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+ch["id"].(string)+"/checked", nil)
}

// callsWith counts the module calls of op sent with request.
func callsWith(pp *coretest.PlanProcessor, op, request string) int {
	n := 0
	for _, call := range scheduleCalls(pp, op) {
		if call.RequestID == request {
			n++
		}
	}
	return n
}

// TestAutopayModuleCallsFollowTheirState (PLN-11, PLN-12): a module call that got no
// answer keeps its request_id only while the state it was made for holds. A
// schedule_invoice for an autopay that was replaced (turned off and on again from a new
// payment) is never sent again. The module may hold the charge it asked for, so the
// invoice gets no new schedule until staff mark that schedule checked; then the new
// autopay schedules the invoice with a new request_id. A charge the module made from the old call is set aside when it runs:
// its money is recorded once as a trust deposit, not applied to the invoice, and the
// charge is flagged for staff. A cancel_scheduled is sent again with its request_id while
// its charge is still scheduled, and never once the charge has run.
func TestAutopayModuleCallsFollowTheirState(t *testing.T) {
	c, pp := planModuleFixture(t)
	first := moduleAutopay(t, c, pp, "synthetic-module-charge-6")

	// The module can't answer while the invoice is sent, so the call waits with nothing
	// scheduled; then the client pays again with the box ticked, which replaces the autopay.
	pp.SetUnavailable("schedule_invoice", true)
	invoice, balance := sendModuleInvoice(t, c, 10)
	calls := scheduleCalls(pp, "schedule_invoice")
	if len(calls) == 0 || calls[0].PlanID != first || len(pp.ScheduledInvoices()) != 0 {
		t.Fatalf("waiting schedule call: %+v", calls)
	}
	old := calls[0].RequestID
	tries := callsWith(pp, "schedule_invoice", old)
	if tries != len(calls) {
		t.Fatalf("a retry used a new request_id: %+v", calls)
	}
	pp.SetUnavailable("schedule_invoice", false)
	second := moduleAutopay(t, c, pp, "synthetic-module-charge-7")
	if callsWith(pp, "schedule_invoice", old) != tries {
		t.Fatalf("the replaced autopay's call was sent again: %+v", scheduleCalls(pp, "schedule_invoice"))
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE request_id = $1 AND status = 'abandoned'`, old) != 1 {
		t.Fatal("the replaced autopay's call wasn't abandoned")
	}
	// The module may hold the charge that call asked for, so the invoice gets no new
	// schedule until staff check the module and mark the old schedule checked.
	unknown := chargeOf(t, c, first, "unknown:"+old)
	if unknown["attention_code"] != "schedule_unknown" || unknown["invoice_id"] != invoice || unknown["status"] != "cancelled" || len(pp.ScheduledInvoices()) != 0 {
		t.Fatalf("the abandoned schedule: %v %+v", unknown, pp.ScheduledInvoices())
	}
	c.PollAutopay()
	if len(pp.ScheduledInvoices()) != 0 || autopayCharge(t, c, second, invoice) != nil {
		t.Fatalf("the invoice was scheduled again while the old schedule's outcome was unknown: %+v", pp.ScheduledInvoices())
	}
	checked := "/api/v1/invoice-autopay/" + first + "/charges/" + unknown["id"].(string) + "/checked"
	if r := c.Attorney.Do("POST", checked, nil); r.Code != http.StatusBadRequest || r.JSON["field"] != "outcome" {
		t.Fatalf("a check without what the module did: %d %s", r.Code, r.Body)
	}
	if len(pp.ScheduledInvoices()) != 0 || chargeOf(t, c, first, "unknown:"+old)["attention_code"] != "schedule_unknown" {
		t.Fatal("a refused check changed the hold")
	}
	c.Attorney.Must(http.StatusOK, "POST", checked, map[string]any{"outcome": "not_charged"})
	if got := chargeOf(t, c, first, "unknown:"+old); got["attention_code"] != nil || got["status"] != "cancelled" {
		t.Fatalf("the old schedule after the check: %v", got)
	}
	held := pp.ScheduledInvoices()
	if len(held) != 1 || held[0].AutopayID != second || held[0].InvoiceID != invoice || held[0].AmountCents != balance || held[0].SourceChargeID != "synthetic-module-charge-7" {
		t.Fatalf("the new autopay's schedule: %+v", held)
	}
	last := scheduleCalls(pp, "schedule_invoice")
	if last[len(last)-1].RequestID == old || last[len(last)-1].PlanID != second {
		t.Fatalf("the new autopay reused the old request_id: %+v", last)
	}
	if ch := autopayCharge(t, c, second, invoice); ch == nil || ch["status"] != "scheduled" || ch["scheduled_id"] != held[0].ID {
		t.Fatalf("the new autopay's charge: %v", ch)
	}
	c.PollAutopay()
	if callsWith(pp, "schedule_invoice", old) != tries {
		t.Fatal("the timed retry sent the abandoned call")
	}

	// This time the module schedules but its answer is lost, and the autopay is replaced
	// before the call is sent again. The old call is abandoned, the module refuses a second
	// schedule for the invoice, and when it runs the charge it made, the core sets it
	// aside on the autopay it was made for: money recorded once, invoice left open and held.
	pp.SetLosing("schedule_invoice", true)
	next, _ := sendModuleInvoice(t, c, 5)
	held = pp.ScheduledInvoices()
	orphan := held[len(held)-1]
	if orphan.InvoiceID != next || orphan.AutopayID != second || autopayCharge(t, c, second, next) != nil {
		t.Fatalf("lost schedule answer: %+v", held)
	}
	lost := scheduleCalls(pp, "schedule_invoice")
	lostID := lost[len(lost)-1].RequestID
	lostTries := callsWith(pp, "schedule_invoice", lostID)
	pp.SetLosing("schedule_invoice", false)
	third := moduleAutopay(t, c, pp, "synthetic-module-charge-8")
	if callsWith(pp, "schedule_invoice", lostID) != lostTries {
		t.Fatal("the lost call was sent again after its autopay was replaced")
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE request_id = $1 AND status = 'abandoned'`, lostID) != 1 {
		t.Fatal("the lost call wasn't abandoned")
	}
	// The first invoice's charge moved to the newest autopay.
	if ch := autopayCharge(t, c, third, invoice); ch == nil || ch["status"] != "scheduled" {
		t.Fatalf("first invoice after the second replacement: %v", ch)
	}
	// A historical charge from another processor can use the exact same
	// schedule ID. It must not prevent recovery of this module's abandoned call.
	if n := c.Count(`WITH a AS (
		INSERT INTO core.invoice_autopay (id,matter_id,contact_id,client_user_id,source_charge_id,cap_cents,authorization_text,authorized_at,status,created_at,updated_at,processor)
		SELECT 'synthetic-collision-autopay',matter_id,contact_id,client_user_id,'synthetic-other-card',cap_cents,authorization_text,authorized_at,'stopped',created_at,updated_at,'lawpay'
		FROM core.invoice_autopay WHERE id = $1 RETURNING *
	), ch AS (
		INSERT INTO core.invoice_autopay_charges (id,autopay_id,invoice_id,matter_id,scheduled_id,amount_cents,scheduled_for,status,created_at,updated_at,processor)
		SELECT 'synthetic-collision-charge',id,'synthetic-other-invoice',matter_id,$2,100,CURRENT_DATE,'cancelled',created_at,updated_at,'lawpay' FROM a RETURNING id
	) SELECT count(*) FROM ch`, second, orphan.ID); n != 1 {
		t.Fatal("could not create historical processor-scoped collision")
	}
	r, ev := pp.RunScheduledInvoice(orphan.ID, true, "")
	if r.Code != http.StatusNoContent {
		t.Fatalf("event for the old call's charge: %d %s", r.Code, r.Body)
	}
	if again := c.PushContractEvent("synthetic-plans", ev); again.Code != http.StatusNoContent {
		t.Fatalf("repeat event: %d %s", again.Code, again.Body)
	}
	tx := orphan.ID + "-tx"
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND source = 'synthetic-plans' AND status = 'completed' AND destination = 'trust'`, tx); n != 1 {
		t.Fatalf("payments for the old call's charge: %d", n)
	}
	// The charge is saved for the autopay the call was made for and, with its money set
	// aside, marked paid, so autopay never charges that invoice again.
	if ch := chargeOf(t, c, second, orphan.ID); ch["status"] != "paid" || ch["attention_code"] != "set_aside" || ch["invoice_id"] != next || ch["payment_id"] != nil {
		t.Fatalf("the old call's charge: %v", ch)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+next, nil); inv.JSON["balance_due_cents"].(float64) != float64(orphan.AmountCents) {
		t.Fatalf("the old call's charge was applied to its invoice: %s", inv.Body)
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE scheduled_id = $1 AND processor = 'synthetic-plans'`, orphan.ID) != 1 {
		t.Fatal("the old call's charge was recorded twice")
	}

	// A cancel that got no answer is sent again with its request_id while the charge is
	// still scheduled.
	pp.SetUnavailable("cancel_scheduled", true)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	cancels := scheduleCalls(pp, "cancel_scheduled")
	if len(cancels) == 0 {
		t.Fatal("no cancel was sent for the changed invoice")
	}
	waiting := cancels[len(cancels)-1].RequestID
	pp.SetUnavailable("cancel_scheduled", false)
	c.PollAutopay()
	if callsWith(pp, "cancel_scheduled", waiting) < 2 {
		t.Fatalf("the waiting cancel wasn't sent again with its request_id: %+v", scheduleCalls(pp, "cancel_scheduled"))
	}
	ch := autopayCharge(t, c, third, invoice)
	held = pp.ScheduledInvoices()
	if ch == nil || ch["status"] != "scheduled" || held[len(held)-1].ID != ch["scheduled_id"] || held[len(held)-1].AmountCents != balance-100 {
		t.Fatalf("after the cancel was sent again: %v %+v", ch, held)
	}

	// A cancel that got no answer while the charge then ran is never sent again.
	pp.SetUnavailable("cancel_scheduled", true)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	cancels = scheduleCalls(pp, "cancel_scheduled")
	waiting = cancels[len(cancels)-1].RequestID
	ran := ch["scheduled_id"].(string)
	if r, _ := pp.RunScheduledInvoice(ran, true, ""); r.Code != http.StatusNoContent {
		t.Fatalf("paid event while a cancel waits: %d %s", r.Code, r.Body)
	}
	pp.SetUnavailable("cancel_scheduled", false)
	sent := callsWith(pp, "cancel_scheduled", waiting)
	c.PollAutopay()
	if callsWith(pp, "cancel_scheduled", waiting) != sent {
		t.Fatal("a cancel for a charge that ran was sent again")
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE request_id = $1 AND status = 'abandoned'`, waiting) != 1 {
		t.Fatal("the cancel for a charge that ran wasn't abandoned")
	}
	if ch = chargeOf(t, c, third, ran); ch["status"] != "paid" {
		t.Fatalf("the charge that ran: %v", ch)
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE status = 'waiting'`) != 0 {
		t.Fatal("calls still wait after the state changed")
	}
}

// autopayNotices counts the attention notices user got for autopay.
func autopayNotices(c *coretest.Core, autopay, user string) int {
	return c.Count(`SELECT count(*) FROM core.notifications WHERE kind = 'invoice_autopay_attention' AND link = $1 AND user_id = $2`, "/billing/autopay/"+autopay, user)
}

// autopayPush pushes an occurrence event of kind autopay from pp and wants want back.
func autopayPush(t *testing.T, pp *coretest.PlanProcessor, want int, paid bool, autopay, invoice, scheduled, due, tx string, cents int64) {
	t.Helper()
	data := map[string]any{"kind": "autopay", "plan_id": nil, "recurring_id": nil, "autopay_id": autopay, "invoice_id": invoice, "scheduled_id": scheduled,
		"provider_occurrence_id": "occ-" + scheduled, "due_on": due, "amount_cents": cents, "attempts": 1, "transaction_id": nil}
	event := "plan.occurrence_failed"
	if paid {
		event, data["transaction_id"], data["paid_at"] = "plan.occurrence_paid", tx, time.Now().UTC().Format(time.RFC3339)
	} else {
		data["failed_at"], data["reason"] = time.Now().UTC().Format(time.RFC3339), "Synthetic card declined."
	}
	if r, _ := pp.PushEvent(event, data); r.Code != want {
		t.Fatalf("push %s for %s: %d %s", event, scheduled, r.Code, r.Body)
	}
}

// TestAutopayModuleSetsAsideChargesItDoesntHold (PLN-11, PLN-12, PRD 5.8): an occurrence
// event counts toward an autopay charge only while the core holds that charge as
// scheduled for the autopay the event names. A charge from an ended schedule (one the
// core cancelled when the invoice changed or the client turned autopay off), a second
// transaction on a paid charge are each set aside: money is recorded once as a trust deposit on the
// matter and never applied to the invoice, the charge is flagged, and staff inside the
// wall get one email and one notice per push, sent after the recording commits. A
// cancelled charge the module ran anyway is marked paid, so it holds its invoice, and the
// replacement the core scheduled for that invoice is cancelled with the module: the
// invoice is collected once, never a second time. Mark as checked clears the flag and
// nothing else. An invoice off the autopay's matter, a push naming the autopay from
// another module, and a scheduled id the core never recorded and no saved call made,
// record nothing.
func TestAutopayModuleSetsAsideChargesItDoesntHold(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-9")
	invoice, balance := sendModuleInvoice(t, c, 10)
	ended := pp.ScheduledInvoices()[0]
	// The invoice changes before its date, so the core cancels that charge and schedules
	// a new one.
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	held := pp.ScheduledInvoices()
	if len(held) != 2 || held[0].Status != "cancelled" || held[1].Status != "scheduled" || held[1].AmountCents != balance-100 {
		t.Fatalf("after the change: %+v", held)
	}
	current := held[1]
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	// The module runs the cancelled charge anyway. It is set aside: money once, not applied.
	r, ev := pp.RunScheduledInvoice(ended.ID, true, "")
	if r.Code != http.StatusNoContent {
		t.Fatalf("event for the cancelled charge: %d %s", r.Code, r.Body)
	}
	if again := c.PushContractEvent("synthetic-plans", ev); again.Code != http.StatusNoContent {
		t.Fatalf("repeat event: %d %s", again.Code, again.Body)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, ended.ID, ended.ScheduledFor, ended.ID+"-tx", ended.AmountCents)
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND source = 'synthetic-plans' AND status = 'completed' AND destination = 'trust'`, ended.ID+"-tx"); n != 1 {
		t.Fatalf("deposits for the cancelled charge: %d", n)
	}
	ch := chargeOf(t, c, autopay, ended.ID)
	if ch["status"] != "paid" || ch["attention_code"] != "set_aside" || ch["payment_id"] != nil || !strings.Contains(ch["attention"].(string), "doesn't hold it as scheduled") {
		t.Fatalf("cancelled charge after its event: %v", ch)
	}
	// The invoice was collected once, so the replacement is cancelled with the module before
	// it can run, and nothing new is scheduled for the invoice.
	for _, h := range pp.ScheduledInvoices() {
		if h.InvoiceID == invoice && h.Status == "scheduled" {
			t.Fatalf("the replacement is still live with the module after the cancelled charge was collected: %+v", pp.ScheduledInvoices())
		}
	}
	if ch = chargeOf(t, c, autopay, current.ID); ch["status"] != "cancelled" || ch["payment_id"] != nil {
		t.Fatalf("replacement after the cancelled charge was collected: %v", ch)
	}
	c.PollAutopay()
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id = $1 AND status = 'scheduled'`, invoice); n != 0 || len(pp.ScheduledInvoices()) != 2 {
		t.Fatalf("the invoice was scheduled again after its money was set aside: %d %+v", n, pp.ScheduledInvoices())
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil); inv.JSON["balance_due_cents"].(float64) != float64(balance-100) {
		t.Fatalf("a set-aside charge was applied to its invoice: %s", inv.Body)
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_module_events WHERE set_aside`); n != 2 {
		t.Fatalf("set-aside event rows: %d", n)
	}
	if got := autopayNotices(c, autopay, c.Attorney.ID); got != 2 {
		t.Fatalf("attorney notices after two pushes: %d", got)
	}
	c.DeliverMail()
	var told int
	for _, m := range c.Mail.To(c.Attorney.Email)[mails:] {
		if strings.Contains(m.Data, "Check an autopay charge with the payment module") {
			told++
		}
	}
	if told != 2 {
		t.Fatalf("staff emails after two pushes: %d", told)
	}
	if page := c.Attorney.Must(http.StatusOK, "GET", "/billing/autopay/"+autopay, nil); !strings.Contains(page.Body, "Mark as checked") {
		t.Fatal("the autopay page has no Mark as checked for a set-aside charge")
	}

	// A charge the core holds still counts, and is applied to its invoice.
	second, _ := sendModuleInvoice(t, c, 6)
	held = pp.ScheduledInvoices()
	current = held[len(held)-1]
	if current.InvoiceID != second || current.Status != "scheduled" {
		t.Fatalf("other invoice: %+v", held)
	}
	if r, _ := pp.RunScheduledInvoice(current.ID, true, ""); r.Code != http.StatusNoContent {
		t.Fatalf("event for the current charge: %d %s", r.Code, r.Body)
	}
	if ch = chargeOf(t, c, autopay, current.ID); ch["status"] != "paid" || ch["attention_code"] != nil || ch["lawpay_transaction_id"] != current.ID+"-tx" {
		t.Fatalf("current charge after its event: %v", ch)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+second, nil); inv.JSON["balance_due_cents"].(float64) != 0 {
		t.Fatalf("the current charge wasn't applied: %s", inv.Body)
	}
	// A second transaction on the paid charge is set aside; the charge keeps its own.
	autopayPush(t, pp, http.StatusNoContent, true, autopay, second, current.ID, current.ScheduledFor, "synthetic-second-tx", current.AmountCents)
	if ch = chargeOf(t, c, autopay, current.ID); ch["status"] != "paid" || ch["attention_code"] != "set_aside" || ch["lawpay_transaction_id"] != current.ID+"-tx" {
		t.Fatalf("paid charge after a second transaction: %v", ch)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-second-tx' AND destination = 'trust' AND status = 'completed'`); n != 1 {
		t.Fatalf("deposits for the second transaction: %d", n)
	}

	// Mark as checked clears the flag; the status and the money stay.
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+chargeOf(t, c, autopay, ended.ID)["id"].(string)+"/checked", nil)
	if ch = chargeOf(t, c, autopay, ended.ID); ch["status"] != "paid" || ch["attention_code"] != nil {
		t.Fatalf("set-aside charge after the check: %v", ch)
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id = $1 AND status = 'scheduled'`, invoice); n != 0 {
		t.Fatalf("the check freed the invoice its set-aside money was collected for: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1`, ended.ID+"-tx"); n != 1 {
		t.Fatalf("deposits after the check: %d", n)
	}

	// The client turns autopay off, which cancels the next invoice's charge; the module
	// then reports it failed. Nothing is charged, nobody is told the client's charge
	// failed, and staff are told to check it.
	next, _ := sendModuleInvoice(t, c, 4)
	held = pp.ScheduledInvoices()
	stopped := held[len(held)-1]
	if stopped.InvoiceID != next {
		t.Fatalf("next invoice: %+v", held)
	}
	c.Client.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil)
	failed := c.Count(`SELECT count(*) FROM core.events WHERE action = 'payments.autopay_failed'`)
	if r, _ := pp.RunScheduledInvoice(stopped.ID, false, "Synthetic card declined"); r.Code != http.StatusNoContent {
		t.Fatalf("failed event after the stop: %d %s", r.Code, r.Body)
	}
	if ch = chargeOf(t, c, autopay, stopped.ID); ch["status"] != "cancelled" || ch["attention_code"] != "set_aside" || ch["failure_reason"] != nil {
		t.Fatalf("stopped charge after a failed event: %v", ch)
	}
	if c.Count(`SELECT count(*) FROM core.events WHERE action = 'payments.autopay_failed'`) != failed {
		t.Fatal("a set-aside failure was recorded as the autopay's failure")
	}

	// Foreign: a scheduled id the core never recorded for this autopay and no saved call
	// made. The event is refused and nothing is recorded from it alone.
	autopayPush(t, pp, http.StatusNotFound, true, autopay, next, "synthetic-foreign", stopped.ScheduledFor, "synthetic-foreign-tx", 2500)
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE scheduled_id = 'synthetic-foreign'`) != 0 ||
		c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-foreign-tx'`) != 0 {
		t.Fatal("a foreign charge or its money was recorded")
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+next, nil); inv.JSON["balance_due_cents"].(float64) != float64(stopped.AmountCents) {
		t.Fatalf("a foreign charge was applied: %s", inv.Body)
	}
	// An invoice that isn't on the autopay's matter, and a push from another module that
	// names this autopay, record nothing.
	autopayPush(t, pp, http.StatusNotFound, true, autopay, "synthetic-no-invoice", "synthetic-foreign-2", stopped.ScheduledFor, "synthetic-foreign-2-tx", 2500)
	other := installPlanProcessor(t, c, "synthetic-plans-two")
	autopayPush(t, other, http.StatusForbidden, true, autopay, next, "synthetic-foreign-3", stopped.ScheduledFor, "synthetic-foreign-3-tx", 2500)
	if c.Count(`SELECT count(*) FROM core.payments WHERE reference_number IN ('synthetic-foreign-2-tx', 'synthetic-foreign-3-tx')`) != 0 ||
		c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE scheduled_id IN ('synthetic-foreign-2', 'synthetic-foreign-3')`) != 0 {
		t.Fatal("a refused push was recorded")
	}

	// Administrators retain notices regardless of the matter wall.
	admin := autopayNotices(c, autopay, c.Admin.ID)
	attorney := autopayNotices(c, autopay, c.Attorney.ID)
	if admin == 0 {
		t.Fatal("the admin got no notice before the wall")
	}
	c.Wall(c.Open, c.Attorney, c.Client)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, second, current.ID, current.ScheduledFor, "synthetic-third-tx", current.AmountCents)
	if autopayNotices(c, autopay, c.Admin.ID) != admin+1 || autopayNotices(c, autopay, c.Attorney.ID) != attorney+1 {
		t.Fatal("a permitted recipient missed the set-aside notice")
	}
	if r := c.Staff.Do("GET", "/api/v1/invoice-autopay/"+autopay, nil); r.Code != http.StatusNotFound {
		t.Fatalf("staff outside the wall read the autopay: %d", r.Code)
	}
}

// TestAutopayModuleDepositOncePerTransaction: a module transaction is recorded as one
// trust deposit whichever path sees it first. A transaction set aside on another charge
// and then reported for the charge Togavsu holds records no second deposit and doesn't pay
// the held charge from the first charge's set-aside money: the held charge is flagged
// transaction_conflict. One reported for the held charge and then set aside on another
// records no second deposit either.
func TestAutopayModuleDepositOncePerTransaction(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-once")
	inv1, _ := sendModuleInvoice(t, c, 10)
	first := pp.ScheduledInvoices()[0]
	if r, _ := pp.RunScheduledInvoice(first.ID, true, ""); r.Code != http.StatusNoContent {
		t.Fatalf("first charge: %d %s", r.Code, r.Body)
	}
	deposits := func(tx string) int {
		return c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND destination = 'trust' AND status = 'completed'`, tx)
	}
	next := func(days int) (string, coretest.ScheduledInvoice) {
		inv, _ := sendModuleInvoice(t, c, days)
		held := pp.ScheduledInvoices()
		return inv, held[len(held)-1]
	}

	// Set aside first, then reported for the held charge.
	inv2, second := next(3)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv1, first.ID, first.ScheduledFor, "synthetic-shared-tx", second.AmountCents)
	if n := deposits("synthetic-shared-tx"); n != 1 {
		t.Fatalf("deposits after the set-aside push: %d", n)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv2, second.ID, second.ScheduledFor, "synthetic-shared-tx", second.AmountCents)
	if ch := chargeOf(t, c, autopay, second.ID); ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" || ch["payment_id"] != nil {
		t.Fatalf("held charge after its event: %v", ch)
	}
	if n := deposits("synthetic-shared-tx"); n != 1 {
		t.Fatalf("deposits after the held charge's event: %d", n)
	}

	// Reported for the held charge first, then set aside on another.
	inv3, third := next(5)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv3, third.ID, third.ScheduledFor, "synthetic-shared-tx-2", third.AmountCents)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv1, first.ID, first.ScheduledFor, "synthetic-shared-tx-2", third.AmountCents)
	if n := deposits("synthetic-shared-tx-2"); n != 1 {
		t.Fatalf("deposits for the second shared transaction: %d", n)
	}
}

// TestAutopayModuleAbandonCommitsWithItsHold: a schedule_invoice call that got no answer is
// abandoned when its autopay is replaced, and the schedule_unknown charge that holds its
// invoice is saved in the same transaction. When saving the hold fails, the call stays
// waiting, so the next sync abandons it and saves the hold, and the invoice is never
// scheduled again while the module may hold the first charge.
func TestAutopayModuleAbandonCommitsWithItsHold(t *testing.T) {
	c, pp := planModuleFixture(t)
	first := moduleAutopay(t, c, pp, "synthetic-module-charge-6")
	pp.SetUnavailable("schedule_invoice", true)
	invoice, _ := sendModuleInvoice(t, c, 10)
	calls := scheduleCalls(pp, "schedule_invoice")
	if len(calls) == 0 || len(pp.ScheduledInvoices()) != 0 {
		t.Fatalf("waiting schedule call: %+v", calls)
	}
	old := calls[0].RequestID
	pp.SetUnavailable("schedule_invoice", false)

	allow := c.RefuseInserts("invoice_autopay_charges", "NEW.attention = 'schedule_unknown'")
	second := moduleAutopay(t, c, pp, "synthetic-module-charge-7")
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE request_id = $1 AND status = 'waiting'`, old) != 1 {
		t.Fatal("the call was abandoned without the hold on its invoice")
	}
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id = $1`, invoice) != 0 || len(pp.ScheduledInvoices()) != 0 {
		t.Fatalf("the invoice was scheduled while the first call's outcome was unknown: %+v", pp.ScheduledInvoices())
	}

	allow()
	c.PollAutopay()
	if c.Count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE request_id = $1 AND status = 'abandoned'`, old) != 1 {
		t.Fatal("the next sync didn't abandon the call")
	}
	if unknown := chargeOf(t, c, first, "unknown:"+old); unknown["attention_code"] != "schedule_unknown" || unknown["invoice_id"] != invoice {
		t.Fatalf("the hold after the next sync: %v", unknown)
	}
	c.PollAutopay()
	if len(pp.ScheduledInvoices()) != 0 || autopayCharge(t, c, second, invoice) != nil {
		t.Fatalf("the invoice was scheduled again while the first call's outcome was unknown: %+v", pp.ScheduledInvoices())
	}
}

// TestAutopayModuleScheduleUnknownCollected: staff find the module collected the charge
// an abandoned schedule_invoice asked for, and mark the hold checked saying so. The hold
// is marked paid, and the invoice is never scheduled again for the new autopay, not on
// the timed retry and not when the invoice changes, so the money staff record by hand is
// never charged a second time.
func TestAutopayModuleScheduleUnknownCollected(t *testing.T) {
	c, pp := planModuleFixture(t)
	first := moduleAutopay(t, c, pp, "synthetic-module-charge-6")
	pp.SetUnavailable("schedule_invoice", true)
	invoice, _ := sendModuleInvoice(t, c, 10)
	calls := scheduleCalls(pp, "schedule_invoice")
	if len(calls) == 0 || len(pp.ScheduledInvoices()) != 0 {
		t.Fatalf("waiting schedule call: %+v", calls)
	}
	old := calls[0].RequestID
	pp.SetUnavailable("schedule_invoice", false)
	second := moduleAutopay(t, c, pp, "synthetic-module-charge-7")
	unknown := chargeOf(t, c, first, "unknown:"+old)
	if unknown["attention_code"] != "schedule_unknown" || len(pp.ScheduledInvoices()) != 0 {
		t.Fatalf("the abandoned schedule: %v %+v", unknown, pp.ScheduledInvoices())
	}
	checked := "/api/v1/invoice-autopay/" + first + "/charges/" + unknown["id"].(string) + "/checked"
	if r := c.Attorney.Do("POST", checked, map[string]any{}); r.Code != http.StatusBadRequest || r.JSON["field"] != "outcome" {
		t.Fatalf("a check without what the module did: %d %s", r.Code, r.Body)
	}
	c.Attorney.Must(http.StatusOK, "POST", checked, map[string]any{"outcome": "collected"})
	if got := chargeOf(t, c, first, "unknown:"+old); got["attention_code"] != nil || got["status"] != "paid" {
		t.Fatalf("the hold after the check: %v", got)
	}
	c.PollAutopay()
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoices/"+invoice+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	c.PollAutopay()
	if len(pp.ScheduledInvoices()) != 0 || autopayCharge(t, c, second, invoice) != nil {
		t.Fatalf("the invoice was scheduled again after the module collected its charge: %+v", pp.ScheduledInvoices())
	}
}

// TestAutopayModuleCancelAnswerCommitsWithItsFlag: the module answers outcome_unknown to a
// stop's cancel, and saving the charge's staff flag fails. The answer is saved only with
// the flag, so the cancel stays waiting and autopay stays on; the next stop sends it again
// with its request_id, and its answer and flag are saved together.
func TestAutopayModuleCancelAnswerCommitsWithItsFlag(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-flag")
	invoice, _ := sendModuleInvoice(t, c, 10)

	allow := c.RefuseUpdates("invoice_autopay_charges", "NEW.attention = 'cancel_unknown'")
	pp.FailNext("cancel_scheduled", "outcome_unknown")
	if stop := c.Client.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil); stop.Code < 400 {
		t.Fatalf("stop with a failed flag write: %d %s", stop.Code, stop.Body)
	}
	waiting := `SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id = $1 AND operation = 'cancel_scheduled' AND status = 'waiting'`
	answered := `SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id = $1 AND operation = 'cancel_scheduled' AND status = 'answered' AND outcome = 'outcome_unknown'`
	if c.Count(waiting, invoice) != 1 || c.Count(answered, invoice) != 0 {
		t.Fatalf("after a failed flag write: waiting %d, answered %d", c.Count(waiting, invoice), c.Count(answered, invoice))
	}
	if ch := autopayCharge(t, c, autopay, invoice); ch["status"] != "scheduled" || ch["attention_code"] != nil {
		t.Fatalf("charge after a failed flag write: %v", ch)
	}

	allow()
	if stop := c.Client.Do("POST", "/api/v1/invoice-autopay/"+autopay+"/stop", nil); stop.Code != http.StatusBadGateway || stop.JSON["code"] != "autopay_cancel_failed" {
		t.Fatalf("second stop: %d %s", stop.Code, stop.Body)
	}
	if c.Count(waiting, invoice) != 0 || c.Count(answered, invoice) != 1 {
		t.Fatalf("after the second stop: waiting %d, answered %d", c.Count(waiting, invoice), c.Count(answered, invoice))
	}
	if ch := autopayCharge(t, c, autopay, invoice); ch["status"] != "scheduled" || ch["attention_code"] != "cancel_unknown" {
		t.Fatalf("charge after the second stop: %v", ch)
	}
	if got := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil); got.JSON["status"] != "active" {
		t.Fatalf("autopay after an unclear cancel: %s", got.Body)
	}
}

// attentionMails is the body of each autopay attention email to addr after the first skip,
// with soft line breaks joined.
func attentionMails(c *coretest.Core, addr string, skip int) []string {
	c.DeliverMail()
	var out []string
	for _, m := range c.Mail.To(addr)[skip:] {
		if strings.Contains(m.Data, "Check an autopay charge with the payment module") {
			out = append(out, strings.NewReplacer("=\r\n", "", "=\n", "", "\r\n", " ", "\n", " ").Replace(m.Data))
		}
	}
	return out
}

// TestAutopayModuleTransactionOnceAcrossMatters: a processor transaction is deposited
// once across every matter. The same transaction reported for charges on two matters,
// with one of them set aside, posts one trust deposit; the second report records nothing,
// is flagged transaction_conflict on its charge, and staff are told of its own matter and
// only that the transaction is on another. That
// holds whichever matter's report comes first and whether the set-aside one comes first.
func TestAutopayModuleTransactionOnceAcrossMatters(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	matterA := c.Open
	matterB := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Estate of Synthetic Second", "practice_area_id": c.PracticeArea,
		"billing_type": "hourly", "responsible_attorney_user_id": c.Attorney.ID}).JSON["id"].(string)
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": matterB, "contact_id": c.ClientContact, "role": "client", "primary": true})
	numberOf := func(m string) string {
		return c.Attorney.Must(http.StatusOK, "GET", "/api/v1/matters/"+m, nil).JSON["number"].(string)
	}
	lastHeld := func() coretest.ScheduledInvoice {
		held := pp.ScheduledInvoices()
		return held[len(held)-1]
	}
	autopayA := moduleAutopay(t, c, pp, "synthetic-module-charge-a")
	invA1, _ := sendModuleInvoice(t, c, 10)
	heldA1 := lastHeld()
	c.Open = matterB
	autopayB := moduleAutopay(t, c, pp, "synthetic-module-charge-b")
	invB, _ := sendModuleInvoice(t, c, 6)
	heldB := lastHeld()
	c.Open = matterA
	if heldA1.InvoiceID != invA1 || heldB.InvoiceID != invB {
		t.Fatalf("schedules: %+v", pp.ScheduledInvoices())
	}
	// The client turns autopay off on matter B, which cancels its charge, so a report for
	// that charge is set aside.
	c.Client.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopayB+"/stop", nil)
	deposits := func(tx, matter string) int {
		return c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND matter_id = $2 AND destination = 'trust' AND status = 'completed'`, tx, matter)
	}
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	// Matter A's held charge is paid first; the module then reports the same transaction
	// for matter B's cancelled charge. Nothing more posts.
	autopayPush(t, pp, http.StatusNoContent, true, autopayA, invA1, heldA1.ID, heldA1.ScheduledFor, "synthetic-cross-tx-1", heldA1.AmountCents)
	autopayPush(t, pp, http.StatusNoContent, true, autopayB, invB, heldB.ID, heldB.ScheduledFor, "synthetic-cross-tx-1", heldB.AmountCents)
	if a, b := deposits("synthetic-cross-tx-1", matterA), deposits("synthetic-cross-tx-1", matterB); a != 1 || b != 0 {
		t.Fatalf("deposits for a transaction reported on two matters: %d on the held charge's matter, %d on the set-aside one's", a, b)
	}
	if ch := chargeOf(t, c, autopayA, heldA1.ID); ch["status"] != "paid" || ch["lawpay_transaction_id"] != "synthetic-cross-tx-1" {
		t.Fatalf("matter A's charge: %v", ch)
	}
	if ch := chargeOf(t, c, autopayB, heldB.ID); ch["status"] != "cancelled" || ch["attention_code"] != "transaction_conflict" || ch["payment_id"] != nil ||
		!strings.Contains(ch["attention"].(string), "another matter") {
		t.Fatalf("matter B's charge after the repeat transaction: %v", ch)
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_module_events WHERE charge_id = $1 AND set_aside`, chargeOf(t, c, autopayB, heldB.ID)["id"]); n != 1 {
		t.Fatalf("set-aside event rows for matter B's charge: %d", n)
	}
	got := attentionMails(c, c.Attorney.Email, mails)
	if len(got) != 1 || strings.Contains(got[0], "Estate of Harlow") || !strings.Contains(got[0], "Matter: "+numberOf(matterB)) || !strings.Contains(got[0], "another matter") {
		t.Fatalf("staff email for the conflict names its own matter only: %q", got)
	}
	mails = len(c.Mail.To(c.Attorney.Email))

	// The other way round: set aside on matter B first, then reported for matter A's
	// next held charge. Nothing posts on matter A, its charge stays scheduled and flagged,
	// and its invoice isn't paid from it.
	autopayPush(t, pp, http.StatusNoContent, true, autopayB, invB, heldB.ID, heldB.ScheduledFor, "synthetic-cross-tx-2", heldB.AmountCents)
	if n := deposits("synthetic-cross-tx-2", matterB); n != 1 {
		t.Fatalf("set-aside deposit on matter B: %d", n)
	}
	invA2, balanceA2 := sendModuleInvoice(t, c, 4)
	heldA2 := lastHeld()
	if heldA2.InvoiceID != invA2 {
		t.Fatalf("matter A's next schedule: %+v", pp.ScheduledInvoices())
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopayA, invA2, heldA2.ID, heldA2.ScheduledFor, "synthetic-cross-tx-2", heldA2.AmountCents)
	if a, b := deposits("synthetic-cross-tx-2", matterA), deposits("synthetic-cross-tx-2", matterB); a != 0 || b != 1 {
		t.Fatalf("deposits for the second shared transaction: %d on matter A, %d on matter B", a, b)
	}
	if ch := chargeOf(t, c, autopayA, heldA2.ID); ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" || ch["payment_id"] != nil {
		t.Fatalf("matter A's charge after a transaction deposited on matter B: %v", ch)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invA2, nil); inv.JSON["balance_due_cents"].(float64) != float64(balanceA2) {
		t.Fatalf("a conflicting transaction was applied: %s", inv.Body)
	}
	if got := attentionMails(c, c.Attorney.Email, mails); len(got) < 2 || !strings.Contains(got[len(got)-1], "Matter: "+numberOf(matterA)) || strings.Contains(got[len(got)-1], "Estate of Synthetic Second") {
		t.Fatalf("staff email for the second conflict names its own matter only: %q", got)
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_deposits WHERE transaction_id IN ('synthetic-cross-tx-1', 'synthetic-cross-tx-2')`); n != 2 {
		t.Fatalf("deposit rows: %d", n)
	}
}

// TestAutopayModuleTransactionOnceAcrossCharges: the module reports two held charges on the
// same matter paid with the same transaction. The first is recorded; the second reuses
// nothing and doesn't fail on the charge's unique transaction: it is set aside as
// transaction_conflict, keeps its status, posts and applies nothing, its event is marked
// set aside so the module stops pushing it, and staff are told which invoice holds the
// transaction.
func TestAutopayModuleTransactionOnceAcrossCharges(t *testing.T) {
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-same")
	inv1, _ := sendModuleInvoice(t, c, 10)
	inv2, balance2 := sendModuleInvoice(t, c, 6)
	held := pp.ScheduledInvoices()
	if len(held) < 2 || held[len(held)-2].InvoiceID != inv1 || held[len(held)-1].InvoiceID != inv2 {
		t.Fatalf("schedules: %+v", held)
	}
	held1, held2 := held[len(held)-2], held[len(held)-1]
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv1, held1.ID, held1.ScheduledFor, "synthetic-shared-tx", held1.AmountCents)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv2, held2.ID, held2.ScheduledFor, "synthetic-shared-tx", held2.AmountCents)
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-shared-tx' AND matter_id = $1 AND destination = 'trust' AND status = 'completed'`, c.Open); n != 1 {
		t.Fatalf("deposits for a transaction reported for two charges: %d", n)
	}
	if ch := chargeOf(t, c, autopay, held1.ID); ch["status"] != "paid" || ch["lawpay_transaction_id"] != "synthetic-shared-tx" {
		t.Fatalf("the first charge: %v", ch)
	}
	second := chargeOf(t, c, autopay, held2.ID)
	if second["status"] != "scheduled" || second["attention_code"] != "transaction_conflict" || second["payment_id"] != nil || second["lawpay_transaction_id"] != nil && second["lawpay_transaction_id"] != "" {
		t.Fatalf("the second charge after the repeat transaction: %v", second)
	}
	if n := c.Count(`SELECT count(*) FROM core.invoice_autopay_module_events WHERE charge_id = $1 AND set_aside`, second["id"]); n != 1 {
		t.Fatalf("set-aside event rows for the second charge: %d", n)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+inv2, nil); inv.JSON["balance_due_cents"].(float64) != float64(balance2) {
		t.Fatalf("the repeat transaction was applied to the second invoice: %s", inv.Body)
	}
	number1 := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+inv1, nil).JSON["number"].(string)
	if got := attentionMails(c, c.Attorney.Email, mails); len(got) != 1 || !strings.Contains(got[0], number1) {
		t.Fatalf("staff email for the repeat transaction names the invoice that holds it: %q", got)
	}
	// Staff mark it checked: the module reported that schedule ran, so it is cancelled.
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+second["id"].(string)+"/checked", nil)
	if ch := chargeOf(t, c, autopay, held2.ID); ch["status"] != "cancelled" || ch["attention_code"] != "" && ch["attention_code"] != nil {
		t.Fatalf("the second charge after Mark as checked: %v", ch)
	}
}

// TestAutopayModuleConflictNamesNoOtherMatter: when the module reports a transaction
// already deposited on another matter, the charge's audit rows, the payment error log
// and the staff email say only that it is on another matter. None of them carries the
// other matter's id, number or name, since a reader of this matter may be outside that
// matter's wall.
func TestAutopayModuleConflictNamesNoOtherMatter(t *testing.T) {
	c, pp := planModuleFixture(t)
	matterA := c.Open
	matterB := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Estate of Synthetic Second", "practice_area_id": c.PracticeArea,
		"billing_type": "hourly", "responsible_attorney_user_id": c.Attorney.ID}).JSON["id"].(string)
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": matterB, "contact_id": c.ClientContact, "role": "client", "primary": true})
	a := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/matters/"+matterA, nil).JSON
	lastHeld := func() coretest.ScheduledInvoice {
		held := pp.ScheduledInvoices()
		return held[len(held)-1]
	}
	autopayA := moduleAutopay(t, c, pp, "synthetic-module-charge-a")
	invA, _ := sendModuleInvoice(t, c, 10)
	heldA := lastHeld()
	c.Open = matterB
	autopayB := moduleAutopay(t, c, pp, "synthetic-module-charge-b")
	invB, _ := sendModuleInvoice(t, c, 6)
	heldB := lastHeld()
	c.Open = matterA
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))

	autopayPush(t, pp, http.StatusNoContent, true, autopayA, invA, heldA.ID, heldA.ScheduledFor, "synthetic-cross-tx-3", heldA.AmountCents)
	autopayPush(t, pp, http.StatusNoContent, true, autopayB, invB, heldB.ID, heldB.ScheduledFor, "synthetic-cross-tx-3", heldB.AmountCents)
	chargeB := chargeOf(t, c, autopayB, heldB.ID)
	if chargeB["attention_code"] != "transaction_conflict" {
		t.Fatalf("matter B's charge: %v", chargeB)
	}
	// Matter numbers also appear inside invoice numbers, so the number is looked for as the
	// set-aside notice wrote it before.
	secrets := []string{matterA, "matter " + a["number"].(string), a["name"].(string)}
	for _, secret := range secrets {
		if n := c.Count(`SELECT count(*) FROM core.audit_log WHERE entity_id = $1 AND strpos(reason || old_value || new_value, $2) > 0`, chargeB["id"], secret); n != 0 {
			t.Fatalf("matter B's charge audit names the other matter (%s) in %d rows", secret, n)
		}
		if n := c.Count(`SELECT count(*) FROM core.billing_records WHERE kind = 'payment_error_log' AND strpos(body, $1) > 0 AND strpos(body, $2) > 0`, matterB, secret); n != 0 {
			t.Fatalf("matter B's payment error log names the other matter (%s) in %d rows", secret, n)
		}
		if strings.Contains(chargeB["attention"].(string), secret) {
			t.Fatalf("matter B's attention text names the other matter: %v", chargeB)
		}
		for _, m := range attentionMails(c, c.Attorney.Email, mails) {
			if strings.Contains(m, secret) {
				t.Fatalf("staff email names the other matter (%s): %q", secret, m)
			}
		}
	}
	if n := c.Count(`SELECT count(*) FROM core.audit_log WHERE entity = 'invoice_autopay_charge' AND entity_id = $1 AND reason LIKE '%another matter%'`, chargeB["id"]); n != 1 {
		t.Fatalf("conflict audit rows on matter B's charge: %d", n)
	}
	if n := c.Count(`SELECT count(*) FROM core.billing_records WHERE kind = 'payment_error_log' AND strpos(body, $1) > 0 AND body LIKE '%another matter%'`, matterB); n == 0 {
		t.Fatal("no set-aside log row on matter B")
	}
}

// TestAutopayModuleConflictCheckedKeepsTheHold: the module reports a held charge paid with
// a transaction another charge on the matter already holds, so the charge is flagged
// transaction_conflict while the module's schedule for it is still live. That transaction
// can't show the schedule ran, so Mark as checked first has the module cancel it. While
// the module can't confirm that, the check is refused with 409 and changes nothing, a tick
// schedules nothing new for the invoice, and a stop still sends the cancel for the charge
// (and is refused) instead of skipping it. Once the module confirms, the check marks the
// charge cancelled and the invoice is scheduled anew. An already_charged answer, with no
// money recorded for the charge, marks the charge paid with its flag kept and answers
// 409; the module's later report of the payment is set aside on the paid charge, and the
// next check clears the flag.
func TestAutopayModuleConflictCheckedKeepsTheHold(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-conflict-check")
	inv1, _ := sendModuleInvoice(t, c, 10)
	inv2, _ := sendModuleInvoice(t, c, 6)
	held := pp.ScheduledInvoices()
	if len(held) < 2 || held[len(held)-2].InvoiceID != inv1 || held[len(held)-1].InvoiceID != inv2 {
		t.Fatalf("schedules: %+v", held)
	}
	held1, held2 := held[len(held)-2], held[len(held)-1]
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv1, held1.ID, held1.ScheduledFor, "synthetic-conflict-check-tx", held1.AmountCents)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv2, held2.ID, held2.ScheduledFor, "synthetic-conflict-check-tx", held2.AmountCents)
	ch := chargeOf(t, c, autopay, held2.ID)
	if ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" || !strings.Contains(ch["attention"].(string), "cancel the old schedule") {
		t.Fatalf("charge after a transaction another charge holds: %v", ch)
	}
	live := func(id string) bool {
		for _, si := range pp.ScheduledInvoices() {
			if si.ID == id {
				return si.Status == "scheduled"
			}
		}
		return false
	}
	if !live(held2.ID) {
		t.Fatalf("the module's schedule isn't live: %+v", pp.ScheduledInvoices())
	}
	checked := "/api/v1/invoice-autopay/" + autopay + "/charges/" + ch["id"].(string) + "/checked"
	stop := "/api/v1/invoice-autopay/" + autopay + "/stop"
	schedules := len(scheduleCalls(pp, "schedule_invoice"))
	cancels := len(scheduleCalls(pp, "cancel_scheduled"))
	held2Cancels := func() int {
		n := 0
		for _, call := range scheduleCalls(pp, "cancel_scheduled") {
			if call.Input["scheduled_id"] == held2.ID {
				n++
			}
		}
		return n
	}

	// The module can't confirm the schedule ended: the check is refused, the hold stays,
	// and a tick schedules nothing.
	pp.SetUnavailable("cancel_scheduled", true)
	if r := c.Attorney.Do("POST", checked, nil); r.Code != http.StatusConflict || r.JSON["code"] != "autopay_cancel_failed" {
		t.Fatalf("a conflict check the module didn't confirm: %d %s", r.Code, r.Body)
	}
	if n := len(scheduleCalls(pp, "cancel_scheduled")); n <= cancels {
		t.Fatalf("the check sent no cancel_scheduled: %d calls", n)
	}
	if got := chargeOf(t, c, autopay, held2.ID); got["status"] != "scheduled" || got["attention_code"] != "transaction_conflict" {
		t.Fatalf("charge after a refused check: %v", got)
	}
	c.PollAutopay()
	if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
		t.Fatalf("schedule_invoice calls after a refused check: %d, before %d", n, schedules)
	}
	if got := autopayCharge(t, c, autopay, inv2); got == nil || got["id"] != ch["id"] || got["status"] != "scheduled" {
		t.Fatalf("the invoice lost its hold: %v", got)
	}

	// A stop now still cancels the flagged charge with the module; unconfirmed, it is
	// refused and autopay stays on.
	before := held2Cancels()
	if r := c.Client.Do("POST", stop, nil); r.Code == http.StatusOK {
		t.Fatalf("a stop the module didn't confirm went through: %s", r.Body)
	}
	if held2Cancels() <= before {
		t.Fatal("the stop skipped the flagged charge's cancel")
	}
	if a := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil); a.JSON["status"] != "active" {
		t.Fatalf("autopay after a refused stop: %s", a.Body)
	}
	if got := chargeOf(t, c, autopay, held2.ID); got["status"] != "scheduled" || got["attention_code"] != "transaction_conflict" || !live(held2.ID) {
		t.Fatalf("charge after a refused stop: %v", got)
	}

	// Once the module confirms, the check marks the charge cancelled and the invoice is
	// scheduled anew.
	pp.SetUnavailable("cancel_scheduled", false)
	c.Attorney.Must(http.StatusOK, "POST", checked, nil)
	if got := chargeOf(t, c, autopay, held2.ID); got["status"] != "cancelled" || got["attention_code"] != nil {
		t.Fatalf("charge after a confirmed check: %v", got)
	}
	if live(held2.ID) {
		t.Fatalf("the module's old schedule still runs: %+v", pp.ScheduledInvoices())
	}
	if got := autopayCharge(t, c, autopay, inv2); got == nil || got["id"] == ch["id"] || got["status"] != "scheduled" {
		t.Fatalf("the invoice wasn't scheduled anew: %v", got)
	}

	// already_charged: the schedule ran, but Togavsu holds no money for it. The check marks
	// the charge paid with its flag kept and answers 409, so autopay never charges the
	// invoice again; a payment the module reports later is set aside on the paid charge,
	// and the next check clears the flag.
	inv3, _ := sendModuleInvoice(t, c, 4)
	held = pp.ScheduledInvoices()
	held3 := held[len(held)-1]
	if held3.InvoiceID != inv3 {
		t.Fatalf("third schedule: %+v", held)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv3, held3.ID, held3.ScheduledFor, "synthetic-conflict-check-tx", held3.AmountCents)
	ch3 := chargeOf(t, c, autopay, held3.ID)
	if ch3["attention_code"] != "transaction_conflict" {
		t.Fatalf("third charge: %v", ch3)
	}
	checked = "/api/v1/invoice-autopay/" + autopay + "/charges/" + ch3["id"].(string) + "/checked"
	schedules = len(scheduleCalls(pp, "schedule_invoice"))
	pp.FailNext("cancel_scheduled", "already_charged")
	if r := c.Attorney.Do("POST", checked, nil); r.Code != http.StatusConflict || r.JSON["code"] != "autopay_cancel_failed" {
		t.Fatalf("an already_charged conflict check: %d %s", r.Code, r.Body)
	}
	c.PollAutopay()
	if got := chargeOf(t, c, autopay, held3.ID); got["status"] != "paid" || got["attention_code"] != "transaction_conflict" {
		t.Fatalf("third charge after already_charged: %v", got)
	}
	if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
		t.Fatalf("schedule_invoice calls after already_charged: %d, before %d", n, schedules)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv3, held3.ID, held3.ScheduledFor, "synthetic-conflict-check-own-tx", held3.AmountCents)
	if got := chargeOf(t, c, autopay, held3.ID); got["status"] != "paid" || got["attention_code"] != "set_aside" {
		t.Fatalf("third charge after its own payment: %v", got)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-conflict-check-own-tx' AND destination = 'trust' AND status = 'completed'`); n != 1 {
		t.Fatalf("set-aside deposits for the charge's own payment: %d", n)
	}
	c.Attorney.Must(http.StatusOK, "POST", checked, nil)
	if got := chargeOf(t, c, autopay, held3.ID); got["status"] != "paid" || got["attention_code"] != nil {
		t.Fatalf("third charge after the last check: %v", got)
	}
	if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
		t.Fatalf("schedule_invoice calls after the last check: %d, before %d", n, schedules)
	}
	c.Client.Must(http.StatusOK, "POST", stop, nil)
}

// TestAutopayModuleFlaggedCancelResentKeepsTheHold: a stop sends cancel_scheduled for a
// charge still flagged occurrence_mismatch or transaction_conflict, gets no answer and is
// refused, and the minute tick sends that cancel again, which the module confirms. The
// confirmed cancel must not free the invoice before staff check it. A mismatch whose money
// was set aside as a trust deposit is marked paid, so the invoice's full amount is never
// scheduled a second time, on that tick or after the check. A conflict is marked cancelled
// with its flag kept, so ticks schedule nothing; the check then sends no second cancel,
// clears the flag and lets the invoice be scheduled anew.
func TestAutopayModuleFlaggedCancelResentKeepsTheHold(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-flagged-resend")
	stop := "/api/v1/invoice-autopay/" + autopay + "/stop"
	cancelsOf := func(id string) int {
		n := 0
		for _, call := range scheduleCalls(pp, "cancel_scheduled") {
			if call.Input["scheduled_id"] == id {
				n++
			}
		}
		return n
	}
	statusAt := func(id string) string {
		for _, si := range pp.ScheduledInvoices() {
			if si.ID == id {
				return si.Status
			}
		}
		return ""
	}
	// refusedStopThenTick has the stop's cancel of id go unanswered, then has the tick send
	// it again with the module back.
	refusedStopThenTick := func(id string) {
		t.Helper()
		before := cancelsOf(id)
		pp.SetUnavailable("cancel_scheduled", true)
		if r := c.Client.Do("POST", stop, nil); r.Code == http.StatusOK {
			t.Fatalf("a stop the module didn't answer went through: %s", r.Body)
		}
		if cancelsOf(id) <= before {
			t.Fatal("the stop sent no cancel for the flagged charge")
		}
		if a := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoice-autopay/"+autopay, nil); a.JSON["status"] != "active" {
			t.Fatalf("autopay after a refused stop: %s", a.Body)
		}
		pp.SetUnavailable("cancel_scheduled", false)
		before = cancelsOf(id)
		c.PollAutopay()
		if cancelsOf(id) <= before || statusAt(id) != "cancelled" {
			t.Fatalf("the tick didn't send the waiting cancel again: %d calls, module status %q", cancelsOf(id), statusAt(id))
		}
	}

	// A paid occurrence on another date: its full amount is a set-aside trust deposit.
	invoice, balance := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	charge := held[len(held)-1]
	if charge.InvoiceID != invoice || charge.AmountCents != balance {
		t.Fatalf("schedule: %+v", held)
	}
	day, err := time.Parse(time.DateOnly, charge.ScheduledFor)
	if err != nil {
		t.Fatal(err)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, charge.ID, day.AddDate(0, 0, 2).Format(time.DateOnly), "synthetic-flagged-resend-tx", charge.AmountCents)
	ch := chargeOf(t, c, autopay, charge.ID)
	if ch["status"] != "scheduled" || ch["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("charge after the occurrence on another date: %v", ch)
	}
	schedules := len(scheduleCalls(pp, "schedule_invoice"))
	refusedStopThenTick(charge.ID)
	if got := chargeOf(t, c, autopay, charge.ID); got["status"] != "paid" || got["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("mismatch after its resent cancel was confirmed: %v", got)
	}
	c.PollAutopay()
	for _, call := range scheduleCalls(pp, "schedule_invoice")[schedules:] {
		t.Fatalf("the set-aside invoice was scheduled again: %+v", call)
	}
	// The check sends no second cancel and keeps the charge paid.
	cancels := cancelsOf(charge.ID)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+ch["id"].(string)+"/checked", nil)
	if got := chargeOf(t, c, autopay, charge.ID); got["status"] != "paid" || got["attention_code"] != nil {
		t.Fatalf("mismatch after the check: %v", got)
	}
	if n := cancelsOf(charge.ID); n != cancels {
		t.Fatalf("the check sent another cancel: %d, before %d", n, cancels)
	}
	c.PollAutopay()
	for _, call := range scheduleCalls(pp, "schedule_invoice")[schedules:] {
		t.Fatalf("the set-aside invoice was scheduled again after the check: %+v", call)
	}
	if got := autopayCharge(t, c, autopay, invoice); got == nil || got["id"] != ch["id"] {
		t.Fatalf("the invoice got another charge: %v", got)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil); inv.JSON["balance_due_cents"].(float64) != float64(balance) {
		t.Fatalf("the set-aside deposit was applied: %s", inv.Body)
	}

	// A conflict: the second invoice's charge is reported paid with the first invoice's
	// transaction, which another charge holds, so nothing is recorded for it.
	inv1, _ := sendModuleInvoice(t, c, 6)
	inv2, _ := sendModuleInvoice(t, c, 4)
	held = pp.ScheduledInvoices()
	held1, held2 := held[len(held)-2], held[len(held)-1]
	if held1.InvoiceID != inv1 || held2.InvoiceID != inv2 {
		t.Fatalf("conflict schedules: %+v", held)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv1, held1.ID, held1.ScheduledFor, "synthetic-flagged-resend-conflict-tx", held1.AmountCents)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv2, held2.ID, held2.ScheduledFor, "synthetic-flagged-resend-conflict-tx", held2.AmountCents)
	cch := chargeOf(t, c, autopay, held2.ID)
	if cch["status"] != "scheduled" || cch["attention_code"] != "transaction_conflict" {
		t.Fatalf("charge after a transaction another charge holds: %v", cch)
	}
	schedules = len(scheduleCalls(pp, "schedule_invoice"))
	refusedStopThenTick(held2.ID)
	if got := chargeOf(t, c, autopay, held2.ID); got["status"] != "cancelled" || got["attention_code"] != "transaction_conflict" {
		t.Fatalf("conflict after its resent cancel was confirmed: %v", got)
	}
	c.PollAutopay()
	if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
		t.Fatalf("schedule_invoice calls before staff checked the conflict: %d, before %d", n, schedules)
	}
	if got := autopayCharge(t, c, autopay, inv2); got == nil || got["id"] != cch["id"] {
		t.Fatalf("the conflict's invoice got another charge before the check: %v", got)
	}
	cancels = cancelsOf(held2.ID)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+cch["id"].(string)+"/checked", nil)
	if got := chargeOf(t, c, autopay, held2.ID); got["status"] != "cancelled" || got["attention_code"] != nil {
		t.Fatalf("conflict after the check: %v", got)
	}
	if n := cancelsOf(held2.ID); n != cancels {
		t.Fatalf("the conflict check sent another cancel: %d, before %d", n, cancels)
	}
	if got := autopayCharge(t, c, autopay, inv2); got == nil || got["id"] == cch["id"] || got["status"] != "scheduled" {
		t.Fatalf("the conflict's invoice wasn't scheduled anew after the check: %v", got)
	}
	c.Client.Must(http.StatusOK, "POST", stop, nil)
}

// mismatchedOccurrence has the module report the autopay's newest scheduled charge paid
// with the amount and due date that change gives it, and checks that the occurrence is set
// aside: the charge stays scheduled and is flagged occurrence_mismatch, its money is one
// trust deposit that isn't applied to the invoice (with autopay_apply_to_invoice on), a
// repeat records nothing more, and staff are emailed the expected and reported values.
// Marking it checked first has the module cancel the old schedule; the charge is then
// marked paid, since the module reported money for it, and the deposit stays.
func mismatchedOccurrence(t *testing.T, tx string, change func(held coretest.ScheduledInvoice) (string, int64)) {
	t.Helper()
	c, pp := planModuleFixture(t)
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-match")
	c.DeliverMail()
	mails := len(c.Mail.To(c.Attorney.Email))
	invoice, balance := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	charge := held[len(held)-1]
	if charge.InvoiceID != invoice {
		t.Fatalf("schedule: %+v", held)
	}
	due, cents := change(charge)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, charge.ID, due, tx, cents)
	ch := chargeOf(t, c, autopay, charge.ID)
	if ch["status"] != "scheduled" || ch["attention_code"] != "occurrence_mismatch" || ch["payment_id"] != nil || ch["lawpay_transaction_id"] != nil ||
		!strings.Contains(ch["attention"].(string), "doesn't match the schedule") {
		t.Fatalf("charge after an occurrence that doesn't match its schedule: %v", ch)
	}
	deposits := func() int {
		return c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND amount_cents = $2 AND destination = 'trust' AND status = 'completed'`, tx, cents)
	}
	if n := deposits(); n != 1 {
		t.Fatalf("set-aside deposits: %d", n)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil); inv.JSON["balance_due_cents"].(float64) != float64(balance) {
		t.Fatalf("an occurrence that doesn't match its schedule was applied: %s", inv.Body)
	}
	got := attentionMails(c, c.Attorney.Email, mails)
	if len(got) != 1 || !strings.Contains(got[0], "didn't count it as the scheduled payment") ||
		!strings.Contains(got[0], "due "+charge.ScheduledFor+"; the payment module reported") || !strings.Contains(got[0], " due "+due+".") {
		t.Fatalf("staff email with the expected and reported values: %q", got)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, charge.ID, due, tx, cents)
	if n := deposits(); n != 1 {
		t.Fatalf("deposits after a repeat: %d", n)
	}
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+ch["id"].(string)+"/checked", nil)
	if ch = chargeOf(t, c, autopay, charge.ID); ch["status"] != "paid" || ch["attention_code"] != nil {
		t.Fatalf("charge after the check: %v", ch)
	}
	if n := deposits(); n != 1 {
		t.Fatalf("deposits after the check: %d", n)
	}
}

// TestAutopayModuleMismatchCheckedSchedulesNothingMore: the module reports the held charge
// paid for its full amount on another date. The money is one set-aside trust deposit and
// the invoice stays open. Mark as checked must not schedule the full amount again: the
// module cancels the old schedule, the charge is marked paid, and autopay schedules
// nothing more for the invoice, also on later syncs. A mismatch that reported no money
// keeps its flag while the module doesn't confirm the old schedule won't run (the check is
// refused); once the module cancels it, the charge is cancelled and the invoice is
// scheduled anew.
func TestAutopayModuleMismatchCheckedSchedulesNothingMore(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-mismatch-check")
	invoice, balance := sendModuleInvoice(t, c, 10)
	held := pp.ScheduledInvoices()
	charge := held[len(held)-1]
	if charge.InvoiceID != invoice || charge.AmountCents != balance {
		t.Fatalf("schedule: %+v", held)
	}
	day, err := time.Parse(time.DateOnly, charge.ScheduledFor)
	if err != nil {
		t.Fatal(err)
	}
	autopayPush(t, pp, http.StatusNoContent, true, autopay, invoice, charge.ID, day.AddDate(0, 0, 2).Format(time.DateOnly), "synthetic-mismatch-check-tx", charge.AmountCents)
	ch := chargeOf(t, c, autopay, charge.ID)
	if ch["status"] != "scheduled" || ch["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("charge after the occurrence on another date: %v", ch)
	}
	if n := c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = 'synthetic-mismatch-check-tx' AND amount_cents = $1 AND destination = 'trust' AND status = 'completed'`, balance); n != 1 {
		t.Fatalf("set-aside deposits: %d", n)
	}
	schedules := len(scheduleCalls(pp, "schedule_invoice"))
	cancels := len(scheduleCalls(pp, "cancel_scheduled"))
	checked := "/api/v1/invoice-autopay/" + autopay + "/charges/" + ch["id"].(string) + "/checked"

	c.Attorney.Must(http.StatusOK, "POST", checked, nil)
	if got := chargeOf(t, c, autopay, charge.ID); got["status"] != "paid" || got["attention_code"] != nil {
		t.Fatalf("charge after the check: %v", got)
	}
	if n := len(scheduleCalls(pp, "cancel_scheduled")); n <= cancels {
		t.Fatalf("no cancel_scheduled for the old schedule: %d calls", n)
	}
	for _, si := range pp.ScheduledInvoices() {
		if si.ID == charge.ID && si.Status != "cancelled" {
			t.Fatalf("the module's old schedule still runs: %+v", si)
		}
	}
	c.PollAutopay()
	for _, call := range scheduleCalls(pp, "schedule_invoice")[schedules:] {
		t.Fatalf("schedule_invoice sent again after the check: %+v", call)
	}
	if got := autopayCharge(t, c, autopay, invoice); got == nil || got["id"] != ch["id"] {
		t.Fatalf("the invoice got another charge: %v", got)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invoice, nil); inv.JSON["balance_due_cents"].(float64) != float64(balance) {
		t.Fatalf("the set-aside deposit was applied by the check: %s", inv.Body)
	}

	// An occurrence on another date that failed records no money: the check cancels the old
	// schedule with the module, and the invoice may be scheduled anew.
	second, _ := sendModuleInvoice(t, c, 6)
	held = pp.ScheduledInvoices()
	failed := held[len(held)-1]
	if failed.InvoiceID != second {
		t.Fatalf("second schedule: %+v", held)
	}
	fday, err := time.Parse(time.DateOnly, failed.ScheduledFor)
	if err != nil {
		t.Fatal(err)
	}
	autopayPush(t, pp, http.StatusNoContent, false, autopay, second, failed.ID, fday.AddDate(0, 0, 2).Format(time.DateOnly), "", failed.AmountCents)
	fch := chargeOf(t, c, autopay, failed.ID)
	if fch["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("charge after a failed occurrence on another date: %v", fch)
	}
	checked = "/api/v1/invoice-autopay/" + autopay + "/charges/" + fch["id"].(string) + "/checked"
	schedules = len(scheduleCalls(pp, "schedule_invoice"))

	// The module can't confirm the old schedule won't run: the check is refused and changes
	// nothing, and a tick schedules nothing either.
	pp.SetUnavailable("cancel_scheduled", true)
	if r := c.Attorney.Do("POST", checked, nil); r.Code != http.StatusConflict || r.JSON["code"] != "autopay_cancel_failed" {
		t.Fatalf("a check the module didn't confirm: %d %s", r.Code, r.Body)
	}
	pp.SetUnavailable("cancel_scheduled", false)
	c.PollAutopay()
	if got := chargeOf(t, c, autopay, failed.ID); got["status"] != "scheduled" || got["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("charge after a refused check: %v", got)
	}
	if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
		t.Fatalf("schedule_invoice calls after a refused check: %d, before %d", n, schedules)
	}

	c.Attorney.Must(http.StatusOK, "POST", checked, nil)
	if got := chargeOf(t, c, autopay, failed.ID); got["status"] != "cancelled" || got["attention_code"] != nil {
		t.Fatalf("failed mismatch after the check: %v", got)
	}
	for _, si := range pp.ScheduledInvoices() {
		if si.ID == failed.ID && si.Status != "cancelled" {
			t.Fatalf("the module's old schedule for the second invoice still runs: %+v", si)
		}
	}
	if got := autopayCharge(t, c, autopay, second); got == nil || got["id"] == fch["id"] || got["status"] != "scheduled" {
		t.Fatalf("the second invoice wasn't scheduled anew: %v", got)
	}
}

// TestAutopayModuleOccurrenceAmountMustMatch: an occurrence for a charge the core holds,
// on its date but for another amount, isn't the scheduled payment the client authorized.
func TestAutopayModuleOccurrenceAmountMustMatch(t *testing.T) {
	mismatchedOccurrence(t, "synthetic-mismatch-amount-tx", func(held coretest.ScheduledInvoice) (string, int64) {
		return held.ScheduledFor, held.AmountCents + 2500
	})
}

// TestAutopayModuleOccurrenceDateMustMatch: an occurrence for a charge the core holds,
// for its amount but due on another date, isn't the scheduled payment either.
func TestAutopayModuleOccurrenceDateMustMatch(t *testing.T) {
	mismatchedOccurrence(t, "synthetic-mismatch-date-tx", func(held coretest.ScheduledInvoice) (string, int64) {
		day, err := time.Parse(time.DateOnly, held.ScheduledFor)
		if err != nil {
			t.Fatal(err)
		}
		return day.AddDate(0, 0, 3).Format(time.DateOnly), held.AmountCents
	})
}

// TestAutopayModuleConflictThenMismatchCheckedIsCancelled: a held charge is reported paid
// with a transaction already deposited on another matter, so nothing is recorded for it
// and it is flagged transaction_conflict. The module then reports a failed occurrence for
// it on another date, which flags it occurrence_mismatch. No money for the charge is held
// on its matter, so once the module confirms the check's cancel the charge is marked
// cancelled, not paid, and the invoice is scheduled anew.
func TestAutopayModuleConflictThenMismatchCheckedIsCancelled(t *testing.T) {
	c, pp := planModuleFixture(t)
	matterA := c.Open
	matterB := c.Admin.Must(http.StatusCreated, "POST", "/api/v1/matters", map[string]any{"name": "Estate of Synthetic Conflict", "practice_area_id": c.PracticeArea,
		"billing_type": "hourly", "responsible_attorney_user_id": c.Attorney.ID}).JSON["id"].(string)
	c.Admin.Must(http.StatusCreated, "POST", "/api/v1/matter-parties", map[string]any{"matter_id": matterB, "contact_id": c.ClientContact, "role": "client", "primary": true})
	lastHeld := func() coretest.ScheduledInvoice {
		held := pp.ScheduledInvoices()
		return held[len(held)-1]
	}
	autopayA := moduleAutopay(t, c, pp, "synthetic-module-charge-conflict-mismatch-a")
	invA, balanceA := sendModuleInvoice(t, c, 10)
	heldA := lastHeld()
	c.Open = matterB
	autopayB := moduleAutopay(t, c, pp, "synthetic-module-charge-conflict-mismatch-b")
	invB, _ := sendModuleInvoice(t, c, 6)
	heldB := lastHeld()
	c.Open = matterA
	if heldA.InvoiceID != invA || heldB.InvoiceID != invB {
		t.Fatalf("schedules: %+v", pp.ScheduledInvoices())
	}
	const tx = "synthetic-conflict-mismatch-tx"
	deposits := func(matter string) int {
		return c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND matter_id = $2 AND destination = 'trust' AND status = 'completed'`, tx, matter)
	}

	// Matter B's held charge is paid with the transaction; matter A's is then reported paid
	// with it too, which records nothing on matter A.
	autopayPush(t, pp, http.StatusNoContent, true, autopayB, invB, heldB.ID, heldB.ScheduledFor, tx, heldB.AmountCents)
	autopayPush(t, pp, http.StatusNoContent, true, autopayA, invA, heldA.ID, heldA.ScheduledFor, tx, heldA.AmountCents)
	if a, b := deposits(matterA), deposits(matterB); a != 0 || b != 1 {
		t.Fatalf("deposits: %d on matter A, %d on matter B", a, b)
	}
	if ch := chargeOf(t, c, autopayA, heldA.ID); ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" {
		t.Fatalf("matter A's charge after the conflict: %v", ch)
	}

	// A failed occurrence on another date flags the charge occurrence_mismatch.
	day, err := time.Parse(time.DateOnly, heldA.ScheduledFor)
	if err != nil {
		t.Fatal(err)
	}
	autopayPush(t, pp, http.StatusNoContent, false, autopayA, invA, heldA.ID, day.AddDate(0, 0, 2).Format(time.DateOnly), "", heldA.AmountCents)
	ch := chargeOf(t, c, autopayA, heldA.ID)
	if ch["status"] != "scheduled" || ch["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("matter A's charge after a failed occurrence on another date: %v", ch)
	}

	// The check cancels the old schedule; no money is held for the charge on matter A, so
	// it is cancelled and the invoice gets a new schedule.
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopayA+"/charges/"+ch["id"].(string)+"/checked", nil)
	if got := chargeOf(t, c, autopayA, heldA.ID); got["status"] != "cancelled" || got["attention_code"] != nil {
		t.Fatalf("charge after the check: %v", got)
	}
	for _, si := range pp.ScheduledInvoices() {
		if si.ID == heldA.ID && si.Status != "cancelled" {
			t.Fatalf("the module's old schedule still runs: %+v", si)
		}
	}
	if got := autopayCharge(t, c, autopayA, invA); got == nil || got["id"] == ch["id"] || got["status"] != "scheduled" {
		t.Fatalf("the invoice wasn't scheduled anew: %v", got)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+invA, nil); inv.JSON["balance_due_cents"].(float64) != float64(balanceA) {
		t.Fatalf("matter A's invoice changed: %s", inv.Body)
	}
	if a := deposits(matterA); a != 0 {
		t.Fatalf("deposits on matter A after the check: %d", a)
	}
}

// TestAutopayModuleConflictThenMismatchCancelResentIsCancelled: a held charge is reported
// paid with a transaction another charge on the matter holds (transaction_conflict), then
// a failed occurrence on another date flags it occurrence_mismatch. A stop's cancel goes
// unanswered and the minute tick sends it again, which the module confirms. No money for
// the charge is held on its matter, so it is marked cancelled with its flag kept, not paid;
// ticks schedule nothing until staff check it, and the check sends no second cancel and
// lets the invoice be scheduled anew.
func TestAutopayModuleConflictThenMismatchCancelResentIsCancelled(t *testing.T) {
	c, pp := planModuleFixture(t)
	autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-conflict-mismatch-resend")
	stop := "/api/v1/invoice-autopay/" + autopay + "/stop"
	cancelsOf := func(id string) int {
		n := 0
		for _, call := range scheduleCalls(pp, "cancel_scheduled") {
			if call.Input["scheduled_id"] == id {
				n++
			}
		}
		return n
	}
	statusAt := func(id string) string {
		for _, si := range pp.ScheduledInvoices() {
			if si.ID == id {
				return si.Status
			}
		}
		return ""
	}
	inv1, _ := sendModuleInvoice(t, c, 6)
	inv2, balance2 := sendModuleInvoice(t, c, 4)
	held := pp.ScheduledInvoices()
	held1, held2 := held[len(held)-2], held[len(held)-1]
	if held1.InvoiceID != inv1 || held2.InvoiceID != inv2 {
		t.Fatalf("schedules: %+v", held)
	}
	const tx = "synthetic-conflict-mismatch-resend-tx"
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv1, held1.ID, held1.ScheduledFor, tx, held1.AmountCents)
	autopayPush(t, pp, http.StatusNoContent, true, autopay, inv2, held2.ID, held2.ScheduledFor, tx, held2.AmountCents)
	if ch := chargeOf(t, c, autopay, held2.ID); ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" {
		t.Fatalf("charge after a transaction another charge holds: %v", ch)
	}
	day, err := time.Parse(time.DateOnly, held2.ScheduledFor)
	if err != nil {
		t.Fatal(err)
	}
	autopayPush(t, pp, http.StatusNoContent, false, autopay, inv2, held2.ID, day.AddDate(0, 0, 2).Format(time.DateOnly), "", held2.AmountCents)
	ch := chargeOf(t, c, autopay, held2.ID)
	if ch["status"] != "scheduled" || ch["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("charge after a failed occurrence on another date: %v", ch)
	}
	schedules := len(scheduleCalls(pp, "schedule_invoice"))

	// The stop's cancel goes unanswered; the tick sends it again and the module confirms.
	before := cancelsOf(held2.ID)
	pp.SetUnavailable("cancel_scheduled", true)
	if r := c.Client.Do("POST", stop, nil); r.Code == http.StatusOK {
		t.Fatalf("a stop the module didn't answer went through: %s", r.Body)
	}
	if cancelsOf(held2.ID) <= before {
		t.Fatal("the stop sent no cancel for the flagged charge")
	}
	pp.SetUnavailable("cancel_scheduled", false)
	before = cancelsOf(held2.ID)
	c.PollAutopay()
	if cancelsOf(held2.ID) <= before || statusAt(held2.ID) != "cancelled" {
		t.Fatalf("the tick didn't send the waiting cancel again: %d calls, module status %q", cancelsOf(held2.ID), statusAt(held2.ID))
	}
	if got := chargeOf(t, c, autopay, held2.ID); got["status"] != "cancelled" || got["attention_code"] != "occurrence_mismatch" {
		t.Fatalf("charge after its resent cancel was confirmed: %v", got)
	}
	c.PollAutopay()
	if n := len(scheduleCalls(pp, "schedule_invoice")); n != schedules {
		t.Fatalf("schedule_invoice calls before staff checked the charge: %d, before %d", n, schedules)
	}

	// The check sends no second cancel, clears the flag and lets the invoice be scheduled.
	cancels := cancelsOf(held2.ID)
	c.Attorney.Must(http.StatusOK, "POST", "/api/v1/invoice-autopay/"+autopay+"/charges/"+ch["id"].(string)+"/checked", nil)
	if got := chargeOf(t, c, autopay, held2.ID); got["status"] != "cancelled" || got["attention_code"] != nil {
		t.Fatalf("charge after the check: %v", got)
	}
	if n := cancelsOf(held2.ID); n != cancels {
		t.Fatalf("the check sent another cancel: %d, before %d", n, cancels)
	}
	if got := autopayCharge(t, c, autopay, inv2); got == nil || got["id"] == ch["id"] || got["status"] != "scheduled" {
		t.Fatalf("the invoice wasn't scheduled anew after the check: %v", got)
	}
	if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+inv2, nil); inv.JSON["balance_due_cents"].(float64) != float64(balance2) {
		t.Fatalf("the invoice changed: %s", inv.Body)
	}
	c.Client.Must(http.StatusOK, "POST", stop, nil)
}

// TestAutopayModuleMismatchThenConflictStaysPaid: the module reports a held charge paid
// on another date, so its full amount is a set-aside trust deposit and the charge is
// flagged occurrence_mismatch. A later report of the same charge, paid on its own date
// with a transaction another charge on the matter holds, records nothing and replaces the
// flag with transaction_conflict. The deposit the first report recorded still decides: the
// confirmed check, and in the other subtest a stop's cancel the minute tick sends again
// and the module confirms, mark the charge paid, and autopay schedules nothing more for
// the invoice.
func TestAutopayModuleMismatchThenConflictStaysPaid(t *testing.T) {
	for _, viaStop := range []bool{false, true} {
		name, suffix := "check", "check"
		if viaStop {
			name, suffix = "stop cancel resent", "stop"
		}
		t.Run(name, func(t *testing.T) {
			c, pp := planModuleFixture(t)
			autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-mismatch-conflict-"+suffix)
			stop := "/api/v1/invoice-autopay/" + autopay + "/stop"
			cancelsOf := func(id string) int {
				n := 0
				for _, call := range scheduleCalls(pp, "cancel_scheduled") {
					if call.Input["scheduled_id"] == id {
						n++
					}
				}
				return n
			}
			statusAt := func(id string) string {
				for _, si := range pp.ScheduledInvoices() {
					if si.ID == id {
						return si.Status
					}
				}
				return ""
			}
			inv1, _ := sendModuleInvoice(t, c, 6)
			inv2, balance2 := sendModuleInvoice(t, c, 4)
			held := pp.ScheduledInvoices()
			held1, held2 := held[len(held)-2], held[len(held)-1]
			if held1.InvoiceID != inv1 || held2.InvoiceID != inv2 {
				t.Fatalf("schedules: %+v", held)
			}
			heldTx, asideTx := "synthetic-mismatch-conflict-held-tx-"+suffix, "synthetic-mismatch-conflict-aside-tx-"+suffix
			// The first invoice's charge is paid with heldTx.
			autopayPush(t, pp, http.StatusNoContent, true, autopay, inv1, held1.ID, held1.ScheduledFor, heldTx, held1.AmountCents)
			if ch := chargeOf(t, c, autopay, held1.ID); ch["status"] != "paid" {
				t.Fatalf("the first charge: %v", ch)
			}
			// The second charge is reported paid on another date: its money is set aside.
			day, err := time.Parse(time.DateOnly, held2.ScheduledFor)
			if err != nil {
				t.Fatal(err)
			}
			autopayPush(t, pp, http.StatusNoContent, true, autopay, inv2, held2.ID, day.AddDate(0, 0, 2).Format(time.DateOnly), asideTx, held2.AmountCents)
			ch := chargeOf(t, c, autopay, held2.ID)
			if ch["status"] != "scheduled" || ch["attention_code"] != "occurrence_mismatch" {
				t.Fatalf("charge after the occurrence on another date: %v", ch)
			}
			asideDeposits := func() int {
				return c.Count(`SELECT count(*) FROM core.payments WHERE reference_number = $1 AND matter_id = $2 AND destination = 'trust' AND status = 'completed'`, asideTx, c.Open)
			}
			if n := asideDeposits(); n != 1 {
				t.Fatalf("set-aside deposits: %d", n)
			}
			// A later report of the same charge, on its date, with the transaction the first
			// charge holds: nothing is recorded and the flag becomes transaction_conflict.
			autopayPush(t, pp, http.StatusNoContent, true, autopay, inv2, held2.ID, held2.ScheduledFor, heldTx, held2.AmountCents)
			ch = chargeOf(t, c, autopay, held2.ID)
			if ch["status"] != "scheduled" || ch["attention_code"] != "transaction_conflict" || !strings.Contains(ch["attention"].(string), "set money aside") {
				t.Fatalf("charge after a transaction another charge holds: %v", ch)
			}
			schedules := len(scheduleCalls(pp, "schedule_invoice"))
			checked := "/api/v1/invoice-autopay/" + autopay + "/charges/" + ch["id"].(string) + "/checked"

			if viaStop {
				// The stop's cancel goes unanswered; the tick sends it again and the module
				// confirms. The money set aside for the charge marks it paid, flag kept.
				before := cancelsOf(held2.ID)
				pp.SetUnavailable("cancel_scheduled", true)
				if r := c.Client.Do("POST", stop, nil); r.Code == http.StatusOK {
					t.Fatalf("a stop the module didn't answer went through: %s", r.Body)
				}
				if cancelsOf(held2.ID) <= before {
					t.Fatal("the stop sent no cancel for the flagged charge")
				}
				pp.SetUnavailable("cancel_scheduled", false)
				before = cancelsOf(held2.ID)
				c.PollAutopay()
				if cancelsOf(held2.ID) <= before || statusAt(held2.ID) != "cancelled" {
					t.Fatalf("the tick didn't send the waiting cancel again: %d calls, module status %q", cancelsOf(held2.ID), statusAt(held2.ID))
				}
				if got := chargeOf(t, c, autopay, held2.ID); got["status"] != "paid" || got["attention_code"] != "transaction_conflict" {
					t.Fatalf("charge after its resent cancel was confirmed: %v", got)
				}
				c.PollAutopay()
				for _, call := range scheduleCalls(pp, "schedule_invoice")[schedules:] {
					t.Fatalf("the set-aside invoice was scheduled again before the check: %+v", call)
				}
				cancels := cancelsOf(held2.ID)
				c.Attorney.Must(http.StatusOK, "POST", checked, nil)
				if n := cancelsOf(held2.ID); n != cancels {
					t.Fatalf("the check sent another cancel: %d, before %d", n, cancels)
				}
			} else {
				cancels := cancelsOf(held2.ID)
				c.Attorney.Must(http.StatusOK, "POST", checked, nil)
				if cancelsOf(held2.ID) <= cancels || statusAt(held2.ID) != "cancelled" {
					t.Fatalf("the check didn't cancel the old schedule: module status %q", statusAt(held2.ID))
				}
			}
			if got := chargeOf(t, c, autopay, held2.ID); got["status"] != "paid" || got["attention_code"] != nil {
				t.Fatalf("charge after the check: %v", got)
			}
			c.PollAutopay()
			for _, call := range scheduleCalls(pp, "schedule_invoice")[schedules:] {
				t.Fatalf("the set-aside invoice was scheduled again after the check: %+v", call)
			}
			if got := autopayCharge(t, c, autopay, inv2); got == nil || got["id"] != ch["id"] {
				t.Fatalf("the invoice got another charge: %v", got)
			}
			if inv := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+inv2, nil); inv.JSON["balance_due_cents"].(float64) != float64(balance2) {
				t.Fatalf("the set-aside deposit was applied: %s", inv.Body)
			}
			if n := asideDeposits(); n != 1 {
				t.Fatalf("set-aside deposits after the check: %d", n)
			}
		})
	}
}
