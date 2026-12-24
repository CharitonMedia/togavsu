package files

import (
	"context"
	"net/http"
	"os"
	"strings"
	"testing"
)

// An install that updates to this release has files marked both firm-only and shared,
// which the earlier release hid from the client. Migration 2580 turns sharing off on
// them, trashed ones included, so the update shows the client nothing new. A file that
// was only shared stays shared, and a firm-only file shared again afterward is visible.
func TestPGUpgradeKeepsFirmOnlySharedFilesHidden(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	both := e.create(e.attorney, NewFile{Name: "strategy.pdf", MatterID: e.open, AttorneyOnly: true, SharedWithClient: true}, "synthetic strategy")
	shared := e.create(e.staff, NewFile{Name: "engagement.pdf", MatterID: e.open, SharedWithClient: true}, "synthetic engagement")
	trashed := e.create(e.attorney, NewFile{Name: "old-notes.pdf", MatterID: e.open, AttorneyOnly: true, SharedWithClient: true}, "synthetic notes")
	if _, err := e.svc.Trash(ctx, e.attorney, trashed.ID); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile("migrations/2580_firm_only_files_not_shared.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, down, ok := strings.Cut(string(raw), "-- +goose Down")
	if !ok {
		t.Fatal("migration 2580 has no down section")
	}
	// The test database is already at this release, so step back to before 2580 and
	// run it over the files above, as an update does.
	if _, err := e.pool.ExecContext(ctx, down); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.ExecContext(ctx, up); err != nil {
		t.Fatal(err)
	}

	client := e.as(e.client)
	clientGets := func(step string, f FileView, want int) {
		t.Helper()
		if code, body := e.call(client, "GET", downloadPath(f), ""); code != want {
			t.Fatalf("%s: client download of %s = %d %s, want %d", step, f.Name, code, body, want)
		}
	}
	flag := func(step string, f FileView, want int) {
		t.Helper()
		var got int
		if err := e.pool.QueryRowContext(ctx, `SELECT shared_with_client FROM files WHERE id = $1`, string(f.ID)).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s: %s shared_with_client = %d, want %d", step, f.Name, got, want)
		}
	}
	clientGets("after the update", both, http.StatusNotFound)
	clientGets("after the update", shared, http.StatusOK)
	flag("after the update", both, 0)
	flag("after the update", trashed, 0)
	flag("after the update", shared, 1)
	rows, _, err := e.svc.List(ctx, e.client, ListQuery{MatterID: e.open})
	if got := ids(rows); err != nil || got[both.ID] || got[trashed.ID] || !got[shared.ID] {
		t.Fatalf("client list after the update = %v %v", rows, err)
	}

	// A failed update puts the marks back, but only on files that are still firm-only:
	// the earlier release hides those from the client either way. A file the firm stopped
	// keeping to itself in between stays unshared.
	opened := e.create(e.attorney, NewFile{Name: "draft.pdf", MatterID: e.open, AttorneyOnly: true, SharedWithClient: true}, "synthetic draft")
	if _, err := e.pool.ExecContext(ctx, up); err == nil {
		t.Fatal("the update ran twice without its rollback")
	}
	if _, err := e.pool.ExecContext(ctx, down); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.ExecContext(ctx, up); err != nil {
		t.Fatal(err)
	}
	flag("after the update again", opened, 0)
	if _, err := e.pool.ExecContext(ctx, `UPDATE files SET attorney_only = 0 WHERE id = $1`, string(opened.ID)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.pool.ExecContext(ctx, down); err != nil {
		t.Fatal(err)
	}
	flag("after a rollback", both, 1)
	flag("after a rollback", trashed, 1)
	flag("after a rollback", shared, 1)
	flag("after a rollback", opened, 0)
	var left int
	if err := e.pool.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.tables WHERE table_name = 'files_unshared_2580'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the rollback left its table: %d %v", left, err)
	}

	// The update runs again and hides them again.
	if _, err := e.pool.ExecContext(ctx, up); err != nil {
		t.Fatal(err)
	}
	flag("updated again", both, 0)
	flag("updated again", trashed, 0)
	clientGets("updated again", both, http.StatusNotFound)

	// Someone at the firm shares the firm-only file again on purpose.
	if code, body := e.call(e.as(e.attorney), "PATCH", "/api/v1/files/"+string(both.ID), `{"shared_with_client":true}`); code != http.StatusOK {
		t.Fatalf("share again = %d %s", code, body)
	}
	clientGets("shared again", both, http.StatusOK)
}
