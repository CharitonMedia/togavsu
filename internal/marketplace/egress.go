package marketplace

import (
	"context"
	"fmt"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"strings"
)

const EgressDeniedKind = "module_egress_denied"

// NotifyEgressDenied emits at most one notification per module and host per UTC day,
// even across restarts and overlapping cores. Every request is separately audited.
func (s *Service) NotifyEgressDenied(ctx context.Context, module, name, host string) error {
	if module == "" {
		return nil
	}
	admins, err := s.admins(ctx)
	if err != nil {
		return err
	}
	now := s.now()
	text := fmt.Sprintf("Module %s tried to reach %s, which it did not list. The connection was blocked.", name, host)
	return s.d.Audit.Atomic(ctx, func(ctx context.Context) error {
		q := audit.Conn(ctx, s.d.DB)
		result, err := q.ExecContext(ctx, `INSERT INTO core.module_egress_notices (module_id,host,day) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, module, host, now.Format("2006-01-02"))
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == int64(0) {
			return err
		}
		for _, u := range admins {
			inApp, email, err := s.kindChannels(ctx, u.ID, EgressDeniedKind)
			if err != nil {
				return err
			}
			id, err := domain.NewID()
			if err != nil {
				return err
			}
			if inApp {
				_, err = q.ExecContext(ctx, `INSERT INTO core.notifications (id,created_at,updated_at,created_by,user_id,kind,title,link,matter_id,read_at) VALUES ($1,$2,$2,$3,$4,$5,$6,$7,NULL,0)`, string(id), micro(now), string(domain.SystemUserID), string(u.ID), EgressDeniedKind, text, AlertsLink)
				if err != nil {
					return err
				}
			}
			if email && strings.TrimSpace(u.Email) != "" {
				mid, err := domain.NewID()
				if err != nil {
					return err
				}
				_, err = q.ExecContext(ctx, `INSERT INTO core.mail_outbox (id,created_at,updated_at,created_by,kind,record_id,to_address,subject,body) VALUES ($1,$2,$2,$3,$4,$5,$6,$7,$8)`, string(mid), micro(now), string(domain.SystemUserID), EgressDeniedKind, module, u.Email, "Blocked module connection", text)
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
}
