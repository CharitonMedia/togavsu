package core

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func pmsCore(t *testing.T) (*fin, *fake.LawPay) {
	t.Helper()
	g := fake.NewLawPay()
	f := newFin(t, func(c *Config) {
		c.NoBackground = true
		c.LawPayGateway = func(string, string) adapters.LawPay { return g }
	})
	for k, v := range map[string]string{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "17500", "lawpay.emergency_fee_cents": "50000", "lawpay.webhook_token": "synthetic-hook", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "synthetic-op", "lawpay.trust_account": "synthetic-trust", "lawpay.core_trust_account": f.account} {
		f.admin.must(200, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	return f, g
}
func pmsClient(t *testing.T, f *fin, contact, email string) *client {
	t.Helper()
	c, _ := testkit.EnrollUser(t, f.app.Identity, f.srv.URL, f.admin.kit(), "PMS Client", email, domain.ID(contact), domain.RoleClient)
	return wrapClient(c)
}
func portalInit(t *testing.T, c *client, matter string, extra map[string]any) string {
	t.Helper()
	body := map[string]any{"purpose": "trust_deposit", "matter_id": matter}
	for k, v := range extra {
		body[k] = v
	}
	return str(t, c.must(200, "POST", "/api/v1/portal/pay/init", body).json, "session_token")
}
func hookPMS(t *testing.T, f *fin, raw []byte) {
	t.Helper()
	res, err := http.Post(f.srv.URL+"/hooks/lawpay?token=synthetic-hook", "application/json", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	io.Copy(io.Discard, res.Body)
	want := 200
	if len(raw) > 1<<20 {
		want = http.StatusRequestEntityTooLarge
	}
	if res.StatusCode != want {
		t.Fatalf("webhook status %d", res.StatusCode)
	}
}
func TestPMSCoreTrustChargeAndFailures(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("PMS trust", "pms@example.test", nil)
	c := pmsClient(t, f, contact, "pms@example.test")
	repl := f.staff.must(201, "POST", "/api/v1/trust-replenishment-requests", map[string]any{"matter_id": matter, "client_id": contact, "amount_requested_cents": 2500, "message": "Synthetic replenishment"})
	token := portalInit(t, c, matter, map[string]any{"replenishment_request_id": str(t, repl.json, "id")})
	result := c.must(200, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token, "amount_cents": 3000})
	pay := str(t, result.json, "payment_id")
	if g.ChargeCalls != 1 || g.Charges[0].AmountCents != 3000 || g.Charges[0].AccountID != "synthetic-trust" {
		t.Fatalf("gateway %+v", g.Charges)
	}
	if f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND source='lawpay' AND status='completed'`, pay) != 1 || f.count(`SELECT count(*) FROM core.trust_ledger WHERE id=(SELECT trust_entry_id FROM core.payments WHERE id=$1)`, pay) != 1 {
		t.Fatal("money pair missing")
	}
	if f.count(`SELECT count(*) FROM core.trust_replenishment_requests WHERE id=$1 AND status='satisfied'`, str(t, repl.json, "id")) != 1 {
		t.Fatal("replenishment not satisfied")
	}
	f.admin.must(403, "POST", "/api/v1/payments/"+pay+"/status", map[string]any{"status": "completed"})
	f.atty.must(403, "POST", "/api/v1/payments/"+pay+"/reverse", map[string]any{"reason": "manual"})
	f.atty.must(403, "POST", "/api/v1/payments/"+pay+"/refunds", map[string]any{"amount_cents": 100, "reason": "manual"})
	if g.RefundCalls != 0 {
		t.Fatal("generic refund called LawPay")
	}
	// Declines return the provider error and leave no payment or ledger rows.
	g.Script("decline")
	token = portalInit(t, c, matter, nil)
	declined := c.must(422, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token, "amount_cents": 100})
	if declined.json["code"] != "card_declined" {
		t.Fatal(declined.body)
	}
	if f.count(`SELECT count(*) FROM core.payments WHERE source='lawpay'`) != 1 || f.count(`SELECT count(*) FROM core.trust_ledger`) != 1 {
		t.Fatal("decline wrote money")
	}
	// A relational payment failure occurs after the gateway call and trust INSERT.
	su := f.superuser()
	defer su.Close()
	if _, err := su.Exec(`ALTER TABLE core.payments ADD CONSTRAINT synthetic_lawpay_failure CHECK (source <> 'lawpay') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	token = portalInit(t, c, matter, nil)
	failed := c.must(500, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token, "amount_cents": 100})
	txn := str(t, failed.json, "lawpay_transaction_id")
	if txn == "" || !strings.Contains(failed.body, txn) || !strings.Contains(failed.body, "contact the firm") {
		t.Fatal(failed.body)
	}
	if f.count(`SELECT count(*) FROM core.payments WHERE source='lawpay'`) != 1 || f.count(`SELECT count(*) FROM core.trust_ledger`) != 1 {
		t.Fatal("post-charge failure did not roll back money pair")
	}
	if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log'`) != 2 {
		t.Fatal("server errors not logged")
	}
	if _, err := su.Exec(`ALTER TABLE core.payments DROP CONSTRAINT synthetic_lawpay_failure`); err != nil {
		t.Fatal(err)
	}
	c.must(204, "POST", "/api/v1/portal/pay/client-error", map[string]any{"matter_id": matter, "error_code": "PAY-101"})
	if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log'`) != 3 {
		t.Fatal("browser error not logged")
	}
	// The final core route requires authenticated client context and payment-write scope.
	for i, caller := range []*client{f.acct, newClient(t, f.srv.URL)} {
		code := 403
		if i == 1 {
			code = 401
		}
		caller.must(code, "POST", "/api/v1/portal/pay/client-error", map[string]any{"matter_id": matter, "error_code": "PAY-101"})
	}
	if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log'`) != 3 {
		t.Fatal("non-client diagnostic wrote a firm record")
	}
	page := c.must(200, "GET", "/portal/pay?matter_id="+matter, nil)
	staffPage := f.staff.must(200, "GET", "/billing/take-payment?matter_id="+matter+"&contact_id="+contact, nil)
	for _, body := range []string{page.body, staffPage.body} {
		for _, field := range []string{"billing-name", "billing-email", "billing-address", "billing-postal", "exp-month", "exp-year"} {
			tag := between(body, `id="`+field+`"`, `>`)
			if strings.Contains(tag, "value=") {
				t.Fatalf("field prefilled: %s", tag)
			}
		}
		if !strings.Contains(body, `id="card-number"`) || strings.Contains(body, "bank-routing") {
			t.Fatal("wrong Hosted Fields")
		}
	}
	// Legacy recovery and refund screens/routes are absent.
	for _, path := range []string{"/admin/payments/reconciliation", "/api/v1/payment-exceptions", "/api/v1/payment-transactions"} {
		r := f.admin.do("GET", path, nil)
		if r.code != 404 {
			t.Fatalf("removed endpoint %s: %d", path, r.code)
		}
	}
}
func TestPMSCoreWebhookLogsAndOnlyUpdatesKnownPayments(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Webhook PMS", "hook@example.test", nil)
	ctx := context.Background()
	p := testkit.Caller(t, f.app.Identity, f.staff.kit()).Principal
	for _, test := range []struct{ id, status, want string }{{"complete", "COMPLETED", "completed"}, {"fail", "FAILED", "failed"}, {"attach", "PENDING", "pending"}} {
		pay := pmsPendingPayment(t, f, matter, contact, test.id)
		body := []byte(`{"data":{"id":"` + test.id + `","status":"` + test.status + `","card":{"number":"4111111111111111"}}}`)
		hookPMS(t, f, body)
		hookPMS(t, f, body)
		row, err := f.app.Billing.Payment(ctx, p, pay.ID)
		if err != nil || row.Status != test.want || row.WebhookPayload != `{"transaction_id":"`+test.id+`","event":"unknown","status":"`+test.status+`"}` {
			t.Fatalf("%+v %v", row, err)
		}
	}
	hookPMS(t, f, []byte(`{"id":"unknown-refund","type":"REFUND","status":"COMPLETED"}`))
	hookPMS(t, f, []byte(`broken`))
	hookPMS(t, f, []byte(strings.Repeat("x", (1<<20)+1)))

	if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_webhook_log'`) != 8 || f.count(`SELECT count(*) FROM core.trust_ledger`) != 0 || g.Calls() != 0 {
		t.Fatal("webhook log or ledger effects differ from PMS")
	}
}
func TestPMSCoreNoGoRefundEmailPurgeLockAndSeal(t *testing.T) {
	for _, scenario := range []string{"card", "cash", "pro_bono", "refund_failure", "refund_write_failure", "email_failure", "transaction_failure", "seal_failure", "no_portal_account", "no_payment"} {
		t.Run(scenario, func(t *testing.T) {
			f, g := pmsCore(t)
			matter, contact := f.matter("No-Go PMS", "nogo@example.test", nil)
			var c *client
			if scenario != "no_portal_account" {
				c = pmsClient(t, f, contact, "nogo@example.test")
			}
			ctx := context.Background()
			p := testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal
			f.staff.must(200, "PATCH", "/api/v1/matters/"+matter, map[string]any{
				"intake_dob": "1980-01-02", "opposing_party": "Synthetic Opponent",
				"situation_brief": "Synthetic situation", "intake_flags": []string{"synthetic flag"}, "stage": "Intake",
			})
			before := f.staff.must(200, "GET", "/api/v1/matters/"+matter, nil)
			contactBefore, err := f.app.Store.Contact(ctx, domain.ID(contact))
			if err != nil {
				t.Fatal(err)
			}
			partiesBefore := f.app.Store.Parties(domain.ID(matter), "")
			// Same-named admin custom fields are independent and must survive No-Go.
			def, err := f.app.Practice.CreateField(ctx, testkit.Caller(t, f.app.Identity, f.admin.kit()).Principal, practice.FieldDef{RecordType: "matter", Key: "situation_brief", Label: "Custom situation", FieldType: "text"})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.app.Store.PutValue(ctx, practice.FieldValue{DefinitionID: def.ID, RecordType: "matter", RecordID: domain.ID(matter), Key: "situation_brief", Value: "custom value retained"}); err != nil {
				t.Fatal(err)
			}
			if scenario == "card" || scenario == "no_portal_account" || scenario == "refund_failure" || scenario == "refund_write_failure" || scenario == "email_failure" || scenario == "transaction_failure" || scenario == "seal_failure" {
				f.staff.must(200, "POST", "/api/v1/operating/pay", map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "matter_id": matter, "contact_id": contact})
			} else if scenario != "no_payment" {
				pay, err := f.app.Billing.CreatePayment(ctx, p, billing.PaymentInput{ContactID: domain.ID(contact), MatterID: domain.ID(matter), AmountCents: 100, Destination: billing.DestOperating, Method: "cash", Status: billing.PayCompleted, FeeType: "standard_consultation", IsProBono: scenario == "pro_bono"})
				if err != nil {
					t.Fatal(err)
				}
				_ = pay
			}
			if scenario == "refund_failure" {
				g.Script("refund_fail")
			}
			if scenario == "email_failure" {
				f.smtp.setReject(true)
			}
			var suClose func()
			if scenario == "transaction_failure" {
				su := f.superuser()
				suClose = func() { su.Close() }
				defer suClose()
				if _, err := su.Exec(`ALTER TABLE core.users ADD CONSTRAINT synthetic_no_lock CHECK(active=1) NOT VALID`); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "seal_failure" {
				su := f.superuser()
				defer su.Close()
				if _, err := su.Exec(`ALTER TABLE core.conflict_audit_records ADD CONSTRAINT synthetic_no_seal CHECK(sealed_at IS NULL) NOT VALID`); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "refund_write_failure" {
				su := f.superuser()
				defer su.Close()
				if _, err := su.Exec(`ALTER TABLE core.payments ADD CONSTRAINT synthetic_no_refund_record CHECK(status <> 'reversed') NOT VALID`); err != nil {
					t.Fatal(err)
				}
			}
			_, err = f.app.Practice.CreateConflict(ctx, p, practice.ConflictInput{Name: "No-Go PMS", Reason: "Synthetic conflict", Scope: "matter"})
			if err != nil {
				t.Fatal(err)
			}
			run, err := f.app.Practice.RunConflictCheck(ctx, p, domain.ID(matter), "No-Go PMS")
			if err != nil || len(run.Hits) == 0 {
				t.Fatalf("run %+v %v", run, err)
			}
			var hit practice.Hit
			if scenario != "email_failure" && scenario != "transaction_failure" && scenario != "seal_failure" {
				result := f.atty.must(200, "POST", "/api/v1/conflict-checks/"+string(run.ID)+"/decisions", map[string]any{"hit_id": run.Hits[0].ID, "decision": "no_go", "reason": "Synthetic no-go"})
				raw, _ := json.Marshal(result.json["no_go"])
				var sequence practice.NoGoResult
				if err = json.Unmarshal(raw, &sequence); err != nil {
					t.Fatal(err)
				}
				hit.NoGo = &sequence
			} else {
				hit, err = f.app.Practice.DecideConflict(ctx, p, run.Hits[0].ID, practice.DecisionNoGo, "Synthetic no-go")
			}
			if err != nil || hit.NoGo == nil {
				t.Fatalf("decision %+v %v", hit, err)
			}
			failed := scenario == "email_failure" || scenario == "transaction_failure" || scenario == "seal_failure"
			if hit.NoGo.Success == failed {
				t.Fatalf("unexpected sequence result %+v", hit.NoGo)
			}
			if !failed && scenario != "card" && len(hit.NoGo.Errors) == 0 {
				t.Fatalf("advisory errors missing: %+v", hit.NoGo)
			}
			wantRefund := 1
			if scenario == "cash" || scenario == "pro_bono" || scenario == "no_payment" {
				wantRefund = 0
			}
			if g.RefundCalls != wantRefund {
				t.Fatalf("refund calls %d", g.RefundCalls)
			}
			for _, value := range f.app.Store.Values(domain.ID(matter)) {
				if value.Value != "custom value retained" {
					t.Fatalf("custom field changed: %+v", value)
				}
			}
			after := f.staff.must(200, "GET", "/api/v1/matters/"+matter, nil)
			for _, key := range []string{"intake_dob", "opposing_party", "situation_brief", "intake_flags", "status", "intake_conflicts_result"} {
				if failed {
					if !reflect.DeepEqual(after.json[key], before.json[key]) {
						t.Fatalf("rollback %s: %v -> %v", key, before.json[key], after.json[key])
					}
				} else if key == "status" {
					if after.json[key] != "conflict_no_go" {
						t.Fatal(after.body)
					}
				} else if key == "intake_conflicts_result" {
					if after.json[key] != "no_go" {
						t.Fatal(after.body)
					}
				} else if key == "intake_flags" {
					if !reflect.DeepEqual(after.json[key], []any{}) {
						t.Fatal(after.body)
					}
				} else if after.json[key] != nil {
					t.Fatal(after.body)
				}
			}
			if after.json["stage"] != "Intake" {
				t.Fatal("admin stage changed", after.body)
			}
			stored, err := f.app.Store.Matter(ctx, domain.ID(matter))
			if err != nil || stored.Status != after.json["status"] {
				t.Fatalf("memory rollback: %+v %v", stored, err)
			}
			if !failed && f.count(`SELECT count(*) FROM core.matters WHERE id=$1 AND status='conflict_no_go' AND intake_conflicts_result='no_go' AND intake_dob IS NULL AND opposing_party IS NULL AND situation_brief IS NULL AND intake_flags='[]'`, matter) != 1 {
				t.Fatal("relational matter not purged")
			}
			contactAfter, err := f.app.Store.Contact(ctx, domain.ID(contact))
			if err != nil || !reflect.DeepEqual(contactBefore, contactAfter) || !reflect.DeepEqual(partiesBefore, f.app.Store.Parties(domain.ID(matter), "")) {
				t.Fatal("No-Go changed contact or parties")
			}
			wantActive := 0
			if failed {
				wantActive = 1
			}
			if f.count(`SELECT count(*) FROM core.users WHERE contact_id=$1 AND active=1`, contact) != wantActive {
				t.Fatal("portal lock atomicity")
			}
			audits := f.count(`SELECT count(*) FROM core.conflict_audit_records WHERE sealed_at IS NOT NULL`)
			if f.count(`SELECT count(*) FROM core.conflict_audit_records`) != audits {
				t.Fatal("unsealed audit survived failure")
			}
			if failed && wantRefund == 1 && !strings.Contains(strings.Join(hit.NoGo.Errors, ";"), "Refund issued:") {
				t.Fatalf("staff lack refund outcome: %+v", hit.NoGo)
			}
			if failed && audits != 0 || !failed && audits != 1 {
				t.Fatalf("sealed audit count %d", audits)
			}
			if scenario == "no_portal_account" {
				if len(hit.NoGo.Errors) == 0 || !strings.Contains(strings.Join(hit.NoGo.Errors, ";"), "portal account not found") {
					t.Fatalf("missing advisory: %+v", hit.NoGo)
				}
				var raw string
				if err := f.app.Pool.QueryRow(`SELECT body FROM core.conflict_audit_records`).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var record practice.NoGoAudit
				if err := json.Unmarshal([]byte(raw), &record); err != nil || record.AccountLockedAt != nil || record.AccountLockStatus != "not locked" || !strings.Contains(strings.Join(record.Advisories, ";"), "not locked") {
					t.Fatalf("lock audit: %+v %v", record, err)
				}
				if f.count(`SELECT count(*) FROM core.matters WHERE id=$1 AND status='conflict_no_go'`, matter) != 1 {
					t.Fatal("No-Go status not committed")
				}
			}
			if scenario == "refund_write_failure" {
				var raw string
				if err := f.app.Pool.QueryRow(`SELECT body FROM core.conflict_audit_records`).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var record practice.NoGoAudit
				if err := json.Unmarshal([]byte(raw), &record); err != nil || record.RefundConfirmationID == "" || record.RefundIssuedAt == nil || record.RefundAmountCents != 17500 || record.RefundError == "" {
					t.Fatalf("external refund evidence missing after payment update failed: %+v %v", record, err)
				}
			}
			if !failed {
				if len(f.smtp.to("nogo@example.test")) == 0 {
					t.Fatal("client not emailed")
				}
				if c != nil && c.do("GET", "/api/v1/me", nil).code == 200 {
					t.Fatal("locked portal session still authenticates")
				}
			}
			if f.count(`SELECT count(*) FROM core.trust_ledger`) != 0 {
				t.Fatal("No-Go touched trust")
			}
			// Ensure the refund remains recorded when later email/transaction steps fail.
			if wantRefund == 1 && scenario != "refund_failure" && scenario != "refund_write_failure" {
				if f.count(`SELECT count(*) FROM core.payments WHERE source='lawpay' AND status='reversed' AND refund_state='full' AND id IN (SELECT id FROM core.billing_records WHERE kind='payment' AND body::jsonb->>'reverse_reason'='Conflict No-Go refund')`) != 1 {
					t.Fatal("full refund not recorded")
				}
			}
		})
	}
}

func TestPMSCoreSessionIdentityAndAmountLimits(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("PMS identity", "identity@example.test", nil)
	c := pmsClient(t, f, contact, "identity@example.test")
	_, otherContact := f.matter("Other identity", "other.identity@example.test", nil)
	other := pmsClient(t, f, otherContact, "other.identity@example.test")
	token := portalInit(t, c, matter, nil)
	other.must(403, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token, "amount_cents": 100})
	c.must(401, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token + "tamper", "amount_cents": 100})
	for _, n := range []int{0, 99, 5000001} {
		c.must(422, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token, "amount_cents": n})
	}
	if g.Calls() != 0 {
		t.Fatal("invalid pay reached gateway")
	}
	f.staff.must(201, "POST", "/api/v1/payments", map[string]any{"contact_id": contact, "matter_id": matter, "amount_cents": 100, "destination": "operating", "method": "cash", "status": "pending"})
	var id string
	if err := f.app.Pool.QueryRow(`SELECT id FROM core.payments WHERE method='cash'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	f.staff.must(200, "POST", "/api/v1/payments/"+id+"/status", map[string]any{"status": "completed"})
	if f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND status='completed'`, id) != 1 {
		t.Fatal("manual status update regressed")
	}
}

func TestPMSRuntimeCredentialsRemainSealedAndRedacted(t *testing.T) {
	f, _ := pmsCore(t)
	api := f.admin.must(200, "GET", "/api/v1/settings", nil).body
	page := f.admin.must(200, "GET", "/admin?tab=payments", nil).body
	audit := f.admin.must(200, "GET", "/api/v1/audit-log?limit=200", nil).body
	if !strings.Contains(html.UnescapeString(page), "/hooks/lawpay?token=synthetic-hook") {
		t.Fatal("Payments tab lacks full webhook URL")
	}
	for _, other := range []string{api, audit, f.admin.must(200, "GET", "/admin?tab=security", nil).body} {
		if strings.Contains(other, "synthetic-hook") {
			t.Fatal("webhook token leaked outside Payments tab")
		}
	}
	for _, c := range []*client{f.staff, f.atty, f.acct} {
		c.must(403, "GET", "/admin?tab=payments", nil)
	}

	for _, key := range []string{"secret_key", "public_key", "operating_account", "trust_account", "webhook_token"} {
		var stored string
		if err := f.app.Pool.QueryRow(`SELECT value FROM core.settings WHERE key=$1`, "lawpay."+key).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(stored, "enc:v1:") {
			t.Fatalf("%s is not sealed", key)
		}
	}
	for _, secret := range []string{"synthetic-secret", "synthetic-public", "synthetic-op", "synthetic-trust"} {
		for _, body := range []string{api, page, audit} {
			if strings.Contains(body, secret) {
				t.Fatal("runtime credentials leaked")
			}
		}
	}
}

// pmsPendingPayment writes the async webhook fixture directly, without the generic create path.
func pmsPendingPayment(t *testing.T, f *fin, matter, contact, transaction string) billing.Payment {
	t.Helper()
	id, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	pay := billing.Payment{Payment: domain.Payment{Meta: domain.Meta{ID: id}, ContactID: domain.ID(contact), MatterID: domain.ID(matter), AmountCents: 100, Destination: billing.DestTrust, Method: "card", Status: billing.PayPending, ReferenceNumber: transaction, Source: billing.BuiltinLawPay}, TrustAccountID: domain.ID(f.account)}
	if err := billing.NewPostgres(f.app.Pool).PublishEvents().Put(context.Background(), "payment", string(id), pay); err != nil {
		t.Fatal(err)
	}
	return pay
}

func TestPMSCoreGenericPaymentRejectsLawPaySource(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Reserved source", "reserved@example.test", nil)
	for _, source := range []string{"lawpay", "LAWPAY", " \tLaWpAy\n", "\u2003lawpay\u00a0"} {
		f.staff.must(400, "POST", "/api/v1/payments", map[string]any{"contact_id": contact, "matter_id": matter, "amount_cents": 100, "destination": "operating", "method": "card", "source": source})
	}
	if f.count(`SELECT count(*) FROM core.payments`) != 0 || g.Calls() != 0 {
		t.Fatal("reserved source caused payment effects")
	}
}

func TestLawPayWebhookTokenAndJSONGate(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Token gate", "gate@example.test", nil)
	pay := pmsPendingPayment(t, f, matter, contact, "gate")
	var before string
	if err := f.app.Pool.QueryRow(`SELECT body FROM core.billing_records WHERE kind='payment' AND id=$1`, pay.ID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		query, ctype string
		want         int
	}{
		{"", "application/json", 401}, {"?token=wrong", "application/json", 401}, {"?token=synthetic-hook", "text/plain", 415}, {"?token=synthetic-hook", "", 415},
	} {
		res, err := http.Post(f.srv.URL+"/hooks/lawpay"+test.query, test.ctype, strings.NewReader(`{"id":"gate","status":"COMPLETED"}`))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != test.want {
			t.Fatalf("gate %q %q: %d", test.query, test.ctype, res.StatusCode)
		}
	}
	f.admin.must(200, "POST", "/api/v1/settings/lawpay.webhook_token/reset", nil)
	for _, query := range []string{"", "?token=synthetic-hook", "?token=wrong"} {
		res, err := http.Post(f.srv.URL+"/hooks/lawpay"+query, "application/json", strings.NewReader(`{"id":"gate","status":"COMPLETED"}`))
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Fatal("unset token accepted", res.StatusCode)
		}
	}
	var after string
	if err := f.app.Pool.QueryRow(`SELECT body FROM core.billing_records WHERE kind='payment' AND id=$1`, pay.ID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after || f.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_webhook_log'`) != 0 || f.count(`SELECT count(*) FROM core.trust_ledger`) != 0 || g.Calls() != 0 {
		t.Fatal("rejected webhook had effects")
	}
	page := f.admin.must(200, "GET", "/admin?tab=payments", nil)
	// With no token yet, opening the tab makes one. The old one stays refused.
	made := webhookAddress(page.body)
	if !strings.HasPrefix(made, f.srv.URL+"/hooks/lawpay?token=") || strings.Contains(made, "synthetic-hook") {
		t.Fatal("the tab made no webhook address", made)
	}
	for address, want := range map[string]int{made: 200, f.srv.URL + "/hooks/lawpay?token=synthetic-hook": 401} {
		res, err := http.Post(address, "application/json", strings.NewReader(`{"id":"made","status":"COMPLETED"}`))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatal("made address", want, res.StatusCode)
		}
	}
	f.admin.must(200, "PATCH", "/api/v1/settings/lawpay.webhook_token", map[string]any{"value": "synthetic hook+&?"})
	page = f.admin.must(200, "GET", "/admin?tab=payments", nil)
	if !strings.Contains(html.UnescapeString(page.body), f.srv.URL+"/hooks/lawpay?token=synthetic+hook%2B%26%3F") {
		t.Fatal("full escaped webhook URL missing")
	}
	for _, path := range []string{"/api/v1/settings", "/api/v1/settings/lawpay.webhook_token", "/api/v1/audit-log?limit=200"} {
		body := f.admin.must(200, "GET", path, nil).body
		if strings.Contains(body, "synthetic hook") || strings.Contains(body, "synthetic-hook") {
			t.Fatal("webhook token leaked", path)
		}
	}
	f.acct.must(403, "GET", "/admin?tab=payments", nil)
}

func TestLawPayMissedChargeUsesSystemMail(t *testing.T) {
	f, _ := pmsCore(t)
	matter, contact := f.matter("Missed operating charge", "missed@example.test", nil)
	f.admin.must(200, "PATCH", "/api/v1/settings/lawpay.missed_charge_email_extra", map[string]any{"value": "extra@example.test"})
	// Enroll a second admin to prove the recipient list includes every admin.
	_, _ = testkit.EnrollUser(t, f.app.Identity, f.srv.URL, f.admin.kit(), "Second Admin", "admin2@example.test", "", domain.RoleAdmin)
	su := f.superuser()
	defer su.Close()
	if _, err := su.Exec(`ALTER TABLE core.payments ADD CONSTRAINT synthetic_missing_charge CHECK (source <> 'lawpay') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	result := f.staff.must(500, "POST", "/api/v1/operating/pay", map[string]any{"token_id": fake.CardToken, "fee_type": "emergency_consultation", "expected_amount_cents": 50000, "matter_id": matter, "contact_id": contact})
	transaction := str(t, result.json, "lawpay_transaction_id")
	for _, to := range []string{adminEmail, attyEmail, "admin2@example.test", "extra@example.test"} {
		messages := f.smtp.to(to)
		found := 0
		for _, msg := range messages {
			if strings.Contains(msg.Data, "LawPay charge could not be recorded") {
				found++
				for _, part := range []string{"Missed operating charge", matter, contact, "$500.00", "operating", transaction, "Time:"} {
					if !strings.Contains(msg.Data, part) {
						t.Fatalf("mail missing %q: %s", part, msg.Data)
					}
				}
			}
		}
		if found != 1 {
			t.Fatalf("missed-charge messages to %s: %d", to, found)
		}
	}
	if f.count(`SELECT count(*) FROM core.payments`) != 0 || f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log'`) != 1 {
		t.Fatal("post-charge handling changed")
	}
}

func TestLawPayNoGoStaffSeeSuccessfulAdvisories(t *testing.T) {
	f, g := pmsCore(t)
	matter, _ := f.matter("Staff advisory", "advisory@example.test", nil)
	ctx := context.Background()
	p := testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal
	if _, err := f.app.Practice.CreateConflict(ctx, p, practice.ConflictInput{Name: "Staff advisory", Reason: "Synthetic conflict", Scope: "matter"}); err != nil {
		t.Fatal(err)
	}
	run, err := f.app.Practice.RunConflictCheck(ctx, p, domain.ID(matter), "Staff advisory")
	if err != nil || len(run.Hits) == 0 {
		t.Fatal("no conflict hit", err)
	}
	result := f.atty.must(200, "POST", "/practice/conflict-checks/"+string(run.ID)+"/decisions", url.Values{"hit_id": {string(run.Hits[0].ID)}, "decision": {"no_go"}, "reason": {"Synthetic no-go"}, "csrf": {f.atty.csrf}})
	for _, part := range []string{"No-Go succeeded", "No confirmed payment", "not locked", "Return to matter"} {
		if !strings.Contains(result.body, part) {
			t.Fatalf("staff missing %q: %s", part, result.body)
		}
	}
	if f.count(`SELECT count(*) FROM core.matters WHERE id=$1 AND status='conflict_no_go'`, matter) != 1 || f.count(`SELECT count(*) FROM core.audit_log WHERE entity='conflict_no_go'`) != 1 || g.RefundCalls != 0 {
		t.Fatal("advisories failed decision")
	}
}

func TestLawPayPaymentsSettingsApplyOnNextRequest(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Settings fees", "fees@example.test", nil)
	for key, value := range map[string]string{"lawpay.consult_fee_cents": "19900", "lawpay.emergency_fee_cents": "59900"} {
		f.admin.must(200, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": value})
	}
	for _, fee := range []string{"standard_consultation", "emergency_consultation"} {
		f.staff.must(200, "POST", "/api/v1/operating/pay", map[string]any{"token_id": fake.CardToken, "fee_type": fee, "expected_amount_cents": map[string]int{"standard_consultation": 19900, "emergency_consultation": 59900}[fee], "matter_id": matter, "contact_id": contact, "amount_cents": 1})
	}
	if len(g.Charges) != 2 || g.Charges[0].AccountID != "synthetic-op" || g.Charges[0].AmountCents != 19900 || g.Charges[1].AmountCents != 59900 {
		t.Fatalf("fees %+v", g.Charges)
	}
	config := f.staff.must(200, "GET", "/api/v1/payments/hosted-fields", nil)
	fees := config.json["fees"].(map[string]any)
	if fees["standard_consultation"] != float64(19900) || fees["emergency_consultation"] != float64(59900) {
		t.Fatal(config.body)
	}
	page := f.admin.must(200, "GET", "/admin?tab=payments", nil)
	for _, key := range []string{"emergency_fee_cents", "min_deposit_cents", "max_deposit_cents", "pay_session_minutes", "webhook_token", "missed_charge_email_extra"} {
		if !strings.Contains(page.body, "lawpay."+key) {
			t.Fatal("Payments setting missing", key)
		}
	}
}

func TestOperatingExpectedPriceThroughMCP(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Confirmed consultation price", "confirmed-price@example.test", nil)
	body := map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "matter_id": matter, "contact_id": contact}
	key := "confirmed-mcp"
	call := func() resp {
		return f.staff.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "chargeOperatingFee", "arguments": map[string]any{"body": body, "idempotency_key": key}}})
	}
	body["expected_amount_cents"] = 15000
	refused := call()
	result, ok := refused.json["result"].(map[string]any)
	if !ok || result["isError"] != true {
		t.Fatal(refused.body)
	}
	content, ok := result["structuredContent"].(map[string]any)
	if !ok || content["code"] != "consult_fee_changed" {
		t.Fatal(refused.body)
	}
	details, ok := content["details"].(map[string]any)
	if !ok || details["amount_cents"] != float64(17500) || details["enabled"] != true {
		t.Fatal(refused.body)
	}
	if g.ChargeCalls != 0 || f.count(`SELECT count(*) FROM core.payments`) != 0 || f.count(`SELECT count(*) FROM core_idempotency WHERE operation='chargeOperatingFee'`) != 0 {
		t.Fatal("MCP mismatch called LawPay or recorded data")
	}
	body["expected_amount_cents"] = 17500
	first := call()
	if strings.Contains(first.body, `"isError":true`) || !strings.Contains(first.body, "payment_id") || g.ChargeCalls != 1 {
		t.Fatal(first.body)
	}
	f.admin.must(200, "PATCH", "/api/v1/settings/lawpay.consult_fee_cents", map[string]any{"value": 19100})
	if replay := call(); replay.body != first.body || g.ChargeCalls != 1 {
		t.Fatal(replay.body)
	}
	body["fee_type"] = "emergency_consultation"
	if changed := call(); !strings.Contains(changed.body, "idempotency_conflict") || g.ChargeCalls != 1 {
		t.Fatal(changed.body)
	}
	key = "omitted-mcp"
	body["fee_type"] = "standard_consultation"
	delete(body, "expected_amount_cents")
	omitted := call()
	if strings.Contains(omitted.body, `"isError":true`) || !strings.Contains(omitted.body, `"amount_cents":19100`) || g.ChargeCalls != 2 {
		t.Fatal(omitted.body)
	}
}
