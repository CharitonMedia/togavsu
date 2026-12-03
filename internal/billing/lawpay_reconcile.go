package billing

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

type LawPayException struct {
	payMeta
	MatterID      domain.ID `json:"matter_id,omitempty"`
	IntentID      domain.ID `json:"intent_id,omitempty"`
	Kind          string    `json:"kind"`
	TransactionID string    `json:"transaction_id"`
	Status        string    `json:"status"`
	Note          string    `json:"resolution_note,omitempty"`
	Alerted       bool      `json:"alerted"`
}

func (s *Service) openLawPayException(ctx context.Context, c PayIntent, kind, txID string) error {
	ctx = context.WithoutCancel(ctx)
	return s.write(ctx, domain.Principal{Source: domain.SourceSystem}, func(t *txn) error {
		key := domain.ID(kind + ":" + string(c.ID) + ":" + txID)
		if err := s.lockPay(t.ctx, key); err != nil {
			return err
		}
		old, err := listOf[LawPayException](t.ctx, s.d.Store, kindLawPayException)
		if err != nil {
			return err
		}
		for _, e := range old {
			if e.Kind == kind && e.IntentID == c.ID && e.TransactionID == txID {
				return nil
			}
		}
		meta, err := s.meta(t.p)
		if err != nil {
			return err
		}
		key = meta.ID
		e := LawPayException{payMeta: payMetaOf(meta), MatterID: c.MatterID, IntentID: c.ID, Kind: kind, TransactionID: txID, Status: "open"}
		if err := t.put(kindLawPayException, key, e); err != nil {
			return err
		}
		if err := t.created(kindLawPayException, key, e, ""); err != nil {
			return err
		}
		return s.queueLawPayAlert(t, e)
	})
}

// queueLawPayAlert commits the exception, its notification and pending email together.
// No delivery is allowed in Alert: the core's outbox worker sends after commit.
func (s *Service) queueLawPayAlert(t *txn, e LawPayException) error {
	if e.Alerted || e.Status != "open" || s.lawpay.Alert == nil {
		return nil
	}
	if err := s.lawpay.Alert(t.ctx, e); err != nil {
		return err
	}
	e.Alerted = true
	return t.put(kindLawPayException, e.ID, e)
}

func (s *Service) LawPayExceptions(ctx context.Context, p domain.Principal) ([]LawPayException, error) {
	if !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) {
		return nil, domain.Forbidden("only admins and attorneys read payment exceptions")
	}
	rows, err := listOf[LawPayException](ctx, s.d.Store, kindLawPayException)
	if err != nil {
		return nil, err
	}
	out := []LawPayException{}
	for _, e := range rows {
		if e.MatterID.IsZero() {
			if p.HasRole(domain.RoleAdmin) {
				out = append(out, e)
			}
			continue
		}
		if err := s.readBilling(ctx, p, e.MatterID); err == nil {
			out = append(out, e)
		}
	}
	return out, nil
}
func (s *Service) ResolveLawPayException(ctx context.Context, p domain.Principal, id domain.ID, note string) error {
	if !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) {
		return domain.Forbidden("only admins and attorneys resolve payment exceptions")
	}
	if strings.TrimSpace(note) == "" {
		return domain.Invalid("note", "is required")
	}
	return s.write(ctx, p, func(t *txn) error {
		e, err := s.lawPayException(t.ctx, p, id, "")
		if err != nil {
			return err
		}
		if !e.IntentID.IsZero() {
			if c, err := s.payIntent(t.ctx, e.IntentID); err == nil && interruptedLawPay(c.State) {
				return domain.Conflict("Choose release or settle for this interrupted charge.")
			}
		}

		before := e
		e.Status = "resolved"
		e.Note = strings.TrimSpace(note)
		e.UpdatedAt = s.now()
		if err := t.put(kindLawPayException, id, e); err != nil {
			return err
		}
		if err := t.diff(kindLawPayException, id, before, e, ""); err != nil {
			return err
		}
		return t.event("payment.exception_resolved", kindLawPayException, id, e.MatterID, "Payment exception resolved", false)
	})
}
func (s *Service) reconcileLawPay(ctx context.Context, st lawPaySettings, tx adapters.Transaction) error {
	ctx = context.WithoutCancel(ctx)
	cs, err := listOf[PayIntent](ctx, s.d.Store, kindLawPayIntent)
	if err != nil {
		return err
	}
	// Refunds are considered before charges, even when a payload carries a charge id.
	if strings.EqualFold(tx.Type, "REFUND") {
		rs, err := listOf[lawPayRefund](ctx, s.d.Store, kindLawPayRefund)
		if err != nil {
			return err
		}
		for _, r := range rs {
			if r.TransactionID == tx.ID {
				if r.State == "posted" {
					return nil
				}
				if err := s.reconcileLawPayRefund(ctx, st, r, tx); err != nil {
					return err
				}
				if err := s.d.Store.Get(ctx, kindLawPayRefund, string(r.ID), &r); err != nil {
					return err
				}
				if r.State == "processor_done" {
					return s.finishLawPayRefund(ctx, r)
				}
				return nil
			}
		}
		for _, c := range cs {
			if c.TransactionID == tx.ChargeID {
				return s.openLawPayException(ctx, c, "external_refund", tx.ID)
			}
		}
		return s.openLawPayException(ctx, PayIntent{}, "unknown_transaction", tx.ID)
	}
	for _, c := range cs {
		if c.Processor == BuiltinLawPay && (c.TransactionID == tx.ID || tx.Reference == string(c.ID)) {
			if interruptedLawPay(c.State) || c.State == "released" {
				if err := s.verifyLawPayCharge(ctx, st, c, tx); err != nil {
					return s.openLawPayException(ctx, c, "charge_mismatch", tx.ID)
				}
				return s.recoverLawPayCharge(ctx, domain.SystemPrincipal(), st, c, tx)
			}

			if c.TransactionID != tx.ID || !strings.EqualFold(tx.Type, "CHARGE") {
				return s.openLawPayException(ctx, c, "charge_mismatch", tx.ID)
			}
			if tx.AccountID != st.account(c.Destination) {
				return s.openLawPayException(ctx, c, "account_mismatch", tx.ID)
			}
			if tx.AmountCents != int64(c.AmountCents) {
				return s.openLawPayException(ctx, c, "amount_mismatch", tx.ID)
			}
			if c.State == "charged_unrecorded" {
				_, err := s.recordLawPay(ctx, c)
				return err
			}
			if c.State == "recorded_pending" {
				outcome := adapters.Map(tx, true)
				status := ""
				if outcome == adapters.OutcomeCompleted {
					status = PayCompleted
				}
				if outcome == adapters.OutcomeFailed {
					status = PayFailed
				}
				if status == "" {
					return nil
				}
				return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
					if err := s.lockPay(t.ctx, c.ID); err != nil {
						return err
					}
					current, err := s.payIntent(t.ctx, c.ID)
					if err != nil {
						return err
					}
					if current.State != "recorded_pending" {
						return nil
					}
					if _, err := s.updatePaymentStatus(t, c.PaymentID, status); err != nil {
						return err
					}
					current.State = "recorded_" + status
					current.Status = tx.Status
					return t.put(kindLawPayIntent, current.ID, current)
				})
			}
			if c.State == "recorded_completed" {
				if adapters.Map(tx, false) != adapters.OutcomeCompleted {
					return s.openLawPayException(ctx, c, "charge_mismatch", tx.ID)
				}
				pay, err := s.payment(ctx, c.PaymentID)
				if err != nil || pay.AmountCents != c.AmountCents || pay.ReferenceNumber != tx.ID || pay.Destination != c.Destination || pay.Status != PayCompleted || pay.ContactID != c.ContactID || pay.MatterID != c.MatterID || pay.InvoiceID != c.CoreInvoiceID {
					return s.openLawPayException(ctx, c, "core_mismatch", tx.ID)
				}
				return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
					if err := s.lockPay(t.ctx, c.ID); err != nil {
						return err
					}
					current, err := s.payIntent(t.ctx, c.ID)
					if err != nil {
						return err
					}
					now := s.now()
					current.CompletedVerifiedAt = &now
					return t.put(kindLawPayIntent, c.ID, current)
				})
			}
			return nil
		}
	}
	return s.openLawPayException(ctx, PayIntent{}, "unknown_transaction", tx.ID)
}

// reconcileLawPayRefund accepts only a live, fully bound refund transaction.
func (s *Service) reconcileLawPayRefund(ctx context.Context, st lawPaySettings, r lawPayRefund, tx adapters.Transaction) error {
	ctx = context.WithoutCancel(ctx)
	if tx.ID != r.TransactionID || !strings.EqualFold(tx.Type, "REFUND") || tx.AccountID != st.account(r.Destination) || tx.ChargeID != r.ChargeID || tx.AmountCents != int64(r.AmountCents) {
		return s.openLawPayException(ctx, PayIntent{payMeta: payMeta{ID: r.ID}, MatterID: r.MatterID}, "amount_mismatch", r.TransactionID)
	}
	switch {
	case adapters.Map(tx, false) == adapters.OutcomeRefundDone:
		r.State = "processor_done"
		return s.saveLawPayRefund(ctx, r)
	case strings.EqualFold(tx.Status, "FAILED") || strings.EqualFold(tx.Status, "DECLINED") || strings.EqualFold(tx.Status, "VOIDED"):
		return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
			if err := s.lockPay(t.ctx, r.PaymentID); err != nil {
				return err
			}
			if err := s.d.Store.Get(t.ctx, kindLawPayRefund, string(r.ID), &r); err != nil {
				return err
			}
			if r.State == "posted" || r.State == "failed" || r.State == "processor_done" {
				return nil
			}
			if _, err := s.updatePaymentRefund(t, r.PaymentID, r.ID, RefundFailed); err != nil {
				return err
			}
			r.State = "failed"
			return t.put(kindLawPayRefund, r.ID, r)
		})
	}
	return nil
}

// SweepLawPay retries only core writes, never an uncertain external charge or refund.
// The intent/payment/refund ids are stable across retries and process restarts.
func (s *Service) SweepLawPay(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return nil
	}
	var failures []error
	collect := func(err error) {
		if err != nil {
			failures = append(failures, err)
		}
	}
	rows, err := listOf[PayIntent](ctx, s.d.Store, kindLawPayIntent)
	collect(err)
	for _, c := range rows {
		if c.Processor != BuiltinLawPay {
			continue
		}
		if err := s.sweepLawPayIntent(ctx, st, c); err != nil {
			collect(s.lawPaySweepFailure(ctx, c, false, err))
		}
	}
	rs, err := listOf[lawPayRefund](ctx, s.d.Store, kindLawPayRefund)
	collect(err)
	for _, r := range rs {
		if err := s.sweepLawPayRefund(ctx, st, r); err != nil {
			c := PayIntent{payMeta: payMeta{ID: r.ID}, MatterID: r.MatterID, TransactionID: r.TransactionID}
			collect(s.lawPaySweepFailure(ctx, c, true, err))
		}
	}
	collect(s.sweepNoGoPayments(ctx))
	es, err := listOf[LawPayException](ctx, s.d.Store, kindLawPayException)
	collect(err)
	for _, e := range es {
		if e.Alerted || e.Status != "open" {
			continue
		}
		// Also queue alerts for exceptions created before durable alerting shipped.
		err := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
			if err := s.lockPay(t.ctx, e.ID); err != nil {
				return err
			}
			if err := s.d.Store.Get(t.ctx, kindLawPayException, string(e.ID), &e); err != nil {
				return err
			}
			return s.queueLawPayAlert(t, e)
		})
		collect(err)
	}
	if s.lawpay.DeliverAlerts != nil {
		collect(s.lawpay.DeliverAlerts(ctx))
	}
	collect(s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		return t.event("payment.reconciliation_completed", "payment_reconciliation", "", "", "Payment reconciliation completed", false)
	}))
	return errors.Join(failures...)
}

func (s *Service) sweepLawPayIntent(ctx context.Context, st lawPaySettings, c PayIntent) error {
	switch c.State {
	case "charging", "uncertain", "verification_failed":
		return s.sweepInterruptedLawPay(ctx, st, c)
	case "charged_unrecorded":
		next, err := s.recordLawPay(ctx, c)
		if err != nil {
			return err
		}
		if next.State == "charged_unrecorded" {
			// recordLawPay already counted the failed core write. Surface it once
			// without hiding the payer's charged-but-unrecorded response.
			log.Printf("billing: LawPay recording failed for row %s", c.ID)
			if err := s.openLawPayException(ctx, next, "charged_unrecorded", c.TransactionID); err != nil {
				return err
			}
		}
	case "recorded_pending":
		if c.CreatedAt.Before(s.now().Add(-time.Duration(s.settingInt(ctx, "lawpay.pending_check_days")) * lawPayDay)) {
			if err := s.openLawPayException(ctx, c, "pending_ach_stale", c.TransactionID); err != nil {
				return err
			}
		}
		fallthrough
	case "recorded_completed":
		if c.State == "recorded_completed" && c.CompletedVerifiedAt != nil {
			return nil
		}
		callCtx, cancel := st.callContext(ctx)
		tx, err := s.gateway(st).Transaction(callCtx, c.TransactionID)
		cancel()
		if err != nil {
			return nil // An unavailable provider read leaves settlement unconfirmed for a later sweep.
		}
		if err := s.reconcileLawPay(ctx, st, tx); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) sweepLawPayRefund(ctx context.Context, st lawPaySettings, r lawPayRefund) error {
	if r.State == "refunding" || r.State == "uncertain" || r.State == "unverified" {
		var tx adapters.Transaction
		var readErr error
		if r.TransactionID != "" {
			callCtx, cancel := st.callContext(ctx)
			tx, readErr = s.gateway(st).Transaction(callCtx, r.TransactionID)
			cancel()
		}
		if r.TransactionID != "" && readErr == nil {
			if err := s.reconcileLawPayRefund(ctx, st, r, tx); err != nil {
				return err
			}
			if err := s.d.Store.Get(ctx, kindLawPayRefund, string(r.ID), &r); err != nil {
				return err
			}
		}
		if r.State == "refunding" || r.State == "uncertain" || r.State == "unverified" {
			ref, err := s.refund(ctx, r.ID)
			if err != nil {
				return err
			}
			window := time.Duration(s.settingInt(ctx, "lawpay.retry_limit")) * time.Duration(s.settingInt(ctx, "lawpay.reconcile_interval_minutes")) * lawPayMinute
			if !s.now().Before(ref.CreatedAt.Add(window)) {
				if err := s.openLawPayException(ctx, PayIntent{payMeta: payMeta{ID: r.ID}, MatterID: r.MatterID}, "refund_unconfirmed", r.TransactionID); err != nil {
					return err
				}
			}
		}
	}
	if r.State == "processor_done" {
		return s.finishLawPayRefund(ctx, r)
	}

	return nil
}

// Keep failed rows retryable, counting each failed sweep against the current row.
// The exception key remains stable even after resolution, so retries never spam.
func (s *Service) lawPaySweepFailure(ctx context.Context, c PayIntent, refund bool, cause error) error {
	ctx = context.WithoutCancel(ctx)
	kind := "reconciliation_failed"
	err := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		if refund {
			var r lawPayRefund
			if err := s.d.Store.Get(t.ctx, kindLawPayRefund, string(c.ID), &r); err != nil {
				return err
			}
			if err := s.lockPay(t.ctx, r.PaymentID); err != nil {
				return err
			}
			if err := s.d.Store.Get(t.ctx, kindLawPayRefund, string(c.ID), &r); err != nil {
				return err
			}
			r.Attempts++
			return t.put(kindLawPayRefund, r.ID, r)
		}
		if err := s.lockPay(t.ctx, c.ID); err != nil {
			return err
		}
		current, err := s.payIntent(t.ctx, c.ID)
		if err != nil {
			return err
		}
		current.Attempts++
		return t.put(kindLawPayIntent, c.ID, current)
	})
	if refund {
		kind = "refund_unposted"
	}
	alertErr := s.openLawPayException(ctx, c, kind, c.TransactionID)
	// Do not log provider bodies, credentials or other untrusted error values.
	log.Printf("billing: LawPay reconciliation failed for row %s (%s)", c.ID, kind)
	return errors.Join(cause, err, alertErr)
}

type lawPayRefund struct {
	ID            domain.ID    `json:"id"`
	PaymentID     domain.ID    `json:"payment_id"`
	MatterID      domain.ID    `json:"matter_id"`
	Actor         domain.ID    `json:"actor"`
	ChargeID      string       `json:"charge_id"`
	Destination   string       `json:"destination"`
	TransactionID string       `json:"transaction_id"`
	AmountCents   domain.Cents `json:"amount_cents"`
	State         string       `json:"state"`
	Attempts      int          `json:"attempts"`
	RequestKey    string       `json:"request_key,omitempty"`
	RequestHash   string       `json:"request_hash,omitempty"`
}

func (s *Service) saveLawPayRefund(ctx context.Context, r lawPayRefund) error {
	ctx = context.WithoutCancel(ctx)
	return s.write(ctx, domain.Principal{Source: domain.SourceSystem}, func(t *txn) error {
		if err := s.lockPay(t.ctx, r.PaymentID); err != nil {
			return err
		}
		var current lawPayRefund
		if err := s.d.Store.Get(t.ctx, kindLawPayRefund, string(r.ID), &current); err != nil {
			return err
		}
		if current.State == "posted" || current.State == "failed" {
			return nil
		}
		if current.State == "processor_done" && r.State != "posted" && r.State != "processor_done" {
			return nil
		}
		return t.put(kindLawPayRefund, r.ID, r)
	})
}
func (s *Service) RefundLawPay(ctx context.Context, p domain.Principal, payment domain.ID, in RefundInput) (Refund, error) {
	pay, err := s.Payment(ctx, p, payment)
	if err != nil {
		return Refund{}, err
	}
	if pay.Source != BuiltinLawPay {
		return Refund{}, domain.Conflict("Refund this payment through the processor that took it.")
	}

	rows, err := listOf[PayIntent](ctx, s.d.Store, kindLawPayIntent)
	if err != nil {
		return Refund{}, err
	}
	bound := false
	for _, c := range rows {
		if c.Processor == BuiltinLawPay && c.PaymentID == pay.ID && c.TransactionID == pay.ReferenceNumber && c.AmountCents == pay.AmountCents && c.MatterID == pay.MatterID && c.ContactID == pay.ContactID {
			bound = true
			break
		}
	}
	if !bound {
		return Refund{}, domain.Conflict("This payment has no verified built-in processor transaction.")
	}
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return Refund{}, err
	}
	// CreatePaymentRefund checks roles, walls, pending reservations and remaining cents
	// before any external call. It never sends a module grant for the built-in source.
	in.Status = RefundPending
	ref, claimed, err := s.createPaymentRefundClaim(ctx, p, payment, in)
	if err != nil {
		return ref, err
	}
	bg := context.WithoutCancel(ctx)
	var r lawPayRefund
	if err := s.d.Store.Get(bg, kindLawPayRefund, string(ref.ID), &r); err != nil {
		return ref, err
	}
	if !claimed {
		// A durable reservation, rather than the HTTP success cache, owns this
		// operation. A retry may finish core writes, but never sends money again.
		if err := s.sweepLawPayRefund(bg, st, r); err != nil {
			return ref, err
		}
		ref, err = s.refund(bg, ref.ID)
		if err == nil && ref.Status == RefundPending {
			err = domain.Conflict("LawPay has not confirmed this refund. Reconcile before retrying.")
		}
		return ref, err
	}
	callCtx, cancel := st.callContext(bg)
	tx, err := s.gateway(st).Refund(callCtx, pay.ReferenceNumber, int64(in.AmountCents))
	cancel()
	r.TransactionID = tx.ID
	if err != nil {
		if adapters.Declined(err) {
			e := s.write(bg, domain.SystemPrincipal(), func(t *txn) error {
				_, err := s.updatePaymentRefund(t, payment, ref.ID, RefundFailed)
				return err
			})
			if e != nil {
				return ref, e
			}
			r.State = "failed"
		} else {
			r.State = "uncertain"
		}
		if e := s.saveLawPayRefund(bg, r); e != nil {
			return ref, e
		}
		return ref, domain.Conflict("LawPay did not confirm the refund. Check the processor before trying again.")
	}
	r.State = "unverified"
	if err := s.saveLawPayRefund(bg, r); err != nil {
		return ref, err
	}
	if tx.ID == "" || !strings.EqualFold(tx.Type, "REFUND") || tx.AccountID != st.account(pay.Destination) || tx.ChargeID != pay.ReferenceNumber || tx.AmountCents != int64(in.AmountCents) || adapters.Map(tx, false) != adapters.OutcomeRefundDone {
		return ref, domain.Conflict("LawPay returned an unexpected refund. Reconcile before retrying.")
	}
	r.State = "processor_done"
	if err := s.saveLawPayRefund(bg, r); err != nil {
		return ref, err
	}
	if err := s.finishLawPayRefund(bg, r); err != nil {
		return ref, err
	}
	return s.refund(bg, ref.ID)
}
func (s *Service) finishLawPayRefund(ctx context.Context, r lawPayRefund) error {
	ctx = context.WithoutCancel(ctx)
	// The refund was authorized before the processor call; verified settlement is
	// a system write, independent of the original author's current roles or wall.
	return s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		if err := s.lockPay(t.ctx, r.PaymentID); err != nil {
			return err
		}
		if err := s.d.Store.Get(t.ctx, kindLawPayRefund, string(r.ID), &r); err != nil {
			return err
		}
		if r.State == "posted" {
			return nil
		}
		if r.State != "processor_done" {
			return domain.Conflict("LawPay has not verified this refund")
		}
		ref, err := s.updatePaymentRefund(t, r.PaymentID, r.ID, RefundCompleted)
		if err != nil {
			return err
		}
		ref.ReferenceNumber = r.TransactionID
		if err := s.upsertCoreRefund(t.ctx, ref); err != nil {
			return err
		}
		if err := t.put(kindRefund, ref.ID, ref); err != nil {
			return err
		}
		r.State = "posted"
		return t.put(kindLawPayRefund, r.ID, r)
	})
}

func (s *Service) RunLawPay(ctx context.Context) {
	for {
		if err := s.SweepLawPay(ctx); err != nil {
			log.Print("billing: LawPay sweep completed with reconciliation errors")
		}
		t := time.NewTimer(time.Duration(s.settingInt(ctx, "lawpay.reconcile_interval_minutes")) * lawPayMinute)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}

func (s *Service) ReopenOnlinePayment(ctx context.Context, p domain.Principal, id domain.ID) error {
	inv, err := s.Invoice(ctx, p, id)
	if err != nil {
		return err
	}
	if inv.MatterID.IsZero() {
		if err := s.lawPayRead(ctx, p, inv.MatterID); err != nil {
			return err
		}
	}
	if err := s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, inv.MatterID); err != nil {
		return err
	}
	return s.write(ctx, p, func(t *txn) error {
		if err := s.lockPay(t.ctx, id); err != nil {
			return err
		}
		rows, err := listOf[PayIntent](t.ctx, s.d.Store, kindLawPayIntent)
		if err != nil {
			return err
		}
		for _, c := range rows {
			var err error
			c, err = s.projectPayIntent(t.ctx, c)
			if err != nil {
				return err
			}
			if c.InvoiceID == id && c.Destination == DestTrust && c.State == "recorded_completed" {
				if err := s.lockPay(t.ctx, c.ID); err != nil {
					return err
				}
				c, err = s.payIntent(t.ctx, c.ID)
				if err != nil {
					return err
				}
				before := c
				c.OnlineReopened = true
				c.UpdatedAt = s.now()
				if err := t.diff(kindLawPayIntent, c.ID, before, c, "Online payment reopened after trust funding"); err != nil {
					return err
				}
				if err := t.put(kindLawPayIntent, c.ID, c); err != nil {
					return err
				}
			}
		}
		return t.event("payment.online_reopened", "invoice", id, inv.MatterID, fmt.Sprint("Online payment reopened"), false)
	})
}

// LawPayReconciliation is the staff read shared by the screen, API and MCP.
type LawPayReconciliation struct {
	Charges []PayIntent    `json:"charges"`
	Refunds []lawPayRefund `json:"refunds"`
}

func (s *Service) LawPayTransactions(ctx context.Context, p domain.Principal) (LawPayReconciliation, error) {
	out := LawPayReconciliation{Charges: []PayIntent{}, Refunds: []lawPayRefund{}}
	if err := s.readBilling(ctx, p, ""); err != nil {
		return out, err
	}
	cs, err := listOf[PayIntent](ctx, s.d.Store, kindLawPayIntent)
	if err != nil {
		return out, err
	}
	for _, c := range cs {
		if c.Processor == BuiltinLawPay && c.State != "intent" && s.lawPayRead(ctx, p, c.MatterID) == nil {
			if c.State == "recorded_completed" && c.Destination == DestTrust && s.d.Trust != nil {
				pay, err := s.Payment(ctx, p, c.PaymentID)
				if err != nil {
					return out, err
				}
				balances, err := s.d.Trust.Balances(ctx, c.MatterID)
				if err != nil {
					return out, err
				}
				var total domain.Cents
				for _, b := range balances {
					if b.ClientID == c.ContactID && b.AccountID == c.TrustAccountID {
						total += b.BalanceCents
					}
				}
				after := total - (pay.AmountCents - pay.RefundedCents)
				if negative(int64(after)) {
					c.RefundWarning = fmt.Sprintf("This leaves the client at %s in trust. It will post and raise a trust flag.", money(after))
				}
			}
			out.Charges = append(out.Charges, c)
		}
	}
	rs, err := listOf[lawPayRefund](ctx, s.d.Store, kindLawPayRefund)
	if err != nil {
		return out, err
	}
	for _, r := range rs {
		if s.lawPayRead(ctx, p, r.MatterID) == nil {
			r.RequestKey, r.RequestHash = "", ""
			out.Refunds = append(out.Refunds, r)
		}
	}
	return out, nil
}
