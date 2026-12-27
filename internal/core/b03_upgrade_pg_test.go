package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// TestB03UpgradeFromOriginMainAddsStartupState applies origin/main through
// migration 2621, then the rest of this release. startup_state must land after
// that upgrade, not as an out-of-order earlier version.
func TestB03UpgradeFromOriginMainAddsStartupState(t *testing.T) {
	ctx := context.Background()
	adminDSN := testDSN(t)
	dsn := testkit.AppRole(t, adminDSN)
	plain, err := db.OpenPostgres(adminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	var added db.Migration
	var before []db.Migration
	for _, m := range ms {
		if strings.Contains(m.Name, "module_startup_state") {
			added = m
		}
		if m.Version <= 2621 {
			before = append(before, m)
		}
	}
	if added.Version == 0 {
		t.Fatal("this release has no module startup_state migration")
	}
	if added.Version <= 2621 {
		t.Fatalf("startup_state migration version %d is not after origin/main 2621", added.Version)
	}
	if task, ok := db.TaskForVersion(added.Version); !ok || task != "b03-module-startup" {
		t.Fatalf("startup_state version %d task %q", added.Version, task)
	}
	has2621 := false
	for _, m := range before {
		if m.Version == 2621 {
			has2621 = true
		}
		if m.Version > 2621 {
			t.Fatalf("origin/main baseline includes later migration %d %s", m.Version, m.Name)
		}
	}
	if !has2621 {
		t.Fatal("baseline must include origin/main through migration 2621")
	}
	pool, err := db.OpenPostgres(dsn, "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	var role string
	if err := pool.QueryRowContext(ctx, "SELECT current_user").Scan(&role); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplySealed(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatalf("origin/main through 2621: %v", err)
	}
	applied, err := db.ApplySealedVersions(ctx, plain, role, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms})
	if err != nil {
		t.Fatalf("upgrade from origin/main applied %v: %v", applied, err)
	}
	found := false
	for _, v := range applied {
		if v == added.Version {
			found = true
		}
		if v <= 2621 {
			t.Fatalf("upgrade reapplied origin/main version %d in %v", v, applied)
		}
	}
	if !found {
		t.Fatalf("upgrade applied %v, want startup_state version %d", applied, added.Version)
	}
	var n int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = 'core' AND table_name = 'modules' AND column_name = 'startup_state'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("startup_state column missing after upgrade")
	}
}

func TestB03UpgradeFailedUpdateUnlabeledOldContainer(t *testing.T) {
	testB03UpgradeUnlabeled(t, "1.0.0", "", "container: 1.1.0 image pull failed")
}

func TestB03UpgradeWarningsUnlabeledHealthyContainer(t *testing.T) {
	for name, warning := range map[string]string{
		"help":          "help: the sample page didn't start with a heading",
		"widgets":       "widgets: invalid source; check the manifest",
		"migrations":    "migrations: could not create index",
		"raw migration": "ERROR: cannot rename index; container: reserved name (SQLSTATE P0001)",
	} {
		t.Run(name, func(t *testing.T) {
			testB03UpgradeUnlabeled(t, "1.1.0", warning, "")
		})
	}
}

func TestB03UpgradeWarningsAndFailedDeploy(t *testing.T) {
	const warnings = "help: invalid page; check headings; widgets: invalid source"
	t.Run("container", func(t *testing.T) {
		testB03UpgradeUnlabeled(t, "1.0.0", warnings, "container: image pull failed; check credentials")
	})
	t.Run("registry", func(t *testing.T) {
		testB03UpgradeUnlabeled(t, "1.0.0", warnings, "Togavsu couldn't download this module's program from ghcr.io. Check the private registry settings on this tab.")
	})
	t.Run("repeated container prefix", func(t *testing.T) {
		testB03UpgradeUnlabeled(t, "1.1.0", "help: missing topic", "container: supervisor deploy failed; container: could not allocate requested port")
	})
}

// Before 2630 bringUp appended a deploy failure after any registration warnings.
// The first health report omits the version. A matching label or a retry can
// then confirm recovery from a failed deploy.
func testB03UpgradeUnlabeled(t *testing.T, runningVersion, warning, failure string) {
	t.Helper()
	legacy := warning
	if failure != "" {
		if legacy != "" {
			legacy += "; "
		}
		legacy += failure
	}
	ctx := context.Background()
	adminDSN := testDSN(t)
	plain, err := db.OpenPostgres(adminDSN, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	ms, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	var before, after []db.Migration
	for _, m := range ms {
		if m.Version <= 2621 {
			before = append(before, m)
		} else {
			after = append(after, m)
		}
	}
	if err := db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: before}); err != nil {
		t.Fatalf("migrations through 2621: %v", err)
	}

	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := matterclock.Build(priv, func(f map[string][]byte) {
		man := string(f["togavsu-module.yaml"])
		man = strings.Replace(man, `version: "1.0.0"`, `version: "1.1.0"`, 1)
		f["togavsu-module.yaml"] = []byte(man)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, pkgBytes, err := modulekit.ReadSignedFile(signed)
	if err != nil {
		t.Fatal(err)
	}
	pkg, err := modules.ReadPackage(pkgBytes)
	if err != nil {
		t.Fatal(err)
	}
	man, err := json.Marshal(pkg.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixMicro()
	pkgID := "pkg-b03-upgrade-110"
	if _, err := plain.ExecContext(ctx, `INSERT INTO core.module_packages (id, created_at, updated_at, created_by, module_id, version, digest, key_id, manifest, archive)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, pkgID, now, now, "upgrade-admin", pkg.Manifest.ID, pkg.Manifest.Version, pkg.Digest, "upgrade-key", string(man), "cGtn"); err != nil {
		t.Fatalf("seed package: %v", err)
	}
	if _, err := plain.ExecContext(ctx, `INSERT INTO core.modules (id, created_at, updated_at, created_by, name, version, status, enabled, source, package_id, pending_package_id, token_id, token_secret, webhook_secret, db_role, db_password, schema_state, last_error, data_quiet_since)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`,
		pkg.Manifest.ID, now, now, "upgrade-admin", pkg.Manifest.Name, "1.1.0", "installed", 1, "local", pkgID, "", "", "", "", "", "", "none", legacy, 0); err != nil {
		t.Fatalf("seed module: %v", err)
	}
	for i, scope := range []string{"matters:read", "time:read", "events:read"} {
		if _, err := plain.ExecContext(ctx, `INSERT INTO core.module_permissions (id, created_at, updated_at, created_by, module_id, scope, required, decision, decided_by, decided_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, "perm-b03-upgrade-"+scope, now, now, "upgrade-admin", pkg.Manifest.ID, scope, 1, "approved", "upgrade-admin", now); err != nil {
			t.Fatalf("seed permission %d %s: %v", i, scope, err)
		}
	}

	if err := db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: after}); err != nil {
		t.Fatalf("migration 2630: %v", err)
	}
	var startup, startupErr, lastErr, version string
	if err := plain.QueryRowContext(ctx, `SELECT startup_state, startup_error, last_error, version FROM core.modules WHERE id = $1`, pkg.Manifest.ID).Scan(&startup, &startupErr, &lastErr, &version); err != nil {
		t.Fatal(err)
	}
	wantState := ""
	if failure != "" {
		wantState = modules.StartupFailed
	}
	if startup != wantState || startupErr != failure || lastErr != warning || version != "1.1.0" {
		t.Fatalf("upgraded row startup=%q startup_error=%q last_error=%q version=%q", startup, startupErr, lastErr, version)
	}

	rt := testkit.NewRuntime(func() string { return "http://127.0.0.1:1" }, adminDSN)
	t.Cleanup(rt.Close)
	rt.HealthOmitVersion = map[string]bool{pkg.Manifest.ID: true}
	if err := rt.Deploy(ctx, modules.Deployment{Module: pkg.Manifest.ID, Version: runningVersion}); err != nil {
		t.Fatal(err)
	}

	app, err := Open(ctx, Config{SetupLog: testkit.SetupLog(t), DatabaseURL: adminDSN, Key: testKey, Domain: "firm.example", MailEvery: -1, DataDir: t.TempDir(), NoBackground: true, ModuleRuntime: rt, ModuleBackups: &testkit.Backups{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	en, err := app.Identity.Setup(ctx, identity.SetupInput{FirmName: "Synthetic Firm", TimeZone: "America/Chicago", AdminName: "Ann Admin",
		AdminEmail: "ann@example.test", Password: "synthetic-password-ann", BackupPassphrase: "synthetic backup passphrase"})
	if err != nil {
		t.Fatal(err)
	}
	res, err := app.Identity.ConfirmEnrollment(ctx, en.EnrollmentToken, totp(t, en.Secret, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	roles, err := domain.ParseRoles(res.User.Roles)
	if err != nil {
		t.Fatal(err)
	}
	admin := domain.Principal{UserID: res.User.ID, Roles: roles, Source: domain.SourceUI, SessionID: res.SessionID}

	v, err := app.Modules.Get(ctx, admin, pkg.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if failure == "" {
		if v.Startup != modules.StartupRunning || v.LastError != warning {
			t.Fatalf("healthy unlabeled container with warning: %+v", v)
		}
		req := httptest.NewRequest(http.MethodGet, "/admin?tab=modules", nil)
		req.AddCookie(&http.Cookie{Name: identity.SessionCookie("").Name, Value: res.SessionToken})
		tab := httptest.NewRecorder()
		app.Handler().ServeHTTP(tab, req)
		if tab.Code != http.StatusOK || !strings.Contains(tab.Body.String(), `id="startup-`+pkg.Manifest.ID+`">running`) || strings.Contains(tab.Body.String(), "Retry start") {
			t.Fatalf("expected running module without Retry start on admin tab (HTTP %d)", tab.Code)
		}
		return
	}
	if v.Startup != modules.StartupFailed || v.LastError != legacy || v.Version != "1.1.0" {
		t.Fatalf("unlabeled old container masked the failed update: %+v", v)
	}
	rt.HealthOmitVersion = nil
	if runningVersion == v.Version {
		v, err = app.Modules.Get(ctx, admin, pkg.Manifest.ID)
		if err != nil {
			t.Fatal(err)
		}
		if v.Startup != modules.StartupRunning || v.LastError != warning {
			t.Fatalf("healthy labeled container after recovery: %+v", v)
		}
		assertB03RunningWarning(t, app, pkg.Manifest.ID, warning)
		return
	}
	beforeDeploy := 0
	for _, d := range rt.Deployments() {
		if d.Module == pkg.Manifest.ID {
			beforeDeploy++
		}
	}
	enabled, err := app.Modules.Enable(ctx, admin, pkg.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if enabled.Startup != modules.StartupRunning || enabled.Version != "1.1.0" || strings.Contains(enabled.LastError, failure) {
		t.Fatalf("retry: %+v", enabled)
	}
	afterDeploy := 0
	var last modules.Deployment
	for _, d := range rt.Deployments() {
		if d.Module == pkg.Manifest.ID {
			afterDeploy++
			last = d
		}
	}
	if afterDeploy != beforeDeploy+1 {
		t.Fatalf("retry deployments %d, want %d", afterDeploy, beforeDeploy+1)
	}
	if last.Version != "1.1.0" {
		t.Fatalf("retry deployed %s, want 1.1.0", last.Version)
	}
}

func TestB03HelpRegistrationWithContainerText(t *testing.T) {
	x := newExt(t)
	x.trustKey("Synthetic startup key", x.priv.Public().(ed25519.PublicKey))
	super := x.superuser()
	for _, q := range []string{
		`CREATE FUNCTION core.refuse_help() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'missing topic; container: reserved'; END $$`,
		`CREATE TRIGGER refuse_help BEFORE INSERT ON core.help_module_pages FOR EACH ROW EXECUTE FUNCTION core.refuse_help()`,
	} {
		if _, err := super.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	x.installSample()
	v, err := x.app.Modules.Get(t.Context(), x.adminP(), "matter-clock")
	if err != nil {
		t.Fatal(err)
	}
	const warning = "help: ERROR: missing topic; container: reserved (SQLSTATE P0001)"
	if v.Startup != modules.StartupRunning || v.LastError != warning {
		t.Fatalf("healthy container with help registration failure: %+v", v)
	}
	assertB03RunningWarning(t, x.app, "matter-clock", warning)
}

func assertB03RunningWarning(t *testing.T, app *App, id, warning string) {
	t.Helper()
	var state, startupErr, lastErr string
	if err := app.Pool.QueryRowContext(t.Context(), `SELECT startup_state, startup_error, last_error FROM core.modules WHERE id = $1`, id).Scan(&state, &startupErr, &lastErr); err != nil {
		t.Fatal(err)
	}
	if state != modules.StartupRunning || startupErr != "" || lastErr != warning {
		t.Fatalf("stored startup=%q startup_error=%q last_error=%q, want running with only %q", state, startupErr, lastErr, warning)
	}
}
