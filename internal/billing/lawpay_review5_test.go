package billing

import (
	"context"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

func TestLawPayCompletedVerificationIsBounded(t *testing.T) {
	f := newFx(t)
	m, contact := f.matter("Synthetic bounded reconciliation", "hourly", 0, 0)
	defer overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr"})()
	gateway := fake.NewLawPay()
	f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }})
	create := func() PayIntent {
		c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, Destination: DestOperating, AmountCents: 1000})
		if err != nil {
			t.Fatal(err)
		}
		c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	old := create()
	if err := f.svc.SweepLawPay(f.ctx); err != nil {
		t.Fatal(err)
	}
	old, err := f.svc.payIntent(f.ctx, old.ID)
	if err != nil || old.CompletedVerifiedAt == nil {
		t.Fatalf("verification marker missing: %+v %v", old, err)
	}
	f.now = f.now.Add(365 * 24 * time.Hour)
	before := gateway.ReadCalls
	if err := f.svc.SweepLawPay(f.ctx); err != nil {
		t.Fatal(err)
	}
	if gateway.ReadCalls != before {
		t.Fatal("verified historical charge was read again")
	}
	create()
	if err := f.svc.SweepLawPay(f.ctx); err != nil {
		t.Fatal(err)
	}
	if gateway.ReadCalls != before+1 {
		t.Fatal("new completed charge was not verified")
	}
	// The persisted marker survives a service restart; live webhook checks still run.
	f.newService(f.aud)
	defer overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr"})()
	f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }})
	before = gateway.ReadCalls
	if err := f.svc.SweepLawPay(f.ctx); err != nil {
		t.Fatal(err)
	}
	if gateway.ReadCalls != before {
		t.Fatal("restart re-read verified completed charges")
	}
}

type noReferenceGateway struct{ base *fake.LawPay }

func (g noReferenceGateway) Charge(c context.Context, r adapters.ChargeRequest) (adapters.Transaction, error) {
	return g.base.Charge(c, r)
}
func (g noReferenceGateway) Refund(c context.Context, id string, n int64) (adapters.Transaction, error) {
	return g.base.Refund(c, id, n)
}
func (g noReferenceGateway) Transaction(c context.Context, id string) (adapters.Transaction, error) {
	return g.base.Transaction(c, id)
}

func TestLawPayInterruptedRecoveryChecksAuthorization(t *testing.T) {
	for _, mismatch := range []string{"amount", "account", "reference", "contact", "unavailable", "unsupported"} {
		t.Run(mismatch, func(t *testing.T) {
			f := newFx(t)
			m, contact := f.matter("Synthetic interrupted authorization", "hourly", 0, 0)
			defer overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr"})()
			gateway := fake.NewLawPay()
			f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }})
			c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, Destination: DestOperating, AmountCents: 1000})
			if err != nil {
				t.Fatal(err)
			}
			gateway.Script("network")
			c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := gateway.Charge(f.ctx, adapters.ChargeRequest{Reference: string(c.ID), AccountID: "op", AmountCents: 1000, TokenID: fake.CardToken})
			if err != nil {
				t.Fatal(err)
			}
			gateway.Update(tx.ID, func(tx *adapters.Transaction) {
				switch mismatch {
				case "amount":
					tx.AmountCents++
				case "account":
					tx.AccountID = "other"
				case "reference":
					tx.Reference = "other"
				}
			})
			if mismatch == "reference" {
				c.TransactionID = tx.ID
				if err := f.svc.savePay(f.ctx, f.admin, c); err != nil {
					t.Fatal(err)
				}
			}
			if mismatch == "contact" {
				c.ContactID = domain.ID("another-contact")
				if err := f.svc.savePay(f.ctx, f.admin, c); err != nil {
					t.Fatal(err)
				}
			}
			if mismatch == "unavailable" {
				gateway.Script("read_network")
			}
			if mismatch == "unsupported" {
				f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return noReferenceGateway{gateway} }})
			}
			f.now = f.now.Add(time.Hour)
			if err := f.svc.SweepLawPay(f.ctx); err != nil {
				t.Fatal(err)
			}
			got, err := f.svc.payIntent(f.ctx, c.ID)
			if err != nil || got.State != "uncertain" {
				t.Fatalf("unsafe recovery: %+v %v", got, err)
			}
			if _, err := f.svc.payment(f.ctx, c.PaymentID); err == nil {
				t.Fatal("unverified payment posted")
			}
		})
	}
}

func TestLawPayReopenKeepsInvoiceLink(t *testing.T) {
	f := newFx(t)
	m, contact := f.matter("Synthetic trust invoice recovery", "hourly", 0, 0)
	f.logTime(f.staff, m.ID, "2026-06-01", 10, nil)
	inv := f.sent(m.ID)
	defer overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr", "lawpay.core_trust_account": string(f.account)})()
	gateway := fake.NewLawPay()
	f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }, TrustAccount: func(context.Context, domain.ID) error { return nil }})
	c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, InvoiceID: inv.ID, Destination: DestTrust, AmountCents: inv.BalanceDueCents})
	if err != nil {
		t.Fatal(err)
	}
	c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken)
	if err != nil || c.State != "recorded_completed" {
		t.Fatalf("trust payment: %+v %v", c, err)
	}
	if v, err := f.svc.InvoicePayability(f.ctx, f.admin, inv.ID); err != nil || v.Payable {
		t.Fatalf("trust funding not held: %+v %v", v, err)
	}
	if err := f.svc.ReopenOnlinePayment(f.ctx, f.admin, inv.ID); err != nil {
		t.Fatal(err)
	}
	c, err = f.svc.PayIntent(f.ctx, f.admin, c.ID)
	if err != nil || c.InvoiceID != inv.ID || !c.OnlineReopened {
		t.Fatalf("reopen erased invoice: %+v %v", c, err)
	}
	if v, err := f.svc.InvoicePayability(f.ctx, f.admin, inv.ID); err != nil || !v.Payable {
		t.Fatalf("invoice not reopened: %+v %v", v, err)
	}
}
