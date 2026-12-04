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
	return e.Message
}

// LawPayHTTP is the live adapter: Basic auth with the secret key and an empty password,
// amounts as the decimal string of integer cents.
type LawPayHTTP struct {
	Base, SecretKey string
	HTTP            *http.Client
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
	if !json.Valid(raw) {
		raw = []byte("{}")
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		var e struct {
			Messages []struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"messages"`
		}
		var compact bytes.Buffer
		json.Compact(&compact, raw)
		le := &LawPayError{HTTPStatus: resp.StatusCode, Code: "unknown", Message: compact.String()}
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
		"account_id": r.AccountID, "method": r.TokenID})
}

// Refund refunds cents of a charge.
func (l *LawPayHTTP) Refund(ctx context.Context, chargeID string, cents int64) (Transaction, error) {
	return l.do(ctx, http.MethodPost, "/charges/"+url.PathEscape(chargeID)+"/refund", map[string]string{"amount": strconv.FormatInt(cents, decimalBase)})
}

// Transaction reads one transaction.
func (l *LawPayHTTP) Transaction(ctx context.Context, id string) (Transaction, error) {
	return l.do(ctx, http.MethodGet, "/transactions/"+url.PathEscape(id), nil)
}
