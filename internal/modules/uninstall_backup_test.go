package modules_test

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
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
