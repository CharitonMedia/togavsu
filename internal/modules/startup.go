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
		if r.LastError != "" && startFailure(r.LastError) {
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

func alertParts(err string) []string {
	err = strings.TrimSpace(err)
	if err == "" {
		return nil
	}
	return strings.Split(err, "; ")
}

func runtimeAlertPart(part string) bool {
	part = strings.TrimSpace(part)
	if part == "" {
		return false
	}
	switch {
	case strings.HasPrefix(part, "container:"):
		return true
	case strings.Contains(part, "didn't start"):
		return true
	case strings.HasPrefix(part, "Togavsu couldn't download"):
		return true
	case strings.Contains(part, "container exited"), strings.Contains(part, "container is "):
		return true
	}
	return false
}

func startFailure(err string) bool {
	for _, part := range alertParts(err) {
		if runtimeAlertPart(part) {
			return true
		}
	}
	return false
}

func keepNonRuntime(err string) string {
	var keep []string
	for _, part := range alertParts(err) {
		if !runtimeAlertPart(part) {
			keep = append(keep, part)
		}
	}
	return strings.Join(keep, "; ")
}

func joinAlerts(parts ...string) string {
	var out []string
	seen := map[string]bool{}
	for _, part := range parts {
		for _, p := range alertParts(part) {
			if seen[p] {
				continue
			}
			seen[p] = true
			out = append(out, p)
		}
	}
	return strings.Join(out, "; ")
}

func versionMatches(h ModuleHealth, r modRow) bool {
	return h.Version == "" || h.Version == r.Version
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
	if healthRunning(h) && versionMatches(h, r) {
		kept := keepNonRuntime(r.LastError)
		if r.StartupState != StartupRunning || r.LastError != kept {
			_ = s.markStartup(ctx, &r, StartupRunning, kept)
		}
		return r
	}
	if healthRunning(h) && !versionMatches(h, r) {
		detail := r.LastError
		if detail == "" {
			detail = moduleStartError(r.ID, "running container is version "+h.Version+", not "+r.Version)
		}
		_ = s.markStartup(ctx, &r, StartupFailed, detail)
		return r
	}
	if healthStarting(h) {
		kept := r.LastError
		if r.StartupState != StartupStarting {
			_ = s.markStartup(ctx, &r, StartupStarting, kept)
		}
		return r
	}
	if healthFailed(h) {
		detail := r.LastError
		if keepNonRuntime(detail) == detail || detail == "" {
			runtime := h.Error
			if runtime == "" {
				runtime = "container is " + h.State
			}
			detail = joinAlerts(keepNonRuntime(r.LastError), moduleStartError(r.ID, runtime))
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
	kept := keepNonRuntime(r.LastError)
	h, ok, err := s.healthOf(ctx, r.ID)
	if !ok {
		return s.markStartup(ctx, r, StartupRunning, kept)
	}
	if err != nil {
		if errors.Is(err, ErrSupervisorTooOld) {
			return s.markStartup(ctx, r, StartupRunning, kept)
		}
		msg := joinAlerts(kept, moduleStartError(r.ID, err.Error()))
		_ = s.markStartup(ctx, r, StartupFailed, msg)
		return errors.New(msg)
	}
	if healthRunning(h) && versionMatches(h, *r) {
		return s.markStartup(ctx, r, StartupRunning, kept)
	}
	if healthStarting(h) {
		return s.markStartup(ctx, r, StartupStarting, kept)
	}
	detail := h.Error
	if detail == "" {
		if h.Version != "" && h.Version != r.Version {
			detail = "running container is version " + h.Version + ", not " + r.Version
		} else {
			detail = "container is " + h.State
		}
	}
	msg := joinAlerts(kept, moduleStartError(r.ID, detail))
	_ = s.markStartup(ctx, r, StartupFailed, msg)
	return fmt.Errorf("%s", msg)
}

func (s *Service) alreadyHealthy(ctx context.Context, r modRow) bool {
	r = s.reconcile(ctx, r)
	if !r.Enabled || r.Status != StatusInstalled || startupOf(r) != StartupRunning {
		return false
	}
	if startFailure(r.LastError) {
		return false
	}
	h, ok, err := s.healthOf(ctx, r.ID)
	if !ok {
		return true
	}
	if err != nil {
		return false
	}
	return healthRunning(h) && versionMatches(h, r)
}
