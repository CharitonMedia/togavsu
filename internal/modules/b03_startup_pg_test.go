package modules_test

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/modules"
)

// releaseModuleIDs are the 18 alpha modules named by scripts/release/lib-release.sh.
var releaseModuleIDs = []string{
	"documents", "email", "client-portal", "quickbooks", "lawpay-docuseal", "intake",
	"discovery", "phone", "phone-zoom", "phone-google", "workflows", "matter-wiki",
	"quick-notes", "todays-docket", "mileage-log", "pdf", "texting", "texting-telnyx",
}

func withModuleID(f map[string][]byte, id, name string) {
	man := string(f[modules.ManifestFile])
	man = strings.ReplaceAll(man, "matter-clock", id)
	man = strings.Replace(man, "name: Matter Clock", "name: "+name, 1)
	f[modules.ManifestFile] = []byte(man)
}

func (e *env) installNamed(id, name string) {
	e.t.Helper()
	raw := e.build(func(f map[string][]byte) { withModuleID(f, id, name) })
	r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...)
	if r.code != http.StatusAccepted || r.json["status"] != modules.StatusAwaiting || r.json["startup"] != modules.StartupPending {
		e.t.Fatalf("install %s: %d %s", id, r.code, r.body)
	}
}

func TestPGReleaseCatalogHasEighteenModules(t *testing.T) {
	if len(releaseModuleIDs) != 18 {
		t.Fatalf("release catalog has %d modules, want 18", len(releaseModuleIDs))
	}
	root := filepath.Join("..", "..")
	script, err := os.ReadFile(filepath.Join(root, "scripts", "release", "lib-release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range releaseModuleIDs {
		if !strings.Contains(string(script), id) {
			t.Fatalf("release catalog script lacks %s", id)
		}
		man := filepath.Join(root, "scripts", "ci", "testdata", "release-modules", id, "package", "togavsu-module.yaml")
		raw, err := os.ReadFile(man)
		if err != nil {
			t.Fatalf("manifest for %s: %v", id, err)
		}
		if !strings.Contains(string(raw), "id: "+id) {
			t.Fatalf("manifest %s does not name id %s", man, id)
		}
	}
}

func TestPGDelayedPullKeepsStartingAndSavedPermissions(t *testing.T) {
	e := newEnv(t)
	hold := make(chan struct{})
	e.rt.DeployHold = hold
	e.installNamed("phone", "Phone")
	done := make(chan resp, 1)
	go func() {
		v, err := e.svc.Get(e.ctx, e.admin, "phone")
		if err != nil {
			done <- resp{code: 500, body: err.Error()}
			return
		}
		var ds []modules.Decision
		for _, p := range v.Permissions {
			if !p.Approved {
				ds = append(ds, modules.Decision{Scope: p.Scope, Decision: "approve"})
			}
		}
		done <- e.do("POST", "/api/v1/modules/phone/permissions", map[string]any{"decisions": ds}, e.as("admin")...)
	}()
	deadline := time.Now().Add(10 * time.Second)
	var got modules.View
	for time.Now().Before(deadline) {
		v, err := e.svc.Get(e.ctx, e.admin, "phone")
		if err == nil && v.Startup == modules.StartupStarting {
			got = v
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got.Startup != modules.StartupStarting {
		close(hold)
		t.Fatalf("delayed pull never showed starting: %+v", got)
	}
	if got.Status != modules.StatusInstalled {
		t.Fatalf("status during start: %s", got.Status)
	}
	for _, p := range got.Permissions {
		if p.Required && !p.Approved {
			t.Fatalf("saved permission %s was lost during start", p.Scope)
		}
	}
	close(hold)
	r := <-done
	if r.code != http.StatusOK {
		t.Fatalf("approve: %d %s", r.code, r.body)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil || v.Startup != modules.StartupRunning || v.LastError != "" {
		t.Fatalf("after pull: %+v %v", v, err)
	}
}

func TestPGConsecutiveApprovalsKeepEachConfirmation(t *testing.T) {
	e := newEnv(t)
	e.installNamed("phone", "Phone")
	e.installNamed("client-portal", "Client Portal")
	phone := e.approveAll("phone")
	portal := e.approveAll("client-portal")
	if phone.json["startup"] != modules.StartupRunning || portal.json["startup"] != modules.StartupRunning {
		t.Fatalf("consecutive approvals: phone %s portal %s", phone.body, portal.body)
	}
	for _, id := range []string{"phone", "client-portal"} {
		v, err := e.svc.Get(e.ctx, e.admin, id)
		if err != nil {
			t.Fatal(err)
		}
		if v.Startup != modules.StartupRunning {
			t.Fatalf("%s startup %s", id, v.Startup)
		}
		for _, p := range v.Permissions {
			if p.Required && !p.Approved {
				t.Fatalf("%s lost saved permission %s", id, p.Scope)
			}
		}
	}
}

func TestPGFailedPortalStartAlertsAndRetryMakesOneInstance(t *testing.T) {
	e := newEnv(t)
	e.rt.Handle("client-portal", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><h1>Client portal screen</h1></body></html>"))
	}))
	e.rt.Handle("phone", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><body><h1>Phone screen</h1></body></html>"))
	}))
	e.installNamed("phone", "Phone")
	e.approveAll("phone")
	e.installNamed("client-portal", "Client Portal")
	e.rt.DeployFail = errString("portal image pull failed")
	r := e.approveAllAllowFail("client-portal")
	if r.code != http.StatusOK {
		t.Fatalf("approve portal: %d %s", r.code, r.body)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "client-portal")
	if err != nil {
		t.Fatal(err)
	}
	if v.Status != modules.StatusInstalled || v.Startup != modules.StartupFailed || !strings.Contains(v.LastError, "portal image pull failed") {
		t.Fatalf("failed portal: %+v", v)
	}
	if again := e.do("POST", "/api/v1/modules", e.build(func(f map[string][]byte) { withModuleID(f, "client-portal", "Client Portal") }), e.as("admin")...); again.code != http.StatusConflict {
		t.Fatalf("retry must not install a second copy: %d %s", again.code, again.body)
	}
	e.rt.DeployFail = nil
	enabled, err := e.svc.Enable(e.ctx, e.admin, "client-portal")
	if err != nil || enabled.Startup != modules.StartupRunning || enabled.LastError != "" {
		t.Fatalf("retry: %+v %v", enabled, err)
	}
	if n := countDeployments(e, "client-portal"); n != 1 {
		t.Fatalf("portal deployments %d, want 1 healthy instance", n)
	}
	phonePage := e.do("GET", "/m/phone/", nil, e.as("admin")...)
	portalPage := e.do("GET", "/m/client-portal/", nil, e.as("admin")...)
	if phonePage.code != http.StatusOK || !strings.Contains(phonePage.body, "Phone screen") {
		t.Fatalf("phone screen: %d %s", phonePage.code, phonePage.body)
	}
	if portalPage.code != http.StatusOK || !strings.Contains(portalPage.body, "Client portal screen") {
		t.Fatalf("portal screen: %d %s", portalPage.code, portalPage.body)
	}
}

func TestPGReconnectReconcilesHealthAndClearsStaleAlerts(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	e.rt.HealthFail = map[string]string{"matter-clock": "exited"}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil || v.Startup != modules.StartupFailed || v.LastError == "" {
		t.Fatalf("reconnect saw stale running: %+v %v", v, err)
	}
	e.rt.HealthFail = nil
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	v, err = e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil || v.Startup != modules.StartupRunning || v.LastError != "" {
		t.Fatalf("reconnect did not clear the stale alert: %+v %v", v, err)
	}
}

func TestPGEachReleaseModuleStartsIndependently(t *testing.T) {
	e := newEnv(t)
	for _, id := range releaseModuleIDs {
		e.installNamed(id, id)
		r := e.approveAll(id)
		if r.json["startup"] != modules.StartupRunning {
			t.Fatalf("%s startup %s", id, r.body)
		}
		v, err := e.svc.Get(e.ctx, e.admin, id)
		if err != nil || v.Startup != modules.StartupRunning || v.LastError != "" {
			t.Fatalf("%s: %+v %v", id, v, err)
		}
		if n := countDeployments(e, id); n != 1 {
			t.Fatalf("%s deployments %d", id, n)
		}
	}
	listed, err := e.svc.List(e.ctx, e.admin)
	if err != nil || len(listed) != 18 {
		t.Fatalf("listed %d %v", len(listed), err)
	}
}

type errString string

func (e errString) Error() string { return string(e) }

func (e *env) approveAllAllowFail(module string) resp {
	e.t.Helper()
	v, err := e.svc.Get(e.ctx, e.admin, module)
	if err != nil {
		e.t.Fatal(err)
	}
	var ds []modules.Decision
	for _, p := range v.Permissions {
		if !p.Approved {
			ds = append(ds, modules.Decision{Scope: p.Scope, Decision: "approve"})
		}
	}
	return e.do("POST", "/api/v1/modules/"+module+"/permissions", map[string]any{"decisions": ds}, e.as("admin")...)
}

func countDeployments(e *env, module string) int {
	n := 0
	for _, d := range e.rt.Deployments() {
		if d.Module == module {
			n++
		}
	}
	return n
}
