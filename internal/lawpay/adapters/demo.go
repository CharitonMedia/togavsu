package adapters

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Demo records fictional approvals without constructing a network client.
type Demo struct{}

func (Demo) Charge(ctx context.Context, r ChargeRequest) (Transaction, error) {
	if err := ctx.Err(); err != nil {
		return Transaction{}, err
	}
	id, err := domain.NewID()
	return Transaction{ID: "demo-charge-" + string(id), Type: "CHARGE", Status: "COMPLETED", AccountID: r.AccountID, Reference: r.Reference, MethodType: "card", AmountCents: r.AmountCents}, err
}
func (Demo) Refund(ctx context.Context, charge string, cents int64) (Transaction, error) {
	if err := ctx.Err(); err != nil {
		return Transaction{}, err
	}
	id, err := domain.NewID()
	return Transaction{ID: "demo-refund-" + string(id), Type: "REFUND", Status: "COMPLETED", ChargeID: charge, MethodType: "card", AmountCents: cents}, err
}
func (Demo) Transaction(context.Context, string) (Transaction, error) {
	return Transaction{}, domain.NotFound("demo transaction")
}
