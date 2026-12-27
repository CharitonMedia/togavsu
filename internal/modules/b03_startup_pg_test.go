package modules_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "scripts", "release", "lib-release.sh")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("repository root not found")
		}
		dir = parent
	}
}

func releaseScriptIDs(t *testing.T, root string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(root, "scripts", "release", "lib-release.sh"))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "IDS = '") {
			continue
		}
		inner := strings.TrimSuffix(strings.TrimPrefix(line, "IDS = '"), "'.split()")
		ids := strings.Fields(inner)
		if len(ids) == 0 {
			t.Fatal("lib-release.sh IDS is empty")
		}
		return ids
	}
	t.Fatal("lib-release.sh has no IDS list")
	return nil
}

func manifestID(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "id:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "id:"))
		}
	}
	t.Fatalf("manifest %s has no id", path)
	return ""
}

func releaseModuleIDs(t *testing.T) []string {
	t.Helper()
	root := repoRoot(t)
	want := releaseScriptIDs(t, root)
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
		id := manifestID(t, man)
		if id != entry.Name() {
			t.Fatalf("manifest id %s does not match directory %s", id, entry.Name())
		}
		got = append(got, id)
	}
	sort.Strings(got)
	sortedWant := append([]string(nil), want...)
	sort.Strings(sortedWant)
	if strings.Join(got, ",") != strings.Join(sortedWant, ",") {
		t.Fatalf("release manifests %v, lib-release.sh %v", got, want)
	}
	if len(got) != 18 {
		t.Fatalf("release catalog has %d modules, want 18", len(got))
	}
	return want
}

func (e *env) releasePackage(id string) []byte {
	e.t.Helper()
	dir := filepath.Join(repoRoot(e.t), "scripts", "ci", "testdata", "release-modules", id, "package")
	files, err := modulekit.ReadDir(dir)
	if err != nil {
		e.t.Fatal(err)
	}
	pkg, err := modulekit.Archive(files)
	if err != nil {
		e.t.Fatal(err)
	}
	raw, err := modulekit.SignFile(e.priv, pkg)
	if err != nil {
		e.t.Fatal(err)
	}
	return raw
}

func (e *env) installRelease(id string) {
	e.t.Helper()
	r := e.do("POST", "/api/v1/modules", e.releasePackage(id), e.as("admin")...)
	if r.code != http.StatusAccepted || r.json["status"] != modules.StatusAwaiting || r.json["startup"] != modules.StartupPending {
		e.t.Fatalf("install %s: %d %s", id, r.code, r.body)
	}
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
	ids := releaseModuleIDs(t)
	root := repoRoot(t)
	for _, id := range ids {
		man := filepath.Join(root, "scripts", "ci", "testdata", "release-modules", id, "package", "togavsu-module.yaml")
		raw, err := os.ReadFile(man)
		if err != nil {
			t.Fatalf("manifest for %s: %v", id, err)
		}
		if manifestID(t, man) != id {
			t.Fatalf("manifest %s does not name id %s", man, id)
		}
		if !strings.Contains(string(raw), "id: "+id) {
			t.Fatalf("manifest %s does not name id %s", man, id)
		}
	}
}

func TestPGDelayedPullKeepsStartingAndSavedPermissions(t *testing.T) {
	e := newEnv(t)
	hold := make(chan struct{})
	e.rt.SetDeployHold(hold)
	e.installRelease("phone")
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
	e.installRelease("phone")
	e.installRelease("client-portal")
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
	e.installRelease("phone")
	e.approveAll("phone")
	e.installRelease("client-portal")
	e.rt.SetDeployFail(errString("portal image pull failed"))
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
	if again := e.do("POST", "/api/v1/modules", e.releasePackage("client-portal"), e.as("admin")...); again.code != http.StatusConflict {
		t.Fatalf("retry must not install a second copy: %d %s", again.code, again.body)
	}
	e.rt.SetDeployFail(nil)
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
	e.rt.SetHealthFail(map[string]string{"matter-clock": "exited"})
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil || v.Startup != modules.StartupFailed || v.LastError == "" {
		t.Fatalf("reconnect saw stale running: %+v %v", v, err)
	}
	e.rt.SetHealthFail(nil)
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	v, err = e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil || v.Startup != modules.StartupRunning || v.LastError != "" {
		t.Fatalf("reconnect did not clear the stale alert: %+v %v", v, err)
	}
}

type unreachableHealth struct{ modules.Runtime }

func (unreachableHealth) Health(context.Context, string) (modules.ModuleHealth, error) {
	return modules.ModuleHealth{}, context.DeadlineExceeded
}

func TestPGRestartRequiresEvidenceBeforeSettlingStartup(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET startup_state = 'starting' WHERE id = 'matter-clock'`); err != nil {
		t.Fatal(err)
	}
	offline := e.service(t, nil, func(d *modules.Deps) { d.Runtime = unreachableHealth{d.Runtime} })
	if err := offline.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := storedStartup(t, e, "matter-clock"); state != modules.StartupStarting {
		t.Fatalf("restart without supervisor evidence reported %q", state)
	}
	e.rt.SetHealthOmitVersion(map[string]bool{"matter-clock": true})
	if err := e.svc.Start(e.ctx); err != nil {
		t.Fatal(err)
	}
	if state, detail, _ := storedStartup(t, e, "matter-clock"); state != modules.StartupFailed || detail == "" {
		t.Fatalf("unidentified container after interrupted deploy: %q %q", state, detail)
	}
	e.rt.SetHealthOmitVersion(nil)
	if v, err := e.svc.Get(e.ctx, e.admin, "matter-clock"); err != nil || v.Startup != modules.StartupRunning || v.LastError != "" {
		t.Fatalf("matching health after restart: %+v %v", v, err)
	}
}

func TestPGEachReleaseModuleStartsIndependently(t *testing.T) {
	e := newEnv(t)
	ids := releaseModuleIDs(t)
	for _, id := range ids {
		e.installRelease(id)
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

func TestPGFailedUpdateDoesNotReportOldContainerAsNewVersionRunning(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	if e.rt.Last("matter-clock").Version != "1.0.0" {
		t.Fatalf("installed version %s", e.rt.Last("matter-clock").Version)
	}
	e.rt.SetDeployFail(errString("1.1.0 image pull failed"))
	updated := e.build(func(f map[string][]byte) { withVersion(f, "1.1.0") })
	r := e.do("POST", "/api/v1/modules/matter-clock/update", updated, e.as("admin")...)
	if r.code != http.StatusOK && r.code != http.StatusAccepted {
		t.Fatalf("failed update: %d %s", r.code, r.body)
	}
	if e.rt.Last("matter-clock").Version != "1.0.0" {
		t.Fatalf("old container was replaced: %s", e.rt.Last("matter-clock").Version)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.Version != "1.1.0" {
		t.Fatalf("persisted version %s, want 1.1.0", v.Version)
	}
	if v.Startup != modules.StartupFailed {
		t.Fatalf("failed update reported startup %s: %+v", v.Startup, v)
	}
	if v.LastError == "" || !strings.Contains(v.LastError, "1.1.0 image pull failed") {
		t.Fatalf("failed update lost the deployment error: %+v", v)
	}
}

func TestPGCancelledRequestDoesNotStrandStarting(t *testing.T) {
	e := newEnv(t)
	hold := make(chan struct{})
	e.rt.SetDeployHold(hold)
	e.installRelease("phone")
	v, err := e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil {
		t.Fatal(err)
	}
	var ds []modules.Decision
	for _, p := range v.Permissions {
		if !p.Approved {
			ds = append(ds, modules.Decision{Scope: p.Scope, Decision: "approve"})
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		raw, _ := json.Marshal(map[string]any{"decisions": ds})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/api/v1/modules/phone/permissions", bytes.NewReader(raw))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Test-User", "admin")
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = res.Body.Close()
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	started := false
	for time.Now().Before(deadline) {
		got, err := e.svc.Get(e.ctx, e.admin, "phone")
		if err == nil && got.Startup == modules.StartupStarting {
			started = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !started {
		cancel()
		close(hold)
		t.Fatal("approval never persisted starting")
	}
	cancel()
	close(hold)
	<-done
	deadline = time.Now().Add(10 * time.Second)
	var after modules.View
	for time.Now().Before(deadline) {
		after, err = e.svc.Get(e.ctx, e.admin, "phone")
		if err == nil && after.Startup == modules.StartupRunning {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if after.Startup != modules.StartupRunning {
		t.Fatalf("cancelled request stranded startup %s: %+v", after.Startup, after)
	}
}

func TestPGRetryAndConcurrentEnableAreIdempotentWhenHealthy(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	if n := countDeployments(e, "matter-clock"); n != 1 {
		t.Fatalf("initial deployments %d", n)
	}
	if _, err := e.svc.Enable(e.ctx, e.admin, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Enable(e.ctx, e.admin, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if n := countDeployments(e, "matter-clock"); n != 1 {
		t.Fatalf("duplicate Enable deployed %d times, want 1", n)
	}

	if r := e.do("POST", "/api/v1/modules/matter-clock/disable", nil, e.as("admin")...); r.json["enabled"] != false {
		t.Fatalf("disable: %s", r.body)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	wg.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer wg.Done()
			_, err := e.svc.Enable(e.ctx, e.admin, "matter-clock")
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := countDeployments(e, "matter-clock"); n != 2 {
		t.Fatalf("concurrent Enable deployments %d, want 2 total (one new)", n)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil || v.Startup != modules.StartupRunning {
		t.Fatalf("after concurrent Enable: %+v %v", v, err)
	}
}

// A failed resume after a backup can leave the container running at the expected
// version while the module still holds writes. Reconnect (Enable) must redeploy
// that module, resume it, and clear BackupPause. An ordinary healthy module
// still takes the idempotent shortcut.
func TestPGReconnectRecoversAModulePausedAfterABackup(t *testing.T) {
	e := newEnv(t)
	var failing atomic.Bool
	e.rt.Serve("matter-clock", func(m testkit.Module) http.Handler {
		clock := matterclock.New(matterclock.Config{Core: m.CoreURL, Token: m.Token, WebhookSecret: m.WebhookSecret, DB: m.DB, SkewSeconds: 300}).Handler()
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/quiesce" && failing.Load() {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(bytes.NewReader(body))
				if strings.Contains(string(body), `"resume"`) {
					http.Error(w, "still writing the index", http.StatusServiceUnavailable)
					return
				}
			}
			clock.ServeHTTP(w, r)
		})
	})
	e.installWithQuiesce()
	t.Cleanup(func() {
		failing.Store(false)
		_, _ = e.svc.Quiesce(e.ctx, modules.QuiesceActionResume, "bk-1", []string{"matter-clock"})
	})
	if n := countDeployments(e, "matter-clock"); n != 1 {
		t.Fatalf("initial deployments %d", n)
	}

	got, err := e.svc.Quiesce(e.ctx, modules.QuiesceActionQuiesce, "bk-1", []string{"matter-clock"})
	if err != nil || len(got) != 1 || got[0].State != modules.QuiesceQuiet {
		t.Fatalf("quiesce: %+v %v", got, err)
	}
	failing.Store(true)
	got, err = e.svc.Quiesce(e.ctx, modules.QuiesceActionResume, "bk-1", []string{"matter-clock"})
	if err != nil || len(got) != 1 || got[0].State != modules.QuiesceFailed {
		t.Fatalf("failed resume: %+v %v", got, err)
	}
	paused, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if paused.BackupPaused == nil || paused.Startup != modules.StartupRunning {
		t.Fatalf("paused module: %+v", paused)
	}
	startup, _, _ := storedStartup(t, e, "matter-clock")
	if startup != modules.StartupRunning {
		t.Fatalf("stored startup %q, want running", startup)
	}

	// A failed replacement leaves the same-version container alive. Even a
	// responsive resume endpoint on that old container must not mask failure.
	failing.Store(false)
	e.rt.SetDeployFail(errors.New("replacement failed"))
	if _, err := e.svc.Enable(e.ctx, e.admin, "matter-clock"); err == nil || !strings.Contains(err.Error(), "replacement failed") {
		t.Fatalf("failed replacement reported success: %v", err)
	}
	paused, err = e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil || paused.BackupPaused == nil || paused.Startup != modules.StartupFailed || !strings.Contains(paused.LastError, "replacement failed") {
		t.Fatalf("lost failed reconnect: %+v %v", paused, err)
	}
	e.rt.SetDeployFail(nil)
	failing.Store(true)
	if _, err := e.svc.Enable(e.ctx, e.admin, "matter-clock"); err == nil || !strings.Contains(err.Error(), "still writing the index") {
		t.Fatalf("failed resume reported success: %v", err)
	}
	paused, err = e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil || paused.BackupPaused == nil || paused.Startup != modules.StartupRunning {
		t.Fatalf("lost pause after failed resume: %+v %v", paused, err)
	}
	failing.Store(false)
	leases := e.rt.Leases()
	recovered, err := e.svc.Enable(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if e.rt.Leases() != leases+1 {
		t.Fatal("reconnect did not hold the backup lease")
	}
	leaseKept(t, e, "deploy matter-clock")
	if n := countDeployments(e, "matter-clock"); n != 3 {
		t.Fatalf("Reconnect deployments %d, want 3: %+v", n, recovered)
	}
	if recovered.BackupPaused != nil {
		t.Fatalf("BackupPause still set after Reconnect: %+v", recovered.BackupPaused)
	}
	if recovered.Startup != modules.StartupRunning {
		t.Fatalf("after Reconnect startup %s: %+v", recovered.Startup, recovered)
	}
	if code := moduleWriteStatus(t, e, "matter-clock"); code != http.StatusUnauthorized {
		t.Fatalf("write after Reconnect status %d, want 401 from the module handler", code)
	}

	before := countDeployments(e, "matter-clock")
	again, err := e.svc.Enable(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if n := countDeployments(e, "matter-clock"); n != before {
		t.Fatalf("ordinary healthy Enable redeployed %d times, want %d: %+v", n, before, again)
	}
	if again.BackupPaused != nil || again.Startup != modules.StartupRunning {
		t.Fatalf("ordinary retry: %+v", again)
	}
}

func TestPGHealthyEnableKeepsIdempotentShortcutWithARegistrationWarning(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET last_error = $1 WHERE id = $2`,
		"help: covers refused", "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if n := countDeployments(e, "matter-clock"); n != 1 {
		t.Fatalf("initial deployments %d", n)
	}
	enabled, err := e.svc.Enable(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if n := countDeployments(e, "matter-clock"); n != 1 {
		t.Fatalf("healthy Enable with a registration warning deployed %d times, want 1: %+v", n, enabled)
	}
	if enabled.BackupPaused != nil {
		t.Fatalf("healthy module flagged paused: %+v", enabled.BackupPaused)
	}
}

func moduleWriteStatus(t *testing.T, e *env, module string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(e.ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.rt.BaseURL(module)+"/targets", strings.NewReader("monthly_target_tenths=1"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return http.StatusServiceUnavailable
		}
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

func TestPGFailedMigrationPreservedAcrossPermissionRedeploy(t *testing.T) {
	e := newEnv(t)
	r := e.do("POST", "/api/v1/modules", e.build(func(f map[string][]byte) { makeOptional(f, "events:read", eventsReason) }), e.as("admin")...)
	if r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	e.approveAll("matter-clock")
	failing := e.build(func(f map[string][]byte) {
		withVersion(f, "1.1.0")
		makeOptional(f, "events:read", eventsReason)
		addScope(f, "notes:read")
		f["migrations/0002_failing.sql"] = []byte(failingMigration)
	})
	if r := e.do("POST", "/api/v1/modules/matter-clock/update", failing, e.as("admin")...); r.json["outcome"] != "awaiting_approval" {
		t.Fatalf("update with a new scope: %d %s", r.code, r.body)
	}
	r = e.do("POST", "/api/v1/modules/matter-clock/permissions", map[string]any{"decisions": []map[string]string{
		{"scope": "notes:read", "decision": "approve"},
		{"scope": "events:read", "decision": "decline"},
	}}, e.as("admin")...)
	if r.code != http.StatusOK || r.json["version"] != "1.0.0" {
		t.Fatalf("decisions for a failing update: %d %s", r.code, r.body)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.LastError == "" {
		t.Fatalf("failed migration error was erased: %+v", v)
	}
	if !strings.Contains(strings.ToLower(v.LastError), "no_such_table") && !strings.Contains(strings.ToLower(v.LastError), "migration") && !strings.Contains(v.LastError, "missing_idx") {
		t.Fatalf("last_error is not the migration failure: %q", v.LastError)
	}
}

func TestPGHealthyReconcileClearsOnlyContainerError(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET startup_state = $1, last_error = $2, startup_error = $3 WHERE id = $4`,
		modules.StartupFailed, "help: covers refused", "container: portal image pull failed", "matter-clock"); err != nil {
		t.Fatal(err)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupRunning {
		t.Fatalf("healthy container startup %s, want running: %+v", v.Startup, v)
	}
	if !strings.Contains(v.LastError, "help:") {
		t.Fatalf("help alert was erased: %+v", v)
	}
	if strings.Contains(v.LastError, "container:") || strings.Contains(v.LastError, "image pull failed") {
		t.Fatalf("container error remained after healthy reconcile: %+v", v)
	}
}

func TestPGHelpOrWidgetAlertDoesNotMarkHealthyContainerFailed(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	for _, alert := range []string{"help: covers refused", "widgets: catalog refused"} {
		if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET startup_state = $1, last_error = $2, startup_error = '' WHERE id = $3`,
			modules.StartupFailed, alert, "matter-clock"); err != nil {
			t.Fatal(err)
		}
		v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
		if err != nil {
			t.Fatal(err)
		}
		if v.Startup != modules.StartupRunning {
			t.Fatalf("%s forced startup %s: %+v", alert, v.Startup, v)
		}
		if v.LastError != alert {
			t.Fatalf("%s alert lost: %+v", alert, v)
		}
	}
}

func TestPGHelpBringUpKeepsAlertWithoutFailingHealthyRuntime(t *testing.T) {
	e := newEnv(t)
	raw := e.build(func(f map[string][]byte) {
		man := string(f[modules.ManifestFile])
		man = strings.Replace(man, "covers: [matter-clock.hours, /modules/matter-clock/tabs/hours]", "covers: [other-module.hours]", 1)
		f[modules.ManifestFile] = []byte(man)
	})
	r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...)
	if r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	got := e.approveAllAllowFail("matter-clock")
	if got.code != http.StatusOK {
		t.Fatalf("approve: %d %s", got.code, got.body)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupRunning {
		t.Fatalf("help-only bring-up startup %s: %+v", v.Startup, v)
	}
	if !strings.Contains(v.LastError, "help:") {
		t.Fatalf("help alert missing: %+v", v)
	}
}

func TestPGFailedUpdateKeepsFailureWhenOldContainerIsUnlabeled(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	e.rt.SetDeployFail(errString("1.1.0 image pull failed"))
	updated := e.build(func(f map[string][]byte) { withVersion(f, "1.1.0") })
	r := e.do("POST", "/api/v1/modules/matter-clock/update", updated, e.as("admin")...)
	if r.code != http.StatusOK && r.code != http.StatusAccepted {
		t.Fatalf("failed update: %d %s", r.code, r.body)
	}
	e.rt.SetHealthOmitVersion(map[string]bool{"matter-clock": true})
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.Version != "1.1.0" || v.Startup != modules.StartupFailed || !strings.Contains(v.LastError, "1.1.0 image pull failed") {
		t.Fatalf("unlabeled old container masked the failed update: %+v", v)
	}
	e.rt.SetDeployFail(nil)
	e.rt.SetHealthOmitVersion(nil)
	before := countDeployments(e, "matter-clock")
	enabled, err := e.svc.Enable(e.ctx, e.admin, "matter-clock")
	if err != nil || enabled.Startup != modules.StartupRunning || enabled.Version != "1.1.0" {
		t.Fatalf("retry: %+v %v", enabled, err)
	}
	if n := countDeployments(e, "matter-clock"); n != before+1 {
		t.Fatalf("retry deployments %d, want %d", n, before+1)
	}
	if e.rt.Last("matter-clock").Version != "1.1.0" {
		t.Fatalf("retry deployed %s, want 1.1.0", e.rt.Last("matter-clock").Version)
	}
}

func TestPGFailedUpdateKeepsFailureWhenOldContainerIsStarting(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	e.rt.SetDeployFail(errString("1.1.0 image pull failed"))
	updated := e.build(func(f map[string][]byte) { withVersion(f, "1.1.0") })
	r := e.do("POST", "/api/v1/modules/matter-clock/update", updated, e.as("admin")...)
	if r.code != http.StatusOK && r.code != http.StatusAccepted {
		t.Fatalf("failed update: %d %s", r.code, r.body)
	}
	e.rt.SetHealthFail(map[string]string{"matter-clock": "starting"})
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupFailed || !strings.Contains(v.LastError, "1.1.0 image pull failed") {
		t.Fatalf("old starting container overwrote the failed update: %+v", v)
	}
}

func TestPGStaleHealthReadDoesNotOverwriteNewerUpdateFailure(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	hold := make(chan struct{})
	entered := make(chan struct{})
	e.rt.SetHealthHold(hold)
	e.rt.SetHealthEntered(entered)
	done := make(chan modules.View, 1)
	errs := make(chan error, 1)
	go func() {
		v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
		if err != nil {
			errs <- err
			return
		}
		done <- v
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(hold)
		t.Fatal("GET never reached the health check")
	}
	e.rt.SetDeployFail(errString("1.1.0 image pull failed"))
	updated := e.build(func(f map[string][]byte) { withVersion(f, "1.1.0") })
	r := e.do("POST", "/api/v1/modules/matter-clock/update", updated, e.as("admin")...)
	if r.code != http.StatusOK && r.code != http.StatusAccepted {
		close(hold)
		t.Fatalf("failed update: %d %s", r.code, r.body)
	}
	close(hold)
	e.rt.SetHealthHold(nil)
	select {
	case err := <-errs:
		t.Fatal(err)
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("held GET did not finish")
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.Version != "1.1.0" || v.Startup != modules.StartupFailed || !strings.Contains(v.LastError, "1.1.0 image pull failed") {
		t.Fatalf("stale health read overwrote the update failure: %+v", v)
	}
	if strings.Contains(v.LastError, "old 1.0.0 exited") || strings.Contains(strings.ToLower(v.LastError), "exited") && !strings.Contains(v.LastError, "1.1.0 image pull failed") {
		t.Fatalf("stale health wrote an old container error: %+v", v)
	}
}

func TestPGRetryWhileStartingDoesNotRedeploy(t *testing.T) {
	e := newEnv(t)
	e.installRelease("phone")
	e.approveAll("phone")
	if n := countDeployments(e, "phone"); n != 1 {
		t.Fatalf("initial deployments %d", n)
	}
	e.rt.SetHealthFail(map[string]string{"phone": "unhealthy"})
	if v, err := e.svc.Get(e.ctx, e.admin, "phone"); err != nil || v.Startup != modules.StartupFailed {
		t.Fatalf("unhealthy before automatic restart: %+v %v", v, err)
	}
	e.rt.SetHealthFail(map[string]string{"phone": "starting"})
	if _, err := e.svc.Enable(e.ctx, e.admin, "phone"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Enable(e.ctx, e.admin, "phone"); err != nil {
		t.Fatal(err)
	}
	if n := countDeployments(e, "phone"); n != 1 {
		t.Fatalf("retry while starting deployed %d times, want 1", n)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil || v.Startup != modules.StartupStarting {
		t.Fatalf("GET after starting retry: %+v %v", v, err)
	}
}

func TestPGRestartingSupervisorHealthKeepsStarting(t *testing.T) {
	e := newEnv(t)
	e.installRelease("phone")
	e.approveAll("phone")
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET startup_state = $1, startup_error = '' WHERE id = $2`,
		modules.StartupStarting, "phone"); err != nil {
		t.Fatal(err)
	}
	// Supervisor maps Docker restarting, including a stale unhealthy health
	// check from the previous run, to starting with an empty error.
	e.rt.SetHealthFail(map[string]string{"phone": "starting"})
	v, err := e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupStarting {
		t.Fatalf("restarting container startup %s, want starting: %+v", v.Startup, v)
	}
	startup, startupErr, _ := storedStartup(t, e, "phone")
	if startup != modules.StartupStarting {
		t.Fatalf("stored startup=%q, want starting", startup)
	}
	if startup == modules.StartupFailed {
		t.Fatalf("restarting container persisted failed: startup_error=%q", startupErr)
	}
	if startupErr != "" {
		t.Fatalf("restarting container stored startup_error=%q", startupErr)
	}
}

func TestPGHealthyReconcileKeepsSemicolonHelpAndStartupErrorsApart(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET startup_state = $1, last_error = $2, startup_error = $3 WHERE id = $4`,
		modules.StartupFailed, "help: covers refused", "container: registry refused; check credentials", "matter-clock"); err != nil {
		t.Fatal(err)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupRunning {
		t.Fatalf("healthy container startup %s, want running: %+v", v.Startup, v)
	}
	if v.LastError != "help: covers refused" {
		t.Fatalf("help alert after healthy reconcile: %q", v.LastError)
	}
	if strings.Contains(v.LastError, "check credentials") {
		t.Fatalf("startup fragment remained: %q", v.LastError)
	}
}

func TestPGHealthyReconcileKeepsHelpAlertContainingDidntStart(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	alert := "help: the sample page didn't start with a heading"
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET startup_state = $1, last_error = $2, startup_error = '' WHERE id = $3`,
		modules.StartupFailed, alert, "matter-clock"); err != nil {
		t.Fatal(err)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupRunning {
		t.Fatalf("help-only alert forced startup %s: %+v", v.Startup, v)
	}
	if v.LastError != alert {
		t.Fatalf("help alert lost: %q", v.LastError)
	}
}

func TestPGCreatedContainerFailsAfterRestartAndRetryStarts(t *testing.T) {
	e := newEnv(t)
	e.installRelease("phone")
	e.approveAll("phone")
	if n := countDeployments(e, "phone"); n != 1 {
		t.Fatalf("initial deployments %d", n)
	}
	e.rt.SetHealthFail(map[string]string{"phone": "created"})
	v, err := e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupFailed {
		t.Fatalf("created container left startup %s, want failed: %+v", v.Startup, v)
	}
	if v.LastError == "" {
		t.Fatalf("created container left an empty error: %+v", v)
	}
	if !strings.Contains(v.LastError, "created") {
		t.Fatalf("created container error %q", v.LastError)
	}
	retried, err := e.svc.Enable(e.ctx, e.admin, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if n := countDeployments(e, "phone"); n != 2 {
		t.Fatalf("retry skipped deploy while created: deployments %d, want 2: %+v", n, retried)
	}
	v, err = e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil || v.Startup != modules.StartupFailed || v.LastError == "" {
		t.Fatalf("retry left created container unfailed: %+v %v", v, err)
	}
	e.rt.SetHealthFail(nil)
	v, err = e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil || v.Startup != modules.StartupRunning || v.LastError != "" {
		t.Fatalf("after created container started: %+v %v", v, err)
	}
}

func TestPGCreatedContainerStaysStartingWhileDeployInFlight(t *testing.T) {
	e := newEnv(t)
	hold := make(chan struct{})
	e.rt.SetDeployHold(hold)
	e.installRelease("phone")
	done := make(chan resp, 1)
	go func() {
		done <- e.approveAllAllowFail("phone")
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
		t.Fatalf("in-flight deploy never showed starting: %+v", got)
	}
	e.rt.SetHealthFail(map[string]string{"phone": "created"})
	v, err := e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil {
		close(hold)
		t.Fatal(err)
	}
	if v.Startup != modules.StartupStarting {
		close(hold)
		t.Fatalf("in-flight created container startup %s, want starting: %+v", v.Startup, v)
	}
	e.rt.SetHealthFail(nil)
	close(hold)
	select {
	case approved := <-done:
		if approved.code != http.StatusOK {
			t.Fatalf("approve: %d %s", approved.code, approved.body)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("in-flight deploy did not finish")
	}
}

func TestPGMissingContainerFailsStartingModule(t *testing.T) {
	e := newEnv(t)
	e.installRelease("phone")
	e.approveAll("phone")
	e.rt.SetHealthFail(map[string]string{"phone": "starting"})
	v, err := e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil || v.Startup != modules.StartupStarting {
		t.Fatalf("phone never reached starting: %+v %v", v, err)
	}
	if err := e.rt.Stop(e.ctx, "phone"); err != nil {
		t.Fatal(err)
	}
	e.rt.SetHealthFail(map[string]string{"phone": "missing"})
	e.rt.SetHealthOmitVersion(map[string]bool{"phone": true})
	v, err = e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupFailed {
		t.Fatalf("missing container left startup %s, want failed: %+v", v.Startup, v)
	}
	if v.LastError == "" {
		t.Fatalf("missing container left an empty error: %+v", v)
	}
}

type failingHelpRegistrar struct {
	modules.Help
}

func (f failingHelpRegistrar) ReplacePages(context.Context, domain.Principal, string, []help.PageInput) ([]help.Page, error) {
	return nil, errors.New("the sample page didn't start with a heading")
}

func helpWarningPackage(e *env) []byte {
	e.t.Helper()
	return e.build(func(f map[string][]byte) {
		man := string(f[modules.ManifestFile])
		man = strings.Replace(man, "covers: [matter-clock.hours, /modules/matter-clock/tabs/hours]", "covers: [other-module.hours]", 1)
		f[modules.ManifestFile] = []byte(man)
	})
}

func holdConfirmRunningHealth(t *testing.T, e *env) (hold chan struct{}, entered chan struct{}) {
	t.Helper()
	hold = make(chan struct{})
	entered = make(chan struct{})
	e.rt.SetHealthHold(hold)
	e.rt.SetHealthEntered(entered)
	return hold, entered
}

func waitHealthEntered(t *testing.T, hold, entered chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(hold)
		t.Fatal("bring-up never reached health confirmation")
	}
}

func TestPGConcurrentReconcileKeepsRegistrationWarnings(t *testing.T) {
	e := newEnv(t)
	raw := helpWarningPackage(e)
	r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...)
	if r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	hold, entered := holdConfirmRunningHealth(t, e)
	done := make(chan resp, 1)
	go func() {
		done <- e.approveAllAllowFail("matter-clock")
	}()
	waitHealthEntered(t, hold, entered)
	got, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		close(hold)
		t.Fatal(err)
	}
	if got.Startup != modules.StartupRunning {
		close(hold)
		t.Fatalf("concurrent GET startup %s, want running: %+v", got.Startup, got)
	}
	close(hold)
	e.rt.SetHealthHold(nil)
	select {
	case approved := <-done:
		if approved.code != http.StatusOK {
			t.Fatalf("approve: %d %s", approved.code, approved.body)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("bring-up did not finish after health confirmation")
	}
	v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupRunning {
		t.Fatalf("after concurrent reconcile startup %s: %+v", v.Startup, v)
	}
	if !strings.Contains(v.LastError, "help:") {
		t.Fatalf("registration warning lost after concurrent reconcile: %+v", v)
	}
	var startup, startupErr, lastErr string
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT startup_state, startup_error, last_error FROM core.modules WHERE id = $1`, "matter-clock").Scan(&startup, &startupErr, &lastErr); err != nil {
		t.Fatal(err)
	}
	if startup != modules.StartupRunning || startupErr != "" {
		t.Fatalf("stored startup=%q startup_error=%q, want running with empty startup_error", startup, startupErr)
	}
	if !strings.Contains(lastErr, "help:") {
		t.Fatalf("stored last_error lost the registration warning: %q", lastErr)
	}
}

func TestPGBringUpDoesNotOverwriteConcurrentDisable(t *testing.T) {
	e := newEnv(t)
	raw := helpWarningPackage(e)
	r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...)
	if r.code != http.StatusAccepted {
		t.Fatalf("install: %d %s", r.code, r.body)
	}
	hold, entered := holdConfirmRunningHealth(t, e)
	done := make(chan resp, 1)
	go func() {
		done <- e.approveAllAllowFail("matter-clock")
	}()
	waitHealthEntered(t, hold, entered)
	if _, err := e.app.Pool.ExecContext(e.ctx, `UPDATE core.modules SET status = $1, enabled = 0, startup_state = $2, startup_error = '', last_error = '', updated_at = $3 WHERE id = $4`,
		modules.StatusDisabled, modules.StartupInstalled, time.Now().UnixMicro(), "matter-clock"); err != nil {
		close(hold)
		t.Fatal(err)
	}
	close(hold)
	e.rt.SetHealthHold(nil)
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("bring-up did not finish after concurrent disable")
	}
	var status, startup string
	var enabled int
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT status, enabled, startup_state FROM core.modules WHERE id = $1`, "matter-clock").Scan(&status, &enabled, &startup); err != nil {
		t.Fatal(err)
	}
	if status != modules.StatusDisabled || enabled != 0 {
		t.Fatalf("bring-up overwrote concurrent disable: status=%s enabled=%d startup=%s", status, enabled, startup)
	}
}

func TestPGHelpRegistrarDidntStartTextStaysInLastError(t *testing.T) {
	e := newEnv(t)
	e.svc = e.service(t, nil, func(d *modules.Deps) {
		d.Help = failingHelpRegistrar{Help: e.help}
	})
	if _, err := e.svc.Install(e.ctx, e.admin, e.releasePackage("phone")); err != nil {
		t.Fatal(err)
	}
	v, err := e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil {
		t.Fatal(err)
	}
	var ds []modules.Decision
	for _, p := range v.Permissions {
		if !p.Approved {
			ds = append(ds, modules.Decision{Scope: p.Scope, Decision: "approve"})
		}
	}
	if _, err := e.svc.DecidePermissions(e.ctx, e.admin, "phone", ds); err != nil {
		t.Fatal(err)
	}
	v, err = e.svc.Get(e.ctx, e.admin, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if v.Startup != modules.StartupRunning {
		t.Fatalf("help registrar failure marked startup %s: %+v", v.Startup, v)
	}
	if !strings.Contains(v.LastError, "the sample page didn't start with a heading") {
		t.Fatalf("healthy GET erased the help registrar alert: %+v", v)
	}
}

type namedFailHelp struct {
	modules.Help
	msg string
}

func (f namedFailHelp) ReplacePages(context.Context, domain.Principal, string, []help.PageInput) ([]help.Page, error) {
	return nil, errors.New(f.msg)
}

func holdBringUpCommit(t *testing.T) (hold chan struct{}, entered chan struct{}) {
	t.Helper()
	hold = make(chan struct{})
	entered = make(chan struct{})
	var once sync.Once
	modules.HoldBringUpCommit = func() {
		once.Do(func() { close(entered) })
		<-hold
	}
	t.Cleanup(func() { modules.HoldBringUpCommit = nil })
	return hold, entered
}

func waitBringUpCommit(t *testing.T, hold, entered chan struct{}) {
	t.Helper()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		close(hold)
		t.Fatal("bring-up never reached the deploy-outcome write")
	}
}

func storedStartup(t *testing.T, e *env, id string) (startup, startupErr, lastErr string) {
	t.Helper()
	if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT startup_state, startup_error, last_error FROM core.modules WHERE id = $1`, id).Scan(&startup, &startupErr, &lastErr); err != nil {
		t.Fatal(err)
	}
	return startup, startupErr, lastErr
}

func TestPGConcurrentGetAndListKeepActualDeployFailure(t *testing.T) {
	for _, read := range []string{"Get", "List"} {
		t.Run(read, func(t *testing.T) {
			e := newEnv(t)
			raw := helpWarningPackage(e)
			r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...)
			if r.code != http.StatusAccepted {
				t.Fatalf("install: %d %s", r.code, r.body)
			}
			e.rt.SetDeployFail(errString("injected image-pull failed"))
			hold, entered := holdBringUpCommit(t)
			done := make(chan resp, 1)
			go func() {
				done <- e.approveAllAllowFail("matter-clock")
			}()
			waitBringUpCommit(t, hold, entered)
			if read == "Get" {
				got, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
				if err != nil {
					close(hold)
					t.Fatal(err)
				}
				if got.Startup != modules.StartupFailed {
					close(hold)
					t.Fatalf("concurrent GET startup %s, want failed: %+v", got.Startup, got)
				}
			} else {
				listed, err := e.svc.List(e.ctx, e.admin)
				if err != nil {
					close(hold)
					t.Fatal(err)
				}
				found := false
				for _, got := range listed {
					if got.ID != "matter-clock" {
						continue
					}
					found = true
					if got.Startup != modules.StartupFailed {
						close(hold)
						t.Fatalf("concurrent LIST startup %s, want failed: %+v", got.Startup, got)
					}
				}
				if !found {
					close(hold)
					t.Fatal("concurrent LIST omitted matter-clock")
				}
			}
			close(hold)
			select {
			case approved := <-done:
				if approved.code != http.StatusOK {
					t.Fatalf("approve: %d %s", approved.code, approved.body)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("bring-up did not finish after concurrent read")
			}
			startup, startupErr, lastErr := storedStartup(t, e, "matter-clock")
			if startup != modules.StartupFailed {
				t.Fatalf("stored startup=%q, want failed", startup)
			}
			if !strings.Contains(startupErr, "injected image-pull failed") {
				t.Fatalf("stored startup_error lost the actual deploy failure: %q", startupErr)
			}
			if strings.Contains(startupErr, "container is missing") {
				t.Fatalf("stored startup_error was replaced by the missing-container reconcile: %q", startupErr)
			}
			if !strings.Contains(lastErr, "help:") {
				t.Fatalf("stored last_error lost the registration warning: %q", lastErr)
			}
			v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
			if err != nil {
				t.Fatal(err)
			}
			if v.Startup != modules.StartupFailed || !strings.Contains(v.LastError, "injected image-pull failed") || !strings.Contains(v.LastError, "help:") {
				t.Fatalf("GET after concurrent %s: %+v", read, v)
			}
			if strings.Contains(v.LastError, "container is missing") {
				t.Fatalf("GET after concurrent %s reported the missing container instead of the deploy failure: %+v", read, v)
			}
		})
	}
}

func waitForBlockedModuleWrite(t *testing.T, e *env, locker int, done <-chan resp) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var blocked bool
		if err := e.app.Pool.QueryRowContext(e.ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity
			WHERE $1 = ANY(pg_blocking_pids(pid))
			  AND query ILIKE '%UPDATE core.modules%')`, locker).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			return
		}
		select {
		case approved := <-done:
			t.Fatalf("bring-up finished before the deploy-failure write waited on the row lock: %d %s", approved.code, approved.body)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("deploy-failure write never waited on the module row lock")
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func waitForStoredDeployFailure(t *testing.T, e *env, id, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		startup, startupErr, lastErr := storedStartup(t, e, id)
		if startup == modules.StartupFailed && strings.Contains(startupErr, want) {
			if !strings.Contains(lastErr, "help:") {
				t.Fatalf("committed last_error lost the registration warning: %q", lastErr)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("deploy failure never committed: startup=%q startup_error=%q last_error=%q", startup, startupErr, lastErr)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestPGStaleGetAndListDoNotOverwriteCommittedDeployFailure(t *testing.T) {
	for _, read := range []string{"Get", "List"} {
		t.Run(read, func(t *testing.T) {
			e := newEnv(t)
			raw := helpWarningPackage(e)
			r := e.do("POST", "/api/v1/modules", raw, e.as("admin")...)
			if r.code != http.StatusAccepted {
				t.Fatalf("install: %d %s", r.code, r.body)
			}
			e.rt.SetDeployFail(errString("injected image-pull failed"))
			hold, entered := holdBringUpCommit(t)
			done := make(chan resp, 1)
			go func() {
				done <- e.approveAllAllowFail("matter-clock")
			}()
			waitBringUpCommit(t, hold, entered)

			tx, err := e.app.Pool.BeginTx(e.ctx, nil)
			if err != nil {
				close(hold)
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			var locker int
			if err := tx.QueryRowContext(e.ctx, `SELECT pg_backend_pid()`).Scan(&locker); err != nil {
				close(hold)
				t.Fatal(err)
			}
			var locked string
			if err := tx.QueryRowContext(e.ctx, `SELECT id FROM core.modules WHERE id = $1 FOR UPDATE`, "matter-clock").Scan(&locked); err != nil {
				close(hold)
				t.Fatal(err)
			}

			healthHold := make(chan struct{})
			healthEntered := make(chan struct{})
			e.rt.SetHealthHold(healthHold)
			e.rt.SetHealthEntered(healthEntered)
			t.Cleanup(func() {
				e.rt.SetHealthHold(nil)
				select {
				case <-healthHold:
				default:
					close(healthHold)
				}
			})

			type readResult struct {
				view modules.View
				err  error
			}
			got := make(chan readResult, 1)
			go func() {
				if read == "Get" {
					v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
					got <- readResult{view: v, err: err}
					return
				}
				listed, err := e.svc.List(e.ctx, e.admin)
				if err != nil {
					got <- readResult{err: err}
					return
				}
				for _, v := range listed {
					if v.ID == "matter-clock" {
						got <- readResult{view: v}
						return
					}
				}
				got <- readResult{err: errors.New("LIST omitted matter-clock")}
			}()
			select {
			case <-healthEntered:
			case <-time.After(10 * time.Second):
				close(hold)
				t.Fatal(read + " never observed missing health")
			}

			close(hold)
			waitForBlockedModuleWrite(t, e, locker, done)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			waitForStoredDeployFailure(t, e, "matter-clock", "injected image-pull failed")

			close(healthHold)
			e.rt.SetHealthHold(nil)
			var observed modules.View
			select {
			case res := <-got:
				if res.err != nil {
					t.Fatal(res.err)
				}
				observed = res.view
			case <-time.After(15 * time.Second):
				t.Fatal(read + " did not finish after the committed deploy failure")
			}
			select {
			case approved := <-done:
				if approved.code != http.StatusOK {
					t.Fatalf("approve: %d %s", approved.code, approved.body)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("bring-up did not finish after the stale reader resumed")
			}

			startup, startupErr, lastErr := storedStartup(t, e, "matter-clock")
			if startup != modules.StartupFailed {
				t.Fatalf("stored startup=%q, want failed", startup)
			}
			if !strings.Contains(startupErr, "injected image-pull failed") {
				t.Fatalf("stale %s overwrote the committed deploy failure: %q", read, startupErr)
			}
			if strings.Contains(startupErr, "container is missing") {
				t.Fatalf("stale %s replaced startup_error with the missing-container reconcile: %q", read, startupErr)
			}
			if !strings.Contains(lastErr, "help:") {
				t.Fatalf("stored last_error lost the registration warning: %q", lastErr)
			}
			if observed.Startup != modules.StartupFailed || !strings.Contains(observed.LastError, "injected image-pull failed") || !strings.Contains(observed.LastError, "help:") {
				t.Fatalf("stale %s returned %+v, want the committed deploy failure and registration warnings", read, observed)
			}
			if strings.Contains(observed.LastError, "container is missing") {
				t.Fatalf("stale %s reported the missing container instead of the deploy failure: %+v", read, observed)
			}
			v, err := e.svc.Get(e.ctx, e.admin, "matter-clock")
			if err != nil {
				t.Fatal(err)
			}
			if v.Startup != modules.StartupFailed || !strings.Contains(v.LastError, "injected image-pull failed") || !strings.Contains(v.LastError, "help:") {
				t.Fatalf("GET after stale %s: %+v", read, v)
			}
			if strings.Contains(v.LastError, "container is missing") {
				t.Fatalf("GET after stale %s reported the missing container instead of the deploy failure: %+v", read, v)
			}
		})
	}
}

func TestPGOlderEnableDoesNotWriteNewerRetry(t *testing.T) {
	for _, tc := range []struct {
		name      string
		retryHelp string
		wantLast  string
	}{
		{name: "retry records a new help warning", retryHelp: "new attempt", wantLast: "help: new attempt"},
		{name: "retry succeeds with empty last_error", retryHelp: "", wantLast: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.installSample()
			if _, err := e.svc.Disable(e.ctx, e.admin, "matter-clock"); err != nil {
				t.Fatal(err)
			}
			oldSvc := e.service(t, nil, func(d *modules.Deps) {
				d.Help = namedFailHelp{Help: e.help, msg: "old attempt"}
			})
			var retrySvc *modules.Service
			if tc.retryHelp == "" {
				retrySvc = e.service(t, nil)
			} else {
				retrySvc = e.service(t, nil, func(d *modules.Deps) {
					d.Help = namedFailHelp{Help: e.help, msg: tc.retryHelp}
				})
			}
			hold, entered := holdConfirmRunningHealth(t, e)
			done := make(chan error, 1)
			go func() {
				_, err := oldSvc.Enable(e.ctx, e.admin, "matter-clock")
				done <- err
			}()
			waitHealthEntered(t, hold, entered)
			if err := e.rt.Stop(e.ctx, "matter-clock"); err != nil {
				close(hold)
				t.Fatal(err)
			}
			retried, err := retrySvc.Enable(e.ctx, e.admin, "matter-clock")
			if err != nil {
				close(hold)
				t.Fatal(err)
			}
			if retried.Startup != modules.StartupRunning {
				close(hold)
				t.Fatalf("retry startup %s: %+v", retried.Startup, retried)
			}
			if retried.LastError != tc.wantLast {
				close(hold)
				t.Fatalf("retry last_error %q, want %q", retried.LastError, tc.wantLast)
			}
			_, _, before := storedStartup(t, e, "matter-clock")
			if before != tc.wantLast {
				close(hold)
				t.Fatalf("stored retry last_error %q, want %q", before, tc.wantLast)
			}
			close(hold)
			e.rt.SetHealthHold(nil)
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("older Enable did not finish after the retry")
			}
			startup, _, lastErr := storedStartup(t, e, "matter-clock")
			if lastErr != tc.wantLast {
				t.Fatalf("older Enable changed last_error to %q, want %q", lastErr, tc.wantLast)
			}
			if strings.Contains(lastErr, "old attempt") {
				t.Fatalf("older Enable appended stale warnings: %q", lastErr)
			}
			if startup != modules.StartupRunning {
				t.Fatalf("older Enable changed startup to %s", startup)
			}
		})
	}
}

func TestPGSuccessfulUpdateReturnsRunningStartup(t *testing.T) {
	e := newEnv(t)
	e.installSample()
	updated := e.build(func(f map[string][]byte) { withVersion(f, "1.1.0") })
	res, err := e.svc.Update(e.ctx, e.admin, "matter-clock", updated)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "updated" || res.Module.Version != "1.1.0" {
		t.Fatalf("update: %+v", res)
	}
	if res.Module.Startup != modules.StartupRunning {
		t.Fatalf("successful update returned startup %s, want running", res.Module.Startup)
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
