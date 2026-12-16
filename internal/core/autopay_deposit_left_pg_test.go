package core

import (
	"net/http"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// TestAutopayApplicationAppliesOnlyWhatIsLeftOfTheDeposit: with
// payments.autopay_apply_to_invoice on, the LawPay autopay deposit of $750 commits, its
// application to the $750 invoice is interrupted, and staff reverse the deposit's entry on
// the trust page before the application runs. The client also holds $1,100 of other trust
// money. The application applies nothing, the client's other trust money never moves, and
// the charge is no longer waiting to be applied. A refund or reversal of a module
// processor's deposit in billing is covered in pkg/modulekit/coretest
// (TestAutopayModuleApplicationAppliesOnlyWhatIsLeftOfTheDeposit).
//
// crashed: the deposit is recorded and the application never runs (apply_pending is
// still set, as a crash or an error leaves it); the reversal commits, and the next timed
// read finishes the application.
//
// in_flight: the reversal commits while the application is running, after it has read the
// invoice and before its transaction applies the deposit.
func TestAutopayApplicationAppliesOnlyWhatIsLeftOfTheDeposit(t *testing.T) {
	for _, tc := range []struct {
		name     string
		inFlight bool
	}{{name: "crashed"}, {name: "in_flight", inFlight: true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newAutopayRig(t)
			// Other trust money of the client's on the matter, besides the $100 source deposit.
			r.f.post(r.f.admin, r.matter, r.contact, "deposit", 100000)
			r.f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/payments.autopay_apply_to_invoice", map[string]any{"value": tc.inFlight})
			inv, due := r.invoice(t, r.matter, 25, 300_00)
			charge, _, _, _ := r.charge(t, inv)
			r.reach(t, due)

			var entry string
			deposit := func() {
				t.Helper()
				if err := r.f.app.Pool.QueryRow(`SELECT p.trust_entry_id FROM core.payments p JOIN core.invoice_autopay_charges c ON c.payment_id = p.id WHERE c.id=$1 AND c.status='paid'`, charge).
					Scan(&entry); err != nil {
					t.Fatalf("the charge's deposit: %v", err)
				}
			}
			act := func() {
				t.Helper()
				// The act's own after-commit work waits behind the running poll in production;
				// here it is stopped, so the act returns once it commits.
				billing.StopAutopaySyncForTest(true)
				defer billing.StopAutopaySyncForTest(false)
				r.f.admin.must(http.StatusCreated, "POST", "/api/v1/trust-ledger/"+entry+"/reversals", map[string]any{"reason": "deposit returned by the bank"})
			}

			if tc.inFlight {
				var once sync.Once
				ran := false
				billing.OnAutopayApplyReadForTest(func(id domain.ID) {
					if string(id) != inv {
						return
					}
					once.Do(func() {
						deposit()
						act()
						ran = true
					})
				})
				t.Cleanup(func() { billing.OnAutopayApplyReadForTest(nil) })
				r.poll(t)
				billing.OnAutopayApplyReadForTest(nil)
				if !ran {
					t.Fatal("the application never read the invoice")
				}
			} else {
				// The setting is off, so the deposit is recorded and not applied; apply_pending
				// set by hand is the application a crash interrupted.
				r.poll(t)
				deposit()
				if _, err := r.f.app.Pool.Exec(`UPDATE core.invoice_autopay_charges SET apply_pending = true WHERE id=$1`, charge); err != nil {
					t.Fatal(err)
				}
				if r.f.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id=$1 AND entry_type='transfer_to_operating'`, r.matter) != 0 {
					t.Fatal("applied before the act")
				}
				act()
				r.poll(t)
			}

			var balance int64
			if err := r.f.app.Pool.QueryRow(`SELECT balance_due_cents FROM core.invoices WHERE id=$1`, inv).Scan(&balance); err != nil {
				t.Fatal(err)
			}
			var moved int64
			if err := r.f.app.Pool.QueryRow(`SELECT COALESCE(-SUM(amount_cents), 0) FROM core.trust_ledger WHERE matter_id=$1 AND entry_type='transfer_to_operating'`, r.matter).Scan(&moved); err != nil {
				t.Fatal(err)
			}
			if moved != 0 || balance != 75000 {
				t.Fatalf("moved %d from trust to the invoice (want none); invoice balance %d", moved, balance)
			}
			var trustLeft int64
			if err := r.f.app.Pool.QueryRow(`SELECT COALESCE(SUM(amount_cents), 0) FROM core.trust_ledger WHERE matter_id=$1 AND client_id=$2`,
				r.matter, r.contact).Scan(&trustLeft); err != nil {
				t.Fatal(err)
			}
			if trustLeft != 110000 {
				t.Fatalf("the client's other trust money moved: %d left in trust, want 110000", trustLeft)
			}
			if r.f.count(`SELECT count(*) FROM core.invoice_autopay_charges WHERE id=$1 AND status='paid' AND NOT apply_pending`, charge) != 1 {
				t.Fatal("the charge is still waiting to be applied")
			}
			sys := string(domain.SystemUserID)
			applied := r.f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay_charge' AND entity_id=$1 AND field='applied_payment_id' AND actor_id=$2`, charge, sys)
			nothing := r.f.count(`SELECT count(*) FROM core.audit_log WHERE entity='invoice_autopay_charge' AND entity_id=$1 AND field='apply_pending' AND new_value='false' AND actor_id=$2 AND reason LIKE '%refunded or reversed%'`, charge, sys)
			if applied != 0 || nothing != 1 {
				t.Fatalf("audit: applied %d, nothing left %d", applied, nothing)
			}
			if n := r.f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'error_code'='PAY-AUTOPAY-APPLY'`); n != 0 {
				t.Fatalf("%d application failures logged for staff", n)
			}
		})
	}
}
