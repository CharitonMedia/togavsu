package modules

import (
	"context"
	"errors"
	"log"
	"strings"
)

// keeper is the backup service's pins and read-back, when it has them.
func (s *Service) keeper() (BackupKeeper, bool) {
	k, ok := s.d.Backups.(BackupKeeper)
	return k, ok
}

// pinBackup pins the backup module's delete-data uninstall relies on, so retention
// and backup delete leave it until the uninstall is done. A supervisor from before
// pins has none to take.
func (s *Service) pinBackup(ctx context.Context, module, backup string) error {
	k, ok := s.keeper()
	if !ok {
		return nil
	}
	err := whenFree(module, "pin its backup", func() error { return k.Pin(ctx, backup, UninstallPin(module)) })
	if errors.Is(err, ErrSupervisorTooOld) {
		return nil
	}
	return err
}

// unpinBackup drops the pin once the uninstall no longer relies on the backup. A pin
// left by a failure here is dropped the next time the core starts.
func (s *Service) unpinBackup(ctx context.Context, module, backup string) {
	k, ok := s.keeper()
	if !ok {
		return
	}
	ctx = context.WithoutCancel(ctx)
	err := whenFree(module, "unpin its backup", func() error { return k.Unpin(ctx, backup, UninstallPin(module)) })
	if err != nil && !errors.Is(err, ErrSupervisorTooOld) {
		log.Printf("modules: unpin backup %s for %s: %v", backup, module, err)
	}
}

// checkBackup reads the whole backup back before an uninstall deletes anything
// against it, on a retry too, the module's files and schema alike.
func (s *Service) checkBackup(ctx context.Context, backup string) error {
	k, ok := s.keeper()
	if !ok {
		return nil
	}
	err := k.Check(ctx, backup)
	if errors.Is(err, ErrSupervisorTooOld) {
		return nil
	}
	return err
}

// ReleaseStalePins drops each uninstall pin no unfinished uninstall still relies
// on: one left when the core stopped between an uninstall's last step and its
// unpin, or one a restore made stale by bringing back a record from before it.
// The core runs it in the background when it starts.
func (s *Service) ReleaseStalePins(ctx context.Context) error {
	k, ok := s.keeper()
	if !ok {
		return nil
	}
	all, err := k.List(ctx)
	if errors.Is(err, ErrSupervisorTooOld) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, b := range all {
		for _, holder := range b.Pins {
			module, ok := strings.CutPrefix(holder, uninstallPinPrefix)
			if !ok {
				continue
			}
			if err := s.releaseIfStale(ctx, module, b.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) releaseIfStale(ctx context.Context, module, backup string) error {
	// Uninstall pins before it saves the backup on the module's record, both under
	// s.mu, so the record read here can't be one from between the two.
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.row(ctx, module)
	if err != nil && !isNotFound(err) {
		return err
	}
	if err == nil && r.Status == StatusUninstalling && r.DeleteBackupID == backup {
		return nil
	}
	k, _ := s.keeper()
	// This runs with the core's background context, so shutdown ends the wait.
	err = whenFree(module, "unpin its backup", func() error { return k.Unpin(ctx, backup, UninstallPin(module)) })
	if errors.Is(err, ErrSupervisorTooOld) {
		return nil
	}
	return err
}
