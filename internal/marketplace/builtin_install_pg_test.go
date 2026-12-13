package marketplace_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	matterclock "github.com/CharitonMedia/togavsu/examples/matter-clock"
	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// Exercise the composed core's real install, approval and update paths. The public
// test hook replaces only this service's built-in key; no release private key is used.
func TestPGBuiltInKeyInstallsAndUpdates(t *testing.T) {
	for _, source := range []string{"file", "marketplace"} {
		t.Run(source, func(t *testing.T) {
			ctx := context.Background()
			dsn := testkit.NewDatabase(t, "mkbi", t.Name())
			testkit.DropModuleRoles(t, dsn)
			var server *httptest.Server
			runtime := testkit.NewRuntime(func() string { return server.URL }, dsn)
			runtime.Default = func(m testkit.Module) http.Handler {
				return matterclock.New(matterclock.Config{Core: m.CoreURL, Token: m.Token, WebhookSecret: m.WebhookSecret, DB: m.DB, SkewSeconds: 300}).Handler()
			}
			t.Cleanup(runtime.Close)
			app, err := core.Open(ctx, core.Config{DatabaseURL: dsn, Key: bytes.Repeat([]byte{7}, 32), Domain: "firm.example.test", DataDir: t.TempDir(), NoBackground: true,
				ModuleRuntime: runtime, ModuleBackups: &testkit.Backups{}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = app.Close() })
			server = httptest.NewServer(app.Handler())
			t.Cleanup(server.Close)
			enrollment, err := app.Identity.Setup(ctx, identity.SetupInput{FirmName: "Synthetic Firm", TimeZone: "America/Chicago", AdminName: "Ann Admin", AdminEmail: "ann@example.test",
				Password: "synthetic-password-ann", BackupPassphrase: "synthetic backup passphrase"})
			if err != nil {
				t.Fatal(err)
			}
			login, err := app.Identity.ConfirmEnrollment(ctx, enrollment.EnrollmentToken, testkit.TOTP(t, enrollment.Secret, time.Now()))
			if err != nil {
				t.Fatal(err)
			}
			admin := domain.Principal{UserID: login.User.ID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI, SessionID: login.SessionID}
			pub, priv, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			marketplace.SetBuiltInKeyForTest(t, app.Market, pub)
			build := func(version string) []byte {
				t.Helper()
				file, err := matterclock.Build(priv, func(files map[string][]byte) {
					files[modules.ManifestFile] = bytes.Replace(files[modules.ManifestFile], []byte(`version: "1.0.0"`), []byte(`version: "`+version+`"`), 1)
				})
				if err != nil {
					t.Fatal(err)
				}
				return file
			}
			file := build("1.0.0")
			market := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/v1/listings/matter-clock":
					_ = json.NewEncoder(w).Encode(marketplace.Listing{ID: "matter-clock", Version: "1.0.0"})
				case strings.HasSuffix(r.URL.Path, "/package"):
					var sp marketplace.SignedPackage
					if err := json.Unmarshal(file, &sp); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					sp.ListingID, sp.Version = "matter-clock", strings.Split(r.URL.Path, "/")[5]
					_ = json.NewEncoder(w).Encode(sp)
				default:
					// No keys are published by this marketplace.
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(market.Close)
			if _, err := app.Settings.Set(ctx, "modules.marketplace_address", market.URL, admin); err != nil {
				t.Fatal(err)
			}
			var view modules.View
			if source == "file" {
				view, err = app.Modules.Install(ctx, admin, file)
			} else {
				view, err = app.Modules.InstallFromMarketplace(ctx, admin, "matter-clock", "1.0.0")
			}
			if err != nil || view.Status != modules.StatusAwaiting {
				t.Fatalf("install with built-in key: %+v %v", view, err)
			}
			var decisions []modules.Decision
			for _, permission := range view.Permissions {
				decisions = append(decisions, modules.Decision{Scope: permission.Scope, Decision: "approve"})
			}
			view, err = app.Modules.DecidePermissions(ctx, admin, "matter-clock", decisions)
			if err != nil || view.Status != modules.StatusInstalled {
				t.Fatalf("activate built-in-signed module: %+v %v", view, err)
			}
			file = build("1.0.1")
			keys, err := app.Market.Keys(ctx, admin)
			if err != nil || len(keys) != 1 {
				t.Fatalf("built-in key list: %+v %v", keys, err)
			}
			if err := app.Market.DeleteKey(ctx, admin, keys[0].ID); err != nil {
				t.Fatal(err)
			}
			for _, update := range []func() (modules.UpdateResult, error){
				func() (modules.UpdateResult, error) { return app.Modules.Update(ctx, admin, "matter-clock", file) },
				func() (modules.UpdateResult, error) {
					return app.Modules.UpdateFromMarketplace(ctx, admin, "matter-clock", "1.0.1")
				},
			} {
				_, err := update()
				var problem *marketplace.Error
				if !errors.As(err, &problem) || problem.Code != "unsigned_module" {
					t.Fatalf("removed key allowed update: %v", err)
				}
			}
			current, err := app.Modules.Get(ctx, admin, "matter-clock")
			if err != nil || current.Version != "1.0.0" || current.Status != modules.StatusInstalled {
				t.Fatalf("removal changed running module: %+v %v", current, err)
			}
			if _, err := app.Market.RestoreKey(ctx, admin, keys[0].ID); err != nil {
				t.Fatal(err)
			}
			if source == "file" {
				_, err = app.Modules.UpdateFromMarketplace(ctx, admin, "matter-clock", "1.0.1")
			} else {
				_, err = app.Modules.Update(ctx, admin, "matter-clock", file)
			}
			if err != nil {
				t.Fatalf("update with built-in key: %v", err)
			}
			var version string
			if err := app.Pool.QueryRowContext(ctx, `SELECT version FROM core.modules WHERE id = 'matter-clock'`).Scan(&version); err != nil || version != "1.0.1" {
				t.Fatalf("updated version %q: %v", version, err)
			}
			for _, table := range []string{"trusted_signing_keys", "marketplace_signing_keys"} {
				var count int
				if err := app.Pool.QueryRowContext(ctx, `SELECT count(*) FROM core.`+table).Scan(&count); err != nil || count != 0 {
					t.Fatalf("built-in key needed %s rows: %d %v", table, count, err)
				}
			}
		})
	}
}
