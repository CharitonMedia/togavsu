package billing

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Invoice autopay rows (batch 3 PRD 5.9) live in the invoice_autopay and
// invoice_autopay_charges tables of core migration 2240. Every query goes through
// audit.Conn, so a write inside a billing transaction commits with its audit rows and
// events. No column holds a card number, bank account number, token or LawPay key.

// Autopay and autopay charge statuses (PRD 5.9).
const (
	AutopayActive  = "active"
	AutopayStopped = "stopped"

	AutopayChargeScheduled = "scheduled"
	AutopayChargePaid      = "paid"
	AutopayChargeFailed    = "failed"
	AutopayChargeCancelled = "cancelled"
)

// InvoiceAutopay is a client's standing authorization to pay a matter's future invoices
// from the card or bank account of one earlier charge, up to CapCents per invoice.
// Processor is "lawpay" for built-in LawPay, or the payment module that made the source
// charge (payment.plans.v1); every later call for the autopay goes to it.
// MatterName, ContactName, ProcessorName and Attention are read for display and not
// stored: Attention says, in plain words, when the processor can't be reached.
type InvoiceAutopay struct {
	ID                domain.ID       `json:"id"`
	MatterID          domain.ID       `json:"matter_id"`
	MatterName        string          `json:"matter_name"`
	ContactID         domain.ID       `json:"contact_id"`
	ContactName       string          `json:"contact_name"`
	ClientUserID      domain.ID       `json:"client_user_id"`
	SourceChargeID    string          `json:"source_charge_id"`
	SourcePaymentID   domain.ID       `json:"source_payment_id,omitempty"`
	Processor         string          `json:"processor"`
	ProcessorName     string          `json:"processor_name"`
	Attention         string          `json:"attention,omitempty"`
	CapCents          domain.Cents    `json:"cap_cents"`
	AuthorizationText string          `json:"authorization_text"`
	AuthorizedAt      time.Time       `json:"authorized_at"`
	AuthorizedIP      string          `json:"authorized_ip"`
	Status            string          `json:"status"`
	StoppedAt         *time.Time      `json:"stopped_at,omitempty"`
	StoppedBy         domain.ID       `json:"stopped_by,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
	Charges           []AutopayCharge `json:"charges"`
}

// AutopayCharge is one invoice charge a processor holds for an autopay. ScheduledID is
// the processor's scheduled charge id; TransactionID is set once it has charged it.
// Processor is where the charge was scheduled, and every call and event for it goes
// there. AttentionCode is what staff need to check (attentionCancelNotFound or
// attentionCancelUnknown). InvoiceNumber and Attention are read for display and not stored.
type AutopayCharge struct {
	ID            domain.ID    `json:"id"`
	AutopayID     domain.ID    `json:"autopay_id"`
	InvoiceID     domain.ID    `json:"invoice_id"`
	InvoiceNumber string       `json:"invoice_number"`
	MatterID      domain.ID    `json:"matter_id"`
	ScheduledID   string       `json:"scheduled_id"`
	Processor     string       `json:"processor"`
	AttentionCode string       `json:"attention_code,omitempty"`
	Attention     string       `json:"attention,omitempty"`
	AmountCents   domain.Cents `json:"amount_cents"`
	ScheduledFor  string       `json:"scheduled_for"`
	Status        string       `json:"status"`
	TransactionID string       `json:"lawpay_transaction_id,omitempty"`
	PaymentID     domain.ID    `json:"payment_id,omitempty"`
	FailureReason string       `json:"failure_reason,omitempty"`
	CreatedAt     time.Time    `json:"created_at"`
	UpdatedAt     time.Time    `json:"updated_at"`
	// ApplyPending: the charge is paid and still to be applied to its invoice.
	ApplyPending bool `json:"-"`
}

// SetAutopayStore turns invoice autopay on with the core database that holds its tables.
// While it is unset, the pay page offers no autopay and nothing is scheduled.
func (s *Service) SetAutopayStore(pool *sql.DB) { s.autopayDB = pool }

func (s *Service) apConn(ctx context.Context) audit.Querier { return audit.Conn(ctx, s.autopayDB) }

// AutopayAuditMatter is the matter of an autopay, an autopay charge or a processor
// initialization named in an audit row, so the audit log can scope that row to its matter. An
// initialization's rows carry its matter, contact, amount and autopay flag. scoped is
// false for any other entity. A record that can't be read gives no matter, and the audit
// log then drops the row.
func (s *Service) AutopayAuditMatter(ctx context.Context, entity string, id domain.ID) (matter domain.ID, scoped bool) {
	var table string
	switch entity {
	case kindProcessorInit:
		var row ProcessorInit
		if err := s.d.Store.Get(ctx, kindProcessorInit, string(id), &row); err != nil {
			return "", true
		}
		return row.MatterID, true
	case AutopayRecord:
		table = "invoice_autopay"
	case AutopayChargeRecord:
		table = "invoice_autopay_charges"
	default:
		return "", false
	}
	if s.autopayDB == nil {
		return "", true
	}
	var m string
	if err := s.apConn(ctx).QueryRowContext(ctx, `SELECT matter_id FROM `+table+` WHERE id = $1`, string(id)).Scan(&m); err != nil {
		return "", true
	}
	return domain.ID(m), true
}

const autopayColumns = `id, matter_id, contact_id, client_user_id, source_charge_id, source_payment_id, cap_cents,
 authorization_text, authorized_at, authorized_ip, status, stopped_at, stopped_by, created_at, updated_at, processor`

const chargeColumns = `id, autopay_id, invoice_id, matter_id, scheduled_id, amount_cents, to_char(scheduled_for, 'YYYY-MM-DD'),
 status, lawpay_transaction_id, payment_id, failure_reason, created_at, updated_at, processor, attention, apply_pending`

func scanAutopay(r audit.RowScanner) (InvoiceAutopay, error) {
	var a InvoiceAutopay
	var stopped sql.NullTime
	err := r.Scan(&a.ID, &a.MatterID, &a.ContactID, &a.ClientUserID, &a.SourceChargeID, &a.SourcePaymentID, &a.CapCents,
		&a.AuthorizationText, &a.AuthorizedAt, &a.AuthorizedIP, &a.Status, &stopped, &a.StoppedBy, &a.CreatedAt, &a.UpdatedAt, &a.Processor)
	if stopped.Valid {
		at := stopped.Time.UTC()
		a.StoppedAt = &at
	}
	a.AuthorizedAt, a.CreatedAt, a.UpdatedAt = a.AuthorizedAt.UTC(), a.CreatedAt.UTC(), a.UpdatedAt.UTC()
	a.Charges = []AutopayCharge{}
	return a, err
}

func scanCharge(r audit.RowScanner) (AutopayCharge, error) {
	var c AutopayCharge
	err := r.Scan(&c.ID, &c.AutopayID, &c.InvoiceID, &c.MatterID, &c.ScheduledID, &c.AmountCents, &c.ScheduledFor,
		&c.Status, &c.TransactionID, &c.PaymentID, &c.FailureReason, &c.CreatedAt, &c.UpdatedAt, &c.Processor, &c.AttentionCode, &c.ApplyPending)
	c.CreatedAt, c.UpdatedAt = c.CreatedAt.UTC(), c.UpdatedAt.UTC()
	return c, err
}

func (s *Service) queryAutopay(ctx context.Context, where string, args ...any) ([]InvoiceAutopay, error) {
	return audit.QueryRows(ctx, s.apConn(ctx), scanAutopay, `SELECT `+autopayColumns+` FROM invoice_autopay `+where, args...)
}

func (s *Service) queryCharges(ctx context.Context, where string, args ...any) ([]AutopayCharge, error) {
	return audit.QueryRows(ctx, s.apConn(ctx), scanCharge, `SELECT `+chargeColumns+` FROM invoice_autopay_charges `+where, args...)
}

func first[T any](rows []T, err error) (*T, error) {
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// autopayRow reads one autopay; lock takes a row lock inside a billing transaction.
func (s *Service) autopayRow(ctx context.Context, id domain.ID, lock bool) (InvoiceAutopay, error) {
	q := `WHERE id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	a, err := first(s.queryAutopay(ctx, q, id))
	if err != nil {
		return InvoiceAutopay{}, err
	}
	if a == nil {
		return InvoiceAutopay{}, domain.NotFound("invoice_autopay")
	}
	return *a, nil
}

// matterAutopay is the active autopay that pays matter's invoices: the newest one when
// two clients on the matter each turned it on. An autopay whose payer is no longer a
// client party on the matter (taken off it, or moved to another role such as witness)
// pays nothing new: it is passed over as if it were off (autopayPayerStands), so a new
// invoice is never scheduled on it.
func (s *Service) matterAutopay(ctx context.Context, matter domain.ID) (*InvoiceAutopay, error) {
	rows, err := s.queryAutopay(ctx, `WHERE matter_id = $1 AND status = 'active' ORDER BY authorized_at DESC, id DESC`, matter)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		stands, err := s.autopayPayerStands(ctx, rows[i])
		if err != nil {
			return nil, err
		}
		if stands {
			return &rows[i], nil
		}
	}
	return nil, nil
}

// autopayPayerStands reports whether the autopay's payer is still a client party on its
// matter. Only then may a new charge be scheduled on it. Money a processor already
// collected for a payer who lost that standing is still recorded, set aside
// (autopayDeposit).
func (s *Service) autopayPayerStands(ctx context.Context, a InvoiceAutopay) (bool, error) {
	if committed, ok := s.d.Practice.(interface {
		CommittedParties(context.Context, domain.ID, domain.ID) ([]domain.MatterParty, error)
	}); ok {
		parties, err := committed.CommittedParties(ctx, a.MatterID, a.ContactID)
		if err != nil {
			return false, err
		}
		for _, party := range parties {
			if party.Role == "client" {
				return true, nil
			}
		}
		return false, nil
	}
	return s.isClient(ctx, a.MatterID, a.ContactID), nil
}

func (s *Service) chargeRow(ctx context.Context, id domain.ID, lock bool) (*AutopayCharge, error) {
	q := `WHERE id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	return first(s.queryCharges(ctx, q, id))
}

// scheduledCharge is the invoice's charge LawPay still holds, if any.
func (s *Service) scheduledCharge(ctx context.Context, invoice domain.ID) (*AutopayCharge, error) {
	return first(s.queryCharges(ctx, `WHERE invoice_id = $1 AND status = 'scheduled'`, invoice))
}

// invoiceCollected reports whether an autopay charge on the invoice other than except is
// marked paid: its processor collected it, or staff or Togavsu settled it as collected
// with its money set aside. Such a charge holds the invoice from any further autopay
// charge (syncInvoice). It reads in ctx's transaction, if any.
func (s *Service) invoiceCollected(ctx context.Context, invoice, except domain.ID) (bool, error) {
	var taken bool
	err := s.apConn(ctx).QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM invoice_autopay_charges WHERE invoice_id = $1 AND id <> $2 AND status = 'paid')`,
		string(invoice), string(except)).Scan(&taken)
	return taken, err
}

func (s *Service) insertAutopay(ctx context.Context, a InvoiceAutopay) error {
	_, err := s.apConn(ctx).ExecContext(ctx, `INSERT INTO invoice_autopay (`+autopayColumns+`)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		a.ID, a.MatterID, a.ContactID, a.ClientUserID, a.SourceChargeID, a.SourcePaymentID, int64(a.CapCents),
		a.AuthorizationText, a.AuthorizedAt, a.AuthorizedIP, a.Status, autopayNullTime(a.StoppedAt), a.StoppedBy, a.CreatedAt, a.UpdatedAt, processorOf(a.Processor))
	return err
}

func (s *Service) updateAutopay(ctx context.Context, a InvoiceAutopay) error {
	_, err := s.apConn(ctx).ExecContext(ctx, `UPDATE invoice_autopay SET status = $2, stopped_at = $3, stopped_by = $4, updated_at = $5 WHERE id = $1`,
		a.ID, a.Status, autopayNullTime(a.StoppedAt), a.StoppedBy, a.UpdatedAt)
	return err
}

func (s *Service) insertCharge(ctx context.Context, c AutopayCharge) error {
	_, err := s.apConn(ctx).ExecContext(ctx, `INSERT INTO invoice_autopay_charges (id, autopay_id, invoice_id, matter_id, scheduled_id,
 amount_cents, scheduled_for, status, lawpay_transaction_id, payment_id, failure_reason, created_at, updated_at, processor, attention, apply_pending)
 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16)`,
		c.ID, c.AutopayID, c.InvoiceID, c.MatterID, c.ScheduledID, int64(c.AmountCents), c.ScheduledFor, c.Status,
		c.TransactionID, c.PaymentID, c.FailureReason, c.CreatedAt, c.UpdatedAt, processorOf(c.Processor), c.AttentionCode, c.ApplyPending)
	return err
}

func (s *Service) updateCharge(ctx context.Context, c AutopayCharge) error {
	_, err := s.apConn(ctx).ExecContext(ctx, `UPDATE invoice_autopay_charges SET status = $2, lawpay_transaction_id = $3, payment_id = $4,
 failure_reason = $5, updated_at = $6, attention = $7, apply_pending = $8 WHERE id = $1`, c.ID, c.Status, c.TransactionID, c.PaymentID, c.FailureReason, c.UpdatedAt, c.AttentionCode, c.ApplyPending)
	return err
}

// processorOf is the processor a row records: built-in LawPay unless a module is named.
func processorOf(p string) string {
	if p == "" {
		return BuiltinLawPay
	}
	return p
}

// notFound reports a missing record, which a read skips instead of failing.
func notFound(err error) bool {
	var api *domain.APIError
	return errors.Is(err, ErrNotFound) || errors.As(err, &api) && api.Code == domain.CodeNotFound
}

func autopayNullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// chargesOf reads the charges of the given autopays, newest first.
func (s *Service) chargesOf(ctx context.Context, ids []domain.ID) (map[domain.ID][]AutopayCharge, error) {
	out := map[domain.ID][]AutopayCharge{}
	if len(ids) == 0 {
		return out, nil
	}
	list := make([]string, len(ids))
	for i, id := range ids {
		list[i] = string(id)
	}
	rows, err := s.queryCharges(ctx, `WHERE autopay_id = ANY(string_to_array($1, ',')) ORDER BY created_at DESC, id DESC`, strings.Join(list, ","))
	if err != nil {
		return nil, err
	}
	for _, c := range rows {
		if inv, err := s.invoice(ctx, c.InvoiceID); err == nil {
			c.InvoiceNumber = inv.Number
		} else if !notFound(err) {
			return nil, err
		}
		out[c.AutopayID] = append(out[c.AutopayID], c)
	}
	return out, nil
}
