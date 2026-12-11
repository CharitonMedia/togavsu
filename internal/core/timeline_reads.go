package core

import (
	"context"
	"errors"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// recordPage is the page that reads a timeline entry's record: the contract operation
// whose scopes, roles and module delegation apply, the access resource for the wall
// check when the record is gone, the service read that page makes, and where the
// record is stored, so a deleted record can be told from one its reader can't open.
type recordPage struct {
	op       string
	resource domain.Resource
	read     func(ctx context.Context, p domain.Principal, ev domain.Event) error
	// stored names the record's store: "billing" or "trust:{kind}". Empty means the
	// record has no deleted case, so a failed read always withholds the entry.
	stored string
}

// recordPageFor names the page for every money and books entry the matter timeline,
// the Activities feed and the events API can show. ok is false for an entry that names
// no money or books record; those follow the ordinary matter, contact and file rules.
// A money entry whose kind isn't listed here has no page, so no caller reads it.
func (a *App) recordPageFor(ev domain.Event) (recordPage, bool) {
	b, t := a.Billing, a.Trust
	switch ev.RecordType {
	case "payment":
		return recordPage{"getPayment", domain.ResPayment, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := b.Payment(ctx, p, ev.RecordID)
			return err
		}, "billing"}, true
	case "payment_refund":
		return recordPage{"listPaymentRefunds", domain.ResPayment, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			// The refunds page reads the refund's payment; check that payment directly.
			payment, err := b.RefundPaymentID(ctx, ev.RecordID)
			if err != nil {
				return err
			}
			_, err = b.Payment(ctx, p, payment)
			return err
		}, "billing"}, true
	case "processor_initialization":
		// A processor start may come before its payment exists; it reads as the payment.
		return recordPage{"getPayment", domain.ResPayment, a.paymentEventRead, ""}, true
	case "payment_plan":
		return recordPage{"getPaymentPlan", domain.ResPayment, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := b.GetPlan(ctx, p, ev.RecordID)
			return err
		}, "billing"}, true
	case "payment_plan_occurrence":
		return recordPage{"listPaymentPlanOccurrences", domain.ResPayment, a.paymentEventRead, ""}, true
	case "invoice":
		return recordPage{"getInvoice", domain.ResInvoice, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			// The invoice page's read without the client view marking Invoice does.
			return b.InvoicePortalCheck(ctx, p, ev.RecordID)
		}, "billing"}, true
	case "expense":
		return recordPage{"getExpense", domain.ResExpense, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := b.Expense(ctx, p, ev.RecordID)
			return err
		}, "billing"}, true
	case "time_entry":
		return recordPage{"getTimeEntry", domain.ResTime, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := b.TimeEntry(ctx, p, ev.RecordID)
			return err
		}, "billing"}, true
	case "timer":
		return recordPage{"getTimer", domain.ResTime, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := b.Timer(ctx, p, ev.RecordID)
			return err
		}, "billing"}, true
	case "fee_agreement":
		return recordPage{"getFeeAgreement", domain.ResMatter, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := b.FeeAgreement(ctx, p, ev.RecordID)
			return err
		}, "billing"}, true
	case "trust_entry":
		return recordPage{"getTrustEntry", domain.ResTrust, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := t.Entry(ctx, p, ev.RecordID)
			return err
		}, "trust:entry"}, true
	case "trust_replenishment":
		return recordPage{"getTrustReplenishment", domain.ResTrust, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := t.Replenishment(ctx, p, ev.RecordID)
			return err
		}, "trust:replenishment"}, true
	}
	if !ev.TrustEvent() {
		return recordPage{}, false
	}
	switch {
	case strings.HasPrefix(ev.Action, "trust.flag_"):
		return recordPage{"getTrustFlag", domain.ResTrust, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := t.Flag(ctx, p, ev.RecordID)
			return err
		}, "trust:flag"}, true
	case strings.HasPrefix(ev.Action, "trust_account."):
		return recordPage{"getTrustAccount", domain.ResTrust, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := t.Account(ctx, p, ev.RecordID)
			return err
		}, "trust:account"}, true
	case strings.HasPrefix(ev.Action, "trust.reconcil"):
		return recordPage{"getTrustReconciliation", domain.ResTrust, func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			_, err := t.Reconciliation(ctx, p, ev.RecordID)
			return err
		}, "trust:reconciliation"}, true
	case ev.Action == "trust.matched" || ev.Action == "trust.unmatched":
		// A match event has no matter; it follows its account's reconciliation read.
		return recordPage{op: "getTrustMatch", resource: domain.ResTrust, read: func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			return t.MatchEventReadable(ctx, p, ev.RecordID)
		}}, true
	case ev.Action == "trust.statement_imported":
		return recordPage{op: "listUnmatchedTrustEntries", resource: domain.ResTrust, read: func(ctx context.Context, p domain.Principal, ev domain.Event) error {
			return t.ImportEventReadable(ctx, p, ev.RecordID)
		}}, true
	default:
		// Any other trust event reads as the matter's trust ledger.
		return recordPage{op: "listTrustEntry", resource: domain.ResTrust}, true
	}
}

// paymentEventRead is billing's live payment read for an event that names a processor
// start or a plan installment rather than a payment or plan.
func (a *App) paymentEventRead(ctx context.Context, p domain.Principal, ev domain.Event) error {
	ok, err := a.Billing.PaymentEventReadable(ctx, p, ev)
	if err != nil {
		return err
	}
	if !ok {
		return domain.NotFound(ev.RecordType)
	}
	return nil
}

// entryRecordReadable reports whether ev names a money or books record, and whether p
// could open that record's own page directly. It applies the page's contract scopes and
// roles, its module delegation (a module's own token reaches only service operations, and
// the money and books ones only as the books reader with books:read, CORE-02), and then
// the page's own service read, which applies matter walls through access Decide. A
// record that no longer exists falls back to Decide on the matter for its resource.
// A client reads through the client pages, so only the service read applies.
func (a *App) entryRecordReadable(ctx context.Context, p domain.Principal, ev domain.Event) (guarded, readable bool) {
	page, ok := a.recordPageFor(ev)
	if !ok {
		return false, true
	}
	reader, ok := a.pageReader(p, page.op)
	if !ok {
		return true, false
	}
	if page.read == nil {
		return true, a.recordGate().Allow(ctx, reader, domain.ResourceRef{Resource: page.resource, Action: domain.ActionRead, MatterID: ev.MatterID}) == nil
	}
	err := page.read(ctx, reader, ev)
	if err == nil {
		return true, true
	}
	var api *domain.APIError
	if !errors.As(err, &api) || api.Code != domain.CodeNotFound || ev.MatterID.IsZero() {
		return true, false
	}
	// Denied and missing both read as not found. Only a record its store no longer holds
	// falls back to the matter-level decision.
	if gone, err := a.recordGone(ctx, page.stored, ev); err != nil || !gone {
		return true, false
	}
	return true, a.recordGate().Allow(ctx, reader, domain.ResourceRef{Resource: page.resource, Action: domain.ActionRead, MatterID: ev.MatterID}) == nil
}

// recordGone reports whether the record ev names is no longer stored, read from its store
// with no reader, so an owner check or a wall can't pass for a deletion.
func (a *App) recordGone(ctx context.Context, stored string, ev domain.Event) (bool, error) {
	var exists bool
	var err error
	switch {
	case stored == "billing":
		exists, err = a.Billing.RecordExists(ctx, ev.RecordType, ev.RecordID)
	case strings.HasPrefix(stored, "trust:"):
		exists, err = a.Trust.RecordExists(ctx, strings.TrimPrefix(stored, "trust:"), ev.RecordID)
	default:
		return false, nil
	}
	return !exists, err
}

// pageReader is the principal op's page would run as for p, or false when the page
// refuses p before reading anything.
func (a *App) pageReader(p domain.Principal, op string) (domain.Principal, bool) {
	if billing.ClientOnly(p) && p.ModuleID == "" {
		return p, true
	}
	t, ok := a.toolNamed(op)
	if !ok {
		return p, false
	}
	if len(p.Scopes) > 0 {
		for _, scope := range t.Scopes {
			if !holdsScope(p, scope) {
				return p, false
			}
		}
	}
	if p.ModuleID != "" && p.UserID.IsZero() {
		if !serviceDelegation[t.Delegation] {
			return p, false
		}
		if booksReaderOps[op] {
			if !holdsScope(p, "books:read") {
				return p, false
			}
			reader := booksReaderPrincipal(p.ModuleID)
			reader.TokenID, reader.Scopes = p.TokenID, p.Scopes
			return reader, true
		}
		if len(p.Roles) == 0 {
			p.Roles = []domain.Role{domain.RoleStaff}
		}
	}
	if p.Source == domain.SourceSystem {
		return p, true
	}
	for _, role := range t.Roles {
		if p.HasRole(domain.Role(role)) {
			return p, true
		}
	}
	return p, false
}

func holdsScope(p domain.Principal, scope string) bool {
	for _, s := range p.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

// toolNamed finds a contract operation by name.
func (a *App) toolNamed(name string) (tool, bool) {
	for _, t := range a.tools {
		if t.Name == name {
			return t, true
		}
	}
	return tool{}, false
}

// recordGate is the access gate on practice's matter walls.
func (a *App) recordGate() access.Gate {
	return access.New(a.Practice.Policy.Walls)
}
