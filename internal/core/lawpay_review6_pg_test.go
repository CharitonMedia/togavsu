package core

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func TestLawPayChargeCompletesAfterRelease(t *testing.T) {
	for _, path := range []string{"sweep", "staff", "recording_failure", "verification_failure"} {
		t.Run(path, func(t *testing.T) {
			x, gateway := lawPayFixture(t)
			ctx := context.Background()
			matter, contact := x.matter("Synthetic late charge", "late@example.test", nil)
			invoice := lpInvoice(t, x, matter)
			id := str(t, x.staff.must(201, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "invoice_id": invoice, "destination": "operating", "amount_cents": 20000}).json, "id")
			other, err := Open(ctx, x.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			other.openLawPay(func(string, string) adapters.LawPay { return gateway })
			entered, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			blocked := &blockingLawPay{LawPay: gateway.LawPay, chargeIntent: id, entered: entered, release: release}
			x.app.openLawPay(func(string, string) adapters.LawPay { return blocked })
			type result struct {
				intent billing.PayIntent
				err    error
			}
			done := make(chan result, 1)
			p := x.principal(x.staff)
			go func() {
				c, err := x.app.Billing.SubmitPayIntent(ctx, p, domain.ID(id), fake.CardToken)
				done <- result{c, err}
			}()
			<-entered // Release must overlap the still-live provider call.
			if _, err := other.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(body::jsonb,'{updated_at}',to_jsonb($1::text))::text WHERE kind='lawpay_intent' AND id=$2`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), id); err != nil {
				t.Fatal(err)
			}
			if path == "staff" {
				gateway.Script("read_network")
			}
			if err := other.Billing.SweepLawPay(ctx); err != nil {
				t.Fatal(err)
			}
			if path == "staff" {
				es, err := other.Billing.LawPayExceptions(ctx, x.principal(x.atty))
				if err != nil || len(es) != 1 {
					t.Fatalf("release exception: %+v %v", es, err)
				}
				x.atty.must(200, "POST", "/api/v1/payment-exceptions/"+string(es[0].ID)+"/resolve", map[string]any{"note": "Synthetic release during in-flight charge", "resolution": "release"})
			}
			c, err := other.Billing.PayIntent(ctx, x.principal(x.admin), domain.ID(id))
			if err != nil || c.State != "released" {
				t.Fatalf("intent not released while blocked: %+v %v", c, err)
			}
			if path == "recording_failure" {
				x.atty.must(200, "POST", "/api/v1/invoices/"+invoice+"/void", map[string]any{"reason": "Synthetic late charge cannot post"})
			}
			if path == "verification_failure" {
				// Break the stored binding so recovery must retain an exception,
				// rather than silently accepting an unverifiable authorization.
				if _, err := other.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(body::jsonb,'{payment_id}',to_jsonb($1::text))::text WHERE kind='processor_initialization' AND id=$2`, string(domain.SystemUserID), c.InitializationID); err != nil {
					t.Fatal(err)
				}
			}
			unblock.Do(func() { close(release) })
			got := <-done
			if got.err != nil {
				t.Fatal(got.err)
			}
			tx, ok := gateway.Get("ch_0001")
			if !ok || tx.Reference != id {
				t.Fatal("late provider charge missing")
			}
			if path == "recording_failure" || path == "verification_failure" {
				es, err := other.Billing.LawPayExceptions(ctx, x.principal(x.atty))
				if err != nil || len(es) != 1 || es[0].Kind != "charged_unrecorded" || es[0].TransactionID != tx.ID || es[0].IntentID != domain.ID(id) {
					t.Fatalf("late money lost: %+v %v", es, err)
				}
				// Repeated recovery must not duplicate this transaction's alert.
				if err := other.Billing.SweepLawPay(ctx); err != nil {
					t.Fatal(err)
				}
				if len(x.smtp.to(adminEmail)) != 1 || x.count(`SELECT count(*) FROM core.mail_outbox WHERE kind='payment_exception' AND sent_at=0`) != 0 {
					t.Fatal("late-charge alert not delivered exactly once")
				}
				if x.count(`SELECT count(*) FROM core.payments`) != 0 {
					t.Fatal("unrecordable charge posted")
				}
			} else {
				if got.intent.State != "recorded_completed" || got.intent.TransactionID != tx.ID || got.intent.InvoiceID != domain.ID(invoice) || got.intent.CoreInvoiceID != domain.ID(invoice) || got.intent.PaymentID != c.PaymentID {
					t.Fatalf("late charge lost original authorization: %+v", got.intent)
				}
				if x.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND invoice_id=$2 AND status='completed'`, c.PaymentID, invoice) != 1 || x.count(`SELECT count(*) FROM core.payments`) != 1 {
					t.Fatal("late charge not recorded once against original invoice")
				}
				if inv := x.atty.must(200, "GET", "/api/v1/invoices/"+invoice, nil); inv.json["balance_due_cents"] != float64(0) {
					t.Fatal(inv.body)
				}
				lpSubmit(t, x.staff, id, fake.CardToken)
				if gateway.ChargeCalls != 1 {
					t.Fatal("late result caused another charge")
				}
			}
		})
	}
}

func TestLawPayTimeoutSettingAndPortalDollars(t *testing.T) {
	x, _ := lawPayFixture(t)
	setting := x.admin.must(200, "GET", "/api/v1/settings/lawpay.request_timeout_seconds", nil)
	if setting.json["value"] != "30" || setting.json["default"] != "30" {
		t.Fatal(setting.body)
	}
	admin := x.admin.must(200, "GET", "/admin?tab=payments", nil)
	if !strings.Contains(admin.body, "LawPay Request Time Limit") || !strings.Contains(admin.body, "Default 30 seconds") {
		t.Fatal("timeout setting missing from admin page")
	}
	x.admin.must(400, "PATCH", "/api/v1/settings/lawpay.request_timeout_seconds", map[string]any{"value": "0"})
	x.admin.must(400, "PATCH", "/api/v1/settings/lawpay.request_timeout_seconds", map[string]any{"value": "301"})
	x.admin.must(200, "PATCH", "/api/v1/settings/lawpay.request_timeout_seconds", map[string]any{"value": "1"})
	matter, contact := x.matter("Synthetic portal dollar input", "dollars@example.test", nil)
	kit, _ := testkit.EnrollUser(t, x.app.Identity, x.srv.URL, x.admin.kit(), "Synthetic Dollar Payer", "dollars@example.test", domain.ID(contact), domain.RoleClient)
	cli := wrapClient(kit)
	help := cli.must(200, "GET", "/portal/pay/help", nil)
	if !strings.Contains(help.body, "amount in dollars") || strings.Contains(help.body, "amount in cents") {
		t.Fatal(help.body)
	}
	code, _, body := paymentFormResponse(t, cli, "POST", "/portal/pay", url.Values{"purpose": {"trust_deposit"}, "matter_id": {matter}, "amount": {"1.001"}})
	if code != 400 || !strings.Contains(body, "enter dollars and cents") {
		t.Fatalf("portal validation: %d %s", code, body)
	}
}
