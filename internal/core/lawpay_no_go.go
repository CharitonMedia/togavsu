package core

import (
	"context"
	"fmt"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func (a *App) openNoGo() {
	a.Practice.SetNoGo(practice.NoGoDeps{Payment: a.Billing.NoGoConsultPayment, Refund: a.Billing.RefundNoGoConsult,
		SendEmail: func(ctx context.Context, to, subject, text string) error {
			return a.Billing.SendNoGoEmail(ctx, to, subject, text)
		},
		LockPortal: func(ctx context.Context, contact domain.ID) error {
			return a.Store.InTx(ctx, func(ctx context.Context) error {
				user, found, err := a.Identity.UserByContact(ctx, contact)
				if err != nil {
					return err
				}
				if !found {
					return fmt.Errorf("client portal account not found")
				}
				if err = clientOnlyUser(user); err != nil {
					return err
				}
				user.Active = false
				return identity.NewPG(a.Pool).Users().Update(ctx, user)
			})
		},
	})
}
