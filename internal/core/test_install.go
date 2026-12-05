//go:build demo

package core

import (
	"context"
	"net"
	"net/http"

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

// These are host-only command transport paths, not public API operations.
const LocalTestSetupPath = "/internal/v1/setup-test-install"
const LocalSampleFirmPath = "/internal/v1/load-sample-firm"

// localTestInstall precedes browser setup/session gates, but stays inside the
// restore hold. Loopback plus the existing supervisor secret prove host access.
// Requests from the proxy, a browser or a module keep their usual routing.
func (a *App) localTestInstall(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || (r.URL.Path != LocalTestSetupPath && r.URL.Path != LocalSampleFirmPath) {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || !ip.IsLoopback() || !a.backups.supervisor(r) {
		return false
	}
	if r.URL.Path == LocalTestSetupPath {
		var in identity.TestInstallInput
		if err := decode(r, &in); err != nil {
			writeErr(w, err)
			return true
		}
		if err := a.SetupTestInstall(r.Context(), in); err != nil {
			writeErr(w, err)
			return true
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	} else {
		var empty struct{}
		if err := decode(r, &empty); err != nil {
			writeErr(w, err)
			return true
		}
		summary, err := a.LoadSampleFirm(r.Context())
		if err != nil {
			writeErr(w, err)
			return true
		}
		writeJSON(w, http.StatusOK, summary)
	}
	return true
}
