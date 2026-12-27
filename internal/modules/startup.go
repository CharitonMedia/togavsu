package modules

import (
	"context"
	"errors"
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
	ctx, cancel := context.WithTimeout(ctx, moduleRecoveryTimeout())
	defer cancel()
	h, err := reporter.Health(ctx, module)
	return h, true, err
}

func healthRunning(h ModuleHealth) bool {
	return h.State == "running" || h.State == "healthy"
}

func healthStarting(h ModuleHealth) bool {
	return h.State == "starting"
}

func healthFailed(h ModuleHealth) bool {
	switch h.State {
	case "missing", "exited", "dead", "unhealthy", "failed", "created", "paused", "removing":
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

func laterStamp(now, prev int64) int64 {
	if now <= prev {
		return prev + 1
	}
	return now
}

// persistReconcile writes startup_state and startup_error from a health read.
// It leaves updated_at unchanged so Get and List cannot steal a bring-up epoch,
// and it matches the startup fields it read so a stale reader cannot overwrite
// a deploy outcome that committed after that read.
func (s *Service) persistReconcile(ctx context.Context, r modRow, startup, startupError string) (modRow, error) {
	res, err := s.q(ctx).ExecContext(ctx, `UPDATE core.modules SET startup_state = $1, startup_error = $2 WHERE id = $3 AND updated_at = $4 AND status = $5 AND enabled = 1 AND startup_state = $6 AND startup_error = $7`,
		startup, startupError, r.ID, r.UpdatedAt, StatusInstalled, r.StartupState, r.StartupError)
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
		return fresh, nil
	}
	r.StartupState, r.StartupError = startup, startupError
	return r, nil
}

// markAttemptStart records that this bring-up owns the row and advances the
// lifecycle epoch so a later retry of the same package gets a distinct updated_at.
func (s *Service) markAttemptStart(ctx context.Context, r *modRow) (bool, error) {
	at := laterStamp(s.now().UnixMicro(), r.UpdatedAt)
	res, err := s.q(ctx).ExecContext(ctx, `UPDATE core.modules SET startup_state = $1, startup_error = $2, updated_at = $3 WHERE id = $4 AND updated_at = $5 AND status = $6 AND enabled = 1`,
		StartupStarting, "", at, r.ID, r.UpdatedAt, StatusInstalled)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == int64(zero) {
		fresh, rerr := s.row(ctx, r.ID)
		if rerr != nil {
			return false, rerr
		}
		*r = fresh
		return false, nil
	}
	r.StartupState, r.StartupError, r.UpdatedAt = StartupStarting, "", at
	return true, nil
}

// HoldBringUpCommit, when set, runs after bring-up has read the module row and
// before it writes the deploy outcome. Tests overlap Get or List with that write.
// Production leaves it nil.
var HoldBringUpCommit func()

// persistBringUp stores the bring-up outcome and registration warnings in one
// write and advances updated_at. The compare-and-swap is the attempt epoch, so a
// concurrent Get or List cannot drop the deploy error and an older Enable cannot
// touch a newer retry.
func (s *Service) persistBringUp(ctx context.Context, started modRow, warnings, startup, startupError string) error {
	return s.commit(ctx, func(ctx context.Context) error {
		if HoldBringUpCommit != nil {
			if _, err := s.row(ctx, started.ID); err != nil {
				return err
			}
			HoldBringUpCommit()
		}
		fresh, err := s.row(ctx, started.ID)
		if err != nil {
			return err
		}
		if fresh.UpdatedAt != started.UpdatedAt || fresh.Status != StatusInstalled || !fresh.Enabled {
			return nil
		}
		joined := joinAlerts(fresh.LastError, warnings)
		at := laterStamp(s.now().UnixMicro(), started.UpdatedAt)
		res, err := s.q(ctx).ExecContext(ctx, `UPDATE core.modules SET startup_state = $1, startup_error = $2, last_error = $3, updated_at = $4 WHERE id = $5 AND updated_at = $6 AND status = $7 AND enabled = 1`,
			startup, startupError, joined, at, started.ID, started.UpdatedAt, StatusInstalled)
		if err != nil {
			return err
		}
		_, err = res.RowsAffected()
		return err
	})
}

func (s *Service) markStartup(ctx context.Context, r *modRow, startup, startupError string) error {
	next, err := s.persistReconcile(ctx, *r, startup, startupError)
	*r = next
	return err
}

// reconcile reads supervisor health for an enabled installed module and stores
// running or failed. A module whose deploy is still in flight stays starting.
func (s *Service) reconcile(ctx context.Context, r modRow) modRow {
	if r.Status != StatusInstalled || !r.Enabled || ctx.Err() != nil {
		return r
	}
	if s.deploying(r.ID) {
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
	if !matches {
		// After an interrupted update the previous container may still be
		// healthy or restarting. Neither proves the new version started.
		if r.StartupError == "" {
			detail := wrongVersionDetail(h, r)
			if h.Version == "" {
				detail = "the container version could not be confirmed"
			}
			_ = s.markStartup(ctx, &r, StartupFailed, moduleStartError(r.ID, detail))
		}
		return r
	}
	// A failed reconnect can leave the old, same-version container running
	// with writes held. Its health cannot clear the reconnect failure.
	if r.StartupState == StartupFailed && s.backupPause(r.ID) != nil {
		return r
	}
	if healthRunning(h) {
		if r.StartupState != StartupRunning || r.StartupError != "" {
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
		if r.StartupState != StartupFailed || r.StartupError != detail {
			_ = s.markStartup(ctx, &r, StartupFailed, detail)
		}
	}
	return r
}

func (s *Service) confirmRunning(ctx context.Context, r *modRow) {
	ctx, cancel := finishContext(ctx)
	defer cancel()
	h, ok, err := s.healthOf(ctx, r.ID)
	if !ok || errors.Is(err, ErrSupervisorTooOld) {
		r.StartupState, r.StartupError = StartupRunning, ""
		return
	}
	if err != nil {
		r.StartupState, r.StartupError = StartupFailed, moduleStartError(r.ID, err.Error())
		return
	}
	if healthRunning(h) && versionMatches(h, *r) {
		r.StartupState, r.StartupError = StartupRunning, ""
		return
	}
	if healthStarting(h) && versionMatches(h, *r) {
		r.StartupState, r.StartupError = StartupStarting, ""
		return
	}
	detail := h.Error
	if detail == "" {
		if h.Version != "" && h.Version != r.Version {
			detail = wrongVersionDetail(h, *r)
		} else {
			detail = "container is " + h.State
		}
	}
	r.StartupState, r.StartupError = StartupFailed, moduleStartError(r.ID, detail)
}

func (s *Service) alreadyHealthy(ctx context.Context, r modRow) bool {
	if !r.Enabled || r.Status != StatusInstalled {
		return false
	}
	h, ok, err := s.healthOf(ctx, r.ID)
	if !ok {
		return r.StartupError == "" && (startupOf(r) == StartupRunning || startupOf(r) == StartupStarting)
	}
	// The caller refreshes the returned view. A starting container can still
	// have a previous alert until healthy, but should not be replaced again.
	return err == nil && (healthRunning(h) || healthStarting(h)) && versionMatches(h, r)
}
