package core

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

type review7RefundGateway struct {
	*fake.LawPay
	after func()
	mode  string
}

func (g review7RefundGateway) Refund(ctx context.Context, id string, cents int64) (adapters.Transaction, error) {
	if err := ctx.Err(); err != nil {
		return adapters.Transaction{}, err
	}
	tx, err := g.LawPay.Refund(ctx, id, cents)
	g.after()
	switch g.mode {
	case "uncertain":
		return adapters.Transaction{}, fake.ErrNetwork
	case "unverified":
		tx.Status = "PENDING"
	}
	return tx, err
}

func TestLawPayRefundCancellationDurableAcrossInstances(t *testing.T) {
	for _, mode := range []string{"completed", "uncertain", "unverified", "declined"} {
		t.Run(mode, func(t *testing.T) {
			x, base := lawPayFixture(t)
			matter, contact := x.matter("Synthetic refund cancellation", "refund-cancel@example.test", nil)
			c := lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "operating", 10000), fake.CardToken)
			payment := str(t, c.json, "payment_id")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			gateway := review7RefundGateway{LawPay: base.LawPay, after: cancel, mode: mode}
			x.app.openLawPay(func(string, string) adapters.LawPay { return gateway })
			if mode == "declined" {
				base.Script("refund_fail")
			}
			p := x.principal(x.atty)
			h, err := billing.NewHandler(x.app.Billing, nil, func(*http.Request) (domain.Principal, error) { return p, nil })
			if err != nil {
				t.Fatal(err)
			}
			endpoint := "/api/v1/payments/" + payment + "/refunds"
			body := map[string]any{"amount_cents": 1000, "reason": "Synthetic refund cancellation"}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", endpoint, bytes.NewReader(raw)).WithContext(ctx)
			req.Header.Set("Idempotency-Key", "synthetic-cancel-refund")
			first := httptest.NewRecorder()
			h.Routes().ServeHTTP(first, req)
			want := http.StatusConflict
			if mode == "completed" {
				want = http.StatusCreated
			}
			if first.Code != want || ctx.Err() == nil {
				t.Fatalf("cancelled result: %d %s", first.Code, first.Body.String())
			}
			var id, state, transaction string
			if err := x.app.Pool.QueryRow(`SELECT id,body::jsonb->>'state',body::jsonb->>'transaction_id' FROM core.billing_records WHERE kind='lawpay_refund'`).Scan(&id, &state, &transaction); err != nil {
				t.Fatal(err)
			}
			if state != map[string]string{"completed": "posted", "uncertain": "uncertain", "unverified": "unverified", "declined": "failed"}[mode] {
				t.Fatalf("durable state %s", state)
			}
			if (mode == "completed" || mode == "unverified") && transaction == "" {
				t.Fatal("cancelled request lost transaction id")
			}
			// New pool/service, same durable authorization. Retry through the real JSON API.
			other, err := Open(context.Background(), x.cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()
			other.openLawPay(func(string, string) adapters.LawPay { return base })
			replay, err := other.Billing.RefundLawPay(context.Background(), p, domain.ID(payment), billing.RefundInput{AmountCents: 1000, Reason: "Synthetic refund cancellation", IdempotencyKey: "synthetic-cancel-refund"})
			if string(replay.ID) != id {
				t.Fatalf("restart created another refund: %+v %v", replay, err)
			}
			if mode != "uncertain" && err != nil {
				t.Fatal(err)
			}
			result := x.atty.do("POST", endpoint, body, "Idempotency-Key", "synthetic-cancel-refund")
			if mode == "uncertain" {
				if result.code != 409 {
					t.Fatal(result.body)
				}
			} else if result.code != 201 || str(t, result.json, "id") != id {
				t.Fatalf("HTTP retry: %d %s", result.code, result.body)
			}
			if base.RefundCalls != 1 || x.count(`SELECT count(*) FROM core.payment_refunds`) != 1 {
				t.Fatal("retry issued a second refund")
			}
			if mode == "completed" || mode == "unverified" {
				if x.count(`SELECT count(*) FROM core.payment_refunds WHERE id=$1 AND status='completed' AND reference_number=$2`, id, transaction) != 1 {
					t.Fatal("SQL refund result does not match provider")
				}
				tx, ok := base.Get(transaction)
				if !ok {
					t.Fatal("fake refund missing")
				}
				if code := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), fake.RefundWebhook(tx)); code != 200 {
					t.Fatal(code)
				}
				if x.count(`SELECT count(*) FROM core.billing_records WHERE kind='lawpay_exception' AND body::jsonb->>'kind'='external_refund'`) != 0 {
					t.Fatal("known refund was treated as external")
				}
			}
			conflictBody := map[string]any{"amount_cents": 1100, "reason": "Synthetic refund cancellation"}
			if r := x.atty.do("POST", endpoint, conflictBody, "Idempotency-Key", "synthetic-cancel-refund"); r.code != 409 || !strings.Contains(r.body, "idempotency_conflict") {
				t.Fatalf("changed request: %d %s", r.code, r.body)
			}
			x.admin.must(200, "PUT", "/api/v1/matters/"+matter+"/wall", map[string]any{"user_ids": []string{x.principal(x.admin).UserID.String()}})
			// Replays must re-authorize current walls rather than returning a success cache.
			if r := x.atty.do("POST", endpoint, body, "Idempotency-Key", "synthetic-cancel-refund"); r.code != 404 {
				t.Fatalf("wall bypass on replay: %d %s", r.code, r.body)
			}
		})
	}
}

func TestLawPayRefundInFlightRetryAcrossInstances(t *testing.T) {
	x, base := lawPayFixture(t)
	matter, contact := x.matter("Synthetic refund overlap", "overlap-refund@example.test", nil)
	c := lpSubmit(t, x.staff, lpIntent(t, x, x.staff, matter, contact, "operating", 10000), fake.CardToken)
	payment := domain.ID(str(t, c.json, "payment_id"))
	other, err := Open(context.Background(), x.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.openLawPay(func(string, string) adapters.LawPay { return base })
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	defer unblock.Do(func() { close(release) })
	gateway := review7RefundGateway{LawPay: base.LawPay, after: func() { close(entered); <-release }}
	x.app.openLawPay(func(string, string) adapters.LawPay { return gateway })
	in := billing.RefundInput{AmountCents: 1000, Reason: "Synthetic concurrent refund", IdempotencyKey: "synthetic-overlap"}
	p := x.principal(x.atty)
	done := make(chan error, 1)
	go func() { _, err := x.app.Billing.RefundLawPay(context.Background(), p, payment, in); done <- err }()
	<-entered
	if _, err := other.Billing.RefundLawPay(context.Background(), p, payment, in); err == nil {
		t.Fatal("in-flight retry reported settled")
	}
	in.IdempotencyKey = "different-request"
	if _, err := other.Billing.RefundLawPay(context.Background(), p, payment, in); err == nil {
		t.Fatal("second key bypassed in-flight refund")
	}
	unblock.Do(func() { close(release) })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if base.RefundCalls != 1 || x.count(`SELECT count(*) FROM core.payment_refunds`) != 1 {
		t.Fatal("concurrent retry duplicated money")
	}
}

func TestLawPayMatterlessExceptionRoutes(t *testing.T) {
	x, g := lawPayFixture(t)
	matter, contact := x.matter("Synthetic unknown charge permissions", "unknown-authorization@example.test", nil)
	tx := g.AddCharge("synthetic-operating", "card", 1000)
	if code := lpHook(t, x, strings.Repeat("synthetic-hook-", 4), fake.ChargeWebhook(tx)); code != 200 {
		t.Fatal(code)
	}
	var id string
	if err := x.app.Pool.QueryRow(`SELECT id FROM core.billing_records WHERE kind='lawpay_exception'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/payment-exceptions/" + id
	for _, c := range []*client{x.atty, x.staff, x.acct} {
		readStatus := 403
		if c == x.atty {
			readStatus = 200
		}
		r := c.must(readStatus, "GET", "/api/v1/payment-exceptions", nil)
		if strings.Contains(r.body, id) {
			t.Fatal("matterless exception listed to non-admin")
		}
		c.must(403, "POST", path+"/resolve", map[string]any{"note": "Synthetic review"})
		c.must(403, "POST", path+"/record-payment", map[string]any{"matter_id": matter, "contact_id": contact})
	}
	// Both the form and MCP reach the same service rule.
	code, _, body := paymentFormResponse(t, x.atty, "POST", "/admin/payments/reconciliation", url.Values{"action": {"record_payment"}, "exception_id": {id}, "matter_id": {matter}, "contact_id": {contact}})
	if code != 403 {
		t.Fatalf("form bypass: %d %s", code, body)
	}
	r := mcpCall(x.atty, "recordUnknownPayment", map[string]any{"path": map[string]string{"exception_id": id}, "body": map[string]any{"matter_id": matter, "contact_id": contact}})
	if r.code != 200 || !strings.Contains(r.body, "403") {
		t.Fatalf("MCP bypass: %d %s", r.code, r.body)
	}
	x.admin.must(200, "POST", path+"/resolve", map[string]any{"note": "Synthetic administrator review"})
	x.admin.must(200, "POST", path+"/record-payment", map[string]any{"matter_id": matter, "contact_id": contact})
	if x.count(`SELECT count(*) FROM core.payments WHERE reference_number=$1`, tx.ID) != 1 {
		t.Fatal("admin could not record unknown charge")
	}
}
