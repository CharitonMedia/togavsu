package modules

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Startup states reported beside the contract status. They distinguish a module
// that is waiting for permission, installed, still starting, actually running,
// or failed after a start.
const (
	StartupPending   = "pending_approval"
	StartupInstalled = "installed"
	StartupStarting  = "starting"
	StartupRunning   = "running"
	StartupFailed    = "failed"
)

// ModuleHealth is the supervisor's view of one module container.
type ModuleHealth struct {
	Module string `json:"module"`
	State  string `json:"state"`
	Error  string `json:"error,omitempty"`
}

// HealthReporter reads a module container's current health. The supervisor
// client and the test runtime implement it. A runtime that does not is treated
// as running after a successful Deploy.
type HealthReporter interface {
	Health(ctx context.Context, module string) (ModuleHealth, error)
}

func startupOf(r modRow) string {
	switch r.Status {
	case StatusAwaiting:
		return StartupPending
	case StatusDisabled, StatusUninstalling, StatusRemoved, StatusCancelled:
		return StartupInstalled
	case StatusInstalled:
		if r.StartupState == StartupStarting || r.StartupState == StartupRunning || r.StartupState == StartupFailed || r.StartupState == StartupInstalled {
			return r.StartupState
		}
		if r.LastError != "" {
			return StartupFailed
		}
		if r.Enabled {
			return StartupRunning
		}
		return StartupInstalled
	default:
		return r.Status
	}
}

func (s *Service) healthOf(ctx context.Context, module string) (ModuleHealth, bool, error) {
	reporter, ok := s.d.Runtime.(HealthReporter)
	if !ok || s.d.Runtime == nil {
		return ModuleHealth{}, false, nil
	}
	h, err := reporter.Health(ctx, module)
	return h, true, err
}

func healthRunning(h ModuleHealth) bool {
	return h.State == "running" || h.State == "healthy"
}

func healthFailed(h ModuleHealth) bool {
	switch h.State {
	case "missing", "exited", "dead", "unhealthy", "failed":
		return true
	}
	return false
}

func moduleStartError(id, detail string) string {
	detail = strings.TrimSpace(detail)
	if detail == "" {
		detail = "the container is not running"
	}
	return id + " didn't start: " + detail
}

func startFailure(err string) bool {
	return strings.Contains(err, "didn't start") || strings.HasPrefix(err, "container:")
}

// persistStartup writes startup_state and last_error without rewriting the rest
// of the module row, so a health reconcile cannot clobber a concurrent change.
func (s *Service) persistStartup(ctx context.Context, id, startup, lastError string) error {
	_, err := s.q(ctx).ExecContext(ctx, `UPDATE core.modules SET startup_state = $1, last_error = $2, updated_at = $3 WHERE id = $4`,
		startup, lastError, s.now().UnixMicro(), id)
	return err
}

func (s *Service) markStartup(ctx context.Context, r *modRow, startup, lastError string) error {
	r.StartupState, r.LastError = startup, lastError
	return s.persistStartup(ctx, r.ID, startup, lastError)
}

// reconcile reads supervisor health for an enabled installed module and stores
// running or failed. A module that is still starting in this process is left
// alone so a delayed pull stays visible as starting.
func (s *Service) reconcile(ctx context.Context, r modRow) modRow {
	if r.Status != StatusInstalled || !r.Enabled {
		return r
	}
	if r.StartupState == StartupStarting {
		return r
	}
	h, ok, err := s.healthOf(ctx, r.ID)
	if !ok {
		return r
	}
	if err != nil {
		// An older supervisor, or one that cannot be reached, leaves the stored
		// startup as it is. A missing container is reported as health, not as a
		// transport error.
		return r
	}
	if healthRunning(h) {
		// A live container does not hide a help, widget, or update error. Only a
		// previous start or health failure is cleared once the container is up.
		if r.LastError != "" && !startFailure(r.LastError) {
			return r
		}
		if r.StartupState != StartupRunning || r.LastError != "" {
			_ = s.markStartup(ctx, &r, StartupRunning, "")
		}
		return r
	}
	if healthFailed(h) || h.State == "created" || h.State == "starting" {
		detail := r.LastError
		if detail == "" {
			detail = h.Error
			if detail == "" {
				detail = "container is " + h.State
			}
			detail = moduleStartError(r.ID, detail)
		}
		_ = s.markStartup(ctx, &r, StartupFailed, detail)
	}
	return r
}

func (s *Service) reconcileAll(ctx context.Context) {
	mods, err := s.Enabled(ctx)
	if err != nil {
		return
	}
	for _, in := range mods {
		r, err := s.row(ctx, in.ID)
		if err != nil {
			continue
		}
		s.reconcile(ctx, r)
	}
}

func (s *Service) confirmRunning(ctx context.Context, r *modRow) error {
	h, ok, err := s.healthOf(ctx, r.ID)
	if !ok {
		return s.markStartup(ctx, r, StartupRunning, "")
	}
	if err != nil {
		if errors.Is(err, ErrSupervisorTooOld) {
			return s.markStartup(ctx, r, StartupRunning, "")
		}
		msg := moduleStartError(r.ID, err.Error())
		_ = s.markStartup(ctx, r, StartupFailed, msg)
		return errors.New(msg)
	}
	if healthRunning(h) {
		return s.markStartup(ctx, r, StartupRunning, "")
	}
	detail := h.Error
	if detail == "" {
		detail = "container is " + h.State
	}
	msg := moduleStartError(r.ID, detail)
	_ = s.markStartup(ctx, r, StartupFailed, msg)
	return fmt.Errorf("%s", msg)
}
