package core

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// ensureWebhookToken makes the secret in LawPay's webhook address on the first start, so the
// Payments tab has an address to paste before anyone types a key. A saved one is kept. It looks at
// the stored text and doesn't open it: after a restore without the old key nothing sealed opens,
// and Togavsu must still start so that an admin can enter the secrets again.
func ensureWebhookToken(ctx context.Context, sealed *settings.SealingStore, reg *settings.Registry) error {
	const key = "lawpay.webhook_token"
	if demo.Enabled {
		return nil
	}
	stored, _, err := sealed.Raw(ctx, key)
	if err != nil || stored != "" {
		return err
	}
	_, err = reg.Set(ctx, key, rand.Text(), domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceSystem})
	return err
}

func (a *App) openLawPay(gateway func(string, string) adapters.LawPay, key []byte) {
	a.Billing.SetLawPay(billing.LawPayDeps{Gateway: gateway, SigningKey: key,
		Users: func(ctx context.Context) ([]domain.User, error) { return ListUsers(ctx, a) },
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
		ActiveReplenishment: func(ctx context.Context, p domain.Principal, matter, contact domain.ID) (domain.ID, error) {
			var id string
			rows, err := audit.Conn(ctx, a.Pool).QueryContext(ctx, `SELECT id FROM core.trust_replenishment_requests WHERE matter_id=$1 AND client_id=$2 AND status='active' ORDER BY created_at LIMIT 1`, matter, contact)
			if err != nil {
				return "", err
			}
			defer rows.Close()
			if rows.Next() {
				err = rows.Scan(&id)
			}
			return domain.ID(id), err
		},
	})
	a.Settings.ValidatePaymentProcessor = a.Billing.ValidatePaymentProcessor
	a.openNoGo()
}
func (a *App) lawPayRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/operating/payments/{payment_id}", a.intakePaymentJSON)
	m.HandleFunc("POST /api/v1/operating/payments/{payment_id}/write-failure", a.intakeWriteFailureJSON)
	m.HandleFunc("GET /api/v1/matters/{matter_id}/conflict-audit-records", func(w http.ResponseWriter, r *http.Request) {
		p, ok := a.paymentPrincipal(w, r, "conflicts:read", "matters:read")
		if !ok {
			return
		}
		rows, err := a.Practice.NoGoAudits(r.Context(), p, domain.ID(r.PathValue("matter_id")))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeDirectoryPage(a, w, r, rows)
	})
	m.HandleFunc("POST /api/v1/portal/pay/init", a.initPortalPayJSON)
	m.HandleFunc("POST /api/v1/portal/pay", a.portalPayJSON)
	m.HandleFunc("POST /api/v1/portal/pay/client-error", a.paymentClientErrorJSON)
	m.HandleFunc("POST /api/v1/operating/pay", a.operatingPayJSON)
	m.HandleFunc("GET /api/v1/payments/hosted-fields", a.hostedFieldsJSON)
	m.HandleFunc("GET /api/v1/payments/consult-fees", a.consultFeesJSON)
	m.HandleFunc("POST /api/v1/operating/payments/{payment_id}/attach", a.attachIntakePaymentJSON)
	m.HandleFunc("GET /api/v1/invoices/{invoice_id}/payability", a.invoicePayabilityJSON)
	m.HandleFunc("GET /api/v1/matters/{matter_id}/payability", a.matterPayabilityJSON)
	m.HandleFunc("POST /hooks/lawpay", func(w http.ResponseWriter, r *http.Request) {
		if demo.Enabled {
			http.NotFound(w, r)
			return
		}
		token, err := a.Settings.Get(r.Context(), "lawpay.webhook_token")
		expected := sha256.Sum256([]byte(token))
		provided := sha256.Sum256([]byte(r.URL.Query().Get("token")))
		if !hmac.Equal(expected[:], provided[:]) || err != nil || token == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			var over *http.MaxBytesError
			if errors.As(err, &over) {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
			} else {
				w.WriteHeader(http.StatusBadRequest)
			}
			return
		}
		if err := a.Billing.LawPayWebhook(r.Context(), raw); err != nil {
			writeErr(w, err)
			return
		}
		// A delivery naming a plan's recurring charge reads that plan from LawPay now.
		a.Billing.NudgePlans(r.Context(), raw)
		// One naming a refund or a void reads that charge, to show money LawPay gave back.
		a.Billing.NudgeRefunds(r.Context(), raw)
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	a.payPageRoutes(m)
	a.moduleCardRoutes(m)
	a.autopayRoutes(m)
}
func (a *App) paymentCaller(r *http.Request, scopes ...string) (domain.Principal, error) {
	p, err := a.principal(r)
	if err != nil {
		return p, err
	}
	if billing.ClientOnly(p) && p.ModuleID == "" && p.SessionID.IsZero() {
		return p, domain.Forbidden("use the client session or module token plus client context")
	}
	return p, a.scopes(r, scopes...)
}

func (a *App) paymentPrincipal(w http.ResponseWriter, r *http.Request, scopes ...string) (domain.Principal, bool) {
	p, err := a.paymentCaller(r, scopes...)
	if err != nil {
		writeErr(w, err)
	}
	return p, err == nil
}

func writePaymentResult(w http.ResponseWriter, result any, err error) {
	if err != nil {
		writePaymentError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func writePaymentError(w http.ResponseWriter, err error) {
	var e *billing.PaymentError
	if errors.As(err, &e) {
		body := map[string]any{"message": e.Message, "error": e.Message, "code": e.Code, "lawpay_transaction_id": e.TransactionID}
		if e.Details != nil {
			body["details"] = e.Details
		}
		writeJSON(w, e.HTTPStatus, body)
		return
	}
	writeErr(w, err)
}
func (a *App) initPortalPayJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:write", "trust:write")
	if !ok {
		return
	}
	var in billing.PayRequest
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.Billing.InitPortalPay(r.Context(), p, in)
	if err != nil {
		writePaymentError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, v)
}
func (a *App) portalPayJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:write", "trust:write")
	if !ok {
		return
	}
	var in billing.PayInput
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	raw, err := readStrict(w, r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	in.ClientIP = modules.ClientIP(r)
	a.idempotentCharge(w, r, p, "chargePortalPay", raw, func(w http.ResponseWriter) {
		v, err := a.Billing.PortalPay(r.Context(), p, in)
		writePaymentResult(w, v, err)
	})
}
func (a *App) paymentClientErrorJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:write")
	if !ok {
		return
	}
	// Only the matter and a code are kept. Older pay pages and portal modules also send
	// error_message and page_url; they are still accepted so those reports aren't lost,
	// but their values are discarded unread and never stored or logged. Any other field
	// is refused, and the user agent is never read, so a report can't carry a typed
	// number or a Hosted Fields token into the log (PLN-13).
	var in struct {
		MatterID  domain.ID `json:"matter_id"`
		ErrorCode string    `json:"error_code"`
		// Legacy fields: decoded only so a strict decode accepts them, then dropped.
		LegacyMessage *string `json:"error_message"`
		LegacyPage    *string `json:"page_url"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	in.LegacyMessage, in.LegacyPage = nil, nil
	if err := a.Billing.LogPaymentClientError(r.Context(), p, in.MatterID, in.ErrorCode); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
func (a *App) operatingPayJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:write")
	if !ok {
		return
	}
	var in struct {
		IgnoredAmount   json.RawMessage `json:"amount_cents"`
		ExpectedAmount  json.RawMessage `json:"expected_amount_cents"`
		TokenID         string          `json:"token_id"`
		FeeType         string          `json:"fee_type"`
		MatterID        domain.ID       `json:"matter_id"`
		ContactID       domain.ID       `json:"contact_id"`
		IntakeReference string          `json:"intake_reference"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	raw, err := readStrict(w, r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	// Store the established fee names on receipts for downstream consultation rules.
	switch in.FeeType {
	case "consult_standard":
		in.FeeType = "standard_consultation"
	case "consult_emergency":
		in.FeeType = "emergency_consultation"
	}
	// Replay before looking at today's fee. This read must not reserve a key:
	// a refused price must leave no writes and must allow a confirmed retry.
	if a.replayOperatingCharge(w, r, p, raw) {
		return
	}
	var expected *domain.Cents
	if len(in.ExpectedAmount) != 0 {
		var cents domain.Cents
		if string(in.ExpectedAmount) == "null" || json.Unmarshal(in.ExpectedAmount, &cents) != nil {
			writeErr(w, domain.Invalid("expected_amount_cents", "Send the price shown to the client as an integer number of cents."))
			return
		}
		expected = &cents
	}
	amount, err := a.Billing.CheckedOperatingFee(r.Context(), in.FeeType, expected)
	if err != nil {
		writePaymentError(w, err)
		return
	}
	a.idempotentCharge(w, r, p, "chargeOperatingFee", raw, func(w http.ResponseWriter) {
		// Existing-matter phone intake resolves the client's identity before charging.
		if !in.MatterID.IsZero() {
			if err = a.Billing.ValidateConsultPayment(r.Context(), p, in.ContactID, in.MatterID); err != nil {
				writeErr(w, err)
				return
			}
		} else if err = a.Billing.ValidateIntakePayment(r.Context(), p, in.ContactID, in.IntakeReference); err != nil {
			writeErr(w, err)
			return
		}
		processor, err := a.Billing.PaymentProcessor(r.Context())
		if err != nil {
			writeErr(w, err)
			return
		}
		if processor != billing.BuiltinLawPay {
			writeJSON(w, http.StatusOK, map[string]any{"processor": processor, "amount_cents": amount})
			return
		}
		tx, err := a.Billing.ChargeOperatingAmount(r.Context(), p, in.TokenID, amount)
		if err != nil {
			writePaymentError(w, err)
			return
		}
		if !in.MatterID.IsZero() {
			v, err := a.Billing.RecordConsultPayment(r.Context(), p, in.ContactID, in.MatterID, in.FeeType, tx)
			writePaymentResult(w, v, err)
			return
		}
		v, err := a.Billing.RecordIntakePayment(r.Context(), p, in.ContactID, in.IntakeReference, in.FeeType, tx)
		writePaymentResult(w, v, err)
	})
}

// replayOperatingCharge reads the existing reservation/result without inserting
// one. New requests still use idempotentCharge's atomic reservation, so racing
// calls cannot charge twice. Retention, actor and body checks match idempotentTx.
func (a *App) replayOperatingCharge(w http.ResponseWriter, r *http.Request, p domain.Principal, raw []byte) bool {
	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		return false
	}
	if len(key) > domain.IdempotencyKeyMaxChars {
		writeErr(w, domain.Invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters"))
		return true
	}
	var hash, body string
	var status int
	var at int64
	err := a.Pool.QueryRowContext(r.Context(), `SELECT request_hash,status,response,created_at FROM core_idempotency WHERE actor=$1 AND operation='chargeOperatingFee' AND idem_key=$2`, idempotencyActor(p), key).Scan(&hash, &status, &body, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return false
	}
	if err != nil {
		writeErr(w, err)
		return true
	}
	hours, err := a.intSetting(r.Context(), "api.idempotency_retention_hours")
	if err != nil {
		writeErr(w, err)
		return true
	}
	keep, err := time.ParseDuration(strconv.Itoa(hours) + "h")
	if err != nil {
		writeErr(w, err)
		return true
	}
	if !domain.FromUnixMicro(at).Add(keep).After(time.Now().UTC()) {
		return false
	}
	sum := sha256.Sum256(raw)
	if hash != hex.EncodeToString(sum[:]) {
		writeErr(w, &domain.APIError{Code: domain.CodeIdempotencyConflict, Message: "this Idempotency-Key was used with a different body"})
		return true
	}
	var response chargeResponse
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		writeErr(w, err)
		return true
	}
	w.Header().Set("Content-Type", response.ContentType)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(response.Data))
	return true
}
func (a *App) invoicePayabilityJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "invoices:read")
	if !ok {
		return
	}
	v, err := a.Billing.InvoicePayability(r.Context(), p, domain.ID(r.PathValue("invoice_id")))
	writeResult(w, v, err)
}
func (a *App) matterPayabilityJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "matters:read")
	if !ok {
		return
	}
	v, err := a.Billing.MatterPayability(r.Context(), p, domain.ID(r.PathValue("matter_id")))
	writeResult(w, v, err)
}

func (a *App) hostedFieldsJSON(w http.ResponseWriter, r *http.Request) {
	if _, ok := a.paymentPrincipal(w, r, "payments:read"); !ok {
		return
	}
	processor, err := a.Billing.PaymentProcessor(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	public, _ := a.Settings.Get(r.Context(), "lawpay.public_key")
	script := a.hostedFieldsScript(r.Context())
	if demo.Enabled {
		public, script = "", ""
	}
	standard, _ := a.Billing.OperatingFee(r.Context(), "standard_consultation")
	emergency, _ := a.Billing.OperatingFee(r.Context(), "emergency_consultation")
	w.Header().Set("Cache-Control", "no-store")
	enabled, _ := a.Settings.Get(r.Context(), "lawpay.consult_fee_enabled")
	config := map[string]any{"consult_fee_enabled": enabled == "true", "processor": processor, "public_key": public, "hosted_fields_url": script, "fees": map[string]domain.Cents{"standard_consultation": standard, "emergency_consultation": emergency}}
	if demo.Enabled {
		config["demo"] = true
	}
	writeJSON(w, http.StatusOK, config)
}

func (a *App) intakePaymentJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:read")
	if !ok {
		return
	}
	row, err := a.Billing.IntakePayment(r.Context(), p, domain.ID(r.PathValue("payment_id")))
	writeResult(w, row, err)
}
func (a *App) intakeWriteFailureJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:write")
	if !ok {
		return
	}
	var in struct {
		ErrorMessage string `json:"error_message"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	writePaymentError(w, a.Billing.ReportIntakeWriteFailure(r.Context(), p, domain.ID(r.PathValue("payment_id")), in.ErrorMessage))
}

func (a *App) consultFeesJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "settings:read")
	if !ok {
		return
	}
	if p.ModuleID == "" && !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) && !p.HasRole(domain.RoleAccountant) {
		writeErr(w, domain.Forbidden("staff access required"))
		return
	}
	var standard, emergency *int64
	for key, target := range map[string]**int64{"lawpay.consult_fee_cents": &standard, "lawpay.emergency_fee_cents": &emergency} {
		raw, err := a.Settings.Get(r.Context(), key)
		if err != nil {
			writeErr(w, err)
			return
		}
		if raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				writeErr(w, err)
				return
			}
			*target = &n
		}
	}
	enabled, err := a.Settings.Get(r.Context(), "lawpay.consult_fee_enabled")
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"enabled": enabled == "true", "standard_cents": standard, "emergency_cents": emergency, "currency": "usd"})
}
func (a *App) attachIntakePaymentJSON(w http.ResponseWriter, r *http.Request) {
	p, ok := a.paymentPrincipal(w, r, "payments:write")
	if !ok {
		return
	}
	var in struct {
		MatterID  domain.ID `json:"matter_id"`
		ContactID domain.ID `json:"contact_id"`
	}
	raw, err := readStrict(w, r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	if r.Header.Get("Idempotency-Key") == "" {
		writeErr(w, domain.Invalid("Idempotency-Key", "an idempotency key is required"))
		return
	}
	a.idempotentCharge(w, r, p, "attachOperatingIntakePayment:"+r.PathValue("payment_id"), raw, func(w http.ResponseWriter) {
		v, err := a.Billing.AttachIntakePayment(r.Context(), p, domain.ID(r.PathValue("payment_id")), in.MatterID, in.ContactID)
		writePaymentResult(w, v, err)
	})
}
