package billing

import (
	"context"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

func interruptedLawPay(state string) bool {
	return state == "charging" || state == "uncertain" || state == "verification_failed"
}

// The processor reference identifies the durable authorization, including its
// contact and invoice. Never reconstruct either from webhook or staff input.
func (s *Service) verifyLawPayCharge(ctx context.Context, st lawPaySettings, c PayIntent, tx adapters.Transaction) error {
	if c.Processor != BuiltinLawPay || tx.ID == "" || !strings.EqualFold(tx.Type, "CHARGE") ||
		tx.AccountID != st.account(c.Destination) || tx.AmountCents != int64(c.AmountCents) ||
		(tx.Reference != string(c.ID) && (c.TransactionID == "" || tx.ID != c.TransactionID)) ||
		(tx.Reference != "" && tx.Reference != string(c.ID)) {
		return domain.Conflict("LawPay did not verify a charge for this payment intent.")
	}
	var init ProcessorInit
	if err := s.d.Store.Get(ctx, kindProcessorInit, string(c.InitializationID), &init); err != nil {
		return err
	}
	if init.ProcessorModuleID != BuiltinLawPay || init.PaymentID != c.PaymentID || init.ContactID != c.ContactID ||
		init.MatterID != c.MatterID || init.InvoiceID != c.CoreInvoiceID || init.AmountCents != c.AmountCents ||
		init.Destination != c.Destination || init.TrustAccountID != c.TrustAccountID || init.ReplenishmentRequestID != c.ReplenishmentID {
		return domain.Conflict("The charge does not match its original payment authorization.")
	}
	return nil
}

func (s *Service) recoverLawPayCharge(ctx context.Context, p domain.Principal, st lawPaySettings, c PayIntent, tx adapters.Transaction) error {
	ctx = context.WithoutCancel(ctx)
	err := s.write(ctx, p, func(t *txn) error {
		if err := s.lockPay(t.ctx, c.ID); err != nil {
			return err
		}
		var err error
		c, err = s.payIntent(t.ctx, c.ID)
		if err != nil {
			return err
		}
		if err := s.verifyLawPayCharge(t.ctx, st, c, tx); err != nil {
			return err
		}
		if !interruptedLawPay(c.State) && c.State != "released" {
			if c.TransactionID != tx.ID || (c.State != "charged_unrecorded" && c.State != "recorded_completed" && c.State != "recorded_pending") {
				return domain.Conflict("This intent cannot be settled against that transaction.")
			}
			return nil
		}
		before := c
		switch adapters.Map(tx, false) {
		case adapters.OutcomeCompleted, adapters.OutcomePending:
			c.State = "charged_unrecorded"
		case adapters.OutcomeDeclined, adapters.OutcomeFailed:
			c.State = "released"
		default:
			return domain.Conflict("LawPay has not confirmed the charge outcome.")
		}
		c.TransactionID, c.Status, c.Method = tx.ID, tx.Status, adapters.Method(tx.MethodType)
		c.UpdatedAt = s.now()
		if err := t.put(kindLawPayIntent, c.ID, c); err != nil {
			return err
		}
		return t.diff(kindLawPayIntent, c.ID, before, c, "Verified LawPay charge recovery")
	})
	if err != nil {
		return err
	}
	if c.State == "charged_unrecorded" {
		next, err := s.recordLawPay(ctx, c)
		if err != nil {
			return err
		}
		if next.State == "charged_unrecorded" {
			return domain.Conflict("The verified charge is awaiting core recording.")
		}
	}
	return nil
}

func (s *Service) releaseLawPayIntent(ctx context.Context, p domain.Principal, c PayIntent, note string) error {
	return s.write(ctx, p, func(t *txn) error {
		if err := s.lockPay(t.ctx, c.ID); err != nil {
			return err
		}
		var err error
		c, err = s.payIntent(t.ctx, c.ID)
		if err != nil {
			return err
		}
		if c.State == "released" {
			return nil
		}
		if c.Processor != BuiltinLawPay || !interruptedLawPay(c.State) {
			return domain.Conflict("Only an interrupted charge can be released.")
		}
		before := c
		c.State, c.Code, c.Message = "released", "PAY-RELEASED", "This payment attempt was released. Open a new payment page to try again."
		c.UpdatedAt = s.now()
		if err := t.put(kindLawPayIntent, c.ID, c); err != nil {
			return err
		}
		if err := t.diff(kindLawPayIntent, c.ID, before, c, note); err != nil {
			return err
		}
		return t.event("payment.intent_released", kindLawPayIntent, c.ID, c.MatterID, "Interrupted payment released", false)
	})
}

func (s *Service) sweepInterruptedLawPay(ctx context.Context, st lawPaySettings, c PayIntent) error {
	if !c.UpdatedAt.Before(s.now().Add(-time.Duration(s.settingInt(ctx, "lawpay.pay_intent_minutes")) * lawPayMinute)) {
		return nil
	}
	var tx adapters.Transaction
	var err error
	if c.TransactionID != "" {
		callCtx, cancel := st.callContext(ctx)
		tx, err = s.gateway(st).Transaction(callCtx, c.TransactionID)
		cancel()
	}
	if c.TransactionID == "" || adapters.NotFound(err) {
		lookup, ok := s.gateway(st).(adapters.ReferenceLookup)
		if !ok {
			return s.openLawPayException(ctx, c, "charged_unrecorded", c.TransactionID)
		}
		callCtx, cancel := st.callContext(ctx)
		tx, err = lookup.TransactionByReference(callCtx, string(c.ID))
		cancel()
		if adapters.NotFound(err) {
			return s.releaseLawPayIntent(ctx, domain.SystemPrincipal(), c, "LawPay reference search confirmed no charge after the stale window.")
		}
	}
	if err == nil && s.verifyLawPayCharge(ctx, st, c, tx) == nil {
		outcome := adapters.Map(tx, false)
		if outcome != adapters.OutcomeNone {
			return s.recoverLawPayCharge(ctx, domain.SystemPrincipal(), st, c, tx)
		}
	}
	// Unavailable, ambiguous or mismatched reads never prove the card was uncharged.
	return s.openLawPayException(ctx, c, "charged_unrecorded", c.TransactionID)
}

// ResolveLawPayChargeException retains the original authorization and invoice.
// Release is an explicit staff decision; settle always performs a fresh provider read.
func (s *Service) ResolveLawPayChargeException(ctx context.Context, p domain.Principal, id domain.ID, note, action, transaction string) error {
	e, err := s.lawPayException(ctx, p, id, "")
	if err != nil {
		return err
	}
	if strings.TrimSpace(note) == "" {
		return domain.Invalid("note", "is required")
	}
	c, err := s.payIntent(ctx, e.IntentID)
	if err != nil {
		return err
	}
	if err := s.lawPayRead(ctx, p, c.MatterID); err != nil {
		return err
	}
	if c.Processor != BuiltinLawPay {
		return domain.Conflict("This is not a built-in LawPay charge.")
	}
	switch action {
	case "release":
		err = s.releaseLawPayIntent(ctx, p, c, note)
	case "settle":
		st, readErr := s.lawPaySettings(ctx)
		if readErr != nil {
			return readErr
		}
		if transaction == "" {
			return domain.Invalid("transaction_id", "is required to settle a charge")
		}
		callCtx, cancel := st.callContext(ctx)
		tx, readErr := s.gateway(st).Transaction(callCtx, transaction)
		cancel()
		if readErr != nil || tx.ID != transaction {
			return domain.Conflict("LawPay could not verify this transaction.")
		}
		if adapters.Map(tx, false) != adapters.OutcomeCompleted && adapters.Map(tx, false) != adapters.OutcomePending {
			return domain.Conflict("LawPay has not confirmed a successful charge.")
		}
		ctx = context.WithoutCancel(ctx)
		err = s.recoverLawPayCharge(ctx, p, st, c, tx)
	default:
		return domain.Invalid("resolution", "choose release or settle")
	}
	if err != nil {
		return err
	}
	return s.ResolveLawPayException(context.WithoutCancel(ctx), p, id, note)
}
