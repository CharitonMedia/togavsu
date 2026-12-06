package core

import (
	"context"
	"errors"
	"github.com/CharitonMedia/togavsu/internal/egress"
	"net/http"
)

// EgressProxy serves only the modules network listener, never the public API mux.
func (a *App) EgressProxy() http.Handler {
	return &egress.Proxy{
		Modules: func(ctx context.Context) ([]egress.Module, error) {
			installed, err := a.Modules.EgressModules(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]egress.Module, 0, len(installed))
			for _, in := range installed {
				out = append(out, egress.Module{ID: in.ID, Name: in.Manifest.Name, Enabled: in.Enabled, Network: in.ApprovedNetwork})
			}
			return out, nil
		},
		Denied: func(ctx context.Context, m egress.Module, host string) error {
			return errors.Join(a.Modules.AuditEgressDenied(ctx, m.ID, host), a.Market.NotifyEgressDenied(ctx, m.ID, m.Name, host))
		},
	}
}
