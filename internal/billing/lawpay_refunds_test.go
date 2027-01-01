package billing

import (
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// A consultation fee is never charged to an account LawPay marks as trust, doesn't list,
// or won't answer about.
func TestConsultFeeNeverReachesATrustAccount(t *testing.T) {
	for _, c := range []struct {
		name     string
		accounts []adapters.Account
		refuse   bool
		says     string
	}{
		{"trust", []adapters.Account{{ID: "op", Trust: true}}, false, "is a trust account"},
		{"not listed", []adapters.Account{{ID: "other"}}, false, "doesn't list"},
		{"no answer", nil, true, "didn't confirm"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, g, _, _, _, _ := pmsFixture(t)
			g.SetAccounts(c.accounts...)
			if c.refuse {
				g.RefuseNext("Accounts", &adapters.LawPayError{HTTPStatus: 500})
			}
			_, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation")
			var refused *PaymentError
			if !errors.As(err, &refused) || refused.Code != "operating_account_unconfirmed" || !strings.Contains(refused.Message, c.says) || g.ChargeCalls != 0 {
				t.Fatalf("%v, %d charges", err, g.ChargeCalls)
			}
			// Fixed in LawPay or on the Payments tab, the next charge goes through.
			g.SetAccounts(adapters.Account{ID: "op"})
			if _, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation"); err != nil || g.Charges[0].AccountID != "op" {
				t.Fatalf("%v %+v", err, g.Charges)
			}
		})
	}
	f, g, _, _, _, _ := pmsFixture(t)
	for range 3 {
		if _, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation"); err != nil {
			t.Fatal(err)
		}
	}
	if g.AccountCalls != 1 {
		t.Fatalf("asked LawPay about a confirmed account %d times", g.AccountCalls)
	}
}

// consultPaid is a consultation fee charged through LawPay and recorded on a matter.
func consultPaid(t *testing.T) (*fx, *fake.LawPay, Payment) {
	t.Helper()
	f, g, _, matter, contact, _ := pmsFixture(t)
	tx, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation")
	if err != nil {
		t.Fatal(err)
	}
	res, err := f.svc.RecordConsultPayment(f.ctx, f.staff, contact, matter, "standard_consultation", tx)
	if err != nil {
		t.Fatal(err)
	}
	pay, err := f.svc.Payment(f.ctx, f.staff, res.PaymentID)
	if err != nil || pay.ReferenceNumber != tx.ID {
		t.Fatalf("%+v %v", pay, err)
	}
	return f, g, pay
}

func (f *fx) refundedPay(t *testing.T, id domain.ID) (Payment, []Refund) {
	t.Helper()
	pay, err := f.svc.Payment(f.ctx, f.staff, id)
	if err != nil {
		t.Fatal(err)
	}
	refunds, err := f.svc.ListPaymentRefunds(f.ctx, f.staff, id)
	if err != nil {
		t.Fatal(err)
	}
	return pay, refunds
}

// Money given back in LawPay's console shows on the payment: from LawPay's notice, whose
// own words record nothing, or from the button.
func TestLawPayConsoleRefundShowsOnThePayment(t *testing.T) {
	f, g, pay := consultPaid(t)
	entries := countKind(t, f, "trust_entry")
	notice := func(body string) {
		t.Helper()
		f.svc.NudgeRefunds(f.ctx, []byte(body))
	}
	// An ordinary notice reads nothing from LawPay.
	for _, body := range []string{`{"data":{"id":"` + pay.ReferenceNumber + `","status":"COMPLETED","amount_refunded":0}}`, `not-json`} {
		if notice(body); g.ReadCalls != 0 {
			t.Fatalf("%s made Togavsu read LawPay", body)
		}
	}
	// A notice that claims a refund LawPay doesn't have changes nothing.
	notice(`{"type":"transaction.completed","data":{"id":"rf_forged","type":"REFUND","charge_id":"` + pay.ReferenceNumber + `","amount":17500,"status":"COMPLETED"}}`)
	if now, refunds := f.refundedPay(t, pay.ID); now.RefundedCents != 0 || len(refunds) != 0 {
		t.Fatalf("a notice alone recorded a refund: %+v", refunds)
	}
	part, err := g.Refund(f.ctx, pay.ReferenceNumber, 5000)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"type":"transaction.completed","data":{"id":"` + part.ID + `","type":"REFUND","charge_id":"` + pay.ReferenceNumber + `"}}`
	notice(body)
	notice(body)
	now, refunds := f.refundedPay(t, pay.ID)
	if now.RefundedCents != 5000 || now.RefundState != RefundPartial || now.Status != PayCompleted || len(refunds) != 1 || refunds[0].Reason != LawPayRefundReason || refunds[0].Source != BuiltinLawPay {
		t.Fatalf("%+v %+v", now, refunds)
	}
	if _, err := g.Refund(f.ctx, pay.ReferenceNumber, 12500); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if now, err = f.svc.CheckLawPayRefund(f.ctx, f.staff, pay.ID); err != nil || now.RefundedCents != 17500 || now.RefundState != RefundFull {
			t.Fatalf("%+v %v", now, err)
		}
	}
	if _, refunds = f.refundedPay(t, pay.ID); len(refunds) != 2 {
		t.Fatalf("%d refunds", len(refunds))
	}
	// A No-Go doesn't refund it a second time.
	again, err := f.svc.NoGoConsultPayment(f.ctx, pay.MatterID)
	if err != nil || again.TransactionID != "" || !strings.Contains(again.SkipReason, "already refunded") {
		t.Fatalf("%+v %v", again, err)
	}
	if countKind(t, f, "trust_entry") != entries {
		t.Fatal("an operating refund wrote to trust")
	}
}

func TestLawPayRefundCheckRefusals(t *testing.T) {
	f, g, pay := consultPaid(t)
	client := f.clientUser(pay.ContactID)
	if _, err := f.svc.CheckLawPayRefund(f.ctx, client, pay.ID); err == nil {
		t.Fatal("a client checked a refund")
	}
	g.Script("read_network")
	if _, err := f.svc.CheckLawPayRefund(f.ctx, f.staff, pay.ID); err == nil || !strings.Contains(err.Error(), "nothing changed") {
		t.Fatalf("%v", err)
	}
	// Voided the same day, before it settled: all of it went back.
	g.Void(pay.ReferenceNumber)
	if now, err := f.svc.CheckLawPayRefund(f.ctx, f.staff, pay.ID); err != nil || now.RefundState != RefundFull {
		t.Fatalf("%+v %v", now, err)
	}
	// A trust deposit's refund is the trust ledger's to record.
	v := pmsInit(t, f, client, pay.MatterID)
	amount := domain.Cents(9000)
	dep, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: v.SessionToken, AmountCents: &amount})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Refund(f.ctx, dep.TransactionID, 9000); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CheckLawPayRefund(f.ctx, f.staff, dep.PaymentID); err == nil || !strings.Contains(err.Error(), "trust ledger") {
		t.Fatalf("%v", err)
	}
	f.svc.NudgeRefunds(f.ctx, []byte(`{"data":{"id":"`+dep.TransactionID+`","amount_refunded":9000}}`))
	if now, _ := f.refundedPay(t, dep.PaymentID); now.RefundedCents != 0 {
		t.Fatal("a notice changed a trust deposit")
	}
}
