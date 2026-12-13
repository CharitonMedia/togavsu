package supervisor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// CarryStore keeps carry-over sets on the backup volume, in CarryDir(<backup dir>).
// Store.List, Store.Prune and the publication and plaintext sweeps read only the
// backup directory's files (canonical backup ids and their suffixes), so the
// subdirectory is never listed, pruned or removed with the backups.
//
// Each set has three files:
//   - <id>.tgco is the CarrySet as JSON, encrypted with the backup passphrase in the
//     backup archive format (Encrypt). It holds the rows staff saved.
//   - <id>.meta.json is a plaintext header (CarryMeta): ids, times and counts, so the
//     list never decrypts a set.
//   - <id>.state.json is plaintext CarryState: what the admin did with each item and
//     the bring-back jobs. Ids, statuses and times only, no client data.
//
// Every write is atomic (temp file, fsync, rename, directory fsync). Nothing here
// removes a set except Delete, which only an admin request calls. A change of the
// backup passphrase seals the sets again, and keyring.json keeps the passphrases sets
// are sealed with, sealed with the installer field key, so a change made while the
// supervisor was stopped is recovered after a restart (carryover_store_passphrase.go).
type CarryStore struct {
	// Dir is the carry-over directory, CarryDir(Store.Dir).
	Dir string
	// Passphrase returns the backup passphrase that seals each set.
	Passphrase func() (string, error)
	// Key is the installer field key (Config.FieldKey). The key ring keeps each backup
	// passphrase sets were sealed with, sealed with Key, so a set sealed before a change
	// made while the supervisor was stopped still opens after a restart. Without a
	// 32-byte key the ring keeps no passphrase, only check values.
	Key []byte
	// Outbox gets one notice for each set the store can't open with any passphrase it
	// holds. Nil sends none; the warning is still logged.
	Outbox *Outbox
	mu     sync.Mutex
	// rot is held for writing while sets are sealed again after a passphrase change,
	// and for reading while a set is sealed or opened. known is the passphrase the sets
	// are sealed with, in memory only; knownID is its check value in the key ring, and
	// held says the ring file records it. ring is the key ring once read; it changes
	// only while rot is held for writing.
	rot     sync.RWMutex
	known   string
	knownID string
	held    bool
	ring    *carryRing
	// notified holds the ids of sets already reported as sealed with a passphrase the
	// store no longer holds, so each is reported once while the supervisor runs.
	notified sync.Map
	// failFinish, set only by tests, makes FinishJob fail before it writes.
	failFinish func() error
}

// CarryDir is the carry-over directory under a backup directory.
func CarryDir(backupDir string) string {
	return filepath.Join(backupDir, "carryover")
}

// CarryMeta is a set's plaintext header.
type CarryMeta struct {
	ID        string    `json:"id"`
	RestoreID string    `json:"restore_id"`
	BackupID  string    `json:"backup_id"`
	SafetyID  string    `json:"safety_backup_id"`
	Source    string    `json:"source,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	// Ops counts the items that are listed as work (history rows aside) by Op.
	Ops map[string]int `json:"ops"`
	// History counts audit_log and events rows; HistoryKeys are their item keys and the
	// keys of mirror rows, so the list can leave their marks out of its counts.
	History     int      `json:"history"`
	HistoryKeys []string `json:"history_keys,omitempty"`
	// FileKeys names versions and renditions whose contents may need a backup.
	// A nil list means the header predates this field.
	FileKeys []string `json:"file_keys"`
	// KeyID is the key ring's check value for the backup passphrase the rows are sealed
	// with (carryover_store_passphrase.go). Empty for a set saved before it was kept.
	KeyID string `json:"key_id,omitempty"`
}

// CarryState is what the admin did with a set: item marks by key, and bring-back jobs
// oldest first.
type CarryState struct {
	Marks map[string]CarryMark `json:"marks"`
	Jobs  []CarryJob           `json:"jobs"`
}

// CarryEntry is one set in the list: its header and state.
type CarryEntry struct {
	Meta  CarryMeta
	State CarryState
}

var (
	carrySetID = regexp.MustCompile(`^carry-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$`)
	carryJobID = regexp.MustCompile(`^job-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$`)
)

// ValidCarryID reports whether id is a carry-over set id.
func ValidCarryID(id string) bool { return carrySetID.MatchString(id) }

// ValidCarryJobID reports whether id is a bring-back job id.
func ValidCarryJobID(id string) bool { return carryJobID.MatchString(id) }

func (s *CarryStore) path(id, suffix string) (string, error) {
	if s == nil || s.Dir == "" || !ValidCarryID(id) {
		return "", ErrNotFound
	}
	return filepath.Join(filepath.Clean(s.Dir), id+suffix), nil
}

func (s *CarryStore) pass() (string, error) {
	if s.Passphrase == nil {
		return "", ErrPassphraseRequired
	}
	p, err := s.Passphrase()
	if err != nil {
		return "", err
	}
	if p == "" {
		return "", ErrPassphraseRequired
	}
	s.NotePassphrase(p)
	return p, nil
}

// carryMetaOf is the header of a set.
func carryMetaOf(set CarrySet) CarryMeta {
	m := CarryMeta{ID: set.ID, RestoreID: set.RestoreID, BackupID: set.BackupID, SafetyID: set.SafetyID,
		Source: set.Source, CreatedAt: set.CreatedAt, Ops: map[string]int{}, FileKeys: []string{}}
	for _, it := range set.Items {
		if it.History {
			if !it.Mirror {
				m.History++
			}
			m.HistoryKeys = append(m.HistoryKeys, it.Key)
			continue
		}
		m.Ops[it.Op]++
		if carryWritesObject(it) {
			m.FileKeys = append(m.FileKeys, it.Key)
		}
	}
	return m
}

// Save writes a set: rows first, then its header. A state file already there (a set
// collected again after a supervisor restart) is kept.
func (s *CarryStore) Save(set CarrySet) error {
	rows, err := s.path(set.ID, ".tgco")
	if err != nil {
		return fmt.Errorf("carry-over id %q: %w", set.ID, ErrBadRequest)
	}
	pass, err := s.pass()
	if err != nil {
		return err
	}
	plain, err := json.Marshal(set)
	if err != nil {
		return err
	}
	s.rot.RLock()
	defer s.rot.RUnlock()
	var sealed bytes.Buffer
	if err := Encrypt(&sealed, bytes.NewReader(plain), s.sealKey(pass)); err != nil {
		return err
	}
	head := carryMetaOf(set)
	head.KeyID = s.sealID(pass)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	if err := writeFileAtomic(rows, sealed.Bytes(), 0o600); err != nil {
		return err
	}
	meta, _ := s.path(set.ID, ".meta.json")
	return writeFileAtomic(meta, mustJSON(head), 0o600)
}

// Load returns a set's rows and state. A set that opens only with an earlier backup
// passphrase from the key ring is sealed again with the current one. A set that opens
// with no passphrase the store holds is ErrCarryUnreadable, and the admin gets a notice.
func (s *CarryStore) Load(id string) (CarrySet, CarryState, error) {
	rows, err := s.path(id, ".tgco")
	if err != nil {
		return CarrySet{}, CarryState{}, err
	}
	pass, err := s.pass()
	if err != nil {
		return CarrySet{}, CarryState{}, err
	}
	s.rot.RLock()
	defer s.rot.RUnlock()
	s.mu.Lock()
	raw, err := os.ReadFile(rows)
	if err == nil {
		var st CarryState
		st, err = s.stateLocked(id)
		s.mu.Unlock()
		if err != nil {
			return CarrySet{}, CarryState{}, err
		}
		plain, err := s.openRows(id, raw, pass)
		if err != nil {
			return CarrySet{}, CarryState{}, err
		}
		var set CarrySet
		if err := json.Unmarshal(plain, &set); err != nil {
			return CarrySet{}, CarryState{}, err
		}
		if set.ID != id {
			return CarrySet{}, CarryState{}, ErrNotFound
		}
		return set, st, nil
	}
	s.mu.Unlock()
	if os.IsNotExist(err) {
		return CarrySet{}, CarryState{}, ErrNotFound
	}
	return CarrySet{}, CarryState{}, err
}

// Meta returns a set's header.
func (s *CarryStore) Meta(id string) (CarryMeta, error) {
	path, err := s.path(id, ".meta.json")
	if err != nil {
		return CarryMeta{}, err
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return CarryMeta{}, ErrNotFound
	}
	if err != nil {
		return CarryMeta{}, err
	}
	var m CarryMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return CarryMeta{}, err
	}
	if m.ID != id {
		return CarryMeta{}, ErrNotFound
	}
	return m, nil
}

// State returns a set's state. A set with no state file has none yet.
func (s *CarryStore) State(id string) (CarryState, error) {
	if _, err := s.path(id, ""); err != nil {
		return CarryState{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stateLocked(id)
}

func (s *CarryStore) stateLocked(id string) (CarryState, error) {
	path, err := s.path(id, ".state.json")
	if err != nil {
		return CarryState{}, err
	}
	st := CarryState{Marks: map[string]CarryMark{}}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return CarryState{Marks: map[string]CarryMark{}}, err
	}
	if st.Marks == nil {
		st.Marks = map[string]CarryMark{}
	}
	return st, nil
}

// updateState changes a set's state under the lock and writes it. The set must exist.
func (s *CarryStore) updateState(id string, change func(*CarryState) error) error {
	path, err := s.path(id, ".state.json")
	if err != nil {
		return err
	}
	meta, _ := s.path(id, ".meta.json")
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(meta); err != nil {
		if os.IsNotExist(err) {
			return ErrNotFound
		}
		return err
	}
	st, err := s.stateLocked(id)
	if err != nil {
		return err
	}
	if err := change(&st); err != nil {
		return err
	}
	return writeFileAtomic(path, mustJSON(st), 0o600)
}

// Mark records mark on each key.
func (s *CarryStore) Mark(id string, keys []string, mark CarryMark) error {
	return s.updateState(id, func(st *CarryState) error {
		for _, k := range keys {
			st.Marks[k] = mark
		}
		return nil
	})
}

// Unmark removes each key's mark when it is in state (CarryLeftOut to undo a leave-out).
// An applied mark is never removed.
func (s *CarryStore) Unmark(id string, keys []string, state string) error {
	return s.updateState(id, func(st *CarryState) error {
		for _, k := range keys {
			if m, ok := st.Marks[k]; ok && m.State == state && m.State != CarryApplied {
				delete(st.Marks, k)
			}
		}
		return nil
	})
}

// PutJob adds a job or replaces the one with its id.
func (s *CarryStore) PutJob(id string, job CarryJob) error {
	if !ValidCarryJobID(job.ID) {
		return fmt.Errorf("job id %q: %w", job.ID, ErrBadRequest)
	}
	return s.updateState(id, func(st *CarryState) error {
		for i := range st.Jobs {
			if st.Jobs[i].ID == job.ID {
				st.Jobs[i] = job
				return nil
			}
		}
		st.Jobs = append(st.Jobs, job)
		return nil
	})
}

// FinishJob saves a job and, when it wrote its items, their applied marks in one write of
// the state file, so a list never shows a job completed while its items still read as
// waiting to come back.
func (s *CarryStore) FinishJob(id string, job CarryJob, applied bool) error {
	if !ValidCarryJobID(job.ID) {
		return fmt.Errorf("job id %q: %w", job.ID, ErrBadRequest)
	}
	if s.failFinish != nil {
		if err := s.failFinish(); err != nil {
			return err
		}
	}
	return s.updateState(id, func(st *CarryState) error {
		// A job written in steps that stopped partway marks the items of the steps that
		// committed (Written); the rest stay as they were.
		keys := job.Written
		if applied {
			keys = job.Items
		}
		mark := CarryMark{State: CarryApplied, At: job.Finished, By: job.By, Job: job.ID}
		for _, k := range keys {
			st.Marks[k] = mark
		}
		for i := range st.Jobs {
			if st.Jobs[i].ID == job.ID {
				st.Jobs[i] = job
				return nil
			}
		}
		st.Jobs = append(st.Jobs, job)
		return nil
	})
}

// Job returns one bring-back job.
func (s *CarryStore) Job(id, jobID string) (CarryJob, error) {
	if !ValidCarryJobID(jobID) {
		return CarryJob{}, ErrNotFound
	}
	if _, err := s.Meta(id); err != nil {
		return CarryJob{}, err
	}
	st, err := s.State(id)
	if err != nil {
		return CarryJob{}, err
	}
	for _, j := range st.Jobs {
		if j.ID == jobID {
			return j, nil
		}
	}
	return CarryJob{}, ErrNotFound
}

// List returns every set's header and state, newest first. It reads no rows. It reads
// the backup passphrase when one is set, so a change seals the sets again before the
// core asks for any set's detail; with none set the list still answers.
func (s *CarryStore) List() ([]CarryEntry, error) {
	if s == nil || s.Dir == "" {
		return nil, nil
	}
	_, _ = s.pass()
	ents, err := os.ReadDir(s.Dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []CarryEntry
	for _, ent := range ents {
		name := ent.Name()
		id, ok := strings.CutSuffix(name, ".meta.json")
		if !ok || !ValidCarryID(id) || !ent.Type().IsRegular() {
			continue
		}
		meta, err := s.Meta(id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		st, err := s.State(id)
		if err != nil {
			return nil, err
		}
		out = append(out, CarryEntry{Meta: meta, State: st})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Meta.CreatedAt.Equal(out[j].Meta.CreatedAt) {
			return out[i].Meta.CreatedAt.After(out[j].Meta.CreatedAt)
		}
		return out[i].Meta.ID > out[j].Meta.ID
	})
	return out, nil
}

// carryFileBackups returns the newest collection time and the safety backup IDs
// of sets that may still need their restore-era exports. An older set can also
// need its safety backup to check the field key even without a file export.
func (s *CarryStore) carryFileBackups() (time.Time, map[string]bool, error) {
	entries, err := s.List()
	if err != nil {
		return time.Time{}, nil, err
	}
	var newest time.Time
	safety := make(map[string]bool)
	for _, e := range entries {
		pending := func(key string) bool {
			mark := e.State.Marks[key].State
			return mark != CarryApplied && mark != CarryLeftOut
		}
		needsFiles := slices.ContainsFunc(e.Meta.FileKeys, pending)
		if e.Meta.FileKeys == nil && e.Meta.Ops[CarryAdded]+e.Meta.Ops[CarryChanged] > 0 {
			// Old headers have no item types. Keep their exports while any work is unresolved.
			left := e.Meta.Ops[CarryAdded] + e.Meta.Ops[CarryChanged] + e.Meta.Ops[CarryDeleted]
			for key := range e.State.Marks {
				if !pending(key) && !slices.Contains(e.Meta.HistoryKeys, key) {
					left--
				}
			}
			needsFiles = left > 0
		}
		if needsFiles {
			if e.Meta.CreatedAt.After(newest) {
				newest = e.Meta.CreatedAt
			}
			safety[e.Meta.SafetyID] = true
		}
	}
	return newest, safety, nil
}

// Delete removes a set. Only an admin request calls it. The header goes first, so a
// set half removed is no longer listed.
func (s *CarryStore) Delete(id string) error {
	meta, err := s.path(id, ".meta.json")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := os.Stat(meta); err != nil {
		if os.IsNotExist(err) {
			return ErrNotFound
		}
		return err
	}
	for _, suffix := range []string{".meta.json", ".tgco", ".state.json"} {
		p, _ := s.path(id, suffix)
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return syncDir(filepath.Clean(s.Dir))
}
