package supervisor

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func TestModuleHealthReportsStartingRunningAndFailed(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/example/phone@"+testModuleDigest] = true
	rt := projectRuntime(t, engine, "togavsu")
	ctx := context.Background()
	h, err := rt.ModuleHealth(ctx, "phone")
	if err != nil || h.State != "missing" {
		t.Fatalf("before deploy: %+v %v", h, err)
	}
	if err := rt.DeployModule(ctx, moduleDep("phone", "tok-phone")); err != nil {
		t.Fatal(err)
	}
	h, err = rt.ModuleHealth(ctx, "phone")
	if err != nil || h.State != "failed" || strings.TrimSpace(h.Error) == "" {
		t.Fatalf("created container: %+v %v", h, err)
	}
	if err := rt.StartModule(ctx, "phone"); err != nil {
		t.Fatal(err)
	}
	h, err = rt.ModuleHealth(ctx, "phone")
	if err != nil || (h.State != "running" && h.State != "healthy") {
		t.Fatalf("started: %+v %v", h, err)
	}
	if h.Version != "1.0.0" {
		t.Fatalf("started version %q, want 1.0.0", h.Version)
	}
	c := containerByName(engine, rt.moduleRuntimeName("phone"))
	c.state = "exited"
	h, err = rt.ModuleHealth(ctx, "phone")
	if err != nil || h.State != "exited" {
		t.Fatalf("exited: %+v %v", h, err)
	}
}

func moduleHealthInspect(t *testing.T, status, health string) ModuleHealth {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/json", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("filters"), "togavsu.helper.module=phone") {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"Id": "mod1", "Names": []string{"/togavsu-mod-phone"}, "Image": "phone:1", "State": status,
			"Labels":          map[string]string{"togavsu.module": "phone", "togavsu.module.version": "1.0.0", "togavsu.role": "module"},
			"NetworkSettings": map[string]any{"Networks": map[string]any{"togavsu_modules": map[string]any{}}},
		}})
	})
	mux.HandleFunc("/v1.44/containers/mod1/json", func(w http.ResponseWriter, r *http.Request) {
		state := map[string]any{"Status": status}
		if health != "" {
			state["Health"] = map[string]any{"Status": health}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"State":  state,
			"Config": map[string]any{"Labels": map[string]string{"togavsu.module": "phone", "togavsu.module.version": "1.0.0"}},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	h, err := rt.ModuleHealth(context.Background(), "phone")
	if err != nil {
		t.Fatalf("inspect %s/%s: %v", status, health, err)
	}
	return h
}

func TestModuleHealthRemovalDuringInspect(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1.44/containers/json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`[{"Id":"old","Names":["/togavsu-mod-phone"],"Labels":{"togavsu.module":"phone"},"NetworkSettings":{"Networks":{"togavsu_modules":{}}}}]`))
	})
	srv := httptest.NewServer(mux) // The listed container is gone by inspect.
	defer srv.Close()
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	h, err := rt.ModuleHealth(t.Context(), "phone")
	if err != nil || h.State != "missing" || h.Module != "phone" {
		t.Fatalf("removal during inspect: %+v %v", h, err)
	}
}

func TestModuleHealthCreatedContainerIsFailed(t *testing.T) {
	h := moduleHealthInspect(t, "created", "")
	if h.State != "failed" {
		t.Fatalf("created container state %q, want failed: %+v", h.State, h)
	}
	if strings.TrimSpace(h.Error) == "" {
		t.Fatalf("created container left an empty error: %+v", h)
	}
	if h.State == "starting" {
		t.Fatalf("created container reported starting: %+v", h)
	}
}

func TestModuleHealthRunningHealthStartingStaysStarting(t *testing.T) {
	h := moduleHealthInspect(t, "running", "starting")
	if h.State != "starting" {
		t.Fatalf("running health starting: %+v", h)
	}
}

func TestModuleHealthStuckDockerStatesAreNotStarting(t *testing.T) {
	for _, status := range []string{"paused", "removing", "dead", "exited"} {
		h := moduleHealthInspect(t, status, "")
		if h.State == "starting" {
			t.Fatalf("%s container reported starting: %+v", status, h)
		}
		if h.State == "running" || h.State == "healthy" {
			t.Fatalf("%s container reported healthy: %+v", status, h)
		}
	}
	restarting := moduleHealthInspect(t, "restarting", "")
	if restarting.State != "starting" {
		t.Fatalf("restarting container: %+v", restarting)
	}
}

func TestModuleHealthReportsDockerHealthStartingAndUnhealthy(t *testing.T) {
	mux := http.NewServeMux()
	health := "starting"
	mux.HandleFunc("/v1.44/containers/json", func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Query().Get("filters"), "togavsu.helper.module=phone") {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"Id": "mod1", "Names": []string{"/togavsu-mod-phone"}, "Image": "phone:1", "State": "running",
			"Labels":          map[string]string{"togavsu.module": "phone", "togavsu.module.version": "1.0.0", "togavsu.role": "module"},
			"NetworkSettings": map[string]any{"Networks": map[string]any{"togavsu_modules": map[string]any{}}},
		}})
	})
	mux.HandleFunc("/v1.44/containers/mod1/json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"State":  map[string]any{"Status": "running", "Health": map[string]any{"Status": health}},
			"Config": map[string]any{"Labels": map[string]string{"togavsu.module": "phone", "togavsu.module.version": "1.0.0"}},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rt := &DockerRuntime{Client: srv.Client(), BaseURL: srv.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	h, err := rt.ModuleHealth(context.Background(), "phone")
	if err != nil || h.State != "starting" {
		t.Fatalf("health starting: %+v %v", h, err)
	}
	if h.Version != "1.0.0" {
		t.Fatalf("version %q", h.Version)
	}
	health = "unhealthy"
	h, err = rt.ModuleHealth(context.Background(), "phone")
	if err != nil || (h.State != "unhealthy" && h.State != "failed") {
		t.Fatalf("health unhealthy: %+v %v", h, err)
	}
	health = "healthy"
	h, err = rt.ModuleHealth(context.Background(), "phone")
	if err != nil || h.State != "healthy" {
		t.Fatalf("health healthy: %+v %v", h, err)
	}
}

func releaseCatalogIDs(t *testing.T) []string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var root string
	for {
		if _, err := os.Stat(filepath.Join(dir, "scripts", "release", "lib-release.sh")); err == nil {
			root = dir
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("repository root not found")
		}
		dir = parent
	}
	raw, err := os.ReadFile(filepath.Join(root, "scripts", "release", "lib-release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "IDS = '") {
			want = strings.Fields(strings.TrimSuffix(strings.TrimPrefix(line, "IDS = '"), "'.split()"))
			break
		}
	}
	if len(want) != 18 {
		t.Fatalf("lib-release.sh lists %d modules, want 18", len(want))
	}
	entries, err := os.ReadDir(filepath.Join(root, "scripts", "ci", "testdata", "release-modules"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		man := filepath.Join(root, "scripts", "ci", "testdata", "release-modules", entry.Name(), "package", "togavsu-module.yaml")
		body, err := os.ReadFile(man)
		if err != nil {
			t.Fatal(err)
		}
		id := ""
		for _, line := range strings.Split(string(body), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "id:") {
				id = strings.TrimSpace(strings.TrimPrefix(line, "id:"))
				break
			}
		}
		if id == "" {
			t.Fatalf("manifest %s has no id", man)
		}
		got = append(got, id)
	}
	sort.Strings(got)
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	if strings.Join(got, ",") != strings.Join(sortedWant, ",") {
		t.Fatalf("release manifests %v, lib-release.sh %v", got, want)
	}
	return want
}

func TestEighteenModulesReportIndependentHealth(t *testing.T) {
	ids := releaseCatalogIDs(t)
	engine := newFakeEngine()
	rt := projectRuntime(t, engine, "firm-b03")
	ctx := context.Background()
	for _, module := range ids {
		engine.images["ghcr.io/example/"+module+"@"+testModuleDigest] = true
		if err := rt.DeployModule(ctx, moduleDep(module, "tok-"+module)); err != nil {
			t.Fatalf("deploy %s: %v", module, err)
		}
		if err := rt.StartModule(ctx, module); err != nil {
			t.Fatalf("start %s: %v", module, err)
		}
		h, err := rt.ModuleHealth(ctx, module)
		if err != nil || (h.State != "running" && h.State != "healthy") {
			t.Fatalf("%s health %+v %v", module, h, err)
		}
		if n := len(containersNamed(engine, module)); n != 1 {
			t.Fatalf("%s containers %d", module, n)
		}
	}
	if err := rt.StopModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	portal, err := rt.ModuleHealth(ctx, "client-portal")
	if err != nil || portal.State == "running" || portal.State == "healthy" {
		t.Fatalf("stopped portal still healthy: %+v %v", portal, err)
	}
	phone, err := rt.ModuleHealth(ctx, "phone")
	if err != nil || (phone.State != "running" && phone.State != "healthy") {
		t.Fatalf("phone health changed with portal: %+v %v", phone, err)
	}
}

func TestModuleHealthRouteAndRetryKeepsOneContainer(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	srv, _ := moduleAPI(t, engine)
	res, raw := authJSON(t, srv.URL, http.MethodGet, "/v1/modules/client-portal", "")
	var h ModuleHealth
	if res.StatusCode != http.StatusOK || json.Unmarshal(raw, &h) != nil || h.State != "missing" {
		t.Fatalf("missing %d %s", res.StatusCode, raw)
	}
	if res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/client-portal", clockDeploymentFor("client-portal")); res.StatusCode != http.StatusOK {
		t.Fatalf("put %d %s", res.StatusCode, raw)
	}
	if res, raw := authJSON(t, srv.URL, http.MethodPost, "/v1/modules/client-portal/start", ""); res.StatusCode != http.StatusOK {
		t.Fatalf("start %d %s", res.StatusCode, raw)
	}
	if res, raw := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/client-portal", clockDeploymentFor("client-portal")); res.StatusCode != http.StatusOK {
		t.Fatalf("retry put %d %s", res.StatusCode, raw)
	}
	if res, raw := authJSON(t, srv.URL, http.MethodPost, "/v1/modules/client-portal/start", ""); res.StatusCode != http.StatusOK {
		t.Fatalf("retry start %d %s", res.StatusCode, raw)
	}
	if n := len(containersNamed(engine, "client-portal")); n != 1 {
		t.Fatalf("retry left %d containers", n)
	}
	res, raw = authJSON(t, srv.URL, http.MethodGet, "/v1/modules/client-portal", "")
	if res.StatusCode != http.StatusOK || json.Unmarshal(raw, &h) != nil || (h.State != "running" && h.State != "healthy") {
		t.Fatalf("after retry %d %s", res.StatusCode, raw)
	}
}

func clockDeploymentFor(module string) string {
	raw, _ := json.Marshal(ModuleDeployment{Egress: "proxy", Module: module, Version: "1.0.0", Image: "ghcr.io/example/" + module, Digest: testModuleDigest,
		Port: 8080, Secrets: map[string]string{"togavsu_api_token": "tok", "togavsu_db_password": "synthetic-db-pass", "togavsu_db_role": "togavsu_mod_" + module}})
	return string(raw)
}
