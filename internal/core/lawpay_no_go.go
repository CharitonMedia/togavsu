package core

import (
	"context"
	"encoding/json"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func (a *App) openNoGo() {
	a.Practice.SetNoGo(practice.NoGoDeps{CheckMail: a.sysMail.Configured, Payment: a.Billing.NoGoConsultPayment, Refund: a.Billing.RefundNoGoConsult,
		SendEmail: func(ctx context.Context, to, subject, text string) error {
			return a.Billing.SendNoGoEmail(ctx, to, subject, text)
		},
		LockPortal: func(ctx context.Context, contact domain.ID) (bool, error) {
			user, found, err := a.Identity.UserByContact(ctx, contact)
			if err != nil || !found {
				return false, err
			}
			if err = clientOnlyUser(user); err != nil {
				return false, err
			}
			return true, a.Store.InTx(ctx, func(ctx context.Context) error {
				user.Active = false
				return identity.NewPG(a.Pool).Users().Update(ctx, user)
			})
		},
		SealAudit: func(ctx context.Context, meta domain.Meta, record practice.NoGoAudit) error {
			raw, err := json.Marshal(record)
			if err != nil {
				return err
			}
			return a.Store.InTx(ctx, func(ctx context.Context) error {
				conn := audit.Conn(ctx, a.Pool)
				if _, err := conn.ExecContext(ctx, `INSERT INTO core.conflict_audit_records
(id, matter_id, created_at, updated_at, created_by, body) VALUES ($1,$2,$3,$3,$4,$5::jsonb)`, meta.ID, record.MatterID, meta.CreatedAt, meta.CreatedBy, string(raw)); err != nil {
					return err
				}
				_, err := conn.ExecContext(ctx, `SELECT core.seal_conflict_audit_record($1)`, meta.ID)
				return err
			})
		},
	})
}
