package billing

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Payment plans (batch 3 PRD 5.4 to 5.6 and 5.9). LawPay holds the schedule and the card
// or bank token; Togavsu keeps the plan in the payment_plans tables and records what
// LawPay reports it charged. No plan row holds a card number, bank number, token or key.

// Plan statuses (PRD 5.9).
const (
	PlanOffered     = "offered"
	PlanActive      = "active"
	PlanPastDue     = "past_due"
	PlanCompleted   = "completed"
	PlanCancelled   = "cancelled"
	PlanSetupFailed = "setup_failed"
	PlanWithdrawn   = "withdrawn"
)

// How often a plan charges (PRD 5.4).
const (
	PlanWeekly   = "week"
	PlanTwoWeeks = "two_weeks"
	PlanMonthly  = "month"
)

// How a plan was authorized.
const (
	AuthorizedByClient = "client_portal"
	AuthorizedByPhone  = "staff_phone"
)

// Installment statuses as Togavsu records them. Taken is a past due installment that
// staff charged as a one-time payment from the plan page.
const (
	InstallmentPending = "pending"
	InstallmentPaid    = "paid"
	InstallmentFailed  = "failed"
	InstallmentTaken   = "taken"
	// InstallmentUpcoming is a date LawPay hasn't reached yet. It is shown, never stored.
	InstallmentUpcoming = "upcoming"
)

// The CORE-41 events a plan writes to core.events.
const (
	EventPlanOffered          = "payments.plan_offered"
	EventPlanActivated        = "payments.plan_activated"
	EventPlanOccurrencePaid   = "payments.plan_occurrence_paid"
	EventPlanOccurrenceFailed = "payments.plan_occurrence_failed"
	EventPlanCompleted        = "payments.plan_completed"
	EventPlanCancelled        = "payments.plan_cancelled"
	// Plan changes that aren't CORE-41 module events.
	EventPlanUpdated       = "payment_plan.updated"
	EventPlanWithdrawn     = "payment_plan.withdrawn"
	EventPlanMethodChanged = "payment_plan.method_changed"
	// RecordPlan and RecordPlanOccurrence are the record types of those events.
	RecordPlan           = "payment_plan"
	RecordPlanOccurrence = "payment_plan_occurrence"
)

// PlansNeedProcessor is the Billing tab's line when no processor runs plans (PRD 5.8).
const PlansNeedProcessor = "Payment plans need LawPay or a payment module that supports plans."

// PaymentPlan is one plan as the API and pages show it.
type PaymentPlan struct {
	ID                 domain.ID    `json:"id"`
	MatterID           domain.ID    `json:"matter_id"`
	PayerContactID     domain.ID    `json:"payer_contact_id"`
	CreatedBy          domain.ID    `json:"created_by"`
	TotalCents         domain.Cents `json:"total_cents"`
	DownPaymentCents   domain.Cents `json:"down_payment_cents"`
	InstallmentCents   domain.Cents `json:"installment_cents"`
	InstallmentCount   int          `json:"installment_count"`
	Interval           string       `json:"interval"`
	FirstOn            string       `json:"first_on"`
	Destination        string       `json:"destination"`
	Note               string       `json:"note"`
	Status             string       `json:"status"`
	Processor          string       `json:"processor"`
	RecurringID        string       `json:"recurring_id,omitempty"`
	DownPaymentID      domain.ID    `json:"down_payment_id,omitempty"`
	AuthorizationText  string       `json:"authorization_text,omitempty"`
	AuthorizedAt       *time.Time   `json:"authorized_at,omitempty"`
	AuthorizedByUserID domain.ID    `json:"authorized_by_user_id,omitempty"`
	AuthorizedKind     string       `json:"authorized_kind,omitempty"`
	AuthorizedIP       string       `json:"authorized_ip,omitempty"`
	RecordedBy         domain.ID    `json:"recorded_by,omitempty"`
	CancelledAt        *time.Time   `json:"cancelled_at,omitempty"`
	CancelledBy        domain.ID    `json:"cancelled_by,omitempty"`
	// AttentionCode is what staff need to check (payment_plans.attention).
	AttentionCode string      `json:"-"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
	InvoiceIDs    []domain.ID `json:"invoice_ids"`
	// Shown with the plan, never stored on it.
	MatterNumber string             `json:"matter_number,omitempty"`
	MatterName   string             `json:"matter_name,omitempty"`
	PayerName    string             `json:"payer_name,omitempty"`
	PaidCents    domain.Cents       `json:"paid_cents"`
	Installments []PlanInstallment  `json:"installments"`
	Invoices     []PlanInvoiceLabel `json:"invoices,omitempty"`
	// Attention says, in plain words, what staff need to check on a plan run by a payment
	// module: the module can't be reached, or an answer from it was unclear.
	Attention string `json:"attention,omitempty"`
	// AuthorizationURL is the payment module's own page, only in the answer to authorize or
	// method on a module's plan. The browser is sent there at once; it is never stored.
	AuthorizationURL string `json:"authorization_url,omitempty"`
}

// PlanInvoiceLabel names an invoice a plan pays.
type PlanInvoiceLabel struct {
	ID     domain.ID `json:"id"`
	Number string    `json:"number"`
}

// PlanInstallment is one installment date: recorded from LawPay, or upcoming.
type PlanInstallment struct {
	Number        int          `json:"number"`
	OccurrenceID  string       `json:"occurrence_id,omitempty"`
	DueOn         string       `json:"due_on"`
	AmountCents   domain.Cents `json:"amount_cents"`
	Status        string       `json:"status"`
	Attempts      int          `json:"attempts"`
	TransactionID string       `json:"lawpay_transaction_id,omitempty"`
	PaymentID     domain.ID    `json:"payment_id,omitempty"`
}

// PlanOccurrence is one payment_plan_occurrences row.
type PlanOccurrence struct {
	PlanID        domain.ID    `json:"plan_id"`
	OccurrenceID  string       `json:"occurrence_id"`
	DueOn         string       `json:"due_on"`
	AmountCents   domain.Cents `json:"amount_cents"`
	Status        string       `json:"status"`
	Attempts      int          `json:"attempts"`
	TransactionID string       `json:"lawpay_transaction_id,omitempty"`
	PaymentID     domain.ID    `json:"payment_id,omitempty"`
	LastReadAt    time.Time    `json:"last_read_at"`
}

// PlanApplication is part of an operating plan payment applied to one of its invoices.
type PlanApplication struct {
	InvoiceID   domain.ID    `json:"invoice_id"`
	AmountCents domain.Cents `json:"amount_cents"`
}

// ErrPlansNeedPostgres is the answer of a billing service on the in-memory store.
var ErrPlansNeedPostgres = domain.Conflict("Payment plans need the Postgres database.")

// planDB is the pool the plan tables live in: the Postgres store's pool.
func (s *Service) planDB() (*sql.DB, error) {
	pg, ok := s.d.Store.(*Postgres)
	if !ok {
		return nil, ErrPlansNeedPostgres
	}
	return pg.pool, nil
}

// planConn is the plan tables' connection: billing's transaction when ctx carries one.
func (s *Service) planConn(ctx context.Context) (audit.Querier, error) {
	pool, err := s.planDB()
	if err != nil {
		return nil, err
	}
	return audit.Conn(ctx, pool), nil
}

// planLocks serializes LawPay calls and recording for one plan, so two submits or a poll
// and a webhook nudge never charge or record the same plan at once.
var planLocks sync.Map

func lockPlan(id domain.ID) func() {
	v, _ := planLocks.LoadOrStore(id, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

const planColumns = `id, matter_id, payer_contact_id, created_by, total_cents, down_payment_cents, installment_cents,
installment_count, interval, first_on::text, destination, note, status, processor, recurring_id, down_payment_id,
authorization_text, authorized_at, authorized_by_user_id, authorized_kind, authorized_ip, recorded_by,
cancelled_at, cancelled_by, attention, created_at, updated_at`

type rowScanner interface{ Scan(dest ...any) error }

func scanPlan(r rowScanner) (PaymentPlan, error) {
	var p PaymentPlan
	var authorizedAt, cancelledAt sql.NullTime
	err := r.Scan(&p.ID, &p.MatterID, &p.PayerContactID, &p.CreatedBy, &p.TotalCents, &p.DownPaymentCents, &p.InstallmentCents,
		&p.InstallmentCount, &p.Interval, &p.FirstOn, &p.Destination, &p.Note, &p.Status, &p.Processor, &p.RecurringID, &p.DownPaymentID,
		&p.AuthorizationText, &authorizedAt, &p.AuthorizedByUserID, &p.AuthorizedKind, &p.AuthorizedIP, &p.RecordedBy,
		&cancelledAt, &p.CancelledBy, &p.AttentionCode, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return PaymentPlan{}, err
	}
	if authorizedAt.Valid {
		t := authorizedAt.Time.UTC()
		p.AuthorizedAt = &t
	}
	if cancelledAt.Valid {
		t := cancelledAt.Time.UTC()
		p.CancelledAt = &t
	}
	p.CreatedAt, p.UpdatedAt = p.CreatedAt.UTC(), p.UpdatedAt.UTC()
	return p, nil
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return *t
}

// loadPlan reads one plan row and its invoices.
func (s *Service) loadPlan(ctx context.Context, id domain.ID) (PaymentPlan, error) {
	conn, err := s.planConn(ctx)
	if err != nil {
		return PaymentPlan{}, err
	}
	plan, err := scanPlan(conn.QueryRowContext(ctx, `SELECT `+planColumns+` FROM payment_plans WHERE id = $1`, string(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return PaymentPlan{}, domain.NotFound("payment_plan")
	}
	if err != nil {
		return PaymentPlan{}, err
	}
	plan.InvoiceIDs, err = s.planInvoiceIDs(ctx, conn, id)
	return plan, err
}

func (s *Service) planInvoiceIDs(ctx context.Context, conn audit.Querier, id domain.ID) ([]domain.ID, error) {
	rows, err := conn.QueryContext(ctx, `SELECT invoice_id FROM payment_plan_invoices WHERE plan_id = $1 ORDER BY position`, string(id))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []domain.ID{}
	for rows.Next() {
		var v domain.ID
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// PlanFilter narrows ListPlans.
type PlanFilter struct {
	MatterID domain.ID
	Status   []string
	Cursor   string
	Limit    int
}

func (s *Service) planRows(ctx context.Context, f PlanFilter) ([]PaymentPlan, error) {
	conn, err := s.planConn(ctx)
	if err != nil {
		return nil, err
	}
	q := `SELECT ` + planColumns + ` FROM payment_plans WHERE ($1 = '' OR matter_id = $1) AND ($2 = '' OR id > $2)`
	args := []any{string(f.MatterID), f.Cursor}
	if len(f.Status) > 0 {
		q += ` AND status = ANY($3)`
		args = append(args, f.Status)
	}
	rows, err := conn.QueryContext(ctx, q+` ORDER BY id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PaymentPlan
	for rows.Next() {
		p, err := scanPlan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].InvoiceIDs, err = s.planInvoiceIDs(ctx, conn, out[i].ID); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (t *txn) insertPlan(p PaymentPlan) error {
	conn, err := t.s.planConn(t.ctx)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(t.ctx, `INSERT INTO payment_plans (id, matter_id, payer_contact_id, created_by, total_cents, down_payment_cents,
installment_cents, installment_count, interval, first_on, destination, note, status, processor, created_at, updated_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$15)`,
		string(p.ID), string(p.MatterID), string(p.PayerContactID), string(p.CreatedBy), int64(p.TotalCents), int64(p.DownPaymentCents),
		int64(p.InstallmentCents), p.InstallmentCount, p.Interval, p.FirstOn, p.Destination, p.Note, p.Status, p.Processor, p.CreatedAt)
	if err != nil {
		return err
	}
	return t.putPlanInvoices(p)
}

func (t *txn) putPlanInvoices(p PaymentPlan) error {
	conn, err := t.s.planConn(t.ctx)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(t.ctx, `DELETE FROM payment_plan_invoices WHERE plan_id = $1`, string(p.ID)); err != nil {
		return err
	}
	for i, inv := range p.InvoiceIDs {
		if _, err := conn.ExecContext(t.ctx, `INSERT INTO payment_plan_invoices (plan_id, invoice_id, position) VALUES ($1,$2,$3)`, string(p.ID), string(inv), i); err != nil {
			return err
		}
	}
	return nil
}

// updatePlan writes every changeable column of p.
func (t *txn) updatePlan(p PaymentPlan) error {
	conn, err := t.s.planConn(t.ctx)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(t.ctx, `UPDATE payment_plans SET payer_contact_id=$2, total_cents=$3, down_payment_cents=$4, installment_cents=$5,
installment_count=$6, interval=$7, first_on=$8, destination=$9, note=$10, status=$11, recurring_id=$12, down_payment_id=$13,
authorization_text=$14, authorized_at=$15, authorized_by_user_id=$16, authorized_kind=$17, authorized_ip=$18, recorded_by=$19,
cancelled_at=$20, cancelled_by=$21, updated_at=$22, attention=$23 WHERE id=$1`,
		string(p.ID), string(p.PayerContactID), int64(p.TotalCents), int64(p.DownPaymentCents), int64(p.InstallmentCents),
		p.InstallmentCount, p.Interval, p.FirstOn, p.Destination, p.Note, p.Status, p.RecurringID, string(p.DownPaymentID),
		p.AuthorizationText, nullTime(p.AuthorizedAt), string(p.AuthorizedByUserID), p.AuthorizedKind, p.AuthorizedIP, string(p.RecordedBy),
		nullTime(p.CancelledAt), string(p.CancelledBy), t.s.now(), p.AttentionCode)
	return err
}

func (s *Service) planOccurrences(ctx context.Context, id domain.ID) ([]PlanOccurrence, error) {
	conn, err := s.planConn(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := conn.QueryContext(ctx, `SELECT plan_id, provider_occurrence_id, due_on::text, amount_cents, status, attempts, lawpay_transaction_id,
payment_id, last_read_at FROM payment_plan_occurrences WHERE plan_id = $1 ORDER BY due_on, provider_occurrence_id`, string(id))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PlanOccurrence{}
	for rows.Next() {
		var o PlanOccurrence
		if err := rows.Scan(&o.PlanID, &o.OccurrenceID, &o.DueOn, &o.AmountCents, &o.Status, &o.Attempts, &o.TransactionID, &o.PaymentID, &o.LastReadAt); err != nil {
			return nil, err
		}
		o.LastReadAt = o.LastReadAt.UTC()
		out = append(out, o)
	}
	return out, rows.Err()
}

// putOccurrence writes one installment row. An installment is keyed by its plan's
// processor and the id that processor gave it, so LawPay and each payment module keep
// their own installment and transaction ids; processor is read from the plan itself.
func (t *txn) putOccurrence(o PlanOccurrence) error {
	conn, err := t.s.planConn(t.ctx)
	if err != nil {
		return err
	}
	res, err := conn.ExecContext(t.ctx, `INSERT INTO payment_plan_occurrences (plan_id, processor, provider_occurrence_id, due_on, amount_cents, status, attempts,
lawpay_transaction_id, payment_id, last_read_at) SELECT id, processor, $2,$3,$4,$5,$6,$7,$8,$9 FROM payment_plans WHERE id = $1
ON CONFLICT (processor, provider_occurrence_id) DO UPDATE SET due_on=EXCLUDED.due_on, amount_cents=EXCLUDED.amount_cents, status=EXCLUDED.status,
attempts=EXCLUDED.attempts, lawpay_transaction_id=EXCLUDED.lawpay_transaction_id, payment_id=EXCLUDED.payment_id, last_read_at=EXCLUDED.last_read_at
WHERE payment_plan_occurrences.plan_id = EXCLUDED.plan_id`,
		string(o.PlanID), o.OccurrenceID, o.DueOn, int64(o.AmountCents), o.Status, o.Attempts, o.TransactionID, string(o.PaymentID), o.LastReadAt)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == int64(planZero) {
		// The plan is gone, or its processor already recorded this installment id for
		// another plan. Recording nothing quietly would lose the installment.
		return domain.Conflict("That installment id belongs to another plan on the same processor.")
	}
	return nil
}

// occurrencePlan is the plan that recorded installment occurrence with processor, if any.
func (t *txn) occurrencePlan(processor, occurrence string) (domain.ID, error) {
	conn, err := t.s.planConn(t.ctx)
	if err != nil {
		return "", err
	}
	var plan domain.ID
	err = conn.QueryRowContext(t.ctx, `SELECT plan_id FROM payment_plan_occurrences WHERE processor = $1 AND provider_occurrence_id = $2`,
		processor, occurrence).Scan(&plan)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return plan, err
}

// transactionOccurrence is the plan and installment that recorded transaction with
// processor, if any.
func (t *txn) transactionOccurrence(processor, transaction string) (domain.ID, string, error) {
	conn, err := t.s.planConn(t.ctx)
	if err != nil {
		return "", "", err
	}
	var plan domain.ID
	var occurrence string
	err = conn.QueryRowContext(t.ctx, `SELECT plan_id, provider_occurrence_id FROM payment_plan_occurrences WHERE processor = $1 AND lawpay_transaction_id = $2`,
		processor, transaction).Scan(&plan, &occurrence)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return plan, occurrence, err
}

// planAmounts works out equal installments (PRD 5.4): with a count, the installment is the
// total less the down payment divided evenly, and the leftover cents go on the down payment;
// with an installment amount, the count is how many fit, and the rest goes on the down payment.
func planAmounts(total, down, installment domain.Cents, count int) (domain.Cents, domain.Cents, int, error) {
	if !positive(int64(total)) {
		return noCents, noCents, 0, domain.Invalid("total_cents", "Enter the plan total.")
	}
	if down < noCents || down >= total {
		return noCents, noCents, 0, domain.Invalid("down_payment_cents", "The down payment must be less than the total.")
	}
	rest := total - down
	switch {
	case positive(int64(count)):
		installment = rest / domain.Cents(count)
		if !positive(int64(installment)) {
			return noCents, noCents, 0, domain.Invalid("installment_count", "That's more installments than the amount allows. Use fewer.")
		}
	case positive(int64(installment)):
		if installment > rest {
			return noCents, noCents, 0, domain.Invalid("installment_cents", "The installment is more than the total less the down payment.")
		}
		count = int(rest / installment)
	default:
		return noCents, noCents, 0, domain.Invalid("installment_count", "Enter the number of installments or the installment amount.")
	}
	down += rest - installment*domain.Cents(count)
	return down, installment, count, nil
}

// planSchedule is 8am's schedule element for a plan's interval.
func planUnit(interval string) (string, int, error) {
	switch interval {
	case PlanWeekly:
		return "WEEK", planOne, nil
	case PlanTwoWeeks:
		return "WEEK", planTwo, nil
	case PlanMonthly:
		return "MONTH", planOne, nil
	}
	return "", 0, domain.Invalid("interval", "Pick weekly, every two weeks or monthly.")
}

// planDates lists each installment's date from the first one.
func planDates(first, interval string, count int) []string {
	start, err := time.Parse(dateLayout, first)
	if err != nil {
		return nil
	}
	unit, delay, err := planUnit(interval)
	if err != nil {
		return nil
	}
	out := make([]string, 0, count)
	for i := range count {
		d := start.AddDate(planZero, planZero, daysPerWeek*delay*i)
		if unit == "MONTH" {
			d = start.AddDate(planZero, delay*i, planZero)
		}
		out = append(out, d.Format(dateLayout))
	}
	return out
}

func planStatusLabel(status string) string {
	switch status {
	case PlanOffered:
		return "Offered"
	case PlanActive:
		return "Active"
	case PlanPastDue:
		return "Past due"
	case PlanCompleted:
		return "Completed"
	case PlanCancelled:
		return "Cancelled"
	case PlanSetupFailed:
		return "Setup failed"
	case PlanWithdrawn:
		return "Withdrawn"
	}
	return status
}

// PlanStatusLabel is a plan status as pages show it.
func PlanStatusLabel(status string) string { return planStatusLabel(status) }

// IntervalLabel is how often a plan charges, as pages show it.
func IntervalLabel(interval string) string {
	switch interval {
	case PlanWeekly:
		return "Weekly"
	case PlanTwoWeeks:
		return "Every two weeks"
	case PlanMonthly:
		return "Monthly"
	}
	return interval
}

// running reports a plan LawPay is charging.
func running(status string) bool { return status == PlanActive || status == PlanPastDue }

func trimNote(s string) string { return strings.TrimSpace(s) }

// planMoney is an amount as plan pages, warnings and emails show it, like $1,200.00.
func planMoney(c domain.Cents) string {
	s := c.String()
	sign := ""
	if rest, ok := strings.CutPrefix(s, "-"); ok {
		sign, s = "-", rest
	}
	whole, frac, _ := strings.Cut(s, ".")
	for i := len(whole) - planThree; positive(int64(i)); i -= planThree {
		whole = whole[:i] + "," + whole[i:]
	}
	if frac != "" {
		whole += "." + frac
	}
	return sign + "$" + whole
}

// Counting constants for plan arithmetic: a week is seven days, two weeks is two of them,
// and money groups digits in threes. They are facts of the calendar and of writing amounts,
// not settings.
const (
	planZero = iota
	planOne
	planTwo
	planThree
)

const daysPerWeek = int(time.Saturday) + planOne
