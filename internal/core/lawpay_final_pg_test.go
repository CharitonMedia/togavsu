package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

func TestFinalNoGoGuardsAndRepeat(t *testing.T) {
	for _, scenario := range []string{"no_email", "no_mail", "bad_mail_security", "blank_mail_security", "mark_write_failure", "email_failure", "seal_failure", "reversal_failure"} {
		t.Run(scenario, func(t *testing.T) {
			f, g := pmsCore(t)
			ctx := context.Background()
			email := "final-nogo@example.test"
			if scenario == "no_email" {
				email = ""
			}
			matter, contact := f.matter("Final No-Go", email, nil)
			p := testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal
			f.staff.must(200, "POST", "/api/v1/operating/pay", map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "matter_id": matter, "contact_id": contact})
			// Keep an older completed consultation: a repeated decision must not refund it.
			f.staff.must(200, "POST", "/api/v1/operating/pay", map[string]any{"token_id": fake.CardToken, "fee_type": "emergency_consultation", "expected_amount_cents": 50000, "matter_id": matter, "contact_id": contact})
			_, err := f.app.Practice.CreateConflict(ctx, p, practice.ConflictInput{Name: "Final conflict", Reason: "private attorney explanation"})
			if err != nil {
				t.Fatal(err)
			}
			run, err := f.app.Practice.RunConflictCheck(ctx, p, domain.ID(matter), "Final conflict")
			if err != nil || len(run.Hits) == 0 {
				t.Fatalf("%+v %v", run, err)
			}
			hitID := run.Hits[0].ID
			su := f.superuser()
			defer su.Close()
			constraint := ""
			switch scenario {
			case "no_mail":
				f.admin.must(200, "PATCH", "/api/v1/settings/mail.smtp_host", map[string]any{"value": ""})
			case "bad_mail_security":
				// A stored value the send would refuse, as a damaged or hand-edited row.
				f.admin.must(200, "PATCH", "/api/v1/settings/mail.smtp_security", map[string]any{"value": "implicit_tls"})
				if _, err := su.Exec(`UPDATE core.settings SET value = 'bogus' WHERE key = 'mail.smtp_security'`); err != nil {
					t.Fatal(err)
				}
			case "blank_mail_security":
				// The settings page can't save a blank; a direct database edit can.
				f.admin.must(200, "PATCH", "/api/v1/settings/mail.smtp_security", map[string]any{"value": "implicit_tls"})
				if _, err := su.Exec(`UPDATE core.settings SET value = '' WHERE key = 'mail.smtp_security'`); err != nil {
					t.Fatal(err)
				}
			case "email_failure":
				f.smtp.setReject(true)
			case "mark_write_failure":
				constraint = `ALTER TABLE core.billing_records ADD CONSTRAINT final_failure CHECK(kind <> 'payment' OR body::jsonb->>'refund_started_at' IS NULL) NOT VALID`
			case "seal_failure":
				constraint = `ALTER TABLE core.conflict_audit_records ADD CONSTRAINT final_failure CHECK(sealed_at IS NULL) NOT VALID`
			case "reversal_failure":
				constraint = `ALTER TABLE core.payments ADD CONSTRAINT final_failure CHECK(status <> 'reversed') NOT VALID`
			}
			if constraint != "" {
				if _, err := su.Exec(constraint); err != nil {
					t.Fatal(err)
				}
			}
			before := f.count(`SELECT count(*) FROM core.practice_records WHERE kind='review'`)
			hit, err := f.app.Practice.DecideConflict(ctx, p, hitID, practice.DecisionNoGo, "private attorney explanation")
			if scenario == "blank_mail_security" && (err == nil || !strings.Contains(err.Error(), "mail.smtp_security") || !strings.Contains(err.Error(), "saved blank")) {
				t.Fatalf("a saved blank Mail encryption setting gave %v, want the saved blank error", err)
			}
			if scenario == "no_email" || scenario == "no_mail" || scenario == "bad_mail_security" || scenario == "blank_mail_security" {
				if err == nil || g.RefundCalls != 0 || f.count(`SELECT count(*) FROM core.practice_records WHERE kind='review'`) != before || f.count(`SELECT count(*) FROM core.conflict_audit_records`) != 0 || f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment' AND body::jsonb->>'refund_started_at' IS NOT NULL`) != 0 {
					t.Fatalf("preflight changed state: %+v %v refunds=%d", hit, err, g.RefundCalls)
				}
				return
			}
			if err != nil || hit.NoGo == nil {
				t.Fatalf("%+v %v", hit, err)
			}
			if scenario == "mark_write_failure" {
				if g.RefundCalls != 0 || f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment' AND body::jsonb->>'refund_started_at' IS NOT NULL`) != 0 {
					t.Fatal("failed mark reached gateway")
				}
				return
			}
			if g.RefundCalls != 1 || f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment' AND body::jsonb->>'refund_started_at' IS NOT NULL`) != 1 {
				t.Fatal("mark/refund missing")
			}
			if scenario == "reversal_failure" {
				if !hit.NoGo.Success || !strings.Contains(strings.Join(hit.NoGo.Errors, ";"), "No-Go refund") {
					t.Fatalf("missing staff refund receipt: %+v", hit.NoGo)
				}
				var log string
				if err := f.app.Pool.QueryRow(`SELECT body FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'error_code'='PAY-NOGO-WRITE'`).Scan(&log); err != nil || !strings.Contains(log, "No-Go refund") {
					t.Fatalf("refund log %s %v", log, err)
				}
				if f.count(`SELECT count(*) FROM core.payments WHERE status='reversed'`) != 0 {
					t.Fatal("failed reversal persisted")
				}

				var raw string
				if err := f.app.Pool.QueryRow(`SELECT body FROM core.conflict_audit_records WHERE id=$1`, hit.NoGo.AuditRecordID).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var record practice.NoGoAudit
				if err := json.Unmarshal([]byte(raw), &record); err != nil {
					t.Fatal(err)
				}
				if record.RefundConfirmationID == "" {
					t.Fatal(raw)
				}
				// Email must identify the refund and receipt, not an approved charge.
				for _, addr := range []string{adminEmail, attyEmail} {
					found := false
					for _, mail := range f.smtp.to(addr) {
						if strings.Contains(mail.Data, "No-Go refund") && strings.Contains(mail.Data, record.RefundConfirmationID) {
							found = true
						}
					}
					if !found {
						t.Fatalf("No-Go refund mail missing for %s", addr)
					}
				}
			} else if hit.NoGo.Success {
				t.Fatalf("failure committed: %+v", hit.NoGo)
			}
			if scenario == "email_failure" {
				f.smtp.setReject(false)
			}
			if scenario == "seal_failure" {
				if _, err := su.Exec(`ALTER TABLE core.conflict_audit_records DROP CONSTRAINT final_failure`); err != nil {
					t.Fatal(err)
				}
			}
			var original practice.NoGoPayment
			selected, err := f.app.Billing.NoGoConsultPayment(ctx, domain.ID(matter))
			if err != nil || selected == nil {
				t.Fatalf("%+v %v", selected, err)
			}
			original = *selected
			again, err := f.app.Practice.DecideConflict(ctx, p, hitID, practice.DecisionNoGo, "private attorney explanation")
			if err != nil || again.NoGo == nil || !again.NoGo.Success || g.RefundCalls != 1 {
				t.Fatalf("repeat %+v %v refunds=%d", again, err, g.RefundCalls)
			}
			var raw []byte
			if err := f.app.Pool.QueryRow(`SELECT body FROM core.conflict_audit_records WHERE id=$1`, again.NoGo.AuditRecordID).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var audit practice.NoGoAudit
			if err := json.Unmarshal(raw, &audit); err != nil {
				t.Fatal(err)
			}
			if scenario == "reversal_failure" {
				if audit.RefundError != "refund outcome unknown: check the LawPay console" || audit.RefundIssuedAt != nil {
					t.Fatalf("unknown outcome: %+v", audit)
				}
			} else if audit.RefundConfirmationID != original.RefundConfirmationID || audit.RefundAmountCents != original.AmountCents || audit.RefundIssuedAt == nil || !audit.RefundIssuedAt.Equal(*original.RefundedAt) {
				t.Fatalf("receipt not reused: %+v %+v", audit, original)
			}
		})
	}
}

// Staff and admins record a No-Go and read its reason, as attorneys do. Accountants and
// clients can't decide a conflict, and the reason stays hidden from them.
func TestFinalNoGoAttorneyOnlyAndRedaction(t *testing.T) {
	f, _ := pmsCore(t)
	ctx := context.Background()
	matter, contact := f.matter("Attorney-only No-Go", "attorney-nogo@example.test", nil)
	p := testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal
	_, err := f.app.Practice.CreateConflict(ctx, p, practice.ConflictInput{Name: "Private conflict", Reason: "never disclose this reason"})
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.app.Practice.RunConflictCheck(ctx, p, domain.ID(matter), "Private conflict")
	if err != nil || len(run.Hits) == 0 {
		t.Fatalf("%+v %v", run, err)
	}
	body := map[string]any{"hit_id": run.Hits[0].ID, "decision": "no_go", "reason": "never disclose this reason"}
	clientSession := pmsClient(t, f, contact, "no-go-client-refusal@example.test")
	for _, c := range []*client{f.acct, clientSession} {
		c.must(403, "POST", "/api/v1/conflict-checks/"+string(run.ID)+"/decisions", body)
		pr := testkit.Caller(t, f.app.Identity, c.kit()).Principal
		if _, err := f.app.Practice.DecideConflict(ctx, pr, run.Hits[0].ID, practice.DecisionNoGo, "never disclose this reason"); err == nil {
			t.Fatal("an accountant or client decision was accepted")
		}
	}
	// A staff member records the No-Go.
	f.staff.must(200, "POST", "/api/v1/conflict-checks/"+string(run.ID)+"/decisions", body)
	for _, c := range []*client{f.admin, f.atty, f.staff} {
		res := c.must(200, "GET", "/api/v1/conflict-checks?matter_id="+matter, nil)
		if !strings.Contains(res.body, "never disclose this reason") {
			t.Fatalf("a firm person can't read the reason: %s", res.body)
		}
		for _, path := range []string{"/api/v1/matters/" + matter + "/history", "/api/v1/matters/" + matter + "/timeline"} {
			c.must(200, "GET", path, nil)
		}
	}
	staffPage := f.staff.must(200, "GET", "/practice/matters/"+matter+"?tab=conflicts", nil)
	if !strings.Contains(staffPage.body, "No confirmed payment") {
		t.Fatal("staff page lacks the recorded outcome", staffPage.body)
	}
	staffChecks := f.staff.must(200, "GET", "/api/v1/conflict-checks?matter_id="+matter, nil)
	if !strings.Contains(staffChecks.body, "audit_record_id") || !strings.Contains(staffChecks.body, "No confirmed payment") {
		t.Fatal("staff lack the recorded refund outcome", staffChecks.body)
	}
	if r := f.acct.do("GET", "/api/v1/conflict-checks?matter_id="+matter, nil); strings.Contains(r.body, "never disclose this reason") {
		t.Fatalf("an accountant read the reason: %d %s", r.code, r.body)
	}
	if r := clientSession.do("GET", "/api/v1/conflict-checks?matter_id="+matter, nil); strings.Contains(r.body, "never disclose this reason") {
		t.Fatalf("a client read the reason: %d %s", r.code, r.body)
	}
	rpc := f.admin.must(200, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "listConflictChecks", "arguments": map[string]any{"query": map[string]any{"matter_id": matter}}}})
	if !strings.Contains(rpc.body, "never disclose this reason") || strings.Contains(rpc.body, `"isError":true`) || !strings.Contains(rpc.body, "audit_record_id") {
		t.Fatal(rpc.body)
	}
}

const finalPortalManifest = `id: final-portal
name: Synthetic portal
version: "1.0.0"
author: Synthetic
container:
  image: ghcr.io/example/final-portal
  digest: sha256:4444444444444444444444444444444444444444444444444444444444444444
  port: 8080
permissions:
  - scope: matters:read
  - scope: payments:read
  - scope: payments:write
  - scope: trust:write
`

func TestFinalPayRoutesScopesProcessorAndClientWriteLimits(t *testing.T) {
	g := fake.NewLawPay()
	x := newExt(t, func(c *Config) { c.LawPayGateway = func(string, string) adapters.LawPay { return g } })
	ctx := context.Background()
	x.trustKey("Final synthetic key", x.priv.Public().(ed25519.PublicKey))
	inbox := &processorInbox{}
	for _, manifest := range []string{finalPortalManifest, extProcessorManifest} {
		id := "final-portal"
		if manifest == extProcessorManifest {
			id = "pay-proc"
		}
		x.rt.Handle(id, inbox)
		if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(manifest))); problem != "" {
			t.Fatal(problem)
		}
		x.approveOnTab(id)
	}
	for key, value := range map[string]string{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "17500", "lawpay.emergency_fee_cents": "50000", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "final-public-key", "lawpay.operating_account": "synthetic-op", "lawpay.trust_account": "synthetic-trust", "lawpay.core_trust_account": x.account} {
		x.admin.must(200, "PATCH", "/api/v1/settings/"+key, map[string]any{"value": value})
	}
	matter, contact := x.matter("Final portal", "final-portal@example.test", nil)
	c := pmsClient(t, x.fin, contact, "final-portal@example.test")
	ct, err := x.app.Modules.IssueContext(ctx, x.principal(c), "final-portal", domain.ID(matter))
	if err != nil {
		t.Fatal(err)
	}
	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last("final-portal").Secrets["togavsu_api_token"]
	call := func(code int, method, path string, body any) resp {
		t.Helper()
		r := bot.do(method, path, body, modules.ContextHeader, ct.Token)
		if r.code != code {
			t.Fatalf("%s %s: %d %s", method, path, r.code, r.body)
		}
		return r
	}
	initBody := map[string]any{"purpose": "trust_deposit", "matter_id": matter, "amount_cents": 100}
	call(200, "GET", "/api/v1/payments/hosted-fields", nil)
	r := call(200, "POST", "/api/v1/portal/pay/init", initBody)
	if strings.Contains(r.body, "final-public-key") {
		t.Fatal("init leaked public key")
	}
	token := str(t, r.json, "session_token")
	call(200, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token, "amount_cents": 100})
	call(204, "POST", "/api/v1/portal/pay/client-error", map[string]any{"matter_id": matter, "error_code": "final-test"})
	call(200, "POST", "/api/v1/operating/pay", map[string]any{"matter_id": matter, "contact_id": contact, "token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "amount_cents": 1})
	if g.ChargeCalls != 2 || g.Charges[1].AmountCents != 17500 {
		t.Fatalf("charges %+v", g.Charges)
	}
	page := c.must(200, "GET", "/portal/pay?matter_id="+matter, nil)
	if strings.Contains(page.body, "final-public-key") {
		t.Fatal("HTML leaked public key")
	}
	if config := c.must(200, "GET", "/api/v1/payments/hosted-fields", nil); config.json["public_key"] != "final-public-key" {
		t.Fatal(config.body)
	}
	// Service principals may read public Hosted Fields configuration; the other routes still require their viewer or intake context.
	for _, route := range []struct {
		method, path string
		body         any
	}{{"POST", "/api/v1/portal/pay/init", initBody}, {"POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token}}, {"POST", "/api/v1/portal/pay/client-error", map[string]any{"error_code": "wrong"}}, {"POST", "/api/v1/operating/pay", map[string]any{"fee_type": "standard_consultation", "expected_amount_cents": 17500, "token_id": fake.CardToken}}, {"GET", "/api/v1/payments/hosted-fields", nil}} {
		want := 403
		if route.path == "/api/v1/operating/pay" {
			want = 400
		} // pre-matter service calls require a contact/intake reference
		if route.path == "/api/v1/payments/hosted-fields" {
			want = 200
		}
		if r := bot.do(route.method, route.path, route.body); r.code != want {
			t.Fatalf("viewerless %s: %d %s", route.path, r.code, r.body)
		}
	}
	for _, route := range []struct {
		path string
		body any
	}{{"/api/v1/payments", map[string]any{"matter_id": matter, "contact_id": contact, "amount_cents": 100, "destination": "operating", "method": "cash"}}, {"/api/v1/trust-ledger", map[string]any{"matter_id": matter, "client_id": contact, "trust_account_id": x.account, "entry_type": "deposit", "amount_cents": 100, "method": "cash", "description": "refuse"}}} {
		for _, module := range []bool{false, true} {
			if module {
				call(403, "POST", route.path, route.body)
			} else {
				c.must(403, "POST", route.path, route.body)
			}
		}
	}
	// Payment and trust service checks also refuse delegated clients without an HTTP router.
	for _, source := range []domain.ActorSource{domain.SourceUI, domain.SourceModule} {
		p := x.principal(c)
		p.Source = source
		p.Scopes = []string{"payments:write", "trust:write"}
		if source == domain.SourceModule {
			p.ModuleID = "final-portal"
		}
		_, err := x.app.Billing.CreatePayment(ctx, p, billing.PaymentInput{MatterID: domain.ID(matter), ContactID: domain.ID(contact), AmountCents: 100, Destination: "operating", Method: "cash"})
		if err == nil {
			t.Fatal("client service wrote payment")
		}
		_, err = x.app.Trust.Post(ctx, p, trust.PostInput{MatterID: domain.ID(matter), ClientID: domain.ID(contact), TrustAccountID: domain.ID(x.account), AmountCents: 100, EntryType: "deposit", Method: "cash", Description: "refuse"}, "")
		if err == nil {
			t.Fatal("client service posted trust")
		}
	}
	// Removing either write scope refuses both portal operations; hosted config needs read.
	originalToken := bot.bearer
	for _, scope := range []string{"payments:write", "trust:write", "payments:read"} {
		have := []string{}
		for _, s := range []string{"payments:write", "trust:write", "payments:read", "matters:read"} {
			if s != scope {
				have = append(have, s)
			}
		}
		issued, err := x.app.Identity.IssueToken(ctx, testkit.Caller(t, x.app.Identity, x.admin.kit()), identity.Issue{Name: "Final limited module", ModuleID: "final-portal", Scopes: have, Approved: have})
		if err != nil {
			t.Fatal(err)
		}
		bot.bearer = issued.Secret
		if scope == "payments:read" {
			call(403, "GET", "/api/v1/payments/hosted-fields", nil)
		} else {
			call(403, "POST", "/api/v1/portal/pay/init", initBody)
			call(403, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token})
			if scope == "payments:write" {
				call(403, "POST", "/api/v1/portal/pay/client-error", map[string]any{"error_code": "scope"})
				call(403, "POST", "/api/v1/operating/pay", map[string]any{"fee_type": "standard_consultation", "expected_amount_cents": 17500, "token_id": fake.CardToken})
			}
		}
	}
	bot.bearer = originalToken

	x.admin.must(200, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": "pay-proc"})
	if config := x.staff.must(200, "GET", "/api/v1/payments/hosted-fields", nil); config.json["processor"] != "pay-proc" {
		t.Fatal("staff did not receive the selected processor", config.body)
	}
	if res := call(200, "POST", "/api/v1/portal/pay/init", initBody); res.json["processor"] != "pay-proc" {
		t.Fatal(res.body)
	}
	if res := call(200, "POST", "/api/v1/operating/pay", map[string]any{"matter_id": matter, "contact_id": contact, "fee_type": "emergency_consultation", "expected_amount_cents": 50000}); res.json["processor"] != "pay-proc" || num(t, res.json, "amount_cents") != 50000 {
		t.Fatal(res.body)
	}
	call(409, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token, "amount_cents": 100})
	init := call(201, "POST", "/api/v1/payments/processor-initializations", map[string]any{"processor_module_id": "pay-proc", "matter_id": matter, "contact_id": contact, "amount_cents": 100, "destination": "trust", "trust_account_id": x.account})
	if init.json["processor_module_id"] != "pay-proc" || g.ChargeCalls != 2 {
		t.Fatal(init.body)
	}
	if _, err := x.app.Modules.Deliver(ctx); err != nil {
		t.Fatal(err)
	}
	_, grant := inbox.last(t)
	proc := newClient(t, x.srv.URL)
	proc.bearer = x.rt.Last("pay-proc").Secrets["togavsu_api_token"]
	paid := proc.do("POST", "/api/v1/payments", map[string]any{"matter_id": matter, "contact_id": contact, "amount_cents": 100, "destination": "trust", "trust_account_id": x.account, "method": "card", "reference_number": "module-charge", "status": "completed"}, billing.ProcessorHeader, grant)
	if paid.code != 201 {
		t.Fatalf("processor charge continuation: %d %s", paid.code, paid.body)
	}
}
