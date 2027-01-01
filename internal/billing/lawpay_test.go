package billing

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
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
	restore := overrideSettings(f.svc, settingOverride{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "17500", "lawpay.emergency_fee_cents": "50000", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr", "lawpay.core_trust_account": string(f.account)})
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
			result, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: v.SessionToken, AmountCents: &amount})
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
	if _, err := f.svc.PortalPay(f.ctx, other, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount}); err == nil {
		t.Fatal("identity mismatch charged")
	}
	if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken + "bad", AmountCents: &amount}); err == nil {
		t.Fatal("tampered signature charged")
	}
	for _, n := range []domain.Cents{0, 99, 5000001} {
		if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &n}); err == nil {
			t.Fatalf("out of range %d charged", n)
		}
	}
	if g.ChargeCalls != 0 {
		t.Fatal("invalid payment contacted processor")
	}
	for _, n := range []domain.Cents{100, 5000000} {
		if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &n}); err != nil {
			t.Fatalf("boundary %d: %v", n, err)
		}
	}
	f.now = f.now.Add(31 * time.Minute)
	if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount}); err == nil {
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
			body := []byte(`{"transaction_id":"known","status":"` + status + `","card_number":"4111111111111111","token":"synthetic-token","extra":"drop me"}`)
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
			if got.Status != want || got.WebhookPayload != webhookReceipt("known", "unknown", status) {
				t.Fatalf("status/payload %+v", got)
			}
			logs, err := f.st.List(f.ctx, "lawpay_webhook_log")
			if err != nil || len(logs) != 4 {
				t.Fatalf("webhook log: %d %v", len(logs), err)
			}
			for _, row := range logs {
				for _, secret := range []string{"4111111111111111", "synthetic-token", "drop me", "not-json"} {
					if strings.Contains(string(row), secret) {
						t.Fatalf("webhook log stored %q: %s", secret, row)
					}
				}
			}
			if _, err = f.svc.UpdatePaymentStatus(f.ctx, f.admin, pay.ID, PayCompleted); err == nil {
				t.Fatal("generic endpoint changed LawPay status")
			}
		})
	}
}
func TestPMSOperatingFeeIsServerAuthoritative(t *testing.T) {
	f, g, _, _, _, _ := pmsFixture(t)
	restore := overrideSettings(f.svc, settingOverride{"lawpay.consult_fee_enabled": "true", "lawpay.emergency_fee_cents": "50000", "lawpay.consult_fee_cents": "19100", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr"})
	defer restore()
	if _, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "standard_consultation"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "emergency_consultation"); err != nil {
		t.Fatal(err)
	}
	if g.Charges[0].AccountID != "op" || g.Charges[0].AmountCents != 19100 || g.Charges[1].AmountCents != 50000 {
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
	if err != nil || init.Processor != "alternate-pay" || init.SessionToken != "" || len(capture.creds) != 0 || g.Calls() != 0 {
		t.Fatalf("module init %+v %v", init, err)
	}
	_, err = f.svc.InitiateProcessorPayment(f.ctx, client, ProcessorInput{ProcessorModuleID: "alternate-pay", ContactID: contact, MatterID: m, AmountCents: 1000, Destination: DestTrust, TrustAccountID: f.account})
	if err != nil || len(capture.creds) != 1 {
		t.Fatalf("processor route: %v", err)
	}
	delegated := client
	delegated.Source = domain.SourceModule
	delegated.ModuleID = "alternate-pay"
	if _, err := f.svc.CreateProcessorPayment(f.ctx, delegated, capture.creds[0], PaymentInput{ContactID: contact, MatterID: m, AmountCents: 1000, Destination: DestTrust, TrustAccountID: f.account, Method: "card", Status: PayCompleted, ReferenceNumber: "module-charge"}); err == nil {
		t.Fatal("client context used processor grant on generic create")
	}
	if _, err := f.svc.UpdateProcessorPaymentStatus(f.ctx, delegated, capture.creds[0], "", PayCompleted); err == nil {
		t.Fatal("client context used processor grant on generic status")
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

func TestLawPaySettingsDriveLimitsFeesAndSessionLength(t *testing.T) {
	f, g, client, m, _, _ := pmsFixture(t)
	reg := f.svc.d.Settings
	for key, value := range map[string]string{"lawpay.min_deposit_cents": "250", "lawpay.max_deposit_cents": "800", "lawpay.consult_fee_cents": "21200", "lawpay.emergency_fee_cents": "65400", "lawpay.pay_session_minutes": "2"} {
		if _, err := reg.Set(f.ctx, key, value, f.admin); err != nil {
			t.Fatal(err)
		}
	}
	init := pmsInit(t, f, client, m)
	for _, amount := range []domain.Cents{249, 801} {
		if _, err := f.svc.InitPortalPay(f.ctx, client, PayRequest{Purpose: "trust_deposit", MatterID: m, AmountCents: amount}); err == nil {
			t.Fatal("init accepted outside settings")
		}
		if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount}); err == nil {
			t.Fatal("charge accepted outside settings")
		}
	}
	v, err := f.svc.MatterPayability(f.ctx, client, m)
	if err != nil || v.Minimum != 250 {
		t.Fatalf("payability %+v %v", v, err)
	}
	for _, amount := range []domain.Cents{250, 800} {
		pay, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount})
		if err != nil || pay.AmountCents != amount || g.Charges[len(g.Charges)-1].AmountCents != int64(amount) {
			t.Fatalf("trust deposit with changed fees: %+v %v, charges=%+v", pay, err, g.Charges)
		}
	}
	for _, fee := range []string{"standard_consultation", "emergency_consultation"} {
		if _, err := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, fee); err != nil {
			t.Fatal(err)
		}
	}
	if g.Charges[2].AmountCents != 21200 || g.Charges[3].AmountCents != 65400 {
		t.Fatalf("fees %+v", g.Charges)
	}
	f.now = f.now.Add(3 * time.Minute)
	amount := domain.Cents(250)
	if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount}); err == nil {
		t.Fatal("session outlived configured length")
	}
	if _, err := reg.Set(f.ctx, "lawpay.pay_session_minutes", "4", f.admin); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount}); err != nil {
		t.Fatal("setting did not apply on next request", err)
	}
}

func TestLawPayTerminalWebhookPaymentsAreUntouched(t *testing.T) {
	for _, status := range []string{PayCompleted, PayFailed, PayReversed} {
		t.Run(status, func(t *testing.T) {
			f, g, _, m, c, _ := pmsFixture(t)
			pay, err := f.svc.buildPayment(f.ctx, f.staff, PaymentInput{ContactID: c, MatterID: m, AmountCents: 100, Destination: DestOperating, Method: "card", Status: PayCompleted, ReferenceNumber: "terminal"})
			if err != nil {
				t.Fatal(err)
			}
			pay.Source = BuiltinLawPay
			pay.Status = status
			pay.WebhookPayload = "previous"
			if err := f.st.Put(f.ctx, kindPayment, string(pay.ID), pay); err != nil {
				t.Fatal(err)
			}
			before, _ := json.Marshal(pay)
			for _, reported := range []string{"COMPLETED", "FAILED", "PENDING"} {
				f.svc.LawPayWebhook(f.ctx, []byte(`{"id":"terminal","status":"`+reported+`"}`))
			}
			got, err := f.svc.Payment(f.ctx, f.staff, pay.ID)
			after, _ := json.Marshal(got)
			if err != nil || string(after) != string(before) {
				t.Fatalf("terminal row changed: %s => %s %v", before, after, err)
			}
			if countKind(t, f, "lawpay_webhook_log") != 3 || countKind(t, f, "fake_trust") != 0 || g.Calls() != 0 {
				t.Fatal("webhook side effects")
			}
		})
	}
}

func TestLawPayMissedChargeEmailRecipientsAndContent(t *testing.T) {
	for _, dest := range []string{DestTrust, DestOperating} {
		t.Run(dest, func(t *testing.T) {
			f, g, client, m, c, st := pmsFixture(t)
			adminRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
			staffRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleStaff})
			attorneyRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAttorney})
			f.svc.lawpay.Users = func(context.Context) ([]domain.User, error) {
				return []domain.User{
					{Active: true, Meta: domain.Meta{ID: f.admin.UserID}, Email: "admin@example.test", Roles: adminRoles},
					{Active: true, Meta: domain.Meta{ID: f.attorney.UserID}, Email: "attorney@example.test", Roles: attorneyRoles},
					{Active: true, Meta: domain.Meta{ID: f.id()}, Email: "admin2@example.test", Roles: adminRoles},
					{Active: true, Meta: domain.Meta{ID: f.staff.UserID}, Email: "staff@example.test", Roles: staffRoles},
				}, nil
			}
			if _, err := f.svc.d.Settings.Set(f.ctx, "lawpay.missed_charge_email_extra", "extra@example.test; admin@example.test", f.admin); err != nil {
				t.Fatal(err)
			}
			st.fail = true
			var err error
			if dest == DestTrust {
				init := pmsInit(t, f, client, m)
				amount := domain.Cents(12345)
				_, err = f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: init.SessionToken, AmountCents: &amount})
			} else {
				tx, e := f.svc.CreateOperatingCharge(f.ctx, f.staff, fake.CardToken, "emergency_consultation")
				if e != nil {
					t.Fatal(e)
				}
				_, err = f.svc.RecordConsultPayment(f.ctx, f.staff, c, m, "emergency_consultation", tx)
			}
			var pe *PaymentError
			if !errors.As(err, &pe) || pe.TransactionID == "" || !strings.Contains(pe.Message, "contact the firm") {
				t.Fatalf("charged failure %v", err)
			}
			if len(f.mail.sent) != 2 || !reflect.DeepEqual(f.mail.sent[1].To, []string{"extra@example.test"}) {
				t.Fatalf("sent %+v", f.mail.sent)
			}
			msg := f.mail.sent[0]
			want := []string{"admin2@example.test", "admin@example.test", "attorney@example.test"}
			sort.Strings(msg.To)
			if !reflect.DeepEqual(msg.To, want) {
				t.Fatalf("recipients %v", msg.To)
			}
			for _, part := range []string{"Cora Client", string(c), "PMS deposit", string(m), dest, pe.TransactionID, f.now.UTC().Format(domain.ShownTime)} {
				if !strings.Contains(msg.Text, part) {
					t.Fatalf("missing %q in %s", part, msg.Text)
				}
			}
			amount := "$123.45"
			if dest == DestOperating {
				amount = "$500.00"
			}
			if !strings.Contains(msg.Text, amount) || g.ChargeCalls != 1 || countKind(t, f, kindPayment) != 0 || countKind(t, f, "fake_trust") != 0 || countKind(t, f, "payment_error_log") != 1 {
				t.Fatal("email content or post-charge behavior", msg.Text)
			}
		})
	}
}

func TestNoGoSelectsLatestCompletedPaymentOverall(t *testing.T) {
	for _, scenario := range []string{"trust", "other_fee", "manual", "cash", "pro_bono", "standard_consultation", "emergency_consultation", "pending"} {
		t.Run(scenario, func(t *testing.T) {
			f, g, _, m, c, _ := pmsFixture(t)
			tx, err := g.Charge(f.ctx, adapters.ChargeRequest{TokenID: fake.CardToken, AccountID: "op", AmountCents: 17500})
			if err != nil {
				t.Fatal(err)
			}
			old, err := f.svc.buildPayment(f.ctx, f.staff, PaymentInput{ContactID: c, MatterID: m, AmountCents: 17500, Destination: DestOperating, Method: "card", FeeType: "standard_consultation", Status: PayCompleted, ReferenceNumber: tx.ID})
			if err != nil {
				t.Fatal(err)
			}
			old.Source = BuiltinLawPay
			if err = f.st.Put(f.ctx, kindPayment, string(old.ID), old); err != nil {
				t.Fatal(err)
			}
			newest := old
			newest.ID = f.id()
			newest.CreatedAt = old.CreatedAt.Add(time.Minute)
			newtx, err := g.Charge(f.ctx, adapters.ChargeRequest{TokenID: fake.CardToken, AccountID: "op", AmountCents: 17500})
			if err != nil {
				t.Fatal(err)
			}
			newest.ReferenceNumber = newtx.ID
			switch scenario {
			case "trust":
				newest.Destination = DestTrust
			case "other_fee":
				newest.FeeType = "other"
			case "manual":
				newest.Source = "manual"
			case "cash":
				newest.Method = "cash"
			case "pro_bono":
				newest.IsProBono = true
			case "standard_consultation", "emergency_consultation":
				newest.FeeType = scenario
			case "pending":
				newest.Status = PayPending
			}
			if err = f.st.Put(f.ctx, kindPayment, string(newest.ID), newest); err != nil {
				t.Fatal(err)
			}
			got, err := f.svc.NoGoConsultPayment(f.ctx, m)
			want := newest.ID
			eligible := scenario == "standard_consultation" || scenario == "emergency_consultation" || scenario == "pending"
			if scenario == "pending" {
				want = old.ID
			}
			if err != nil || got == nil || got.ID != want || (got.TransactionID != "") != eligible || (!eligible && got.SkipReason == "") {
				t.Fatalf("selected %+v %v", got, err)
			}
			if eligible {
				if _, err := f.svc.RefundNoGoConsult(f.ctx, *got); err != nil {
					t.Fatal(err)
				}
				row, err := f.svc.Payment(f.ctx, f.staff, want)
				if err != nil || row.Status != PayReversed || row.ReverseReason != "Conflict No-Go refund" || row.RefundConfirmationID == "" {
					t.Fatalf("refund %+v %v", row, err)
				}
			}
		})
	}
}

func TestPortalPayRejectsSignedInvoicePurpose(t *testing.T) {
	f, g, client, m, contact, _ := pmsFixture(t)
	token, err := f.svc.signPaySession(PaySession{ContactID: contact, MatterID: m, Destination: DestTrust, Purpose: "invoice_pay", AmountCents: 100, IssuedAt: f.now})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.svc.PortalPay(f.ctx, client, PayInput{TokenID: fake.CardToken, SessionToken: token})
	var paymentError *PaymentError
	if !errors.As(err, &paymentError) || paymentError.HTTPStatus != 422 || g.ChargeCalls != 0 {
		t.Fatalf("signed invoice session: %v, calls %d", err, g.ChargeCalls)
	}
}

// TestPaymentClientErrorCode: a pay page's known codes are kept; anything else, such as a
// typed number, a token or text, is stored as "other".
func TestPaymentClientErrorCode(t *testing.T) {
	for in, want := range map[string]string{
		"PAY-101": "PAY-101", "PAY-104": "PAY-104", "PAY-105": "PAY-105", "PAY-INIT": "PAY-INIT",
		"": "other", "PAY-UNKNOWN": "other", "pay-104": "other", "4242818175753939": "other", fake.CardToken: "other",
		"PAY-104 Invalid card 4242818175753939": "other",
	} {
		if got := paymentClientErrorCode(in); got != want {
			t.Errorf("paymentClientErrorCode(%q) = %q; want %q", in, got, want)
		}
	}
}

// The matter's assigned staff member gets its payment notices with the lead attorney:
// only an active person at the firm.
func TestAssignedStaffGetsPaymentNotices(t *testing.T) {
	f, _, _, mid, _, _ := pmsFixture(t)
	m, err := f.svc.d.Practice.Matter(f.ctx, mid)
	if err != nil {
		t.Fatal(err)
	}
	staff := []domain.Role{domain.RoleStaff}
	if f.svc.assignedStaffGets(m, f.staff.UserID, staff, true) {
		t.Fatal("no one is assigned, yet staff gets the notice")
	}
	m.AssignedStaffID = f.staff.UserID
	if !f.svc.assignedStaffGets(m, f.staff.UserID, staff, true) {
		t.Fatal("the assigned staff member doesn't get the notice")
	}
	if f.svc.assignedStaffGets(m, f.staff.UserID, staff, false) {
		t.Fatal("an inactive assignee gets the notice")
	}
	if f.svc.assignedStaffGets(m, f.staff.UserID, []domain.Role{domain.RoleAccountant}, true) {
		t.Fatal("an accountant assignee gets the notice")
	}
	if f.svc.assignedStaffGets(m, f.attorney.UserID, []domain.Role{domain.RoleAttorney}, true) {
		t.Fatal("a person who isn't the assignee is picked")
	}

}

func TestMissedChargeEmailReachesTheAssignedStaff(t *testing.T) {
	f, _, _, mid, c, _ := pmsFixture(t)
	adminRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	staffRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleStaff})
	other := f.id()
	f.svc.lawpay.Users = func(context.Context) ([]domain.User, error) {
		return []domain.User{
			{Meta: domain.Meta{ID: f.admin.UserID}, Email: "admin@example.test", Roles: adminRoles, Active: true},
			{Meta: domain.Meta{ID: f.staff.UserID}, Email: "staff@example.test", Roles: staffRoles, Active: true},
			{Meta: domain.Meta{ID: other}, Email: "other-staff@example.test", Roles: staffRoles, Active: true},
		}, nil
	}
	assigned := f.staff.UserID
	if _, err := f.ps.PatchMatter(f.ctx, f.admin, mid, practice.MatterPatch{AssignedStaffIDs: []domain.ID{assigned}}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.missedChargeEmail(f.ctx, c, mid, 12345, DestOperating, "synthetic-tx"); err != nil {
		t.Fatal(err)
	}
	if len(f.mail.sent) != 1 {
		t.Fatalf("sent %d", len(f.mail.sent))
	}
	got := f.mail.sent[0].To
	sort.Strings(got)
	if want := []string{"admin@example.test", "staff@example.test"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("recipients %v", got)
	}
}

func TestPlanNoticesReachTheAssignedStaff(t *testing.T) {
	f, _, _, mid, _, _ := pmsFixture(t)
	adminRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAdmin})
	staffRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleStaff})
	f.svc.lawpay.Users = func(context.Context) ([]domain.User, error) {
		return []domain.User{
			{Meta: domain.Meta{ID: f.admin.UserID}, Email: "admin@example.test", Roles: adminRoles, Active: true},
			{Meta: domain.Meta{ID: f.staff.UserID}, Email: "staff@example.test", Roles: staffRoles, Active: true},
			{Meta: domain.Meta{ID: f.id()}, Email: "other-staff@example.test", Roles: staffRoles, Active: true},
		}, nil
	}
	assigned := f.staff.UserID
	if _, err := f.ps.PatchMatter(f.ctx, f.admin, mid, practice.MatterPatch{AssignedStaffIDs: []domain.ID{assigned}}); err != nil {
		t.Fatal(err)
	}
	to, _ := f.svc.planStaff(f.ctx, mid, settings.PlanNotifyAttorney)
	if !reflect.DeepEqual(to, []string{"staff@example.test"}) {
		t.Fatalf("attorney-side plan notices go to %v", to)
	}
}

func TestAutopayFirmNoticesReachAssignedStaff(t *testing.T) {
	f, _, _, matter, _, _ := pmsFixture(t)
	attorney, assigned := f.attorney.UserID, f.staff.UserID
	if _, err := f.ps.PatchMatter(f.ctx, f.admin, matter, practice.MatterPatch{
		ResponsibleAttorneyID: &attorney, AssignedStaffIDs: []domain.ID{assigned},
	}); err != nil {
		t.Fatal(err)
	}
	attorneyRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAttorney})
	staffRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleStaff})
	accountantRoles, _ := domain.MarshalRoles([]domain.Role{domain.RoleAccountant})
	for _, tc := range []struct {
		name   string
		active bool
		roles  string
		want   []string
	}{
		{"active assigned staff", true, staffRoles, []string{"lawyer@example.test", "staff@example.test"}},
		{"inactive assigned staff", false, staffRoles, []string{"lawyer@example.test"}},
		{"assigned accountant", true, accountantRoles, []string{"lawyer@example.test"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.svc.lawpay.Users = func(context.Context) ([]domain.User, error) {
				return []domain.User{
					{Meta: domain.Meta{ID: attorney}, Email: "lawyer@example.test", Roles: attorneyRoles, Active: true},
					{Meta: domain.Meta{ID: assigned}, Email: "staff@example.test", Roles: tc.roles, Active: tc.active},
					{Meta: domain.Meta{ID: f.id()}, Email: "other@example.test", Roles: staffRoles, Active: true},
				}, nil
			}
			invoice := Invoice{MatterID: matter, Number: "SYN-1", BalanceDueCents: 500}
			enrollment := InvoiceAutopay{MatterID: matter, CapCents: 100}
			for name, send := range map[string]func(){
				"over limit": func() { f.svc.overLimitEmail(f.ctx, enrollment, invoice) },
				"failed payment": func() {
					f.svc.failedEmail(f.ctx, enrollment, invoice, AutopayCharge{AmountCents: 500})
				},
			} {
				f.mail.sent = nil
				send()
				var got []string
				for _, mail := range f.mail.sent {
					got = append(got, mail.To...)
				}
				sort.Strings(got)
				if !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("%s: recipients %v, want %v", name, got, tc.want)
				}
			}
		})
	}
}

// LawPay's notice has an id of its own beside the transaction it is about.
func TestLawPayNoticeNamesItsTransaction(t *testing.T) {
	for _, c := range []struct{ name, body, id, status string }{
		{"notice around a transaction", `{"id":"notice-1","type":"transaction.voided","data":{"id":"charge-1","status":"VOIDED"}}`, "charge-1", "VOIDED"},
		{"the transaction itself", `{"id":"charge-2","status":"AUTHORIZED"}`, "charge-2", "AUTHORIZED"},
		{"neither", `{"type":"ping"}`, "unknown", ""},
	} {
		var body map[string]any
		if err := json.Unmarshal([]byte(c.body), &body); err != nil {
			t.Fatal(err)
		}
		if id, _, status := webhookFields(body); id != c.id || status != c.status {
			t.Errorf("%s: read %q %q", c.name, id, status)
		}
	}
}
