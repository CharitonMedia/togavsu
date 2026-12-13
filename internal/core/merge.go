package core

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/practice"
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

// mergeGate keeps requests out while the local core is merging or the durable
// decision table still has module participants to settle. MCP's REST dispatch
// re-enters this gate with the tool's actual route.
func (a *App) mergeGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/healthz", "/api/v1/health", "/mcp":
			next.ServeHTTP(w, r)
			return
		}
		write := false
		if r.Method == http.MethodPost {
			_, pattern := a.domain(r).Handler(r)
			write = pattern == "POST /api/v1/matters/{matter_id}/merge" ||
				pattern == "POST /api/v1/contacts/{contact_id}/merge"
		}
		ctx, release, err := a.ext.Modules.Schemas().EnterRelinkGate(r.Context(), write)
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
