package billing

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// depositSettings sets LawPay up as pmsFixture does, with changes.
func depositSettings(t *testing.T, f *fx, changes settingOverride) {
	t.Helper()
	all := settingOverride{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "17500", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr", "lawpay.core_trust_account": string(f.account)}
	maps.Copy(all, changes)
	t.Cleanup(overrideSettings(f.svc, all))
}

// A trust deposit is never charged to an account LawPay doesn't mark as trust, doesn't
// list, or won't answer about. The client reads plain words; the reason is for staff.
func TestTrustDepositNeverReachesAnOperatingAccount(t *testing.T) {
	for _, c := range []struct {
		name     string
		accounts []adapters.Account
		refuse   bool
		says     string
	}{
		{"operating", []adapters.Account{{ID: "tr"}}, false, "isn't a trust account"},
		{"not listed", []adapters.Account{{ID: "other", Trust: true}}, false, "doesn't list"},
		{"no answer", nil, true, "didn't confirm"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, g, client, m, _, st := pmsFixture(t)
			// A session from before the account was changed can't get round the check.
			v := pmsInit(t, f, client, m)
			f.svc.accountsSeen.Clear()
			g.SetAccounts(c.accounts...)
			amount := domain.Cents(12345)
			off := func(err error) {
				t.Helper()
				var refused *PaymentError
				if !errors.As(err, &refused) || refused.Code != "deposits_off" || refused.Message != DepositsOff || g.ChargeCalls != 0 {
					t.Fatalf("%v, %d charges", err, g.ChargeCalls)
				}
			}
			if c.refuse {
				g.RefuseNext("Accounts", &adapters.LawPayError{HTTPStatus: 500})
			}
			_, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: v.SessionToken, AmountCents: &amount})
			off(err)
			if c.refuse {
				g.RefuseNext("Accounts", &adapters.LawPayError{HTTPStatus: 500})
			}
			_, err = f.svc.InitPortalPay(f.ctx, client, PayRequest{Purpose: "trust_deposit", MatterID: m})
			off(err)
			rows, err := st.List(f.ctx, "payment_error_log")
			if err != nil || len(rows) != 2 || !strings.Contains(string(rows[0]), c.says) || !strings.Contains(string(rows[0]), "PAY-DEPOSITS-OFF") {
				t.Fatalf("%v %s", err, rows)
			}
			// Fixed in LawPay or on the Payments tab, the same session's deposit goes through.
			g.SetAccounts(adapters.Account{ID: "tr", Trust: true})
			if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: v.SessionToken, AmountCents: &amount}); err != nil || g.Charges[0].AccountID != "tr" {
				t.Fatalf("%v %+v", err, g.Charges)
			}
		})
	}
	// Each account is confirmed for its own kind: one id under both settings is refused once.
	f, g, client, m, _, _ := pmsFixture(t)
	depositSettings(t, f, settingOverride{"lawpay.operating_account": "tr"})
	if _, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation"); err == nil {
		t.Fatal("charged a fee to the trust account")
	}
	pmsInit(t, f, client, m)
	if _, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation"); err == nil || g.ChargeCalls != 0 {
		t.Fatal("charged a fee to the trust account once it was confirmed as trust")
	}
}

// Trust boxes left empty read as words a client can use, and as a reason for staff.
func TestDepositsNotSetUpReadPlainlyToAClient(t *testing.T) {
	f, _, client, m, _, _ := pmsFixture(t)
	depositSettings(t, f, settingOverride{"lawpay.trust_account": ""})
	_, err := f.svc.InitPortalPay(f.ctx, client, PayRequest{Purpose: "trust_deposit", MatterID: m})
	if err == nil || err.Error() != DepositsOff {
		t.Fatal(err)
	}
	page, err := f.svc.DepositPage(f.ctx, client, m, "")
	if err != nil || page.Off != DepositsOff {
		t.Fatalf("%+v %v", page, err)
	}
}

// An invoice opens the deposit at its balance; the money is an ordinary trust deposit.
func TestInvoiceOpensTheDepositAtItsBalance(t *testing.T) {
	f, g, client, m, _, _ := pmsFixture(t)
	f.expense(m, 25000, 0)
	inv := f.sent(m)
	page, err := f.svc.DepositPage(f.ctx, client, m, inv.ID)
	if err != nil || page.Off != "" || page.CardOnly || page.InvoiceNumber != inv.Number {
		t.Fatalf("%+v %v", page, err)
	}
	v, err := f.svc.InitPortalPay(f.ctx, client, PayRequest{Purpose: "trust_deposit", MatterID: m, InvoiceID: inv.ID, AmountCents: 5})
	if err != nil || v.AmountCents != inv.BalanceDueCents {
		t.Fatalf("%+v %v, balance %d", v, err, inv.BalanceDueCents)
	}
	res, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: v.SessionToken})
	if err != nil || res.LedgerID.IsZero() || g.Charges[0].AccountID != "tr" || g.Charges[0].AmountCents != int64(inv.BalanceDueCents) {
		t.Fatalf("%+v %v %+v", res, err, g.Charges)
	}
	if now, err := f.svc.Invoice(f.ctx, f.staff, inv.ID); err != nil || now.BalanceDueCents != inv.BalanceDueCents {
		t.Fatalf("a deposit paid the invoice by itself: %+v %v", now, err)
	}
	// Another matter's invoice, and one nothing is due on, don't open a payment.
	other, _ := f.matter("Another matter", "hourly", 0, 0)
	f.expense(other.ID, 25000, 0)
	if _, err := f.svc.InitPortalPay(f.ctx, client, PayRequest{Purpose: "trust_deposit", MatterID: m, InvoiceID: f.sent(other.ID).ID}); err == nil {
		t.Fatal("opened with another matter's invoice")
	}
	if _, err := f.svc.VoidInvoice(f.ctx, f.admin, inv.ID, "made in error"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.InitPortalPay(f.ctx, client, PayRequest{Purpose: "trust_deposit", MatterID: m, InvoiceID: inv.ID}); err == nil {
		t.Fatal("opened with a void invoice")
	}
}
