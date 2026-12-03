package core

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func paymentFormResponse(t *testing.T, c *client, method, path string, values url.Values) (int, http.Header, string) {
	t.Helper()
	if values == nil {
		values = url.Values{}
	}
	values.Set("csrf", c.csrf)
	req, err := http.NewRequest(method, c.base+path, strings.NewReader(values.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
	res, err := c.http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(raw)
}

func TestLawPayPaymentPageSecurityHeaders(t *testing.T) {
	x, _ := lawPayFixture(t)
	matter, contact := x.matter("Synthetic browser payment", "browser@example.test", nil)
	cliKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Synthetic Payer", "browser@example.test", domain.ID(contact), domain.RoleClient)
	cli := wrapClient(cliKit)
	x.admin.must(201, "POST", "/api/v1/trust-replenishment-requests", map[string]any{"matter_id": matter, "client_id": contact, "amount_requested_cents": 5000, "message": "Synthetic deposit"})
	// A path and query in the configured SDK address must grant only its exact origin.
	x.admin.must(200, "PATCH", "/api/v1/settings/lawpay.hosted_fields_url", map[string]any{"value": "https://fields.example.test:8443/sdk/fields.js?version=1"})
	expected := strings.Replace(help.CSP, "script-src 'self'", "script-src 'self' https://fields.example.test:8443", 1) + "; frame-src 'self' https://fields.example.test:8443"
	check := func(c *client, method, path string, values url.Values) string {
		t.Helper()
		code, headers, body := paymentFormResponse(t, c, method, path, values)
		if code != 200 {
			t.Fatalf("%s %s: %d %s", method, path, code, body)
		}
		if got := headers.Get("Content-Security-Policy"); got != expected {
			t.Fatalf("%s %s CSP: %q", method, path, got)
		}
		if headers.Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("%s %s missing nosniff", method, path)
		}
		return body
	}
	check(x.staff, "GET", "/billing/take-payment", nil)
	body := check(x.staff, "POST", "/billing/take-payment", url.Values{"matter_id": {matter}, "contact_id": {contact}, "amount": {"10.00"}, "destination": {"operating"}})
	if !strings.Contains(body, `id="pay-form"`) {
		t.Fatal("staff hosted fields missing")
	}
	var staffIntent string
	if err := x.app.Pool.QueryRow(`SELECT id FROM core.billing_records WHERE kind='lawpay_intent'`).Scan(&staffIntent); err != nil {
		t.Fatal(err)
	}
	check(x.staff, "POST", "/billing/take-payment/submit", url.Values{"intent_id": {staffIntent}, "token": {fake.CardToken}})
	check(cli, "GET", "/portal/pay?purpose=trust_deposit&matter_id="+matter, nil)
	body = check(cli, "POST", "/portal/pay", url.Values{"purpose": {"trust_deposit"}, "matter_id": {matter}, "amount": {"50.00"}})
	if !strings.Contains(body, "I authorize") || !strings.Contains(body, `id="pay-form"`) {
		t.Fatal("client ACH authorization missing")
	}
	var clientIntent string
	if err := x.app.Pool.QueryRow(`SELECT id FROM core.billing_records WHERE kind='lawpay_intent' AND id<>$1`, staffIntent).Scan(&clientIntent); err != nil {
		t.Fatal(err)
	}
	check(cli, "POST", "/portal/pay/submit", url.Values{"intent_id": {clientIntent}, "token": {fake.BankToken}})
	// Settings apply on the next request; unrelated staff pages retain the shell policy.
	x.admin.must(200, "PATCH", "/api/v1/settings/lawpay.hosted_fields_url", map[string]any{"value": "https://other-fields.example.test/fields.js"})
	expected = strings.Replace(help.CSP, "script-src 'self'", "script-src 'self' https://other-fields.example.test", 1) + "; frame-src 'self' https://other-fields.example.test"
	check(x.staff, "GET", "/billing/take-payment", nil)
	code, headers, _ := paymentFormResponse(t, x.staff, "GET", "/billing/payments", nil)
	if code != 200 || headers.Get("Content-Security-Policy") != help.CSP {
		t.Fatal("payment CSP widened another page")
	}
	x.admin.must(200, "PATCH", "/api/v1/settings/lawpay.hosted_fields_url", map[string]any{"value": "https://*.example.test/fields.js"})
	code, headers, _ = paymentFormResponse(t, x.staff, "GET", "/billing/take-payment", nil)
	if code != 400 || strings.Contains(headers.Get("Content-Security-Policy"), "*") {
		t.Fatal("wildcard setting widened payment CSP")
	}
}

// Exercise the form handler with a real authenticated caller, independently of
// core's additional rule that /admin routes reject all bearer traffic.
func paymentActionWithBearer(t *testing.T, x *ext, c *client, values url.Values) (int, string) {
	t.Helper()
	caller, err := x.app.Identity.Authenticate(context.Background(), identity.Presented{Bearer: c.bearer, Write: true})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/admin/payments/reconciliation", strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(context.WithValue(req.Context(), callerKey{}, &callerMemo{done: true, c: caller}))
	rec := httptest.NewRecorder()
	x.app.paymentReconciliationPost(rec, req)
	return rec.Code, rec.Body.String()
}

func TestLawPayReconciliationActionScopes(t *testing.T) {
	x, gateway := lawPayFixture(t)
	matter, contact := x.matter("Synthetic scoped refund", "scoped@example.test", nil)
	charge := lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "trust", 1000), fake.CardToken)
	payment, transaction := str(t, charge.json, "payment_id"), str(t, charge.json, "transaction_id")
	refund := gateway.DashboardRefund(transaction, 500)
	if code := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), fake.RefundWebhook(refund)); code != 200 {
		t.Fatal(code)
	}
	var exception string
	if err := x.app.Pool.QueryRow(`SELECT id FROM core.billing_records WHERE kind='lawpay_exception'`).Scan(&exception); err != nil {
		t.Fatal(err)
	}
	bot := newClient(t, x.srv.URL)
	bot.bearer = str(t, x.admin.must(201, "POST", "/api/v1/api-tokens", map[string]any{"name": "payments only", "scopes": []string{"payments:write"}}).json, "secret")
	before := gateway.Calls()
	for _, tc := range []struct {
		action, path string
		body         any
	}{
		{"refund", "/api/v1/payments/" + payment + "/refunds", map[string]any{"amount_cents": 500, "reason": "Synthetic scope check"}},
		{"record_payment", "/api/v1/payment-exceptions/" + exception + "/record-payment", map[string]any{"matter_id": matter, "contact_id": contact}},
		{"post_refund", "/api/v1/payment-exceptions/" + exception + "/post-refund", map[string]any{}},
		{"issue_refund", "/api/v1/payment-exceptions/" + exception + "/issue-refund", map[string]any{}},
		{"test_connection", "/api/v1/payments/connection-check", map[string]any{}},
	} {
		bot.must(403, "POST", tc.path, tc.body)
		code, body := paymentActionWithBearer(t, x, bot, url.Values{"action": {tc.action}, "payment_id": {payment}, "exception_id": {exception}, "matter_id": {matter}, "contact_id": {contact}, "amount": {"5.00"}, "reason": {"Synthetic scope check"}})
		if code != 403 || !strings.Contains(body, "scope") {
			t.Fatalf("%s: %d %s", tc.action, code, body)
		}
	}
	if gateway.Calls() != before || x.count(`SELECT count(*) FROM core.payment_refunds`) != 0 {
		t.Fatal("denied action reached processor or accounting")
	}
	// A settings-only token can check the connection via either transport.
	settings := newClient(t, x.srv.URL)
	settings.bearer = str(t, x.admin.must(201, "POST", "/api/v1/api-tokens", map[string]any{"name": "settings only", "scopes": []string{"settings:write"}}).json, "secret")
	settings.must(200, "POST", "/api/v1/payments/connection-check", map[string]any{})
	if code, body := paymentActionWithBearer(t, x, settings, url.Values{"action": {"test_connection"}}); code != 303 {
		t.Fatalf("settings form: %d %s", code, body)
	}
}

func TestLawPayInvalidTokensDoNotConsumeWebhookBucket(t *testing.T) {
	x, gateway := lawPayFixture(t)
	x.admin.must(200, "PATCH", "/api/v1/settings/modules.inbound_webhook_rate_per_minute", map[string]any{"value": "2"})
	before := gateway.Calls()
	for i := 0; i < 8; i++ {
		if code := lpHook(t, x, "invalid-token", []byte(`{}`)); code != 401 {
			t.Fatalf("invalid burst %d: %d", i, code)
		}
	}
	if gateway.Calls() != before || x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_hook'`) != 0 {
		t.Fatal("invalid token reached gateway or storage")
	}
	token := strings.Repeat("synthetic-hook-", 4)
	for i := 0; i < 2; i++ {
		if code := lpHook(t, x, token, []byte(`{}`)); code != 200 {
			t.Fatalf("valid hook %d: %d", i, code)
		}
	}
	if code := lpHook(t, x, token, []byte(`{}`)); code != 429 {
		t.Fatalf("valid rate bucket disabled: %d", code)
	}
	if code := lpHook(t, x, "invalid-token", []byte(`{}`)); code != 401 {
		t.Fatalf("full bucket changed token validation: %d", code)
	}
}

func TestLawPayBlockedChargeAllowsOtherIntentAndSweep(t *testing.T) {
	x, gateway := lawPayFixture(t)
	const providerLimit = 45 * time.Second
	x.admin.must(200, "PATCH", "/api/v1/settings/lawpay.request_timeout_seconds", map[string]any{"value": "45"})
	matter, contact := x.matter("Synthetic blocked processor", "blocking@example.test", nil)
	one := lpIntent(t, x, x.staff, matter, contact, "trust", 1000)
	two := lpIntent(t, x, x.staff, matter, contact, "trust", 1000)
	p := x.principal(x.staff)
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	started := time.Now()
	var providerCtx context.Context
	blocking := &blockingLawPay{LawPay: gateway.LawPay, chargeIntent: one, entered: entered, release: release, check: func(ctx context.Context) {
		providerCtx = ctx
		if audit.Tx(ctx, x.app.Pool) != nil {
			t.Error("transaction held across processor call")
		}
		if deadline, ok := ctx.Deadline(); !ok || deadline.Before(started.Add(providerLimit)) || deadline.After(time.Now().Add(providerLimit)) {
			t.Error("processor call does not have the configured request deadline")
		}
		if x.count(`SELECT count(*) FROM core.billing_records WHERE id=$1 AND body::jsonb->>'state'='charging'`, one) != 1 {
			t.Error("claim not persisted before charge")
		}
	}}
	x.app.openLawPay(func(string, string) adapters.LawPay { return blocking })
	done := make(chan error, 1)
	go func() {
		_, err := x.app.Billing.SubmitPayIntent(context.Background(), p, domain.ID(one), fake.CardToken)
		done <- err
	}()
	<-entered
	// Both finish while the first call remains blocked, before its provider deadline.
	next, err := x.app.Billing.SubmitPayIntent(context.Background(), p, domain.ID(two), fake.CardToken)
	if err != nil || next.State != "recorded_completed" {
		t.Fatalf("other intent: %+v %v", next, err)
	}
	if err := x.app.Billing.SweepLawPay(context.Background()); err != nil {
		t.Fatal(err)
	}
	if providerCtx.Err() != nil {
		t.Fatal("other intent or sweep waited for the blocked provider deadline")
	}
	// Same-intent retry observes the durable claim and cannot start another call.
	retry, err := x.app.Billing.SubmitPayIntent(context.Background(), p, domain.ID(one), fake.CardToken)
	if err != nil || retry.State != "charging" {
		t.Fatalf("blocked claim replay: %+v %v", retry, err)
	}
	unblock.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if gateway.ChargeCalls != 2 || x.count(`SELECT count(*) FROM core.payments WHERE status='completed'`) != 2 || x.count(`SELECT count(*) FROM core.trust_ledger WHERE entry_type='deposit'`) != 2 {
		t.Fatal("charges or deposits duplicated")
	}
}

type blockingLawPay struct {
	*fake.LawPay
	chargeIntent string
	entered      chan struct{}
	release      <-chan struct{}
	check        func(context.Context)
	refund       bool
}

func (f *blockingLawPay) Charge(ctx context.Context, in adapters.ChargeRequest) (adapters.Transaction, error) {
	if in.Reference == f.chargeIntent {
		if f.check != nil {
			f.check(ctx)
		}
		close(f.entered)
		<-f.release
	}
	return f.LawPay.Charge(ctx, in)
}
func (f *blockingLawPay) Refund(ctx context.Context, id string, cents int64) (adapters.Transaction, error) {
	if f.refund {
		if f.check != nil {
			f.check(ctx)
		}
		close(f.entered)
		<-f.release
	}
	return f.LawPay.Refund(ctx, id, cents)
}

func TestLawPayRefundReservationAcrossCoreInstances(t *testing.T) {
	x, gateway := lawPayFixture(t)
	matter, contact := x.matter("Synthetic concurrent refunds", "refund-race@example.test", nil)
	charge := lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "trust", 1000), fake.CardToken)
	payment := domain.ID(str(t, charge.json, "payment_id"))
	p := x.principal(x.atty)
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	blocked := &blockingLawPay{LawPay: gateway.LawPay, entered: entered, release: release, refund: true, check: func(ctx context.Context) {
		if audit.Tx(ctx, x.app.Pool) != nil {
			t.Error("transaction held across processor refund")
		}
		if x.count(`SELECT count(*) FROM core.payment_refunds WHERE payment_id=$1 AND status='pending'`, payment) != 1 || x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_refund'`) != 1 {
			t.Error("refund and recovery not committed before call")
		}
	}}
	x.app.openLawPay(func(string, string) adapters.LawPay { return blocked })
	cfg := x.cfg
	cfg.LawPayGateway = func(string, string) adapters.LawPay { return gateway }
	other, err := Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if other.Billing == x.app.Billing || other.Pool == x.app.Pool {
		t.Fatal("instances share Service or connection pool")
	}
	done := make(chan error, 1)
	go func() {
		_, err := x.app.Billing.RefundLawPay(context.Background(), p, payment, billing.RefundInput{AmountCents: 600, Reason: "Synthetic concurrent refund"})
		done <- err
	}()
	<-entered
	_, err = other.Billing.RefundLawPay(context.Background(), p, payment, billing.RefundInput{AmountCents: 600, Reason: "Synthetic concurrent refund"})
	var api *domain.APIError
	if !errors.As(err, &api) || api.Code != "refund_exceeds_payment" {
		t.Fatalf("second reservation not rejected: %v", err)
	}
	unblock.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Concurrent recovery on both instances is also idempotent.
	errs := make(chan error, 2)
	go func() { errs <- x.app.Billing.SweepLawPay(context.Background()) }()
	go func() { errs <- other.Billing.SweepLawPay(context.Background()) }()
	for i := 0; i < 2; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if gateway.RefundCalls != 1 || x.count(`SELECT count(*) FROM core.payment_refunds WHERE payment_id=$1 AND status='completed'`, payment) != 1 || x.count(`SELECT count(*) FROM core.trust_ledger WHERE entry_type='refund'`) != 1 {
		t.Fatal("duplicate refund call or ledger withdrawal")
	}
	pay, err := other.Billing.Payment(context.Background(), p, payment)
	if err != nil || pay.RefundedCents != 600 {
		t.Fatalf("refund accounting: %+v %v", pay, err)
	}
}

func TestLawPayStaleACHStillReconciles(t *testing.T) {
	for _, status := range []string{"COMPLETED", "FAILED"} {
		t.Run(status, func(t *testing.T) {
			x, gateway := lawPayFixture(t)
			matter, contact := x.matter("Synthetic stale ACH", "ach-stale@example.test", nil)
			charge := lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "trust", 1000), fake.BankToken)
			id, transaction, payment := str(t, charge.json, "id"), str(t, charge.json, "transaction_id"), str(t, charge.json, "payment_id")
			// Age only the synthetic intent beyond the configured stale window.
			if _, err := x.app.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(body::jsonb,'{created_at}',to_jsonb($2::text))::text WHERE id=$1`, id, time.Now().AddDate(0, 0, -90).UTC().Format(time.RFC3339Nano)); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err := x.app.Billing.SweepLawPay(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND body::jsonb->>'kind'='pending_ach_stale'`) != 1 {
				t.Fatal("stale exception missing or duplicated")
			}
			gateway.Settle(transaction, status)
			for i := 0; i < 2; i++ {
				if err := x.app.Billing.SweepLawPay(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			want := "completed"
			deposits := 1
			if status == "FAILED" {
				want = "failed"
				deposits = 0
			}
			if x.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND status=$2`, payment, want) != 1 || x.count(`SELECT count(*) FROM core.trust_ledger WHERE entry_type='deposit'`) != deposits || x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND body::jsonb->>'kind'='pending_ach_stale'`) != 1 {
				t.Fatal("stale ACH lost later outcome or duplicated exception/accounting")
			}
		})
	}
}

// Hold both requests before their reservations can commit. Without the payment
// advisory lock both calculate the same remaining balance before either insert.
func TestLawPayConcurrentRefundBalanceAcrossCoreInstances(t *testing.T) {
	x, gateway := lawPayFixture(t)
	matter, contact := x.matter("Synthetic simultaneous refunds", "simultaneous@example.test", nil)
	charge := lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "trust", 1000), fake.CardToken)
	payment := domain.ID(str(t, charge.json, "payment_id"))
	p := x.principal(x.atty)
	other, err := Open(context.Background(), x.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	ctx := context.Background()
	blocker, err := x.app.Pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	if _, err := blocker.ExecContext(ctx, `SELECT pg_advisory_lock(180003::bigint)`); err != nil {
		t.Fatal(err)
	}
	defer blocker.ExecContext(ctx, `SELECT pg_advisory_unlock(180003::bigint)`)
	if _, err := x.app.Pool.Exec(`CREATE FUNCTION core.pause_refund_reservation() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.kind='payment_refund' THEN PERFORM pg_advisory_xact_lock(180003::bigint); END IF; RETURN NEW; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := x.app.Pool.Exec(`CREATE TRIGGER pause_refund_reservation BEFORE INSERT ON core.billing_records FOR EACH ROW EXECUTE FUNCTION core.pause_refund_reservation()`); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, svc := range []*billing.Service{x.app.Billing, other.Billing} {
		go func(svc *billing.Service) {
			<-start
			_, err := svc.RefundLawPay(ctx, p, payment, billing.RefundInput{AmountCents: 600, Reason: "Synthetic simultaneous refund"})
			results <- err
		}(svc)
	}
	close(start)
	// The fixed path has one request waiting in the trigger and the other waiting
	// for that payment. The original path has both waiting in the trigger.
	for {
		if x.count(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND wait_event='advisory'`) == 2 {
			break
		}
		select {
		case err := <-results:
			t.Fatalf("refund finished before the reservation barrier: %v", err)
		default:
		}
	}
	if gateway.RefundCalls != 0 {
		t.Error("processor called before reservations committed")
	}
	if _, err := blocker.ExecContext(ctx, `SELECT pg_advisory_unlock(180003::bigint)`); err != nil {
		t.Fatal(err)
	}
	var successes, refused int
	for i := 0; i < 2; i++ {
		err := <-results
		if err == nil {
			successes++
			continue
		}
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == "refund_exceeds_payment" {
			refused++
		} else {
			t.Fatalf("unexpected refund failure: %v", err)
		}
	}
	if successes != 1 || refused != 1 || gateway.RefundCalls != 1 || x.count(`SELECT count(*) FROM core.payment_refunds WHERE status='completed'`) != 1 || x.count(`SELECT count(*) FROM core.trust_ledger WHERE entry_type='refund'`) != 1 {
		t.Fatalf("refund race: successes=%d refused=%d calls=%d", successes, refused, gateway.RefundCalls)
	}
}
