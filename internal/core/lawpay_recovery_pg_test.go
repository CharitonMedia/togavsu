package core

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

func TestLawPayExceptionOutboxMailRetry(t *testing.T) {
	x, gateway := lawPayFixture(t)
	ctx := context.Background()
	x.smtp.setReject(true)
	tx := gateway.AddCharge("synthetic-operating", "card", 1000)
	if code := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), fake.ChargeWebhook(tx)); code != 200 {
		t.Fatal(code)
	}
	// Exception, notification and unsent mail exist before the first delivery.
	if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND body::jsonb->>'alerted'='true'`) != 1 ||
		x.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_exception'`) != 1 ||
		x.count(`SELECT count(*) FROM core.mail_outbox WHERE kind='payment_exception' AND sent_at=0 AND attempts=0`) != 1 {
		t.Fatal("exception and alerts did not commit together")
	}
	for i := 0; i < 2; i++ {
		if err := x.app.Billing.SweepLawPay(ctx); err != nil {
			t.Fatal(err)
		}
		if code := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), fake.ChargeWebhook(tx)); code != 200 {
			t.Fatal(code)
		}
	}
	if x.count(`SELECT count(*) FROM core.mail_outbox WHERE kind='payment_exception' AND sent_at=0 AND attempts=2 AND last_error<>''`) != 1 {
		t.Fatal("mail failure was not retained for retry")
	}
	if len(x.smtp.to(adminEmail)) != 0 {
		t.Fatal("rejected mail was delivered")
	}
	x.smtp.setReject(false)
	x.restart()
	for i := 0; i < 2; i++ {
		if err := x.app.Billing.SweepLawPay(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if len(x.smtp.to(adminEmail)) != 1 ||
		x.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_exception'`) != 1 ||
		x.count(`SELECT count(*) FROM core.mail_outbox WHERE kind='payment_exception' AND sent_at<>0 AND attempts=3 AND last_error=''`) != 1 {
		t.Fatal("retry did not send exactly one email and notification")
	}
}

func TestLawPayExceptionOutboxSurvivesCrashBeforeSend(t *testing.T) {
	x, gateway := lawPayFixture(t)
	tx := gateway.AddCharge("synthetic-operating", "card", 1000)
	if code := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), fake.ChargeWebhook(tx)); code != 200 {
		t.Fatal(code)
	}
	if len(x.smtp.to(adminEmail)) != 0 || x.count(`SELECT count(*) FROM core.mail_outbox WHERE kind='payment_exception' AND sent_at=0 AND attempts=0`) != 1 {
		t.Fatal("email sent before outbox delivery")
	}
	// No process-local state can carry this email: reopen on the same database.
	x.restart()
	for i := 0; i < 2; i++ {
		if _, err := x.app.DeliverMail(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(x.smtp.to(adminEmail)) != 1 || x.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_exception'`) != 1 || x.count(`SELECT count(*) FROM core.mail_outbox WHERE kind='payment_exception' AND sent_at<>0`) != 1 {
		t.Fatal("restart lost or duplicated committed alerts")
	}
}

func TestLawPayExceptionOutboxFailureRollsBackEverything(t *testing.T) {
	x, gateway := lawPayFixture(t)
	if _, err := x.app.Pool.Exec(`CREATE FUNCTION core.reject_payment_alert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.kind='payment_exception' THEN RAISE EXCEPTION 'synthetic outbox failure'; END IF; RETURN NEW; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := x.app.Pool.Exec(`CREATE TRIGGER reject_payment_alert BEFORE INSERT ON core.mail_outbox FOR EACH ROW EXECUTE FUNCTION core.reject_payment_alert()`); err != nil {
		t.Fatal(err)
	}
	tx := gateway.AddCharge("synthetic-operating", "card", 1000)
	if code := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), fake.ChargeWebhook(tx)); code != 500 {
		t.Fatalf("outbox refusal status %d", code)
	}
	if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception'`) != 0 || x.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_exception'`) != 0 || x.count(`SELECT count(*) FROM core.mail_outbox WHERE kind='payment_exception'`) != 0 {
		t.Fatal("outbox failure committed partial alert state")
	}
	if _, err := x.app.Pool.Exec(`DROP TRIGGER reject_payment_alert ON core.mail_outbox`); err != nil {
		t.Fatal(err)
	}
	if code := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), fake.ChargeWebhook(tx)); code != 200 {
		t.Fatal(code)
	}
	if _, err := x.app.DeliverMail(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(x.smtp.to(adminEmail)) != 1 || x.count(`SELECT count(*) FROM core.notifications WHERE kind='payment_exception'`) != 1 {
		t.Fatal("failed transaction could not recover")
	}
}

func TestLawPayPayIntentDurableRequestReplay(t *testing.T) {
	x, gateway := lawPayFixture(t)
	matter, contact := x.matter("Synthetic replay estate", "replay@example.test", nil)
	body := map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "destination": "operating", "amount_cents": 1000}
	first := x.staff.do("POST", "/api/v1/pay-intents", body, "Idempotency-Key", "intent-replay")
	if first.code != 201 {
		t.Fatal(first.body)
	}
	// Submitting happens after replay's transaction. Recovery must return the original
	// creation response even though the intent's current state has changed.
	gateway.beforeCharge = func(ctx context.Context) {
		if audit.Tx(ctx, x.app.Pool) != nil {
			t.Error("database transaction held across processor charge")
		}
		if x.count(`SELECT count(*) FROM core.core_idempotency WHERE operation='createPayIntent'`) != 1 {
			t.Error("response was not committed before charging")
		}
	}
	lpSubmit(t, x.staff, str(t, first.json, "id"), fake.CardToken)
	gateway.beforeCharge = nil
	x.restart()
	again := x.staff.do("POST", "/api/v1/pay-intents", body, "Idempotency-Key", "intent-replay")
	if again.code != first.code || again.body != first.body {
		t.Fatalf("stored response differs: first=%s replay=%s", first.body, again.body)
	}
	if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_intent'`) != 1 || x.count(`SELECT count(*) FROM core.events WHERE action='payment.intent_created'`) != 1 || gateway.ChargeCalls != 1 {
		t.Fatal("replay created another intent, event or charge")
	}
	changed := map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "destination": "operating", "amount_cents": 1001}
	conflict := x.staff.do("POST", "/api/v1/pay-intents", changed, "Idempotency-Key", "intent-replay")
	if conflict.code != 409 || conflict.json["code"] != "idempotency_conflict" {
		t.Fatalf("conflict: %d %s", conflict.code, conflict.body)
	}
	// Another caller may reuse that key with a different body.
	other := x.atty.do("POST", "/api/v1/pay-intents", changed, "Idempotency-Key", "intent-replay")
	if other.code != 201 || other.json["id"] == first.json["id"] {
		t.Fatalf("caller isolation: %d %s", other.code, other.body)
	}
	// MCP routes the same key to the same handler and response store.
	var advertised bool
	for _, tool := range x.app.listTools() {
		if tool["name"] == "createPayIntent" {
			properties := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
			_, advertised = properties["idempotency_key"]
		}
	}
	if !advertised {
		t.Fatal("MCP does not advertise the contract's idempotency_key argument")
	}
	mcp := func(body map[string]any) resp {
		return mcpCall(x.staff, "createPayIntent", map[string]any{"body": body, "idempotency_key": "intent-replay"})
	}
	if r := mcp(body); !strings.Contains(r.body, str(t, first.json, "id")) || strings.Contains(r.body, `"isError":true`) {
		t.Fatal(r.body)
	}
	if r := mcp(changed); !strings.Contains(r.body, "idempotency_conflict") || !strings.Contains(r.body, `"isError":true`) {
		t.Fatal(r.body)
	}
	// A durable replay still enforces a wall added since the original request.
	if err := x.app.Practice.SetWall(context.Background(), x.adminP(), domain.ID(matter), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	if r := x.staff.do("POST", "/api/v1/pay-intents", body, "Idempotency-Key", "intent-replay"); r.code != 404 {
		t.Fatalf("walled replay: %d %s", r.code, r.body)
	}
}

func TestLawPayPayIntentConcurrentRequestReplay(t *testing.T) {
	x, gateway := lawPayFixture(t)
	matter, contact := x.matter("Synthetic concurrent replay", "concurrent@example.test", nil)
	body := map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "destination": "operating", "amount_cents": 1000}
	results := make(chan resp, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- x.staff.do("POST", "/api/v1/pay-intents", body, "Idempotency-Key", "concurrent-intent")
		}()
	}
	wg.Wait()
	one, two := <-results, <-results
	if one.code != 201 || two.code != 201 || one.body != two.body || x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_intent'`) != 1 || gateway.ChargeCalls != 0 {
		t.Fatalf("concurrent replay: %d %s / %d %s", one.code, one.body, two.code, two.body)
	}
}

func TestLawPayStaleRefundRecoveryPostgres(t *testing.T) {
	for _, status := range []string{"COMPLETED", "FAILED", "PENDING"} {
		t.Run(status, func(t *testing.T) {
			x, gateway := lawPayFixture(t)
			matter, contact := x.matter("Synthetic stale refund", "stale@example.test", nil)
			charge := lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "operating", 1000), fake.CardToken)
			payment, chargeID := str(t, charge.json, "payment_id"), str(t, charge.json, "transaction_id")
			gateway.Script("network")
			x.atty.must(409, "POST", "/api/v1/payments/"+payment+"/refunds", map[string]any{"amount_cents": 500, "reason": "Synthetic stale refund"})
			// Simulate a persisted ambiguous response with a known processor refund ID.
			tx := gateway.DashboardRefund(chargeID, 500)
			gateway.Settle(tx.ID, status)
			var id string
			if err := x.app.Pool.QueryRow(`SELECT id FROM core.billing_records WHERE kind='lawpay_refund'`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if _, err := x.app.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(body::jsonb,'{transaction_id}',to_jsonb($1::text))::text WHERE kind='lawpay_refund' AND id=$2`, tx.ID, id); err != nil {
				t.Fatal(err)
			}
			// Age the core refund's timestamp, which also supports pre-upgrade recovery rows.
			if _, err := x.app.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(body::jsonb,'{CreatedAt}',to_jsonb($1::text))::text WHERE kind='payment_refund' AND id=$2`, time.Now().UTC().Add(-4*time.Hour).Format(time.RFC3339Nano), id); err != nil {
				t.Fatal(err)
			}
			x.restart()
			for i := 0; i < 3; i++ {
				if err := x.app.Billing.SweepLawPay(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			var got string
			if err := x.app.Pool.QueryRow(`SELECT status FROM core.payment_refunds WHERE id=$1`, id).Scan(&got); err != nil {
				t.Fatal(err)
			}
			pay := x.admin.must(200, "GET", "/api/v1/payments/"+payment, nil)
			switch status {
			case "COMPLETED":
				if got != "completed" || pay.json["refunded_cents"] != float64(500) {
					t.Fatalf("confirmed: %s %s", got, pay.body)
				}
			case "FAILED":
				if got != "failed" || pay.json["refunded_cents"] != float64(0) {
					t.Fatalf("failed: %s %s", got, pay.body)
				}
			default:
				if got != "pending" || pay.json["refunded_cents"] != float64(0) || x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND body::jsonb->>'kind'='refund_unconfirmed'`) != 1 {
					t.Fatalf("unknown: %s %s", got, pay.body)
				}
				if len(x.smtp.to(adminEmail)) != 1 || len(x.smtp.to(attyEmail)) != 1 {
					t.Fatal("unknown refund duplicated alerts")
				}
			}
			if gateway.RefundCalls != 1 {
				t.Fatal("sweep repeated external refund")
			}
		})
	}
}
