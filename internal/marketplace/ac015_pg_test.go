package marketplace_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/repository"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/trust"
	service "github.com/CharitonMedia/togavsu/marketplace"
	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

// appDB is a migrated database owned by a fresh non-superuser role, connected as that
// role, as togavsu_app is in Compose. It needs TOGAVSU_TEST_DATABASE_URL (a superuser on a
// disposable Postgres 17) and skips without it.
func appDB(t *testing.T) *sql.DB {
	t.Helper()
	raw := os.Getenv("TOGAVSU_TEST_DATABASE_URL")
	if raw == "" {
		t.Skip("TOGAVSU_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	admin, err := db.OpenPostgres(raw, "")
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	sum := sha256.Sum256([]byte("marketplace/" + t.Name()))
	tag := hex.EncodeToString(sum[:8])
	name, role := "mk"+tag, "mkapp"+tag
	const password = "synthetic-marketplace-app-password"
	for _, stmt := range []string{
		`DROP DATABASE IF EXISTS ` + name, `DROP ROLE IF EXISTS ` + role,
		`CREATE ROLE ` + role + ` LOGIN NOSUPERUSER NOCREATEROLE NOCREATEDB PASSWORD '` + password + `'`,
		`CREATE DATABASE ` + name + ` OWNER ` + role,
	} {
		if _, err := admin.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	t.Cleanup(func() {
		admin, err := db.OpenPostgres(raw, "")
		if err != nil {
			return
		}
		defer admin.Close()
		_, _ = admin.ExecContext(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`, name)
		_, _ = admin.ExecContext(context.Background(), `DROP DATABASE IF EXISTS `+name)
		_, _ = admin.ExecContext(context.Background(), `DROP ROLE IF EXISTS `+role)
	})
	u, _ := url.Parse(raw)
	u.Path = "/" + name
	superURL := u.String()
	u.User = url.UserPassword(role, password)
	plain, err := db.OpenPostgres(u.String(), "")
	if err != nil {
		t.Fatal(err)
	}
	var ms []db.Migration
	for _, load := range []func() ([]db.Migration, error){db.Embedded, trust.Migrations, dashboard.Migrations, marketplace.Migrations} {
		m, err := load()
		if err != nil {
			t.Fatal(err)
		}
		ms = append(ms, m...)
	}
	if err := db.Apply(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}); err != nil {
		t.Fatal(err)
	}
	_ = plain.Close()
	super, err := db.OpenPostgres(superURL, "core")
	if err != nil {
		t.Fatal(err)
	}
	defer super.Close()
	if err := audit.InstallPrivileges(ctx, super); err != nil {
		t.Fatal(err)
	}
	if _, err := super.ExecContext(ctx, `GRANT togavsu_audit_writer TO `+role+` WITH ADMIN OPTION`); err != nil {
		t.Fatal(err)
	}
	app, err := db.OpenPostgres(u.String(), "core")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	if err := audit.InstallPrivileges(ctx, app); err != nil {
		t.Fatal(err)
	}
	return app
}

type settingsMap struct {
	mu sync.Mutex
	m  map[string]string
}

func (s *settingsMap) Get(_ context.Context, key string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[key], nil
}

func (s *settingsMap) set(k, v string) { s.mu.Lock(); s.m[k] = v; s.mu.Unlock() }

type users []domain.User

func (u users) Get(_ context.Context, id domain.ID) (domain.User, error) {
	for _, x := range u {
		if x.ID == id {
			return x, nil
		}
	}
	return domain.User{}, domain.NotFound("user")
}

func (u users) List(_ context.Context, f repository.Filter) (repository.Page[domain.User], error) {
	// Two pages, so the service must follow the cursor to reach every admin.
	if f.Cursor == "" {
		return repository.Page[domain.User]{Items: u[:1], NextCursor: "p2"}, nil
	}
	return repository.Page[domain.User]{Items: u[1:]}, nil
}

type installed struct {
	mu sync.Mutex
	m  []marketplace.InstalledModule
	// calls counts reads; the firm's modules are never changed by an alert.
	calls int
}

func (i *installed) InstalledModules(context.Context) ([]marketplace.InstalledModule, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.calls++
	return append([]marketplace.InstalledModule(nil), i.m...), nil
}

const opToken = "synthetic-operator-token-0123456789abcdef"

type world struct {
	t             *testing.T
	ctx           context.Context
	db            *sql.DB
	svc           *marketplace.Service
	set           *settingsMap
	inst          *installed
	market        *httptest.Server
	marketService *service.Market
	now           time.Time
	admin         domain.Principal
	admin2        domain.Principal
	staff         domain.Principal
	author        string
	priv          ed25519.PrivateKey
	keyID         string
	adminA        domain.User
	adminB        domain.User
	staffU        domain.User
	inactive      domain.User
}

func (w *world) clock() time.Time { return w.now }

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, ctx: context.Background(), db: appDB(t), now: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}
	// The marketplace service runs separately, on its own data directory.
	cfg := service.Defaults()
	// Synthetic mail and registry fixtures retain the real verification gate.
	cfg.SMTPHost = "smtp.example.test"
	cfg.MailFrom = "market@example.test"
	cfg.OperatorEmail = "operator@example.test"
	cfg.AllowedInsecureRegistries = []string{"example.test", "ghcr.io"}
	cfg.SecureCookies = false
	scanner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/scan" || r.Header.Get("Authorization") != "Bearer synthetic-scanner-token-0123456789abcdef" {
			t.Error("bad scanner request")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"verdict":"clean","image":{"available":true,"digest_matches":true,"exposed_ports":["8080/tcp"]}}`)
	}))
	t.Cleanup(scanner.Close)
	cfg.ScannerURL = scanner.URL
	cfg.ScannerTokenFile = filepath.Join(t.TempDir(), "scanner-token")
	if err := os.WriteFile(cfg.ScannerTokenFile, []byte("synthetic-scanner-token-0123456789abcdef"), 0600); err != nil {
		t.Fatal(err)
	}
	m, err := service.Open(t.TempDir(), cfg.AuthorSession(), nil)
	if err != nil {
		t.Fatal(err)
	}
	w.marketService = m
	srv, err := service.NewServer(m, cfg, opToken, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.market = httptest.NewServer(srv.Handler())
	t.Cleanup(w.market.Close)

	mk := func(name, email, roles string, active bool) domain.User {
		id, _ := domain.NewID()
		act := 0
		if active {
			act = 1
		}
		if _, err := w.db.ExecContext(w.ctx, `INSERT INTO users (id, created_at, updated_at, created_by, name, email, roles, active, default_hourly_rate_cents, bar_number, bar_state) VALUES ($1,1,1,$1,$2,$3,$4,$5,0,'','')`,
			string(id), name, email, roles, act); err != nil {
			t.Fatal(err)
		}
		return domain.User{Meta: domain.Meta{ID: id}, Name: name, Email: email, Roles: roles, Active: active}
	}
	w.adminA = mk("Admin A", "admin-a@example.test", `["admin"]`, true)
	w.staffU = mk("Staff", "staff@example.test", `["staff"]`, true)
	w.adminB = mk("Admin B", "admin-b@example.test", `["admin","attorney"]`, true)
	w.inactive = mk("Gone Admin", "gone@example.test", `["admin"]`, false)
	// Admin B turned module-alert email off for themself (PRD 8.17); in-app stays on.
	if _, err := w.db.ExecContext(w.ctx, `INSERT INTO notification_preferences (user_id, kind, updated_at, in_app, email) VALUES ($1, 'module_alert', 1, 1, 0)`, string(w.adminB.ID)); err != nil {
		t.Fatal(err)
	}
	w.admin = domain.Principal{UserID: w.adminA.ID, Roles: []domain.Role{domain.RoleAdmin}, Source: domain.SourceUI}
	w.admin2 = domain.Principal{UserID: w.adminB.ID, Roles: []domain.Role{domain.RoleAdmin, domain.RoleAttorney}, Source: domain.SourceUI}
	w.staff = domain.Principal{UserID: w.staffU.ID, Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}

	w.set = &settingsMap{m: map[string]string{
		"modules.marketplace_address": w.market.URL,
		"modules.alert_check":         "daily",
		"notifications.defaults":      domain.DefaultNotificationPrefs,
		"api.page_size":               "50",
		"api.max_page_size":           "200",
	}}
	au, err := audit.New(audit.NewPostgres(w.db), w.clock)
	if err != nil {
		t.Fatal(err)
	}
	w.inst = &installed{}
	w.svc, err = marketplace.New(marketplace.Deps{DB: w.db, Audit: au, Settings: w.set, Users: users{w.adminA, w.staffU, w.adminB, w.inactive}, Installed: w.inst, Now: w.clock})
	if err != nil {
		t.Fatal(err)
	}
	w.registerAuthor()
	return w
}

func (w *world) call(method, path, token string, body any) (int, []byte) {
	w.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, w.market.URL+path, rd)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func (w *world) registerAuthor() {
	if code, b := w.call("POST", "/v1/authors", "", map[string]any{"name": "Synthetic Author", "email": "author@example.test", "password": "synthetic author password"}); code != http.StatusCreated {
		w.t.Fatalf("signup %d %s", code, b)
	}
	var verification string
	w.marketService.SetMailSender(func(_ context.Context, msg service.Message) error {
		if msg.To == "author@example.test" && strings.Contains(msg.Body, "token=") {
			verification = strings.TrimSpace(strings.SplitN(msg.Body, "token=", 2)[1])
		}
		return nil
	})
	if err := w.marketService.MailTick(w.ctx); err != nil {
		w.t.Fatal(err)
	}
	if verification == "" {
		w.t.Fatal("verification email missing")
	}
	if code, b := w.call("GET", "/verify-email?token="+verification, "", nil); code != http.StatusOK {
		w.t.Fatalf("verify email %d %s", code, b)
	}
	_, b := w.call("POST", "/v1/sessions", "", map[string]any{"email": "author@example.test", "password": "synthetic author password"})
	var tok struct{ Token string }
	json.Unmarshal(b, &tok)
	w.author = tok.Token
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, b = w.call("POST", "/v1/authors/me/keys", w.author, map[string]any{"public_key_pem": marketplace.PublicKeyPEM(pub)})
	var k service.KeyView
	json.Unmarshal(b, &k)
	w.call("POST", "/v1/authors/me/keys/"+k.KeyID+"/verify", w.author, map[string]any{"signature": marketplace.Sign(priv, marketplace.KeyProofMessage(k.KeyID, k.Challenge))})
	w.priv, w.keyID = priv, k.KeyID
}

func modulePackage(t *testing.T, id, version string) []byte {
	man := fmt.Sprintf(`id: %s
name: Module %s
version: %s
author: Synthetic Author
permissions:
  - scope: matters:read
    reason: Read matters.
  - scope: time:read
    reason: Read time.
network: []
container:
  image: example.test/module
  digest: sha256:%s
  port: 8080
`, id, id, version, strings.Repeat("a", 64))
	p, err := modulekit.Archive(map[string][]byte{modulekit.ManifestFile: []byte(man)})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (w *world) publish(id, version string) []byte {
	p := modulePackage(w.t, id, version)
	code, b := w.call("POST", "/v1/authors/me/packages", w.author, map[string]any{"package_base64": base64.StdEncoding.EncodeToString(p), "signature": marketplace.Sign(w.priv, p), "key_id": w.keyID})
	if code != http.StatusAccepted {
		w.t.Fatalf("publish %d %s", code, b)
	}
	var accepted struct {
		ListingID  string `json:"listing_id"`
		Version    string `json:"version"`
		ScanStatus string `json:"scan_status"`
	}
	if err := json.Unmarshal(b, &accepted); err != nil || accepted.ListingID != id || accepted.Version != version || accepted.ScanStatus != "pending" {
		w.t.Fatalf("pending upload: %s %v", b, err)
	}
	if err := w.marketService.ScanTick(w.ctx); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.marketService.Listing(id); err != nil {
		w.t.Fatalf("scanned listing: %v", err)
	}
	return p
}

func (w *world) count(q string, args ...any) int {
	w.t.Helper()
	var n int
	if err := w.db.QueryRowContext(w.ctx, q, args...).Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

func status(err error) int {
	var me *marketplace.Error
	if errors.As(err, &me) {
		return me.HTTPStatus()
	}
	var api *domain.APIError
	if errors.As(err, &api) {
		return api.HTTPStatus()
	}
	return 0
}

// TestPGFlagAndPullAlertInstalledFirms is AC-015 end to end: the real marketplace
// service, the core's client side on Postgres, and the module-alerts widget.
func TestPGFlagAndPullAlertInstalledFirms(t *testing.T) {
	w := newWorld(t)
	w.publish("matter-clock", "0.1.0")
	w.publish("other-module", "1.0.0")
	w.inst.m = []marketplace.InstalledModule{{ID: "matter-clock", Version: "0.1.0"}}

	// Browsing shows the PRD 10.2 listing; only admins may browse.
	ls, err := w.svc.Listings(w.ctx, w.admin, "matter")
	if err != nil || len(ls) != 1 || ls[0].Author != "Synthetic Author" || ls[0].SigningKey != w.keyID || ls[0].Notice != marketplace.Notice {
		t.Fatalf("browse %+v %v", ls, err)
	}
	if _, err := w.svc.Listings(w.ctx, w.staff, ""); status(err) != http.StatusForbidden {
		t.Fatalf("staff browse: %v", err)
	}

	// No flag yet: the check finds nothing.
	res, err := w.svc.Check(w.ctx)
	if err != nil || len(res.New) != 0 || res.Checked != 1 {
		t.Fatalf("first check %+v %v", res, err)
	}

	// The operator flags the module.
	note := "Reports that totals are wrong on closed matters."
	if code, b := w.call("POST", "/v1/operator/listings/matter-clock/flag", opToken, map[string]any{"note": note}); code != http.StatusOK {
		t.Fatalf("flag %d %s", code, b)
	}
	// The listing shows the warning, in the API and on the listing page.
	l, err := w.svc.Listing(w.ctx, w.admin, "matter-clock")
	if err != nil || !l.Flagged || l.FlagText() != "We've been alerted that this item has problems. "+note {
		t.Fatalf("flagged listing %+v %v", l, err)
	}
	_, page := w.call("GET", "/listings/matter-clock", "", nil)
	if !strings.Contains(string(page), "We&#39;ve been alerted that this item has problems. "+note) {
		t.Fatal("listing page lacks the flag warning")
	}

	// Installs stay possible, and the warning shows again at install.
	v, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.1.0")
	if err != nil || v.ModuleID != "matter-clock" || v.Version != "0.1.0" || v.Source != "marketplace" || v.Warning != l.FlagText() || v.Signer.KeyID != w.keyID {
		t.Fatalf("flagged install %+v %v", v, err)
	}
	if _, err := w.svc.FetchForInstall(w.ctx, w.staff, "matter-clock", "0.1.0"); status(err) != http.StatusForbidden {
		t.Fatalf("staff install: %v", err)
	}
	// Keep the signed package file the firm downloaded, for the local install below.
	_, raw := w.call("GET", "/v1/listings/matter-clock/versions/0.1.0/package", "", nil)

	// The installed firm's check delivers the alert: dashboard, notification, email.
	w.now = w.now.Add(time.Minute)
	res, err = w.svc.Check(w.ctx)
	if err != nil || len(res.New) != 1 {
		t.Fatalf("flag check %+v %v", res, err)
	}
	a := res.New[0]
	if a.Kind != "flag" || a.ModuleID != "matter-clock" || a.Note != note || a.Warning != "We've been alerted that this item has problems. "+note || a.InstalledVersion != "0.1.0" {
		t.Fatalf("alert %+v", a)
	}
	// In-app for both active admins; nothing for staff or the deactivated admin.
	for _, u := range []domain.User{w.adminA, w.adminB} {
		if n := w.count(`SELECT count(*) FROM notifications WHERE user_id = $1 AND kind = 'module_alert' AND link = '/admin?tab=modules' AND read_at = 0`, string(u.ID)); n != 1 {
			t.Fatalf("%s notifications: %d", u.Name, n)
		}
	}
	for _, u := range []domain.User{w.staffU, w.inactive} {
		if n := w.count(`SELECT count(*) FROM notifications WHERE user_id = $1`, string(u.ID)); n != 0 {
			t.Fatalf("%s got a notification", u.Name)
		}
	}
	// Email to every admin who keeps the default; admin B turned it off.
	var to, subject, body string
	if err := w.db.QueryRowContext(w.ctx, `SELECT to_address, subject, body FROM mail_outbox WHERE kind = 'module_alert' AND record_id = $1`, string(a.ID)).Scan(&to, &subject, &body); err != nil {
		t.Fatalf("one email: %v (%d rows)", err, w.count(`SELECT count(*) FROM mail_outbox`))
	}
	if to != "admin-a@example.test" || !strings.Contains(subject, "matter-clock") || !strings.Contains(body, "We've been alerted that this item has problems. "+note) || !strings.Contains(body, "Operator's note: "+note) || !strings.Contains(body, "Nothing has been switched off. You decide") {
		t.Fatalf("email %q %q %q", to, subject, body)
	}
	// The trust mail drain sends it like every other system mail.
	tr := trustDrain(t, w)
	sent := &sink{}
	if _, err := tr.DeliverMail(w.ctx, sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.to) != 1 || sent.to[0] != "admin-a@example.test" {
		t.Fatalf("delivered %v", sent.to)
	}
	// The alert is audited under System.
	if n := w.count(`SELECT count(*) FROM audit_log WHERE entity = 'module_alerts' AND entity_id = $1 AND source = 'system'`, string(a.ID)); n != 1 {
		t.Fatalf("audit rows %d", n)
	}

	// A second check, or the admin opening the modules screen, delivers nothing twice.
	w.now = w.now.Add(time.Hour)
	if res, err := w.svc.Check(w.ctx); err != nil || len(res.New) != 0 {
		t.Fatalf("repeat check %+v %v", res, err)
	}
	alerts, st, err := w.svc.OpenModulesScreen(w.ctx, w.admin2)
	if err != nil || len(alerts) != 1 || st.LastError != "" || st.SucceededAt.IsZero() {
		t.Fatalf("modules screen %+v %+v %v", alerts, st, err)
	}
	if n := w.count(`SELECT count(*) FROM notifications`); n != 2 {
		t.Fatalf("notifications after repeat: %d", n)
	}

	// The admin dashboard's module-alerts widget shows it; other roles get nothing.
	cat := dashboard.NewCatalog(map[string]dashboard.Source{"module-alerts": w.svc.WidgetSource()}, nil)
	wd, err := cat.Load(w.ctx, w.admin, "module-alerts", nil)
	if err != nil || len(wd.Rows) != 1 || wd.Rows[0].Subtitle != a.Warning || wd.Target.URL() != "/admin?tab=modules" || !strings.HasPrefix(wd.Rows[0].TargetPath, "/admin?tab=modules#alert-") {
		t.Fatalf("widget %+v %v", wd, err)
	}
	if _, err := cat.Load(w.ctx, w.staff, "module-alerts", nil); err == nil {
		t.Fatal("staff loaded the module alerts widget")
	}

	// Nothing was switched off: the installed module list was only read.
	if got, _ := w.inst.InstalledModules(w.ctx); len(got) != 1 || got[0].Version != "0.1.0" {
		t.Fatalf("installed modules changed: %+v", got)
	}

	// The operator pulls the module.
	if code, b := w.call("POST", "/v1/operator/listings/matter-clock/pull", opToken, map[string]any{"note": "Pulled at the author's request."}); code != http.StatusOK {
		t.Fatalf("pull %d %s", code, b)
	}
	// It disappears from search and can't be installed from the marketplace.
	if ls, err := w.svc.Listings(w.ctx, w.admin, "matter"); err != nil || len(ls) != 0 {
		t.Fatalf("pulled module in browse: %+v %v", ls, err)
	}
	if _, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.1.0"); status(err) != http.StatusGone {
		t.Fatalf("marketplace install of a pulled module: %v", err)
	}
	if _, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", ""); status(err) != http.StatusGone {
		t.Fatalf("marketplace install of a pulled module, latest: %v", err)
	}
	// Installed firms get a pull alert by dashboard and email.
	w.now = w.now.Add(time.Minute)
	res, err = w.svc.Check(w.ctx)
	if err != nil || len(res.New) != 1 || res.New[0].Kind != "pull" || !strings.Contains(res.New[0].Warning, "Pulled at the author's request.") {
		t.Fatalf("pull check %+v %v", res, err)
	}
	if n := w.count(`SELECT count(*) FROM mail_outbox WHERE kind = 'module_alert' AND record_id = $1 AND to_address = 'admin-a@example.test'`, string(res.New[0].ID)); n != 1 {
		t.Fatalf("pull email %d", n)
	}

	// It can still be installed from a local file, even with the marketplace gone.
	w.market.Close()
	lv, err := w.svc.VerifyLocalFile(w.ctx, w.admin, raw)
	if err != nil || lv.ModuleID != "matter-clock" || lv.Version != "0.1.0" || lv.Source != "local" || lv.Signer.KeyID != w.keyID {
		t.Fatalf("local install of a pulled module: %+v %v", lv, err)
	}
	// A tampered local file is still refused.
	var sp marketplace.SignedPackage
	json.Unmarshal(raw, &sp)
	pkg, _ := base64.StdEncoding.DecodeString(sp.PackageBase64)
	bad := append([]byte{}, pkg...)
	bad[len(bad)/2] ^= 1
	if _, err := w.svc.VerifyLocal(w.ctx, w.admin, bad, sp.Signature, sp.KeyID); status(err) != http.StatusUnprocessableEntity {
		t.Fatalf("tampered local file: %v", err)
	}
	if _, err := w.svc.VerifyLocal(w.ctx, w.staff, pkg, sp.Signature, sp.KeyID); status(err) != http.StatusForbidden {
		t.Fatalf("staff local install: %v", err)
	}
	// An unreachable marketplace is recorded, not hidden.
	w.now = w.now.Add(time.Minute)
	if _, err := w.svc.Check(w.ctx); err == nil {
		t.Fatal("check against a closed marketplace succeeded")
	}
	if st, _ := w.svc.Status(w.ctx, w.admin); st.LastError == "" {
		t.Fatal("check failure not recorded")
	}
}

// TestPGVersionFlagAndSchedule covers a flag on one version, the alert check schedule and
// the firm's own signing key.
func TestPGVersionFlagAndSchedule(t *testing.T) {
	w := newWorld(t)
	w.publish("matter-clock", "0.1.0")
	w.publish("matter-clock", "0.2.0")
	w.inst.m = []marketplace.InstalledModule{{ID: "matter-clock", Version: "0.2.0"}}

	// A flag on a version the firm doesn't run doesn't alert it.
	w.call("POST", "/v1/operator/listings/matter-clock/flag", opToken, map[string]any{"note": "old version only", "version": "0.1.0"})
	if res, err := w.svc.Check(w.ctx); err != nil || len(res.New) != 0 {
		t.Fatalf("other-version flag %+v %v", res, err)
	}
	// Installing that version from the marketplace shows its warning again.
	v, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.1.0")
	if err != nil || v.Warning != "We've been alerted that this item has problems. old version only" {
		t.Fatalf("version flag at install %+v %v", v, err)
	}
	if v, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.2.0"); err != nil || v.Warning != "" {
		t.Fatalf("unflagged version %+v %v", v, err)
	}
	// After the firm downgrades to the flagged version, the next check alerts it.
	w.inst.m = []marketplace.InstalledModule{{ID: "matter-clock", Version: "0.1.0"}}

	// Schedule: just checked, so not due until a day passes (default daily).
	if due, err := w.svc.Due(w.ctx); err != nil || due {
		t.Fatalf("due right after a check: %v %v", due, err)
	}
	w.now = w.now.Add(23 * time.Hour)
	if ran, _, _ := w.svc.RunDue(w.ctx); ran {
		t.Fatal("ran before the daily period")
	}
	w.set.set("modules.alert_check", "hourly")
	ran, res, err := w.svc.RunDue(w.ctx)
	if !ran || err != nil || len(res.New) != 1 || res.New[0].Version != "0.1.0" {
		t.Fatalf("hourly run %v %+v %v", ran, res, err)
	}
	w.set.set("modules.alert_check", "weekly")
	w.now = w.now.Add(25 * time.Hour)
	if due, _ := w.svc.Due(w.ctx); due {
		t.Fatal("weekly check due after a day")
	}
	// A failed check retries after the short retry period, not a week later.
	w.set.set("modules.marketplace_address", "http://marketplace.example.test")
	if _, err := w.svc.Check(w.ctx); err == nil {
		t.Fatal("check with a non-loopback http address")
	}
	if due, _ := w.svc.Due(w.ctx); due {
		t.Fatal("retry right away")
	}
	w.now = w.now.Add(16 * time.Minute)
	if due, _ := w.svc.Due(w.ctx); !due {
		t.Fatal("no retry after a failure")
	}
	w.set.set("modules.marketplace_address", w.market.URL)

	// A firm that patches a module signs its own build with a trusted local key.
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	patched := modulePackage(t, "matter-clock", "0.1.0-firm.1")
	sig := marketplace.Sign(priv, patched)
	if _, err := w.svc.VerifyLocal(w.ctx, w.admin, patched, sig, marketplace.KeyID(pub)); status(err) != http.StatusUnprocessableEntity {
		t.Fatalf("untrusted firm key: %v", err)
	}
	name, pemText := "Firm build key", marketplace.PublicKeyPEM(pub)
	if _, err := w.svc.CreateKey(w.ctx, w.staff, marketplace.KeyInput{Name: &name, PublicKeyPEM: &pemText}); status(err) != http.StatusForbidden {
		t.Fatalf("staff added a key: %v", err)
	}
	k, err := w.svc.CreateKey(w.ctx, w.admin, marketplace.KeyInput{Name: &name, PublicKeyPEM: &pemText})
	if err != nil || k.KeyID != marketplace.KeyID(pub) {
		t.Fatalf("create key %+v %v", k, err)
	}
	if _, err := w.svc.CreateKey(w.ctx, w.admin, marketplace.KeyInput{Name: &name, PublicKeyPEM: &pemText}); status(err) != http.StatusConflict {
		t.Fatalf("duplicate key: %v", err)
	}
	lv, err := w.svc.VerifyLocal(w.ctx, w.admin, patched, sig, k.KeyID)
	if err != nil || lv.Signer.Source != "local" || lv.Version != "0.1.0-firm.1" || lv.Warning != "" {
		t.Fatalf("firm-signed build %+v %v", lv, err)
	}
	if n := w.count(`SELECT count(*) FROM audit_log WHERE entity = 'trusted_signing_keys' AND entity_id = $1`, string(k.ID)); n != 2 {
		t.Fatalf("key audit rows %d", n)
	}
	renamed := "Firm key 2026"
	if k2, err := w.svc.UpdateKey(w.ctx, w.admin, k.ID, marketplace.KeyInput{Name: &renamed}); err != nil || k2.Name != renamed || k2.KeyID != k.KeyID {
		t.Fatalf("rename %+v %v", k2, err)
	}
	if err := w.svc.DeleteKey(w.ctx, w.admin, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.VerifyLocal(w.ctx, w.admin, patched, sig, k.KeyID); status(err) != http.StatusUnprocessableEntity {
		t.Fatalf("deleted key still trusted: %v", err)
	}
	if err := w.svc.DeleteKey(w.ctx, w.admin, k.ID); status(err) != http.StatusNotFound {
		t.Fatalf("delete twice: %v", err)
	}
}

// TestPGHTTPRoutes checks the core routes' access and shapes.
func TestPGHTTPRoutes(t *testing.T) {
	w := newWorld(t)
	w.publish("matter-clock", "0.1.0")
	w.inst.m = []marketplace.InstalledModule{{ID: "matter-clock", Version: "0.1.0"}}
	w.call("POST", "/v1/operator/listings/matter-clock/flag", opToken, map[string]any{"note": "route test"})
	who := w.admin
	h := &marketplace.Handler{Svc: w.svc, Principal: func(*http.Request) (domain.Principal, error) { return who, nil }}
	core := httptest.NewServer(h.Routes())
	defer core.Close()
	get := func(path string) (int, map[string]any) {
		res, err := http.Get(core.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		json.NewDecoder(res.Body).Decode(&out)
		return res.StatusCode, out
	}
	// Opening the modules screen (check=true) asks the marketplace and lists the alert.
	code, out := get("/api/v1/module-alerts?check=true")
	data, _ := out["data"].([]any)
	if code != http.StatusOK || len(data) != 1 {
		t.Fatalf("module alerts %d %v", code, out)
	}
	al := data[0].(map[string]any)
	if al["kind"] != "flag" || al["note"] != "route test" || al["warning"] != "We've been alerted that this item has problems. route test" {
		t.Fatalf("alert json %v", al)
	}
	if code, one := get("/api/v1/module-alerts/" + al["id"].(string)); code != http.StatusOK || one["module_id"] != "matter-clock" {
		t.Fatalf("one alert %d %v", code, one)
	}
	if code, _ := get("/api/v1/module-alerts/not-a-uuid"); code != http.StatusNotFound {
		t.Fatalf("bad alert id %d", code)
	}
	code, out = get("/api/v1/marketplace/listings?q=clock")
	data, _ = out["data"].([]any)
	if code != http.StatusOK || len(data) != 1 || data[0].(map[string]any)["flagged"] != true || data[0].(map[string]any)["notice"] != marketplace.Notice {
		t.Fatalf("listings %d %v", code, out)
	}
	if code, l := get("/api/v1/marketplace/listings/matter-clock"); code != http.StatusOK || l["flag_note"] != "route test" || l["signing_key"] != w.keyID {
		t.Fatalf("listing %d %v", code, l)
	}
	if code, _ := get("/api/v1/marketplace/listings?limit=999999"); code != http.StatusBadRequest {
		t.Fatalf("limit over the cap %d", code)
	}
	// A fresh install keeps the sentinel address; browsing answers with the contract code.
	w.set.set("modules.marketplace_address", "togavsu-marketplace")
	if code, p := get("/api/v1/marketplace/listings"); code != http.StatusServiceUnavailable || p["code"] != "marketplace_unconfigured" {
		t.Fatalf("unconfigured marketplace %d %v", code, p)
	}
	w.set.set("modules.marketplace_address", w.market.URL)
	// A browser write without the CSRF echo is refused; a bearer write is not.
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	body, _ := json.Marshal(map[string]any{"name": "k", "public_key_pem": marketplace.PublicKeyPEM(pub)})
	req, _ := http.NewRequest("POST", core.URL+"/api/v1/trusted-signing-keys", bytes.NewReader(body))
	req.Header.Set("Cookie", "togavsu_session=x")
	res, _ := http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("csrf %d", res.StatusCode)
	}
	req, _ = http.NewRequest("POST", core.URL+"/api/v1/trusted-signing-keys", bytes.NewReader(body))
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create key %d", res.StatusCode)
	}
	req, _ = http.NewRequest("POST", core.URL+"/api/v1/trusted-signing-keys", bytes.NewReader([]byte(`{"name":"x","public_key_pem":"nope"}`)))
	res, _ = http.DefaultClient.Do(req)
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad key %d", res.StatusCode)
	}
	if code, out := get("/api/v1/trusted-signing-keys"); code != http.StatusOK || len(out["data"].([]any)) != 2 || out["data"].([]any)[0].(map[string]any)["name"] != "Chariton Media (built in)" || out["data"].([]any)[1].(map[string]any)["key_id"] != marketplace.KeyID(pub) {
		t.Fatalf("keys %d %v", code, out)
	}
	// Every route is admin-only, in the service.
	who = w.staff
	for _, p := range []string{"/api/v1/module-alerts", "/api/v1/marketplace/listings", "/api/v1/marketplace/listings/matter-clock", "/api/v1/trusted-signing-keys"} {
		if code, _ := get(p); code != http.StatusForbidden {
			t.Fatalf("staff %s: %d", p, code)
		}
	}
	who = domain.Principal{UserID: w.staffU.ID, Roles: []domain.Role{domain.RoleClient}, Source: domain.SourceAPIToken}
	if code, _ := get("/api/v1/module-alerts"); code != http.StatusForbidden {
		t.Fatalf("client: %d", code)
	}
}

type sink struct{ to []string }

func (s *sink) Send(_ context.Context, to, _, _ string) error {
	s.to = append(s.to, to)
	return nil
}

// trustDrain is the trust service, whose DeliverMail drains the shared system mail outbox
// in the running core.
func trustDrain(t *testing.T, w *world) *trust.Service {
	t.Helper()
	au, err := audit.New(audit.NewPostgres(w.db), w.clock)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := settings.New(settings.NewMemory(), au)
	if err != nil {
		t.Fatal(err)
	}
	s, err := trust.New(trust.Deps{DB: w.db, Audit: au, Settings: reg, Practice: noPractice{}, Users: users{w.adminA, w.staffU, w.adminB}, Matters: noMatters{}})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

type noPractice struct{}

func (noPractice) Matter(context.Context, domain.ID) (domain.Matter, error) {
	return domain.Matter{}, domain.NotFound("matter")
}
func (noPractice) Contact(context.Context, domain.ID) (domain.Contact, error) {
	return domain.Contact{}, domain.NotFound("contact")
}
func (noPractice) Parties(domain.ID, domain.ID) []domain.MatterParty { return nil }
func (noPractice) Emails(domain.ID) []domain.ContactEmail            { return nil }

type noMatters struct{}

func (noMatters) View(context.Context, domain.Principal, domain.ID) (domain.MatterView, error) {
	return domain.MatterView{}, nil
}

// TestComposeMarketplaceHTTPTrust: plain http to togavsu-marketplace reaches the
// marketplace (via a test transport) but never stores or trusts marketplace keys; a
// package signed only by a marketplace key is refused until that key is a trusted local
// key. Loopback/https behavior stays on the existing tests that use httptest.NewServer.
func TestComposeMarketplaceHTTPTrust(t *testing.T) {
	w := newWorld(t)
	pkg := w.publish("matter-clock", "0.1.0")
	marketHost := strings.TrimPrefix(w.market.URL, "http://")
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				host = addr
			}
			if host == marketplace.ComposeMarketplaceHost {
				addr = marketHost
			}
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
	// Cache the marketplace keys over loopback first, so the switch below must clear them.
	if _, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.1.0"); err != nil {
		t.Fatalf("loopback install caches keys: %v", err)
	}
	if n := w.count(`SELECT count(*) FROM marketplace_signing_keys`); n == 0 {
		t.Fatal("loopback stored no marketplace keys")
	}
	const composeAddr = "http://togavsu-marketplace:8090"
	w.set.set("modules.marketplace_address", composeAddr)
	au, err := audit.New(audit.NewPostgres(w.db), w.clock)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := marketplace.New(marketplace.Deps{
		DB: w.db, Audit: au, Settings: w.set, Users: users{w.adminA, w.staffU, w.adminB, w.inactive},
		Installed: w.inst, Now: w.clock,
		Client: &marketplace.Client{
			Address: func(ctx context.Context) string { return composeAddr },
			HTTP:    &http.Client{Transport: transport},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Listings still come from the compose host.
	ls, err := svc.Listings(w.ctx, w.admin, "")
	if err != nil || len(ls) != 1 || ls[0].ID != "matter-clock" {
		t.Fatalf("browse over compose http %+v %v", ls, err)
	}
	// No marketplace key is stored or trusted.
	if _, err := svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.1.0"); status(err) != http.StatusUnprocessableEntity {
		t.Fatalf("marketplace-only signer over compose http: %v", err)
	}
	if n := w.count(`SELECT count(*) FROM marketplace_signing_keys`); n != 0 {
		t.Fatalf("compose http stored %d marketplace keys", n)
	}
	// The same package installs once its key is a trusted local key.
	name, pemText := "Author key", marketplace.PublicKeyPEM(w.priv.Public().(ed25519.PublicKey))
	if _, err := svc.CreateKey(w.ctx, w.admin, marketplace.KeyInput{Name: &name, PublicKeyPEM: &pemText}); err != nil {
		t.Fatal(err)
	}
	v, err := svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.1.0")
	if err != nil || v.Signer.Source != "local" || v.ModuleID != "matter-clock" {
		t.Fatalf("local-key install over compose http %+v %v", v, err)
	}
	_ = pkg
}

// TestCachedMarketplaceKeysSurviveUnsetAddress: an empty or placeholder Marketplace
// Address keeps the cached marketplace keys, so Install from a file still verifies a
// package signed by a marketplace-published key.
func TestCachedMarketplaceKeysSurviveUnsetAddress(t *testing.T) {
	w := newWorld(t)
	pkg := w.publish("matter-clock", "0.1.0")
	if _, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.1.0"); err != nil {
		t.Fatal(err)
	}
	for _, addr := range []string{"", "togavsu-marketplace"} {
		w.set.set("modules.marketplace_address", addr)
		v, err := w.svc.VerifyLocal(w.ctx, w.admin, pkg, marketplace.Sign(w.priv, pkg), w.keyID)
		if err != nil || v.Signer.Source != "marketplace" {
			t.Fatalf("address %q: file install with cached marketplace key %+v %v", addr, v, err)
		}
		if n := w.count(`SELECT count(*) FROM marketplace_signing_keys`); n == 0 {
			t.Fatalf("address %q cleared the cached marketplace keys", addr)
		}
	}
}

// TestPGCurrentVersionFlagStaysOnThatVersion: a flag on the current version warns at its
// install and not at an older version's (PRD 10.3).
func TestPGCurrentVersionFlagStaysOnThatVersion(t *testing.T) {
	w := newWorld(t)
	w.publish("matter-clock", "0.1.0")
	w.publish("matter-clock", "0.2.0")
	w.call("POST", "/v1/operator/listings/matter-clock/flag", opToken, map[string]any{"note": "current only", "version": "0.2.0"})
	if v, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.2.0"); err != nil || v.Warning != "We've been alerted that this item has problems. current only" {
		t.Fatalf("flagged current version %+v %v", v, err)
	}
	if v, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.1.0"); err != nil || v.Warning != "" {
		t.Fatalf("older version under a current-version flag %+v %v", v, err)
	}
	w.call("POST", "/v1/operator/listings/matter-clock/flag", opToken, map[string]any{"note": "whole listing"})
	if v, err := w.svc.FetchForInstall(w.ctx, w.admin, "matter-clock", "0.1.0"); err != nil || v.Warning != "We've been alerted that this item has problems. whole listing" {
		t.Fatalf("older version under a listing flag %+v %v", v, err)
	}
}
