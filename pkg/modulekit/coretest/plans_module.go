package coretest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// PaymentPlansContract is the contract a processor module provides to run payment plans
// in place of built-in LawPay (batch 3 PRD 5.8).
const PaymentPlansContract = "payment.plans.v1"

// PlanProcessorManifest is the manifest tail a payment.plans.v1 provider declares: the
// payment_processor destinations and all five operations, each at /plans/<operation>.
const PlanProcessorManifest = "payment_processor:\n  destinations:\n    - trust\n    - operating\nprovides:\n  - contract: payment.plans.v1\n    operations:\n" +
	"      - name: create_plan\n        path: /plans/create_plan\n" +
	"      - name: update_method\n        path: /plans/update_method\n" +
	"      - name: cancel_plan\n        path: /plans/cancel_plan\n" +
	"      - name: schedule_invoice\n        path: /plans/schedule_invoice\n" +
	"      - name: cancel_scheduled\n        path: /plans/cancel_scheduled\n"

// PlanCall is one verified call the core made to the plan processor.
type PlanCall struct {
	Operation, RequestID, PlanID string
	Input                        map[string]any
}

// PlanSession is one authorization session create_plan or update_method opened.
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
	operation, code string
	lose            bool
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
}

// NewPlanProcessor makes a plan processor for module. Register its Handler with c.Serve
// before installing a module whose manifest ends with PlanProcessorManifest.
func NewPlanProcessor(c *Core, module string) *PlanProcessor {
	return &PlanProcessor{core: c, module: module, replies: map[string][]byte{}, plans: map[string]*fakePlan{}}
}

// FailNext answers the next call of operation with the contract error code and changes
// nothing.
func (p *PlanProcessor) FailNext(operation, code string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scripts = append(p.scripts, planScript{operation: operation, code: code})
}

// LoseNextAnswer does the next call of operation but answers HTTP 503, as if the answer
// never reached the core. A call again with the same request_id gets the kept answer.
func (p *PlanProcessor) LoseNextAnswer(operation string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scripts = append(p.scripts, planScript{operation: operation, lose: true})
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

// Handler serves the five operations for the deployed module m.
func (p *PlanProcessor) Handler(m Module) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sender, body, err := ReadDelivery(m, r)
		op := r.Header.Get("X-Togavsu-Contract-Operation")
		if err != nil || sender != "core" || r.Header.Get("X-Togavsu-Contract-Consumer") != "core" ||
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
		p.mu.Lock()
		defer p.mu.Unlock()
		p.calls = append(p.calls, PlanCall{Operation: op, RequestID: env.RequestID, PlanID: plan, Input: env.Input})
		if prior, ok := p.replies[env.RequestID]; ok {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(prior)
			return
		}
		lose := false
		for i, s := range p.scripts {
			if s.operation != op {
				continue
			}
			p.scripts = append(p.scripts[:i], p.scripts[i+one:]...)
			if s.code != "" {
				p.answer(w, env.RequestID, nil, s.code)
				return
			}
			lose = s.lose
			break
		}
		result, code := p.serve(op, plan, env.Input)
		answer := p.answer(nil, env.RequestID, result, code)
		if lose {
			http.Error(w, "synthetic lost answer", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer)
	})
}

// answer builds the response envelope, keeps it for request_id and writes it when w is set.
func (p *PlanProcessor) answer(w http.ResponseWriter, request string, result map[string]any, code string) []byte {
	var out []byte
	if code != "" {
		out, _ = json.Marshal(map[string]any{"ok": false, "error": map[string]string{"code": code, "message": "Synthetic processor answered " + code + "."}})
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
	}
	return nil, "unavailable"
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
