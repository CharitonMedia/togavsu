package billing

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

func TestLawPayIntentExpiryAndLiveWall(t *testing.T) {
	f := newFx(t)
	m, contact := f.matter("Synthetic LawPay estate", "hourly", 0, 0)
	restore := overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr", "lawpay.core_trust_account": string(f.account)})
	defer restore()
	gateway := fake.NewLawPay()
	f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }})

	in := PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, AmountCents: 1000, Destination: DestOperating}
	row, err := f.svc.CreatePayIntent(f.ctx, f.staff, in)
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(31 * time.Minute)
	expired, err := f.svc.SubmitPayIntent(f.ctx, f.staff, row.ID, fake.CardToken)
	if err != nil || expired.State != "expired" || gateway.ChargeCalls != 0 {
		t.Fatalf("expiry %+v %v calls=%d", expired, err, gateway.ChargeCalls)
	}
	// A staff member cannot read another client's intent after a matter wall excludes them.
	row, err = f.svc.CreatePayIntent(f.ctx, f.staff, in)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.ps.SetWall(f.ctx, f.admin, m.ID, []domain.ID{f.attorney.UserID}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SubmitPayIntent(f.ctx, f.staff, row.ID, fake.CardToken); err == nil {
		t.Fatal("live wall bypassed")
	}
	if gateway.ChargeCalls != 0 {
		t.Fatal("walled submit charged")
	}
	if _, err := f.svc.CreatePayIntent(f.ctx, f.accountant, in); err == nil {
		t.Fatal("accountant charge allowed")
	}

}

func TestLawPayWebhookRefundCandidates(t *testing.T) {
	ids, refund := lawPayCandidates(map[string]any{"event": "REFUND.COMPLETED", "charge_id": "charge", "data": map[string]any{"transaction_id": "refund"}})
	if !refund || !strings.Contains(strings.Join(ids, ","), "refund") {
		t.Fatalf("candidates %v refund=%v", ids, refund)
	}
}

func TestLawPayNoGoRefundProposalReplaysOnce(t *testing.T) {
	f := newFx(t)
	m, contact := f.matter("Synthetic no-go estate", "hourly", 0, 0)
	restore := overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr"})
	defer restore()
	gateway := fake.NewLawPay()
	alerts := 0
	f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }, NoGoDecisions: func(context.Context) ([]NoGoPaymentDecision, error) {
		return []NoGoPaymentDecision{{ID: tid(900), MatterID: m.ID}}, nil
	}, Alert: func(context.Context, LawPayException) error { alerts++; return nil }})
	c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, AmountCents: 17500, Destination: DestOperating})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := f.svc.SweepLawPay(f.ctx); err != nil {
			t.Fatal(err)
		}
	}
	es, err := f.svc.LawPayExceptions(f.ctx, f.attorney)
	if err != nil || len(es) != 1 || es[0].Kind != "refund_proposed" || alerts != 1 {
		t.Fatalf("proposals %+v alerts=%d err=%v", es, alerts, err)
	}
	ref, err := f.svc.IssueProposedLawPayRefund(f.ctx, f.attorney, es[0].ID)
	if err != nil || ref.AmountCents != 17500 || ref.Status != RefundCompleted {
		t.Fatalf("refund %+v %v", ref, err)
	}
	if _, err := f.svc.IssueProposedLawPayRefund(f.ctx, f.attorney, es[0].ID); err == nil {
		t.Fatal("resolved proposal issued again")
	}
	if gateway.RefundCalls != 1 {
		t.Fatal("duplicate no-go refund")
	}
}

type mismatchedLawPay struct{ *fake.LawPay }

func (f mismatchedLawPay) Charge(ctx context.Context, in adapters.ChargeRequest) (adapters.Transaction, error) {
	tx, err := f.LawPay.Charge(ctx, in)
	tx.AmountCents++
	return tx, err
}
func TestLawPayMismatchedChargeCannotPostOnSweep(t *testing.T) {
	f := newFx(t)
	m, contact := f.matter("Synthetic mismatch estate", "hourly", 0, 0)
	restore := overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr"})
	defer restore()
	gateway := mismatchedLawPay{fake.NewLawPay()}
	f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }})
	c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, AmountCents: 1000, Destination: DestOperating})
	if err != nil {
		t.Fatal(err)
	}
	c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken)
	if err != nil || c.State != "verification_failed" {
		t.Fatalf("mismatch %+v %v", c, err)
	}
	if err := f.svc.SweepLawPay(f.ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Payment(f.ctx, f.admin, c.PaymentID); err == nil {
		t.Fatal("mismatched charge posted")
	}
	es, err := f.svc.LawPayExceptions(f.ctx, f.attorney)
	if err != nil || len(es) != 1 || es[0].Kind != "amount_mismatch" {
		t.Fatalf("exceptions %+v %v", es, err)
	}
}

func TestLawPayRefundCompletionNeedsProviderConfirmation(t *testing.T) {
	f := newFx(t)
	m, contact := f.matter("Synthetic uncertain refund", "hourly", 0, 0)
	restore := overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr"})
	defer restore()
	gateway := fake.NewLawPay()
	f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }})
	c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, AmountCents: 1000, Destination: DestOperating})
	if err != nil {
		t.Fatal(err)
	}
	c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken)
	if err != nil {
		t.Fatal(err)
	}
	gateway.Script("network")
	if _, err := f.svc.CreatePaymentRefund(f.ctx, f.attorney, c.PaymentID, RefundInput{AmountCents: 500, Reason: "Synthetic refund"}); err == nil {
		t.Fatal("unconfirmed refund reported success")
	}
	rs, err := f.svc.ListPaymentRefunds(f.ctx, f.attorney, c.PaymentID)
	if err != nil || len(rs) != 1 {
		t.Fatalf("refunds %+v %v", rs, err)
	}
	if _, err := f.svc.UpdatePaymentRefundStatus(f.ctx, f.attorney, c.PaymentID, rs[0].ID, RefundCompleted, ""); err == nil {
		t.Fatal("unverified refund posted through generic status endpoint")
	}
	pay, err := f.svc.Payment(f.ctx, f.attorney, c.PaymentID)
	if err != nil || pay.RefundedCents != 0 {
		t.Fatalf("unverified refund changed payment %+v %v", pay, err)
	}
}

// Every ambiguous state is recovered by a read, never by issuing another refund.
func TestLawPaySweepStaleRefunds(t *testing.T) {
	for _, state := range []string{"refunding", "uncertain", "unverified"} {
		for _, status := range []string{"COMPLETED", "FAILED", "PENDING", "missing_id", "read_error"} {
			t.Run(state+"/"+status, func(t *testing.T) {
				f := newFx(t)
				m, contact := f.matter("Synthetic stale refund", "hourly", 0, 0)
				restore := overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr", "lawpay.retry_limit": "2", "lawpay.reconcile_interval_minutes": "5"})
				defer restore()
				gateway := fake.NewLawPay()
				alerts := 0
				f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }, Alert: func(context.Context, LawPayException) error { alerts++; return nil }})
				c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, AmountCents: 1000, Destination: DestOperating})
				if err != nil {
					t.Fatal(err)
				}
				c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken)
				if err != nil {
					t.Fatal(err)
				}
				ref, err := f.svc.createPaymentRefund(f.ctx, f.attorney, c.PaymentID, RefundInput{AmountCents: 500, Reason: "Synthetic recovery", Status: RefundPending})
				if err != nil {
					t.Fatal(err)
				}
				tx := gateway.DashboardRefund(c.TransactionID, 500)
				gateway.Settle(tx.ID, status)
				r := lawPayRefund{ID: ref.ID, PaymentID: c.PaymentID, MatterID: m.ID, Actor: f.attorney.UserID, ChargeID: c.TransactionID, Destination: DestOperating, TransactionID: tx.ID, AmountCents: 500, State: state}
				if status == "missing_id" {
					r.TransactionID = ""
				}
				if err := f.svc.saveLawPayRefund(f.ctx, r); err != nil {
					t.Fatal(err)
				}
				// A newly ambiguous refund must not alert before the configured window.
				if status == "read_error" {
					gateway.Script("read_network", "read_network")
				}
				if err := f.svc.SweepLawPay(f.ctx); err != nil {
					t.Fatal(err)
				}
				if alerts != 0 {
					t.Fatal("alert before retry window")
				}
				f.now = f.now.Add(10 * time.Minute)
				for i := 0; i < 3; i++ {
					if status == "read_error" {
						gateway.Script("read_network", "read_network")
					}
					if err := f.svc.SweepLawPay(f.ctx); err != nil {
						t.Fatal(err)
					}
				}
				got, err := f.svc.refund(f.ctx, ref.ID)
				if err != nil {
					t.Fatal(err)
				}
				pay, err := f.svc.Payment(f.ctx, f.admin, c.PaymentID)
				if err != nil {
					t.Fatal(err)
				}
				es, err := f.svc.LawPayExceptions(f.ctx, f.admin)
				if err != nil {
					t.Fatal(err)
				}
				switch status {
				case "COMPLETED":
					if got.Status != RefundCompleted || got.ReferenceNumber != tx.ID || pay.RefundedCents != 500 || len(es) != 0 {
						t.Fatalf("confirmed: refund=%+v payment=%+v exceptions=%+v", got, pay, es)
					}
				case "FAILED":
					if got.Status != RefundFailed || pay.RefundedCents != 0 || len(es) != 0 {
						t.Fatalf("failed: refund=%+v payment=%+v exceptions=%+v", got, pay, es)
					}
				default:
					if got.Status != RefundPending || pay.RefundedCents != 0 || len(es) != 1 || es[0].Kind != "refund_unconfirmed" || alerts != 1 {
						t.Fatalf("unknown: refund=%+v exceptions=%+v alerts=%d", got, es, alerts)
					}
					if err := f.svc.ResolveLawPayException(f.ctx, f.admin, es[0].ID, "Processor investigation recorded"); err != nil {
						t.Fatal(err)
					}
					if err := f.svc.SweepLawPay(f.ctx); err != nil {
						t.Fatal(err)
					}
					es, err = f.svc.LawPayExceptions(f.ctx, f.admin)
					if err != nil || len(es) != 1 || es[0].Status != "resolved" || alerts != 1 {
						t.Fatalf("resolved exception duplicated: %+v %v", es, err)
					}
				}
				if gateway.RefundCalls != 0 {
					t.Fatal("sweep issued a processor refund")
				}
			})
		}
	}
}

func TestLawPaySweepRefundRejectsUnboundConfirmation(t *testing.T) {
	for _, mismatch := range []string{"id", "type", "account", "charge", "amount"} {
		t.Run(mismatch, func(t *testing.T) {
			f := newFx(t)
			m, contact := f.matter("Synthetic refund mismatch", "hourly", 0, 0)
			restore := overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr"})
			defer restore()
			gateway := fake.NewLawPay()
			f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }})
			c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, AmountCents: 1000, Destination: DestOperating})
			if err != nil {
				t.Fatal(err)
			}
			c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken)
			if err != nil {
				t.Fatal(err)
			}
			ref, err := f.svc.createPaymentRefund(f.ctx, f.attorney, c.PaymentID, RefundInput{AmountCents: 500, Reason: "Synthetic recovery", Status: RefundPending})
			if err != nil {
				t.Fatal(err)
			}
			tx := gateway.DashboardRefund(c.TransactionID, 500)
			gateway.Update(tx.ID, func(tx *adapters.Transaction) {
				switch mismatch {
				case "id":
					tx.ID = "another-refund"
				case "type":
					tx.Type = "CHARGE"
				case "account":
					tx.AccountID = "other"
				case "charge":
					tx.ChargeID = "other"
				case "amount":
					tx.AmountCents++
				}
			})
			r := lawPayRefund{ID: ref.ID, PaymentID: c.PaymentID, MatterID: m.ID, Actor: f.attorney.UserID, ChargeID: c.TransactionID, Destination: DestOperating, TransactionID: tx.ID, AmountCents: 500, State: "unverified"}
			if err := f.svc.saveLawPayRefund(f.ctx, r); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err := f.svc.SweepLawPay(f.ctx); err != nil {
					t.Fatal(err)
				}
			}
			got, err := f.svc.refund(f.ctx, ref.ID)
			if err != nil || got.Status != RefundPending {
				t.Fatalf("unbound refund posted: %+v %v", got, err)
			}
			pay, err := f.svc.Payment(f.ctx, f.admin, c.PaymentID)
			if err != nil || pay.RefundedCents != 0 {
				t.Fatalf("unbound refund changed payment: %+v %v", pay, err)
			}
			es, err := f.svc.LawPayExceptions(f.ctx, f.admin)
			if err != nil || len(es) != 1 || es[0].Kind != "amount_mismatch" {
				t.Fatalf("exceptions: %+v %v", es, err)
			}
		})
	}
}
