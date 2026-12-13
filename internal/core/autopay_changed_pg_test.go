package core

import (
	"context"
	"net/http"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// TestAutopayLawPayAnswerAfterReplacementIsSetAside: LawPay scheduled a newly sent
// invoice on the client's card, but its answer was lost, so the schedule call waits. The
// client then pays with a bank account and autopay is replaced, and the core stops before
// it moves the invoice's charge. The next minute tick sends the waiting call again and
// LawPay answers with the card's schedule, for an autopay that no longer holds. That
// charge is recorded marked as one for an autopay that changed, and the same tick tries to
// cancel it; LawPay doesn't confirm, and runs the card's charge on its date. The read that
// records the money must deposit it once to trust, set aside for staff, and never apply it
// to the invoice as an autopay payment, even with payments.autopay_apply_to_invoice on.
func TestAutopayLawPayAnswerAfterReplacementIsSetAside(t *testing.T) {
	r := newAutopayRig(t)
	ctx := context.Background()
	r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": true})
	r.g.Script("lost", "network")
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	if len(r.g.RecurringIDs()) != 1 || r.lawPayCalls(inv, "waiting") != 1 {
		t.Fatalf("after a lost answer: LawPay holds %d, waiting calls %d", len(r.g.RecurringIDs()), r.lawPayCalls(inv, "waiting"))
	}
	card := r.g.RecurringIDs()[0]
	balance := func() int64 {
		t.Helper()
		return num(t, r.f.atty.must(http.StatusOK, "GET", "/api/v1/invoices/"+inv, nil).json, "balance_due_cents")
	}
	owed := balance()

	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	init := r.client.must(http.StatusOK, "POST", "/api/v1/portal/pay/init", map[string]any{"purpose": "trust_deposit", "matter_id": r.matter})
	res := r.client.must(http.StatusOK, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.BankToken, "session_token": str(t, init.json, "session_token"),
		"amount_cents": 10000, "autopay": true, "autopay_cap_cents": apCapCents, "autopay_authorization_text": str(t, init.json, "autopay", "authorization_text")})
	bank := str(t, res.json, "autopay_id")
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='stopped'`, r.autopayID) != 1 {
		t.Fatalf("the bank account didn't replace the card: %s", res.body)
	}
	billing.StopAutopaySyncForTest(false)

	// The tick sends the waiting call again and records the card's schedule; LawPay then
	// doesn't confirm the cancel, here or on the tick's retry.
	r.g.Script("cancel_network", "cancel_network")
	_ = r.f.app.Billing.PollAutopayIfDue(ctx)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND scheduled_id=$2 AND autopay_id=$3 AND status='scheduled' AND autopay_changed`, inv, card, r.autopayID) != 1 {
		t.Fatalf("the card's schedule wasn't recorded as one for an autopay that changed; charges: %d", r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv))
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND autopay_id=$2`, inv, bank) != 0 {
		t.Fatal("the bank account was scheduled while the card's charge may still run")
	}

	// LawPay runs the card's charge on its date, and the read records it.
	r.reach(t, due)
	r.poll(t)
	var tx string
	if err := r.f.app.Pool.QueryRow(`SELECT lawpay_transaction_id FROM core.invoice_autopay_charges WHERE scheduled_id=$1 AND status='paid' AND attention='set_aside' AND NOT apply_pending`, card).Scan(&tx); err != nil {
		t.Fatalf("the card's collected charge wasn't recorded paid and set aside: %v", err)
	}
	if r.f.count(`SELECT count(*) FROM core.payments WHERE reference_number=$1 AND source='lawpay' AND amount_cents=75000 AND matter_id=$2`, tx, r.matter) != 1 {
		t.Fatal("the collected charge's deposit wasn't recorded once")
	}
	r.poll(t)
	if err := r.f.app.Billing.PollAutopayIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	if got := balance(); got != owed {
		t.Fatalf("the card's charge was applied to the invoice as an autopay payment: balance %d, was %d", got, owed)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv) != 0 {
		t.Fatal("autopay scheduled the invoice again after the card's charge was collected")
	}
}
