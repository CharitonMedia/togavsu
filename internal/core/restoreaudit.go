package core

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The uploads folder survives database replacement. Keep restore events here
// as they happen and seal the rest of the audit log before swapping databases.
// The file name cannot match an upload token, so upload cleanup leaves it alone.
const restoreAuditFile = ".restore-audit.jsonl"

const classifiedRestoreStart = "portable-audit-classified"

// A modern pre-restore snapshot follows this durable journal boundary. Audit
// rows before it can belong to the preceding legacy restore's final drain.
const restoreSnapshotBoundary = `{"portable_snapshot_start":true}`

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
	if err := b.reconcileRestoreAudit(ctx, false); err != nil {
		log.Printf("backups: restore audit reconciliation failed: %v", err)
		return errRestoreAuditCopy
	}
	return nil
}

// Keep non-restore history encrypted under a distinct installation key.
// The ID is authenticated and lets recovery compare exact ledger entries.
type sealedAuditRow struct {
	ID     domain.ID
	Sealed []byte
}

func (b *backups) auditCipher() (cipher.AEAD, error) {
	if len(b.app.installKey) == 0 {
		return nil, errors.New("missing audit recovery key")
	}
	mac := hmac.New(sha256.New, b.app.installKey)
	mac.Write([]byte("togavsu:restore-audit:v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (b *backups) decodeAuditRow(raw []byte) (domain.AuditEntry, error) {
	var row domain.AuditEntry
	var env sealedAuditRow
	if err := json.Unmarshal(raw, &env); err != nil {
		return row, nil
	}
	if len(env.Sealed) > 0 {
		aead, err := b.auditCipher()
		if err != nil {
			return row, err
		}
		plain, err := aead.Open(nil, nil, env.Sealed, []byte(env.ID))
		if err != nil {
			return row, err
		}
		if err := json.Unmarshal(plain, &row); err != nil {
			return row, err
		}
		if row.ID != env.ID {
			return row, errors.New("audit recovery ID mismatch")
		}
	} else if json.Unmarshal(raw, &row) != nil || row.Entity != "restore" {
		return domain.AuditEntry{}, nil
	}
	return row, nil
}

func (b *backups) reconcileRestoreAudit(ctx context.Context, all bool) error {
	var rows []domain.AuditEntry
	var err error
	if all {
		rows, err = b.app.Audit.SnapshotForRestore(ctx)
	} else {
		rows, err = b.app.Audit.Rows(ctx, audit.RowQuery{Entity: "restore"})
	}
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
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := b.decodeAuditRow(sc.Bytes())
		if err != nil {
			return err
		}
		if row.ID != "" {
			seen[row.ID] = true
		}
	}
	if err := sc.Err(); err != nil {
		return err
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		if seen[row.ID] {
			continue
		}
		line, err := b.encodeRestoreAuditRow(row)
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
	if err := b.appendRestoreLine(ctx, []byte(restoreSnapshotBoundary)); err != nil {
		log.Printf("core: could not mark the start of the audit snapshot: %v", err)
		return errRestoreAuditCopy
	}
	if err := b.reconcileRestoreAudit(ctx, true); err != nil {
		log.Printf("core: could not preserve the audit ledger: %v", err)
		return errRestoreAuditCopy
	}
	b.copyOnDrain.Store(true)
	row, err := b.app.Audit.Record(ctx, p, audit.Change{
		Entity: "restore", EntityID: domain.ID(id), Field: "started", Old: classifiedRestoreStart, New: value,
	})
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
	line, err := b.encodeRestoreAuditRow(row)
	if err != nil {
		return err
	}
	return b.appendRestoreLine(ctx, line)
}

func (b *backups) encodeRestoreAuditRow(row domain.AuditEntry) ([]byte, error) {
	line, err := json.Marshal(row)
	if err != nil || row.Entity == "restore" {
		return line, err
	}
	aead, err := b.auditCipher()
	if err != nil {
		return nil, err
	}
	return json.Marshal(sealedAuditRow{ID: row.ID, Sealed: aead.Seal(nil, nil, line, []byte(row.ID))})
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

// classifyLegacyPortableAudit handles an upgrade from cores that copied
// outgoing audit rows without marking their origin. A start already in the
// database might have arrived through legacy replay, even if its journal was
// rebuilt without portable rows. A start found only in the journal can have
// replayed only the rows before it. Keep unrelated backup records active.
func (b *backups) classifyLegacyPortableAudit(ctx context.Context) error {
	rows, err := b.app.Pool.QueryContext(ctx, `SELECT id, entity_id, field, actor_id, created_at, old_value,
		EXISTS (SELECT 1 FROM core.portable_recovered_audit WHERE audit_id = 'legacy-restore:' || id)
		FROM core.audit_log WHERE entity = 'restore'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type journalStart struct {
		before, through int
		bounded         bool
	}
	classify := make(map[domain.ID]bool)
	events := make(map[domain.ID]domain.AuditEntry)
	for rows.Next() {
		var row domain.AuditEntry
		var at int64
		var classified bool
		if err := rows.Scan(&row.ID, &row.EntityID, &row.Field, &row.ActorID, &at, &row.OldValue, &classified); err != nil {
			return err
		}
		row.CreatedAt = domain.FromUnixMicro(at)
		events[row.ID] = row
		if row.Field == "started" && row.OldValue != classifiedRestoreStart && !classified {
			classify[row.ID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	journalStarts := make(map[domain.ID]journalStart)
	var lastStart domain.ID
	var startsInJournal []domain.ID
	file, err := os.Open(b.restoreAuditPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if file != nil {
		defer file.Close()
		if err := restoreFileLock(ctx, file, syscall.LOCK_SH); err != nil {
			return err
		}
		scanner := bufio.NewScanner(file)
		scanner.Buffer(make([]byte, 64*1024), 1<<20)
		var line int
		for scanner.Scan() {
			line++
			if err := ctx.Err(); err != nil {
				return err
			}
			lineBytes := bytes.TrimSpace(scanner.Bytes())
			if string(lineBytes) == restoreSnapshotBoundary {
				if !lastStart.IsZero() {
					span := journalStarts[lastStart]
					span.bounded = true
					journalStarts[lastStart] = span
				}
				lastStart = ""
				continue
			}
			var row domain.AuditEntry
			if json.Unmarshal(lineBytes, &row) != nil || row.ID.IsZero() {
				continue
			}
			if row.Entity != "restore" && !lastStart.IsZero() {
				span := journalStarts[lastStart]
				span.through = line
				journalStarts[lastStart] = span
			}
			if row.Entity != "restore" {
				continue
			}
			lastStart = ""
			_, inDatabase := events[row.ID]
			if !inDatabase {
				events[row.ID] = row
			}
			if row.Field != "started" {
				continue
			}
			startsInJournal = append(startsInJournal, row.ID)
			if row.OldValue == classifiedRestoreStart {
				continue
			}
			if !inDatabase {
				var classified bool
				if err := b.app.Pool.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM core.portable_recovered_audit
					WHERE audit_id = 'legacy-restore:' || $1)`, row.ID).Scan(&classified); err != nil {
					return err
				}
				if !classified {
					classify[row.ID] = false
				}
			}
			lastStart = row.ID
			journalStarts[lastStart] = journalStart{before: line, through: line}
		}
		if err := scanner.Err(); err != nil {
			return err
		}
	}
	refused := refusedLegacyRestoreStarts(events)
	var latestStart domain.ID
	for _, id := range startsInJournal {
		if !refused[id] {
			latestStart = id
		}
	}
	var legacyCutoff sql.NullInt64
	var unboundedLegacyReplay bool
	var replayEnd int
	for id, inDatabase := range classify {
		if refused[id] {
			continue
		}
		span := journalStarts[id]
		replayEnd = max(replayEnd, span.before)
		if inDatabase {
			// A missing start or replay prefix leaves no way to tell which
			// later rows were copied during shutdown. Require fresh review.
			if span.through == span.before && !span.bounded {
				unboundedLegacyReplay = true
			}
			// Modern attempts mark their pre-start snapshot. The preceding
			// legacy drain can be included without treating the later snapshot
			// as outgoing. Where an old modern-start record has no boundary,
			// require fresh review of the ambiguous journaled decisions.
			if id == latestStart || events[latestStart].OldValue == classifiedRestoreStart {
				replayEnd = max(replayEnd, span.through)
			}
			startedAt := domain.UnixMicroUTC(events[id].CreatedAt)
			if !legacyCutoff.Valid || startedAt > legacyCutoff.Int64 {
				legacyCutoff = sql.NullInt64{Int64: startedAt, Valid: true}
			}
		}
	}
	if len(classify) == 0 {
		return nil
	}
	return audit.WithTx(ctx, b.app.Pool, func(ctx context.Context) error {
		tx := audit.Tx(ctx, b.app.Pool)
		claimed := false
		for _, id := range slices.Sorted(maps.Keys(classify)) {
			var marker string
			err := tx.QueryRowContext(ctx, `INSERT INTO core.portable_recovered_audit (audit_id)
				VALUES ('legacy-restore:' || $1) ON CONFLICT DO NOTHING RETURNING audit_id`, id).Scan(&marker)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			claimed = true
		}
		if !claimed {
			return nil
		}
		if legacyCutoff.Valid {
			// A rebuilt journal can be missing older portable decisions.
			if _, err := tx.ExecContext(ctx, `INSERT INTO core.portable_recovered_audit (audit_id)
				SELECT id FROM core.audit_log WHERE ($2 OR created_at <= $1)
				AND (entity LIKE 'portable!_import!_%' ESCAPE '!'
				OR entity IN ('portable_contact_approval', 'portable_document_approval')) ON CONFLICT DO NOTHING`, legacyCutoff.Int64, unboundedLegacyReplay); err != nil {
				return err
			}
		}
		if file != nil {
			return b.classifyLegacyJournalPrefix(ctx, tx, file, replayEnd)
		}
		return nil
	})
}

// Stream just the implicated prefix after claiming a legacy start. A normal
// restart reads restore events only and retains no journal-sized list of IDs.
func (b *backups) classifyLegacyJournalPrefix(ctx context.Context, tx *sql.Tx, file *os.File, end int) error {
	const journalStartOffset = int64(0)
	if _, err := file.Seek(journalStartOffset, io.SeekStart); err != nil {
		return err
	}
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	for range end {
		if !scanner.Scan() {
			return scanner.Err()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		row, err := b.decodeAuditRow(scanner.Bytes())
		if err != nil {
			return err
		}
		if row.ID.IsZero() || !portableAuthorityAudit(row.Entity) {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO core.portable_recovered_audit (audit_id)
			SELECT id FROM core.audit_log WHERE id = $1 AND entity = $2 ON CONFLICT DO NOTHING`, row.ID, row.Entity); err != nil {
			return err
		}
	}
	return nil
}

// A refusal can close the preceding start for the same backup and actor.
// A later countdown request severs that association: it can be refused
// before it writes a start of its own.
func refusedLegacyRestoreStarts(events map[domain.ID]domain.AuditEntry) map[domain.ID]bool {
	ordered := slices.Collect(maps.Values(events))
	slices.SortFunc(ordered, func(a, b domain.AuditEntry) int {
		if a.CreatedAt.Equal(b.CreatedAt) {
			return strings.Compare(string(a.ID), string(b.ID))
		}
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	pending := make(map[domain.ID]domain.AuditEntry)
	scheduled := make(map[domain.ID]domain.AuditEntry)
	refused := make(map[domain.ID]bool)
	for _, row := range ordered {
		switch row.Field {
		case "started":
			if request, ok := scheduled[row.EntityID]; ok && request.ActorID == row.ActorID && request.CreatedAt.Before(row.CreatedAt) {
				pending[row.EntityID] = row
			} else {
				delete(pending, row.EntityID)
			}
			delete(scheduled, row.EntityID)
		case "schedule_requested":
			scheduled[row.EntityID] = row
			delete(pending, row.EntityID)
		case "cancelled":
			delete(scheduled, row.EntityID)
			delete(pending, row.EntityID)
		case "did_not_start":
			if start, ok := pending[row.EntityID]; ok && start.OldValue != classifiedRestoreStart &&
				!start.ActorID.IsZero() && start.ActorID == row.ActorID && start.CreatedAt.Before(row.CreatedAt) {
				refused[start.ID] = true
			}
			delete(scheduled, row.EntityID)
			delete(pending, row.EntityID)
		}
	}
	return refused
}

// recoverRestoreAudit puts back every kept restore row the audit log lacks: the rows a
// restore dropped with the database it replaced. A row the log has is left alone, so
// it runs at every start. A line that doesn't read is skipped and logged; one that
// can't be put back now is retried by the background worker.
func (b *backups) recoverRestoreAudit(ctx context.Context) (_ int, resultErr error) {
	defer func() {
		if resultErr == nil {
			b.portableAuditReady.Store(true)
		}
	}()
	if b.app.Audit == nil {
		return 0, nil
	}
	if b.app.Pool != nil {
		if err := b.classifyLegacyPortableAudit(ctx); err != nil {
			return 0, err
		}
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
		if len(raw) == 0 || string(raw) == restoreSnapshotBoundary {
			continue
		}
		if err := ctx.Err(); err != nil {
			return put, err
		}
		row, err := b.decodeAuditRow(raw)
		if err != nil {
			return put, err
		}
		if row.ID == "" {
			// A torn last line, from a crash mid-write, is the usual case.
			log.Printf("backups: line %d of the kept restore audit rows does not read; skipped", n)
			continue
		}
		added, err := b.recoverAuditRow(ctx, row)
		if err != nil {
			return put, err
		}
		if added {
			put++
		}
	}
	return put, sc.Err()
}

// Retry portable initialization independently once the audit journal is caught up.
func (b *backups) recoverStartup(ctx context.Context) (int, error) {
	var recovered int
	if !b.portableAuditReady.Load() {
		var err error
		recovered, err = b.recoverRestoreAudit(ctx)
		if err != nil {
			return recovered, err
		}
	}
	if b.initPortable != nil {
		return recovered, b.initPortable(ctx)
	}
	return recovered, nil
}

// Keep audit history imported from the outgoing database, but mark rows
// absent from the backup so they cannot authenticate staged portable work.
func (b *backups) recoverAuditRow(ctx context.Context, row domain.AuditEntry) (bool, error) {
	if b.app.Pool == nil || !portableAuthorityAudit(row.Entity) {
		return b.app.Audit.Recover(ctx, row)
	}
	var added bool
	err := audit.WithTx(ctx, b.app.Pool, func(ctx context.Context) error {
		var err error
		added, err = b.app.Audit.Recover(ctx, row)
		if err != nil || !added {
			return err
		}
		_, err = audit.Tx(ctx, b.app.Pool).ExecContext(ctx, `INSERT INTO core.portable_recovered_audit (audit_id)
			VALUES ($1) ON CONFLICT DO NOTHING`, row.ID)
		return err
	})
	return added && err == nil, err
}

func portableAuthorityAudit(entity string) bool {
	return strings.HasPrefix(entity, "portable_import_") || entity == "portable_contact_approval" || entity == "portable_document_approval"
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
			if _, err := b.recoverStartup(ctx); err == nil {
				return
			} else if ctx.Err() == nil {
				log.Printf("core: restore startup will retry: %v", err)
			}
			delay = min(2*delay, domain.RestoreAuditRetryLimit)
			timer.Reset(delay)
		}
	}
}
