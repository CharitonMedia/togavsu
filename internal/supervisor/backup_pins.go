package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// ErrPinned refuses to delete a backup that an unfinished uninstall still relies on.
var ErrPinned = errors.New("an unfinished uninstall still relies on this backup")

// ErrBackupUnreadable is a backup whose archive can't be opened and checked with the
// installation's passphrase.
var ErrBackupUnreadable = errors.New("the backup can't be read back")

// validHolder accepts a pin holder such as "uninstall:billing": lowercase letters,
// digits and . _ : - only, so it can't reach outside the pin list.
func validHolder(h string) bool {
	if h == "" || len(h) > len("uninstall:")+64 {
		return false
	}
	for _, c := range h {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '_', c == ':', c == '-':
		default:
			return false
		}
	}
	return true
}

// pinsLocked reads the holders that pin backup id. The caller holds pinMu, or is
// only reading for a list.
func (s *Store) pinsLocked(id string) ([]string, error) {
	path, err := s.contained(id, ".pins")
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var holders []string
	if err := json.Unmarshal(raw, &holders); err != nil {
		return nil, fmt.Errorf("backup %s pin list: %w", id, err)
	}
	return holders, nil
}

func (s *Store) writePins(id string, holders []string) error {
	path, err := s.contained(id, ".pins")
	if err != nil {
		return err
	}
	if len(holders) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return writeFileAtomic(path, mustJSON(holders), 0o600)
}

// pinnedLocked reports whether anything pins backup id. A pin list that can't be
// read counts as pinned, so a doubt keeps the backup. The caller holds pinMu.
func (s *Store) pinnedLocked(id string) bool {
	holders, err := s.pinsLocked(id)
	return err != nil || len(holders) > 0
}

// Pin keeps backup id out of retention and refuses its delete until every holder
// unpins it. An uninstall that deletes a module's data pins the backup it relies on
// before it deletes anything. Pinning a backup twice for one holder is one pin.
func (s *Store) Pin(id, holder string) error {
	if !validHolder(holder) {
		return fmt.Errorf("pin holder %q: %w", holder, ErrBadRequest)
	}
	held, err := takeLocks(pinsLock(s))
	if err != nil {
		return err
	}
	defer held.release()
	meta, err := s.lookup(id)
	if err != nil {
		return err
	}
	if meta.Deleting || meta.Source != "" {
		return fmt.Errorf("%w: backup %s isn't a usable backup from this installation", ErrBadRequest, id)
	}
	holders, err := s.pinsLocked(id)
	if err != nil {
		return err
	}
	if slices.Contains(holders, holder) {
		return nil
	}
	return s.writePins(id, append(holders, holder))
}

// Unpin drops holder's pin on backup id. A backup or pin that is already gone is
// unpinned.
func (s *Store) Unpin(id, holder string) error {
	if !validHolder(holder) {
		return fmt.Errorf("pin holder %q: %w", holder, ErrBadRequest)
	}
	held, err := takeLocks(pinsLock(s))
	if err != nil {
		return err
	}
	defer held.release()
	if _, err := s.contained(id, ".pins"); err != nil {
		return err
	}
	holders, err := s.pinsLocked(id)
	if err != nil {
		return err
	}
	kept := slices.DeleteFunc(slices.Clone(holders), func(h string) bool { return h == holder })
	if len(kept) == len(holders) {
		return nil
	}
	return s.writePins(id, kept)
}

// refusePinned is the delete's check, made with pinMu held through marking the
// backup as deleting, so no pin lands between the check and the delete.
func (s *Store) refusePinned(id string) error {
	holders, err := s.pinsLocked(id)
	if err != nil {
		return err
	}
	if len(holders) > 0 {
		return fmt.Errorf("%w (%s); finish that uninstall first", ErrPinned, strings.Join(holders, ", "))
	}
	return nil
}

// pinnedIDs lists every pinned backup, for destination retention.
func (s *Store) pinnedIDs() (map[string]bool, error) {
	held, err := takeLocks(pinsLock(s))
	if err != nil {
		return nil, err
	}
	defer held.release()
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, m := range all {
		if s.pinnedLocked(m.ID) {
			out[m.ID] = true
		}
	}
	return out, nil
}

// PinBackup and UnpinBackup run under the module lifecycle lock (the caller's lease,
// or the server's own hold), so a pin never changes while a backup delete or
// retention run reads it.
func (o *Operations) PinBackup(id, holder string) error {
	if o == nil || o.Store == nil {
		return ErrNotFound
	}
	return o.Store.Pin(id, holder)
}

func (o *Operations) UnpinBackup(id, holder string) error {
	if o == nil || o.Store == nil {
		return ErrNotFound
	}
	return o.Store.Unpin(id, holder)
}

// CheckBackup opens backup id with the installation's passphrase and checks its
// manifest and every checksum, the copies of module files included, without
// changing anything. The core calls it before an uninstall deletes a module's data,
// and again on each retry, so nothing is deleted against a backup that can't be
// restored.
func (o *Operations) CheckBackup(ctx context.Context, id string) error {
	if o == nil || o.Store == nil {
		return ErrNotFound
	}
	meta, err := o.Store.lookup(id)
	if err != nil {
		return fmt.Errorf("%w: backup %s: %v", ErrBackupUnreadable, id, err)
	}
	if meta.Deleting || meta.Source != "" {
		return fmt.Errorf("%w: backup %s isn't a usable backup from this installation", ErrBackupUnreadable, id)
	}
	pass, err := o.readPass()
	if err != nil {
		return fmt.Errorf("%w: backup %s can't be opened: %v", ErrBackupUnreadable, id, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := o.Store.Validate(id, pass); err != nil {
		return fmt.Errorf("%w: backup %s: %v", ErrBackupUnreadable, id, err)
	}
	return nil
}
