package billing

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func (s *Service) NoGoConsultPayment(ctx context.Context, matter domain.ID) (*practice.NoGoPayment, error) {
	rows, err := s.Payments(ctx, domain.SystemPrincipal(), PaymentFilter{MatterID: matter, Status: PayCompleted})
	if err != nil {
		return nil, err
	}
	var latest *Payment
	for i := range rows {
		row := &rows[i]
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
	tx, err := s.gateway(st).Refund(ctx, payment.TransactionID, int64(payment.AmountCents))
	if err != nil {
		return "", err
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
	return tx.ID, err
}

func (s *Service) SendNoGoEmail(ctx context.Context, to, subject, text string) error {
	if s.d.Mail == nil {
		return domain.Conflict("system mail is not configured")
	}
	return s.d.Mail.Send(ctx, Message{To: []string{to}, Subject: subject, Text: text})
}
