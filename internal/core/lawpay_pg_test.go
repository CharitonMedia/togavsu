package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

type verifyingLawPay struct {
	*fake.LawPay
	beforeRead   func()
	beforeCharge func(context.Context)
	alter        func(adapters.Transaction) adapters.Transaction
}

func (f *verifyingLawPay) Charge(ctx context.Context, in adapters.ChargeRequest) (adapters.Transaction, error) {
	if f.beforeCharge != nil {
		f.beforeCharge(ctx)
	}
	return f.LawPay.Charge(ctx, in)
}

func (f *verifyingLawPay) Transaction(ctx context.Context, id string) (adapters.Transaction, error) {
	if f.beforeRead != nil {
		f.beforeRead()
	}
	tx, err := f.LawPay.Transaction(ctx, id)
	if f.alter != nil && err == nil {
		tx = f.alter(tx)
	}
	return tx, err
}
func lawPayFixture(t *testing.T) (*ext, *verifyingLawPay) {
	t.Helper()
	f := &verifyingLawPay{LawPay: fake.NewLawPay()}
	x := newExt(t, func(c *Config) { c.LawPayGateway = func(string, string) adapters.LawPay { return f } })
	for k, v := range map[string]string{"lawpay.secret_key": "synthetic-lawpay-secret", "lawpay.public_key": "synthetic-hosted-public", "lawpay.operating_account": "synthetic-operating", "lawpay.trust_account": "synthetic-trust", "lawpay.core_trust_account": x.account, "lawpay.webhook_token": strings.Repeat("synthetic-hook-", 4)} {
		x.admin.must(200, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	return x, f
}
func lpIntent(t *testing.T, x *ext, c *client, matter, contact, dest string, cents int64) string {
	t.Helper()
	r := c.must(201, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "destination": dest, "amount_cents": cents})
	return str(t, r.json, "id")
}
func lpSubmit(t *testing.T, c *client, id, token string) resp {
	t.Helper()
	return c.must(200, "POST", "/api/v1/pay-intents/"+id+"/submit", map[string]any{"token": token})
}
func lpHook(t *testing.T, x *ext, token string, raw []byte) int {
	t.Helper()
	req, err := http.NewRequest("POST", x.srv.URL+"/hooks/lawpay/"+token, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	return res.StatusCode
}

func TestLawPayCoreChargesRefundsWebhook(t *testing.T) {
	x, f := lawPayFixture(t)
	x.admin.must(200, "POST", "/api/v1/payments/connection-check", map[string]any{})
	x.staff.must(403, "POST", "/api/v1/payments/connection-check", map[string]any{})
	ctx := context.Background()
	matter, contact := x.matter("Synthetic LawPay estate", "lawpay@example.test", nil)
	x.staff.must(200, "GET", "/billing/take-payment?matter_id="+matter, nil)
	x.admin.must(200, "GET", "/admin/payments/reconciliation", nil)
	operating := lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "operating", 10000), fake.CardToken)
	if operating.json["state"] != "recorded_completed" {
		t.Fatal(operating.body)
	}
	opPay, opTx := str(t, operating.json, "payment_id"), str(t, operating.json, "transaction_id")
	x.staff.must(200, "GET", "/api/v1/payments/"+opPay, nil)
	trustID := lpIntent(t, x, x.staff, matter, contact, "trust", 25000)
	trust := lpSubmit(t, x.staff, trustID, fake.CardToken)
	lpSubmit(t, x.staff, trustID, fake.CardToken)
	if f.ChargeCalls != 2 || f.Charges[0].AccountID != "synthetic-operating" || f.Charges[1].AccountID != "synthetic-trust" {
		t.Fatalf("charge calls: %#v", f.Charges)
	}
	if n := x.count(`SELECT count(*) FROM core.trust_ledger WHERE id=(SELECT trust_entry_id FROM core.payments WHERE id=$1)`, str(t, trust.json, "payment_id")); n != 1 {
		t.Fatalf("trust deposits: %d", n)
	}
	refund := func(c *client, n int64, code int) resp {
		return c.must(code, "POST", "/api/v1/payments/"+opPay+"/refunds", map[string]any{"amount_cents": n, "reason": "Synthetic refund"})
	}
	refund(x.staff, 4000, 403)
	refund(x.acct, 4000, 403)
	refund(x.atty, 4000, 201)
	pay := x.admin.must(200, "GET", "/api/v1/payments/"+opPay, nil)
	if pay.json["refund_state"] != "partial" || pay.json["refunded_cents"] != float64(4000) {
		t.Fatal(pay.body)
	}
	refund(x.atty, 6000, 201)
	refund(x.atty, 1, 400)
	if f.RefundCalls != 2 {
		t.Fatalf("refund calls %d", f.RefundCalls)
	}
	// A pending ACH makes no trust entry until a verified settlement. Refund-shaped
	// payloads naming its charge may never run the charge-completed branch.
	ach := lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "trust", 5000), fake.BankToken)
	achTx, achPay := str(t, ach.json, "transaction_id"), str(t, ach.json, "payment_id")
	if ach.json["state"] != "recorded_pending" {
		t.Fatal(ach.body)
	}
	token := strings.Repeat("synthetic-hook-", 4)
	initial := x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_hook'`)
	f.beforeRead = func() {
		if n := x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_hook'`); n != initial {
			t.Fatalf("write before verification: %d", n)
		}
	}
	if got := lpHook(t, x, "forged-token", fake.ChargeWebhook(adapters.Transaction{ID: achTx})); got != 401 {
		t.Fatalf("forged status %d", got)
	}
	if f.ReadCalls != 0 {
		t.Fatal("forged hook called gateway")
	}
	if got := lpHook(t, x, token, []byte(`{"id":"unknown","type":"CHARGE"}`)); got != 200 {
		t.Fatal(got)
	}
	if n := x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_hook'`); n != initial {
		t.Fatal("unverified receipt was persisted")
	}
	// A forged completion cannot settle an API-pending transaction. Replaying the
	// exact body after the provider settles must re-evaluate the live status.
	forged, _ := f.Get(achTx)
	forged.Status = "COMPLETED"
	forgedBody := fake.ChargeWebhook(forged)
	if got := lpHook(t, x, token, forgedBody); got != 200 {
		t.Fatal(got)
	}
	if n := x.count(`SELECT count(*) FROM core.trust_ledger WHERE id=(SELECT trust_entry_id FROM core.payments WHERE id=$1)`, achPay); n != 0 {
		t.Fatal("forged completion posted trust")
	}
	f.beforeRead = nil
	f.Settle(achTx, "COMPLETED")
	if got := lpHook(t, x, token, []byte(fmt.Sprintf(`{"type":"REFUND","status":"COMPLETED","charge_id":%q}`, achTx))); got != 200 {
		t.Fatal(got)
	}
	if n := x.count(`SELECT count(*) FROM core.trust_ledger WHERE id=(SELECT trust_entry_id FROM core.payments WHERE id=$1)`, achPay); n != 0 {
		t.Fatal("refund trap completed charge")
	}
	tx, _ := f.Get(achTx)
	raw := fake.ChargeWebhook(tx)
	if got := lpHook(t, x, token, raw); got != 200 {
		t.Fatal(got)
	}
	f.beforeRead = nil
	if got := lpHook(t, x, token, raw); got != 200 {
		t.Fatal(got)
	}
	if n := x.count(`SELECT count(*) FROM core.trust_ledger WHERE id=(SELECT trust_entry_id FROM core.payments WHERE id=$1)`, achPay); n != 1 {
		t.Fatalf("settlement ledger rows %d", n)
	}

	external := f.DashboardRefund(achTx, 1000)
	if got := lpHook(t, x, token, fake.RefundWebhook(external)); got != 200 {
		t.Fatal(got)
	}
	es, err := x.app.Billing.LawPayExceptions(ctx, x.principal(x.atty))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		if e.Kind == "external_refund" {
			path := "/api/v1/payment-exceptions/" + string(e.ID) + "/post-refund"
			x.atty.must(200, "POST", path, map[string]any{})
			x.atty.must(200, "POST", path, map[string]any{})
		}
	}
	if n := x.count(`SELECT count(*) FROM core.payment_refunds WHERE payment_id=$1`, achPay); n != 1 {
		t.Fatalf("external refunds %d", n)
	}
	if p, err := x.app.Billing.Payment(ctx, x.principal(x.admin), domain.ID(opPay)); err != nil || p.RefundState != billing.RefundFull || p.ReferenceNumber != opTx {
		t.Fatalf("refund result %+v %v", p, err)
	}
	// The API's new core reads also work through MCP.
	r := mcpCall(x.admin, "getPayIntent", map[string]any{"path": map[string]any{"intent_id": trustID}})
	if !strings.Contains(r.body, "recorded_completed") {
		t.Fatal(r.body)
	}
}

func TestLawPayCoreRecoveryReconcileSecrets(t *testing.T) {
	x, f := lawPayFixture(t)
	matter, contact := x.matter("Synthetic recovery estate", "recovery@example.test", nil)
	ctx := context.Background()
	var captured bytes.Buffer
	old := log.Writer()
	log.SetOutput(&captured)
	defer log.SetOutput(old)
	// Real Postgres transaction failure after the processor succeeded.
	_, err := x.app.Pool.Exec(`CREATE FUNCTION core.reject_lawpay_payment() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.kind='payment' THEN RAISE EXCEPTION 'synthetic payment write failure'; END IF; RETURN NEW; END $$`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = x.app.Pool.Exec(`CREATE TRIGGER reject_lawpay_payment BEFORE INSERT OR UPDATE ON core.billing_records FOR EACH ROW EXECUTE FUNCTION core.reject_lawpay_payment()`)
	if err != nil {
		t.Fatal(err)
	}
	id := lpIntent(t, x, x.staff, matter, contact, "operating", 12000)
	charged := lpSubmit(t, x.staff, id, fake.CardToken)
	if charged.json["state"] != "charged_unrecorded" || !strings.Contains(charged.body, "Contact the firm") || charged.json["transaction_id"] == "" {
		t.Fatal(charged.body)
	}
	for i := 0; i < 4; i++ {
		if err := x.app.Billing.SweepLawPay(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if f.ChargeCalls != 1 {
		t.Fatal("retry charged again")
	}
	if n := x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND body::jsonb->>'kind'='charged_unrecorded'`); n != 1 {
		t.Fatalf("exceptions %d", n)
	}
	if n := x.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_exception'`); n != 2 {
		t.Fatalf("notifications %d", n)
	}
	if len(x.smtp.to(adminEmail)) != 1 || len(x.smtp.to(attyEmail)) != 1 {
		t.Fatalf("exception email admin=%d attorney=%d", len(x.smtp.to(adminEmail)), len(x.smtp.to(attyEmail)))
	}
	_, err = x.app.Pool.Exec(`DROP TRIGGER reject_lawpay_payment ON core.billing_records`)
	if err != nil {
		t.Fatal(err)
	}
	if err := x.app.Billing.SweepLawPay(ctx); err != nil {
		t.Fatal(err)
	}
	if n := x.count(`SELECT count(*) FROM core.payments WHERE reference_number=$1`, str(t, charged.json, "transaction_id")); n != 1 {
		t.Fatalf("recovered payments %d", n)
	}
	// A verified transaction that disagrees with core raises one mismatch alert.
	f.alter = func(tx adapters.Transaction) adapters.Transaction { tx.AmountCents++; return tx }
	if err := x.app.Billing.SweepLawPay(ctx); err != nil {
		t.Fatal(err)
	}
	f.alter = nil
	if n := x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND body::jsonb->>'kind'='amount_mismatch'`); n != 1 {
		t.Fatalf("amount mismatch exceptions %d", n)
	}
	unknown := f.AddCharge("synthetic-operating", "card", 1234)
	if got := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), fake.ChargeWebhook(unknown)); got != 200 {
		t.Fatal(got)
	}
	if err := x.app.Billing.SweepLawPay(ctx); err != nil {
		t.Fatal(err)
	}
	if len(x.smtp.to(adminEmail)) != 3 {
		t.Fatal("missing mismatch alert")
	}

	exceptions, err := x.app.Billing.LawPayExceptions(ctx, x.principal(x.admin))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range exceptions {
		if e.Kind == "unknown_transaction" {
			x.atty.must(403, "POST", "/api/v1/payment-exceptions/"+string(e.ID)+"/record-payment", map[string]any{"matter_id": matter, "contact_id": contact})
			recorded := x.admin.must(200, "POST", "/api/v1/payment-exceptions/"+string(e.ID)+"/record-payment", map[string]any{"matter_id": matter, "contact_id": contact})
			if recorded.json["state"] != "recorded_completed" {
				t.Fatal(recorded.body)
			}
		}
	}
	// Sealed settings, API, admin screen, recovery data and logs never carry credentials.
	settings := x.admin.must(200, "GET", "/api/v1/settings", nil).body
	admin := x.admin.must(200, "GET", "/admin?tab=payments", nil).body
	var stored string
	if err := x.app.Pool.QueryRow(`SELECT value FROM core.settings WHERE key='lawpay.secret_key'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(stored, "enc:v1:") {
		t.Fatal("secret stored unsealed")
	}
	var bodies string
	if err := x.app.Pool.QueryRow(`SELECT coalesce(string_agg(body, ''),'') FROM core.billing_records`).Scan(&bodies); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"synthetic-lawpay-secret", "synthetic-operating", "synthetic-trust", strings.Repeat("synthetic-hook-", 4)} {
		for _, body := range []string{settings, admin, captured.String(), bodies} {
			if strings.Contains(body, secret) {
				t.Fatal("credential leaked")
			}
		}
	}
}

func TestLawPayCoreClientOwnershipAndProcessorSwitch(t *testing.T) {
	x, f := lawPayFixture(t)
	matter, contact := x.matter("Synthetic client estate", "payer@example.test", nil)
	other, otherContact := x.matter("Other synthetic estate", "otherpayer@example.test", nil)
	cliKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Synthetic Payer", "payer@example.test", domain.ID(contact), domain.RoleClient)
	cli := wrapClient(cliKit)
	repl := x.admin.must(201, "POST", "/api/v1/trust-replenishment-requests", map[string]any{"matter_id": matter, "client_id": contact, "amount_requested_cents": 50000, "message": "Synthetic deposit"})
	replID := str(t, repl.json, "id")
	cli.must(404, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "trust_deposit", "matter_id": other, "amount_cents": 50000})
	cli.must(404, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "trust_deposit", "matter_id": matter, "replenishment_request_id": str(t, x.admin.must(201, "POST", "/api/v1/trust-replenishment-requests", map[string]any{"matter_id": other, "client_id": otherContact, "amount_requested_cents": 10000, "message": "Other deposit"}).json, "id")})
	req := cli.must(201, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "trust_deposit", "matter_id": matter, "replenishment_request_id": replID, "amount_cents": 1})
	if req.json["amount_cents"] != float64(50000) {
		t.Fatal(req.body)
	}
	id := str(t, req.json, "id")
	cli.must(200, "GET", "/portal/pay?purpose=trust_deposit&matter_id="+matter, nil)
	original := lpSubmit(t, cli, id, fake.CardToken)
	if got := x.admin.must(200, "GET", "/api/v1/trust-replenishment-requests/"+replID, nil); got.json["status"] != "satisfied" {
		t.Fatal(got.body)
	}
	// A module can be selected only after installation, enabling and scope approval.
	x.admin.must(400, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "missing-module"})
	inbox := &processorInbox{}
	x.trustKey("Synthetic processor key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("pay-proc", inbox)
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(extProcessorManifest))); problem != "" {
		t.Fatal(problem)
	}
	x.approveOnTab("pay-proc")
	x.admin.must(200, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "pay-proc"})
	x.atty.must(201, "POST", "/api/v1/payments/"+str(t, original.json, "payment_id")+"/refunds", map[string]any{"amount_cents": 1000, "reason": "Original processor after switch"})
	if f.RefundCalls != 1 {
		t.Fatal("refund switched away from original processor")
	}
	module := x.staff.must(201, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "destination": "operating", "amount_cents": 10000})
	if module.json["state"] != "module_authorized" {
		t.Fatal(module.body)
	}
	if _, err := x.app.Modules.Deliver(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, grant := inbox.last(t)
	if grant == "" {
		t.Fatal("no module grant")
	}
	modulePay, err := x.app.Billing.CreateProcessorPayment(context.Background(), domain.Principal{Source: domain.SourceModule, ModuleID: "pay-proc"}, grant, billing.PaymentInput{MatterID: domain.ID(matter), ContactID: domain.ID(contact), AmountCents: 10000, Destination: billing.DestOperating, Method: "card", Status: billing.PayCompleted, ReferenceNumber: "synthetic-module-charge"})
	if err != nil {
		t.Fatal(err)
	}
	if r := x.staff.must(200, "GET", "/api/v1/pay-intents/"+str(t, module.json, "id"), nil); r.json["state"] != "recorded_completed" {
		t.Fatal(r.body)
	}
	x.admin.must(200, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "lawpay"})
	moduleRefund := x.atty.must(201, "POST", "/api/v1/payments/"+string(modulePay.ID)+"/refunds", map[string]any{"amount_cents": 1000, "reason": "Original module after switch back"})
	if moduleRefund.json["source"] != "pay-proc" || moduleRefund.json["status"] != "pending" || f.RefundCalls != 1 {
		t.Fatal(moduleRefund.body)
	}

	lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "operating", 1000), fake.CardToken)
	if f.ChargeCalls != 2 {
		t.Fatalf("built-in charge calls %d", f.ChargeCalls)
	}
	// Two concurrent submits of one stored intent make one gateway call.
	concurrent := lpIntent(t, x, x.staff, matter, contact, "operating", 1100)
	p := x.principal(x.staff)
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := x.app.Billing.SubmitPayIntent(context.Background(), p, domain.ID(concurrent), fake.CardToken)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if f.ChargeCalls != 3 {
		t.Fatalf("concurrent charge calls %d", f.ChargeCalls)
	}
}

func TestLawPayClientInvoicePayabilityLimits(t *testing.T) {
	x, f := lawPayFixture(t)
	matter, contact := x.matter("Synthetic invoice estate", "invoicepayer@example.test", nil)
	other, _ := x.matter("Other invoice estate", "otherinvoice@example.test", nil)
	cliKit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Invoice Payer", "invoicepayer@example.test", domain.ID(contact), domain.RoleClient)
	cli := wrapClient(cliKit)
	makeInvoice := func(matter string) string {
		x.timeEntry(matter, 10, 20000)
		r := x.atty.must(201, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter})
		id := str(t, items(t, r)[0], "id")
		x.atty.must(200, "POST", "/api/v1/invoices/"+id+"/approve", nil)
		x.atty.must(200, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "file"})
		return id
	}
	inv, otherInv := makeInvoice(matter), makeInvoice(other)
	cli.must(404, "GET", "/api/v1/invoices/"+otherInv+"/payability", nil)
	cli.must(404, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "invoice_pay", "invoice_id": otherInv})
	cli.must(404, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "invoice_pay", "invoice_id": inv, "matter_id": other})
	if f.ChargeCalls != 0 {
		t.Fatal("cross-client requests charged")
	}
	create := func() resp {
		return cli.must(201, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "invoice_pay", "invoice_id": inv, "amount_cents": 1})
	}
	intent := create()
	if intent.json["amount_cents"] != float64(20000) {
		t.Fatal(intent.body)
	}
	paid := lpSubmit(t, cli, str(t, intent.json, "id"), fake.CardToken)
	if paid.json["destination"] != "trust" {
		t.Fatal(paid.body)
	}
	if r := cli.must(200, "GET", "/api/v1/invoices/"+inv, nil); r.json["balance_due_cents"] != float64(20000) {
		t.Fatal(r.body)
	}
	if r := cli.must(200, "GET", "/api/v1/invoices/"+inv+"/payability", nil); r.json["unpayable_reason"] != "in_progress" {
		t.Fatal(r.body)
	}
	x.atty.must(200, "POST", "/api/v1/invoices/"+inv+"/reopen-online-payment", map[string]any{})
	x.admin.must(200, "PATCH", "/api/v1/settings/lawpay.invoice_pay_destination", map[string]any{"value": "operating"})
	second := create()
	paid = lpSubmit(t, cli, str(t, second.json, "id"), fake.CardToken)
	if paid.json["destination"] != "operating" {
		t.Fatal(paid.body)
	}
	if r := cli.must(200, "GET", "/api/v1/invoices/"+inv, nil); r.json["balance_due_cents"] != float64(0) {
		t.Fatal(r.body)
	}
	// The core refund reverses only the refunded invoice cents.
	payment := str(t, paid.json, "payment_id")
	x.atty.must(201, "POST", "/api/v1/payments/"+payment+"/refunds", map[string]any{"amount_cents": 4000, "reason": "Partial invoice refund"})
	if r := cli.must(200, "GET", "/api/v1/invoices/"+inv, nil); r.json["balance_due_cents"] != float64(4000) {
		t.Fatal(r.body)
	}
	// Third card attempt is allowed, fourth is refused before an external call.
	f.Script("decline")
	third := create()
	lpSubmit(t, cli, str(t, third.json, "id"), fake.CardToken)
	fourth := create()
	cli.must(429, "POST", "/api/v1/pay-intents/"+str(t, fourth.json, "id")+"/submit", map[string]any{"token": fake.CardToken})
	if f.ChargeCalls != 3 {
		t.Fatalf("rate limited charge calls %d", f.ChargeCalls)
	}

	x.atty.must(200, "PUT", "/api/v1/matters/"+matter+"/payment-options", map[string]any{"trust_deposits_enabled": false})
	if r := cli.must(200, "GET", "/api/v1/matters/"+matter+"/payability", nil); r.json["trust_deposits_enabled"] != false {
		t.Fatal(r.body)
	}
	cli.must(404, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "trust_deposit", "matter_id": matter, "amount_cents": 1000})
}
