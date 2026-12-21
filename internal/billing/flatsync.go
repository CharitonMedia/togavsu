package billing

import (
	"context"
	"log"
	"maps"
	"sort"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// A flat matter's fee is settled in one place: the trust service's flat-fee record
// (trust_flat_fee_applications), which trust's own Apply flat fee and billing's trust
// settlements both write. Billing's fee invoice follows that record:
//   - billing settles the fee portion of a fee invoice only through Trust.ApplyFlatFee
//     (Apply flat fee and the fee portion of Apply trust), never through a generic trust
//     transfer or an outside payment, so trust's page refuses a second apply;
//   - an application made on the trust page is credited to the open fee invoice as a
//     trust-synced payment, and a trust-page reversal takes that credit (or billing's own
//     fee payment) back, so the invoice does not stay a receivable for a fee trust already
//     took, and cannot be paid from trust again.
// syncFlatFee runs in every billing write that settles a fee invoice, after a fee invoice
// is sent, on trust's commit events (TrustEvents) and at Resync.

// feePayments returns the completed fee payments on matter: billing's own, which carry a
// trust entry, and trust-synced credits.
func (s *Service) feePayments(ctx context.Context, matter domain.ID) (own, synced []Payment, err error) {
	pays, err := listOf[Payment](ctx, s.d.Store, kindPayment)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range pays {
		if p.MatterID != matter || !p.MatterFee || p.Status != PayCompleted {
			continue
		}
		if p.TrustSynced {
			synced = append(synced, p)
		} else {
			own = append(own, p)
		}
	}
	return own, synced, nil
}

func sumPaid(rows []Payment) (domain.Cents, error) {
	var sum domain.Cents
	var err error
	for _, p := range rows {
		if sum, err = sum.Add(p.AmountCents); err != nil {
			return noCents, err
		}
	}
	return sum, nil
}

// feeOwed is the part of inv's matter-fee line no completed fee payment covers yet.
func (s *Service) feeOwed(ctx context.Context, inv Invoice) (domain.Cents, error) {
	if !inv.HasFlatFee() {
		return noCents, nil
	}
	own, synced, err := s.feePayments(ctx, inv.MatterID)
	if err != nil {
		return noCents, err
	}
	paid := noCents
	for _, p := range append(own, synced...) {
		if p.InvoiceID == inv.ID {
			if paid, err = paid.Add(p.AmountCents); err != nil {
				return noCents, err
			}
		}
	}
	owed := inv.matterFeeCents() - paid
	if !positive(int64(owed)) {
		owed = noCents
	}
	return owed, nil
}

// trustSettled reports whether inv bills the fee of a flat matter whose fee trust's record
// settles.
func (s *Service) trustSettled(ctx context.Context, inv Invoice) (bool, error) {
	if !inv.HasFlatFee() || s.d.Trust == nil {
		return false, nil
	}
	m, err := s.matter(ctx, inv.MatterID)
	if err != nil {
		return false, err
	}
	return m.BillingType == billingFlat, nil
}

// syncFlatFee brings billing's fee payments on a flat matter in line with trust's record.
// It writes nothing when they already agree.
func (s *Service) syncFlatFee(t *txn, m domain.Matter) error {
	if m.BillingType != billingFlat || s.d.Trust == nil {
		return nil
	}
	if ledger, ok := s.d.Trust.(interface {
		activeFlatFeeCredits(context.Context, domain.ID) ([]flatFeeCredit, error)
	}); ok {
		invoice, billed, err := s.flatFeeInvoice(t.ctx, m.ID)
		if err != nil {
			return err
		}
		if billed {
			// Serialize on the invoice before reading credit coverage. A
			// sync that waited must see the preceding sync's payments.
			if err := s.lockInvoice(t, invoice.ID); err != nil {
				return err
			}
		}
		applications, err := ledger.activeFlatFeeCredits(t.ctx, m.ID)
		if err != nil {
			return err
		}
		return s.syncFlatFeeCredits(t, m, applications)
	}
	applied, err := s.d.Trust.FlatFeeCollected(t.ctx, m.ID)
	if err != nil {
		return err
	}
	own, synced, err := s.feePayments(t.ctx, m.ID)
	if err != nil {
		return err
	}
	ownCents, err := sumPaid(own)
	if err != nil {
		return err
	}
	if applied < ownCents {
		// An application billing made was reversed on the trust page.
		live := own[:0:0]
		for _, p := range own {
			rev, err := s.d.Trust.Reversal(t.ctx, m.ID, p.TrustEntryID)
			if err != nil {
				return err
			}
			if rev.IsZero() {
				live = append(live, p)
				continue
			}
			if err := s.unsettle(t, p, rev, "fee application reversed on the trust page"); err != nil {
				return err
			}
		}
		if ownCents, err = sumPaid(live); err != nil {
			return err
		}
	}
	target := applied - ownCents
	if !positive(int64(target)) {
		target = noCents
	}
	have, err := sumPaid(synced)
	if err != nil {
		return err
	}
	if have == target {
		return nil
	}
	if have > target {
		// Newest first; a credit larger than the excess is taken back whole and the rest
		// credited again below.
		sort.SliceStable(synced, func(i, j int) bool { return synced[i].ID > synced[j].ID })
		for _, p := range synced {
			if have <= target {
				break
			}
			if err := s.unsettle(t, p, "", "fee application reversed on the trust page"); err != nil {
				return err
			}
			have -= p.AmountCents
		}
	}
	if have >= target {
		return nil
	}
	clients, err := s.committedClientParties(t.ctx, m.ID)
	if err != nil {
		return err
	}
	credit := flatFeeCredit{Amount: target - have}
	if len(clients) > 0 {
		credit.ClientID = clients[0]
	}
	return s.creditFee(t, m, credit)
}

type flatFeeCredit struct {
	EntryID   domain.ID
	ClientID  domain.ID
	Amount    domain.Cents
	AppliedAt time.Time
}

// syncFlatFeeCredits reconciles by ledger entry, including when a reversal and
// a replacement leave the total collected unchanged.
func (s *Service) syncFlatFeeCredits(t *txn, m domain.Matter, applications []flatFeeCredit) error {
	own, synced, err := s.feePayments(t.ctx, m.ID)
	if err != nil {
		return err
	}
	active := make(map[domain.ID]flatFeeCredit, len(applications))
	for _, application := range applications {
		active[application.EntryID] = application
	}
	covered := make(map[domain.ID]domain.Cents, len(applications))
	var legacy []Payment
	for _, payment := range append(own, synced...) {
		entry := payment.TrustEntryID
		if payment.TrustSynced && entry.IsZero() {
			legacy = append(legacy, payment)
			continue
		}
		application, live := active[entry]
		if live && (!payment.TrustSynced || payment.ContactID == application.ClientID) {
			covered[entry], err = covered[entry].Add(payment.AmountCents)
			if err != nil {
				return err
			}
			if covered[entry] > application.Amount {
				return domain.Conflict("Existing fee payments exceed their trust application. Reconcile the payments before resyncing.")
			}
			continue
		}
		if !live && !entry.IsZero() {
			reversal, err := s.d.Trust.Reversal(t.ctx, m.ID, entry)
			if err != nil {
				return err
			}
			if reversal.IsZero() {
				continue
			}
			if err := s.unsettle(t, payment, reversal, "fee application reversed on the trust page"); err != nil {
				return err
			}
		} else if payment.TrustSynced {
			if positive(int64(payment.RefundedCents)) {
				return domain.Conflict("A refunded fee payment needs manual reconciliation before its trust credit can be rebuilt.")
			}
			// Rebuild older aggregate credits and credits whose payer disagrees with the ledger.
			if err := s.unsettle(t, payment, "", "match flat-fee credit to the trust ledger"); err != nil {
				return err
			}
		}
	}
	linkedCoverage := maps.Clone(covered)
	sort.Slice(legacy, func(i, j int) bool { return legacy[i].ID < legacy[j].ID })
	for _, payment := range legacy {
		if err := s.reconcileLegacyFeeCredit(t, payment, applications, covered, linkedCoverage); err != nil {
			return err
		}
	}
	for _, application := range applications {
		application.Amount -= covered[application.EntryID]
		if positive(int64(application.Amount)) {
			if err := s.creditFee(t, m, application); err != nil {
				return err
			}
		}
	}
	return nil
}

// reconcileLegacyFeeCredit preserves a receipt when active applications still
// cover it. It corrects the payer when all eligible applications agree.
func (s *Service) reconcileLegacyFeeCredit(t *txn, payment Payment, applications []flatFeeCredit, covered, linkedCoverage map[domain.ID]domain.Cents) error {
	remaining := payment.AmountCents
	used := make(map[domain.ID]domain.Cents)
	var first flatFeeCredit
	var candidates int
	var payer domain.ID
	var ambiguousPayer bool
	for _, application := range applications {
		if application.AppliedAt.IsZero() || payment.CreatedAt.IsZero() || application.AppliedAt.After(payment.CreatedAt) ||
			linkedCoverage[application.EntryID] >= application.Amount {
			continue
		}
		candidates++
		if payer.IsZero() {
			payer = application.ClientID
		} else if payer != application.ClientID {
			ambiguousPayer = true
		}
	}
	for _, samePayer := range []bool{true, false} {
		for _, application := range applications {
			if (application.ClientID == payment.ContactID) != samePayer || !positive(int64(remaining)) ||
				application.AppliedAt.IsZero() || payment.CreatedAt.IsZero() || application.AppliedAt.After(payment.CreatedAt) {
				continue
			}
			available := application.Amount - covered[application.EntryID]
			if !positive(int64(available)) {
				continue
			}
			amount := min(available, remaining)
			if len(used) == 0 {
				first = application
			}
			used[application.EntryID] = amount
			remaining -= amount
		}
	}
	if positive(int64(remaining)) {
		if positive(int64(payment.RefundedCents)) {
			return domain.Conflict("A refunded historical fee payment needs manual reconciliation before its trust credits can be rebuilt.")
		}
		return s.unsettle(t, payment, "", "match flat-fee credit to active trust applications")
	}
	for entry, amount := range used {
		covered[entry] += amount
	}
	link := onlyOne(len(used)) && onlyOne(candidates)
	if !link && (ambiguousPayer || payer.IsZero() || payment.ContactID == payer) {
		return nil
	}
	// Preserve the receipt date and invoice state while publishing the correction.
	before := payment
	if link {
		payment.TrustEntryID = first.EntryID
	}
	payment.ContactID = payer
	payment.UpdatedAt = s.now()
	if err := t.put(kindPayment, payment.ID, payment); err != nil {
		return err
	}
	reason := "correct the payer of an existing flat-fee credit"
	if link {
		reason = "link existing flat-fee credit to the trust ledger"
	}
	if err := t.diff("payment", payment.ID, before, payment, reason); err != nil {
		return err
	}
	if err := t.event("payment.updated", "payment", payment.ID, payment.MatterID, reason, false); err != nil {
		return err
	}
	if link {
		linkedCoverage[first.EntryID] += payment.AmountCents
	}
	return nil
}

// unsettle marks a fee payment reversed and returns its amount to the invoice balance.
// The trust entry is already reversed (or the credit never had one of its own).
func (s *Service) unsettle(t *txn, row Payment, reversal domain.ID, reason string) error {
	before := row
	unapplied := row.AmountCents - row.RefundedCents
	if !row.InvoiceID.IsZero() && positive(int64(unapplied)) {
		if err := s.applyToInvoice(t, row.InvoiceID, -unapplied); err != nil {
			return err
		}
	}
	now := s.now()
	row.Status, row.ReversedAt, row.ReverseReason, row.ReversalEntry, row.UpdatedAt = PayReversed, &now, reason, reversal, now
	if err := t.put(kindPayment, row.ID, row); err != nil {
		return err
	}
	if err := t.diff("payment", row.ID, before, row, reason); err != nil {
		return err
	}
	return t.event("payment.reversed", "payment", row.ID, row.MatterID, "Payment "+money(row.AmountCents)+" reversed: "+reason, false)
}

// creditFee credits up to amount of a trust-page fee application to the open fee invoice.
// With no open fee invoice (none yet, a draft, or one already paid) nothing is credited;
// the next sync after the invoice is sent credits it.
func (s *Service) creditFee(t *txn, m domain.Matter, application flatFeeCredit) error {
	inv, billed, err := s.flatFeeInvoice(t.ctx, m.ID)
	if err != nil || !billed {
		return err
	}
	// Read under the invoice's row lock, so the credit is sized from the balance it changes.
	if inv, err = s.lockedInvoice(t, inv.ID); err != nil || !inv.Open() {
		return err
	}
	owed, err := s.feeOwed(t.ctx, inv)
	if err != nil {
		return err
	}
	credit := min(application.Amount, owed, inv.BalanceDueCents)
	if !positive(int64(credit)) {
		return nil
	}
	meta, err := s.meta(t.p)
	if err != nil {
		return err
	}
	desc := "Flat fee applied on the trust page, credited to invoice " + inv.Number
	row := Payment{ReceivedOn: s.today(t.ctx), MatterFee: true, TrustSynced: true}
	row.Payment = domain.Payment{
		Meta: meta, ContactID: application.ClientID, MatterID: m.ID, AmountCents: credit, Destination: DestOperating,
		TrustEntryID: application.EntryID,
		Method:       MethodInternal, ReferenceNumber: "trust flat fee", Status: PayCompleted, InvoiceID: inv.ID,
		Source: sourceOf(t.p, ""),
	}
	if err := s.applyToInvoice(t, inv.ID, credit); err != nil {
		return err
	}
	if err := t.put(kindPayment, row.ID, row); err != nil {
		return err
	}
	if err := t.created("payment", row.ID, row, desc); err != nil {
		return err
	}
	return t.event("payment.completed", "payment", row.ID, m.ID, desc, false)
}

// syncInvoiceFee syncs the matter of inv when it bills a flat matter's fee, and returns
// the invoice as it stands after.
func (s *Service) syncInvoiceFee(t *txn, inv Invoice) (Invoice, error) {
	ok, err := s.trustSettled(t.ctx, inv)
	if err != nil || !ok {
		return inv, err
	}
	m, err := s.matter(t.ctx, inv.MatterID)
	if err != nil {
		return Invoice{}, err
	}
	if err := s.syncFlatFee(t, m); err != nil {
		return Invoice{}, err
	}
	return s.invoice(t.ctx, inv.ID)
}

// SyncFlatFee brings a flat matter's fee invoice in line with trust's flat-fee record. Other
// matters are left alone. It runs as the system: it records what trust already did.
func (s *Service) SyncFlatFee(ctx context.Context, matter domain.ID) error {
	if s.d.Trust == nil {
		return nil
	}
	m, err := s.matter(ctx, matter)
	if err != nil || m.BillingType != billingFlat {
		return err
	}
	return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		m, err := s.matter(t.ctx, matter)
		if err != nil {
			return err
		}
		return s.syncFlatFee(t, m)
	})
}

// syncAfter runs SyncFlatFee after a write that may have opened a fee invoice. The write
// already committed; a failed sync is logged and retried by the next sync.
func (s *Service) syncAfter(ctx context.Context, matter domain.ID) {
	if err := s.SyncFlatFee(context.WithoutCancel(ctx), matter); err != nil {
		log.Printf("billing: flat fee sync for matter %s: %v", matter, err)
	}
}
