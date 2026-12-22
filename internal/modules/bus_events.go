package modules

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Core update 3 events for modules (CORE-41). They go out on the same bus, with the
// same scopes and record checks, as every other core event. Each carries ids and amounts
// only, never card or bank details.
const (
	InvoicesSent         = "invoices.sent"
	InvoicesDueSoon      = "invoices.due_soon"
	CalendarEventCreated = "calendar.event_created"
	CalendarEventUpdated = "calendar.event_updated"
	CalendarEventDeleted = "calendar.event_deleted"

	// The payment plan and autopay events. The core declares them here; the payment
	// plan work emits them as core.events rows with these actions.
	PaymentsPlanOffered          = "payments.plan_offered"
	PaymentsPlanActivated        = "payments.plan_activated"
	PaymentsPlanOccurrencePaid   = "payments.plan_occurrence_paid"
	PaymentsPlanOccurrenceFailed = "payments.plan_occurrence_failed"
	PaymentsPlanCompleted        = "payments.plan_completed"
	PaymentsPlanCancelled        = "payments.plan_cancelled"
	PaymentsAutopayScheduled     = "payments.autopay_scheduled"
	PaymentsAutopayFailed        = "payments.autopay_failed"
)

// PaymentsEvents lists the payments.* actions, in the PRD's order.
var PaymentsEvents = []string{
	PaymentsPlanOffered, PaymentsPlanActivated, PaymentsPlanOccurrencePaid, PaymentsPlanOccurrenceFailed,
	PaymentsPlanCompleted, PaymentsPlanCancelled, PaymentsAutopayScheduled, PaymentsAutopayFailed,
}

// InvoicesDueSoonDays is how far ahead invoices.due_soon looks: each open invoice due
// today or in the next 14 days gets one event a day (PRD 4.2 CORE-41). It is part of the
// module bus contract, not a firm setting: modules pick their own reminder days.
const InvoicesDueSoonDays = domain.InvoicesDueSoonDays

// busAliases are the CORE-41 names an existing core action also goes out under. The
// core writes one core.events row (one timeline row); the pump queues it under its own
// action and under each alias, each to the modules subscribed to that name.
var busAliases = map[string]string{
	"invoice.sent":           InvoicesSent,
	"calendar_event.created": CalendarEventCreated,
	"calendar_event.updated": CalendarEventUpdated,
	"calendar_event.deleted": CalendarEventDeleted,
}

// EventDetail is the extra ids and amount an invoices.* or payments.* delivery carries.
// The core fills it from the record when the event is queued.
type EventDetail struct {
	InvoiceID    string
	PlanID       string
	OccurrenceID string
	AutopayID    string
	PaymentID    string
	AmountCents  *int64
}

// detailEvent reports whether ev's delivery carries an EventDetail.
func detailEvent(action string) bool {
	if action == InvoicesSent || action == InvoicesDueSoon {
		return true
	}
	for _, name := range PaymentsEvents {
		if action == name {
			return true
		}
	}
	return false
}

// withDetail fills p's ids and amount through Deps.EventDetail. With no hook the
// delivery carries the record ids it always has.
func (s *Service) withDetail(ctx context.Context, p *EventPayload, ev domain.Event) error {
	if s.d.EventDetail == nil || !detailEvent(ev.Action) {
		return nil
	}
	d, err := s.d.EventDetail(ctx, ev)
	if err != nil {
		return err
	}
	p.InvoiceID, p.PlanID, p.OccurrenceID, p.AutopayID, p.PaymentID, p.AmountCents =
		d.InvoiceID, d.PlanID, d.OccurrenceID, d.AutopayID, d.PaymentID, d.AmountCents
	return nil
}

// derivedEventID is a stable event id for a delivery the core makes from other facts
// (an alias of a core.events row, or one invoice's due-soon notice on one day), so a
// repeat queues nothing: module_deliveries keeps one row per module and event id.
func derivedEventID(at time.Time, parts ...string) (domain.ID, error) {
	h := sha256.New()
	var nul [1]byte
	for _, part := range parts {
		h.Write([]byte(part))
		h.Write(nul[:])
	}
	sum := h.Sum(nil)
	var head [2]byte
	var tail [8]byte
	copy(head[:], sum)
	copy(tail[:], sum[len(head):])
	randA := binary.BigEndian.Uint16(head[:]) & 0x0FFF
	randB := binary.BigEndian.Uint64(tail[:]) & ((1 << 62) - 1)
	return domain.ComposeV7(uint64(max(at.UnixMilli(), int64(zero))), randA, randB)
}

// aliasEvent is ev under its CORE-41 name, with a stable id of its own.
func aliasEvent(ev domain.Event) (domain.Event, bool, error) {
	name, ok := busAliases[ev.Action]
	if !ok {
		return domain.Event{}, false, nil
	}
	id, err := derivedEventID(ev.CreatedAt, string(ev.ID), name)
	if err != nil {
		return domain.Event{}, false, err
	}
	out := ev
	out.ID, out.Action = id, name
	return out, true, nil
}

// DueSoonEvent is the invoices.due_soon event for one open invoice on one firm-local
// day. Its id is the same however often the day's pass runs.
func DueSoonEvent(invoice, matter domain.ID, day string, at time.Time) (domain.Event, error) {
	midnight, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return domain.Event{}, err
	}
	id, err := derivedEventID(midnight, InvoicesDueSoon, string(invoice), day)
	if err != nil {
		return domain.Event{}, err
	}
	return domain.Event{Meta: domain.Meta{ID: id, CreatedAt: at, UpdatedAt: at}, ActorKind: "system", Action: InvoicesDueSoon,
		RecordType: "invoice", RecordID: invoice, MatterID: matter}, nil
}
