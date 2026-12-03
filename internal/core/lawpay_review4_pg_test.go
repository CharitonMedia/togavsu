package core

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

func lpInvoice(t *testing.T, x *ext, matter string) string {
	t.Helper()
	x.timeEntry(matter, 10, 20000)
	r := x.atty.must(201, "POST", "/api/v1/invoice-drafts", map[string]any{"matter_id": matter})
	id := str(t, items(t, r)[0], "id")
	x.atty.must(200, "POST", "/api/v1/invoices/"+id+"/approve", nil)
	x.atty.must(200, "POST", "/api/v1/invoices/"+id+"/send", map[string]any{"deliver": "file"})
	return id
}

func TestLawPayInvoiceClaimsAcrossInstances(t *testing.T) {
	for _, dest := range []string{"operating", "trust"} {
		t.Run(dest, func(t *testing.T) {
			x, gateway := lawPayFixture(t)
			matter, contact := x.matter("Synthetic invoice race", "race@example.test", nil)
			invoice := lpInvoice(t, x, matter)
			create := func() string {
				return str(t, x.staff.must(201, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "invoice_id": invoice, "destination": dest, "amount_cents": 20000}).json, "id")
			}
			one, two := create(), create()
			other, err := Open(context.Background(), x.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			if other.Billing == x.app.Billing || other.Pool == x.app.Pool {
				t.Fatal("instances share service or pool")
			}
			entered, release := make(chan struct{}), make(chan struct{})
			var unblock sync.Once
			defer unblock.Do(func() { close(release) })
			blocking := &blockingLawPay{LawPay: gateway.LawPay, chargeIntent: one, entered: entered, release: release}
			x.app.openLawPay(func(string, string) adapters.LawPay { return blocking })
			other.openLawPay(func(string, string) adapters.LawPay { return blocking })
			p := x.principal(x.staff)
			done := make(chan error, 1)
			go func() {
				_, err := x.app.Billing.SubmitPayIntent(context.Background(), p, domain.ID(one), fake.CardToken)
				done <- err
			}()
			<-entered // First submit remains live in the fake while the second claims the same invoice.
			_, err = other.Billing.SubmitPayIntent(context.Background(), p, domain.ID(two), fake.CardToken)
			var api *domain.APIError
			if !errors.As(err, &api) || api.Code != domain.CodeConflict || !strings.Contains(api.Message, "already in progress") {
				t.Fatalf("second submit: %v", err)
			}
			unblock.Do(func() { close(release) })
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			// Replaying the losing page after completion must also remain unable to charge.
			if _, err := other.Billing.SubmitPayIntent(context.Background(), p, domain.ID(two), fake.CardToken); err == nil {
				t.Fatal("losing page charged after completion")
			}
			if gateway.ChargeCalls != 1 || x.count(`SELECT count(*) FROM core.payments WHERE status='completed'`) != 1 {
				t.Fatal("duplicate processor call or payment")
			}
			wantDeposits := 0
			if dest == "trust" {
				wantDeposits = 1
			}
			if x.count(`SELECT count(*) FROM core.trust_ledger WHERE entry_type='deposit'`) != wantDeposits {
				t.Fatal("incorrect trust deposits")
			}
		})
	}
}

func TestLawPayInvoiceRecheckedBeforeSubmit(t *testing.T) {
	for _, dest := range []string{"operating", "trust"} {
		for _, change := range []string{"partial_payment", "full_payment", "void"} {
			t.Run(dest+"/"+change, func(t *testing.T) {
				x, gateway := lawPayFixture(t)
				matter, contact := x.matter("Synthetic changed invoice", "changed@example.test", nil)
				invoice := lpInvoice(t, x, matter)
				body := map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "invoice_id": invoice, "destination": dest, "amount_cents": 20001}
				x.staff.must(400, "POST", "/api/v1/pay-intents", body)
				if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_intent'`) != 0 || x.count(`SELECT count(*) FROM core.billing_records WHERE kind='processor_initialization'`) != 0 {
					t.Fatal("over-balance intent reserved accounting")
				}
				body["amount_cents"] = 20000
				id := str(t, x.staff.must(201, "POST", "/api/v1/pay-intents", body).json, "id")
				if change == "void" {
					x.atty.must(200, "POST", "/api/v1/invoices/"+invoice+"/void", map[string]any{"reason": "Synthetic cancellation"})
				} else {
					amount := 1000
					if change == "full_payment" {
						amount = 20000
					}
					x.staff.must(201, "POST", "/api/v1/payments", map[string]any{"matter_id": matter, "contact_id": contact, "invoice_id": invoice, "destination": "operating", "method": "check", "amount_cents": amount})
				}
				r := x.staff.must(409, "POST", "/api/v1/pay-intents/"+id+"/submit", map[string]any{"token": fake.CardToken})
				if !strings.Contains(r.body, "invoice") || gateway.ChargeCalls != 0 {
					t.Fatalf("stale invoice submit: %s calls=%d", r.body, gateway.ChargeCalls)
				}
			})
		}
	}
}

func TestLawPaySweepIsolatesRowsAndUsesSystemSettlement(t *testing.T) {
	for _, access := range []string{"deactivated", "walled"} {
		for _, refundStatus := range []string{"COMPLETED", "FAILED"} {
			t.Run(access+"/"+refundStatus, func(t *testing.T) {
				x, gateway := lawPayFixture(t)
				ctx := context.Background()
				matter, contact := x.matter("Synthetic sweep recovery", "sweep@example.test", nil)
				charge := func(token string) resp {
					return lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "trust", 1000), token)
				}
				formerlyBlocked, healthy, broken := charge(fake.BankToken), charge(fake.BankToken), charge(fake.BankToken)
				card := charge(fake.CardToken)
				payment, chargeID := str(t, card.json, "payment_id"), str(t, card.json, "transaction_id")
				gateway.Script("network")
				x.atty.must(409, "POST", "/api/v1/payments/"+payment+"/refunds", map[string]any{"amount_cents": 500, "reason": "Synthetic refund recovery"})
				tx := gateway.DashboardRefund(chargeID, 500)
				gateway.Settle(tx.ID, refundStatus)
				var refundID string
				if err := x.app.Pool.QueryRow(`SELECT id FROM core.billing_records WHERE kind='lawpay_refund'`).Scan(&refundID); err != nil {
					t.Fatal(err)
				}
				if _, err := x.app.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(body::jsonb,'{transaction_id}',to_jsonb($1::text))::text WHERE kind='lawpay_refund' AND id=$2`, tx.ID, refundID); err != nil {
					t.Fatal(err)
				}
				if _, err := x.app.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(body::jsonb,'{CreatedAt}',to_jsonb($1::text))::text WHERE kind='payment_refund' AND id=$2`, time.Now().Add(-4*time.Hour).UTC().Format(time.RFC3339Nano), refundID); err != nil {
					t.Fatal(err)
				}
				// Persist one genuinely unrecoverable row: its core payment is already failed.
				// Order it first so an early-return implementation cannot accidentally pass.
				badID := str(t, broken.json, "id")
				if _, err := x.app.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(body::jsonb,'{Status}','"failed"')::text WHERE kind='payment' AND id=$1`, str(t, broken.json, "payment_id")); err != nil {
					t.Fatal(err)
				}
				if _, err := x.app.Pool.Exec(`UPDATE core.billing_records SET id='00000000-0000-7000-8000-000000000001', body=jsonb_set(body::jsonb,'{id}','"00000000-0000-7000-8000-000000000001"')::text WHERE kind='lawpay_intent' AND id=$1`, badID); err != nil {
					t.Fatal(err)
				}
				badID = "00000000-0000-7000-8000-000000000001"
				// Leave one healthy row under an active authorizer; the other retains the former one.
				if _, err := x.app.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(body::jsonb,'{created_by}',to_jsonb($1::text))::text WHERE kind='lawpay_intent' AND id=$2`, x.adminID, str(t, healthy.json, "id")); err != nil {
					t.Fatal(err)
				}
				if access == "deactivated" {
					x.admin.must(200, "POST", "/api/v1/users/"+x.staffID+"/deactivate", nil)
					x.admin.must(200, "POST", "/api/v1/users/"+x.attyID+"/deactivate", nil)
				} else {
					if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(matter), []domain.ID{domain.ID(x.adminID)}); err != nil {
						t.Fatal(err)
					}
				}
				for _, c := range []resp{formerlyBlocked, healthy, broken} {
					gateway.Settle(str(t, c.json, "transaction_id"), "COMPLETED")
				}
				x.restart() // Recovery must use only the persisted rows.
				for i := 0; i < 2; i++ {
					if err := x.app.Billing.SweepLawPay(ctx); err == nil {
						t.Fatal("broken row not reported")
					}
				}
				for _, c := range []resp{formerlyBlocked, healthy} {
					if x.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND status='completed'`, str(t, c.json, "payment_id")) != 1 {
						t.Fatal("healthy or former actor's payment stranded")
					}
				}
				wantRefund := "completed"
				if refundStatus == "FAILED" {
					wantRefund = "failed"
				}
				if x.count(`SELECT count(*) FROM core.payment_refunds WHERE id=$1 AND status=$2`, refundID, wantRefund) != 1 {
					t.Fatal("stale refund stranded")
				}
				if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND body::jsonb->>'intent_id'=$1 AND body::jsonb->>'kind'='reconciliation_failed'`, badID) != 1 || x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_intent' AND id=$1 AND body::jsonb->>'attempts'='2'`, badID) != 1 {
					t.Fatal("failed row attempt count or exception incorrect")
				}
				if len(x.smtp.to(adminEmail)) != 1 || x.count(`SELECT count(*) FROM core.mail_outbox WHERE kind='payment_exception' AND sent_at=0`) != 0 {
					t.Fatal("alerts not delivered or duplicated")
				}
				if x.count(`SELECT count(*) FROM core.trust_ledger WHERE entry_type='deposit'`) != 3 {
					t.Fatal("settlement duplicated or broken row posted")
				}
				if x.count(`SELECT count(*) FROM core.audit_log WHERE actor_id=$1 AND source='system' AND entity='payment' AND entity_id=$2`, domain.SystemUserID, str(t, formerlyBlocked.json, "payment_id")) == 0 {
					t.Fatal("system settlement actor missing")
				}
			})
		}
	}
}
