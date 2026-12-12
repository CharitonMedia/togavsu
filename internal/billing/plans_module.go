package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Plans on a processor module (batch 3 PRD 5.8, payment.plans.v1). The module recorded on
// the plan when staff saved it serves every later call and event for that plan, whatever
// payments.processor names now. The payer enters the card or bank account only on the
// module's own page at authorization_url; the core loads no payment fields for it, never
// sees a token, and never stores, logs or shows that address.

// PlanModule is what the core knows of a processor module for plans.
type PlanModule struct {
	// Name is the module's name as the Modules tab shows it.
	Name string
	// Ready is true while the module has its payment.plans.v1 setup.
	Ready bool
	// Checkout is true while it also provides start_autopay_payment, which the pay page's
	// autopay box needs: the client enters the card for a new autopay only on the page it
	// opens. Plans and autopays already running don't.
	Checkout bool
	// Destinations are where the module declares it charges: trust, operating.
	Destinations []string
}

// ErrModuleUnreachable is CallProvider's answer when the module lacks its setup.
var ErrModuleUnreachable = errors.New("billing: the plan's payment module can't be reached")

// ErrModuleNoAnswer is CallProvider's answer when no answer reached the core.
var ErrModuleNoAnswer = errors.New("billing: the plan's payment module didn't answer")

// What a plan needs staff to check (payment_plans.attention).
const (
	attentionNone          = ""
	attentionAuthorization = "authorization_unknown"
	attentionMethod        = "method_unknown"
	attentionCancel        = "cancel_not_found"
	attentionEarlier       = "earlier_session_finished"
)

// keptAttention is the flag a plan keeps when its terms change, it is withdrawn or it is
// cancelled: a session of an earlier version that finished may have left a down payment
// or a schedule on the module, and only staff can clear that, with Mark as checked.
func keptAttention(code string) string {
	if code == attentionEarlier {
		return attentionEarlier
	}
	return attentionNone
}

// payment.plans.v1 operations and statuses of the core's calls to a provider.
const (
	opCreatePlan   = "create_plan"
	opUpdateMethod = "update_method"
	opCancelPlan   = "cancel_plan"
	callWaiting    = "waiting"
	callAnswered   = "answered"
	callAbandoned  = "abandoned"
)

// planState is the plan state a call to its module is made for: its status and recurring
// id. A call that got no answer is sent again with its request_id only while the plan is
// still in that state.
func planState(plan PaymentPlan) string { return plan.Status + "/" + plan.RecurringID }

// payment.plans.v1 events.
const (
	EventModulePlanFinished = "plan.authorization_finished"
	EventModulePlanPaid     = "plan.occurrence_paid"
	EventModulePlanFailed   = "plan.occurrence_failed"
)

// onModule reports a plan a processor module runs.
func onModule(plan PaymentPlan) bool { return plan.Processor != "" && plan.Processor != BuiltinLawPay }

func (s *Service) planModule(ctx context.Context, module string) PlanModule {
	if s.plans.Module == nil {
		return PlanModule{Name: module}
	}
	m := s.plans.Module(ctx, module)
	if m.Name == "" {
		m.Name = module
	}
	return m
}

// moduleUnreachable is the plain message for a plan whose module lost its setup.
func moduleUnreachable(name string) string {
	return "This plan's payment module, " + name + ", can't be reached. An admin can check it on the Modules tab. The plan keeps its status, and the module may still charge on its own dates."
}

// planAttention is what staff need to know about a plan, in plain words, or "".
func (s *Service) planAttention(ctx context.Context, plan PaymentPlan) string {
	var parts []string
	if onModule(plan) {
		m := s.planModule(ctx, plan.Processor)
		if !m.Ready && plan.Status != PlanWithdrawn && plan.Status != PlanCompleted && plan.Status != PlanCancelled {
			parts = append(parts, moduleUnreachable(m.Name))
		}
	}
	switch plan.AttentionCode {
	case attentionAuthorization:
		parts = append(parts, "The payment module couldn't say whether the plan was set up. Check the plan with the payment module, then mark it as checked so the client can try again.")
	case attentionMethod:
		parts = append(parts, "The payment module couldn't say whether the client's new card or bank account was saved. The plan still counts the old one. Check with the payment module, then mark it as checked.")
	case attentionCancel:
		parts = append(parts, "The payment module didn't know this plan when asked to cancel it. Check the plan with the payment module, then mark it as checked.")
	case attentionEarlier:
		parts = append(parts, earlierSessionText)
	}
	return strings.Join(parts, " ")
}

// earlierSessionText is the attention line for a plan whose module reported a session or
// a charge the core set aside: most often the client finished an earlier version of the
// plan on the module's page, and the module may still run that version's schedule.
const earlierSessionText = "The payment module reported a session or a charge that isn't part of this plan as it stands now. Most likely the client finished an earlier version of this plan on the payment module's page after it was changed or withdrawn. Togavsu recorded any money the module charged but didn't count it toward this plan or change the plan. Check the plan with the payment module, cancel anything it still runs for the earlier version, then mark it as checked."

// moduleReady refuses a call to a plan's module while the module lacks its setup.
func (s *Service) moduleReady(ctx context.Context, plan PaymentPlan) error {
	if m := s.planModule(ctx, plan.Processor); !m.Ready {
		return &PaymentError{Message: moduleUnreachable(m.Name), Code: "module_unreachable", HTTPStatus: http.StatusConflict}
	}
	return nil
}

// planCallError is a provider's refusal or a call that got no answer, as a plain error.
func planCallError(name, code string) error {
	code = safeModuleCode(code)
	switch code {
	case "already_active":
		return &PaymentError{Message: "The payment module says this plan is already set up. Check the plan with the payment module before you try again.", Code: code, HTTPStatus: http.StatusConflict}
	case "plan_ended":
		return &PaymentError{Message: "The payment module says this plan's schedule has already ended.", Code: code, HTTPStatus: http.StatusConflict}
	case "not_found":
		return &PaymentError{Message: "The payment module doesn't know this plan. Check the plan with the payment module.", Code: code, HTTPStatus: http.StatusConflict}
	case "declined":
		return &PaymentError{Message: "The payment module declined it.", Code: "card_declined", HTTPStatus: http.StatusUnprocessableEntity}
	case "unavailable", "":
		return &PaymentError{Message: name + " didn't answer. Nothing changed in Togavsu. Try again in a few minutes.", Code: "module_unavailable", HTTPStatus: http.StatusBadGateway}
	}
	return &PaymentError{Message: name + " didn't do it: it refused the request (" + code + ").", Code: "module_refused", HTTPStatus: http.StatusBadGateway}
}

// moduleErrorCodes are the payment.plans.v1 error codes Togavsu knows: the shared ones
// every contract has and the ones this contract adds.
var moduleErrorCodes = map[string]bool{
	"invalid_input": true, "not_found": true, "not_allowed": true, "unavailable": true, "unsupported": true,
	"already_active": true, "plan_ended": true, "declined": true, "source_unusable": true, "already_scheduled": true,
	"already_charged": true, "outcome_unknown": true,
}

// moduleUnknownCode stands for any error code a module answers that Togavsu doesn't know.
const moduleUnknownCode = "unknown"

// safeModuleCode is code when Togavsu knows it, and moduleUnknownCode otherwise. A
// module's error code is its own text, so one Togavsu doesn't know could carry anything,
// such as words its processor echoed from what the client typed (PLN-13); it is never
// stored, logged or shown. An empty code stays empty.
func safeModuleCode(code string) string {
	if code == "" || moduleErrorCodes[code] {
		return code
	}
	return moduleUnknownCode
}

// planAnswer is payment.plans.v1's response envelope.
type planAnswer struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result"`
	// Error keeps only the code: the module's message is its own words, which could quote
	// what the processor echoed from the client's card or bank account (PLN-13), so it is
	// never read.
	Error *struct {
		Code string `json:"code"`
	} `json:"error"`
}

// callPlanModule sends one operation for plan to its recorded module and returns the
// result. A call that got no answer, or answered unavailable, stays waiting, and the next
// try of the same operation for the same intent sends the same request_id, so the
// provider never repeats an effect. A waiting call is for a new intent, and is abandoned
// so the next try gets a new request_id, once the plan's status or recurring id changes,
// once a create_plan is sent (for a waiting cancel_plan or update_method), or once a
// session of its operation finishes (see recordFinished). Otherwise the provider would
// replay an answer it gave for an earlier state, such as a cancel of an offered plan that
// had no schedule yet.
func (s *Service) callPlanModule(ctx context.Context, plan PaymentPlan, operation string, input any) (json.RawMessage, error) {
	// The call's record, its request_id and its audit row stay even when the caller's
	// transaction rolls back, so a call again reuses the request_id.
	ctx = audit.Detach(ctx)
	if err := s.moduleReady(ctx, plan); err != nil {
		return nil, err
	}
	if s.plans.CallProvider == nil {
		return nil, domain.Conflict(PlansNeedProcessor)
	}
	name := s.planModule(ctx, plan.Processor).Name
	conn, err := s.planConn(ctx)
	if err != nil {
		return nil, err
	}
	state := planState(plan)
	if _, err := conn.ExecContext(ctx, `UPDATE payment_plan_module_calls SET status = $3, updated_at = $4 WHERE plan_id = $1 AND status = $2 AND plan_state <> $5`,
		string(plan.ID), callWaiting, callAbandoned, s.now(), state); err != nil {
		return nil, err
	}
	if operation == opCreatePlan {
		// A new session supersedes any cancel or card change that got no answer: the
		// provider ends open sessions for it, and an old cancel_plan's kept answer must
		// never stand for a cancel of whatever this session sets up.
		if _, err := conn.ExecContext(ctx, `UPDATE payment_plan_module_calls SET status = $3, updated_at = $4 WHERE plan_id = $1 AND status = $2 AND operation IN ($5, $6)`,
			string(plan.ID), callWaiting, callAbandoned, s.now(), opCancelPlan, opUpdateMethod); err != nil {
			return nil, err
		}
	}
	var request string
	err = conn.QueryRowContext(ctx, `SELECT request_id FROM payment_plan_module_calls WHERE plan_id = $1 AND operation = $2 AND status = $3`,
		string(plan.ID), operation, callWaiting).Scan(&request)
	if errors.Is(err, sql.ErrNoRows) {
		id, idErr := domain.NewID()
		if idErr != nil {
			return nil, idErr
		}
		request = string(id)
		_, err = conn.ExecContext(ctx, `INSERT INTO payment_plan_module_calls (request_id, plan_id, module_id, operation, status, plan_state, created_at, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$7)`, request, string(plan.ID), plan.Processor, operation, callWaiting, state, s.now())
	}
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]any{"request_id": request, "input": input})
	if err != nil {
		return nil, err
	}
	status, raw, err := s.plans.CallProvider(ctx, plan.Processor, operation, body)
	switch {
	case errors.Is(err, ErrModuleUnreachable):
		return nil, &PaymentError{Message: moduleUnreachable(name), Code: "module_unreachable", HTTPStatus: http.StatusConflict}
	case err != nil:
		logPlan("plan %s %s: %v", plan.ID, operation, err)
		return nil, planCallError(name, "unavailable")
	}
	var answer planAnswer
	if status != http.StatusOK || json.Unmarshal(raw, &answer) != nil || (answer.OK && len(answer.Result) == 0) || (!answer.OK && answer.Error == nil) {
		logPlan("plan %s %s: unreadable answer, HTTP %d", plan.ID, operation, status)
		return nil, planCallError(name, "unavailable")
	}
	if !answer.OK && answer.Error.Code == "unavailable" {
		return nil, planCallError(name, "unavailable")
	}
	var session struct {
		SessionID string `json:"session_id"`
	}
	if answer.OK {
		_ = json.Unmarshal(answer.Result, &session)
	}
	if _, err := conn.ExecContext(context.WithoutCancel(ctx), `UPDATE payment_plan_module_calls SET status = $2, session_id = $3, updated_at = $4 WHERE request_id = $1`,
		request, callAnswered, session.SessionID, s.now()); err != nil {
		return nil, err
	}
	if !answer.OK {
		return nil, planCallError(name, answer.Error.Code)
	}
	return answer.Result, nil
}

// sessionResult is create_plan's and update_method's result.
type sessionResult struct {
	SessionID        string `json:"session_id"`
	AuthorizationURL string `json:"authorization_url"`
}

func readSession(name string, raw json.RawMessage) (sessionResult, error) {
	var out sessionResult
	if json.Unmarshal(raw, &out) != nil || out.SessionID == "" || !strings.HasPrefix(out.AuthorizationURL, "https://") {
		return sessionResult{}, planCallError(name, "unavailable")
	}
	return out, nil
}

// planReturnURL is the core page the provider sends the browser back to.
func (s *Service) planReturnURL(ctx context.Context, plan PaymentPlan, staff bool) (string, error) {
	link := ""
	if s.plans.ReturnURL != nil {
		link = s.plans.ReturnURL(ctx, plan.ID, staff)
	}
	if !strings.HasPrefix(link, "https://") {
		return "", domain.Conflict("Togavsu needs the firm's web address to send the client to the payment module and back. An admin can set it up first.")
	}
	return link, nil
}

// authorizeOnModule records the authorization and opens the module's authorization page
// (create_plan). The plan stays offered until the module's event says how the session
// ended; the browser is sent to the answer's AuthorizationURL at once.
func (s *Service) authorizeOnModule(ctx context.Context, p domain.Principal, plan PaymentPlan, kind, text, ip string) (PaymentPlan, error) {
	if plan.AttentionCode == attentionAuthorization {
		return PaymentPlan{}, domain.Conflict("The firm is checking this plan with the payment module. Please contact the firm before you try again.")
	}
	if err := s.moduleReady(ctx, plan); err != nil {
		return PaymentPlan{}, err
	}
	back, err := s.planReturnURL(ctx, plan, kind == AuthorizedByPhone)
	if err != nil {
		return PaymentPlan{}, err
	}
	before := plan
	now := s.now()
	plan.AuthorizationText, plan.AuthorizedAt, plan.AuthorizedByUserID, plan.AuthorizedKind, plan.AuthorizedIP = text, &now, p.UserID, kind, clip(ip, maxIPChars)
	plan.RecordedBy = ""
	if kind == AuthorizedByPhone {
		plan.RecordedBy = p.UserID
	}
	if err := s.write(context.WithoutCancel(ctx), planActor(p), func(t *txn) error {
		if err := t.updatePlan(plan); err != nil {
			return err
		}
		return t.diff(RecordPlan, plan.ID, before, plan, kind)
	}); err != nil {
		return PaymentPlan{}, err
	}
	raw, err := s.callPlanModule(ctx, plan, opCreatePlan, map[string]any{"plan_id": plan.ID, "matter_id": plan.MatterID, "payer_contact_id": plan.PayerContactID,
		"total_cents": plan.TotalCents, "down_payment_cents": plan.DownPaymentCents, "installment_cents": plan.InstallmentCents,
		"installment_count": plan.InstallmentCount, "interval": plan.Interval, "first_on": plan.FirstOn, "destination": plan.Destination, "return_url": back})
	if err != nil {
		return PaymentPlan{}, err
	}
	session, err := readSession(s.planModule(ctx, plan.Processor).Name, raw)
	if err != nil {
		return PaymentPlan{}, err
	}
	out, err := s.GetPlan(ctx, p, plan.ID)
	if err != nil {
		return PaymentPlan{}, err
	}
	out.AuthorizationURL = session.AuthorizationURL
	return out, nil
}

// methodOnModule opens the module's page for a new card or bank account (update_method).
func (s *Service) methodOnModule(ctx context.Context, p domain.Principal, plan PaymentPlan) (PaymentPlan, error) {
	if plan.AttentionCode == attentionMethod {
		return PaymentPlan{}, domain.Conflict("The firm is checking your last card change with the payment module. Please contact the firm before you try again.")
	}
	back, err := s.planReturnURL(ctx, plan, false)
	if err != nil {
		return PaymentPlan{}, err
	}
	raw, err := s.callPlanModule(ctx, plan, opUpdateMethod, map[string]any{"plan_id": plan.ID, "recurring_id": plan.RecurringID, "return_url": back})
	if err != nil {
		return PaymentPlan{}, err
	}
	session, err := readSession(s.planModule(ctx, plan.Processor).Name, raw)
	if err != nil {
		return PaymentPlan{}, err
	}
	out, err := s.GetPlan(ctx, p, plan.ID)
	if err != nil {
		return PaymentPlan{}, err
	}
	out.AuthorizationURL = session.AuthorizationURL
	return out, nil
}

// cancelOnModule asks the plan's module to cancel it (cancel_plan) and reports whether
// the module confirmed. A plan the module never received is kept as it is and shown to
// staff as needing attention; it is never treated as cancelled.
func (s *Service) cancelOnModule(ctx context.Context, p domain.Principal, plan PaymentPlan) error {
	var recurring any
	if plan.RecurringID != "" {
		recurring = plan.RecurringID
	}
	raw, err := s.callPlanModule(ctx, plan, opCancelPlan, map[string]any{"plan_id": plan.ID, "recurring_id": recurring})
	var pay *PaymentError
	if errors.As(err, &pay) && pay.Code == "not_found" && plan.AttentionCode != attentionEarlier {
		if werr := s.setAttention(audit.Detach(context.WithoutCancel(ctx)), planActor(p), plan, attentionCancel); werr != nil {
			logPlan("plan %s: %v", plan.ID, werr)
		}
		return err
	}
	if err != nil {
		return err
	}
	// The answer must be for this plan and, once the plan has a schedule, for that
	// schedule; any other answer doesn't say the plan's own schedule stopped.
	var result struct {
		PlanID      string  `json:"plan_id"`
		RecurringID *string `json:"recurring_id"`
		Status      string  `json:"status"`
	}
	if json.Unmarshal(raw, &result) != nil || result.Status != PlanCancelled || result.PlanID != "" && result.PlanID != string(plan.ID) ||
		plan.RecurringID != "" && optString(result.RecurringID) != "" && optString(result.RecurringID) != plan.RecurringID {
		return &PaymentError{Message: "The payment module didn't confirm the cancel, so the plan is still running. Check the plan with the payment module.", Code: "cancel_not_confirmed", HTTPStatus: http.StatusBadGateway}
	}
	return nil
}

// endModuleSessions ends any authorization session the module opened for an offered
// plan before its terms change or it is withdrawn, so the client can't authorize the old
// terms. A plan the module never received has nothing to end.
func (s *Service) endModuleSessions(ctx context.Context, p domain.Principal, plan PaymentPlan) error {
	conn, err := s.planConn(ctx)
	if err != nil {
		return err
	}
	var calls int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM payment_plan_module_calls WHERE plan_id = $1 AND operation = $2`, string(plan.ID), opCreatePlan).Scan(&calls); err != nil {
		return err
	}
	if calls == planZero {
		return nil
	}
	err = s.cancelOnModule(ctx, p, plan)
	var pay *PaymentError
	if errors.As(err, &pay) && pay.Code == "not_found" {
		// The module never received the plan, so no session can be open. Clear the
		// attention cancelOnModule set: an offered plan has nothing to check. plan is the
		// copy from before that write, so name the flag it set; the clear commits on its
		// own, so it holds even when the change or withdraw that follows rolls back. An
		// earlier version's finished session stays flagged; cancelOnModule left it as it was.
		err = nil
		if plan.AttentionCode != attentionEarlier {
			flagged := plan
			flagged.AttentionCode = attentionCancel
			err = s.setAttention(audit.Detach(context.WithoutCancel(ctx)), planActor(p), flagged, attentionNone)
		}
	}
	if err != nil {
		return err
	}
	conn, err = s.planConn(audit.Detach(ctx))
	if err != nil {
		return err
	}
	// The module ended every session these calls opened, so the core no longer stands
	// behind them: one that finished anyway never starts the plan (recordFinished). This
	// commits on its own, like the cancel it follows.
	if _, err := conn.ExecContext(context.WithoutCancel(ctx), `UPDATE payment_plan_module_calls SET session_ended = true, updated_at = $3 WHERE plan_id = $1 AND operation = $2 AND NOT session_ended`,
		string(plan.ID), opCreatePlan, s.now()); err != nil {
		return err
	}
	// A create_plan that got no answer was for the old terms; the next one gets a new
	// request_id.
	_, err = conn.ExecContext(context.WithoutCancel(ctx), `UPDATE payment_plan_module_calls SET status = $3, updated_at = $4 WHERE plan_id = $1 AND operation = $2 AND status = $5`,
		string(plan.ID), opCreatePlan, callAbandoned, s.now(), callWaiting)
	return err
}

// currentSession reports whether session was opened by a create_plan call made for the
// plan's current offer: the core recorded the call's answer naming it, and hasn't ended it
// since for a change of terms or a withdraw.
func (s *Service) currentSession(t *txn, plan PaymentPlan, session string) (bool, error) {
	c, err := s.planConn(t.ctx)
	if err != nil {
		return false, err
	}
	var n int
	err = c.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM payment_plan_module_calls WHERE plan_id = $1 AND module_id = $2 AND operation = $3 AND session_id = $4 AND NOT session_ended`,
		string(plan.ID), plan.Processor, opCreatePlan, session).Scan(&n)
	return n > planZero, err
}

// currentMethodSession reports whether session was opened by an update_method call the
// core made for the plan's current schedule.
func (s *Service) currentMethodSession(t *txn, plan PaymentPlan, session string) (bool, error) {
	if plan.RecurringID == "" {
		return false, nil
	}
	c, err := s.planConn(t.ctx)
	if err != nil {
		return false, err
	}
	rows, err := c.QueryContext(t.ctx, `SELECT plan_state FROM payment_plan_module_calls WHERE plan_id = $1 AND module_id = $2 AND operation = $3 AND session_id = $4`,
		string(plan.ID), plan.Processor, opUpdateMethod, session)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			return false, err
		}
		// plan_state is the status, a slash and the recurring id (planState).
		if _, recurring, ok := strings.Cut(state, "/"); ok && recurring == plan.RecurringID {
			found = true
		}
	}
	return found, rows.Err()
}

// ownSchedule reports whether an installment the module reports with recurring counts
// toward the plan. Once the plan has a schedule, only that schedule's installments do. An
// offered plan has none yet: an installment can start it only when a create_plan session
// for its current offer finished with an unclear setup (outcome_unknown) and the core
// hasn't ended that session for a change of terms or a withdraw, and only when the
// recurring id isn't one the core set aside for this plan, such as the schedule of an
// earlier version the client finished after the plan was changed or withdrawn. The
// session's recorded outcome decides, not the plan's attention flag: Mark as checked
// clears the flag once staff have checked with the module, and the module may well have
// set the schedule up, so its installments must still count (payment.plans.v1: after an
// unclear create_plan the core records every occurrence event for the plan).
func (s *Service) ownSchedule(t *txn, plan PaymentPlan, recurring string) (bool, error) {
	if recurring == "" {
		return false, nil
	}
	if plan.RecurringID != "" {
		return recurring == plan.RecurringID, nil
	}
	if plan.Status != PlanOffered {
		return false, nil
	}
	c, err := s.planConn(t.ctx)
	if err != nil {
		return false, err
	}
	var unclear, aside int
	if err := c.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM payment_plan_module_calls WHERE plan_id = $1 AND module_id = $2 AND operation = $3 AND outcome = $4 AND NOT session_ended`,
		string(plan.ID), plan.Processor, opCreatePlan, "outcome_unknown").Scan(&unclear); err != nil {
		return false, err
	}
	if err := c.QueryRowContext(t.ctx, `SELECT COUNT(*) FROM payment_plan_module_events WHERE plan_id = $1 AND module_id = $2 AND set_aside AND recurring_id = $3`,
		string(plan.ID), plan.Processor, recurring).Scan(&aside); err != nil {
		return false, err
	}
	return unclear > planZero && aside == planZero, nil
}

// asideEvent is a pushed event the core doesn't count toward the plan, in plain words.
type asideEvent struct {
	// history is the line in the plan's history.
	history string
	// logLine is the payment error log line, under code.
	code, logLine string
	// title and text are the staff email.
	title, text string
	// transaction and cents are money the module charged, recorded once, or "".
	transaction string
	cents       int64
}

// setAside records an event the core doesn't count toward the plan. The plan's status,
// schedule, down payment and installments stay as they are. Money the module charged is
// recorded once (by transaction id, as every module charge is), as money the module took
// for this plan but not as the plan's down payment or one of its installments. The plan
// is flagged for staff, and staff are emailed once the transaction commits.
func (s *Service) setAside(t *txn, plan PaymentPlan, ev asideEvent) (afterCommit, bool, error) {
	if ev.transaction != "" {
		if _, err := s.modulePayment(t, plan, domain.Cents(ev.cents), ev.transaction); err != nil {
			return nil, false, err
		}
	}
	t.audit(RecordPlan, plan.ID, "set_aside", "", ev.history, "")
	// An unclear setup or card change keeps its flag, which also stops a new session.
	if plan.AttentionCode != attentionAuthorization && plan.AttentionCode != attentionMethod {
		if err := t.setAttention(plan, attentionEarlier); err != nil {
			return nil, false, err
		}
	}
	tx := ev.transaction
	if tx == "" {
		tx = "none"
	}
	return func(ctx context.Context) {
		s.logPaymentError(ctx, plan.MatterID, ev.code, fmt.Sprintf("Plan %s: %s", plan.ID, ev.logLine))
		s.sendModuleAttention(ctx, plan, ev.title+" on "+s.planMatterNumber(ctx, plan), ev.text+"\nTransaction id: "+tx)
	}, true, nil
}

// recordEarlierFinish records how a create_plan session the core no longer stands behind
// ended: one for terms the plan has since changed from, a withdrawn offer, a session the
// core never saw opened, or a second session that finished after the plan already moved.
// Its terms aren't the plan's and may carry no authorization record, so the plan's status
// and schedule stay as they are, and the recurring id it reports is set aside so its
// installments never count toward the plan (ownSchedule). A down payment it charged is
// recorded once, as money the module took for this plan, but not as the plan's own down
// payment, and staff are told to check the plan with the module.
func (s *Service) recordEarlierFinish(t *txn, plan PaymentPlan, in planFinished) (afterCommit, bool, error) {
	ev := asideEvent{
		history: "an earlier version finished on the payment module (" + in.Outcome + "); the plan didn't change",
		code:    "PAY-PLAN-EARLIER", logLine: "an earlier version finished on the payment module (" + in.Outcome + ")",
		title: "Check a payment plan with the payment module",
		text: "The client finished an earlier version of this payment plan on the payment module's page after it was changed or withdrawn, or the module reported a session Togavsu doesn't stand behind. The module reported: " + in.Outcome +
			". Togavsu didn't start or change the plan on those terms and recorded any down payment the module charged. Check the plan with the payment module, cancel anything it set up for the earlier version, then mark the plan as checked.",
	}
	if in.DownPayment != nil && in.DownPayment.TransactionID != "" {
		ev.transaction, ev.cents = in.DownPayment.TransactionID, in.DownPayment.AmountCents
	}
	return s.setAside(t, plan, ev)
}

// setAttention records what a plan needs staff to check, with an audit row.
func (s *Service) setAttention(ctx context.Context, p domain.Principal, plan PaymentPlan, code string) error {
	return s.write(ctx, p, func(t *txn) error {
		return t.setAttention(plan, code)
	})
}

func (t *txn) setAttention(plan PaymentPlan, code string) error {
	if plan.AttentionCode == code {
		return nil
	}
	conn, err := t.s.planConn(t.ctx)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(t.ctx, `UPDATE payment_plans SET attention = $2, updated_at = $3 WHERE id = $1`, string(plan.ID), code, t.s.now()); err != nil {
		return err
	}
	t.audit(RecordPlan, plan.ID, "attention", plan.AttentionCode, code, "")
	return nil
}

// MarkPlanChecked records that staff checked an unclear answer with the plan's payment
// module, so the client can authorize again or change the card again.
func (s *Service) MarkPlanChecked(ctx context.Context, p domain.Principal, id domain.ID) (PaymentPlan, error) {
	unlock := lockPlan(id)
	defer unlock()
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return PaymentPlan{}, err
	}
	if err := s.writePlan(ctx, p, plan.MatterID); err != nil {
		return PaymentPlan{}, err
	}
	if plan.AttentionCode == attentionNone {
		return PaymentPlan{}, domain.Conflict("This plan has nothing waiting to be checked.")
	}
	if err := s.write(ctx, p, func(t *txn) error {
		if err := t.setAttention(plan, attentionNone); err != nil {
			return err
		}
		return t.event(EventPlanChecked, RecordPlan, plan.ID, plan.MatterID, "Payment plan checked with the payment module", false)
	}); err != nil {
		return PaymentPlan{}, err
	}
	return s.GetPlan(ctx, p, id)
}

// EventPlanChecked is the audit event for MarkPlanChecked.
const EventPlanChecked = "payment_plan.checked"

// ---- Events pushed by the module ----

// planFinished is plan.authorization_finished's data.
type planFinished struct {
	SessionID   string    `json:"session_id"`
	PlanID      domain.ID `json:"plan_id"`
	Operation   string    `json:"operation"`
	Outcome     string    `json:"outcome"`
	RecurringID *string   `json:"recurring_id"`
	DownPayment *struct {
		TransactionID string `json:"transaction_id"`
		AmountCents   int64  `json:"amount_cents"`
		PaidAt        string `json:"paid_at"`
	} `json:"down_payment"`
	// The event's reason is the module's own words, which could quote what its processor
	// echoed from the client's card or bank account (PLN-13), so it is never read.
	FinishedAt string `json:"finished_at"`
}

// ModuleOccurrence is plan.occurrence_paid's and plan.occurrence_failed's data.
type ModuleOccurrence struct {
	Kind                 string  `json:"kind"`
	PlanID               *string `json:"plan_id"`
	RecurringID          *string `json:"recurring_id"`
	AutopayID            *string `json:"autopay_id"`
	InvoiceID            *string `json:"invoice_id"`
	ScheduledID          *string `json:"scheduled_id"`
	ProviderOccurrenceID string  `json:"provider_occurrence_id"`
	DueOn                string  `json:"due_on"`
	AmountCents          int64   `json:"amount_cents"`
	Attempts             int     `json:"attempts"`
	TransactionID        *string `json:"transaction_id"`
	PaidAt               *string `json:"paid_at"`
	FailedAt             *string `json:"failed_at"`
	// The event's reason is the module's own words, which could quote what its processor
	// echoed from the client's card or bank account (PLN-13), so it is never read.
}

func optString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// errEventRepeat ends a recording transaction for an event_id already recorded.
var errEventRepeat = errors.New("billing: event already recorded")

// RecordModulePlanEvent records one payment.plans.v1 event pushed by module, in the push's
// own request. It is accepted only for a plan recorded with that module; a repeat
// event_id records nothing. Occurrences of kind autopay go to RecordModuleAutopayOccurrence.
func (s *Service) RecordModulePlanEvent(ctx context.Context, module, event, eventID string, data json.RawMessage) error {
	if _, err := s.planDB(); err != nil {
		return err
	}
	switch event {
	case EventModulePlanFinished:
		var in planFinished
		if err := json.Unmarshal(data, &in); err != nil || in.PlanID.IsZero() || in.SessionID == "" {
			return domain.Invalid("data", "plan.authorization_finished needs session_id, plan_id, operation and outcome")
		}
		return s.recordModuleEvent(ctx, module, event, eventID, in.PlanID, optString(in.RecurringID), func(t *txn, plan PaymentPlan) (afterCommit, bool, error) {
			return s.recordFinished(t, plan, in)
		})
	case EventModulePlanPaid, EventModulePlanFailed:
		var in ModuleOccurrence
		if err := json.Unmarshal(data, &in); err != nil {
			return domain.Invalid("data", "send the occurrence fields of payment.plans.v1")
		}
		switch in.Kind {
		case "autopay":
			return s.RecordModuleAutopayOccurrence(ctx, module, event, eventID, in)
		case "plan":
		default:
			return domain.Invalid("kind", "kind is plan or autopay")
		}
		if optString(in.PlanID) == "" || in.ProviderOccurrenceID == "" || in.DueOn == "" || in.AmountCents < int64(planZero) {
			return domain.Invalid("data", "a plan occurrence needs plan_id, provider_occurrence_id, due_on and amount_cents")
		}
		if !isDate(in.DueOn) {
			return domain.Invalid("due_on", "due_on is a date such as 2026-01-31")
		}
		if event == EventModulePlanPaid && optString(in.TransactionID) == "" {
			return domain.Invalid("transaction_id", "a paid occurrence names its transaction")
		}
		return s.recordModuleEvent(ctx, module, event, eventID, domain.ID(optString(in.PlanID)), optString(in.RecurringID), func(t *txn, plan PaymentPlan) (afterCommit, bool, error) {
			return s.recordModuleOccurrence(t, plan, event, in)
		})
	}
	return domain.Invalid("event", "use plan.authorization_finished, plan.occurrence_paid or plan.occurrence_failed")
}

// afterCommit is what an event's recording does once its transaction commits, such as
// emailing staff. It gets a context outside that transaction.
type afterCommit func(ctx context.Context)

// recordModuleEvent runs record for plan in one transaction with the event's dedupe row,
// which keeps the recurring id the event reported. The plan must be recorded with module.
// record reports whether it set the event aside (setAside); the row then says so, and
// that recurring id never starts the plan later (ownSchedule).
func (s *Service) recordModuleEvent(ctx context.Context, module, event, eventID string, id domain.ID, recurring string, record func(t *txn, plan PaymentPlan) (afterCommit, bool, error)) error {
	unlock := lockPlan(id)
	defer unlock()
	conn, err := s.planConn(ctx)
	if err != nil {
		return err
	}
	var seen int
	if err := conn.QueryRowContext(ctx, `SELECT COUNT(*) FROM payment_plan_module_events WHERE module_id = $1 AND event_id = $2`, module, eventID).Scan(&seen); err != nil {
		return err
	}
	if seen > planZero {
		return nil
	}
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return domain.NotFound("payment_plan")
	}
	if plan.Processor != module {
		return domain.Forbidden("This plan isn't recorded with this payment module, so its events aren't accepted.")
	}
	var after afterCommit
	err = s.write(context.WithoutCancel(ctx), domain.SystemPrincipal(), func(t *txn) error {
		c, err := s.planConn(t.ctx)
		if err != nil {
			return err
		}
		res, err := c.ExecContext(t.ctx, `INSERT INTO payment_plan_module_events (module_id, event_id, event, plan_id, recurring_id, received_at) VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (module_id, event_id) DO NOTHING`, module, eventID, event, string(plan.ID), recurring, s.now())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == int64(planZero) {
			if err == nil {
				err = errEventRepeat
			}
			return err
		}
		var aside bool
		if after, aside, err = record(t, plan); err != nil || !aside {
			return err
		}
		_, err = c.ExecContext(t.ctx, `UPDATE payment_plan_module_events SET set_aside = true WHERE module_id = $1 AND event_id = $2`, module, eventID)
		return err
	})
	if errors.Is(err, errEventRepeat) {
		return nil
	}
	if err != nil {
		return err
	}
	if after != nil {
		after(context.WithoutCancel(ctx))
	}
	return nil
}

// moduleTransaction is a module's charge as planPayment records it.
func moduleTransaction(id string) adapters.Transaction { return adapters.Transaction{ID: id} }

// recordFinished applies a session's outcome. It returns the emails to send once the
// transaction commits, and whether it set the event aside.
func (s *Service) recordFinished(t *txn, plan PaymentPlan, in planFinished) (afterCommit, bool, error) {
	c, err := s.planConn(t.ctx)
	if err != nil {
		return nil, false, err
	}
	// The outcome is kept on this plan's own call of this operation that opened the
	// session, and only the first finish counts, as the module sends one per session:
	// ownSchedule reads it to decide whether an unclear setup's installments start the
	// plan, so another plan's or another operation's session must never set it.
	if _, err := c.ExecContext(t.ctx, `UPDATE payment_plan_module_calls SET outcome = $4, updated_at = $5 WHERE plan_id = $1 AND module_id = $2 AND session_id = $3 AND operation = $6 AND outcome = ''`,
		string(plan.ID), plan.Processor, in.SessionID, in.Outcome, s.now(), in.Operation); err != nil {
		return nil, false, err
	}
	switch in.Operation + "/" + in.Outcome {
	case opCreatePlan + "/active", opCreatePlan + "/setup_failed", opCreatePlan + "/outcome_unknown":
		// Only a session for the plan's current offer can start it, mark it setup failed
		// or flag its setup as unclear, and only while the plan is offered. A repeat of the
		// finish that moved it changes nothing more.
		current, err := s.currentSession(t, plan, in.SessionID)
		if err != nil {
			return nil, false, err
		}
		repeat := in.Outcome == "active" && plan.RecurringID != "" && optString(in.RecurringID) == plan.RecurringID ||
			in.Outcome == "setup_failed" && plan.Status == PlanSetupFailed
		if !current || plan.Status != PlanOffered && !repeat {
			return s.recordEarlierFinish(t, plan, in)
		}
	case opUpdateMethod + "/updated", opUpdateMethod + "/outcome_unknown":
		// Only a card change session the core opened for the plan's current schedule can
		// change its method or flag it.
		current, err := s.currentMethodSession(t, plan, in.SessionID)
		if err != nil {
			return nil, false, err
		}
		if !current {
			return s.setAside(t, plan, asideEvent{
				history: "a card change from a session for another schedule finished on the payment module (" + in.Outcome + "); the plan didn't change",
				code:    "PAY-PLAN-OTHER-METHOD", logLine: "a card change from a session for another schedule finished on the payment module (" + in.Outcome + ")",
				title: "Check a payment plan with the payment module",
				text: "The payment module reported a card or bank account change from a session Togavsu didn't open for this payment plan's current schedule. The module reported: " + in.Outcome +
					". Togavsu didn't change the plan. Check the plan with the payment module, then mark the plan as checked.",
			})
		}
	}
	// A call of this operation that got no answer either opened this session or one this
	// session replaced, which has ended too. Its kept answer would send the browser to a
	// finished session, so the next try gets a new request_id.
	if _, err := c.ExecContext(t.ctx, `UPDATE payment_plan_module_calls SET status = $4, updated_at = $5 WHERE plan_id = $1 AND operation = $2 AND status = $3`,
		string(plan.ID), in.Operation, callWaiting, callAbandoned, s.now()); err != nil {
		return nil, false, err
	}
	before := plan
	recordDown := func() error {
		if in.DownPayment == nil || in.DownPayment.TransactionID == "" || !plan.DownPaymentID.IsZero() {
			return nil
		}
		pay, err := s.modulePayment(t, plan, domain.Cents(in.DownPayment.AmountCents), in.DownPayment.TransactionID)
		if err != nil {
			return err
		}
		plan.DownPaymentID = pay.ID
		return nil
	}
	switch in.Operation + "/" + in.Outcome {
	case opCreatePlan + "/active":
		if err := recordDown(); err != nil {
			return nil, false, err
		}
		if plan.Status == PlanOffered {
			plan.Status, plan.RecurringID = PlanActive, optString(in.RecurringID)
		}
		if err := t.updatePlan(plan); err != nil {
			return nil, false, err
		}
		if err := t.diff(RecordPlan, plan.ID, before, plan, "payment module"); err != nil {
			return nil, false, err
		}
		if before.Status == PlanOffered {
			return nil, false, t.event(EventPlanActivated, RecordPlan, plan.ID, plan.MatterID, "Payment plan of "+planMoney(plan.TotalCents)+" authorized", false)
		}
		return nil, false, nil
	case opCreatePlan + "/setup_failed":
		if err := recordDown(); err != nil {
			return nil, false, err
		}
		if plan.Status == PlanOffered {
			plan.Status = PlanSetupFailed
		}
		if err := t.updatePlan(plan); err != nil {
			return nil, false, err
		}
		if err := t.diff(RecordPlan, plan.ID, before, plan, "payment module"); err != nil {
			return nil, false, err
		}
		var tx string
		if in.DownPayment != nil {
			tx = in.DownPayment.TransactionID
		}
		return func(ctx context.Context) { s.sendModuleSetupFailed(ctx, plan, tx) }, false, nil
	case opCreatePlan + "/outcome_unknown":
		if err := recordDown(); err != nil {
			return nil, false, err
		}
		if err := t.updatePlan(plan); err != nil {
			return nil, false, err
		}
		if err := t.setAttention(before, attentionAuthorization); err != nil {
			return nil, false, err
		}
		plan.AttentionCode = attentionAuthorization
		return func(ctx context.Context) {
			s.logPaymentError(ctx, plan.MatterID, "PAY-PLAN-UNKNOWN", fmt.Sprintf("Plan %s: the payment module couldn't say whether the plan was set up.", plan.ID))
			s.sendModuleAttention(ctx, plan, "Check a payment plan with the payment module on "+s.planMatterNumber(ctx, plan),
				"The payment module couldn't say whether this payment plan was set up. Togavsu keeps it offered and records any installment the module reports. Check the plan with the payment module, then mark it as checked on the plan page so the client can try again.")
		}, false, nil
	case opUpdateMethod + "/updated":
		t.audit(RecordPlan, plan.ID, "payment_method", "", "changed on the payment module's page", "")
		// The session was opened for the plan's schedule. A module that set up the new
		// method as a new schedule reports its id; the plan follows it, and installments of
		// the old one are set aside from then on (ownSchedule).
		if recurring := optString(in.RecurringID); recurring != "" && recurring != plan.RecurringID {
			plan.RecurringID = recurring
			if err := t.updatePlan(plan); err != nil {
				return nil, false, err
			}
			if err := t.diff(RecordPlan, plan.ID, before, plan, "payment module changed the card"); err != nil {
				return nil, false, err
			}
		}
		return nil, false, t.event(EventPlanMethodChanged, RecordPlan, plan.ID, plan.MatterID, "Payment plan card or bank account changed", false)
	case opUpdateMethod + "/outcome_unknown":
		if err := t.setAttention(before, attentionMethod); err != nil {
			return nil, false, err
		}
		t.audit(RecordPlan, plan.ID, "payment_method", "", "change not confirmed by the payment module", "")
		return func(ctx context.Context) {
			s.logPaymentError(ctx, plan.MatterID, "PAY-PLAN-METHOD-UNKNOWN", fmt.Sprintf("Plan %s card change not confirmed by the payment module.", plan.ID))
			s.sendModuleAttention(ctx, plan, "Check a plan's card change with the payment module on "+s.planMatterNumber(ctx, plan),
				"The payment module couldn't say whether the client's new card or bank account was saved. The plan stays as it was in Togavsu and still counts the old one. Check with the payment module, then mark the plan as checked so the client can try again.")
		}, false, nil
	case opCreatePlan + "/declined", opCreatePlan + "/ended", opUpdateMethod + "/declined", opUpdateMethod + "/ended":
		if in.Outcome == "declined" {
			t.audit(RecordPlan, plan.ID, "authorization_session", "", "declined by the payment module", "")
		}
		return nil, false, nil
	}
	return nil, false, domain.Invalid("outcome", "operation and outcome don't go together")
}

func (s *Service) planMatterNumber(ctx context.Context, plan PaymentPlan) string {
	if m, err := s.d.Practice.Matter(ctx, plan.MatterID); err == nil {
		return m.Number
	}
	return "a matter"
}

// recordModuleOccurrence records an installment the module charged, the same way LawPay
// installments are recorded: one payment_plan_occurrences row, CORE-41 events and one
// payment per transaction id. Only installments of the plan's own schedule count
// (ownSchedule); an offered plan whose setup was unclear becomes active once its module
// reports charging it on a schedule the core hasn't set aside. Any other installment is
// set aside: its money is recorded once and the plan is flagged, but it isn't one of the
// plan's installments and changes nothing about the plan.
func (s *Service) recordModuleOccurrence(t *txn, plan PaymentPlan, event string, in ModuleOccurrence) (afterCommit, bool, error) {
	own, err := s.ownSchedule(t, plan, optString(in.RecurringID))
	if err != nil {
		return nil, false, err
	}
	if !own {
		what := "failed"
		ev := asideEvent{}
		if event == EventModulePlanPaid {
			what, ev.transaction, ev.cents = "paid", optString(in.TransactionID), in.AmountCents
		}
		ev.history = "an installment " + what + " on a schedule that isn't this plan's own; the plan didn't change"
		ev.code, ev.logLine = "PAY-PLAN-OTHER-SCHEDULE", "the payment module reported an installment "+what+" on a schedule that isn't this plan's own"
		ev.title = "Check a payment plan with the payment module"
		ev.text = "The payment module reported an installment " + what + " on a schedule that isn't this payment plan's own, most likely one it set up for an earlier version of the plan that the client finished after it was changed or withdrawn. " +
			"Togavsu recorded any money it charged but didn't count it as one of the plan's installments or change the plan. Check the plan with the payment module, cancel anything it still runs for the earlier version, then mark the plan as checked."
		return s.setAside(t, plan, ev)
	}
	stored, err := s.planOccurrences(t.ctx, plan.ID)
	if err != nil {
		return nil, false, err
	}
	var prev PlanOccurrence
	for _, o := range stored {
		if o.OccurrenceID == in.ProviderOccurrenceID {
			prev = o
		}
	}
	if prev.OccurrenceID == "" {
		// The module's installment ids are its own: LawPay or another module may use the
		// same id, so only this module's installments can conflict.
		other, err := t.occurrencePlan(plan.Processor, in.ProviderOccurrenceID)
		if err != nil {
			return nil, false, err
		}
		if other != "" && other != plan.ID {
			return nil, false, domain.Conflict("That provider_occurrence_id belongs to another plan on this payment module.")
		}
	}
	if plan.Status == PlanOffered {
		before := plan
		plan.Status, plan.RecurringID = PlanActive, optString(in.RecurringID)
		if err := t.updatePlan(plan); err != nil {
			return nil, false, err
		}
		if err := t.diff(RecordPlan, plan.ID, before, plan, "payment module reported an installment"); err != nil {
			return nil, false, err
		}
		if err := t.event(EventPlanActivated, RecordPlan, plan.ID, plan.MatterID, "Payment plan of "+planMoney(plan.TotalCents)+" running", false); err != nil {
			return nil, false, err
		}
	}
	o := adapters.Occurrence{ID: in.ProviderOccurrenceID, DueDate: in.DueOn, AmountCents: in.AmountCents, Attempts: in.Attempts, Status: adapters.OccurrenceFailed}
	if event == EventModulePlanPaid {
		o.Status, o.TransactionID = adapters.OccurrencePaid, optString(in.TransactionID)
	}
	row, changed, err := s.recordOccurrence(t, plan, prev, o, "", s.planTrustID(t.ctx))
	if err != nil {
		return nil, false, err
	}
	if err := s.settlePlanStatus(t, plan); err != nil {
		return nil, false, err
	}
	if changed == InstallmentFailed {
		return func(ctx context.Context) { s.sendPlanFailure(ctx, plan, row) }, false, nil
	}
	return nil, false, nil
}

// planTrustID is the core trust account plan deposits are recorded in.
func (s *Service) planTrustID(ctx context.Context) domain.ID {
	return domain.ID(s.setting(ctx, "lawpay.core_trust_account"))
}

// modulePayment records money a plan's module charged once per transaction id: a trust
// deposit, or an operating payment applied to the plan's invoices.
func (s *Service) modulePayment(t *txn, plan PaymentPlan, amount domain.Cents, transaction string) (Payment, error) {
	if pay, err := s.planPaymentByReference(t, plan, transaction); err != nil || !pay.ID.IsZero() {
		return pay, err
	}
	return s.planPayment(t, plan, amount, moduleTransaction(transaction), s.planTrustID(t.ctx))
}

// planPaymentByReference is the plan's payment with that transaction id, if any.
func (s *Service) planPaymentByReference(t *txn, plan PaymentPlan, transaction string) (Payment, error) {
	if !onModule(plan) {
		return s.paymentByTransaction(t, transaction)
	}
	pays, _, err := findOf[Payment](t.ctx, s.d.Store, kindPayment, Where{MatterID: plan.MatterID})
	if err != nil {
		return Payment{}, err
	}
	for _, p := range pays {
		if p.Source == plan.Processor && p.ReferenceNumber == transaction {
			return p, nil
		}
	}
	return Payment{}, nil
}

// sendModuleSetupFailed tells the firm the module charged the down payment but set up no
// installments. Nothing is charged again.
func (s *Service) sendModuleSetupFailed(ctx context.Context, plan PaymentPlan, transaction string) {
	if transaction == "" {
		transaction = "none"
	}
	text := "The payment module charged the down payment but didn't set up the installments, so the plan is marked setup failed. Togavsu recorded the down payment and won't charge again. Contact the client to agree what happens next."
	s.sendModuleAttention(ctx, plan, "Payment plan set up failed", text+"\nDown payment transaction id: "+transaction)
}

// sendModuleAttention emails and notifies the plan's staff, as payments.plan_failure_notify
// says, inside the wall.
func (s *Service) sendModuleAttention(ctx context.Context, plan PaymentPlan, title, text string) {
	plan = s.viewPlan(ctx, plan, nil)
	to, ids := s.planStaff(ctx, plan.MatterID, s.setting(ctx, "payments.plan_failure_notify"))
	if len(to) == planZero && len(ids) == planZero {
		to, ids = s.planStaff(ctx, plan.MatterID, settings.PlanNotifyAttorneyAndAdmins)
	}
	s.mailPlan(ctx, to, title, fmt.Sprintf("%s\n\nClient: %s\nMatter: %s, %s\nPlan total: %s\nPayment module: %s\nTime: %s\n", text, plan.PayerName, plan.MatterNumber, plan.MatterName,
		planMoney(plan.TotalCents), s.planModule(ctx, plan.Processor).Name, s.now().UTC().Format(time.RFC3339)))
	if s.plans.Notify != nil && len(ids) > planZero {
		if err := s.plans.Notify(ctx, ids, "payment_plan_attention", title, "/billing/plans/"+string(plan.ID), plan.MatterID); err != nil {
			logPlan("notice: %v", err)
		}
	}
}

// PlanRunsOnModule reports whether a plan is recorded with a payment module rather than
// LawPay. It returns nothing about the plan itself; the call that follows checks access.
func (s *Service) PlanRunsOnModule(ctx context.Context, id domain.ID) bool {
	plan, err := s.loadPlan(ctx, id)
	return err == nil && onModule(plan)
}
