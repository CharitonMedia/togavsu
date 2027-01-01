package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

const BuiltinLawPay = "lawpay"
const lawPayMinute = time.Duration(60 * 1000 * 1000 * 1000)

// LawPayDeps supplies the gateway, the existing application signing key and trust reads.
// Credentials are resolved from the sealed settings store on each call.
type LawPayDeps struct {
	Gateway             func(base, secret string) adapters.LawPay
	SigningKey          []byte
	TrustAccount        func(context.Context, domain.ID) error
	ReplenishmentAmount func(context.Context, domain.Principal, domain.ID) (domain.Cents, error)
	Users               func(context.Context) ([]domain.User, error)
	ActiveReplenishment func(context.Context, domain.Principal, domain.ID, domain.ID) (domain.ID, error)
}

func (s *Service) SetLawPay(d LawPayDeps) { s.lawpay = d }

type lawPaySettings struct {
	base, secret, operating, trust string
	trustID                        domain.ID
}

func (s *Service) lawPaySettings(ctx context.Context) (lawPaySettings, error) {
	st := lawPaySettings{base: s.setting(ctx, "lawpay.api_url"), secret: s.setting(ctx, "lawpay.secret_key"), operating: s.setting(ctx, "lawpay.operating_account"), trust: s.setting(ctx, "lawpay.trust_account"), trustID: domain.ID(s.setting(ctx, "lawpay.core_trust_account"))}
	if demo.Enabled {
		st.operating, st.trust = "demo-operating", "demo-trust"
		return st, nil
	}
	if st.secret == "" || s.setting(ctx, "lawpay.public_key") == "" {
		return st, domain.Conflict("LawPay is not set up. Open Administrative > Payments.")
	}
	return st, nil
}
func (s *Service) gateway(st lawPaySettings) adapters.LawPay {
	if demo.Enabled {
		return adapters.Demo{}
	}
	if s.lawpay.Gateway != nil {
		return s.lawpay.Gateway(st.base, st.secret)
	}
	return adapters.NewLawPayHTTP(st.base, st.secret, nil)
}
func (s *Service) lawPayTrust(ctx context.Context, st lawPaySettings) error {
	if st.trust == "" || st.trustID.IsZero() || s.lawpay.TrustAccount == nil {
		return domain.Conflict("Under Administrative > Payments, fill in LawPay trust account and enter the id of an active trust account in Togavsu trust account.")
	}
	return s.lawpay.TrustAccount(ctx, st.trustID)
}

// depositAccount is what every charge into trust needs first: both accounts filled in, and
// LawPay's own word that its one is a trust account.
func (s *Service) depositAccount(ctx context.Context, st lawPaySettings) error {
	if err := s.lawPayTrust(ctx, st); err != nil {
		return err
	}
	return s.trustOnly(ctx, st)
}

// DepositsOff is what a client reads when the firm can't take a deposit online.
const DepositsOff = "The firm isn't taking payments online right now. Nothing was charged. Please contact the firm to pay."

// depositsOff puts the reason in the firm's payment error log, where staff can act on it,
// and gives the client DepositsOff: a client can do nothing about a setting.
func (s *Service) depositsOff(ctx context.Context, matter domain.ID, why error) error {
	s.logPaymentError(ctx, matter, "PAY-DEPOSITS-OFF", why.Error())
	return &PaymentError{Code: "deposits_off", Message: DepositsOff, HTTPStatus: http.StatusConflict}
}

// openDeposits reads LawPay's settings and checks that a client's deposit can go into trust.
func (s *Service) openDeposits(ctx context.Context, matter domain.ID) (lawPaySettings, error) {
	st, err := s.lawPaySettings(ctx)
	if err == nil {
		err = s.depositAccount(ctx, st)
	}
	if err != nil {
		return st, s.depositsOff(ctx, matter, err)
	}
	return st, nil
}

// PayFor is what the deposit page shows: whether the firm takes deposits online (Off says
// why not), whether it takes cards only, and the invoice the client came from, if any.
type PayFor struct {
	Off           string
	CardOnly      bool
	InvoiceNumber string
}

// DepositPage checks a client's deposit page before it is drawn. The page itself never
// decides anything: InitPortalPay and PortalPay check again.
func (s *Service) DepositPage(ctx context.Context, p domain.Principal, matter, invoice domain.ID) (PayFor, error) {
	u, err := s.d.Practice.User(ctx, p.UserID)
	if err != nil {
		return PayFor{}, err
	}
	if err = s.payAccess(ctx, p, matter, u.ContactID); err != nil {
		return PayFor{}, err
	}
	out := PayFor{CardOnly: s.setting(ctx, "lawpay.card_only") == "true"}
	if s.setting(ctx, "payments.processor") == BuiltinLawPay {
		if _, err = s.openDeposits(ctx, matter); err != nil {
			out.Off = err.Error()
			return out, nil
		}
	}
	if !invoice.IsZero() {
		inv, err := s.depositInvoice(ctx, p, matter, invoice)
		var paid *PaymentError
		if errors.As(err, &paid) {
			out.Off = paid.Message
			return out, nil
		}
		if err != nil {
			return PayFor{}, err
		}
		out.InvoiceNumber = inv.Number
	}
	return out, nil
}

// depositInvoice is an unpaid invoice of this matter that the client may read, for a deposit
// of its balance. The money goes into trust like any other deposit; the firm applies it.
func (s *Service) depositInvoice(ctx context.Context, p domain.Principal, matter, id domain.ID) (Invoice, error) {
	inv, err := s.invoice(ctx, id)
	if err != nil {
		return Invoice{}, err
	}
	if err = s.readInvoice(ctx, p, inv); err != nil {
		return Invoice{}, err
	}
	if inv.MatterID != matter || inv.Status == StatusDraft || inv.Status == StatusVoid {
		return Invoice{}, domain.NotFound("invoice")
	}
	if !inv.Open() {
		return Invoice{}, &PaymentError{Code: "invoice_paid", Message: "Nothing is due on invoice " + inv.Number + ", so nothing was charged.", HTTPStatus: http.StatusConflict}
	}
	return inv, nil
}
func (s *Service) payAccess(ctx context.Context, p domain.Principal, matter, contact domain.ID) error {
	if matter.IsZero() || contact.IsZero() || !s.isClient(matter, contact) {
		return domain.NotFound("matter")
	}
	if ClientOnly(p) {
		if err := s.gate.Allow(ctx, p, domain.ResourceRef{Resource: domain.ResMatter, Action: domain.ActionRead, MatterID: matter, SharedWithClient: true}); err != nil {
			return err
		}
		u, err := s.d.Practice.User(ctx, p.UserID)
		if err != nil || u.ContactID != contact {
			return domain.Forbidden("This payment is set up for a different client, so no charge was made.")
		}
		return nil
	}
	return s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, matter)
}

// PayRequest describes a portal trust deposit. Invoice payment remains disabled,
// as in portal/pay/init in the PMS. The amount is editable in the card dialog.
type PayRequest struct {
	Purpose                string       `json:"purpose"`
	MatterID               domain.ID    `json:"matter_id"`
	ReplenishmentRequestID domain.ID    `json:"replenishment_request_id,omitempty"`
	AmountCents            domain.Cents `json:"amount_cents"`
	// InvoiceID opens the deposit at that invoice's balance, in place of AmountCents.
	InvoiceID domain.ID `json:"invoice_id,omitempty"`
}
type PaySession struct {
	ContactID              domain.ID    `json:"contact_id"`
	MatterID               domain.ID    `json:"matter_id"`
	Destination            string       `json:"destination"`
	Purpose                string       `json:"purpose"`
	AmountCents            domain.Cents `json:"amount_cents"`
	ReplenishmentRequestID domain.ID    `json:"replenishment_request_id,omitempty"`
	IssuedAt               time.Time    `json:"iat"`
}
type PayInit struct {
	SessionToken string       `json:"session_token,omitempty"`
	AmountCents  domain.Cents `json:"amount_cents"`
	Processor    string       `json:"processor"`
	// Autopay is the autopay box the pay page shows, when it is offered (PRD 5.7).
	Autopay *AutopayOffer `json:"autopay,omitempty"`
	// With a processor module, ContactID and TrustAccountID are what the pay page sends
	// to processor-initializations for this deposit (PRD 5.8).
	ContactID      domain.ID `json:"contact_id,omitempty"`
	TrustAccountID domain.ID `json:"trust_account_id,omitempty"`
}

func (s *Service) depositAmount(ctx context.Context, n domain.Cents, optional bool) error {
	if optional && n == noCents {
		return nil
	}
	if n < domain.Cents(s.settingInt(ctx, "lawpay.min_deposit_cents")) {
		return &PaymentError{Message: fmt.Sprintf("Minimum deposit is $%.2f.", float64(s.settingInt(ctx, "lawpay.min_deposit_cents"))/100), HTTPStatus: http.StatusUnprocessableEntity}
	}
	if n > domain.Cents(s.settingInt(ctx, "lawpay.max_deposit_cents")) {
		return &PaymentError{Message: fmt.Sprintf("The most you can deposit online is $%.2f, so no charge was made. A larger deposit has to go through the firm.", float64(s.settingInt(ctx, "lawpay.max_deposit_cents"))/100), HTTPStatus: http.StatusUnprocessableEntity}
	}
	return nil
}
func (s *Service) InitPortalPay(ctx context.Context, p domain.Principal, in PayRequest) (PayInit, error) {
	if !ClientOnly(p) {
		return PayInit{}, domain.Forbidden("a portal payment requires a client identity")
	}
	if in.Purpose != "trust_deposit" {
		if in.Purpose == "invoice_pay" {
			return PayInit{}, &PaymentError{Message: "Direct invoice payment not enabled on client portal. Use trust deposit.", HTTPStatus: http.StatusUnprocessableEntity}
		}
		return PayInit{}, domain.Invalid("purpose", "invalid purpose")
	}
	u, err := s.d.Practice.User(ctx, p.UserID)
	if err != nil {
		return PayInit{}, err
	}
	if err = s.payAccess(ctx, p, in.MatterID, u.ContactID); err != nil {
		return PayInit{}, err
	}
	if !in.InvoiceID.IsZero() {
		if !in.ReplenishmentRequestID.IsZero() {
			return PayInit{}, domain.Invalid("invoice_id", "send an invoice or a replenishment request, not both")
		}
		inv, err := s.depositInvoice(ctx, p, in.MatterID, in.InvoiceID)
		if err != nil {
			return PayInit{}, err
		}
		in.AmountCents = inv.BalanceDueCents
	}
	if in.ReplenishmentRequestID.IsZero() && in.AmountCents == noCents && s.lawpay.ActiveReplenishment != nil {
		in.ReplenishmentRequestID, err = s.lawpay.ActiveReplenishment(ctx, p, in.MatterID, u.ContactID)
		if err != nil {
			return PayInit{}, err
		}
	}
	if !in.ReplenishmentRequestID.IsZero() {
		if s.d.Trust == nil || s.lawpay.ReplenishmentAmount == nil {
			return PayInit{}, ErrTrustUnavailable
		}
		rr, e := s.d.Trust.Replenishment(ctx, p, in.ReplenishmentRequestID)
		if e != nil || rr.MatterID != in.MatterID || rr.ClientID != u.ContactID || rr.Status != "active" {
			return PayInit{}, domain.NotFound("trust_replenishment")
		}
		in.AmountCents, err = s.lawpay.ReplenishmentAmount(ctx, p, in.ReplenishmentRequestID)
		if err != nil {
			return PayInit{}, err
		}
	}
	if err = s.depositAmount(ctx, in.AmountCents, true); err != nil {
		return PayInit{}, err
	}
	out := PayInit{Processor: s.setting(ctx, "payments.processor"), AmountCents: in.AmountCents}
	if out.Processor != BuiltinLawPay {
		if err := s.ValidatePaymentProcessor(ctx, out.Processor); err != nil {
			return out, err
		}
		out.ContactID, out.TrustAccountID = u.ContactID, domain.ID(s.setting(ctx, "lawpay.core_trust_account"))
		if offer := s.autopayOfferFor(ctx, out.Processor); offer.Offered {
			out.Autopay = &offer
		}
		return out, nil
	}
	if _, err = s.openDeposits(ctx, in.MatterID); err != nil {
		return out, err
	}
	out.SessionToken, err = s.signPaySession(PaySession{ContactID: u.ContactID, MatterID: in.MatterID, Destination: DestTrust, Purpose: in.Purpose, AmountCents: in.AmountCents, ReplenishmentRequestID: in.ReplenishmentRequestID, IssuedAt: s.now()})
	if offer := s.autopayOffer(ctx); offer.Offered {
		out.Autopay = &offer
	}
	return out, err
}
func (s *Service) signPaySession(v PaySession) (string, error) {
	if len(s.lawpay.SigningKey) == 0 {
		return "", errors.New("pay session signing key is unavailable")
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	h := hmac.New(sha256.New, s.lawpay.SigningKey)
	h.Write([]byte(body))
	return body + "." + base64.RawURLEncoding.EncodeToString(h.Sum(nil)), nil
}
func (s *Service) verifyPaySession(ctx context.Context, token string) (PaySession, error) {
	var v PaySession
	denied := &domain.APIError{Code: "unauthenticated", Message: "This payment session is no longer valid, so no charge was made."}
	body, sig, ok := strings.Cut(token, ".")
	if !ok || len(s.lawpay.SigningKey) == 0 {
		return v, denied
	}
	h := hmac.New(sha256.New, s.lawpay.SigningKey)
	h.Write([]byte(body))
	rawSig, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(rawSig, h.Sum(nil)) {
		return v, denied
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || json.Unmarshal(raw, &v) != nil || v.IssuedAt.IsZero() || s.now().Sub(v.IssuedAt) > time.Duration(s.settingInt(ctx, "lawpay.pay_session_minutes"))*lawPayMinute {
		return v, denied
	}
	return v, nil
}

type PayInput struct {
	TokenID      string        `json:"token_id"`
	SessionToken string        `json:"session_token"`
	AmountCents  *domain.Cents `json:"amount_cents,omitempty"`
	// Autopay is the pay page's autopay box: with it ticked, this charge becomes the source
	// for the matter's future invoices up to AutopayCapCents each, under the words the
	// client saw (PRD 5.7). The words must match the current setting.
	Autopay                  bool          `json:"autopay,omitempty"`
	AutopayCapCents          *domain.Cents `json:"autopay_cap_cents,omitempty"`
	AutopayAuthorizationText string        `json:"autopay_authorization_text,omitempty"`
	// ClientIP is the address the request came from, set by the core's handler.
	ClientIP string `json:"-"`
}
type PayResult struct {
	OK            bool         `json:"ok"`
	PaymentID     domain.ID    `json:"payment_id"`
	LedgerID      domain.ID    `json:"ledger_id,omitempty"`
	TransactionID string       `json:"lawpay_transaction_id"`
	AmountCents   domain.Cents `json:"amount_cents"`
	Status        string       `json:"status"`
	// AutopayID is the autopay this payment turned on. AutopayNote says why it didn't
	// turn on when the payment went through but autopay couldn't be saved.
	AutopayID   domain.ID `json:"autopay_id,omitempty"`
	AutopayNote string    `json:"autopay_note,omitempty"`
}

// PaymentError preserves the PMS error body and its HTTP status, including the
// transaction identifier the client must give the firm after a database failure.
type PaymentError struct {
	Message, Code, TransactionID string
	HTTPStatus                   int
	Details                      any
}

func (e *PaymentError) Error() string { return e.Message }
func (s *Service) PortalPay(ctx context.Context, p domain.Principal, in PayInput) (PayResult, error) {
	if !ClientOnly(p) {
		return PayResult{}, domain.Forbidden("a portal payment requires a client identity")
	}
	if in.TokenID == "" || in.SessionToken == "" {
		return PayResult{}, domain.Invalid("token_id", "token_id and session_token required")
	}
	if s.setting(ctx, "payments.processor") != BuiltinLawPay {
		// With a processor module the pay page posts to processor-initializations, which
		// carries the autopay box too (PRD 5.8).
		return PayResult{}, domain.Conflict("Use the selected payment processor module")
	}
	v, err := s.verifyPaySession(ctx, in.SessionToken)
	if err != nil {
		return PayResult{}, err
	}
	if v.Purpose != "trust_deposit" {
		return PayResult{}, &PaymentError{Message: "Direct invoice payment not enabled on client portal. Use trust deposit.", HTTPStatus: http.StatusUnprocessableEntity}
	}
	user, err := s.d.Practice.User(ctx, p.UserID)
	if err != nil {
		return PayResult{}, err
	}
	if v.ContactID != user.ContactID {
		return PayResult{}, domain.Forbidden("This payment is set up for a different client, so no charge was made.")
	}
	if err = s.payAccess(ctx, p, v.MatterID, v.ContactID); err != nil {
		return PayResult{}, err
	}
	if v.Destination != DestTrust {
		return PayResult{}, domain.Invalid("destination", "Unsupported destination.")
	}
	amount := v.AmountCents
	if in.AmountCents != nil {
		amount = *in.AmountCents
	}
	if err = s.depositAmount(ctx, amount, false); err != nil {
		return PayResult{}, err
	}
	if err = s.checkAutopayInput(ctx, p, in.autopayAsk(), BuiltinLawPay, v.MatterID, v.ContactID); err != nil {
		return PayResult{}, err
	}
	st, err := s.openDeposits(ctx, v.MatterID)
	if err != nil {
		return PayResult{}, err
	}
	// A different dialog or manual deposit may have closed the request since init.
	repl, err := s.activePayReplenishment(ctx, p, v.ReplenishmentRequestID, v.MatterID, v.ContactID)
	if err != nil {
		return PayResult{}, err
	}
	// The autopay box is saved with the deposit, in its transaction. turnOnAutopay below
	// runs only when that save failed and the deposit committed without it.
	var ask *autopayAsk
	if in.Autopay {
		a := in.autopayAsk()
		a.AuthorizedAt = s.now()
		ask = &a
	}
	// The client stays on the matter until the charge is recorded.
	end, ok := s.beginCharge(v.MatterID, v.ContactID)
	if !ok {
		return PayResult{}, domain.NotFound("matter")
	}
	defer end()
	tx, err := s.gateway(st).Charge(ctx, adapters.ChargeRequest{AccountID: st.trust, TokenID: in.TokenID, AmountCents: int64(amount)})
	if err = s.chargeError(ctx, tx, err, amount, v.MatterID); err != nil {
		return PayResult{}, err
	}
	res, err := s.recordChargedPayment(ctx, p, v.ContactID, v.MatterID, st.trustID, repl, amount, DestTrust, "trust_deposit", tx, ask)
	if err != nil || !in.Autopay || !res.AutopayID.IsZero() || paymentStopped.Load() {
		return res, err
	}
	if res.AutopayID, err = s.turnOnAutopay(context.WithoutCancel(ctx), p.UserID, *ask, v.ContactID, v.MatterID,
		autopaySource{Processor: BuiltinLawPay, ChargeID: res.TransactionID, PaymentID: res.PaymentID}); err != nil {
		s.logPaymentError(ctx, v.MatterID, "PAY-AUTOPAY-SAVE", "Autopay could not be saved after LawPay charge "+tx.ID+": "+err.Error())
		res.AutopayNote = "Your payment went through, but autopay couldn't be turned on. Pay again with the box ticked, or contact the firm."
	}
	return res, nil
}

// activePayReplenishment preserves the session's matter/client binding while
// treating a closed request as an ordinary deposit. Read errors still fail closed.
func (s *Service) activePayReplenishment(ctx context.Context, p domain.Principal, id, matter, contact domain.ID) (domain.ID, error) {
	if id.IsZero() {
		return "", nil
	}
	if s.d.Trust == nil {
		return "", ErrTrustUnavailable
	}
	r, err := s.d.Trust.Replenishment(ctx, p, id)
	if err != nil {
		return "", err
	}
	if r.MatterID != matter || r.ClientID != contact {
		return "", domain.NotFound("trust_replenishment")
	}
	if r.Status != "active" {
		return "", nil
	}
	return id, nil
}

// knownTxStatus is a LawPay transaction status Togavsu knows, or "unknown", so a status
// that quotes anything else isn't logged.
func knownTxStatus(status string) string {
	switch status {
	case "COMPLETED", "AUTHORIZED", "SETTLED", "PENDING", "DECLINED", "FAILED", "VOIDED", "REFUNDED", "":
		return status
	}
	return adapters.UnknownCode
}

// lawPayRefusal logs LawPay's error answer to a charge or a plan's setup and returns the
// error the browser gets. Only the error's known code (adapters.SafeCode) and its HTTP
// status are kept, and the browser gets the fixed sentence for that code: LawPay's own
// words can quote what the client typed or the Hosted Fields token, so they are never
// logged, stored or shown (PLN-13). refused is what a 4xx answer means for the payment.
func (s *Service) lawPayRefusal(ctx context.Context, matter domain.ID, lp *adapters.LawPayError, refused string) *PaymentError {
	code := lp.SafeCode()
	s.logPaymentError(ctx, matter, "PAY-LP-"+clip(code, domain.LawPayErrorCodeChars), fmt.Sprintf("LawPay answered HTTP %d with error code %s.", lp.HTTPStatus, code))
	if lp.HTTPStatus >= http.StatusInternalServerError {
		return &PaymentError{Message: "LawPay had a problem and didn't confirm the payment. Please contact the firm before you try again.", Code: code, HTTPStatus: http.StatusBadGateway}
	}
	return &PaymentError{Message: lp.SafeMessage() + " " + refused, Code: code, HTTPStatus: http.StatusUnprocessableEntity}
}

func (s *Service) chargeError(ctx context.Context, tx adapters.Transaction, err error, expected domain.Cents, matter domain.ID) error {
	if err != nil {
		var lp *adapters.LawPayError
		if errors.As(err, &lp) {
			return s.lawPayRefusal(ctx, matter, lp, "No charge was made.")
		}
		s.logPaymentError(ctx, matter, "PAY-LP-EXC", err.Error())
		return &PaymentError{Message: "The payment hit an error. Togavsu couldn't confirm whether the card was charged.", HTTPStatus: http.StatusInternalServerError}
	}
	if tx.Status == "DECLINED" || tx.Status == "FAILED" {
		s.logPaymentError(ctx, matter, "PAY-CHRG-"+clip(tx.Status, domain.LawPayChargeStatusChars), "LawPay charge "+tx.ID+" returned status "+tx.Status)
		return &PaymentError{Message: "Card " + strings.ToLower(tx.Status) + ". No charge was made.", Code: "charge_" + strings.ToLower(tx.Status), HTTPStatus: http.StatusUnprocessableEntity}
	}
	if tx.ID == "" || tx.Status != "COMPLETED" && tx.Status != "AUTHORIZED" || tx.AmountCents != int64(expected) {
		s.logPaymentError(ctx, matter, "PAY-CHRG-UNKNOWN", "LawPay did not confirm charge: transaction="+tx.ID+" status="+knownTxStatus(tx.Status))
		return &PaymentError{Message: "Payment outcome is not confirmed. Please contact the firm before attempting another payment.", Code: "payment_outcome_unknown", TransactionID: tx.ID, HTTPStatus: http.StatusBadGateway}
	}
	return nil
}

// recordChargedPayment records a payment LawPay charged. ask, when set, is the autopay
// box the client ticked: it is saved in the payment's own transaction (enrollWithPayment),
// so the consent commits with the payment. A failure to save it leaves the payment as it
// is, with no AutopayID.
func (s *Service) recordChargedPayment(ctx context.Context, p domain.Principal, contact, matter, account, repl domain.ID, amount domain.Cents, dest, fee string, tx adapters.Transaction, ask *autopayAsk) (PayResult, error) {
	// Gateway approval is irreversible here. Finish recording and diagnostics even
	// when the browser disconnects; retain transaction values without a new deadline.
	ctx = context.WithoutCancel(ctx)
	var row Payment
	var autopayID domain.ID
	// The client role stays read-only; this write executes the verified payment intent.
	actor := p
	if ClientOnly(p) {
		actor = domain.SystemPrincipal()
		actor.UserID = p.UserID
	}
	err := s.write(ctx, actor, func(t *txn) error {
		var err error
		repl, err = s.activePayReplenishment(t.ctx, actor, repl, matter, contact)
		if err != nil {
			return err
		}
		method := "card"
		if strings.EqualFold(tx.MethodType, "bank") {
			method = "ach"
		}
		row, err = s.buildPayment(t.ctx, actor, PaymentInput{ContactID: contact, MatterID: matter, AmountCents: amount, Destination: dest, TrustAccountID: account, Method: method, Status: PayCompleted, ReferenceNumber: tx.ID, ReplenishmentRequestID: repl})
		if err != nil {
			return err
		}
		now := s.now()
		row.Source = BuiltinLawPay
		if dest == DestOperating {
			row.OperatingModuleID = p.ModuleID
		}
		row.FeeType = fee
		row.ProcessedAt = &now
		if err := s.insertPayment(t, &row); err != nil {
			return err
		}
		if ask == nil {
			return nil
		}
		var failed error
		autopayID, failed, err = s.enrollWithPayment(t, p.UserID, *ask, contact, matter, autopaySource{Processor: BuiltinLawPay, ChargeID: tx.ID, PaymentID: row.ID})
		if failed != nil {
			log.Printf("autopay: not saved with LawPay charge %s; trying again after the payment commits: %v", tx.ID, failed)
		}
		return err
	})
	if err != nil {
		s.logPaymentError(ctx, matter, "PAY-DB-POST", fmt.Sprintf("Post-charge DB write failed for LawPay txn %s amount=%d: %v", tx.ID, amount, err))
		s.sendMissedChargeEmail(ctx, contact, matter, amount, dest, tx.ID)
		return PayResult{}, &PaymentError{Message: "Your card was charged but we could not finalize the deposit record. Please contact the firm immediately and reference transaction " + tx.ID, Code: "post_charge_write_failed", TransactionID: tx.ID, HTTPStatus: http.StatusInternalServerError}
	}
	return PayResult{OK: true, PaymentID: row.ID, LedgerID: row.TrustEntryID, TransactionID: tx.ID, AmountCents: amount, Status: tx.Status, AutopayID: autopayID}, nil
}

// OperatingFee is the server-authoritative online intake fee. Phone-intake modules
// may use this same call; conversion and booking remain the module's responsibility.
func (s *Service) OperatingFee(ctx context.Context, fee string) (domain.Cents, error) {
	if s.setting(ctx, "lawpay.consult_fee_enabled") != "true" {
		return 0, &PaymentError{Code: "consult_fee_off", Message: "Consultation fees are off in Admin > Payments.", HTTPStatus: http.StatusUnprocessableEntity}
	}
	var key string
	switch fee {
	case "standard_consultation", "consult_standard":
		key = "lawpay.consult_fee_cents"
	case "emergency_consultation", "consult_emergency":
		key = "lawpay.emergency_fee_cents"
	default:
		return noCents, domain.Invalid("fee_type", "Invalid fee type")
	}
	if s.setting(ctx, key) == "" {
		return 0, &PaymentError{Code: "consult_fee_unset", Message: "Set the consultation fee in Admin > Payments.", HTTPStatus: http.StatusUnprocessableEntity}
	}
	return domain.Cents(s.settingInt(ctx, key)), nil
}
func (s *Service) CreateOperatingCharge(ctx context.Context, p domain.Principal, token, fee string) (adapters.Transaction, error) {
	amount, err := s.OperatingFee(ctx, fee)
	if err != nil {
		return adapters.Transaction{}, err
	}
	return s.ChargeOperatingAmount(ctx, p, token, amount)
}

// ChargeOperatingAmount charges the server amount already checked against the
// caller's expected price. Keep that snapshot through the gateway call.
func (s *Service) ChargeOperatingAmount(ctx context.Context, p domain.Principal, token string, amount domain.Cents) (adapters.Transaction, error) {
	serviceModule := p.ModuleID != "" && p.Source == domain.SourceService
	if p.UserID.IsZero() && !serviceModule || !ClientOnly(p) && !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleStaff) {
		return adapters.Transaction{}, domain.Forbidden("staff or intake module access required")
	}
	if s.setting(ctx, "payments.processor") != BuiltinLawPay {
		return adapters.Transaction{}, domain.Conflict("Use the selected payment processor module")
	}
	if token == "" {
		return adapters.Transaction{}, domain.Invalid("token_id", "hosted fields token required")
	}
	if amount <= noCents {
		return adapters.Transaction{}, domain.Invalid("amount_cents", "a positive operating amount is required")
	}
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return adapters.Transaction{}, err
	}
	if st.operating == "" {
		return adapters.Transaction{}, domain.Conflict("LawPay operating account is not configured")
	}
	if err := s.operatingOnly(ctx, st); err != nil {
		return adapters.Transaction{}, err
	}
	tx, err := s.gateway(st).Charge(ctx, adapters.ChargeRequest{AccountID: st.operating, TokenID: token, AmountCents: int64(amount)})
	if err = s.chargeError(ctx, tx, err, amount, ""); err != nil {
		return tx, err
	}
	tx.AmountCents = int64(amount)
	return tx, nil
}

// ValidateConsultPayment checks existing-matter phone intake before its charge.
func (s *Service) ValidateConsultPayment(ctx context.Context, p domain.Principal, contact, matter domain.ID) error {
	return s.payAccess(ctx, p, matter, contact)
}

// RecordConsultPayment joins the module's conversion transaction when ctx carries
// it. The transaction id comes from CreateOperatingCharge, not from browser card data.
func (s *Service) RecordConsultPayment(ctx context.Context, p domain.Principal, contact, matter domain.ID, fee string, tx adapters.Transaction) (PayResult, error) {
	amount := domain.Cents(tx.AmountCents)
	return s.recordChargedPayment(ctx, p, contact, matter, "", "", amount, DestOperating, fee, tx, nil)
}

func clip(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// PaymentErrorLog is one entry of the firm's payment error log written by the server.
// It holds no browser header: no user agent and no referrer. Those are the browser's own
// text and could carry what was typed, such as a card or bank account number (PLN-13), so
// logPaymentError takes neither and no caller can pass one.
type PaymentErrorLog struct {
	domain.Meta
	MatterID     domain.ID `json:"matter_id,omitempty"`
	ErrorCode    string    `json:"error_code"`
	ErrorMessage string    `json:"error_message"`
}

func (s *Service) logPaymentError(ctx context.Context, matter domain.ID, code, message string) {
	// Logging is best effort, as in the PMS, and never replaces the payment error.
	meta, err := s.meta(domain.SystemPrincipal())
	if err != nil {
		log.Printf("payment_error_log: %v", err)
		return
	}
	row := PaymentErrorLog{Meta: meta, MatterID: matter, ErrorCode: clip(code, domain.PaymentErrorCodeMaxChars), ErrorMessage: clip(message, domain.PaymentErrorMessageMaxChars)}
	if err = s.d.Store.Put(ctx, "payment_error_log", string(row.ID), row); err != nil {
		log.Printf("payment_error_log insert failed: %v", err)
	}
}

// PaymentClientErrorCodes are the only codes a payment page reports, as core's pay
// pages send them (internal/core/lawpay_pages.go): PAY-101 the Hosted Fields script did
// not load, PAY-104 Hosted Fields could not set up its card or bank fields, PAY-105 a
// submitted payment failed and PAY-INIT the page could not start. Any other code is
// stored as PaymentClientErrorOther.
var PaymentClientErrorCodes = []string{"PAY-101", "PAY-104", "PAY-105", "PAY-INIT"}

// PaymentClientErrorOther is stored for a reported code outside PaymentClientErrorCodes.
const PaymentClientErrorOther = "other"

// PaymentClientErrorLog is a browser's payment error report. It holds a known code and
// what the server knows about the report (who sent it and when, in CreatedBy and
// CreatedAt, the page and the matter) and no text from the browser, so a Hosted Fields
// error that quotes a typed number or a token can't store it (PLN-13). It shares the
// payment_error_log kind with the server's own payment errors.
type PaymentClientErrorLog struct {
	domain.Meta
	MatterID  domain.ID `json:"matter_id,omitempty"`
	ErrorCode string    `json:"error_code"`
	Page      string    `json:"page"`
	ModuleID  string    `json:"module_id,omitempty"`
}

// paymentClientErrorCode returns code when it is a known pay page code, and
// PaymentClientErrorOther for anything else.
func paymentClientErrorCode(code string) string {
	if slices.Contains(PaymentClientErrorCodes, code) {
		return code
	}
	return PaymentClientErrorOther
}

// paymentClientErrorPage is the page the server knows the report came from: core's
// client pay page or staff payment page for a signed-in browser, the module for a
// module call, and the API for any other caller.
func paymentClientErrorPage(p domain.Principal) string {
	switch {
	case p.ModuleID != "":
		return "module"
	case !browserSession(p):
		return "api"
	case ClientOnly(p):
		return "/portal/pay"
	default:
		return "/billing/take-payment"
	}
}

// LogPaymentClientError stores a browser's payment error report: the code, when it is one
// of PaymentClientErrorCodes (otherwise "other"), and server-derived context. It takes no
// message, address or user agent from the browser.
func (s *Service) LogPaymentClientError(ctx context.Context, p domain.Principal, matter domain.ID, code string) error {
	if p.UserID.IsZero() {
		return domain.Forbidden("payment identity required")
	}
	if ClientOnly(p) {
		u, err := s.d.Practice.User(ctx, p.UserID)
		if err != nil || s.payAccess(ctx, p, matter, u.ContactID) != nil {
			matter = ""
		}
	} else {
		if !p.HasRole(domain.RoleStaff) && !p.HasRole(domain.RoleAttorney) && !p.HasRole(domain.RoleAdmin) {
			return domain.Forbidden("staff payment access required")
		}
		if matter.IsZero() {
			return domain.Invalid("matter_id", "staff payment errors require a matter")
		}
		if _, err := s.d.Practice.Matter(ctx, matter); err != nil {
			return domain.NotFound("matter")
		}
		if err := s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, matter); err != nil {
			return err
		}
	}
	// Logging is best effort, as in the PMS, and never replaces the payment error.
	meta, err := s.meta(p)
	if err != nil {
		log.Printf("payment_error_log: %v", err)
		return nil
	}
	row := PaymentClientErrorLog{Meta: meta, MatterID: matter, ErrorCode: paymentClientErrorCode(code), Page: paymentClientErrorPage(p), ModuleID: p.ModuleID}
	if err = s.d.Store.Put(ctx, "payment_error_log", string(row.ID), row); err != nil {
		log.Printf("payment_error_log insert failed: %v", err)
	}
	return nil
}

type LawPayWebhookLog struct {
	domain.Meta
	TransactionID string    `json:"lawpay_transaction_id"`
	EventType     string    `json:"event_type"`
	Payload       string    `json:"payload"`
	PaymentID     domain.ID `json:"payment_id,omitempty"`
}

// LawPayWebhook logs every delivery, then changes only a known payment's pending
// status and payload. Terminal rows are untouched. It never calls the gateway or writes the trust ledger.
// The log and the payment keep only the notice's transaction id, event and status
// (webhookReceipt), never its whole body, so card or bank details or a token in a
// notice are never stored (PLN-13).
func (s *Service) LawPayWebhook(ctx context.Context, raw []byte) error {
	var body map[string]any
	parseErr := json.Unmarshal(raw, &body)
	transactionID, event, status := webhookFields(body)
	if parseErr != nil {
		transactionID, event, status = "malformed_json", "malformed_json", ""
	}
	meta, err := s.meta(domain.SystemPrincipal())
	if err != nil {
		log.Printf("lawpay webhook: %v", err)
		return err
	}
	kept := webhookReceipt(transactionID, event, status)
	receipt := LawPayWebhookLog{Meta: meta, TransactionID: transactionID, EventType: event, Payload: kept}
	if err = s.d.Store.Put(ctx, "lawpay_webhook_log", string(meta.ID), receipt); err != nil {
		log.Printf("lawpay_webhook_log insert failed: %v", err)
		return err
	}
	// A notice that names a scheduled autopay charge makes Togavsu read that charge from
	// LawPay; the notice itself records nothing.
	defer s.autopayNudge(ctx, raw)
	if parseErr != nil || transactionID == "unknown" {
		return nil
	}
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		pays, _, err := findOf[Payment](t.ctx, s.d.Store, kindPayment, Where{LawPayTransactionID: transactionID})
		if err != nil {
			return err
		}
		for _, pay := range pays {
			if pay.Source != BuiltinLawPay || pay.ReferenceNumber != receipt.TransactionID || pay.Status != PayPending {
				continue
			}
			receipt.PaymentID = pay.ID
			if err = t.put("lawpay_webhook_log", receipt.ID, receipt); err != nil {
				return err
			}
			pay.WebhookPayload = kept
			switch status {
			case "COMPLETED", "AUTHORIZED", "SETTLED", "completed", "authorized", "settled":
				pay.Status = PayCompleted
				now := s.now()
				pay.ProcessedAt = &now
			case "DECLINED", "FAILED", "VOIDED", "declined", "failed", "voided":
				pay.Status = PayFailed
				pay.FailureReason = "Webhook reported " + status
			}
			return t.put(kindPayment, pay.ID, pay)
		}
		return nil
	})
	if err != nil {
		log.Printf("lawpay webhook update failed: %v", err)
	}
	return err
}

// webhookReceipt is the allowlisted record of a LawPay notice: its transaction id,
// event and status, and nothing else from the body.
func webhookReceipt(transactionID, event, status string) string {
	b, _ := json.Marshal(struct {
		TransactionID string `json:"transaction_id"`
		Event         string `json:"event"`
		Status        string `json:"status,omitempty"`
	}{transactionID, event, status})
	return string(b)
}

// webhookFields reads a notice's transaction id, event and status. LawPay wraps the
// transaction in data and gives the notice itself the outer id, so the outer id is used
// only when the body is the transaction.
func webhookFields(p map[string]any) (string, string, string) {
	nested := func(m map[string]any, k string) map[string]any { v, _ := m[k].(map[string]any); return v }
	first := func(v ...any) string {
		for _, x := range v {
			if s, ok := x.(string); ok && s != "" {
				return s
			}
		}
		return ""
	}
	tr, ch, data := nested(p, "transaction"), nested(p, "charge"), nested(p, "data")
	dt := nested(data, "transaction")
	id := first(p["transaction_id"], p["charge_id"], tr["id"], ch["id"], dt["id"], data["id"], p["id"])
	if id == "" {
		id = "unknown"
	}
	event := first(p["event"], p["event_type"], p["type"], p["action"])
	if event == "" {
		event = "unknown"
	}
	return id, event, first(p["status"], tr["status"], ch["status"], data["status"])
}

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
	if inv.Status == StatusVoid || inv.Status == StatusDraft {
		return InvoicePayability{}, domain.NotFound("invoice_payability")
	}
	// The portal can offer a trust deposit beside an unpaid invoice. It cannot pay it directly.
	v := InvoicePayability{InvoiceID: id, Payable: inv.Open()}
	if !v.Payable {
		v.Reason = "zero_balance"
	}
	return v, nil
}

type MatterPayability struct {
	MatterID domain.ID    `json:"matter_id"`
	Enabled  bool         `json:"trust_deposits_enabled"`
	Minimum  domain.Cents `json:"minimum_deposit_cents"`
}

func (s *Service) MatterPayability(ctx context.Context, p domain.Principal, id domain.ID) (MatterPayability, error) {
	u, err := s.d.Practice.User(ctx, p.UserID)
	if err != nil {
		return MatterPayability{}, err
	}
	contact := u.ContactID
	if !ClientOnly(p) {
		ids := s.clientParties(id)
		if len(ids) > 0 {
			contact = ids[0]
		}
	}
	if err = s.payAccess(ctx, p, id, contact); err != nil {
		return MatterPayability{}, err
	}
	v := MatterPayability{MatterID: id, Enabled: true, Minimum: domain.Cents(s.settingInt(ctx, "lawpay.min_deposit_cents"))}
	if s.setting(ctx, "payments.processor") == BuiltinLawPay {
		st, e := s.lawPaySettings(ctx)
		v.Enabled = e == nil && s.lawPayTrust(ctx, st) == nil
	}
	return v, nil
}
func (s *Service) ValidatePaymentProcessor(ctx context.Context, id string) error {
	if id == BuiltinLawPay {
		return nil
	}
	if s.processors != nil {
		scopes, _, ok, err := s.processors.Processor(ctx, id)
		if err != nil {
			return err
		}
		if ok && scopes["payments:write"] {
			return nil
		}
	}
	return domain.Invalid("payments.processor", "choose an installed and enabled payment processor")
}

// PaymentProcessor returns only an enabled selection, without starting a charge.
func (s *Service) PaymentProcessor(ctx context.Context) (string, error) {
	if demo.Enabled {
		return BuiltinLawPay, nil
	}
	id := s.setting(ctx, "payments.processor")
	return id, s.ValidatePaymentProcessor(ctx, id)
}
