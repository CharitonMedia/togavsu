package billing

import (
	"context"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// DueSoon is one open invoice in the invoices.due_soon window (CORE-41).
type DueSoon struct {
	ID              domain.ID
	MatterID        domain.ID
	DueOn           string
	BalanceDueCents int64
}

// Today is the firm-local calendar date.
func (s *Service) Today(ctx context.Context) string { return s.today(ctx) }

// InvoicesDueSoon returns the firm-local date today and every open invoice (sent or
// viewed, balance over zero) whose due date is today or within days after it. It is the
// core's own read for the module bus: it takes no principal, and the bus applies each
// module's scopes and walls before anything is queued.
// ponytail: ceiling: reads every invoice record once a day. Upgrade path: query
// billing_records by status and due_on. Trigger: the daily pass takes over a second.
func (s *Service) InvoicesDueSoon(ctx context.Context, days int) (string, []DueSoon, error) {
	today := s.today(ctx)
	start, err := time.Parse(dateLayout, today)
	if err != nil {
		return "", nil, err
	}
	var none int
	last := start.AddDate(none, none, days).Format(dateLayout)
	all, err := listOf[Invoice](ctx, s.d.Store, kindInvoice)
	if err != nil {
		return "", nil, err
	}
	var out []DueSoon
	for _, inv := range all {
		if !inv.Open() || inv.DueOn == "" || inv.DueOn < today || inv.DueOn > last {
			continue
		}
		out = append(out, DueSoon{ID: inv.ID, MatterID: inv.MatterID, DueOn: inv.DueOn, BalanceDueCents: int64(inv.BalanceDueCents)})
	}
	return today, out, nil
}

// InvoiceBalance is an invoice's balance due in cents, for the amount an invoices.*
// module event carries. It takes no principal; the bus has already applied the module's
// scopes and walls to the event.
func (s *Service) InvoiceBalance(ctx context.Context, id domain.ID) (int64, error) {
	inv, err := s.invoice(ctx, id)
	if err != nil {
		return 0, err
	}
	return int64(inv.BalanceDueCents), nil
}

// InvoicePortalCheck reports whether p may read the invoice, without the client view
// marking Invoice does, before the core hands out its portal address (CORE-42).
func (s *Service) InvoicePortalCheck(ctx context.Context, p domain.Principal, id domain.ID) error {
	inv, err := s.invoice(ctx, id)
	if err != nil {
		return err
	}
	return s.readInvoice(ctx, p, inv)
}
