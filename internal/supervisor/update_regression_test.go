package supervisor

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

type failFirstUndoLog struct {
	next  http.RoundTripper
	reads atomic.Int32
	limit int32
}

func (f *failFirstUndoLog) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/logs") && r.URL.Query().Get("timestamps") == "" && f.reads.Add(1) <= f.limit {
		return nil, errors.New("synthetic first log read failed")
	}
	return f.next.RoundTrip(r)
}

func TestUndoLogReadFailureUsesCommittedReport(t *testing.T) {
	for _, code := range []int{0, -1} {
		var labels map[string]string
		srv := fakeMigrateDocker(t, "rev", code, "reverted=3000,3001\n", &labels)
		client := srv.Client()
		transport := client.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		client.Transport = &failFirstUndoLog{next: transport, limit: 1}
		m := DockerMigrator{Docker: &DockerRuntime{Client: client, BaseURL: srv.URL, LogDir: t.TempDir()}}
		err := m.Revert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000, 3001})
		srv.Close()
		if err != nil {
			t.Errorf("exit %d: successful undo was reported as failed: %v", code, err)
		}
	}
}

func TestUnknownMigrationAlreadyGoneRestoresBeforeReturning(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := rollbackUpdater(t, &order, nil, rev)
	rt.removed = map[string]bool{"mig-unknown": true}
	up.Migrator = versionMigrator{order: &order, unknown: true, err: ErrMigrationUnknown}
	got, err := up.Apply(context.Background(), true)
	if !errors.Is(err, ErrMigrationUnknown) || !got.Restored || got.Rollback != "backup_restored" || !containsStep(order, "restore") {
		t.Fatalf("rollback was deferred: %+v %v order=%v", got, err, order)
	}
	if len(mailed(t, up)) != 1 {
		t.Fatal("expected final rollback notice")
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, step := range order {
		if step == "restore" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("restored %d times", count)
	}
}

func TestRejectedStartAndJournalFaultStillUndoes(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := unstartedUpdater(t, &order, rev)
	rt.beforeStart = func(id string) {
		if strings.HasPrefix(id, "new-") {
			up.Journal.failPhase = "candidate_starting"
			up.Journal.failRemaining = 1
		}
	}
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Rollback != "migrations_reversed" || got.Restored || len(rev.versions) != 2 {
		t.Fatalf("stale start marker prevented undo: %+v %v order=%v", got, err, order)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if containsStep(order, "restore") {
		t.Fatalf("unexpected restore: %v", order)
	}
}

// Even when all live reads fail, the independently saved log can prove the undo committed.
func TestUndoSavedLogProvesCommit(t *testing.T) {
	var labels map[string]string
	srv := fakeMigrateDocker(t, "rev", 0, "reverted=3000,3001\n", &labels)
	defer srv.Close()
	client := srv.Client()
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = &failFirstUndoLog{next: transport, limit: unreadableReportTries}
	rt := &DockerRuntime{Client: client, BaseURL: srv.URL, LogDir: t.TempDir()}
	m := DockerMigrator{Docker: rt}
	if err := m.RunRevert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000, 3001}, func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	logs, err := rt.SavedLog("rev", logLabelMigrate)
	if err != nil || revertedValue(logs) != "3000,3001" {
		t.Fatalf("saved report %q %v", logs, err)
	}
}

func TestCommittedUndoWithoutSavedLogRetainsContainer(t *testing.T) {
	var labels map[string]string
	srv := fakeMigrateDocker(t, "rev", 0, "reverted=3000,3001\n", &labels)
	defer srv.Close()
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL}
	m := DockerMigrator{Docker: rt}
	err := m.RunRevert(context.Background(), testReleaseImage, "togavsu-migrate-undo", []int{3000, 3001}, func(string) error { return nil })
	if !errors.Is(err, ErrRevertCleanup) || revertDidNotCommit(err) {
		t.Fatalf("commit incorrectly failed: %v", err)
	}
	info, err := rt.Inspect(context.Background(), "rev")
	if err != nil || info.Running {
		t.Fatalf("undo evidence not retained: %+v %v", info, err)
	}
}

func TestUnknownMigrationSavedReportPreservesNoChange(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := rollbackUpdater(t, &order, nil, rev)
	rt.removed = map[string]bool{"mig-unknown": true}
	rt.savedLogs = map[string]string{"mig-unknown": "migrated=false\n"}
	up.Migrator = versionMigrator{order: &order, unknown: true, err: ErrMigrationUnknown}
	got, err := up.Apply(context.Background(), true)
	if !errors.Is(err, ErrMigrationUnknown) || got.Restored || containsStep(order, "restore") || len(rev.versions) != 0 {
		t.Fatalf("no-change report ignored: %+v %v order=%v", got, err, order)
	}
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if containsStep(order, "restore") {
		t.Fatal("recovery restored despite no changes")
	}
}

func TestRejectedStartKeepsEvidenceWhileJournalUnavailable(t *testing.T) {
	var order []string
	rev := &scriptReverter{order: &order}
	up, rt := unstartedUpdater(t, &order, rev)
	rt.beforeStart = func(id string) {
		if strings.HasPrefix(id, "new-") {
			up.Journal.failPhase = "candidate_starting"
			up.Journal.failRemaining = 100
		}
	}
	got, err := up.Apply(context.Background(), true)
	if err == nil || got.Rollback != "cleanup_unreconciled" || got.Restored || len(rev.versions) != 0 {
		t.Fatalf("result %+v %v", got, err)
	}
	if stepIndex(order, "remove:new-") >= 0 {
		t.Fatalf("unstarted evidence deleted: %v", order)
	}
	up.Journal.failRemaining = 0
	if err := up.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rev.versions) != 2 || containsStep(order, "restore") {
		t.Fatalf("recovery failed to undo: %v", order)
	}
}
