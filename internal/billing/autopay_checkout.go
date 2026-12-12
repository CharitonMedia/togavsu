package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The first payment of an autopay on a processor module (batch 3 PRD 5.7 and 5.8,
// payment.plans.v1). The client ticks the autopay box on the pay page; the core stores the
// processor initialization, queues its grant to the module and then calls
// start_autopay_payment, which opens the module's own page for this one trust deposit. The
// browser is sent to that page's address at once. The payer enters the card or bank
// account only there; the module charges it and records the payment under its grant with
// its charge id as reference_number, and autopayFromProcessor then turns autopay on with
// that charge as the source. The address is never stored, logged or audited.

// opStartAutopay is the payment.plans.v1 operation that opens the module's page.
const opStartAutopay = "start_autopay_payment"

// ProcessorCheckout is the core's start_autopay_payment call for one processor
// initialization, as stored on it: its request_id, what came of it and the module's
// session id. It never holds the module page's address.
type ProcessorCheckout struct {
	RequestID string `json:"request_id"`
	// Status is waiting until the call is sent, then answered, refused or no_answer.
	Status    string `json:"status"`
	SessionID string `json:"session_id,omitempty"`
}

// What came of a start_autopay_payment call.
const (
	checkoutWaiting   = "waiting"
	checkoutAnswered  = "answered"
	checkoutReopening = "reopening"
	checkoutRefused   = "refused"
	checkoutNoAnswer  = "no_answer"
)

// processorDenied is a processor initialization's status once its grant can't be used.
const processorDenied = "denied"

// checkoutOpened reports whether row's grant may record a payment as far as its checkout
// goes: always without one, and with one only once the module answered start_autopay_payment
// and the core sent the browser to its page. A grant whose call is still waiting (or whose
// core stopped before it could deny it) records nothing.
func checkoutOpened(row ProcessorInit) bool {
	return row.Checkout == nil || row.Checkout.Status == checkoutAnswered || row.Checkout.Status == checkoutReopening
}

// lockProcessorInit locks initialization id's row in t, in Postgres, until t ends.
// CreateProcessorPayment and UpdateProcessorPaymentStatus take it before they read the
// grant's payment, and a checkout denial's write to the row waits on it too, so those
// writes are ordered across every core process on the database, not only by Service.mu
// within one.
func (s *Service) lockProcessorInit(t *txn, id domain.ID) error {
	pg, ok := s.d.Store.(*Postgres)
	if !ok {
		return nil
	}
	var locked string
	return audit.Conn(t.ctx, pg.pool).QueryRowContext(t.ctx, `SELECT id FROM billing_records WHERE kind=$1 AND id=$2 FOR UPDATE`, kindProcessorInit, string(id)).Scan(&locked)
}

// lockedCheckoutOpen reads initialization id again in t, locked against a denial being
// written at the same time, and refuses when its checkout isn't open or it was revoked.
func (s *Service) lockedCheckoutOpen(t *txn, id domain.ID) error {
	if err := s.lockProcessorInit(t, id); err != nil {
		return err
	}
	var row ProcessorInit
	if err := s.d.Store.Get(t.ctx, kindProcessorInit, string(id), &row); err != nil {
		return err
	}
	if row.Revoked || row.Status != "authorized" || !checkoutOpened(row) {
		return domain.Forbidden("the processor authorization is missing, invalid, expired, or revoked")
	}
	return nil
}

// lockCheckoutAttempt excludes live checkout calls without locking the initialization
// row during provider I/O. A crashed process releases its database transaction and
// the next replay can resume the durable request ID. Payment callbacks remain free
// to take their own row locks while the provider is answering.
func (s *Service) lockCheckoutAttempt(ctx context.Context, id domain.ID) (func(), error) {
	if pg, ok := s.d.Store.(*Postgres); ok {
		tx, err := pg.pool.BeginTx(context.WithoutCancel(ctx), nil)
		if err != nil {
			return nil, err
		}
		var acquired bool
		err = tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, "autopay-checkout:"+string(id)).Scan(&acquired)
		if err != nil || !acquired {
			_ = tx.Rollback()
			if err != nil {
				return nil, err
			}
			return nil, errCheckoutInFlight()
		}
		return func() { _ = tx.Rollback() }, nil
	}
	if _, busy := s.checkoutActive.LoadOrStore(id, true); busy {
		return nil, errCheckoutInFlight()
	}
	return func() { s.checkoutActive.Delete(id) }, nil
}

// autopayReturnURL is the core page the module sends the client's browser back to.
func (s *Service) autopayReturnURL(ctx context.Context) (string, error) {
	link := ""
	if s.plans.PayReturnURL != nil {
		link = s.plans.PayReturnURL(ctx)
	}
	if !strings.HasPrefix(link, "https://") {
		return "", domain.Conflict("Togavsu needs the firm's web address to send the client to the payment module and back. An admin can set it up first. No charge was made.")
	}
	return link, nil
}

// checkoutError follows a committed first-checkout denial. The structured flag
// lets the browser discard the key only when the earlier grant cannot be used.
func checkoutError(name, code string) error {
	if code == "" {
		return &PaymentError{Message: name + " didn't answer, so its payment page couldn't open. Nothing was charged. Try again in a few minutes.", Code: "module_unavailable", HTTPStatus: http.StatusBadGateway, Details: map[string]any{"checkout_denied": true}}
	}
	return &PaymentError{Message: name + " couldn't open its payment page (" + code + "). Nothing was charged. Please contact the firm.", Code: "module_refused", HTTPStatus: http.StatusBadGateway, Details: map[string]any{"checkout_denied": true}}
}

// startAutopayCheckout calls start_autopay_payment for row on its module and returns row
// with the module page's address in AuthorizationURL, for the browser alone. When the
// module can't be reached, gives no answer the core can read, or refuses, the
// initialization is denied, so its grant can never record a payment the client didn't
// start, and the client gets a plain error with no address.
func (s *Service) startAutopayCheckout(ctx context.Context, p domain.Principal, row ProcessorInit, back string) (ProcessorInit, error) {
	// The call's record and its audit row stay even when a caller's transaction rolls back.
	ctx = audit.Detach(context.WithoutCancel(ctx))
	name := s.autopayProcessorName(ctx, row.ProcessorModuleID)
	input := map[string]any{"initialization_id": row.ID, "payment_id": row.PaymentID, "matter_id": row.MatterID, "contact_id": row.ContactID,
		"amount_cents": int64(row.AmountCents), "destination": row.Destination, "trust_account_id": row.TrustAccountID, "return_url": back}
	call := autopayCall{RequestID: row.Checkout.RequestID, Module: row.ProcessorModuleID, Operation: opStartAutopay}
	raw, code, err := s.sendAutopayCall(ctx, call, input, func(raw json.RawMessage) bool {
		_, bad := readSession(name, raw)
		return bad == nil
	})
	if row.Checkout.Status == checkoutReopening {
		return s.finishReopen(ctx, p, row, name, raw, code, err)
	}
	switch {
	case err != nil:
		// No answer the core could read, or the module lost its setup since the check.
		if derr := s.denyCheckout(ctx, p, row, checkoutNoAnswer); derr != nil {
			return ProcessorInit{}, derr
		}
		return ProcessorInit{}, checkoutError(name, "")
	case code != "":
		logPlan("autopay checkout %s: %s refused start_autopay_payment: %s", row.ID, name, code)
		if derr := s.denyCheckout(ctx, p, row, checkoutRefused); derr != nil {
			return ProcessorInit{}, derr
		}
		return ProcessorInit{}, checkoutError(name, code)
	}
	session, err := readSession(name, raw)
	if err != nil {
		return ProcessorInit{}, err
	}
	before := row
	row.Checkout = &ProcessorCheckout{RequestID: before.Checkout.RequestID, Status: checkoutAnswered, SessionID: session.SessionID}
	if err := s.write(ctx, p, func(t *txn) error {
		if err := s.lockProcessorInit(t, row.ID); err != nil {
			return err
		}
		var cur ProcessorInit
		if err := s.d.Store.Get(t.ctx, kindProcessorInit, string(row.ID), &cur); err != nil {
			return err
		}
		if cur.Revoked || cur.Status != "authorized" || !s.now().Before(cur.ExpiresAt) || cur.Checkout == nil || cur.Checkout.Status != checkoutWaiting || cur.Checkout.RequestID != before.Checkout.RequestID {
			return errCheckoutClosed()
		}
		if paid, err := s.checkoutPaymentIn(t, cur.PaymentID); err != nil {
			return err
		} else if paid {
			return errCheckoutPaid()
		}
		cur.Checkout = row.Checkout
		row = cur
		if err := t.put(kindProcessorInit, row.ID, row); err != nil {
			return err
		}
		t.audit("processor_initialization", row.ID, "checkout", checkoutWaiting, checkoutAnswered, opStartAutopay)
		return nil
	}); err != nil {
		return ProcessorInit{}, err
	}
	row.AuthorizationURL = session.AuthorizationURL
	return row, nil
}

// reauthorizeCheckout checks the caller of a replay against initialization row as the
// first submission was checked (InitiateProcessorPayment and checkAutopayInput): only the
// client, in their own portal session, with the bound matter still shared with them and
// inside any wall around it, linked to the bound contact, and that contact still a party.
// A client taken off the matter or walled out since gets the same answer a new submission
// would, and no page opens.
func (s *Service) reauthorizeCheckout(ctx context.Context, p domain.Principal, row ProcessorInit) error {
	if !ClientOnly(p) || p.SessionID.IsZero() || !p.TokenID.IsZero() || p.ModuleID != "" {
		return domain.Forbidden("Only the client can turn on autopay, from the pay page in their portal. No charge was made.")
	}
	return s.clientPaymentAccess(ctx, p, row.MatterID, row.ContactID)
}

// errCheckoutInFlight answers a replay that comes while the first submission with its
// Idempotency-Key is still waiting for the module to open its page.
func errCheckoutInFlight() error {
	return domain.Conflict("The first submission with this Idempotency-Key is still opening the payment page. Nothing was charged. Try again in a moment.")
}

// autopayReopenChecked runs in ReopenAutopayCheckout after its first reads and before the
// transaction that locks the initialization and changes its checkout, so a test can have
// the module record a payment at that point. Tests set it with OnAutopayReopenForTest.
var autopayReopenChecked atomic.Pointer[func(domain.ID)]

// OnAutopayReopenForTest sets (or, with nil, clears) a func that each Idempotency-Key
// replay of an autopay checkout runs after it checks the caller and before it locks the
// initialization.
func OnAutopayReopenForTest(f func(initialization domain.ID)) {
	if f == nil {
		autopayReopenChecked.Store(nil)
		return
	}
	autopayReopenChecked.Store(&f)
}

// errCheckoutPaid answers a replay once the initialization's payment is recorded, pending
// or completed: there is no page left to open.
func errCheckoutPaid() error {
	return domain.Conflict("This payment was already made. Check your client portal before you pay again.")
}

// errCheckoutClosed answers a replay of a checkout that was denied, revoked or expired.
func errCheckoutClosed() error {
	return domain.Conflict("This payment page is closed, and nothing was charged on it. Start the payment again.")
}

// checkoutPaymentIn reports whether payment id is recorded, read in t. Under the
// initialization's row lock it sees every payment a processor callback committed first.
func (s *Service) checkoutPaymentIn(t *txn, id domain.ID) (bool, error) {
	var prior Payment
	err := s.d.Store.Get(t.ctx, kindPayment, string(id), &prior)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return false, err
}

// ReopenAutopayCheckout opens the module's page again for initialization id, for an
// Idempotency-Key replay of the submission that made it: the key stays bound to that one
// initialization and its one payment, and only the page's address, which is never stored,
// is fresh. The module ends the session it opened before. The caller is checked again
// first, walls included. Once the payment is recorded, pending or completed, or the
// initialization was denied, there is no page to open and the answer says so; while the
// first submission's call to the module still waits, the answer is a conflict and no
// second call goes out.
//
// The payment check and the change to the checkout happen in one transaction under the
// initialization's row lock, the lock CreateProcessorPayment and
// UpdateProcessorPaymentStatus take before they record or move the payment. A callback
// that commits first is seen here and the replay opens nothing. One that comes after waits
// for the lock, then may record the payment under the earlier grant while replacement
// is in progress. A replacement response is never sent to the browser after that payment.
func (s *Service) ReopenAutopayCheckout(ctx context.Context, p domain.Principal, id domain.ID) (ProcessorInit, error) {
	var row ProcessorInit
	if err := s.d.Store.Get(ctx, kindProcessorInit, string(id), &row); err != nil || row.Checkout == nil || row.AuthorizedBy != p.UserID {
		return ProcessorInit{}, domain.NotFound("processor_initialization")
	}
	if err := s.reauthorizeCheckout(ctx, p, row); err != nil {
		return ProcessorInit{}, err
	}
	back, backErr := s.autopayReturnURL(ctx)
	request, err := s.d.NewID()
	if err != nil {
		return ProcessorInit{}, err
	}
	if f := autopayReopenChecked.Load(); f != nil {
		(*f)(row.ID)
	}
	release, err := s.lockCheckoutAttempt(ctx, row.ID)
	if err != nil {
		return ProcessorInit{}, err
	}
	defer release()
	if err := s.write(audit.Detach(context.WithoutCancel(ctx)), p, func(t *txn) error {
		if err := s.lockProcessorInit(t, row.ID); err != nil {
			return err
		}
		var cur ProcessorInit
		if err := s.d.Store.Get(t.ctx, kindProcessorInit, string(row.ID), &cur); err != nil {
			return err
		}
		if cur.Checkout == nil {
			return domain.NotFound("processor_initialization")
		}
		if paid, err := s.checkoutPaymentIn(t, cur.PaymentID); err != nil {
			return err
		} else if paid {
			return errCheckoutPaid()
		}
		open := !cur.Revoked && cur.Status == "authorized" && s.now().Before(cur.ExpiresAt)
		if open && (cur.Checkout.Status == checkoutWaiting || cur.Checkout.Status == checkoutReopening) {
			if backErr != nil {
				return backErr
			}
			// No live attempt holds the advisory lock. Retry the interrupted call
			// with its original request ID, not a fresh provider session.
			row = cur
			return nil
		}
		if cur.Status == processorDenied && cur.Revoked && (cur.Checkout.Status == checkoutRefused || cur.Checkout.Status == checkoutNoAnswer) {
			// Only a durably denied first checkout is safe to replace with a fresh key.
			return &PaymentError{Message: "The previous payment page was denied and nothing was charged. Try again.", Code: "checkout_denied", HTTPStatus: http.StatusConflict}
		}
		if !open || cur.Checkout.Status != checkoutAnswered {
			return errCheckoutClosed()
		}
		if backErr != nil {
			return backErr
		}
		// The earlier page may still collect until the module confirms replacement.
		cur.Checkout = &ProcessorCheckout{RequestID: string(request), Status: checkoutReopening, SessionID: cur.Checkout.SessionID}
		if err := t.put(kindProcessorInit, cur.ID, cur); err != nil {
			return err
		}
		t.audit("processor_initialization", cur.ID, "checkout", checkoutAnswered, checkoutReopening, opStartAutopay+" again")
		row = cur
		return nil
	}); err != nil {
		return ProcessorInit{}, err
	}
	return s.startAutopayCheckout(ctx, p, row, back)
}

// finishReopen leaves the earlier grant usable for an already-started payment, even
// if opening the replacement failed. Never overwrite a payment callback's row.
func (s *Service) finishReopen(ctx context.Context, p domain.Principal, row ProcessorInit, name string, raw json.RawMessage, code string, callErr error) (ProcessorInit, error) {
	var session struct{ SessionID, AuthorizationURL string }
	if callErr == nil && code == "" {
		opened, err := readSession(name, raw)
		if err != nil {
			callErr = err
		} else {
			session.SessionID, session.AuthorizationURL = opened.SessionID, opened.AuthorizationURL
		}
	}
	var paid bool
	if err := s.write(ctx, p, func(t *txn) error {
		if err := s.lockProcessorInit(t, row.ID); err != nil {
			return err
		}
		var cur ProcessorInit
		if err := s.d.Store.Get(t.ctx, kindProcessorInit, string(row.ID), &cur); err != nil {
			return err
		}
		if cur.Checkout == nil || cur.Checkout.Status != checkoutReopening || cur.Checkout.RequestID != row.Checkout.RequestID {
			return domain.Conflict("Payment page changed. Check your portal before paying again.")
		}
		var err error
		paid, err = s.checkoutPaymentIn(t, cur.PaymentID)
		if err != nil {
			return err
		}
		cur.Checkout.Status = checkoutAnswered
		if callErr == nil && code == "" {
			cur.Checkout.SessionID = session.SessionID
		}
		if err := t.put(kindProcessorInit, cur.ID, cur); err != nil {
			return err
		}
		t.audit("processor_initialization", cur.ID, "checkout", checkoutReopening, checkoutAnswered, opStartAutopay+" again")
		row = cur
		return nil
	}); err != nil {
		return ProcessorInit{}, err
	}
	if paid {
		return ProcessorInit{}, errCheckoutPaid()
	}
	if callErr != nil || code != "" {
		return ProcessorInit{}, &PaymentError{Message: name + " could not confirm the replacement payment page. The earlier payment may still be processed. Check your portal or contact the firm before paying again.", Code: "module_unavailable", HTTPStatus: http.StatusBadGateway}
	}
	if row.Revoked || row.Status != "authorized" || !s.now().Before(row.ExpiresAt) {
		return ProcessorInit{}, domain.Conflict("The payment page is no longer authorized. Check your portal before paying again.")
	}
	row.AuthorizationURL = session.AuthorizationURL
	return row, nil
}

// denyCheckout denies an initialization whose module page never opened for the client.
// It locks the initialization first, as the processor callbacks do, and reads it again:
// once a payment is recorded under its grant the grant stays, since a pending payment
// still needs it to move, and the answer says the payment was made.
func (s *Service) denyCheckout(ctx context.Context, p domain.Principal, row ProcessorInit, outcome string) error {
	return s.write(ctx, p, func(t *txn) error {
		switch err := s.lockProcessorInit(t, row.ID); {
		case errors.Is(err, sql.ErrNoRows):
			// Not committed where this transaction can see it: no callback can have used it.
		case err != nil:
			return err
		default:
			if err := s.d.Store.Get(t.ctx, kindProcessorInit, string(row.ID), &row); err != nil {
				return err
			}
			if paid, err := s.checkoutPaymentIn(t, row.PaymentID); err != nil {
				return err
			} else if paid {
				return errCheckoutPaid()
			}
		}
		before := row.Status
		row.Revoked, row.Status = true, processorDenied
		request := ""
		if row.Checkout != nil {
			request = row.Checkout.RequestID
		}
		row.Checkout = &ProcessorCheckout{RequestID: request, Status: outcome}
		if err := t.put(kindProcessorInit, row.ID, row); err != nil {
			return err
		}
		t.audit("processor_initialization", row.ID, "status", before, processorDenied, opStartAutopay+" "+outcome)
		return nil
	})
}
