package core

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Rows of the Notifications panel on My settings whose senders ask noticeWants.
const (
	tickDeadline      = "deadline_reminder"
	tickCourt         = "court_calendar"
	tickUpdateFailure = "update_failure"
)

const (
	channelInApp = "in_app"
	channelEmail = "email"
)

// noticeWants reads one tick of the Notifications panel on My settings: the user's own
// choice, or the firm's default for someone who has made none. An email the firm can't
// turn off (the trust below-zero email) is always wanted. It reads on the caller's open
// transaction when there is one.
func noticeWants(pool *sql.DB, reg *settings.Registry) func(ctx context.Context, user domain.ID, kind, channel string) (bool, error) {
	return func(ctx context.Context, user domain.ID, kind, channel string) (bool, error) {
		raw, err := reg.Get(db.SettingsReadInTx(ctx, pool, audit.Tx(ctx, pool)), "notifications.defaults")
		if err != nil {
			raw = domain.DefaultNotificationPrefs
		}
		firm := domain.ParseNotificationChannels(raw)
		if channel == channelEmail && slices.Contains(firm.EmailLocked, kind) {
			return true, nil
		}
		var inApp, email bool
		err = audit.Conn(ctx, pool).QueryRowContext(ctx, `SELECT (in_app = 1), (email = 1) FROM notification_preferences WHERE user_id = $1 AND kind = $2`, string(user), kind).Scan(&inApp, &email)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			inApp, email = firm.InAppEnabled(kind), slices.Contains(firm.Email, kind)
		case err != nil:
			return false, err
		}
		if channel == channelEmail {
			return email, nil
		}
		return inApp, nil
	}
}
