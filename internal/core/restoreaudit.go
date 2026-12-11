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

// recordRestore writes one restore audit row, then keeps its copy. A row the log
// can't record is an error, as record's is. A copy that can't be kept is logged: the
// row is in the log, and only a later restore to an older backup would lose it.
func (b *backups) recordRestore(ctx context.Context, p domain.Principal, id, field, value string) error {
	row, err := b.recordRow(ctx, p, "restore", id, field, value)
	if err != nil {
		return err
	}
	if err := b.keepRestoreRow(row); err != nil {
		log.Printf("backups: the restore audit row %s (%s) was recorded, but its copy for after a restore was not kept: %v", row.ID, field, err)
	}
	return nil
}

// keepRestoreRow appends row to the copy file and syncs it. The file is locked while
// it is written, so two cores sharing the folder during an update never interleave.
func (b *backups) keepRestoreRow(row domain.AuditEntry) error {
	line, err := json.Marshal(row)
	if err != nil {
		return err
	}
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
	if _, err := f.Write(append(append([]byte{'\n'}, line...), '\n')); err != nil {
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
