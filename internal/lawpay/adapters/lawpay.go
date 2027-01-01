// Package adapters ports the PMS LawPay client and integer-cents parsing.
package adapters

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// LawPay is the LawPay gateway (Unified's src/lib/lawpay.ts): charge an account, refund all
// or part of a charge, read a transaction, and run 8am's recurring and scheduled charges
// (PRD 5.3). A gateway that has no schedules answers ErrNotSupported.
type LawPay interface {
	Charge(ctx context.Context, r ChargeRequest) (Transaction, error)              // POST /charges
	Refund(ctx context.Context, chargeID string, cents int64) (Transaction, error) // POST /charges/{id}/refund
	Transaction(ctx context.Context, id string) (Transaction, error)               // GET /transactions/{id}

	CreateRecurring(ctx context.Context, r RecurringRequest) (Recurring, error)                                   // POST /recurring/charges
	GetRecurring(ctx context.Context, id string) (Recurring, error)                                               // GET /recurring/charges/{id}
	ListOccurrences(ctx context.Context, id string) ([]Occurrence, error)                                         // GET /recurring/charges/{id}/occurrences
	UpdateRecurringMethod(ctx context.Context, id, tokenID, idempotencyKey string) (Recurring, error)             // PATCH /recurring/charges/{id}
	UpdateRecurringSchedule(ctx context.Context, id string, s Schedule, idempotencyKey string) (Recurring, error) // PATCH /recurring/charges/{id}
	CancelRecurring(ctx context.Context, id, idempotencyKey string) (Recurring, error)                            // PATCH /recurring/charges/{id}
	ScheduleFromCharge(ctx context.Context, r ScheduleRequest) (Recurring, error)                                 // POST /charges/{id}/schedule
	GetScheduled(ctx context.Context, id string) (Recurring, error)                                               // GET /recurring/charges/{id}
	CancelScheduled(ctx context.Context, id, idempotencyKey string) (Recurring, error)                            // PATCH /recurring/charges/{id}
}

// ChargeRequest charges one LawPay account. TokenID is the hosted fields token; card or bank
// data never reaches the module. Reference is the module's charge id. Recurring, when set,
// adds 8am's recurring element so the same token also sets up later charges. A non-empty
// IdempotencyKey is sent as the Idempotency-Key header.
type ChargeRequest struct {
	AccountID, TokenID, Reference string
	AmountCents                   int64
	Recurring                     *RecurringElement
	IdempotencyKey                string
}

// Transaction is a LawPay transaction as the module needs it. Type is CHARGE or REFUND;
// MethodType is card or bank; ChargeID is set on a refund. RecurringChargeID is the
// recurring charge a charge with a recurring element set up; empty when 8am made none.
type Transaction struct {
	ID, Type, Status, AccountID, ChargeID, MethodType, Reference string
	AmountCents                                                  int64
	RecurringChargeID                                            string
	// RefundedCents is what LawPay says a charge has given back (amount_refunded).
	RefundedCents int64
}

// Account is one of the firm's LawPay accounts. Trust is set on one LawPay marks as a
// trust account.
type Account struct {
	ID, Name string
	Trust    bool
}

// AccountReader lists the firm's card and bank (ACH) accounts as LawPay has them.
type AccountReader interface {
	Accounts(ctx context.Context) ([]Account, error) // GET /merchant
}

// LawPayError is a non-2xx LawPay answer: its error code and the HTTP status. LawPay's
// own words in an error can quote what the client typed or the Hosted Fields token
// (PLN-13), so the live adapter keeps none of them: Code is one of the codes Togavsu knows
// (lawPayCodes) or UnknownCode, and Message is the fixed sentence for that code. A fake or
// a test can still put anything in either field, so callers read them only through
// SafeCode and SafeMessage, and Error never quotes them.
type LawPayError struct {
	Message, Code string
	HTTPStatus    int
}

// UnknownCode stands for any error code Togavsu doesn't know.
const UnknownCode = "unknown"

// lawPayCodes are the LawPay error codes Togavsu knows, each with the plain words staff and
// clients see for it. Any other code is UnknownCode.
var lawPayCodes = map[string]string{
	"card_declined":        "The card or bank account was declined.",
	"card_expired":         "The card has expired.",
	"insufficient_funds":   "The card or bank account doesn't have enough money.",
	"invalid_request":      "LawPay refused the request as invalid.",
	"not_found":            "LawPay has no record of it.",
	"refund_failed":        "LawPay couldn't process the refund.",
	"idempotency_conflict": "LawPay already has this request with other details.",
	"unauthorized":         "LawPay refused the firm's LawPay key.",
	UnknownCode:            "LawPay refused the request.",
}

// SafeCode is code when Togavsu knows it, and UnknownCode otherwise, so a code that
// quotes anything else is never stored or shown.
func SafeCode(code string) string {
	if _, ok := lawPayCodes[code]; ok {
		return code
	}
	return UnknownCode
}

// SafeCode is the error's code when Togavsu knows it, and UnknownCode otherwise.
func (e *LawPayError) SafeCode() string { return SafeCode(e.Code) }

// SafeMessage is the fixed sentence for the error's code, never LawPay's own words.
func (e *LawPayError) SafeMessage() string { return lawPayCodes[e.SafeCode()] }

// Error names the HTTP status and the safe code only, so a log line or a stored error
// built from it can't carry LawPay's words.
func (e *LawPayError) Error() string {
	return "LawPay answered HTTP " + strconv.Itoa(e.HTTPStatus) + " (" + e.SafeCode() + ")"
}

// errorFrom reads a non-2xx answer's body for its first error code and keeps nothing
// else: no message and no part of the body.
func errorFrom(status int, raw []byte) *LawPayError {
	var e struct {
		Messages []struct {
			Code string `json:"code"`
		} `json:"messages"`
	}
	le := &LawPayError{HTTPStatus: status, Code: UnknownCode}
	if json.Unmarshal(raw, &e) == nil {
		for _, m := range e.Messages {
			le.Code = SafeCode(m.Code)
			break
		}
	}
	le.Message = le.SafeMessage()
	return le
}

// LawPayHTTP is the live adapter: Basic auth with the secret key and an empty password,
// amounts as the decimal string of integer cents. Zone is the firm's time zone (nil is
// UTC) and Now the clock (nil is time.Now); together they refuse a schedule that starts
// today or earlier before 8am is called.
type LawPayHTTP struct {
	Base, SecretKey string
	HTTP            *http.Client
	Zone            *time.Location
	Now             func() time.Time
}

// NewLawPayHTTP uses the supplied transport without adding a request deadline.
func NewLawPayHTTP(base, secret string, c *http.Client) *LawPayHTTP {
	if c == nil {
		c = http.DefaultClient
	}
	return &LawPayHTTP{Base: strings.TrimRight(base, "/"), SecretKey: secret, HTTP: c}
}

type lawpayTx struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	AccountID string          `json:"account_id"`
	ChargeID  string          `json:"charge_id"`
	Reference string          `json:"reference"`
	Amount    json.RawMessage `json:"amount"`
	Refunded  json.RawMessage `json:"amount_refunded"`
	Recurring string          `json:"recurring_charge_id"`
	Method    struct {
		Type string `json:"type"`
	} `json:"method"`
}

func (t lawpayTx) transaction() (Transaction, error) {
	cents, err := ParseCentsJSON(t.Amount)
	if err != nil {
		return Transaction{}, err
	}
	var refunded int64
	if len(t.Refunded) > 0 && string(t.Refunded) != "null" {
		if refunded, err = ParseCentsJSON(t.Refunded); err != nil {
			return Transaction{}, err
		}
	}
	return Transaction{ID: t.ID, RefundedCents: refunded, Type: strings.ToUpper(t.Type), Status: strings.ToUpper(t.Status), AccountID: t.AccountID,
		ChargeID: t.ChargeID, Reference: t.Reference, MethodType: strings.ToLower(t.Method.Type), AmountCents: cents, RecurringChargeID: t.Recurring}, nil
}

func (l *LawPayHTTP) do(ctx context.Context, method, path, key string, body any) (_ Transaction, err error) {
	var tx lawpayTx
	if err := l.requestKey(ctx, method, path, key, body, &tx); err != nil {
		return Transaction{}, err
	}
	return tx.transaction()
}

// IdempotencyHeader carries a caller's idempotency key on a write.
const IdempotencyHeader = "Idempotency-Key"

func (l *LawPayHTTP) requestKey(ctx context.Context, method, path, key string, body, result any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, l.Base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(l.SecretKey+":")))
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set(IdempotencyHeader, key)
	}
	resp, err := l.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if !json.Valid(raw) {
		raw = []byte("{}")
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return errorFrom(resp.StatusCode, raw)
	}
	return json.Unmarshal(raw, result)
}

// Charge charges AmountCents to AccountID with the hosted fields token. With a recurring
// element it also sets up later charges on the same card or bank account; a schedule that
// starts today or earlier is refused before 8am is called.
func (l *LawPayHTTP) Charge(ctx context.Context, r ChargeRequest) (Transaction, error) {
	if r.Recurring == nil {
		return l.do(ctx, http.MethodPost, "/charges", r.IdempotencyKey, map[string]string{"amount": strconv.FormatInt(r.AmountCents, decimalBase),
			"account_id": r.AccountID, "method": r.TokenID})
	}
	if err := l.checkSchedule(r.Recurring.Schedule); err != nil {
		return Transaction{}, err
	}
	return l.do(ctx, http.MethodPost, "/charges", r.IdempotencyKey, struct {
		Amount    string                `json:"amount"`
		AccountID string                `json:"account_id"`
		Method    string                `json:"method"`
		Reference string                `json:"reference,omitempty"`
		Recurring *wireRecurringElement `json:"recurring"`
	}{cents(r.AmountCents), r.AccountID, r.TokenID, r.Reference, r.Recurring.wire()})
}

// Refund refunds cents of a charge.
func (l *LawPayHTTP) Refund(ctx context.Context, chargeID string, cents int64) (Transaction, error) {
	return l.do(ctx, http.MethodPost, "/charges/"+url.PathEscape(chargeID)+"/refund", "", map[string]string{"amount": strconv.FormatInt(cents, decimalBase)})
}

// Accounts reads the firm's LawPay accounts, each with whether LawPay marks it as trust.
func (l *LawPayHTTP) Accounts(ctx context.Context) ([]Account, error) {
	type account struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		Trust *bool  `json:"trust_account"`
	}
	var merchant struct {
		Cards []account `json:"merchant_accounts"`
		Banks []account `json:"ach_accounts"`
	}
	if err := l.requestKey(ctx, http.MethodGet, "/merchant", "", nil, &merchant); err != nil {
		return nil, err
	}
	var out []Account
	for _, a := range append(merchant.Cards, merchant.Banks...) {
		// An account LawPay doesn't say either way about is left out, so it is never
		// taken for an operating account.
		if a.ID != "" && a.Trust != nil {
			out = append(out, Account{ID: a.ID, Name: a.Name, Trust: *a.Trust})
		}
	}
	return out, nil
}

// Transaction reads one transaction.
func (l *LawPayHTTP) Transaction(ctx context.Context, id string) (Transaction, error) {
	return l.do(ctx, http.MethodGet, "/transactions/"+url.PathEscape(id), "", nil)
}
