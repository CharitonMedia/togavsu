package billing

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

type paymentFailStore struct {
	Store
	fail bool
}

func (s *paymentFailStore) Put(ctx context.Context, kind, id string, v any) error {
	if s.fail && kind == kindPayment {
		return errors.New("synthetic payment write failure")
	}
	return s.Store.Put(ctx, kind, id, v)
}
func pmsFixture(t *testing.T) (*fx, *fake.LawPay, domain.Principal, domain.ID, domain.ID, *paymentFailStore) {
	st := &paymentFailStore{Store: NewMemory()}
	f := newFxStore(t, st)
	m, contact := f.matter("PMS deposit", "hourly", 0, 0)
	client := f.clientUser(contact)
	restore := overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr", "lawpay.core_trust_account": string(f.account)})
	t.Cleanup(restore)
	g := fake.NewLawPay()
	f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return g }, SigningKey: []byte("synthetic-signing-key"), TrustAccount: func(context.Context, domain.ID) error { return nil }})
	return f, g, client, m.ID, contact, st
}
func pmsInit(t *testing.T, f *fx, p domain.Principal, m domain.ID) PayInit {
	t.Helper()
	v, err := f.svc.InitPortalPay(f.ctx, p, PayRequest{Purpose: "trust_deposit", MatterID: m})
	if err != nil {
		t.Fatal(err)
	}
	return v
}
func countKind(t *testing.T, f *fx, kind string) int {
	t.Helper()
	rows, err := f.st.List(f.ctx, kind)
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}
func TestPMSLawPayTrustSuccessDeclineAndPostChargeFailure(t *testing.T) {
	for _, scenario := range []string{"success", "decline", "database_failure"} {
		t.Run(scenario, func(t *testing.T) {
			f, g, client, m, _, st := pmsFixture(t)
			v := pmsInit(t, f, client, m)
			amount := domain.Cents(12345)
			if scenario == "decline" {
				g.Script("decline")
			}
			st.fail = scenario == "database_failure"
			result, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: v.SessionToken, AmountCents: &amount}, "synthetic browser")
			if g.ChargeCalls != 1 || g.Charges[0].AccountID != "tr" || g.Charges[0].AmountCents != 12345 || g.Charges[0].Reference != "" {
				t.Fatalf("charge %+v", g.Charges)
			}
			if scenario == "success" {
				if err != nil || !result.OK || result.LedgerID.IsZero() {
					t.Fatalf("%+v %v", result, err)
				}
				if countKind(t, f, kindPayment) != 1 || countKind(t, f, "fake_trust") != 1 || countKind(t, f, "payment_error_log") != 0 {
					t.Fatal("deposit was not written exactly once")
				}
			} else {
				var pe *PaymentError
				if !errors.As(err, &pe) {
					t.Fatalf("missing PMS error: %v", err)
				}
				if countKind(t, f, kindPayment) != 0 || countKind(t, f, "fake_trust") != 0 || countKind(t, f, "payment_error_log") != 1 {
					t.Fatal("failed payment left money rows or no diagnostic")
				}
				if scenario == "database_failure" && (pe.TransactionID == "" || !strings.Contains(pe.Message, pe.TransactionID) || pe.Code != "post_charge_write_failed") {
					t.Fatalf("missing charged transaction: %+v", pe)
				}
				if scenario == "decline" && pe.HTTPStatus != 422 {
					t.Fatalf("decline status %d", pe.HTTPStatus)
				}
			}
		})
	}
}
func TestPMSPaySessionIdentityExpiryAndDepositBounds(t *testing.T) {
	f, g, client, m, _, _ := pmsFixture(t)
	init := pmsInit(t, f, client, m)
	_, otherContact := f.matter("Other identity", "hourly", 0, 0)
	other := f.clientUser(otherContact)
	amount := domain.Cents(100)
	if _, err := f.svc.PortalPay(f.ctx, other, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount}, ""); err == nil {
		t.Fatal("identity mismatch charged")
	}
	if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken + "bad", AmountCents: &amount}, ""); err == nil {
		t.Fatal("tampered signature charged")
	}
	for _, n := range []domain.Cents{0, 99, 5000001} {
		if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &n}, ""); err == nil {
			t.Fatalf("out of range %d charged", n)
		}
	}
	if g.ChargeCalls != 0 {
		t.Fatal("invalid payment contacted processor")
	}
	for _, n := range []domain.Cents{100, 5000000} {
		if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &n}, ""); err != nil {
			t.Fatalf("boundary %d: %v", n, err)
		}
	}
	f.now = f.now.Add(31 * time.Minute)
	if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount}, ""); err == nil {
		t.Fatal("expired session charged")
	}
	if _, err := f.svc.InitPortalPay(f.ctx, client, PayRequest{Purpose: "invoice_pay", MatterID: m}); err == nil {
		t.Fatal("direct invoice payment enabled")
	}
}
func TestPMSWebhookLogsEveryPayloadAndNeverPostsTrust(t *testing.T) {
	for _, status := range []string{"COMPLETED", "AUTHORIZED", "SETTLED", "FAILED", "DECLINED", "VOIDED", "pending"} {
		t.Run(status, func(t *testing.T) {
			f, g, _, m, c, _ := pmsFixture(t)
			pay, err := f.svc.buildPayment(f.ctx, f.staff, PaymentInput{ContactID: c, MatterID: m, AmountCents: 100, Destination: DestTrust, TrustAccountID: f.account, Method: "card", Status: PayPending, ReferenceNumber: "known"})
			if err != nil {
				t.Fatal(err)
			}
			pay.Source = BuiltinLawPay
			if err := f.st.Put(f.ctx, kindPayment, string(pay.ID), pay); err != nil {
				t.Fatal(err)
			}
			body := []byte(`{"transaction_id":"known","status":"` + status + `","extra":"preserve me"}`)
			f.svc.LawPayWebhook(f.ctx, body)
			f.svc.LawPayWebhook(f.ctx, body)
			f.svc.LawPayWebhook(f.ctx, []byte(`{"id":"unknown-refund","type":"REFUND","status":"COMPLETED"}`))
			f.svc.LawPayWebhook(f.ctx, []byte(`not-json`))
			if countKind(t, f, "lawpay_webhook_log") != 4 || countKind(t, f, kindPayment) != 1 || countKind(t, f, "fake_trust") != 0 || g.Calls() != 0 {
				t.Fatal("webhook caused external or ledger effects")
			}
			got, err := f.svc.Payment(f.ctx, f.staff, pay.ID)
			if err != nil {
				t.Fatal(err)
			}
			want := PayCompleted
			if status == "pending" {
				want = PayPending
			}
			if status == "FAILED" || status == "DECLINED" || status == "VOIDED" {
				want = PayFailed
			}
			if got.Status != want || got.WebhookPayload != string(body) {
				t.Fatalf("status/payload %+v", got)
			}
			if _, err = f.svc.UpdatePaymentStatus(f.ctx, f.admin, pay.ID, PayCompleted); err == nil {
				t.Fatal("generic endpoint changed LawPay status")
			}
		})
	}
}
func TestPMSOperatingFeeIsServerAuthoritative(t *testing.T) {
	f, g, _, _, _, _ := pmsFixture(t)
	restore := overrideSettings(f.svc, settingOverride{"lawpay.consult_fee_cents": "19123", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr"})
	defer restore()
	if _, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "emergency_consultation"); err != nil {
		t.Fatal(err)
	}
	if g.Charges[0].AccountID != "op" || g.Charges[0].AmountCents != 19123 || g.Charges[1].AmountCents != 50000 {
		t.Fatalf("fees %+v", g.Charges)
	}
	if _, err := f.svc.CreateOperatingCharge(f.ctx, f.accountant, fake.CardToken, "standard_consultation"); err == nil {
		t.Fatal("accountant charged")
	}
	if countKind(t, f, kindPayment) != 0 || countKind(t, f, "fake_trust") != 0 {
		t.Fatal("operating charge rebuilt module conversion")
	}
}

func TestPMSProcessorModuleOverrideUsesExistingGrant(t *testing.T) {
	f, g, client, m, contact, _ := pmsFixture(t)
	capture := &grantCapture{}
	f.svc.SetProcessors(capture)
	restore := overrideSettings(f.svc, settingOverride{"payments.processor": "alternate-pay", "lawpay.core_trust_account": string(f.account)})
	defer restore()
	if err := f.svc.ValidatePaymentProcessor(f.ctx, "alternate-pay"); err != nil {
		t.Fatal(err)
	}
	init, err := f.svc.InitPortalPay(f.ctx, client, PayRequest{Purpose: "trust_deposit", MatterID: m, AmountCents: 1000})
	if err != nil || init.Processor != "alternate-pay" || init.SessionToken != "" || len(capture.creds) != 1 || g.Calls() != 0 {
		t.Fatalf("module init %+v %v", init, err)
	}
	row, err := f.svc.CreateProcessorPayment(f.ctx, domain.Principal{Source: domain.SourceModule, ModuleID: "alternate-pay"}, capture.creds[0], PaymentInput{ContactID: contact, MatterID: m, AmountCents: 1000, Destination: DestTrust, TrustAccountID: f.account, Method: "card", Status: PayCompleted, ReferenceNumber: "module-charge"})
	if err != nil || row.Source != "alternate-pay" || countKind(t, f, kindPayment) != 1 || countKind(t, f, "fake_trust") != 1 {
		t.Fatalf("module posting %+v %v", row, err)
	}
}

func TestGenericPaymentRejectsReservedLawPaySource(t *testing.T) {
	f, _, _, m, c, _ := pmsFixture(t)
	for _, source := range []string{"lawpay", "LAWPAY", " LaWpAy\t\n", "\u2003lawpay\u00a0"} {
		_, err := f.svc.CreatePayment(f.ctx, f.staff, PaymentInput{ContactID: c, MatterID: m, AmountCents: 100, Destination: DestOperating, Method: "card", Source: source})
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeValidation {
			t.Fatalf("source %q: %v", source, err)
		}
	}
	if countKind(t, f, kindPayment) != 0 {
		t.Fatal("reserved source created a payment")
	}
}
