package core

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sync"
	"syscall"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// restoreAuditFile keeps a copy of every restore's audit rows (scheduled, started,
// did_not_start, cancelled) in the uploads folder, one JSON row a line. A restore
// replaces the database with a backup's, and that drops every row written after the
// backup was made, these among them. The folder outlives the swap, so the core puts
// those rows back, as they were, once it serves again. It is no upload token, so
// nothing that sweeps uploads touches it.
const restoreAuditFile = ".restore-audit.jsonl"

func (b *backups) restoreAuditPath() string { return filepath.Join(b.uploads, restoreAuditFile) }

// errRestoreAuditCopy is why a restore didn't start or wasn't set: the copy of its
// history that outlives the database swap couldn't be saved.
var errRestoreAuditCopy = domain.Conflict("The restore didn't start: Togavsu couldn't save a copy of the restore's history, which it needs to keep that history through the restore. Check that the data folder has free space and can be written, then try again.")

// restoreAuditOwed holds the rows whose copies couldn't be kept yet. No restore
// starts until they are kept: a restore would drop them with the database.
type restoreAuditOwed struct {
	mu   sync.Mutex
	rows []domain.AuditEntry
}

// recordRestore writes one restore audit row, then keeps its copy. A row the log
// can't record is an error, as record's is. A copy that can't be kept now is owed,
// and no restore starts until it is.
func (b *backups) recordRestore(ctx context.Context, p domain.Principal, id, field, value string) error {
	row, err := b.recordRow(ctx, p, "restore", id, field, value)
	if err != nil {
		return err
	}
	if err := b.keepRestoreRow(row); err != nil {
		b.owed.mu.Lock()
		b.owed.rows = append(b.owed.rows, row)
		b.owed.mu.Unlock()
		log.Printf("backups: the restore audit row %s (%s) was recorded, but its copy for after a restore was not kept yet; no restore starts until it is: %v", row.ID, field, err)
	}
	return nil
}

// restoreAuditReady keeps every owed copy and checks a new one can be kept, before
// a restore is set or started. A copy it can't keep is errRestoreAuditCopy.
func (b *backups) restoreAuditReady() error {
	b.owed.mu.Lock()
	defer b.owed.mu.Unlock()
	for len(b.owed.rows) > 0 {
		if err := b.keepRestoreRow(b.owed.rows[0]); err != nil {
			log.Printf("backups: an owed restore audit copy still can't be kept: %v", err)
			return errRestoreAuditCopy
		}
		b.owed.rows = b.owed.rows[1:]
	}
	if err := b.appendRestoreLine(nil); err != nil {
		log.Printf("backups: the restore audit copy can't be written: %v", err)
		return errRestoreAuditCopy
	}
	return nil
}

// recordRestoreStart records a restore's start and keeps its copy before the restore
// goes to the supervisor. Every owed copy is kept first. If the start's copy can't be
// kept, the restore doesn't start, so the database it would replace still holds it.
func (b *backups) recordRestoreStart(ctx context.Context, p domain.Principal, id, value string) error {
	if err := b.restoreAuditReady(); err != nil {
		return err
	}
	row, err := b.recordRow(ctx, p, "restore", id, "started", value)
	if err != nil {
		return err
	}
	if err := b.keepRestoreRow(row); err != nil {
		b.owed.mu.Lock()
		b.owed.rows = append(b.owed.rows, row)
		b.owed.mu.Unlock()
		log.Printf("backups: the restore start %s was recorded, but its copy was not kept; the restore does not start: %v", row.ID, err)
		return errRestoreAuditCopy
	}
	return nil
}

// keepRestoreRow appends row to the copy file and syncs it.
func (b *backups) keepRestoreRow(row domain.AuditEntry) error {
	line, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return b.appendRestoreLine(line)
}

// appendRestoreLine appends line, or a bare newline when line is nil, to the copy
// file and syncs it. The file is locked while it is written, so two cores sharing
// the folder during an update never interleave.
func (b *backups) appendRestoreLine(line []byte) error {
	path := b.restoreAuditPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_, statErr := os.Stat(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	// The leading newline ends a line torn by a crash mid-write, so this row reads.
	out := []byte{'\n'}
	if line != nil {
		out = append(append(out, line...), '\n')
	}
	if _, err := f.Write(out); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		// A new file's name is on disk only once its folder is synced.
		dir, err := os.Open(filepath.Dir(path))
		if err != nil {
			return err
		}
		defer dir.Close()
		return dir.Sync()
	}
	return nil
}

// recoverRestoreAudit puts back every kept restore row the audit log lacks: the rows a
// restore dropped with the database it replaced. A row the log has is left alone, so
// it runs at every start. A line that doesn't read is skipped and logged; one that
// can't be put back now is tried again at the next start.
func (b *backups) recoverRestoreAudit(ctx context.Context) (int, error) {
	if b.app.Audit == nil {
		return 0, nil
	}
	f, err := os.Open(b.restoreAuditPath())
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		return 0, err
	}
	put := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		raw := bytes.TrimSpace(sc.Bytes())
		if len(raw) == 0 {
			continue
		}
		var row domain.AuditEntry
		if err := json.Unmarshal(raw, &row); err != nil || row.Entity != "restore" {
			// A torn last line, from a crash mid-write, is the usual case.
			log.Printf("backups: line %d of the kept restore audit rows does not read; skipped", n)
			continue
		}
		added, err := b.app.Audit.Recover(ctx, row)
		if err != nil {
			return put, err
		}
		if added {
			put++
		}
	}
	return put, sc.Err()
}
