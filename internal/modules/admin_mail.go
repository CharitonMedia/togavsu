package modules

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// AdminNoticeKind is the outbox kind of a notice the modules service emails to the
// admins when it can't put a module back as it was.
const AdminNoticeKind = "module_notice"

// tellAdmins queues one email to every active admin through the core mail outbox,
// which the core sends on its schedule.
func (s *Service) tellAdmins(ctx context.Context, module, subject, body string) error {
	rows, err := s.d.DB.QueryContext(ctx, `SELECT email, roles FROM core.users WHERE active = 1 AND email <> '' ORDER BY id`)
	if err != nil {
		return err
	}
	var to []string
	for rows.Next() {
		var email, raw string
		if err := rows.Scan(&email, &raw); err != nil {
			rows.Close()
			return err
		}
		roles, err := domain.ParseRoles(raw)
		if err == nil && (domain.Principal{Roles: roles}).HasRole(domain.RoleAdmin) {
			to = append(to, email)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	now := s.now().UnixMicro()
	for _, addr := range to {
		id, err := domain.NewID()
		if err != nil {
			return err
		}
		if _, err := s.d.DB.ExecContext(ctx, `INSERT INTO core.mail_outbox (id, created_at, updated_at, created_by, kind, record_id, to_address, subject, body)
VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8)`, string(id), now, string(domain.SystemUserID), AdminNoticeKind, module, addr, subject, body); err != nil {
			return err
		}
	}
	return nil
}
