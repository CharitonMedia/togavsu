package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// Exercise actual HTTP and MCP dispatch, including the header forwarded by MCP.
func TestCheckpoint7ChargeIdempotency(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Idempotent charge", "idem@example.test", nil)
	payer := pmsClient(t, f, contact, "idem@example.test")
	for _, portal := range []bool{true, false} {
		for _, mcp := range []bool{false, true} {
			name := "operating"
			c := f.staff
			path := "/api/v1/operating/pay"
			op := "chargeOperatingFee"
			body := map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "matter_id": matter, "contact_id": contact}
			if portal {
				name = "portal"
				c = payer
				path = "/api/v1/portal/pay"
				op = "chargePortalPay"
				body = map[string]any{"token_id": fake.CardToken, "session_token": portalInit(t, payer, matter, nil), "amount_cents": 100}
			}
			if mcp {
				name += "-mcp"
			}
			t.Run(name, func(t *testing.T) {
				call := func(input map[string]any) resp {
					if !mcp {
						return c.do("POST", path, input, "Idempotency-Key", name)
					}
					return c.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": op, "arguments": map[string]any{"body": input, "idempotency_key": name}}})
				}
				before := g.ChargeCalls
				first := call(body)
				second := call(body)
				if first.code != 200 || second.code != 200 || first.body != second.body || strings.Contains(first.body, `"isError":true`) || !strings.Contains(first.body, "payment_id") || g.ChargeCalls != before+1 {
					t.Fatalf("first=%+v second=%+v charges=%d -> %d", first, second, before, g.ChargeCalls)
				}
				changed := map[string]any{}
				for k, v := range body {
					changed[k] = v
				}
				changed["token_id"] = "different-token"
				conflict := call(changed)
				if !strings.Contains(conflict.body, "idempotency_conflict") || !mcp && conflict.code != 409 || mcp && !strings.Contains(conflict.body, `"isError":true`) || g.ChargeCalls != before+1 {
					t.Fatalf("changed body %+v charges=%d", conflict, g.ChargeCalls)
				}
				oversized := c.do("POST", path, body, "Idempotency-Key", strings.Repeat("k", 201))
				if oversized.code != 400 || g.ChargeCalls != before+1 {
					t.Fatalf("oversized key %+v", oversized)
				}
			})
		}
	}
	if f.count(`SELECT count(*) FROM core.payments WHERE source='lawpay'`) != 4 || f.count(`SELECT count(*) FROM core.trust_ledger WHERE matter_id=$1`, matter) != 2 {
		t.Fatal("replay wrote money more than once")
	}
	// Keys belong to principals as well as operations.
	body := map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "matter_id": matter, "contact_id": contact}
	before := g.ChargeCalls
	for _, c := range []*client{f.staff, f.atty} {
		r := c.do("POST", "/api/v1/operating/pay", body, "Idempotency-Key", "principal-key")
		if r.code != 200 {
			t.Fatal(r.body)
		}
	}
	if g.ChargeCalls != before+2 {
		t.Fatal("one principal reused another's result")
	}
}

func TestCheckpoint7PostChargeFailureReplay(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Failure replay", "failed-idem@example.test", nil)
	payer := pmsClient(t, f, contact, "failed-idem@example.test")
	su := f.superuser()
	defer su.Close()
	if _, err := su.Exec(`ALTER TABLE core.payments ADD CONSTRAINT checkpoint7_payment_failure CHECK(source <> 'lawpay') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	for _, portal := range []bool{true, false} {
		c := f.staff
		path := "/api/v1/operating/pay"
		key := "operating-failure"
		body := map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "matter_id": matter, "contact_id": contact}
		if portal {
			c = payer
			path = "/api/v1/portal/pay"
			key = "portal-failure"
			body = map[string]any{"token_id": fake.CardToken, "session_token": portalInit(t, payer, matter, nil), "amount_cents": 100}
		}
		before := g.ChargeCalls
		first := c.do("POST", path, body, "Idempotency-Key", key)
		second := c.do("POST", path, body, "Idempotency-Key", key)
		if first.code != 500 || second.code != 500 || first.body != second.body || !strings.Contains(first.body, "post_charge_write_failed") || !strings.Contains(first.body, "lawpay_transaction_id") || g.ChargeCalls != before+1 {
			t.Fatalf("first=%+v replay=%+v calls=%d", first, second, g.ChargeCalls)
		}
		if f.count(`SELECT count(*) FROM core.payments`) != 0 || f.count(`SELECT count(*) FROM core.trust_ledger`) != 0 {
			t.Fatal("failed write retained money")
		}
	}
	if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='payment_error_log'`) != 2 {
		t.Fatal("failure diagnostics rolled back or replayed")
	}
	if _, err := su.Exec(`ALTER TABLE core.payments DROP CONSTRAINT checkpoint7_payment_failure`); err != nil {
		t.Fatal(err)
	}
	// A database recovery does not release either charged key.
	if f.count(`SELECT count(*) FROM core_idempotency WHERE operation IN ('chargePortalPay','chargeOperatingFee') AND status=500`) != 2 {
		t.Fatal("charged failure answers not durable")
	}
}

func TestCheckpoint7ConcurrentChargeAndLostResult(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Concurrent charge", "concurrent-idem@example.test", nil)
	entered, release := make(chan struct{}), make(chan struct{})
	f.app.openLawPay(func(string, string) adapters.LawPay {
		return checkpointCharge{LawPay: g, before: func() { close(entered); <-release }}
	}, testKey)
	body := map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "matter_id": matter, "contact_id": contact}
	done := make(chan resp, 1)
	go func() { done <- f.staff.do("POST", "/api/v1/operating/pay", body, "Idempotency-Key", "concurrent") }()
	<-entered
	concurrent := f.staff.do("POST", "/api/v1/operating/pay", body, "Idempotency-Key", "concurrent")
	close(release)
	first := <-done
	if concurrent.code != 409 || !strings.Contains(concurrent.body, "payment_outcome_unknown") || first.code != 200 || g.ChargeCalls != 1 {
		t.Fatalf("concurrent=%+v first=%+v charges=%d", concurrent, first, g.ChargeCalls)
	}
	replay := f.staff.do("POST", "/api/v1/operating/pay", body, "Idempotency-Key", "concurrent")
	if replay.body != first.body || g.ChargeCalls != 1 {
		t.Fatal("finished charge did not replay", replay.body)
	}
	f.app.openLawPay(func(string, string) adapters.LawPay { return g }, testKey)
	// Force the final idempotency UPDATE to fail after a real approved charge and
	// committed payment. The previously committed reservation must still block it.
	su := f.superuser()
	defer su.Close()
	var role string
	if err := f.app.Pool.QueryRow(`SELECT current_user`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := su.Exec(`REVOKE UPDATE ON core_idempotency FROM ` + role); err != nil {
		t.Fatal(err)
	}
	first = f.staff.do("POST", "/api/v1/operating/pay", body, "Idempotency-Key", "lost-result")
	if _, err := su.Exec(`GRANT UPDATE ON core_idempotency TO ` + role); err != nil {
		t.Fatal(err)
	}
	replay = f.staff.do("POST", "/api/v1/operating/pay", body, "Idempotency-Key", "lost-result")
	if first.code != 200 || replay.code != 409 || !strings.Contains(replay.body, "payment_outcome_unknown") || g.ChargeCalls != 2 {
		t.Fatalf("lost result first=%+v replay=%+v calls=%d", first, replay, g.ChargeCalls)
	}
	// Verify the stored reservation is JSON, not an outcome of success.
	var raw string
	if err := f.app.Pool.QueryRowContext(context.Background(), `SELECT response FROM core_idempotency WHERE idem_key='lost-result'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored chargeResponse
	if err := json.Unmarshal([]byte(raw), &stored); err != nil || !strings.Contains(stored.Data, "payment_outcome_unknown") {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestCheckpoint7WebhookAcknowledgesOnlyRecordedDelivery(t *testing.T) {
	f, g := pmsCore(t)
	matter, contact := f.matter("Webhook receipt", "webhook-receipt@example.test", nil)
	pending := pmsPendingPayment(t, f, matter, contact, "checkpoint7-hook")
	su := f.superuser()
	defer su.Close()
	call := func() int {
		r, err := http.Post(f.srv.URL+"/hooks/lawpay?token=synthetic-hook", "application/json", strings.NewReader(`{"id":"checkpoint7-hook","status":"COMPLETED"}`))
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		_, _ = io.Copy(io.Discard, r.Body)
		return r.StatusCode
	}
	for _, stage := range []string{"log", "update"} {
		constraint := `ALTER TABLE core.billing_records ADD CONSTRAINT checkpoint7_hook_failure CHECK(kind <> 'lawpay_webhook_log') NOT VALID`
		if stage == "update" {
			constraint = `ALTER TABLE core.payments ADD CONSTRAINT checkpoint7_hook_failure CHECK(source <> 'lawpay' OR status <> 'completed') NOT VALID`
		}
		if _, err := su.Exec(constraint); err != nil {
			t.Fatal(err)
		}
		if code := call(); code != 500 {
			t.Fatalf("%s failure acknowledged with %d", stage, code)
		}
		if f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND status='pending'`, pending.ID) != 1 {
			t.Fatal("failed delivery changed pending payment")
		}
		want := 0
		if stage == "update" {
			want = 1
		}
		if f.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_webhook_log'`) != want {
			t.Fatal("delivery receipt not saved before update")
		}
		table := "core.billing_records"
		if stage == "update" {
			table = "core.payments"
		}
		if _, err := su.Exec(`ALTER TABLE ` + table + ` DROP CONSTRAINT checkpoint7_hook_failure`); err != nil {
			t.Fatal(err)
		}
	}
	if code := call(); code != 200 || f.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND status='completed'`, pending.ID) != 1 {
		t.Fatalf("successful delivery %d", code)
	}
	if g.Calls() != 0 || f.count(`SELECT count(*) FROM core.trust_ledger`) != 0 {
		t.Fatal("webhook reached gateway or ledger")
	}
}

func TestCheckpoint7IntakeModuleChargeIdempotency(t *testing.T) {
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
	for k, v := range map[string]string{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "17500", "lawpay.emergency_fee_cents": "50000", "lawpay.secret_key": "synthetic-secret", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "synthetic-op"} {
		x.admin.must(200, "PATCH", "/api/v1/settings/"+k, map[string]any{"value": v})
	}
	body := map[string]any{"token_id": fake.CardToken, "fee_type": "standard_consultation", "expected_amount_cents": 17500, "intake_reference": "intake-7"}
	rpc := func(key string) resp {
		return bot.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "chargeOperatingFee", "arguments": map[string]any{"body": body, "idempotency_key": key}}})
	}
	first, second := rpc("module-charge"), rpc("module-charge")
	if first.code != 200 || first.body != second.body || strings.Contains(first.body, `"isError":true`) || !strings.Contains(first.body, "payment_id") || g.ChargeCalls != 1 {
		t.Fatalf("first=%+v second=%+v calls=%d", first, second, g.ChargeCalls)
	}
	su := x.superuser()
	defer su.Close()
	if _, err := su.Exec(`ALTER TABLE core.billing_records ADD CONSTRAINT checkpoint7_intake_failure CHECK(kind <> 'operating_payment') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	body["intake_reference"] = "intake-8"
	first, second = rpc("module-failure"), rpc("module-failure")
	if first.code != 200 || first.body != second.body || !strings.Contains(first.body, `"isError":true`) || !strings.Contains(first.body, "post_charge_write_failed") || g.ChargeCalls != 2 {
		t.Fatalf("first=%+v second=%+v calls=%d", first, second, g.ChargeCalls)
	}
	if _, err := su.Exec(`ALTER TABLE core.billing_records DROP CONSTRAINT checkpoint7_intake_failure`); err != nil {
		t.Fatal(err)
	}
	third := rpc("module-failure")
	if third.body != first.body || g.ChargeCalls != 2 {
		t.Fatalf("recovered DB repeated charge: %+v calls=%d", third, g.ChargeCalls)
	}
}
