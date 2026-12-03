package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// These are unit conversions, not firm settings. The durations they scale are
// read from the registry at runtime.
const lawPaySecond = time.Duration(1000 * 1000 * 1000)
const lawPayMinute = 60 * lawPaySecond
const lawPayDay = 24 * 60 * lawPayMinute
const BuiltinLawPay = "lawpay"
const kindLawPayIntent = "lawpay_intent"
const kindLawPayRefund = "lawpay_refund"
const kindLawPayException = "lawpay_exception"

// LawPayDeps are the core-owned capabilities outside billing. Gateway is replaced by
// an in-memory fake in tests. Settings, including credentials, are read on each request.
type LawPayDeps struct {
	NoGoDecisions       func(context.Context) ([]NoGoPaymentDecision, error)
	Gateway             func(base, secret string) adapters.LawPay
	TrustAccount        func(context.Context, domain.ID) error
	ReplenishmentAmount func(context.Context, domain.Principal, domain.ID) (domain.Cents, error)
	DepositsEnabled     func(context.Context, domain.ID) (bool, error)
	// Alert queues notifications and mail only, joining the billing transaction.
	Alert         func(context.Context, LawPayException) error
	DeliverAlerts func(context.Context) error
}

// PaymentActionScopes is the bearer policy shared by API and reconciliation forms.
// Services separately enforce roles, walls and accounting permissions.
func PaymentActionScopes(action, destination string) []string {
	switch action {
	case "test_connection":
		return []string{"settings:write"}
	case "record_payment", "settle_charge":
		return []string{"payments:write", "trust:write"}
	case "post_refund", "issue_refund":
		return []string{"payments:write", "trust:withdraw"}
	case "refund":
		if destination == DestTrust {
			return []string{"payments:write", "trust:withdraw"}
		}
	}
	return []string{"payments:write"}
}

func (s *Service) SetLawPay(d LawPayDeps) { s.lawpay = d }

// PayRequest carries identifiers and integer cents. For client invoices and named
// replenishments the server replaces AmountCents with the core's current amount.
type PayRequest struct {
	Purpose                string       `json:"purpose"`
	MatterID               domain.ID    `json:"matter_id"`
	ContactID              domain.ID    `json:"contact_id"`
	InvoiceID              domain.ID    `json:"invoice_id"`
	ReplenishmentRequestID domain.ID    `json:"replenishment_request_id"`
	Destination            string       `json:"destination"`
	AmountCents            domain.Cents `json:"amount_cents"`
}

type payMeta struct {
	ID        domain.ID `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy domain.ID `json:"created_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

func payMetaOf(m domain.Meta) payMeta { return payMeta{m.ID, m.CreatedAt, m.CreatedBy, m.UpdatedAt} }

type PayIntent struct {
	payMeta
	Processor           string       `json:"processor"`
	MatterID            domain.ID    `json:"matter_id"`
	ContactID           domain.ID    `json:"contact_id"`
	InvoiceID           domain.ID    `json:"invoice_id,omitempty"`
	CoreInvoiceID       domain.ID    `json:"core_invoice_id,omitempty"`
	ReplenishmentID     domain.ID    `json:"replenishment_request_id,omitempty"`
	TrustAccountID      domain.ID    `json:"trust_account_id,omitempty"`
	InitializationID    domain.ID    `json:"initialization_id"`
	PaymentID           domain.ID    `json:"payment_id"`
	AmountCents         domain.Cents `json:"amount_cents"`
	Destination         string       `json:"destination"`
	State               string       `json:"state"`
	Method              string       `json:"method,omitempty"`
	TransactionID       string       `json:"transaction_id,omitempty"`
	Status              string       `json:"processor_status,omitempty"`
	Code                string       `json:"code,omitempty"`
	Message             string       `json:"message,omitempty"`
	Attempts            int          `json:"attempts"`
	ExpiresAt           time.Time    `json:"expires_at"`
	OnlineReopened      bool         `json:"online_reopened,omitempty"`
	CompletedVerifiedAt *time.Time   `json:"completed_verified_at,omitempty"`
	RefundWarning       string       `json:"refund_warning,omitempty"`
}

type lawPaySettings struct {
	base, secret, operating, trust string
	trustID                        domain.ID
	requestTimeout                 time.Duration
}

func (s *Service) lawPaySettings(ctx context.Context) (lawPaySettings, error) {
	st := lawPaySettings{base: s.setting(ctx, "lawpay.api_url"), secret: s.setting(ctx, "lawpay.secret_key"), operating: s.setting(ctx, "lawpay.operating_account"), trust: s.setting(ctx, "lawpay.trust_account"), trustID: domain.ID(s.setting(ctx, "lawpay.core_trust_account"))}
	st.requestTimeout = time.Duration(s.settingInt(ctx, "lawpay.request_timeout_seconds")) * lawPaySecond
	if st.secret == "" || st.operating == "" || st.trust == "" || s.setting(ctx, "lawpay.public_key") == "" {
		return st, domain.Conflict("LawPay is not set up. Open Administrative > Payments.")
	}
	return st, nil
}
func (st lawPaySettings) account(dest string) string {
	if dest == DestTrust {
		return st.trust
	}
	return st.operating
}
func (s *Service) gateway(st lawPaySettings) adapters.LawPay {
	if s.lawpay.Gateway != nil {
		return s.lawpay.Gateway(st.base, st.secret)
	}
	return adapters.NewLawPayHTTP(st.base, st.secret, nil, st.requestTimeout)
}

// Bound provider work separately from the durable writes that follow it. In
// particular, an expired charge context must not prevent saving an uncertain result.
func (st lawPaySettings) callContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, st.requestTimeout)
}
func (s *Service) lawPayTrust(ctx context.Context, st lawPaySettings) error {
	if st.trustID.IsZero() || s.lawpay.TrustAccount == nil {
		return domain.Conflict("Choose an active Togavsu trust account in Administrative > Payments.")
	}
	return s.lawpay.TrustAccount(ctx, st.trustID)
}

// lawPayRead applies the same matterless rule to every staff LawPay read and action.
func (s *Service) lawPayRead(ctx context.Context, p domain.Principal, matter domain.ID) error {
	if matter.IsZero() && !p.HasRole(domain.RoleAdmin) && p.Source != domain.SourceSystem {
		return domain.Forbidden("only admins access matterless LawPay records")
	}
	return s.readBilling(ctx, p, matter)
}

func (s *Service) payAccess(ctx context.Context, p domain.Principal, matter, contact domain.ID) error {
	if matter.IsZero() {
		return s.lawPayRead(ctx, p, matter)
	}
	if contact.IsZero() || !s.isParty(matter, contact) {
		return domain.NotFound("contact")
	}
	if ClientOnly(p) {
		if err := s.gate.Allow(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead, MatterID: matter, SharedWithClient: true}); err != nil {
			return err
		}
		u, err := s.d.Practice.User(ctx, p.UserID)
		if err != nil || u.ContactID != contact || !s.isClient(matter, contact) {
			return domain.NotFound("matter")
		}
		return nil
	}
	return s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, matter)
}

func (s *Service) CreatePayIntent(ctx context.Context, p domain.Principal, in PayRequest) (PayIntent, error) {
	processor := s.setting(ctx, "payments.processor")
	client := ClientOnly(p)
	if client {
		u, err := s.d.Practice.User(ctx, p.UserID)
		if err != nil {
			return PayIntent{}, err
		}
		in.ContactID = u.ContactID
		switch in.Purpose {
		case "invoice_pay":
			inv, err := s.Invoice(ctx, p, in.InvoiceID)
			if err != nil {
				return PayIntent{}, domain.NotFound("invoice")
			}
			if !in.MatterID.IsZero() && inv.MatterID != in.MatterID {
				return PayIntent{}, domain.NotFound("invoice")
			}
			in.MatterID = inv.MatterID
			view, err := s.InvoicePayability(ctx, p, inv.ID)
			if err != nil {
				return PayIntent{}, err
			}
			if !view.Payable {
				return PayIntent{}, domain.Conflict("This invoice is not available for online payment.")
			}
			in.AmountCents = inv.BalanceDueCents
			in.Destination = s.setting(ctx, "lawpay.invoice_pay_destination")
		case "trust_deposit":
			if err := s.payAccess(ctx, p, in.MatterID, in.ContactID); err != nil {
				return PayIntent{}, err
			}
			view, err := s.MatterPayability(ctx, p, in.MatterID)
			if err != nil {
				return PayIntent{}, err
			}
			if !view.Enabled {
				return PayIntent{}, domain.NotFound("matter")
			}
			in.Destination = DestTrust
		default:
			return PayIntent{}, domain.Invalid("purpose", "must be invoice_pay or trust_deposit")
		}
	}
	if in.ContactID.IsZero() {
		ids := s.clientParties(in.MatterID)
		if len(ids) > 0 {
			in.ContactID = ids[0]
		}
	}
	if err := s.payAccess(ctx, p, in.MatterID, in.ContactID); err != nil {
		return PayIntent{}, err
	}
	if !in.ReplenishmentRequestID.IsZero() {
		rr, err := s.d.Trust.Replenishment(ctx, p, in.ReplenishmentRequestID)
		if err != nil || rr.MatterID != in.MatterID || rr.ClientID != in.ContactID || rr.Status != "active" {
			return PayIntent{}, domain.NotFound("trust_replenishment")
		}
		if s.lawpay.ReplenishmentAmount == nil {
			return PayIntent{}, ErrTrustUnavailable
		}
		amount, err := s.lawpay.ReplenishmentAmount(ctx, p, in.ReplenishmentRequestID)
		if err != nil {
			return PayIntent{}, err
		}
		in.AmountCents = amount
	}
	if int64(in.AmountCents) < int64(s.settingInt(ctx, "lawpay.min_charge_cents")) || int64(in.AmountCents) > int64(s.settingInt(ctx, "lawpay.max_charge_cents")) {
		return PayIntent{}, domain.Invalid("amount_cents", "is outside the charge limits")
	}
	if in.Destination == "" {
		in.Destination = DestOperating
	}
	st := lawPaySettings{trustID: domain.ID(s.setting(ctx, "lawpay.core_trust_account"))}
	if processor == BuiltinLawPay {
		var err error
		st, err = s.lawPaySettings(ctx)
		if err != nil {
			return PayIntent{}, err
		}
		if in.Destination == DestTrust {
			if err := s.lawPayTrust(ctx, st); err != nil {
				return PayIntent{}, err
			}
		}
	}
	if !in.InvoiceID.IsZero() {
		inv, err := s.Invoice(ctx, p, in.InvoiceID)
		if err != nil {
			return PayIntent{}, err
		}
		if inv.MatterID != in.MatterID {
			return PayIntent{}, domain.Invalid("invoice_id", "must belong to the payment matter")
		}
		if !inv.Open() {
			return PayIntent{}, domain.Conflict("This invoice is no longer open for payment.")
		}
		if in.AmountCents > inv.BalanceDueCents {
			return PayIntent{}, domain.Invalid("amount_cents", "is more than the balance due "+money(inv.BalanceDueCents))
		}
	}
	coreInvoice := in.InvoiceID
	if in.Destination == DestTrust {
		coreInvoice = ""
	}
	init, err := s.initiateProcessorPayment(ctx, p, ProcessorInput{ProcessorModuleID: processor, ContactID: in.ContactID, MatterID: in.MatterID, AmountCents: in.AmountCents, Destination: in.Destination, TrustAccountID: func() domain.ID {
		if in.Destination == DestTrust {
			return st.trustID
		}
		return ""
	}(), InvoiceID: coreInvoice, ReplenishmentRequestID: in.ReplenishmentRequestID}, processor == BuiltinLawPay)
	if err != nil {
		return PayIntent{}, err
	}
	meta, err := s.meta(p)
	if err != nil {
		return PayIntent{}, err
	}
	row := PayIntent{payMeta: payMetaOf(meta), Processor: processor, MatterID: in.MatterID, ContactID: in.ContactID, InvoiceID: in.InvoiceID, CoreInvoiceID: coreInvoice, ReplenishmentID: in.ReplenishmentRequestID, TrustAccountID: init.TrustAccountID, InitializationID: init.ID, PaymentID: init.PaymentID, AmountCents: in.AmountCents, Destination: in.Destination, State: "intent", ExpiresAt: s.now().Add(time.Duration(s.settingInt(ctx, "lawpay.pay_intent_minutes")) * lawPayMinute)}
	if processor != BuiltinLawPay {
		row.State = "module_authorized"
		row.Message = "The selected processor is handling this payment."
	}
	err = s.write(ctx, p, func(t *txn) error {
		if err := t.put(kindLawPayIntent, row.ID, row); err != nil {
			return err
		}
		if err := t.created(kindLawPayIntent, row.ID, row, ""); err != nil {
			return err
		}
		return t.event("payment.intent_created", kindLawPayIntent, row.ID, row.MatterID, "Payment intent created", false)
	})
	return row, err
}

func (s *Service) payIntent(ctx context.Context, id domain.ID) (PayIntent, error) {
	var c PayIntent
	if err := s.d.Store.Get(ctx, kindLawPayIntent, string(id), &c); err != nil {
		if errors.Is(err, ErrNotFound) {
			return c, domain.NotFound("pay_intent")
		}
		return c, err
	}
	return c, nil
}
func (s *Service) PayIntent(ctx context.Context, p domain.Principal, id domain.ID) (PayIntent, error) {
	c, err := s.payIntent(ctx, id)
	if err != nil {
		return c, err
	}
	if err = s.payAccess(ctx, p, c.MatterID, c.ContactID); err != nil {
		return PayIntent{}, err
	}
	return s.projectPayIntent(ctx, c)
}

// A module records its reserved payment through the existing grant seam. Reads
// project that payment's live status without changing which processor owns it.
func (s *Service) projectPayIntent(ctx context.Context, c PayIntent) (PayIntent, error) {
	if c.Processor == BuiltinLawPay || c.State != "module_authorized" {
		return c, nil
	}
	pay, err := s.payment(ctx, c.PaymentID)
	if err != nil {
		var api *domain.APIError
		if errors.As(err, &api) && api.Code == domain.CodeNotFound {
			return c, nil
		}
		return c, err
	}
	if pay.Source != c.Processor {
		return c, domain.Conflict("The reserved payment belongs to a different processor.")
	}
	c.State = "recorded_" + pay.Status
	c.Method = pay.Method
	c.TransactionID = pay.ReferenceNumber
	return c, nil
}

// lockPay joins the store transaction; Postgres serializes a claim across core processes.
func (s *Service) lockPay(ctx context.Context, id domain.ID) error {
	if pg, ok := s.d.Store.(*Postgres); ok {
		_, err := audit.Conn(ctx, pg.pool).ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "lawpay:"+string(id))
		return err
	}
	return nil
}
func (s *Service) SubmitPayIntent(ctx context.Context, p domain.Principal, id domain.ID, token string) (PayIntent, error) {
	c, err := s.PayIntent(ctx, p, id)
	if err != nil {
		return c, err
	}
	if c.State != "intent" {
		return c, nil
	}
	if c.MatterID.IsZero() || c.ContactID.IsZero() {
		return c, domain.Conflict("A charge requires a matter and contact.")
	}
	if token == "" {
		return c, domain.Invalid("token", "a hosted fields token is required")
	}
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return c, err
	}
	if c.Destination == DestTrust {
		if err := s.lawPayTrust(ctx, st); err != nil {
			return c, err
		}
	}
	claimed := false
	err = s.write(ctx, p, func(t *txn) error {
		if err := s.lockPay(t.ctx, c.ContactID); err != nil {
			return err
		}
		if !c.InvoiceID.IsZero() {
			if err := s.lockPay(t.ctx, c.InvoiceID); err != nil {
				return err
			}
		}
		if err := s.lockPay(t.ctx, id); err != nil {
			return err
		}
		var err error
		c, err = s.payIntent(t.ctx, id)
		if err != nil {
			return err
		}
		if c.State != "intent" {
			return nil
		}
		if !s.now().Before(c.ExpiresAt) {
			c.State = "expired"
			c.Code = "PAY-EXPIRED"
			return t.put(kindLawPayIntent, id, c)
		}
		if ClientOnly(p) {
			rows, err := listOf[PayIntent](t.ctx, s.d.Store, kindLawPayIntent)
			if err != nil {
				return err
			}
			var n int
			for _, r := range rows {
				if r.ContactID == c.ContactID && r.State != "intent" && r.State != "expired" && r.UpdatedAt.After(s.now().Add(-time.Duration(s.settingInt(ctx, "lawpay.attempt_window_minutes"))*lawPayMinute)) {
					n++
				}
			}
			if n >= s.settingInt(ctx, "lawpay.attempts_per_window") {
				return &domain.APIError{Code: "rate_limited", Message: "Too many payment attempts. Try again later."}
			}
		}
		if !c.InvoiceID.IsZero() {
			inv, err := s.invoice(t.ctx, c.InvoiceID)
			if err != nil {
				return err
			}
			if !inv.Open() {
				return domain.Conflict("This invoice is no longer open for payment.")
			}
			progress, err := s.invoicePayInProgress(t.ctx, c.InvoiceID, c.ID)
			if err != nil {
				return err
			}
			if positive(int64(progress)) {
				return domain.Conflict("Another payment is already in progress for this invoice. Contact the firm before trying again.")
			}
			if c.AmountCents > inv.BalanceDueCents-progress {
				return domain.Conflict("The invoice balance has changed. Open a new payment page for the current balance.")
			}
		}
		claimed = true
		c.State = "charging"
		c.UpdatedAt = s.now()
		return t.put(kindLawPayIntent, id, c)
	})
	if err != nil || !claimed {
		return c, err
	}
	// The claim was persisted before calling LawPay. A crash leaves an uncertain charge
	// for reconciliation; it never automatically sends another charge.
	bg := context.WithoutCancel(ctx)
	callCtx, cancel := st.callContext(bg)
	tx, callErr := s.gateway(st).Charge(callCtx, adapters.ChargeRequest{AccountID: st.account(c.Destination), TokenID: token, Reference: string(c.ID), AmountCents: int64(c.AmountCents)})
	cancel()
	lostClaim := false
	err = s.write(bg, p, func(t *txn) error {
		if err := s.lockPay(t.ctx, id); err != nil {
			return err
		}
		var err error
		c, err = s.payIntent(t.ctx, id)
		if err != nil {
			return err
		}
		if c.State != "charging" {
			lostClaim = true
			return nil
		}
		if callErr != nil {
			c.State = "uncertain"
			c.Code = "PAY-CHRG-UNKNOWN"
			c.Message = "LawPay did not confirm the charge. Contact the firm before trying again."
			if adapters.Declined(callErr) {
				c.State = "declined"
				c.Code = "PAY-CHRG-DECLINED"
				c.Message = "Card declined"
			}
			return t.put(kindLawPayIntent, c.ID, c)
		}
		c.TransactionID, c.Status, c.Method = tx.ID, tx.Status, adapters.Method(tx.MethodType)
		c.State = "charged_unrecorded"
		c.Code = "PAY-CHRG-UNRECORDED"
		c.Message = fmt.Sprintf("LawPay transaction %s was charged but could not be recorded. Contact the firm.", tx.ID)
		if err := t.put(kindLawPayIntent, c.ID, c); err != nil {
			return err
		}
		if tx.ID == "" || tx.AccountID != st.account(c.Destination) || tx.AmountCents != int64(c.AmountCents) || strings.EqualFold(tx.Type, "REFUND") {
			c.State = "verification_failed"
			if err := t.put(kindLawPayIntent, c.ID, c); err != nil {
				return err
			}
			return nil
		}
		switch adapters.Map(tx, false) {
		case adapters.OutcomeDeclined, adapters.OutcomeFailed:
			c.State = "declined"
			c.Code = "PAY-CHRG-DECLINED"
			c.Message = "Card declined"
			return t.put(kindLawPayIntent, c.ID, c)
		case adapters.OutcomePending, adapters.OutcomeCompleted:
		default:
			c.State = "uncertain"
			return t.put(kindLawPayIntent, c.ID, c)
		}
		return nil
	})
	if err != nil {
		return c, err
	}
	if lostClaim && callErr == nil && tx.ID != "" {
		// A release while the call was in flight cannot discard money. Recover
		// against the original authorization, or retain its transaction for staff.
		if err := s.recoverLawPayCharge(bg, domain.SystemPrincipal(), st, c, tx); err != nil {
			if alertErr := s.openLawPayException(bg, c, "charged_unrecorded", tx.ID); alertErr != nil {
				return c, errors.Join(err, alertErr)
			}
		}
		return s.payIntent(bg, id)
	}
	if c.State == "verification_failed" {
		kind := "account_mismatch"
		if tx.AmountCents != int64(c.AmountCents) {
			kind = "amount_mismatch"
		}
		return c, s.openLawPayException(bg, c, kind, tx.ID)
	}
	if c.State == "charged_unrecorded" {
		return s.recordLawPay(bg, c)
	}
	return c, nil
}

func (s *Service) savePay(ctx context.Context, p domain.Principal, c PayIntent) error {
	return s.write(ctx, p, func(t *txn) error { return t.put(kindLawPayIntent, c.ID, c) })
}

// The durable intent retains its original authorizer. Posting a verified charge is
// system recovery of that authorization, even if the person's access later changes.
func (s *Service) recordLawPay(ctx context.Context, c PayIntent) (PayIntent, error) {
	ctx = context.WithoutCancel(ctx)
	p := domain.SystemPrincipal()
	err := s.write(ctx, p, func(t *txn) error {
		if err := s.lockPay(t.ctx, c.ID); err != nil {
			return err
		}
		current, err := s.payIntent(t.ctx, c.ID)
		if err != nil {
			return err
		}
		if current.State != "charged_unrecorded" {
			c = current
			return nil
		}
		c = current
		status := PayCompleted
		if adapters.Map(adapters.Transaction{Type: "CHARGE", Status: c.Status, MethodType: func() string {
			if c.Method == "ach" {
				return "bank"
			}
			return "card"
		}()}, false) == adapters.OutcomePending {
			status = PayPending
		}
		if _, err := s.payment(t.ctx, c.PaymentID); err != nil {
			row, err := s.buildPayment(t.ctx, p, PaymentInput{ContactID: c.ContactID, MatterID: c.MatterID, AmountCents: c.AmountCents, Destination: c.Destination, TrustAccountID: c.TrustAccountID, Method: c.Method, ReferenceNumber: c.TransactionID, Status: status, InvoiceID: c.CoreInvoiceID, Source: BuiltinLawPay, ReplenishmentRequestID: c.ReplenishmentID})
			if err != nil {
				return err
			}
			row.ID = c.PaymentID
			if err = s.insertPayment(t, &row); err != nil {
				return err
			}
		}
		c.State = "recorded_" + status
		c.Code = ""
		c.Message = "Payment received. Thank you."
		if status == PayPending {
			c.Message = "Your bank payment is processing. It can take a few business days to clear."
		}
		return t.put(kindLawPayIntent, c.ID, c)
	})
	if err != nil {
		return s.failedLawPayRecord(ctx, c)
	}
	return c, nil
}

func (s *Service) failedLawPayRecord(ctx context.Context, c PayIntent) (PayIntent, error) {
	ctx = context.WithoutCancel(ctx)
	err := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		if err := s.lockPay(t.ctx, c.ID); err != nil {
			return err
		}
		var err error
		c, err = s.payIntent(t.ctx, c.ID)
		if err != nil {
			return err
		}
		if c.State != "charged_unrecorded" {
			return nil
		}
		c.Attempts++
		return t.put(kindLawPayIntent, c.ID, c)
	})
	return c, err
}

// InvoicePayability is the core read the portal consumes; the core remains the source
// of invoice amounts. Trust funding suppresses a second payment until staff reopen it.
type InvoicePayability struct {
	InvoiceID       domain.ID    `json:"invoice_id"`
	Payable         bool         `json:"payable"`
	Reason          string       `json:"unpayable_reason"`
	InProgressCents domain.Cents `json:"in_progress_cents"`
}

func (s *Service) InvoicePayability(ctx context.Context, p domain.Principal, id domain.ID) (InvoicePayability, error) {
	inv, err := s.Invoice(ctx, p, id)
	if err != nil {
		return InvoicePayability{}, err
	}
	if inv.MatterID.IsZero() {
		if err := s.lawPayRead(ctx, p, inv.MatterID); err != nil {
			return InvoicePayability{}, err
		}
	}
	if inv.Status == StatusVoid || inv.Status == StatusDraft {
		return InvoicePayability{}, domain.NotFound("invoice_payability")
	}
	v := InvoicePayability{InvoiceID: id, Payable: inv.Open()}
	if !v.Payable {
		v.Reason = "zero_balance"
		return v, nil
	}
	if s.setting(ctx, "payments.processor") == BuiltinLawPay {
		if _, err := s.lawPaySettings(ctx); err != nil {
			v.Payable = false
			v.Reason = "not_configured"
			return v, nil
		}
	}
	v.InProgressCents, err = s.invoicePayInProgress(ctx, id, "")
	if err != nil {
		return v, err
	}
	if positive(int64(v.InProgressCents)) {
		v.Payable = false
		v.Reason = "in_progress"
	}
	return v, nil
}

// Unsubmitted pages do not reserve money. The claim transaction serializes pages
// on the invoice and counts every state that may already have moved money.
func (s *Service) invoicePayInProgress(ctx context.Context, invoice, exclude domain.ID) (domain.Cents, error) {
	rows, err := listOf[PayIntent](ctx, s.d.Store, kindLawPayIntent)
	if err != nil {
		return 0, err
	}
	var progress domain.Cents
	for _, c := range rows {
		if c.InvoiceID != invoice || c.ID == exclude {
			continue
		}
		c, err = s.projectPayIntent(ctx, c)
		if err != nil {
			return 0, err
		}
		if c.State == "module_authorized" && s.now().Before(c.ExpiresAt) {
			c.State = "charging"
		}
		if c.State == "charging" || c.State == "charged_unrecorded" || c.State == "recorded_pending" || c.State == "uncertain" || c.State == "verification_failed" || c.State == "recorded_completed" && c.Destination == DestTrust && !c.OnlineReopened {
			progress, err = sum(progress, c.AmountCents)
			if err != nil {
				return 0, err
			}
		}
	}
	return progress, nil
}

type MatterPayability struct {
	MatterID domain.ID    `json:"matter_id"`
	Enabled  bool         `json:"trust_deposits_enabled"`
	Minimum  domain.Cents `json:"minimum_deposit_cents"`
}

func (s *Service) MatterPayability(ctx context.Context, p domain.Principal, id domain.ID) (MatterPayability, error) {
	_, err := s.matter(ctx, id)
	if err != nil {
		return MatterPayability{}, err
	}
	contact := domain.ID("")
	if ids := s.clientParties(id); len(ids) > 0 {
		contact = ids[0]
	}
	if ClientOnly(p) {
		u, err := s.d.Practice.User(ctx, p.UserID)
		if err != nil {
			return MatterPayability{}, err
		}
		contact = u.ContactID
	}
	if err := s.payAccess(ctx, p, id, contact); err != nil {
		return MatterPayability{}, err
	}
	v := MatterPayability{MatterID: id, Minimum: domain.Cents(s.settingInt(ctx, "lawpay.min_charge_cents"))}
	if s.lawpay.DepositsEnabled != nil {
		v.Enabled, err = s.lawpay.DepositsEnabled(ctx, id)
		if err != nil {
			return v, err
		}
	}
	var options matterPaymentOptions
	if err := s.d.Store.Get(ctx, "matter_payment_options", string(id), &options); err == nil {
		v.Enabled = options.Enabled
	} else if !errors.Is(err, ErrNotFound) {
		return v, err
	}
	if s.setting(ctx, "payments.processor") == BuiltinLawPay {
		st, e := s.lawPaySettings(ctx)
		if e != nil || s.lawPayTrust(ctx, st) != nil {
			v.Enabled = false
		}
	}
	return v, nil
}

// Webhook accepts only a valid URL token. Verification happens before any receipt or
// business write. Bodies are represented by hashes, avoiding card data and secrets in storage.
// ValidateLawPayWebhookToken also gates the public receiver's rate bucket.
func (s *Service) ValidateLawPayWebhookToken(ctx context.Context, token string) error {
	expected := s.setting(ctx, "lawpay.webhook_token")
	if len(expected) < sha256.Size || !hmac.Equal([]byte(token), []byte(expected)) {
		return &domain.APIError{Code: "unauthenticated", Message: "Invalid webhook token"}
	}
	return nil
}
func (s *Service) LawPayWebhook(ctx context.Context, token string, raw []byte) error {
	if err := s.ValidateLawPayWebhookToken(ctx, token); err != nil {
		return err
	}
	var body map[string]any
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.UseNumber()
	if d.Decode(&body) != nil {
		return nil
	}
	ids, refund := lawPayCandidates(body)
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return err
	}
	var tx adapters.Transaction
	for _, id := range ids {
		callCtx, cancel := st.callContext(ctx)
		tx, err = s.gateway(st).Transaction(callCtx, id)
		cancel()
		if err == nil {
			break
		}
	}
	if err != nil {
		if adapters.NotFound(err) {
			return nil
		}
		return errors.New("LawPay transaction verification unavailable")
	}
	if tx.ID == "" {
		return nil
	}
	if refund && !strings.EqualFold(tx.Type, "REFUND") {
		return nil
	}
	// Verification has observed money; commit reconciliation and its receipt even
	// when the webhook sender disconnects. Provider reads keep their own deadline.
	ctx = context.WithoutCancel(ctx)
	sum := sha256.Sum256(raw)
	key := domain.ID(hex.EncodeToString(sum[:]))
	var receipt lawPayReceipt
	if s.d.Store.Get(ctx, "lawpay_hook", string(key), &receipt) == nil && receipt.Status == tx.Status {
		return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
			if err := s.lockPay(t.ctx, key); err != nil {
				return err
			}
			var current lawPayReceipt
			if err := s.d.Store.Get(t.ctx, "lawpay_hook", string(key), &current); err != nil {
				return err
			}
			current.DuplicateCount++
			return t.put("lawpay_hook", key, current)
		})
	}
	if err := s.reconcileLawPay(ctx, st, tx); err != nil {
		return err
	}
	return s.write(ctx, domain.Principal{Source: domain.SourceSystem}, func(t *txn) error {
		if err := t.put("lawpay_hook", key, lawPayReceipt{TransactionID: tx.ID, Status: tx.Status, Verified: true}); err != nil {
			return err
		}
		return t.event("payment.webhook_verified", "payment", key, "", "Verified payment webhook", false)
	})
}

type lawPayReceipt struct {
	TransactionID  string `json:"transaction_id"`
	Status         string `json:"verified_status"`
	Verified       bool   `json:"verified"`
	DuplicateCount int    `json:"duplicate_count"`
}

func lawPayCandidates(m map[string]any) ([]string, bool) {
	var ids []string
	refund := false
	var walk func(map[string]any)
	walk = func(v map[string]any) {
		for _, k := range []string{"type", "event", "event_type"} {
			if s, ok := v[k].(string); ok && strings.Contains(strings.ToUpper(s), "REFUND") {
				refund = true
			}
		}
		if value, ok := v["charge_id"]; ok && value != nil && value != "" {
			refund = true
		}
		for _, k := range []string{"data", "transaction", "resource", "object", "payload"} {
			if nested, ok := v[k].(map[string]any); ok {
				walk(nested)
			}
		}
		for _, k := range []string{"refund_id", "transaction_id", "id"} {
			switch value := v[k].(type) {
			case string:
				if value != "" {
					ids = append(ids, value)
				}
			case json.Number:
				ids = append(ids, value.String())
			}
		}

	}
	walk(m)
	return ids, refund
}

// ValidatePaymentProcessor is installed on the settings registry by the composed core.
func (s *Service) ValidatePaymentProcessor(ctx context.Context, id string) error {
	if id == BuiltinLawPay {
		return nil
	}
	if s.processors == nil {
		return domain.Invalid("payments.processor", "choose an installed and enabled payment processor")
	}
	scopes, _, ok, err := s.processors.Processor(ctx, id)
	if err != nil {
		return err
	}
	if !ok || !scopes["payments:write"] {
		return domain.Invalid("payments.processor", "choose an installed and enabled payment processor")
	}
	return nil
}

func (s *Service) TestLawPayConnection(ctx context.Context, p domain.Principal) error {
	if !p.HasRole(domain.RoleAdmin) {
		return domain.Forbidden("only admins test payment settings")
	}
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return err
	}
	checker, ok := s.gateway(st).(interface{ Check(context.Context) error })
	if !ok {
		return domain.Conflict("The processor does not support a connection check.")
	}
	callCtx, cancel := st.callContext(ctx)
	defer cancel()
	if err := checker.Check(callCtx); err != nil {
		return domain.Conflict("LawPay did not confirm the connection. Check the payment settings.")
	}
	return nil
}
