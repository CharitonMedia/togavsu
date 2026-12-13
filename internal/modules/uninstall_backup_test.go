package modules_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/supervisor"
)

// The backup an uninstall takes before deleting a module's data goes through the
// supervisor's backup route, which takes only its own reasons.
func TestUninstallBackupReasonIsOneTheSupervisorTakes(t *testing.T) {
	store := &supervisor.Store{Dir: t.TempDir(), Passphrase: "synthetic-passphrase",
		Dump: func(_ context.Context, w io.Writer) error {
			_, err := io.WriteString(w, "COPY core.synthetic_items (id) FROM stdin;\n1\n\\.\n")
			return err
		}}
	ops := &supervisor.Operations{Store: store, Gate: &supervisor.Gate{}}
	srv := httptest.NewServer(supervisor.NewMux("local-secret", ops, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer srv.Close()
	s := &modules.Supervisor{URL: srv.URL, Secret: "local-secret"}
	b, err := s.Create(context.Background(), modules.UninstallBackupReason)
	if err != nil || b.ID == "" || b.SHA256 == "" {
		t.Fatalf("backup: %+v %v", b, err)
	}
	if got, err := s.Get(context.Background(), b.ID); err != nil || got.SHA256 != b.SHA256 {
		t.Fatalf("the backup can't be found: %+v %v", got, err)
	}
	if _, err := s.Create(context.Background(), "before deleting module matter-clock data"); err == nil {
		t.Fatal("the supervisor took a reason that isn't one of its own")
	}
}

// The core's pin, check and list calls fit the supervisor's routes, and a
// supervisor from before pins reads as one that needs an update.
func TestBackupKeeperAgainstTheSupervisor(t *testing.T) {
	ctx := context.Background()
	store := &supervisor.Store{Dir: t.TempDir(), Passphrase: "synthetic-passphrase",
		Dump: func(_ context.Context, w io.Writer) error {
			_, err := io.WriteString(w, "COPY core.synthetic_items (id) FROM stdin;\n1\n\\.\n")
			return err
		}}
	ops := &supervisor.Operations{Store: store, Gate: &supervisor.Gate{}}
	srv := httptest.NewServer(supervisor.NewMux("local-secret", ops, slog.New(slog.NewTextHandler(io.Discard, nil))))
	defer srv.Close()
	s := &modules.Supervisor{URL: srv.URL, Secret: "local-secret"}
	var _ modules.BackupKeeper = s
	b, err := s.Create(ctx, modules.UninstallBackupReason)
	if err != nil {
		t.Fatal(err)
	}
	holder := modules.UninstallPin("matter-clock")
	if err := s.Pin(ctx, b.ID, holder); err != nil {
		t.Fatal(err)
	}
	all, err := s.List(ctx)
	if err != nil || len(all) != 1 || len(all[0].Pins) != 1 || all[0].Pins[0] != holder {
		t.Fatalf("list: %+v %v", all, err)
	}
	if err := s.Check(ctx, b.ID); err != nil {
		t.Fatalf("check: %v", err)
	}
	path := filepath.Join(store.Dir, b.ID+".tgbk")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw[:len(raw)/2], 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(ctx, b.ID); !errors.Is(err, modules.ErrBackupUnreadable) {
		t.Fatalf("check of a cut archive: %v", err)
	}
	if err := s.Unpin(ctx, b.ID, holder); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, b.ID); err != nil || len(got.Pins) != 0 {
		t.Fatalf("after unpin: %+v %v", got, err)
	}

	old := httptest.NewServer(http.NotFoundHandler())
	defer old.Close()
	o := &modules.Supervisor{URL: old.URL, Secret: "local-secret"}
	for name, err := range map[string]error{"pin": o.Pin(ctx, b.ID, holder), "unpin": o.Unpin(ctx, b.ID, holder), "check": o.Check(ctx, b.ID)} {
		if !errors.Is(err, modules.ErrSupervisorTooOld) {
			t.Fatalf("%s against an older supervisor: %v", name, err)
		}
	}
}
