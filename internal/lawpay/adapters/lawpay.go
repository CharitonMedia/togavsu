// Package adapters holds the LawPay and DocuSeal interfaces the module calls, the HTTP
// adapters behind them (built only from admin-entered settings at runtime), the one
// table-driven LawPay status map, and integer-cents parsing.
package adapters

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// LawPay is the LawPay gateway (Unified's src/lib/lawpay.ts): charge an account, refund all
// or part of a charge, read a transaction.
type LawPay interface {
	Charge(ctx context.Context, r ChargeRequest) (Transaction, error)              // POST /charges
	Refund(ctx context.Context, chargeID string, cents int64) (Transaction, error) // POST /charges/{id}/refund
	Transaction(ctx context.Context, id string) (Transaction, error)               // GET /transactions/{id}
}

// ChargeRequest charges one LawPay account. TokenID is the hosted fields token; card or bank
// data never reaches the module. Reference is the module's charge id.
type ChargeRequest struct {
	AccountID, TokenID, Reference string
	AmountCents                   int64
}

// Transaction is a LawPay transaction as the module needs it. Type is CHARGE or REFUND;
// MethodType is card or bank; ChargeID is set on a refund.
type Transaction struct {
	ID, Type, Status, AccountID, ChargeID, MethodType, Reference string
	AmountCents                                                  int64
}

// LawPayError is a non-2xx LawPay answer: LawPay's message and code, and the HTTP status.
type LawPayError struct {
	Message, Code string
	HTTPStatus    int
}

func (e *LawPayError) Error() string {
	return fmt.Sprintf("lawpay %d %s: %s", e.HTTPStatus, e.Code, e.Message)
}

// NotFound reports whether err is LawPay's 404 for an unknown id.
func NotFound(err error) bool {
	var le *LawPayError
	return errors.As(err, &le) && le.HTTPStatus == http.StatusNotFound
}

// Declined reports whether err is LawPay refusing the card or bank account (as opposed to
// a network or server error).
func Declined(err error) bool {
	var le *LawPayError
	if !errors.As(err, &le) {
		return false
	}
	return le.HTTPStatus == http.StatusPaymentRequired || le.HTTPStatus == http.StatusUnprocessableEntity ||
		strings.Contains(strings.ToLower(le.Code), "declin")
}

// LawPayHTTP is the live adapter: Basic auth with the secret key and an empty password,
// amounts as the decimal string of integer cents.
type LawPayHTTP struct {
	Base, SecretKey string
	HTTP            *http.Client
}

// NewLawPayHTTP builds the live adapter with the request timeout from settings.
// Copy an injected client so its transport is preserved without mutating it.
func NewLawPayHTTP(base, secret string, c *http.Client, timeout time.Duration) *LawPayHTTP {
	if c == nil {
		c = http.DefaultClient
	}
	client := *c
	client.Timeout = timeout
	return &LawPayHTTP{Base: strings.TrimRight(base, "/"), SecretKey: secret, HTTP: &client}
}

// Retain our own context: Client.Timeout's internal context is not exposed to
// the caller, and its body wrapper deliberately preserves even a late EOF.
func (l *LawPayHTTP) requestContext(ctx context.Context) (context.Context, context.CancelFunc) {
	var unset time.Duration
	if l.HTTP.Timeout > unset {
		return context.WithTimeout(ctx, l.HTTP.Timeout)
	}
	return context.WithCancel(ctx)
}

type lawpayTimeoutError struct{ cause error }

func (e *lawpayTimeoutError) Error() string   { return "LawPay request timed out: " + e.cause.Error() }
func (e *lawpayTimeoutError) Unwrap() error   { return e.cause }
func (e *lawpayTimeoutError) Timeout() bool   { return true }
func (e *lawpayTimeoutError) Temporary() bool { return true }

func lawpayContextError(ctx context.Context, err error) error {
	if cause := ctx.Err(); cause != nil {
		return &lawpayTimeoutError{cause: cause}
	}
	// The deadline can pass before the context's timer goroutine gets to run.
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return &lawpayTimeoutError{cause: context.DeadlineExceeded}
	}
	return err
}

type lawpayTx struct {
	ID        string          `json:"id"`
	Type      string          `json:"type"`
	Status    string          `json:"status"`
	AccountID string          `json:"account_id"`
	ChargeID  string          `json:"charge_id"`
	Reference string          `json:"reference"`
	Amount    json.RawMessage `json:"amount"`
	Method    struct {
		Type string `json:"type"`
	} `json:"method"`
}

func (t lawpayTx) transaction() (Transaction, error) {
	cents, err := ParseCentsJSON(t.Amount)
	if err != nil {
		return Transaction{}, err
	}
	return Transaction{ID: t.ID, Type: strings.ToUpper(t.Type), Status: strings.ToUpper(t.Status), AccountID: t.AccountID,
		ChargeID: t.ChargeID, Reference: t.Reference, MethodType: strings.ToLower(t.Method.Type), AmountCents: cents}, nil
}

func (l *LawPayHTTP) do(ctx context.Context, method, path string, body any) (_ Transaction, err error) {
	ctx, cancel := l.requestContext(ctx)
	defer cancel()
	defer func() { err = lawpayContextError(ctx, err) }()

	var tx lawpayTx
	if err := l.request(ctx, method, path, body, &tx); err != nil {
		return Transaction{}, err
	}
	return tx.transaction()
}

func (l *LawPayHTTP) request(ctx context.Context, method, path string, body, result any) error {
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
	resp, err := l.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var e struct {
			Messages []struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"messages"`
		}
		le := &LawPayError{HTTPStatus: resp.StatusCode, Message: resp.Status}
		if json.Unmarshal(raw, &e) == nil && len(e.Messages) > 0 {
			le.Code, le.Message = e.Messages[0].Code, e.Messages[0].Message
		}
		return le
	}
	return json.Unmarshal(raw, result)
}

// Charge charges AmountCents to AccountID with the hosted fields token.
func (l *LawPayHTTP) Charge(ctx context.Context, r ChargeRequest) (Transaction, error) {
	return l.do(ctx, http.MethodPost, "/charges", map[string]string{"amount": strconv.FormatInt(r.AmountCents, decimalBase),
		"account_id": r.AccountID, "method": r.TokenID, "reference": r.Reference})
}

// Refund refunds cents of a charge.
func (l *LawPayHTTP) Refund(ctx context.Context, chargeID string, cents int64) (Transaction, error) {
	return l.do(ctx, http.MethodPost, "/charges/"+url.PathEscape(chargeID)+"/refund", map[string]string{"amount": strconv.FormatInt(cents, decimalBase)})
}

// Transaction reads one transaction.
func (l *LawPayHTTP) Transaction(ctx context.Context, id string) (Transaction, error) {
	return l.do(ctx, http.MethodGet, "/transactions/"+url.PathEscape(id), nil)
}

// Check verifies the runtime merchant credentials without making a charge. It never
// returns the merchant body, which can contain account identifiers.
func (l *LawPayHTTP) Check(ctx context.Context) (err error) {
	ctx, cancel := l.requestContext(ctx)
	defer cancel()
	defer func() { err = lawpayContextError(ctx, err) }()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, l.Base+"/merchant", nil)
	if err != nil {
		return err
	}
	req.SetBasicAuth(l.SecretKey, "")
	req.Header.Set("Accept", "application/json")
	res, err := l.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		return err
	}
	if res.StatusCode < http.StatusOK || res.StatusCode >= http.StatusMultipleChoices {
		return &LawPayError{HTTPStatus: res.StatusCode, Message: "LawPay did not accept the connection check."}
	}
	return nil
}

// ReferenceLookup is optional for gateways that can exhaustively search charges.
// A missing transaction is reported only after a successful, complete search.
type ReferenceLookup interface {
	TransactionByReference(context.Context, string) (Transaction, error)
}

// TransactionByReference uses the provider's field search across all merchant accounts.
// Search is prefix-based, so require an exact reference and inspect every page.
func (l *LawPayHTTP) TransactionByReference(ctx context.Context, reference string) (_ Transaction, err error) {
	ctx, cancel := l.requestContext(ctx)
	defer cancel()
	defer func() { err = lawpayContextError(ctx, err) }()

	var found Transaction
	// Page numbering and valid counts are protocol constants, not firm settings.
	const (
		zeroReferencePages = iota
		firstReferencePage
	)
	for page := firstReferencePage; ; page++ {
		q := url.Values{"qf": {"reference:" + reference, "type:CHARGE"}, "page": {strconv.Itoa(page)}}
		var result struct {
			Results  []lawpayTx `json:"results"`
			Total    *int       `json:"total_entries"`
			Page     int        `json:"page"`
			PageSize int        `json:"page_size"`
		}
		if err := l.request(ctx, http.MethodGet, "/transactions?"+q.Encode(), nil, &result); err != nil {
			// Only a successful complete search can report an absent charge.
			// A 404 from the search endpoint can mean search is unsupported.
			if NotFound(err) {
				return Transaction{}, errors.New("LawPay reference search is unavailable")
			}
			return Transaction{}, err
		}
		if result.Total == nil || result.Page != page || result.PageSize < firstReferencePage || *result.Total < zeroReferencePages {
			return Transaction{}, errors.New("LawPay reference search is incomplete")
		}

		expected := result.PageSize
		remaining := *result.Total - (page-firstReferencePage)*result.PageSize
		if remaining < expected {
			expected = remaining
		}
		if expected < zeroReferencePages || len(result.Results) != expected {
			return Transaction{}, errors.New("LawPay reference search is incomplete")
		}
		for _, row := range result.Results {
			if row.Reference != reference || !strings.EqualFold(row.Type, "CHARGE") {
				continue
			}
			tx, err := row.transaction()
			if err != nil {
				return Transaction{}, err
			}
			if tx.ID == "" || found.ID != "" {
				return Transaction{}, errors.New("LawPay reference is ambiguous")
			}
			found = tx
		}
		if page*result.PageSize >= *result.Total {
			break
		}
	}
	if found.ID == "" {
		return Transaction{}, &LawPayError{HTTPStatus: http.StatusNotFound, Message: "No charge for reference"}
	}
	return found, nil
}
