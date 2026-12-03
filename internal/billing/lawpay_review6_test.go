package billing

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

func TestLawPayStalledChargeBecomesUncertain(t *testing.T) {
	f := newFx(t)
	m, contact := f.matter("Synthetic stalled charge", "hourly", 0, 0)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		// Accept the entire charge, then never send headers or a response body.
		<-r.Context().Done()
	}))
	defer server.Close()
	defer overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr", "lawpay.api_url": server.URL, "lawpay.request_timeout_seconds": "1"})()
	st, err := f.svc.lawPaySettings(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Production gateway construction must apply the registry value to the client.
	if got := f.svc.gateway(st).(*adapters.LawPayHTTP).HTTP.Timeout; got != time.Second {
		t.Fatalf("HTTP timeout %s", got)
	}
	f.svc.SetLawPay(LawPayDeps{Gateway: func(base, secret string) adapters.LawPay {
		// Deliberately longer than the setting: the service context must bound
		// injected gateways too, independently of the transport's timeout.
		return adapters.NewLawPayHTTP(base, secret, server.Client(), time.Hour)
	}})
	c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, Destination: DestOperating, AmountCents: 1000})
	if err != nil {
		t.Fatal(err)
	}
	c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken)
	if err != nil || c.State != "uncertain" || c.Code != "PAY-CHRG-UNKNOWN" {
		t.Fatalf("deadline did not preserve uncertainty: %+v %v", c, err)
	}
	stored, err := f.svc.payIntent(f.ctx, c.ID)
	if err != nil || stored.State != "uncertain" {
		t.Fatalf("deadline prevented durable write: %+v %v", stored, err)
	}
	if _, err := f.svc.payment(f.ctx, c.PaymentID); err == nil {
		t.Fatal("unconfirmed charge recorded")
	}
}

func TestLawPayStalledSweepContinuesAndDeliversAlerts(t *testing.T) {
	for _, lookup := range []string{"transaction", "reference"} {
		t.Run(lookup, func(t *testing.T) {
			f := newFx(t)
			m, contact := f.matter("Synthetic stalled sweep", "hourly", 0, 0)
			defer overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr", "lawpay.request_timeout_seconds": "1"})()
			gateway := fake.NewLawPay()
			f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return gateway }})
			create := func(token string) PayIntent {
				c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, Destination: DestOperating, AmountCents: 1000})
				if err != nil {
					t.Fatal(err)
				}
				c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, token)
				if err != nil {
					t.Fatal(err)
				}
				return c
			}
			slow, healthy := create(fake.BankToken), create(fake.BankToken)
			gateway.Settle(healthy.TransactionID, "COMPLETED")
			blockedPath := "/transactions/" + slow.TransactionID
			if lookup == "reference" {
				slow.State, slow.TransactionID = "uncertain", ""
				if err := f.svc.savePay(f.ctx, f.admin, slow); err != nil {
					t.Fatal(err)
				}
				blockedPath = "/transactions"
			}
			// Ensure the next row really follows the stalled row in the store.
			if slow.ID >= healthy.ID {
				t.Fatal("fixture row order")
			}
			var mu sync.Mutex
			var requests []string
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.URL.Path)
				mu.Unlock()
				if r.URL.Path == blockedPath {
					<-r.Context().Done()
					return
				}
				tx, ok := gateway.Get(healthy.TransactionID)
				if !ok || r.URL.Path != "/transactions/"+tx.ID {
					t.Error("unexpected provider read")
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": tx.ID, "type": tx.Type, "status": tx.Status, "account_id": tx.AccountID, "amount": tx.AmountCents, "reference": tx.Reference, "method": map[string]string{"type": tx.MethodType}})
			}))
			defer server.Close()
			queued, delivered := 0, 0
			f.svc.SetLawPay(LawPayDeps{Gateway: func(_, secret string) adapters.LawPay {
				return adapters.NewLawPayHTTP(server.URL, secret, server.Client(), time.Hour)
			}, Alert: func(ctx context.Context, e LawPayException) error {
				if ctx.Err() != nil {
					t.Error("provider deadline leaked into alert transaction")
				}
				queued++
				return nil
			}, DeliverAlerts: func(ctx context.Context) error {
				delivered = queued
				return ctx.Err()
			}})
			f.now = f.now.Add(15 * 24 * time.Hour)
			if err := f.svc.SweepLawPay(f.ctx); err != nil {
				t.Fatal(err)
			}
			next, err := f.svc.payIntent(f.ctx, healthy.ID)
			if err != nil || next.State != "recorded_completed" {
				t.Fatalf("next row stranded: %+v %v", next, err)
			}
			if queued == 0 || delivered != queued {
				t.Fatalf("alerts not drained: queued=%d delivered=%d", queued, delivered)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(requests) != 2 || requests[0] != blockedPath || requests[1] != "/transactions/"+healthy.TransactionID {
				t.Fatalf("sweep request order: %v", requests)
			}
		})
	}
}
