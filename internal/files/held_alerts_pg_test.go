package files

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/storage"
)

// TestPGShareAlertWaitsForTheTransaction is the share link's storage alert: a file
// found missing while the link's transaction is open is reported once that
// transaction ends, and a mismatch found while the file streams afterwards is
// reported at once.
func TestPGShareAlertWaitsForTheTransaction(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	gone := e.create(e.staff, NewFile{Name: "gone.txt", MatterID: e.open}, "bytes that go missing")
	changed := e.create(e.staff, NewFile{Name: "changed.txt", MatterID: e.open}, "bytes that change on disk")
	count := func() int {
		t.Helper()
		alerts, err := e.svc.Alerts(ctx, e.admin)
		if err != nil {
			t.Fatal(err)
		}
		return len(alerts)
	}

	removeLocal(t, e, *gone.CurrentVersionID)
	held, send := HoldAlerts(ctx)
	err := audit.WithTx(held, e.pool, func(ctx context.Context) error {
		_, err := e.svc.OpenShared(ctx, e.staff, gone.ID, nil)
		if !errors.Is(err, storage.ErrNotFound) && !errors.Is(err, storage.ErrIntegrity) {
			t.Fatalf("open of a missing file = %v", err)
		}
		if n := count(); n != 0 {
			t.Fatalf("an alert was stored while the transaction was open: %d", n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Fatalf("an alert was stored before it was sent: %d", n)
	}
	send()
	if n := count(); n != 1 || e.mail.count() != 1 {
		t.Fatalf("after send: %d alerts, %d mails", n, e.mail.count())
	}

	corruptLocal(t, e, *changed.CurrentVersionID)
	held, send = HoldAlerts(ctx)
	var d *Download
	err = audit.WithTx(held, e.pool, func(ctx context.Context) error {
		var err error
		d, err = e.svc.OpenShared(ctx, e.staff, changed.ID, nil)
		return err
	})
	send()
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(io.Discard, d.Body)
	d.Close()
	if !errors.Is(err, storage.ErrIntegrity) {
		t.Fatalf("read of a changed file = %v", err)
	}
	if n := count(); n != 2 {
		t.Fatalf("a mismatch found after the transaction was not stored: %d alerts", n)
	}
}

// removeLocal deletes a stored object from the local backend.
func removeLocal(t *testing.T, e *env, object domain.ID) {
	t.Helper()
	var path string
	_ = filepath.Walk(e.root+"/local/objects", func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Name() == string(object) {
			path = p
		}
		return nil
	})
	if path == "" {
		t.Fatalf("object %s is not on the local backend", object)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
