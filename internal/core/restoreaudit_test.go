package core

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

func newAuditService(t *testing.T, store *audit.Memory, at time.Time) *audit.Service {
	t.Helper()
	svc, err := audit.New(store, func() time.Time { return at })
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

// A restore swaps the database for a backup's. The restore rows written after that
// backup come back as they were, with their actor, source and time, and only once.
func TestRestoreAuditRowsComeBackAfterADatabaseSwap(t *testing.T) {
	ctx := context.Background()
	before := audit.NewMemory()
	at := time.Date(2026, 12, 11, 15, 4, 5, 0, time.UTC)
	b := &backups{app: &App{Audit: newAuditService(t, before, at)}, uploads: filepath.Join(t.TempDir(), "backup-uploads")}

	admin := domain.Principal{UserID: domain.ID("01900000-0000-7000-8000-0000000000a1"), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	token := domain.Principal{UserID: domain.ID("01900000-0000-7000-8000-0000000000a2"), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceAPIToken, TokenID: "tok-1"}
	if err := b.recordRestore(ctx, admin, "backup-1", "scheduled", "backup backup-1"); err != nil {
		t.Fatal(err)
	}
	// A crash mid-write leaves a torn line; the rows after it still read.
	f, err := os.OpenFile(b.restoreAuditPath(), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"id":"torn`); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := b.recordRestore(ctx, token, "backup-1", "cancelled", "backup backup-1"); err != nil {
		t.Fatal(err)
	}
	kept, err := before.Rows(ctx, audit.RowQuery{Entity: "restore"})
	if err != nil || len(kept) != 2 {
		t.Fatalf("rows before the swap: %v %v", kept, err)
	}

	// The backup held the first row and not the second.
	after := audit.NewMemory()
	if err := after.Append(ctx, kept[0]); err != nil {
		t.Fatal(err)
	}
	b.app.Audit = newAuditService(t, after, at.Add(time.Hour))
	n, err := b.recoverRestoreAudit(ctx)
	if err != nil || n != 1 {
		t.Fatalf("put back %d, %v; want 1", n, err)
	}
	got, err := after.Rows(ctx, audit.RowQuery{Entity: "restore"})
	if err != nil || len(got) != 2 {
		t.Fatalf("rows after the swap: %v %v", got, err)
	}
	back := got[1]
	want := kept[1]
	if back.ID != want.ID || back.ActorID != token.UserID || back.Source != string(domain.SourceAPIToken) ||
		back.Role != want.Role || back.Reason != want.Reason || back.Field != "cancelled" || !back.CreatedAt.Equal(at) {
		t.Fatalf("put back %+v, want %+v", back, want)
	}

	// Every start runs it; a row the log has is never added twice.
	if n, err := b.recoverRestoreAudit(ctx); err != nil || n != 0 {
		t.Fatalf("second pass put back %d, %v", n, err)
	}
}

// No kept rows is nothing to do.
func TestRestoreAuditWithNoFileDoesNothing(t *testing.T) {
	b := &backups{app: &App{Audit: newAuditService(t, audit.NewMemory(), time.Now())}, uploads: t.TempDir()}
	if n, err := b.recoverRestoreAudit(context.Background()); err != nil || n != 0 {
		t.Fatalf("put back %d, %v", n, err)
	}
}

func TestPortableStartupRetryDoesNotReplayCompletedAudit(t *testing.T) {
	ctx := context.Background()
	b := &backups{app: &App{Audit: newAuditService(t, audit.NewMemory(), time.Now())}, uploads: t.TempDir()}
	blocked := errors.New("portable initialization blocked")
	b.initPortable = func(context.Context) error { return blocked }
	if _, err := b.recoverStartup(ctx); !errors.Is(err, blocked) {
		t.Fatalf("first startup attempt: %v", err)
	}
	// Reading the audit path again would fail because it is now a directory.
	if err := os.Mkdir(b.restoreAuditPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	b.initPortable = func(context.Context) error { return nil }
	if n, err := b.recoverStartup(ctx); err != nil || n != 0 {
		t.Fatalf("portable retry replayed the audit: recovered=%d err=%v", n, err)
	}
}

func TestLegacyCountdownRefusalOnlyClosesItsOwnStart(t *testing.T) {
	at := time.Now()
	actor := domain.ID("admin")
	row := func(id, field string, when time.Time) domain.AuditEntry {
		return domain.AuditEntry{Meta: domain.Meta{ID: domain.ID(id), CreatedAt: when}, EntityID: "backup", Field: field, ActorID: actor}
	}
	events := map[domain.ID]domain.AuditEntry{
		"countdown": row("countdown", "schedule_requested", at),
		"start":     row("start", "started", at.Add(time.Second)),
		"refusal":   row("refusal", "did_not_start", at.Add(3*time.Second)),
	}
	if !refusedLegacyRestoreStarts(events)["start"] {
		t.Fatal("the refused countdown was treated as a restore")
	}
	events["later"] = row("later", "schedule_requested", at.Add(2*time.Second))
	if refusedLegacyRestoreStarts(events)["start"] {
		t.Fatal("a later countdown refusal was attributed to the earlier start")
	}
}

// A copy that can't be kept is owed, and no restore is set or starts until it is:
// the restore would drop the only copy of that history with the database.
func TestNoRestoreStartsWhileItsHistoryCopyIsOwed(t *testing.T) {
	ctx := context.Background()
	store := audit.NewMemory()
	dir := t.TempDir()
	blocked := filepath.Join(dir, "backup-uploads")
	// A file where the folder should be: nothing can be written under it.
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := &backups{app: &App{Audit: newAuditService(t, store, time.Now())}, uploads: blocked}
	admin := domain.Principal{UserID: domain.ID("01900000-0000-7000-8000-0000000000a1"), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}

	// The call-off is recorded; its copy is owed.
	if err := b.recordRestore(ctx, admin, "backup-1", "cancelled", "backup backup-1"); err != nil {
		t.Fatal(err)
	}
	if err := b.restoreAuditReady(ctx); !errors.Is(err, errRestoreAuditCopy) {
		t.Fatalf("set with a copy owed: %v", err)
	}
	if err := b.recordRestoreStart(ctx, admin, "backup-2", "backup backup-2"); !errors.Is(err, errRestoreAuditCopy) {
		t.Fatalf("started with a copy owed: %v", err)
	}
	if rows, _ := store.Rows(ctx, audit.RowQuery{Entity: "restore"}); len(rows) != 1 {
		t.Fatalf("a start that couldn't keep its copy was recorded: %d rows", len(rows))
	}

	// Simulate a core restart after the failed copy. Once the folder is writable,
	// reconciliation must find the committed row without any in-memory debt.
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	b = &backups{app: b.app, uploads: blocked}
	if err := b.recordRestoreStart(ctx, admin, "backup-2", "backup backup-2"); err != nil {
		t.Fatal(err)
	}
	after := audit.NewMemory()
	b.app.Audit = newAuditService(t, after, time.Now())
	if n, err := b.recoverRestoreAudit(ctx); err != nil || n != 2 {
		t.Fatalf("kept copies put back: %d, %v; want the call-off and the start", n, err)
	}
	rows, _ := after.Rows(ctx, audit.RowQuery{Entity: "restore"})
	if len(rows) != 2 || rows[0].Field != "cancelled" || rows[1].Field != "started" {
		t.Fatalf("kept rows: %+v", rows)
	}
}

// A shutdown while another core holds the durable audit file must not hang the
// countdown worker. The start is refused, and no new start row is recorded.
func TestRestoreShutdownWhileAuditLockHeld(t *testing.T) {
	ctx := context.Background()
	store := audit.NewMemory()
	b := &backups{app: &App{Audit: newAuditService(t, store, time.Now())}, uploads: t.TempDir()}
	held, err := os.OpenFile(b.restoreAuditPath(), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	s := &restoreSched{}
	admin := domain.Principal{UserID: domain.ID("01900000-0000-7000-8000-0000000000a1"), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	entered := make(chan struct{})
	result := make(chan error, 1)
	s.inflight.Add(1)
	go func() {
		defer s.inflight.Done()
		close(entered)
		result <- b.recordRestoreStart(s.quitCtx(), admin, "backup-1", "backup backup-1")
	}()
	<-entered
	deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	done := make(chan struct{})
	go func() { s.wait(deadline); s.close(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown blocked on the audit file lock")
	}
	if err := <-result; !errors.Is(err, errRestoreAuditCopy) {
		t.Fatalf("restore start: %v", err)
	}
	if rows, err := store.Rows(ctx, audit.RowQuery{Entity: "restore"}); err != nil || len(rows) != 0 {
		t.Fatalf("restore rows: %v %v", rows, err)
	}
	if err := syscall.Flock(int(held.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if err := b.recordRestoreStart(ctx, admin, "backup-1", "backup backup-1"); err != nil {
		t.Fatalf("retry after lock released: %v", err)
	}
}

type transientRestoreAuditStore struct {
	*audit.Memory
	fail bool
}

func (s *transientRestoreAuditStore) Append(ctx context.Context, row domain.AuditEntry) error {
	if s.fail {
		s.fail = false
		return errors.New("temporary database failure")
	}
	return s.Memory.Append(ctx, row)
}

func TestRestoreAuditRetriesAllRowsAfterTransientFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	b := &backups{app: &App{Audit: newAuditService(t, audit.NewMemory(), time.Now())}, uploads: t.TempDir()}
	admin := domain.Principal{UserID: domain.ID("01900000-0000-7000-8000-0000000000a1"), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	for _, field := range []string{"scheduled", "cancelled"} {
		if err := b.recordRestore(ctx, admin, "backup-1", field, "backup backup-1"); err != nil {
			t.Fatal(err)
		}
	}
	store := &transientRestoreAuditStore{Memory: audit.NewMemory(), fail: true}
	svc, err := audit.New(store, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	b.app.Audit = svc
	if _, err := b.recoverRestoreAudit(ctx); err == nil {
		t.Fatal("expected transient failure")
	}
	b.retryRestoreAudit(ctx, time.Millisecond)
	if rows, err := store.Rows(ctx, audit.RowQuery{Entity: "restore"}); err != nil || len(rows) != 2 {
		t.Fatalf("recovered %d rows: %v", len(rows), err)
	}
}

func TestRestoreAuditPreservesStaffEdits(t *testing.T) {
	ctx := context.Background()
	b := &backups{app: &App{Audit: newAuditService(t, audit.NewMemory(), time.Now()), installKey: []byte("synthetic-installation-key")}, uploads: t.TempDir()}
	staff := domain.Principal{UserID: domain.ID("01900000-0000-7000-8000-0000000000a2"), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	row, err := b.app.Audit.Record(ctx, staff, audit.Change{Entity: "matter", EntityID: "matter-1", Field: "name", Old: "Original text", New: "Private example"})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.reconcileRestoreAudit(ctx, true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(b.restoreAuditPath())
	if err != nil || bytes.Contains(raw, []byte("Private example")) {
		t.Fatal("missing or unsealed history")
	}
	b.app.Audit = newAuditService(t, audit.NewMemory(), time.Now())
	if n, err := b.recoverRestoreAudit(ctx); err != nil || n != 1 {
		t.Fatalf("recovered %d: %v", n, err)
	}
	got, err := b.app.Audit.Get(ctx, row.ID)
	if err != nil || got.ActorID != row.ActorID || got.Source != row.Source || got.NewValue != row.NewValue || got.OldValue != row.OldValue || !got.CreatedAt.Equal(row.CreatedAt) {
		t.Fatalf("lost audit metadata: %v", err)
	}
}
