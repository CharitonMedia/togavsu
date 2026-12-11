package supervisor

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// Carry-over sets and a change of the backup passphrase.
//
// The core writes the Backup passphrase setting to the file the supervisor reads
// (core.PassphraseFile), and the supervisor reads that file again on each use, so
// nothing tells the store that the passphrase changed. The store remembers, in memory
// only, the passphrase its sets are sealed with (known). Each read of the passphrase
// through the store (Save, Load, List) and each backup, restore or update that reads it
// (Operations.snapshotPass calls NotePassphrase) compares the two. On a change it seals
// every set that opens with the old passphrase again with the new one, while it still
// holds the old one, and only then remembers the new one. Backup archives work another
// way: each keeps the passphrase it was made with, and a restore asks for it.
//
// The old passphrase is never written anywhere or logged. A set the store can't open
// with the old one is left as it is: it was sealed with yet another passphrase (the
// passphrase changed while the supervisor was stopped, so it never held the old one),
// or its file is damaged. Load answers such a set with ErrCarryUnreadable, and it opens
// again if the setting goes back to the passphrase it was sealed with.

// ErrCarryUnreadable is a set that doesn't open with the current backup passphrase. It
// is also ErrDecrypt. The API answers it with 409 carryover_unreadable.
var ErrCarryUnreadable error = carryUnreadable{}

type carryUnreadable struct{}

func (carryUnreadable) Error() string {
	return "this carry-over list can't be opened with the current backup passphrase; it opens again if the passphrase goes back to the one in use when the list was saved"
}

func (carryUnreadable) Is(target error) bool { return target == ErrDecrypt }

// NotePassphrase tells the store the current backup passphrase. The first one it hears
// is the one its sets are taken to be sealed with. A different one later seals every
// set that opens with the one before again with pass. A failure is logged and tried
// again on the next call; until then new sets are sealed with the passphrase before,
// so every set the store can open shares one passphrase.
func (s *CarryStore) NotePassphrase(pass string) {
	if s == nil || s.Dir == "" || pass == "" {
		return
	}
	s.rot.RLock()
	same := s.known == pass
	s.rot.RUnlock()
	if same {
		return
	}
	s.rot.Lock()
	defer s.rot.Unlock()
	if s.known == pass {
		return
	}
	if s.known == "" {
		s.known = pass
		return
	}
	n, err := s.resealLocked(s.known, pass)
	if err != nil {
		slog.Warn("carry-over: some lists are still sealed with the backup passphrase before the change; the store tries again on its next read",
			"sealed_again", n, "error", Scrub(err.Error()))
		return
	}
	s.known = pass
	if n > 0 {
		slog.Info("carry-over: lists sealed again with the new backup passphrase", "lists", n)
	}
}

// sealKey is the passphrase to seal and open sets with once pass, the passphrase just
// read, has been noted: the one the store's sets share. The caller holds rot for reading.
func (s *CarryStore) sealKey(pass string) string {
	if s.known != "" {
		return s.known
	}
	return pass
}

// resealLocked seals every set that opens with old again with pass. A set that doesn't
// open with old is left alone. The caller holds rot, so no Save or Load runs meanwhile;
// a Delete may, so each file is written only while it still holds the bytes read.
func (s *CarryStore) resealLocked(old, pass string) (int, error) {
	ents, err := os.ReadDir(s.Dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	var errs []error
	for _, ent := range ents {
		id, ok := strings.CutSuffix(ent.Name(), ".tgco")
		if !ok || !ValidCarryID(id) || !ent.Type().IsRegular() {
			continue
		}
		path := filepath.Join(filepath.Clean(s.Dir), ent.Name())
		s.mu.Lock()
		raw, err := os.ReadFile(path)
		s.mu.Unlock()
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var plain bytes.Buffer
		if err := Decrypt(&plain, bytes.NewReader(raw), old); err != nil {
			// Sealed with pass already, with another passphrase, or damaged.
			continue
		}
		var sealed bytes.Buffer
		if err := Encrypt(&sealed, &plain, pass); err != nil {
			errs = append(errs, err)
			continue
		}
		s.mu.Lock()
		cur, err := os.ReadFile(path)
		switch {
		case os.IsNotExist(err):
			err = nil
		case err == nil && bytes.Equal(cur, raw):
			if err = writeFileAtomic(path, sealed.Bytes(), 0o600); err == nil {
				n++
			}
		}
		s.mu.Unlock()
		if err != nil {
			errs = append(errs, err)
		}
	}
	return n, errors.Join(errs...)
}
