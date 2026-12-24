package billing

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Refund events (CORE-24).
const (
	RefundEventCreated    = "payment.refund_created"
	RefundEventAuthorized = "payment.refund_authorized"
	RefundEventCompleted  = "payment.refunded"
	RefundEventFailed     = "payment.refund_failed"
	RefundHeader          = ProcessorHeader
	kindRefund            = "payment_refund"
	refundGrantPrefix     = "tra1."
	RefundPending         = "pending"
	RefundCompleted       = "completed"
	RefundFailed          = "failed"
	RefundNone            = "none"
	RefundFull            = "full"
	RefundPartial         = "partial"
)

// Refund is a payment_refunds row (CORE-24). Status is pending, completed, or failed.
type Refund struct {
	domain.Meta
	PaymentID       domain.ID    `json:"payment_id"`
	AmountCents     domain.Cents `json:"amount_cents"`
	Reason          string       `json:"reason"`
	ReferenceNumber string       `json:"reference_number"`
	Status          string       `json:"status"`
	TrustEntryID    domain.ID    `json:"trust_entry_id,omitempty"`
	Source          string       `json:"source"`
	// SecretHash / ExpiresAt / Revoked persist in billing_records for the grant path;
	// RefundView omits them from the API body.
	SecretHash string    `json:"secret_hash,omitempty"`
	ExpiresAt  time.Time `json:"expires_at,omitempty"`
	Revoked    bool      `json:"revoked,omitempty"`
}

// RefundInput creates a refund.
type RefundInput struct {
	AmountCents     domain.Cents
	Reason          string
	ReferenceNumber string
	Status          string
}

// CreatePaymentRefund records a refund on a completed payment (CORE-24). Attorneys, staff
// and admins. A trust payment also needs trust:withdraw. Zero or over-remaining amount is
// refund_exceeds_payment. Pending delivers refund_authorization to the payment's source module.
func (s *Service) CreatePaymentRefund(ctx context.Context, p domain.Principal, paymentID domain.ID, in RefundInput) (Refund, error) {
	if !domain.FirmPerson(p) {
		return Refund{}, domain.Forbidden("your role can't refund a payment")
	}
	if err := viewerless(p); err != nil {
		return Refund{}, err
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return Refund{}, domain.Invalid("reason", "is required")
	}
	status := in.Status
	if status == "" {
		status = RefundPending
	}
	if status != RefundPending && status != RefundCompleted {
		return Refund{}, domain.Invalid("status", "must be pending or completed")
	}
	var out Refund
	err := s.write(ctx, p, func(t *txn) error {
		pay, err := s.payment(t.ctx, paymentID)
		if err != nil {
			return err
		}
		if err := s.allowPayment(t.ctx, p, domain.ActionWrite, pay); err != nil {
			return err
		}
		if pay.Source == BuiltinLawPay {
			return domain.Forbidden("Handle LawPay refunds in the LawPay console")
		}
		if pay.Status != PayCompleted {
			return domain.Conflict("only a completed payment can be refunded")
		}
		if pay.Destination == DestTrust {
			if err := s.allow(t.ctx, p, domain.ResTrust, domain.ActionTrustWithdraw, pay.MatterID); err != nil {
				return err
			}
			if s.d.Trust == nil {
				return ErrTrustUnavailable
			}
		}
		if err := s.refundable(t, pay); err != nil {
			return err
		}
		remaining := pay.AmountCents - pay.RefundedCents
		// Count pending refunds against the remaining balance.
		pending, err := s.refundedPending(t.ctx, pay.ID)
		if err != nil {
			return err
		}
		remaining -= pending
		if !positive(int64(in.AmountCents)) || in.AmountCents > remaining {
			return domain.RefundExceeds("the refund exceeds the payment's remaining amount")
		}
		meta, err := s.meta(p)
		if err != nil {
			return err
		}
		row := Refund{
			Meta: meta, PaymentID: pay.ID, AmountCents: in.AmountCents, Reason: reason,
			ReferenceNumber: strings.TrimSpace(in.ReferenceNumber), Status: status,
			Source: sourceOf(p, ""),
		}
		if domain.ValidModuleID(pay.Source) {
			row.Source = pay.Source
		}
		secret := make([]byte, sha256.Size)
		if status == RefundPending && domain.ValidModuleID(pay.Source) && s.processors != nil {
			if _, err := rand.Read(secret); err != nil {
				return err
			}
			sum := sha256.Sum256(secret)
			lifetime, err := time.ParseDuration(s.setting(t.ctx, "billing.processor_authorization_lifetime"))
			if err != nil {
				return err
			}
			row.SecretHash = hex.EncodeToString(sum[:])
			row.ExpiresAt = s.now().Add(lifetime)
		}
		if status == RefundCompleted {
			if err := s.completeRefund(t, &pay, &row); err != nil {
				return err
			}
		}
		if err := t.put(kindPayment, pay.ID, pay); err != nil {
			return err
		}
		if err := t.put(kindRefund, row.ID, row); err != nil {
			return err
		}
		// SQL payment_refunds / payments columns are the module-linkable mirror (CORE-22/24).
		if err := s.syncCorePaymentRefund(t.ctx, pay); err != nil {
			return err
		}
		if err := s.upsertCoreRefund(t.ctx, row); err != nil {
			return err
		}
		if err := t.created("payment_refund", row.ID, RefundView(row), ""); err != nil {
			return err
		}
		if err := t.event(RefundEventCreated, "payment_refund", row.ID, pay.MatterID,
			"Refund "+money(row.AmountCents)+" created", false); err != nil {
			return err
		}
		if status == RefundCompleted {
			if err := t.event(RefundEventCompleted, "payment_refund", row.ID, pay.MatterID,
				"Refund "+money(row.AmountCents)+" completed", false); err != nil {
				return err
			}
		} else if row.SecretHash != "" && s.processors != nil {
			if err := t.event(RefundEventAuthorized, "payment_refund", row.ID, pay.MatterID,
				"Refund authorization for "+row.Source, false); err != nil {
				return err
			}
			ev := t.events[len(t.events)-1]
			cred := refundGrantPrefix + string(row.ID) + "." + base64.RawURLEncoding.EncodeToString(secret)
			if err := s.processors.DeliverGrant(t.ctx, row.Source, ev, "refund_authorization", refundAuthView(row, pay), cred); err != nil {
				return err
			}
		}
		out = row
		return nil
	})
	return out, err
}

// RefundStatusInput moves a refund's status. ReferenceNumber goes only with completed: it
// records the refund check's number when the refund is completed, which a trust refund
// paid by check needs (PRD batch 3 section 7.3, TRC-01). Blank keeps the number the
// refund was created with.
type RefundStatusInput struct {
	Status          string
	ReferenceNumber string
}

// UpdatePaymentRefundStatus moves pending to completed or failed (CORE-24). Same status replays.
// A module may present the refund_authorization grant instead of a viewer.
func (s *Service) UpdatePaymentRefundStatus(ctx context.Context, p domain.Principal, paymentID, refundID domain.ID, status, grant string) (Refund, error) {
	return s.SetPaymentRefundStatus(ctx, p, paymentID, refundID, RefundStatusInput{Status: status}, grant)
}

// SetPaymentRefundStatus is UpdatePaymentRefundStatus with the refund check's number, which
// may be supplied when the refund is completed.
func (s *Service) SetPaymentRefundStatus(ctx context.Context, p domain.Principal, paymentID, refundID domain.ID, in RefundStatusInput, grant string) (Refund, error) {
	status := in.Status
	if status != RefundCompleted && status != RefundFailed && status != RefundPending {
		return Refund{}, domain.Invalid("status", "must be pending, completed, or failed")
	}
	reference := strings.TrimSpace(in.ReferenceNumber)
	if reference != "" && status != RefundCompleted {
		return Refund{}, domain.Invalid("reference_number", "A reference number goes only with status completed. Clear it or complete the refund.")
	}
	var dp domain.Principal
	var err error
	if grant != "" {
		grantRow, principal, grantErr := s.refundGrant(ctx, p, grant)
		if grantErr != nil {
			return Refund{}, grantErr
		}
		// The grant authenticates one pending refund; refuse using it for another.
		if grantRow.ID != refundID || grantRow.PaymentID != paymentID {
			return Refund{}, domain.Forbidden("the refund authorization is missing, invalid, expired, or revoked")
		}
		dp = principal
	} else {
		if err := viewerless(p); err != nil {
			return Refund{}, err
		}
		if !domain.FirmPerson(p) {
			return Refund{}, domain.Forbidden("your role can't update a refund")
		}
		dp = p
	}
	var out Refund
	err = s.write(ctx, dp, func(t *txn) error {
		row, err := s.refund(t.ctx, refundID)
		if err != nil {
			return err
		}
		if row.PaymentID != paymentID {
			return domain.NotFound("payment_refund")
		}
		pay, err := s.payment(t.ctx, paymentID)
		if err != nil {
			return err
		}
		if err := s.allowPayment(t.ctx, dp, domain.ActionWrite, pay); err != nil {
			return err
		}
		if pay.Source == BuiltinLawPay {
			return domain.Forbidden("Handle LawPay refunds in the LawPay console")
		}
		out = row
		if row.Status == status {
			return nil
		}
		if row.Status != RefundPending {
			return domain.Conflict("a " + row.Status + " refund cannot change status")
		}
		if status == RefundPending {
			return nil
		}
		before := row
		row.Status = status
		row.UpdatedAt = s.now()
		if reference != "" {
			row.ReferenceNumber = reference
		}
		if status == RefundCompleted {
			if pay.Destination == DestTrust {
				if err := s.allow(t.ctx, dp, domain.ResTrust, domain.ActionTrustWithdraw, pay.MatterID); err != nil {
					return err
				}
				// Checked in this transaction, under billing's write lock: a reversal
				// can't commit between this and the trust posting.
				gone, err := s.depositReversed(t.ctx, pay)
				if err != nil {
					return err
				}
				if gone {
					return domain.Conflict(RefundAfterReversal)
				}
			}
			if err := s.refundable(t, pay); err != nil {
				return err
			}
			if err := s.completeRefund(t, &pay, &row); err != nil {
				return err
			}
		}
		if pay.Status != PayReversed {
			if err := t.put(kindPayment, pay.ID, pay); err != nil {
				return err
			}
		}
		if err := t.put(kindRefund, row.ID, row); err != nil {
			return err
		}
		if pay.Status != PayReversed {
			if err := s.syncCorePaymentRefund(t.ctx, pay); err != nil {
				return err
			}
		}
		if err := s.upsertCoreRefund(t.ctx, row); err != nil {
			return err
		}
		out = row
		if err := t.diff("payment_refund", row.ID, before, row, ""); err != nil {
			return err
		}
		ev := RefundEventFailed
		if status == RefundCompleted {
			ev = RefundEventCompleted
		}
		return t.event(ev, "payment_refund", row.ID, pay.MatterID, "Refund "+status, false)
	})
	return out, err
}

// ListPaymentRefunds lists refunds on a payment the caller may read.
func (s *Service) ListPaymentRefunds(ctx context.Context, p domain.Principal, paymentID domain.ID) ([]Refund, error) {
	pay, err := s.Payment(ctx, p, paymentID)
	if err != nil {
		return nil, err
	}
	_ = pay
	rows, err := listOf[Refund](ctx, s.d.Store, kindRefund)
	if err != nil {
		return nil, err
	}
	var out []Refund
	for _, r := range rows {
		if r.PaymentID == paymentID {
			out = append(out, r)
		}
	}
	return out, nil
}

// RefundAfterReversal refuses completing a refund of a trust deposit that was reversed.
const RefundAfterReversal = "This payment's trust deposit was reversed, so there is no money in trust to refund. Mark the refund Failed."

// depositReversed reports whether a trust payment's deposit has left trust again: the
// payment is reversed, or its entry was reversed in the trust ledger while billing still
// counts the payment as completed. Completing a refund then would take the money out of
// trust a second time.
func (s *Service) depositReversed(ctx context.Context, pay Payment) (bool, error) {
	if pay.Status == PayReversed {
		return true, nil
	}
	if s.d.Trust == nil || pay.TrustEntryID.IsZero() || pay.reversedInTrust() {
		return false, nil
	}
	reversal, err := s.d.Trust.Reversal(ctx, pay.MatterID, pay.TrustEntryID)
	return !reversal.IsZero(), err
}

// fromTrust reports whether p moved money out of trust to pay an invoice: billing's own
// transfer, or a flat fee applied on the trust page. A trust deposit is not one.
func (p Payment) fromTrust() bool {
	return p.Destination == DestOperating && (!p.TrustEntryID.IsZero() || p.TrustSynced)
}

// refundable refuses a refund of a payment made from trust whose money is back in trust:
// the client would get it twice. It takes trust's write lock and holds it to the commit,
// so a reversal in the trust ledger commits before this looks, or waits and then finds
// the refund (ReversibleEntry). It locks the payment's invoice first, which completeRefund
// changes: a trust application takes the invoice, then trust, and another core on the
// database may be running one.
func (s *Service) refundable(t *txn, pay Payment) error {
	if !pay.fromTrust() {
		return nil
	}
	ctx := t.ctx
	if !pay.InvoiceID.IsZero() {
		if err := s.lockInvoice(t, pay.InvoiceID); err != nil {
			return err
		}
	}
	gone := pay.Status == PayReversed
	if !gone && s.d.Trust != nil {
		if err := s.d.Trust.Lock(ctx); err != nil {
			return err
		}
		if pay.TrustSynced {
			// The credit names no entry; trust's record of the matter's fee does.
			m, err := s.matter(ctx, pay.MatterID)
			if err != nil {
				return err
			}
			if m.BillingType == billingFlat {
				applied, err := s.d.Trust.FlatFeeCollected(ctx, m.ID)
				if err != nil {
					return err
				}
				own, synced, err := s.feePayments(ctx, m.ID)
				if err != nil {
					return err
				}
				credited, err := sumPaid(append(own, synced...))
				if err != nil {
					return err
				}
				gone = applied < credited
			}
		} else {
			reversal, err := s.d.Trust.Reversal(ctx, pay.MatterID, pay.TrustEntryID)
			if err != nil {
				return err
			}
			gone = !reversal.IsZero()
		}
	}
	if gone {
		return domain.Conflict("This payment was reversed and its money is back in trust, so there is nothing to refund. Mark a pending refund Failed.")
	}
	return nil
}

// notRefunded refuses to put a payment's money back in trust while a refund on it is
// completed or pending: the client would get the refunded part twice. A failed refund
// doesn't count. Money deposited to trust is left alone, since the firm has to be able to
// record a deposit the bank took back.
func (s *Service) notRefunded(ctx context.Context, pay Payment) error {
	held, err := s.refundHold(ctx, pay)
	if err == nil && held != "" {
		err = domain.Conflict(held)
	}
	return err
}

// refundHold is why notRefunded refuses, or "".
func (s *Service) refundHold(ctx context.Context, pay Payment) (string, error) {
	if !pay.fromTrust() {
		return "", nil
	}
	pending, err := s.refundedPending(ctx, pay.ID)
	switch {
	case err != nil:
		return "", err
	case positive(int64(pending)):
		return "This payment has a pending refund, so it can't be reversed. Mark the refund Failed first.", nil
	case positive(int64(pay.RefundedCents)):
		return "This payment has a completed refund, so it can't be reversed. The client would get the refunded money twice.", nil
	}
	return "", nil
}

// ReversibleEntry is the trust ledger's check before it reverses an entry (notRefunded).
// flatFee marks a flat-fee application: one made on the trust page is credited to the
// invoice by payments that name no entry, so a refund on any of the matter's such credits
// refuses it. An entry no payment was made from is left alone.
func (s *Service) ReversibleEntry(ctx context.Context, matter, entry domain.ID, flatFee bool) error {
	pays, err := listOf[Payment](ctx, s.d.Store, kindPayment)
	if err != nil {
		return err
	}
	var credits []Payment
	for _, p := range pays {
		if p.Status != PayCompleted {
			continue
		}
		if p.TrustEntryID == entry {
			return s.notRefunded(ctx, p)
		}
		if flatFee && p.TrustSynced && p.MatterID == matter {
			credits = append(credits, p)
		}
	}
	for _, p := range credits {
		if err := s.notRefunded(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) refund(ctx context.Context, id domain.ID) (Refund, error) {
	var row Refund
	if err := s.d.Store.Get(ctx, kindRefund, string(id), &row); err != nil {
		if errors.Is(err, ErrNotFound) {
			return Refund{}, domain.NotFound("payment_refund")
		}
		return Refund{}, err
	}
	return row, nil
}

func (s *Service) refundedPending(ctx context.Context, paymentID domain.ID) (domain.Cents, error) {
	rows, err := listOf[Refund](ctx, s.d.Store, kindRefund)
	if err != nil {
		return 0, err
	}
	var sum domain.Cents
	for _, r := range rows {
		if r.PaymentID == paymentID && r.Status == RefundPending {
			sum += r.AmountCents
		}
	}
	return sum, nil
}

func (s *Service) completeRefund(t *txn, pay *Payment, row *Refund) error {
	if pay.Destination == DestTrust {
		// A trust refund paid by check needs the refund check's number; the refund's
		// reference number is that number (PRD batch 3 section 7.3).
		var check string
		if pay.Method == "check" {
			check = row.ReferenceNumber
			if check == "" {
				return domain.Invalid("reference_number", "Type the check number. A trust refund paid by check needs the refund check's number in the reference number.")
			}
		}
		posted, err := s.d.Trust.Post(t.ctx, t.p, TrustPosting{
			EntryType: "refund", MatterID: pay.MatterID, ClientID: pay.ContactID, AccountID: pay.TrustAccountID,
			AmountCents: row.AmountCents, Method: pay.Method, Description: "Refund " + row.Reason, PaymentID: pay.ID,
			CheckNumber: check,
		})
		if err != nil {
			return err
		}
		row.TrustEntryID = t.trusted(posted).EntryID
	} else if pay.Status != PayReversed {
		if !pay.InvoiceID.IsZero() {
			if err := s.applyToInvoice(t, pay.InvoiceID, -row.AmountCents); err != nil {
				return err
			}
		} else {
			// An operating plan payment paid the plan's invoices; a reversal already gave
			// back all of it that refunds hadn't.
			if err := s.unapplyPlanPayment(t, *pay, pay.RefundedCents, row.AmountCents); err != nil {
				return err
			}
		}
	}
	if pay.Status == PayReversed {
		return nil
	}
	pay.RefundedCents += row.AmountCents
	switch {
	case pay.RefundedCents <= 0:
		pay.RefundState = RefundNone
	case pay.RefundedCents >= pay.AmountCents:
		pay.RefundState = RefundFull
	default:
		pay.RefundState = RefundPartial
	}
	pay.UpdatedAt = s.now()
	return nil
}

func (s *Service) refundGrant(ctx context.Context, p domain.Principal, credential string) (Refund, domain.Principal, error) {
	if ClientOnly(p) {
		return Refund{}, domain.Principal{}, domain.Forbidden("client context cannot write generic refunds, including with a refund grant")
	}
	denied := domain.Forbidden("the refund authorization is missing, invalid, expired, or revoked")
	rest, ok := strings.CutPrefix(strings.TrimSpace(credential), refundGrantPrefix)
	id, encoded, cut := strings.Cut(rest, ".")
	if !ok || !cut {
		return Refund{}, domain.Principal{}, denied
	}
	secret, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return Refund{}, domain.Principal{}, denied
	}
	row, err := s.refund(ctx, domain.ID(id))
	if err != nil {
		return Refund{}, domain.Principal{}, denied
	}
	sum := sha256.Sum256(secret)
	if !hmac.Equal([]byte(hex.EncodeToString(sum[:])), []byte(row.SecretHash)) {
		return Refund{}, domain.Principal{}, denied
	}
	if (p.Source != domain.SourceModule && p.Source != domain.SourceService) || p.ModuleID != row.Source {
		return Refund{}, domain.Principal{}, domain.Forbidden("the refund authorization was issued to another module")
	}
	if row.Revoked || row.Status != RefundPending || !s.now().Before(row.ExpiresAt) {
		return Refund{}, domain.Principal{}, denied
	}
	user, err := s.d.Practice.User(ctx, row.CreatedBy)
	if err != nil || !user.Active {
		return Refund{}, domain.Principal{}, denied
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return Refund{}, domain.Principal{}, denied
	}
	return row, domain.Principal{UserID: user.ID, Roles: roles, Source: domain.SourceModule, ModuleID: row.Source, TokenID: p.TokenID}, nil
}

func refundAuthView(row Refund, pay Payment) map[string]any {
	return map[string]any{
		"module_id": row.Source, "refund_id": row.ID, "payment_id": row.PaymentID,
		"matter_id": pay.MatterID, "amount_cents": int64(row.AmountCents),
		"allowed_operations": []string{"updatePaymentRefundStatus"},
		"expires_at":         row.ExpiresAt.UTC().Format(time.RFC3339Nano),
		"revoked":            row.Revoked, "issued_by": "core",
	}
}

// RefundView is the API body for a refund.
func RefundView(r Refund) map[string]any {
	return map[string]any{
		"id": r.ID, "created_at": r.CreatedAt.UTC().Format(time.RFC3339Nano), "created_by": r.CreatedBy,
		"updated_at": r.UpdatedAt.UTC().Format(time.RFC3339Nano),
		"payment_id": r.PaymentID, "amount_cents": int64(r.AmountCents), "reason": r.Reason,
		"reference_number": r.ReferenceNumber, "status": r.Status,
		"trust_entry_id": idOrNil(r.TrustEntryID), "source": r.Source,
	}
}

// upsertCoreRefund writes the SQL payment_refunds row when the store is Postgres.
func (s *Service) upsertCoreRefund(ctx context.Context, row Refund) error {
	pg, ok := s.d.Store.(*Postgres)
	if !ok {
		return nil
	}
	conn := audit.Conn(ctx, pg.pool)
	_, err := conn.ExecContext(ctx, `INSERT INTO payment_refunds (id, created_at, updated_at, created_by, payment_id, amount_cents, reason, reference_number, status, trust_entry_id, source)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
ON CONFLICT (id) DO UPDATE SET updated_at = EXCLUDED.updated_at, status = EXCLUDED.status, trust_entry_id = EXCLUDED.trust_entry_id,
  reference_number = EXCLUDED.reference_number`,
		string(row.ID), row.CreatedAt.UnixMicro(), row.UpdatedAt.UnixMicro(), string(row.CreatedBy),
		string(row.PaymentID), int64(row.AmountCents), row.Reason, row.ReferenceNumber, row.Status,
		nullID(row.TrustEntryID), row.Source)
	return err
}

// syncCorePaymentRefund updates payments.refunded_cents and refund_state on the SQL table,
// upserting the payment row when needed so the refund FK can resolve (CORE-36 writes
// invoice_id once core.invoices holds the parent).
func (s *Service) syncCorePaymentRefund(ctx context.Context, pay Payment) error {
	pg, ok := s.d.Store.(*Postgres)
	if !ok {
		return nil
	}
	return upsertCorePayment(ctx, audit.Conn(ctx, pg.pool), pay)
}

func nullID(id domain.ID) any {
	if id.IsZero() {
		return nil
	}
	return string(id)
}
