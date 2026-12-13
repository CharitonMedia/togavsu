package modules

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

const (
	// A committed disable may still need to lock the login and stop its container.
	pendingDisable = "disable-pending"
	// An unconfirmed drain remains fenced from delete-data across restarts.
	unconfirmedDisable = "disable-unconfirmed"
)

// These are fixed lifecycle safeguards, documented in the backup format.
func moduleDrainTimeout() time.Duration    { return 3 * time.Minute }
func moduleRecoveryTimeout() time.Duration { return 30 * time.Second }

// A reversible preparation must be durable before asking a module to drain or
// touching its login/container. A stop phase is recorded only after a confirmed
// drain (for a data-bearing module). The checked backup and the removal state
// replace the intent atomically; recovery never performs deletion.
func (s *Service) preparation(ctx context.Context, id string) (string, error) {
	var state string
	err := s.q(ctx).QueryRowContext(ctx, `SELECT uninstall_prepare FROM core.modules WHERE id = $1`, id).Scan(&state)
	return state, err
}

func (s *Service) setPreparation(ctx context.Context, id, state string) error {
	_, err := s.q(ctx).ExecContext(ctx, `UPDATE core.modules SET uninstall_prepare = $1 WHERE id = $2`, state, id)
	return err
}

// drainForStop asks the installed module to acknowledge its write hold before
// the database sessions or container are stopped.
func (s *Service) drainForStop(ctx context.Context, id, op string) error {
	targets := []string{id}
	results, err := s.Quiesce(ctx, QuiesceActionQuiesce, op, targets)
	if err != nil {
		return err
	}
	if len(results) != len(targets) || results[0].Module != id || results[0].State != QuiesceQuiet {
		return fmt.Errorf("module %s did not confirm its writes had drained: %v", id, results)
	}
	return nil
}

func (s *Service) resumePreparation(ctx context.Context, id, op string) error {
	targets := []string{id}
	results, err := s.Quiesce(ctx, QuiesceActionResume, op, targets)
	if err != nil {
		return err
	}
	if len(results) != len(targets) || results[0].Module != id || results[0].State != QuiesceResumed {
		return fmt.Errorf("module %s did not confirm that its write hold ended: %v", id, results)
	}
	return nil
}

// recoverPreparation runs under the module lifecycle lease and s.mu. The runtime
// must verify restore holds and deployment identity before starting a stopped
// container. In the pause phase there was no stop or login lock to undo.
func (s *Service) recoverPreparation(ctx context.Context, r modRow, state string) error {
	if state == "" || state == unconfirmedDisable {
		return nil
	}
	if state == pendingDisable {
		if r.Enabled || r.Status != StatusDisabled {
			return errors.New("invalid pending disable state")
		}
		lockErr := s.schemas.Lock(ctx, r.ID)
		var stopErr error
		if s.d.Runtime != nil {
			stopErr = s.d.Runtime.Stop(ctx, r.ID)
		}
		if err := errors.Join(lockErr, stopErr); err != nil {
			return err
		}
		return s.setPreparation(ctx, r.ID, unconfirmedDisable)
	}
	if !r.Enabled || r.Status != StatusInstalled {
		return s.setPreparation(ctx, r.ID, "")
	}
	phase, op, ok := strings.Cut(state, ":")
	if !ok || op == "" || (phase != "pause" && phase != "stop") {
		return errors.New("invalid uninstall preparation state")
	}
	if phase == "stop" {
		if err := s.matchLogin(ctx, r); err != nil {
			return fmt.Errorf("unlock its database login: %w", err)
		}
		if s.d.Runtime != nil {
			pkg, err := s.loadPackage(ctx, r.PackageID)
			if err != nil {
				return err
			}
			dep, err := s.deployment(ctx, r, pkg.Manifest)
			if err != nil {
				return err
			}
			recoverer, ok := s.d.Runtime.(PreparedRecoverer)
			if !ok {
				return errors.New("start its container: runtime does not support safe uninstall recovery")
			}
			if err := recoverer.RecoverPrepared(ctx, dep); err != nil {
				return fmt.Errorf("start its container: %w", err)
			}
		}
	}
	if s.keepsData(ctx, r) {
		if err := s.resumePreparation(ctx, r.ID, op); err != nil {
			return err
		}
	}
	return s.setPreparation(ctx, r.ID, "")
}

// recoverPreparedUninstall is also called immediately after a failed request. A
// failure leaves the durable marker for the next background reconciliation.
func (s *Service) recoverPreparedUninstall(ctx context.Context, r modRow) error {
	ctx, cancel := context.WithTimeout(ctx, moduleRecoveryTimeout())
	defer cancel()
	state, err := s.preparation(ctx, r.ID)
	if err != nil || state == "" || state == unconfirmedDisable {
		return err
	}
	if l, ok := s.d.Runtime.(Leaser); ok {
		leased, release, err := l.Lease(ctx)
		if err != nil {
			return err
		}
		defer release()
		ctx = leased
	}
	// A restore can replace the row or the intent while the lease is being taken.
	current, err := s.row(ctx, r.ID)
	if err != nil {
		return err
	}
	currentState, err := s.preparation(ctx, r.ID)
	if err != nil {
		return err
	}
	if current != r || currentState != state {
		return errors.New("module or preparation changed while acquiring the lifecycle lease")
	}
	return s.recoverPreparation(ctx, r, state)
}

// RecoverPreparedUninstalls is run by the background module service after the
// restore hold has ended. It never completes a destructive operation; the admin
// must request that again. Retry unresolved recovery on each pump interval.
func (s *Service) RecoverPreparedUninstalls(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	rows, err := s.q(ctx).QueryContext(ctx, `SELECT id FROM core.modules WHERE uninstall_prepare <> '' AND uninstall_prepare <> $1 ORDER BY id`, unconfirmedDisable)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		r, err := s.row(ctx, id)
		if err == nil {
			err = s.recoverPreparedUninstall(ctx, r)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}

// prepareEnabledDelete runs under the lease so a competing backup cannot resume
// the module between the drain and the stop. Its caller releases the lease before
// calling the supervisor's full-backup operation or running the returned undo.
func (s *Service) prepareEnabledDelete(ctx context.Context, r modRow) (func(), error) {
	ctx, cancel := context.WithTimeout(ctx, moduleDrainTimeout())
	defer cancel()
	id, err := domain.NewID()
	if err != nil {
		return nil, err
	}
	op := "uninstall-" + string(id)
	if err := s.setPreparation(ctx, r.ID, "pause:"+op); err != nil {
		return nil, err
	}
	undo := func() {
		recoveryCtx := context.WithoutCancel(ctx)
		if err := s.recoverPreparedUninstall(recoveryCtx, r); err != nil {
			log.Printf("modules: recover interrupted uninstall of %s: %v", r.ID, err)
			body := "An uninstall of the module " + r.ID + " stopped before it deleted anything, and Togavsu couldn't put the module back as it was: " + err.Error() + ". Its recovery intent is saved; it will retry after the running maintenance ends."
			noticeCtx, cancel := context.WithTimeout(recoveryCtx, moduleRecoveryTimeout())
			defer cancel()
			if err := s.tellAdmins(noticeCtx, r.ID, "Module "+r.ID+" needs a hand after a stopped uninstall", body); err != nil {
				log.Printf("modules: email the admins about %s: %v", r.ID, err)
			}
		}
	}
	if s.keepsData(ctx, r) {
		if err := s.drainForStop(ctx, r.ID, op); err != nil {
			return undo, err
		}
	}
	if err := s.setPreparation(ctx, r.ID, "stop:"+op); err != nil {
		return undo, err
	}
	exists, err := s.schemas.SchemaExists(ctx, r.ID)
	if err != nil {
		return undo, err
	}
	if exists && r.DataQuietSince == int64(zero) {
		if err := s.schemas.Lock(ctx, r.ID); err != nil {
			return undo, err
		}
	}
	if s.d.Runtime != nil {
		if err := s.d.Runtime.Stop(ctx, r.ID); err != nil {
			return undo, fmt.Errorf("stop the module: %w", err)
		}
	}
	return undo, nil
}
