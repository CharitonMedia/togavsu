package core

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// moduleEventDetail fills the ids and amount of an invoices.* module event (CORE-41):
// the invoice id and its balance due. An invoice that is gone goes out with its id only.
// payments.plan_* events carry the plan, the installment, the payment and an amount;
// payments.autopay_* events carry their charge's ids and amount.
func (a *App) moduleEventDetail(ctx context.Context, ev domain.Event) (modules.EventDetail, error) {
	var d modules.EventDetail
	if a.Billing == nil {
		return d, nil
	}
	if ev.RecordType == billing.RecordPlan || ev.RecordType == billing.RecordPlanOccurrence {
		plan, occurrence, payment, cents, err := a.Billing.PlanEventDetail(ctx, ev)
		d.PlanID, d.OccurrenceID, d.PaymentID, d.AmountCents = plan, occurrence, payment, cents
		return d, err
	}
	if ev.RecordType == billing.AutopayChargeRecord {
		return a.autopayEventDetail(ctx, ev)
	}
	if ev.RecordType != "invoice" {
		return d, nil
	}
	d.InvoiceID = string(ev.RecordID)
	cents, err := a.Billing.InvoiceBalance(ctx, ev.RecordID)
	var api *domain.APIError
	if errors.As(err, &api) && api.Code == domain.CodeNotFound {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	d.AmountCents = &cents
	return d, nil
}

// dueSoon remembers the last firm-local day the invoices.due_soon pass finished, so the
// minute tick reads invoices once a day. A restart runs the day again; the stable event
// ids keep it from queuing anything twice.
type dueSoon struct {
	mu   sync.Mutex
	last string
}

// PublishInvoicesDueSoon queues invoices.due_soon for each open invoice due today or in
// the next modules.InvoicesDueSoonDays days, once per invoice per firm-local day
// (CORE-41). Each subscribed module with events:read and invoices:read gets it, outside
// walled matters, like any other core event. It returns how many deliveries it queued.
func (a *App) PublishInvoicesDueSoon(ctx context.Context) (int, error) {
	if a.Billing == nil || a.ext == nil || a.ext.Modules == nil {
		return 0, nil
	}
	a.dueSoon.mu.Lock()
	defer a.dueSoon.mu.Unlock()
	if a.Billing.Today(ctx) == a.dueSoon.last {
		return 0, nil
	}
	today, due, err := a.Billing.InvoicesDueSoon(ctx, modules.InvoicesDueSoonDays)
	if err != nil {
		return 0, err
	}
	events := make([]domain.Event, 0, len(due))
	at := time.Now()
	if a.now != nil {
		at = a.now()
	}
	for _, inv := range due {
		ev, err := modules.DueSoonEvent(inv.ID, inv.MatterID, today, at)
		if err != nil {
			return 0, err
		}
		events = append(events, ev)
	}
	n, err := a.ext.Modules.Publish(ctx, events...)
	if err != nil {
		return n, err
	}
	a.dueSoon.last = today
	return n, nil
}

// runDueSoon is the minute tick's due-soon step.
func (a *App) runDueSoon(ctx context.Context) {
	if _, err := a.PublishInvoicesDueSoon(ctx); err != nil && ctx.Err() == nil {
		log.Printf("core: invoices due soon: %v", err)
	}
}

// autopayEventDetail fills a payments.autopay_* delivery from its charge: the autopay,
// the invoice, the payment once there is one, and the amount (CORE-41). Never card or
// bank details.
func (a *App) autopayEventDetail(ctx context.Context, ev domain.Event) (modules.EventDetail, error) {
	var d modules.EventDetail
	c, err := a.Billing.AutopayChargeDetail(ctx, ev.RecordID)
	if err != nil || c == nil {
		return d, err
	}
	cents := int64(c.AmountCents)
	d.AutopayID, d.InvoiceID, d.PaymentID, d.AmountCents = string(c.AutopayID), string(c.InvoiceID), string(c.PaymentID), &cents
	return d, nil
}
