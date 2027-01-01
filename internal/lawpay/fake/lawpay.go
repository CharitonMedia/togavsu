// Package fake holds in-memory LawPay and DocuSeal stand-ins with scripted outcomes. Every
// test uses them; nothing here opens a network connection. They also generate the webhook
// bodies the real services send, so tests drive the webhook receivers with realistic
// payloads. Placeholder tokens such as tok_test_card and tok_test_bank stand in for the
// hosted fields tokens; no card or bank data exists anywhere.
package fake

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// Placeholder hosted fields tokens.
const (
	firstIndex = iota
	nextIndex
)

const (
	CardToken = "tok_test_card"
	// BankToken is a Hosted Fields token for a bank account (8am eCheck): charges made
	// with it report method type bank.
	BankToken = "tok_test_bank"
)

// methodType is the method type 8am reports for a charge made with token.
func methodType(token string) string {
	if token == BankToken {
		return "bank"
	}
	return "card"
}

// ErrNetwork is a scripted network failure.
var ErrNetwork = errors.New("fake: network error")

// LawPay is an in-memory LawPay. The zero value is not usable; call NewLawPay.
type LawPay struct {
	mu   sync.Mutex
	seq  int
	txs  map[string]adapters.Transaction
	next []string // scripted outcomes for the next calls: decline, network, refund_fail, read_network

	// Recurring and scheduled charges (recurring.go).
	now      time.Time
	zone     *time.Location
	recs     map[string]*recurring
	recOrder []string
	tokens   map[string]string // charge id to the token it was paid with
	idem     map[string]idemResult
	outcome  string
	refusals map[string][]*adapters.LawPayError // RefuseNext's answers, by call name
	accounts []adapters.Account                 // SetAccounts

	// Calls made, by kind.
	ChargeCalls, RefundCalls, ReadCalls int
	AccountCalls                        int
	Charges                             []adapters.ChargeRequest
	RecurringCalls                      map[string]int // by method name, such as CreateRecurring
}

// NewLawPay returns an empty fake. Its clock starts at the current time in UTC; SetNow,
// Advance and SetZone control it.
func NewLawPay() *LawPay {
	return &LawPay{txs: map[string]adapters.Transaction{}, recs: map[string]*recurring{}, tokens: map[string]string{},
		idem: map[string]idemResult{}, refusals: map[string][]*adapters.LawPayError{}, RecurringCalls: map[string]int{}, now: time.Now().UTC(), zone: time.UTC, outcome: Paid}
}

// Script queues outcomes for the next calls, in order: "decline" or "network" for a charge,
// "refund_fail" or "network" for a refund, "read_network" or "read_404" for a read. A
// charge with a recurring element also takes "no_recurring_id": the charge completes but
// 8am returns no recurring charge. The recurring and scheduled calls take "network",
// "invalid" (422), "not_found" (404) and, for CreateRecurring, "decline". "network" means
// 8am never saw the call. "lost" is the other unclear outcome: a write (Charge,
// CreateRecurring, the updates, the cancels and ScheduleFromCharge) takes effect at 8am,
// then the answer is lost and the caller gets ErrNetwork. A repeat with the same
// idempotency key then gets the first answer. "list_network" fails only the next
// ListOccurrences and "cancel_network" only the next CancelScheduled, as if 8am never
// saw it. "cancel_still_active" and "cancel_other_id" answer the next CancelScheduled
// without cancelling (see CancelScheduled).
func (f *LawPay) Script(outcomes ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next = append(f.next, outcomes...)
}

// RefuseNext makes the next call named call (a method name, such as Charge,
// ScheduleFromCharge or CancelScheduled) answer e, as 8am's error answer, and do nothing
// else. e is used as given: a test puts LawPay's own words, or a code Togavsu doesn't
// know, in it to check that nothing keeps them (PLN-13). Several queue in order.
func (f *LawPay) RefuseNext(call string, e *adapters.LawPayError) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusals[call] = append(f.refusals[call], e)
}

// refusal takes the next RefuseNext answer for call; the caller holds f.mu.
func (f *LawPay) refusal(call string) error {
	for i, e := range f.refusals[call] {
		f.refusals[call] = f.refusals[call][i+nextIndex:]
		return e
	}
	return nil
}

func (f *LawPay) take(kinds ...string) string {
	if len(f.next) == 0 {
		return ""
	}
	for _, k := range kinds {
		if f.next[0] == k {
			f.next = f.next[nextIndex:]
			return k
		}
	}
	return ""
}

func (f *LawPay) id(prefix string) string {
	f.seq++
	return fmt.Sprintf("%s_%04d", prefix, f.seq)
}

// Charge completes a card payment unless a decline or network error was scripted. With a
// recurring element it also sets up a recurring charge on the same token, unless
// "no_recurring_id" was scripted. A repeated IdempotencyKey with the same request returns
// the first answer and charges nothing.
func (f *LawPay) Charge(_ context.Context, r adapters.ChargeRequest) (adapters.Transaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ChargeCalls++
	f.Charges = append(f.Charges, r)
	if err := f.refusal("Charge"); err != nil {
		return adapters.Transaction{}, err
	}
	if res, ok, err := f.replay("Charge", r.IdempotencyKey, r); ok || err != nil {
		tx, _ := res.(adapters.Transaction)
		return tx, err
	}
	lost := false
	switch f.take("decline", "network", "lost") {
	case "decline":
		return adapters.Transaction{}, &adapters.LawPayError{Message: "The card was declined.", Code: "card_declined", HTTPStatus: http.StatusPaymentRequired}
	case "network":
		return adapters.Transaction{}, ErrNetwork
	case "lost":
		lost = true
	}
	if r.Recurring != nil {
		if err := f.checkSchedule(r.Recurring.Schedule); err != nil {
			return adapters.Transaction{}, err
		}
	}
	tx := adapters.Transaction{ID: f.id("ch"), Type: "CHARGE", AccountID: r.AccountID, Reference: r.Reference, AmountCents: r.AmountCents}
	tx.MethodType, tx.Status = methodType(r.TokenID), "COMPLETED"
	f.tokens[tx.ID] = r.TokenID
	if r.Recurring != nil && f.take("no_recurring_id") == "" {
		e := r.Recurring
		tx.RecurringChargeID = f.newRecurring(adapters.Recurring{AccountID: r.AccountID, Description: e.Description, AmountCents: e.AmountCents,
			MaxOccurrences: e.MaxOccurrences, MaxAmountCents: e.MaxAmountCents, Schedule: e.Schedule}, r.TokenID, false).ID
	}
	f.txs[tx.ID] = tx
	f.remember("Charge", r.IdempotencyKey, r, tx)
	if lost {
		return adapters.Transaction{}, ErrNetwork
	}
	return tx, nil
}

// Refund refunds cents of a charge.
func (f *LawPay) Refund(_ context.Context, chargeID string, cents int64) (adapters.Transaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.RefundCalls++
	if err := f.refusal("Refund"); err != nil {
		return adapters.Transaction{}, err
	}
	switch f.take("refund_fail", "network") {
	case "refund_fail":
		return adapters.Transaction{}, &adapters.LawPayError{Message: "The refund could not be processed.", Code: "refund_failed", HTTPStatus: http.StatusUnprocessableEntity}
	case "network":
		return adapters.Transaction{}, ErrNetwork
	}
	ch, ok := f.txs[chargeID]
	if !ok {
		return adapters.Transaction{}, &adapters.LawPayError{Message: "Not found", Code: "not_found", HTTPStatus: http.StatusNotFound}
	}
	tx := adapters.Transaction{ID: f.id("rf"), Type: "REFUND", Status: "COMPLETED", AccountID: ch.AccountID, ChargeID: chargeID,
		MethodType: ch.MethodType, AmountCents: cents}
	f.txs[tx.ID] = tx
	ch.RefundedCents += cents
	f.txs[chargeID] = ch
	return tx, nil
}

// Void cancels a charge before it settles, as staff do in LawPay's console the same day.
func (f *LawPay) Void(chargeID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tx := f.txs[chargeID]
	tx.Status = "VOIDED"
	f.txs[chargeID] = tx
}

// SetAccounts sets the accounts LawPay lists for the firm.
func (f *LawPay) SetAccounts(accounts ...adapters.Account) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.accounts = accounts
}

// Accounts lists the firm's accounts: SetAccounts', or the synthetic ones the tests use.
func (f *LawPay) Accounts(context.Context) ([]adapters.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.AccountCalls++
	if err := f.refusal("Accounts"); err != nil {
		return nil, err
	}
	if f.accounts != nil {
		return f.accounts, nil
	}
	return []adapters.Account{{ID: "op", Name: "Operating"}, {ID: "synthetic-op", Name: "Operating"}, {ID: "synthetic-operating", Name: "Operating"},
		{ID: "tr", Name: "Trust", Trust: true}, {ID: "synthetic-trust", Name: "Trust", Trust: true}}, nil
}

// Transaction reads one transaction; an unknown id is LawPay's 404.
func (f *LawPay) Transaction(_ context.Context, id string) (adapters.Transaction, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ReadCalls++
	if err := f.refusal("Transaction"); err != nil {
		return adapters.Transaction{}, err
	}
	switch f.take("read_network", "read_404") {
	case "read_network":
		return adapters.Transaction{}, ErrNetwork
	case "read_404":
		return adapters.Transaction{}, &adapters.LawPayError{Message: "Not found", Code: "not_found", HTTPStatus: http.StatusNotFound}
	}
	tx, ok := f.txs[id]
	if !ok {
		return adapters.Transaction{}, &adapters.LawPayError{Message: "Not found", Code: "not_found", HTTPStatus: http.StatusNotFound}
	}
	return tx, nil
}

// Calls returns the number of adapter calls of every kind so far.
func (f *LawPay) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.ChargeCalls + f.RefundCalls + f.ReadCalls
	for _, c := range f.RecurringCalls {
		n += c
	}
	return n
}
