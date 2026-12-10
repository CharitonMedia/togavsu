package core

import (
	"context"
	"database/sql"

	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/calsync/google"
	"github.com/CharitonMedia/togavsu/internal/calsync/msgraph"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// calendarProviders is the sign-in for each outside calendar service: the Google
// Calendar and Microsoft Graph clients at their own addresses, unless the config gives
// others (tests point them at fakes).
func calendarProviders(given map[string]calsync.Connector) map[string]calsync.Connector {
	if given != nil {
		return given
	}
	return map[string]calsync.Connector{
		calsync.ProviderGoogle:    google.Connector(google.Options{}),
		calsync.ProviderMicrosoft: msgraph.Connector(msgraph.Options{}),
	}
}

// calSyncIdem runs one calendar sync write through the core's Idempotency-Key
// transaction (calsync.Handler.Idem). When that transaction fails after a calendar
// write inside it reached Google or Microsoft, the outside copy is put back.
func (a *App) calSyncIdem(ctx context.Context, p domain.Principal, op, key string, body []byte, fn func(ctx context.Context) (int, any, error)) (int, any, error) {
	ctx, finish := calendar.CollectUndo(ctx)
	res, _, err := a.idempotentTx(ctx, p, op, key, body, func(ctx context.Context) (idemResult, error) {
		status, out, err := fn(ctx)
		return idemResult{Status: status, Body: out}, err
	})
	return res.Status, res.Body, finish(err)
}

// firmUsers lists every user, for the admin's table of people's calendars. The page
// keeps the active firm users; names and emails only, nothing secret.
func firmUsers(ctx context.Context, pool *sql.DB) ([]domain.User, error) {
	rows, err := pool.QueryContext(ctx, `SELECT id, name, email, roles, active FROM users ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.User
	for rows.Next() {
		var u domain.User
		var active int
		if err := rows.Scan(&u.ID, &u.Name, &u.Email, &u.Roles, &active); err != nil {
			return nil, err
		}
		u.Active = active == pgActive
		out = append(out, u)
	}
	return out, rows.Err()
}

// pgActive is the users.active flag of an active user.
const pgActive = int(0) + 1
