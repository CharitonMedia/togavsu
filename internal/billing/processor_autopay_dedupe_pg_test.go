package billing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// dedupeRig is one database with two billing services on it (two core processes during
// an update), both with autopay, and a processor grant for a trust deposit on a matter.
// The same processor transaction can reach the core two ways: the module's occurrence
// event for an autopay charge (autopayDeposit) and createPayment under the grant
// (CreateProcessorPayment). Either way it must give one trust deposit.
type dedupeRig struct {
	*realTrust
	other  *Service
	matter domain.ID
	client domain.ID
	cred   string
	grant  domain.ID
	module domain.Principal
}

const dedupeModule = "alternate-pay"

func newDedupeRig(t *testing.T) *dedupeRig {
	r := realTrustFx(t)
	r.svc.SetAutopayStore(r.pool)
	capture := &grantCapture{}
	r.svc.SetProcessors(capture)
	m, client := r.matter("One transaction, one deposit", billingHourly, 0, 250_00)
	init, err := r.svc.InitiateProcessorPayment(r.ctx, r.attorney, ProcessorInput{ProcessorModuleID: dedupeModule, ContactID: client, MatterID: m.ID,
		AmountCents: 400_00, Destination: DestTrust, TrustAccountID: r.account})
	if err != nil || len(capture.creds) != 1 {
		t.Fatalf("initiate: %v", err)
	}

	// The second core: its own billing service and store on the same database.
	aud, err := audit.New(audit.NewPostgres(r.pool), func() time.Time { return r.now })
	if err != nil {
		t.Fatal(err)
	}
	link, err := NewTrustLink(r.tr, r.pool)
	if err != nil {
		t.Fatal(err)
	}
	other, err := New(Deps{Store: NewPostgres(r.pool), Practice: r.pm, Matters: r.ps.Policy.Matters, Audit: aud, Trust: link,
		Mail: r.mail, Mirror: r.pm, Now: func() time.Time { return r.now }})
	if err != nil {
		t.Fatal(err)
	}
	other.SetProcessors(capture)
	other.SetAutopayStore(r.pool)
	return &dedupeRig{realTrust: r, other: other, matter: m.ID, client: client, cred: capture.creds[0], grant: init.PaymentID,
		module: domain.Principal{Source: domain.SourceModule, ModuleID: dedupeModule}}
}

// occurrence records the module's paid occurrence for an autopay charge on the matter, on
// core s, through the deposit every autopay path records with.
func (r *dedupeRig) occurrence(s *Service, tx string, cents domain.Cents) (Payment, error) {
	ap := InvoiceAutopay{ID: "synthetic-autopay", MatterID: r.matter, ContactID: r.client, Processor: dedupeModule}
	var pay Payment
	err := s.write(context.Background(), domain.SystemPrincipal(), func(t *txn) error {
		var err error
		pay, err = s.autopayDeposit(t, ap, paidCharge{TransactionID: tx, AmountCents: cents, TrustID: r.account, Source: dedupeModule, Method: "card", Charge: "synthetic-charge"})
		return err
	})
	return pay, err
}

// report is the module's createPayment under the grant, on core s, with transaction tx.
func (r *dedupeRig) report(s *Service, tx, status string) (Payment, error) {
	return s.CreateProcessorPayment(context.Background(), r.module, r.cred, PaymentInput{ContactID: r.client, MatterID: r.matter, AmountCents: 400_00,
		Destination: DestTrust, TrustAccountID: r.account, Method: "card", Status: status, ReferenceNumber: tx})
}

// payments counts the payments recorded with tx.
func (r *dedupeRig) payments(t *testing.T, tx string) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(`SELECT count(*) FROM billing_records WHERE kind = 'payment' AND body::jsonb->>'ReferenceNumber' = $1`, tx).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// conflicts counts the payment error log lines that say a grant's report found the
// transaction already recorded as an autopay deposit.
func (r *dedupeRig) conflicts(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(`SELECT count(*) FROM billing_records WHERE kind = 'payment_error_log' AND body LIKE '%PAY-AUTOPAY-ASID%' AND body LIKE '%already recorded that transaction as an autopay trust deposit%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// oneDeposit checks that tx gave one payment and one trust deposit of $400 on the matter.
func (r *dedupeRig) oneDeposit(t *testing.T, tx string, rows int) {
	t.Helper()
	if n := r.payments(t, tx); n != 1 {
		t.Fatalf("payments with the transaction: %d, want one", n)
	}
	if got := r.ledgerRows(); got != rows+1 {
		t.Fatalf("trust ledger rows: %d after %d, want one deposit for one transaction", got, rows)
	}
	if b := r.balance(r.matter, r.client); b != 400_00 {
		t.Fatalf("client trust balance %d, want one $400 deposit", b)
	}
}

// TestProcessorTransactionOccurrenceFirst: the module reports a transaction as an autopay
// occurrence first, then records the same transaction under its grant. The grant's
// report finds the autopay deposit and returns it: no second payment, no second trust
// deposit, and a replay returns the same deposit. Reported as pending, it returns the
// deposit too.
func TestProcessorTransactionOccurrenceFirst(t *testing.T) {
	for _, status := range []string{PayCompleted, PayPending} {
		t.Run(status, func(t *testing.T) {
			r := newDedupeRig(t)
			rows := r.ledgerRows()
			tx := "synthetic-occurrence-first"
			dep, err := r.occurrence(r.svc, tx, 400_00)
			if err != nil {
				t.Fatalf("occurrence: %v", err)
			}
			got, err := r.report(r.svc, tx, status)
			if err != nil || got.ID != dep.ID || got.Status != PayCompleted {
				t.Fatalf("the grant's report: %+v %v; want the autopay deposit %s", got, err, dep.ID)
			}
			r.oneDeposit(t, tx, rows)
			if again, err := r.report(r.other, tx, status); err != nil || again.ID != dep.ID {
				t.Fatalf("a replay: %+v %v", again, err)
			}
			r.oneDeposit(t, tx, rows)
			if _, err := r.svc.payment(r.ctx, r.grant); err == nil {
				t.Fatal("the grant's reserved payment was recorded beside the autopay deposit")
			}
		})
	}
}

// TestProcessorTransactionOccurrenceFirstOtherMoney: the autopay deposit of the transaction
// is for another amount than the grant reports. That isn't the same money: the report is
// refused with 409, nothing is recorded, and the firm log gets PAY-AUTOPAY-ASIDE.
func TestProcessorTransactionOccurrenceFirstOtherMoney(t *testing.T) {
	r := newDedupeRig(t)
	tx := "synthetic-occurrence-first-other"
	if _, err := r.occurrence(r.svc, tx, 300_00); err != nil {
		t.Fatalf("occurrence: %v", err)
	}
	rows := r.ledgerRows()
	_, err := r.report(r.svc, tx, PayCompleted)
	var de *domain.APIError
	if !errors.As(err, &de) || de.Code != domain.CodeConflict {
		t.Fatalf("the grant's report of other money: %v, want a conflict", err)
	}
	if n := r.payments(t, tx); n != 1 || r.ledgerRows() != rows {
		t.Fatalf("after the conflict: %d payments, ledger rows %d after %d", n, r.ledgerRows(), rows)
	}
	if n := r.conflicts(t); n != 1 {
		t.Fatalf("logged conflicts: %d (%v)", n, err)
	}
}

// TestProcessorTransactionGrantFirst: the module records the transaction under its grant
// first, then reports it as an autopay occurrence. The occurrence finds the grant's trust
// deposit by its reference and reuses it: one payment, one trust deposit.
func TestProcessorTransactionGrantFirst(t *testing.T) {
	r := newDedupeRig(t)
	rows := r.ledgerRows()
	tx := "synthetic-grant-first"
	pay, err := r.report(r.svc, tx, PayCompleted)
	if err != nil || pay.ID != r.grant {
		t.Fatalf("the grant's report: %+v %v", pay, err)
	}
	dep, err := r.occurrence(r.svc, tx, 400_00)
	if err != nil || dep.ID != pay.ID {
		t.Fatalf("occurrence: %+v %v; want the grant's payment", dep, err)
	}
	r.oneDeposit(t, tx, rows)
}

// TestProcessorTransactionTwoCoresAtOnce: two core processes take the two reports of one
// transaction at once. The first is inside its write, about to post its trust deposit,
// when the second core's report arrives. The second waits on the lock both paths take on
// the transaction, then finds the first's payment and records nothing more: one payment
// and one trust deposit, whichever report came first.
func TestProcessorTransactionTwoCoresAtOnce(t *testing.T) {
	for _, grantFirst := range []bool{true, false} {
		name := "occurrence_waits"
		if !grantFirst {
			name = "grant_waits"
		}
		t.Run(name, func(t *testing.T) {
			r := newDedupeRig(t)
			rows := r.ledgerRows()
			tx := "synthetic-two-cores-" + name
			type result struct {
				pay Payment
				err error
			}
			done := make(chan result, 1)
			second := func() {
				var res result
				if grantFirst {
					res.pay, res.err = r.occurrence(r.other, tx, 400_00)
				} else {
					res.pay, res.err = r.report(r.other, tx, PayCompleted)
				}
				done <- res
			}
			ran := false
			orig := r.svc.d.Trust
			r.svc.d.Trust = &statusRace{Trust: orig, race: func() {
				ran = true
				go second()
				// Go on once the second core's report has finished, or is waiting on a lock
				// this write holds.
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

			var first Payment
			var err error
			if grantFirst {
				first, err = r.report(r.svc, tx, PayCompleted)
			} else {
				first, err = r.occurrence(r.svc, tx, 400_00)
			}
			res := <-done
			if !ran {
				t.Fatal("the second core's report never ran")
			}
			if err != nil || res.err != nil || res.pay.ID != first.ID {
				t.Fatalf("reports: first %+v %v, second %+v %v; want one payment", first, err, res.pay, res.err)
			}
			r.oneDeposit(t, tx, rows)
		})
	}
}
