package core

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func (a *App) openNoGo() {
	a.Practice.SetNoGo(practice.NoGoDeps{Payment: a.Billing.NoGoConsultPayment, Refund: a.Billing.RefundNoGoConsult,
		SendEmail: func(ctx context.Context, to, subject, text string) error {
			return a.Billing.SendNoGoEmail(ctx, to, subject, text)
		},
		LockPortal: func(ctx context.Context, contact domain.ID) (bool, error) {
			locked := false
			err := a.Store.InTx(ctx, func(ctx context.Context) error {
				user, found, err := a.Identity.UserByContact(ctx, contact)
				if err != nil {
					return err
				}
				if !found {
					return nil
				}
				if err = clientOnlyUser(user); err != nil {
					return err
				}
				user.Active = false
				if err := identity.NewPG(a.Pool).Users().Update(ctx, user); err != nil {
					return err
				}
				locked = true
				return nil
			})
			return locked, err
		},
	})
}
