package core

import (
	"context"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
)

// moneyEventReadable is the payment/trust guard for the matter timeline and activity
// feed. It does not change event subscriptions, create a new permission, or apply
// generic record-page authorization to unrelated timeline entries.
func (a *App) moneyEventReadable(ctx context.Context, p domain.Principal, ev domain.Event) bool {
	// A public intake step is not a financial-history viewer. Do not let the event
	// surface bypass the step's operation allowlist.
	if p.PublicWorkflowID != "" {
		return false
	}
	caller := identity.Caller{Principal: p, Scopes: p.Scopes}
	trustEvent := ev.RecordType == "trust" || strings.HasPrefix(ev.RecordType, "trust_") || strings.HasPrefix(ev.Action, "trust.")
	if trustEvent {
		if caller.RequireScopes("trust:read") != nil {
			return false
		}
		// Preserve the existing session view; scoped modules must hold the trust grant.
		if p.Source != domain.SourceAPIToken && p.Source != domain.SourceModule && p.Source != domain.SourceService {
			return true
		}
		if moduleOwn(p) {
			if (ev.RecordType != "trust_entry" && !strings.HasPrefix(ev.Action, "trust_account.")) || caller.RequireScopes("books:read") != nil {
				return false
			}
			p = booksReaderPrincipal(p.ModuleID)
		}
		switch {
		case ev.RecordType == "trust_entry":
			_, err := a.Trust.Entry(ctx, p, ev.RecordID)
			return err == nil
		case ev.RecordType == "trust_replenishment":
			_, err := a.Trust.Replenishment(ctx, p, ev.RecordID)
			return err == nil
		case strings.HasPrefix(ev.Action, "trust_account."):
			_, err := a.Trust.Account(ctx, p, ev.RecordID)
			return err == nil
		// Account-wide reconciliation events lack a matter wall. Leave them out of
		// scoped event reads rather than treating an absent matter as authorization.
		default:
			return !ev.MatterID.IsZero()
		}
	}
	if caller.RequireScopes("payments:read") != nil {
		return false
	}
	if moduleOwn(p) {
		// PR 207 permits a four-field plan read, not the historical amounts or
		// installment records. Refund lists also need a viewer. Only the existing
		// books-reader payment operation exposes complete payment records.
		if ev.RecordType != "payment" || caller.RequireScopes("books:read") != nil {
			return false
		}
		p = booksReaderPrincipal(p.ModuleID)
	}
	// Plan notices are already scope-gated on their independent webhook path.
	// Here use the current billing service's read policy, including matter walls.
	allowed, err := a.Billing.PaymentEventReadable(ctx, p, ev)
	return allowed && err == nil
}
