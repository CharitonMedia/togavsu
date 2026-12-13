package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// quiesceRecordName is the file in the backup folder that names each module a backup
// asked to finish its work and hold its writes, until the module answers that it
// writes again. It is written before the ask goes out, so a supervisor that stops
// between the two finds on its next start which modules to wake, and for which backup.
const quiesceRecordName = "module-quiesce.state"

// quiesceEntry is one module a backup left holding its writes.
type quiesceEntry struct {
	Backup string    `json:"backup"`
	Module string    `json:"module"`
	Since  time.Time `json:"since"`
	// Older supervisors used Mailed for either notice. Honor it for the pause
	// notice, but still allow an alert about a module that cannot save.
	Mailed       bool `json:"mailed,omitempty"`
	PauseMailed  bool `json:"pause_mailed,omitempty"`
	ResumeMailed bool `json:"resume_mailed,omitempty"`
}

func (s *Store) quiesceRecordPath() string {
	return filepath.Join(s.Dir, quiesceRecordName)
}

// readQuiesceRecord returns the modules still marked as holding their writes. No file
// means none.
func (s *Store) readQuiesceRecord() ([]quiesceEntry, error) {
	raw, err := os.ReadFile(s.quiesceRecordPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []quiesceEntry
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("module quiesce record: %w", err)
	}
	return out, nil
}

// writeQuiesceRecord replaces the record and syncs it to disk before it returns. An
// empty record removes the file.
func (s *Store) writeQuiesceRecord(entries []quiesceEntry) error {
	path := s.quiesceRecordPath()
	if len(entries) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDir(s.Dir)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Backup != entries[j].Backup {
			return entries[i].Backup < entries[j].Backup
		}
		return entries[i].Module < entries[j].Module
	})
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return syncDir(s.Dir)
}

// changeQuiesceRecord reads the record, applies change, and writes it back, all under
// the record's lock.
func (s *Store) changeQuiesceRecord(change func([]quiesceEntry) []quiesceEntry) error {
	s.quiesceGate.rec.Lock()
	defer s.quiesceGate.rec.Unlock()
	entries, err := s.readQuiesceRecord()
	if err != nil {
		return err
	}
	return s.writeQuiesceRecord(change(entries))
}

// markQuiesced records that backup is about to ask mods to hold their writes.
func (s *Store) markQuiesced(backup string, mods []string) error {
	since := s.now().UTC()
	return s.changeQuiesceRecord(func(entries []quiesceEntry) []quiesceEntry {
		have := map[string]bool{}
		for _, e := range entries {
			have[e.Backup+"\x00"+e.Module] = true
		}
		for _, m := range mods {
			if !have[backup+"\x00"+m] {
				entries = append(entries, quiesceEntry{Backup: backup, Module: m, Since: since})
			}
		}
		return entries
	})
}

// markResumed drops mods from backup's entries once each has answered that it
// writes again.
func (s *Store) markResumed(backup string, mods []string) error {
	done := map[string]bool{}
	for _, m := range mods {
		done[m] = true
	}
	return s.changeQuiesceRecord(func(entries []quiesceEntry) []quiesceEntry {
		var keep []quiesceEntry
		for _, e := range entries {
			if e.Backup == backup && done[e.Module] {
				continue
			}
			keep = append(keep, e)
		}
		return keep
	})
}

// moveQuiesce records the next hold after the first one was released, before
// sending the next request. Restart recovery uses the ID of the actual hold.
func (s *Store) moveQuiesce(from, to, module string) error {
	found := false
	err := s.changeQuiesceRecord(func(entries []quiesceEntry) []quiesceEntry {
		for i := range entries {
			if entries[i].Backup == from && entries[i].Module == module {
				found = true
				entries[i].Backup = to
			}
		}
		return entries
	})
	if err == nil && !found {
		return errors.New("previous module hold is missing from the recovery record")
	}
	return err
}

// notifyQuiesce queues a notice before recording delivery. The record lock
// serializes recovery and backup cleanup so they cannot both queue the same notice.
func (s *Store) notifyQuiesce(ctx context.Context, hold, module, subject, body string, resume bool) error {
	s.quiesceGate.rec.Lock()
	defer s.quiesceGate.rec.Unlock()
	entries, err := s.readQuiesceRecord()
	if err != nil {
		return err
	}
	for i := range entries {
		e := &entries[i]
		if e.Backup != hold || e.Module != module {
			continue
		}
		sent := &e.PauseMailed
		if resume {
			sent = &e.ResumeMailed
		}
		if *sent || (!resume && e.Mailed) {
			return nil
		}
		if err := s.Outbox.Notify(ctx, subject, body); err != nil {
			return err
		}
		*sent = true
		return s.writeQuiesceRecord(entries)
	}
	return nil
}

// quiescedEntries returns the record's entries for backup, keyed by module.
func (s *Store) quiescedEntries(backup string) map[string]quiesceEntry {
	s.quiesceGate.rec.Lock()
	defer s.quiesceGate.rec.Unlock()
	entries, _ := s.readQuiesceRecord()
	out := map[string]quiesceEntry{}
	for _, e := range entries {
		if e.Backup == backup {
			out[e.Module] = e
		}
	}
	return out
}
