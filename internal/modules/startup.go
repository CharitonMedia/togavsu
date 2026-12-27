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
	Module  string `json:"module"`
	State   string `json:"state"`
	Error   string `json:"error,omitempty"`
	Version string `json:"version,omitempty"`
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
		if r.StartupError != "" {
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

func healthStarting(h ModuleHealth) bool {
	return h.State == "starting" || h.State == "created"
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

func joinAlerts(parts ...string) string {
	var out []string
	seen := map[string]bool{}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" || seen[part] {
			continue
		}
		seen[part] = true
		out = append(out, part)
	}
	return strings.Join(out, "; ")
}

func combinedLastError(r modRow) string {
	return joinAlerts(r.LastError, r.StartupError)
}

func recoveringStartup(r modRow) bool {
	return r.StartupState == StartupFailed || r.StartupState == StartupStarting || r.StartupError != ""
}

func versionMatches(h ModuleHealth, r modRow) bool {
	if recoveringStartup(r) {
		return h.Version != "" && h.Version == r.Version
	}
	return h.Version == "" || h.Version == r.Version
}

func wrongVersionDetail(h ModuleHealth, r modRow) string {
	return "running container is version " + h.Version + ", not " + r.Version
}

func finishContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), moduleRecoveryTimeout())
}

func (s *Service) deploying(id string) bool {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	g := s.gates[id]
	return g != nil && len(g.changing) > 0
}

// persistStartup writes startup_state and startup_error without rewriting the rest
// of the module row. The write is a compare-and-swap on version and updated_at so
// a stale health read cannot overwrite a newer deploy.
func (s *Service) persistStartup(ctx context.Context, r modRow, startup, startupError string) (modRow, error) {
	kept := r.LastError
	if r.UpdatedAt == int64(zero) {
		fresh, err := s.row(ctx, r.ID)
		if err != nil {
			return r, err
		}
		if fresh.Version == r.Version && fresh.PackageID == r.PackageID {
			fresh.LastError = joinAlerts(kept, fresh.LastError)
		}
		r = fresh
	}
	at := s.now().UnixMicro()
	res, err := s.q(ctx).ExecContext(ctx, `UPDATE core.modules SET startup_state = $1, startup_error = $2, updated_at = $3 WHERE id = $4 AND version = $5 AND updated_at = $6`,
		startup, startupError, at, r.ID, r.Version, r.UpdatedAt)
	if err != nil {
		return r, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return r, err
	}
	if n == int64(zero) {
		fresh, rerr := s.row(ctx, r.ID)
		if rerr != nil {
			return r, rerr
		}
		if fresh.Version == r.Version && fresh.PackageID == r.PackageID {
			fresh.LastError = joinAlerts(kept, fresh.LastError)
		}
		return fresh, nil
	}
	r.StartupState, r.StartupError, r.UpdatedAt = startup, startupError, at
	return r, nil
}

func sameBringUp(fresh, started modRow) bool {
	return fresh.Status == StatusInstalled && fresh.Enabled && fresh.Version == started.Version && fresh.PackageID == started.PackageID
}

// persistLastError writes last_error for the same installed module version.
// It leaves startup_state and startup_error alone so a concurrent reconcile
// stays visible, and it skips a row that was disabled, uninstalled, or updated.
func (s *Service) persistLastError(ctx context.Context, started modRow, lastError string) error {
	for attempt := zero; attempt < two; attempt++ {
		fresh, err := s.row(ctx, started.ID)
		if err != nil {
			return err
		}
		if !sameBringUp(fresh, started) {
			return nil
		}
		joined := joinAlerts(fresh.LastError, lastError)
		if joined == fresh.LastError {
			return nil
		}
		at := s.now().UnixMicro()
		res, err := s.q(ctx).ExecContext(ctx, `UPDATE core.modules SET last_error = $1, updated_at = $2 WHERE id = $3 AND version = $4 AND package_id = $5 AND status = $6 AND enabled = 1 AND updated_at = $7`,
			joined, at, fresh.ID, fresh.Version, fresh.PackageID, StatusInstalled, fresh.UpdatedAt)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n != int64(zero) {
			return nil
		}
	}
	return nil
}

// persistBringUp stores registration warnings after bring-up. When writeStartup
// is set, it also records the startup result if this bring-up still owns the row.
func (s *Service) persistBringUp(ctx context.Context, started modRow, warnings string, writeStartup bool, startup, startupError string) error {
	return s.commit(ctx, func(ctx context.Context) error {
		fresh, err := s.row(ctx, started.ID)
		if err != nil {
			return err
		}
		if !sameBringUp(fresh, started) {
			return nil
		}
		if writeStartup {
			next, err := s.persistStartup(ctx, fresh, startup, startupError)
			if err != nil {
				return err
			}
			if !sameBringUp(next, started) {
				return nil
			}
		}
		if warnings == "" {
			return nil
		}
		return s.persistLastError(ctx, started, warnings)
	})
}

func (s *Service) markStartup(ctx context.Context, r *modRow, startup, startupError string) error {
	next, err := s.persistStartup(ctx, *r, startup, startupError)
	*r = next
	return err
}

// reconcile reads supervisor health for an enabled installed module and stores
// running or failed. A module whose deploy is still in flight stays starting.
func (s *Service) reconcile(ctx context.Context, r modRow) modRow {
	if r.Status != StatusInstalled || !r.Enabled {
		return r
	}
	if r.StartupState == StartupStarting && s.deploying(r.ID) {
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
	if h.State == "missing" {
		detail := r.StartupError
		if detail == "" {
			detail = moduleStartError(r.ID, "container is missing")
		}
		if r.StartupState != StartupFailed || r.StartupError != detail {
			_ = s.markStartup(ctx, &r, StartupFailed, detail)
		}
		return r
	}
	matches := versionMatches(h, r)
	if !matches && recoveringStartup(r) {
		// Health from a previous or unidentified container cannot settle this deploy.
		return r
	}
	if healthRunning(h) {
		if !matches {
			_ = s.markStartup(ctx, &r, StartupFailed, moduleStartError(r.ID, wrongVersionDetail(h, r)))
		} else if r.StartupState != StartupRunning || r.StartupError != "" {
			_ = s.markStartup(ctx, &r, StartupRunning, "")
		}
		return r
	}
	if healthStarting(h) {
		if r.StartupState != StartupStarting {
			_ = s.markStartup(ctx, &r, StartupStarting, r.StartupError)
		}
		return r
	}
	if healthFailed(h) {
		detail := r.StartupError
		if detail == "" {
			runtime := h.Error
			if runtime == "" {
				runtime = "container is " + h.State
			}
			detail = moduleStartError(r.ID, runtime)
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
	ctx, cancel := finishContext(ctx)
	defer cancel()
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
	if healthRunning(h) && versionMatches(h, *r) {
		return s.markStartup(ctx, r, StartupRunning, "")
	}
	if healthStarting(h) && versionMatches(h, *r) {
		return s.markStartup(ctx, r, StartupStarting, "")
	}
	detail := h.Error
	if detail == "" {
		if h.Version != "" && h.Version != r.Version {
			detail = wrongVersionDetail(h, *r)
		} else {
			detail = "container is " + h.State
		}
	}
	msg := moduleStartError(r.ID, detail)
	_ = s.markStartup(ctx, r, StartupFailed, msg)
	return fmt.Errorf("%s", msg)
}

func (s *Service) alreadyHealthy(ctx context.Context, r modRow) bool {
	r = s.reconcile(ctx, r)
	if !r.Enabled || r.Status != StatusInstalled {
		return false
	}
	state := startupOf(r)
	if state != StartupRunning && state != StartupStarting {
		return false
	}
	if r.StartupError != "" {
		return false
	}
	h, ok, err := s.healthOf(ctx, r.ID)
	if !ok {
		return true
	}
	if err != nil {
		return false
	}
	if !(healthRunning(h) || healthStarting(h)) {
		return false
	}
	return versionMatches(h, r)
}
