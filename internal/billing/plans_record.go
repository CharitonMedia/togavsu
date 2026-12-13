package billing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// Recording installments (PRD 5.6). Money is written only from what the 8am API returns:
// a poll on payments.plan_poll_minutes, and a read when /hooks/lawpay names a plan's
// recurring charge. Each payment is keyed by its LawPay transaction id, so a second read
// writes nothing. Togavsu never retries a charge.

// PollPlans reads every running LawPay plan's occurrences once. It returns how many plans
// it read; one plan's failure doesn't stop the others.
func (s *Service) PollPlans(ctx context.Context) (int, error) {
	if _, err := s.planDB(); err != nil {
		return 0, nil
	}
	plans, err := s.planRows(ctx, PlanFilter{Status: []string{PlanActive, PlanPastDue}})
	if err != nil {
		return 0, err
	}
	var n int
	for _, plan := range plans {
		if plan.RecurringID == "" || plan.Processor != BuiltinLawPay {
			continue
		}
		if err := s.RecordPlan(ctx, plan.ID); err != nil {
			logPlan("read plan %s: %v", plan.ID, err)
			continue
		}
		n++
	}
	return n, nil
}

// NudgePlans reads the plans a LawPay webhook names by recurring charge id. The webhook
// writes nothing itself; the read does.
func (s *Service) NudgePlans(ctx context.Context, raw []byte) int {
	if _, err := s.planDB(); err != nil {
		return planZero
	}
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return planZero
	}
	var n int
	for _, id := range recurringIDs(body) {
		conn, err := s.planConn(ctx)
		if err != nil {
			return n
		}
		var plan domain.ID
		err = conn.QueryRowContext(ctx, `SELECT id FROM payment_plans WHERE processor = $1 AND recurring_id = $2 AND status IN ($3, $4)`,
			BuiltinLawPay, id, PlanActive, PlanPastDue).Scan(&plan)
		if err != nil {
			continue
		}
		if err := s.RecordPlan(ctx, plan); err != nil {
			logPlan("webhook read of plan %s: %v", plan, err)
			continue
		}
		n++
	}
	return n
}

// recurringIDs are the strings a webhook body may name a recurring charge by.
func recurringIDs(p map[string]any) []string {
	nested := func(m map[string]any, k string) map[string]any { v, _ := m[k].(map[string]any); return v }
	var out []string
	add := func(v any) {
		if s, ok := v.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	data := nested(p, "data")
	for _, m := range []map[string]any{p, data, nested(data, "transaction"), nested(p, "transaction")} {
		add(m["recurring_charge_id"])
		add(m["recurring_id"])
		add(nested(m, "recurring_charge")["id"])
		add(nested(m, "recurring")["id"])
	}
	add(p["id"])
	add(data["id"])
	return out
}

// RecordPlan reads one plan's occurrences from LawPay and records what changed.
func (s *Service) RecordPlan(ctx context.Context, id domain.ID) error {
	unlock := lockPlan(id)
	defer unlock()
	plan, err := s.loadPlan(ctx, id)
	if err != nil {
		return err
	}
	return s.recordPlan(ctx, plan)
}

// recordPlan is RecordPlan for a plan whose lock the caller holds. CancelPlan calls it
// once LawPay confirms the cancel, so an installment LawPay charged after the last poll is
// recorded before the plan stops being read.
func (s *Service) recordPlan(ctx context.Context, plan PaymentPlan) error {
	id := plan.ID
	if !running(plan.Status) || plan.RecurringID == "" {
		return nil
	}
	gw, st, _, err := s.planGateway(ctx, plan)
	if err != nil {
		return err
	}
	occs, err := gw.ListOccurrences(ctx, plan.RecurringID)
	if err != nil {
		return err
	}
	stored, err := s.planOccurrences(ctx, id)
	if err != nil {
		return err
	}
	prev := map[string]PlanOccurrence{}
	for _, o := range stored {
		prev[o.OccurrenceID] = o
	}
	// A new payment records the method LawPay charged, a card or a bank account (ACH): the
	// occurrence doesn't say, so its transaction is read once. The read only names the
	// method, so one that fails doesn't hold up recording the money: the payment is then
	// recorded as a card, as before.
	methods := map[string]string{}
	for _, o := range occs {
		if o.Status != adapters.OccurrencePaid || o.TransactionID == "" || prev[o.ID].Status == InstallmentPaid || prev[o.ID].Status == InstallmentTaken {
			continue
		}
		tx, err := gw.Transaction(ctx, o.TransactionID)
		if err != nil {
			logPlan("read the method of plan %s installment %s: %v", id, o.ID, err)
			continue
		}
		methods[o.TransactionID] = tx.MethodType
	}
	var failed []PlanOccurrence
	err = s.write(context.WithoutCancel(ctx), domain.SystemPrincipal(), func(t *txn) error {
		failed = nil
		for _, o := range occs {
			row, changed, err := s.recordOccurrence(t, plan, prev[o.ID], o, methods[o.TransactionID], st.trustID)
			if err != nil {
				return err
			}
			if changed == InstallmentFailed {
				failed = append(failed, row)
			}
		}
		return s.settlePlanStatus(t, plan)
	})
	if err != nil {
		return err
	}
	for _, o := range failed {
		s.sendPlanFailure(ctx, plan, o)
	}
	return nil
}

// recordOccurrence writes one occurrence as LawPay reports it and returns the status it
// newly moved to, if any. method is the charge's method type (card or bank) when known.
func (s *Service) recordOccurrence(t *txn, plan PaymentPlan, prev PlanOccurrence, o adapters.Occurrence, method string, trustID domain.ID) (PlanOccurrence, string, error) {
	row := prev
	if row.OccurrenceID == "" {
		row = PlanOccurrence{PlanID: plan.ID, OccurrenceID: o.ID, Status: InstallmentPending}
	}
	row.DueOn, row.AmountCents, row.Attempts, row.LastReadAt = o.DueDate, domain.Cents(o.AmountCents), o.Attempts, s.now()
	if row.DueOn == "" {
		row.DueOn = prev.DueOn
	}
	changed := ""
	switch o.Status {
	case adapters.OccurrencePaid:
		if o.TransactionID == "" || row.Status == InstallmentPaid {
			break
		}
		// A transaction id is the processor's own, so it is matched only within the plan's
		// processor: another processor may report the same id for its own charge.
		otherPlan, otherOcc, err := t.transactionOccurrence(plan.Processor, o.TransactionID)
		if err != nil {
			return row, "", err
		}
		if otherPlan != "" && (otherPlan != plan.ID || otherOcc != o.ID) {
			return row, "", domain.Conflict("That transaction id was already recorded for another installment on the same processor.")
		}
		pay, err := s.planPaymentByReference(t, plan, o.TransactionID)
		if err != nil {
			return row, "", err
		}
		if pay.ID.IsZero() {
			// A taken installment that 8am also charged on its own is money received;
			// it is recorded as a plan payment too, never dropped.
			if pay, err = s.planPayment(t, plan, domain.Cents(o.AmountCents), adapters.Transaction{ID: o.TransactionID, MethodType: method}, trustID); err != nil {
				return row, "", err
			}
		}
		if row.Status == InstallmentTaken {
			break
		}
		row.Status, row.TransactionID, row.PaymentID = InstallmentPaid, o.TransactionID, pay.ID
		changed = InstallmentPaid
		if err := t.occurrenceEvent(plan, EventPlanOccurrencePaid, o.ID, "Plan installment of "+planMoney(row.AmountCents)+" paid"); err != nil {
			return row, "", err
		}
	case adapters.OccurrenceFailed:
		if row.Status != InstallmentPending {
			break
		}
		row.Status, changed = InstallmentFailed, InstallmentFailed
		if err := t.occurrenceEvent(plan, EventPlanOccurrenceFailed, o.ID, "Plan installment of "+planMoney(row.AmountCents)+" failed"); err != nil {
			return row, "", err
		}
	}
	if err := t.putOccurrence(row); err != nil {
		return row, "", err
	}
	if changed != "" {
		reason := "read from LawPay"
		if onModule(plan) {
			reason = "reported by the payment module"
		}
		t.audit(RecordPlanOccurrence, domain.ID(o.ID), "status", prev.Status, row.Status, reason)
	}
	return row, changed, nil
}

// paymentByTransaction is the built-in LawPay payment with that transaction id, if any.
func (s *Service) paymentByTransaction(t *txn, transaction string) (Payment, error) {
	pays, _, err := findOf[Payment](t.ctx, s.d.Store, kindPayment, Where{LawPayTransactionID: transaction})
	if err != nil {
		return Payment{}, err
	}
	for _, p := range pays {
		if p.Source == BuiltinLawPay && p.ReferenceNumber == transaction {
			return p, nil
		}
	}
	return Payment{}, nil
}

// occurrenceEvent writes a payments.plan_occurrence_* event (CORE-41). An installment id is
// unique only within its processor, so the event's module_id names the payment module that
// reported it, and is empty for LawPay; PlanEventDetail reads it back to find the row.
func (t *txn) occurrenceEvent(plan PaymentPlan, action, occurrence, summary string) error {
	if err := t.event(action, RecordPlanOccurrence, domain.ID(occurrence), plan.MatterID, summary, false); err != nil {
		return err
	}
	ev := &t.events[len(t.events)-1]
	ev.ModuleID = ""
	if onModule(plan) {
		ev.ModuleID = plan.Processor
	}
	return nil
}

// eventProcessor is the processor a payments.plan_occurrence_* event's installment belongs
// to: the module the event names, or LawPay (occurrenceEvent).
func eventProcessor(ev domain.Event) string {
	if ev.ModuleID != "" {
		return ev.ModuleID
	}
	return BuiltinLawPay
}

// eventOccurrencePlan is the plan of a payments.plan_occurrence_* event's installment,
// matched by its processor and the event's matter as PlanEventDetail does. An unknown
// installment is not found.
func (s *Service) eventOccurrencePlan(ctx context.Context, ev domain.Event) (domain.ID, error) {
	conn, err := s.planConn(ctx)
	if err != nil {
		return "", err
	}
	var planID string
	err = conn.QueryRowContext(ctx, `SELECT o.plan_id FROM payment_plan_occurrences o JOIN payment_plans p ON p.id = o.plan_id
WHERE o.processor = $1 AND o.provider_occurrence_id = $2 AND p.matter_id = $3`, eventProcessor(ev), string(ev.RecordID), string(ev.MatterID)).Scan(&planID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", domain.NotFound("payment_plan")
	}
	return domain.ID(planID), err
}

// PlanEventDetail fills a payments.plan_* module event's ids and amount (CORE-41).
func (s *Service) PlanEventDetail(ctx context.Context, ev domain.Event) (plan, occurrence, payment string, cents *int64, err error) {
	switch ev.RecordType {
	case RecordPlan:
		p, err := s.loadPlan(ctx, ev.RecordID)
		if err != nil {
			return string(ev.RecordID), "", "", nil, nil
		}
		total := int64(p.TotalCents)
		return string(p.ID), "", string(p.DownPaymentID), &total, nil
	case RecordPlanOccurrence:
		conn, err := s.planConn(ctx)
		if err != nil {
			return "", string(ev.RecordID), "", nil, nil
		}
		var planID, paymentID string
		var amount int64
		// The installment id is matched with its processor and the event's matter, so an
		// event never reports another processor's plan or payment.
		err = conn.QueryRowContext(ctx, `SELECT o.plan_id, o.payment_id, o.amount_cents FROM payment_plan_occurrences o JOIN payment_plans p ON p.id = o.plan_id
WHERE o.processor = $1 AND o.provider_occurrence_id = $2 AND p.matter_id = $3`, eventProcessor(ev), string(ev.RecordID), string(ev.MatterID)).Scan(&planID, &paymentID, &amount)
		if err != nil {
			return "", string(ev.RecordID), "", nil, nil
		}
		return planID, string(ev.RecordID), paymentID, &amount, nil
	}
	return "", "", "", nil, nil
}
