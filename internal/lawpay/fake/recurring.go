package fake

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"time"

	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

// Occurrence outcomes. Paid charges the token and records a completed transaction; Decline
// marks the occurrence FAILED with one attempt; Pending leaves it PENDING until
// SettleOccurrence decides it; Ignored marks it IGNORED, 8am giving up with no further
// attempts.
const (
	Paid    = "paid"
	Decline = "decline"
	Pending = "pending"
	Ignored = "ignored"
)

// none is a zero count of years, months or days; daysPerWeek turns WEEK into days.
const (
	none        = firstIndex
	daysPerWeek = int(time.Saturday) + 1 // Sunday is 0
)

// recurring is one recurring or scheduled charge. Occurrences appear as their due dates
// arrive on the fake's clock; index counts the dates already reached since the schedule
// last changed.
type recurring struct {
	r        adapters.Recurring
	token    string
	start    time.Time
	index    int
	occ      []*adapters.Occurrence
	outcomes []string
}

type idemResult struct {
	call string
	req  any
	res  any
}

// SetNow sets the fake's clock and charges every occurrence that has come due.
func (f *LawPay) SetNow(t time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = t
	f.run()
}

// Advance moves the fake's clock forward by d and charges every occurrence that has come due.
func (f *LawPay) Advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
	f.run()
}

// AdvanceDays moves the clock forward by whole calendar days in the fake's zone.
func (f *LawPay) AdvanceDays(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.In(f.zone).AddDate(none, none, n)
	f.run()
}

// Now is the fake's clock.
func (f *LawPay) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

// SetZone sets the zone the fake counts days in, standing in for the LawPay account's zone.
func (f *LawPay) SetZone(z *time.Location) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.zone = z
}

// DefaultOutcome sets what happens to an occurrence with no queued outcome: Paid (the
// default), Decline or Pending.
func (f *LawPay) DefaultOutcome(outcome string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outcome = outcome
}

// OccurrenceOutcomes queues outcomes for the next occurrences of one recurring or scheduled
// charge, in order.
func (f *LawPay) OccurrenceOutcomes(id string, outcomes ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec, ok := f.recs[id]; ok {
		rec.outcomes = append(rec.outcomes, outcomes...)
	}
}

// SettleOccurrence decides a PENDING or FAILED occurrence, as 8am does on a later attempt:
// Paid charges it, Decline adds a failed attempt, Ignored ends it with no further attempts.
// It reports whether the occurrence exists and was still open. A cancelled charge makes no
// later attempt, so its occurrences stay as they are.
func (f *LawPay) SettleOccurrence(occurrenceID, outcome string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.recOrder {
		rec := f.recs[id]
		if rec.r.Status == adapters.RecurringCancelled {
			continue
		}
		for _, o := range rec.occ {
			if o.ID == occurrenceID && o.Status != adapters.OccurrencePaid && o.Status != adapters.OccurrenceIgnored {
				f.apply(rec, o, outcome)
				return true
			}
		}
	}
	return false
}

// ReportOccurrenceAmount makes ListOccurrences report cents as the occurrence's amount,
// as 8am would answer an occurrence whose amount is missing (zero, which is how the
// adapter reads an absent or null amount), zero, below zero or another figure. The money
// charged and its transaction are left as they are. It reports whether the occurrence
// exists.
func (f *LawPay) ReportOccurrenceAmount(occurrenceID string, cents int64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, id := range f.recOrder {
		for _, o := range f.recs[id].occ {
			if o.ID == occurrenceID {
				o.AmountCents = cents
				return true
			}
		}
	}
	return false
}

// RecurringToken is the hosted fields token a recurring or scheduled charge now charges.
func (f *LawPay) RecurringToken(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rec, ok := f.recs[id]; ok {
		return rec.token
	}
	return ""
}

// RecurringIDs lists every recurring and scheduled charge in the order they were made.
func (f *LawPay) RecurringIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.recOrder...)
}

func (f *LawPay) today() time.Time {
	d, _ := time.ParseInLocation(adapters.DateLayout, f.now.In(f.zone).Format(adapters.DateLayout), f.zone)
	return d
}

func (f *LawPay) invalid(message string) error {
	return &adapters.LawPayError{Message: message, Code: "invalid_request", HTTPStatus: http.StatusUnprocessableEntity}
}

func notFound() error {
	return &adapters.LawPayError{Message: "Not found", Code: "not_found", HTTPStatus: http.StatusNotFound}
}

// checkSchedule refuses what 8am refuses: an unknown unit, a delay under 1, or a start
// that isn't after today.
func (f *LawPay) checkSchedule(s adapters.Schedule) error {
	if err := adapters.CheckSchedule(s, f.now, f.zone); err != nil {
		return f.invalid("schedule.start must be a future date and interval_unit DAY, WEEK or MONTH")
	}
	return nil
}

// replay returns the stored answer for a repeated idempotency key and request. The same key
// with a different request is 8am's conflict.
func (f *LawPay) replay(call, key string, req any) (any, bool, error) {
	if key == "" {
		return nil, false, nil
	}
	prev, ok := f.idem[key]
	if !ok {
		return nil, false, nil
	}
	if prev.call != call || !reflect.DeepEqual(prev.req, req) {
		return nil, false, &adapters.LawPayError{Message: "The idempotency key was used with a different request.", Code: "idempotency_conflict", HTTPStatus: http.StatusConflict}
	}
	return prev.res, true, nil
}

func (f *LawPay) remember(call, key string, req, res any) {
	if key != "" {
		f.idem[key] = idemResult{call: call, req: req, res: res}
	}
}

func (f *LawPay) newRecurring(r adapters.Recurring, token string, scheduled bool) adapters.Recurring {
	prefix := "rc"
	if scheduled {
		prefix = "sc"
	}
	r.ID, r.Status, r.MethodType = f.id(prefix), adapters.RecurringActive, methodType(token)
	start, _ := time.ParseInLocation(adapters.DateLayout, r.Schedule.Start, f.zone)
	rec := &recurring{r: r, token: token, start: start}
	rec.r.NextPayment = r.Schedule.Start
	f.recs[r.ID] = rec
	f.recOrder = append(f.recOrder, r.ID)
	return rec.r
}

func (rec *recurring) dueAt(i int) time.Time {
	d := rec.r.Schedule.IntervalDelay * i
	switch rec.r.Schedule.IntervalUnit {
	case adapters.IntervalDay:
		return rec.start.AddDate(none, none, d)
	case adapters.IntervalWeek:
		return rec.start.AddDate(none, none, daysPerWeek*d)
	}
	return rec.start.AddDate(none, d, none)
}

// retrying reports whether an occurrence is still open (pending or failed), so a later
// attempt may still decide it.
func (rec *recurring) retrying() bool {
	for _, o := range rec.occ {
		if o.Status != adapters.OccurrencePaid && o.Status != adapters.OccurrenceIgnored {
			return true
		}
	}
	return false
}

func (rec *recurring) done() bool {
	r := rec.r
	if r.MaxOccurrences > none && len(rec.occ) >= r.MaxOccurrences {
		return true
	}
	return r.MaxAmountCents > none && r.TotalAmountCents+r.AmountCents > r.MaxAmountCents
}

// run makes every occurrence that is due by today and applies its outcome.
func (f *LawPay) run() {
	today := f.today()
	for _, id := range f.recOrder {
		rec := f.recs[id]
		for rec.r.Status == adapters.RecurringActive {
			if rec.done() {
				rec.r.Status, rec.r.NextPayment = adapters.RecurringCompleted, ""
				break
			}
			due := rec.dueAt(rec.index)
			if due.After(today) {
				rec.r.NextPayment = due.Format(adapters.DateLayout)
				break
			}
			rec.index++
			o := &adapters.Occurrence{ID: f.id("oc"), Status: adapters.OccurrencePending, DueDate: due.Format(adapters.DateLayout), AmountCents: rec.r.AmountCents}
			rec.occ = append(rec.occ, o)
			rec.r.TotalOccurrences++
			outcome := f.outcome
			if len(rec.outcomes) > 0 {
				outcome, rec.outcomes = rec.outcomes[firstIndex], rec.outcomes[nextIndex:]
			}
			f.apply(rec, o, outcome)
		}
	}
}

func (f *LawPay) apply(rec *recurring, o *adapters.Occurrence, outcome string) {
	switch outcome {
	case Paid:
		tx := adapters.Transaction{ID: f.id("ch"), Type: "CHARGE", Status: "COMPLETED", AccountID: rec.r.AccountID, MethodType: rec.r.MethodType, AmountCents: o.AmountCents}
		f.txs[tx.ID] = tx
		f.tokens[tx.ID] = rec.token
		o.Status, o.TransactionID = adapters.OccurrencePaid, tx.ID
		o.Attempts++
		rec.r.TotalAmountCents += o.AmountCents
	case Decline:
		o.Status = adapters.OccurrenceFailed
		o.Attempts++
	case Ignored:
		o.Status = adapters.OccurrenceIgnored
	default:
		o.Status = adapters.OccurrencePending
	}
}

// answer returns a write's result, or ErrNetwork when "lost" was scripted: the write took
// effect at 8am but its answer never reached the caller.
func answer(r adapters.Recurring, lost bool) (adapters.Recurring, error) {
	if lost {
		return adapters.Recurring{}, ErrNetwork
	}
	return r, nil
}

func (f *LawPay) count(call string) {
	f.RecurringCalls[call]++
}

// CreateRecurring starts a recurring charge on the token.
func (f *LawPay) CreateRecurring(_ context.Context, r adapters.RecurringRequest) (adapters.Recurring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count("CreateRecurring")
	if err := f.refusal("CreateRecurring"); err != nil {
		return adapters.Recurring{}, err
	}
	if res, ok, err := f.replay("CreateRecurring", r.IdempotencyKey, r); ok || err != nil {
		out, _ := res.(adapters.Recurring)
		return out, err
	}
	lost := false
	switch f.take("network", "invalid", "decline", "lost") {
	case "lost":
		lost = true
	case "network":
		return adapters.Recurring{}, ErrNetwork
	case "invalid":
		return adapters.Recurring{}, f.invalid("The request was invalid.")
	case "decline":
		return adapters.Recurring{}, &adapters.LawPayError{Message: "The card was declined.", Code: "card_declined", HTTPStatus: http.StatusPaymentRequired}
	}
	if err := f.checkSchedule(r.Schedule); err != nil {
		return adapters.Recurring{}, err
	}
	out := f.newRecurring(adapters.Recurring{AccountID: r.AccountID, Description: r.Description, AmountCents: r.AmountCents,
		MaxOccurrences: r.MaxOccurrences, MaxAmountCents: r.MaxAmountCents, Schedule: r.Schedule}, r.TokenID, false)
	f.remember("CreateRecurring", r.IdempotencyKey, r, out)
	return answer(out, lost)
}

// lookup takes a scripted read failure, then finds the charge.
func (f *LawPay) lookup(id string) (*recurring, error) {
	switch f.take("network", "not_found") {
	case "network":
		return nil, ErrNetwork
	case "not_found":
		return nil, notFound()
	}
	rec, ok := f.recs[id]
	if !ok {
		return nil, notFound()
	}
	return rec, nil
}

// GetRecurring reads a recurring charge.
func (f *LawPay) GetRecurring(_ context.Context, id string) (adapters.Recurring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count("GetRecurring")
	if err := f.refusal("GetRecurring"); err != nil {
		return adapters.Recurring{}, err
	}
	rec, err := f.lookup(id)
	if err != nil {
		return adapters.Recurring{}, err
	}
	return rec.r, nil
}

// ListOccurrences lists the occurrences that have come due, oldest first.
func (f *LawPay) ListOccurrences(_ context.Context, id string) ([]adapters.Occurrence, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count("ListOccurrences")
	if err := f.refusal("ListOccurrences"); err != nil {
		return nil, err
	}
	if f.take("list_network") != "" {
		return nil, ErrNetwork
	}
	rec, err := f.lookup(id)
	if err != nil {
		return nil, err
	}
	out := make([]adapters.Occurrence, 0, len(rec.occ))
	for _, o := range rec.occ {
		out = append(out, *o)
	}
	return out, nil
}

// patch runs one PATCH with idempotency and scripted failures.
func (f *LawPay) patch(call, id, key string, req any, change func(*recurring) error) (adapters.Recurring, error) {
	f.count(call)
	if err := f.refusal(call); err != nil {
		return adapters.Recurring{}, err
	}
	if res, ok, err := f.replay(call, key, req); ok || err != nil {
		out, _ := res.(adapters.Recurring)
		return out, err
	}
	lost := false
	switch f.take("invalid", "lost") {
	case "invalid":
		return adapters.Recurring{}, f.invalid("The request was invalid.")
	case "lost":
		lost = true
	}
	rec, err := f.lookup(id)
	if err != nil {
		return adapters.Recurring{}, err
	}
	if err := change(rec); err != nil {
		return adapters.Recurring{}, err
	}
	f.remember(call, key, req, rec.r)
	return answer(rec.r, lost)
}

func (f *LawPay) active(rec *recurring) error {
	if rec.r.Status != adapters.RecurringActive {
		return f.invalid(fmt.Sprintf("The recurring charge is %s.", rec.r.Status))
	}
	return nil
}

type methodChange struct{ ID, Token string }
type scheduleChange struct {
	ID       string
	Schedule adapters.Schedule
}

// UpdateRecurringMethod moves later occurrences to a new token.
func (f *LawPay) UpdateRecurringMethod(_ context.Context, id, tokenID, key string) (adapters.Recurring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.patch("UpdateRecurringMethod", id, key, methodChange{id, tokenID}, func(rec *recurring) error {
		if err := f.active(rec); err != nil {
			return err
		}
		rec.token, rec.r.MethodType = tokenID, methodType(tokenID)
		return nil
	})
}

// UpdateRecurringSchedule replaces the schedule; later occurrences follow the new one.
func (f *LawPay) UpdateRecurringSchedule(_ context.Context, id string, s adapters.Schedule, key string) (adapters.Recurring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.patch("UpdateRecurringSchedule", id, key, scheduleChange{id, s}, func(rec *recurring) error {
		if err := f.active(rec); err != nil {
			return err
		}
		if err := f.checkSchedule(s); err != nil {
			return err
		}
		rec.start, _ = time.ParseInLocation(adapters.DateLayout, s.Start, f.zone)
		rec.r.Schedule, rec.r.NextPayment, rec.index = s, s.Start, firstIndex
		return nil
	})
}

// CancelRecurring cancels later occurrences. Past occurrences stay.
func (f *LawPay) CancelRecurring(_ context.Context, id, key string) (adapters.Recurring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancel("CancelRecurring", id, key)
}

func (f *LawPay) cancel(call, id, key string) (adapters.Recurring, error) {
	return f.patch(call, id, key, id, func(rec *recurring) error {
		if rec.r.Status == adapters.RecurringCompleted && rec.retrying() {
			// Every occurrence has come due, but one still open may be tried again; a
			// cancel ends those attempts.
			rec.r.Status, rec.r.NextPayment = adapters.RecurringCancelled, ""
			return nil
		}
		if err := f.active(rec); err != nil {
			return err
		}
		rec.r.Status, rec.r.NextPayment = adapters.RecurringCancelled, ""
		return nil
	})
}

// ScheduleFromCharge schedules a later charge on the token of an earlier charge.
func (f *LawPay) ScheduleFromCharge(_ context.Context, r adapters.ScheduleRequest) (adapters.Recurring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count("ScheduleFromCharge")
	if err := f.refusal("ScheduleFromCharge"); err != nil {
		return adapters.Recurring{}, err
	}
	// "network" means 8am never saw the call, so it fails a repeat of an earlier key too.
	if f.take("network") != "" {
		return adapters.Recurring{}, ErrNetwork
	}
	if res, ok, err := f.replay("ScheduleFromCharge", r.IdempotencyKey, r); ok || err != nil {
		out, _ := res.(adapters.Recurring)
		return out, err
	}
	lost := false
	switch f.take("invalid", "not_found", "lost") {
	case "lost":
		lost = true
	case "invalid":
		return adapters.Recurring{}, f.invalid("The request was invalid.")
	case "not_found":
		return adapters.Recurring{}, notFound()
	}
	ch, ok := f.txs[r.ChargeID]
	if !ok || ch.Type != "CHARGE" {
		return adapters.Recurring{}, notFound()
	}
	if err := f.checkSchedule(r.Schedule); err != nil {
		return adapters.Recurring{}, err
	}
	out := f.newRecurring(adapters.Recurring{AccountID: ch.AccountID, AmountCents: r.AmountCents, MaxOccurrences: r.MaxOccurrences,
		Schedule: r.Schedule}, f.tokens[r.ChargeID], true)
	f.remember("ScheduleFromCharge", r.IdempotencyKey, r, out)
	return answer(out, lost)
}

// GetScheduled reads a charge made by ScheduleFromCharge.
func (f *LawPay) GetScheduled(_ context.Context, id string) (adapters.Recurring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.count("GetScheduled")
	if err := f.refusal("GetScheduled"); err != nil {
		return adapters.Recurring{}, err
	}
	rec, err := f.lookup(id)
	if err != nil {
		return adapters.Recurring{}, err
	}
	return rec.r, nil
}

// CancelScheduled cancels a charge made by ScheduleFromCharge before it runs.
// "cancel_network" fails only the next CancelScheduled, as if 8am never saw it. Two scripted
// answers succeed without cancelling anything: "cancel_still_active" answers with the
// charge as it stands, still ACTIVE, and "cancel_other_id" answers with another id shown
// CANCELED. Neither is stored for the idempotency key, so a repeat cancels.
func (f *LawPay) CancelScheduled(_ context.Context, id, key string) (adapters.Recurring, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch f.take("cancel_network", "cancel_still_active", "cancel_other_id") {
	case "cancel_network":
		f.count("CancelScheduled")
		return adapters.Recurring{}, ErrNetwork
	case "cancel_still_active":
		f.count("CancelScheduled")
		rec, ok := f.recs[id]
		if !ok {
			return adapters.Recurring{}, notFound()
		}
		return rec.r, nil
	case "cancel_other_id":
		f.count("CancelScheduled")
		rec, ok := f.recs[id]
		if !ok {
			return adapters.Recurring{}, notFound()
		}
		other := rec.r
		other.ID, other.Status, other.NextPayment = f.id("sc"), adapters.RecurringCancelled, ""
		return other, nil
	}
	return f.cancel("CancelScheduled", id, key)
}
