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
	"syscall"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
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

// recordRestore writes one restore audit row, then keeps its copy. A row the log
// can't record is an error, as record's is. A copy that can't be kept now is owed,
// and no restore starts until it is.
func (b *backups) recordRestore(ctx context.Context, p domain.Principal, id, field, value string) error {
	row, err := b.recordRow(ctx, p, "restore", id, field, value)
	if err != nil {
		return err
	}
	if err := b.keepRestoreRow(ctx, row); err != nil {
		log.Printf("backups: the restore audit row %s (%s) was recorded, but its copy for after a restore was not kept yet; no restore starts until it is: %v", row.ID, field, err)
	}
	return nil
}

// restoreAuditReady reconciles committed database rows with the durable copy before
// any restore can replace the database. A crash between committing a row and
// copying it is recoverable without relying on process-local memory.
func (b *backups) restoreAuditReady(ctx context.Context) error {
	if err := b.reconcileRestoreAudit(ctx); err != nil {
		log.Printf("backups: restore audit reconciliation failed: %v", err)
		return errRestoreAuditCopy
	}
	return nil
}

func (b *backups) reconcileRestoreAudit(ctx context.Context) error {
	rows, err := b.app.Audit.Rows(ctx, audit.RowQuery{Entity: "restore"})
	if err != nil {
		return err
	}
	path := b.restoreAuditPath()
	if err := os.MkdirAll(filepath.Dir(path), fs.ModePerm&0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, fs.ModePerm&0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := restoreFileLock(ctx, f, syscall.LOCK_EX); err != nil {
		return err
	}
	seen := make(map[domain.ID]bool)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		var row domain.AuditEntry
		if json.Unmarshal(sc.Bytes(), &row) == nil && row.Entity == "restore" && row.ID != "" {
			seen[row.ID] = true
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	for _, row := range rows {
		if seen[row.ID] {
			continue
		}
		line, err := json.Marshal(row)
		if err != nil {
			return err
		}
		if _, err := f.Write(append(append([]byte{'\n'}, line...), '\n')); err != nil {
			return err
		}
		seen[row.ID] = true
	}
	if err := f.Sync(); err != nil {
		return err
	}
	// Also sync the directory on subsequent attempts: an earlier creation may
	// have succeeded while its directory sync failed.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

// recordRestoreStart records a restore's start and keeps its copy before the restore
// goes to the supervisor. Every owed copy is kept first. If the start's copy can't be
// kept, the restore doesn't start, so the database it would replace still holds it.
func (b *backups) recordRestoreStart(ctx context.Context, p domain.Principal, id, value string) error {
	if err := b.restoreAuditReady(ctx); err != nil {
		return err
	}
	row, err := b.recordRow(ctx, p, "restore", id, "started", value)
	if err != nil {
		return err
	}
	if err := b.keepRestoreRow(ctx, row); err != nil {
		log.Printf("backups: the restore start %s was recorded, but its copy was not kept; the restore does not start: %v", row.ID, err)
		return errRestoreAuditCopy
	}
	return nil
}

// keepRestoreRow appends row to the copy file and syncs it.
func (b *backups) keepRestoreRow(ctx context.Context, row domain.AuditEntry) error {
	line, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return b.appendRestoreLine(ctx, line)
}

// appendRestoreLine appends line, or a bare newline when line is nil, to the copy
// file and syncs it. The file is locked while it is written, so two cores sharing
// the folder during an update never interleave.
func (b *backups) appendRestoreLine(ctx context.Context, line []byte) error {
	path := b.restoreAuditPath()
	if err := os.MkdirAll(filepath.Dir(path), fs.ModePerm&0o700); err != nil {
		return err
	}
	_, statErr := os.Stat(path)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, fs.ModePerm&0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := restoreFileLock(ctx, f, syscall.LOCK_EX); err != nil {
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
// can't be put back now is retried by the background worker.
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
	if err := restoreFileLock(ctx, f, syscall.LOCK_SH); err != nil {
		return 0, err
	}
	var put int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	var n int
	for sc.Scan() {
		n++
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

// restoreFileLock tries a nonblocking flock so a contended audit or request file
// cannot strand a restore worker during shutdown. Closing f releases the lock.
func restoreFileLock(ctx context.Context, f *os.File, mode int) error {
	ticker := time.NewTicker(domain.RestoreFileLockPoll)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := syscall.Flock(int(f.Fd()), mode|syscall.LOCK_NB)
		if err == nil {
			if err := ctx.Err(); err != nil {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				return err
			}
			return nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (b *backups) retryRestoreAudit(ctx context.Context, delay time.Duration) {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			if _, err := b.recoverRestoreAudit(ctx); err == nil {
				return
			} else if ctx.Err() == nil {
				log.Printf("core: restore audit recovery will retry: %v", err)
			}
			delay = min(2*delay, domain.RestoreAuditRetryLimit)
			timer.Reset(delay)
		}
	}
}
