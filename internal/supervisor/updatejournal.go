package supervisor

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"
)

// updateIntent is the durable update and migration lifecycle. It is written
// before Docker creates or starts a container and is reread after a restart.
type updateIntent struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	Phase         string `json:"phase"`
	MigrationName string `json:"migration_name,omitempty"`
	MigrationID   string `json:"migration_id,omitempty"`
	MigrationRan  string `json:"migration_ran,omitempty"`
	// MigrationImage is the release image the migrate one-shot runs, so a restart
	// can undo what it reported in a saved log.
	MigrationImage string `json:"migration_image,omitempty"`
	// RevertName is the one-shot container that undoes the update's migrations.
	RevertName string `json:"revert_name,omitempty"`
	// RevertSettled means that undo ended in the supervisor that ran it and the
	// admin was emailed; only removing its container is left.
	RevertSettled bool `json:"revert_settled,omitempty"`
	// RollbackPending holds a database rollback that waits until the new core is
	// confirmed gone, so the undo never runs while that core may still use the new
	// schema. Recover runs it with these versions, reason and image.
	RollbackPending bool `json:"rollback_pending,omitempty"`
	// RollbackStarted means a held rollback has begun to change the database (its
	// undo container is named). A supervisor that stops after that point emails the
	// admin instead of running it again, since a second run could fail on versions
	// already undone.
	RollbackStarted bool `json:"rollback_started,omitempty"`
	// RollbackMayHaveServed means the new core may have answered requests before
	// the update stopped, so staff may have saved work in its database changes.
	// Recover then leaves those changes in place and emails the admin, because
	// undoing them would delete that work, and that is the admin's call.
	RollbackMayHaveServed bool `json:"rollback_may_have_served,omitempty"`
	// CandidateUnheld means the new core's image predates the update hold, so it
	// could write through module requests and its background workers before any
	// switch. Its database changes are then treated like ones that served.
	CandidateUnheld bool `json:"candidate_unheld,omitempty"`
	// CandidateReleased means Caddy may send requests to the new core, so the
	// supervisor stops holding it (CandidateHold) and it opens.
	CandidateReleased bool      `json:"candidate_released,omitempty"`
	RollbackApplied   []int     `json:"rollback_applied,omitempty"`
	RollbackReason    string    `json:"rollback_reason,omitempty"`
	RollbackImage     string    `json:"rollback_image,omitempty"`
	CurrentID         string    `json:"current_id,omitempty"`
	CurrentName       string    `json:"current_name,omitempty"`
	NextName          string    `json:"next_name,omitempty"`
	NextID            string    `json:"next_id,omitempty"`
	SwitchTo          string    `json:"switch_to,omitempty"`
	Cleanup           string    `json:"cleanup,omitempty"`
	BackupID          string    `json:"backup_id,omitempty"`
	Started           time.Time `json:"started"`
	Finished          time.Time `json:"finished,omitempty"`
}

func (r updateIntent) terminal() bool {
	if r.Cleanup != "" || r.RevertName != "" || r.RollbackPending {
		return false
	}
	return r.Status == "completed" || r.Status == "failed"
}

// UpdateJournal is the append-only update lifecycle beside the restore journal.
type UpdateJournal struct {
	path string
	now  func() time.Time
	mu   sync.Mutex
	// failRemaining, when set by tests, fails that many later Put calls
	// before they write. failPhase limits those failures to one phase.
	failRemaining int
	failPhase     string
}

func OpenUpdateJournal(path string) *UpdateJournal {
	return &UpdateJournal{path: path, now: time.Now}
}

func (j *UpdateJournal) Put(rec updateIntent) error {
	if j == nil || j.path == "" {
		return errors.New("update journal is not configured")
	}
	if rec.Started.IsZero() && j.now != nil {
		rec.Started = j.now().UTC()
	}
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.failRemaining > 0 && (j.failPhase == "" || rec.Phase == j.failPhase) {
		j.failRemaining--
		return errors.New("journal persist failed")
	}
	return appendDurableLine(j.path, line, validateUpdateJournal)
}

func validateUpdateJournal(raw []byte) error {
	_, err := parseUpdateCommitted(raw)
	return err
}

func parseUpdateCommitted(raw []byte) (map[string]updateIntent, error) {
	out := map[string]updateIntent{}
	if len(raw) == 0 {
		return out, nil
	}
	body := raw
	if raw[len(raw)-1] != '\n' {
		i := bytes.LastIndexByte(raw, '\n')
		if i < 0 {
			return out, nil
		}
		body = raw[:i+1]
	}
	parts := bytes.Split(body, []byte("\n"))
	for _, part := range parts[:len(parts)-1] {
		if len(bytes.TrimSpace(part)) == 0 {
			continue
		}
		var rec updateIntent
		if err := json.Unmarshal(part, &rec); err != nil || rec.ID == "" {
			return nil, errJournalCorrupt
		}
		out[rec.ID] = rec
	}
	return out, nil
}

func (j *UpdateJournal) Latest(id string) (updateIntent, bool, error) {
	all, err := j.read()
	if err != nil {
		return updateIntent{}, false, err
	}
	rec, ok := all[id]
	return rec, ok, nil
}

// CandidateHold reports whether the core container named name is an update's new
// core that Caddy can't have sent requests to yet. Such a core stays held: it
// serves only its health check, takes no module request and starts no background
// worker, so undoing the update's database changes can't remove anyone's work.
// The update journals the name before it creates the container, so a name it
// doesn't hold isn't a waiting new core. A completed update releases its core.
func (j *UpdateJournal) CandidateHold(name string) (bool, error) {
	if name == "" {
		return false, nil
	}
	all, err := j.read()
	if err != nil {
		return true, err
	}
	for _, rec := range all {
		if rec.NextName == name {
			return rec.Status != "completed" && !rec.CandidateReleased, nil
		}
	}
	return false, nil
}

// CandidateSwitchTo returns the upstream that a held new core named name is
// being switched to, while the switch itself is under way (phase
// switch_intended). Caddy may start sending it requests before the supervisor
// journals the release, so the hold answer checks Caddy's live route then.
func (j *UpdateJournal) CandidateSwitchTo(name string) (string, bool, error) {
	if name == "" {
		return "", false, nil
	}
	all, err := j.read()
	if err != nil {
		return "", false, err
	}
	for _, rec := range all {
		if rec.NextName == name && rec.Status != "completed" && !rec.CandidateReleased && rec.Phase == "switch_intended" && rec.SwitchTo != "" {
			return rec.SwitchTo, true, nil
		}
	}
	return "", false, nil
}

func (j *UpdateJournal) Incomplete() ([]updateIntent, error) {
	all, err := j.read()
	if err != nil {
		return nil, err
	}
	var out []updateIntent
	for _, rec := range all {
		if !rec.terminal() {
			out = append(out, rec)
		}
	}
	return out, nil
}

func (j *UpdateJournal) read() (map[string]updateIntent, error) {
	if j == nil || j.path == "" {
		return map[string]updateIntent{}, nil
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	raw, err := os.ReadFile(j.path)
	if os.IsNotExist(err) {
		return map[string]updateIntent{}, nil
	}
	if err != nil {
		return nil, err
	}
	return parseUpdateCommitted(raw)
}
