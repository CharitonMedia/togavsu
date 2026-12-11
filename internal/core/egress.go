package core

import (
	"context"
	"net/http"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"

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

// HoldEgress refuses module traffic while a hold keeps users out
// (restorehold.go): a denied request is written to the audit log, and a held core
// writes nothing.
func (a *App) HoldEgress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.hold != nil && !a.hold.recheck(r.Context()) {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "Togavsu is not open yet", http.StatusServiceUnavailable)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ModuleNetworkLimitsWarning is also printed at startup so an operator can follow
// the same instructions before signing in.
const ModuleNetworkLimitsWarning = "Module network limits are off until the compose file and supervisor are updated. Follow docs/release/INSTALL.md#module-network-limits-on-existing-installs."

// SetModuleNetworkLimits persists an admin notification across process restarts.
// Resolving the network configuration removes the warning. It changes no module
// permissions, enabled state or running containers.
func (a *App) SetModuleNetworkLimits(ctx context.Context, enabled bool) error {
	tx, err := a.Pool.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('module-network-limits',0))`); err != nil {
		return err
	}
	const kind = "module_network_limits_off"
	if enabled {
		if _, err := tx.ExecContext(ctx, `DELETE FROM core.notifications WHERE kind=$1`, kind); err != nil {
			return err
		}
	} else {
		admins, err := usersWithRole(ctx, a.Pool, domain.RoleAdmin)
		if err != nil {
			return err
		}
		for _, u := range admins {
			id, err := domain.NewID()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO core.notifications
(id,created_at,updated_at,created_by,user_id,kind,title,link,matter_id,read_at)
SELECT $1,$2,$2,$3,$4,$5,$6,$7,NULL,0
WHERE NOT EXISTS (SELECT 1 FROM core.notifications WHERE kind=$5 AND user_id=$4)`, string(id), domain.UnixMicroUTC(time.Now()), string(domain.SystemUserID), string(u.ID), kind, ModuleNetworkLimitsWarning, "/admin?tab=modules"); err != nil {
				return err
			}
		}
	}
	return tx.Commit()
}
