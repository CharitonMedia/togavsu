package core

import (
	"context"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// TestAutopayLawPayFailureAfterAnUnconfirmedCancelCancelsRetries: an invoice is paid by
// hand while its autopay charge waits at LawPay. LawPay never confirms the cancel of that
// charge, and once the charge's date comes the cancel is marked for staff to check, so the
// sync that started it finishes and deletes the invoice's saved work. LawPay then runs the
// charge, declines it and may retry it by itself. With no further billing write, the read
// that records the failure saves the invoice's work with it, so the same tick cancels
// LawPay's retries and settles the charge, and a later retry charges nothing.
func TestAutopayLawPayFailureAfterAnUnconfirmedCancelCancelsRetries(t *testing.T) {
	r := newAutopayRig(t)
	ctx := context.Background()
	inv, due := r.invoice(t, r.matter, 25, 300_00)
	charge, sid, _, _ := r.charge(t, inv)
	r.g.OccurrenceOutcomes(sid, fake.Decline)
	syncRows := func() int {
		return r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv)
	}
	status := func() string {
		rec, err := r.g.GetScheduled(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		return rec.Status
	}

	// The check is recorded while LawPay doesn't answer the cancel.
	r.g.Script("cancel_network")
	r.payByHand(inv)
	if r.lawPayCancels(inv, "waiting") != 1 || syncRows() != 1 {
		t.Fatalf("after an unanswered cancel: waiting cancels %d, sync rows %d", r.lawPayCancels(inv, "waiting"), syncRows())
	}

	// The charge's date comes with the cancel still unconfirmed: it is marked for staff
	// and the invoice's work is finished.
	if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_charges SET scheduled_for = '2020-01-01' WHERE id=$1`, charge); err != nil {
		t.Fatal(err)
	}
	r.g.Script("cancel_network")
	_ = r.f.app.Billing.PollAutopay(ctx)
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='scheduled' AND attention='cancel_unknown'`, charge) != 1 ||
		r.lawPayCancels(inv, "waiting") != 0 || syncRows() != 0 || status() != adapters.RecurringActive {
		t.Fatalf("an unconfirmed cancel on the date: waiting cancels %d, sync rows %d, LawPay %s", r.lawPayCancels(inv, "waiting"), syncRows(), status())
	}
	cancels := r.g.RecurringCalls["CancelScheduled"]

	// LawPay runs the charge and declines it; it may still retry. Nothing else writes to
	// the invoice: the minute tick alone must cancel those retries.
	r.reach(t, due)
	if err := r.f.app.Billing.PollAutopayIfDue(ctx); err != nil {
		t.Fatal(err)
	}
	if r.g.RecurringCalls["CancelScheduled"] == cancels || status() != adapters.RecurringCancelled {
		t.Fatalf("the tick left LawPay's retries of a charge the paid invoice no longer owes: LawPay %s, cancels sent %d", status(), r.g.RecurringCalls["CancelScheduled"]-cancels)
	}
	if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='failed' AND processor_settled`, charge) != 1 || syncRows() != 0 {
		t.Fatalf("after the tick: sync rows %d", syncRows())
	}

	// LawPay's later attempt can't run, and nothing more is recorded.
	occ, err := r.g.ListOccurrences(ctx, sid)
	if err != nil || len(occ) != 1 {
		t.Fatalf("occurrences: %+v %v", occ, err)
	}
	payments := r.f.count(`SELECT count(*) FROM core.payments`)
	if r.g.SettleOccurrence(occ[0].ID, fake.Paid) {
		t.Fatal("LawPay retried a charge for an invoice paid by hand")
	}
	r.poll(t)
	if r.f.count(`SELECT count(*) FROM core.payments`) != payments {
		t.Fatal("something was recorded for the failed charge after its retries were cancelled")
	}
}
