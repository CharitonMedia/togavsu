package core

import (
	"context"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// TestAutopayTwoCoresStopWhileScheduling: during a core swap an old and a new core run on
// one database. The first core's sync is scheduling a sent invoice for an active autopay
// while staff turn that autopay off on the second core.
//
// checked: the first core's claim has found the autopay active and the invoice undecided
// and holds there, inside its transaction, while the second core's stop runs. The stop
// must wait for the claim and then cancel the charge the claim's call makes.
//
// start: the first core's sync read the autopay active, and the second core's stop runs
// to its end before the claim begins. The claim must find the autopay stopped and ask
// LawPay for nothing.
//
// Either way, once the stop answers success, LawPay holds no live schedule for the
// invoice, Togavsu holds no scheduled charge and no schedule call waiting for it, and later
// reads by either core schedule nothing.
func TestAutopayTwoCoresStopWhileScheduling(t *testing.T) {
	for _, point := range []string{billing.ClaimChecked, billing.ClaimStart} {
		t.Run(point, func(t *testing.T) {
			r := newAutopayRig(t)
			// The send's own work is left for the timed read, so the first core's poll is the
			// only sync that schedules the invoice.
			billing.StopAutopaySyncForTest(true)
			t.Cleanup(func() { billing.StopAutopaySyncForTest(false) })
			inv, _ := r.invoice(t, r.matter, 25, 300_00)
			billing.StopAutopaySyncForTest(false)

			// The second core's connections carry their own application_name, so the test can
			// see its stop waiting on a lock.
			app := "togavsu-stopping-core-" + point
			cfg := r.f.cfg
			u, err := url.Parse(cfg.DatabaseURL)
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			q.Set("application_name", app)
			u.RawQuery = q.Encode()
			cfg.DatabaseURL = u.String()
			other, err := Open(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = other.Close() })
			staff := testkit.Caller(t, r.f.app.Identity, r.f.admin.kit()).Principal
			id := domain.ID(r.autopayID)

			var entered atomic.Bool
			done := make(chan error, 1)
			billing.OnAutopayClaimForTest(func(invoice domain.ID, at string) {
				if string(invoice) != inv || at != point || !entered.CompareAndSwap(false, true) {
					return
				}
				go func() {
					_, err := other.Billing.StopAutopay(context.Background(), staff, id)
					done <- err
				}()
				if point == billing.ClaimStart {
					// The stop runs to its end before the claim begins.
					err := <-done
					done <- err
					return
				}
				// The claim holds here until the stop has ended or waits on a lock.
				for {
					if len(done) > 0 {
						return
					}
					var waiting int
					if err := r.f.app.Pool.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND wait_event_type='Lock'`, app).Scan(&waiting); err != nil {
						t.Error(err)
						return
					}
					if waiting > 0 {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
			})
			t.Cleanup(func() { billing.OnAutopayClaimForTest(nil) })
			_ = r.f.app.Billing.PollAutopay(context.Background())
			billing.OnAutopayClaimForTest(nil)
			if !entered.Load() {
				t.Fatal("the first core never claimed the invoice's schedule")
			}
			if err := <-done; err != nil {
				t.Fatalf("the second core's stop: %v", err)
			}

			live := func(when string) {
				t.Helper()
				if r.f.count(`SELECT count(*) FROM core.invoice_autopay WHERE id=$1 AND status='stopped'`, r.autopayID) != 1 {
					t.Fatalf("%s: the stop answered success but autopay is not stopped", when)
				}
				for _, sid := range r.g.RecurringIDs() {
					rec, err := r.g.GetScheduled(context.Background(), sid)
					if err != nil || rec.Status == adapters.RecurringActive {
						t.Fatalf("%s: LawPay still holds schedule %s after the stop answered success: %+v %v", when, sid, rec, err)
					}
				}
				if n := r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='scheduled'`, inv); n != 0 {
					t.Fatalf("%s: %d scheduled charges for the invoice after the stop", when, n)
				}
				if n := r.lawPayCalls(inv, "waiting"); n != 0 {
					t.Fatalf("%s: %d schedule calls still waiting for the invoice after the stop", when, n)
				}
			}
			live("after the stop")
			switch {
			case point == billing.ClaimStart && r.g.RecurringCalls["ScheduleFromCharge"] != 0:
				t.Fatalf("the claim after the stop asked LawPay to schedule: %v", r.g.RecurringCalls)
			case point == billing.ClaimChecked && (len(r.g.RecurringIDs()) != 1 || r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='cancelled'`, inv) != 1):
				// The claim saved its call before the stop looked, so its schedule was made and
				// the stop cancelled it.
				t.Fatalf("the claimed schedule: LawPay holds %d, Togavsu cancelled %d", len(r.g.RecurringIDs()),
					r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='cancelled'`, inv))
			}

			// Later reads by either core schedule nothing for the stopped autopay.
			asked := r.g.RecurringCalls["ScheduleFromCharge"]
			r.poll(t)
			if err := other.Billing.PollAutopay(context.Background()); err != nil {
				t.Fatal(err)
			}
			live("after later reads")
			if r.g.RecurringCalls["ScheduleFromCharge"] != asked {
				t.Fatalf("a later read asked LawPay to schedule again: %v", r.g.RecurringCalls)
			}
		})
	}
}
