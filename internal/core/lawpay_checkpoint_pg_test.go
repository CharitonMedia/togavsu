package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

func TestCheckpointNoGoLoginAuditAndGenericStatusWrites(t *testing.T) {
	f, _ := pmsCore(t)
	ctx := context.Background()
	matter, contact := f.matter("No-Go audit", "sealed-client@example.test", nil)
	payer := pmsClient(t, f, contact, "sealed-client@example.test")
	atty := testkit.Caller(t, f.app.Identity, f.atty.kit()).Principal
	for _, c := range []*client{f.staff, f.atty} {
		in := map[string]any{"name": "Forged No-Go", "practice_area_id": f.area, "status": "conflict_no_go"}
		c.must(400, "POST", "/api/v1/matters", in)
		c.must(400, "PATCH", "/api/v1/matters/"+matter, in)
	}
	if _, err := f.app.Practice.CreateConflict(ctx, atty, practice.ConflictInput{Name: "Audit conflict", Reason: "private checkpoint reason"}); err != nil {
		t.Fatal(err)
	}
	run, err := f.app.Practice.RunConflictCheck(ctx, atty, domain.ID(matter), "Audit conflict")
	if err != nil || len(run.Hits) == 0 {
		t.Fatalf("%+v %v", run, err)
	}
	hit, err := f.app.Practice.DecideConflict(ctx, atty, run.Hits[0].ID, practice.DecisionNoGo, "private checkpoint reason")
	if err != nil || hit.NoGo == nil || !hit.NoGo.Success {
		t.Fatalf("%+v %v", hit, err)
	}
	var before, seal string
	if err := f.app.Pool.QueryRow(`SELECT body::text, sealed_at::text FROM core.conflict_audit_records WHERE id=$1`, hit.NoGo.AuditRecordID).Scan(&before, &seal); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"open", "prospect", "on_hold", "closed", "conflict_no_go"} {
		f.staff.must(400, "PATCH", "/api/v1/matters/"+matter, map[string]any{"name": "Bypass", "practice_area_id": f.area, "status": status})
	}
	f.staff.must(200, "PATCH", "/api/v1/matters/"+matter, map[string]any{"name": "Renamed No-Go", "practice_area_id": f.area})
	if f.count(`SELECT count(*) FROM core.matters WHERE id=$1 AND status='conflict_no_go'`, matter) != 1 {
		t.Fatal("generic write reopened No-Go")
	}
	// Concurrent failures must append, including requests after the anonymous lockout.
	var wg sync.WaitGroup
	for i := 0; i < 7; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := f.app.Identity.Login(ctx, "sealed-client@example.test", "wrong password"); err == nil {
				t.Error("inactive client signed in")
			}
		}()
	}
	wg.Wait()
	if f.count(`SELECT jsonb_array_length(login_attempts) FROM core.conflict_audit_records WHERE id=$1`, hit.NoGo.AuditRecordID) != 7 {
		t.Fatal("lost rejected login attempts")
	}
	rejected := newClient(t, f.srv.URL).do("POST", "/api/v1/auth/login", map[string]any{"email": "sealed-client@example.test", "password": "wrong password"})
	if rejected.code == 200 {
		t.Fatal("HTTP login accepted inactive client")
	}
	if f.count(`SELECT jsonb_array_length(login_attempts) FROM core.conflict_audit_records WHERE id=$1`, hit.NoGo.AuditRecordID) != 8 {
		t.Fatal("HTTP login not appended")
	}
	var after, afterSeal string
	if err := f.app.Pool.QueryRow(`SELECT body::text, sealed_at::text FROM core.conflict_audit_records WHERE id=$1`, hit.NoGo.AuditRecordID).Scan(&after, &afterSeal); err != nil {
		t.Fatal(err)
	}
	if before != after || seal != afterSeal {
		t.Fatal("login append changed sealed content")
	}
	// Staff and admins read the reason, as attorneys do; an accountant does not.
	path := "/api/v1/matters/" + matter + "/conflict-audit-records"
	for _, c := range []*client{f.staff, f.admin, f.atty} {
		r := c.must(200, "GET", path, nil)
		if !strings.Contains(r.body, "private checkpoint reason") || !strings.Contains(r.body, "inactive account") {
			t.Fatal(r.body)
		}
		p := testkit.Caller(t, f.app.Identity, c.kit()).Principal
		rows, err := f.app.Practice.NoGoAudits(ctx, p, domain.ID(matter))
		if err != nil || len(rows) != 1 || rows[0].ConflictReason != "private checkpoint reason" {
			t.Fatalf("%+v %v", rows, err)
		}
	}
	if r := f.acct.do("GET", path, nil); strings.Contains(r.body, "private checkpoint reason") {
		t.Fatalf("an accountant read the reason: %d %s", r.code, r.body)
	}
	rpc := f.admin.must(200, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "listConflictAuditRecords", "arguments": map[string]any{"path": map[string]string{"matter_id": matter}}}})
	if !strings.Contains(rpc.body, "private checkpoint reason") || strings.Contains(rpc.body, `"isError":true`) {
		t.Fatal(rpc.body)
	}
	// The old Client session is deactivated; it cannot read the sealed audit.
	if r := payer.do("GET", path, nil); r.code == 200 {
		t.Fatal("client read conflict audit")
	}
	f.admin.must(200, "PUT", "/api/v1/matters/"+matter+"/wall", map[string]any{"user_ids": []string{string(atty.UserID)}})
	if r := f.staff.do("GET", path, nil); r.code == 200 {
		t.Fatal("wall leaked conflict audit")
	}
}

type checkpointCharge struct {
	adapters.LawPay
	before func()
}

func (g checkpointCharge) Charge(ctx context.Context, in adapters.ChargeRequest) (adapters.Transaction, error) {
	g.before()
	return g.LawPay.Charge(ctx, in)
}

func TestCheckpointPortalClosedReplenishment(t *testing.T) {
	for _, scenario := range []string{"already_satisfied", "already_cancelled", "closed_during_charge", "evergreen"} {
		t.Run(scenario, func(t *testing.T) {
			f, g := pmsCore(t)
			ctx := context.Background()
			matter, contact := f.matter("Request race", "request-race@example.test", nil)
			client := pmsClient(t, f, contact, "request-race@example.test")
			staff := testkit.Caller(t, f.app.Identity, f.staff.kit()).Principal
			amount := int64(20000)
			if scenario == "evergreen" {
				if err := f.app.Trust.SetEvergreenMinimum(ctx, staff, domain.ID(matter), amount); err != nil {
					t.Fatal(err)
				}
			}
			rr, err := f.app.Trust.CreateReplenishment(ctx, staff, trust.ReplenishmentInput{MatterID: domain.ID(matter), ClientID: domain.ID(contact), AmountCents: &amount}, "")
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "evergreen" {
				su := f.superuser()
				_, err := su.Exec(`UPDATE core.trust_replenishment_requests SET threshold_cents=$1 WHERE id=$2`, amount, rr.ID)
				su.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			token := portalInit(t, client, matter, map[string]any{"replenishment_request_id": rr.ID})
			close := func() {
				if scenario == "already_cancelled" {
					_, err = f.app.Trust.CancelReplenishment(ctx, staff, rr.ID)
				} else {
					_, err = f.app.Trust.SatisfyReplenishment(ctx, staff, rr.ID)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "already_satisfied" || scenario == "already_cancelled" {
				close()
			}
			if scenario == "closed_during_charge" {
				f.app.openLawPay(func(string, string) adapters.LawPay { return checkpointCharge{LawPay: g, before: close} }, testKey)
			}
			r := client.must(200, "POST", "/api/v1/portal/pay", map[string]any{"token_id": fake.CardToken, "session_token": token})
			id := str(t, r.json, "payment_id")
			var raw []byte
			if err := f.app.Pool.QueryRow(`SELECT body FROM core.billing_records WHERE kind='payment' AND id=$1`, id).Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var payment billing.Payment
			if err := json.Unmarshal(raw, &payment); err != nil {
				t.Fatal(err)
			}
			if !payment.ReplenishmentRequestID.IsZero() || payment.MatterID != domain.ID(matter) || payment.ContactID != domain.ID(contact) || payment.TrustEntryID.IsZero() || g.ChargeCalls != 1 {
				t.Fatalf("%+v charges=%d", payment, g.ChargeCalls)
			}
			if f.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id=$1`, matter) != 1 || f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log'`) != 0 {
				t.Fatal("charged payment lost or reported as failed")
			}
		})
	}
}

func TestCheckpointIntakeOperatingReceiptAndFailureMail(t *testing.T) {
	g := fake.NewLawPay()
	x := newExt(t, func(c *Config) {
		c.NoBackground = true
		c.LawPayGateway = func(string, string) adapters.LawPay { return g }
	})
	x.trustKey("Synthetic key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("final-portal", &processorInbox{})
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(finalPortalManifest))); problem != "" {
		t.Fatal(problem)
	}
	x.approveOnTab("final-portal")
	bot := newClient(t, x.srv.URL)
	bot.bearer = x.rt.Last("final-portal").Secrets["togavsu_api_token"]
	for k, v := range map[string]string{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "17500", "lawpay.emergency_fee_cents": "50000", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "synthetic-op", "lawpay.missed_charge_email_extra": "extra@example.test"} {
		x.admin.must(200, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	_, contact := x.matter("Contact intake", "intake@example.test", nil)
	before := g.ChargeCalls
	bot.must(400, "POST", "/api/v1/operating/pay", map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500})
	if g.ChargeCalls != before {
		t.Fatal("unbound operating charge")
	}
	for _, ref := range []map[string]any{{"contact_id": contact}, {"intake_reference": "intake-42"}} {
		body := map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "amount_cents": 1}
		for k, v := range ref {
			body[k] = v
		}
		r := bot.must(200, "POST", "/api/v1/operating/pay", body)
		id := str(t, r.json, "payment_id")
		txn := str(t, r.json, "lawpay_transaction_id")
		path := "/api/v1/operating/payments/" + id
		receipt := bot.must(200, "GET", path, nil)
		if receipt.json["amount_cents"] != float64(17500) || receipt.json["module_id"] != "final-portal" || receipt.json["destination"] != "operating" || receipt.json["source"] != "lawpay" {
			t.Fatal(receipt.body)
		}
		for k, v := range ref {
			if receipt.json[k] != v {
				t.Fatal(receipt.body)
			}
		}
		if x.count(`SELECT count(*) FROM core.audit_log WHERE entity='operating_payment' AND entity_id=$1`, id) != 1 {
			t.Fatal("operating receipt not audited")
		}
		x.staff.must(403, "POST", path+"/write-failure", map[string]any{"error_message": "forged"})
		failed := bot.must(500, "POST", path+"/write-failure", map[string]any{"error_message": "module conversion transaction rolled back"})
		if failed.json["lawpay_transaction_id"] != txn || !strings.Contains(failed.body, "contact the firm") || failed.json["code"] != "post_charge_write_failed" {
			t.Fatal(failed.body)
		}
		if got := bot.must(200, "GET", path, nil); got.body != receipt.body {
			t.Fatal("module failure changed the approved payment")
		}
		for _, addr := range []string{adminEmail, "extra@example.test"} {
			found := false
			for _, m := range x.smtp.to(addr) {
				if strings.Contains(m.Data, txn) && strings.Contains(m.Data, "operating") && strings.Contains(m.Data, "17500") {
					found = true
				}
			}
			if !found {
				t.Fatalf("missed-charge email missing for %s txn=%s", addr, txn)
			}
		}
	}
	if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='operating_payment'`) != 2 || g.ChargeCalls != 2 {
		t.Fatal("operating charges not retained")
	}
	// Existing-matter module conversions notify the responsible attorney too.
	matter, contact := x.matter("Module conversion failure", "module-matter@example.test", nil)
	ct, err := x.app.Modules.IssueContext(context.Background(), x.principal(x.staff), "final-portal", domain.ID(matter))
	if err != nil {
		t.Fatal(err)
	}
	recorded := bot.do("POST", "/api/v1/operating/pay", map[string]any{"matter_id": matter, "contact_id": contact, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "token_id": fake.CardToken}, modules.ContextHeader, ct.Token)
	if recorded.code != 200 {
		t.Fatal(recorded.body)
	}
	receiptID := str(t, recorded.json, "payment_id")
	report := bot.do("POST", "/api/v1/operating/payments/"+receiptID+"/write-failure", map[string]any{"error_message": "module conversion failed"}, modules.ContextHeader, ct.Token)
	if report.code != 500 {
		t.Fatal(report.body)
	}
	foundAttorney := false
	for _, m := range x.smtp.to(attyEmail) {
		if strings.Contains(m.Data, str(t, recorded.json, "lawpay_transaction_id")) && strings.Contains(m.Data, matter) {
			foundAttorney = true
		}
	}
	if !foundAttorney {
		t.Fatal("module failure did not notify the matter attorney")
	}
	// A real core receipt insert failure uses the same LAW-06 path after the charge.
	su := x.superuser()
	defer su.Close()
	if _, err := su.Exec(`ALTER TABLE core.billing_records ADD CONSTRAINT checkpoint_operating_failure CHECK(kind <> 'operating_payment') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	r := bot.must(500, "POST", "/api/v1/operating/pay", map[string]any{"token_id": fake.CardToken, "fee_type": "emergency_consultation", "expected_amount_cents": 50000, "intake_reference": "intake-core-failure"})
	txn := str(t, r.json, "lawpay_transaction_id")
	if g.ChargeCalls != 4 || x.count(`SELECT count(*) FROM core.billing_records WHERE kind='operating_payment'`) != 2 {
		t.Fatal("failed receipt state")
	}
	if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log' AND body::jsonb->>'error_message' LIKE $1`, "%"+txn+"%") != 1 {
		t.Fatal("post-charge core failure not logged")
	}
	found := false
	for _, m := range x.smtp.to(adminEmail) {
		if strings.Contains(m.Data, txn) && strings.Contains(m.Data, "intake-core-failure") && strings.Contains(m.Data, "50000") {
			found = true
		}
	}
	if !found {
		t.Fatal("core write failure did not email admin")
	}
}
