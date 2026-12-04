package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

func sampleApp(t *testing.T) *App {
	t.Helper()
	ctx := context.Background()
	dsn := testDSN(t)
	role := testkit.AppRole(t, dsn)
	if _, err := MigrateSealed(ctx, role, dsn); err != nil {
		t.Fatal(err)
	}
	app, err := Open(ctx, Config{SetupLog: testkit.SetupLog(t), DatabaseURL: role, Key: testKey, Domain: "fictional.example.test", DataDir: t.TempDir(), NoBackground: true, MailEvery: -1, RequireSealed: true, BackupPassphraseFile: filepath.Join(t.TempDir(), "backup_passphrase"), Now: func() time.Time { return time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC) }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close() })
	return app
}
func setupSample(t *testing.T, a *App) domain.Principal {
	t.Helper()
	ctx := context.Background()
	if err := a.SetupTestInstall(ctx, identity.TestInstallInput{FirmName: "Fictional Quill Firm", TimeZone: "America/Chicago", AdminName: "Fictional Admin", AdminEmail: "admin@example.test"}); err != nil {
		t.Fatal(err)
	}
	u, err := identity.NewPG(a.Pool).Users().(interface {
		GetByEmail(context.Context, string) (domain.User, error)
	}).GetByEmail(ctx, "admin@example.test")
	if err != nil {
		t.Fatal(err)
	}
	return domain.Principal{UserID: u.ID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceService}
}

func TestCoreSetupTestInstallRetiresCodeAndSyncsBackup(t *testing.T) {
	a := sampleApp(t)
	admin := setupSample(t, a)
	ctx := context.Background()
	var complete int
	var hash []byte
	if err := a.Pool.QueryRow(`SELECT complete,code_hash FROM core_setup_code WHERE singleton=1`).Scan(&complete, &hash); err != nil {
		t.Fatal(err)
	}
	if complete != 1 || len(hash) != 0 {
		t.Fatal("setup code remains active")
	}
	pass, err := a.Settings.Get(ctx, "backups.passphrase")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(a.backups.passFile)
	if err != nil || strings.TrimSpace(string(raw)) != pass {
		t.Fatal("backup passphrase not synced", err)
	}
	var stored string
	if err := a.Pool.QueryRow(`SELECT value FROM settings WHERE key='backups.passphrase'`).Scan(&stored); err != nil || stored == pass {
		t.Fatal("backup passphrase not sealed", err)
	}
	if _, err := a.Identity.LoginFrom(ctx, "admin@example.test", "", netip.MustParseAddr("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	if err := a.SetupTestInstall(ctx, identity.TestInstallInput{FirmName: "Other", TimeZone: "UTC", AdminName: "Other", AdminEmail: "other@example.test"}); !errors.Is(err, errSetupComplete) {
		t.Fatal(err)
	}
	if err := RegenerateSetupCode(ctx, aDSN(t, a), a.setupKey, os.Stdout); !errors.Is(err, errSetupComplete) {
		t.Fatal(err)
	}
	if _, err := a.Settings.Set(ctx, "security.password_optional", "false", admin); err != nil {
		t.Fatal(err)
	}
	for _, password := range []string{"", "typed value"} {
		if _, err := a.Identity.Login(ctx, "admin@example.test", password); err == nil {
			t.Fatal("password login accepted")
		}
	}
}

func TestTestInstallHTTPPasswordlessNetworks(t *testing.T) {
	for _, path := range []string{"/api/v1/auth/login", "/login"} {
		t.Run(path, func(t *testing.T) {
			a := sampleApp(t)
			admin := setupSample(t, a)
			for _, tc := range []struct {
				name, peer, forwarded string
				allow                 bool
			}{
				{"private", "192.168.1.2:1234", "", true},
				{"loopback", "127.0.0.1:1234", "", true},
				{"public", "8.8.8.8:1234", "", false},
				{"direct spoof", "8.8.8.8:1234", "192.168.1.2", false},
				{"proxy public", "127.0.0.1:1234", "8.8.8.8", false},
				{"proxy private", "127.0.0.1:1234", "192.168.1.2", true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					// Each failure still counts toward lockout. Isolate cases by
					// raising the existing setting rather than bypassing accounting.
					if _, err := a.Settings.Set(context.Background(), "security.lockout_attempts", "20", admin); err != nil {
						t.Fatal(err)
					}
					for _, password := range []string{"", "wrong-password"} {
						body, _ := json.Marshal(map[string]string{"email": "admin@example.test", "password": password})
						contentType := "application/json"
						if path == "/login" {
							body = []byte(url.Values{"email": {"admin@example.test"}, "password": {password}}.Encode())
							contentType = "application/x-www-form-urlencoded"
						}
						r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
						r.RemoteAddr = tc.peer
						r.Header.Set("Content-Type", contentType)
						if tc.forwarded != "" {
							r.Header.Set("X-Forwarded-For", tc.forwarded)
						}
						w := httptest.NewRecorder()
						a.Handler().ServeHTTP(w, r)
						want := http.StatusUnauthorized
						if tc.allow {
							want = http.StatusOK
							if path == "/login" {
								want = http.StatusSeeOther
							}
						}
						if w.Code != want {
							t.Fatalf("status %d want %d: %s", w.Code, want, w.Body.String())
						}
						if !tc.allow && (!strings.Contains(w.Body.String(), "wrong email or password") || len(w.Result().Cookies()) != 0) {
							t.Fatalf("ordinary failure expected: %s", w.Body.String())
						}
					}
				})
			}
		})
	}
}

// aDSN uses the same role and database as this app without reading host credentials.
func aDSN(t *testing.T, a *App) string {
	t.Helper()
	var name, role string
	if err := a.Pool.QueryRow(`SELECT current_database(),current_user`).Scan(&name, &role); err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(testkit.AdminURL(t))
	if err != nil {
		t.Fatal(err)
	}
	parsed.Path = "/" + name
	parsed.User = url.UserPassword(role, testkit.AppRolePassword)
	return parsed.String()
}

func TestLoadSampleFirmOnSealedPostgres(t *testing.T) {
	a := sampleApp(t)
	admin := setupSample(t, a)
	ctx := context.Background()
	summary, err := a.LoadSampleFirm(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Users != 8 || summary.Clients != 8 || summary.Matters != 10 || summary.TimeEntries != 27 || summary.Expenses != 9 || summary.Invoices != 6 || summary.TrustDeposits != 3 || summary.TrustPayments != 3 || summary.ConflictDecisions != 1 || summary.Documents != 4 || summary.Events != 6 || summary.Deadlines != 6 {
		t.Fatalf("wrong sample summary: %+v", summary)
	}
	if err := a.Trust.VerifyBalances(ctx); err != nil {
		t.Fatal(err)
	}
	balances, err := a.Trust.Balances(ctx, admin, trust.EntryFilter{})
	if err != nil {
		t.Fatal(err)
	}
	var accountTotal, clientTotal, matterTotal int64
	for _, r := range balances {
		if r.BalanceCents < 0 {
			t.Fatal("negative trust", r)
		}
		switch r.Scope {
		case trust.ScopeAccount:
			accountTotal += r.BalanceCents
		case trust.ScopeClient:
			clientTotal += r.BalanceCents
		case trust.ScopeMatter:
			matterTotal += r.BalanceCents
		}
	}
	if accountTotal <= 0 || accountTotal != clientTotal || accountTotal != matterTotal {
		t.Fatal("trust ledger does not balance", accountTotal, clientTotal, matterTotal)
	}
	invoices, err := a.Billing.Invoices(ctx, admin, billing.InvoiceFilter{})
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]int{}
	overdue := false
	closedUnpaid := false
	for _, inv := range invoices {
		statuses[inv.Status]++
		if inv.Status == billing.StatusSent && inv.DueOn < "2026-12-04" {
			overdue = true
		}
		m, err := a.Store.Matter(ctx, inv.MatterID)
		if err != nil {
			t.Fatal(err)
		}
		if m.Status == "closed" && inv.BalanceDueCents > 0 {
			closedUnpaid = true
		}
	}
	if statuses[billing.StatusPaid] != 1 || statuses[billing.StatusDraft] != 2 || !overdue || !closedUnpaid {
		t.Fatal("missing billing examples", statuses, overdue, closedUnpaid)
	}
	pg := identity.NewPG(a.Pool)
	users, err := pg.Users().List(ctx, repository.Filter{})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range users.Items {
		if !u.Active || u.ID == domain.SystemUserID {
			continue
		}
		cred, err := pg.Passwords().GetByUser(ctx, u.ID)
		if err != nil || cred.Argon2Hash != "" {
			t.Fatal("sample user has usable password", u.Email, err)
		}
		if _, err := a.Identity.LoginFrom(ctx, u.Email, "", netip.MustParseAddr("127.0.0.1")); err != nil {
			t.Fatal(u.Email, err)
		}
	}
	if _, err := a.LoadSampleFirm(ctx); err == nil || !strings.Contains(err.Error(), "already loaded") {
		t.Fatal("second load accepted", err)
	}
	var n int
	if err := a.Pool.QueryRow(`SELECT count(*) FROM trust_ledger WHERE entry_type='transfer_to_operating'`).Scan(&n); err != nil || n != 3 {
		t.Fatal("missing trust payments", n, err)
	}
	noGo := 0
	for _, m := range a.Store.Matters() {
		runs, err := a.Practice.ConflictChecks(ctx, admin, m.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range runs {
			for _, hit := range run.Hits {
				if hit.Decision == "no_go" {
					noGo++
				}
			}
		}
	}
	if noGo != 1 {
		t.Fatal("missing No-Go", noGo)
	}

	if err := db.VerifySealed(ctx, a.Pool); err != nil {
		t.Fatal(err)
	}
}

func TestLoadSampleFirmRefusesNonTestInstall(t *testing.T) {
	a := sampleApp(t)
	if _, err := a.LoadSampleFirm(context.Background()); err == nil || !strings.Contains(err.Error(), "requires a test install") {
		t.Fatal(err)
	}
	var n int
	if err := a.Pool.QueryRow(`SELECT count(*) FROM contacts`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}

func TestSampleClaimIsExclusiveAndPersistsInterruptedLoad(t *testing.T) {
	a := sampleApp(t)
	setupSample(t, a)
	ctx := context.Background()
	errs := make(chan error, 2)
	start := make(chan struct{})
	for i := 0; i < 2; i++ {
		go func() { <-start; _, err := a.claimSample(ctx); errs <- err }()
	}
	close(start)
	successes := 0
	for i := 0; i < 2; i++ {
		if err := <-errs; err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatal("claim not exclusive", successes)
	}
	if _, err := a.LoadSampleFirm(ctx); err == nil {
		t.Fatal("interrupted sample load accepted")
	}
}

func TestTestSetupSettingsRollBackOnPostgres(t *testing.T) {
	a := sampleApp(t)
	ctx := context.Background()
	// Service-level outer rollback also proves settings explicitly join its unit.
	before := map[string]string{}
	for _, key := range []string{"firm.name", "firm.time_zone", "backups.passphrase", "security.password_optional", "install.test_install"} {
		value, err := a.Settings.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		before[key] = value
	}
	err := a.Audit.Atomic(ctx, func(ctx context.Context) error {
		ctx = db.WithSettingsTransaction(ctx, a.Pool, audit.Tx(ctx, a.Pool))
		if err := a.Identity.SetupTestInstall(ctx, identity.TestInstallInput{FirmName: "Fictional", TimeZone: "UTC", AdminName: "Fictional", AdminEmail: "rollback@example.test"}); err != nil {
			return err
		}
		return errors.New("injected outer failure")
	})
	if err == nil {
		t.Fatal("expected rollback")
	}
	var n int
	for _, table := range []string{"users", "password_credentials"} {
		q := `SELECT count(*) FROM ` + table
		if table == "users" {
			q += ` WHERE email='rollback@example.test'`
		}
		if err := a.Pool.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Fatal(table, n, err)
		}
	}
	for key, want := range before {
		got, err := a.Settings.Get(ctx, key)
		if err != nil || got != want {
			t.Fatal("setting did not roll back", key, err)
		}
	}

}

func TestLocalTestInstallTransportAuthorizationAndHold(t *testing.T) {
	a := sampleApp(t)
	a.backups.secret = supSecret
	in := identity.TestInstallInput{FirmName: "Fictional", TimeZone: "UTC", AdminName: "Fictional", AdminEmail: "admin@example.test"}
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{LocalTestSetupPath, LocalSampleFirmPath} {
		for _, tc := range []struct{ remote, token string }{
			{"127.0.0.1:1234", ""}, {"127.0.0.1:1234", "wrong-secret"}, {"172.20.0.5:1234", supSecret}, {"invalid-address", supSecret},
		} {
			r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
			r.RemoteAddr = tc.remote
			r.Header.Set("Authorization", "Bearer "+tc.token)
			if a.localTestInstall(httptest.NewRecorder(), r) {
				t.Fatal("unauthorized command reached service", path, tc.remote)
			}
		}
	}
	request := func(payload []byte) *http.Request {
		r := httptest.NewRequest(http.MethodPost, LocalTestSetupPath, bytes.NewReader(payload))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+supSecret)
		return r
	}
	a.hold.held.Store(true)
	held := httptest.NewRecorder()
	a.Handler().ServeHTTP(held, request(body))
	if held.Code != http.StatusServiceUnavailable {
		t.Fatal("command bypassed restore hold", held.Code)
	}
	ready, err := a.Identity.Ready(context.Background())
	if err != nil || ready {
		t.Fatal("held command changed setup", err)
	}
	a.hold.held.Store(false)
	malformed := httptest.NewRecorder()
	a.Handler().ServeHTTP(malformed, request([]byte("invalid json")))
	if malformed.Code < http.StatusBadRequest {
		t.Fatal("invalid body accepted")
	}
	good := httptest.NewRecorder()
	a.Handler().ServeHTTP(good, request(body))
	if good.Code != http.StatusOK {
		t.Fatal("host command refused", good.Code, good.Body.String())
	}
}
