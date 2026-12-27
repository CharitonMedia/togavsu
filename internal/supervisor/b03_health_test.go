package supervisor

import (
	"context"
	"encoding/json"
	"net/http"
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
	if err != nil || h.State != "starting" {
		t.Fatalf("created container: %+v %v", h, err)
	}
	if err := rt.StartModule(ctx, "phone"); err != nil {
		t.Fatal(err)
	}
	h, err = rt.ModuleHealth(ctx, "phone")
	if err != nil || (h.State != "running" && h.State != "healthy") {
		t.Fatalf("started: %+v %v", h, err)
	}
	c := containerByName(engine, rt.moduleRuntimeName("phone"))
	c.state = "exited"
	h, err = rt.ModuleHealth(ctx, "phone")
	if err != nil || h.State != "exited" {
		t.Fatalf("exited: %+v %v", h, err)
	}
}

// catalogModuleIDs are the 18 alpha modules named by scripts/release/lib-release.sh.
var catalogModuleIDs = []string{
	"documents", "email", "client-portal", "quickbooks", "lawpay-docuseal", "intake",
	"discovery", "phone", "phone-zoom", "phone-google", "workflows", "matter-wiki",
	"quick-notes", "todays-docket", "mileage-log", "pdf", "texting", "texting-telnyx",
}

func TestEighteenModulesReportIndependentHealth(t *testing.T) {
	if len(catalogModuleIDs) != 18 {
		t.Fatalf("module count %d", len(catalogModuleIDs))
	}
	engine := newFakeEngine()
	rt := projectRuntime(t, engine, "firm-b03")
	ctx := context.Background()
	for _, module := range catalogModuleIDs {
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
