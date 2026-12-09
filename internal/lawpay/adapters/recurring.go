package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// 8am's recurring and scheduled charge calls (PRD 5.3). They use the same Basic auth, error
// mapping and Idempotency-Key header as Charge. LawPay holds the schedule and the card or
// bank token; Togavsu only reads what LawPay charged.

// Interval units 8am accepts in a schedule.
const (
	IntervalDay   = "DAY"
	IntervalWeek  = "WEEK"
	IntervalMonth = "MONTH"
)

// Recurring charge statuses 8am returns, and the one a PATCH sends to cancel.
const (
	RecurringActive    = "ACTIVE"
	RecurringCompleted = "COMPLETED"
	RecurringCancelled = "CANCELED" // 8am's spelling
)

// Occurrence statuses 8am returns.
const (
	OccurrencePending = "PENDING"
	OccurrencePaid    = "PAID"
	OccurrenceFailed  = "FAILED"
	OccurrenceIgnored = "IGNORED"
)

// noCents and minDelay name the zero amount and the smallest interval delay.
const (
	noCents = iota
	minDelay
)

// DateLayout is the date format 8am uses for schedule.start and due_date.
const DateLayout = time.DateOnly

// ErrNotSupported is the answer of a gateway that can't run LawPay schedules, such as the
// public demo.
var ErrNotSupported = domain.Conflict("This payment processor doesn't support payment plans or scheduled charges.")

// ErrStartTooSoon is a schedule that starts today or earlier in the firm's time zone. 8am
// won't start a schedule on the day it's made.
var ErrStartTooSoon = domain.Invalid("schedule.start", "The first charge date must be tomorrow or later.")

// ErrStartDate is a start that isn't a date.
var ErrStartDate = domain.Invalid("schedule.start", "Enter the first charge date as a date like 2026-12-31.")

// ErrInterval is a unit other than DAY, WEEK or MONTH, or a delay under 1.
var ErrInterval = domain.Invalid("schedule.interval_unit", "Pick how often to charge: daily, weekly or monthly, at least 1 apart.")

// Schedule is 8am's schedule element. Start is a date (2006-01-02). IntervalDelay is the
// number of units between charges, so WEEK with 2 is every two weeks.
type Schedule struct {
	Start         string
	IntervalUnit  string
	IntervalDelay int
}

// RecurringElement is the recurring element added to a charge, so one hosted fields token
// pays now and sets up later charges on the same card or bank account.
type RecurringElement struct {
	Description    string
	AmountCents    int64
	Schedule       Schedule
	MaxOccurrences int
	MaxAmountCents int64
}

// RecurringRequest creates a recurring charge with a one-time hosted fields token.
type RecurringRequest struct {
	Description, AccountID, TokenID, Reference string
	AmountCents                                int64
	Schedule                                   Schedule
	MaxOccurrences                             int
	MaxAmountCents                             int64
	IdempotencyKey                             string
}

// ScheduleRequest charges the payment method of an earlier charge on a later date.
type ScheduleRequest struct {
	ChargeID       string
	AmountCents    int64
	Schedule       Schedule
	MaxOccurrences int
	IdempotencyKey string
}

// Recurring is a recurring or scheduled charge as 8am returns it.
type Recurring struct {
	ID, Status, AccountID, Description, MethodType, NextPayment string
	AmountCents, MaxAmountCents, TotalAmountCents               int64
	MaxOccurrences, TotalOccurrences                            int
	Schedule                                                    Schedule
}

// Occurrence is one charge date of a recurring or scheduled charge. TransactionID is set
// once LawPay has charged it.
type Occurrence struct {
	ID, Status, DueDate, TransactionID string
	AmountCents                        int64
	Attempts                           int
}

// CheckStart refuses a start date that isn't a date, or is today or earlier in zone at now.
// A nil zone is UTC.
func CheckStart(start string, now time.Time, zone *time.Location) error {
	if zone == nil {
		zone = time.UTC
	}
	d, err := time.ParseInLocation(DateLayout, strings.TrimSpace(start), zone)
	if err != nil {
		return ErrStartDate
	}
	today := now.In(zone).Format(DateLayout)
	if d.Format(DateLayout) <= today {
		return ErrStartTooSoon
	}
	return nil
}

// CheckSchedule checks the unit, the delay and the start date.
func CheckSchedule(s Schedule, now time.Time, zone *time.Location) error {
	switch s.IntervalUnit {
	case IntervalDay, IntervalWeek, IntervalMonth:
	default:
		return ErrInterval
	}
	if s.IntervalDelay < minDelay {
		return ErrInterval
	}
	return CheckStart(s.Start, now, zone)
}

func (l *LawPayHTTP) checkSchedule(s Schedule) error {
	now := time.Now
	if l.Now != nil {
		now = l.Now
	}
	return CheckSchedule(s, now(), l.Zone)
}

type wireSchedule struct {
	Start         string `json:"start"`
	IntervalUnit  string `json:"interval_unit"`
	IntervalDelay int    `json:"interval_delay"`
}

func (s Schedule) wire() wireSchedule {
	return wireSchedule{Start: s.Start, IntervalUnit: s.IntervalUnit, IntervalDelay: s.IntervalDelay}
}

type wireRecurringElement struct {
	Description    string       `json:"description,omitempty"`
	Amount         string       `json:"amount"`
	Schedule       wireSchedule `json:"schedule"`
	MaxOccurrences int          `json:"max_occurrences,omitempty"`
	MaxAmount      string       `json:"max_amount,omitempty"`
}

func (r RecurringElement) wire() *wireRecurringElement {
	return &wireRecurringElement{Description: r.Description, Amount: cents(r.AmountCents), Schedule: r.Schedule.wire(),
		MaxOccurrences: r.MaxOccurrences, MaxAmount: optionalCents(r.MaxAmountCents)}
}

func cents(c int64) string { return strconv.FormatInt(c, decimalBase) }

func optionalCents(c int64) string {
	if c == noCents {
		return ""
	}
	return cents(c)
}

type lawpayRecurring struct {
	ID               string          `json:"id"`
	Status           string          `json:"status"`
	AccountID        string          `json:"account_id"`
	Description      string          `json:"description"`
	Amount           json.RawMessage `json:"amount"`
	MaxAmount        json.RawMessage `json:"max_amount"`
	TotalAmount      json.RawMessage `json:"total_amount"`
	MaxOccurrences   int             `json:"max_occurrences"`
	TotalOccurrences int             `json:"total_occurrences"`
	NextPayment      string          `json:"next_payment"`
	Schedule         wireSchedule    `json:"schedule"`
	Method           struct {
		Type string `json:"type"`
	} `json:"method"`
}

func (r lawpayRecurring) recurring() (Recurring, error) {
	var out Recurring
	var err error
	for _, a := range []struct {
		raw json.RawMessage
		to  *int64
	}{{r.Amount, &out.AmountCents}, {r.MaxAmount, &out.MaxAmountCents}, {r.TotalAmount, &out.TotalAmountCents}} {
		if *a.to, err = ParseCentsJSON(a.raw); err != nil {
			return Recurring{}, err
		}
	}
	out.ID, out.Status, out.AccountID, out.Description = r.ID, strings.ToUpper(r.Status), r.AccountID, r.Description
	out.MethodType, out.NextPayment = strings.ToLower(r.Method.Type), r.NextPayment
	out.MaxOccurrences, out.TotalOccurrences = r.MaxOccurrences, r.TotalOccurrences
	out.Schedule = Schedule{Start: r.Schedule.Start, IntervalUnit: strings.ToUpper(r.Schedule.IntervalUnit), IntervalDelay: r.Schedule.IntervalDelay}
	return out, nil
}

type lawpayOccurrence struct {
	ID           string          `json:"id"`
	Status       string          `json:"status"`
	DueDate      string          `json:"due_date"`
	Attempts     int             `json:"attempts"`
	Amount       json.RawMessage `json:"amount"`
	Transactions []struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	} `json:"transactions"`
}

func (o lawpayOccurrence) occurrence() (Occurrence, error) {
	c, err := ParseCentsJSON(o.Amount)
	if err != nil {
		return Occurrence{}, err
	}
	out := Occurrence{ID: o.ID, Status: strings.ToUpper(o.Status), DueDate: o.DueDate, Attempts: o.Attempts, AmountCents: c}
	// The occurrence lists every attempt's transaction; the charged one is the completed
	// or authorized attempt.
	for _, t := range o.Transactions {
		switch strings.ToUpper(t.Status) {
		case "COMPLETED", "AUTHORIZED":
			out.TransactionID = t.ID
		}
	}
	return out, nil
}

func (l *LawPayHTTP) recurringCall(ctx context.Context, method, path, key string, body any) (Recurring, error) {
	var r lawpayRecurring
	if err := l.requestKey(ctx, method, path, key, body, &r); err != nil {
		return Recurring{}, err
	}
	return r.recurring()
}

func recurringPath(id string) string { return "/recurring/charges/" + url.PathEscape(id) }

// CreateRecurring starts a recurring charge with a one-time hosted fields token.
func (l *LawPayHTTP) CreateRecurring(ctx context.Context, r RecurringRequest) (Recurring, error) {
	if err := l.checkSchedule(r.Schedule); err != nil {
		return Recurring{}, err
	}
	body := struct {
		Description    string       `json:"description,omitempty"`
		AccountID      string       `json:"account_id"`
		Amount         string       `json:"amount"`
		Method         string       `json:"method"`
		Schedule       wireSchedule `json:"schedule"`
		MaxOccurrences int          `json:"max_occurrences,omitempty"`
		MaxAmount      string       `json:"max_amount,omitempty"`
		Reference      string       `json:"reference,omitempty"`
	}{r.Description, r.AccountID, cents(r.AmountCents), r.TokenID, r.Schedule.wire(), r.MaxOccurrences, optionalCents(r.MaxAmountCents), r.Reference}
	return l.recurringCall(ctx, http.MethodPost, "/recurring/charges", r.IdempotencyKey, body)
}

// GetRecurring reads a recurring charge.
func (l *LawPayHTTP) GetRecurring(ctx context.Context, id string) (Recurring, error) {
	return l.recurringCall(ctx, http.MethodGet, recurringPath(id), "", nil)
}

// ListOccurrences reads every occurrence of a recurring or scheduled charge.
func (l *LawPayHTTP) ListOccurrences(ctx context.Context, id string) ([]Occurrence, error) {
	var raw json.RawMessage
	if err := l.requestKey(ctx, http.MethodGet, recurringPath(id)+"/occurrences", "", nil, &raw); err != nil {
		return nil, err
	}
	var list []lawpayOccurrence
	if err := json.Unmarshal(raw, &list); err != nil {
		// 8am lists may come wrapped as {"data":[...]}.
		var wrapped struct {
			Data []lawpayOccurrence `json:"data"`
		}
		if err := json.Unmarshal(raw, &wrapped); err != nil {
			return nil, err
		}
		list = wrapped.Data
	}
	out := make([]Occurrence, 0, len(list))
	for _, o := range list {
		oc, err := o.occurrence()
		if err != nil {
			return nil, err
		}
		out = append(out, oc)
	}
	return out, nil
}

// UpdateRecurringMethod moves later charges to the card or bank account of a new one-time
// hosted fields token.
func (l *LawPayHTTP) UpdateRecurringMethod(ctx context.Context, id, tokenID, idempotencyKey string) (Recurring, error) {
	return l.recurringCall(ctx, http.MethodPatch, recurringPath(id), idempotencyKey, map[string]string{"method": tokenID})
}

// UpdateRecurringSchedule replaces the schedule of a recurring charge.
func (l *LawPayHTTP) UpdateRecurringSchedule(ctx context.Context, id string, s Schedule, idempotencyKey string) (Recurring, error) {
	if err := l.checkSchedule(s); err != nil {
		return Recurring{}, err
	}
	return l.recurringCall(ctx, http.MethodPatch, recurringPath(id), idempotencyKey, map[string]wireSchedule{"schedule": s.wire()})
}

// CancelRecurring stops every later charge of a recurring charge. Past charges stay.
func (l *LawPayHTTP) CancelRecurring(ctx context.Context, id, idempotencyKey string) (Recurring, error) {
	return l.recurringCall(ctx, http.MethodPatch, recurringPath(id), idempotencyKey, map[string]string{"status": RecurringCancelled})
}

// ScheduleFromCharge charges the payment method of an earlier charge on a later date. 8am
// answers with a recurring charge object.
func (l *LawPayHTTP) ScheduleFromCharge(ctx context.Context, r ScheduleRequest) (Recurring, error) {
	if err := l.checkSchedule(r.Schedule); err != nil {
		return Recurring{}, err
	}
	body := struct {
		Amount         string       `json:"amount"`
		Schedule       wireSchedule `json:"schedule"`
		MaxOccurrences int          `json:"max_occurrences,omitempty"`
	}{cents(r.AmountCents), r.Schedule.wire(), r.MaxOccurrences}
	return l.recurringCall(ctx, http.MethodPost, "/charges/"+url.PathEscape(r.ChargeID)+"/schedule", r.IdempotencyKey, body)
}

// GetScheduled reads a charge made by ScheduleFromCharge.
func (l *LawPayHTTP) GetScheduled(ctx context.Context, id string) (Recurring, error) {
	return l.GetRecurring(ctx, id)
}

// CancelScheduled cancels a charge made by ScheduleFromCharge before it runs.
func (l *LawPayHTTP) CancelScheduled(ctx context.Context, id, idempotencyKey string) (Recurring, error) {
	return l.CancelRecurring(ctx, id, idempotencyKey)
}

// The demo build has no LawPay schedules.

func (Demo) CreateRecurring(context.Context, RecurringRequest) (Recurring, error) {
	return Recurring{}, ErrNotSupported
}
func (Demo) GetRecurring(context.Context, string) (Recurring, error) {
	return Recurring{}, ErrNotSupported
}
func (Demo) ListOccurrences(context.Context, string) ([]Occurrence, error) {
	return nil, ErrNotSupported
}
func (Demo) UpdateRecurringMethod(context.Context, string, string, string) (Recurring, error) {
	return Recurring{}, ErrNotSupported
}
func (Demo) UpdateRecurringSchedule(context.Context, string, Schedule, string) (Recurring, error) {
	return Recurring{}, ErrNotSupported
}
func (Demo) CancelRecurring(context.Context, string, string) (Recurring, error) {
	return Recurring{}, ErrNotSupported
}
func (Demo) ScheduleFromCharge(context.Context, ScheduleRequest) (Recurring, error) {
	return Recurring{}, ErrNotSupported
}
func (Demo) GetScheduled(context.Context, string) (Recurring, error) {
	return Recurring{}, ErrNotSupported
}
func (Demo) CancelScheduled(context.Context, string, string) (Recurring, error) {
	return Recurring{}, ErrNotSupported
}
