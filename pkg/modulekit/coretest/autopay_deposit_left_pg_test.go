package coretest_test

import (
	"net/http"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/pkg/modulekit/coretest"
)

// TestAutopayModuleApplicationAppliesOnlyWhatIsLeftOfTheDeposit: with
// payments.autopay_apply_to_invoice on, a payment module reports an autopay charge paid,
// its trust deposit commits, and staff refund or reverse that deposit in billing before
// its application to the invoice runs. The client also holds other trust money on the
// matter. The application applies at most what is left of the deposit: nothing once it
// is reversed or refunded in full, the rest after a partial refund. The client's other
// trust money never moves, and the charge is no longer waiting to be applied.
//
// interrupted: the application's transfer out of trust fails, so the charge stays
// waiting to be applied (apply_pending); the refund or reversal commits, and the next
// timed read finishes the application.
//
// in_flight: the refund commits while the application is running, after it has read the
// invoice and before its transaction applies the deposit.
func TestAutopayModuleApplicationAppliesOnlyWhatIsLeftOfTheDeposit(t *testing.T) {
	const other = 100000
	for _, tc := range []struct {
		name     string
		inFlight bool
		// act refunds or reverses the deposit of cents; it returns what is left of it.
		act func(c *coretest.Core, payment string, cents int64) int64
	}{
		{name: "interrupted_reversal", act: func(c *coretest.Core, payment string, _ int64) int64 {
			c.Admin.Must(http.StatusOK, "POST", "/api/v1/payments/"+payment+"/reverse", map[string]any{"reason": "deposit returned by the bank"})
			return 0
		}},
		{name: "interrupted_partial_refund", act: func(c *coretest.Core, payment string, cents int64) int64 {
			c.Admin.Must(http.StatusCreated, "POST", "/api/v1/payments/"+payment+"/refunds", map[string]any{"amount_cents": cents - 10000, "reason": "overcharged", "status": "completed"})
			return 10000
		}},
		{name: "in_flight_full_refund", inFlight: true, act: func(c *coretest.Core, payment string, cents int64) int64 {
			c.Admin.Must(http.StatusCreated, "POST", "/api/v1/payments/"+payment+"/refunds", map[string]any{"amount_cents": cents, "reason": "client asked for it back", "status": "completed"})
			return 0
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, pp := planModuleFixture(t)
			c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": "true"})
			autopay := moduleAutopay(t, c, pp, "synthetic-module-charge-left")
			inv, balance := sendModuleInvoice(t, c, 10)
			held := pp.ScheduledInvoices()
			if len(held) != 1 || held[0].InvoiceID != inv {
				t.Fatalf("scheduled on the module: %+v", held)
			}

			var payment string
			var left int64
			act := func() {
				t.Helper()
				ch := autopayCharge(t, c, autopay, inv)
				payment, _ = ch["payment_id"].(string)
				if ch["status"] != "paid" || payment == "" {
					t.Fatalf("charge before the act: %v", ch)
				}
				dep := c.Admin.Must(http.StatusOK, "GET", "/api/v1/payments/"+payment, nil)
				// Other trust money of the client's on the matter, besides the source deposit.
				c.Admin.Must(http.StatusCreated, "POST", "/api/v1/trust-ledger", map[string]any{"trust_account_id": dep.JSON["trust_account_id"], "client_id": dep.JSON["contact_id"],
					"matter_id": c.Open, "entry_type": "deposit", "amount_cents": other, "method": "check", "description": "Synthetic retainer"})
				// The act's own after-commit work waits behind the running application in
				// production; here it is stopped, so the act returns once it commits.
				billing.StopAutopaySyncForTest(true)
				defer billing.StopAutopaySyncForTest(false)
				left = tc.act(c, payment, balance)
			}

			if tc.inFlight {
				var once sync.Once
				ran := false
				billing.OnAutopayApplyReadForTest(func(id domain.ID) {
					if string(id) != inv {
						return
					}
					once.Do(func() {
						act()
						ran = true
					})
				})
				t.Cleanup(func() { billing.OnAutopayApplyReadForTest(nil) })
				if r, _ := pp.RunScheduledInvoice(held[0].ID, true, ""); r.Code != http.StatusNoContent {
					t.Fatalf("paid event: %d %s", r.Code, r.Body)
				}
				billing.OnAutopayApplyReadForTest(nil)
				if !ran {
					t.Fatal("the application never read the invoice")
				}
			} else {
				allow := c.RefuseInserts("trust_ledger", "NEW.entry_type = 'transfer_to_operating'")
				if r, _ := pp.RunScheduledInvoice(held[0].ID, true, ""); r.Code != http.StatusNoContent {
					t.Fatalf("paid event: %d %s", r.Code, r.Body)
				}
				allow()
				if c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='paid' AND apply_pending`, inv) != 1 {
					t.Fatal("the interrupted application isn't waiting")
				}
				act()
			}
			c.PollAutopay()

			moved := int64(c.Count(`SELECT COALESCE(-SUM(amount_cents), 0) FROM core.trust_ledger WHERE matter_id=$1 AND entry_type='transfer_to_operating'`, c.Open))
			due := c.Attorney.Must(http.StatusOK, "GET", "/api/v1/invoices/"+inv, nil).JSON["balance_due_cents"].(float64)
			if moved != left || int64(due) != balance-left {
				t.Fatalf("moved %d from trust to the invoice (want %d); invoice balance %v", moved, left, due)
			}
			source := int64(5000)
			if n := int64(c.Count(`SELECT COALESCE(SUM(amount_cents), 0) FROM core.trust_ledger WHERE matter_id=$1`, c.Open)); n != source+other {
				t.Fatalf("the client's other trust money moved: %d left in trust, want %d", n, source+other)
			}
			if c.Count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE invoice_id=$1 AND status='paid' AND NOT apply_pending`, inv) != 1 {
				t.Fatal("the charge is still waiting to be applied")
			}
		})
	}
}
