package billing

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/lawpay/fake"
)

type cancelLawPay struct {
	*fake.LawPay
	cancel     context.CancelFunc
	refundMode string
}

func (g *cancelLawPay) Charge(ctx context.Context, in adapters.ChargeRequest) (adapters.Transaction, error) {
	if err := ctx.Err(); err != nil {
		return adapters.Transaction{}, err
	}
	tx, err := g.LawPay.Charge(ctx, in)
	g.cancel()
	if g.refundMode == "mismatch" {
		tx.AmountCents++
	}
	return tx, err
}
func (g *cancelLawPay) Refund(ctx context.Context, id string, cents int64) (adapters.Transaction, error) {
	if ctx.Err() != nil {
		return adapters.Transaction{}, ctx.Err()
	}
	tx, err := g.LawPay.Refund(ctx, id, cents)
	g.cancel()
	switch g.refundMode {
	case "uncertain":
		return adapters.Transaction{}, fake.ErrNetwork
	case "unverified":
		tx.Status = "PENDING"
	}
	return tx, err
}
func (g *cancelLawPay) Transaction(ctx context.Context, id string) (adapters.Transaction, error) {
	if ctx.Err() != nil {
		return adapters.Transaction{}, ctx.Err()
	}
	tx, err := g.LawPay.Transaction(ctx, id)
	g.cancel()
	return tx, err
}
func (g *cancelLawPay) TransactionByReference(ctx context.Context, ref string) (adapters.Transaction, error) {
	if ctx.Err() != nil {
		return adapters.Transaction{}, ctx.Err()
	}
	tx, err := g.LawPay.TransactionByReference(ctx, ref)
	g.cancel()
	return tx, err
}

func review7Fixture(t *testing.T) (*fx, *fake.LawPay, PayIntent) {
	t.Helper()
	f := newFx(t)
	m, contact := f.matter("Synthetic cancellation recovery", "hourly", 0, 0)
	restore := overrideSettings(f.svc, settingOverride{"lawpay.secret_key": "synthetic", "lawpay.public_key": "synthetic-public", "lawpay.operating_account": "op", "lawpay.trust_account": "tr", "lawpay.webhook_token": strings.Repeat("synthetic-hook-", 4)})
	t.Cleanup(restore)
	g := fake.NewLawPay()
	f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return g }})
	c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: m.ID, ContactID: contact, AmountCents: 10000, Destination: DestOperating})
	if err != nil {
		t.Fatal(err)
	}
	c, err = f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken)
	if err != nil {
		t.Fatal(err)
	}
	return f, g, c
}

func TestLawPayChargeCancelledContinuation(t *testing.T) {
	for _, mode := range []string{"completed", "mismatch", "declined", "uncertain"} {
		t.Run(mode, func(t *testing.T) {
			f, base, old := review7Fixture(t)
			c, err := f.svc.CreatePayIntent(f.ctx, f.staff, PayRequest{Purpose: "staff_charge", MatterID: old.MatterID, ContactID: old.ContactID, Destination: DestOperating, AmountCents: 1000})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			g := &cancelLawPay{LawPay: base, cancel: cancel, refundMode: mode}
			alerts := 0
			f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return g }, Alert: func(ctx context.Context, e LawPayException) error { alerts++; return ctx.Err() }})
			if mode == "declined" {
				base.Script("decline")
			}
			if mode == "uncertain" {
				base.Script("network")
			}
			got, err := f.svc.SubmitPayIntent(ctx, f.staff, c.ID, fake.CardToken)
			if err != nil || ctx.Err() == nil {
				t.Fatalf("cancelled charge: %+v %v", got, err)
			}
			want := map[string]string{"completed": "recorded_completed", "mismatch": "verification_failed", "declined": "declined", "uncertain": "uncertain"}[mode]
			stored, err := f.svc.payIntent(f.ctx, c.ID)
			if err != nil || stored.State != want {
				t.Fatalf("lost result: %+v %v", stored, err)
			}
			if mode == "mismatch" && alerts != 1 {
				t.Fatal("cancelled mismatch lost alert")
			}
			if _, err := f.svc.SubmitPayIntent(f.ctx, f.staff, c.ID, fake.CardToken); err != nil {
				t.Fatal(err)
			}
			if base.ChargeCalls != 2 {
				t.Fatal("cancelled charge was sent again")
			}
		})
	}
}

func TestLawPayRefundCancelledResultAndRetry(t *testing.T) {
	for _, mode := range []string{"completed", "uncertain", "unverified", "declined"} {
		t.Run(mode, func(t *testing.T) {
			f, base, c := review7Fixture(t)
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			g := &cancelLawPay{LawPay: base, cancel: cancel, refundMode: mode}
			f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return g }})
			if mode == "declined" {
				base.Script("refund_fail")
			}
			in := RefundInput{AmountCents: 1000, Reason: "Synthetic cancellation", IdempotencyKey: "synthetic-refund-key"}
			ref, err := f.svc.RefundLawPay(ctx, f.attorney, c.PaymentID, in)
			if ctx.Err() == nil {
				t.Fatal("request was not cancelled inside refund")
			}
			if mode == "completed" && (err != nil || ref.Status != RefundCompleted) {
				t.Fatalf("completion: %+v %v", ref, err)
			}
			if mode != "completed" && err == nil {
				t.Fatal("unconfirmed refund reported completed")
			}
			var r lawPayRefund
			if err := f.st.Get(f.ctx, kindLawPayRefund, string(ref.ID), &r); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"completed": "posted", "uncertain": "uncertain", "unverified": "unverified", "declined": "failed"}[mode]
			if r.State != want || r.RequestKey == "" || r.RequestKey == in.IdempotencyKey {
				t.Fatalf("lost durable outcome: %+v", r)
			}
			if (mode == "completed" || mode == "unverified") && r.TransactionID == "" {
				t.Fatal("lost refund transaction id")
			}
			replay, replayErr := f.svc.RefundLawPay(f.ctx, f.attorney, c.PaymentID, in)
			if replay.ID != ref.ID || base.RefundCalls != 1 {
				t.Fatalf("retry sent money again: %+v %v calls=%d", replay, replayErr, base.RefundCalls)
			}
			if mode == "unverified" && (replayErr != nil || replay.Status != RefundCompleted) {
				t.Fatalf("retry did not reconcile: %+v %v", replay, replayErr)
			}
			if mode == "uncertain" {
				for _, key := range []string{"", "different-key"} {
					in.IdempotencyKey = key
					if _, err := f.svc.RefundLawPay(f.ctx, f.attorney, c.PaymentID, in); err == nil {
						t.Fatal("unresolved refund allowed another attempt")
					}
				}
			}
			if base.RefundCalls != 1 {
				t.Fatal("unresolved retry called provider")
			}
		})
	}
}

// Every provider read below cancels the caller after returning an actual money
// result. Memory.Atomic, like Postgres, refuses to commit a cancelled context.
func TestLawPayCancelledReconciliationContinuations(t *testing.T) {
	for _, path := range []string{"webhook_charge", "webhook_duplicate", "webhook_mismatch", "webhook_unknown", "sweep_charge", "sweep_reference", "sweep_absent", "sweep_refund", "sweep_refund_failed", "staff_settle", "record_unknown", "post_external", "proposal"} {
		t.Run(path, func(t *testing.T) {
			f, base, c := review7Fixture(t)
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			g := &cancelLawPay{LawPay: base, cancel: cancel}
			alerts, delivered := 0, 0
			f.svc.SetLawPay(LawPayDeps{Gateway: func(string, string) adapters.LawPay { return g }, Alert: func(ctx context.Context, e LawPayException) error { alerts++; return ctx.Err() }, DeliverAlerts: func(ctx context.Context) error { delivered = alerts; return ctx.Err() }})
			var err error
			tx, _ := base.Get(c.TransactionID)
			var e LawPayException
			exception := func(kind string, intent PayIntent, txid string) {
				t.Helper()
				if err := f.svc.openLawPayException(f.ctx, intent, kind, txid); err != nil {
					t.Fatal(err)
				}
				rows, err := f.svc.LawPayExceptions(f.ctx, f.admin)
				if err != nil {
					t.Fatal(err)
				}
				e = rows[len(rows)-1]
			}
			var ref Refund
			switch path {
			case "webhook_charge", "sweep_charge":
				c.State = "recorded_pending"
				c.Status = "AUTHORIZED"
				if err := f.svc.savePay(f.ctx, f.admin, c); err != nil {
					t.Fatal(err)
				}
				pay, err := f.svc.payment(f.ctx, c.PaymentID)
				if err != nil {
					t.Fatal(err)
				}
				pay.Status = PayPending
				if err := f.st.Put(f.ctx, kindPayment, string(pay.ID), pay); err != nil {
					t.Fatal(err)
				}
			case "webhook_duplicate":
				g.cancel = func() {}
				if err := f.svc.LawPayWebhook(f.ctx, strings.Repeat("synthetic-hook-", 4), fake.ChargeWebhook(tx)); err != nil {
					t.Fatal(err)
				}
				g.cancel = cancel
			case "webhook_mismatch":
				base.Update(tx.ID, func(tx *adapters.Transaction) { tx.AmountCents++ })
			case "webhook_unknown", "record_unknown":
				tx = base.AddCharge("op", "card", 2000)
			case "sweep_reference", "staff_settle":
				c.State = "uncertain"
				c.TransactionID = ""
				c.UpdatedAt = f.now.Add(-time.Hour)
				if err := f.svc.savePay(f.ctx, f.admin, c); err != nil {
					t.Fatal(err)
				}
			case "sweep_absent":
				c.ID = f.id()
				c.State = "uncertain"
				c.TransactionID = ""
				c.UpdatedAt = f.now.Add(-time.Hour)
				if err := f.svc.savePay(f.ctx, f.admin, c); err != nil {
					t.Fatal(err)
				}
			case "sweep_refund", "sweep_refund_failed":
				ref, err = f.svc.createPaymentRefund(f.ctx, f.attorney, c.PaymentID, RefundInput{AmountCents: 1000, Reason: "Synthetic recovery", Status: RefundPending})
				if err != nil {
					t.Fatal(err)
				}
				tx = base.DashboardRefund(c.TransactionID, 1000)
				if path == "sweep_refund_failed" {
					base.Settle(tx.ID, "FAILED")
				}
				r := lawPayRefund{ID: ref.ID, PaymentID: c.PaymentID, MatterID: c.MatterID, ChargeID: c.TransactionID, Destination: c.Destination, TransactionID: tx.ID, AmountCents: 1000, State: "unverified"}
				if err := f.svc.saveLawPayRefund(f.ctx, r); err != nil {
					t.Fatal(err)
				}
			case "post_external":
				tx = base.DashboardRefund(c.TransactionID, 1000)
			}
			switch path {
			case "record_unknown":
				exception("unknown_transaction", PayIntent{}, tx.ID)
			case "post_external":
				exception("external_refund", c, tx.ID)
			case "staff_settle":
				exception("charged_unrecorded", c, tx.ID)
			case "proposal":
				exception("refund_proposed", c, tx.ID)
			}
			switch {
			case strings.HasPrefix(path, "webhook_"):
				err = f.svc.LawPayWebhook(ctx, strings.Repeat("synthetic-hook-", 4), fake.ChargeWebhook(tx))
			case strings.HasPrefix(path, "sweep_"):
				err = f.svc.SweepLawPay(ctx)
			case path == "record_unknown":
				_, err = f.svc.RecordUnknownLawPay(ctx, f.admin, e.ID, c.MatterID, c.ContactID)
			case path == "post_external":
				ref, err = f.svc.PostExternalLawPayRefund(ctx, f.attorney, e.ID)
			case path == "staff_settle":
				err = f.svc.ResolveLawPayChargeException(ctx, f.attorney, e.ID, "Verified synthetic charge", "settle", tx.ID)
			case path == "proposal":
				ref, err = f.svc.IssueProposedLawPayRefund(ctx, f.attorney, e.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if ctx.Err() == nil {
				t.Fatal("caller was not cancelled during provider call")
			}
			switch path {
			case "webhook_mismatch", "webhook_unknown":
				if alerts != 1 {
					t.Fatal("cancelled request lost exception/outbox")
				}
			case "webhook_duplicate":
				rows, err := listOf[lawPayReceipt](f.ctx, f.st, "lawpay_hook")
				if err != nil || len(rows) != 1 || rows[0].DuplicateCount != 1 {
					t.Fatalf("duplicate receipt lost: %+v %v", rows, err)
				}
			case "sweep_refund", "sweep_refund_failed", "post_external", "proposal":
				rs, err := f.svc.ListPaymentRefunds(f.ctx, f.admin, c.PaymentID)
				if err != nil || len(rs) != 1 {
					t.Fatalf("refunds: %+v %v", rs, err)
				}
				want := RefundCompleted
				if path == "sweep_refund_failed" {
					want = RefundFailed
				}
				if rs[0].Status != want {
					t.Fatalf("refund status: %+v", rs[0])
				}
			default:
				got, err := f.svc.payIntent(f.ctx, c.ID)
				if err != nil {
					t.Fatal(err)
				}
				if path == "sweep_absent" {
					if got.State != "released" {
						t.Fatalf("release lost: %+v", got)
					}
				} else if got.State != "recorded_completed" {
					t.Fatalf("settlement lost: %+v", got)
				}
			}
			if e.ID != "" {
				got, err := f.svc.lawPayException(f.ctx, f.admin, e.ID, "")
				if err != nil || got.Status != "resolved" {
					t.Fatalf("resolution lost: %+v %v", got, err)
				}
			}
			if strings.HasPrefix(path, "sweep_") && delivered != alerts {
				t.Fatal("sweep did not drain outbox")
			}
		})
	}
}

func TestLawPayMatterlessPermissions(t *testing.T) {
	f, g, c := review7Fixture(t)
	tx := g.AddCharge("op", "card", 1000)
	if err := f.svc.openLawPayException(f.ctx, PayIntent{}, "unknown_transaction", tx.ID); err != nil {
		t.Fatal(err)
	}
	es, err := f.svc.LawPayExceptions(f.ctx, f.admin)
	if err != nil || len(es) != 1 {
		t.Fatalf("exceptions: %+v %v", es, err)
	}
	id := es[0].ID
	denied := func(err error) {
		t.Helper()
		var api *domain.APIError
		if !errors.As(err, &api) || api.Code != domain.CodeForbidden {
			t.Fatalf("expected forbidden, got %v", err)
		}
	}
	denied(f.svc.ResolveLawPayException(f.ctx, f.attorney, id, "Synthetic note"))
	_, err = f.svc.RecordUnknownLawPay(f.ctx, f.attorney, id, c.MatterID, c.ContactID)
	denied(err)
	for kind, action := range map[string]func() error{
		"external_refund": func() error { _, err := f.svc.PostExternalLawPayRefund(f.ctx, f.attorney, id); return err },
		"refund_proposed": func() error { _, err := f.svc.IssueProposedLawPayRefund(f.ctx, f.attorney, id); return err },
	} {
		e := es[0]
		e.Kind = kind
		if err := f.st.Put(f.ctx, kindLawPayException, string(id), e); err != nil {
			t.Fatal(err)
		}
		denied(action())
	}
	if err := f.st.Put(f.ctx, kindLawPayException, string(id), es[0]); err != nil {
		t.Fatal(err)
	}
	denied(f.svc.ResolveLawPayChargeException(f.ctx, f.attorney, id, "Synthetic note", "release", ""))
	if g.ReadCalls != 0 {
		t.Fatal("denied action reached provider")
	}
	if err := f.svc.ResolveLawPayException(f.ctx, f.admin, id, "Synthetic admin review"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.RecordUnknownLawPay(f.ctx, f.admin, id, c.MatterID, c.ContactID); err != nil {
		t.Fatal(err)
	}
	// Stored legacy or malformed records cannot turn an empty matter into a role-only grant.
	c.MatterID = ""
	c.State = "uncertain"
	if err := f.svc.savePay(f.ctx, f.admin, c); err != nil {
		t.Fatal(err)
	}
	r := lawPayRefund{ID: f.id(), PaymentID: c.PaymentID, State: "uncertain"}
	if err := f.st.Put(f.ctx, kindLawPayRefund, string(r.ID), r); err != nil {
		t.Fatal(err)
	}
	pay, err := f.svc.payment(f.ctx, c.PaymentID)
	if err != nil {
		t.Fatal(err)
	}
	pay.MatterID = ""
	if err := f.st.Put(f.ctx, kindPayment, string(pay.ID), pay); err != nil {
		t.Fatal(err)
	}
	for _, p := range []domain.Principal{f.attorney, f.staff, f.accountant} {
		rows, err := f.svc.LawPayTransactions(f.ctx, p)
		if err != nil || len(rows.Refunds) != 0 {
			t.Fatalf("matterless refunds visible: %+v %v", rows, err)
		}
		for _, row := range rows.Charges {
			if row.ID == c.ID {
				t.Fatal("matterless charge visible")
			}
		}
		_, err = f.svc.Payment(f.ctx, p, pay.ID)
		denied(err)
		_, err = f.svc.PayIntent(f.ctx, p, c.ID)
		denied(err)
		_, err = f.svc.SubmitPayIntent(f.ctx, p, c.ID, fake.CardToken)
		denied(err)
	}
	rows, err := f.svc.LawPayTransactions(f.ctx, f.admin)
	if err != nil || len(rows.Refunds) != 1 {
		t.Fatalf("admin cannot read matterless records: %+v %v", rows, err)
	}
	if _, err := f.svc.Payment(f.ctx, f.admin, pay.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PayIntent(f.ctx, f.admin, c.ID); err != nil {
		t.Fatal(err)
	}
}

func TestLawPayLinkedRefundIntentRequiresAccess(t *testing.T) {
	f, g, c := review7Fixture(t)
	other, contact := f.matter("Synthetic inaccessible refund target", "hourly", 0, 0)
	hidden := c
	hidden.ID = f.id()
	hidden.MatterID = other.ID
	hidden.ContactID = contact
	if err := f.svc.savePay(f.ctx, f.admin, hidden); err != nil {
		t.Fatal(err)
	}
	if err := f.ps.SetWall(f.ctx, f.admin, other.ID, []domain.ID{f.admin.UserID}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.openLawPayException(f.ctx, PayIntent{payMeta: payMeta{ID: hidden.ID}, MatterID: c.MatterID}, "external_refund", "synthetic-refund"); err != nil {
		t.Fatal(err)
	}
	es, err := f.svc.LawPayExceptions(f.ctx, f.attorney)
	if err != nil || len(es) != 1 {
		t.Fatalf("visible exception: %+v %v", es, err)
	}
	if _, err := f.svc.PostExternalLawPayRefund(f.ctx, f.attorney, es[0].ID); err == nil {
		t.Fatal("readable exception bypassed linked intent wall")
	}
	if g.ReadCalls != 0 {
		t.Fatal("denied target reached provider")
	}
}

func TestLawPayMatterlessInitializationEvents(t *testing.T) {
	f, _, c := review7Fixture(t)
	var init ProcessorInit
	if err := f.st.Get(f.ctx, kindProcessorInit, string(c.InitializationID), &init); err != nil {
		t.Fatal(err)
	}
	init.MatterID = ""
	if err := f.st.Put(f.ctx, kindProcessorInit, string(init.ID), init); err != nil {
		t.Fatal(err)
	}
	event := domain.Event{RecordType: "processor_initialization", RecordID: init.ID}
	for _, p := range []domain.Principal{f.attorney, f.staff, f.accountant} {
		if visible, err := f.svc.PaymentEventReadable(f.ctx, p, event); err != nil || visible {
			t.Fatalf("matterless initialization event exposed: %v %v", visible, err)
		}
	}
	if visible, err := f.svc.PaymentEventReadable(f.ctx, f.admin, event); err != nil || !visible {
		t.Fatalf("admin initialization event denied: %v %v", visible, err)
	}
}

func TestLawPayEmptyContactCannotBypassIntentAccess(t *testing.T) {
	f, g, c := review7Fixture(t)
	c.ContactID = ""
	c.State = "intent"
	if err := f.svc.savePay(f.ctx, f.admin, c); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.PayIntent(f.ctx, f.attorney, c.ID); err == nil {
		t.Fatal("empty contact intent readable")
	}
	if _, err := f.svc.SubmitPayIntent(f.ctx, f.attorney, c.ID, fake.CardToken); err == nil {
		t.Fatal("empty contact intent charged")
	}
	if _, err := f.svc.RecordUnknownLawPay(f.ctx, f.admin, "", "", ""); err == nil {
		t.Fatal("empty unknown authorization accepted")
	}
	if g.ChargeCalls != 1 {
		t.Fatal("malformed intent moved money")
	}
}

func TestLawPayMatterlessInvoiceAccess(t *testing.T) {
	f, _, c := review7Fixture(t)
	f.logTime(f.staff, c.MatterID, "2026-06-01", 10, nil)
	inv := f.sent(c.MatterID)
	inv.MatterID = ""
	if err := f.st.Put(f.ctx, kindInvoice, string(inv.ID), inv); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.InvoicePayability(f.ctx, f.attorney, inv.ID); err == nil {
		t.Fatal("matterless invoice payability visible to attorney")
	}
	if err := f.svc.ReopenOnlinePayment(f.ctx, f.attorney, inv.ID); err == nil {
		t.Fatal("attorney reopened matterless invoice")
	}
	if _, err := f.svc.InvoicePayability(f.ctx, f.admin, inv.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.ReopenOnlinePayment(f.ctx, f.admin, inv.ID); err != nil {
		t.Fatal(err)
	}
}

func TestLawPayCachedPaymentActionsRecheckAccess(t *testing.T) {
	for _, action := range []string{"status", "reverse", "refund_status"} {
		t.Run(action, func(t *testing.T) {
			f, _, c := review7Fixture(t)
			p := f.attorney
			h, err := NewHandler(f.svc, nil, func(*http.Request) (domain.Principal, error) { return p, nil })
			if err != nil {
				t.Fatal(err)
			}
			endpoint := "/api/v1/payments/" + string(c.PaymentID) + "/" + action
			body := `{"status":"completed"}`
			if action == "reverse" {
				body = `{"reason":"Synthetic reversal"}`
			}
			if action == "refund_status" {
				ref, err := f.svc.RefundLawPay(f.ctx, p, c.PaymentID, RefundInput{AmountCents: 1000, Reason: "Synthetic refund"})
				if err != nil {
					t.Fatal(err)
				}
				endpoint = "/api/v1/payments/" + string(c.PaymentID) + "/refunds/" + string(ref.ID) + "/status"
			}
			request := func() int {
				req := httptest.NewRequest("POST", endpoint, strings.NewReader(body))
				req.Header.Set("Idempotency-Key", "synthetic-cached-action")
				w := httptest.NewRecorder()
				h.Routes().ServeHTTP(w, req)
				return w.Code
			}
			if code := request(); code != 200 {
				t.Fatalf("initial write: %d", code)
			}
			if code := request(); code != 200 {
				t.Fatalf("authorized replay: %d", code)
			}
			p.Roles = []domain.Role{domain.RoleAccountant}
			if code := request(); code != 403 {
				t.Fatalf("demoted caller replayed cached write: %d", code)
			}
			p = f.attorney
			if err := f.ps.SetWall(f.ctx, f.admin, c.MatterID, []domain.ID{f.admin.UserID}); err != nil {
				t.Fatal(err)
			}
			if code := request(); code != 404 {
				t.Fatalf("walled caller replayed cached write: %d", code)
			}
		})
	}
}

func TestLawPayUnknownChargeTargetIDsRequired(t *testing.T) {
	f, g, c := review7Fixture(t)
	tx := g.AddCharge("op", "card", 1000)
	if err := f.svc.openLawPayException(f.ctx, PayIntent{}, "unknown_transaction", tx.ID); err != nil {
		t.Fatal(err)
	}
	es, err := f.svc.LawPayExceptions(f.ctx, f.admin)
	if err != nil || len(es) != 1 {
		t.Fatalf("exception: %+v %v", es, err)
	}
	for _, target := range []struct{ matter, contact domain.ID }{
		{"", c.ContactID}, {c.MatterID, ""}, {c.MatterID, f.id()}, {f.id(), c.ContactID},
	} {
		if _, err := f.svc.RecordUnknownLawPay(f.ctx, f.admin, es[0].ID, target.matter, target.contact); err == nil {
			t.Fatal("missing or unrelated target accepted")
		}
	}
	if g.ReadCalls != 0 {
		t.Fatal("invalid target reached provider")
	}
	rows, err := listOf[PayIntent](f.ctx, f.st, kindLawPayIntent)
	if err != nil || len(rows) != 1 {
		t.Fatalf("invalid target reserved payment: %+v %v", rows, err)
	}
}

func TestLawPayCancelledRecordingFailureKeepsRecovery(t *testing.T) {
	f, g, c := review7Fixture(t)
	// Model a provider success whose original core payment transaction rolled back.
	c.State = "charged_unrecorded"
	if err := f.svc.savePay(f.ctx, f.admin, c); err != nil {
		t.Fatal(err)
	}
	if err := f.st.Delete(f.ctx, kindPayment, string(c.PaymentID)); err != nil {
		t.Fatal(err)
	}
	f.svc.d.Store = failStore{Store: f.st, kind: kindPayment}
	ctx, cancel := context.WithCancel(f.ctx)
	cancel()
	got, err := f.svc.recordLawPay(ctx, c)
	if err != nil || got.State != "charged_unrecorded" || got.Attempts != 1 {
		t.Fatalf("lost failed-record counter: %+v %v", got, err)
	}
	stored, err := f.svc.payIntent(f.ctx, c.ID)
	if err != nil || stored.Attempts != 1 || stored.TransactionID != c.TransactionID {
		t.Fatalf("lost durable recovery: %+v %v", stored, err)
	}
	f.svc.d.Store = f.st
	got, err = f.svc.recordLawPay(f.ctx, stored)
	if err != nil || got.State != "recorded_completed" || g.ChargeCalls != 1 {
		t.Fatalf("recovery resent money or failed: %+v %v", got, err)
	}
}
