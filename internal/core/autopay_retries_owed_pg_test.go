package core

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// TestAutopayLawPayPaymentCancelsRetriesOfAFailedCharge: LawPay declines an autopay
// charge and may retry it by itself. Staff then record a check that pays the invoice. The
// invoice no longer owes the charge, so its sync cancels the scheduled charge at LawPay,
// as a stop does, through a stored cancel_scheduled call. While LawPay doesn't confirm
// the cancel, the charge isn't settled and the invoice's work stays saved; the timed read
// asks again with the same idempotency key, LawPay confirms, and the charge stays failed
// and settled. LawPay's later attempt then charges nothing and nothing more is recorded.
// A write-off on a second declined invoice leaves a balance under the charge, and cancels
// its retries the same way.
func TestAutopayLawPayPaymentCancelsRetriesOfAFailedCharge(t *testing.T) {
	r := newAutopayRig(t)
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)
	r.g.OccurrenceOutcomes(sid, fake.Decline)
	r.reach(t, due)
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND NOT processor_settled`, charge) != 1 {
		t.Fatal("charge not failed and unsettled")
	}
	syncRows := func(id string) int {
		return r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, id)
	}
	status := func(id string) string {
		rec, err := r.g.GetScheduled(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Status
	}

	// The check is recorded while LawPay doesn't answer the cancel.
	r.g.Script("cancel_network")
	r.payByHand(inv)
	if r.lawPayCancels(inv, "answered") != 1 || r.lawPayCancels(inv, "waiting") != 0 {
		t.Fatalf("the paid invoice's cancel of the failed charge: answered %d, waiting %d", r.lawPayCancels(inv, "answered"), r.lawPayCancels(inv, "waiting"))
	}
	if status(sid) == adapters.RecurringCancelled || syncRows(inv) != 1 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND NOT processor_settled`, charge) != 1 {
		t.Fatalf("after an unconfirmed cancel: LawPay %s, sync rows %d", status(sid), syncRows(inv))
	}

	// The timed read asks again, and LawPay confirms.
	r.poll(t)
	if status(sid) != adapters.RecurringCancelled {
		t.Fatalf("the read didn't cancel the failed charge at LawPay: %s", status(sid))
	}
	if r.lawPayCancels(inv, "answered") != 2 || syncRows(inv) != 0 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND processor_settled`, charge) != 1 {
		t.Fatalf("after the confirmed cancel: answered %d, sync rows %d", r.lawPayCancels(inv, "answered"), syncRows(inv))
	}

	// LawPay's later attempt can't run, and nothing more is recorded.
	occ, err := r.g.ListOccurrences(context.Background(), sid)
	if err != nil || len(occ) != 1 {
		t.Fatalf("occurrences: %+v %v", occ, err)
	}
	payments := r.f.count(`SELECT count(*) FROM core.payments`)
	if r.g.SettleOccurrence(occ[0].ID, fake.Paid) {
		t.Fatal("LawPay retried a charge for an invoice paid by hand")
	}
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.payments`) != payments ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed'`, charge) != 1 {
		t.Fatal("something was recorded for the failed charge after its retries were cancelled")
	}

	// A write-off leaves the second invoice owing less than its failed charge.
	r.g.SetNow(time.Now().UTC())
	inv2, due2 := r.invoice(t, r.matter, 25, 300_00)
	charge2, sid2, _, _ := r.charge(t, inv2)
	r.g.OccurrenceOutcomes(sid2, fake.Decline)
	r.reach(t, due2)
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND NOT processor_settled`, charge2) != 1 {
		t.Fatal("second charge not failed and unsettled")
	}
	r.f.atty.must(http.StatusOK, "POST", "/api/v1/invoices/"+inv2+"/write-off", map[string]any{"amount_cents": 100, "reason": "Synthetic rounding"})
	if status(sid2) != adapters.RecurringCancelled || syncRows(inv2) != 0 ||
		r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND processor_settled`, charge2) != 1 {
		t.Fatalf("the written-down invoice's failed charge: LawPay %s, sync rows %d", status(sid2), syncRows(inv2))
	}
}
