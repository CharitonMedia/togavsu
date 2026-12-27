package billing

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

// TrustLink adapts the trust service to billing's Trust seam. Pool must be the pool the trust
// service and billing's Postgres store write through: a trust write made inside billing's
// transaction joins it, and its after-commit effects (balance sink push for the close warning
// and At a Glance, commit events) are left for Committed, which billing calls after its own
// commit. A write made outside a transaction on Pool commits and runs those effects itself.
type TrustLink struct {
	Svc  *trust.Service
	Pool *sql.DB
}

// NewTrustLink returns the adapter.
func NewTrustLink(svc *trust.Service, pool *sql.DB) (*TrustLink, error) {
	if svc == nil || pool == nil {
		return nil, errors.New("billing: trust link needs the trust service and its pool")
	}
	return &TrustLink{Svc: svc, Pool: pool}, nil
}

var _ Trust = (*TrustLink)(nil)

// joined reports whether ctx carries a transaction on the trust pool, so trust leaves its
// after-commit effects to the caller.
func (l *TrustLink) joined(ctx context.Context) bool { return audit.Tx(ctx, l.Pool) != nil }

// Balances lists the matter's per-client, per-account balances. Billing has authorized the
// caller on the matter before it asks; the read runs as the system so a staff member who may
// see the matter's billing gets the same funded-account choice as an attorney.
func (l *TrustLink) Balances(ctx context.Context, matter domain.ID) ([]TrustBalance, error) {
	rows, err := l.Svc.Balances(ctx, domain.SystemPrincipal(), trust.EntryFilter{MatterID: matter})
	if err != nil {
		return nil, err
	}
	var out []TrustBalance
	for _, r := range rows {
		if r.Scope != trust.ScopeMatter || r.MatterID != matter {
			continue
		}
		out = append(out, TrustBalance{ClientID: r.ClientID, AccountID: r.TrustAccountID, BalanceCents: domain.Cents(r.BalanceCents)})
	}
	return out, nil
}

// FlatFeeCollected is what the matter's flat-fee applications cover, read from the record
// trust's own Apply flat fee keeps. A matter that is not billed flat has none.
func (l *TrustLink) FlatFeeCollected(ctx context.Context, matter domain.ID) (domain.Cents, error) {
	st, err := l.Svc.FlatFeeStatus(ctx, domain.SystemPrincipal(), matter)
	if err != nil {
		return 0, err
	}
	return domain.Cents(st.CollectedCents), nil
}

func (l *TrustLink) posted(joined bool, res trust.PostResult) TrustPosted {
	return TrustPosted{EntryID: res.Entry.ID, Result: res, Pending: joined, Effects: res}
}

// Post appends one ledger entry as the caller. A debit that would take the matter below
// zero is refused by the trust service.
func (l *TrustLink) Post(ctx context.Context, p domain.Principal, in TrustPosting) (TrustPosted, error) {
	desc := in.Description
	if !in.InvoiceID.IsZero() {
		desc += " (invoice " + string(in.InvoiceID) + ")"
	}
	var invID *domain.ID
	if in.EntryType == trust.TypeTransfer && !in.InvoiceID.IsZero() {
		id := in.InvoiceID
		invID = &id
	}
	joined := l.joined(ctx)
	res, err := l.Svc.Post(ctx, p, trust.PostInput{TrustAccountID: in.AccountID, ClientID: in.ClientID, MatterID: in.MatterID,
		EntryType: in.EntryType, AmountCents: int64(in.AmountCents), Method: in.Method, Description: desc, CheckNumber: in.CheckNumber,
		EffectiveOn: in.EffectiveOn, InvoiceID: invID, SetAside: in.SetAside}, "")
	if err != nil {
		return TrustPosted{}, err
	}
	return l.posted(joined, res), nil
}

// ApplyFlatFee applies the fee through trust's ApplyFlatFee, so the application is the one
// trust's page and FlatFeeStatus read, and a second apply from either page is refused.
func (l *TrustLink) ApplyFlatFee(ctx context.Context, p domain.Principal, in FlatFeeApplication) (TrustPosted, error) {
	amount := int64(in.AmountCents)
	joined := l.joined(ctx)
	res, err := l.Svc.ApplyFlatFee(ctx, p, trust.ApplyFlatFeeInput{MatterID: in.MatterID, ClientID: in.ClientID,
		TrustAccountID: in.AccountID, AmountCents: &amount, InvoiceID: idOrNil(in.InvoiceID), EffectiveOn: in.EffectiveOn}, "")
	if err != nil {
		return TrustPosted{}, err
	}
	return l.posted(joined, res), nil
}

// Reverse appends the compensating entry; the original row never changes.
func (l *TrustLink) Reverse(ctx context.Context, p domain.Principal, entry domain.ID, reason string) (TrustPosted, error) {
	return l.ReverseOn(ctx, p, entry, reason, "")
}

// ReverseOn appends the compensating entry with an optional historical effective date.
func (l *TrustLink) ReverseOn(ctx context.Context, p domain.Principal, entry domain.ID, reason, effectiveOn string) (TrustPosted, error) {
	joined := l.joined(ctx)
	res, err := l.Svc.Reverse(ctx, p, entry, trust.ReverseInput{Reason: reason, EffectiveOn: effectiveOn}, "")
	if err != nil {
		return TrustPosted{}, err
	}
	return l.posted(joined, res), nil
}

// RequestReplenishment opens a replenishment request linked to the invoice. Inside billing's
// transaction trust leaves its commit event to Committed.
func (l *TrustLink) RequestReplenishment(ctx context.Context, p domain.Principal, in ReplenishmentInput) (TrustPosted, error) {
	amount := int64(in.AmountCents)
	joined := l.joined(ctx)
	r, err := l.Svc.CreateReplenishment(ctx, p, trust.ReplenishmentInput{MatterID: in.MatterID, ClientID: in.ClientID, AmountCents: &amount,
		InvoiceID: in.InvoiceID, Message: in.Message}, "")
	if err != nil {
		return TrustPosted{}, err
	}
	ev := trust.PostResult{Events: []trust.Event{{Name: "trust.replenishment_requested", RecordID: r.ID, MatterID: r.MatterID}}}
	return TrustPosted{EntryID: r.ID, Result: r, Pending: joined, Effects: ev}, nil
}

// Replenishment returns one replenishment request (CORE-23).
func (l *TrustLink) Replenishment(ctx context.Context, p domain.Principal, id domain.ID) (TrustReplenishment, error) {
	r, err := l.Svc.Replenishment(ctx, p, id)
	if err != nil {
		return TrustReplenishment{}, err
	}
	return TrustReplenishment{ID: r.ID, MatterID: r.MatterID, ClientID: r.ClientID, Status: r.Status}, nil
}

// SatisfyReplenishment marks an active request satisfied (CORE-23).
func (l *TrustLink) SatisfyReplenishment(ctx context.Context, p domain.Principal, id domain.ID) (TrustPosted, error) {
	joined := l.joined(ctx)
	r, err := l.Svc.SatisfyReplenishment(ctx, p, id)
	if err != nil {
		return TrustPosted{}, err
	}
	ev := trust.PostResult{Events: []trust.Event{{Name: "trust.replenishment_satisfied", RecordID: r.ID, MatterID: r.MatterID}}}
	return TrustPosted{EntryID: r.ID, Result: r, Pending: joined, Effects: ev}, nil
}

// Lock takes trust's write lock in billing's transaction.
func (l *TrustLink) Lock(ctx context.Context) error { return l.Svc.Lock(ctx) }

// Reversal finds the ledger entry that reverses entry on the matter, reading the matter's
// ledger as the system.
func (l *TrustLink) Reversal(ctx context.Context, matter, entry domain.ID) (domain.ID, error) {
	if entry.IsZero() {
		return "", nil
	}
	f := trust.EntryFilter{MatterID: matter}
	for {
		page, err := l.Svc.Entries(ctx, domain.SystemPrincipal(), f)
		if err != nil {
			return "", err
		}
		for _, e := range page.Items {
			if e.ReversesEntryID != nil && *e.ReversesEntryID == entry {
				return e.ID, nil
			}
		}
		if page.NextCursor == "" {
			return "", nil
		}
		f.Cursor = page.NextCursor
	}
}

// Reversals maps every reversed ledger entry to its reversal.
func (l *TrustLink) Reversals(ctx context.Context) (map[domain.ID]domain.ID, error) {
	return l.Svc.Reversals(ctx)
}

// TrustEvents is the trust service's commit-event publisher (trust.Deps.Events). On each
// committed ledger entry it brings billing's fee invoice in line with trust's flat-fee
// record (Service.SyncFlatFee), so an Apply flat fee or reversal made on the trust page
// credits or reopens billing's fee invoice, then it hands the events to Next. Bind the
// billing service once it is built; trust is built first because billing needs it.
// ponytail: ceiling: trust delivers these events in process after its commit, so a crash
// between trust's commit and this sync leaves the fee invoice open until the next billing
// write that settles it (ApplyTrust, an outside payment, Apply flat fee or Send, each of which
// syncs first) or Resync at start. Upgrade path: billing consumes trust's durable events
// outbox. Trigger: trust's in-process publish ponytail is upgraded to an outbox.
type TrustEvents struct {
	Next trust.Publisher
	mu   sync.RWMutex
	svc  *Service
}

// Bind sets the billing service the events sync.
func (h *TrustEvents) Bind(svc *Service) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.svc = svc
}

// Publish syncs every flat matter with a committed ledger entry, then forwards the events.
func (h *TrustEvents) Publish(ctx context.Context, events []trust.Event) error {
	h.mu.RLock()
	svc := h.svc
	h.mu.RUnlock()
	var errs []error
	if svc != nil {
		seen := map[domain.ID]bool{}
		for _, e := range events {
			if e.Name != "trust.entry_posted" || e.MatterID.IsZero() || seen[e.MatterID] {
				continue
			}
			seen[e.MatterID] = true
			if err := svc.SyncFlatFee(ctx, e.MatterID); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if h.Next != nil {
		errs = append(errs, h.Next.Publish(ctx, events))
	}
	return errors.Join(errs...)
}

// Committed runs the after-commit effects of results that joined billing's transaction.
func (l *TrustLink) Committed(ctx context.Context, posted ...TrustPosted) {
	var results []trust.PostResult
	for _, p := range posted {
		if r, ok := p.Effects.(trust.PostResult); ok && p.Pending {
			results = append(results, r)
		}
	}
	if len(results) > 0 {
		l.Svc.Committed(ctx, results...)
	}
}

// TrustAccount is one trust account for the Apply flat fee picker and invoice labels.
type TrustAccount struct {
	ID       domain.ID
	Name     string
	LastFour string
	Bank     string
	Active   bool
}

// TrustAccounts lists the firm's active trust accounts. TrustLink has it; a Trust seam
// without it leaves the worklist on the account that holds the client's funds.
type TrustAccounts interface {
	Accounts(ctx context.Context, p domain.Principal) ([]TrustAccount, error)
}

// AllTrustAccounts lists every trust account, including deactivated ones, so historical
// payment labels stay readable after an account is closed.
type AllTrustAccounts interface {
	AllAccounts(ctx context.Context, p domain.Principal) ([]TrustAccount, error)
}

var _ TrustAccounts = (*TrustLink)(nil)
var _ AllTrustAccounts = (*TrustLink)(nil)

// Accounts lists the active trust accounts p may read, every page of them.
func (l *TrustLink) Accounts(ctx context.Context, p domain.Principal) ([]TrustAccount, error) {
	return l.listAccounts(ctx, p, true)
}

// AllAccounts lists every trust account p may read, including deactivated ones.
func (l *TrustLink) AllAccounts(ctx context.Context, p domain.Principal) ([]TrustAccount, error) {
	return l.listAccounts(ctx, p, false)
}

func (l *TrustLink) listAccounts(ctx context.Context, p domain.Principal, activeOnly bool) ([]TrustAccount, error) {
	var active *bool
	if activeOnly {
		on := true
		active = &on
	}
	var out []TrustAccount
	var limit int // no limit asks for the firm's page size setting
	cursor := ""
	for {
		page, err := l.Svc.Accounts(ctx, p, active, cursor, limit)
		if err != nil {
			return nil, err
		}
		for _, a := range page.Items {
			out = append(out, TrustAccount{ID: a.ID, Name: a.Name, LastFour: a.LastFour, Bank: a.Bank, Active: a.Active})
		}
		if page.NextCursor == "" || page.NextCursor == cursor {
			return out, nil
		}
		cursor = page.NextCursor
	}
}
