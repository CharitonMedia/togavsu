package core

import (
	"context"

	"github.com/CharitonMedia/togavsu/internal/identity"
)

// SetupTestInstall requires local shell access, in place of the first-run code.
// The same code-row lock orders it against web setup and code rotation.
func (a *App) SetupTestInstall(ctx context.Context, in identity.TestInstallInput) error {
	if err := identity.ValidateTestInstall(in); err != nil {
		return err
	}
	tx, _, _, complete, err := lockSetupCode(ctx, a.Pool)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if complete {
		if err := finishSetupCode(ctx, tx); err != nil {
			return err
		}
		return errSetupComplete
	}
	if err := a.Identity.SetupTestInstall(ctx, in); err != nil {
		return err
	}
	if err := finishSetupCode(ctx, tx); err != nil {
		return err
	}
	return a.backups.syncPassphrase(ctx)
}
