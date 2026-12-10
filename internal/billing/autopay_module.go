package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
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
// whether a schedule_invoice was abandoned, so the invoice is compared as a sent one and
// may be scheduled again with a new request_id.
func (s *Service) retireAutopayCalls(ctx context.Context, invoice domain.ID) (bool, error) {
	ctx = audit.Detach(ctx)
	res, err := s.apConn(ctx).ExecContext(ctx, `UPDATE invoice_autopay_module_calls c SET status = 'abandoned', updated_at = $2
FROM invoice_autopay a WHERE c.invoice_id = $1 AND c.status = 'waiting' AND c.operation = 'schedule_invoice' AND a.id = c.autopay_id
 AND a.status || '/' || a.source_charge_id <> c.call_state`, invoice, s.now())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if _, err := s.apConn(ctx).ExecContext(ctx, `UPDATE invoice_autopay_module_calls c SET status = 'abandoned', updated_at = $2
FROM invoice_autopay_charges ch WHERE c.invoice_id = $1 AND c.status = 'waiting' AND c.operation = 'cancel_scheduled' AND ch.id = c.charge_id
 AND ch.status || '/' || ch.scheduled_id <> c.call_state`, invoice, s.now()); err != nil {
		return false, err
	}
	if n > int64(planZero) {
		logPlan("autopay: invoice %s: a schedule_invoice call that got no answer was for an autopay that is no longer active; it won't be sent again", invoice)
	}
	return n > int64(planZero), nil
}

// autopaySourceMu keeps a processor payment's create and status calls from turning on its
// autopay twice.
var autopaySourceMu sync.Mutex

// autopayFromProcessor turns on the autopay a client asked for with a processor payment,
// once the module records that payment completed with its own charge id as the
// reference_number. It runs once per payment; a failure leaves the payment as it is and
// is logged for the firm.
func (s *Service) autopayFromProcessor(ctx context.Context, grant ProcessorInit, pay Payment) {
	if grant.Autopay == nil || !s.autopayOn() || pay.Status != PayCompleted || pay.ReferenceNumber == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	autopaySourceMu.Lock()
	defer autopaySourceMu.Unlock()
	done, err := s.queryAutopay(ctx, `WHERE source_payment_id = $1`, pay.ID)
	if err != nil || len(done) > 0 {
		if err != nil {
			logPlan("autopay from payment %s: %v", pay.ID, err)
		}
		return
	}
	fail := func(why string) {
		s.logPaymentError(ctx, grant.MatterID, "PAY-AUTOPAY-SAVE", "Autopay could not be saved after "+s.autopayProcessorName(ctx, grant.ProcessorModuleID)+" charge "+pay.ReferenceNumber+": "+why, "", "")
	}
	if !s.autopayOfferFor(ctx, grant.ProcessorModuleID).Offered {
		fail("autopay is no longer offered with this payment module")
		return
	}
	capCents := grant.Autopay.CapCents
	ask := autopayAsk{On: true, CapCents: &capCents, Text: grant.Autopay.AuthorizationText, IP: grant.Autopay.AuthorizedIP}
	if _, err := s.turnOnAutopay(ctx, grant.Autopay.ClientUserID, ask, grant.ContactID, grant.MatterID,
		autopaySource{Processor: grant.ProcessorModuleID, ChargeID: pay.ReferenceNumber, PaymentID: pay.ID}); err != nil {
		fail(err.Error())
	}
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
	if c.Status != AutopayChargeScheduled {
		return ""
	}
	var parts []string
	if !s.autopayProcessorReady(ctx, c.Processor) {
		parts = append(parts, autopayUnreachable(s.autopayProcessorName(ctx, c.Processor)))
	}
	switch c.AttentionCode {
	case attentionCancelNotFound:
		parts = append(parts, "The payment module didn't know this charge when asked to cancel it. Check it with the payment module, then mark it as checked.")
	case attentionCancelUnknown:
		parts = append(parts, "The payment module couldn't say whether this charge ran when asked to cancel it. Togavsu records the charge if the module reports it. Check it with the payment module, then mark it as checked.")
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
// the module answered with. A call that got no answer, or answered unavailable, returns
// an error and stays waiting, so the next try sends the same request_id. ok checks a
// result; one it refuses counts as no answer.
func (s *Service) sendAutopayCall(ctx context.Context, c autopayCall, input any, ok func(json.RawMessage) bool) (json.RawMessage, string, string, error) {
	name := s.autopayProcessorName(ctx, c.Module)
	if !s.autopayProcessorReady(ctx, c.Module) {
		return nil, "", "", errAutopayUnreachable(name)
	}
	if s.plans.CallProvider == nil {
		return nil, "", "", domain.Conflict(PlansNeedProcessor)
	}
	body, err := json.Marshal(map[string]any{"request_id": c.RequestID, "input": input})
	if err != nil {
		return nil, "", "", err
	}
	status, raw, err := s.plans.CallProvider(ctx, c.Module, c.Operation, body)
	switch {
	case errors.Is(err, ErrModuleUnreachable):
		return nil, "", "", errAutopayUnreachable(name)
	case err != nil:
		logPlan("autopay %s %s: %v", c.AutopayID, c.Operation, err)
		return nil, "", "", planCallError(name, "unavailable", "")
	}
	var answer planAnswer
	if status != http.StatusOK || json.Unmarshal(raw, &answer) != nil || (answer.OK && !ok(answer.Result)) || (!answer.OK && (answer.Error == nil || answer.Error.Code == "")) {
		logPlan("autopay %s %s: unreadable answer, HTTP %d", c.AutopayID, c.Operation, status)
		return nil, "", "", planCallError(name, "unavailable", "")
	}
	if !answer.OK {
		if answer.Error.Code == "unavailable" {
			return nil, "", "", planCallError(name, "unavailable", "")
		}
		return nil, answer.Error.Code, answer.Error.Message, nil
	}
	return answer.Result, "", "", nil
}

// scheduleOnModule asks the autopay's module to charge the invoice's balance on start from
// the source charge (schedule_invoice), then records the charge with that module.
func (s *Service) scheduleOnModule(ctx context.Context, ap InvoiceAutopay, inv Invoice, start string) error {
	call := autopayCall{Module: ap.Processor, Operation: opScheduleInvoice, AutopayID: ap.ID, InvoiceID: inv.ID, AmountCents: inv.BalanceDueCents, ScheduledFor: start,
		State: scheduleCallState(ap)}
	if err := s.insertCall(audit.Detach(ctx), &call); err != nil {
		return err
	}
	return s.finishScheduleCall(ctx, call)
}

// retryScheduleCall sends again, with its own request_id and input, a schedule_invoice
// call for the invoice that got no answer, while its autopay is still active with the
// same source (a changed one is abandoned first). The answer is recorded for the call's
// own autopay, amount and date, as if it had come the first time; the caller then
// compares the charge with the invoice as it is now.
func (s *Service) retryScheduleCall(ctx context.Context, invoice domain.ID) error {
	if !s.autopayOn() {
		return nil
	}
	if _, err := s.retireAutopayCalls(ctx, invoice); err != nil {
		return err
	}
	call, err := s.waitingCall(ctx, `operation = 'schedule_invoice' AND invoice_id = $1`, invoice)
	if err != nil || call == nil {
		return err
	}
	return s.finishScheduleCall(ctx, *call)
}

func (s *Service) finishScheduleCall(ctx context.Context, call autopayCall) error {
	ctx = audit.Detach(ctx)
	ap, err := s.autopayRow(ctx, call.AutopayID, false)
	if err != nil {
		return err
	}
	inv, err := s.invoice(ctx, call.InvoiceID)
	if err != nil {
		return err
	}
	var result struct {
		ScheduledID string `json:"scheduled_id"`
		Status      string `json:"status"`
	}
	input := map[string]any{"autopay_id": ap.ID, "invoice_id": inv.ID, "matter_id": inv.MatterID, "source_charge_id": ap.SourceChargeID,
		"amount_cents": call.AmountCents, "scheduled_for": call.ScheduledFor}
	raw, code, message, err := s.sendAutopayCall(ctx, call, input, func(raw json.RawMessage) bool {
		return json.Unmarshal(raw, &result) == nil && result.ScheduledID != "" && result.Status == AutopayChargeScheduled
	})
	if err != nil {
		return err
	}
	name := s.autopayProcessorName(ctx, call.Module)
	if raw == nil {
		if err := s.answerCall(ctx, call.RequestID, code); err != nil {
			return err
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
			msg += strings.TrimSuffix(firstNonEmpty(message, "it refused the request ("+code+")"), ".") + "."
		}
		s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+": "+msg, "", "")
		return &PaymentError{Message: msg, Code: "module_refused", HTTPStatus: http.StatusBadGateway}
	}
	now := s.now()
	id, err := s.d.NewID()
	if err != nil {
		return err
	}
	row := AutopayCharge{ID: id, AutopayID: ap.ID, InvoiceID: inv.ID, MatterID: inv.MatterID, ScheduledID: result.ScheduledID, Processor: call.Module,
		AmountCents: call.AmountCents, ScheduledFor: call.ScheduledFor, Status: AutopayChargeScheduled, CreatedAt: now, UpdatedAt: now}
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		if err := s.answerCall(t.ctx, call.RequestID, AutopayChargeScheduled); err != nil {
			return err
		}
		if _, err := s.apConn(t.ctx).ExecContext(t.ctx, `UPDATE invoice_autopay_module_calls SET charge_id = $2 WHERE request_id = $1`, call.RequestID, string(id)); err != nil {
			return err
		}
		if err := s.insertCharge(t.ctx, row); err != nil {
			return err
		}
		if err := t.created(AutopayChargeRecord, id, chargeAudit(row), "Autopay "+string(ap.ID)+" scheduled invoice "+inv.Number+" with "+name); err != nil {
			return err
		}
		return t.event(EventAutopayScheduled, AutopayChargeRecord, id, inv.MatterID,
			"Autopay scheduled "+dollars(row.AmountCents)+" for invoice "+inv.Number+" on "+row.ScheduledFor, false)
	})
	if err != nil {
		// The call stays waiting, so the next try gets the same scheduled charge back.
		s.logPaymentError(ctx, inv.MatterID, "PAY-AUTOPAY-SCHEDULE", "Autopay "+string(ap.ID)+" scheduled "+name+" charge "+result.ScheduledID+" for invoice "+inv.Number+" but could not record it yet: "+err.Error(), "", "")
	}
	return err
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// cancelOnModuleCharge asks the charge's module to cancel it (cancel_scheduled). A charge
// the module doesn't know, or whose fate it can't tell, stays scheduled and is shown to
// staff to check; nothing more is scheduled for its invoice until they mark it checked.
func (s *Service) cancelOnModuleCharge(ctx context.Context, c AutopayCharge, reason string) error {
	ctx = audit.Detach(ctx)
	if _, err := s.retireAutopayCalls(ctx, c.InvoiceID); err != nil {
		return err
	}
	call, err := s.waitingCall(ctx, `operation = 'cancel_scheduled' AND charge_id = $1`, c.ID)
	if err != nil {
		return err
	}
	if call == nil {
		call = &autopayCall{Module: c.Processor, Operation: opCancelScheduled, AutopayID: c.AutopayID, InvoiceID: c.InvoiceID, ChargeID: c.ID, State: cancelCallState(c)}
		if err := s.insertCall(ctx, call); err != nil {
			return err
		}
	}
	var result struct {
		ScheduledID string `json:"scheduled_id"`
		Status      string `json:"status"`
	}
	raw, code, message, err := s.sendAutopayCall(ctx, *call, map[string]any{"scheduled_id": c.ScheduledID}, func(raw json.RawMessage) bool {
		return json.Unmarshal(raw, &result) == nil && result.Status == AutopayChargeCancelled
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
			row.Status, row.AttentionCode, row.UpdatedAt = AutopayChargeCancelled, "", s.now()
			if err := s.updateCharge(t.ctx, *row); err != nil {
				return err
			}
			return t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), reason)
		})
	}
	if err := s.answerCall(ctx, call.RequestID, code); err != nil {
		return err
	}
	switch code {
	case "already_charged":
		return errAutopayAlreadyCharged
	case "not_found", "outcome_unknown":
		mark := attentionCancelNotFound
		if code == "outcome_unknown" {
			mark = attentionCancelUnknown
		}
		if err := s.setChargeAttention(ctx, c.ID, mark, "The payment module answered "+code+" to a cancel"); err != nil {
			return err
		}
		c.AttentionCode = mark
		msg := s.chargeAttention(ctx, c)
		s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+": "+msg, "", "")
		return &PaymentError{Message: msg, Code: "autopay_cancel_failed", HTTPStatus: http.StatusBadGateway}
	}
	err = planCallError(name, code, message)
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-CANCEL", "Autopay charge "+string(c.ID)+" could not be cancelled: "+err.Error(), "", "")
	return err
}

func (s *Service) setChargeAttention(ctx context.Context, id domain.ID, code, why string) error {
	return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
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
	})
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
		if err := s.retryScheduleCall(ctx, id); err != nil {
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

// cancelWaiting reports whether a cancel of the charge got no answer yet. That cancel is
// finished before anything else happens to the charge, since the module may have done it.
func (s *Service) cancelWaiting(ctx context.Context, c AutopayCharge) (bool, error) {
	if processorOf(c.Processor) == BuiltinLawPay {
		return false, nil
	}
	call, err := s.waitingCall(ctx, `operation = 'cancel_scheduled' AND charge_id = $1`, c.ID)
	return call != nil, err
}

// retryModuleCalls sends again every module call that got no answer, with its own
// request_id. The minute tick runs it with the LawPay poll.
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
		if err := s.syncInvoice(ctx, id, false); err != nil && firstErr == nil {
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
// the scheduled charge, whatever payments.processor says now. A paid charge becomes a
// completed trust deposit on the matter, applied to the invoice when
// payments.autopay_apply_to_invoice is on; a failed one stays failed, its invoice stays
// open and the client and responsible attorney are emailed. An error records nothing,
// so the module pushes the event again.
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
	var adopt *AutopayCharge
	var adoptCall string
	c, err := s.moduleCharge(ctx, module, scheduled)
	if err == nil && c == nil {
		// The answer to schedule_invoice may not have reached the core yet.
		if rerr := s.retryScheduleCall(ctx, domain.ID(optString(in.InvoiceID))); rerr != nil {
			logPlan("autopay event %s: %v", eventID, rerr)
		}
		c, err = s.moduleCharge(ctx, module, scheduled)
	}
	if err != nil {
		return err
	}
	if c == nil {
		other, err := s.queryCharges(ctx, `WHERE scheduled_id = $1 AND processor <> $2`, scheduled, module)
		if err != nil {
			return err
		}
		if len(other) > 0 {
			return domain.Forbidden("This scheduled charge isn't recorded with this payment module, so its events aren't accepted.")
		}
		if adopt, adoptCall, err = s.abandonedCharge(ctx, module, event, in); err != nil {
			return err
		}
		if adopt == nil {
			return domain.NotFound("invoice_autopay_charge")
		}
		c = adopt
	}
	if string(c.AutopayID) != optString(in.AutopayID) || string(c.InvoiceID) != optString(in.InvoiceID) {
		return domain.Invalid("data", "autopay_id and invoice_id don't match the scheduled charge")
	}
	mark := func(t *txn) error {
		if adopt != nil {
			if err := s.adoptCharge(t, *adopt, adoptCall); err != nil {
				return err
			}
		}
		res, err := s.apConn(t.ctx).ExecContext(t.ctx, `INSERT INTO invoice_autopay_module_events (module_id, event_id, event, charge_id, received_at) VALUES ($1,$2,$3,$4,$5)
ON CONFLICT (module_id, event_id) DO NOTHING`, module, eventID, event, string(c.ID), s.now())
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
	if event == EventModulePlanFailed {
		reason := "The payment module reported the charge failed."
		if r := strings.TrimSpace(optString(in.Reason)); r != "" {
			reason = "The payment module reported the charge failed: " + strings.TrimSuffix(r, ".") + "."
		}
		err := s.recordChargeFailed(ctx, *c, reason, mark)
		s.logAdopted(ctx, adopt, err)
		return err
	}
	ap, err := s.autopayRow(ctx, c.AutopayID, false)
	if err != nil {
		return err
	}
	trust, method := s.planTrustID(ctx), "card"
	if !ap.SourcePaymentID.IsZero() {
		if src, err := s.payment(ctx, ap.SourcePaymentID); err == nil {
			if !src.TrustAccountID.IsZero() {
				trust = src.TrustAccountID
			}
			if src.Method != "" {
				method = src.Method
			}
		}
	}
	err = s.recordChargePaid(ctx, *c, paidCharge{TransactionID: transaction, AmountCents: domain.Cents(in.AmountCents), TrustID: trust, Source: module, Method: method, Mark: mark})
	s.logAdopted(ctx, adopt, err)
	return err
}

// logAdopted tells the firm, once the event is recorded, about a charge the module ran from
// a schedule_invoice call the core had stopped sending.
func (s *Service) logAdopted(ctx context.Context, c *AutopayCharge, err error) {
	if c == nil || err != nil {
		return
	}
	number := string(c.InvoiceID)
	if inv, ierr := s.invoice(ctx, c.InvoiceID); ierr == nil {
		number = inv.Number
	}
	s.logPaymentError(ctx, c.MatterID, "PAY-AUTOPAY-ADOPT", s.autopayProcessorName(ctx, c.Processor)+" ran charge "+c.ScheduledID+" for invoice "+number+
		" from a schedule request Togavsu stopped sending when autopay "+string(c.AutopayID)+" was turned off or replaced. Togavsu recorded what the module reported. Check the invoice and the charge with the payment module.", "", "")
}

// abandonedCharge is the charge an abandoned schedule_invoice call made, when the module
// reports a scheduled id the core never recorded: the call got no answer and its autopay
// was turned off or replaced before it could be sent again, but the module had scheduled
// it and has now run it. The event's autopay, invoice, amount and date must match the
// call. The row isn't saved yet; adoptCharge saves it with the event, paid (recorded by
// recordChargePaid) or failed.
func (s *Service) abandonedCharge(ctx context.Context, module, event string, in ModuleOccurrence) (*AutopayCharge, string, error) {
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
	id, err := s.d.NewID()
	if err != nil {
		return nil, "", err
	}
	now := s.now()
	c := &AutopayCharge{ID: id, AutopayID: call.AutopayID, InvoiceID: call.InvoiceID, MatterID: inv.MatterID, ScheduledID: optString(in.ScheduledID),
		Processor: module, AmountCents: domain.Cents(amount), ScheduledFor: call.ScheduledFor, Status: AutopayChargeCancelled, CreatedAt: now, UpdatedAt: now}
	if event == EventModulePlanFailed {
		c.Status = AutopayChargeFailed
		c.FailureReason = "The payment module ran a charge Togavsu had stopped asking for, and it failed."
		if r := strings.TrimSpace(optString(in.Reason)); r != "" {
			c.FailureReason = strings.TrimSuffix(c.FailureReason, ".") + ": " + strings.TrimSuffix(r, ".") + "."
		}
	}
	return c, call.RequestID, nil
}

// adoptCharge saves a charge abandonedCharge found, in the event's transaction, and ties
// its call to it so it is adopted once.
func (s *Service) adoptCharge(t *txn, c AutopayCharge, request string) error {
	if _, err := s.apConn(t.ctx).ExecContext(t.ctx, `UPDATE invoice_autopay_module_calls SET charge_id = $2, updated_at = $3 WHERE request_id = $1`,
		request, string(c.ID), s.now()); err != nil {
		return err
	}
	if err := s.insertCharge(t.ctx, c); err != nil {
		return err
	}
	return t.created(AutopayChargeRecord, c.ID, chargeAudit(c), "Autopay "+string(c.AutopayID)+" charge "+c.ScheduledID+" recorded from the payment module's event")
}

// moduleCharge is the charge module scheduled with that scheduled id, if any.
func (s *Service) moduleCharge(ctx context.Context, module, scheduled string) (*AutopayCharge, error) {
	return first(s.queryCharges(ctx, `WHERE processor = $1 AND scheduled_id = $2`, module, scheduled))
}

// MarkAutopayChargeChecked records that staff checked a scheduled module charge shown as
// needing attention. A charge the module didn't know is marked cancelled; a charge whose
// fate the module couldn't tell goes back to scheduled, and the invoice is compared with
// it again. The module's occurrence event, when one comes, is still recorded.
func (s *Service) MarkAutopayChargeChecked(ctx context.Context, p domain.Principal, autopay, charge domain.ID) (InvoiceAutopay, error) {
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
	ctx = context.WithValue(context.WithoutCancel(ctx), autopayKey{}, true)
	s.autopayMu.Lock()
	defer s.autopayMu.Unlock()
	err = s.write(ctx, p, func(t *txn) error {
		row, err := s.chargeRow(t.ctx, charge, true)
		if err != nil || row == nil || row.AttentionCode == "" {
			return err
		}
		before := *row
		why := "Staff checked the charge with the payment module"
		if row.AttentionCode == attentionCancelNotFound && row.Status == AutopayChargeScheduled {
			row.Status = AutopayChargeCancelled
			why += "; the module doesn't hold it, so it is marked cancelled"
		}
		row.AttentionCode, row.UpdatedAt = "", s.now()
		if err := s.updateCharge(t.ctx, *row); err != nil {
			return err
		}
		if err := t.diff(AutopayChargeRecord, row.ID, chargeAudit(before), chargeAudit(*row), why); err != nil {
			return err
		}
		return t.event(EventAutopayChargeChecked, AutopayChargeRecord, row.ID, row.MatterID, "Autopay charge of "+dollars(row.AmountCents)+" checked", false)
	})
	if err != nil {
		return InvoiceAutopay{}, err
	}
	// The invoice was sent before, so it may get a new schedule now.
	if err := s.syncInvoice(ctx, c.InvoiceID, true); err != nil {
		logPlan("autopay %s: invoice %s: %v", a.ID, c.InvoiceID, err)
	}
	return s.GetAutopay(ctx, p, autopay)
}
