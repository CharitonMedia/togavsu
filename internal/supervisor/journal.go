package supervisor

import (
	"bytes"
	"encoding/json"
	"errors"
	"iter"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// errJournalCorrupt means a newline-terminated record is not valid. That
// record was committed. Callers must not treat it as a torn tail or append
// another record after it.
var errJournalCorrupt = errors.New("restore journal contains a corrupt committed record")

const (
	phaseAccepted       = "accepted"
	phaseRunning        = "running"
	phaseStopping       = "stopping"
	phaseWritersStopped = "writers_stopped"
	phaseApplying       = "applying"
	phaseSwapIntended   = "swap_intended"
	phaseRolledBack     = "rolled_back"
	phaseApplied        = "applied"
	phaseRestarting     = "restarting"
	phaseCompleted      = "completed"
	phaseFailed         = "failed"
)

// filesPending is journalRecord.Files while a spooled file export waits for the core.
const filesPending = "pending"

// moduleDataUnconfirmed is journalRecord.ModuleData when a restore was left open
// before Togavsu could confirm the swap, so the spooled module data was not written.
const moduleDataUnconfirmed = "unconfirmed"

// moduleDataListed is journalRecord.ModuleData from the moment a restore of a
// backup that lists its modules but holds no module files spools its module work,
// until the modules installed since the backup are decided.
const moduleDataListed = "listed"

// journalRecord is the durable restore operation. It records intent and
// observed runtime facts. It must not contain passphrases, tokens, or
// database URLs.
type journalRecord struct {
	Record     RestoreRecord     `json:"record"`
	Phase      string            `json:"phase"`
	Containers []containerIntent `json:"containers,omitempty"`
	Database   *databaseIntent   `json:"database,omitempty"`
	Recovery   string            `json:"recovery,omitempty"`
	Cleanup    string            `json:"cleanup,omitempty"`
	// Files is "pending" from the moment a restore spools a file export, before the
	// swap, until the restarted core has written those bytes. FilesSafety is the
	// backup taken before that swap. The spool lives only in the process that made
	// it, so a recovery that finds Files pending with no spool rolls back to it.
	Files       string `json:"files,omitempty"`
	FilesSafety string `json:"files_safety,omitempty"`
	// SafetyID is the safety backup taken before the swap while the work staff saved
	// after the backup is still to be listed (Operations.carryOver). It is cleared once
	// that ran, so a recovery doesn't list it twice.
	SafetyID string `json:"safety_id,omitempty"`
	// ModuleData is "pending" from the moment a restore spools module data volumes,
	// before the swap, until they are written. A recovery that finds it pending with
	// no spool reports that module files weren't put back; ModuleDataSafety is the
	// backup that still holds the files that were there before. It is
	// "unconfirmed" when the restore was left open without knowing whether the swap
	// took effect: the modules stay stopped until the supervisor next starts, and
	// the record says why their files weren't put back. It is "listed" for a backup
	// that lists its modules and holds no module files: a recovery that finds it
	// with no spool keeps the modules the restore stopped stopped, since some may
	// have been installed after the backup.
	ModuleData       string `json:"module_data,omitempty"`
	ModuleDataSafety string `json:"module_data_safety,omitempty"`
	// ModuleSteps holds, for each module whose files the restore writes, the
	// state folder in its volume and the step about to run there, saved before
	// the step runs. The supervisor's next start settles every folder whose step
	// isn't done or settled.
	ModuleSteps map[string]ModuleStep `json:"module_steps,omitempty"`
	// ModuleReplayed names the volumes whose import actually succeeded.
	ModuleReplayed []string `json:"module_replayed,omitempty"`
	// ModuleVolumesAdded names each module whose data volume this restore creates,
	// saved before the write that creates it. The safety backup has no copy of
	// such a volume, so a rollback to it removes the volume (RemoveModuleVolumes).
	ModuleVolumesAdded []string `json:"module_volumes_added,omitempty"`
	// RemoveModuleVolumes is, on a rollback, the volumes the restore it undoes
	// created; the rollback removes each once its database is in.
	RemoveModuleVolumes []string `json:"remove_module_volumes,omitempty"`
}

type containerIntent struct {
	ID           string `json:"id"`
	Name         string `json:"name,omitempty"`
	Prior        string `json:"prior"`
	StopIntended bool   `json:"stop_intended"`
	Observed     string `json:"observed,omitempty"`
}

type databaseIntent struct {
	Configured     string `json:"configured"`
	Fresh          string `json:"fresh"`
	Replaced       string `json:"replaced"`
	SwapIntended   bool   `json:"swap_intended"`
	SwapCommitted  bool   `json:"swap_committed,omitempty"`
	SwapRolledBack bool   `json:"swap_rolled_back,omitempty"`
	// Allocated is set before CREATE DATABASE. FreshOID is the verified oid.
	// An allocation without FreshOID is not deleted.
	Allocated     bool   `json:"allocated,omitempty"`
	OpID          string `json:"op_id,omitempty"`
	ClusterID     string `json:"cluster_id,omitempty"`
	FreshOID      string `json:"fresh_oid,omitempty"`
	ConfiguredOID string `json:"configured_oid,omitempty"`
}

func (r journalRecord) terminal() bool {
	return r.Record.Status == "completed" || r.Record.Status == "failed"
}

// needsMaintenance is a completed data restore whose previous database may
// still exist. It is not an unsafe recovery: writers and the new data are
// already confirmed, and startup must not stay down while only that drop
// remains.
func (r journalRecord) needsMaintenance() bool {
	if r.Record.Status != "completed" {
		return false
	}
	return r.Record.Cleanup == "pending" || r.Cleanup == "pending" || r.Record.Error == "cleanup_pending"
}

// Journal is the append-only restore lifecycle. Each record is fsynced before
// a destructive step so a killed process can reconcile from the last complete
// line.
//
// ponytail: recovery rereads the whole file, ceiling: linear scan, upgrade:
// keep the latest record per id beside the log, trigger: a restart scan
// exceeds 50ms or the file passes 50k records.
type Journal struct{ journalFile[journalRecord] }

// journalFile serializes reads and durable appends for one lifecycle log.
type journalFile[T journalEntry] struct {
	path string
	mu   sync.Mutex
	now  func() time.Time
	// failRemaining, when set by tests, fails that many later Put calls
	// before they write. Zero means every Put is attempted. failPhase
	// limits those failures to one phase; empty matches every phase.
	failRemaining int
	failPhase     string
}

func OpenJournal(path string) *Journal {
	return &Journal{journalFile[journalRecord]{path: path, now: time.Now}}
}

func (j *Journal) Put(rec journalRecord) error {
	if j == nil || j.path == "" {
		return errors.New("restore journal is not configured")
	}
	if rec.Record.Started.IsZero() && j.now != nil {
		rec.Record.Started = j.now().UTC()
	}
	return j.appendRecord(rec, rec.Phase)
}

func (j *journalFile[T]) appendRecord(rec T, phase string) error {
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failRemaining > 0 && (j.failPhase == "" || phase == j.failPhase) {
		j.failRemaining--
		return errors.New("journal persist failed")
	}
	return appendDurableLine(j.path, line, func(raw []byte) error {
		_, err := parseCommitted[T](raw)
		return err
	})
}

// appendDurableLine repairs an unterminated tail, then appends one
// newline-terminated record and fsyncs the file and its directory. A
// newline-terminated corrupt record is left in place and returned.
func appendDurableLine(path string, line []byte, committed func([]byte) error) error {
	if len(line) == 0 || line[len(line)-1] != '\n' {
		return errors.New("journal line is not terminated")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := repairDurableTail(path, committed); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(line)
	serr := f.Sync()
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	if serr != nil {
		return serr
	}
	if cerr != nil {
		return cerr
	}
	return syncDir(filepath.Dir(path))
}

// repairDurableTail discards only an unterminated suffix. Bytes through the
// last newline are a committed prefix and are not rewritten. A corrupt
// newline-terminated record is returned so a later append cannot hide it.
func repairDurableTail(path string, committed func([]byte) error) error {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	if err := committed(raw); err != nil {
		return err
	}
	if raw[len(raw)-1] == '\n' {
		return nil
	}
	keep := 0
	if i := bytes.LastIndexByte(raw, '\n'); i >= 0 {
		keep = i + 1
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	terr := f.Truncate(int64(keep))
	serr := f.Sync()
	cerr := f.Close()
	if terr != nil {
		return terr
	}
	if serr != nil {
		return serr
	}
	if cerr != nil {
		return cerr
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (j *Journal) Latest(id string) (journalRecord, bool, error) {
	all, err := j.read()
	if err != nil {
		return journalRecord{}, false, err
	}
	rec, ok := all[id]
	return rec, ok, nil
}

// ByRequest returns the restore a caller's request id admitted. The id is
// committed with the accepted record, before the caller hears of the restore.
func (j *Journal) ByRequest(request string) (journalRecord, bool, error) {
	all, err := j.read()
	if err != nil {
		return journalRecord{}, false, err
	}
	for _, rec := range all {
		if request != "" && rec.Record.Request == request {
			return rec, true, nil
		}
	}
	return journalRecord{}, false, nil
}

// All returns the latest record of every restore in the journal.
func (j *Journal) All() ([]journalRecord, error) {
	all, err := j.read()
	if err != nil {
		return nil, err
	}
	out := make([]journalRecord, 0, len(all))
	for _, rec := range all {
		out = append(out, rec)
	}
	return out, nil
}

// UpdateRestore returns the newest restore a failed update ran for backupID. Each
// update takes its pre-update backup under its own ID, so a match belongs to that
// update.
func (j *Journal) UpdateRestore(backupID string) (RestoreRecord, bool, error) {
	all, err := j.read()
	if err != nil {
		return RestoreRecord{}, false, err
	}
	var newest RestoreRecord
	found := false
	for _, rec := range all {
		r := rec.Record
		if r.Source != RestoreSourceUpdate || r.BackupID != backupID {
			continue
		}
		if !found || r.Started.After(newest.Started) {
			newest, found = r, true
		}
	}
	return newest, found, nil
}

func (j *Journal) Incomplete() ([]journalRecord, error) {
	all, err := j.read()
	if err != nil {
		return nil, err
	}
	var out []journalRecord
	for _, rec := range all {
		if !rec.terminal() {
			out = append(out, rec)
		}
	}
	return out, nil
}

// OpenModuleSteps returns the restores whose record names a module import a
// supervisor may have stopped partway through, finished restores included.
func (j *Journal) OpenModuleSteps() ([]journalRecord, error) {
	all, err := j.read()
	if err != nil {
		return nil, err
	}
	var out []journalRecord
	for _, rec := range all {
		for _, s := range rec.ModuleSteps {
			if s.open() {
				out = append(out, rec)
				break
			}
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Record.ID < out[b].Record.ID })
	return out, nil
}

// Maintenance returns completed restores that still owe cleanup of a
// replaced database. Those records stay out of Incomplete so they do not
// block admission or startup.
func (j *Journal) Maintenance() ([]journalRecord, error) {
	all, err := j.read()
	if err != nil {
		return nil, err
	}
	var out []journalRecord
	for _, rec := range all {
		if rec.needsMaintenance() {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (j *Journal) read() (map[string]journalRecord, error) {
	if j == nil || j.path == "" {
		return map[string]journalRecord{}, nil
	}
	return j.readFile()
}

func (j *journalFile[T]) readFile() (map[string]T, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	raw, err := os.ReadFile(j.path)
	if os.IsNotExist(err) {
		return map[string]T{}, nil
	}
	if err != nil {
		return nil, err
	}
	return parseCommitted[T](raw)
}

type journalEntry interface{ journalID() string }

func (r journalRecord) journalID() string { return r.Record.ID }

// The ledger and both journals commit a line by writing its final newline.
// Ignore an unterminated tail even when it is valid JSON.
func committedLines(raw []byte) iter.Seq[[]byte] {
	return bytes.Lines(raw[:bytes.LastIndexByte(raw, '\n')+1])
}

func parseCommitted[T journalEntry](raw []byte) (map[string]T, error) {
	out := make(map[string]T)
	for line := range committedLines(raw) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec T
		if err := json.Unmarshal(line, &rec); err != nil {
			return nil, errJournalCorrupt
		}
		id := rec.journalID()
		if id == "" {
			return nil, errJournalCorrupt
		}
		out[id] = rec
	}
	return out, nil
}
