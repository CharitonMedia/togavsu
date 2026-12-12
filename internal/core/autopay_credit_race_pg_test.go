package core

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestAutopayTwoCoresLawPayCreditWhileScheduleWaits: during a core swap an old and a new
// core run on one database. The first core sends LawPay the schedule of a newly sent
// invoice, and LawPay's answer naming the scheduled charge is on its way. Meanwhile the
// second core credits the invoice (a write-off); its own sync sends the same schedule
// again, gets no clear answer, and, as the call is still waiting, finishes the invoice's
// work and deletes its row. The first core then records LawPay's charge for the balance
// before the credit.
//
// That record must save the invoice's work with the charge, so the next read cancels the
// pre-credit charge with LawPay and schedules the balance left. LawPay must never be left
// holding the pre-credit amount.
func TestAutopayTwoCoresLawPayCreditWhileScheduleWaits(t *testing.T) {
	r := newAutopayRig(t)
	other, err := Open(context.Background(), r.f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	atty := testkit.Caller(t, r.f.app.Identity, r.f.atty.kit()).Principal

	var entered atomic.Bool
	var creditErr error
	billing.OnLawPayScheduleForTest(func(invoice domain.ID, at string) {
		if at != billing.LawPayScheduleAnswered || !entered.CompareAndSwap(false, true) {
			return
		}
		// The second core's own sync sends the waiting call again and gets no answer.
		r.g.Script("network")
		_, creditErr = other.Billing.WriteOff(context.Background(), atty, invoice, 25000, "Synthetic courtesy credit")
	})
	t.Cleanup(func() { billing.OnLawPayScheduleForTest(nil) })
	// The send's own work is left for the timed read, so the first core's read is the sync
	// that schedules the invoice and no later write on the first core compares it again.
	billing.StopAutopaySyncForTest(true)
	t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
	inv, due := r.invoice(t, r.matter, 25, 300_00) // 2.5 hours at $300 is $750
	billing.StopAutopaySyncForTest(false)
	_ = r.f.app.Billing.PollAutopay(context.Background())
	billing.OnLawPayScheduleForTest(nil)
	if !entered.Load() {
		t.Fatal("the first core never reached LawPay's answer")
	}
	if creditErr != nil {
		t.Fatalf("the second core's credit: %v", creditErr)
	}
	if n := r.g.RecurringCalls["ScheduleFromCharge"]; n < 2 {
		t.Fatalf("LawPay was asked to schedule %d times; the second core never sent the waiting call again, so the race wasn't run", n)
	}
	var balance int64
	if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents FROM core.invoices WHERE id=$1`, inv).Scan(&balance); err != nil || balance != 50000 {
		t.Fatalf("balance after the credit: %d %v", balance, err)
	}
	_, staleID, status, amount := r.charge(t, inv)
	if status != "scheduled" || amount != 75000 {
		t.Fatalf("the first core's record: %s %d", status, amount)
	}
	if r.lawPayCalls(inv, "waiting") != 0 {
		t.Fatal("the schedule call still waits after its answer was recorded")
	}
	if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv); n != 1 {
		t.Errorf("LawPay's $750 charge was recorded on an invoice that now owes $500 with no work saved to compare them: %d rows", n)
	}

	// The next read works the saved row.
	r.poll(t)
	if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv); n != 0 {
		t.Fatalf("finished work was left to do again: %d", n)
	}
	if _, sid, status, amount := r.charge(t, inv); status != "scheduled" || amount != 50000 || sid == staleID {
		t.Fatalf("the invoice's charge after the next read: %s %s %d", sid, status, amount)
	}
	var live []adapters.Recurring
	for _, rec := range r.scheduled(t) {
		if rec.Status == adapters.RecurringActive {
			live = append(live, rec)
		}
	}
	if len(live) != 1 || live[0].AmountCents != 50000 || live[0].Schedule.Start != due || live[0].ID == staleID {
		t.Fatalf("LawPay still runs %+v; want only $500 on %s, with the $750 charge %s cancelled", live, due, staleID)
	}
}
