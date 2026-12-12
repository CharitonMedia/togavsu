package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Invoice autopay through a processor module (batch 3 PRD 5.8, payment.plans.v1). A
// client who pays in the portal through the selected processor module, with the autopay
// box ticked, gives the autopay its source: the module's own charge id, which the module
// sent as the payment's reference_number. The core records that module on the autopay and
// on each charge it schedules, and every later call and event for them goes to it,
// whatever payments.processor says later. Each call's request_id, input and the state it
// was made for are stored before it is sent, so a call that got no answer is sent again
// with the same request_id and the same input and the module never schedules twice. A
// waiting call is sent again only while that state holds (see scheduleCallState and cancelCallState); once it
// changes the call is abandoned and the next call gets a new request_id, so an answer
// the module gave for an earlier state is never replayed for a new intent.

// What a scheduled module charge needs staff to check (invoice_autopay_charges.attention).
const (
	// attentionCancelNotFound: the module didn't know the charge when asked to cancel it.
	attentionCancelNotFound = "cancel_not_found"
	// attentionCancelUnknown: the charge was running when the cancel came, and the module
	// couldn't say whether it charged.
	attentionCancelUnknown = "cancel_unknown"
	// attentionSetAside: the module reported a charge paid or failed that the core doesn't
	// hold as scheduled for the autopay; it was set aside (setAsideCharge).
	attentionSetAside = "set_aside"
	// attentionScheduleUnknown: a schedule call's outcome is unknown, so the processor may
	// hold a charge Togavsu never recorded (holdUnknownIn). The invoice gets no new
	// schedule until staff mark it checked with the processor's outcome, and none after
	// that unless the processor confirmed the charge won't run.
	attentionScheduleUnknown = "schedule_unknown"
	// attentionMismatch: the module reported an occurrence for a charge the core holds, but
	// with an amount or due date other than the stored schedule's, so it didn't count as
	// that scheduled payment; it was set aside (setAsideCharge).
	attentionMismatch = "occurrence_mismatch"
	// attentionConflict: the module reported a transaction already deposited on another
	// matter, or already held by another autopay charge on this matter, so nothing was
	// recorded for it again; it was set aside (setAsideCharge).
	attentionConflict = "transaction_conflict"
	// attentionAmountUnknown: LawPay reported the charge paid with no amount, or an amount
	// of zero or less, so nothing was posted for it (flagUnknownAmount). The charge stays
	// held and is read again until LawPay reports a positive amount.
	attentionAmountUnknown = "amount_unknown"
)

// The payment.plans.v1 operations autopay uses.
const (
	opScheduleInvoice = "schedule_invoice"
	opCancelScheduled = "cancel_scheduled"
)

// scheduleCallState is the state a schedule_invoice call is made for: its autopay's status
// and source charge. The contract allows schedule_invoice only for an active autopay, so a
// call that got no answer is never sent again once its autopay is turned off or replaced.
func scheduleCallState(a InvoiceAutopay) string { return a.Status + "/" + a.SourceChargeID }

// cancelCallState is the state a cancel_scheduled call is made for: the charge's status
// and scheduled id. A call that got no answer is sent again only while the charge is
// still scheduled with that id.
func cancelCallState(c AutopayCharge) string { return c.Status + "/" + c.ScheduledID }

// retireAutopayCalls marks abandoned the invoice's waiting calls whose state changed: a
// schedule_invoice whose autopay is no longer active with the same source, and a
// cancel_scheduled whose charge is no longer scheduled with the same id. It reports
// whether a schedule_invoice was abandoned. The module may still have scheduled that charge,
// so each abandoned schedule_invoice leaves a schedule_unknown charge (holdUnknownIn),
// saved in the same transaction, and the invoice gets no new schedule, with this module
// or any other processor, until staff check it with the module. A LawPay schedule call is
// never abandoned: LawPay pushes nothing about a charge Togavsu didn't record, so asking again
// with the same idempotency key is the only way to learn whether it holds one
// (finishLawPaySchedule).
func (s *Service) retireAutopayCalls(ctx context.Context, invoice domain.ID) (bool, error) {
	return s.retireCalls(ctx, invoice, "")
}

// retireCalls is retireAutopayCalls for the invoice's calls, or, when request isn't
// empty, for that one call alone.
func (s *Service) retireCalls(ctx context.Context, invoice domain.ID, request string) (bool, error) {
	ctx = audit.Detach(ctx)
	// Most syncs find nothing to retire, so they take no billing write.
	var stale bool
	if err := s.apConn(ctx).QueryRowContext(ctx, `SELECT EXISTS (`+staleScheduleCalls+`) OR EXISTS (`+staleCancelCalls+`)`, invoice, BuiltinLawPay, request).Scan(&stale); err != nil || !stale {
		return false, err
	}
	// Each abandoned schedule_invoice and its schedule_unknown hold commit together, so a
	// crash between them never leaves the call abandoned with nothing holding the invoice.
	var held []heldSchedule
	abandoned := false
	err := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		held, abandoned = nil, false
		rows, err := s.apConn(t.ctx).QueryContext(t.ctx, `UPDATE invoice_autopay_module_calls c SET status = 'abandoned', updated_at = $2
FROM invoice_autopay a WHERE c.invoice_id = $1 AND c.status = 'waiting' AND c.operation = 'schedule_invoice' AND a.id = c.autopay_id
 AND c.module_id <> $3 AND a.status || '/' || a.source_charge_id <> c.call_state AND ($4 = '' OR c.request_id = $4)
 RETURNING c.request_id, c.module_id, c.operation, c.autopay_id, c.invoice_id, c.charge_id, c.amount_cents, COALESCE(to_char(c.scheduled_for, 'YYYY-MM-DD'), ''), c.call_state`,
			invoice, s.now(), BuiltinLawPay, request)
		if err != nil {
			return err
		}
		var gone []autopayCall
		for rows.Next() {
			var c autopayCall
			var amount int64
			if err := rows.Scan(&c.RequestID, &c.Module, &c.Operation, &c.AutopayID, &c.InvoiceID, &c.ChargeID, &amount, &c.ScheduledFor, &c.State); err != nil {
				rows.Close()
				return err
			}
			c.AmountCents = domain.Cents(amount)
			gone = append(gone, c)
		}
		if err := firstErr(rows.Err(), rows.Close()); err != nil {
			return err
		}
		abandoned = len(gone) > 0
		for _, c := range gone {
			h, err := s.holdUnknownIn(t, c)
			if err != nil {
				return err
			}
			if h != nil {
				held = append(held, *h)
			}
		}
		_, err = s.apConn(t.ctx).ExecContext(t.ctx, `UPDATE invoice_autopay_module_calls c SET status = 'abandoned', updated_at = $2
FROM invoice_autopay_charges ch WHERE c.invoice_id = $1 AND c.status = 'waiting' AND c.operation = 'cancel_scheduled' AND ch.id = c.charge_id
 AND ch.status || '/' || ch.scheduled_id <> c.call_state AND ($3 = '' OR c.request_id = $3)`, invoice, s.now(), request)
		return err
	})
	if err != nil {
		return false, err
	}
	for _, h := range held {
		s.unknownScheduleEmail(ctx, h)
	}
	if abandoned {
		logPlan("autopay: invoice %s: a schedule_invoice call that got no answer was for an autopay that is no longer active; it won't be sent again, and the invoice waits for staff to check it", invoice)
	}
	return abandoned, nil
}

// The invoice's ($1) waiting calls that retireAutopayCalls abandons: a module's
// schedule_invoice whose autopay is no longer active with the same source (a LawPay one,
// $2, is never abandoned), and a cancel_scheduled whose charge is no longer scheduled with
// the same id. A request id in $3 narrows them to that call.
const (
	staleScheduleCalls = `SELECT 1 FROM invoice_autopay_module_calls c JOIN invoice_autopay a ON a.id = c.autopay_id
 WHERE c.invoice_id = $1 AND c.status = 'waiting' AND c.operation = 'schedule_invoice' AND c.module_id <> $2
 AND a.status || '/' || a.source_charge_id <> c.call_state AND ($3 = '' OR c.request_id = $3)`
	staleCancelCalls = `SELECT 1 FROM invoice_autopay_module_calls c JOIN invoice_autopay_charges ch ON ch.id = c.charge_id
 WHERE c.invoice_id = $1 AND c.status = 'waiting' AND c.operation = 'cancel_scheduled' AND ch.status || '/' || ch.scheduled_id <> c.call_state
 AND ($3 = '' OR c.request_id = $3)`
)

// autopayFromProcessor turns on the autopay a client asked for with a processor payment,
// once the module records that payment completed with its own charge id as the
// reference_number. It runs once per payment; a failure leaves the payment as it is and
// is logged for the firm. A checkout set aside because its client lost access before the
// payment was recorded (setAsideCheckoutIn) never turns autopay on. The client is checked
// again first (autopayClientAccess): a client walled out or taken off the matter after the
// payment was recorded gets no autopay, though the payment is kept.
//
// Two core processes on one database can each take a callback for the same payment. The
// read below only spares a callback that comes after the autopay was saved the checks
// that follow. What makes it once is the unique index invoice_autopay_source_payment
// (migration 2246): the insert in turnOnAutopay's transaction fails for a payment that
// already gave an autopay, active or stopped, so the whole transaction rolls back and the
// later callback neither replaces that autopay nor brings back one that was stopped.
func (s *Service) autopayFromProcessor(ctx context.Context, grant ProcessorInit, pay Payment) {
	if grant.Autopay == nil || grant.SetAsideAt != nil || !s.autopayOn() || pay.Status != PayCompleted || pay.ReferenceNumber == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if done, err := s.autopayFromPayment(ctx, pay.ID); err != nil || done {
		if err != nil {
			logPlan("autopay from payment %s: %v", pay.ID, err)
		}
		return
	}
	fail := func(why string) {
		s.logPaymentError(ctx, grant.MatterID, "PAY-AUTOPAY-SAVE", "Autopay could not be saved after "+s.autopayProcessorName(ctx, grant.ProcessorModuleID)+" charge "+pay.ReferenceNumber+": "+why)
	}
	if !s.autopayOfferFor(ctx, grant.ProcessorModuleID).Offered {
		fail("autopay is no longer offered with this payment module")
		return
	}
	if err := s.autopayClientAccess(ctx, grant); err != nil {
		fail("the client who asked for it can no longer pay on this matter")
		return
	}
	capCents := grant.Autopay.CapCents
	ask := autopayAsk{On: true, CapCents: &capCents, Text: grant.Autopay.AuthorizationText, IP: grant.Autopay.AuthorizedIP, AuthorizedAt: grant.CreatedAt}
	if _, err := s.turnOnAutopay(ctx, grant.Autopay.ClientUserID, ask, grant.ContactID, grant.MatterID,
		autopaySource{Processor: grant.ProcessorModuleID, ChargeID: pay.ReferenceNumber, PaymentID: pay.ID}); err != nil {
		// Another callback for this payment saved its autopay first; this one rolled back
		// and changed nothing.
		if done, _ := s.autopayFromPayment(ctx, pay.ID); done {
			logPlan("autopay from payment %s: another callback already turned it on; this one changed nothing", pay.ID)
			return
		}
		fail(err.Error())
	}
}

// processorAutopayAllowed reports whether a payment under grant may turn on the autopay
// its client asked for: the checks autopayFromProcessor makes, read before the payment's
// write so they hold no billing lock. The write then saves the autopay with the payment
// (autopayFromProcessorIn).
func (s *Service) processorAutopayAllowed(ctx context.Context, grant ProcessorInit) bool {
	return grant.Autopay != nil && grant.SetAsideAt == nil && s.autopayOn() &&
		s.autopayOfferFor(ctx, grant.ProcessorModuleID).Offered && s.autopayClientAccess(ctx, grant) == nil
}

// autopayFromProcessorIn saves, in the transaction t that records pay as completed, the
// autopay the client asked for with grant, so the client's consent commits with the payment
// and a crash after that commit can't lose it. A save that fails rolls back alone and the
// payment still commits; autopayFromProcessor then tries again after the commit and logs
// it for the firm. The error it returns leaves t unusable.
func (s *Service) autopayFromProcessorIn(t *txn, grant ProcessorInit, pay Payment) error {
	if pay.Status != PayCompleted || pay.ReferenceNumber == "" {
		return nil
	}
	capCents := grant.Autopay.CapCents
	ask := autopayAsk{On: true, CapCents: &capCents, Text: grant.Autopay.AuthorizationText, IP: grant.Autopay.AuthorizedIP, AuthorizedAt: grant.CreatedAt}
	_, failed, err := s.enrollWithPayment(t, grant.Autopay.ClientUserID, ask, grant.ContactID, grant.MatterID,
		autopaySource{Processor: grant.ProcessorModuleID, ChargeID: pay.ReferenceNumber, PaymentID: pay.ID})
	if failed != nil {
		logPlan("autopay from payment %s: not saved with the payment; trying again after it commits: %v", pay.ID, failed)
	}
	return err
}

// autopayFromPayment reports whether payment already gave an autopay, active or stopped.
func (s *Service) autopayFromPayment(ctx context.Context, payment domain.ID) (bool, error) {
	var done bool
	err := s.apConn(ctx).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM invoice_autopay WHERE source_payment_id = $1)`, payment).Scan(&done)
	return done, err
}

// autopayClientAccess checks the client who ticked the autopay box as a new pay page
// submission would be checked (clientPaymentAccess): still an active client, the matter
// still shared with them and inside any wall around it, and still linked to the bound
// contact, a party on the matter.
func (s *Service) autopayClientAccess(ctx context.Context, grant ProcessorInit) error {
	denied := domain.Forbidden("the client can no longer pay on this matter")
	user, err := s.d.Practice.User(ctx, grant.Autopay.ClientUserID)
	if err != nil || !user.Active {
		return denied
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return denied
	}
	p := domain.Principal{UserID: user.ID, Roles: roles, Source: domain.SourceModule, ModuleID: grant.ProcessorModuleID}
	if !ClientOnly(p) {
		return denied
	}
	return s.clientPaymentAccess(ctx, p, grant.MatterID, grant.ContactID)
}

// errAutopayAlreadyCharged is cancel_scheduled's already_charged: nothing was cancelled and
// the module's occurrence event records the payment.
var errAutopayAlreadyCharged = errors.New("billing: the scheduled autopay charge already ran")

// autopayProcessorReady reports whether processor can take autopay calls now: built-in
// LawPay always can; a processor module only while it has its payment.plans.v1 setup.
func (s *Service) autopayProcessorReady(ctx context.Context, processor string) bool {
	processor = processorOf(processor)
	if processor == BuiltinLawPay {
		return true
	}
	return s.planModule(ctx, processor).Ready
}

// autopayCheckoutReady reports whether a client can start an autopay with processor on the
// pay page: built-in LawPay takes the card on the pay page itself, and a module only while
// it also provides start_autopay_payment, whose page is the only place the client can
// enter a card or bank account for a module. Plans and autopays already running need only
// the five base operations (autopayProcessorReady).
func (s *Service) autopayCheckoutReady(ctx context.Context, processor string) bool {
	processor = processorOf(processor)
	if processor == BuiltinLawPay {
		return true
	}
	m := s.planModule(ctx, processor)
	return m.Ready && m.Checkout
}

// autopayProcessorName is the processor's name for people.
func (s *Service) autopayProcessorName(ctx context.Context, processor string) string {
	processor = processorOf(processor)
	if processor == BuiltinLawPay {
		return "LawPay"
	}
	return s.planModule(ctx, processor).Name
}

// autopayUnreachable is the plain message for an autopay whose module lost its setup.
func autopayUnreachable(name string) string {
	return "This autopay's payment module, " + name + ", can't be reached. An admin can check it on the Modules tab. Autopay keeps its status and nothing new is scheduled, and the module may still run a charge it already holds."
}

func errAutopayUnreachable(name string) error {
	return &PaymentError{Message: autopayUnreachable(name), Code: "module_unreachable", HTTPStatus: http.StatusConflict}
}

// chargeAttention is what staff need to know about a scheduled charge, in plain words.
func (s *Service) chargeAttention(ctx context.Context, c AutopayCharge) string {
	if c.AttentionCode == attentionScheduleUnknown {
		if processorOf(c.Processor) == BuiltinLawPay {
			return "Togavsu asked LawPay to schedule this charge but got no clear answer before its date, so LawPay may hold or have run it without Togavsu recording it. The invoice gets no new autopay charge until this is checked. Check the scheduled charges in LawPay and record any payment it made. Then mark it as checked and choose what LawPay did: it collected the charge, or it confirmed the charge won't run. Only a charge that won't run lets autopay schedule the invoice again."
		}
		return "Togavsu asked the payment module to schedule this charge and got no answer before the autopay changed, so the module may hold or have run it. Togavsu records it if the module reports it. The invoice gets no new autopay charge until this is checked. Check it with the payment module, then mark it as checked and choose what the module did: it collected the charge, or it confirmed the charge won't run. Only a charge that won't run lets autopay schedule the invoice again."
	}
	if c.AttentionCode == attentionSetAside {
		// A LawPay charge carries set_aside only when LawPay collected a charge scheduled for
		// an autopay that was turned off or replaced (recordChargePaid).
		who, opener := "the payment module", "The payment module"
		if processorOf(c.Processor) == BuiltinLawPay {
			who, opener = "LawPay", "LawPay"
		}
		text := opener + " reported this charge paid or failed, but Togavsu doesn't hold it as scheduled for this autopay: it was cancelled, or scheduled for an autopay that was turned off or replaced. Togavsu recorded any money it charged as a trust deposit on the matter, once, and didn't apply it to the invoice. Check it with " + who + ", then mark it as checked."
		if c.Status == AutopayChargePaid {
			text += " The charge is marked paid, so autopay never charges this invoice again; apply the deposit to the invoice by hand if it belongs there."
		}
		return text
	}
	// ranText is for a flagged module charge marked paid because the module said its
	// schedule already ran while Togavsu holds no money for it (MarkAutopayChargeChecked).
	ranText := " The payment module said this charge's schedule already ran, but Togavsu holds no payment for it, so the charge is marked paid and autopay never charges this invoice again. Check the payment with the payment module and record it by hand if it belongs to this invoice (if the module reports it, Togavsu records it once as a trust deposit set aside on the matter), then mark it as checked."
	aside := func() bool {
		ok, err := s.paidAside(ctx, c.ID)
		return err == nil && ok
	}
	if c.AttentionCode == attentionMismatch {
		text := "The payment module reported this charge with an amount or date that doesn't match the schedule Togavsu holds, so Togavsu didn't count it as the scheduled payment. Togavsu recorded any money it charged as a trust deposit on the matter, once, and didn't apply it to the invoice. The invoice gets no new autopay charge until this is checked. Check it with the payment module and apply the deposit to the invoice if it belongs there, then mark it as checked."
		switch c.Status {
		case AutopayChargeScheduled:
			text += " Togavsu then asks the payment module to cancel the old schedule and finishes the check only once the module confirms it won't run. If the module reported money for this charge, autopay never charges this invoice again; apply the deposit by hand."
		case AutopayChargePaid:
			if !aside() {
				return text + ranText
			}
			text += " The payment module already confirmed the old schedule won't run. It reported money for this charge, so the charge is marked paid and autopay never charges this invoice again; apply the deposit by hand."
		case AutopayChargeCancelled:
			text += " The payment module already confirmed the old schedule won't run and reported no money for it, so the invoice may be scheduled again once this is checked."
		}
		return text
	}
	if c.AttentionCode == attentionAmountUnknown {
		return "LawPay reported this charge paid but didn't say how much it collected (the amount was missing, zero or below zero), so Togavsu didn't mark the charge paid, posted no trust deposit and applied nothing to the invoice. The invoice gets no new autopay charge until this is settled. Togavsu reads the charge again and records it once LawPay reports the amount. Check the transaction in LawPay; if it never reports the amount, record the money by hand and mark the charge as checked. LawPay collected it, so the check marks the charge paid and autopay never charges this invoice again."
	}
	if c.AttentionCode == attentionConflict {
		if processorOf(c.Processor) == BuiltinLawPay {
			// Only a LawPay read that finds the transaction already recorded as a payment
			// that isn't this charge's trust deposit flags a LawPay charge (flagReusedPayment).
			return "LawPay reported this charge paid with a transaction that Togavsu already holds as another LawPay payment, one that isn't this charge's completed trust deposit (it may be pending, failed, reversed, refunded, in the operating account or another trust account, or for another matter, client or amount), so Togavsu didn't mark the charge paid and recorded nothing for it. The invoice gets no new autopay charge until this is checked. Reconcile that payment with LawPay, then mark the charge as checked. LawPay collected it, so the check marks the charge paid and autopay never charges this invoice again; apply the money to the invoice by hand."
		}
		text := "The payment module reported this charge paid with a transaction that Togavsu already recorded, as a trust deposit on another matter, for another autopay charge, as money set aside for this charge, or as another payment that isn't this charge's completed trust deposit in the autopay's trust account, so Togavsu didn't mark the charge paid and recorded nothing more for it here. The invoice gets no new autopay charge until this is checked. Check the transaction with the payment module, then mark it as checked."
		if scheduleMayRun(c) {
			text += " That transaction doesn't show this schedule ran, so Togavsu then asks the payment module to cancel the old schedule and finishes the check only once the module confirms it won't run." +
				" If an earlier report from the module set money aside for this charge as a trust deposit on the matter, the check marks the charge paid and autopay never charges this invoice again; apply the deposit by hand."
		}
		if c.Status == AutopayChargePaid {
			if !aside() {
				return text + ranText
			}
			// A confirmed cancel marks a conflict paid when an earlier event set money aside
			// for it (cancelledFlagged).
			text += " The charge is marked paid, so autopay never charges this invoice again; apply any money set aside for it by hand."
		}
		return text
	}
	// A cancel_not_found or cancel_unknown flag may have replaced an occurrence_mismatch or
	// transaction_conflict flag whose event set money aside for the charge (cancelFlagAside).
	unclear := c.AttentionCode == attentionCancelNotFound || c.AttentionCode == attentionCancelUnknown
	moneyAside := unclear && processorOf(c.Processor) != BuiltinLawPay && aside()
	const asideCancelText = " An earlier report from the payment module set money aside for this charge as a trust deposit on the matter, so Togavsu then asks the payment module to cancel the old schedule, finishes the check only once the module confirms it won't run, and marks the charge paid; autopay never charges this invoice again, so apply the deposit by hand."
	if unclear && c.Status == AutopayChargePaid {
		return "The payment module confirmed a cancel of this charge after an earlier unclear answer. An earlier report from it set money aside for this charge as a trust deposit on the matter, so the charge is marked paid and autopay never charges this invoice again. Apply the deposit to the invoice by hand if it belongs there, then mark it as checked."
	}
	if c.Status != AutopayChargeScheduled {
		return ""
	}
	var parts []string
	if !s.autopayProcessorReady(ctx, c.Processor) {
		parts = append(parts, autopayUnreachable(s.autopayProcessorName(ctx, c.Processor)))
	}
	switch c.AttentionCode {
	case attentionCancelNotFound:
		text := "The payment module didn't know this charge when asked to cancel it. Check it with the payment module, then mark it as checked."
		if moneyAside {
			text += asideCancelText
		}
		parts = append(parts, text)
	case attentionCancelUnknown:
		if processorOf(c.Processor) == BuiltinLawPay {
			parts = append(parts, "LawPay didn't confirm a cancel of this charge, so it may still run. Togavsu records the charge if LawPay reports it paid. Check it in LawPay, then mark it as checked.")
			break
		}
		text := "The payment module couldn't say whether this charge ran when asked to cancel it. Togavsu records the charge if the module reports it. Check it with the payment module, then mark it as checked."
		if moneyAside {
			text += asideCancelText
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, " ")
}

// viewAutopay fills in the processor's name and what staff need to know.
func (s *Service) viewAutopay(ctx context.Context, a InvoiceAutopay) InvoiceAutopay {
	a.Processor = processorOf(a.Processor)
	a.ProcessorName = s.autopayProcessorName(ctx, a.Processor)
	a.Attention = ""
	if a.Status == AutopayActive && !s.autopayProcessorReady(ctx, a.Processor) {
		a.Attention = autopayUnreachable(a.ProcessorName)
	}
	for i := range a.Charges {
		a.Charges[i] = s.viewCharge(ctx, a.Charges[i])
	}
	return a
}

func (s *Service) viewCharge(ctx context.Context, c AutopayCharge) AutopayCharge {
	c.Processor = processorOf(c.Processor)
	c.Attention = s.chargeAttention(ctx, c)
	return c
}

// autopayCall is one stored call to a module, as invoice_autopay_module_calls holds it.
type autopayCall struct {
	RequestID    string
	Module       string
	Operation    string
	AutopayID    domain.ID
	InvoiceID    domain.ID
	ChargeID     domain.ID
	AmountCents  domain.Cents
	ScheduledFor string
	// State is what the call was made for (scheduleCallState or cancelCallState).
	State string
}

const callColumns = `request_id, module_id, operation, autopay_id, invoice_id, charge_id, amount_cents, COALESCE(to_char(scheduled_for, 'YYYY-MM-DD'), ''), call_state`

func (s *Service) waitingCall(ctx context.Context, where string, args ...any) (*autopayCall, error) {
	var c autopayCall
	var amount int64
	err := s.apConn(ctx).QueryRowContext(ctx, `SELECT `+callColumns+` FROM invoice_autopay_module_calls WHERE status = 'waiting' AND `+where, args...).
		Scan(&c.RequestID, &c.Module, &c.Operation, &c.AutopayID, &c.InvoiceID, &c.ChargeID, &amount, &c.ScheduledFor, &c.State)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.AmountCents = domain.Cents(amount)
	return &c, nil
}

func (s *Service) insertCall(ctx context.Context, c *autopayCall) error {
	id, err := domain.NewID()
	if err != nil {
		return err
	}
	c.RequestID = string(id)
	var date any
	if c.ScheduledFor != "" {
		date = c.ScheduledFor
	}
	_, err = s.apConn(ctx).ExecContext(ctx, `INSERT INTO invoice_autopay_module_calls (request_id, module_id, operation, autopay_id, invoice_id, charge_id, amount_cents,
 scheduled_for, status, call_state, created_at, updated_at) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'waiting',$9,$10,$10)`,
		c.RequestID, c.Module, c.Operation, string(c.AutopayID), string(c.InvoiceID), string(c.ChargeID), int64(c.AmountCents), date, c.State, s.now())
	return err
}

// answerCall marks a call answered with what the module said, in ctx's transaction if any.
func (s *Service) answerCall(ctx context.Context, request, outcome string) error {
	_, err := s.apConn(ctx).ExecContext(ctx, `UPDATE invoice_autopay_module_calls SET status = 'answered', outcome = $2, updated_at = $3 WHERE request_id = $1`,
		request, outcome, s.now())
	return err
}

// sendAutopayCall sends a stored call. It returns the module's result, or the error code
// the module answered with, as safeModuleCode reads it: the module's message is never read
// and a code Togavsu doesn't know is "unknown", so neither can carry the module's words
// into a table, a log, an email or an answer (PLN-13). A call that got no answer, or
// answered unavailable, returns an error and stays waiting, so the next try sends the same
// request_id. ok checks a result; one it refuses counts as no answer.
func (s *Service) sendAutopayCall(ctx context.Context, c autopayCall, input any, ok func(json.RawMessage) bool) (json.RawMessage, string, error) {
	name := s.autopayProcessorName(ctx, c.Module)
	if !s.autopayProcessorReady(ctx, c.Module) {
		return nil, "", errAutopayUnreachable(name)
	}
	if s.plans.CallProvider == nil {
		return nil, "", domain.Conflict(PlansNeedProcessor)
	}
	body, err := json.Marshal(map[string]any{"request_id": c.RequestID, "input": input})
	if err != nil {
		return nil, "", err
	}
	status, raw, err := s.plans.CallProvider(ctx, c.Module, c.Operation, body)
	switch {
	case errors.Is(err, ErrModuleUnreachable):
		return nil, "", errAutopayUnreachable(name)
	case err != nil:
		logPlan("autopay %s %s: %v", c.AutopayID, c.Operation, err)
		return nil, "", planCallError(name, "unavailable")
	}
	var answer planAnswer
	if status != http.StatusOK || json.Unmarshal(raw, &answer) != nil || (answer.OK && !ok(answer.Result)) || (!answer.OK && (answer.Error == nil || answer.Error.Code == "")) {
		logPlan("autopay %s %s: unreadable answer, HTTP %d", c.AutopayID, c.Operation, status)
		return nil, "", planCallError(name, "unavailable")
	}
	if !answer.OK {
		if answer.Error.Code == "unavailable" {
			return nil, "", planCallError(name, "unavailable")
		}
		return nil, safeModuleCode(answer.Error.Code), nil
	}
	return answer.Result, "", nil
}

// scheduleCharge asks the autopay's processor to charge the invoice's balance on start
// from the source charge: schedule_invoice on a module, ScheduleFromCharge on LawPay. The
// call is stored as waiting before it is sent, so one that gets no clear answer is sent
// again with the same request_id (and, for LawPay, the idempotency key made from it).
// The call is saved only through claimScheduleCall, so when two core processes decide the
// same invoice at once (an update runs the old and the new core on one database for a
// short time), only one of them asks the processor.
func (s *Service) scheduleCharge(ctx context.Context, ap InvoiceAutopay, inv Invoice, start string) error {
	call := autopayCall{Module: processorOf(ap.Processor), Operation: opScheduleInvoice, AutopayID: ap.ID, InvoiceID: inv.ID, AmountCents: inv.BalanceDueCents,
		ScheduledFor: start, State: scheduleCallState(ap)}
	claimed, err := s.claimScheduleCall(audit.Detach(ctx), &call)
	if err != nil || !claimed {
		return err
	}
	_, err = s.finishScheduleCall(ctx, call)
	return err
}

// claimScheduleCall saves a new schedule_invoice call as waiting, unless the autopay it is
// for is no longer active with the same source, the invoice no longer wants the charge the
// call asks for, or the invoice's scheduling was already decided in Postgres since the
// caller read it: another call for the invoice is waiting, or the invoice has a charge that
// is scheduled, paid or failed, or held as schedule_unknown, occurrence_mismatch or
// transaction_conflict until staff check it. autopayMu only orders the syncs of one
// process; this claim orders those of every process on the database.
//
// The claim first takes the autopay's row lock (SELECT ... FOR UPDATE) and reads its
// status and source there. StopAutopay takes the same row lock in the transaction that
// marks the autopay stopped, and only marks it stopped when no schedule_invoice call for
// it is waiting (claimed, or sent with no answer yet) and no charge it hasn't already
// dealt with is scheduled. So a claim either commits its waiting call before the stop
// looks, and the stop sends that call again and cancels the charge it made, or it waits
// for the stop to commit, finds the autopay stopped and asks the processor for nothing.
//
// It then takes the invoice's own row lock (lockInvoice), the lock every invoice write
// takes before it changes the invoice, and reads the invoice again there. The call was
// sized from a read made before the claim, and a write on another core (a payment, a
// credit, a void) may have committed since, with that core's sync already run and its
// work row deleted, as there was no charge to cancel yet. So the claim saves the call only
// while the invoice is still sent and open, its balance is the call's amount and within
// the autopay's limit, and its due date gives the call's date. Otherwise it saves nothing
// and, while the invoice is still open, saves the invoice's work row again with a new
// version in the same transaction, so this sync's delete (which compares the version it
// read) leaves it and the next sync compares the invoice as it is now. An invoice write
// that commits after the claim waits for the claim's lock, and the claimed call or the
// charge it records is then there for that write's sync to cancel.
//
// The lock order is always the autopay row, then the invoice row, then a
// transaction-scoped advisory lock on the invoice. No invoice write takes an autopay row
// lock or saves an autopay charge or call while it holds the invoice's row, so nothing
// waits on these locks the other way round. The advisory lock makes each claim read what
// the one before it committed, and a call's answer commits with the charge it records, so
// a later claim always sees either the waiting call or its charge. A claim that saves
// nothing reports false: the call already waiting is sent again with its own request_id by
// the next sync or the minute tick, and the charge it recorded is compared with the
// invoice then.
func (s *Service) claimScheduleCall(ctx context.Context, call *autopayCall) (bool, error) {
	claimed, off, changed := false, false, false
	if f := autopayClaimHook.Load(); f != nil {
		(*f)(call.InvoiceID, ClaimStart)
	}
	today := s.today(ctx)
	err := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		claimed, off, changed = false, false, false
		ap, err := s.autopayRow(t.ctx, call.AutopayID, true)
		if err != nil {
			return err
		}
		// An autopay whose payer is no longer a client party on the matter schedules
		// nothing, as if it were off (matterAutopay).
		if ap.Status != AutopayActive || scheduleCallState(ap) != call.State || !s.autopayPayerStands(ap) {
			off = true
			return nil
		}
		inv, err := s.lockedInvoice(t, call.InvoiceID)
		if err != nil {
			return err
		}
		if _, err := s.apConn(t.ctx).ExecContext(t.ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "autopay-schedule:"+string(call.InvoiceID)); err != nil {
			return err
		}
		var decided bool
		if err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT EXISTS (SELECT 1 FROM invoice_autopay_module_calls WHERE invoice_id = $1 AND status = 'waiting' AND operation = 'schedule_invoice')
 OR EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE invoice_id = $1 AND (status IN ('scheduled', 'paid', 'failed') OR attention IN ($2, $3, $4)))`,
			string(call.InvoiceID), attentionScheduleUnknown, attentionMismatch, attentionConflict).Scan(&decided); err != nil || decided {
			return err
		}
		if !inv.Open() || inv.AutopayDeliveryPending || inv.BalanceDueCents != call.AmountCents || inv.BalanceDueCents > ap.CapCents || autopayStart(inv, today) != call.ScheduledFor {
			changed = true
			if !inv.Open() || inv.AutopayDeliveryPending {
				return nil
			}
			return s.saveSentSync(t.ctx, call.InvoiceID)
		}
		if f := autopayClaimHook.Load(); f != nil {
			(*f)(call.InvoiceID, ClaimChecked)
		}
		if err := s.insertCall(t.ctx, call); err != nil {
			return err
		}
		claimed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	switch {
	case off:
		logPlan("autopay: invoice %s: autopay %s was turned off or changed, or its payer is no longer a client on the matter, before its schedule call was saved; the processor is asked for nothing", call.InvoiceID, call.AutopayID)
	case changed:
		logPlan("autopay: invoice %s: the invoice changed before its schedule call was saved; the processor is asked for nothing, and the next sync compares it again", call.InvoiceID)
	case !claimed:
		logPlan("autopay: invoice %s: another sync already decided its schedule; this one asks the processor for nothing", call.InvoiceID)
	}
	return claimed, nil
}

// autopayStart is the date a new charge for inv is scheduled on: its due date, or the day
// after today when it has none or that date has come. syncInvoice sizes a schedule call
// with the same rule, and the claim checks the call's date with it.
func autopayStart(inv Invoice, today string) string {
	if inv.DueOn == "" || inv.DueOn <= today {
		return addDays(today, autopayOne)
	}
	return inv.DueOn
}

// The points of a schedule claim a test can hold it at (OnAutopayClaimForTest).
const (
	// ClaimStart is before the claim's transaction, after the sync read the autopay.
	ClaimStart = "start"
	// ClaimChecked is inside the claim's transaction, holding the autopay's row lock, after
	// it found the autopay active and the invoice undecided and before it saves the call.
	ClaimChecked = "checked"
)

// autopayClaimHook runs at each point of a schedule claim, so a test can stop the autopay
// on another core there. Tests set it with OnAutopayClaimForTest.
var autopayClaimHook atomic.Pointer[func(domain.ID, string)]

// OnAutopayClaimForTest sets (or, with nil, clears) a func that each schedule claim runs
// at ClaimStart and ClaimChecked.
func OnAutopayClaimForTest(f func(invoice domain.ID, point string)) {
	if f == nil {
		autopayClaimHook.Store(nil)
		return
	}
	autopayClaimHook.Store(&f)
}

// retryScheduleCall sends again, with its own request_id and input, a schedule_invoice
// call for the invoice that got no answer, while its autopay is still active with the
// same source (a changed one is abandoned first; a LawPay one is always sent again). The
// answer is recorded for the call's own autopay, amount and date, as if it had come the
// first time; the caller then compares the charge with the invoice as it is now. It
// reports whether the call ended with no charge for an autopay that has since been turned
// off or replaced, so the invoice is compared as a sent one.
func (s *Service) retryScheduleCall(ctx context.Context, invoice domain.ID) (bool, error) {
	if !s.autopayOn() {
		return false, nil
	}
	if _, err := s.retireAutopayCalls(ctx, invoice); err != nil {
		return false, err
	}
	call, err := s.waitingCall(ctx, `operation = 'schedule_invoice' AND invoice_id = $1`, invoice)
	if err != nil || call == nil {
		return false, err
	}
	return s.finishScheduleCall(ctx, *call)
}

func (s *Service) finishScheduleCall(ctx context.Context, call autopayCall) (bool, error) {
	if processorOf(call.Module) == BuiltinLawPay {
		return s.finishLawPaySchedule(ctx, call)
	}
	ctx = audit.Detach(ctx)
	ap, err := s.autopayRow(ctx, call.AutopayID, false)
	if err != nil {
		return false, err
	}
	inv, err := s.invoice(ctx, call.InvoiceID)
	if err != nil {
		return false, err
	}
	var result struct {
		ScheduledID string `json:"scheduled_id"`
		Status      string `json:"status"`
	}
	input := map[string]any{"autopay_id": ap.ID, "invoice_id": inv.ID, "matter_id": inv.MatterID, "source_charge_id": ap.SourceChargeID,
		"amount_cents": call.AmountCents, "scheduled_for": call.ScheduledFor}
	raw, code, err := s.sendAutopayCall(ctx, call, input, func(raw json.RawMessage) bool {
		return json.Unmarshal(raw, &result) == nil && result.ScheduledID != "" && result.Status == AutopayChargeScheduled
	})
	if err != nil {
		return false, err
	}
	name := s.autopayProcessorName(ctx, call.Module)
	if raw == nil {
		if err := s.answerCall(ctx, call.RequestID, code); err != nil {
			return false, err
		}
		msg := name + " didn't schedule invoice " + inv.Number + ": "
		switch code {
		case "not_found":
			msg += "it has no charge with the autopay's source charge id on this matter."
		case "source_unusable":
			msg += "the card or bank account of the autopay's source charge can't be charged again. The client can pay again with the autopay box ticked."
		case "already_scheduled":
			msg += "it already holds a charge for this invoice that Togavsu has no record of. Check it with the payment module."
		default:
			msg += "it refused the request (" + code + ")."
		}
		s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+": "+msg)
		return false, &PaymentError{Message: msg, Code: "module_refused", HTTPStatus: http.StatusBadGateway}
	}
	return false, s.recordScheduledCall(ctx, call, ap, inv, result.ScheduledID)
}

// recordScheduledCall records the charge a processor scheduled for a stored call, in the
// same transaction that marks the call answered. If that write fails the call stays
// waiting, so the next try gets the same scheduled charge back and records it.
//
// The call's row lock orders this write with every other core's. A call another core
// already answered with this charge is left as it is, so the charge is recorded once. A
// call another core answered outcome_unknown (a LawPay schedule whose date came while this
// answer was still on its way) or abandoned (a module schedule whose autopay changed
// meanwhile) left a schedule_unknown hold for staff to check; the processor's answer is
// what that hold waits for, so the charge is recorded with its scheduled id and the hold
// loses its flag in the same transaction. The poll, or the module's events, then record
// what the charge collects, and the sync that follows compares it with the invoice as it
// is now. A hold staff already marked checked is left as they decided: the charge is
// recorded no second time, and the scheduled id is logged for them to check.
//
// That other core may already have finished the invoice's sync, so a late answer saves
// the invoice's work (an invoice_autopay_sync row, as a billing write leaves) in the
// transaction that records the charge, and the next sync compares the invoice with it.
// A charge recorded for an autopay that is no longer active with the call's source (it
// was turned off or replaced while the call waited) is marked autopay_changed and saves
// that work too: the next sync cancels it with its processor, and it never counts as a
// current autopay payment. Money its processor reports for it is recorded once as a trust
// deposit on the matter, set aside for staff and applied to no invoice (autopayChanged).
//
// An answer that comes while the call is still waiting can meet a changed invoice too: a
// payment, credit or void on another core may have sent the same call again, got no clear
// answer and deleted the invoice's work, as the call was still waiting. So the
// transaction takes the invoice's own row lock and reads the invoice there, and a charge
// that no longer matches it (amount, limit, date, or an invoice no longer open) saves the
// invoice's work with the charge, so the next sync resizes, moves or cancels it. A write
// that commits later waits for that lock and its own sync finds the charge. LawPay
// (finishLawPaySchedule) and a module's schedule_invoice both record answers here.
func (s *Service) recordScheduledCall(ctx context.Context, call autopayCall, ap InvoiceAutopay, inv Invoice, scheduledID string) error {
	name := s.autopayProcessorName(ctx, call.Module)
	now := s.now()
	id, err := s.d.NewID()
	if err != nil {
		return err
	}
	row := AutopayCharge{ID: id, AutopayID: ap.ID, InvoiceID: inv.ID, MatterID: inv.MatterID, ScheduledID: scheduledID, Processor: processorOf(call.Module),
		AmountCents: call.AmountCents, ScheduledFor: call.ScheduledFor, Status: AutopayChargeScheduled, CreatedAt: now, UpdatedAt: now}
	today := s.today(ctx)
	late, checked, changed, drift := false, false, false, false
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		late, checked, changed, drift = false, false, false, false
		// The autopay's row, read under a share lock before the call's, says whether the
		// call's autopay still holds. A replacement or stop takes that row's lock to change
		// it, so it either commits first and is read here, or waits for this charge and then
		// sees it.
		var state string
		if err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT status || '/' || source_charge_id FROM invoice_autopay WHERE id = $1 FOR SHARE`,
			string(ap.ID)).Scan(&state); err != nil {
			return err
		}
		var status, outcome, charge string
		if err := s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT status, COALESCE(outcome, ''), COALESCE(charge_id, '') FROM invoice_autopay_module_calls WHERE request_id = $1 FOR UPDATE`,
			call.RequestID).Scan(&status, &outcome, &charge); err != nil {
			return err
		}
		if status != "waiting" && (charge != "" || !(status == "answered" && outcome == outcomeUnknown || status == "abandoned")) {
			// Recorded already, by a stop or another core that sent the same call, or
			// adopted from a module's event.
			return nil
		}
		// The invoice's own row lock, the one every invoice write takes before it changes
		// the invoice, orders this with a payment, credit or void on any core. One that
		// committed while the call waited is read here; one that commits later waits for
		// this charge and then saves its own work, which finds the charge.
		cur, err := s.lockedInvoice(t, inv.ID)
		if err != nil {
			return err
		}
		if status != "waiting" {
			have, err := s.moduleCharge(t.ctx, row.Processor, scheduledID)
			if err != nil || have != nil {
				return err
			}
			holds, err := s.queryCharges(t.ctx, `WHERE processor = $1 AND scheduled_id = $2`, row.Processor, "unknown:"+call.RequestID)
			if err != nil {
				return err
			}
			var hold *AutopayCharge
			if len(holds) > 0 {
				if hold, err = s.chargeRow(t.ctx, holds[0].ID, true); err != nil {
					return err
				}
			}
			if hold == nil || hold.AttentionCode != attentionScheduleUnknown || hold.Status != AutopayChargeCancelled {
				checked = true
				return nil
			}
			late = true
			before := *hold
			hold.AttentionCode, hold.UpdatedAt = "", now
			if err := s.updateCharge(t.ctx, *hold); err != nil {
				return err
			}
			if err := t.diff(AutopayChargeRecord, hold.ID, chargeAudit(before), chargeAudit(*hold), name+" answered the schedule call after its outcome was marked unknown, with scheduled charge "+
				scheduledID+", so that charge is recorded and this hold is no longer needed"); err != nil {
				return err
			}
		}
		changed = state != call.State
		if _, err := s.apConn(t.ctx).ExecContext(t.ctx, `UPDATE invoice_autopay_module_calls SET status = 'answered', outcome = $2, charge_id = $3, updated_at = $4 WHERE request_id = $1`,
			call.RequestID, AutopayChargeScheduled, string(id), now); err != nil {
			return err
		}
		if err := s.insertCharge(t.ctx, row); err != nil {
			return err
		}
		why := "Autopay " + string(ap.ID) + " scheduled invoice " + inv.Number + " with " + name
		if changed {
			// Recorded so the next sync cancels it with its processor, never as a current
			// autopay charge: money reported for it is set aside (autopayChanged).
			if _, err := s.apConn(t.ctx).ExecContext(t.ctx, `UPDATE invoice_autopay_charges SET autopay_changed = true WHERE id = $1`, string(id)); err != nil {
				return err
			}
			why += ", answered after the autopay was turned off or replaced, so the charge is to be cancelled and any money reported for it is set aside"
		}
		if err := t.created(AutopayChargeRecord, id, chargeAudit(row), why); err != nil {
			return err
		}
		// The call was sized from the invoice before it was sent. A write that changed the
		// invoice while the call waited may have had its sync run on another core and get no
		// clear answer from the processor, and that sync deletes the invoice's work, as the
		// call was still waiting. So a charge that no longer matches the invoice as it is now
		// saves the invoice's work too, and the next sync resizes, moves or cancels it.
		drift = !cur.Open() || cur.BalanceDueCents != row.AmountCents || cur.BalanceDueCents > ap.CapCents || autopayStart(cur, today) != row.ScheduledFor
		if !drift {
			// Another charge for the invoice was collected while the call waited, such as a
			// cancelled charge the module ran anyway (setAsideCharge): the next sync cancels
			// this one (syncInvoice).
			if drift, err = s.invoiceCollected(t.ctx, inv.ID, id); err != nil {
				return err
			}
		}
		if late || changed || drift {
			// The answer came after the invoice's sync may have finished, so the invoice's
			// work is saved with the charge: the next sync compares the invoice with it and
			// cancels a charge on an autopay that no longer holds.
			if err := s.saveSentSync(t.ctx, inv.ID); err != nil {
				return err
			}
		}
		return t.event(EventAutopayScheduled, AutopayChargeRecord, id, inv.MatterID,
			"Autopay scheduled "+dollars(row.AmountCents)+" for invoice "+inv.Number+" on "+row.ScheduledFor, false)
	})
	switch {
	case err != nil:
		// The call stays waiting, so the next try gets the same scheduled charge back.
		s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+" scheduled "+name+" charge "+scheduledID+" for invoice "+inv.Number+" but could not record it yet: "+err.Error())
	case changed:
		s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+": "+name+" answered the schedule of invoice "+inv.Number+" with scheduled charge "+scheduledID+
			" after the autopay was turned off or replaced. Togavsu recorded the charge so the next sync cancels it with "+name+"; any money "+name+" reports for it is set aside as a trust deposit and not applied to the invoice.")
	case late:
		logPlan("autopay %s: invoice %s: %s answered the schedule call after its outcome was marked unknown; charge %s is recorded and the hold on the invoice is lifted", ap.ID, inv.ID, name, scheduledID)
	case checked:
		s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+": "+name+" answered the schedule of invoice "+inv.Number+" with scheduled charge "+scheduledID+
			" after staff had already checked that schedule. Togavsu recorded nothing more for it. Check charge "+scheduledID+" with "+name+".")
	case drift:
		logPlan("autopay %s: invoice %s changed while %s scheduled charge %s; the invoice's work is saved so the next sync compares the charge with it", ap.ID, inv.ID, name, scheduledID)
	}
	return err
}

// cancelOnModuleCharge asks the charge's module to cancel it (cancel_scheduled). A charge
// the module doesn't know, or whose fate it can't tell, stays scheduled and is shown to
// staff to check; nothing more is scheduled for its invoice until they mark it checked. A
// confirmed cancel marks the charge cancelled, except an occurrence_mismatch or
// transaction_conflict charge, which keeps its flag and its hold on the invoice
// (cancelledFlagged), and a cancel_not_found or cancel_unknown charge for which an earlier
// event set money aside (cancelFlagAside), which is marked paid the same way. The
// not_found or outcome_unknown flag replaces an earlier occurrence_mismatch or
// transaction_conflict flag, but the set-aside deposit that flag's event recorded still
// decides at the check and at a later confirmed cancel (paidAside), so that money is never
// lost to a new schedule.
func (s *Service) cancelOnModuleCharge(ctx context.Context, c AutopayCharge, reason string) error {
	ctx = audit.Detach(ctx)
	if _, err := s.retireAutopayCalls(ctx, c.InvoiceID); err != nil {
		return err
	}
	call, err := s.cancelCall(ctx, c)
	if err != nil {
		return err
	}
	var result struct {
		ScheduledID string `json:"scheduled_id"`
		Status      string `json:"status"`
	}
	raw, code, err := s.sendAutopayCall(ctx, *call, map[string]any{"scheduled_id": c.ScheduledID}, func(raw json.RawMessage) bool {
		// The answer counts only for the charge asked about: one naming another scheduled id,
		// or none, leaves the call waiting, so the invoice isn't freed for a new schedule
		// while this charge may still be live.
		return json.Unmarshal(raw, &result) == nil && result.Status == AutopayChargeCancelled && result.ScheduledID == c.ScheduledID
	})
	if err != nil {
		return err
	}
	name := s.autopayProcessorName(ctx, c.Processor)
	if raw != nil {
		return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
			if err := s.answerCall(t.ctx, call.RequestID, AutopayChargeCancelled); err != nil {
				return err
			}
			row, err := s.chargeRow(t.ctx, c.ID, true)
			if err != nil || row == nil || row.Status != AutopayChargeScheduled {
				return err
			}
			before := *row
			why := reason
			held, err := s.asideMayRun(t.ctx, *row)
			if err != nil {
				return err
			}
			if held {
				// A flagged charge keeps its flag, so the invoice stays held until staff mark
				// it checked (syncInvoice), and a charge for which any event set money aside is
				// marked paid, as its check would mark it, so autopay never charges that money
				// again. That holds too for a charge whose occurrence_mismatch or
				// transaction_conflict flag an earlier unclear cancel replaced with
				// cancel_not_found or cancel_unknown (cancelFlagAside).
				if why, err = s.cancelledFlagged(t, row, reason); err != nil {
					return err
				}
			} else {
				row.Status, row.AttentionCode = AutopayChargeCancelled, ""
			}
			row.UpdatedAt = s.now()
			if err := s.updateCharge(t.ctx, *row); err != nil {
				return err
			}
			return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), why)
		})
	}
	switch code {
	case "already_charged":
		if err := s.answerCall(ctx, call.RequestID, code); err != nil {
			return err
		}
		return errAutopayAlreadyCharged
	case "not_found", "outcome_unknown":
		mark := attentionCancelNotFound
		if code == "outcome_unknown" {
			mark = attentionCancelUnknown
		}
		// The answer and the staff flag commit together, so a failed flag write leaves the
		// cancel waiting to be sent again instead of a live charge with no flag.
		if err := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
			if err := s.answerCall(t.ctx, call.RequestID, code); err != nil {
				return err
			}
			return s.setChargeAttentionIn(t, c.ID, mark, "The payment module answered "+code+" to a cancel")
		}); err != nil {
			return err
		}
		c.AttentionCode = mark
		msg := s.chargeAttention(ctx, c)
		s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+": "+msg)
		return &PaymentError{Message: msg, Code: "autopay_cancel_failed", HTTPStatus: http.StatusBadGateway}
	}
	if err := s.answerCall(ctx, call.RequestID, code); err != nil {
		return err
	}
	err = planCallError(name, code)
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+" could not be cancelled: "+err.Error())
	return err
}

// stopModuleRetries asks a failed module charge's module to cancel it (cancel_scheduled)
// when autopay is turned off: the processor may retry a failed charge on its own, and the
// module reports a retry it collects as a later paid occurrence, which the core records.
// The module answers cancelled only once the processor's retries for the charge are ended
// or cancelled, so that answer settles the charge, which stays failed. already_charged
// means a retry already collected: nothing more runs, and its occurrence event records
// the money. Any other answer, or none, confirms nothing, and the stop is refused (409)
// with autopay still on. Nothing else sends that cancel again, so the call is answered
// instead of left waiting; the next stop asks again, and the module answers a cancel it
// already made as cancelled. Callers hold autopayMu.
func (s *Service) stopModuleRetries(ctx context.Context, c AutopayCharge, reason string) error {
	ctx = audit.Detach(ctx)
	if _, err := s.retireAutopayCalls(ctx, c.InvoiceID); err != nil {
		return err
	}
	call, err := s.cancelCall(ctx, c)
	if err != nil {
		return err
	}
	var result struct {
		ScheduledID string `json:"scheduled_id"`
		Status      string `json:"status"`
	}
	raw, code, err := s.sendAutopayCall(ctx, *call, map[string]any{"scheduled_id": c.ScheduledID}, func(raw json.RawMessage) bool {
		return json.Unmarshal(raw, &result) == nil && result.Status == AutopayChargeCancelled && result.ScheduledID == c.ScheduledID
	})
	switch {
	case err == nil && raw != nil:
		return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
			if err := s.answerCall(t.ctx, call.RequestID, AutopayChargeCancelled); err != nil {
				return err
			}
			_, err := s.apConn(t.ctx).ExecContext(t.ctx, `UPDATE invoice_autopay_charges SET processor_settled = true WHERE id = $1 AND status = 'failed'`, c.ID)
			return err
		})
	case err == nil && code == "already_charged":
		return s.answerCall(ctx, call.RequestID, code)
	}
	outcome, said := outcomeUnknown, ""
	if err == nil {
		outcome, said = code, "it answered "+code
	} else {
		said = err.Error()
	}
	if aerr := s.answerCall(ctx, call.RequestID, outcome); aerr != nil {
		return aerr
	}
	name := s.autopayProcessorName(ctx, c.Processor)
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+" failed, "+name+" may still retry it, and "+name+
		" didn't confirm a cancel of those retries ("+reason+"): "+said)
	return s.retriesUnconfirmed(ctx, name, c)
}

// setChargeAttentionIn flags a scheduled charge for staff to check, in t, so the flag
// commits with the call answer that calls for it.
func (s *Service) setChargeAttentionIn(t *txn, id domain.ID, code, why string) error {
	row, err := s.chargeRow(t.ctx, id, true)
	if err != nil || row == nil || row.Status != AutopayChargeScheduled || row.AttentionCode == code {
		return err
	}
	before := *row
	row.AttentionCode, row.UpdatedAt = code, s.now()
	if err := s.updateCharge(t.ctx, *row); err != nil {
		return err
	}
	return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), why)
}

// cancelCall is the charge's waiting cancel_scheduled call, saved first when none is
// waiting: the one stored call a sync, a stop and the minute tick send, to LawPay (with
// the charge's amount and date) or to the charge's module, again with the same request_id
// until the processor gives a clear answer.
func (s *Service) cancelCall(ctx context.Context, c AutopayCharge) (*autopayCall, error) {
	call, err := s.waitingCall(ctx, `operation = 'cancel_scheduled' AND charge_id = $1`, c.ID)
	if err != nil || call != nil {
		return call, err
	}
	call = &autopayCall{Module: c.Processor, Operation: opCancelScheduled, AutopayID: c.AutopayID, InvoiceID: c.InvoiceID, ChargeID: c.ID, State: cancelCallState(c)}
	if processorOf(c.Processor) == BuiltinLawPay {
		call.Module, call.AmountCents, call.ScheduledFor = BuiltinLawPay, c.AmountCents, c.ScheduledFor
	}
	if err := s.insertCall(ctx, call); err != nil {
		return nil, err
	}
	return call, nil
}

// retryAutopayCalls finishes the autopay's schedule_invoice calls that got no answer.
func (s *Service) retryAutopayCalls(ctx context.Context, autopay domain.ID) error {
	rows, err := s.apConn(ctx).QueryContext(ctx, `SELECT invoice_id FROM invoice_autopay_module_calls WHERE status = 'waiting' AND operation = 'schedule_invoice' AND autopay_id = $1 ORDER BY created_at`, autopay)
	if err != nil {
		return err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := s.retryScheduleCall(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

func scanIDs(rows *sql.Rows) ([]domain.ID, error) {
	var ids []domain.ID
	for rows.Next() {
		var id domain.ID
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	return ids, rows.Err()
}

// cancelWaiting reports whether a cancel of the charge got no answer yet, from a module or
// LawPay. That cancel is finished before anything else happens to the charge, since the
// processor may have done it.
func (s *Service) cancelWaiting(ctx context.Context, c AutopayCharge) (bool, error) {
	call, err := s.waitingCall(ctx, `operation = 'cancel_scheduled' AND charge_id = $1`, c.ID)
	return call != nil, err
}

// retryModuleCalls sends again every stored call that got no clear answer, to a module or
// a LawPay schedule or cancel, with its own request_id, through the invoice's sync. The
// minute tick runs it on every tick, whatever payments.plan_poll_minutes says.
func (s *Service) retryModuleCalls(ctx context.Context) error {
	if !s.autopayOn() {
		return nil
	}
	rows, err := s.apConn(ctx).QueryContext(ctx, `SELECT DISTINCT invoice_id FROM invoice_autopay_module_calls WHERE status = 'waiting' ORDER BY invoice_id`)
	if err != nil {
		return err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return err
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	var firstErr error
	for _, id := range ids {
		if !s.callModuleReady(ctx, id) {
			continue
		}
		// The work is saved first, so a cancel confirmed here and a crash before its
		// replacement is scheduled leave the row for the next tick.
		if err := s.syncSaved(ctx, id); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// callModuleReady reports whether every waiting call for the invoice can reach its module.
func (s *Service) callModuleReady(ctx context.Context, invoice domain.ID) bool {
	for _, op := range []string{opScheduleInvoice, opCancelScheduled} {
		c, err := s.waitingCall(ctx, `operation = $1 AND invoice_id = $2`, op, invoice)
		if err != nil || c != nil && !s.autopayProcessorReady(ctx, c.Module) {
			return false
		}
	}
	return true
}

// RecordModuleAutopayOccurrence records a scheduled invoice charge that a processor
// module reports (payment.plans.v1 occurrence of kind autopay), the same way LawPay
// autopay charges are recorded: once per event_id, and only from the module recorded on
// the autopay and the scheduled charge, whatever payments.processor says now. An event
// counts toward its charge only while the core holds that charge as scheduled for the
// autopay the event names (or failed, when the processor's own retry is paid): a paid
// charge becomes a completed trust deposit on the matter, applied to the invoice when
// payments.autopay_apply_to_invoice is on; a failed one stays failed, its invoice stays
// open and the client and responsible attorney are emailed. Any other event is set aside
// (setAsideCharge): a charge the core cancelled, one an abandoned schedule_invoice call
// made for an autopay that was turned off or replaced, whether the core first learned of
// it from this event or from the call's late answer (autopayChanged), a second transaction on a paid
// charge, or a scheduled id the core never recorded for that autopay. An error records
// nothing, so the module pushes the event again.
func (s *Service) RecordModuleAutopayOccurrence(ctx context.Context, module, event, eventID string, in ModuleOccurrence) error {
	if !s.autopayOn() {
		return domain.Conflict("Invoice autopay isn't set up in this Togavsu, so the event wasn't recorded.")
	}
	if event != EventModulePlanPaid && event != EventModulePlanFailed {
		return domain.Invalid("event", "use plan.occurrence_paid or plan.occurrence_failed")
	}
	if optString(in.AutopayID) == "" || optString(in.InvoiceID) == "" || optString(in.ScheduledID) == "" || in.ProviderOccurrenceID == "" || in.DueOn == "" || in.AmountCents <= int64(planZero) {
		return domain.Invalid("data", "an autopay occurrence needs autopay_id, invoice_id, scheduled_id, provider_occurrence_id, due_on and amount_cents over zero")
	}
	if !isDate(in.DueOn) {
		return domain.Invalid("due_on", "due_on is a date such as 2026-01-31")
	}
	if optString(in.PlanID) != "" || optString(in.RecurringID) != "" {
		return domain.Invalid("data", "an autopay occurrence has plan_id and recurring_id null")
	}
	transaction := optString(in.TransactionID)
	if event == EventModulePlanPaid && transaction == "" {
		return domain.Invalid("transaction_id", "a paid occurrence names its transaction")
	}
	var seen int
	if err := s.apConn(ctx).QueryRowContext(ctx, `SELECT COUNT(*) FROM invoice_autopay_module_events WHERE module_id = $1 AND event_id = $2`, module, eventID).Scan(&seen); err != nil {
		return err
	}
	if seen > planZero {
		return nil
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	scheduled := optString(in.ScheduledID)
	c, err := s.moduleCharge(ctx, module, scheduled)
	if err == nil && c == nil {
		// The answer to schedule_invoice may not have reached the core yet.
		if rerr := s.occurrenceScheduleCall(ctx, module, in); rerr != nil {
			logPlan("autopay event %s: %v", eventID, rerr)
		}
		c, err = s.moduleCharge(ctx, module, scheduled)
	}
	if err != nil {
		return err
	}
	if c == nil {
		adopt, call, err := s.abandonedCharge(ctx, module, in)
		if err != nil {
			return err
		}
		if adopt == nil {
			other, err := s.queryCharges(ctx, `WHERE scheduled_id = $1 AND processor <> $2`, scheduled, module)
			if err != nil {
				return err
			}
			if len(other) > 0 {
				return domain.Forbidden("This scheduled charge isn't recorded with this payment module, so its events aren't accepted.")
			}
			// payment.plans.v1: an event must name a schedule this module made for the core.
			// One that matches no recorded charge and no saved call is refused, and no
			// money is recorded from the event alone.
			if err := s.strayCheck(ctx, module, in); err != nil {
				return err
			}
			return domain.NotFound("invoice_autopay_charge")
		}
		return s.setAsideCharge(ctx, module, event, eventID, *adopt, true, call, in, aside{code: attentionSetAside})
	}
	if string(c.AutopayID) != optString(in.AutopayID) || string(c.InvoiceID) != optString(in.InvoiceID) {
		return domain.Invalid("data", "autopay_id and invoice_id don't match the scheduled charge")
	}
	changed, err := s.autopayChanged(ctx, c.ID)
	if err != nil {
		return err
	}
	if changed || !chargeCounts(*c, event, transaction) {
		return s.setAsideCharge(ctx, module, event, eventID, *c, false, "", in, aside{code: attentionSetAside})
	}
	if why := occurrenceMismatch(*c, in); why != "" {
		// Not the payment the client authorized: its money is recorded, set aside.
		return s.setAsideCharge(ctx, module, event, eventID, *c, false, "", in, aside{code: attentionMismatch, mismatch: why})
	}
	mark := func(t *txn) error { return s.markAutopayEvent(t, module, eventID, event, c.ID, false) }
	if event == EventModulePlanFailed {
		// The module's reason is its own words, which could quote what the processor echoed
		// from the client's card or bank account (PLN-13), so only this fixed sentence is kept.
		err = s.recordChargeFailed(ctx, *c, moduleChargeFailed, mark)
	} else {
		var ap InvoiceAutopay
		if ap, err = s.autopayRow(ctx, c.AutopayID, false); err != nil {
			return err
		}
		trust, method := s.autopayDepositTo(ctx, ap)
		err = s.recordChargePaid(ctx, *c, paidCharge{TransactionID: transaction, AmountCents: domain.Cents(in.AmountCents), TrustID: trust, Source: module, Method: method, Mark: mark})
	}
	var dc *depositConflict
	if errors.As(err, &dc) {
		// The transaction is already deposited on another matter; nothing was recorded.
		return s.setAsideCharge(ctx, module, event, eventID, *c, false, "", in, aside{code: attentionConflict})
	}
	var cc *chargeConflict
	if errors.As(err, &cc) {
		// Another charge on the matter already holds the transaction; nothing more was
		// recorded.
		return s.setAsideCharge(ctx, module, event, eventID, *c, false, "", in, aside{code: attentionConflict, charge: cc.Charge})
	}
	var rc *reuseConflict
	if errors.As(err, &rc) {
		// The transaction is already recorded as a payment that isn't this charge's trust
		// deposit; nothing was recorded, and the charge isn't marked paid.
		return s.setAsideCharge(ctx, module, event, eventID, *c, false, "", in, aside{code: attentionConflict, reuse: rc.Why})
	}
	if errors.Is(err, errChargeNotOwn) {
		// The charge changed after it was read; nothing was recorded.
		if c, err = s.chargeRow(ctx, c.ID, false); err != nil || c == nil {
			return firstErr(err, domain.NotFound("invoice_autopay_charge"))
		}
		return s.setAsideCharge(ctx, module, event, eventID, *c, false, "", in, aside{code: attentionSetAside})
	}
	return err
}

// occurrenceScheduleCall sends again the schedule_invoice call an occurrence event may be
// the first word of, when the module's answer to it never reached the core. Only the call
// the pushing module was asked to make is sent: the autopay the event names must be
// recorded with module, the event's invoice must be on the autopay's matter, and the call
// must be waiting for that module, autopay and invoice. Anything else sends nothing and
// changes nothing, so a push from one module never reaches another processor or saves a
// charge for it; the event is then answered as one naming a charge the core never recorded.
// A call whose autopay was turned off or replaced is abandoned with its hold, as a sync
// would, instead of being sent.
func (s *Service) occurrenceScheduleCall(ctx context.Context, module string, in ModuleOccurrence) error {
	ap, err := first(s.queryAutopay(ctx, `WHERE id = $1`, optString(in.AutopayID)))
	if err != nil || ap == nil || processorOf(ap.Processor) != module {
		return err
	}
	inv, err := s.invoice(ctx, domain.ID(optString(in.InvoiceID)))
	if err != nil || inv.MatterID != ap.MatterID {
		return nil
	}
	call, err := s.waitingCall(ctx, `operation = 'schedule_invoice' AND module_id = $1 AND autopay_id = $2 AND invoice_id = $3`, module, string(ap.ID), string(inv.ID))
	if err != nil || call == nil {
		return err
	}
	if call.State != scheduleCallState(*ap) {
		_, err := s.retireCalls(ctx, inv.ID, call.RequestID)
		return err
	}
	_, err = s.finishScheduleCall(ctx, *call)
	return err
}

// isDate reports whether s is a date such as 2026-01-31. A module's due_on that isn't one
// is refused, so its text is never stored, logged or quoted.
func isDate(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}

// moduleChargeFailed is the failure reason a failed module charge keeps. It is fixed
// words, never the module's own reason, which may echo card or bank details.
const moduleChargeFailed = "The payment module reported the charge failed."

// occurrenceMismatch says, in words, how an occurrence the module reports for a charge the
// core holds as scheduled (or failed, for the processor's own retry) differs from the
// stored schedule: its amount or its due date. It is empty when both match, or when the
// charge is paid, since a repeat of its own transaction records nothing either way.
func occurrenceMismatch(c AutopayCharge, in ModuleOccurrence) string {
	if c.Status != AutopayChargeScheduled && c.Status != AutopayChargeFailed {
		return ""
	}
	due := in.DueOn
	if d, err := time.Parse(time.DateOnly, strings.TrimSpace(in.DueOn)); err == nil {
		due = d.Format(time.DateOnly)
	} else {
		// Only a date is ever quoted back: anything else the module sent is its own text.
		due = "a date Togavsu can't read"
	}
	if domain.Cents(in.AmountCents) == c.AmountCents && due == c.ScheduledFor {
		return ""
	}
	return "Togavsu holds this charge as " + dollars(c.AmountCents) + " due " + c.ScheduledFor + "; the payment module reported " +
		dollars(domain.Cents(in.AmountCents)) + " due " + due + "."
}

func firstErr(err, otherwise error) error {
	if err != nil {
		return err
	}
	return otherwise
}

// chargeCounts reports whether an occurrence the module reports for c counts as that
// charge's own: c is held as scheduled; c failed and this is the failure again or the
// processor's own retry; or c is paid and this repeats its transaction or reports a
// failure, which changes nothing. A cancelled charge, or a second transaction on a paid
// one, doesn't count.
func chargeCounts(c AutopayCharge, event, transaction string) bool {
	switch c.Status {
	case AutopayChargeScheduled, AutopayChargeFailed:
		return true
	case AutopayChargePaid:
		return event == EventModulePlanFailed || transaction == c.TransactionID
	}
	return false
}

// markAutopayEvent writes a module event's dedupe row in the recording transaction. A
// repeat event_id answers errEventRepeat, so nothing else is written.
func (s *Service) markAutopayEvent(t *txn, module, eventID, event string, charge domain.ID, aside bool) error {
	res, err := s.apConn(t.ctx).ExecContext(t.ctx, `INSERT INTO invoice_autopay_module_events (module_id, event_id, event, charge_id, set_aside, received_at) VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (module_id, event_id) DO NOTHING`, module, eventID, event, string(charge), aside, s.now())
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == int64(planZero) {
		if err == nil {
			err = errEventRepeat
		}
		return err
	}
	return nil
}

// autopayDepositTo is the trust account and method a module autopay deposit is recorded
// with: those of the autopay's source payment, or the core trust account and card.
func (s *Service) autopayDepositTo(ctx context.Context, ap InvoiceAutopay) (domain.ID, string) {
	trust, method := s.autopaySourceTrust(ctx, ap)
	if trust.IsZero() {
		trust = s.planTrustID(ctx)
	}
	if method == "" {
		method = "card"
	}
	return trust, method
}

// autopaySourceTrust is the trust account and method of the autopay's source payment, the
// charge the processor charges from, or zero values when it has none.
func (s *Service) autopaySourceTrust(ctx context.Context, ap InvoiceAutopay) (domain.ID, string) {
	if ap.SourcePaymentID.IsZero() {
		return "", ""
	}
	src, err := s.payment(ctx, ap.SourcePaymentID)
	if err != nil {
		return "", ""
	}
	return src.TrustAccountID, src.Method
}

// aside is why an occurrence event is set aside: code is the charge's attention flag.
type aside struct {
	// code is attentionSetAside (the core doesn't hold the charge as scheduled for the
	// autopay), attentionMismatch or attentionConflict.
	code string
	// mismatch is the expected and reported amount and due date, for attentionMismatch.
	mismatch string
	// charge is the other autopay charge on this matter that already holds the
	// transaction, for attentionConflict. When it and reuse are empty the transaction is
	// deposited on another matter.
	charge domain.ID
	// reuse, for attentionConflict, says how the payment already recorded with the
	// transaction differs from this charge's trust deposit (reusedDepositMisfit).
	reuse string
}

// setAsideCharge records an occurrence event that doesn't count toward an autopay charge
// (see RecordModuleAutopayOccurrence). The charge keeps its status, transaction and
// payment, and nothing is applied to the invoice. Money the module charged is recorded
// once (by transaction id, as every module charge is) as a completed trust deposit on the
// autopay's matter; a transaction already deposited on another matter records nothing and
// the event is set aside again as a conflict. The charge is flagged with why.code for
// staff, the event row says set aside, and staff are emailed once the transaction commits.
// adopt saves c first: a charge the core never held, from an abandoned schedule_invoice
// call (call) or one the module reported for the autopay on its own.
func (s *Service) setAsideCharge(ctx context.Context, module, event, eventID string, c AutopayCharge, adopt bool, call string, in ModuleOccurrence, why aside) error {
	ap, err := s.autopayRow(ctx, c.AutopayID, false)
	if err != nil {
		return err
	}
	inv, err := s.invoice(ctx, c.InvoiceID)
	if err != nil {
		return err
	}
	transaction := optString(in.TransactionID)
	paid := event == EventModulePlanPaid
	what := "failed"
	if paid {
		what = "paid"
	}
	trust, method := s.autopayDepositTo(ctx, ap)
	// heldPaid is set when the report's money ends a cancelled charge's hold on its invoice
	// by marking the charge paid; endedPaid when it marks paid any other cancelled charge
	// the module ran anyway; changedPaid when it marks paid a charge recorded after its
	// autopay was turned off or replaced.
	heldPaid, endedPaid, changedPaid := false, false, false
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		if adopt {
			if err := s.adoptCharge(t, c, call); err != nil {
				return err
			}
		}
		if err := s.markAutopayEvent(t, module, eventID, event, c.ID, true); err != nil {
			return err
		}
		row, err := s.chargeRow(t.ctx, c.ID, true)
		if err != nil {
			return err
		}
		if row == nil {
			return domain.NotFound("invoice_autopay_charge")
		}
		if paid && why.code != attentionConflict {
			if _, err = s.autopayDeposit(t, ap, paidCharge{TransactionID: transaction, AmountCents: domain.Cents(in.AmountCents), TrustID: trust, Source: module, Method: method, Charge: c.ID, Aside: true}); err != nil {
				return err
			}
			// The event row names the deposit it recorded on the matter, so a later check or
			// confirmed cancel reads the charge's money from that deposit (paidAside).
			if _, err = s.apConn(t.ctx).ExecContext(t.ctx, `UPDATE invoice_autopay_module_events SET deposit_transaction_id = $3 WHERE module_id = $1 AND event_id = $2`,
				module, eventID, transaction); err != nil {
				return err
			}
		}
		before := *row
		// A cancelled charge flagged occurrence_mismatch or transaction_conflict holds its
		// invoice from a new schedule until staff check it (cancelledFlagged, syncInvoice).
		// A paid report on it sets money aside here, and the set_aside flag below, which
		// holds nothing, replaces that flag. So once money is set aside for it as a trust
		// deposit on its matter (paidAside), the charge is marked paid, as a confirmed cancel
		// marks a flagged charge whose money was set aside: autopay never schedules the
		// invoice for that amount again, and staff apply the deposit by hand.
		//
		// Any other cancelled charge the module ran anyway (one the core cancelled when the
		// invoice changed or the autopay was turned off or replaced, or one adopted from an
		// abandoned schedule call) is marked paid the same way once its money is set aside
		// on its matter: the invoice was collected for once, and the replacement charge the
		// core may already have scheduled must never collect it a second time. Marked paid
		// in this transaction, the charge holds the invoice from any new schedule (syncInvoice),
		// and the invoice's saved work below has the sync cancel that replacement.
		heldPaid, endedPaid, changedPaid = false, false, false
		if paid && row.Status == AutopayChargeCancelled && processorOf(row.Processor) != BuiltinLawPay {
			flagged := row.AttentionCode == attentionMismatch || row.AttentionCode == attentionConflict
			aside, err := s.paidAside(t.ctx, row.ID)
			if err != nil {
				return err
			}
			if aside {
				row.Status = AutopayChargePaid
				heldPaid, endedPaid = flagged, !flagged
			}
		}
		// A charge recorded after its autopay was turned off or replaced (autopayChanged)
		// whose schedule ran: its money is set aside, never this autopay's payment, and the
		// charge is marked paid, so the sync doesn't try to cancel a schedule that already ran
		// and autopay never charges the invoice for it again. Staff apply the deposit by hand.
		if paid && (row.Status == AutopayChargeScheduled || row.Status == AutopayChargeFailed) {
			changed, err := s.autopayChanged(t.ctx, row.ID)
			if err != nil {
				return err
			}
			if changed {
				if changedPaid, err = s.paidAside(t.ctx, row.ID); err != nil {
					return err
				}
				if changedPaid {
					row.Status = AutopayChargePaid
				}
			}
		}
		// A charge this report marked paid holds its invoice from now on. A replacement charge
		// still scheduled for the invoice, or a schedule call for it still waiting for an
		// answer, is the invoice's work, saved in this transaction: the sync right after the
		// commit cancels that charge with its processor (LawPay or a module) through the
		// stored cancel call, and the minute tick finishes what a crash or a cancel with no
		// answer leaves.
		if heldPaid || endedPaid || changedPaid {
			if _, err := s.apConn(t.ctx).ExecContext(t.ctx, `INSERT INTO invoice_autopay_sync (invoice_id, sent, seq, created_at, updated_at)
SELECT $1, false, 1, $3, $3 WHERE EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE invoice_id = $1 AND id <> $2 AND (status = 'scheduled' OR status = 'failed' AND NOT processor_settled))
 OR EXISTS (SELECT 1 FROM invoice_autopay_module_calls WHERE invoice_id = $1 AND status = 'waiting')
ON CONFLICT (invoice_id) DO UPDATE SET seq = invoice_autopay_sync.seq + 1, version = nextval('invoice_autopay_sync_version'), updated_at = EXCLUDED.updated_at`,
				string(row.InvoiceID), string(row.ID), s.now()); err != nil {
				return err
			}
		}
		// The flag names the latest set-aside occurrence, which is what staff check next. An
		// earlier flag stays in the charge's audit rows and its email, and the deposit an
		// earlier event recorded stays on that event's row, which the check and a confirmed
		// cancel read whatever the flag now is (paidAside).
		row.AttentionCode, row.UpdatedAt = why.code, s.now()
		if err := s.updateCharge(t.ctx, *row); err != nil {
			return err
		}
		note := "The payment module reported a charge " + what + " that Togavsu doesn't hold as scheduled for autopay " + string(ap.ID) + "; it was set aside"
		switch why.code {
		case attentionMismatch:
			note = "The payment module reported charge " + c.ScheduledID + " " + what + " with values that don't match its schedule; it was set aside. " + why.mismatch
		case attentionConflict:
			// The other matter may be behind a wall this charge's readers are outside, so
			// the audit row, the log and the email never name it.
			note = "The payment module reported charge " + c.ScheduledID + " paid with transaction " + transaction + ", already recorded on another matter; nothing was recorded and it was set aside"
			if why.reuse != "" {
				note = "The payment module reported charge " + c.ScheduledID + " paid with transaction " + transaction + ", already recorded as a payment that " + why.reuse +
					"; it isn't this charge's trust deposit, so nothing was recorded and it was set aside"
			}
			if !why.charge.IsZero() {
				note = "The payment module reported charge " + c.ScheduledID + " paid with transaction " + transaction + ", already recorded on autopay charge " + string(why.charge) + "; nothing more was recorded and it was set aside"
			}
		}
		if heldPaid {
			note += ". The charge was cancelled with its flag kept and held its invoice, and money is now set aside for it, so it is marked paid and autopay schedules nothing more for the invoice"
		}
		if endedPaid {
			note += ". The charge was cancelled, but the module ran it, and its money is set aside, so it is marked paid, autopay schedules nothing more for the invoice and any newer charge scheduled for the invoice is cancelled"
		}
		if changedPaid {
			note += ". The charge was scheduled for an autopay that was turned off or replaced, and its money is set aside, so it is marked paid and autopay schedules nothing more for the invoice"
		}
		return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), note)
	})
	var dc *depositConflict
	if errors.As(err, &dc) && why.code != attentionConflict {
		// The transaction is already deposited on another matter: nothing was recorded, and
		// the event is set aside as a conflict instead.
		return s.setAsideCharge(ctx, module, event, eventID, c, adopt, call, in, aside{code: attentionConflict})
	}
	var rc *reuseConflict
	if errors.As(err, &rc) && why.code != attentionConflict {
		// The transaction is already recorded as a payment that isn't a trust deposit for
		// this money: nothing was recorded, and the event is set aside as a conflict instead.
		return s.setAsideCharge(ctx, module, event, eventID, c, adopt, call, in, aside{code: attentionConflict, reuse: rc.Why})
	}
	if errors.Is(err, errEventRepeat) {
		return nil
	}
	if err != nil {
		return err
	}
	if heldPaid || endedPaid || changedPaid {
		// The invoice's saved work: a replacement charge still scheduled for it is cancelled
		// now. One whose cancel gets no answer keeps the work for the minute tick.
		if err := s.runAutopaySync(ctx, c.InvoiceID); err != nil {
			logPlan("autopay %s: invoice %s: cancelling the charge scheduled after money was set aside: %v", ap.ID, c.InvoiceID, err)
		}
	}
	tx := transaction
	if tx == "" {
		tx = "none"
	}
	name := s.autopayProcessorName(ctx, module)
	ctx = context.WithoutCancel(ctx)
	title := "Check an autopay charge with the payment module"
	var logText, text string
	switch why.code {
	case attentionMismatch:
		logText = name + " reported charge " + c.ScheduledID + " for invoice " + inv.Number + " " + what + " (transaction " + tx + ") with an amount or date that doesn't match its schedule. " +
			why.mismatch + " It was set aside for staff to check."
		text = name + " reported the autopay charge for invoice " + inv.Number + " " + what + ", but not as it was scheduled. " + why.mismatch + " Togavsu didn't count it as the scheduled payment the client authorized. "
		if paid {
			text += "Togavsu recorded the " + dollars(domain.Cents(in.AmountCents)) + " it charged as a trust deposit on the matter, once, but didn't apply it to the invoice. "
		} else {
			text += "Nothing was charged and nothing changed. "
		}
		text += "The invoice gets no new autopay charge until this is checked. Check the charge with the payment module and apply the deposit to the invoice if it belongs there, then mark it as checked on the autopay page. Togavsu then asks the payment module to cancel the old schedule and finishes the check only once the module confirms it won't run."
		if paid {
			text += " Since the module reported money for this charge, autopay won't charge this invoice again after the check; apply the deposit by hand."
		}
	case attentionConflict:
		if why.reuse != "" {
			logText = name + " reported charge " + c.ScheduledID + " for invoice " + inv.Number + " paid with transaction " + tx + ", which Togavsu already holds as a payment that " + why.reuse +
				". It isn't this charge's trust deposit, so the charge wasn't marked paid, nothing more was recorded, and it was set aside for staff to check."
			text = name + " reported the autopay charge for invoice " + inv.Number + " paid, with a transaction Togavsu already holds as a " + name + " payment. That payment " + why.reuse +
				", so it isn't this charge's trust deposit. Togavsu didn't mark the charge paid, recorded nothing more for it and applied nothing to invoice " + inv.Number +
				". The invoice gets no new autopay charge until this is checked. Reconcile that payment with the payment module, then mark the charge as checked on the autopay page."
			if strings.Contains(why.reuse, "pending") {
				text += " The pending payment posts its own trust deposit if the payment module completes it; apply it to the invoice by hand if it belongs there."
			}
			if scheduleMayRun(AutopayCharge{AttentionCode: attentionConflict, Status: c.Status, Processor: c.Processor}) {
				text += checkedCancelText
			}
			break
		}
		if !why.charge.IsZero() {
			held := "another autopay charge on this matter"
			if oc, err := s.chargeRow(ctx, why.charge, false); err == nil && oc != nil {
				if oi, err := s.invoice(ctx, oc.InvoiceID); err == nil {
					held = "the autopay charge for invoice " + oi.Number + " on this matter"
				}
			}
			logText = name + " reported charge " + c.ScheduledID + " for invoice " + inv.Number + " paid with transaction " + tx + ", which Togavsu already recorded for " + held +
				". Nothing more was recorded for it, and it was set aside for staff to check."
			text = name + " reported the autopay charge for invoice " + inv.Number + " paid with a transaction that Togavsu already recorded for " + held +
				". A transaction is recorded once, so Togavsu recorded nothing more for it and didn't apply anything to invoice " + inv.Number + ". The invoice gets no new autopay charge until this is checked. Check the transaction with the payment module, then mark it as checked on the autopay page."
			if scheduleMayRun(AutopayCharge{AttentionCode: attentionConflict, Status: c.Status, Processor: c.Processor}) {
				text += checkedCancelText
			}
			break
		}
		logText = name + " reported charge " + c.ScheduledID + " for invoice " + inv.Number + " paid with transaction " + tx + ", which Togavsu already recorded as a trust deposit on another matter." +
			" Nothing was recorded for it here, and it was set aside for staff to check."
		text = name + " reported the autopay charge for invoice " + inv.Number + " paid with a transaction that Togavsu already recorded as a trust deposit on another matter." +
			" A transaction is deposited once, so Togavsu recorded nothing for it on this matter and didn't apply anything to the invoice. The invoice gets no new autopay charge until this is checked. Check the transaction with the payment module, then mark it as checked on the autopay page."
		if scheduleMayRun(AutopayCharge{AttentionCode: attentionConflict, Status: c.Status, Processor: c.Processor}) {
			text += checkedCancelText
		}
	default:
		logText = name + " reported charge " + c.ScheduledID + " for invoice " + inv.Number + " " + what + " (transaction " + tx +
			"), but Togavsu doesn't hold it as scheduled for autopay " + string(ap.ID) + ". It was set aside for staff to check."
		text = name + " reported an autopay charge " + what + " for invoice " + inv.Number + " that Togavsu doesn't hold as scheduled for this autopay. Most likely it ran a charge that was cancelled, or one it set up for an autopay that was turned off or replaced. "
		if paid {
			text += "Togavsu recorded the " + dollars(domain.Cents(in.AmountCents)) + " it charged as a trust deposit on the matter, once, but didn't apply it to the invoice. "
		} else {
			text += "Nothing was charged and nothing changed. "
		}
		if heldPaid {
			text += "This charge was held for staff to check, and the module has now reported money for it, so the charge is marked paid and autopay won't charge this invoice again; apply the deposit to the invoice by hand if it belongs there. "
		}
		if endedPaid {
			text += "The module ran this charge after Togavsu cancelled it. The charge is marked paid, so autopay won't charge this invoice again, and Togavsu cancels any newer autopay charge scheduled for the invoice; apply the deposit to the invoice by hand if it belongs there, or refund it. "
		}
		if changedPaid {
			text += "This charge was scheduled from the card or bank account of an autopay that was turned off or replaced, so it isn't a payment under the autopay now in place. The charge is marked paid, so autopay won't charge this invoice again; apply the deposit to the invoice by hand if it belongs there, or refund it. "
		}
		text += "Check the charge with the payment module, then mark it as checked on the autopay page."
	}
	s.logPaymentError(ctx, ap.MatterID, "PAY-AUTOPAY-ASIDE", logText)
	s.sendAutopayAttention(ctx, ap, title, text+"\nScheduled charge id: "+c.ScheduledID+"\nTransaction id: "+tx)
	return nil
}

// autopayPaymentsByReference are the payments, on any matter, that processor recorded with
// transaction as their reference: money already recorded another way than an autopay
// deposit (invoice_autopay_deposits), such as a portal payment the module reported. It
// reads every matter, so a transaction recorded on another matter is never deposited here
// a second time.
func (s *Service) autopayPaymentsByReference(t *txn, processor, transaction string) ([]Payment, error) {
	if pg, ok := s.d.Store.(*Postgres); ok {
		rows, err := audit.Conn(t.ctx, pg.pool).QueryContext(t.ctx, `SELECT id FROM billing_records WHERE kind = $1
 AND body::jsonb->>'Source' = $2 AND body::jsonb->>'ReferenceNumber' = $3 ORDER BY id`, kindPayment, processor, transaction)
		if err != nil {
			return nil, err
		}
		ids, err := scanIDs(rows)
		if err != nil {
			return nil, err
		}
		out := make([]Payment, 0, len(ids))
		for _, id := range ids {
			p, err := s.payment(t.ctx, id)
			if err != nil {
				return nil, err
			}
			out = append(out, p)
		}
		return out, nil
	}
	pays, _, err := findOf[Payment](t.ctx, s.d.Store, kindPayment, Where{})
	if err != nil {
		return nil, err
	}
	var out []Payment
	for _, p := range pays {
		if p.Source == processor && p.ReferenceNumber == transaction {
			out = append(out, p)
		}
	}
	return out, nil
}

// reuseConflict: the processor's transaction is already recorded as a payment that isn't
// this charge's trust deposit (reusedDepositMisfit), or as a deposit a set-aside event
// recorded for another charge (depositAsideElsewhere), so the charge isn't marked paid with
// it, nothing is posted or applied, and the charge is flagged transaction_conflict for
// staff to reconcile.
type reuseConflict struct {
	// Why says, in plain words that name no other matter, how the payment differs: it
	// "is still pending with the processor", "went to the operating account", and so on.
	Why string
}

func (e *reuseConflict) Error() string {
	return "billing: the processor transaction is already recorded as a payment that " + e.Why
}

// reusedDepositMisfit says why pay, a payment already recorded with the processor's
// transaction, isn't the trust deposit of the charge in is recorded for, or "" when it is:
// a completed trust deposit on the autopay's matter, for its client and for the amount
// charged, in the trust account the autopay's source payment went to (depositMisfit),
// with its trust ledger entry posted, no refund, no payment plan, and held by
// nothing else in autopay (no other transaction's deposit, no charge and no autopay
// source). The other matter is never named, and nothing about a payment on another matter
// is read past that fact.
func (s *Service) reusedDepositMisfit(t *txn, ap InvoiceAutopay, in paidCharge, pay Payment) (string, error) {
	if why := depositMisfit(ap, in, pay); why != "" {
		return why, nil
	}
	switch {
	case pay.TrustEntryID.IsZero():
		return "has no trust ledger entry posted", nil
	case positive(int64(pay.RefundedCents)) || pay.RefundStartedAt != nil || pay.RefundedAt != nil:
		return "was refunded, in part or in full", nil
	case !pay.PlanID.IsZero():
		return "belongs to a payment plan", nil
	}
	pending, err := s.refundedPending(t.ctx, pay.ID)
	if err != nil {
		return "", err
	}
	if positive(int64(pending)) {
		return "has a refund pending", nil
	}
	var held string
	err = s.apConn(t.ctx).QueryRowContext(t.ctx, `SELECT CASE
 WHEN EXISTS (SELECT 1 FROM invoice_autopay_deposits WHERE payment_id = $1) THEN 'deposit'
 WHEN EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE payment_id = $1) THEN 'charge'
 WHEN EXISTS (SELECT 1 FROM invoice_autopay WHERE source_payment_id = $1) THEN 'source'
 ELSE '' END`, string(pay.ID)).Scan(&held)
	if err != nil {
		return "", err
	}
	switch held {
	case "deposit":
		return "is already recorded as the deposit of another transaction", nil
	case "charge":
		return "is already recorded for another autopay charge", nil
	case "source":
		return "is the payment that turned an autopay on", nil
	}
	return "", nil
}

// depositMisfit says why pay, a payment an autopay path would reuse as the deposit of the
// charge in is recorded for, isn't that money, or "" when it may be: a completed trust
// deposit on the autopay's matter, for its client and the amount charged, in the trust
// account in records the money in (the autopay's source payment's account). Every reuse
// checks this before a charge is marked paid with the payment or the payment is applied,
// since the application draws from the payment's trust account. The other matter or
// account is never named.
func depositMisfit(ap InvoiceAutopay, in paidCharge, pay Payment) string {
	switch {
	case pay.MatterID != ap.MatterID:
		return "is recorded on another matter"
	case pay.ContactID != ap.ContactID:
		return "is recorded for another client on this matter"
	case pay.Status == PayPending:
		return "is still pending with the processor"
	case pay.Status == PayFailed:
		return "failed"
	case pay.Status == PayReversed:
		return "was reversed"
	case pay.Status != PayCompleted:
		return "isn't completed"
	case pay.Destination != DestTrust:
		return "went to the operating account, not to trust"
	case pay.AmountCents != in.AmountCents:
		return "is for " + dollars(pay.AmountCents) + ", not the " + dollars(in.AmountCents) + " charged"
	case in.TrustID.IsZero() || pay.TrustAccountID != in.TrustID:
		return "is in another trust account than the one the autopay's source payment went to"
	}
	return ""
}

// sendAutopayAttention emails and notifies the matter's responsible attorney and admins,
// inside the wall. It runs after the recording transaction commits.
func (s *Service) sendAutopayAttention(ctx context.Context, ap InvoiceAutopay, title, text string) {
	s.sendMatterAttention(ctx, ap.MatterID, ap.ContactID, title, text, "/billing/autopay/"+string(ap.ID))
}

// sendMatterAttention is sendAutopayAttention for matter and contact, with the notice
// linking to link.
func (s *Service) sendMatterAttention(ctx context.Context, matter, contact domain.ID, title, text, link string) {
	m, err := s.d.Practice.Matter(ctx, matter)
	if err != nil {
		return
	}
	client := ""
	if ct, err := s.d.Practice.Contact(ctx, contact); err == nil {
		client = ct.FullName
	}
	to, ids := s.planStaff(ctx, matter, settings.PlanNotifyAttorneyAndAdmins)
	s.mailPlan(ctx, to, title+" on "+m.Number, fmt.Sprintf("%s\n\nClient: %s\nMatter: %s, %s\nTime: %s\n", text, client, m.Number, m.Name, s.now().UTC().Format(time.RFC3339)))
	if s.plans.Notify != nil && len(ids) > planZero {
		if err := s.plans.Notify(ctx, ids, "invoice_autopay_attention", title, link, matter); err != nil {
			logPlan("notice: %v", err)
		}
	}
}

// abandonedCharge is the charge an abandoned schedule_invoice call made, when the module
// reports a scheduled id the core never recorded: the call got no answer and its autopay
// was turned off or replaced before it could be sent again, but the module had scheduled
// it and has now run it. The event's autopay, invoice, amount and date must match the
// call. The row isn't saved yet; setAsideCharge saves it, cancelled, with the event.
func (s *Service) abandonedCharge(ctx context.Context, module string, in ModuleOccurrence) (*AutopayCharge, string, error) {
	var call autopayCall
	var amount int64
	err := s.apConn(ctx).QueryRowContext(ctx, `SELECT `+callColumns+` FROM invoice_autopay_module_calls WHERE status = 'abandoned' AND operation = 'schedule_invoice'
 AND charge_id = '' AND module_id = $1 AND autopay_id = $2 AND invoice_id = $3 AND amount_cents = $4 AND scheduled_for = $5::date ORDER BY created_at DESC LIMIT 1`,
		module, optString(in.AutopayID), optString(in.InvoiceID), in.AmountCents, in.DueOn).
		Scan(&call.RequestID, &call.Module, &call.Operation, &call.AutopayID, &call.InvoiceID, &call.ChargeID, &amount, &call.ScheduledFor, &call.State)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	inv, err := s.invoice(ctx, call.InvoiceID)
	if err != nil {
		return nil, "", err
	}
	c, err := s.unheldCharge(call.AutopayID, inv, module, optString(in.ScheduledID), domain.Cents(amount), call.ScheduledFor)
	return c, call.RequestID, err
}

// strayCheck answers an event that names a scheduled id the core never recorded and no
// saved call made: 403 when the autopay isn't recorded with module, so the module learns
// nothing more; the caller answers 404 otherwise. Nothing is recorded either way.
func (s *Service) strayCheck(ctx context.Context, module string, in ModuleOccurrence) error {
	ap, err := s.autopayRow(ctx, domain.ID(optString(in.AutopayID)), false)
	if err != nil {
		return domain.NotFound("invoice_autopay_charge")
	}
	if processorOf(ap.Processor) != module {
		return domain.Forbidden("This autopay isn't recorded with this payment module, so its events aren't accepted.")
	}
	logPlan("autopay %s: %s reported scheduled charge %s, which Togavsu never asked it to make; the event was refused and nothing was recorded", ap.ID, module, optString(in.ScheduledID))
	return nil
}

// heldSchedule is a schedule_unknown charge saved by holdUnknownIn, with its invoice, for
// the email sent once it commits.
type heldSchedule struct {
	charge AutopayCharge
	inv    Invoice
}

// holdUnknownIn records, in t, that a schedule call's outcome is unknown: a cancelled charge
// row with attention schedule_unknown and the scheduled id "unknown:" and the call's
// request_id, saved once. It goes in the same transaction that answers or abandons the
// call, so the call never ends without its hold. syncInvoice gives the invoice no new
// schedule while it stands, so a charge the processor may hold is never doubled by
// another one. It returns the hold it saved, or nil if one was already there.
func (s *Service) holdUnknownIn(t *txn, call autopayCall) (*heldSchedule, error) {
	inv, err := s.invoice(t.ctx, call.InvoiceID)
	if err != nil {
		return nil, err
	}
	id, err := s.d.NewID()
	if err != nil {
		return nil, err
	}
	now := s.now()
	c := AutopayCharge{ID: id, AutopayID: call.AutopayID, InvoiceID: inv.ID, MatterID: inv.MatterID, ScheduledID: "unknown:" + call.RequestID,
		Processor: processorOf(call.Module), AmountCents: call.AmountCents, ScheduledFor: call.ScheduledFor, Status: AutopayChargeCancelled,
		AttentionCode: attentionScheduleUnknown, CreatedAt: now, UpdatedAt: now}
	if c.ScheduledFor == "" {
		c.ScheduledFor = s.today(t.ctx)
	}
	have, err := s.queryCharges(t.ctx, `WHERE processor = $1 AND scheduled_id = $2`, c.Processor, c.ScheduledID)
	if err != nil || len(have) > 0 {
		return nil, err
	}
	if err := s.insertCharge(t.ctx, c); err != nil {
		return nil, err
	}
	if err := t.created(AutopayChargeRecord, c.ID, chargeAudit(c), "Autopay "+string(c.AutopayID)+": the schedule asked for invoice "+inv.Number+" may be held by the processor"); err != nil {
		return nil, err
	}
	return &heldSchedule{charge: c, inv: inv}, nil
}

// unknownScheduleEmail asks the responsible attorney, within the wall, to check a module
// for a schedule_unknown hold. LawPay's is emailed by finishLawPaySchedule.
func (s *Service) unknownScheduleEmail(ctx context.Context, h heldSchedule) {
	c, inv := h.charge, h.inv
	if c.Processor == BuiltinLawPay {
		return
	}
	m, err := s.d.Practice.Matter(ctx, inv.MatterID)
	if err != nil || !s.autopayWallOK(ctx, m.ResponsibleAttorneyID, m.ID) {
		return
	}
	name := s.autopayProcessorName(ctx, c.Processor)
	s.autopayMail(ctx, s.attorneyEmail(ctx, m), "Check "+name+" for the autopay of invoice "+inv.Number, fmt.Sprintf(
		"Togavsu asked %s to schedule the autopay charge of %s for invoice %s on %s %s, set for %s, and got no answer before the autopay changed. %s may hold that charge or may have run it. Togavsu records it if %s reports it, and gives the invoice no new autopay charge until you check. Check the charge with %s, then mark it as checked in Togavsu under Money > Payments > Invoice autopay and choose the answer that matches: %s collected the charge, or %s confirmed it won't run. Only the second lets autopay schedule the invoice again.",
		name, dollars(c.AmountCents), inv.Number, m.Number, m.Name, c.ScheduledFor, name, name, name, name, name))
}

// unheldCharge is a charge row, cancelled, for a scheduled charge the core never held.
func (s *Service) unheldCharge(autopay domain.ID, inv Invoice, module, scheduled string, amount domain.Cents, on string) (*AutopayCharge, error) {
	id, err := s.d.NewID()
	if err != nil {
		return nil, err
	}
	now := s.now()
	return &AutopayCharge{ID: id, AutopayID: autopay, InvoiceID: inv.ID, MatterID: inv.MatterID, ScheduledID: scheduled, Processor: module,
		AmountCents: amount, ScheduledFor: on, Status: AutopayChargeCancelled, CreatedAt: now, UpdatedAt: now}, nil
}

// adoptCharge saves a charge abandonedCharge found, in the event's
// transaction, and ties its call, if any, to it so it is adopted once.
func (s *Service) adoptCharge(t *txn, c AutopayCharge, request string) error {
	if request != "" {
		if _, err := s.apConn(t.ctx).ExecContext(t.ctx, `UPDATE invoice_autopay_module_calls SET charge_id = $2, updated_at = $3 WHERE request_id = $1`,
			request, string(c.ID), s.now()); err != nil {
			return err
		}
	}
	if err := s.insertCharge(t.ctx, c); err != nil {
		return err
	}
	return t.created(AutopayChargeRecord, c.ID, chargeAudit(c), "Autopay "+string(c.AutopayID)+" charge "+c.ScheduledID+" recorded from the payment module's event")
}

// autopayChanged reports whether the charge was recorded after its autopay was turned off
// or replaced (recordScheduledCall marks it autopay_changed): it never counts as a current
// autopay payment, so money reported for it is set aside and applied to no invoice. It
// reads in ctx's transaction, if any.
func (s *Service) autopayChanged(ctx context.Context, charge domain.ID) (bool, error) {
	var changed bool
	err := s.apConn(ctx).QueryRowContext(ctx, `SELECT autopay_changed FROM invoice_autopay_charges WHERE id = $1`, string(charge)).Scan(&changed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return changed, err
}

// moduleCharge is the charge module scheduled with that scheduled id, if any.
func (s *Service) moduleCharge(ctx context.Context, module, scheduled string) (*AutopayCharge, error) {
	return first(s.queryCharges(ctx, `WHERE processor = $1 AND scheduled_id = $2`, module, scheduled))
}

// What staff found when they checked a schedule_unknown hold with its processor, the
// outcome MarkAutopayChargeChecked needs for one.
const (
	// CheckedCollected: the processor collected the charge. The hold is marked paid, so
	// autopay never schedules the invoice again; staff apply the money they recorded.
	CheckedCollected = "collected"
	// CheckedNotCharged: the processor confirmed the charge won't run, so the invoice may
	// be scheduled again.
	CheckedNotCharged = "not_charged"
)

// errCheckedOutcome is the plain refusal of a schedule_unknown check with no outcome.
func errCheckedOutcome() error {
	return domain.Invalid("outcome", "Say what the processor did with this charge: collected, if it charged it, or not_charged, if it confirmed the charge won't run.")
}

// MarkAutopayChargeChecked records that staff checked a scheduled module charge shown as
// needing attention. A charge the module didn't know is marked cancelled; a charge whose
// fate the module couldn't tell goes back to scheduled, and the invoice is compared with
// it again. The module's occurrence event, when one comes, is still recorded. A charge set
// aside keeps its status and its money stays where it was recorded; only the flag goes.
// A scheduled occurrence_mismatch or transaction_conflict charge is finished only once its
// module confirms that the old schedule won't run (cancelCheckedSchedule); until then the
// check is refused and the flag stays, so the charge still holds its invoice and a stop
// still cancels it. Either flag is then marked paid when any event the module reported for
// the charge set money aside as a trust deposit on its matter (paidAside), so autopay never
// schedules that invoice again and staff apply the deposit by hand, and cancelled
// otherwise, so the invoice may be scheduled anew. The flag names only the latest such
// event, so a conflict can follow a mismatch whose money was set aside; a conflict's own
// event records no money. An already_charged answer with no money recorded for the charge
// means the schedule ran with a payment Togavsu doesn't hold, which the module may never
// report again: the charge is marked paid with its flag kept, so autopay never schedules
// the invoice again, and the check answers 409 asking staff to record the payment and
// check it again; that next check finds no live schedule and only clears the flag. A
// cancel_not_found or cancel_unknown charge for which an earlier event set money aside
// (cancelFlagAside) is settled the same way as a mismatch whose money was set aside: the
// old schedule is cancelled with the module first, then the charge is marked paid. A
// mismatch or conflict whose
// module already confirmed a cancel sent by a stop or a sync (cancelledFlagged) is already
// marked paid or cancelled; the check sends no second cancel and only clears its flag,
// which frees a cancelled charge's invoice to be scheduled again.
// A schedule_unknown hold needs outcome, what the processor did: CheckedCollected marks
// the hold paid, so autopay never schedules that invoice again and a payment staff
// recorded by hand can't be charged a second time; CheckedNotCharged lets the invoice be
// scheduled again. outcome is ignored for any other flag.
func (s *Service) MarkAutopayChargeChecked(ctx context.Context, p domain.Principal, autopay, charge domain.ID, outcome string) (InvoiceAutopay, error) {
	if err := s.autopayReady(); err != nil {
		return InvoiceAutopay{}, err
	}
	a, err := s.autopayRow(ctx, autopay, false)
	if err != nil {
		return InvoiceAutopay{}, err
	}
	if ClientOnly(p) {
		return InvoiceAutopay{}, domain.NotFound("invoice_autopay")
	}
	if err := s.autopayAccess(ctx, p, a, domain.ActionWrite); err != nil {
		return InvoiceAutopay{}, err
	}
	c, err := s.chargeRow(ctx, charge, false)
	if err != nil {
		return InvoiceAutopay{}, err
	}
	if c == nil || c.AutopayID != a.ID {
		return InvoiceAutopay{}, domain.NotFound("invoice_autopay_charge")
	}
	if c.AttentionCode == "" {
		return s.GetAutopay(ctx, p, autopay)
	}
	if outcome != "" && outcome != CheckedCollected && outcome != CheckedNotCharged {
		return InvoiceAutopay{}, errCheckedOutcome()
	}
	if c.AttentionCode == attentionScheduleUnknown && outcome == "" {
		return InvoiceAutopay{}, errCheckedOutcome()
	}
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	// settled is the module's answer to the check's cancel of a scheduled occurrence_mismatch
	// or transaction_conflict charge: cancelled, not_found or already_charged, each saying
	// the old schedule won't run. It is sent before the check's transaction, read again
	// under the lock.
	settled := ""
	if live, err := s.chargeRow(ctx, charge, false); err != nil {
		return InvoiceAutopay{}, err
	} else if live != nil {
		mayRun, err := s.asideMayRun(ctx, *live)
		if err != nil {
			return InvoiceAutopay{}, err
		}
		if mayRun {
			if settled, err = s.cancelCheckedSchedule(ctx, *live); err != nil {
				return InvoiceAutopay{}, err
			}
		}
	}
	// ran is set when the module answered already_charged and Togavsu holds no money for
	// the charge: the charge is marked paid with its flag kept, and the check answers 409.
	ran := false
	name := s.autopayProcessorName(ctx, c.Processor)
	err = s.write(ctx, p, func(t *txn) error {
		row, err := s.chargeRow(t.ctx, charge, true)
		if err != nil || row == nil || row.AttentionCode == "" {
			return err
		}
		before := *row
		why := "Staff checked the charge with the payment module"
		mayRun, err := s.asideMayRun(t.ctx, *row)
		if err != nil {
			return err
		}
		if mayRun {
			if settled == "" {
				// The charge became a live flagged schedule after it was read; no cancel was
				// sent.
				return domain.Conflict("This autopay charge changed while it was being checked. Try again.")
			}
			// The flag names only the latest set-aside occurrence: a later one replaces it
			// (setAsideCharge), as a transaction another charge holds turns an
			// occurrence_mismatch whose money was set aside into a transaction_conflict. So
			// the deposits the charge's events recorded decide (paidAside), whatever the
			// flag now says.
			aside, err := s.paidAside(t.ctx, row.ID)
			if err != nil {
				return err
			}
			switch {
			case aside:
				// The module reported money for this charge, recorded as a set-aside trust
				// deposit. Marked paid, the charge keeps autopay from ever scheduling the
				// invoice again (syncInvoice), so that money is never charged a second time;
				// staff apply the deposit to the invoice by hand.
				row.Status = AutopayChargePaid
				why = "Staff checked a charge the payment module reported in a way that didn't count as its scheduled payment. " + name + " confirmed the old schedule won't run (" + settled +
					"), and the money it reported for this charge stays set aside as a trust deposit on the matter, so the charge is marked paid and autopay schedules nothing more for the invoice"
			case settled == "already_charged":
				// The module says the schedule ran, but Togavsu holds no money for the charge:
				// the only report is a failure, or a transaction recorded elsewhere, which the
				// module may never report again. The schedule is over, so the charge is marked
				// paid, as a schedule_unknown hold marked collected is, and autopay never
				// charges the invoice again. The flag stays for staff to record the payment by
				// hand; the next check finds no live schedule and only clears it. A payment the
				// module reports later is set aside on the paid charge, once.
				row.Status, row.UpdatedAt, ran = AutopayChargePaid, s.now(), true
				if err := s.updateCharge(t.ctx, *row); err != nil {
					return err
				}
				return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), "Staff checked a flagged charge. "+name+
					" says its old schedule already ran, but Togavsu holds no payment for this charge, so the charge is marked paid, keeps its flag until staff record the payment and check it again, and autopay schedules nothing more for the invoice")
			case row.AttentionCode == attentionConflict:
				// The conflicting transaction is recorded elsewhere, so it can't show this
				// schedule ran, and no earlier event set money aside for the charge; the
				// module's answer to the cancel is what ends it.
				row.Status = AutopayChargeCancelled
				why = "Staff checked a charge the payment module reported paid with a transaction Togavsu already recorded elsewhere. " + name + " confirmed the old schedule won't run (" + settled +
					"), so the charge is marked cancelled, nothing is recorded for that transaction here, and the invoice may be scheduled again"
			default:
				row.Status = AutopayChargeCancelled
				why = "Staff checked a charge whose reported amount or date didn't match its schedule. " + name + " confirmed the old schedule won't run (" + settled +
					") and reported no money for it, so the charge is marked cancelled and the invoice may be scheduled again"
			}
		}
		if row.AttentionCode == attentionCancelNotFound && row.Status == AutopayChargeScheduled {
			row.Status = AutopayChargeCancelled
			why += "; the module doesn't hold it, so it is marked cancelled"
		}
		if row.AttentionCode == attentionSetAside {
			why += "; the charge it reported stays set aside"
		}
		if row.AttentionCode == attentionConflict && row.Status != AutopayChargeScheduled {
			// A conflict on a charge no longer held as scheduled only loses its flag; a
			// scheduled one is cancelled above, once its module confirms the schedule ended.
			// One a stop or a sync already cancelled with its module (cancelledFlagged) gets
			// no second cancel, and the invoice may now be scheduled again.
			why += "; nothing was recorded for the transaction it reported"
		}
		if row.AttentionCode == attentionConflict && processorOf(row.Processor) == BuiltinLawPay && (row.Status == AutopayChargeScheduled || row.Status == AutopayChargeFailed) {
			// LawPay reported the charge paid with a transaction already held as a payment
			// that isn't its trust deposit (flagReusedPayment). LawPay collected it, so the
			// charge is marked paid: the reads stop and autopay never schedules the invoice
			// again, so that money is never charged a second time. Staff reconcile the
			// payment and apply the money by hand.
			row.Status = AutopayChargePaid
			why = "Staff checked a charge LawPay reported paid with a transaction Togavsu already holds as a payment that isn't this charge's trust deposit. LawPay collected it, so the charge is marked paid, nothing is recorded or applied for it here, and autopay schedules nothing more for the invoice"
		}
		if row.AttentionCode == attentionAmountUnknown && (row.Status == AutopayChargeScheduled || row.Status == AutopayChargeFailed) {
			// LawPay reported the charge paid without the amount it collected
			// (flagUnknownAmount). It collected it, so the charge is marked paid: the reads
			// stop and autopay never schedules the invoice again. Staff record the money by
			// hand.
			row.Status = AutopayChargePaid
			why = "Staff checked a charge LawPay reported paid without the amount it collected. LawPay collected it, so the charge is marked paid, nothing is recorded or applied for it here, and autopay schedules nothing more for the invoice"
		}
		if row.AttentionCode == attentionMismatch && row.Status != AutopayChargeScheduled {
			// A mismatch a stop or a sync already cancelled with its module (cancelledFlagged)
			// is already marked paid, when its money was set aside, or cancelled; it only
			// loses its flag, and no second cancel is sent.
			why += "; the module already confirmed its old schedule won't run, so the charge stays " + row.Status
		}
		if row.AttentionCode == attentionScheduleUnknown {
			switch outcome {
			case CheckedCollected:
				// The processor charged it, and staff record that money by hand. Marked paid,
				// the hold keeps autopay from ever scheduling the invoice again (syncInvoice),
				// so a deposit not yet applied to the invoice is never charged a second time.
				row.Status = AutopayChargePaid
				why = "Staff checked the processor for a schedule whose outcome was unknown: it collected the charge, so the charge is marked paid and autopay schedules nothing more for the invoice"
			case CheckedNotCharged:
				why = "Staff checked the processor for a schedule whose outcome was unknown: it confirmed the charge won't run, so the invoice may be scheduled again"
			default:
				return errCheckedOutcome()
			}
		}
		row.AttentionCode, row.UpdatedAt = "", s.now()
		if err := s.updateCharge(t.ctx, *row); err != nil {
			return err
		}
		if err := t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), why); err != nil {
			return err
		}
		if err := t.event(EventAutopayChargeChecked, AutopayChargeRecord, row.ID, row.MatterID, "Autopay charge of "+dollars(row.AmountCents)+" checked", false); err != nil {
			return err
		}
		return s.saveSentSync(t.ctx, row.InvoiceID)
	})
	if err != nil {
		return InvoiceAutopay{}, err
	}
	if ran {
		return InvoiceAutopay{}, &PaymentError{Message: name + " says this charge's schedule already ran, but Togavsu holds no payment for it. The charge is now marked paid, so autopay never charges this invoice again, and it stays flagged. Check the payment with " +
			name + " and record it by hand if it belongs to this invoice (if " + name + " reports it later, Togavsu records it once as a trust deposit set aside on the matter), then mark the charge as checked again.",
			Code: "autopay_cancel_failed", HTTPStatus: http.StatusConflict}
	}
	// The invoice was sent before, so it may get a new schedule now. One that waits for
	// the autopay's module gets its work saved, as a sent invoice, for the minute tick.
	err = s.runAutopaySync(ctx, c.InvoiceID)
	if err != nil {
		logPlan("autopay %s: invoice %s: %v", a.ID, c.InvoiceID, err)
	}
	return s.GetAutopay(ctx, p, autopay)
}

// scheduleMayRun reports whether c is a module charge still held as scheduled that is
// flagged occurrence_mismatch or transaction_conflict: the module reported an occurrence
// for it that didn't count as that schedule's payment (its amount or date didn't match,
// or its transaction is already recorded on another matter or for another charge), so its
// schedule may still run on the stored date. A check cancels that schedule with the
// module before it frees the invoice (cancelCheckedSchedule). LawPay pushes no
// occurrences, so no LawPay charge carries either flag.
func scheduleMayRun(c AutopayCharge) bool {
	return (c.AttentionCode == attentionMismatch || c.AttentionCode == attentionConflict) && c.Status == AutopayChargeScheduled && processorOf(c.Processor) != BuiltinLawPay
}

// cancelFlagAside reports whether c is a scheduled module charge flagged cancel_not_found
// or cancel_unknown for which an earlier event set money aside as a trust deposit on its
// matter (paidAside). A cancel's not_found or outcome_unknown answer replaces the charge's
// flag (setChargeAttentionIn), so it may have replaced the occurrence_mismatch or
// transaction_conflict flag whose event set that money aside. The deposit still decides:
// the check cancels the old schedule with the module first and then marks the charge paid,
// as it marks a mismatch whose money was set aside, so autopay never schedules the
// invoice for that amount again.
func (s *Service) cancelFlagAside(ctx context.Context, c AutopayCharge) (bool, error) {
	if (c.AttentionCode != attentionCancelNotFound && c.AttentionCode != attentionCancelUnknown) || c.Status != AutopayChargeScheduled || processorOf(c.Processor) == BuiltinLawPay {
		return false, nil
	}
	return s.paidAside(ctx, c.ID)
}

// asideMayRun reports whether c is a flagged module schedule that a check, or a confirmed
// cancel from a stop or a sync, must settle by what the module reported for it:
// scheduleMayRun, or cancelFlagAside.
func (s *Service) asideMayRun(ctx context.Context, c AutopayCharge) (bool, error) {
	if scheduleMayRun(c) {
		return true, nil
	}
	return s.cancelFlagAside(ctx, c)
}

// cancelledFlagged marks, in t, a scheduled occurrence_mismatch or transaction_conflict
// charge whose module confirmed a cancel sent outside a staff check: by a stop, or a
// sync or the minute tick sending that cancel again. The schedule won't run, but staff
// haven't checked what the module reported, so the charge keeps its flag. A charge for
// which any earlier event set money aside as a trust deposit (paidAside), whichever flag
// it carries now, is marked paid, as the check marks it, so autopay never schedules the
// invoice again and that money is never charged a second time. Any other flagged charge
// is marked cancelled, and its flag holds the
// invoice from a new schedule until staff mark it checked (syncInvoice), which then only
// clears the flag. It returns the audit reason.
func (s *Service) cancelledFlagged(t *txn, row *AutopayCharge, reason string) (string, error) {
	name := s.autopayProcessorName(t.ctx, row.Processor)
	// The deposits the charge's events recorded decide, whatever the flag now says: a later
	// occurrence may have replaced the flag of the one that set the money aside.
	aside, err := s.paidAside(t.ctx, row.ID)
	if err != nil {
		return "", err
	}
	if aside {
		row.Status = AutopayChargePaid
		return reason + ". " + name + " confirmed the old schedule won't run, and the money it reported for this charge stays set aside as a trust deposit on the matter, " +
			"so the charge is marked paid, keeps its flag for staff to check, and autopay schedules nothing more for the invoice", nil
	}
	row.Status = AutopayChargeCancelled
	return reason + ". " + name + " confirmed the old schedule won't run, so the charge is marked cancelled and keeps its flag, " +
		"and the invoice gets no new schedule until staff mark it checked", nil
}

// paidAside reports whether money the module reported for the charge is held as a trust
// deposit on the charge's matter: a paid occurrence set aside for the charge recorded a
// deposit (setAsideCharge saves its transaction on the event row), that deposit is on the
// charge's matter (invoice_autopay_deposits), no other charge holds its transaction, and
// its payment is a completed trust deposit. A set-aside event that recorded nothing here,
// such as a transaction_conflict whose transaction is recorded on another matter or for
// another charge, never counts, even after a later occurrence flags the charge
// occurrence_mismatch. A deposit an earlier event recorded still counts after a later
// event replaced the charge's flag, so the check and a confirmed cancel ask this for every
// flagged charge, not only one flagged occurrence_mismatch.
func (s *Service) paidAside(ctx context.Context, charge domain.ID) (bool, error) {
	rows, err := s.apConn(ctx).QueryContext(ctx, `SELECT d.payment_id, c.matter_id FROM invoice_autopay_module_events e
JOIN invoice_autopay_charges c ON c.id = e.charge_id
JOIN invoice_autopay_deposits d ON d.processor = e.module_id AND d.transaction_id = e.deposit_transaction_id AND d.matter_id = c.matter_id
WHERE e.charge_id = $1 AND e.set_aside AND e.event = $2 AND e.deposit_transaction_id <> ''
AND NOT EXISTS (SELECT 1 FROM invoice_autopay_charges o WHERE o.id <> c.id AND o.processor = e.module_id AND o.lawpay_transaction_id = d.transaction_id)
ORDER BY d.payment_id`, string(charge), EventModulePlanPaid)
	if err != nil {
		return false, err
	}
	type deposit struct{ payment, matter domain.ID }
	var found []deposit
	for rows.Next() {
		var payment, matter string
		if err := rows.Scan(&payment, &matter); err != nil {
			_ = rows.Close()
			return false, err
		}
		found = append(found, deposit{domain.ID(payment), domain.ID(matter)})
	}
	if err := firstErr(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	for _, d := range found {
		pay, err := s.payment(ctx, d.payment)
		if notFound(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		if pay.MatterID == d.matter && pay.Status == PayCompleted && pay.Destination == DestTrust {
			return true, nil
		}
	}
	return false, nil
}

// checkedCancelText tells staff, in the email for a scheduled transaction_conflict charge,
// that a check cancels the old schedule with the module first.
const checkedCancelText = " Togavsu then asks the payment module to cancel the old schedule and finishes the check only once the module confirms it won't run."

// checkedCancelState is the call_state of the cancel_scheduled a staff check sends. It
// never equals a charge's cancelCallState, so a sync abandons the call instead of sending
// it again through cancelCharge: the check that sent it decides what the charge is, and
// the next check sends a new one.
func checkedCancelState(c AutopayCharge) string { return "checked:" + cancelCallState(c) }

// cancelCheckedSchedule asks a scheduled occurrence_mismatch or transaction_conflict
// charge's module to cancel its schedule (cancel_scheduled) when staff mark the charge
// checked, since the reported occurrence wasn't that schedule's payment and the schedule
// may still run on its stored date. The call is stored before it is sent and answered whatever comes back, so nothing
// sends it again on its own; the next check sends a new one. It returns the module's
// answer when that answer says the old schedule won't run: cancelled, not_found (the
// module holds no such schedule) or already_charged (it ran, and its occurrence event
// records the money). Any other answer, or none, or a module that can't be reached,
// confirms nothing: PAY-AUTOPAY-CANCEL is logged, the check is refused with 409
// autopay_cancel_failed, and the charge keeps its flag. The charge itself is left as it
// is here; the check's transaction marks it. Callers hold autopayMu.
func (s *Service) cancelCheckedSchedule(ctx context.Context, c AutopayCharge) (string, error) {
	ctx = audit.Detach(ctx)
	if _, err := s.retireAutopayCalls(ctx, c.InvoiceID); err != nil {
		return "", err
	}
	call, err := s.waitingCall(ctx, `operation = 'cancel_scheduled' AND charge_id = $1`, c.ID)
	if err != nil {
		return "", err
	}
	if call == nil {
		call = &autopayCall{Module: c.Processor, Operation: opCancelScheduled, AutopayID: c.AutopayID, InvoiceID: c.InvoiceID, ChargeID: c.ID, State: checkedCancelState(c)}
		if err := s.insertCall(ctx, call); err != nil {
			return "", err
		}
	}
	var result struct {
		ScheduledID string `json:"scheduled_id"`
		Status      string `json:"status"`
	}
	raw, code, err := s.sendAutopayCall(ctx, *call, map[string]any{"scheduled_id": c.ScheduledID}, func(raw json.RawMessage) bool {
		return json.Unmarshal(raw, &result) == nil && result.Status == AutopayChargeCancelled && result.ScheduledID == c.ScheduledID
	})
	outcome, said := code, "it answered "+code
	switch {
	case err != nil:
		outcome, said = outcomeUnknown, err.Error()
	case raw != nil:
		outcome = AutopayChargeCancelled
	}
	if aerr := s.answerCall(ctx, call.RequestID, outcome); aerr != nil {
		return "", aerr
	}
	switch outcome {
	case AutopayChargeCancelled, "not_found", "already_charged":
		return outcome, nil
	}
	name := s.autopayProcessorName(ctx, c.Processor)
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+": staff marked it checked, but "+name+
		" didn't confirm that its old schedule won't run, so it stays flagged: "+said)
	return "", &PaymentError{Message: name + " didn't confirm that the old schedule of this autopay charge won't run, so the charge stays flagged and autopay schedules nothing new for this invoice. Try again in a few minutes. If this keeps happening, check the charge with " +
		name + ".", Code: "autopay_cancel_failed", HTTPStatus: http.StatusConflict}
}
