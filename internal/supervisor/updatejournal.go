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
	// undo container is named). A supervisor that stops after that point doesn't run
	// the undo again, since a second run could fail on versions already undone; it
	// restores the pre-update backup unless the undo is known to have committed.
	RollbackStarted bool `json:"rollback_started,omitempty"`
	// RevertUndone means the undo committed, so a supervisor that stops before the
	// hold is cleared has nothing left to put back.
	RevertUndone bool `json:"revert_undone,omitempty"`
	// RevertID is the undo one-shot's container ID, journaled before it starts.
	// Docker saves a removed container's log under its ID, so Recover reads the
	// undo's report by it.
	RevertID string `json:"revert_id,omitempty"`
	// RestoreStarted means the rollback began restoring the pre-update backup. A
	// supervisor that stops after that doesn't start a second restore; it emails the
	// admin.
	RestoreStarted bool `json:"restore_started,omitempty"`
	// RollbackMayHaveServed means the new core may have answered requests before
	// the update stopped, so staff may have saved work in its database changes.
	// Recover then leaves those changes in place and emails the admin, because
	// undoing them would delete that work, and that is the admin's call.
	RollbackMayHaveServed bool `json:"rollback_may_have_served,omitempty"`
	// CandidateStarted means the supervisor asked Docker to start the new core. A
	// core that started can change data in its startup work and background workers
	// before any switch, so a later failure leaves the update's database changes
	// in place and emails the admin, as for a core that served.
	CandidateStarted bool `json:"candidate_started,omitempty"`
	// UnknownNoticeSent means the email about a migration_unknown update went out.
	// Until it is set, Recover sends its own notice, so a supervisor that stopped
	// between journaling that phase and emailing still tells the admin.
	UnknownNoticeSent bool `json:"unknown_notice_sent,omitempty"`
	// ReportRead means Recover read core migrate's report from its one-shot
	// container and journaled what it found, before removing that container.
	ReportRead bool `json:"report_read,omitempty"`
	// ReportReadFailures and RevertReadFailures count the recoveries in a row that
	// found a stopped core migrate or migrate-down one-shot whose log Docker
	// couldn't read. After unreadableReportTries of them the report counts as
	// unknown, so a log that can't be read doesn't stop the supervisor forever.
	ReportReadFailures int       `json:"report_read_failures,omitempty"`
	RevertReadFailures int       `json:"revert_read_failures,omitempty"`
	RollbackApplied    []int     `json:"rollback_applied,omitempty"`
	RollbackReason     string    `json:"rollback_reason,omitempty"`
	RollbackImage      string    `json:"rollback_image,omitempty"`
	CurrentID          string    `json:"current_id,omitempty"`
	CurrentName        string    `json:"current_name,omitempty"`
	NextName           string    `json:"next_name,omitempty"`
	NextID             string    `json:"next_id,omitempty"`
	SwitchTo           string    `json:"switch_to,omitempty"`
	Cleanup            string    `json:"cleanup,omitempty"`
	BackupID           string    `json:"backup_id,omitempty"`
	Started            time.Time `json:"started"`
	Finished           time.Time `json:"finished,omitempty"`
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
