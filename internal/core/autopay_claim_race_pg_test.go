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

// TestAutopayTwoCoresPaidBeforeTheClaim: during a core swap an old and a new core run on
// one database. The first core's sync reads a sent invoice with no charge and sizes a
// schedule call from that read. Before its claim begins, the second core records a check
// on the invoice.
//
// paid: the check pays the invoice in full, and the second core's own sync runs to its
// end: the invoice has no charge to cancel yet, so it finds nothing to do and deletes the
// invoice's work row. The first core's claim must then read the paid invoice under the
// invoice's own lock and save nothing, so LawPay is never asked to schedule the stale
// balance and holds no schedule for the invoice, and later reads by either core schedule
// nothing.
//
// part: the check pays part of the invoice and the second core stops right after the
// commit, as a crash would. The first core's claim finds the balance changed and saves
// nothing; the invoice's work stays saved, and the next read schedules the balance left.
func TestAutopayTwoCoresPaidBeforeTheClaim(t *testing.T) {
	for _, part := range []bool{false, true} {
		name := "paid"
		if part {
			name = "part"
		}
		t.Run(name, func(t *testing.T) {
			r := newAutopayRig(t)
			// The send's own work is left for the timed read, so the first core's poll is the
			// only sync that would schedule the invoice.
			billing.StopAutopaySyncForTest(true)
			t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
			inv, due := r.invoice(t, r.matter, 25, 300_00)
			billing.StopAutopaySyncForTest(false)

			other, err := Open(context.Background(), r.f.cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = other.Close() })
			staff := testkit.Caller(t, r.f.app.Identity, r.f.admin.kit()).Principal
			amount, left, want := int64(75000), int64(0), "paid"
			if part {
				amount, left, want = 25000, 50000, "sent"
			}
			check := billing.PaymentInput{ContactID: domain.ID(r.contact), MatterID: domain.ID(r.matter), AmountCents: domain.Cents(amount),
				Destination: billing.DestOperating, Method: "check", InvoiceID: domain.ID(inv)}

			var entered atomic.Bool
			var payErr error
			billing.OnAutopayClaimForTest(func(invoice domain.ID, at string) {
				if string(invoice) != inv || at != billing.ClaimStart || !entered.CompareAndSwap(false, true) {
					return
				}
				// The payment, and when the invoice is paid its own after-commit sync, run on
				// the second core to their end before the first core's claim begins.
				billing.StopAutopaySyncForTest(part)
				_, payErr = other.Billing.CreatePayment(context.Background(), staff, check)
				billing.StopAutopaySyncForTest(false)
			})
			t.Cleanup(func() { billing.OnAutopayClaimForTest(nil) })
			_ = r.f.app.Billing.PollAutopay(context.Background())
			billing.OnAutopayClaimForTest(nil)
			if !entered.Load() {
				t.Fatal("the first core never claimed the invoice's schedule")
			}
			if payErr != nil {
				t.Fatalf("the second core's payment: %v", payErr)
			}
			var balance int64
			var status string
			if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents, status FROM core.invoices WHERE id=$1`, inv).Scan(&balance, &status); err != nil {
				t.Fatal(err)
			}
			if balance != left || status != want {
				t.Fatalf("invoice after the payment: balance %d, status %s", balance, status)
			}

			none := func(when string) {
				t.Helper()
				if n := r.g.RecurringCalls["ScheduleFromCharge"]; n != 0 {
					t.Fatalf("%s: LawPay was asked to schedule the stale balance %d times", when, n)
				}
				for _, sid := range r.g.RecurringIDs() {
					if rec, err := r.g.GetScheduled(context.Background(), sid); err != nil || rec.Status == adapters.RecurringActive {
						t.Fatalf("%s: LawPay holds schedule %s for the invoice: %+v %v", when, sid, rec, err)
					}
				}
				if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1`, inv); n != 0 {
					t.Fatalf("%s: %d autopay charges recorded for the invoice", when, n)
				}
				if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_module_calls WHERE invoice_id=$1 AND operation='schedule_invoice'`, inv); n != 0 {
					t.Fatalf("%s: %d schedule calls saved for the invoice", when, n)
				}
			}
			none("after the claim")

			if part {
				if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv); n != 1 {
					t.Fatalf("the part-paid invoice's work wasn't kept: %d rows", n)
				}
				// The next read schedules the balance left, once.
				r.poll(t)
				if err := other.Billing.PollAutopay(context.Background()); err != nil {
					t.Fatal(err)
				}
				_, sid, cs, ca := r.charge(t, inv)
				rec, _ := r.g.GetScheduled(context.Background(), sid)
				if cs != "scheduled" || ca != left || rec.Status != adapters.RecurringActive || rec.AmountCents != left || rec.Schedule.Start != due {
					t.Fatalf("after the next read: %s %d, LawPay %+v", cs, ca, rec)
				}
				if n := r.g.RecurringCalls["ScheduleFromCharge"]; n != 1 || len(r.g.RecurringIDs()) != 1 {
					t.Fatalf("LawPay got %d schedule requests and holds %d schedules", n, len(r.g.RecurringIDs()))
				}
			} else {
				// Later reads by either core schedule nothing.
				r.poll(t)
				if err := other.Billing.PollAutopay(context.Background()); err != nil {
					t.Fatal(err)
				}
				none("after later reads")
			}
			if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_sync WHERE invoice_id=$1`, inv); n != 0 {
				t.Fatalf("%d work rows left for the invoice", n)
			}
		})
	}
}
