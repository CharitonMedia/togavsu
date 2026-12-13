package billing

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
)

const kindOperatingPayment = "operating_payment"

// CheckedOperatingFee resolves a price once, before a charge reservation or any
// gateway call. The returned server amount is the amount to charge, even if an
// admin changes the setting while this request is in progress.
func (s *Service) CheckedOperatingFee(ctx context.Context, fee string, expected *domain.Cents) (domain.Cents, error) {
	if expected == nil {
		return s.OperatingFee(ctx, fee)
	}
	var key string
	switch fee {
	case "standard_consultation", "consult_standard":
		key = "lawpay.consult_fee_cents"
	case "emergency_consultation", "consult_emergency":
		key = "lawpay.emergency_fee_cents"
	default:
		return 0, domain.Invalid("fee_type", "Invalid fee type")
	}
	enabled := s.setting(ctx, "lawpay.consult_fee_enabled") == "true"
	raw := s.setting(ctx, key)
	if raw == "" {
		return s.OperatingFee(ctx, fee)
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, err
	}
	amount := domain.Cents(n)
	if *expected != amount {
		return 0, &PaymentError{Code: "consult_fee_changed", Message: "The consultation fee changed. Show the current fee and ask the client to confirm before trying again.", HTTPStatus: http.StatusConflict,
			Details: struct {
				AmountCents domain.Cents `json:"amount_cents"`
				Enabled     bool         `json:"enabled"`
			}{amount, enabled}}
	}
	if !enabled {
		return 0, &PaymentError{Code: "consult_fee_off", Message: "Consultation fees are off in Admin > Payments.", HTTPStatus: http.StatusUnprocessableEntity}
	}
	return amount, nil
}

// OperatingPayment retains a pre-matter intake charge in core. IntakeReference
// belongs to ModuleID; it is not a substitute core contact or matter.
type OperatingPayment struct {
	domain.Meta
	ModuleID        string    `json:"module_id"`
	ContactID       domain.ID `json:"contact_id,omitempty"`
	MatterID        domain.ID `json:"matter_id,omitempty"`
	IntakeReference string    `json:"intake_reference,omitempty"`
	FeeType         string    `json:"fee_type"`
	Destination     string    `json:"destination"`
	Source          string    `json:"source"`
	PayResult
}

func (s *Service) ValidateIntakePayment(ctx context.Context, p domain.Principal, contact domain.ID, reference string) error {
	if p.ModuleID == "" || ClientOnly(p) {
		return domain.Forbidden("a pre-matter charge requires its intake module")
	}
	if err := s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, ""); err != nil {
		return err
	}
	if contact.IsZero() && strings.TrimSpace(reference) == "" {
		return domain.Invalid("contact_id", "a contact_id or intake_reference is required")
	}
	if !contact.IsZero() {
		if _, err := s.d.Practice.Contact(ctx, contact); err != nil {
			return domain.NotFound("contact")
		}
		if err := s.allowPayment(ctx, p, domain.ActionWrite, Payment{Payment: domain.Payment{ContactID: contact}}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) RecordIntakePayment(ctx context.Context, p domain.Principal, contact domain.ID, reference, fee string, tx adapters.Transaction) (PayResult, error) {
	// The gateway has approved; request cancellation must not lose the receipt or mail.
	ctx = context.WithoutCancel(ctx)
	var row OperatingPayment
	err := s.write(ctx, p, func(t *txn) error {
		// The route validated before charging; a failed recheck after approval is
		// still a post-charge recording failure with the receipt and diagnostics.
		if err := s.ValidateIntakePayment(t.ctx, p, contact, reference); err != nil {
			return err
		}
		meta, err := s.meta(p)
		if err != nil {
			return err
		}
		row = OperatingPayment{Meta: meta, ModuleID: p.ModuleID, ContactID: contact, IntakeReference: strings.TrimSpace(reference), FeeType: fee, Destination: DestOperating, Source: BuiltinLawPay,
			PayResult: PayResult{OK: true, PaymentID: meta.ID, TransactionID: tx.ID, AmountCents: domain.Cents(tx.AmountCents), Status: PayCompleted}}
		if err := t.put(kindOperatingPayment, row.ID, row); err != nil {
			return err
		}
		return t.created(kindOperatingPayment, row.ID, row, "LawPay operating intake fee")
	})
	if err != nil {
		return PayResult{}, s.intakeWriteFailure(ctx, contact, reference, domain.Cents(tx.AmountCents), tx.ID, err.Error())
	}
	log.Printf("LawPay operating payment recorded: payment=%s module=%s contact=%s intake=%s transaction=%s amount=%d", row.ID, p.ModuleID, contact, row.IntakeReference, tx.ID, tx.AmountCents)
	return row.PayResult, nil
}

func (s *Service) IntakePayment(ctx context.Context, p domain.Principal, id domain.ID) (OperatingPayment, error) {
	if p.ModuleID == "" || ClientOnly(p) {
		return OperatingPayment{}, domain.Forbidden("intake module access required")
	}
	var row OperatingPayment
	if err := s.d.Store.Get(ctx, kindOperatingPayment, string(id), &row); err != nil {
		var pay Payment
		if err := s.d.Store.Get(ctx, kindPayment, string(id), &pay); err != nil || pay.Source != BuiltinLawPay || pay.Destination != DestOperating || pay.OperatingModuleID != p.ModuleID {
			return row, domain.NotFound("operating_payment")
		}
		if err := s.allowPayment(ctx, p, domain.ActionRead, pay); err != nil {
			return row, err
		}
		return OperatingPayment{Meta: pay.Meta, ModuleID: p.ModuleID, ContactID: pay.ContactID, MatterID: pay.MatterID, FeeType: pay.FeeType, Destination: pay.Destination, Source: pay.Source,
			PayResult: PayResult{OK: true, PaymentID: pay.ID, TransactionID: pay.ReferenceNumber, AmountCents: pay.AmountCents, Status: pay.Status}}, nil
	}
	if row.ModuleID != p.ModuleID {
		return OperatingPayment{}, domain.NotFound("operating_payment")
	}
	if err := s.allow(ctx, p, domain.ResPayment, domain.ActionRead, ""); err != nil {
		return OperatingPayment{}, err
	}
	if !row.MatterID.IsZero() || !row.ContactID.IsZero() {
		if err := s.allowPayment(ctx, p, domain.ActionRead, Payment{Payment: domain.Payment{MatterID: row.MatterID, ContactID: row.ContactID}}); err != nil {
			return OperatingPayment{}, err
		}
	}
	return row, nil
}

// ReportIntakeWriteFailure accepts only a receipt owned by the calling module.
// The amount and LawPay transaction come from core, never the failure report. The
// module's message is its own words, which could quote LawPay's or what the client typed
// (PLN-13), so it is never logged or stored: the log says only that the module reported
// the write failed.
func (s *Service) ReportIntakeWriteFailure(ctx context.Context, p domain.Principal, id domain.ID, _ string) error {
	row, err := s.IntakePayment(ctx, p, id)
	if err != nil {
		return err
	}
	if err := s.allow(ctx, p, domain.ResPayment, domain.ActionWrite, row.MatterID); err != nil {
		return err
	}
	if !row.MatterID.IsZero() {
		log.Printf("LawPay module operating write failed: transaction=%s amount=%d", row.TransactionID, row.AmountCents)
		s.logPaymentError(ctx, row.MatterID, "PAY-DB-POST", fmt.Sprintf("Module operating write failed: transaction=%s amount=%d: the module reported its write failed", row.TransactionID, row.AmountCents))
		s.sendMissedChargeEmail(ctx, row.ContactID, row.MatterID, row.AmountCents, DestOperating, row.TransactionID)
		return intakeFailureError(row.TransactionID)
	}
	return s.intakeWriteFailure(ctx, row.ContactID, row.IntakeReference, row.AmountCents, row.TransactionID, "the module reported its write failed")
}

func (s *Service) intakeWriteFailure(ctx context.Context, contact domain.ID, reference string, amount domain.Cents, transaction, message string) error {
	log.Printf("LawPay operating intake write failed: transaction=%s amount=%d: %s", transaction, amount, message)
	s.logPaymentError(ctx, "", "PAY-DB-POST", fmt.Sprintf("Operating intake=%s contact=%s transaction=%s amount=%d: %s", reference, contact, transaction, amount, message))
	if err := s.missedChargeEmailReference(ctx, contact, "", reference, amount, DestOperating, transaction); err != nil {
		log.Printf("LawPay missed-charge email for transaction %s failed: %v", transaction, err)
	}
	return intakeFailureError(transaction)
}

func intakeFailureError(transaction string) error {
	return &PaymentError{Message: "Your card was charged but we could not finalize the intake record. Please contact the firm immediately and reference transaction " + transaction, Code: "post_charge_write_failed", TransactionID: transaction, HTTPStatus: http.StatusInternalServerError}
}

// AttachIntakePayment converts the originating module's approved receipt into the
// same matter payment as RecordConsultPayment, without calling the gateway again.
func (s *Service) AttachIntakePayment(ctx context.Context, p domain.Principal, id, matter, contact domain.ID) (PayResult, error) {
	if p.ModuleID == "" || ClientOnly(p) {
		return PayResult{}, domain.Forbidden("intake module access required")
	}
	if matter.IsZero() || contact.IsZero() {
		return PayResult{}, domain.Invalid("matter_id", "a matter and contact are required")
	}
	var result PayResult
	err := s.write(ctx, p, func(t *txn) error {
		// Lock the receipt across core processes as well as this service's write lock.
		if pg, ok := s.d.Store.(*Postgres); ok {
			var locked string
			if err := audit.Conn(t.ctx, pg.pool).QueryRowContext(t.ctx, `SELECT id FROM billing_records WHERE kind=$1 AND id=$2 FOR UPDATE`, kindOperatingPayment, string(id)).Scan(&locked); err != nil {
				return domain.NotFound("operating_payment")
			}
		}
		var receipt OperatingPayment
		if err := s.d.Store.Get(t.ctx, kindOperatingPayment, string(id), &receipt); err != nil || receipt.ModuleID != p.ModuleID {
			return domain.NotFound("operating_payment")
		}
		if !receipt.MatterID.IsZero() && (receipt.MatterID != matter || receipt.ContactID != contact) {
			return domain.Conflict("This payment is already attached to another matter or contact.")
		}
		if err := s.ValidateConsultPayment(t.ctx, p, contact, matter); err != nil {
			return err
		}
		if !receipt.MatterID.IsZero() {
			result = receipt.PayResult
			return nil
		}
		if !receipt.OK || receipt.Status != PayCompleted || receipt.Source != BuiltinLawPay || receipt.Destination != DestOperating || receipt.TransactionID == "" {
			return domain.Conflict("Only an approved operating receipt can be attached.")
		}
		if !receipt.ContactID.IsZero() && receipt.ContactID != contact {
			return domain.Conflict("This payment belongs to another contact.")
		}
		row, err := s.buildPayment(t.ctx, p, PaymentInput{ContactID: contact, MatterID: matter, AmountCents: receipt.AmountCents, Destination: DestOperating, Method: "card", Status: PayCompleted, ReferenceNumber: receipt.TransactionID})
		if err != nil {
			return err
		}
		row.ID = id
		row.Source, row.FeeType, row.OperatingModuleID = BuiltinLawPay, receipt.FeeType, p.ModuleID
		now := s.now()
		row.ProcessedAt = &now
		if err := s.insertPayment(t, &row); err != nil {
			return err
		}
		receipt.MatterID, receipt.ContactID = matter, contact
		receipt.UpdatedAt = now
		if err := t.put(kindOperatingPayment, id, receipt); err != nil {
			return err
		}
		result = receipt.PayResult
		t.audit(kindOperatingPayment, id, "matter_id", "", string(matter), "Attach intake payment")
		return nil
	})
	return result, err
}
