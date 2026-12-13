package supervisor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// Putting the database back after the new core failed to start begins after its
// removal and log save, and has no deadline: a canceled request or a slow log save
// can't cut the restore short.
func TestAbortRollbackContextStartsAfterLogSave(t *testing.T) {
	var order []string
	script := &scriptRuntime{order: &order, cores: []ContainerInfo{{ID: "old", Labels: map[string]string{"togavsu.version": "1.0.0"}}}, neverStart: true}
	up := testUpdater(t, script, &order)
	rt := &slowSaveRuntime{scriptRuntime: script, delay: 300 * time.Millisecond}
	up.Runtime = rt
	var hasDeadline bool
	var ctxErr error
	var called time.Time
	up.Restore = func(ctx context.Context, _ string) error {
		called = time.Now()
		_, hasDeadline = ctx.Deadline()
		ctxErr = ctx.Err()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	up.Notify = func(context.Context, string, string) {}
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	_, _ = up.Apply(ctx, true)
	if called.IsZero() || rt.saved.IsZero() {
		t.Fatalf("restore called at %v, logs saved at %v: %v", called, rt.saved, order)
	}
	if called.Before(rt.saved) {
		t.Fatalf("restore at %v began before the log save at %v", called, rt.saved)
	}
	if ctxErr != nil || hasDeadline {
		t.Fatalf("restore context done %v, deadline %v", ctxErr, hasDeadline)
	}
}

// An ordinary update's migration saves the migrate one-shot's logs before Docker
// removes the container, not only the restart path.
func TestRunMigrationSavesMigrateLogs(t *testing.T) {
	const out = "2026-12-09T10:00:00.000000000Z applying 0042\r\n2026-12-09T10:00:01.000000000Z migrated=true\r\n2026-12-09T10:00:01.000000000Z applied=42\r\n2026-12-09T10:00:01.000000000Z migrate-report=done\r\n"
	var mu sync.Mutex
	var order []string
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/images/create", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("{\"status\":\"Status: downloaded\"}\n"))
	})
	mux.HandleFunc("/v1.44/containers/create", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"Id": "mig"})
	})
	mux.HandleFunc("/v1.44/containers/mig/start", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("/v1.44/containers/mig/stop", func(w http.ResponseWriter, r *http.Request) { note("stop"); w.WriteHeader(http.StatusNotModified) })
	mux.HandleFunc("/v1.44/containers/mig/wait", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]int{"StatusCode": 0})
	})
	gone := false
	mux.HandleFunc("/v1.44/containers/mig/json", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if gone {
			http.Error(w, "no such container", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"Id":"mig","State":{"Status":"exited","Running":false},"Config":{"Tty":true}}`))
	})
	mux.HandleFunc("/v1.44/containers/mig/logs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("timestamps") == "1" {
			note("save")
		}
		_, _ = w.Write([]byte(out))
	})
	mux.HandleFunc("/v1.44/containers/mig", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			http.NotFound(w, r)
			return
		}
		note("remove")
		mu.Lock()
		gone = true
		mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	dir := filepath.Join(t.TempDir(), "logs")
	st, err := (DockerMigrator{Docker: &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, LogDir: dir}}).RunMigration(context.Background(), testReleaseImage, "togavsu-migrate-once", nil)
	if err != nil || !st.Ran || st.CleanupPending {
		t.Fatalf("migration %+v: %v", st, err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.log"))
	if len(files) != 1 || !strings.HasPrefix(filepath.Base(files[0]), "migrate-") {
		t.Fatalf("saved log files: %v", files)
	}
	if raw, err := os.ReadFile(files[0]); err != nil || string(raw) != out {
		t.Fatalf("migrate log %q: %v", raw, err)
	}
	mu.Lock()
	defer mu.Unlock()
	save, remove := -1, -1
	for i, o := range order {
		if o == "save" && save < 0 {
			save = i
		}
		if o == "remove" && remove < 0 {
			remove = i
		}
	}
	if save < 0 || remove < 0 || save > remove || order[0] != "stop" {
		t.Fatalf("stop, save and remove order: %v", order)
	}
}
