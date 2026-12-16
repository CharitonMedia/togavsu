package billing

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// isConflict reports whether err is the core's 409 conflict answer.
func isConflict(err error) bool {
	var de *domain.APIError
	return errors.As(err, &de) && de.Code == domain.CodeConflict
}

// grantPayments counts the payments bound to processor initializations.
func (r *dedupeRig) grantPayments(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(`SELECT count(*) FROM invoice_autopay_grant_payments`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestProcessorGrantReusedDepositTakesNoSecondPayment: the module reports a transaction
// as an autopay occurrence, then records the same transaction under its grant, which
// reuses the autopay deposit and binds it as the grant's one payment. A second report
// under the same grant with another transaction, on the other core, is a second payment:
// it is refused with 409 and records nothing, no payment and no trust deposit. A repeat
// of the first transaction, completed or pending, still returns the reused deposit.
func TestProcessorGrantReusedDepositTakesNoSecondPayment(t *testing.T) {
	r := newDedupeRig(t)
	rows := r.ledgerRows()
	tx, other := "synthetic-bound-first", "synthetic-bound-second"
	dep, err := r.occurrence(r.svc, tx, 400_00)
	if err != nil {
		t.Fatalf("occurrence: %v", err)
	}
	if got, err := r.report(r.svc, tx, PayCompleted); err != nil || got.ID != dep.ID {
		t.Fatalf("the grant's report: %+v %v; want the autopay deposit %s", got, err, dep.ID)
	}
	_, err = r.report(r.other, other, PayCompleted)
	if !isConflict(err) {
		t.Fatalf("a second payment under the grant: %v, want a conflict", err)
	}
	if n := r.payments(t, other); n != 0 {
		t.Fatalf("the refused report recorded %d payments", n)
	}
	r.oneDeposit(t, tx, rows)
	if _, err := r.svc.payment(r.ctx, r.grant); err == nil {
		t.Fatal("the grant's reserved payment was recorded beside the reused deposit")
	}
	for _, status := range []string{PayCompleted, PayPending} {
		if again, err := r.report(r.other, tx, status); err != nil || again.ID != dep.ID {
			t.Fatalf("a %s repeat of the reused transaction: %+v %v; want the deposit %s", status, again, err, dep.ID)
		}
	}
	r.oneDeposit(t, tx, rows)
	if n := r.grantPayments(t); n != 1 {
		t.Fatalf("grant payments bound: %d, want one", n)
	}
}

// TestProcessorGrantTwoCoresOnePayment: two core processes take two reports under one
// grant at once, each with another transaction. Exactly one records; the other is refused
// with 409. In reuse_first the autopay deposit of the first transaction is being reused
// (its transaction lock held while the grant's lock is taken) when the second report
// arrives on the other core and waits on the grant; in post_first the grant's own payment
// is about to post its trust deposit when the reuse arrives. Either way the grant records
// one payment and the ledger gets no deposit for the refused report.
func TestProcessorGrantTwoCoresOnePayment(t *testing.T) {
	type result struct {
		pay Payment
		err error
	}
	wait := func(t *testing.T, r *dedupeRig, n int) {
		t.Helper()
		for lockWaiters(t, r.pool) < n {
			time.Sleep(2 * time.Millisecond)
		}
	}

	t.Run("reuse_first", func(t *testing.T) {
		r := newDedupeRig(t)
		tx, other := "synthetic-race-reuse", "synthetic-race-other"
		dep, err := r.occurrence(r.svc, tx, 400_00)
		if err != nil {
			t.Fatalf("occurrence: %v", err)
		}
		rows := r.ledgerRows()
		// Hold the transaction's lock, so the reuse stops inside its write with the grant's
		// lock taken.
		hold, err := r.pool.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = hold.Rollback() }()
		if _, err := hold.Exec(`SELECT pg_advisory_xact_lock(hashtext($1))`, "autopay-deposit:"+dedupeModule+":"+tx); err != nil {
			t.Fatal(err)
		}
		first, second := make(chan result, 1), make(chan result, 1)
		go func() {
			var res result
			res.pay, res.err = r.report(r.svc, tx, PayCompleted)
			first <- res
		}()
		wait(t, r, 1)
		go func() {
			var res result
			res.pay, res.err = r.report(r.other, other, PayCompleted)
			second <- res
		}()
		wait(t, r, 2)
		if err := hold.Commit(); err != nil {
			t.Fatal(err)
		}
		a, b := <-first, <-second
		if a.err != nil || a.pay.ID != dep.ID {
			t.Fatalf("the reuse: %+v %v; want the deposit %s", a.pay, a.err, dep.ID)
		}
		if !isConflict(b.err) {
			t.Fatalf("the report that waited: %+v %v; want a conflict", b.pay, b.err)
		}
		if n := r.payments(t, other); n != 0 || r.ledgerRows() != rows {
			t.Fatalf("the refused report recorded %d payments, ledger rows %d after %d", n, r.ledgerRows(), rows)
		}
		if n := r.grantPayments(t); n != 1 {
			t.Fatalf("grant payments bound: %d, want one", n)
		}
	})

	t.Run("post_first", func(t *testing.T) {
		r := newDedupeRig(t)
		tx, other := "synthetic-race-deposit", "synthetic-race-post"
		dep, err := r.occurrence(r.svc, tx, 400_00)
		if err != nil {
			t.Fatalf("occurrence: %v", err)
		}
		rows := r.ledgerRows()
		done := make(chan result, 1)
		ran := false
		orig := r.svc.d.Trust
		r.svc.d.Trust = &statusRace{Trust: orig, race: func() {
			ran = true
			go func() {
				var res result
				res.pay, res.err = r.report(r.other, tx, PayCompleted)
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
		posted, err := r.report(r.svc, other, PayCompleted)
		res := <-done
		if !ran {
			t.Fatal("the second core's report never ran")
		}
		if err != nil || posted.ID != r.grant {
			t.Fatalf("the grant's own payment: %+v %v", posted, err)
		}
		if !isConflict(res.err) || res.pay.ID == dep.ID {
			t.Fatalf("the reuse that waited: %+v %v; want a conflict", res.pay, res.err)
		}
		if r.payments(t, other) != 1 || r.payments(t, tx) != 1 || r.ledgerRows() != rows+1 {
			t.Fatalf("after the race: ledger rows %d after %d, want the grant's one deposit", r.ledgerRows(), rows)
		}
		if n := r.grantPayments(t); n != 1 {
			t.Fatalf("grant payments bound: %d, want one", n)
		}
	})
}

// TestProcessorTwoGrantsOneDeposit: an autopay deposit one grant reused is that grant's
// payment. A second grant on the matter reporting the same transaction can't take it as
// its payment too: it is refused with 409 and records nothing.
func TestProcessorTwoGrantsOneDeposit(t *testing.T) {
	r := newDedupeRig(t)
	capture := &grantCapture{}
	r.svc.SetProcessors(capture)
	init, err := r.svc.InitiateProcessorPayment(r.ctx, r.attorney, ProcessorInput{ProcessorModuleID: dedupeModule, ContactID: r.client, MatterID: r.matter,
		AmountCents: 400_00, Destination: DestTrust, TrustAccountID: r.account})
	if err != nil || len(capture.creds) != 1 {
		t.Fatalf("second grant: %v", err)
	}
	tx := "synthetic-two-grants"
	dep, err := r.occurrence(r.svc, tx, 400_00)
	if err != nil {
		t.Fatalf("occurrence: %v", err)
	}
	rows := r.ledgerRows()
	if got, err := r.report(r.svc, tx, PayCompleted); err != nil || got.ID != dep.ID {
		t.Fatalf("the first grant's report: %+v %v", got, err)
	}
	_, err = r.other.CreateProcessorPayment(context.Background(), r.module, capture.creds[0], PaymentInput{ContactID: r.client, MatterID: r.matter, AmountCents: 400_00,
		Destination: DestTrust, TrustAccountID: r.account, Method: "card", Status: PayCompleted, ReferenceNumber: tx})
	if !isConflict(err) {
		t.Fatalf("the second grant's report of the same deposit: %v, want a conflict", err)
	}
	if _, err := r.svc.payment(r.ctx, init.PaymentID); err == nil {
		t.Fatal("the second grant recorded a payment")
	}
	if r.payments(t, tx) != 1 || r.ledgerRows() != rows || r.grantPayments(t) != 1 {
		t.Fatalf("after the refusal: ledger rows %d after %d, %d grant payments", r.ledgerRows(), rows, r.grantPayments(t))
	}
}
