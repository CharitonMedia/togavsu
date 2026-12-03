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
