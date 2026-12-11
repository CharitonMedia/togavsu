package billing

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// twoGrants is a dedupe rig with a second processor grant on the same matter, for the same
// client, amount and trust account, so the module can report one transaction under two
// grants before any autopay occurrence names it.
type twoGrants struct {
	*dedupeRig
	cred2  string
	grant2 domain.ID
}

func newTwoGrants(t *testing.T) *twoGrants {
	r := newDedupeRig(t)
	capture := &grantCapture{}
	r.svc.SetProcessors(capture)
	init, err := r.svc.InitiateProcessorPayment(r.ctx, r.attorney, ProcessorInput{ProcessorModuleID: dedupeModule, ContactID: r.client, MatterID: r.matter,
		AmountCents: 400_00, Destination: DestTrust, TrustAccountID: r.account})
	if err != nil || len(capture.creds) != 1 {
		t.Fatalf("second grant: %v", err)
	}
	return &twoGrants{dedupeRig: r, cred2: capture.creds[0], grant2: init.PaymentID}
}

// reportUnder is the module's createPayment under grant 1 or 2, on core s.
func (r *twoGrants) reportUnder(s *Service, grant int, tx, status string) (Payment, error) {
	cred := r.cred
	if grant == 2 {
		cred = r.cred2
	}
	return s.CreateProcessorPayment(context.Background(), r.module, cred, PaymentInput{ContactID: r.client, MatterID: r.matter, AmountCents: 400_00,
		Destination: DestTrust, TrustAccountID: r.account, Method: "card", Status: status, ReferenceNumber: tx})
}

// reserved is grant 1's or grant 2's reserved payment id.
func (r *twoGrants) reserved(grant int) domain.ID {
	if grant == 2 {
		return r.grant2
	}
	return r.grant
}

// onePayment checks that tx is one payment, the reserved payment of grant won, that the
// other grant recorded nothing, and that the trust ledger got rows more rows.
func (r *twoGrants) onePayment(t *testing.T, tx string, won int, before, rows int) {
	t.Helper()
	lost := 3 - won
	if n := r.payments(t, tx); n != 1 {
		t.Fatalf("payments with the transaction: %d, want one", n)
	}
	if _, err := r.svc.payment(r.ctx, r.reserved(won)); err != nil {
		t.Fatalf("grant %d's payment: %v", won, err)
	}
	if _, err := r.svc.payment(r.ctx, r.reserved(lost)); err == nil {
		t.Fatalf("grant %d recorded a second payment for the transaction", lost)
	}
	if got := r.ledgerRows(); got != before+rows {
		t.Fatalf("trust ledger rows: %d after %d, want %d more", got, before, rows)
	}
	if n := r.grantPayments(t); n != 1 {
		t.Fatalf("grant payments bound: %d, want one", n)
	}
}

// TestProcessorTwoGrantsOneTransaction: the module reports one transaction under two
// grants on the matter, one after the other, on two cores, before any autopay occurrence
// names it. The first grant records its payment; the second is refused with 409 and
// records nothing, no payment and no trust deposit, whichever grant reports first and
// whether the first report is completed or pending. A repeat under the first grant still
// answers its payment, and a pending payment completed later posts its one deposit.
func TestProcessorTwoGrantsOneTransaction(t *testing.T) {
	for _, first := range []int{1, 2} {
		for _, status := range []string{PayCompleted, PayPending} {
			name := "grant1_first_" + status
			if first == 2 {
				name = "grant2_first_" + status
			}
			t.Run(name, func(t *testing.T) {
				r := newTwoGrants(t)
				second := 3 - first
				tx := "synthetic-two-grants-one-tx"
				rows := r.ledgerRows()
				pay, err := r.reportUnder(r.svc, first, tx, status)
				if err != nil || pay.ID != r.reserved(first) {
					t.Fatalf("grant %d's report: %+v %v", first, pay, err)
				}
				for _, again := range []string{PayCompleted, PayPending} {
					_, err = r.reportUnder(r.other, second, tx, again)
					if !isConflict(err) {
						t.Fatalf("grant %d's %s report of the same transaction: %v, want a conflict", second, again, err)
					}
				}
				deposits := 1
				if status == PayPending {
					deposits = 0
				}
				r.onePayment(t, tx, first, rows, deposits)
				if again, err := r.reportUnder(r.other, first, tx, status); err != nil || again.ID != pay.ID {
					t.Fatalf("a repeat under grant %d: %+v %v; want its payment %s", first, again, err, pay.ID)
				}
				if status == PayPending {
					cred := r.cred
					if first == 2 {
						cred = r.cred2
					}
					if _, err := r.other.UpdateProcessorPaymentStatus(context.Background(), r.module, cred, pay.ID, PayCompleted); err != nil {
						t.Fatalf("completing grant %d's payment: %v", first, err)
					}
					if _, err := r.reportUnder(r.svc, second, tx, PayCompleted); !isConflict(err) {
						t.Fatalf("grant %d's report after the completion: %v, want a conflict", second, err)
					}
				}
				r.onePayment(t, tx, first, rows, 1)
				if b := r.balance(r.matter, r.client); b != 400_00 {
					t.Fatalf("client trust balance %d, want one $400 deposit", b)
				}
			})
		}
	}
}

// TestProcessorTwoGrantsOneTransactionTwoCores: two core processes take the reports of one
// transaction under two grants at once, before any occurrence. The first core is inside
// its write, about to post its trust deposit, when the second core's report arrives; the
// second waits, then is refused with 409 and records nothing. One payment and one trust
// deposit, in each order.
func TestProcessorTwoGrantsOneTransactionTwoCores(t *testing.T) {
	type result struct {
		pay Payment
		err error
	}
	for _, first := range []int{1, 2} {
		name := "grant1_first"
		if first == 2 {
			name = "grant2_first"
		}
		t.Run(name, func(t *testing.T) {
			r := newTwoGrants(t)
			second := 3 - first
			tx := "synthetic-two-grants-race"
			rows := r.ledgerRows()
			done := make(chan result, 1)
			ran := false
			orig := r.svc.d.Trust
			r.svc.d.Trust = &statusRace{Trust: orig, race: func() {
				ran = true
				go func() {
					var res result
					res.pay, res.err = r.reportUnder(r.other, second, tx, PayCompleted)
					done <- res
				}()
				for {
					select {
					case res := <-done:
						done <- res
						return
					default:
					}
					if lockWaiters(t, r.pool) > 0 {
						return
					}
					time.Sleep(2 * time.Millisecond)
				}
			}}
			t.Cleanup(func() { r.svc.d.Trust = orig })
			posted, err := r.reportUnder(r.svc, first, tx, PayCompleted)
			res := <-done
			if !ran {
				t.Fatal("the second core's report never ran")
			}
			if err != nil || posted.ID != r.reserved(first) {
				t.Fatalf("grant %d's payment: %+v %v", first, posted, err)
			}
			if !isConflict(res.err) {
				t.Fatalf("grant %d's report that waited: %+v %v; want a conflict", second, res.pay, res.err)
			}
			r.onePayment(t, tx, first, rows, 1)
		})
	}
}

// TestProcessorGrantAndPlanOneTransaction: a module plan's payment and a grant's payment
// for the same transaction, the plan on another matter where no payment has its reference,
// are one payment: whichever records first holds the transaction and the other is refused
// with 409, recording nothing and posting no second trust deposit.
func TestProcessorGrantAndPlanOneTransaction(t *testing.T) {
	plan := func(r *twoGrants) error {
		other, payer := r.realTrust.matter("Another matter", billingHourly, 0, 250_00)
		row := PaymentPlan{ID: "synthetic-plan", MatterID: other.ID, PayerContactID: payer, Destination: DestTrust, Processor: dedupeModule}
		return r.svc.write(context.Background(), domain.SystemPrincipal(), func(t *txn) error {
			_, err := r.svc.planPayment(t, row, 400_00, adapters.Transaction{ID: "synthetic-grant-and-plan"}, r.account)
			return err
		})
	}
	t.Run("grant_first", func(t *testing.T) {
		r := newTwoGrants(t)
		tx := "synthetic-grant-and-plan"
		rows := r.ledgerRows()
		if pay, err := r.reportUnder(r.svc, 1, tx, PayCompleted); err != nil || pay.ID != r.grant {
			t.Fatalf("the grant's report: %+v %v", pay, err)
		}
		if err := plan(r); !isConflict(err) {
			t.Fatalf("the plan's payment of the same transaction: %v, want a conflict", err)
		}
		if n := r.payments(t, tx); n != 1 || r.ledgerRows() != rows+1 {
			t.Fatalf("after the refusal: %d payments, ledger rows %d after %d", n, r.ledgerRows(), rows)
		}
	})
	t.Run("plan_first", func(t *testing.T) {
		r := newTwoGrants(t)
		tx := "synthetic-grant-and-plan"
		if err := plan(r); err != nil {
			t.Fatalf("the plan's payment: %v", err)
		}
		rows := r.ledgerRows()
		if _, err := r.reportUnder(r.svc, 1, tx, PayCompleted); !isConflict(err) {
			t.Fatalf("the grant's report of the plan's transaction: %v, want a conflict", err)
		}
		if n := r.payments(t, tx); n != 1 || r.ledgerRows() != rows {
			t.Fatalf("after the refusal: %d payments, ledger rows %d after %d", n, r.ledgerRows(), rows)
		}
		if _, err := r.svc.payment(r.ctx, r.grant); err == nil {
			t.Fatal("the grant recorded a payment for the plan's transaction")
		}
	})
}

// TestProcessorTransactionPostedBeforeClaims: a database upgraded from before the
// transaction claims (migration 2371) holds a payment for a processor transaction and no
// claim row for it, as if 2373 had not filled one. The same transaction reported later,
// under a grant or as a module plan's payment, is refused with 409 and records nothing:
// one payment and no second trust deposit.
func TestProcessorTransactionPostedBeforeClaims(t *testing.T) {
	plan := func(r *twoGrants, tx string) error {
		other, payer := r.realTrust.matter("Another matter", billingHourly, 0, 250_00)
		row := PaymentPlan{ID: "synthetic-plan-before-claims", MatterID: other.ID, PayerContactID: payer, Destination: DestTrust, Processor: dedupeModule}
		return r.svc.write(context.Background(), domain.SystemPrincipal(), func(t *txn) error {
			_, err := r.svc.planPayment(t, row, 400_00, adapters.Transaction{ID: tx}, r.account)
			return err
		})
	}
	grant := func(n int) func(*twoGrants, string) error {
		return func(r *twoGrants, tx string) error {
			_, err := r.reportUnder(r.svc, n, tx, PayCompleted)
			return err
		}
	}
	for _, c := range []struct {
		name          string
		first, second func(*twoGrants, string) error
	}{
		{"plan_then_grant", plan, grant(1)},
		{"grant_then_other_grant", grant(1), grant(2)},
		{"grant_then_plan", grant(1), plan},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newTwoGrants(t)
			tx := "synthetic-before-claims"
			if err := c.first(r, tx); err != nil {
				t.Fatalf("the first payment: %v", err)
			}
			res, err := r.pool.Exec(`DELETE FROM invoice_autopay_transaction_payments WHERE processor = $1 AND transaction_id = $2`, dedupeModule, tx)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				t.Fatalf("claim rows removed: %d %v, want the first payment's one", n, err)
			}
			rows := r.ledgerRows()
			if err := c.second(r, tx); !isConflict(err) {
				t.Fatalf("the second report of the transaction: %v, want a conflict", err)
			}
			if n := r.payments(t, tx); n != 1 || r.ledgerRows() != rows {
				t.Fatalf("after the refusal: %d payments, ledger rows %d after %d", n, r.ledgerRows(), rows)
			}
		})
	}
}
