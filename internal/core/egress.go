package core

import (
	"context"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/egress"
)

// EgressProxy identifies module peers on its dedicated listener. Docker assigns
// network addresses dynamically; unknown peers are refused without durable writes.
func (a *App) EgressProxy() http.Handler {
	return &egress.Proxy{
		Modules: func(ctx context.Context) ([]egress.Module, error) {
			installed, err := a.Modules.EgressModules(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]egress.Module, 0, len(installed))
			for _, in := range installed {
				out = append(out, egress.Module{ID: in.ID, Name: in.Manifest.Name, Enabled: in.Enabled, Network: in.ApprovedNetwork, Settings: in.NetworkSettings})
			}
			return out, nil
		},
		Denied: func(ctx context.Context, m egress.Module, host string) error {
			// Commit the audit and count independently of notification delivery.
			if err := a.Modules.AuditEgressDenied(ctx, m.ID, host); err != nil {
				return err
			}
			return a.Market.NotifyEgressDenied(ctx, m.ID, m.Name, host)
		},
	}
}
