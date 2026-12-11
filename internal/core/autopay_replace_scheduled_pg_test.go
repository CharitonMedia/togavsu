package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// replaceWithBank has the client pay with a bank account with the box ticked, so the bank
// account replaces the card's autopay. It returns the bank account's autopay id.
func (r *autopayRig) replaceWithBank(t *testing.T) string {
	t.Helper()
	init := r.client.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": r.matter})
	res := r.client.must(http.StatusOK, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.BankToken, "session_token": str(t, init.json, "session_token"),
		"amount_cents": 10000, "autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": str(t, init.json, "autopay", "authorization_text")})
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='stopped'`, r.autopayID) != 1 {
		t.Fatalf("the bank account didn't replace the card: %s", res.body)
	}
	return str(t, res.json, "autopay_id")
}

// TestAutopayLawPayStopAfterReplacementWaitsForTheScheduledCancel: an invoice's autopay
// charge is scheduled at LawPay on the client's card. The client then pays with a bank
// account with the box ticked, so the bank account replaces the card. The replacement
// marks the card's autopay stopped and asks LawPay to cancel the card's scheduled charge,
// and LawPay doesn't confirm. A stop of the card's autopay then can't answer success while
// that charge can still run: it answers 409 while the cancel waits, through a minute tick
// LawPay doesn't confirm either. Once a tick gets LawPay's confirmation, the charge moves
// to the bank account and the stop succeeds.
func TestAutopayLawPayStopAfterReplacementWaitsForTheScheduledCancel(t *testing.T) {
	r := newAutopayRig(t)
	ctx := context.Background()
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, amount := r.charge(t, inv)

	r.g.Script("cancel_network")
	bank := r.replaceWithBank(t)
	if _, _, status, _ := r.charge(t, inv); status != "scheduled" || r.lawPayCancels(inv, "waiting") != 1 {
		t.Fatalf("after the replacement's unconfirmed cancel: charge %s, waiting cancels %d", status, r.lawPayCancels(inv, "waiting"))
	}
	if rec, _ := r.g.GetScheduled(ctx, sid); rec.Status == adapters.RecurringCancelled {
		t.Fatal("LawPay cancelled the card's charge on an unclear answer")
	}

	stop := "/api/v1/invoice-autopay/" + r.autopayID + "/stop"
	refused := func(when string) {
		t.Helper()
		got := r.f.atty.do("POST", stop, nil)
		if got.code != http.StatusConflict || !strings.Contains(got.body, "autopay_cancel_failed") || !strings.Contains(got.body, "could still collect it") {
			t.Fatalf("%s: a stop of the replaced autopay with its scheduled charge live: %d %s", when, got.code, got.body)
		}
		if r.lawPayCancels(inv, "waiting") != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='scheduled'`, charge) != 1 ||
			r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv) != 1 {
			t.Fatalf("%s: waiting cancels %d, saved work %d", when, r.lawPayCancels(inv, "waiting"), r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv))
		}
	}
	refused("the second stop")

	// The minute tick sends the cancel again; LawPay still doesn't confirm.
	r.g.Script("cancel_network", "cancel_network")
	_ = r.f.app.Billing.PollAutopayIfDue(ctx)
	refused("after an unconfirmed tick")

	// The next tick gets LawPay's confirmation: the card's charge is cancelled and the
	// invoice is scheduled on the bank account.
	if err := r.f.app.Billing.PollAutopayIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	if rec, err := r.g.GetScheduled(ctx, sid); err != nil || rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the card's charge at LawPay: %+v %v", rec, err)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='cancelled'`, charge) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE autopay_id=$1 AND invoice_id=$2 AND status='scheduled' AND amount_cents=$3 AND scheduled_for=$4`, bank, inv, amount, due) != 1 {
		t.Fatal("the charge didn't move to the bank account once LawPay confirmed the cancel")
	}

	cancels := r.g.RecurringCalls["CancelScheduled"]
	r.f.atty.must(http.StatusOK, "POST", stop, nil)
	if r.g.RecurringCalls["CancelScheduled"] != cancels || r.lawPayCancels(inv, "waiting") != 0 {
		t.Fatal("a stop with nothing left to cancel asked LawPay again")
	}
}

// TestAutopayLawPayStopAfterReplacementQueuesAMissingCancel: the bank account replaces the
// card, and the core stops right after that commit, before the work of moving the card's
// scheduled charge ran, so no cancel of it was saved. A stop of the card's autopay then
// saves that cancel for the minute tick and answers 409. The tick sends it, LawPay
// confirms, the charge moves to the bank account, and the stop succeeds.
func TestAutopayLawPayStopAfterReplacementQueuesAMissingCancel(t *testing.T) {
	r := newAutopayRig(t)
	ctx := context.Background()
	inv, _ := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)

	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	bank := r.replaceWithBank(t)
	billing.StopAutopaySyncForTest(false)
	if r.lawPayCancels(inv, "waiting")+r.lawPayCancels(inv, "answered") != 0 {
		t.Fatal("the replacement's work ran before the crash")
	}

	cancels := r.g.RecurringCalls["CancelScheduled"]
	stop := "/api/v1/invoice-autopay/" + r.autopayID + "/stop"
	got := r.f.atty.do("POST", stop, nil)
	if got.code != http.StatusConflict || !strings.Contains(got.body, "autopay_cancel_failed") || !strings.Contains(got.body, "could still collect it") {
		t.Fatalf("a stop of the replaced autopay with its scheduled charge live: %d %s", got.code, got.body)
	}
	if r.lawPayCancels(inv, "waiting") != 1 || r.g.RecurringCalls["CancelScheduled"] != cancels ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='scheduled'`, charge) != 1 {
		t.Fatalf("the stop didn't save the cancel for the tick: waiting %d", r.lawPayCancels(inv, "waiting"))
	}

	if err := r.f.app.Billing.PollAutopayIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	if rec, err := r.g.GetScheduled(ctx, sid); err != nil || rec.Status != adapters.RecurringCancelled {
		t.Fatalf("the card's charge at LawPay: %+v %v", rec, err)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='cancelled'`, charge) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE autopay_id=$1 AND invoice_id=$2 AND status='scheduled'`, bank, inv) != 1 {
		t.Fatal("the charge didn't move to the bank account once LawPay confirmed the cancel")
	}
	r.f.atty.must(http.StatusOK, "POST", stop, nil)
}
