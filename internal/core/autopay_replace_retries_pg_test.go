package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// TestAutopayLawPayReplacementCancelsRetriesOfAFailedCharge: an invoice's autopay charge
// on the client's card fails, and LawPay may still retry it by itself. The client then
// pays with a bank account with the box ticked, so the bank account replaces the card.
// The replacement asks LawPay to cancel the card charge's retries; LawPay doesn't confirm,
// so the work stays saved. Stopping the old autopay again doesn't return early: it sends
// the cancel again and is refused while LawPay doesn't confirm. The minute tick sends it
// again and LawPay confirms. LawPay's later retry then charges nothing, and the failed
// invoice gets no new charge on the bank account.
func TestAutopayLawPayReplacementCancelsRetriesOfAFailedCharge(t *testing.T) {
	r := newAutopayRig(t)
	ctx := context.Background()
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)
	r.g.OccurrenceOutcomes(sid, fake.Decline)
	r.reach(t, due)
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND NOT processor_settled`, charge) != 1 {
		t.Fatal("charge not failed and unsettled")
	}
	schedules := r.g.RecurringCalls["ScheduleFromCharge"]
	saved := func() int {
		return r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv)
	}

	// The bank account replaces the card; LawPay doesn't confirm the cancel of the card
	// charge's retries.
	r.g.Script("cancel_network")
	init := r.client.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": r.matter})
	res := r.client.must(http.StatusOK, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.BankToken, "session_token": str(t, init.json, "session_token"),
		"amount_cents": 10000, "autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": str(t, init.json, "autopay", "authorization_text")})
	bank := str(t, res.json, "autopay_id")
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='stopped'`, r.autopayID) != 1 {
		t.Fatalf("the bank account didn't replace the card: %s", res.body)
	}
	if r.lawPayCancels(inv, "answered") != 1 {
		t.Fatalf("the replacement sent no cancel of the card charge's retries: answered %d, waiting %d", r.lawPayCancels(inv, "answered"), r.lawPayCancels(inv, "waiting"))
	}
	if rec, _ := r.g.GetScheduled(ctx, sid); rec.Status == adapters.RecurringCancelled || saved() != 1 {
		t.Fatalf("after an unconfirmed cancel: LawPay %s, saved work %d", rec.Status, saved())
	}

	// Stopping the old autopay again sends the cancel again; LawPay still doesn't confirm.
	stop := "/api/v1/invoice-autopay/" + r.autopayID + "/stop"
	r.g.Script("cancel_network")
	got := r.f.atty.do("POST", stop, nil)
	if got.code != http.StatusConflict || !strings.Contains(got.body, "autopay_cancel_failed") || !strings.Contains(got.body, "could still collect it") {
		t.Fatalf("a second stop of the replaced autopay with the retries unconfirmed: %d %s", got.code, got.body)
	}
	if r.lawPayCancels(inv, "answered") != 2 || saved() != 1 {
		t.Fatalf("the second stop: answered cancels %d, saved work %d", r.lawPayCancels(inv, "answered"), saved())
	}

	// The minute tick sends it again; LawPay confirms, and the charge is settled.
	if err := r.f.app.Billing.PollAutopayIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	if rec, err := r.g.GetScheduled(ctx, sid); err != nil || rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the card charge's retries weren't cancelled at LawPay: %+v %v", rec, err)
	}
	if r.lawPayCancels(inv, "answered") != 3 || r.lawPayCancels(inv, "waiting") != 0 || saved() != 0 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND processor_settled`, charge) != 1 {
		t.Fatalf("after the tick: answered %d, waiting %d, saved work %d", r.lawPayCancels(inv, "answered"), r.lawPayCancels(inv, "waiting"), saved())
	}

	// LawPay's later retry on the card can't run, and the read records nothing.
	occ, err := r.g.ListOccurrences(ctx, sid)
	if err != nil || len(occ) != 1 {
		t.Fatalf("occurrences: %+v %v", occ, err)
	}
	payments := r.f.count(`SELECT count(*) FROM core.payments`)
	if r.g.SettleOccurrence(occ[0].ID, fake.Paid) {
		t.Fatal("LawPay retried the card's failed charge after the bank account replaced it")
	}
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.payments`) != payments ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed'`, charge) != 1 {
		t.Fatal("something was recorded for the card's cancelled charge")
	}

	// The failed invoice gets no new charge on the bank account.
	if r.g.RecurringCalls["ScheduleFromCharge"] != schedules || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE autopay_id=$1`, bank) != 0 {
		t.Fatal("the replacement started a new charge for the failed invoice")
	}

	// With the retries confirmed cancelled, a stop of the old autopay changes nothing.
	r.f.atty.must(http.StatusOK, "POST", stop, nil)
	if r.lawPayCancels(inv, "answered") != 3 {
		t.Fatal("a stop with nothing left to cancel asked LawPay again")
	}
}
