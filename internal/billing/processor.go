package billing

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// ProcessorEvent is the module event that carries a processor authorization.
const ProcessorEvent = "payment.processor_authorized"

// ProcessorHeader carries the opaque processor grant: on the delivery, and on the module's
// later createPayment and updatePaymentStatus calls.
const ProcessorHeader = "X-Togavsu-Task-Authorization"

const kindProcessorInit = "processor_initialization"

// grantPrefix starts every processor grant: tpa1.<initialization id>.<secret>.
const grantPrefix = "tpa1."

// Processors is the module runtime seam for payment processors. Processor reports whether
// module is a registered processor (installed, enabled and subscribed to ProcessorEvent) and
// the scopes the admin approved for it. DeliverGrant queues ev to module alone, inside the
// transaction ctx carries, with grant under field in the body and credential in
// ProcessorHeader. modules.Service provides it.
type Processors interface {
	Processor(ctx context.Context, module string) (approved map[string]bool, destinations []string, registered bool, err error)
	DeliverGrant(ctx context.Context, module string, ev domain.Event, field string, grant any, credential string) error
	// ProcessorSetting is the module's saved value for a non-secret setting, or the
	// manifest default; "" when the module or setting is unknown.
	ProcessorSetting(ctx context.Context, module, key string) (string, error)
}

// SetProcessors wires the module runtime, which the core opens after billing. Until it is
// set every processor initialization is refused.
func (s *Service) SetProcessors(p Processors) { s.processors = p }

// invoicePaySetting is the processor module setting that sends a client's invoice payment
// to operating instead of trust.
const invoicePaySetting = "invoice_pay_destination"

// invoicePayOperating reports whether the processor's own settings send a client's invoice
// payment to operating. With no module runtime, or the setting unset, it's trust.
func (s *Service) invoicePayOperating(ctx context.Context, module string) (bool, error) {
	if s.processors == nil {
		return false, nil
	}
	v, err := s.processors.ProcessorSetting(ctx, module, invoicePaySetting)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(v) == DestOperating, nil
}

// ProcessorInput asks the core to authorize one processor for one payment.
type ProcessorInput struct {
	IsProBono              bool
	FeeType                string
	ProcessorModuleID      string
	ContactID              domain.ID
	MatterID               domain.ID
	AmountCents            domain.Cents
	Destination            string
	TrustAccountID         domain.ID
	InvoiceID              domain.ID
	ReplenishmentRequestID domain.ID
	// Autopay is the pay page's autopay box on a client's trust deposit (batch 3 PRD 5.7
	// and 5.8): once the module records this payment completed with its charge id as the
	// reference_number, that charge becomes the autopay source, with the module as the
	// autopay's processor. ClientIP is the address the client paid from.
	Autopay                  bool
	AutopayCapCents          *domain.Cents
	AutopayAuthorizationText string
	ClientIP                 string
}

// ProcessorAutopay is the autopay a client asked for with a processor payment, kept on the
// initialization until the payment completes.
type ProcessorAutopay struct {
	ClientUserID      domain.ID    `json:"client_user_id"`
	CapCents          domain.Cents `json:"cap_cents"`
	AuthorizationText string       `json:"authorization_text"`
	AuthorizedIP      string       `json:"authorized_ip"`
}

// ProcessorInit is the stored initialization. PaymentID is reserved here; the processor's
// createPayment must use it, once. SecretHash is the SHA-256 of the grant's secret; the
// secret itself is only in the module's delivery. AuthorizedBy is the staff member whose
// access the grant carries.
type ProcessorInit struct {
	domain.Meta
	IsProBono              bool         `json:"is_pro_bono,omitempty"`
	PaymentID              domain.ID    `json:"payment_id"`
	ProcessorModuleID      string       `json:"processor_module_id"`
	ContactID              domain.ID    `json:"contact_id"`
	MatterID               domain.ID    `json:"matter_id"`
	AmountCents            domain.Cents `json:"amount_cents"`
	Destination            string       `json:"destination"`
	TrustAccountID         domain.ID    `json:"trust_account_id,omitempty"`
	InvoiceID              domain.ID    `json:"invoice_id,omitempty"`
	ReplenishmentRequestID domain.ID    `json:"replenishment_request_id,omitempty"`
	Status                 string       `json:"status"`
	ExpiresAt              time.Time    `json:"expires_at"`
	Revoked                bool         `json:"revoked"`
	SecretHash             string       `json:"secret_hash"`
	AuthorizedBy           domain.ID    `json:"authorized_by"`
	// Autopay is set when the client ticked the autopay box for this payment.
	Autopay *ProcessorAutopay `json:"autopay_request,omitempty"`
	// Checkout is the core's start_autopay_payment call for this payment, stored before
	// it is sent (payment.plans.v1). It never holds the module page's address.
	Checkout *ProcessorCheckout `json:"checkout,omitempty"`
	// AuthorizationURL is the module's own page from start_autopay_payment's answer. It is
	// only in the answer to the client's browser and is never stored, logged or audited.
	AuthorizationURL string `json:"-"`
	// SetAsideAt is when the module reported this grant's payment completed after its
	// client lost standing on the matter (setAsideCheckoutIn): turned off or taken off the
	// matter. The money was recorded once where the module sent it (a trust
	// deposit for a trust payment) and applied to nothing, no autopay turns on from it, and
	// staff were told to check it.
	SetAsideAt *time.Time `json:"set_aside_at,omitempty"`
}

// processorFields are the payment fields a processor sets on its granted calls.
var processorFields = []string{"status", "method", "reference_number"}

// proBonoAccess checks the person choosing the fee waiver, before a client grant
// is converted to the system principal used to record an authorized payment.
func proBonoAccess(p domain.Principal, proBono bool) error {
	if proBono && !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) {
		return domain.Forbidden("Only firm staff can mark a payment pro bono. Ask the firm to record it.")
	}
	return nil
}

// InitiateProcessorPayment authorizes one registered processor module for one payment on a
// matter the staff caller can see. It reserves the payment id, stores the initialization and
// queues payment.processor_authorized with the grant to that module only. It writes no
// payment and posts no trust. The caller's token scopes (payments:write, and trust:write for
// trust) are the handler's; the module's approved scopes are checked here, before delivery.
func (s *Service) InitiateProcessorPayment(ctx context.Context, p domain.Principal, in ProcessorInput) (ProcessorInit, error) {
	if p.UserID.IsZero() {
		return ProcessorInit{}, domain.Forbidden("a signed-in user authorizes a payment processor")
	}
	if !domain.ValidModuleID(in.ProcessorModuleID) {
		return ProcessorInit{}, domain.Invalid("processor_module_id", "is not a module id")
	}
	if p.Source == domain.SourceModule && p.ModuleID == in.ProcessorModuleID {
		return ProcessorInit{}, domain.Forbidden("a processor cannot authorize itself")
	}
	if err := proBonoAccess(p, in.IsProBono); err != nil {
		return ProcessorInit{}, err
	}
	client := ClientOnly(p)
	// A client invoice payment keeps the invoice amount; other client operating payments
	// and every consultation charge use the firm's configured fee.
	if !in.IsProBono && in.Destination == DestOperating && ((client && in.InvoiceID.IsZero()) || in.FeeType == "standard_consultation" || in.FeeType == "emergency_consultation") {
		amount, err := s.OperatingFee(ctx, in.FeeType)
		if err != nil {
			return ProcessorInit{}, err
		}
		in.AmountCents = amount
	}
	if err := amountField("amount_cents", in.AmountCents); err != nil {
		return ProcessorInit{}, err
	}
	if client {
		selected, err := s.PaymentProcessor(ctx)
		if err != nil {
			return ProcessorInit{}, err
		}
		if in.ProcessorModuleID != selected || selected == BuiltinLawPay {
			return ProcessorInit{}, domain.Forbidden("use the selected payment processor")
		}
		if !in.InvoiceID.IsZero() {
			operating, err := s.invoicePayOperating(ctx, in.ProcessorModuleID)
			if err != nil {
				return ProcessorInit{}, err
			}
			if in.Destination != DestOperating || !operating {
				return ProcessorInit{}, domain.Invalid("invoice_id", "Direct invoice payment not enabled on client portal. Use trust deposit.")
			}
		}
		if in.Destination == DestTrust {
			if err := s.depositAmount(ctx, in.AmountCents, false); err != nil {
				return ProcessorInit{}, err
			}
			if in.TrustAccountID != domain.ID(s.setting(ctx, "lawpay.core_trust_account")) {
				return ProcessorInit{}, domain.Forbidden("use the configured trust account")
			}
		}
	}
	scopes := []string{"payments:write"}
	if client {
		if err := s.clientPaymentAccess(ctx, p, in.MatterID, in.ContactID); err != nil {
			return ProcessorInit{}, err
		}
		switch in.Destination {
		case DestOperating:
			if !in.TrustAccountID.IsZero() {
				return ProcessorInit{}, domain.Invalid("trust_account_id", "an operating payment has no trust account")
			}
			if !in.InvoiceID.IsZero() {
				inv, err := s.invoice(ctx, in.InvoiceID)
				if err != nil || inv.MatterID != in.MatterID || !sharedWithClient(inv) {
					return ProcessorInit{}, domain.NotFound("invoice")
				}
				if !inv.Open() {
					return ProcessorInit{}, domain.Conflict("payments apply only to a sent invoice with a balance")
				}
				if in.AmountCents > inv.BalanceDueCents {
					return ProcessorInit{}, domain.Invalid("amount_cents", "is more than the invoice's balance due")
				}
			}
		case DestTrust:
			if in.TrustAccountID.IsZero() {
				return ProcessorInit{}, domain.Invalid("trust_account_id", "a trust payment names its trust account")
			}
			if !in.InvoiceID.IsZero() {
				return ProcessorInit{}, domain.Invalid("invoice_id", "a trust deposit is not applied to an invoice")
			}
			if s.d.Trust == nil {
				return ProcessorInit{}, ErrTrustUnavailable
			}
			scopes = append(scopes, "trust:write")
		default:
			return ProcessorInit{}, domain.Invalid("destination", "must be operating or trust")
		}
	} else {
		if err := s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, in.MatterID); err != nil {
			return ProcessorInit{}, err
		}
		if _, err := s.matter(ctx, in.MatterID); err != nil {
			return ProcessorInit{}, err
		}
		switch in.Destination {
		case DestOperating:
			if !in.TrustAccountID.IsZero() {
				return ProcessorInit{}, domain.Invalid("trust_account_id", "an operating payment has no trust account")
			}
		case DestTrust:
			if in.TrustAccountID.IsZero() {
				return ProcessorInit{}, domain.Invalid("trust_account_id", "a trust payment names its trust account")
			}
			if !in.InvoiceID.IsZero() {
				return ProcessorInit{}, domain.Invalid("invoice_id", "a trust deposit is not applied to an invoice")
			}
			if err := s.allow(ctx, p, domain.ResTrust, domain.ActionTrustDeposit, in.MatterID); err != nil {
				return ProcessorInit{}, err
			}
			if s.d.Trust == nil {
				return ProcessorInit{}, ErrTrustUnavailable
			}
			scopes = append(scopes, "trust:write")
		default:
			return ProcessorInit{}, domain.Invalid("destination", "must be operating or trust")
		}
		if in.ContactID.IsZero() || !s.isParty(in.MatterID, in.ContactID) {
			return ProcessorInit{}, domain.Invalid("contact_id", "must be a party on the matter")
		}
		if !in.InvoiceID.IsZero() {
			inv, err := s.invoice(ctx, in.InvoiceID)
			if err != nil || inv.MatterID != in.MatterID {
				return ProcessorInit{}, domain.Invalid("invoice_id", "must be an invoice on this matter")
			}
			if !inv.Open() {
				return ProcessorInit{}, domain.Conflict("payments apply only to a sent invoice with a balance")
			}
		}
	}
	ask := autopayAsk{On: in.Autopay, CapCents: in.AutopayCapCents, Text: in.AutopayAuthorizationText, IP: in.ClientIP}
	if ask.On && (in.Destination != DestTrust || !in.InvoiceID.IsZero()) {
		return ProcessorInit{}, domain.Invalid("autopay", "Autopay is set up only with a deposit to trust. No charge was made.")
	}
	if err := s.checkAutopayInput(ctx, p, ask, in.ProcessorModuleID, in.MatterID, in.ContactID); err != nil {
		return ProcessorInit{}, err
	}
	payBack := ""
	if ask.On {
		back, err := s.autopayReturnURL(ctx)
		if err != nil {
			return ProcessorInit{}, err
		}
		payBack = back
	}
	if !in.ReplenishmentRequestID.IsZero() {
		if in.Destination != DestTrust {
			return ProcessorInit{}, domain.Invalid("replenishment_request_id", "links only to a trust payment")
		}
		if s.d.Trust == nil {
			return ProcessorInit{}, ErrTrustUnavailable
		}
		repl, err := s.d.Trust.Replenishment(ctx, p, in.ReplenishmentRequestID)
		if err != nil {
			return ProcessorInit{}, err
		}
		if repl.MatterID != in.MatterID || repl.ClientID != in.ContactID || repl.Status != "active" {
			return ProcessorInit{}, domain.NotFound("trust_replenishment")
		}
	}
	if s.processors == nil {
		return ProcessorInit{}, domain.Forbidden("no payment processor is registered")
	}
	approved, destinations, registered, err := s.processors.Processor(ctx, in.ProcessorModuleID)
	if err != nil {
		return ProcessorInit{}, err
	}
	if !registered {
		return ProcessorInit{}, domain.Forbidden("that module is not a registered payment processor")
	}
	destOK := false
	for _, d := range destinations {
		if d == in.Destination {
			destOK = true
			break
		}
	}
	if !destOK {
		return ProcessorInit{}, domain.Forbidden("the processor module is not registered for " + in.Destination)
	}
	for _, sc := range scopes {
		if !approved[sc] {
			return ProcessorInit{}, domain.Forbidden("the processor module is not approved for " + sc)
		}
	}
	meta, err := s.meta(p)
	if err != nil {
		return ProcessorInit{}, err
	}
	payID, err := s.d.NewID()
	if err != nil {
		return ProcessorInit{}, err
	}
	secret := make([]byte, sha256.Size)
	if _, err := rand.Read(secret); err != nil {
		return ProcessorInit{}, err
	}
	sum := sha256.Sum256(secret)
	lifetime, err := time.ParseDuration(s.setting(ctx, "billing.processor_authorization_lifetime"))
	if err != nil {
		return ProcessorInit{}, err
	}
	row := ProcessorInit{
		IsProBono: in.IsProBono,
		Meta:      meta, PaymentID: payID, ProcessorModuleID: in.ProcessorModuleID, ContactID: in.ContactID, MatterID: in.MatterID,
		AmountCents: in.AmountCents, Destination: in.Destination, TrustAccountID: in.TrustAccountID, InvoiceID: in.InvoiceID,
		ReplenishmentRequestID: in.ReplenishmentRequestID,
		Status:                 "authorized", ExpiresAt: s.now().Add(lifetime), SecretHash: hex.EncodeToString(sum[:]),
		AuthorizedBy: p.UserID,
	}
	if ask.On {
		row.Autopay = &ProcessorAutopay{ClientUserID: p.UserID, CapCents: *ask.CapCents, AuthorizationText: ask.Text, AuthorizedIP: ask.IP}
		// The client enters the card only on the module's page (start_autopay_payment);
		// checkAutopayInput refused a module that doesn't provide it.
		request, err := s.d.NewID()
		if err != nil {
			return ProcessorInit{}, err
		}
		row.Checkout = &ProcessorCheckout{RequestID: string(request), Status: checkoutWaiting}
		release, err := s.lockCheckoutAttempt(ctx, row.ID)
		if err != nil {
			return ProcessorInit{}, err
		}
		defer release()
	}
	credential := grantPrefix + string(row.ID) + "." + base64.RawURLEncoding.EncodeToString(secret)
	capped := in.Destination == DestOperating && !in.InvoiceID.IsZero()
	if capped {
		// Sync as the system first, so the check below reads trust's record and writes nothing.
		if err := s.SyncFlatFee(ctx, in.MatterID); err != nil {
			return ProcessorInit{}, err
		}
	}
	err = s.write(ctx, p, func(t *txn) error {
		if capped {
			// Refuse now what complete's outsideCap would refuse after the card is charged.
			if err := s.initCap(t, in.InvoiceID, in.AmountCents, client); err != nil {
				return err
			}
		}
		if err := t.put(kindProcessorInit, row.ID, row); err != nil {
			return err
		}
		// An Idempotency-Key binds to this initialization in this transaction, before any
		// checkout opens, so a concurrent first submission with the same key makes none.
		if err := t.claimIdempotency(row); err != nil {
			return err
		}
		if err := t.created("processor_initialization", row.ID, ProcessorInitView(row), "authorized "+row.ProcessorModuleID); err != nil {
			return err
		}
		if err := t.event(ProcessorEvent, "processor_initialization", row.ID, row.MatterID,
			"Payment processor "+row.ProcessorModuleID+" authorized for "+money(row.AmountCents), false); err != nil {
			return err
		}
		ev := t.events[len(t.events)-1]
		return s.processors.DeliverGrant(t.ctx, row.ProcessorModuleID, ev, "processor_authorization", authorizationView(row), credential)
	})
	if err != nil {
		return ProcessorInit{}, err
	}
	if row.Checkout != nil {
		// With the autopay box ticked, the client enters the card on the module's own page
		// (payment.plans.v1 start_autopay_payment); the browser is sent there at once.
		return s.startAutopayCheckout(ctx, p, row, payBack)
	}
	return row, nil
}

// clientPaymentAccess is the access a client's own processor payment needs: matter is
// shared with the client, the client's user is linked to
// contact, and contact is a party on matter. An Idempotency-Key replay of an autopay
// submission checks it again for the caller making the replay (ReopenAutopayCheckout).
func (s *Service) clientPaymentAccess(ctx context.Context, p domain.Principal, matter, contact domain.ID) error {
	if err := s.gate.Allow(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead,
		MatterID: matter, SharedWithClient: true}); err != nil {
		return err
	}
	user, err := s.d.Practice.User(ctx, p.UserID)
	if err != nil || user.ContactID.IsZero() {
		return domain.Forbidden("a client payment needs a linked contact")
	}
	if contact != user.ContactID {
		return domain.NotFound("contact")
	}
	if !s.isParty(matter, contact) {
		return domain.NotFound("matter")
	}
	return nil
}

// processorGrant resolves a grant a processor module presents, in two parts.
//
// The grant itself always has to hold: the module token must be the processor's own; the
// grant must check, be unexpired and unrevoked, and its checkout (if any) answered. The
// caller then holds the module to the grant's bound fields (matter, contact, invoice,
// amount, destination, the reserved payment id and its one recording).
//
// The standing of the person who authorized it is separate. A staff member's grant carries
// that person's current access: they must still be active, and roles apply to
// the bound payment. A client's grant runs as a grant-scoped system principal, because a
// client stays read-only in domain.Decide (CORE-23). The client's current standing (still
// an active user, still linked to the bound contact, the matter still shared with them as a
// client) is checked for an opened autopay checkout or bound trust
// deposit. Ordinary grants still require an active user; ordinary operating grants keep
// their invoice binding. Collected trust funds are set aside, not applied or enrolled,
// when the eligible client lost standing (setAsideCheckoutIn).
func (s *Service) processorGrant(ctx context.Context, p domain.Principal, credential string) (ProcessorInit, domain.Principal, bool, error) {
	if ClientOnly(p) {
		return ProcessorInit{}, domain.Principal{}, false, domain.Forbidden("client context cannot write generic payments, including with a processor grant")
	}
	denied := domain.Forbidden("the processor authorization is missing, invalid, expired, or revoked")
	rest, ok := strings.CutPrefix(strings.TrimSpace(credential), grantPrefix)
	id, encoded, cut := strings.Cut(rest, ".")
	if !ok || !cut {
		return ProcessorInit{}, domain.Principal{}, false, denied
	}
	secret, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return ProcessorInit{}, domain.Principal{}, false, denied
	}
	var row ProcessorInit
	if err := s.d.Store.Get(ctx, kindProcessorInit, id, &row); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ProcessorInit{}, domain.Principal{}, false, denied
		}
		return ProcessorInit{}, domain.Principal{}, false, err
	}
	sum := sha256.Sum256(secret)
	if !hmac.Equal([]byte(hex.EncodeToString(sum[:])), []byte(row.SecretHash)) {
		return ProcessorInit{}, domain.Principal{}, false, denied
	}
	if (p.Source != domain.SourceModule && p.Source != domain.SourceService) || p.ModuleID != row.ProcessorModuleID {
		return ProcessorInit{}, domain.Principal{}, false, domain.Forbidden("the processor authorization was issued to another module")
	}
	if row.Revoked || row.Status != "authorized" || !checkoutOpened(row) {
		return ProcessorInit{}, domain.Principal{}, false, denied
	}
	if !s.now().Before(row.ExpiresAt) {
		if pay, err := s.payment(ctx, row.PaymentID); err == nil && pay.Status == PayPending {
			days := s.settingInt(ctx, "payments.processor_pending_grant_days")
			if days < 1 {
				days = 30
			}
			if !s.now().Before(pay.CreatedAt.Add(time.Duration(days) * 24 * time.Hour)) {
				return ProcessorInit{}, domain.Principal{}, false, denied
			}
		} else {
			return ProcessorInit{}, domain.Principal{}, false, denied
		}
	}
	user, err := s.d.Practice.User(ctx, row.AuthorizedBy)
	if err != nil {
		return ProcessorInit{}, domain.Principal{}, false, denied
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return ProcessorInit{}, domain.Principal{}, false, denied
	}
	dp := domain.Principal{UserID: user.ID, Roles: roles, Source: domain.SourceModule, ModuleID: row.ProcessorModuleID, TokenID: p.TokenID}
	if !ClientOnly(dp) {
		if !user.Active {
			return ProcessorInit{}, domain.Principal{}, false, denied
		}
		if err := proBonoAccess(dp, row.IsProBono); err != nil {
			return ProcessorInit{}, domain.Principal{}, false, err
		}
		return row, dp, false, nil
	}
	// A client never marks a payment pro bono; a grant that says so is refused whatever
	// the client's standing.
	if err := proBonoAccess(dp, row.IsProBono); err != nil {
		return ProcessorInit{}, domain.Principal{}, false, err
	}
	// Only an opened autopay checkout can reconcile money after account
	// deactivation. Preserve the ordinary grant's active-user requirement and
	// do not strip an ordinary operating payment's authorized invoice.
	autopayCheckout := row.Autopay != nil && row.Checkout != nil
	if !autopayCheckout && !user.Active {
		return ProcessorInit{}, domain.Principal{}, false, denied
	}
	// An active client's already-collected, bound plain trust deposit also
	// needs reconciliation if the contact ceased to be a client of the matter.
	// It cannot be applied to an invoice and buildPayment still requires a party.
	trustDeposit := row.Destination == DestTrust && row.InvoiceID.IsZero()
	lost := (autopayCheckout || trustDeposit) && (!user.Active || s.clientPaymentAccess(ctx, dp, row.MatterID, row.ContactID) != nil)
	return row, domain.Principal{Source: domain.SourceSystem, UserID: user.ID, ModuleID: row.ProcessorModuleID, TokenID: p.TokenID}, lost, nil
}

// ProcessorGrantDestination returns the destination a presented grant binds, for the
// handler's trust:write check on the module token.
func (s *Service) ProcessorGrantDestination(ctx context.Context, p domain.Principal, credential string) (string, error) {
	row, _, _, err := s.processorGrant(ctx, p, credential)
	return row.Destination, err
}

// CreateProcessorPayment records the one payment a processor grant binds, with the reserved
// payment id. The matter, contact and invoice must be the bound ones (another is not_found);
// the amount, destination and trust account must match (forbidden). A repeat with the same
// fields returns the original payment; a different one is a conflict.
func (s *Service) CreateProcessorPayment(ctx context.Context, p domain.Principal, credential string, in PaymentInput) (Payment, error) {
	grant, dp, gone, err := s.processorGrant(ctx, p, credential)
	if err != nil {
		return Payment{}, err
	}
	switch {
	case in.MatterID != grant.MatterID:
		return Payment{}, domain.NotFound("matter")
	case in.ContactID != grant.ContactID:
		return Payment{}, domain.NotFound("contact")
	case in.InvoiceID != grant.InvoiceID:
		return Payment{}, domain.NotFound("invoice")
	case in.AmountCents != grant.AmountCents:
		return Payment{}, domain.Forbidden("the amount is not the authorized amount")
	case in.Destination != grant.Destination || in.TrustAccountID != grant.TrustAccountID:
		return Payment{}, domain.Forbidden("the destination is not the authorized destination")
	}
	if !in.ReplenishmentRequestID.IsZero() && in.ReplenishmentRequestID != grant.ReplenishmentRequestID {
		return Payment{}, domain.Forbidden("the replenishment request is not the authorized request")
	}
	if in.ReplenishmentRequestID.IsZero() {
		in.ReplenishmentRequestID = grant.ReplenishmentRequestID
	}
	// The grant lets a processor set status, method and reference_number (processorFields);
	// the bound fields must match above. Any other field is field_locked, so the payment is
	// always attributed to the processor the grant names.
	switch {
	case in.Source != "":
		return Payment{}, domain.FieldLocked("source", "source is outside the processor authorization")
	case in.ReceivedOn != "" || in.ReceivedOnSet:
		return Payment{}, domain.FieldLocked("received_on", "received_on is outside the processor authorization")
	case in.Imported:
		return Payment{}, domain.FieldLocked("imported", "imported is outside the processor authorization")
	case in.DefaultReceivedOn:
		return Payment{}, domain.FieldLocked("default_received_on", "default_received_on is outside the processor authorization")
	}
	in.IsProBono = grant.IsProBono
	in.Source = grant.ProcessorModuleID
	row, err := s.buildPayment(ctx, dp, in)
	if err != nil {
		return Payment{}, err
	}
	row.ID = grant.PaymentID
	row.ReplenishmentRequestID = grant.ReplenishmentRequestID
	enroll := row.Status == PayCompleted && !gone && s.processorAutopayAllowed(ctx, grant)
	aside, reused := false, false
	var out Payment
	err = s.write(ctx, dp, func(t *txn) error {
		aside, reused = false, false
		// Another core process on the database can take the same grant's calls at once; the
		// initialization's row lock orders them (lockProcessorInit).
		if grant.Checkout != nil {
			// The checkout can be denied between the grant check above and this write; read
			// it again under the lock so a denial that lands first wins.
			if err := s.lockedCheckoutOpen(t, grant.ID); err != nil {
				return err
			}
		} else if err := s.lockProcessorInit(t, grant.ID); err != nil {
			return err
		}
		if prior, err := s.payment(t.ctx, grant.PaymentID); err == nil {
			if prior.Status != row.Status || prior.Method != row.Method || prior.ReferenceNumber != row.ReferenceNumber {
				return domain.Conflict(errGrantOtherPayment)
			}
			out = prior
			return nil
		}
		// A grant that reused an autopay deposit recorded no payment of its own; the deposit
		// it bound (invoice_autopay_grant_payments) is its payment. A repeat of the same
		// transaction returns it; any other report is a second payment and is refused.
		if bound, err := s.grantBoundPayment(t, grant.ID); err != nil || bound != nil {
			if bound == nil {
				return err
			}
			if bound.Source != row.Source || bound.ReferenceNumber != row.ReferenceNumber {
				return domain.Conflict(errGrantOtherPayment)
			}
			out, reused = *bound, true
			return nil
		}
		// The processor's transaction may already be an autopay trust deposit, recorded from
		// an occurrence the module reported first. Under the lock both paths share on the
		// transaction, that deposit is this payment when it is the same money; otherwise the
		// report is refused and nothing is recorded (grantDepositConflict). A reused deposit
		// is bound to the grant in this transaction, so the grant records nothing more.
		if dep, err := s.grantTransactionDeposit(t, grant, row); err != nil || dep != nil {
			if dep == nil {
				return err
			}
			if err := s.claimGrantPayment(t, grant.ID, dep.ID); err != nil {
				return err
			}
			if err := s.claimGrantTransaction(t, row, dep.ID); err != nil {
				return err
			}
			out, reused = *dep, true
			return nil
		}
		if gone && row.Status != PayCompleted {
			return errCheckoutClientGone()
		}
		if err := s.payerOnMatter(row.MatterID, row.ContactID); err != nil {
			return err
		}
		out = row
		if gone {
			// Money already collected: kept where the module sent it, applied to nothing.
			out.InvoiceID = ""
			t.aside = out.ID
		}
		if err := s.claimGrantPayment(t, grant.ID, out.ID); err != nil {
			return err
		}
		// One processor transaction is one payment across every grant: another grant's
		// payment that holds it is found here, under its key, and nothing more is posted.
		if err := s.claimGrantTransaction(t, row, out.ID); err != nil {
			return err
		}
		if err := s.insertPayment(t, &out); err != nil {
			return err
		}
		if gone {
			aside = true
			return s.setAsideCheckoutIn(t, grant.ID)
		}
		if enroll {
			return s.autopayFromProcessorIn(t, grant, out)
		}
		return nil
	})
	var gc *grantDepositConflict
	if errors.As(err, &gc) {
		// The log names the transaction, not the other matter.
		s.logPaymentError(context.WithoutCancel(ctx), grant.MatterID, "PAY-AUTOPAY-ASIDE", s.autopayProcessorName(ctx, grant.ProcessorModuleID)+" reported charge "+row.ReferenceNumber+
			" for processor initialization "+string(grant.ID)+", but Togavsu already recorded that transaction as an autopay trust deposit that "+gc.Why+
			". Nothing more was recorded. Check the charge with the payment module.")
		return Payment{}, domain.Conflict("this processor transaction is already recorded as an autopay trust deposit that " + gc.Why)
	}
	if err != nil {
		return Payment{}, err
	}
	if reused {
		// The money is already the autopay deposit; it turns on no autopay of its own.
		return out, nil
	}
	if aside {
		s.checkoutAsideAttention(ctx, grant, out)
		return out, nil
	}
	if paymentStopped.Load() {
		return out, nil
	}
	s.autopayFromProcessor(ctx, grant, out)
	return out, nil
}

// errGrantOtherPayment answers a second, different payment reported under a grant that
// already recorded one.
const errGrantOtherPayment = "this authorization already recorded a different payment"

// grantBoundPayment is the autopay deposit initialization id reused and bound as its
// payment (invoice_autopay_grant_payments), read in t under the initialization's lock, or
// nil when it bound none or bound its own reserved payment.
func (s *Service) grantBoundPayment(t *txn, id domain.ID) (*Payment, error) {
	if !s.autopayOn() {
		return nil, nil
	}
	var payment string
	err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT payment_id FROM invoice_autopay_grant_payments WHERE initialization_id = $1`, string(id)).Scan(&payment)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	pay, err := s.payment(t.ctx, domain.ID(payment))
	if err != nil {
		return nil, err
	}
	return &pay, nil
}

// claimGrantPayment binds payment to initialization id in t, in the transaction that posts
// or reuses it. The table's primary key holds one payment per initialization and its
// unique payment id one initialization per payment, also across core processes, so a
// second payment under the grant, or a deposit another grant already reused, fails here
// and the whole recording rolls back. Either failure is a conflict, never a server error.
func (s *Service) claimGrantPayment(t *txn, id, payment domain.ID) error {
	if !s.autopayOn() {
		return nil
	}
	_, err := s.apConn(t.ctx).ExecContext(t.ctx, `INSERT INTO invoice_autopay_grant_payments (initialization_id, payment_id, created_at) VALUES ($1,$2,$3)`,
		string(id), string(payment), s.now())
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != pgUniqueViolation {
		return err
	}
	if pg.ConstraintName == "invoice_autopay_grant_payments_payment" {
		return domain.Conflict(errTransactionOtherGrant)
	}
	return domain.Conflict(errGrantOtherPayment)
}

// transactionTaken: the processor's transaction is already the payment Payment
// (invoice_autopay_transaction_payments), so no other payment is recorded for it.
type transactionTaken struct {
	Payment domain.ID
}

func (e *transactionTaken) Error() string {
	return "billing: the processor transaction is already recorded as payment " + string(e.Payment)
}

// claimTransactionPayment binds processor's transaction to payment in t, in the
// transaction that posts or reuses the payment. Every path that records money for a
// processor transaction claims it here: a payment under a processor grant, an autopay
// deposit and a module plan's payment. The table's primary key holds one payment per
// transaction across grants, matters and core processes; a second claim waits for the
// first to commit and then reads its payment. Claiming the payment the transaction already
// holds (a reuse, or a repeat) changes nothing. A claim for any other payment answers
// *transactionTaken, and the caller records nothing and rolls back.
//
// A database from before the claim table can hold a payment for the transaction with no
// claim row: migration 2371 fills the rows it can find, and this check covers any it
// missed. When the transaction has no row yet, the claim takes the transaction's lock
// (lockProcessorTransaction) and reads the payments the processor already recorded with
// the transaction as their reference (autopayPaymentsByReference). One that isn't payment
// holds the transaction, so the claim answers *transactionTaken and records nothing.
func (s *Service) claimTransactionPayment(t *txn, processor, transaction string, payment domain.ID) error {
	if !s.autopayOn() || processor == "" || transaction == "" {
		return nil
	}
	if err := s.lockProcessorTransaction(t, processor, transaction); err != nil {
		return err
	}
	var held string
	err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT payment_id FROM invoice_autopay_transaction_payments WHERE processor = $1 AND transaction_id = $2`,
		processor, transaction).Scan(&held)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		prior, err := s.autopayPaymentsByReference(t, processor, transaction)
		if err != nil {
			return err
		}
		for _, p := range prior {
			if p.ID != payment {
				return &transactionTaken{Payment: p.ID}
			}
		}
	case err != nil:
		return err
	}
	err = s.apConn(t.ctx).QueryRowContext(t.ctx, `INSERT INTO invoice_autopay_transaction_payments (processor, transaction_id, payment_id, created_at) VALUES ($1,$2,$3,$4)
 ON CONFLICT (processor, transaction_id) DO UPDATE SET payment_id = invoice_autopay_transaction_payments.payment_id RETURNING payment_id`,
		processor, transaction, string(payment), s.now()).Scan(&held)
	if err != nil {
		return err
	}
	if domain.ID(held) != payment {
		return &transactionTaken{Payment: domain.ID(held)}
	}
	return nil
}

// claimGrantTransaction claims row's processor transaction for payment under a grant
// (claimTransactionPayment), answering a transaction another payment holds as a conflict.
func (s *Service) claimGrantTransaction(t *txn, row Payment, payment domain.ID) error {
	err := s.claimTransactionPayment(t, row.Source, row.ReferenceNumber, payment)
	var taken *transactionTaken
	if errors.As(err, &taken) {
		return s.grantTransactionTaken(t, taken)
	}
	return err
}

// grantTransactionTaken answers a grant's report of a transaction another payment already
// holds (claimTransactionPayment) as a conflict, never a server error. It names neither the
// payment nor its matter.
func (s *Service) grantTransactionTaken(t *txn, taken *transactionTaken) error {
	var bound bool
	if err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT EXISTS (SELECT 1 FROM invoice_autopay_grant_payments WHERE payment_id = $1)`,
		string(taken.Payment)).Scan(&bound); err != nil {
		return err
	}
	if bound {
		return domain.Conflict(errTransactionOtherGrant)
	}
	return domain.Conflict("this processor transaction is already recorded as another payment")
}

// errTransactionOtherGrant answers a grant's report of a transaction that is already the
// payment of another grant.
const errTransactionOtherGrant = "this processor transaction is already recorded as the payment of another authorization"

// pgUniqueViolation is Postgres's unique_violation error code.
const pgUniqueViolation = "23505"

// grantDepositConflict: the processor reported, under a grant, a transaction already
// recorded as an autopay trust deposit that isn't the same money as the reported payment.
type grantDepositConflict struct {
	// Why says how they differ, in plain words that name no other matter.
	Why string
}

func (e *grantDepositConflict) Error() string {
	return "billing: the processor transaction is already recorded as an autopay trust deposit that " + e.Why
}

// grantTransactionDeposit takes, in t, the lock on row's processor transaction that the
// autopay deposit path takes too (lockProcessorTransaction), then reads the autopay trust
// deposit already recorded for it (invoice_autopay_deposits). So one processor
// transaction gives at most one trust deposit whichever path reports it first, also when
// two core processes take the two reports at once. With no such deposit it answers nil,
// and the grant records its payment; an autopay deposit reported later finds that payment
// by its reference (autopayPaymentsByReference). A deposit that is the same money (on the
// grant's matter, for its contact and amount, in its trust account, completed, and the
// grant asks for no autopay of its own) is returned for reuse, so nothing is recorded
// again. Anything else answers *grantDepositConflict.
func (s *Service) grantTransactionDeposit(t *txn, grant ProcessorInit, row Payment) (*Payment, error) {
	if !s.autopayOn() || row.ReferenceNumber == "" {
		return nil, nil
	}
	if err := s.lockProcessorTransaction(t, row.Source, row.ReferenceNumber); err != nil {
		return nil, err
	}
	var payment string
	err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT payment_id FROM invoice_autopay_deposits WHERE processor = $1 AND transaction_id = $2`,
		row.Source, row.ReferenceNumber).Scan(&payment)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	dep, err := s.payment(t.ctx, domain.ID(payment))
	if err != nil {
		return nil, err
	}
	if why := grantDepositMisfit(grant, row, dep); why != "" {
		return nil, &grantDepositConflict{Why: why}
	}
	return &dep, nil
}

// grantDepositMisfit says why dep, the autopay trust deposit of row's transaction, isn't
// the payment row the processor reports under grant, or "" when it is the same money.
func grantDepositMisfit(grant ProcessorInit, row, dep Payment) string {
	switch {
	case dep.MatterID != row.MatterID:
		return "is recorded on another matter"
	case dep.ContactID != row.ContactID:
		return "is recorded for another client on this matter"
	case dep.Status == PayReversed:
		return "was reversed"
	case dep.Status != PayCompleted:
		return "isn't completed"
	case row.Status != PayCompleted && row.Status != PayPending:
		return "is completed, but this report says the charge " + row.Status
	case row.Destination != DestTrust:
		return "went to trust, and this payment goes to the operating account"
	case dep.TrustAccountID != row.TrustAccountID:
		return "is in another trust account"
	case dep.AmountCents != row.AmountCents:
		return "is for " + dollars(dep.AmountCents) + ", not the " + dollars(row.AmountCents) + " reported"
	case grant.Autopay != nil:
		return "belongs to an autopay already, so it can't turn on another"
	}
	return ""
}

// errCheckoutClientGone refuses a new pending or failed payment under a client's grant once
// the client lost standing on the matter (processorGrant): turned off or taken off the
// matter since the payment started. Only money the module already collected is
// recorded then, set aside (setAsideCheckoutIn).
func errCheckoutClientGone() error {
	return domain.Forbidden("the client who started this payment can no longer pay on this matter; this authorization records only a payment the processor already completed")
}

// setAsideCheckoutIn marks initialization id set aside in t, once, with an audit row: the
// module completed its payment after the client lost standing on the matter, so the money
// is kept where the module sent it, applied to nothing, and no autopay turns on from it.
func (s *Service) setAsideCheckoutIn(t *txn, id domain.ID) error {
	var row ProcessorInit
	if err := s.d.Store.Get(t.ctx, kindProcessorInit, string(id), &row); err != nil {
		return err
	}
	if row.SetAsideAt != nil {
		return nil
	}
	now := s.now()
	row.SetAsideAt = &now
	if err := t.put(kindProcessorInit, row.ID, row); err != nil {
		return err
	}
	t.audit("processor_initialization", row.ID, "set_aside", "", "client lost access", "completed payment kept unapplied; no autopay")
	return nil
}

// checkoutAsideAttention logs a set-aside processor payment and tells the matter's
// responsible attorney and admins, once the recording commits. The client
// gets nothing: they can no longer see the matter.
func (s *Service) checkoutAsideAttention(ctx context.Context, grant ProcessorInit, pay Payment) {
	ctx = context.WithoutCancel(ctx)
	name := s.autopayProcessorName(ctx, grant.ProcessorModuleID)
	kind, started, kept, off := "payment", "a payment", "a trust deposit", ""
	if grant.Autopay != nil {
		kind, started, off = "autopay payment", "a payment with autopay", ", turned on no autopay"
	}
	if pay.Destination == DestOperating {
		kept = "an operating payment"
	}
	s.logPaymentError(ctx, grant.MatterID, "PAY-AUTOPAY-ASIDE", name+" reported charge "+pay.ReferenceNumber+" completed for the "+kind+" of processor initialization "+string(grant.ID)+
		", but the client who started it can no longer pay on this matter. Togavsu recorded it as "+kept+", applied it to nothing"+off+", and set it aside for staff to check.")
	text := "The client started " + started + " on " + name + "'s page, then lost access to this matter before " + name + " reported the charge: their account was turned off, " +
		"or they were taken off the matter. " + name + " charged " + dollars(pay.AmountCents) + ", so Togavsu recorded it once as " + kept +
		" on the matter in their name, but didn't apply it to any invoice"
	if grant.Autopay != nil {
		text += " and didn't turn on autopay"
	}
	text += ". Check the charge with the payment module and decide whether the firm keeps the money or refunds it." +
		"\nPayment id: " + string(pay.ID) + "\nTransaction id: " + pay.ReferenceNumber
	s.sendMatterAttention(ctx, grant.MatterID, grant.ContactID, "Check a payment from a client who lost access", text, "/billing/payments")
}

// UpdateProcessorPaymentStatus is updatePaymentStatus under a processor grant: only the
// bound payment (another is not_found), and only its status.
func (s *Service) UpdateProcessorPaymentStatus(ctx context.Context, p domain.Principal, credential string, id domain.ID, status string) (Payment, error) {
	grant, dp, gone, err := s.processorGrant(ctx, p, credential)
	if err != nil {
		return Payment{}, err
	}
	if id != grant.PaymentID {
		return Payment{}, domain.NotFound("payment")
	}
	if err := statusUpdateAllowed(dp, status); err != nil {
		return Payment{}, err
	}
	// A payment recorded before its client lost standing may still move; one completed after
	// is kept where the module sent it, applied to nothing and set aside, in the same
	// transaction.
	enroll := status == PayCompleted && !gone && s.processorAutopayAllowed(ctx, grant)
	aside := false
	var out Payment
	err = s.write(ctx, dp, func(t *txn) error {
		// Two core processes on one database (an update runs the old and the new core
		// together) can each take a callback for this payment. The initialization's row
		// lock, the one CreateProcessorPayment takes, makes the second wait for the first
		// to commit; updatePaymentStatusIn then reads the payment again under the lock and
		// completes it only while it is still pending, so its trust deposit posts once.
		if err := s.lockProcessorInit(t, grant.ID); err != nil {
			return err
		}
		var changed bool
		var err error
		if gone && status == PayCompleted {
			t.aside = id
		}
		if out, changed, err = s.updatePaymentStatusIn(t, dp, id, status); err != nil {
			return err
		}
		if gone && changed && out.Status == PayCompleted {
			aside = true
			return s.setAsideCheckoutIn(t, grant.ID)
		}
		if enroll && changed {
			return s.autopayFromProcessorIn(t, grant, out)
		}
		return nil
	})
	if err != nil {
		return Payment{}, err
	}
	if aside {
		s.checkoutAsideAttention(ctx, grant, out)
		return out, nil
	}
	if paymentStopped.Load() {
		return out, nil
	}
	s.autopayFromProcessor(ctx, grant, out)
	return out, nil
}

// authorizationView is the processor_authorization body the module receives.
func authorizationView(row ProcessorInit) map[string]any {
	return map[string]any{
		"module_id": row.ProcessorModuleID, "initialization_id": row.ID, "payment_id": row.PaymentID,
		"matter_id": row.MatterID, "contact_id": row.ContactID, "invoice_id": idOrNil(row.InvoiceID),
		"amount_cents": int64(row.AmountCents), "destination": row.Destination, "trust_account_id": idOrNil(row.TrustAccountID),
		"replenishment_request_id": idOrNil(row.ReplenishmentRequestID),
		"is_pro_bono":              row.IsProBono,
		"allowed_operations":       []string{"createPayment", "updatePaymentStatus"}, "allowed_fields": processorFields,
		"expires_at": row.ExpiresAt.UTC().Format(time.RFC3339Nano), "revoked": row.Revoked, "issued_by": "core",
	}
}

// ProcessorInitView is the contract's ProcessorInitialization; it never carries the grant.
func ProcessorInitView(row ProcessorInit) map[string]any {
	return map[string]any{
		"id": row.ID, "payment_id": row.PaymentID, "processor_module_id": row.ProcessorModuleID, "contact_id": row.ContactID,
		"matter_id": row.MatterID, "amount_cents": int64(row.AmountCents), "destination": row.Destination,
		"trust_account_id": idOrNil(row.TrustAccountID), "invoice_id": idOrNil(row.InvoiceID),
		"replenishment_request_id": idOrNil(row.ReplenishmentRequestID),
		"is_pro_bono":              row.IsProBono,
		"status":                   row.Status, "expires_at": row.ExpiresAt.UTC().Format(time.RFC3339Nano),
		"autopay": row.Autopay != nil,
	}
}

// initCap runs outsideCap for a processor payment at initiation. A client gets the reason in
// plain words.
func (s *Service) initCap(t *txn, invoice domain.ID, amount domain.Cents, client bool) error {
	if !client {
		return s.outsideCap(t, invoice, amount)
	}
	_, owed, room, err := s.outsideRoom(t, invoice, amount)
	if err != nil || !positive(int64(owed)) {
		return err
	}
	msg := "This invoice's flat fee of $" + money(owed) + " is paid from your trust account, so "
	if positive(int64(room)) {
		msg += "you can pay up to $" + money(room) + " here."
	} else {
		msg += "there's nothing to pay here."
	}
	return domain.Invalid("amount_cents", msg)
}
