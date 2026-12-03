package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

func (a *App) openLawPay(gateway func(string, string) adapters.LawPay) {
	a.Billing.SetLawPay(billing.LawPayDeps{
		Gateway: gateway,
		NoGoDecisions: func(ctx context.Context) ([]billing.NoGoPaymentDecision, error) {
			rows, err := a.Pool.QueryContext(ctx, `SELECT body FROM core.practice_records WHERE kind='review'`)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			var out []billing.NoGoPaymentDecision
			for rows.Next() {
				var body []byte
				if err := rows.Scan(&body); err != nil {
					return nil, err
				}
				var review domain.ConflictReview
				if err := json.Unmarshal(body, &review); err != nil {
					return nil, err
				}
				if review.Decision == "no_go" {
					out = append(out, billing.NoGoPaymentDecision{ID: review.ID, MatterID: review.MatterID})
				}
			}
			return out, rows.Err()
		},
		TrustAccount: func(ctx context.Context, id domain.ID) error {
			acct, err := a.Trust.Account(ctx, domain.SystemPrincipal(), id)
			if err != nil {
				return err
			}
			if !acct.Active {
				return domain.Conflict("The LawPay trust account is inactive.")
			}
			return nil
		},
		ReplenishmentAmount: func(ctx context.Context, p domain.Principal, id domain.ID) (domain.Cents, error) {
			r, err := a.Trust.Replenishment(ctx, p, id)
			return domain.Cents(r.AmountCents), err
		},
		DepositsEnabled: func(ctx context.Context, id domain.ID) (bool, error) {
			var n int
			err := a.Pool.QueryRowContext(ctx, `SELECT count(*) FROM core.trust_replenishment_requests WHERE matter_id=$1`, id).Scan(&n)
			return n > int(0), err
		},
		Alert:         a.lawPayAlert,
		DeliverAlerts: func(ctx context.Context) error { _, err := a.DeliverMail(ctx); return err },
	})
	a.Settings.ValidatePaymentProcessor = a.Billing.ValidatePaymentProcessor
}
func (a *App) lawPayAlert(ctx context.Context, e billing.LawPayException) error {
	users, err := identity.NewPG(a.Pool).Users().List(ctx, repository.Filter{})
	if err != nil {
		return err
	}
	var responsible domain.ID
	if !e.MatterID.IsZero() {
		m, err := a.Store.Matter(ctx, e.MatterID)
		if err != nil {
			return err
		}
		responsible = m.ResponsibleAttorneyID
	}
	for _, u := range users.Items {
		roles, err := domain.ParseRoles(u.Roles)
		if err != nil || !u.Active {
			continue
		}
		p := domain.Principal{UserID: u.ID, Roles: roles}
		if !p.HasRole(domain.RoleAdmin) && u.ID != responsible {
			continue
		}
		// Generic alert text contains no matter identifiers, amounts or provider bodies.
		title := "A payment needs reconciliation. Open Administrative > Payments."
		if _, err := a.Trust.SendNotification(ctx, domain.Principal{Source: domain.SourceSystem, Roles: []domain.Role{domain.RoleAdmin}}, u.ID, "payment_exception", title, "/admin/payments/reconciliation"); err != nil {
			return err
		}
		if err := a.Trust.QueueSystemMail(ctx, "payment_exception", e.ID, u.Email, "Payment reconciliation exception", title); err != nil {
			return err
		}
	}
	return nil
}
func (a *App) lawPayRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/v1/pay-intents", a.createPayIntentJSON)
	m.HandleFunc("GET /api/v1/pay-intents/{intent_id}", a.payIntentJSON)
	m.HandleFunc("POST /api/v1/pay-intents/{intent_id}/submit", a.submitPayIntentJSON)
	m.HandleFunc("GET /api/v1/invoices/{invoice_id}/payability", a.invoicePayabilityJSON)
	m.HandleFunc("GET /api/v1/matters/{matter_id}/payability", a.matterPayabilityJSON)
	m.HandleFunc("GET /api/v1/payment-transactions", a.paymentTransactionsJSON)
	m.HandleFunc("GET /api/v1/payment-exceptions", a.paymentExceptionsJSON)
	m.HandleFunc("POST /api/v1/payment-exceptions/{exception_id}/resolve", a.resolvePaymentExceptionJSON)
	m.HandleFunc("POST /api/v1/invoices/{invoice_id}/reopen-online-payment", a.reopenOnlinePaymentJSON)
	m.HandleFunc("POST /api/v1/payments/reconcile", a.reconcilePaymentsJSON)
	m.HandleFunc("POST /api/v1/payments/connection-check", a.paymentConnectionCheckJSON)
	m.HandleFunc("POST /api/v1/payment-exceptions/{exception_id}/record-payment", a.recordUnknownPaymentJSON)
	m.HandleFunc("POST /api/v1/payment-exceptions/{exception_id}/post-refund", a.postExternalRefundJSON)
	m.HandleFunc("POST /api/v1/payment-exceptions/{exception_id}/issue-refund", a.issueProposedRefundJSON)
	m.HandleFunc("PUT /api/v1/matters/{matter_id}/payment-options", a.clientDepositOptionsJSON)
	// A single bucket per public receiver, matching inbound module hook semantics.
	var mu sync.Mutex
	var start time.Time
	var count int
	m.HandleFunc("POST /hooks/lawpay/{token}", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if err := a.Billing.ValidateLawPayWebhookToken(ctx, r.PathValue("token")); err != nil {
			writeErr(w, err)
			return
		}
		maxText, err := a.Settings.Get(ctx, "modules.inbound_webhook_max_bytes")
		if err != nil {
			writeErr(w, err)
			return
		}
		limit, _ := strconv.ParseInt(maxText, 10, 64)
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
		if err != nil {
			http.Error(w, "Payload too large", http.StatusRequestEntityTooLarge)
			return
		}
		rateText, err := a.Settings.Get(ctx, "modules.inbound_webhook_rate_per_minute")
		if err != nil {
			writeErr(w, err)
			return
		}
		rate, _ := strconv.Atoi(rateText)
		mu.Lock()
		if time.Since(start) >= time.Duration(60*1000*1000*1000) {
			start = time.Now()
			count = int(0)
		}
		count++
		allowed := count <= rate
		mu.Unlock()
		if !allowed {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "Rate limited", http.StatusTooManyRequests)
			return
		}
		if err := a.Billing.LawPayWebhook(ctx, r.PathValue("token"), raw); err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	a.payPageRoutes(m)
}
func (a *App) paymentCaller(r *http.Request, scopes ...string) (domain.Principal, error) {
	p, err := a.principal(r)
	if err != nil {
		return p, err
	}
	return p, a.scopes(r, scopes...)
}

// paymentActionCaller is shared by form and API mutations so bearer scopes agree.
func (a *App) paymentActionCaller(r *http.Request, action string) (domain.Principal, error) {
	destination := ""
	if action == "refund" {
		p, err := a.paymentCaller(r, "payments:write")
		if err != nil {
			return p, err
		}
		pay, err := a.Billing.Payment(r.Context(), p, domain.ID(r.FormValue("payment_id")))
		if err != nil {
			return p, err
		}
		destination = pay.Destination
	}
	return a.paymentCaller(r, billing.PaymentActionScopes(action, destination)...)
}
func (a *App) createPayIntentJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in billing.PayRequest
	raw, err := readStrict(w, r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.Destination == billing.DestTrust || billing.ClientOnly(p) {
		if err := a.scopes(r, "trust:write"); err != nil {
			writeErr(w, err)
			return
		}
	}
	// Creation only reserves identifiers/grants. Processor charges happen on submit,
	// after this response transaction has committed.
	res, replay, err := a.idempotentTx(r.Context(), p, "createPayIntent", r.Header.Get("Idempotency-Key"), raw, func(ctx context.Context) (idemResult, error) {
		row, err := a.Billing.CreatePayIntent(ctx, p, in)
		return idemResult{Status: http.StatusCreated, Body: row}, err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if replay {
		var original billing.PayIntent
		if err := json.Unmarshal(res.Body.(json.RawMessage), &original); err != nil {
			writeErr(w, err)
			return
		}
		if _, err := a.Billing.PayIntent(r.Context(), p, original.ID); err != nil {
			writeErr(w, err)
			return
		}
		w.Header().Set("Idempotent-Replay", "true")
	}
	writeJSON(w, res.Status, res.Body)
}
func (a *App) payIntentJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:read")
	if err != nil {
		writeErr(w, err)
		return
	}
	row, err := a.Billing.PayIntent(r.Context(), p, domain.ID(r.PathValue("intent_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, row)
}
func (a *App) submitPayIntentJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	row, err := a.Billing.PayIntent(r.Context(), p, domain.ID(r.PathValue("intent_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	if row.Destination == billing.DestTrust {
		if err := a.scopes(r, "trust:write"); err != nil {
			writeErr(w, err)
			return
		}
	}
	var in struct {
		Token string `json:"token"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	row, err = a.Billing.SubmitPayIntent(r.Context(), p, row.ID, in.Token)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, row)
}
func (a *App) invoicePayabilityJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "invoices:read")
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.Billing.InvoicePayability(r.Context(), p, domain.ID(r.PathValue("invoice_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
func (a *App) matterPayabilityJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "matters:read")
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.Billing.MatterPayability(r.Context(), p, domain.ID(r.PathValue("matter_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
func (a *App) paymentExceptionsJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:read")
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.Billing.LawPayExceptions(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	sort.Slice(v, func(i, j int) bool { return v[i].ID < v[j].ID })
	limitText, _ := a.Settings.Get(r.Context(), "api.page_size")
	limit, _ := strconv.Atoi(limitText)
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= int(0) {
			writeErr(w, domain.Invalid("limit", "must be positive"))
			return
		}
		limit = n
	}
	maxText, _ := a.Settings.Get(r.Context(), "api.max_page_size")
	maxLimit, _ := strconv.Atoi(maxText)
	if limit > maxLimit {
		limit = maxLimit
	}
	cursor := r.URL.Query().Get("cursor")
	start := sort.Search(len(v), func(i int) bool { return string(v[i].ID) > cursor })
	v = v[start:]
	var next *domain.ID
	if len(v) > limit {
		n := v[limit-1].ID
		next = &n
		v = v[:limit]
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": v, "page": map[string]any{"limit": limit, "next_cursor": next}})
}
func (a *App) resolvePaymentExceptionJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Note          string `json:"note"`
		Resolution    string `json:"resolution"`
		TransactionID string `json:"transaction_id"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Resolution == "settle" {
		if err := a.scopes(r, billing.PaymentActionScopes("settle_charge", "")...); err != nil {
			writeErr(w, err)
			return
		}
	}
	if in.Resolution == "" {
		err = a.Billing.ResolveLawPayException(r.Context(), p, domain.ID(r.PathValue("exception_id")), in.Note)
	} else {
		err = a.Billing.ResolveLawPayChargeException(r.Context(), p, domain.ID(r.PathValue("exception_id")), in.Note, in.Resolution, in.TransactionID)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
func (a *App) reopenOnlinePaymentJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.Billing.ReopenOnlinePayment(r.Context(), p, domain.ID(r.PathValue("invoice_id"))); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
func (a *App) reconcilePaymentsJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	if !p.HasRole(domain.RoleAdmin) {
		writeErr(w, domain.Forbidden("admin role required"))
		return
	}
	if err := a.Billing.SweepLawPay(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) paymentTransactionsJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:read")
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.Billing.LawPayTransactions(r.Context(), p)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, filterLawPayTransactions(v, r.URL.Query().Get("state"), r.URL.Query().Get("kind")))
}

func (a *App) recordUnknownPaymentJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentActionCaller(r, "record_payment")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Matter  domain.ID `json:"matter_id"`
		Contact domain.ID `json:"contact_id"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	row, err := a.Billing.RecordUnknownLawPay(r.Context(), p, domain.ID(r.PathValue("exception_id")), in.Matter, in.Contact)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, row)
}
func (a *App) postExternalRefundJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentActionCaller(r, "post_refund")
	if err != nil {
		writeErr(w, err)
		return
	}
	row, err := a.Billing.PostExternalLawPayRefund(r.Context(), p, domain.ID(r.PathValue("exception_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, billing.RefundView(row))
}
func (a *App) clientDepositOptionsJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentCaller(r, "payments:write")
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Enabled bool `json:"trust_deposits_enabled"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := a.Billing.SetClientDeposits(r.Context(), p, domain.ID(r.PathValue("matter_id")), in.Enabled); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *App) issueProposedRefundJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentActionCaller(r, "issue_refund")
	if err != nil {
		writeErr(w, err)
		return
	}
	row, err := a.Billing.IssueProposedLawPayRefund(r.Context(), p, domain.ID(r.PathValue("exception_id")))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, billing.RefundView(row))
}

func filterLawPayTransactions(v billing.LawPayReconciliation, state, kind string) billing.LawPayReconciliation {
	charges := v.Charges[:0]
	for _, c := range v.Charges {
		if kind != "refund" && (state == "" || c.State == state) {
			charges = append(charges, c)
		}
	}
	v.Charges = charges
	refunds := v.Refunds[:0]
	for _, r := range v.Refunds {
		if kind != "charge" && (state == "" || r.State == state) {
			refunds = append(refunds, r)
		}
	}
	v.Refunds = refunds
	return v
}

func (a *App) paymentConnectionCheckJSON(w http.ResponseWriter, r *http.Request) {
	p, err := a.paymentActionCaller(r, "test_connection")
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.Billing.TestLawPayConnection(r.Context(), p); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
