package supervisor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A core the supervisor removes, as after an update, and a module container it
// replaces leave their logs in the log folder. A failed save doesn't stop the removal.
func TestRemovedContainerLogsAreSaved(t *testing.T) {
	engine := newFakeEngine()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	dir := filepath.Join(t.TempDir(), "logs")
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules", LogDir: dir}
	engine.containers["oldcore"] = &fakeContainer{id: "oldcore", name: "togavsu-core", state: "running",
		logs: []string{"2026-12-01T10:00:00.000000000Z serving\n", "2026-12-08T10:00:00.000000000Z stopping\n"}}
	engine.containers["mod1"] = &fakeContainer{id: "mod1", name: "togavsu-mod-clock", state: "running",
		labels: map[string]string{"togavsu.module": "clock"}, networks: map[string]any{"togavsu_modules": map[string]any{}}, logs: []string{"2026-12-02T09:00:00.000000000Z tick\n"}}

	if err := confirmAbsent("oldcore", logLabelCore, rt); err != nil {
		t.Fatal(err)
	}
	if err := rt.RemoveModule(t.Context(), "clock"); err != nil {
		t.Fatal(err)
	}
	if len(engine.containers) != 0 {
		t.Fatalf("containers left: %v", engine.containers)
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.log"))
	if err != nil || len(files) != 2 {
		t.Fatalf("saved log files: %v %v", files, err)
	}
	var core, mod string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		switch base := filepath.Base(f); {
		case strings.HasPrefix(base, "core-") && strings.HasSuffix(base, "-oldcore.log"):
			core = string(raw)
		case strings.HasPrefix(base, "togavsu-mod-clock-") && strings.HasSuffix(base, "-mod1.log"):
			mod = string(raw)
		default:
			t.Fatalf("unexpected log file %s", base)
		}
	}
	if core != "2026-12-01T10:00:00.000000000Z serving\n2026-12-08T10:00:00.000000000Z stopping\n" {
		t.Fatalf("core log: %q", core)
	}
	if mod != "2026-12-02T09:00:00.000000000Z tick\n" {
		t.Fatalf("module log: %q", mod)
	}

	// A failed save leaves no file and the removal still goes ahead.
	engine.failLogs = true
	engine.containers["next"] = &fakeContainer{id: "next", name: "togavsu-core-next", state: "running", logs: []string{"x\n"}}
	if err := confirmAbsent("next", logLabelCore, rt); err != nil {
		t.Fatalf("a failed log save must not stop the removal: %v", err)
	}
	if _, ok := engine.containers["next"]; ok {
		t.Fatal("the container must still be removed")
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*.log")); len(files) != 2 {
		t.Fatalf("a failed save must leave no file: %v", files)
	}

	// Log retention prunes the saved files like any other file in the folder.
	if n, err := PruneLogFiles(dir, time.Now().Add(401*24*time.Hour), 400*24*time.Hour); err != nil || n != 2 {
		t.Fatalf("pruned %d: %v", n, err)
	}
}

// Without a log folder nothing is saved and the logs endpoint isn't called.
func TestSaveLogsNeedsLogDir(t *testing.T) {
	engine := newFakeEngine()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL}
	engine.containers["c1"] = &fakeContainer{id: "c1", name: "togavsu-core", state: "running", logs: []string{"x\n"}}
	if err := confirmAbsent("c1", logLabelCore, rt); err != nil {
		t.Fatal(err)
	}
	for _, call := range engine.order {
		if strings.HasSuffix(call, "/logs") {
			t.Fatalf("logs read with no log folder: %v", engine.order)
		}
	}
}

// The migrate one-shot runs with a TTY, so Docker sends its logs as plain text.
// They're saved as sent, under a migrate label.
func TestMigrateContainerLogsAreSavedAsPlainText(t *testing.T) {
	engine := newFakeEngine()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	dir := filepath.Join(t.TempDir(), "logs")
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, LogDir: dir}
	want := "2026-12-08T10:00:00.000000000Z applying 0042\r\n2026-12-08T10:00:01.000000000Z migrated=true\r\n"
	engine.containers["mig1"] = &fakeContainer{id: "mig1", name: "togavsu-migrate-1", state: "exited", tty: true,
		logs: []string{"2026-12-08T10:00:00.000000000Z applying 0042\r\n", "2026-12-08T10:00:01.000000000Z migrated=true\r\n"}}
	u := &Updater{Runtime: rt}
	if err := u.confirmMigrationGone("", migrationStatus{ID: "mig1"}); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.log"))
	if len(files) != 1 || !strings.HasPrefix(filepath.Base(files[0]), "migrate-") || !strings.HasSuffix(files[0], "-mig1.log") {
		t.Fatalf("saved log files: %v", files)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || string(raw) != want {
		t.Fatalf("migrate log %q: %v", raw, err)
	}
}

// A copy that fails partway leaves no file, and the container is still removed.
func TestFailedLogCopyLeavesNoFile(t *testing.T) {
	engine := newFakeEngine()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	dir := filepath.Join(t.TempDir(), "logs")
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, LogDir: dir}
	engine.containers["bad"] = &fakeContainer{id: "bad", name: "togavsu-core", state: "running", badLogs: true, logs: []string{"first line\n"}}
	if _, err := rt.saveLogs(t.Context(), "bad", logLabelCore); err == nil {
		t.Fatal("a stream that isn't frames must fail the copy")
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*")); len(files) != 0 {
		t.Fatalf("a failed copy must leave no file: %v", files)
	}
	if err := confirmAbsent("bad", logLabelCore, rt); err != nil {
		t.Fatal(err)
	}
	if _, ok := engine.containers["bad"]; ok {
		t.Fatal("the container must still be removed")
	}
}

// A log stream that stalls is cut off at logSaveLimit and leaves no file.
func TestStalledLogSaveIsCutOff(t *testing.T) {
	old := logSaveLimit
	logSaveLimit = 200 * time.Millisecond
	t.Cleanup(func() { logSaveLimit = old })
	docker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/json") {
			_, _ = w.Write([]byte(`{"Config":{"Tty":true}}`))
			return
		}
		_, _ = w.Write([]byte("one line\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	t.Cleanup(docker.Close)
	dir := filepath.Join(t.TempDir(), "logs")
	rt := &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, LogDir: dir}
	start := time.Now()
	_, err := rt.saveLogs(t.Context(), "slow", logLabelCore)
	if !errors.Is(err, errLogSaveCutOff) {
		t.Fatalf("got %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("cut off after %s", took)
	}
	if files, _ := filepath.Glob(filepath.Join(dir, "*")); len(files) != 0 {
		t.Fatalf("a cut-off save must leave no file: %v", files)
	}
}

type slowSaveRuntime struct {
	*scriptRuntime
	delay time.Duration
	saved time.Time
}

func (r *slowSaveRuntime) SaveLogs(context.Context, string, string) {
	time.Sleep(r.delay)
	r.saved = time.Now()
}

// The rollback after a failed health check gets its full cleanup time, counted
// from after the new core's removal and log save, not before.
func TestAbortRollbackContextStartsAfterLogSave(t *testing.T) {
	var order []string
	script := &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "old", Labels: map[string]string{"togavsu.version": "1.0.0"}}}, health: errors.New("unhealthy")}
	up := testUpdater(t, script, &order)
	rt := &slowSaveRuntime{scriptRuntime: script, delay: 300 * time.Millisecond}
	up.Runtime = rt
	var deadline time.Time
	var ctxErr error
	called := false
	up.Rollback = func(ctx context.Context, _ string) error {
		called = true
		deadline, _ = ctx.Deadline()
		ctxErr = ctx.Err()
		return ErrPreserveWrites
	}
	_, _ = up.Apply(context.Background(), true)
	if !called || rt.saved.IsZero() {
		t.Fatalf("rollback called %v, logs saved at %v: %v", called, rt.saved, order)
	}
	if ctxErr != nil {
		t.Fatalf("rollback context already done: %v", ctxErr)
	}
	if earliest := rt.saved.Add(updateCleanupTimeout - 100*time.Millisecond); deadline.Before(earliest) {
		t.Fatalf("rollback deadline %v is before %v; its time started before the log save", deadline, earliest)
	}
}
