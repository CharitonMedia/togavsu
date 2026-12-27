package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"path"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// ModuleRelinker gives practice the module participants in the merge transaction.
func ModuleRelinker(schemas *modules.Schemas, pool *sql.DB) practice.Relinker {
	return func(ctx context.Context, table string, from, to domain.ID) ([]practice.Relinked, error) {
		tx := audit.Tx(ctx, pool)
		if tx == nil {
			return nil, errors.New("core: a merge relinks module rows only inside its transaction")
		}
		got, err := schemas.Relink(ctx, tx, table, from, to)
		if err != nil {
			return nil, err
		}
		out := make([]practice.Relinked, 0, len(got))
		for _, g := range got {
			out = append(out, practice.Relinked{ModuleID: g.Module, Rows: g.Rows, Pending: g.Pending})
		}
		return out, nil
	}
}

// mergeRecoveryRoute keeps staff sign-in and authenticated recovery reachable.
// The recovery handlers enforce their own authorization, and the supervisor
// fences pending module decisions before taking a new backup snapshot.
func mergeRecoveryRoute(r *http.Request) bool {
	p := r.URL.Path
	switch p {
	case "/login", "/login/totp", "/logout", "/recover", "/recover/confirm", "/api/v1/auth/login", "/api/v1/auth/totp",
		"/api/v1/auth/recovery", "/api/v1/auth/totp/enroll", "/api/v1/auth/totp/confirm", "/api/v1/auth/logout",
		"/api/v1/auth/password-resets", "/api/v1/auth/password-resets/confirm",
		"/api/v1/backups", "/api/v1/backup-destinations", "/api/v1/backup-uploads", "/api/v1/restores", "/api/v1/restore-notice":
		return true
	case "/admin":
		tab := r.URL.Query().Get("tab")
		return (r.Method == http.MethodGet || r.Method == http.MethodHead) && (tab == "" || tab == settings.TabBackups)
	case dashboard.BackupsActionPrefix + "backup-now", dashboard.BackupsActionPrefix + "restore",
		dashboard.BackupsActionPrefix + "cancel-restore":
		return r.Method == http.MethodPost
	}
	if p != path.Clean(p) {
		return false
	}
	return uiOpenPath(p) || strings.HasPrefix(p, "/api/v1/backups/") ||
		strings.HasPrefix(p, "/api/v1/backup-destinations/") || strings.HasPrefix(p, "/api/v1/restores/")
}

// mergeGate keeps requests that can see or change records out while a module
// merge is settling. MCP's REST dispatch re-enters with the tool's actual route.
func (a *App) mergeGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz", "/api/v1/health", "/mcp":
			next.ServeHTTP(w, r)
			return
		}
		if mergeRecoveryRoute(r) {
			next.ServeHTTP(w, r)
			return
		}
		ctx, release, err := a.ext.Modules.Schemas().EnterRelinkGate(r.Context(), a.relinkWriteRoute(r))
		if err != nil {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Retry-After", "5")
			writeErr(w, err)
			return
		}
		defer release()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a *App) relinkWriteRoute(r *http.Request) bool {
	if r.Method != http.MethodPost {
		return false
	}
	_, pattern := a.domain(r).Handler(r)
	return pattern == "POST /api/v1/matters/{matter_id}/merge" ||
		pattern == "POST /api/v1/contacts/{contact_id}/merge"
}
