package billing

import (
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Record kinds in the store.
const (
	kindTime        = "time_entry"
	kindTimer       = "timer"
	kindExpense     = "expense"
	kindInvoice     = "invoice"
	kindPayment     = "payment"
	kindFeeItem     = "fee_item"
	kindActivity    = "activity_type"
	kindExpenseType = "expense_type"
	kindEvent       = "event"
	kindIdem        = "idempotency"
)

// Invoice statuses.
const (
	StatusDraft  = "draft"
	StatusSent   = "sent"
	StatusViewed = "viewed"
	StatusPaid   = "paid"
	StatusVoid   = "void"
)

// Line kinds.
const (
	LineTime       = "time"
	LineExpense    = "expense"
	LineFlatFee    = "flat_fee"
	LineAdjustment = "adjustment"
)

// Payment statuses, destinations and methods.
const (
	PayPending   = "pending"
	PayCompleted = "completed"
	PayFailed    = "failed"
	PayReversed  = "reversed"

	DestOperating = "operating"
	DestTrust     = "trust"

	MethodInternal = "internal_transfer"
)

// Worklist flat-fee statuses.
const (
	FlatNeedsFee    = "needs_fee_amount"
	FlatAwaiting    = "awaiting_trust_funds"
	FlatReady       = "ready_to_apply"
	FlatCollected   = "collected"
	zeroFeeMarker   = "Zero fee"
	billingFlat     = "flat"
	billingMixed    = "mixed"
	billingHourly   = "hourly"
	matterClosed    = "closed"
	partyRoleClient = "client"
)

// TimeEntry is a time entry. IncrementMinutes is the firm increment when the entry was written,
// so a later settings change does not reprice it.
type TimeEntry struct {
	domain.TimeEntry
	IncrementMinutes int `json:"increment_minutes"`
	// NeedsReview marks a draft entry from a stopped timer (PRD 8.3). It is not invoiced until
	// a person saves it with a description and an activity type.
	NeedsReview bool `json:"needs_review,omitempty"`
}

// Reviewed reports whether the entry can be invoiced.
func (t TimeEntry) Reviewed() bool { return !t.NeedsReview }

// Minutes is the billed duration.
func (t TimeEntry) Minutes() int64 { return int64(t.Increments) * int64(t.IncrementMinutes) }

// Amount is the entry's rate times its minutes, rounded to the cent exactly as invoices
// and the time pages round it.
func (t TimeEntry) Amount() (domain.Cents, error) { return timeAmount(t.RateCents, t.Minutes()) }

// Hours is the entry's time as the time pages show it: two decimals.
func (t TimeEntry) Hours() string { return hours(t.Minutes()) }

// Timer is an active or stopped timer. RunningSince is set while it runs.
type Timer struct {
	domain.Meta
	MatterID           domain.ID  `json:"matter_id"`
	UserID             domain.ID  `json:"user_id"`
	StartedAt          time.Time  `json:"started_at"`
	RunningSince       *time.Time `json:"running_since,omitempty"`
	AccumulatedSeconds int64      `json:"accumulated_seconds"`
	StoppedAt          *time.Time `json:"stopped_at,omitempty"`
	TimeEntryID        domain.ID  `json:"time_entry_id,omitempty"`
	// Description and ActivityType are what the person typed while the timer ran. Saving the
	// timer carries them onto its time entry.
	Description  string `json:"description,omitempty"`
	ActivityType string `json:"activity_type,omitempty"`
}

// Seconds is the time counted at now: the stored seconds plus the current run.
func (t Timer) Seconds(now time.Time) int64 {
	s := t.AccumulatedSeconds
	if t.RunningSince != nil {
		s += int64(now.Sub(*t.RunningSince).Seconds())
	}
	return max(s, int64(0))
}

// Status is running, paused or stopped.
func (t Timer) Status() string {
	switch {
	case t.StoppedAt != nil:
		return "stopped"
	case t.RunningSince != nil:
		return "running"
	default:
		return "paused"
	}
}

// Expense is a matter cost. Source is manual, api or a module id.
type Expense struct {
	domain.Expense
	Source string `json:"source"`
}

// Line is one invoice line. SourceID names the time entry or expense it bills.
type Line struct {
	Kind        string       `json:"kind"`
	SourceID    domain.ID    `json:"source_id,omitempty"`
	Description string       `json:"description"`
	AmountCents domain.Cents `json:"amount_cents"`
	FeeItemID   domain.ID    `json:"fee_item_id,omitempty"`
	// MatterFee marks the line that bills the matter's own flat fee. A fee-catalog item is
	// also kind flat_fee but never carries this mark.
	MatterFee bool `json:"matter_fee,omitempty"`
	// On, By, Minutes and RateCents snapshot the billed time entry (On alone for an expense)
	// when the line is drafted, so the invoice PDF's date, person, Unit and Rate never follow a
	// later edit of the source. Lines drafted before the snapshot and imported lines have none.
	On        string       `json:"on,omitempty"`
	By        string       `json:"by,omitempty"`
	Minutes   int64        `json:"minutes,omitempty"`
	RateCents domain.Cents `json:"rate_cents,omitempty"`
}

// WriteOff is one dated write-off on an invoice.
type WriteOff struct {
	On          string       `json:"on"`
	AmountCents domain.Cents `json:"amount_cents"`
	Reason      string       `json:"reason"`
	By          domain.ID    `json:"by"`
}

// Invoice is an invoice with its lines. ApprovedAt is set by an attorney or admin; editing the
// draft clears it. DueOn follows billing.payment_terms_days from IssuedOn.
type Invoice struct {
	domain.Invoice
	Lines      []Line     `json:"lines"`
	DueOn      string     `json:"due_on"`
	ApprovedBy domain.ID  `json:"approved_by,omitempty"`
	ApprovedAt *time.Time `json:"approved_at,omitempty"`
	ViewedAt   *time.Time `json:"viewed_at,omitempty"`
	VoidedAt   *time.Time `json:"voided_at,omitempty"`
	WriteOffs  []WriteOff `json:"write_offs,omitempty"`
	SentTo     []string   `json:"sent_to,omitempty"`
	// AutopayDeliveryPending holds the first email send until the mailer confirms delivery.
	AutopayDeliveryPending bool   `json:"autopay_delivery_pending,omitempty"`
	FromDate               string `json:"from_date,omitempty"`
	ToDate                 string `json:"to_date,omitempty"`
	MatterName             string `json:"matter_name"`
	MatterNum              string `json:"matter_number"`
	// PDFFileID is the invoice_pdf file record holding this invoice's stored PDFs, one
	// immutable version per distinct rendering; PDFSHA256 is the newest stored version's hash.
	PDFFileID domain.ID `json:"pdf_file_id,omitempty"`
	PDFSHA256 string    `json:"pdf_sha256,omitempty"`
	// Imported marks an opening-balance invoice from migration import (CORE-37).
	Imported bool `json:"imported,omitempty"`
	// ImportSource is form, csv or api when Imported is set.
	ImportSource string `json:"import_source,omitempty"`
	// ExternalRef is unique per firm for CSV/API re-runs (CORE-37).
	ExternalRef string `json:"external_ref,omitempty"`
	// DocumentOfRecordFileID is the original invoice PDF shown in place of a render.
	DocumentOfRecordFileID domain.ID `json:"document_of_record_file_id,omitempty"`
	// DocumentOfRecordVersionID pins the original bytes at import time.
	DocumentOfRecordVersionID domain.ID `json:"document_of_record_version_id,omitempty"`
	// SourceStatus preserves the original external status label when an explicit
	// supported-status mapping was applied during historical import (IMPORT-03).
	SourceStatus string `json:"source_status,omitempty"`
	// SentAtUnknown marks an imported invoice whose SentAt used the import-time fallback
	// because the source had no known sent date (IMPORT-03).
	SentAtUnknown bool `json:"sent_at_unknown,omitempty"`
	// PaidAtUnknown marks an imported paid invoice whose PaidAt is a stand-in (the latest
	// linked payment's date or the import time) because the source had no known paid date.
	PaidAtUnknown bool `json:"paid_at_unknown,omitempty"`
}

// Open reports whether the invoice is sent or viewed and still owes money.
func (i Invoice) Open() bool {
	return (i.Status == StatusSent || i.Status == StatusViewed) && positive(int64(i.BalanceDueCents))
}

// Approved reports whether a draft carries a current approval.
func (i Invoice) Approved() bool { return i.ApprovedAt != nil }

// HasFlatFee reports whether a line bills the matter's flat fee. Fee-catalog items do not count.
func (i Invoice) HasFlatFee() bool {
	for _, l := range i.Lines {
		if l.MatterFee {
			return true
		}
	}
	return false
}

// matterFeeCents is the amount of the line that bills the matter's own flat fee.
func (i Invoice) matterFeeCents() domain.Cents {
	for _, l := range i.Lines {
		if l.MatterFee {
			return l.AmountCents
		}
	}
	return noCents
}

// Payment is money received. TrustAccountID is set for a trust deposit and for the account a
// trust transfer drew on. ReceivedOn is the firm-date the money arrived.
type Payment struct {
	OperatingModuleID    string     `json:"operating_module_id,omitempty"`
	FeeType              string     `json:"fee_type,omitempty"`
	IsProBono            bool       `json:"is_pro_bono,omitempty"`
	ProcessedAt          *time.Time `json:"processed_at,omitempty"`
	RefundStartedAt      *time.Time `json:"refund_started_at,omitempty"`
	RefundedAt           *time.Time `json:"refunded_at,omitempty"`
	RefundConfirmationID string     `json:"refund_confirmation_id,omitempty"`
	WebhookPayload       string     `json:"webhook_payload,omitempty"`
	FailureReason        string     `json:"failure_reason,omitempty"`
	domain.Payment
	TrustAccountID         domain.ID  `json:"trust_account_id,omitempty"`
	ReceivedOn             string     `json:"received_on"`
	ReversedAt             *time.Time `json:"reversed_at,omitempty"`
	ReverseReason          string     `json:"reverse_reason,omitempty"`
	ReversalEntry          domain.ID  `json:"reversal_entry_id,omitempty"`
	ReplenishmentRequestID domain.ID  `json:"replenishment_request_id,omitempty"`
	// MatterFee marks the trust transfer Apply flat fee posted for the matter's own fee.
	MatterFee bool `json:"matter_fee,omitempty"`
	// TrustSynced marks a fee payment that credits a flat-fee application made on the trust
	// page. It has no trust entry of its own and is reversed only from the trust page.
	TrustSynced bool `json:"trust_synced,omitempty"`
	// Imported marks an amount-paid-to-date payment from opening invoice import (CORE-37).
	Imported bool `json:"imported,omitempty"`
	// ReceivedOnExplicit marks a payment whose received_on was supplied explicitly rather
	// than defaulted to the creation day, so completion preserves that historical date.
	ReceivedOnExplicit bool `json:"received_on_explicit,omitempty"`
	// ReceivedOnUnknown marks an opening import's payment whose ReceivedOn is the invoice's
	// issue date because the source had no known paid date. Reports still use ReceivedOn to
	// place the payment in a period.
	ReceivedOnUnknown bool `json:"received_on_unknown,omitempty"`
	// PlanID is the payment plan a LawPay plan charge paid (PRD 5.6).
	PlanID domain.ID `json:"payment_plan_id,omitempty"`
	// PlanApplications is an operating plan payment applied to the plan's invoices, oldest
	// first; UnappliedCents is what was left over, shown to staff as unapplied.
	PlanApplications []PlanApplication `json:"plan_applications,omitempty"`
	UnappliedCents   domain.Cents      `json:"unapplied_cents,omitempty"`
}

// FeeItem is a catalog flat-fee item.
type FeeItem struct {
	domain.Meta
	Name               string       `json:"name"`
	Description        string       `json:"description"`
	DefaultAmountCents domain.Cents `json:"default_amount_cents"`
	PracticeAreaID     domain.ID    `json:"practice_area_id,omitempty"`
	Active             bool         `json:"active"`
}

// NamedType is an activity type or an expense type. MarkupPercent is an expense type's own
// default markup; nil means the firm default (billing.expense_markup_percent).
type NamedType struct {
	domain.Meta
	Name          string `json:"name"`
	Active        bool   `json:"active"`
	MarkupPercent *int   `json:"markup_percent,omitempty"`
}
