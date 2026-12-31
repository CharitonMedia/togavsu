package trust

import (
	"encoding/json"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Entry types stored in trust_ledger.entry_type. A new reversal stores TypeReversal
// and sets reverses_id. Older reversal rows kept the original type and set
// reverses_id; reads still show those as TypeReversal. Prior rows are never rewritten.
const (
	TypeDeposit    = "deposit"
	TypeWithdrawal = "withdrawal"
	TypeTransfer   = "transfer_to_operating"
	TypeRefund     = "refund"
	TypeAdjustment = "adjustment"
	TypeReversal   = "reversal"
)

// Directions name the effect on the client balance.
const (
	Credit = "credit"
	Debit  = "debit"
)

// Flag scopes.
const (
	ScopeMatter  = "matter"
	ScopeClient  = "client"
	ScopeAccount = "account"
)

// Replenishment statuses.
const (
	ReplenishActive    = "active"
	ReplenishSatisfied = "satisfied"
	ReplenishCancelled = "cancelled"
)

// Flat-fee worklist statuses (PRD 8.15 Billing / Generate).
const (
	FeeNeedsAmount   = "needs_fee_amount"
	FeeAwaitingFunds = "awaiting_trust_funds"
	FeeReadyToApply  = "ready_to_apply"
	FeeCollected     = "collected"
	FeeStatusNotFlat = "not_flat_fee"
	NotifyTrustFlag  = "trust_flag"
	NotifyReplenish  = "replenishment_request"
	NotifyReconcile  = "reconciliation_reminder"

	// tickReplenish is the My settings row for replenishment requests, which has a
	// shorter name than their notices.
	tickReplenish     = "replenishment"
	MailKindTrustFlag = "trust_flag"
)

var methods = map[string]bool{"cash": true, "check": true, "card": true, "ach": true, "internal_transfer": true, "other": true}

// Account is a firm trust bank account. The full account number is never stored.
type Account struct {
	ID        domain.ID `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy domain.ID `json:"created_by"`
	UpdatedAt time.Time `json:"updated_at"`
	Bank      string    `json:"bank"`
	Name      string    `json:"name"`
	IOLTA     bool      `json:"iolta"`
	LastFour  string    `json:"last_four"`
	Active    bool      `json:"active"`
}

// AccountInput creates an account. Active defaults to true.
type AccountInput struct {
	Bank     string `json:"bank"`
	Name     string `json:"name"`
	IOLTA    bool   `json:"iolta"`
	LastFour string `json:"last_four"`
	Active   *bool  `json:"active,omitempty"`
}

// AccountPatch changes only the fields that are set.
type AccountPatch struct {
	Bank     *string `json:"bank,omitempty"`
	Name     *string `json:"name,omitempty"`
	IOLTA    *bool   `json:"iolta,omitempty"`
	LastFour *string `json:"last_four,omitempty"`
	Active   *bool   `json:"active,omitempty"`
}

// EntryOwner is the billing payment a ledger entry belongs to. Refund is set when the entry
// paid out one of the payment's refunds.
type EntryOwner struct {
	PaymentID domain.ID
	Refund    bool
}

// Entry is one ledger row as the API shows it. AmountCents follows the contract: a
// magnitude for deposit, withdrawal, transfer and refund; signed for an adjustment and a
// reversal. Signed is the effect on the client balance in every case.
type Entry struct {
	ID                  domain.ID  `json:"id"`
	CreatedAt           time.Time  `json:"created_at"`
	CreatedBy           domain.ID  `json:"created_by"`
	TrustAccountID      domain.ID  `json:"trust_account_id"`
	ClientID            domain.ID  `json:"client_id"`
	MatterID            domain.ID  `json:"matter_id"`
	EntryType           string     `json:"entry_type"`
	AmountCents         int64      `json:"amount_cents"`
	AdjustmentDirection string     `json:"adjustment_direction,omitempty"`
	Direction           string     `json:"direction,omitempty"`
	Method              string     `json:"method"`
	Description         string     `json:"description"`
	ReversesEntryID     *domain.ID `json:"reverses_entry_id"`
	// CheckNumber, EffectiveOn and InvoiceID come from trust_ledger_details (PRD batch 3
	// section 7.3, IMPORT-04). Entries made before those columns existed omit them.
	CheckNumber string     `json:"check_number,omitempty"`
	EffectiveOn string     `json:"effective_on,omitempty"`
	InvoiceID   *domain.ID `json:"invoice_id,omitempty"`

	Signed     domain.Cents `json:"-"`
	StoredType string       `json:"-"`
}

// PostInput is TrustEntryWrite. AmountCents is a magnitude except for an adjustment,
// where it is signed and AdjustmentDirection must match the sign.
type PostInput struct {
	TrustAccountID      domain.ID `json:"trust_account_id"`
	ClientID            domain.ID `json:"client_id"`
	MatterID            domain.ID `json:"matter_id"`
	EntryType           string    `json:"entry_type"`
	AmountCents         int64     `json:"amount_cents"`
	AdjustmentDirection string    `json:"adjustment_direction,omitempty"`
	Method              string    `json:"method"`
	Description         string    `json:"description"`
	// ReversesEntryID is in the contract's TrustEntryWrite. It must be null or absent:
	// a reversal is posted through /trust-ledger/{id}/reversals.
	ReversesEntryID *domain.ID `json:"reverses_entry_id,omitempty"`
	// CheckNumber is required on a withdrawal or refund paid by check, allowed on any
	// other entry paid by check, and refused otherwise (PRD batch 3 section 7.3).
	CheckNumber string `json:"check_number,omitempty"`
	// EffectiveOn is the date on the check or deposit slip, YYYY-MM-DD. Blank means today
	// in the firm's time zone. A date after today is refused: Togavsu does not schedule
	// trust entries.
	EffectiveOn string `json:"effective_on,omitempty"`
	// InvoiceID links a transfer_to_operating entry to a valid invoice on the same matter.
	InvoiceID *domain.ID `json:"invoice_id,omitempty"`
	// SetAside is billing's deposit of money a payment processor already collected for a
	// client who lost access to the matter after starting the payment. It may go to a
	// contact who is still a party on the matter but no longer its client, so the money is
	// held in the payer's name until staff decide. It is never read from a request body.
	SetAside bool `json:"-"`
}

// ReverseInput is the body of a reversal. The reason is required and becomes the
// reversal row's description; the method is the original row's. Optional EffectiveOn
// preserves the reversal's historical effective date (YYYY-MM-DD).
type ReverseInput struct {
	Reason      string `json:"reason"`
	EffectiveOn string `json:"effective_on,omitempty"`
}

// Balances is the three-amount snapshot returned with a posted entry.
type Balances struct {
	MatterCents  int64 `json:"matter_cents"`
	ClientCents  int64 `json:"client_cents"`
	AccountCents int64 `json:"account_cents"`
}

// PostResult is TrustPostResult. Flags is non-empty when a balance went below zero.
// Events are the commit events; Service publishes them itself unless the post joined a
// caller's transaction, in which case the caller publishes them after its commit.
type PostResult struct {
	Entry    Entry    `json:"entry"`
	Balances Balances `json:"balances"`
	Flags    []Flag   `json:"flags"`
	Events   []Event  `json:"-"`

	cached []domain.TrustBalance
}

// MarshalJSON keeps flags as [] when no below-zero flag was raised.
func (r PostResult) MarshalJSON() ([]byte, error) {
	type out PostResult
	if r.Flags == nil {
		r.Flags = []Flag{}
	}
	return json.Marshal(out(r))
}

// BalanceRow is TrustBalanceRow.
type BalanceRow struct {
	Scope          string    `json:"scope"`
	ClientID       domain.ID `json:"client_id,omitempty"`
	MatterID       domain.ID `json:"matter_id,omitempty"`
	TrustAccountID domain.ID `json:"trust_account_id,omitempty"`
	BalanceCents   int64     `json:"balance_cents"`
}

// Flag is a below-zero flag. It is a warning, never a block.
type Flag struct {
	ID             domain.ID  `json:"id"`
	CreatedAt      time.Time  `json:"created_at"`
	CreatedBy      domain.ID  `json:"created_by"`
	UpdatedAt      time.Time  `json:"updated_at"`
	TrustEntryID   domain.ID  `json:"trust_entry_id"`
	Scope          string     `json:"scope"`
	ClientID       domain.ID  `json:"client_id,omitempty"`
	MatterID       domain.ID  `json:"matter_id,omitempty"`
	TrustAccountID domain.ID  `json:"trust_account_id,omitempty"`
	BalanceCents   int64      `json:"balance_cents"`
	Status         string     `json:"status"`
	ResolutionNote string     `json:"resolution_note,omitempty"`
	ResolvedBy     *domain.ID `json:"resolved_by"`
	ResolvedAt     *time.Time `json:"resolved_at"`

	reason      string
	entryMatter domain.ID
	entryClient domain.ID
	// entryAccount is the posting's trust account. It filters and authorizes every
	// scope, but only an account-scope flag carries trust_account_id in its JSON: the
	// matter and client TrustFlag shapes do not allow it.
	entryAccount domain.ID
}

// Replenishment is a trust replenishment request.
type Replenishment struct {
	ID             domain.ID  `json:"id"`
	CreatedAt      time.Time  `json:"created_at"`
	CreatedBy      domain.ID  `json:"created_by"`
	UpdatedAt      time.Time  `json:"updated_at"`
	MatterID       domain.ID  `json:"matter_id"`
	ClientID       domain.ID  `json:"client_id"`
	AmountCents    int64      `json:"amount_requested_cents"`
	ThresholdCents *int64     `json:"threshold_cents"`
	InvoiceID      *domain.ID `json:"invoice_id"`
	Message        string     `json:"message"`
	Status         string     `json:"status"`
}

// ReplenishmentInput is TrustReplenishmentWrite.
type ReplenishmentInput struct {
	MatterID    domain.ID `json:"matter_id"`
	ClientID    domain.ID `json:"client_id"`
	AmountCents *int64    `json:"amount_requested_cents"`
	InvoiceID   domain.ID `json:"invoice_id,omitempty"`
	Message     string    `json:"message,omitempty"`
}

// Reconciliation is one stored monthly reconciliation.
type Reconciliation struct {
	ID                       domain.ID `json:"id"`
	CreatedAt                time.Time `json:"created_at"`
	CreatedBy                domain.ID `json:"created_by"`
	UpdatedAt                time.Time `json:"updated_at"`
	TrustAccountID           domain.ID `json:"trust_account_id"`
	StatementOn              string    `json:"statement_on"`
	StatementBalanceCents    int64     `json:"statement_balance_cents"`
	LedgerTotalCents         int64     `json:"ledger_total_cents"`
	ClientBalancesSumCents   int64     `json:"client_balances_sum_cents"`
	StatementDifferenceCents int64     `json:"statement_difference_cents"`
	ClientSumDifferenceCents int64     `json:"client_sum_difference_cents"`
}

// ReconcileInput is TrustReconciliationWrite.
type ReconcileInput struct {
	TrustAccountID        domain.ID `json:"trust_account_id"`
	StatementOn           string    `json:"statement_on"`
	StatementBalanceCents *int64    `json:"statement_balance_cents"`
}

// Notification is one user's notification.
type Notification struct {
	ID        domain.ID  `json:"id"`
	CreatedAt time.Time  `json:"created_at"`
	CreatedBy domain.ID  `json:"created_by"`
	UpdatedAt time.Time  `json:"updated_at"`
	UserID    domain.ID  `json:"user_id"`
	Kind      string     `json:"kind"`
	Title     string     `json:"title"`
	Link      string     `json:"link"`
	ReadAt    *time.Time `json:"read_at"`

	matterID     domain.ID
	nativePasu   bool
	archivedPasu bool
}

// Event is a commit event such as trust.entry_posted or trust.flag_raised.
// ActorKind, ActorID and Summary are carried into core.events so the Activities
// feed names the posting principal and a readable action (PRD 8.x).
type Event struct {
	Name      string            `json:"name"`
	RecordID  domain.ID         `json:"record_id"`
	MatterID  domain.ID         `json:"matter_id,omitempty"`
	ActorKind string            `json:"actor_kind,omitempty"`
	ActorID   domain.ID         `json:"actor_id,omitempty"`
	Summary   string            `json:"summary,omitempty"`
	Data      map[string]string `json:"data,omitempty"`
}

// FlatFee is one flat-fee worklist row.
type FlatFee struct {
	MatterID       domain.ID `json:"matter_id"`
	MatterNumber   string    `json:"matter_number"`
	MatterName     string    `json:"matter_name"`
	ClientID       domain.ID `json:"client_id,omitempty"`
	FlatFeeCents   int64     `json:"flat_fee_cents"`
	TrustCents     int64     `json:"trust_balance_cents"`
	CollectedCents int64     `json:"collected_cents"`
	Status         string    `json:"status"`
}

// LeftCents is the part of the fee not yet applied from trust, and the most Apply flat fee
// takes. It is never negative: a fee lowered below what was already applied has none left.
func (f FlatFee) LeftCents() int64 { return max(f.FlatFeeCents-f.CollectedCents, int64(0)) }

// ApplyFlatFeeInput moves a confirmed flat fee from trust to operating.
type ApplyFlatFeeInput struct {
	MatterID       domain.ID  `json:"matter_id"`
	ClientID       domain.ID  `json:"client_id,omitempty"`
	TrustAccountID domain.ID  `json:"trust_account_id,omitempty"`
	AmountCents    *int64     `json:"amount_cents"`
	InvoiceID      *domain.ID `json:"invoice_id,omitempty"`
	EffectiveOn    string     `json:"effective_on,omitempty"`
}

// Report is a report table. format=csv renders the same rows.
type Report struct {
	Report  string              `json:"report"`
	Columns []string            `json:"columns"`
	Rows    []map[string]string `json:"rows"`
}

// Widget is a home-screen widget payload.
type Widget struct {
	ID       string      `json:"id"`
	Title    string      `json:"title"`
	Target   Target      `json:"target"`
	PagePath string      `json:"page_path"`
	Rows     []WidgetRow `json:"rows"`
}

// Target is where a widget title opens, with the same filters as the rows.
type Target struct {
	Path  string            `json:"path"`
	Query map[string]string `json:"query"`
}

// WidgetRow is one widget row; clicking it opens TargetPath.
type WidgetRow struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Subtitle   string `json:"subtitle,omitempty"`
	TargetPath string `json:"target_path"`
}

// Page is a cursor page.
type Page[T any] struct {
	Items      []T
	Limit      int
	NextCursor string
}

// EntryFilter selects ledger rows. Dates are inclusive, YYYY-MM-DD, days in the firm time zone.
type EntryFilter struct {
	Cursor         string
	Limit          int
	MatterID       domain.ID
	ClientID       domain.ID
	TrustAccountID domain.ID
	FromDate       string
	ToDate         string
	// bookThrough is the inclusive book-date cutoff for HTML ledger views.
	bookThrough string
	// newest, when set, reads that many entries newest first, before the id before.
	newest int
	before string
}
