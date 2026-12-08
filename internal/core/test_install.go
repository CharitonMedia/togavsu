//go:build demo

package core

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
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
const LocalDemoModulePath = "/internal/v1/load-demo-module"

// DemoModuleInput carries a signed package file (the .signed.json a module release
// publishes) to the serving core.
type DemoModuleInput struct {
	Package json.RawMessage `json:"package"`
}

// DemoModuleResult is a preloaded module as the core recorded it.
type DemoModuleResult struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Status  string `json:"status"`
	Enabled bool   `json:"enabled"`
}

// LoadDemoModule installs, approves and turns on one of the demo's preloaded modules from a
// signed package file, as the first active admin. The package goes through the normal
// signature and package checks, and only a module the demo build runs is accepted
// (demo.PreloadedModule). The serving core registers its screens at once.
func (a *App) LoadDemoModule(ctx context.Context, file []byte) (DemoModuleResult, error) {
	if a.ext == nil || a.ext.Modules == nil {
		return DemoModuleResult{}, errors.New("core: the module runtime is not open")
	}
	ctx = demo.WithSetup(ctx)
	admin, err := a.firstAdmin(ctx)
	if err != nil {
		return DemoModuleResult{}, err
	}
	// The admin decides the permissions as on the Modules tab, so the module's token is
	// held to what an admin may grant.
	admin.Source = domain.SourceUI
	v, err := a.ext.Modules.PreloadDemo(ctx, admin, file)
	if err != nil {
		return DemoModuleResult{}, err
	}
	return DemoModuleResult{ID: v.ID, Version: v.Version, Status: v.Status, Enabled: v.Enabled}, nil
}

// demoModuleBodyBytes bounds the local request: a base64 package at the package limit
// plus its JSON wrapper.
func demoModuleBodyBytes() int64 { return marketplace.MaxPackageBytes()/3*4 + 1<<20 }

// localTestInstall precedes browser setup/session gates, but stays inside the
// restore hold. Loopback plus the existing supervisor secret prove host access.
// Requests from the proxy, a browser or a module keep their usual routing.
func (a *App) localTestInstall(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost || (r.URL.Path != LocalTestSetupPath && r.URL.Path != LocalSampleFirmPath && r.URL.Path != LocalDemoModulePath) {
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
	} else if r.URL.Path == LocalDemoModulePath {
		var in DemoModuleInput
		dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, demoModuleBodyBytes()))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil || len(in.Package) == 0 {
			writeErr(w, domain.Invalid("package", "send the signed package file as package"))
			return true
		}
		out, err := a.LoadDemoModule(r.Context(), in.Package)
		if err != nil {
			writeErr(w, err)
			return true
		}
		writeJSON(w, http.StatusOK, out)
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
