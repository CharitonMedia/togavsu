package db

import (
	"database/sql"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// SettingsInTx uses the existing settings row lock and audit writer inside
// the caller's transaction, avoiding a nested commit.
func SettingsInTx(tx *sql.Tx, dialect string) settings.Store {
	return &settingsTx{tx: tx, dialect: dialect, locked: map[string]bool{}}
}
