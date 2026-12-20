package billing

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// statusRace runs race once, just before the first trust posting it forwards, inside the
// billing transaction that completes the payment.
type statusRace struct {
	Trust
	race func()
}

func (r *statusRace) Post(ctx context.Context, p domain.Principal, in TrustPosting) (TrustPosted, error) {
	if r.race != nil {
		race := r.race
		r.race = nil
		race()
	}
	return r.Trust.Post(ctx, p, in)
}

// lockWaiters counts the sessions on the test database waiting for a lock.
func lockWaiters(t *testing.T, pool *sql.DB) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestProcessorStatusTwoCoresPostTrustOnce: during an update two core processes run on one
// database, and each takes a processor's completed callback for the same pending trust
// payment. The first core is inside its write, about to post the trust deposit, when the
// second core's callback arrives. The second waits on the initialization's row lock, then
// finds the payment completed and changes nothing, so the trust ledger gets one deposit.
func TestProcessorStatusTwoCoresPostTrustOnce(t *testing.T) {
	r := realTrustFx(t)
	capture := &grantCapture{}
	r.svc.SetProcessors(capture)
	m, client := r.matter("Two cores deposit", billingHourly, 0, 250_00)
	if _, err := r.svc.InitiateProcessorPayment(r.ctx, r.attorney, ProcessorInput{ProcessorModuleID: "alternate-pay", ContactID: client, MatterID: m.ID,
		AmountCents: 400_00, Destination: DestTrust, TrustAccountID: r.account}); err != nil || len(capture.creds) != 1 {
		t.Fatalf("initiate: %v", err)
	}
	module := domain.Principal{Source: domain.SourceModule, ModuleID: "alternate-pay"}
	cred := capture.creds[0]
	pay, err := r.svc.CreateProcessorPayment(r.ctx, module, cred, PaymentInput{ContactID: client, MatterID: m.ID, AmountCents: 400_00,
		Destination: DestTrust, TrustAccountID: r.account, Method: "card", Status: PayPending, ReferenceNumber: "two-cores-charge"})
	if err != nil || pay.Status != PayPending {
		t.Fatalf("pending payment %+v %v", pay, err)
	}
	rows := r.ledgerRows()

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

	type result struct {
		pay Payment
		err error
	}
	done := make(chan result, 1)
	ran := false
	orig := r.svc.d.Trust
	r.svc.d.Trust = &statusRace{Trust: orig, race: func() {
		ran = true
		go func() {
			p, err := other.UpdateProcessorPaymentStatus(context.Background(), module, cred, pay.ID, PayCompleted)
			done <- result{p, err}
		}()
		// Go on once the second core's callback has finished, or is waiting on a lock this
		// write holds.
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

	first, firstErr := r.svc.UpdateProcessorPaymentStatus(r.ctx, module, cred, pay.ID, PayCompleted)
	second := <-done
	if !ran {
		t.Fatal("the second core's callback never ran")
	}
	if r.ledgerRows() != rows+1 {
		t.Fatalf("trust ledger rows: %d after %d, want one deposit for one payment (first %v, second %v)", r.ledgerRows(), rows, firstErr, second.err)
	}
	if firstErr != nil || second.err != nil || first.Status != PayCompleted || second.pay.Status != PayCompleted || second.pay.TrustEntryID != first.TrustEntryID {
		t.Fatalf("callbacks: first %+v %v, second %+v %v", first, firstErr, second.pay, second.err)
	}
	if got, err := r.svc.payment(r.ctx, pay.ID); err != nil || got.Status != PayCompleted || got.TrustEntryID != first.TrustEntryID {
		t.Fatalf("stored payment %+v %v", got, err)
	}
	if r.balance(m.ID, client) != 400_00 {
		t.Fatalf("client trust balance %d, want one deposit", r.balance(m.ID, client))
	}
}
