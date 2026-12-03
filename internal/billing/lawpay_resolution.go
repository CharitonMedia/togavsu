package billing

import (
	"context"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

func (s *Service) lawPayException(ctx context.Context, p domain.Principal, id domain.ID, kind string) (LawPayException, error) {
	if !p.HasRole(domain.RoleAdmin) && !p.HasRole(domain.RoleAttorney) {
		return LawPayException{}, domain.Forbidden("only admins and attorneys reconcile payments")
	}
	var e LawPayException
	if err := s.d.Store.Get(ctx, kindLawPayException, string(id), &e); err != nil || kind != "" && e.Kind != kind {
		return e, domain.NotFound("payment_exception")
	}
	if err := s.lawPayRead(ctx, p, e.MatterID); err != nil {
		return e, err
	}
	return e, nil
}

// RecordUnknownLawPay uses a fresh provider read, never an amount from the webhook
// or browser, and records it through the same core payment/trust transaction.
func (s *Service) RecordUnknownLawPay(ctx context.Context, p domain.Principal, exception, matter, contact domain.ID) (PayIntent, error) {
	e, err := s.lawPayException(ctx, p, exception, "unknown_transaction")
	if err != nil {
		return PayIntent{}, err
	}
	if err := s.payAccess(ctx, p, matter, contact); err != nil {
		return PayIntent{}, err
	}
	if _, err := s.matter(ctx, matter); err != nil {
		return PayIntent{}, err
	}
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return PayIntent{}, err
	}
	callCtx, cancel := st.callContext(ctx)
	tx, err := s.gateway(st).Transaction(callCtx, e.TransactionID)
	cancel()
	if err != nil {
		return PayIntent{}, domain.Conflict("LawPay could not verify this transaction.")
	}
	ctx = context.WithoutCancel(ctx)
	dest := ""
	switch tx.AccountID {
	case st.operating:
		dest = DestOperating
	case st.trust:
		dest = DestTrust
	default:
		return PayIntent{}, domain.Conflict("The transaction account matches neither configured LawPay account.")
	}
	if strings.EqualFold(tx.Type, "REFUND") || (adapters.Map(tx, false) != adapters.OutcomeCompleted && adapters.Map(tx, false) != adapters.OutcomePending) {
		return PayIntent{}, domain.Conflict("This transaction is not a successful charge.")
	}
	if dest == DestTrust {
		if err := s.lawPayTrust(ctx, st); err != nil {
			return PayIntent{}, err
		}
	}
	in := ProcessorInput{ProcessorModuleID: BuiltinLawPay, MatterID: matter, ContactID: contact, AmountCents: domain.Cents(tx.AmountCents), Destination: dest}
	if dest == DestTrust {
		in.TrustAccountID = st.trustID
	}
	var c PayIntent
	err = s.write(ctx, p, func(t *txn) error {
		if err := s.lockPay(t.ctx, domain.ID("transaction:"+tx.ID)); err != nil {
			return err
		}
		cs, err := listOf[PayIntent](t.ctx, s.d.Store, kindLawPayIntent)
		if err != nil {
			return err
		}
		for _, existing := range cs {
			if existing.TransactionID == tx.ID || tx.Reference == string(existing.ID) {
				if existing.Processor != BuiltinLawPay || existing.TransactionID != "" && existing.TransactionID != tx.ID && !interruptedLawPay(existing.State) {
					return domain.Conflict("The transaction does not match the original LawPay payment.")
				}
				if existing.MatterID != matter || existing.ContactID != contact {
					return domain.Conflict("The transaction already belongs to a different payment.")
				}
				c = existing
				return nil
			}
		}
		init, err := s.initializeProcessorPayment(t, in, true)
		if err != nil {
			return err
		}
		meta, err := s.meta(p)
		if err != nil {
			return err
		}
		c = PayIntent{payMeta: payMetaOf(meta), Processor: BuiltinLawPay, MatterID: matter, ContactID: contact, AmountCents: in.AmountCents, Destination: dest, TrustAccountID: in.TrustAccountID, InitializationID: init.ID, PaymentID: init.PaymentID, Method: adapters.Method(tx.MethodType), TransactionID: tx.ID, Status: tx.Status, State: "charged_unrecorded", ExpiresAt: init.ExpiresAt}
		return t.put(kindLawPayIntent, c.ID, c)
	})
	if err != nil {
		return c, err
	}
	if interruptedLawPay(c.State) || c.State == "released" {
		if err := s.recoverLawPayCharge(ctx, p, st, c, tx); err != nil {
			return c, err
		}
		c, err = s.payIntent(ctx, c.ID)
		if err != nil {
			return c, err
		}
	}
	c, err = s.recordLawPay(ctx, c)
	if err != nil {
		return c, err
	}
	if c.State == "recorded_completed" || c.State == "recorded_pending" {
		err = s.ResolveLawPayException(ctx, p, e.ID, "Recorded the verified LawPay charge as a core payment.")
	}
	return c, err
}

// PostExternalLawPayRefund records a refund already made in the provider dashboard.
// Pending reservations and remaining cents are still checked by the core.
func (s *Service) PostExternalLawPayRefund(ctx context.Context, p domain.Principal, id domain.ID) (Refund, error) {
	e, err := s.lawPayException(ctx, p, id, "external_refund")
	if err != nil {
		return Refund{}, err
	}
	c, err := s.PayIntent(ctx, p, e.IntentID)
	if err != nil {
		return Refund{}, err
	}
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return Refund{}, err
	}
	callCtx, cancel := st.callContext(ctx)
	tx, err := s.gateway(st).Transaction(callCtx, e.TransactionID)
	cancel()
	if err != nil {
		return Refund{}, domain.Conflict("LawPay could not verify this refund.")
	}
	if !strings.EqualFold(tx.Type, "REFUND") || tx.ChargeID != c.TransactionID || tx.AccountID != st.account(c.Destination) || adapters.Map(tx, false) != adapters.OutcomeRefundDone {
		return Refund{}, domain.Conflict("LawPay did not confirm a refund on this payment.")
	}
	ctx = context.WithoutCancel(ctx)
	var ref Refund
	var r lawPayRefund
	err = s.write(ctx, p, func(t *txn) error {
		if err := s.lockPay(t.ctx, c.PaymentID); err != nil {
			return err
		}
		rs, err := listOf[lawPayRefund](t.ctx, s.d.Store, kindLawPayRefund)
		if err != nil {
			return err
		}
		for _, existing := range rs {
			if existing.TransactionID == tx.ID {
				r = existing
				return nil
			}
		}
		ref, err = s.reservePaymentRefund(t, c.PaymentID, RefundInput{AmountCents: domain.Cents(tx.AmountCents), ReferenceNumber: tx.ID}, "Verified LawPay dashboard refund", RefundPending)
		if err != nil {
			return err
		}
		r = lawPayRefund{ID: ref.ID, PaymentID: c.PaymentID, MatterID: c.MatterID, Actor: p.UserID, ChargeID: c.TransactionID, Destination: c.Destination, TransactionID: tx.ID, AmountCents: domain.Cents(tx.AmountCents), State: "processor_done"}
		return t.put(kindLawPayRefund, r.ID, r)
	})
	if err != nil {
		return ref, err
	}
	if err := s.finishLawPayRefund(ctx, r); err != nil {
		return ref, err
	}
	if err := s.ResolveLawPayException(ctx, p, e.ID, "Posted the verified dashboard refund."); err != nil {
		return ref, err
	}
	return s.refund(ctx, r.ID)
}

type matterPaymentOptions struct {
	MatterID domain.ID `json:"matter_id"`
	Enabled  bool      `json:"trust_deposits_enabled"`
}

func (s *Service) SetClientDeposits(ctx context.Context, p domain.Principal, matter domain.ID, enabled bool) error {
	if err := s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, matter); err != nil {
		return err
	}
	if _, err := s.matter(ctx, matter); err != nil {
		return err
	}
	return s.write(ctx, p, func(t *txn) error {
		row := matterPaymentOptions{MatterID: matter, Enabled: enabled}
		if err := t.put("matter_payment_options", matter, row); err != nil {
			return err
		}
		return t.event("payment.options_updated", "matter", matter, matter, "Client deposit availability changed", false)
	})
}

// NoGoPaymentDecision carries only the identifiers needed for a refund proposal.
// Conflict reasons remain in the practice service's attorney-only records.
type NoGoPaymentDecision struct{ ID, MatterID domain.ID }

func (s *Service) sweepNoGoPayments(ctx context.Context) error {
	if s.lawpay.NoGoDecisions == nil {
		return nil
	}
	decisions, err := s.lawpay.NoGoDecisions(ctx)
	if err != nil {
		return err
	}
	for _, d := range decisions {
		var seen map[string]any
		if s.d.Store.Get(ctx, "lawpay_nogo", string(d.ID), &seen) == nil {
			continue
		}
		pays, err := s.Payments(ctx, domain.SystemPrincipal(), PaymentFilter{MatterID: d.MatterID, Status: PayCompleted})
		if err != nil {
			return err
		}
		var latest Payment
		for _, p := range pays {
			if latest.ID.IsZero() || latest.CreatedAt.Before(p.CreatedAt) {
				latest = p
			}
		}
		if latest.ID.IsZero() {
			continue
		}
		if latest.Source == BuiltinLawPay && latest.Method == "card" && latest.RefundedCents < latest.AmountCents {
			cs, err := listOf[PayIntent](ctx, s.d.Store, kindLawPayIntent)
			if err != nil {
				return err
			}
			for _, c := range cs {
				if c.PaymentID == latest.ID {
					if err := s.openLawPayException(ctx, c, "refund_proposed", latest.ReferenceNumber); err != nil {
						return err
					}
					break
				}
			}
		} else if latest.Source != BuiltinLawPay {
			if err := s.openLawPayException(ctx, PayIntent{MatterID: d.MatterID}, "manual_refund_needed", string(latest.ID)); err != nil {
				return err
			}
		}
		if err := s.write(ctx, domain.SystemPrincipal(), func(t *txn) error { return t.put("lawpay_nogo", d.ID, map[string]any{"matter_id": d.MatterID}) }); err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) IssueProposedLawPayRefund(ctx context.Context, p domain.Principal, id domain.ID) (Refund, error) {
	e, err := s.lawPayException(ctx, p, id, "refund_proposed")
	if err != nil {
		return Refund{}, err
	}
	c, err := s.PayIntent(ctx, p, e.IntentID)
	if err != nil {
		return Refund{}, err
	}
	if e.Status != "open" {
		return Refund{}, domain.Conflict("This refund proposal is already resolved.")
	}
	pay, err := s.Payment(ctx, p, c.PaymentID)
	if err != nil {
		return Refund{}, err
	}
	ref, err := s.RefundLawPay(ctx, p, pay.ID, RefundInput{AmountCents: pay.AmountCents - pay.RefundedCents, Reason: "Attorney approved conflict no-go refund"})
	if err != nil {
		return ref, err
	}
	err = s.ResolveLawPayException(context.WithoutCancel(ctx), p, e.ID, "Issued the proposed LawPay refund.")
	return ref, err
}
