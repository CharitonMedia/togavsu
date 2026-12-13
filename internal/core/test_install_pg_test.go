//go:build demo

package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/testkit"
	"github.com/CharitonMedia/togavsu/internal/trust"
)

func sampleApp(t *testing.T, opts ...func(*Config)) *App {
	t.Helper()
	return sampleAppAt(t, time.Date(2026, 12, 4, 18, 0, 0, 0, time.UTC), opts...)
}

// sampleAppAt is sampleApp with its clock fixed at now.
func sampleAppAt(t *testing.T, now time.Time, opts ...func(*Config)) *App {
	t.Helper()
	ctx := context.Background()
	dsn := testDSN(t)
	role := testkit.AppRole(t, dsn)
	if _, err := MigrateSealed(ctx, role, dsn); err != nil {
		t.Fatal(err)
	}
	cfg := Config{SetupLog: testkit.SetupLog(t), DatabaseURL: role, Key: testKey, Domain: "fictional.example.test", DataDir: t.TempDir(), NoBackground: true, MailEvery: -1, RequireSealed: true, BackupPassphraseFile: filepath.Join(t.TempDir(), "backup_passphrase"), Now: func() time.Time { return now }}
	for _, opt := range opts {
		opt(&cfg)
	}
	app, err := Open(ctx, cfg)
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
	if _, err := a.Identity.DemoSignIn(ctx, domain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := a.SetupTestInstall(ctx, identity.TestInstallInput{FirmName: "Other", TimeZone: "UTC", AdminName: "Other", AdminEmail: "other@example.test"}); !errors.Is(err, errSetupComplete) {
		t.Fatal(err)
	}
	if err := RegenerateSetupCode(ctx, aDSN(t, a), a.setupKey, os.Stdout); !errors.Is(err, errSetupComplete) {
		t.Fatal(err)
	}
	_ = admin
	for _, password := range []string{"", "typed value"} {
		if _, err := a.Identity.Login(ctx, "admin@example.test", password); err == nil {
			t.Fatal("password login accepted")
		}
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
	for key, want := range map[string]string{"lawpay.consult_fee_enabled": "true", "lawpay.consult_fee_cents": "15000", "lawpay.emergency_fee_cents": "40000"} {
		got, err := a.Settings.Get(ctx, key)
		if err != nil || got != want {
			t.Fatalf("sample %s=%q: %v", key, got, err)
		}
		if demo.LockedSetting(key) {
			t.Fatalf("sample fee %s is locked", key)
		}
		if _, err := a.Settings.Set(ctx, key, want, admin); err != nil {
			t.Fatalf("sample fee %s is not editable: %v", key, err)
		}
	}

	if summary.Users != 8 || summary.Clients != 8 || summary.Matters != 10 || summary.TimeEntries != 27 || summary.Expenses != 9 || summary.Invoices != 6 || summary.TrustDeposits != 3 || summary.TrustPayments != 3 || summary.ConflictDecisions != 1 || summary.Documents != 4 || summary.Events != 9 || summary.Deadlines != 6 {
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
		if _, err := a.Identity.Login(ctx, u.Email, ""); err == nil {
			t.Fatal("sample user signed in without a password", u.Email)
		}
	}
	for _, role := range []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant, domain.RoleClient} {
		if _, err := a.Identity.DemoSignIn(ctx, role); err != nil {
			t.Fatal("demo button", role, err)
		}
	}
	client, err := a.Identity.DemoSignIn(ctx, domain.RoleClient)
	if err != nil || client.User.ContactID.IsZero() {
		t.Fatal("client button has no contact", err)
	}
	if locked, err := a.lockNoGoPortal(ctx, client.User.ContactID); err != nil || locked {
		t.Fatal("a No-Go must record the Client-button account as not locked, not fail", locked, err)
	}
	if _, err := a.Identity.DemoSignIn(ctx, domain.RoleClient); err != nil {
		t.Fatal("a No-Go locked the Client button", err)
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

func TestLoadSampleFirmRefusesBeforeSetup(t *testing.T) {
	a := sampleApp(t)
	if _, err := a.LoadSampleFirm(context.Background()); err == nil || !strings.Contains(err.Error(), "active admin") {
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

func TestLocalTestInstallTransportAuthorizationAndHold(t *testing.T) {
	a := sampleApp(t)
	a.backups.secret = supSecret
	in := identity.TestInstallInput{FirmName: "Fictional", TimeZone: "UTC", AdminName: "Fictional", AdminEmail: "admin@example.test"}
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{LocalTestSetupPath, LocalSampleFirmPath, LocalDemoModulePath} {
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
	// A refusal reaches the CLI as JSON with its message, not as a bannered page.
	again := httptest.NewRecorder()
	a.Handler().ServeHTTP(again, request(body))
	if again.Code < http.StatusBadRequest || !strings.Contains(again.Header().Get("Content-Type"), "json") || strings.Contains(again.Body.String(), "public-demo-banner") {
		t.Fatal("setup refusal not JSON", again.Code, again.Header().Get("Content-Type"), again.Body.String())
	}
	var msg struct{ Message string }
	if err := json.Unmarshal(again.Body.Bytes(), &msg); err != nil || msg.Message == "" {
		t.Fatal("setup refusal has no message", err, again.Body.String())
	}
}

// TestLoadSampleFirmTodaysCalendar: the sample firm has calendar items on the run day in
// the firm's time zone, for the admin, Attorney, and Staff sign-ins, so a view of today
// has something to show after every hourly reset. The clock is 11:30 PM in Chicago and
// already the next day in UTC; the items still land on the Chicago date.
func TestLoadSampleFirmTodaysCalendar(t *testing.T) {
	a := sampleAppAt(t, time.Date(2026, 12, 5, 5, 30, 0, 0, time.UTC))
	setupSample(t, a)
	ctx := context.Background()
	if _, err := a.LoadSampleFirm(ctx); err != nil {
		t.Fatal(err)
	}
	loc := a.Calendar.Zone(ctx)
	if loc.String() != "America/Chicago" {
		t.Fatalf("firm zone %s", loc)
	}
	from := time.Date(2026, 12, 4, 0, 0, 0, 0, loc)
	to := from.AddDate(0, 0, 1)
	for _, role := range []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff} {
		login, err := a.Identity.DemoSignIn(ctx, role)
		if err != nil {
			t.Fatal(role, err)
		}
		roles, err := domain.ParseRoles(login.User.Roles)
		if err != nil {
			t.Fatal(err)
		}
		p := domain.Principal{UserID: login.User.ID, Roles: roles, Source: domain.SourceService}
		events, err := a.Calendar.ListEvents(ctx, p, calendar.EventFilter{From: from, To: to, UserID: login.User.ID})
		if err != nil {
			t.Fatal(role, err)
		}
		if len(events) != 3 {
			t.Fatalf("%s has %d items on the run day, want 3", role, len(events))
		}
		for _, e := range events {
			start := e.Start().In(loc)
			if start.Format("2006-01-02") != "2026-12-04" || e.MatterID.IsZero() || e.Location == "" || !strings.HasPrefix(e.Title, "Fictional ") {
				t.Fatalf("%s: item %q at %s on matter %q in %q", role, e.Title, start, e.MatterID, e.Location)
			}
		}
	}
}
