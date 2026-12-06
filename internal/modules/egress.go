package modules

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// EgressModules includes disabled modules so refusals can identify and audit them.
func (s *Service) EgressModules(ctx context.Context) ([]*Installed, error) {
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id FROM core.modules WHERE status IN ('installed','disabled') ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	out := make([]*Installed, 0, len(ids))
	for _, id := range ids {
		in, err := s.Installed(ctx, id)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, nil
}

// AuditEgressDenied records every refusal, including an unknown source address.
func (s *Service) AuditEgressDenied(ctx context.Context, id, host string) error {
	if id == "" {
		id = "unknown"
	}
	return s.audit(ctx, domain.Principal{UserID: domain.SystemUserID, Source: domain.SourceSystem}, id, "egress_denied", "", host, "The connection was blocked.")
}
