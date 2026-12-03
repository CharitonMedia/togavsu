package core

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

// A real charge reaches LawPay but the caller loses its answer, or fails before
// LawPay creates a charge. The fake has no network transport.
type interruptedCharge struct {
	*fake.LawPay
	completed bool
}

func (g interruptedCharge) Charge(ctx context.Context, in adapters.ChargeRequest) (adapters.Transaction, error) {
	if g.completed {
		if _, err := g.LawPay.Charge(ctx, in); err != nil {
			return adapters.Transaction{}, err
		}
	}
	return adapters.Transaction{}, fake.ErrNetwork
}

func TestLawPayInterruptedInvoiceRecovery(t *testing.T) {
	for _, path := range []string{"sweep_release", "webhook", "sweep_settle", "staff_release", "staff_settle", "unknown_record"} {
		t.Run(path, func(t *testing.T) {
			x, gateway := lawPayFixture(t)
			ctx := context.Background()
			matter, contact := x.matter("Synthetic interrupted invoice", "interrupted@example.test", nil)
			invoice := lpInvoice(t, x, matter)
			id := str(t, x.staff.must(201, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "invoice_id": invoice, "destination": "operating", "amount_cents": 20000}).json, "id")
			completed := path != "sweep_release" && path != "staff_release"
			interrupted := interruptedCharge{gateway.LawPay, completed}
			x.app.openLawPay(func(string, string) adapters.LawPay { return interrupted })
			row := lpSubmit(t, x.staff, id, fake.CardToken)
			payment := str(t, row.json, "payment_id")
			if row.json["state"] != "uncertain" {
				t.Fatal(row.body)
			}
			if got := x.staff.must(200, "GET", "/api/v1/invoices/"+invoice+"/payability", nil); got.json["payable"] != false {
				t.Fatal(got.body)
			}
			var tx adapters.Transaction
			if completed {
				tx, _ = gateway.Get("ch_0001")
				if tx.Reference != id {
					t.Fatal("fake lost durable reference")
				}
			}
			// Recovery must work after a process restart, using only durable records.
			recovered, err := Open(ctx, x.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer recovered.Close()
			recovered.openLawPay(func(string, string) adapters.LawPay { return gateway })
			x.app.openLawPay(func(string, string) adapters.LawPay { return gateway })
			age := func(state string) {
				_, err := x.app.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(jsonb_set(body::jsonb,'{updated_at}',to_jsonb($1::text)),'{state}',to_jsonb($2::text))::text WHERE kind='lawpay_intent' AND id=$3`, time.Now().Add(-time.Hour).UTC().Format(time.RFC3339Nano), state, id)
				if err != nil {
					t.Fatal(err)
				}
			}
			switch path {
			case "sweep_release", "sweep_settle":
				// Also model a process dying while the durable claim still says charging.
				age("charging")
				if err := recovered.Billing.SweepLawPay(ctx); err != nil {
					t.Fatal(err)
				}
			case "webhook":
				raw := fake.ChargeWebhook(tx)
				for i := 0; i < 2; i++ {
					if code := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), raw); code != 200 {
						t.Fatal(code)
					}
				}
			default:
				// An unavailable read opens the exception without releasing the invoice.
				age("uncertain")
				gateway.Script("read_network")
				if err := recovered.Billing.SweepLawPay(ctx); err != nil {
					t.Fatal(err)
				}
				es, err := recovered.Billing.LawPayExceptions(ctx, x.principal(x.admin))
				if err != nil || len(es) != 1 {
					t.Fatalf("exceptions: %+v %v", es, err)
				}
				exception := string(es[0].ID)
				if es[0].IntentID != domain.ID(id) {
					t.Fatal("exception lost intent")
				}
				if path == "unknown_record" {
					// An old unknown exception now has a provider reference. The existing
					// record-payment endpoint must attach it to its original invoice.
					_, err = x.app.Pool.Exec(`UPDATE core.billing_records SET body=jsonb_set(jsonb_set(body::jsonb,'{kind}','"unknown_transaction"'),'{transaction_id}',to_jsonb($1::text))::text WHERE kind='lawpay_exception' AND id=$2`, tx.ID, exception)
					if err != nil {
						t.Fatal(err)
					}
					x.atty.must(200, "POST", "/api/v1/payment-exceptions/"+exception+"/record-payment", map[string]any{"matter_id": matter, "contact_id": contact})
				} else {
					resolution := "release"
					if path == "staff_settle" {
						resolution = "settle"
					}
					body := map[string]any{"note": "Verified synthetic processor outcome", "resolution": resolution, "transaction_id": tx.ID}
					endpoint := "/api/v1/payment-exceptions/" + exception + "/resolve"
					x.staff.must(403, "POST", endpoint, body)
					x.acct.must(403, "POST", endpoint, body)
					x.atty.must(409, "POST", endpoint, map[string]any{"note": "Note alone must not hide a blocked invoice"})
					screen := x.atty.must(200, "GET", "/admin/payments/reconciliation", nil)
					if !strings.Contains(screen.body, "Release interrupted charge") || !strings.Contains(screen.body, "Settle interrupted charge") {
						t.Fatal("missing staff resolution controls")
					}
					if path == "staff_settle" {
						bad := gateway.AddCharge("synthetic-operating", "card", 20000)
						body["transaction_id"] = bad.ID
						x.atty.must(409, "POST", endpoint, body)
						body["transaction_id"] = tx.ID
						x.atty.must(200, "POST", endpoint, body)
					} else {
						code, _, body := paymentFormResponse(t, x.atty, "POST", "/admin/payments/reconciliation", url.Values{"action": {"release_charge"}, "exception_id": {exception}, "note": {"Processor confirmed no charge"}})
						if code != 303 {
							t.Fatalf("release form: %d %s", code, body)
						}
					}
					if x.count(`SELECT count(*) FROM core.audit_log WHERE entity='lawpay_intent' AND entity_id=$1 AND actor_id=$2`, id, string(x.principal(x.atty).UserID)) == 0 {
						t.Fatal("staff recovery missing audit")
					}
				}
				if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND id=$1 AND body::jsonb->>'status'='resolved'`, exception) != 1 {
					t.Fatal("exception unresolved")
				}
			}
			got, err := recovered.Billing.PayIntent(ctx, x.principal(x.admin), domain.ID(id))
			if err != nil {
				t.Fatal(err)
			}
			if got.InvoiceID != domain.ID(invoice) || got.CoreInvoiceID != domain.ID(invoice) || got.PaymentID != domain.ID(payment) {
				t.Fatalf("recovery replaced authorization: %+v", got)
			}
			if completed {
				if got.State != "recorded_completed" || got.TransactionID != tx.ID {
					t.Fatalf("not settled: %+v", got)
				}
				if x.count(`SELECT count(*) FROM core.payments WHERE id=$1 AND invoice_id=$2 AND status='completed'`, payment, invoice) != 1 || x.count(`SELECT count(*) FROM core.payments`) != 1 {
					t.Fatal("duplicate or unlinked payment")
				}
				inv := x.atty.must(200, "GET", "/api/v1/invoices/"+invoice, nil)
				if inv.json["balance_due_cents"] != float64(0) {
					t.Fatal(inv.body)
				}
				if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND body::jsonb->>'kind'='unknown_transaction' AND body::jsonb->>'status'='open'`) != 0 {
					t.Fatal("charge left unknown")
				}
			} else {
				if got.State != "released" {
					t.Fatalf("not released: %+v", got)
				}
				if x.count(`SELECT count(*) FROM core.payments`) != 0 {
					t.Fatal("uncharged attempt posted payment")
				}
				if v := x.staff.must(200, "GET", "/api/v1/invoices/"+invoice+"/payability", nil); v.json["payable"] != true {
					t.Fatal(v.body)
				}
				// The released intent cannot charge again; a fresh intent can claim the invoice.
				lpSubmit(t, x.staff, id, fake.CardToken)
				newID := str(t, x.staff.must(201, "POST", "/api/v1/pay-intents", map[string]any{"purpose": "staff_charge", "matter_id": matter, "contact_id": contact, "invoice_id": invoice, "destination": "operating", "amount_cents": 20000}).json, "id")
				lpSubmit(t, x.staff, newID, fake.CardToken)
				if gateway.ChargeCalls != 1 {
					t.Fatal("fresh invoice attempt did not charge exactly once")
				}
			}
			if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_intent' AND id=$1`, id) != 1 {
				t.Fatal("original intent lost")
			}
		})
	}
}
