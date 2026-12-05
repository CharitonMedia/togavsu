package core

import (
	"context"
	"encoding/json"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func (a *App) openNoGo() {
	a.Identity.SetInactiveLoginRecorder(func(ctx context.Context, user domain.User, at time.Time) error {
		roles, err := domain.ParseRoles(user.Roles)
		if err != nil {
			return err
		}
		if !(domain.Principal{Roles: roles}).HasRole(domain.RoleClient) || user.ContactID.IsZero() {
			return nil
		}
		attempt, err := json.Marshal(practice.NoGoLoginAttempt{UserID: user.ID, At: at, Outcome: "inactive account"})
		if err != nil {
			return err
		}
		// One UPDATE appends atomically even for concurrent rejected sign-ins.
		// Do not change updated_at or any sealed column.
		_, err = a.Pool.ExecContext(ctx, `UPDATE core.conflict_audit_records
            SET login_attempts = login_attempts || jsonb_build_array($1::jsonb)
            WHERE body->>'contact_id'=$2 AND body->>'account_lock_outcome'='locked' AND sealed_at IS NOT NULL`, string(attempt), user.ContactID)
		return err
	})
	a.Practice.SetNoGo(practice.NoGoDeps{
		AuditRecords: func(ctx context.Context, matter domain.ID) ([]practice.NoGoAuditRecord, error) {
			rows, err := audit.Conn(ctx, a.Pool).QueryContext(ctx, `SELECT id, body, sealed_at, login_attempts FROM core.conflict_audit_records WHERE matter_id=$1 ORDER BY created_at, id`, matter)
			if err != nil {
				return nil, err
			}
			defer rows.Close()
			out := []practice.NoGoAuditRecord{}
			for rows.Next() {
				var row practice.NoGoAuditRecord
				var body, attempts []byte
				if err := rows.Scan(&row.ID, &body, &row.SealedAt, &attempts); err != nil {
					return nil, err
				}
				if err := json.Unmarshal(body, &row.NoGoAudit); err != nil {
					return nil, err
				}
				if err := json.Unmarshal(attempts, &row.LoginAttempts); err != nil {
					return nil, err
				}
				out = append(out, row)
			}
			return out, rows.Err()
		}, CheckMail: a.sysMail.Configured, Payment: a.Billing.NoGoConsultPayment, Refund: a.Billing.RefundNoGoConsult,
		SendEmail: func(ctx context.Context, to, subject, text string) error {
			return a.Billing.SendNoGoEmail(ctx, to, subject, text)
		},
		LockPortal: a.lockNoGoPortal,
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

// lockNoGoPortal deactivates the matter client's portal account inside the No-Go
// transaction; false means no portal account was locked.
func (a *App) lockNoGoPortal(ctx context.Context, contact domain.ID) (bool, error) {
	user, found, err := a.Identity.UserByContact(ctx, contact)
	if err != nil || !found {
		return false, err
	}
	if err = clientOnlyUser(user); err != nil {
		return false, err
	}
	// The demo's Client-button account stays usable until the next reset; the
	// No-Go records it as not locked instead of failing.
	if button, err := a.Identity.DemoButtonAccount(ctx, user.ID); err != nil || button {
		return false, err
	}
	return true, a.Store.InTx(ctx, func(ctx context.Context) error {
		user.Active = false
		return identity.NewPG(a.Pool).Users().Update(ctx, user)
	})
}
