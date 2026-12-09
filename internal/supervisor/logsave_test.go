package supervisor

import (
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

	if err := confirmAbsent("oldcore", rt); err != nil {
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
	if err := confirmAbsent("next", rt); err != nil {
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
	if err := confirmAbsent("c1", rt); err != nil {
		t.Fatal(err)
	}
	for _, call := range engine.order {
		if strings.HasSuffix(call, "/logs") {
			t.Fatalf("logs read with no log folder: %v", engine.order)
		}
	}
}
