package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestCheckpoint8ClientAndStaffPaymentErrorLogging(t *testing.T) {
	f, _ := pmsCore(t)
	matter, contact := f.matter("Error logging", "errors@example.test", nil)
	payer := pmsClient(t, f, contact, "errors@example.test")
	for _, c := range []*client{payer, f.staff, f.atty, f.admin} {
		for _, code := range []string{"PAY-101", "PAY-104", "PAY-105", "PAY-INIT"} {
			c.must(204, "POST", "/api/v1/portal/pay/client-error", map[string]any{"matter_id": matter, "error_code": code, "error_message": "synthetic browser failure", "page_url": "/billing/take-payment"})
		}
	}
	if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'matter_id'=$1`, matter) != 16 {
		t.Fatal("browser errors were not persisted with matter scope")
	}
	body := map[string]any{"matter_id": matter, "error_code": "PAY-105"}
	f.acct.must(403, "POST", "/api/v1/portal/pay/client-error", body)
	f.staff.must(400, "POST", "/api/v1/portal/pay/client-error", map[string]any{"error_code": "PAY-INIT"})
	f.admin.must(200, "PUT", "/api/v1/matters/"+matter+"/wall", map[string]any{"user_ids": []string{string(testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal.UserID)}})
	if r := f.staff.do("POST", "/api/v1/portal/pay/client-error", body); r.code == 204 {
		t.Fatal("staff logged against walled matter")
	}
	if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log'`) != 16 {
		t.Fatal("denied errors were stored")
	}
}

type checkpoint8CancelGateway struct {
	adapters.LawPay
	cancel context.CancelFunc
}

func (g checkpoint8CancelGateway) Charge(ctx context.Context, in adapters.ChargeRequest) (adapters.Transaction, error) {
	tx, err := g.LawPay.Charge(ctx, in)
	if err == nil {
		g.cancel()
	}
	return tx, err
}

func TestCheckpoint8ApprovedChargeSurvivesCancellation(t *testing.T) {
	for _, path := range []string{"portal", "consult", "intake"} {
		for _, fail := range []bool{false, true} {
			name := path + map[bool]string{false: "-recorded", true: "-write-failed"}[fail]
			t.Run(name, func(t *testing.T) {
				f, g := pmsCore(t)
				matter, contact := f.matter("Canceled approved charge", "cancel@example.test", nil)
				payer := pmsClient(t, f, contact, "cancel@example.test")
				p := testkit.Caller(t, f.app.Identity, f.staff.kit()).Principal
				cp := testkit.Caller(t, f.app.Identity, payer.kit()).Principal
				token := portalInit(t, payer, matter, nil)
				if fail {
					su := f.superuser()
					defer su.Close()
					query := `ALTER TABLE core.payments ADD CONSTRAINT checkpoint8_failure CHECK(source <> 'lawpay') NOT VALID`
					if path == "intake" {
						query = `ALTER TABLE core.billing_records ADD CONSTRAINT checkpoint8_failure CHECK(kind <> 'operating_payment') NOT VALID`
					}
					if _, err := su.Exec(query); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				f.app.openLawPay(func(string, string) adapters.LawPay { return checkpoint8CancelGateway{LawPay: g, cancel: cancel} }, testKey)
				var result billing.PayResult
				var err error
				if path == "portal" {
					amount := domain.Cents(100)
					result, err = f.app.Billing.PortalPay(ctx, cp, billing.PayInput{TokenID: fake.CardToken, SessionToken: token, AmountCents: &amount}, "synthetic")
				} else {
					var tx adapters.Transaction
					tx, err = f.app.Billing.CreateOperatingCharge(ctx, p, fake.CardToken, "standard_consultation")
					if err != nil {
						t.Fatal(err)
					}
					if path == "intake" {
						p.ModuleID = "synthetic-intake"
						result, err = f.app.Billing.RecordIntakePayment(ctx, p, domain.ID(contact), "cancel-intake", "standard_consultation", tx)
					} else {
						result, err = f.app.Billing.RecordConsultPayment(ctx, p, domain.ID(contact), domain.ID(matter), "standard_consultation", tx)
					}
				}
				if ctx.Err() != context.Canceled || g.ChargeCalls != 1 {
					t.Fatalf("cancellation or gateway mismatch: %v %d", ctx.Err(), g.ChargeCalls)
				}
				if !fail {
					if err != nil || !result.OK {
						t.Fatalf("approved payment lost: %+v %v", result, err)
					}
					table := `SELECT count(*) FROM core.payments WHERE source='lawpay'`
					if path == "intake" {
						table = `SELECT count(*) FROM core.billing_records WHERE kind='operating_payment'`
					}
					if f.count(table) != 1 {
						t.Fatal("payment not durable")
					}
					if path == "portal" && f.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id=$1`, matter) != 1 {
						t.Fatal("trust deposit missing")
					}
				} else {
					var pe *billing.PaymentError
					if !errors.As(err, &pe) || pe.Code != "post_charge_write_failed" || pe.TransactionID == "" {
						t.Fatalf("lost failure receipt: %v", err)
					}
					if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'error_code'='PAY-DB-POST'`) != 1 {
						t.Fatal("canceled diagnostic not durable")
					}
					if f.count(`SELECT count(*) FROM core.payments`)+f.count(`SELECT count(*) FROM core.trust_ledger`)+f.count(`SELECT count(*) FROM core.billing_records WHERE kind='operating_payment'`) != 0 {
						t.Fatal("failure left money rows")
					}
					for _, addr := range []string{adminEmail, attyEmail} {
						if path == "intake" && addr == attyEmail {
							continue
						}
						found := false
						for _, mail := range f.smtp.to(addr) {
							if strings.Contains(mail.Data, pe.TransactionID) && strings.Contains(mail.Data, "could not record") {
								found = true
							}
						}
						if !found {
							t.Fatalf("canceled missed-charge email absent for %s", addr)
						}
					}
				}
			})
		}
	}
}

func TestCheckpoint8NoGoIntakeReadSurfaces(t *testing.T) {
	f, _ := pmsCore(t)
	ctx := context.Background()
	_, contact := f.matter("Privacy contact", "privacy@example.test", nil)
	atty := testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal
	values := []string{"1974-08-19", "private-opponent-8", "private-situation-8", "private-flag-8", "1981-05-27", "updated-opponent-8", "updated-situation-8", "updated-flag-8"}
	check := func(label string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range values {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("%s leaked %s: %s", label, secret, raw)
			}
		}
	}
	dob, opponent, brief := &values[0], &values[1], &values[2]
	in := practice.MatterInput{Name: "Privacy snapshot", PracticeAreaID: domain.ID(f.area), IdempotencyKey: "privacy-create", IntakeDOB: &dob, OpposingParty: &opponent, SituationBrief: &brief, IntakeFlags: []string{values[3]}}
	m, err := f.app.Practice.CreateMatter(ctx, atty, in)
	if err != nil {
		t.Fatal(err)
	}
	matter := string(m.ID)
	if _, err = f.app.Practice.AddParty(ctx, atty, m.ID, practice.PartyInput{ContactID: domain.ID(contact), Role: "client", Primary: true}); err != nil {
		t.Fatal(err)
	}
	reopen := func() resp {
		t.Helper()
		r := f.atty.do("POST", "/api/v1/matters/"+matter+"/reopen", map[string]any{"reason": "synthetic reopen"}, "Idempotency-Key", "privacy-reopen")
		if r.code != 200 {
			t.Fatal(r.body)
		}
		return r
	}
	// Persist both Go-record and API-document snapshots before the purge.
	if _, _, err = f.app.Practice.CloseMatter(ctx, atty, m.ID, practice.CloseInput{Reason: "synthetic close", Acknowledge: true, IdempotencyKey: "privacy-close"}); err != nil {
		t.Fatal(err)
	}
	reopen()
	f.atty.must(200, "PATCH", "/api/v1/matters/"+matter, map[string]any{"intake_dob": values[4], "opposing_party": values[5], "situation_brief": values[6], "intake_flags": []string{values[7]}})
	var auditRaw string
	if err = f.app.Pool.QueryRow(`SELECT COALESCE(string_agg(old_value || new_value,''),'') FROM core.audit_log WHERE entity='matter' AND entity_id=$1`, matter).Scan(&auditRaw); err != nil {
		t.Fatal(err)
	}
	check("stored audit before purge", auditRaw)
	if _, err = f.app.Practice.CreateConflict(ctx, atty, practice.ConflictInput{Name: "Privacy conflict", Reason: "private conflict reason"}); err != nil {
		t.Fatal(err)
	}
	run, err := f.app.Practice.RunConflictCheck(ctx, atty, m.ID, "Privacy conflict")
	if err != nil || len(run.Hits) == 0 {
		t.Fatalf("%+v %v", run, err)
	}
	// A failed seal must roll back the live purge and every replay edit together.
	su := f.superuser()
	defer su.Close()
	if _, err = su.Exec(`ALTER TABLE core.conflict_audit_records ADD CONSTRAINT checkpoint8_seal CHECK(sealed_at IS NULL) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	hit, err := f.app.Practice.DecideConflict(ctx, atty, run.Hits[0].ID, practice.DecisionNoGo, "private conflict reason")
	if err != nil || hit.NoGo == nil || hit.NoGo.Success {
		t.Fatalf("failed seal committed: %+v %v", hit, err)
	}
	current, err := f.app.Practice.GetMatter(ctx, atty, m.ID)
	if err != nil || current.Matter.SituationBrief == nil || *current.Matter.SituationBrief != values[6] {
		t.Fatalf("failed seal lost intake: %+v %v", current, err)
	}
	var snapshot []byte
	if err = f.app.Pool.QueryRow(`SELECT body FROM core.practice_records WHERE kind='idem' AND id='privacy-create'`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	var saved struct{ Body []byte }
	if err = json.Unmarshal(snapshot, &saved); err != nil || !strings.Contains(string(saved.Body), values[2]) {
		t.Fatalf("failed seal lost snapshot: %s %v", saved.Body, err)
	}
	if _, err = su.Exec(`ALTER TABLE core.conflict_audit_records DROP CONSTRAINT checkpoint8_seal`); err != nil {
		t.Fatal(err)
	}
	hit, err = f.app.Practice.DecideConflict(ctx, atty, run.Hits[0].ID, practice.DecisionNoGo, "private conflict reason")
	if err != nil || hit.NoGo == nil || !hit.NoGo.Success {
		t.Fatalf("No-Go: %+v %v", hit, err)
	}
	if f.count(`SELECT count(*) FROM core.conflict_audit_records WHERE id=$1 AND sealed_at IS NOT NULL`, hit.NoGo.AuditRecordID) != 1 {
		t.Fatal("seal absent")
	}
	// Live data, history, feeds, search, exports and both dispatchers.
	for _, c := range []*client{f.atty, f.staff, f.admin} {
		for _, path := range []string{"/api/v1/matters/" + matter, "/api/v1/matters", "/api/v1/matters/" + matter + "/history", "/api/v1/matters/" + matter + "/timeline", "/api/v1/events", "/api/v1/reports/matters?format=csv", "/practice/matters/" + matter} {
			check(path, c.must(200, "GET", path, nil).body)
		}
	}
	check("audit API", f.admin.must(200, "GET", "/api/v1/audit-log?entity_type=matter&entity_id="+matter, nil).body)
	for _, op := range []string{"listMatters", "listEvents", "listAuditLog"} {
		r := f.admin.must(200, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": op, "arguments": map[string]any{}}})
		if strings.Contains(r.body, `"isError":true`) {
			t.Fatal(op, r.body)
		}
		check(op, r.body)
	}
	for _, secret := range values {
		result, err := f.app.Practice.Search(ctx, atty, secret, practice.ScopeMatters)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range result.Groups {
			if len(g.Hits) > 0 {
				t.Fatal("purged intake was searchable", secret)
			}
		}
	}
	replay, err := f.app.Practice.CreateMatter(ctx, atty, in)
	if err != nil {
		t.Fatal(err)
	}
	check("service create replay", replay)
	reopen()
	// Above is a replay only; it must not restore live status or expose the old intake.
	check("reopen replay", reopen().body)
	if f.count(`SELECT count(*) FROM core.matters WHERE id=$1 AND intake_dob IS NULL AND opposing_party IS NULL AND situation_brief IS NULL AND intake_flags='[]' AND status='conflict_no_go'`, matter) != 1 {
		t.Fatal("purged projection not durable")
	}
	rows, err := f.app.Pool.Query(`SELECT kind,body FROM core.practice_records`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind string
		var raw []byte
		if err = rows.Scan(&kind, &raw); err != nil {
			t.Fatal(err)
		}
		check("stored "+kind, string(raw))
		if kind == "idem" {
			if err = json.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			check("decoded replay", string(saved.Body))
		}
	}
	if err = rows.Close(); err != nil {
		t.Fatal(err)
	}
	// Delayed intake submissions cannot repopulate the cleared fields.
	for _, field := range []string{"intake_dob", "opposing_party", "situation_brief", "intake_flags"} {
		value := any(values[0])
		if field == "intake_flags" {
			value = []string{values[3]}
		}
		if r := f.atty.do("PATCH", "/api/v1/matters/"+matter, map[string]any{field: value}); r.code != 409 {
			t.Fatalf("restored %s: %+v", field, r)
		}
	}
	for _, mail := range f.smtp.to("privacy@example.test") {
		check("No-Go mail", mail.Data)
	}
}
