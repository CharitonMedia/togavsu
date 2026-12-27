package supervisor

import (
	"archive/tar"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var dockerContainerName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// releaseModuleIDs are the 18 module images a signed release ships.
var releaseModuleIDs = []string{
	"matter-clock", "documents", "email", "client-portal", "lawpay-docuseal", "quickbooks",
	"intake", "discovery", "phone", "phone-zoom", "phone-google", "workflows", "matter-wiki",
	"quick-notes", "todays-docket", "mileage-log", "google-notebooklm", "mo-estate-planning",
}

func projectRuntime(t *testing.T, engine *fakeEngine, project string) *DockerRuntime {
	t.Helper()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	return &DockerRuntime{
		Client:             docker.Client(),
		BaseURL:            docker.URL,
		Project:            project,
		Network:            project + "_default",
		ModuleNetwork:      project + "_modules",
		ModuleVolumePrefix: project + "_mod_",
		HelperImage:        "helper:synthetic",
	}
}

func moduleDep(module, token string) ModuleDeployment {
	return ModuleDeployment{
		Egress: "proxy", Module: module, Version: "1.0.0",
		Image: "ghcr.io/example/" + module, Digest: testModuleDigest, Port: 8080,
		Secrets: map[string]string{"togavsu_api_token": token},
	}
}

func emptyModuleContainer(id, name, module, network, state string) *fakeContainer {
	return &fakeContainer{
		id: id, name: name,
		labels:   map[string]string{"togavsu.role": "module", "togavsu.module": module},
		state:    state,
		networks: map[string]any{network: map[string]any{}},
		files:    map[string]*tar.Header{},
		data:     map[string]string{},
	}
}

func containersNamed(engine *fakeEngine, module string) []*fakeContainer {
	engine.mu.Lock()
	defer engine.mu.Unlock()
	var found []*fakeContainer
	for _, c := range engine.containers {
		if c.labels["togavsu.module"] == module {
			found = append(found, c)
		}
	}
	return found
}

func containerByName(engine *fakeEngine, name string) *fakeContainer {
	engine.mu.Lock()
	defer engine.mu.Unlock()
	for _, c := range engine.containers {
		if c.name == name {
			return c
		}
	}
	return nil
}

func TestModuleRuntimeNameIsScopedToProject(t *testing.T) {
	engine := newFakeEngine()
	a := projectRuntime(t, engine, "firm-a")
	b := projectRuntime(t, engine, "firm-b")
	if got := a.moduleRuntimeName("client-portal"); got == b.moduleRuntimeName("client-portal") || !dockerContainerName.MatchString(got) {
		t.Fatalf("firm-a name %s", got)
	}
	if got := b.moduleRuntimeName("client-portal"); got == "togavsu-mod-client-portal" || !dockerContainerName.MatchString(got) {
		t.Fatalf("firm-b name %s", got)
	}
	if ModuleContainerName("client-portal") != "togavsu-mod-client-portal" {
		t.Fatal("routing alias changed")
	}
	def := &DockerRuntime{Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
	if got := def.moduleRuntimeName("matter-clock"); got != "togavsu-mod-matter-clock" {
		t.Fatalf("default project name %s", got)
	}
}

func TestTwoProjectsWithOverlappingModulesStayIndependent(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	a := projectRuntime(t, engine, "firm-a")
	b := projectRuntime(t, engine, "firm-b")
	ctx := context.Background()

	if err := a.DeployModule(ctx, moduleDep("client-portal", "tok-a")); err != nil {
		t.Fatalf("firm-a deploy: %v", err)
	}
	if err := b.DeployModule(ctx, moduleDep("client-portal", "tok-b")); err != nil {
		t.Fatalf("firm-b deploy: %v", err)
	}
	ca := containerByName(engine, a.moduleRuntimeName("client-portal"))
	cb := containerByName(engine, b.moduleRuntimeName("client-portal"))
	if ca == nil || cb == nil {
		t.Fatalf("containers a=%v b=%v", ca, cb)
	}
	if ca.labels["togavsu.project"] != "firm-a" || cb.labels["togavsu.project"] != "firm-b" {
		t.Fatalf("project labels %v %v", ca.labels, cb.labels)
	}
	bodyA, _ := json.Marshal(ca.body)
	bodyB, _ := json.Marshal(cb.body)
	if !strings.Contains(string(bodyA), `"Aliases":["togavsu-mod-client-portal"]`) ||
		!strings.Contains(string(bodyB), `"Aliases":["togavsu-mod-client-portal"]`) {
		t.Fatalf("routing aliases a=%s b=%s", bodyA, bodyB)
	}

	if err := a.StartModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	if err := b.StartModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	if err := a.StopModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	if ca.state != "exited" || cb.state != "running" {
		t.Fatalf("stop crossed projects: a=%s b=%s", ca.state, cb.state)
	}
	if err := a.StartModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	if err := a.RemoveModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	if containerByName(engine, a.moduleRuntimeName("client-portal")) != nil {
		t.Fatal("firm-a container remained")
	}
	if containerByName(engine, b.moduleRuntimeName("client-portal")) == nil || cb.state != "running" {
		t.Fatal("firm-a removal changed firm-b")
	}
}

func TestStoppedLegacyContainerDoesNotBlockOtherProject(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	engine.containers["legacy"] = emptyModuleContainer("legacy", "togavsu-mod-client-portal", "client-portal", "firm-a_modules", "exited")
	b := projectRuntime(t, engine, "firm-b")
	if err := b.DeployModule(context.Background(), moduleDep("client-portal", "tok-b")); err != nil {
		t.Fatalf("firm-b deploy beside stopped legacy container: %v", err)
	}
	legacy := engine.containers["legacy"]
	if legacy == nil || legacy.state != "exited" {
		t.Fatal("firm-b removed or started the stopped legacy container")
	}
	if containerByName(engine, b.moduleRuntimeName("client-portal")) == nil {
		t.Fatal("firm-b container missing")
	}
}

func TestRepeatInstallReplacesOwnStoppedContainer(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	a := projectRuntime(t, engine, "firm-a")
	b := projectRuntime(t, engine, "firm-b")
	ctx := context.Background()
	if err := a.DeployModule(ctx, moduleDep("client-portal", "tok-a1")); err != nil {
		t.Fatal(err)
	}
	if err := b.DeployModule(ctx, moduleDep("client-portal", "tok-b1")); err != nil {
		t.Fatal(err)
	}
	if err := a.StartModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	if err := a.StopModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	stopped := containerByName(engine, a.moduleRuntimeName("client-portal"))
	if stopped == nil || stopped.state != "exited" {
		t.Fatal("firm-a container was not stopped")
	}
	if err := a.DeployModule(ctx, moduleDep("client-portal", "tok-a2")); err != nil {
		t.Fatalf("repeat install: %v", err)
	}
	if containerByName(engine, a.moduleRuntimeName("client-portal")) == nil {
		t.Fatal("repeat install left no firm-a container")
	}
	if got := containersNamed(engine, "client-portal"); len(got) != 2 {
		t.Fatalf("repeat install container count %d", len(got))
	}
	other := containerByName(engine, b.moduleRuntimeName("client-portal"))
	if other == nil || other.data["/run/secrets/togavsu_api_token"] != "tok-b1" {
		t.Fatal("repeat install changed the other project")
	}
}

func TestUnrelatedContainerWithLegacyNameIsNeverRemoved(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	foreign := emptyModuleContainer("foreign", "togavsu-mod-client-portal", "client-portal", "other-firm_modules", "running")
	foreign.labels["togavsu.project"] = "other-firm"
	engine.containers["foreign"] = foreign
	engine.containers["stranger"] = &fakeContainer{
		id: "stranger", name: "someone-elses-portal",
		labels: map[string]string{"app": "unrelated"},
		state:  "running", networks: map[string]any{"bridge": map[string]any{}},
		files: map[string]*tar.Header{}, data: map[string]string{},
	}
	b := projectRuntime(t, engine, "firm-b")
	ctx := context.Background()
	if err := b.DeployModule(ctx, moduleDep("client-portal", "tok-b")); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	if err := b.RemoveModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	if engine.containers["foreign"] == nil || engine.containers["foreign"].state != "running" {
		t.Fatal("removed or stopped an unrelated project's container")
	}
	if engine.containers["stranger"] == nil {
		t.Fatal("removed an unrelated container")
	}
}

func TestLegacyOwnedContainerIsAdoptedOnUpgrade(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	legacy := emptyModuleContainer("legacy", "togavsu-mod-client-portal", "client-portal", "firm-a_modules", "running")
	legacy.body = map[string]any{"HostConfig": map[string]any{"Binds": []any{"firm-a_mod_client-portal_data:/data"}}}
	engine.containers["legacy"] = legacy
	a := projectRuntime(t, engine, "firm-a")
	if err := a.StartModule(context.Background(), "client-portal"); err != nil {
		t.Fatalf("legacy owned container was not found: %v", err)
	}
	if err := a.DeployModule(context.Background(), moduleDep("client-portal", "tok-a")); err != nil {
		t.Fatalf("upgrade deploy: %v", err)
	}
	if engine.containers["legacy"] != nil {
		t.Fatal("owned legacy container was left in place")
	}
	upgraded := containerByName(engine, a.moduleRuntimeName("client-portal"))
	if upgraded == nil || upgraded.labels["togavsu.project"] != "firm-a" {
		t.Fatal("upgrade did not create the project-scoped container")
	}
}

func TestUpgradeAndRollbackLegacyPersistedModules(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "b02-persisted-modules.json"))
	if err != nil {
		t.Fatal(err)
	}
	var persisted struct {
		Projects []struct {
			Project string `json:"project"`
			Modules []struct {
				Module    string `json:"module"`
				Version   string `json:"version"`
				Container string `json:"container"`
				State     string `json:"state"`
			} `json:"modules"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	engine := newFakeEngine()
	for _, project := range persisted.Projects {
		for i, mod := range project.Modules {
			id := project.Project + "-" + mod.Module
			if i > 0 {
				id += "-extra"
			}
			c := emptyModuleContainer(id, mod.Container, mod.Module, project.Project+"_modules", mod.State)
			c.labels["togavsu.module.version"] = mod.Version
			c.body = map[string]any{"Image": "ghcr.io/example/" + mod.Module + "@" + testModuleDigest}
			engine.containers[id] = c
		}
	}
	a := projectRuntime(t, engine, "firm-a")
	b := projectRuntime(t, engine, "firm-b")
	ctx := context.Background()
	if err := a.StartModule(ctx, "client-portal"); err != nil {
		t.Fatalf("upgrade start firm-a legacy: %v", err)
	}
	if engine.containers["firm-a-client-portal"].state != "running" {
		t.Fatal("firm-a legacy container did not start")
	}
	if err := b.StopModule(ctx, "client-portal"); err != nil {
		t.Fatalf("firm-b stop: %v", err)
	}
	if engine.containers["firm-a-matter-clock-extra"].state != "running" {
		t.Fatal("firm-b stop changed firm-a")
	}

	v1Digest := testModuleDigest
	v2Digest := "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	if v1Digest == v2Digest {
		t.Fatal("upgrade and rollback must use distinct image digests")
	}
	v1Ref := "ghcr.io/example/client-portal@" + v1Digest
	v2Ref := "ghcr.io/example/client-portal@" + v2Digest
	engine.images[v1Ref] = true
	engine.images[v2Ref] = true
	vol := "firm-a_mod_client-portal_data"
	engine.volumes = map[string]map[string]string{vol: {"togavsu.role": "module-data", "togavsu.module": "client-portal", "persisted": "client-portal-state"}}
	legacy := engine.containers["firm-a-client-portal"]
	legacy.body = map[string]any{"Image": v1Ref, "HostConfig": map[string]any{"Binds": []any{vol + ":/data"}}}
	upgrade := moduleDep("client-portal", "tok-upgraded")
	upgrade.Version = "2.0.0"
	upgrade.Digest = v2Digest
	upgrade.DataDir = "/data"
	if err := a.DeployModule(ctx, upgrade); err != nil {
		t.Fatalf("upgrade deploy: %v", err)
	}
	upgraded := containerByName(engine, a.moduleRuntimeName("client-portal"))
	if upgraded == nil {
		t.Fatal("upgrade did not write the project-scoped container")
	}
	if got, _ := upgraded.body["Image"].(string); got != v2Ref {
		t.Fatalf("upgrade image %q, want %q", got, v2Ref)
	}
	if engine.volumes[vol]["persisted"] != "client-portal-state" {
		t.Fatal("upgrade lost persisted module data")
	}
	if binds, _ := upgraded.body["HostConfig"].(map[string]any)["Binds"].([]any); len(binds) != 1 || binds[0] != vol+":/data" {
		t.Fatalf("upgrade binds %v", upgraded.body["HostConfig"])
	}
	if err := a.StartModule(ctx, "client-portal"); err != nil {
		t.Fatalf("upgrade start: %v", err)
	}

	prior := moduleDep("client-portal", "tok-rollback")
	prior.Digest = v1Digest
	prior.DataDir = "/data"
	if err := a.DeployModule(ctx, prior); err != nil {
		t.Fatalf("rollback deploy: %v", err)
	}
	rolled := containerByName(engine, a.moduleRuntimeName("client-portal"))
	if rolled == nil || rolled.labels["togavsu.module.version"] != "1.0.0" {
		t.Fatal("rollback did not redeploy the prior pinned version")
	}
	if got, _ := rolled.body["Image"].(string); got != v1Ref {
		t.Fatalf("rollback image %q, want v1 digest %q", got, v1Ref)
	}
	if engine.volumes[vol]["persisted"] != "client-portal-state" {
		t.Fatal("rollback lost persisted module data")
	}
	if binds, _ := rolled.body["HostConfig"].(map[string]any)["Binds"].([]any); len(binds) != 1 || binds[0] != vol+":/data" {
		t.Fatalf("rollback binds %v", rolled.body["HostConfig"])
	}
	if engine.containers["firm-b-client-portal"].state != "exited" {
		t.Fatal("rollback changed firm-b")
	}
}

func TestTwoProjectsRunEighteenModulesIndependently(t *testing.T) {
	if len(releaseModuleIDs) != 18 {
		t.Fatalf("module count %d", len(releaseModuleIDs))
	}
	engine := newFakeEngine()
	a := projectRuntime(t, engine, "firm-a")
	b := projectRuntime(t, engine, "firm-b")
	ctx := context.Background()
	for _, module := range releaseModuleIDs {
		engine.images["ghcr.io/example/"+module+"@"+testModuleDigest] = true
		if err := a.DeployModule(ctx, moduleDep(module, "tok-a-"+module)); err != nil {
			t.Fatalf("firm-a %s: %v", module, err)
		}
		if err := b.DeployModule(ctx, moduleDep(module, "tok-b-"+module)); err != nil {
			t.Fatalf("firm-b %s: %v", module, err)
		}
		if err := a.StartModule(ctx, module); err != nil {
			t.Fatalf("firm-a start %s: %v", module, err)
		}
		if err := b.StartModule(ctx, module); err != nil {
			t.Fatalf("firm-b start %s: %v", module, err)
		}
	}
	runningA, err := a.RunningModules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runningB, err := b.RunningModules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(runningA) != 18 || len(runningB) != 18 {
		t.Fatalf("running a=%d b=%d", len(runningA), len(runningB))
	}
	if err := a.StopModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	runningA, err = a.RunningModules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	runningB, err = b.RunningModules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(runningA) != 17 || len(runningB) != 18 {
		t.Fatalf("after firm-a stop: a=%d b=%d", len(runningA), len(runningB))
	}
	for _, module := range releaseModuleIDs {
		ca := containerByName(engine, a.moduleRuntimeName(module))
		cb := containerByName(engine, b.moduleRuntimeName(module))
		if ca == nil || cb == nil {
			t.Fatalf("missing %s containers", module)
		}
		if module == "client-portal" {
			if ca.state != "exited" || cb.state != "running" {
				t.Fatalf("client-portal health a=%s b=%s", ca.state, cb.state)
			}
			continue
		}
		if ca.state != "running" || cb.state != "running" {
			t.Fatalf("%s health a=%s b=%s", module, ca.state, cb.state)
		}
	}
}

func TestNameConflictWithUnrelatedContainerIsRefused(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	b := projectRuntime(t, engine, "firm-b")
	engine.containers["taken"] = &fakeContainer{
		id: "taken", name: b.moduleRuntimeName("client-portal"),
		labels: map[string]string{"app": "unrelated"},
		state:  "running", networks: map[string]any{"bridge": map[string]any{}},
		files: map[string]*tar.Header{}, data: map[string]string{},
	}
	err := b.DeployModule(context.Background(), moduleDep("client-portal", "tok-b"))
	if err == nil {
		t.Fatal("deploy reused an unrelated container name")
	}
	if engine.containers["taken"] == nil || engine.containers["taken"].state != "running" {
		t.Fatal("deploy removed the unrelated container")
	}
}

func TestUnlabeledManualContainerIsNeverAdopted(t *testing.T) {
	for _, project := range []string{"togavsu", "firm-b"} {
		t.Run(project, func(t *testing.T) {
			engine := newFakeEngine()
			engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
			network := project + "_modules"
			engine.containers["manual"] = &fakeContainer{
				id: "manual", name: "togavsu-mod-client-portal",
				labels: map[string]string{}, state: "exited",
				networks: map[string]any{network: map[string]any{}},
				files:    map[string]*tar.Header{}, data: map[string]string{},
			}
			var rt *DockerRuntime
			if project == "togavsu" {
				docker := httptest.NewServer(engine)
				t.Cleanup(docker.Close)
				rt = &DockerRuntime{Client: docker.Client(), BaseURL: docker.URL, Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}
			} else {
				rt = projectRuntime(t, engine, project)
			}
			err := rt.DeployModule(context.Background(), moduleDep("client-portal", "tok"))
			if !errors.Is(err, ErrBusy) {
				t.Fatalf("deploy of unlabeled manual container: %v", err)
			}
			manual := engine.containers["manual"]
			if manual == nil || manual.name != "togavsu-mod-client-portal" || manual.state != "exited" {
				t.Fatal("deploy modified or removed the unlabeled manual container")
			}
			if project != "togavsu" && containerByName(engine, rt.moduleRuntimeName("client-portal")) != nil {
				t.Fatal("deploy created a replacement beside the unlabeled container")
			}
		})
	}
}

func TestDistinctProjectNamesNeverShareModuleIdentity(t *testing.T) {
	longA := strings.Repeat("a", 64)
	longB := strings.Repeat("b", 63) + "c"
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	a := projectRuntime(t, engine, longA)
	b := projectRuntime(t, engine, longB)
	if a.project() != longA || b.project() != longB {
		t.Fatalf("64-char projects resolved to %q %q", a.project(), b.project())
	}
	if a.moduleRuntimeName("client-portal") == b.moduleRuntimeName("client-portal") {
		t.Fatal("distinct 64-char projects shared a container name")
	}
	if a.moduleRuntimeName("client-portal") == "togavsu-mod-client-portal" {
		t.Fatal("64-char project fell back to togavsu")
	}
	ctx := context.Background()
	if err := a.DeployModule(ctx, moduleDep("client-portal", "tok-a")); err != nil {
		t.Fatalf("long-a deploy: %v", err)
	}
	if err := b.DeployModule(ctx, moduleDep("client-portal", "tok-b")); err != nil {
		t.Fatalf("long-b deploy: %v", err)
	}
	if containerByName(engine, a.moduleRuntimeName("client-portal")) == nil || containerByName(engine, b.moduleRuntimeName("client-portal")) == nil {
		t.Fatal("64-char projects replaced each other's containers")
	}

	bang := &DockerRuntime{Project: "firm-a!", Network: "firm-a_default", ModuleNetwork: "firm-a_modules"}
	at := &DockerRuntime{Project: "firm-a@", Network: "firm-a_default", ModuleNetwork: "firm-a_modules"}
	if bang.moduleRuntimeName("client-portal") == at.moduleRuntimeName("client-portal") {
		t.Fatalf("sanitized names collided: %s", bang.moduleRuntimeName("client-portal"))
	}
	if bang.project() == "togavsu" || at.project() == "togavsu" {
		t.Fatal("unsanitized project names fell back to togavsu")
	}
	firmA := (&DockerRuntime{Project: "firm-a"}).moduleRuntimeName("client-portal")
	if bang.moduleRuntimeName("client-portal") == firmA || at.moduleRuntimeName("client-portal") == firmA {
		t.Fatal("sanitized project reused the canonical firm-a container name")
	}

	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("local-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFrom(func(k string) string {
		switch k {
		case "SUPERVISOR_TOKEN_FILE":
			return token
		case "TOGAVSU_MODULE_NETWORK":
			return "firm-b_modules"
		case "TOGAVSU_DOCKER_NETWORK":
			return "firm-b_default"
		default:
			return ""
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Project != "firm-b" {
		t.Fatalf("unset project env inferred %q", cfg.Project)
	}
}

func TestBlockedUpgradeLeavesRunningLegacyContainer(t *testing.T) {
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	legacy := emptyModuleContainer("legacy", "togavsu-mod-client-portal", "client-portal", "firm-a_modules", "running")
	engine.containers["legacy"] = legacy
	a := projectRuntime(t, engine, "firm-a")
	engine.containers["foreign"] = &fakeContainer{
		id: "foreign", name: a.moduleRuntimeName("client-portal"),
		labels: map[string]string{"app": "unrelated"},
		state:  "running", networks: map[string]any{"bridge": map[string]any{}},
		files: map[string]*tar.Header{}, data: map[string]string{},
	}
	err := a.DeployModule(context.Background(), moduleDep("client-portal", "tok-a"))
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("blocked upgrade: %v", err)
	}
	if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
		t.Fatal("blocked upgrade removed or stopped the running legacy module")
	}
	if engine.containers["foreign"] == nil || engine.containers["foreign"].state != "running" {
		t.Fatal("blocked upgrade changed the foreign container")
	}
}

func TestRecoverPreparedModuleReadsPinnedImageFromInspectConfig(t *testing.T) {
	rt, engine, c := preparedModuleEngine()
	dep := ModuleDeployment{Module: "matter-clock", Version: "1", Image: "clock", Digest: "sha256:" + strings.Repeat("a", 64), Port: 8080, Egress: "proxy", DataDir: "/var/lib/clock"}
	c.body = map[string]any{"Image": ModuleImageRef(dep.Image, dep.Digest)}
	c.labels["togavsu.role"] = "module"
	c.labels["togavsu.module.version"] = dep.Version
	c.labels[moduleDeploymentLabel] = deploymentFingerprint(dep.Secrets)
	c.labels["togavsu.module.data_dir"] = dep.DataDir
	c.labels[moduleProjectLabel] = "togavsu"
	c.state = "exited"
	c.networks = map[string]any{}
	if err := rt.RecoverPreparedModule(context.Background(), dep); err != nil || c.state != "running" {
		t.Fatalf("recovery from inspect Config.Image: %v, %s", err, c.state)
	}
	if engine.containers[c.id] == nil {
		t.Fatal("recovery removed the matching deployment")
	}
}

func TestInferredProjectDoesNotAdoptDefaultLegacyModule(t *testing.T) {
	t.Setenv("TOGAVSU_PROJECT", "")
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	t.Setenv("TOGAVSU_MODULE_VOLUME_PREFIX", "")
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	legacyVol := "togavsu_mod_client-portal_data"
	collideVol := "firm-b_mod_client-portal_data"
	engine.volumes = map[string]map[string]string{
		legacyVol:  {"togavsu.role": "module-data", "togavsu.module": "client-portal"},
		collideVol: {"togavsu.role": "module-data", "togavsu.module": "client-portal"},
	}
	legacy := emptyModuleContainer("legacy", "togavsu-mod-client-portal", "client-portal", "togavsu_modules", "running")
	legacy.body = map[string]any{"HostConfig": map[string]any{"Binds": []any{legacyVol + ":/data", collideVol + ":/data"}}}
	engine.containers["legacy"] = legacy

	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	b := &DockerRuntime{
		Client:        docker.Client(),
		BaseURL:       docker.URL,
		Network:       "firm-b_default",
		ModuleNetwork: "firm-b_modules",
		HelperImage:   "helper:synthetic",
	}
	if b.project() != "firm-b" {
		t.Fatalf("inferred project %q", b.project())
	}
	if got := b.moduleVolumePrefix(); got != "firm-b_mod_" {
		t.Fatalf("inferred volume prefix %q, want firm-b_mod_", got)
	}
	if got := b.ModuleVolumeName("client-portal"); got != collideVol {
		t.Fatalf("inferred volume name %q", got)
	}

	ctx := context.Background()
	if err := b.DeployModule(ctx, moduleDep("client-portal", "tok-b")); err != nil {
		t.Fatalf("firm-b deploy beside default legacy module: %v", err)
	}
	if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
		t.Fatal("firm-b adopted or removed the default installation's legacy module")
	}
	created := containerByName(engine, b.moduleRuntimeName("client-portal"))
	if created == nil {
		t.Fatal("firm-b container missing")
	}
	if err := b.RemoveModule(ctx, "client-portal"); err != nil {
		t.Fatal(err)
	}
	if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
		t.Fatal("firm-b removal touched the default installation's legacy module")
	}
}

func TestModuleRuntimeNamesStayDistinctAndDockerValid(t *testing.T) {
	plain := &DockerRuntime{Project: "firm-a"}
	ambiguous := &DockerRuntime{Project: "firm-a-mod-sales"}
	left := plain.moduleRuntimeName("sales-mod-client-portal")
	right := ambiguous.moduleRuntimeName("client-portal")
	if left == right {
		t.Fatalf("ambiguous -mod- names collided: %s", left)
	}
	if left == right || !strings.Contains(left, "sales-mod-client-portal") {
		t.Fatalf("canonical firm-a name %s", left)
	}
	for _, name := range []string{left, right, (&DockerRuntime{Project: "_firm"}).moduleRuntimeName("client-portal"), (&DockerRuntime{Project: "togavsu"}).moduleRuntimeName("client-portal")} {
		if !dockerContainerName.MatchString(name) {
			t.Fatalf("invalid Docker container name %q", name)
		}
	}
	if got := (&DockerRuntime{Project: "_firm"}).moduleRuntimeName("client-portal"); !dockerContainerName.MatchString(got) {
		t.Fatalf("_firm name %q does not start with [a-zA-Z0-9]", got)
	}
	if got := (&DockerRuntime{Network: "togavsu_default", ModuleNetwork: "togavsu_modules"}).moduleRuntimeName("client-portal"); got != "togavsu-mod-client-portal" {
		t.Fatalf("default project name %s", got)
	}
}

func loadSupervisorEnv(t *testing.T, extra map[string]string) Config {
	t.Helper()
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("local-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFrom(func(k string) string {
		if k == "SUPERVISOR_TOKEN_FILE" {
			return token
		}
		if extra != nil {
			if v, ok := extra[k]; ok {
				return v
			}
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func runtimeFromConfig(t *testing.T, engine *fakeEngine, cfg Config) *DockerRuntime {
	t.Helper()
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	return &DockerRuntime{
		Client:        docker.Client(),
		BaseURL:       docker.URL,
		Project:       cfg.Project,
		Network:       cfg.DockerNetwork,
		ModuleNetwork: cfg.ModuleNetwork,
		HelperImage:   "helper:synthetic",
	}
}

func TestSingleNetworkEnvKeepsDefaultInstallationOutOfScope(t *testing.T) {
	t.Setenv("TOGAVSU_PROJECT", "")
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	t.Setenv("TOGAVSU_MODULE_VOLUME_PREFIX", "")

	cases := []struct {
		name string
		env  map[string]string
		want Config
	}{
		{
			name: "docker network only",
			env:  map[string]string{"TOGAVSU_DOCKER_NETWORK": "firm-b_default"},
			want: Config{Project: "firm-b", DockerNetwork: "firm-b_default", ModuleNetwork: "firm-b_modules"},
		},
		{
			name: "module network only",
			env:  map[string]string{"TOGAVSU_MODULE_NETWORK": "firm-b_modules"},
			want: Config{Project: "firm-b", DockerNetwork: "firm-b_default", ModuleNetwork: "firm-b_modules"},
		},
		{
			name: "project only",
			env:  map[string]string{"TOGAVSU_PROJECT": "firm-b"},
			want: Config{Project: "firm-b", DockerNetwork: "firm-b_default", ModuleNetwork: "firm-b_modules"},
		},
		{
			name: "neither set",
			env:  map[string]string{},
			want: Config{Project: "togavsu", DockerNetwork: "togavsu_default", ModuleNetwork: "togavsu_modules"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadSupervisorEnv(t, tc.env)
			if cfg.Project != tc.want.Project || cfg.DockerNetwork != tc.want.DockerNetwork || cfg.ModuleNetwork != tc.want.ModuleNetwork {
				t.Fatalf("project=%q docker=%q modules=%q", cfg.Project, cfg.DockerNetwork, cfg.ModuleNetwork)
			}
			if strings.Contains(cfg.DockerNetwork, "togavsu_") && cfg.Project != "togavsu" {
				t.Fatalf("default-installation docker network still in scope: %s", cfg.DockerNetwork)
			}
			if strings.Contains(cfg.ModuleNetwork, "togavsu_") && cfg.Project != "togavsu" {
				t.Fatalf("default-installation module network still in scope: %s", cfg.ModuleNetwork)
			}
			rt := &DockerRuntime{Project: cfg.Project, Network: cfg.DockerNetwork, ModuleNetwork: cfg.ModuleNetwork}
			wantPrefix := tc.want.Project + "_mod_"
			if got := rt.moduleVolumePrefix(); got != wantPrefix {
				t.Fatalf("volume prefix %q, want %q", got, wantPrefix)
			}
		})
	}

	for _, env := range []map[string]string{
		{"TOGAVSU_DOCKER_NETWORK": "firm-b_default"},
		{"TOGAVSU_MODULE_NETWORK": "firm-b_modules"},
	} {
		cfg := loadSupervisorEnv(t, env)
		engine := newFakeEngine()
		engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
		legacy := emptyModuleContainer("legacy", "togavsu-mod-client-portal", "client-portal", "togavsu_modules", "running")
		engine.containers["legacy"] = legacy
		rt := runtimeFromConfig(t, engine, cfg)
		ctx := context.Background()
		if err := rt.DeployModule(ctx, moduleDep("client-portal", "tok-b")); err != nil {
			t.Fatalf("deploy with env %v: %v", env, err)
		}
		if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
			t.Fatalf("deploy with env %v touched the default installation legacy module", env)
		}
		if err := rt.RemoveModule(ctx, "client-portal"); err != nil {
			t.Fatal(err)
		}
		if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
			t.Fatalf("cleanup with env %v removed the default installation legacy module", env)
		}
	}
}

func TestInferredProjectKeepsLegacyModuleVolumeUntilPrefixIsSet(t *testing.T) {
	t.Setenv("TOGAVSU_PROJECT", "")
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	t.Setenv("TOGAVSU_MODULE_VOLUME_PREFIX", "")
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	legacyVol := "togavsu_mod_client-portal_data"
	inferredVol := "firm-a_mod_client-portal_data"
	engine.volumes = map[string]map[string]string{
		legacyVol: {"togavsu.role": "module-data", "togavsu.module": "client-portal", "persisted": "client-portal-state"},
	}
	legacy := emptyModuleContainer("legacy", "togavsu-mod-client-portal", "client-portal", "firm-a_modules", "running")
	legacy.labels["togavsu.module.data_dir"] = "/data"
	legacy.body = map[string]any{"HostConfig": map[string]any{"Binds": []any{legacyVol + ":/data"}}}
	engine.containers["legacy"] = legacy

	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	a := &DockerRuntime{
		Client:        docker.Client(),
		BaseURL:       docker.URL,
		Network:       "firm-a_default",
		ModuleNetwork: "firm-a_modules",
		HelperImage:   "helper:synthetic",
	}
	if a.project() != "firm-a" {
		t.Fatalf("inferred project %q", a.project())
	}
	if got := a.ModuleVolumeName("client-portal"); got != inferredVol {
		t.Fatalf("inferred volume %q, want %q", got, inferredVol)
	}

	ctx := context.Background()
	dep := moduleDep("client-portal", "tok-a")
	dep.DataDir = "/data"
	err := a.DeployModule(ctx, dep)
	if err == nil {
		t.Fatal("deploy silently switched the module volume")
	}
	if errors.Is(err, ErrBusy) || !errors.Is(err, ErrVolumeMismatch) || !strings.Contains(err.Error(), "TOGAVSU_MODULE_VOLUME_PREFIX=togavsu_mod_") {
		t.Fatalf("recovery error %v", err)
	}
	if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
		t.Fatal("deploy removed or stopped the owned legacy container")
	}
	if engine.volumes[legacyVol]["persisted"] != "client-portal-state" {
		t.Fatal("deploy lost persisted module data")
	}
	if _, created := engine.volumes[inferredVol]; created {
		t.Fatal("deploy created an empty replacement volume")
	}
	if _, err := a.ListModuleVolumes(ctx); err == nil {
		t.Fatal("listing silently dropped the owned legacy volume")
	}

	b := &DockerRuntime{
		Client:        docker.Client(),
		BaseURL:       docker.URL,
		Network:       "firm-b_default",
		ModuleNetwork: "firm-b_modules",
		HelperImage:   "helper:synthetic",
	}
	if err := b.DeployModule(ctx, moduleDep("client-portal", "tok-b")); err != nil {
		t.Fatalf("firm-b deploy beside firm-a legacy volume: %v", err)
	}
	if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
		t.Fatal("firm-b touched the firm-a legacy container")
	}
	if engine.volumes[legacyVol]["persisted"] != "client-portal-state" {
		t.Fatal("firm-b changed the firm-a legacy volume")
	}
	bVols, err := b.ListModuleVolumes(ctx)
	if err != nil {
		t.Fatalf("firm-b listing: %v", err)
	}
	for _, v := range bVols {
		if v.Volume == legacyVol {
			t.Fatal("firm-b listed the firm-a legacy volume")
		}
	}

	a.ModuleVolumePrefix = "togavsu_mod_"
	vols, err := a.ListModuleVolumes(ctx)
	if err != nil {
		t.Fatalf("listing after prefix recovery: %v", err)
	}
	if len(vols) != 1 || vols[0].Module != "client-portal" || vols[0].Volume != legacyVol {
		t.Fatalf("listing after prefix recovery: %+v", vols)
	}
	if err := a.DeployModule(ctx, dep); err != nil {
		t.Fatalf("deploy after prefix recovery: %v", err)
	}
	if engine.containers["legacy"] != nil {
		t.Fatal("recovered deploy left the legacy container in place")
	}
	upgraded := containerByName(engine, a.moduleRuntimeName("client-portal"))
	if upgraded == nil {
		t.Fatal("recovered deploy did not create the project-scoped container")
	}
	if binds, _ := upgraded.body["HostConfig"].(map[string]any)["Binds"].([]any); len(binds) != 1 || binds[0] != legacyVol+":/data" {
		t.Fatalf("recovered deploy binds %v", upgraded.body["HostConfig"])
	}
	if engine.volumes[legacyVol]["persisted"] != "client-portal-state" {
		t.Fatal("recovered deploy lost persisted module data")
	}
	if _, created := engine.volumes[inferredVol]; created {
		t.Fatal("recovered deploy created the inferred empty volume")
	}
	vols, err = a.ListModuleVolumes(ctx)
	if err != nil {
		t.Fatalf("listing after recovered deploy: %v", err)
	}
	if len(vols) != 1 || vols[0].Volume != legacyVol {
		t.Fatalf("listing after recovered deploy: %+v", vols)
	}
}

func TestChangedDataDirDoesNotSwitchLegacyModuleVolume(t *testing.T) {
	t.Setenv("TOGAVSU_PROJECT", "")
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	t.Setenv("TOGAVSU_MODULE_VOLUME_PREFIX", "")
	engine := newFakeEngine()
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	legacyVol := "togavsu_mod_client-portal_data"
	inferredVol := "firm-a_mod_client-portal_data"
	engine.volumes = map[string]map[string]string{
		legacyVol: {"togavsu.role": "module-data", "togavsu.module": "client-portal", "persisted": "client-portal-state"},
	}
	legacy := emptyModuleContainer("legacy", "togavsu-mod-client-portal", "client-portal", "firm-a_modules", "running")
	legacy.labels["togavsu.module.data_dir"] = "/data"
	legacy.body = map[string]any{"HostConfig": map[string]any{"Binds": []any{legacyVol + ":/data"}}}
	engine.containers["legacy"] = legacy

	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	a := &DockerRuntime{
		Client:        docker.Client(),
		BaseURL:       docker.URL,
		Network:       "firm-a_default",
		ModuleNetwork: "firm-a_modules",
		HelperImage:   "helper:synthetic",
	}
	if a.project() != "firm-a" {
		t.Fatalf("inferred project %q", a.project())
	}
	if got := a.ModuleVolumeName("client-portal"); got != inferredVol {
		t.Fatalf("inferred volume %q, want %q", got, inferredVol)
	}

	ctx := context.Background()
	dep := moduleDep("client-portal", "tok-a")
	dep.DataDir = "/var/lib/client-portal"
	err := a.DeployModule(ctx, dep)
	if err == nil {
		t.Fatal("deploy silently switched the module volume after data_dir changed")
	}
	if errors.Is(err, ErrBusy) {
		t.Fatalf("volume mismatch reused the busy lock error: %v", err)
	}
	if !errors.Is(err, ErrVolumeMismatch) || !strings.Contains(err.Error(), "TOGAVSU_MODULE_VOLUME_PREFIX=togavsu_mod_") {
		t.Fatalf("recovery error %v", err)
	}
	if code, status := PublicCode(err); code != "module_volume_mismatch" || status != http.StatusConflict {
		t.Fatalf("public code %s %d", code, status)
	}
	if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
		t.Fatal("deploy removed or stopped the owned legacy container")
	}
	if engine.volumes[legacyVol]["persisted"] != "client-portal-state" {
		t.Fatal("deploy lost persisted module data")
	}
	if _, created := engine.volumes[inferredVol]; created {
		t.Fatal("deploy created an empty replacement volume")
	}

	empty := moduleDep("client-portal", "tok-a")
	if err := a.DeployModule(ctx, empty); err == nil || !errors.Is(err, ErrVolumeMismatch) {
		t.Fatalf("empty data_dir deploy: %v", err)
	}
	if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
		t.Fatal("empty data_dir deploy removed the owned legacy container")
	}
	if _, created := engine.volumes[inferredVol]; created {
		t.Fatal("empty data_dir deploy created an empty replacement volume")
	}

	ops := &Operations{Runtime: a}
	srv := httptest.NewServer(NewMux("local-token", ops, slog.New(slog.NewTextHandler(io.Discard, nil))))
	t.Cleanup(srv.Close)
	raw, _ := json.Marshal(dep)
	res, body := authJSON(t, srv.URL, http.MethodPut, "/v1/modules/client-portal", string(raw))
	if res.StatusCode != http.StatusConflict || !strings.Contains(string(body), "module_volume_mismatch") {
		t.Fatalf("HTTP refusal %d %s", res.StatusCode, body)
	}
	if strings.Contains(string(body), "operation_in_progress") {
		t.Fatalf("HTTP refusal reused operation_in_progress: %s", body)
	}
	if !strings.Contains(string(body), "TOGAVSU_MODULE_VOLUME_PREFIX=togavsu_mod_") {
		t.Fatalf("HTTP refusal hid recovery instructions: %s", body)
	}
	if engine.containers["legacy"] == nil || engine.containers["legacy"].state != "running" {
		t.Fatal("HTTP deploy removed the owned legacy container")
	}

	a.ModuleVolumePrefix = "togavsu_mod_"
	if err := a.DeployModule(ctx, dep); err != nil {
		t.Fatalf("deploy after prefix recovery: %v", err)
	}
	if engine.containers["legacy"] != nil {
		t.Fatal("recovered deploy left the legacy container in place")
	}
	upgraded := containerByName(engine, a.moduleRuntimeName("client-portal"))
	if upgraded == nil {
		t.Fatal("recovered deploy did not create the project-scoped container")
	}
	if binds, _ := upgraded.body["HostConfig"].(map[string]any)["Binds"].([]any); len(binds) != 1 || binds[0] != legacyVol+":/var/lib/client-portal" {
		t.Fatalf("recovered deploy binds %v", upgraded.body["HostConfig"])
	}
	if engine.volumes[legacyVol]["persisted"] != "client-portal-state" {
		t.Fatal("recovered deploy lost persisted module data")
	}
	if _, created := engine.volumes[inferredVol]; created {
		t.Fatal("recovered deploy created the inferred empty volume")
	}
}

func TestProjectAndModulePairsNeverShareContainerNames(t *testing.T) {
	engine := newFakeEngine()
	leftModule := "sales-b3405c69-mod-client-portal"
	engine.images["ghcr.io/example/"+leftModule+"@"+testModuleDigest] = true
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	left := projectRuntime(t, engine, "firm-a")
	right := projectRuntime(t, engine, "firm-a-mod-sales")
	leftName := left.moduleRuntimeName(leftModule)
	rightName := right.moduleRuntimeName("client-portal")
	if leftName == rightName {
		t.Fatalf("distinct (project, module) pairs shared container name %s", leftName)
	}
	for _, name := range []string{leftName, rightName} {
		if !dockerContainerName.MatchString(name) {
			t.Fatalf("invalid Docker container name %q", name)
		}
	}
	if got := (&DockerRuntime{Project: "togavsu"}).moduleRuntimeName("client-portal"); got != "togavsu-mod-client-portal" {
		t.Fatalf("default project name %s", got)
	}
	if leftName == "togavsu-mod-"+leftModule || rightName == "togavsu-mod-client-portal" {
		t.Fatal("non-default project reused a default installation container name")
	}
	ctx := context.Background()
	if err := left.DeployModule(ctx, moduleDep(leftModule, "tok-left")); err != nil {
		t.Fatalf("firm-a deploy: %v", err)
	}
	if err := right.DeployModule(ctx, moduleDep("client-portal", "tok-right")); err != nil {
		t.Fatalf("firm-a-mod-sales deploy: %v", err)
	}
	if containerByName(engine, leftName) == nil || containerByName(engine, rightName) == nil {
		t.Fatal("distinct pairs did not both deploy")
	}
}

func inferredFirmARuntime(t *testing.T, engine *fakeEngine) *DockerRuntime {
	t.Helper()
	t.Setenv("TOGAVSU_PROJECT", "")
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	t.Setenv("TOGAVSU_MODULE_VOLUME_PREFIX", "")
	docker := httptest.NewServer(engine)
	t.Cleanup(docker.Close)
	a := &DockerRuntime{
		Client:        docker.Client(),
		BaseURL:       docker.URL,
		Network:       "firm-a_default",
		ModuleNetwork: "firm-a_modules",
		HelperImage:   "helper:synthetic",
	}
	if a.project() != "firm-a" {
		t.Fatalf("inferred project %q", a.project())
	}
	if got := a.ModuleVolumeName("client-portal"); got != "firm-a_mod_client-portal_data" {
		t.Fatalf("inferred volume %q", got)
	}
	return a
}

func ownedClientPortalContainer(engine *fakeEngine, mounts []map[string]any, dataDir string) *fakeContainer {
	c := emptyModuleContainer("legacy", "togavsu-mod-client-portal", "client-portal", "firm-a_modules", "running")
	if dataDir != "" {
		c.labels["togavsu.module.data_dir"] = dataDir
	}
	c.inspectMounts = mounts
	engine.containers["legacy"] = c
	engine.images["ghcr.io/example/client-portal@"+testModuleDigest] = true
	return c
}

func assertUpgradeKeptGoing(t *testing.T, engine *fakeEngine, a *DockerRuntime, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("upgrade blocked: %v", err)
	}
	if engine.containers["legacy"] != nil {
		t.Fatal("upgrade left the previous owned container in place")
	}
	if containerByName(engine, a.moduleRuntimeName("client-portal")) == nil {
		t.Fatal("upgrade did not create the project-scoped container")
	}
}

func TestAnonymousImageVolumeAtDataDoesNotBlockUpgradeOrListing(t *testing.T) {
	anon := "7f3c1a9e2b4d6f80123456789abcdef07f3c1a9e2b4d6f80123456789abcdef0"
	cases := []struct {
		name    string
		dataDir string
		mount   map[string]any
	}{
		{
			name: "hex anonymous volume without data_dir",
			mount: map[string]any{
				"Type": "volume", "Name": anon,
				"Source": "/var/lib/docker/volumes/" + anon + "/_data", "Destination": "/data",
			},
		},
		{
			name:    "hex anonymous volume with data_dir",
			dataDir: "/data",
			mount: map[string]any{
				"Type": "volume", "Name": anon,
				"Source": "/var/lib/docker/volumes/" + anon + "/_data", "Destination": "/data",
			},
		},
		{
			name: "unnamed anonymous volume without data_dir",
			mount: map[string]any{
				"Type": "volume", "Name": "",
				"Source": "/var/lib/docker/volumes/" + anon + "/_data", "Destination": "/data",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := newFakeEngine()
			ownedClientPortalContainer(engine, []map[string]any{tc.mount}, tc.dataDir)
			a := inferredFirmARuntime(t, engine)
			ctx := context.Background()
			if _, err := a.ListModuleVolumes(ctx); err != nil {
				t.Fatalf("listing blocked by anonymous volume: %v", err)
			}
			dep := moduleDep("client-portal", "tok-a")
			dep.DataDir = tc.dataDir
			assertUpgradeKeptGoing(t, engine, a, a.DeployModule(ctx, dep))
		})
	}
}

func TestUnrelatedNamedCacheVolumeAtDataDirDoesNotBlockUpgrade(t *testing.T) {
	engine := newFakeEngine()
	engine.volumes = map[string]map[string]string{
		"my-cache":            {"purpose": "cache"},
		"client-portal_cache": {"purpose": "cache"},
	}
	ownedClientPortalContainer(engine, []map[string]any{{
		"Type": "volume", "Name": "my-cache", "Source": "my-cache", "Destination": "/var/lib/client-portal",
	}}, "/data")
	a := inferredFirmARuntime(t, engine)
	ctx := context.Background()
	dep := moduleDep("client-portal", "tok-a")
	dep.DataDir = "/var/lib/client-portal"
	assertUpgradeKeptGoing(t, engine, a, a.DeployModule(ctx, dep))

	engine = newFakeEngine()
	engine.volumes = map[string]map[string]string{"client-portal_cache": {"purpose": "cache"}}
	ownedClientPortalContainer(engine, []map[string]any{{
		"Type": "volume", "Name": "client-portal_cache", "Source": "client-portal_cache", "Destination": "/var/lib/client-portal",
	}}, "/data")
	a = inferredFirmARuntime(t, engine)
	assertUpgradeKeptGoing(t, engine, a, a.DeployModule(ctx, dep))
}

func TestHostBindMountAtDataDoesNotBlockUpgrade(t *testing.T) {
	engine := newFakeEngine()
	ownedClientPortalContainer(engine, []map[string]any{{
		"Type": "bind", "Name": "", "Source": "/var/lib/togavsu-host/client-portal", "Destination": "/data",
	}}, "/data")
	a := inferredFirmARuntime(t, engine)
	ctx := context.Background()
	dep := moduleDep("client-portal", "tok-a")
	dep.DataDir = "/data"
	assertUpgradeKeptGoing(t, engine, a, a.DeployModule(ctx, dep))
}
