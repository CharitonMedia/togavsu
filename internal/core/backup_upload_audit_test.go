package core

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// watchedAuditStore counts the rows each query reads.
type watchedAuditStore struct {
	*audit.Memory
	queries []audit.RowQuery
	read    int
}

func (w *watchedAuditStore) Rows(ctx context.Context, q audit.RowQuery) ([]domain.AuditEntry, error) {
	rows, err := w.Memory.Rows(ctx, q)
	w.queries = append(w.queries, q)
	w.read += len(rows)
	return rows, err
}

// TestBackupUploadLooksUpOnlyPendingParts: an upload with many parts already
// audited reads only the rows of the parts still pending, by their ids, and
// writes the missing one under its sender and its own row id.
func TestBackupUploadLooksUpOnlyPendingParts(t *testing.T) {
	ctx := context.Background()
	store := &watchedAuditStore{Memory: audit.NewMemory()}
	svc, err := audit.New(store, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := &backups{app: &App{Audit: svc}}
	upload := domain.ID("upload-audit-id")
	admin := domain.Principal{UserID: domain.SystemUserID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	bot := domain.Principal{UserID: domain.ID("bot-user"), Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceAPIToken, TokenID: domain.ID("bot-token")}

	const earlier = 200
	var committed pendingPart
	for i := range earlier {
		row, err := domain.NewID()
		if err != nil {
			t.Fatal(err)
		}
		committed = pendingPart{Note: fmt.Sprintf("bytes %d to %d of 1000", i, i), By: senderOf(admin), Row: row}
		if err := b.recordReceived(ctx, string(upload), committed); err != nil {
			t.Fatal(err)
		}
	}
	missingRow, err := domain.NewID()
	if err != nil {
		t.Fatal(err)
	}
	missing := pendingPart{Note: "bytes 200 to 200 of 1000", By: senderOf(bot), Row: missingRow}
	meta := chunkMeta{AuditID: string(upload), Pending: []pendingPart{committed, missing}}

	wrote, err := b.auditReceived(ctx, &meta)
	if err != nil || !wrote {
		t.Fatalf("auditReceived = %v, %v", wrote, err)
	}
	if len(store.queries) != 1 || !slices.Equal(store.queries[0].IDs, []domain.ID{committed.Row, missing.Row}) {
		t.Fatalf("queries = %+v, want one lookup of the two pending rows", store.queries)
	}
	if store.read > len(meta.Pending)+1 {
		t.Fatalf("read %d rows for 2 pending parts", store.read)
	}
	if len(meta.Pending) != 1 || meta.Pending[0].Row != missing.Row {
		t.Fatalf("still pending: %+v", meta.Pending)
	}
	row, err := svc.Get(ctx, missing.Row)
	if err != nil || row.NewValue != missing.Note || row.ActorID != bot.UserID || row.EntityID != upload {
		t.Fatalf("written row = %+v, %v", row, err)
	}

	// Once the row is seen, the part leaves the list and nothing more is written.
	wrote, err = b.auditReceived(ctx, &meta)
	if err != nil || wrote || len(meta.Pending) != 0 {
		t.Fatalf("second pass = %v, %v, pending %+v", wrote, err, meta.Pending)
	}
	if all, _ := store.Memory.Rows(ctx, audit.RowQuery{Entity: "backup_upload", EntityID: upload, Field: "received"}); len(all) != earlier+1 {
		t.Fatalf("received rows = %d, want %d", len(all), earlier+1)
	}
}
