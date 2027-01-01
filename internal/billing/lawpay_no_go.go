package billing

import (
	"context"
	"fmt"
	"log"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func (s *Service) NoGoConsultPayment(ctx context.Context, matter domain.ID) (*practice.NoGoPayment, error) {
	rows, err := s.Payments(ctx, domain.SystemPrincipal(), PaymentFilter{MatterID: matter})
	if err != nil {
		return nil, err
	}
	// A prior attempt wins over older completed payments after a rollback.
	var attempted *Payment
	for i := range rows {
		row := &rows[i]
		if row.Source == BuiltinLawPay && row.Destination == DestOperating && row.Method == "card" && (row.FeeType == "standard_consultation" || row.FeeType == "emergency_consultation") && (row.RefundStartedAt != nil || row.Status == PayReversed && row.ReverseReason == "Conflict No-Go refund") {
			if attempted == nil || row.CreatedAt.After(attempted.CreatedAt) {
				attempted = row
			}
		}
	}
	if attempted != nil {
		out := &practice.NoGoPayment{ID: attempted.ID, AmountCents: attempted.AmountCents, Method: attempted.Method}
		if attempted.Status == PayReversed && attempted.ReverseReason == "Conflict No-Go refund" {
			out.RefundConfirmationID, out.RefundedAt = attempted.RefundConfirmationID, attempted.RefundedAt
		} else {
			out.SkipReason = "refund outcome unknown: check the LawPay console"
		}
		return out, nil
	}
	var latest *Payment
	for i := range rows {
		row := &rows[i]
		if row.Status != PayCompleted {
			continue
		}
		if latest == nil || row.CreatedAt.After(latest.CreatedAt) {
			latest = row
		}
	}
	if latest == nil {
		return nil, nil
	}
	result := &practice.NoGoPayment{ID: latest.ID, AmountCents: latest.AmountCents, Method: latest.Method, IsProBono: latest.IsProBono}
	switch {
	case latest.IsProBono || latest.FeeType == "pro_bono":
		result.IsProBono = true
		result.SkipReason = "Latest completed payment is pro bono; not refunded"
	case latest.Method != "card":
		result.SkipReason = "Latest completed payment was paid by " + latest.Method + "; not refunded"
	case latest.Source != BuiltinLawPay:
		result.SkipReason = "Latest completed payment was not charged through LawPay; not refunded"
	case latest.Destination != DestOperating:
		result.SkipReason = "Latest completed payment is to " + latest.Destination + ", not operating; not refunded"
	case latest.FeeType != "standard_consultation" && latest.FeeType != "emergency_consultation":
		result.SkipReason = "Latest completed payment is not a standard or emergency consultation fee; not refunded"
	case positive(int64(latest.RefundedCents)):
		result.SkipReason = "Latest completed payment was already refunded in LawPay; not refunded again"
	case latest.ReferenceNumber == "":
		result.SkipReason = "Latest completed payment has no LawPay transaction id; not refunded"
	default:
		result.TransactionID = latest.ReferenceNumber
	}
	return result, nil
}

// RefundNoGoConsult is used only by the conflicts No-Go sequence. There is no
// general refund endpoint or UI for the built-in processor.
func (s *Service) RefundNoGoConsult(ctx context.Context, payment practice.NoGoPayment) (string, error) {
	if payment.Method != "card" || payment.IsProBono || payment.TransactionID == "" {
		return "", domain.Invalid("payment", "only a card-paid consultation fee can be automatically refunded")
	}
	st, err := s.lawPaySettings(ctx)
	if err != nil {
		return "", err
	}
	// Commit the mark separately before the gateway call. It survives every later failure.
	var row Payment
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		var e error
		row, e = s.payment(t.ctx, payment.ID)
		if e != nil {
			return e
		}
		if row.Status != PayCompleted || row.RefundStartedAt != nil {
			return domain.Conflict("refund outcome unknown: check the LawPay console")
		}
		now := s.now()
		row.RefundStartedAt = &now
		return t.put(kindPayment, row.ID, row)
	})
	if err != nil {
		return "", err
	}
	tx, err := s.gateway(st).Refund(ctx, payment.TransactionID, int64(payment.AmountCents))
	if err != nil {
		return "", err
	}
	if tx.ID == "" || tx.Status != "COMPLETED" && tx.Status != "AUTHORIZED" || tx.AmountCents != int64(payment.AmountCents) {
		return "", domain.Conflict("refund outcome unknown: check the LawPay console")
	}
	err = s.write(ctx, domain.SystemPrincipal(), func(t *txn) error {
		row, err := s.payment(t.ctx, payment.ID)
		if err != nil {
			return err
		}
		now := s.now()
		row.Status = PayReversed
		row.ReverseReason = "Conflict No-Go refund"
		row.RefundedAt = &now
		row.RefundConfirmationID = tx.ID
		row.RefundedCents = row.AmountCents
		row.RefundState = RefundFull
		return t.put(kindPayment, row.ID, row)
	})
	if err != nil {
		message := fmt.Sprintf("No-Go refund %s (%d cents) issued at %s but reversal write failed: %v", tx.ID, payment.AmountCents, s.shownNow(ctx), err)
		log.Printf("LawPay %s", message)
		s.logPaymentError(ctx, row.MatterID, "PAY-NOGO-WRITE", message)
		s.sendMissedChargeEmail(ctx, row.ContactID, row.MatterID, payment.AmountCents, "operating (No-Go refund)", tx.ID)
		return tx.ID, fmt.Errorf("%s", message)
	}
	return tx.ID, nil
}

func (s *Service) SendNoGoEmail(ctx context.Context, to, subject, text string) error {
	if s.d.Mail == nil {
		return domain.Conflict("system mail is not configured")
	}
	return s.d.Mail.Send(ctx, Message{To: []string{to}, Subject: subject, Text: text})
}
