package core

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestAutopayTwoCoresLawPayScheduleAnswerAndDate: during a core swap an old and a new core
// run on one database. A LawPay schedule call got no clear answer, so it waits and both
// cores may finish it: one sends it again with the same idempotency key, while the other
// finds the call's date has come and would answer it outcome_unknown with a
// schedule_unknown hold on the invoice.
//
// late: the first core gets LawPay's answer naming the scheduled charge, and before it
// records that charge the second core answers the call outcome_unknown and holds the
// invoice. The first core must still record the charge with LawPay's scheduled id and lift
// the hold, so the read that follows records the money LawPay collects, once.
//
// first: the second core reads the call with its date come, and before it answers the
// call the first core sends it again and records the charge LawPay names. The second core
// must leave that call and charge as they are: no outcome_unknown, no hold and no email
// asking the attorney to check LawPay.
func TestAutopayTwoCoresLawPayScheduleAnswerAndDate(t *testing.T) {
	for _, name := range []string{"late", "first"} {
		t.Run(name, func(t *testing.T) {
			r := newAutopayRig(t)
			r.g.Script("lost", "network")
			inv, due := r.invoice(t, r.matter, 25, 300_00)
			if len(r.g.RecurringIDs()) != 1 || r.lawPayCalls(inv, "waiting") != 1 {
				t.Fatalf("after a lost answer: LawPay holds %d, waiting calls %d", len(r.g.RecurringIDs()), r.lawPayCalls(inv, "waiting"))
			}
			sid := r.g.RecurringIDs()[0]
			var number string
			if err := r.f.app.Pool.QueryRow(`SELECT number FROM core.invoices WHERE id=$1`, inv).Scan(&number); err != nil {
				t.Fatal(err)
			}
			other, err := Open(context.Background(), r.f.cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = other.Close() })
			setDate := func(day string) {
				if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_module_calls SET scheduled_for = $2 WHERE invoice_id=$1 AND status='waiting'`, inv, day); err != nil {
					t.Error(err)
				}
			}

			point := billing.LawPayScheduleAnswered
			if name == "first" {
				point = billing.LawPayScheduleDateCame
				setDate("2020-01-01")
			}
			var entered atomic.Bool
			var otherErr error
			billing.OnLawPayScheduleForTest(func(invoice domain.ID, at string) {
				if string(invoice) != inv || at != point || !entered.CompareAndSwap(false, true) {
					return
				}
				if name == "late" {
					// The call's date comes while the first core's answer is on its way.
					setDate("2020-01-01")
				} else {
					setDate(due)
				}
				otherErr = other.Billing.PollAutopay(context.Background())
			})
			t.Cleanup(func() { billing.OnLawPayScheduleForTest(nil) })
			_ = r.f.app.Billing.PollAutopay(context.Background())
			billing.OnLawPayScheduleForTest(nil)
			if !entered.Load() {
				t.Fatal("the first core never reached the race point")
			}
			if otherErr != nil {
				t.Fatalf("the second core's read: %v", otherErr)
			}

			// LawPay holds one schedule, and Togavsu records it once with LawPay's id.
			if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND scheduled_id=$2 AND status='scheduled' AND amount_cents=75000 AND scheduled_for=$3`, inv, sid, due); n != 1 {
				t.Fatalf("%d scheduled charges recorded with LawPay's id %s; charges: %d", n, sid, r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv))
			}
			if len(r.g.RecurringIDs()) != 1 || r.lawPayCalls(inv, "waiting") != 0 ||
				r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND status='answered' AND outcome='scheduled' AND charge_id <> ''`, inv) != 1 {
				t.Fatalf("LawPay holds %d; waiting %d; answered scheduled %d", len(r.g.RecurringIDs()), r.lawPayCalls(inv, "waiting"),
					r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND status='answered' AND outcome='scheduled'`, inv))
			}
			if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND attention='schedule_unknown'`, inv); n != 0 {
				t.Fatalf("%d schedule_unknown holds stand though the charge is recorded", n)
			}
			if r.events("payments.autopay_scheduled") != 1 {
				t.Fatalf("%d scheduled events", r.events("payments.autopay_scheduled"))
			}
			asked := mailWith(r.f.smtp.to(attyEmail), "Check LawPay for the autopay of invoice "+number)
			switch {
			case name == "late" && (!asked || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND scheduled_id LIKE 'unknown:%' AND status='cancelled' AND attention=''`, inv) != 1):
				t.Fatal("the second core never held the invoice, so the race wasn't run")
			case name == "first" && (asked || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv) != 1):
				t.Fatal("the second core held an invoice whose charge was already recorded")
			}

			// The charge runs on its date and is recorded once, whichever core reads it.
			r.reach(t, due)
			r.poll(t)
			if err := other.Billing.PollAutopay(context.Background()); err != nil {
				t.Fatal(err)
			}
			var tx string
			if err := r.f.app.Pool.QueryRow(`SELECT lawpay_transaction_id FROM core.invoice_autopay_charges WHERE scheduled_id=$1 AND status='paid'`, sid).Scan(&tx); err != nil {
				t.Fatalf("the charge LawPay collected wasn't recorded paid: %v", err)
			}
			if r.f.count(`SELECT count(*) FROM core.payments WHERE reference_number=$1 AND source='lawpay' AND amount_cents=75000 AND matter_id=$2`, tx, r.matter) != 1 {
				t.Fatal("the collected charge's deposit wasn't recorded once")
			}
			if len(r.g.RecurringIDs()) != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status IN ('scheduled', 'paid')`, inv) != 1 {
				t.Fatal("a later read scheduled or recorded the invoice again")
			}
		})
	}
}
