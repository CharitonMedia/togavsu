package coretest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// PaymentPlansContract is the contract a processor module provides to run payment plans
// in place of built-in LawPay (batch 3 PRD 5.8).
const PaymentPlansContract = "payment.plans.v1"

// PlanProcessorBaseManifest is the manifest tail a payment.plans.v1 provider of the base
// contract declares: the payment_processor destinations and the five operations, each at
// /plans/<operation>, without the optional start_autopay_payment. Use it with a
// PlanProcessor made WithoutCheckout.
const PlanProcessorBaseManifest = "payment_processor:\n  destinations:\n    - trust\n    - operating\nprovides:\n  - contract: payment.plans.v1\n    operations:\n" +
	"      - name: create_plan\n        path: /plans/create_plan\n" +
	"      - name: update_method\n        path: /plans/update_method\n" +
	"      - name: cancel_plan\n        path: /plans/cancel_plan\n" +
	"      - name: schedule_invoice\n        path: /plans/schedule_invoice\n" +
	"      - name: cancel_scheduled\n        path: /plans/cancel_scheduled\n"

// PlanProcessorManifest is the manifest tail a payment.plans.v1 provider declares: the
// payment_processor destinations, the five operations and start_autopay_payment, each at /plans/<operation>.
const PlanProcessorManifest = PlanProcessorBaseManifest +
	"      - name: start_autopay_payment\n        path: /plans/start_autopay_payment\n"

// PlanCall is one verified call the core made to the plan processor.
type PlanCall struct {
	Operation, RequestID, PlanID string
	Input                        map[string]any
}

// PlanSession is one authorization session create_plan, update_method or
// start_autopay_payment opened. For start_autopay_payment, PlanID is the core's processor
// initialization id.
type PlanSession struct {
	ID, PlanID, Operation, URL, ReturnURL string
	Open                                  bool
}

type fakePlan struct {
	input       map[string]any
	recurringID string
	cancelled   bool
}

type planScript struct {
	operation, code, message string
	lose                     bool
	result                   map[string]any
}

// PlanProcessor is a deterministic in-process payment.plans.v1 provider. It checks the
// core's signature and identity on every call, replays the same answer for the same
// request_id, and never calls an outside service. Push its events with Finish,
// Occurrence or PushEvent; they go through the real core with the module's own token.
type PlanProcessor struct {
	core   *Core
	module string

	mu       sync.Mutex
	replies  map[string][]byte
	plans    map[string]*fakePlan
	sessions []PlanSession
	calls    []PlanCall
	scripts  []planScript
	refused  int
	seq      int

	// Invoice autopay (schedule_invoice and cancel_scheduled): the processor grants the
	// core delivered by payment id, the charges the module made by charge id with their
	// matter, and the invoice charges it holds in the order it scheduled them.
	grants    map[string]string
	charges   map[string]string
	scheduled []*ScheduledInvoice
	down      map[string]bool
	losing    map[string]bool
	// beforeCheckout runs once, on the next start_autopay_payment, before it is answered.
	beforeCheckout func(in map[string]any)
	// noCheckout is a base contract provider's: it doesn't provide start_autopay_payment,
	// so it opens no page and Pay needs no session.
	noCheckout bool
}

// ScheduledInvoice is one invoice charge the core scheduled with schedule_invoice.
type ScheduledInvoice struct {
	ID, AutopayID, InvoiceID, MatterID, SourceChargeID, ScheduledFor string
	AmountCents                                                      int64
	// Status is scheduled, cancelled, paid or failed. A failed charge may still be retried
	// by the processor until cancel_scheduled cancels it.
	Status        string
	TransactionID string
}

// NewPlanProcessor makes a plan processor for module. Register its Handler with c.Serve
// before installing a module whose manifest ends with PlanProcessorManifest.
func NewPlanProcessor(c *Core, module string) *PlanProcessor {
	return &PlanProcessor{core: c, module: module, replies: map[string][]byte{}, plans: map[string]*fakePlan{}, grants: map[string]string{}, charges: map[string]string{}, down: map[string]bool{}, losing: map[string]bool{}}
}

// WithoutCheckout makes p a provider of the base payment.plans.v1 contract, the five
// operations without start_autopay_payment (install it with PlanProcessorBaseManifest): it
// refuses start_autopay_payment, and Pay needs no open session for the payment. The core
// offers no autopay box for such a provider, since the client can pay a module only on the
// page start_autopay_payment opens. It returns p.
func (p *PlanProcessor) WithoutCheckout() *PlanProcessor {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.noCheckout = true
	return p
}

// FailNext answers the next call of operation with the contract error code and changes
// nothing.
func (p *PlanProcessor) FailNext(operation, code string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scripts = append(p.scripts, planScript{operation: operation, code: code})
}

// FailNextSaying is FailNext with message as the error's message, in place of the
// synthetic sentence FailNext answers with. code is sent as given too, so a test can answer
// with a code the contract doesn't have, or with words a processor echoed (PLN-13).
func (p *PlanProcessor) FailNextSaying(operation, code, message string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scripts = append(p.scripts, planScript{operation: operation, code: code, message: message})
}

// AnswerNext answers the next call of operation with result, as is, and does nothing. The
// answer is kept for that request_id, so a repeat gets the same result.
func (p *PlanProcessor) AnswerNext(operation string, result map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scripts = append(p.scripts, planScript{operation: operation, result: result})
}

// LoseNextAnswer does the next call of operation but answers HTTP 503, as if the answer
// never reached the core. A call again with the same request_id gets the kept answer.
func (p *PlanProcessor) LoseNextAnswer(operation string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scripts = append(p.scripts, planScript{operation: operation, lose: true})
}

// BeforeNextCheckoutAnswer runs fn with the input of the next start_autopay_payment call
// while the core still waits for its answer, as a module that acts on its grant before it
// answers would. fn may call the core.
func (p *PlanProcessor) BeforeNextCheckoutAnswer(fn func(in map[string]any)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.beforeCheckout = fn
}

// SetLosing makes every answer to operation HTTP 503, as if none reached the core, until it
// is set back to false. The first call still does its work and keeps its answer for its
// request_id; a later call with that request_id does nothing new.
func (p *PlanProcessor) SetLosing(operation string, losing bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.losing[operation] = losing
}

// SetUnavailable makes every call of operation answer unavailable, doing nothing and
// keeping no answer, until it is set back to false.
func (p *PlanProcessor) SetUnavailable(operation string, down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down[operation] = down
}

// Calls returns the verified calls in arrival order, replays included.
func (p *PlanProcessor) Calls() []PlanCall {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]PlanCall(nil), p.calls...)
}

// Refused counts calls refused for a bad signature or identity.
func (p *PlanProcessor) Refused() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refused
}

// Sessions returns every session opened, in order.
func (p *PlanProcessor) Sessions() []PlanSession {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]PlanSession(nil), p.sessions...)
}

// LastSession is the newest session opened for plan.
func (p *PlanProcessor) LastSession(plan string) PlanSession {
	p.core.T.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for i := len(p.sessions) - one; i >= zero; i-- {
		if p.sessions[i].PlanID == plan {
			return p.sessions[i]
		}
	}
	p.core.T.Fatalf("coretest: no plan session for %s", plan)
	return PlanSession{}
}

// RecurringID is the schedule id the processor holds for plan, or "".
func (p *PlanProcessor) RecurringID(plan string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if fp := p.plans[plan]; fp != nil {
		return fp.recurringID
	}
	return ""
}

// Cancelled reports whether the processor cancelled plan's schedule.
func (p *PlanProcessor) Cancelled(plan string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	fp := p.plans[plan]
	return fp != nil && fp.cancelled
}

// Handler serves the operations for the deployed module m.
func (p *PlanProcessor) Handler(m Module) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sender, body, err := ReadDelivery(m, r)
		if grant := r.Header.Get(modules.TaskAuthorizationHeader); grant != "" && err == nil {
			// payment.processor_authorized: keep the grant for the payment it binds.
			var ev struct {
				Auth struct {
					PaymentID string `json:"payment_id"`
				} `json:"processor_authorization"`
			}
			if json.Unmarshal(body, &ev) == nil && ev.Auth.PaymentID != "" {
				p.mu.Lock()
				p.grants[ev.Auth.PaymentID] = grant
				p.mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if err == nil && sender == "core" && r.Header.Get("X-Togavsu-Contract") == "" {
			// Another core event the module subscribes to: taken and ignored.
			w.WriteHeader(http.StatusNoContent)
			return
		}
		op := r.Header.Get("X-Togavsu-Contract-Operation")
		p.mu.Lock()
		base := p.noCheckout
		p.mu.Unlock()
		if err != nil || sender != "core" || (base && op == "start_autopay_payment") || r.Header.Get("X-Togavsu-Contract-Consumer") != "core" ||
			r.Header.Get("X-Togavsu-Contract") != PaymentPlansContract || r.URL.Path != "/plans/"+op || r.Header.Get("X-Togavsu-Context-Token") != "" {
			p.mu.Lock()
			p.refused++
			p.mu.Unlock()
			http.Error(w, "invalid caller", http.StatusUnauthorized)
			return
		}
		var env struct {
			RequestID string         `json:"request_id"`
			Input     map[string]any `json:"input"`
		}
		dec := json.NewDecoder(bytes.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&env); err != nil || env.RequestID == "" || env.Input == nil {
			http.Error(w, "invalid request envelope", http.StatusBadRequest)
			return
		}
		plan, _ := env.Input["plan_id"].(string)
		if plan == "" {
			plan, _ = env.Input["autopay_id"].(string)
		}
		if plan == "" {
			plan, _ = env.Input["initialization_id"].(string)
		}
		if op == "start_autopay_payment" {
			p.mu.Lock()
			hook := p.beforeCheckout
			p.beforeCheckout = nil
			p.mu.Unlock()
			if hook != nil {
				hook(env.Input)
			}
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		p.calls = append(p.calls, PlanCall{Operation: op, RequestID: env.RequestID, PlanID: plan, Input: env.Input})
		if prior, ok := p.replies[env.RequestID]; ok {
			if p.losing[op] {
				http.Error(w, "synthetic lost answer", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(prior)
			return
		}
		if p.down[op] {
			p.answer(w, env.RequestID, nil, "unavailable")
			return
		}
		lose := false
		for i, s := range p.scripts {
			if s.operation != op {
				continue
			}
			p.scripts = append(p.scripts[:i], p.scripts[i+one:]...)
			if s.code != "" || s.result != nil {
				p.answerSaying(w, env.RequestID, s.result, s.code, s.message)
				return
			}
			lose = s.lose
			break
		}
		result, code := p.serve(op, plan, env.Input)
		answer := p.answer(nil, env.RequestID, result, code)
		if lose || p.losing[op] {
			http.Error(w, "synthetic lost answer", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	})
}

// answer builds the response envelope, keeps it for request_id and writes it when w is set.
func (p *PlanProcessor) answer(w http.ResponseWriter, request string, result map[string]any, code string) []byte {
	return p.answerSaying(w, request, result, code, "")
}

// answerSaying is answer with message as an error's message; empty is the synthetic
// sentence.
func (p *PlanProcessor) answerSaying(w http.ResponseWriter, request string, result map[string]any, code, message string) []byte {
	var out []byte
	if code != "" {
		if message == "" {
			message = "Synthetic processor answered " + code + "."
		}
		out, _ = json.Marshal(map[string]any{"ok": false, "error": map[string]string{"code": code, "message": message}})
	} else {
		out, _ = json.Marshal(map[string]any{"ok": true, "result": result})
	}
	if code != "unavailable" {
		p.replies[request] = out
	}
	if w != nil {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}
	return out
}

// serve does one operation; the caller holds p.mu.
func (p *PlanProcessor) serve(op, plan string, in map[string]any) (map[string]any, string) {
	fp := p.plans[plan]
	switch op {
	case "create_plan":
		if fp != nil && (fp.recurringID != "" || fp.cancelled) {
			return nil, "already_active"
		}
		if fp == nil {
			fp = &fakePlan{}
			p.plans[plan] = fp
		}
		fp.input = in
		return p.open(plan, op, in), ""
	case "update_method":
		if fp == nil {
			return nil, "not_found"
		}
		if fp.cancelled {
			return nil, "plan_ended"
		}
		return p.open(plan, op, in), ""
	case "cancel_plan":
		if fp == nil {
			return nil, "not_found"
		}
		// A plan with no schedule only has its sessions ended, and a later create_plan
		// may open a new one; a schedule is cancelled for good.
		p.endSessions(plan, "")
		if fp.recurringID != "" {
			fp.cancelled = true
		}
		var recurring any
		if fp.recurringID != "" {
			recurring = fp.recurringID
		}
		return map[string]any{"plan_id": plan, "recurring_id": recurring, "status": "cancelled"}, ""
	case "schedule_invoice":
		return p.scheduleInvoice(in)
	case "start_autopay_payment":
		// The first payment of an autopay: a session on the module's own page for the
		// trust deposit the core's processor initialization binds.
		str := func(k string) string { v, _ := in[k].(string); return v }
		amount, _ := in["amount_cents"].(float64)
		back := str("return_url")
		if plan == "" || str("payment_id") == "" || str("matter_id") == "" || str("contact_id") == "" || str("trust_account_id") == "" ||
			str("destination") != "trust" || amount < float64(one) || len(back) < len("https://") || back[:len("https://")] != "https://" {
			return nil, "invalid_input"
		}
		return p.open(plan, op, in), ""
	case "cancel_scheduled":
		id, _ := in["scheduled_id"].(string)
		for _, si := range p.scheduled {
			if si.ID != id {
				continue
			}
			if si.Status == "paid" {
				return nil, "already_charged"
			}
			// A failed charge's processor retries are cancelled too, so it can't collect
			// the charge later; the answer comes once nothing more will run.
			if si.Status == "scheduled" || si.Status == "failed" {
				si.Status = "cancelled"
			}
			return map[string]any{"scheduled_id": si.ID, "status": "cancelled"}, ""
		}
		return nil, "not_found"
	}
	return nil, "unavailable"
}

// scheduleInvoice does schedule_invoice; the caller holds p.mu.
func (p *PlanProcessor) scheduleInvoice(in map[string]any) (map[string]any, string) {
	str := func(k string) string { v, _ := in[k].(string); return v }
	amount, _ := in["amount_cents"].(float64)
	if str("autopay_id") == "" || str("invoice_id") == "" || str("scheduled_for") == "" || amount < float64(one) {
		return nil, "invalid_input"
	}
	if matter, ok := p.charges[str("source_charge_id")]; !ok || matter != str("matter_id") {
		return nil, "not_found"
	}
	for _, si := range p.scheduled {
		if si.InvoiceID == str("invoice_id") && si.Status == "scheduled" {
			return nil, "already_scheduled"
		}
	}
	p.seq++
	si := &ScheduledInvoice{ID: fmt.Sprintf("synthetic-autopay-%d", p.seq), AutopayID: str("autopay_id"), InvoiceID: str("invoice_id"), MatterID: str("matter_id"),
		SourceChargeID: str("source_charge_id"), ScheduledFor: str("scheduled_for"), AmountCents: int64(amount), Status: "scheduled"}
	p.scheduled = append(p.scheduled, si)
	return map[string]any{"scheduled_id": si.ID, "status": "scheduled"}, ""
}

// ScheduledInvoices lists the invoice charges the processor holds, in the order the core
// scheduled them.
func (p *PlanProcessor) ScheduledInvoices() []ScheduledInvoice {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]ScheduledInvoice, 0, len(p.scheduled))
	for _, si := range p.scheduled {
		out = append(out, *si)
	}
	return out
}

// Grant is the processor grant the core delivered for payment, after delivering the
// core's queued events; "" when none came.
func (p *PlanProcessor) Grant(payment string) string {
	p.core.T.Helper()
	p.core.DeliverEvents()
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.grants[payment]
}

// Pay records the payment init (a processor-initializations answer) binds, as the module
// does once the payer's card is charged on its own page: it delivers the core's events,
// takes the grant, and calls createPayment with the module's token, the grant, status
// completed and charge as the reference_number. The module can then schedule invoices
// from charge. With the autopay box ticked, the payer enters the card only on the page
// start_autopay_payment opened for init, so that session must be open; Pay ends it. A
// provider made WithoutCheckout opens no page and needs no session.
func (p *PlanProcessor) Pay(init Resp, charge string) Resp {
	p.core.T.Helper()
	payment, _ := init.JSON["payment_id"].(string)
	grant := p.Grant(payment)
	if grant == "" {
		p.core.T.Fatalf("coretest: no processor grant delivered for payment %s", payment)
	}
	p.mu.Lock()
	base := p.noCheckout
	p.mu.Unlock()
	if init.JSON["autopay"] == true && !base {
		id, _ := init.JSON["id"].(string)
		p.mu.Lock()
		found := false
		for i := range p.sessions {
			if s := &p.sessions[i]; s.PlanID == id && s.Operation == "start_autopay_payment" && s.Open {
				s.Open, found = false, true
			}
		}
		p.mu.Unlock()
		if !found {
			p.core.T.Fatalf("coretest: no open start_autopay_payment session for initialization %s", id)
		}
	}
	body := map[string]any{"contact_id": init.JSON["contact_id"], "matter_id": init.JSON["matter_id"], "amount_cents": init.JSON["amount_cents"],
		"destination": init.JSON["destination"], "method": "card", "status": "completed", "reference_number": charge}
	if acct := init.JSON["trust_account_id"]; acct != nil {
		body["trust_account_id"] = acct
	}
	if repl := init.JSON["replenishment_request_id"]; repl != nil {
		body["replenishment_request_id"] = repl
	}
	matter, _ := init.JSON["matter_id"].(string)
	p.mu.Lock()
	p.charges[charge] = matter
	p.mu.Unlock()
	return p.core.ModuleClient(p.module).Do(http.MethodPost, "/api/v1/payments", body, modules.TaskAuthorizationHeader, grant)
}

// RunScheduledInvoice charges one scheduled invoice charge as the processor would on its
// date, paid or failed with reason, and pushes the occurrence event of kind autopay
// through the core. It returns the core's answer and the envelope, so a test can push it
// again.
func (p *PlanProcessor) RunScheduledInvoice(id string, paid bool, reason string) (Resp, modulekit.BindingContractEvent) {
	p.core.T.Helper()
	p.mu.Lock()
	var si *ScheduledInvoice
	for _, s := range p.scheduled {
		if s.ID == id {
			si = s
		}
	}
	if si == nil {
		p.mu.Unlock()
		p.core.T.Fatalf("coretest: no scheduled invoice charge %s", id)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	data := map[string]any{"kind": "autopay", "plan_id": nil, "recurring_id": nil, "autopay_id": si.AutopayID, "invoice_id": si.InvoiceID, "scheduled_id": si.ID,
		"provider_occurrence_id": "occ-" + si.ID, "due_on": si.ScheduledFor, "amount_cents": si.AmountCents, "attempts": one, "transaction_id": nil}
	event := "plan.occurrence_paid"
	if paid {
		si.Status, si.TransactionID = "paid", si.ID+"-tx"
		data["transaction_id"], data["paid_at"] = si.TransactionID, now
	} else {
		si.Status = "failed"
		event = "plan.occurrence_failed"
		data["failed_at"], data["reason"] = now, reason
	}
	p.mu.Unlock()
	return p.PushEvent(event, data)
}

// RetryScheduledInvoice is the processor's own retry of a failed invoice charge, as it
// may run some days after a decline: while the charge is still failed, it charges it,
// paid, and pushes the paid occurrence event through the core, and reports true. A charge
// whose retries were cancelled (cancel_scheduled), or that isn't failed, runs nothing,
// and RetryScheduledInvoice reports false.
func (p *PlanProcessor) RetryScheduledInvoice(id string) (Resp, bool) {
	p.core.T.Helper()
	p.mu.Lock()
	live := false
	for _, s := range p.scheduled {
		if s.ID == id && s.Status == "failed" {
			live = true
		}
	}
	p.mu.Unlock()
	if !live {
		return Resp{}, false
	}
	r, _ := p.RunScheduledInvoice(id, true, "")
	return r, true
}

// RunScheduledInvoiceUnreported charges one scheduled invoice charge as the processor
// would on its date, paid with a transaction, and pushes no occurrence event, as a module
// whose event never reached the core. Every later cancel_scheduled for it answers
// already_charged, as a real module's does once the schedule ran.
func (p *PlanProcessor) RunScheduledInvoiceUnreported(id string) {
	p.core.T.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.scheduled {
		if s.ID == id {
			s.Status, s.TransactionID = "paid", s.ID+"-tx"
			return
		}
	}
	p.core.T.Fatalf("coretest: no scheduled invoice charge %s", id)
}

// DropScheduledInvoice forgets a scheduled invoice charge, as a processor that lost it
// would; cancel_scheduled then answers not_found.
func (p *PlanProcessor) DropScheduledInvoice(id string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, s := range p.scheduled {
		if s.ID == id {
			p.scheduled = append(p.scheduled[:i], p.scheduled[i+one:]...)
			return
		}
	}
}

// open ends plan's open sessions for op and opens a new one; the caller holds p.mu.
func (p *PlanProcessor) open(plan, op string, in map[string]any) map[string]any {
	p.endSessions(plan, op)
	p.seq++
	id := fmt.Sprintf("synthetic-session-%d", p.seq)
	back, _ := in["return_url"].(string)
	s := PlanSession{ID: id, PlanID: plan, Operation: op, URL: "https://plans.synthetic-processor.test/authorize/" + id, ReturnURL: back, Open: true}
	p.sessions = append(p.sessions, s)
	return map[string]any{"session_id": s.ID, "authorization_url": s.URL}
}

func (p *PlanProcessor) endSessions(plan, op string) {
	for i := range p.sessions {
		if p.sessions[i].PlanID == plan && (op == "" || p.sessions[i].Operation == op) {
			p.sessions[i].Open = false
		}
	}
}

// PlanDownPayment is the down payment a finished create_plan session reports.
type PlanDownPayment struct {
	TransactionID string `json:"transaction_id"`
	AmountCents   int64  `json:"amount_cents"`
	PaidAt        string `json:"paid_at"`
}

// Finish ends session with outcome (active, setup_failed, declined, outcome_unknown,
// updated or ended), as the payer would on the processor's page, and pushes
// plan.authorization_finished through the core. down is the charged down payment, or nil.
// It returns the core's answer and the pushed envelope, so a test can push it again.
func (p *PlanProcessor) Finish(session, outcome string, down *PlanDownPayment) (Resp, modulekit.BindingContractEvent) {
	p.core.T.Helper()
	return p.FinishSaying(session, outcome, down, "")
}

// FinishSaying is Finish with the module's own reason for an outcome that starts no
// plan; an empty reason is a synthetic sentence. The core keeps none of its words.
func (p *PlanProcessor) FinishSaying(session, outcome string, down *PlanDownPayment, said string) (Resp, modulekit.BindingContractEvent) {
	p.core.T.Helper()
	p.mu.Lock()
	var s *PlanSession
	for i := range p.sessions {
		if p.sessions[i].ID == session {
			s = &p.sessions[i]
		}
	}
	if s == nil {
		p.mu.Unlock()
		p.core.T.Fatalf("coretest: no plan session %s", session)
	}
	s.Open = false
	var recurring any
	fp := p.plans[s.PlanID]
	if outcome == "active" || outcome == "updated" {
		p.seq++
		fp.recurringID = fmt.Sprintf("synthetic-recurring-%d", p.seq)
		recurring = fp.recurringID
	}
	var reason any
	if recurring == nil {
		reason = "Synthetic processor reported " + outcome + "."
		if said != "" {
			reason = said
		}
	}
	data := map[string]any{"session_id": s.ID, "plan_id": s.PlanID, "operation": s.Operation, "outcome": outcome,
		"recurring_id": recurring, "down_payment": down, "reason": reason, "finished_at": time.Now().UTC().Format(time.RFC3339)}
	p.mu.Unlock()
	return p.PushEvent("plan.authorization_finished", data)
}

// PlanOccurrence is one installment the processor reports for a plan.
type PlanOccurrence struct {
	ProviderOccurrenceID, DueOn string
	AmountCents                 int64
	Attempts                    int
	// TransactionID is set for a paid installment and may be set for a failed one.
	TransactionID string
	// Reason is the plain words for staff on a failed installment.
	Reason string
}

// Occurrence pushes plan.occurrence_paid, or plan.occurrence_failed when paid is false,
// for plan through the core.
func (p *PlanProcessor) Occurrence(plan string, paid bool, o PlanOccurrence) (Resp, modulekit.BindingContractEvent) {
	p.core.T.Helper()
	recurring := p.RecurringID(plan)
	var tx, rec any
	if o.TransactionID != "" {
		tx = o.TransactionID
	}
	if recurring != "" {
		rec = recurring
	}
	now := time.Now().UTC().Format(time.RFC3339)
	data := map[string]any{"kind": "plan", "plan_id": plan, "recurring_id": rec, "autopay_id": nil, "invoice_id": nil, "scheduled_id": nil,
		"provider_occurrence_id": o.ProviderOccurrenceID, "due_on": o.DueOn, "amount_cents": o.AmountCents, "attempts": o.Attempts, "transaction_id": tx}
	event := "plan.occurrence_paid"
	if paid {
		data["paid_at"] = now
	} else {
		event = "plan.occurrence_failed"
		data["failed_at"] = now
		data["reason"] = o.Reason
	}
	return p.PushEvent(event, data)
}

// PushEvent pushes one payment.plans.v1 event with a new event_id through the core with
// the module's own token, and returns the answer and the envelope.
func (p *PlanProcessor) PushEvent(event string, data any) (Resp, modulekit.BindingContractEvent) {
	p.core.T.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		p.core.T.Fatal(err)
	}
	id, err := domain.NewID()
	if err != nil {
		p.core.T.Fatal(err)
	}
	ev := modulekit.BindingContractEvent{Contract: PaymentPlansContract, Event: event, EventID: string(id), OccurredAt: time.Now().UTC().Format(time.RFC3339), Data: raw}
	return p.core.PushContractEvent(p.module, ev), ev
}

// UsePlanProcessor points payments.processor at module, with the core trust account the
// plan deposits land in, so new plans are saved with that module.
func (c *Core) UsePlanProcessor(module string) {
	c.T.Helper()
	c.EnablePaymentPlans()
	c.Admin.Must(http.StatusOK, "PATCH", "/api/v1/settings/payments.processor", map[string]any{"value": module})
}

// AuthorizeModulePlan authorizes plan id as who for a plan on a payment module: no
// token, the authorize box ticked. It returns the core's answer, which carries the
// module's authorization_url.
func (c *Core) AuthorizeModulePlan(who *User, id string) Resp {
	c.T.Helper()
	return who.Do("POST", "/api/v1/payment-plans/"+id+"/authorize", map[string]any{"authorize": true})
}
