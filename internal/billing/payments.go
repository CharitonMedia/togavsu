package billing

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// PaymentInput records a payment. Status defaults to completed.
type PaymentInput struct {
	FeeType                string
	IsProBono              bool
	ContactID              domain.ID
	MatterID               domain.ID
	AmountCents            domain.Cents
	Destination            string
	TrustAccountID         domain.ID
	Method                 string
	ReferenceNumber        string
	Status                 string
	InvoiceID              domain.ID
	Source                 string
	ReceivedOn             string
	ReceivedOnSet          bool `json:",omitempty"`
	Imported               bool `json:",omitempty"`
	DefaultReceivedOn      bool `json:",omitempty"`
	ReplenishmentRequestID domain.ID
}

// PaymentFilter narrows a payment list.
type PaymentFilter struct {
	MatterID  domain.ID
	InvoiceID domain.ID
	FromDate  string
	ToDate    string
	Status    string
}

var methods = map[string]bool{"cash": true, "check": true, "card": true, "ach": true, MethodInternal: true, "other": true}

// ErrTrustUnavailable is returned when a trust operation runs with no trust service wired.
var ErrTrustUnavailable = domain.Conflict("the trust service is not available")

func (s *Service) payment(ctx context.Context, id domain.ID) (Payment, error) {
	var row Payment
	if err := s.d.Store.Get(ctx, kindPayment, string(id), &row); err != nil {
		if errors.Is(err, ErrNotFound) {
			return Payment{}, domain.NotFound("payment")
		}
		return Payment{}, err
	}
	return row, nil
}

// Payment returns one payment the caller may read.
func (s *Service) Payment(ctx context.Context, p domain.Principal, id domain.ID) (Payment, error) {
	row, err := s.payment(ctx, id)
	if err != nil {
		return Payment{}, err
	}
	if err := s.allowPayment(ctx, p, domain.ActionRead, row); err != nil {
		return Payment{}, err
	}
	return row, nil
}

// PaymentEventReadable applies the live payment policy to money event records.
// Refund IDs differ from payment IDs; never treat a missing parent as visible.
// A plan event follows the plan's read; an installment event follows its plan.
func (s *Service) PaymentEventReadable(ctx context.Context, p domain.Principal, ev domain.Event) (bool, error) {
	id := ev.RecordID
	switch ev.RecordType {
	case RecordPlan:
		plan, err := s.loadPlan(ctx, id)
		if err != nil {
			return paymentEventVisibility(err)
		}
		return paymentEventVisibility(s.readPlan(ctx, p, plan))
	case RecordPlanOccurrence:
		planID, err := s.eventOccurrencePlan(ctx, ev)
		if err != nil {
			return paymentEventVisibility(err)
		}
		plan, err := s.loadPlan(ctx, planID)
		if err != nil {
			return paymentEventVisibility(err)
		}
		return paymentEventVisibility(s.readPlan(ctx, p, plan))
	case "payment":
	case "payment_refund":
		row, err := s.refund(ctx, id)
		if err != nil {
			return paymentEventVisibility(err)
		}
		id = row.PaymentID
	case "processor_initialization":
		var row ProcessorInit
		if err := s.d.Store.Get(ctx, kindProcessorInit, string(id), &row); err != nil {
			return paymentEventVisibility(err)
		}
		// Initialization may precede creation of the reserved payment.
		return paymentEventVisibility(s.allowPayment(ctx, p, domain.ActionRead, Payment{Payment: domain.Payment{MatterID: row.MatterID, ContactID: row.ContactID}}))
	default:
		return false, nil
	}
	_, err := s.Payment(ctx, p, id)
	return paymentEventVisibility(err)
}

// Missing records and denied reads are invisible, while unexpected failures remain
// errors so callers can log them without exposing an unreadable money record.
func paymentEventVisibility(err error) (bool, error) {
	var api *domain.APIError
	if errors.Is(err, ErrNotFound) || errors.As(err, &api) && (api.Code == domain.CodeNotFound || api.Code == domain.CodeForbidden) {
		return false, nil
	}
	return err == nil, err
}

// Payments lists payments on matters the caller can see.
func (s *Service) Payments(ctx context.Context, p domain.Principal, f PaymentFilter) ([]Payment, error) {
	if err := s.allow(ctx, p, domain.ResPayment, domain.ActionRead, ""); err != nil {
		return nil, err
	}
	if err := s.checkBillingMatterFilter(ctx, p, f.MatterID); err != nil {
		return nil, err
	}
	rows, _, err := findOf[Payment](ctx, s.d.Store, kindPayment, Where{MatterID: f.MatterID, InvoiceID: f.InvoiceID,
		FromDate: f.FromDate, ToDate: f.ToDate})
	if err != nil {
		return nil, err
	}
	var out []Payment
	for _, r := range rows {
		if !f.MatterID.IsZero() && r.MatterID != f.MatterID || !f.InvoiceID.IsZero() && r.InvoiceID != f.InvoiceID ||
			f.FromDate != "" && r.ReceivedOn < f.FromDate || f.ToDate != "" && r.ReceivedOn > f.ToDate ||
			f.Status != "" && r.Status != f.Status {
			continue
		}
		if s.allowPayment(ctx, p, domain.ActionRead, r) == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

// payerOnMatter refuses a payer who is no party on the matter. A write that saves a payment
// built before it began checks again, under the lock HoldMoney takes: the payer may have
// been taken off the matter meanwhile.
func (s *Service) payerOnMatter(matter, contact domain.ID) error {
	if contact.IsZero() || !s.isParty(matter, contact) {
		return domain.Invalid("contact_id", "The payer must be a party on the matter.")
	}
	return nil
}

func (s *Service) buildPayment(ctx context.Context, p domain.Principal, in PaymentInput) (Payment, error) {
	if strings.EqualFold(strings.TrimSpace(sourceOf(p, in.Source)), BuiltinLawPay) {
		return Payment{}, domain.Invalid("source", "lawpay is reserved for the built-in payment flow")
	}
	if err := viewerless(p); err != nil {
		return Payment{}, err
	}
	if err := amountField("amount_cents", in.AmountCents); err != nil {
		return Payment{}, err
	}
	if !methods[in.Method] {
		return Payment{}, domain.Invalid("method", "must be cash, check, card, ach, internal_transfer, or other")
	}
	if in.Method == MethodInternal {
		return Payment{}, domain.Invalid("method", "internal_transfer is reserved for applying trust")
	}
	if in.Status == "" {
		in.Status = PayCompleted
	}
	switch in.Status {
	case PayPending, PayCompleted, PayFailed:
	default:
		return Payment{}, domain.Invalid("status", "a new payment is pending, completed, or failed")
	}
	if err := s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, in.MatterID); err != nil {
		return Payment{}, err
	}
	if _, err := s.matter(ctx, in.MatterID); err != nil {
		return Payment{}, err
	}
	if err := s.payerOnMatter(in.MatterID, in.ContactID); err != nil {
		return Payment{}, err
	}
	switch in.Destination {
	case DestOperating:
		if !in.TrustAccountID.IsZero() {
			return Payment{}, domain.Invalid("trust_account_id", "an operating payment has no trust account")
		}
	case DestTrust:
		if in.TrustAccountID.IsZero() {
			return Payment{}, domain.Invalid("trust_account_id", "a trust payment names its trust account")
		}
		if !in.InvoiceID.IsZero() {
			return Payment{}, domain.Invalid("invoice_id", "a trust deposit is not applied to an invoice; apply trust from the invoice")
		}
		if err := s.allow(ctx, p, domain.ResTrust, domain.ActionTrustDeposit, in.MatterID); err != nil {
			return Payment{}, err
		}
		if s.d.Trust == nil {
			return Payment{}, ErrTrustUnavailable
		}
	default:
		return Payment{}, domain.Invalid("destination", "must be operating or trust")
	}
	isImport := in.Imported || strings.EqualFold(strings.TrimSpace(in.Source), "importer")
	if (in.ReceivedOn != "" || in.ReceivedOnSet) && in.DefaultReceivedOn {
		return Payment{}, domain.Invalid("received_on", "choose either received_on or default_received_on")
	}
	receivedExplicit := in.ReceivedOn != "" || in.ReceivedOnSet
	if !receivedExplicit {
		if isImport && !in.DefaultReceivedOn {
			return Payment{}, domain.Invalid("received_on", "received_on is required for imported payments unless default_received_on is true")
		}
		in.ReceivedOn = s.today(ctx)
	} else if _, err := parseDate("received_on", in.ReceivedOn); err != nil {
		return Payment{}, err
	}
	meta, err := s.meta(p)
	if err != nil {
		return Payment{}, err
	}
	row := Payment{
		FeeType: in.FeeType, IsProBono: in.IsProBono, TrustAccountID: in.TrustAccountID,
		ReceivedOn: in.ReceivedOn, ReceivedOnExplicit: receivedExplicit, ReplenishmentRequestID: in.ReplenishmentRequestID,
	}
	row.Payment = domain.Payment{
		Meta: meta, ContactID: in.ContactID, MatterID: in.MatterID, AmountCents: in.AmountCents,
		Destination: in.Destination, Method: in.Method, ReferenceNumber: strings.TrimSpace(in.ReferenceNumber),
		Status: in.Status, InvoiceID: in.InvoiceID, Source: sourceOf(p, in.Source),
		RefundState: "none",
	}
	return row, nil
}

// CreatePayment records one payment (an outside payment, a deposit to trust, or a module
// processor payment). A completed operating payment on an invoice reduces its balance; a
// completed trust payment posts one deposit through the trust service.
func (s *Service) CreatePayment(ctx context.Context, p domain.Principal, in PaymentInput) (Payment, error) {
	rows, err := s.createPayments(ctx, p, []PaymentInput{in}, false)
	if err != nil {
		return Payment{}, err
	}
	return rows[0], nil
}

// BulkPayments validates every payment, then writes them in one transaction.
func (s *Service) BulkPayments(ctx context.Context, p domain.Principal, items []PaymentInput) ([]Payment, error) {
	return s.createPayments(ctx, p, items, true)
}

func (s *Service) createPayments(ctx context.Context, p domain.Principal, items []PaymentInput, batch bool) ([]Payment, error) {
	if len(items) == 0 {
		return nil, domain.Invalid("items", "at least one item is required")
	}
	if s.overBulkMax(ctx, len(items)) {
		return nil, domain.Invalid("items", "batch is larger than api.bulk_batch_max")
	}
	batchHistorical := false
	if batch {
		for _, in := range items {
			if in.Imported || in.ReceivedOnSet || in.ReceivedOn != "" || strings.EqualFold(strings.TrimSpace(in.Source), "importer") {
				batchHistorical = true
				break
			}
		}
	}
	rows := make([]Payment, 0, len(items))
	for i, in := range items {
		if batchHistorical {
			in.Imported = true
		}
		row, err := s.buildPayment(ctx, p, in)
		if err != nil {
			return nil, paymentItemErr(batch, i, err)
		}
		rows = append(rows, row)
	}
	// A deposit in a batch takes trust's lock, so the invoices the batch pays are locked
	// first, in one order whatever the order of the items. A payment on its own takes one
	// lock or the other, and applyToInvoice locks its invoice.
	var invoices []domain.ID
	for _, row := range rows {
		if batch && !row.InvoiceID.IsZero() {
			invoices = append(invoices, row.InvoiceID)
		}
	}
	slices.Sort(invoices)
	err := s.write(ctx, p, func(t *txn) error {
		for _, id := range slices.Compact(invoices) {
			if err := s.lockInvoice(t, id); err != nil {
				return err
			}
		}
		for i := range rows {
			err := s.payerOnMatter(rows[i].MatterID, rows[i].ContactID)
			if err == nil {
				err = s.insertPayment(t, &rows[i])
			}
			if err != nil {
				return paymentItemErr(batch, i, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func paymentItemErr(batch bool, i int, err error) error {
	var api *domain.APIError
	if !batch || !errors.As(err, &api) {
		return err
	}
	out := *api
	prefix := "items[" + strconv.Itoa(i) + "]"
	out.Message = prefix + ": " + out.Message
	if out.Field != "" {
		out.Field = prefix + "." + out.Field
	} else {
		out.Field = prefix
	}
	return &out
}

func (s *Service) insertPayment(t *txn, row *Payment) error {
	if !row.InvoiceID.IsZero() {
		inv, err := s.invoice(t.ctx, row.InvoiceID)
		if err != nil || inv.MatterID != row.MatterID {
			return domain.Invalid("invoice_id", "The invoice must be on this matter.")
		}
		if !inv.Open() {
			return domain.Conflict("A payment can go only on a sent invoice with a balance due.")
		}
	}
	if row.Status == PayCompleted {
		if err := s.complete(t, row); err != nil {
			return err
		}
	}
	if err := t.put(kindPayment, row.ID, *row); err != nil {
		return err
	}
	if err := t.created("payment", row.ID, *row, ""); err != nil {
		return err
	}
	if err := t.event("payment.created", "payment", row.ID, row.MatterID, "Payment "+money(row.AmountCents)+" recorded", false); err != nil {
		return err
	}
	if row.Status == PayCompleted {
		return t.event("payment.completed", "payment", row.ID, row.MatterID, "Payment "+money(row.AmountCents)+" completed", false)
	}
	return nil
}

// complete applies a payment that just became completed: it reduces the invoice balance or
// posts the trust deposit. An operating payment may not exceed the balance due. A payment
// completed set aside (txn.aside) posts its trust deposit in the payer's name and applies
// to nothing: no invoice and no replenishment request.
func (s *Service) complete(t *txn, row *Payment) error {
	aside := !t.aside.IsZero() && t.aside == row.ID
	if aside {
		row.InvoiceID, row.ReplenishmentRequestID = "", ""
	}
	if row.Destination == DestTrust {
		effectiveOn := ""
		if row.ReceivedOnExplicit {
			effectiveOn = row.ReceivedOn
		}
		posted, err := s.d.Trust.Post(t.ctx, t.p, TrustPosting{
			EntryType: "deposit", MatterID: row.MatterID, ClientID: row.ContactID, AccountID: row.TrustAccountID,
			AmountCents: row.AmountCents, Method: row.Method, Description: "Payment " + row.ReferenceNumber, PaymentID: row.ID,
			EffectiveOn: effectiveOn, SetAside: aside,
		})
		if err != nil {
			return err
		}
		row.TrustEntryID = t.trusted(posted).EntryID
		if row.Source == BuiltinLawPay && !row.ReplenishmentRequestID.IsZero() {
			// Post holds the trust transaction lock. Re-check under that lock:
			// a concurrent deposit, or this deposit's evergreen check, can close it.
			row.ReplenishmentRequestID, err = s.activePayReplenishment(t.ctx, t.p, row.ReplenishmentRequestID, row.MatterID, row.ContactID)
			if err != nil {
				return err
			}
		}
		if !row.ReplenishmentRequestID.IsZero() {
			sat, err := s.d.Trust.SatisfyReplenishment(t.ctx, t.p, row.ReplenishmentRequestID)
			if err != nil {
				return err
			}
			t.trusted(sat)
		}
		return nil
	}
	if row.InvoiceID.IsZero() {
		return nil
	}
	if err := s.outsideCap(t, row.InvoiceID, row.AmountCents); err != nil {
		return err
	}
	paidOn := ""
	if row.ReceivedOnExplicit && row.ReceivedOn != "" && row.ReceivedOn != s.today(t.ctx) {
		paidOn = row.ReceivedOn
	}
	return s.applyToInvoiceOn(t, row.InvoiceID, row.AmountCents, paidOn)
}

// outsideCap refuses an outside payment that would settle a flat matter's fee: that fee is
// collected from trust through the trust service's flat-fee record (Apply flat fee, or Apply
// trust on the invoice), so trust's page cannot take it a second time. The payment may cover
// the invoice's other lines.
func (s *Service) outsideCap(t *txn, id domain.ID, amount domain.Cents) error {
	inv, owed, room, err := s.outsideRoom(t, id, amount)
	if err != nil || !positive(int64(owed)) {
		return err
	}
	return domain.Invalid("amount_cents", "the flat fee "+money(owed)+" on invoice "+inv.Number+
		" is collected from trust (Apply flat fee or Apply trust); an outside payment may cover only the other "+money(room))
}

// outsideRoom is outsideCap's check. owed is zero when amount fits; otherwise owed is the
// flat fee trust collects and room is what an outside payment may still cover.
func (s *Service) outsideRoom(t *txn, id domain.ID, amount domain.Cents) (Invoice, domain.Cents, domain.Cents, error) {
	inv, err := s.invoice(t.ctx, id)
	if err != nil {
		return Invoice{}, noCents, noCents, err
	}
	if inv, err = s.syncInvoiceFee(t, inv); err != nil {
		return Invoice{}, noCents, noCents, err
	}
	ok, err := s.trustSettled(t.ctx, inv)
	if err != nil || !ok {
		return inv, noCents, noCents, err
	}
	owed, err := s.feeOwed(t.ctx, inv)
	if err != nil || !positive(int64(owed)) {
		return inv, noCents, noCents, err
	}
	room := inv.BalanceDueCents - owed
	if amount <= room {
		return inv, noCents, noCents, nil
	}
	return inv, owed, max(room, noCents), nil
}

// applyToInvoice adds amount (negative for a reversal) to the invoice's amount paid. It
// reads the invoice under its row lock, so the balance it checks and saves is the one every
// core process sees.
func (s *Service) applyToInvoice(t *txn, id domain.ID, amount domain.Cents) error {
	return s.applyToInvoiceOn(t, id, amount, "")
}

func (s *Service) applyToInvoiceOn(t *txn, id domain.ID, amount domain.Cents, receivedOn string) error {
	inv, err := s.lockedInvoice(t, id)
	if err != nil {
		return err
	}
	if positive(int64(amount)) && amount > inv.BalanceDueCents {
		t.overBalance = true
		return domain.Invalid("amount_cents", "The amount is more than the balance due, "+money(inv.BalanceDueCents)+".")
	}
	before := inv
	if inv.AmountPaidCents, err = sum(inv.AmountPaidCents, amount); err != nil {
		return domain.Invalid("amount_cents", "The amount is too large.")
	}
	if err := recompute(&inv); err != nil {
		return err
	}
	var paidAt int64
	if !positive(int64(inv.BalanceDueCents)) && inv.Status != StatusPaid {
		if !isZero(t.paidAt) {
			paidAt = t.paidAt
		} else if receivedOn != "" {
			latest := receivedOn
			if existing, _, lerr := findOf[Payment](t.ctx, s.d.Store, kindPayment, Where{InvoiceID: id}); lerr == nil {
				for _, p := range existing {
					if p.InvoiceID == id && p.Status == PayCompleted && !p.ReceivedOnUnknown && p.ReceivedOn > latest {
						latest = p.ReceivedOn
					}
				}
			}
			if ts, err := parseImportTime("received_on", latest); err == nil {
				paidAt = ts
			}
		}
	}
	s.settleAt(&inv, paidAt)
	if err := t.putInvoice(inv); err != nil {
		return err
	}
	if err := t.diff("invoice", id, before, inv, ""); err != nil {
		return err
	}
	if inv.Status == StatusPaid && before.Status != StatusPaid {
		return t.event("invoice.paid", "invoice", id, inv.MatterID, "Invoice "+inv.Number+" paid", true)
	}
	return nil
}

// UpdatePaymentStatus moves a pending payment to completed or failed. The same status writes
// nothing. Completed, failed and reversed payments do not move here.
func (s *Service) UpdatePaymentStatus(ctx context.Context, p domain.Principal, id domain.ID, status string) (Payment, error) {
	if err := statusUpdateAllowed(p, status); err != nil {
		return Payment{}, err
	}
	var out Payment
	err := s.write(ctx, p, func(t *txn) error {
		var err error
		out, _, err = s.updatePaymentStatusIn(t, p, id, status)
		return err
	})
	return out, err
}

// statusUpdateAllowed checks a status update's status and caller before any read.
func statusUpdateAllowed(p domain.Principal, status string) error {
	if status != PayPending && status != PayCompleted && status != PayFailed {
		return domain.Invalid("status", "must be pending, completed, or failed")
	}
	return viewerless(p)
}

// updatePaymentStatusIn is UpdatePaymentStatus inside t. changed reports whether the
// status moved; a repeat of the current status changes nothing.
func (s *Service) updatePaymentStatusIn(t *txn, p domain.Principal, id domain.ID, status string) (Payment, bool, error) {
	var out Payment
	changed := false
	err := func() error {
		row, err := s.payment(t.ctx, id)
		if err != nil {
			return err
		}
		if err := s.allowPayment(t.ctx, p, domain.ActionWrite, row); err != nil {
			return err
		}
		out = row
		if row.Source == BuiltinLawPay {
			return domain.Forbidden("LawPay payment status is maintained by its payment flow and webhook")
		}
		if row.Status == status {
			return nil
		}
		if row.Status != PayPending {
			return domain.Conflict("a " + row.Status + " payment cannot change status; reverse it instead")
		}
		if row.Destination == DestTrust && status == PayCompleted {
			if err := s.allow(t.ctx, p, domain.ResTrust, domain.ActionTrustDeposit, row.MatterID); err != nil {
				return err
			}
			if s.d.Trust == nil {
				return ErrTrustUnavailable
			}
		}
		before := row
		row.Status = status
		row.UpdatedAt = s.now()
		if status == PayCompleted {
			// A payment completed set aside is applied to no invoice (complete).
			if !row.InvoiceID.IsZero() && t.aside != id {
				inv, err := s.invoice(t.ctx, row.InvoiceID)
				if err != nil {
					return err
				}
				if !inv.Open() {
					return domain.Conflict("This invoice no longer has a balance due.")
				}
			}
			if err := s.complete(t, &row); err != nil {
				return err
			}
		}
		if err := t.put(kindPayment, id, row); err != nil {
			return err
		}
		out, changed = row, true
		if err := t.diff("payment", id, before, row, ""); err != nil {
			return err
		}
		action := "payment.updated"
		if status == PayCompleted {
			action = "payment.completed"
		}
		return t.event(action, "payment", id, row.MatterID, "Payment "+status, false)
	}()
	return out, changed, err
}

// ReversePayment reverses a completed payment. The payment row keeps its amount; its status
// becomes reversed, the invoice balance returns, and a trust-linked payment gets exactly one
// reversal entry from the trust service. A payment made from trust isn't reversed while a
// refund on it is completed or pending (notRefunded).
func (s *Service) ReversePayment(ctx context.Context, p domain.Principal, id domain.ID, reason string) (Payment, error) {
	return s.ReversePaymentOn(ctx, p, id, reason, "")
}

// ReversePaymentOn is ReversePayment with an optional historical effective date (YYYY-MM-DD)
// forwarded to the trust reversal when the payment is trust-linked.
func (s *Service) ReversePaymentOn(ctx context.Context, p domain.Principal, id domain.ID, reason, effectiveOn string) (Payment, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return Payment{}, domain.Invalid("reason", "Type a reason.")
	}
	effectiveOn = strings.TrimSpace(effectiveOn)
	if effectiveOn != "" {
		if _, err := parseDate("effective_on", effectiveOn); err != nil {
			return Payment{}, err
		}
	}
	var out Payment
	err := s.write(ctx, p, func(t *txn) error {
		row, err := s.payment(t.ctx, id)
		if err != nil {
			return err
		}
		if err := s.allowPayment(t.ctx, p, domain.ActionApproveInvoice, row); err != nil {
			return err
		}
		if row.Source == BuiltinLawPay {
			return domain.Forbidden("Handle LawPay refunds in the LawPay console")
		}
		if !row.InvoiceID.IsZero() {
			// The invoice is locked before trust is, as in every billing write that takes
			// both. The payment is read again under the lock: a refund or reversal on another
			// core may have committed while this one waited.
			if err := s.lockInvoice(t, row.InvoiceID); err != nil {
				return err
			}
			if row, err = s.payment(t.ctx, id); err != nil {
				return err
			}
		}
		if !row.TrustEntryID.IsZero() {
			if err := s.allow(t.ctx, p, domain.ResTrust, domain.ActionTrustWithdraw, row.MatterID); err != nil {
				return err
			}
			if s.d.Trust == nil {
				return ErrTrustUnavailable
			}
		}
		if row.Status != PayCompleted {
			return domain.Conflict("only a completed payment can be reversed")
		}
		if row.TrustSynced {
			if err := s.notRefunded(t.ctx, row); err != nil {
				return err
			}
			return domain.Conflict("this payment records a flat fee applied on the trust page; reverse that application on the trust page")
		}
		before := row
		var reversal domain.ID
		if !row.TrustEntryID.IsZero() && !row.MatterFee {
			// The entry may already be reversed on the trust side, from before that was
			// refused. Then only billing's half is left: it takes that reversal, and no second
			// one posts.
			if reversal, err = s.d.Trust.Reversal(t.ctx, row.MatterID, row.TrustEntryID); err != nil {
				return err
			}
		}
		if !reversal.IsZero() {
			// The money is already back in trust, so a completed refund stops nothing here.
			row.ReversalEntry = reversal
		} else if !row.TrustEntryID.IsZero() {
			if err := s.notRefunded(t.ctx, row); err != nil {
				return err
			}
			var posted TrustPosted
			if r, ok := s.d.Trust.(datedTrustReverser); ok && effectiveOn != "" {
				posted, err = r.ReverseOn(t.ctx, p, row.TrustEntryID, reason, effectiveOn)
			} else {
				posted, err = s.d.Trust.Reverse(t.ctx, p, row.TrustEntryID, reason)
			}
			if err != nil {
				return err
			}
			row.ReversalEntry = t.trusted(posted).EntryID
		}
		if !row.InvoiceID.IsZero() {
			if unrefunded := row.AmountCents - row.RefundedCents; positive(int64(unrefunded)) {
				if err := s.applyToInvoice(t, row.InvoiceID, -unrefunded); err != nil {
					return err
				}
			}
		} else if err := s.unapplyPlanPayment(t, row, row.RefundedCents, row.AmountCents-row.RefundedCents); err != nil {
			// An operating plan payment gives back what refunds haven't already.
			return err
		}
		now := s.now()
		row.Status, row.ReversedAt, row.ReverseReason, row.UpdatedAt = PayReversed, &now, reason, now
		if err := t.put(kindPayment, id, row); err != nil {
			return err
		}
		out = row
		if err := t.diff("payment", id, before, row, reason); err != nil {
			return err
		}
		return t.event("payment.reversed", "payment", id, row.MatterID, "Payment "+money(row.AmountCents)+" reversed", false)
	})
	return out, err
}

// ApplyTrustResult is one Apply trust posting: the primary payment (the fee payment when
// the amount settled a flat fee), every payment the amount wrote, and the cents applied.
type ApplyTrustResult struct {
	Payment      Payment
	Payments     []Payment
	AppliedCents domain.Cents
	Posted       TrustPosted
}

// ApplyTrust moves an explicit amount from a client's trust funds to operating and applies it
// to an open invoice: one trust transfer entry and one internal-transfer payment, together.
// On a flat matter's fee invoice the amount settles the unpaid fee first, through the trust
// service's ApplyFlatFee, so trust's own Apply flat fee sees it and refuses a second apply;
// any rest is a second transfer and payment for the invoice's other lines. The fee payment
// is returned when there is one.
func (s *Service) ApplyTrust(ctx context.Context, p domain.Principal, invoiceID, client, account domain.ID, amount domain.Cents) (Payment, TrustPosted, error) {
	return s.applyTrustOn(ctx, p, invoiceID, client, account, amount, "", "", "", nil, nil)
}

// ApplyTrustResultOn is ApplyTrustOn with every payment the amount wrote.
func (s *Service) ApplyTrustResultOn(ctx context.Context, p domain.Principal, invoiceID, client, account domain.ID, amount domain.Cents, effectiveOn, paidAt string) (ApplyTrustResult, error) {
	effectiveOn = strings.TrimSpace(effectiveOn)
	if effectiveOn != "" {
		if _, err := parseDate("effective_on", effectiveOn); err != nil {
			return ApplyTrustResult{}, err
		}
	}
	paidAt = strings.TrimSpace(paidAt)
	if paidAt != "" {
		if _, err := parseImportTime("paid_at", paidAt); err != nil {
			return ApplyTrustResult{}, err
		}
	}
	return s.applyTrustResult(ctx, p, invoiceID, client, account, amount, effectiveOn, paidAt, "", nil, nil)
}

// ApplyTrustOn is ApplyTrust with an optional historical effective date (YYYY-MM-DD)
// preserved on both the trust transfer entry and the matching invoice payment, and an
// optional historical invoice paid_at (YYYY-MM-DD or RFC3339) preserved when applying
// trust settles the invoice.
func (s *Service) ApplyTrustOn(ctx context.Context, p domain.Principal, invoiceID, client, account domain.ID, amount domain.Cents, effectiveOn, paidAt string) (Payment, TrustPosted, error) {
	effectiveOn = strings.TrimSpace(effectiveOn)
	if effectiveOn != "" {
		if _, err := parseDate("effective_on", effectiveOn); err != nil {
			return Payment{}, TrustPosted{}, err
		}
	}
	paidAt = strings.TrimSpace(paidAt)
	if paidAt != "" {
		if _, err := parseImportTime("paid_at", paidAt); err != nil {
			return Payment{}, TrustPosted{}, err
		}
	}
	return s.applyTrustOn(ctx, p, invoiceID, client, account, amount, effectiveOn, paidAt, "", nil, nil)
}

// trustFit decides, in the applying transaction, how much to apply from the invoice as that
// transaction reads it (after its flat fee is brought in line). Zero applies nothing.
type trustFit func(t *txn, inv Invoice) (domain.Cents, error)

// applyTrust is ApplyTrust with the transfer's description, when the system applies trust
// for a reason of its own (autopay), and a step that joins the same transaction. With fit
// set, the amount is fit's, not amount: an invoice paid down since the caller read it gets
// a smaller application, and one with nothing left due gets none; after still runs then,
// with a zero Payment, so the caller's step commits in the same transaction.
func (s *Service) applyTrust(ctx context.Context, p domain.Principal, invoiceID, client, account domain.ID, amount domain.Cents, desc string, fit trustFit, after func(t *txn, applied Payment) error) (Payment, TrustPosted, error) {
	return s.applyTrustOn(ctx, p, invoiceID, client, account, amount, "", "", desc, fit, after)
}

func (s *Service) applyTrustOn(ctx context.Context, p domain.Principal, invoiceID, client, account domain.ID, amount domain.Cents, effectiveOn, paidAtRaw, desc string, fit trustFit, after func(t *txn, applied Payment) error) (Payment, TrustPosted, error) {
	res, err := s.applyTrustResult(ctx, p, invoiceID, client, account, amount, effectiveOn, paidAtRaw, desc, fit, after)
	return res.Payment, res.Posted, err
}

func (s *Service) applyTrustResult(ctx context.Context, p domain.Principal, invoiceID, client, account domain.ID, amount domain.Cents, effectiveOn, paidAtRaw, desc string, fit trustFit, after func(t *txn, applied Payment) error) (ApplyTrustResult, error) {
	if err := amountField("amount_cents", amount); err != nil {
		return ApplyTrustResult{}, err
	}
	if account.IsZero() {
		return ApplyTrustResult{}, domain.Invalid("trust_account_id", "Pick a trust account.")
	}
	var paidMicro int64
	if paidAtRaw != "" {
		var err error
		if paidMicro, err = parseImportTime("paid_at", paidAtRaw); err != nil {
			return ApplyTrustResult{}, err
		}
	}
	var out Payment
	var posted TrustPosted
	var pays []Payment
	overBalance := false
	err := s.write(ctx, p, func(t *txn) error {
		defer func() { overBalance = t.overBalance }()
		t.stamp = s.now()
		if err := t.beginApplyTrustClaim(); err != nil {
			return err
		}
		// The row lock holds the invoice from this read to the commit, so fit sizes the
		// application from a balance no other core can change before it is applied.
		inv, err := s.lockedInvoice(t, invoiceID)
		if err != nil {
			return err
		}
		if err := s.allow(t.ctx, p, domain.ResTrust, domain.ActionTrustWithdraw, inv.MatterID); err != nil {
			return err
		}
		if s.d.Trust == nil {
			return ErrTrustUnavailable
		}
		if fit == nil {
			if !inv.Open() {
				return domain.Conflict("Trust can be applied only to a sent invoice with a balance due.")
			}
			if amount > inv.BalanceDueCents {
				return domain.Invalid("amount_cents", "The amount is more than the balance due, "+money(inv.BalanceDueCents)+".")
			}
		}
		if !s.isClient(inv.MatterID, client) {
			return domain.Invalid("client_id", "Pick a client on this matter.")
		}
		if fit == nil || inv.Open() {
			if inv, err = s.syncInvoiceFee(t, inv); err != nil {
				return err
			}
		}
		if fit != nil {
			if amount, err = fit(t, inv); err != nil {
				return err
			}
			if !positive(int64(amount)) {
				if after != nil {
					return after(t, Payment{})
				}
				return nil
			}
		}
		if !inv.Open() {
			return domain.Conflict("Invoice " + inv.Number + " has no balance due. Its flat fee was applied on the matter's trust page.")
		}
		if amount > inv.BalanceDueCents {
			return domain.Invalid("amount_cents", "The amount is more than the balance due, "+money(inv.BalanceDueCents)+".")
		}
		if !isZero(paidMicro) {
			if amount < inv.BalanceDueCents {
				return domain.Invalid("paid_at", "paid_at is only allowed when applying trust settles the invoice")
			}
			if !isZero(inv.SentAt) && !inv.SentAtUnknown && importTimeBeforeMicro(paidAtRaw, paidMicro, inv.SentAt) {
				return domain.Invalid("paid_at", "paid_at cannot be before sent_at")
			}
			t.paidAt = paidMicro
		}
		rest := amount
		if ok, err := s.trustSettled(t.ctx, inv); err != nil {
			return err
		} else if ok {
			owed, err := s.feeOwed(t.ctx, inv)
			if err != nil {
				return err
			}
			if fee := min(amount, owed); positive(int64(fee)) {
				if out, posted, err = s.applyFlatFee(t, inv, client, account, fee, "Flat fee applied to invoice "+inv.Number, effectiveOn); err != nil {
					return err
				}
				pays = append(pays, out)
				rest -= fee
			}
		}
		if positive(int64(rest)) {
			if desc == "" {
				desc = "Applied to invoice " + inv.Number
			}
			other, otherPosted, err := s.transfer(t, inv, client, account, rest, desc, false, effectiveOn)
			if err != nil {
				return err
			}
			pays = append(pays, other)
			if out.ID.IsZero() {
				out, posted = other, otherPosted
			}
		}
		if after != nil {
			if err := after(t, out); err != nil {
				return err
			}
		}
		applied := noCents
		for _, pay := range pays {
			applied += pay.AmountCents
		}
		return t.finishApplyTrustClaim(s.applyTrustView(t.ctx, ApplyTrustResult{Payment: out, Payments: pays, AppliedCents: applied, Posted: posted}))
	})
	if err != nil && fit != nil && overBalance {
		err = &staleFit{err: err}
	}
	applied := noCents
	for _, pay := range pays {
		applied += pay.AmountCents
	}
	return ApplyTrustResult{Payment: out, Payments: pays, AppliedCents: applied, Posted: posted}, err
}

// staleFit is applyTrust's error when fit sized the application and applyToInvoice then
// found it larger than the balance due: the balance moved after fit read it. The invoice
// row lock keeps that from happening on Postgres; if it does anyway, the caller sizes the
// application again on its next try instead of treating it as a refusal.
type staleFit struct{ err error }

func (e *staleFit) Error() string { return e.err.Error() }
func (e *staleFit) Unwrap() error { return e.err }

// transfer posts the trust transfer to operating and records the matching payment on inv.
// matterFee marks the payment as Apply flat fee's transfer for the matter's own fee.
func (s *Service) transfer(t *txn, inv Invoice, client, account domain.ID, amount domain.Cents, desc string, matterFee bool, effectiveOn string) (Payment, TrustPosted, error) {
	// The invoice is locked before trust is, as in every billing write that posts to trust.
	if err := s.lockInvoice(t, inv.ID); err != nil {
		return Payment{}, TrustPosted{}, err
	}
	meta, err := t.stampedMeta()
	if err != nil {
		return Payment{}, TrustPosted{}, err
	}
	posted, err := s.d.Trust.Post(t.ctx, t.p, TrustPosting{
		EntryType: "transfer_to_operating", MatterID: inv.MatterID, ClientID: client, AccountID: account,
		AmountCents: amount, Method: MethodInternal, Description: desc, InvoiceID: inv.ID, PaymentID: meta.ID,
		EffectiveOn: effectiveOn,
	})
	if err != nil {
		return Payment{}, TrustPosted{}, err
	}
	return s.transferred(t, meta, inv, client, account, amount, desc, matterFee, effectiveOn, posted)
}

// transferred records the operating payment on inv for a trust transfer that just posted.
func (s *Service) transferred(t *txn, meta domain.Meta, inv Invoice, client, account domain.ID, amount domain.Cents, desc string, matterFee bool, effectiveOn string, posted TrustPosted) (Payment, TrustPosted, error) {
	t.trusted(posted)
	receivedOn := effectiveOn
	if receivedOn == "" {
		receivedOn = s.today(t.ctx)
	}
	row := Payment{TrustAccountID: account, ReceivedOn: receivedOn, MatterFee: matterFee}
	row.Payment = domain.Payment{
		Meta: meta, ContactID: client, MatterID: inv.MatterID, AmountCents: amount, Destination: DestOperating,
		Method: MethodInternal, ReferenceNumber: "trust", Status: PayCompleted, InvoiceID: inv.ID,
		TrustEntryID: posted.EntryID, Source: sourceOf(t.p, ""),
	}
	if err := s.applyToInvoiceOn(t, inv.ID, amount, effectiveOn); err != nil {
		return Payment{}, TrustPosted{}, err
	}
	if err := t.put(kindPayment, row.ID, row); err != nil {
		return Payment{}, TrustPosted{}, err
	}
	if err := t.created("payment", row.ID, row, desc); err != nil {
		return Payment{}, TrustPosted{}, err
	}
	if err := t.event("payment.completed", "payment", row.ID, inv.MatterID, desc, false); err != nil {
		return Payment{}, TrustPosted{}, err
	}
	return row, posted, nil
}

// RequestReplenishment asks the trust service for a replenishment linked to the invoice.
// The amount is explicit; the server does not substitute the balance.
func (s *Service) RequestReplenishment(ctx context.Context, p domain.Principal, invoiceID, client domain.ID, amount domain.Cents, message string) (any, error) {
	if err := amountField("amount_requested_cents", amount); err != nil {
		return nil, err
	}
	var out any
	err := s.write(ctx, p, func(t *txn) error {
		inv, err := s.writable(t, invoiceID, domain.ActionWrite)
		if err != nil {
			return err
		}
		if s.d.Trust == nil {
			return ErrTrustUnavailable
		}
		if inv.Status == StatusVoid || inv.Status == StatusDraft {
			return domain.Conflict("A replenishment request can link only to a sent invoice.")
		}
		if !s.isClient(inv.MatterID, client) {
			return domain.Invalid("client_id", "Pick a client on this matter.")
		}
		posted, err := s.d.Trust.RequestReplenishment(t.ctx, p, ReplenishmentInput{
			MatterID: inv.MatterID, ClientID: client, AmountCents: amount, InvoiceID: inv.ID, Message: message,
		})
		if err != nil {
			return err
		}
		out = t.trusted(posted).Result
		t.audit("invoice", inv.ID, "replenishment_requested", "", money(amount), message)
		return nil
	})
	return out, err
}

// viewerless refuses a module token with no viewer: payments:write alone records nothing.
// A processor presents its grant (CreateProcessorPayment); any other module call carries
// a viewer's context token.
func viewerless(p domain.Principal) error {
	if p.Source == domain.SourceModule && p.UserID.IsZero() {
		return domain.Forbidden("a module writes a payment with a processor authorization or a viewer")
	}
	return nil
}

// allowPayment keeps a contact-only receipt payment within the caller's scope of the
// contact's matters once that contact is attached to a matter. Existing matter-bound
// payments continue to use only their own matter's policy.
func (s *Service) allowPayment(ctx context.Context, p domain.Principal, act domain.Action, row Payment) error {
	if err := s.allow(ctx, p, domain.ResPayment, act, row.MatterID); err != nil {
		return err
	}
	if !row.MatterID.IsZero() {
		return nil
	}
	parties := s.d.Practice.Parties("", row.ContactID)
	if len(parties) == 0 {
		return nil
	}
	for _, party := range parties {
		if s.allow(ctx, p, domain.ResPayment, act, party.MatterID) == nil {
			return nil
		}
	}
	return domain.NotFound("payment")
}
