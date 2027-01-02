// Package core composes the running product: Postgres, migrations, settings, the
// append-only audit ledger, identity, practice, billing, trust, calendar, files, the
// editor, Doc Tender, the shell and admin ui, the help center, the module runtime, the
// marketplace client side, the HTTP routes and /mcp.
// Access control stays in the services; this package only authenticates the caller
// and hands the principal to them.
package core

import (
	"context"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/billing"
	"github.com/CharitonMedia/togavsu/internal/calendar"
	"github.com/CharitonMedia/togavsu/internal/calsync"
	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/editor"
	"github.com/CharitonMedia/togavsu/internal/fieldkey"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/lawpay/adapters"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasuassist"
	"github.com/CharitonMedia/togavsu/internal/pasuconnect"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
	"github.com/CharitonMedia/togavsu/internal/practice"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/trust"
	"github.com/CharitonMedia/togavsu/web"
)

// Version is reported by /api/v1/health and MCP initialize.
var Version = "dev"

// Config is what bootstrap supplies. Nothing here is a tunable; tunables are settings.
type Config struct {
	// PasuTLSRoots is for trusted in-process wiring (nil uses system trust).
	PasuTLSRoots *x509.CertPool
	// PasuResolve and PasuDial let a test stand in for a provider whose address is fixed.
	PasuResolve func(context.Context, string) ([]net.IPAddr, error)
	PasuDial    func(context.Context, string, string) (net.Conn, error)
	PasuConnect PasuConnect
	// SetupLog receives setup credentials and refusals. Nil uses the core log.
	SetupLog      io.Writer
	LawPayGateway func(string, string) adapters.LawPay
	DatabaseURL   string
	Key           []byte
	Domain        string
	Now           func() time.Time
	// MailEvery is how often queued trust mail is sent. Zero is 30 seconds; a negative
	// value starts no delivery loop (tests call DeliverMail).
	MailEvery time.Duration
	// DataDir holds upload staging, editor run folders and the default local-disk
	// backend. Empty is DataDir (the core volume); tests give a temporary folder.
	DataDir string
	// HarnessConfine is the command that confines a sign-in program to its own folder;
	// cmd/core passes itself. Empty runs the programs directly.
	HarnessConfine []string
	// HarnessNetwork is the proxy and certificate settings a sign-in program needs.
	HarnessNetwork []string
	// HarnessPrograms replaces the pinned sign-in programs, for tests.
	HarnessPrograms map[string]string
	// SupervisorMailOutbox is the supervisor's mail-outbox.jsonl path (CORE-05).
	// Empty is SupervisorMailOutboxPath; tests point at a temp file. A missing file
	// is a no-op drain.
	SupervisorMailOutbox string
	// WordcraftCLI and EditorDist locate LawCraft's builds. Empty uses the image paths;
	// a missing binary or folder leaves those features answering that they are absent.
	DocumentConverter func(context.Context, []byte, string, string) ([]byte, error)
	WordcraftCLI      string
	EditorDist        string
	// NoBackground leaves the documents' workers (Doc Tender, drop folder, moves and
	// reminders) stopped, for tests that drive them step by step.
	NoBackground bool
	// ProviderURLs overrides AI provider endpoints, so tests run Doc Tender against a
	// synthetic model server on the providers' wire. Production leaves it nil.
	ProviderURLs map[string]string
	// DocTenderAdapters replaces outside services for in-process acceptance tests.
	// Production leaves it nil; the real queue, pipeline and file store still run.
	DocTenderAdapters func(*doctender.Deps)
	// SupervisorURL and SupervisorSecret reach the supervisor's local API, which runs
	// module containers and takes the backups an uninstall needs. Empty URL is
	// SupervisorURL (the Compose service).
	SupervisorURL    string
	SupervisorSecret string
	// RequireSealed makes Open refuse a database whose append-only tables are not sealed
	// to db.LedgerOwner (db.VerifySealed), before it migrates or serves anything. The
	// serving core (cmd/core) sets it; only core migrate, as the superuser, can seal.
	RequireSealed bool
	// BackupPassphraseFile is where the core writes the backup passphrase for the
	// supervisor. Empty is PassphraseFile when that file exists, else none.
	BackupPassphraseFile string
	// ModuleRuntime and ModuleBackups replace the supervisor for tests that run a module
	// in process. Production leaves them nil.
	ModuleRuntime modules.Runtime
	ModuleBackups modules.Backups
	// MarketplaceHTTP is the HTTP client for marketplace calls. Nil is the default
	// client; a test gives one that trusts its local https marketplace's certificate.
	MarketplaceHTTP *http.Client
	// HelpFiles overrides the files service behind help images and videos (tests).
	HelpFiles help.Files
	// CalendarProviders signs in to each outside calendar service by name
	// (calsync.ProviderGoogle, calsync.ProviderMicrosoft) for two-way calendar sync.
	// Nil uses the Google Calendar and Microsoft Graph clients at their own addresses;
	// tests give fakes.
	CalendarProviders map[string]calsync.Connector
}

// App is one running core.
type App struct {
	setupLog io.Writer
	setupKey []byte
	// installKey is the installation's key, before an adopted field key replaces it.
	installKey []byte
	Pool       *sql.DB
	Audit      *audit.Service
	Settings   *settings.Registry
	Identity   *identity.Service
	Users      interface {
		Get(context.Context, domain.ID) (domain.User, error)
	}
	Practice *practice.Service
	Store    *practice.Durable
	Trust    *trust.Service
	Billing  *billing.Service
	// Calendar, Files, Editor and DocTender are the phase 4 services (documents.go).
	Calendar      *calendar.Service
	PasuTasks     *pasutasks.Service
	PasuAssistant *pasuassist.Service
	pasuBots      *pasuBotRuntime
	moveIn        *moveIn
	// activeProjectRuns tracks in-process POST /runs handlers. A stored
	// running row whose id is absent here is stranded and can be settled.
	activeProjectRunsMu sync.Mutex
	activeProjectRuns   map[string]struct{}
	pasuModelCatalog    inference.Catalog
	pasuTLSRoots        *x509.CertPool
	pasuResolve         func(context.Context, string) ([]net.IPAddr, error)
	pasuDial            func(context.Context, string, string) (net.Conn, error)
	pasuCatalogChecks   sync.Map
	// harness runs the providers' own sign-in programs; aiProblems is what only the
	// administrator can fix, by connection.
	harness    *harness.Manager
	aiProblems sync.Map
	// connect keeps the outside services that Pasu may use, and uses them.
	connect *pasuconnect.Service
	// meetingWork holds the meetings that are being worked on now.
	meetingWork sync.Map
	// CalSync is two-way calendar sync with Google and Microsoft 365 (batch 3 PRD 6).
	CalSync   *calsync.Engine
	Files     *files.Service
	Editor    *editor.Service
	DocTender *doctender.Service
	// UI is the shell, home screen, admin page and help center (ui.go); Modules and
	// Market are the module runtime and the marketplace client side (extensions.go).
	UI      *UI
	Modules *modules.Service
	Market  *marketplace.Service
	sysMail *systemMailer
	// recoveryMail is the last password-reset mail outcome for administrators.
	recoveryMail *recoveryMailStatus
	// recoveryWG tracks password-reset work that continues after the public response.
	recoveryWG sync.WaitGroup
	// recoveryCtx is canceled at the start of Close so a stalled reset send cannot
	// hold shutdown for the SMTP timeout.
	recoveryCtx    context.Context
	recoveryCancel context.CancelFunc
	// supervisorMailOutbox is Config.SupervisorMailOutbox (resolved), drained by DeliverMail.
	supervisorMailOutbox string

	// providerURLs is Config.ProviderURLs, for the AI tab's Provider check.
	providerURLs map[string]string

	ext     *extensions
	backups *backups
	handler http.Handler
	tools   []tool
	// modTools caches each enabled module's MCP tools, read from its openapi.json.
	modTools moduleToolCache
	practice http.Handler
	// domains are the service muxes behind the core routes, first match wins: trust and
	// billing own their reports ahead of practice's mirrored ones.
	domains []*http.ServeMux
	// uiMuxes are the ui's help and dashboard routes, for MCP's mounted check.
	uiMuxes []*http.ServeMux
	mux     *http.ServeMux
	ready   atomic.Bool
	mailMu  sync.Mutex
	// adoptMu is held for the whole of one intake hand-over (adoptIntake).
	adoptMu sync.Mutex
	// planDraftMu guards planDrafts. Customize returns only the opaque id. A draft is
	// updated when navigation comes back to its id, and a different visit does not replace it.
	planDraftMu sync.Mutex
	planDrafts  map[string]planDraft
	// dueSoon guards the daily invoices.due_soon pass.
	dueSoon dueSoon
	// planPoll paces the payment plan check on the minute tick.
	planPoll planPoll
	// portalPlanCheck guards plan portal links (SetPortalPlanCheck).
	portalPlanCheck func(ctx context.Context, p domain.Principal, plan domain.ID) error
	stopMail        context.CancelFunc

	// CORE-30: per-operation service-call rate counters (modules.service_call_limit.*).
	svcHitMu          sync.Mutex
	svcHits           map[string][]time.Time
	mailDone          chan struct{}
	docs              *documents
	stopAuditRecovery context.CancelFunc
	auditRecoveryDone chan struct{}
	stopDocs          context.CancelFunc
	docsDone          chan struct{}
	hold              *restoreHold
	// bgMu orders starting the background workers against Close; bgClosed is set
	// by Close so a hold released during shutdown starts nothing.
	bgMu     sync.Mutex
	bgClosed bool

	// revokeDevicesForUser, when set, overrides Modules.RevokeDevicesForUser in
	// revokeUserDevices (tests inject a failure to assert the error reaches the client).
	revokeDevicesForUser func(context.Context, domain.Principal, domain.ID, string) error

	// now is the core's clock (Config.Now), for CORE-44 share link expiry.
	now func() time.Time
	// logZone is the firm's time zone as last read (keepLogZone).
	logZone atomic.Pointer[time.Location]
	// domainName is the firm's public host (Config.Domain), for absolute share links.
	domainName string
}

// Migrate applies every embedded core migration to dsn in schema core.
func Migrate(ctx context.Context, dsn string) error {
	_, err := MigrateCount(ctx, dsn)
	return err
}

// MigrateCount is Migrate that reports how many migrations it applied (`core migrate`).
func MigrateCount(ctx context.Context, dsn string) (int, error) {
	plain, err := db.OpenPostgres(dsn, "")
	if err != nil {
		return 0, err
	}
	defer plain.Close()
	ms, err := migrations()
	if err != nil {
		return 0, err
	}
	return db.ApplyCount(ctx, plain, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms})
}

// ErrNoAdminDatabaseURL is returned by MigrateSealed when it has no superuser URL: the
// migrations would run and leave the append-only tables unsealed.
var ErrNoAdminDatabaseURL = errors.New("core: migrate needs the superuser database url (TOGAVSU_ADMIN_DATABASE_URL) to seal the append-only tables")

// MigrateSealed is "core migrate": it applies the core migrations as the application
// role behind dsn and leaves the append-only tables owned by db.LedgerOwner. adminDSN is
// a superuser on the same server; its database name is replaced with dsn's. The
// migrations run on a superuser session switched to the application role
// (db.ApplySealed), and a migration that names an append-only table gets it for its
// own transaction only, so no other session ever sees an unsealed ledger, even while
// the old core serves during an update or when a migration fails or the process dies.
// Each migration runs in its own transaction, so a failure keeps the ones before it,
// and the returned versions name exactly those. It then runs the seal again, which also repairs a
// database an older core migrate left unsealed. ran reports whether a migration was
// applied. An empty adminDSN fails before anything runs, and the run fails unless
// db.VerifySealed then passes on the application role's own connection.
func MigrateSealed(ctx context.Context, dsn, adminDSN string) (ran bool, err error) {
	applied, err := MigrateSealedVersions(ctx, dsn, adminDSN)
	return len(applied) > 0, err
}

// MigrateSealedVersions is MigrateSealed that returns the versions it applied, so a
// failed update can undo exactly those (RevertSealed).
func MigrateSealedVersions(ctx context.Context, dsn, adminDSN string) ([]int, error) {
	applied, _, err := MigrateSealedReport(ctx, dsn, adminDSN)
	return applied, err
}

// MigrateSealedReport is MigrateSealedVersions that also reports whether the run gave
// a moved migration its new number in the ledger. Undoing the applied versions
// doesn't put that back, so a failed update restores its backup instead.
func MigrateSealedReport(ctx context.Context, dsn, adminDSN string) (applied []int, renumbered bool, err error) {
	err = withSealedAdmin(ctx, dsn, adminDSN, func(admin, plain *sql.DB, app string, ms []db.Migration) error {
		var merr error
		spec := db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms, Renumbered: func() { renumbered = true }}
		applied, merr = db.ApplySealedVersions(ctx, admin, app, spec)
		if errors.Is(merr, db.ErrNotSuperuser) {
			applied = nil
			return merr
		}
		return resealAndVerify(ctx, admin, plain, app, merr, "migrate")
	})
	return applied, renumbered, err
}

// RevertSealed is "core migrate-down": it undoes the given core migration versions with
// their down sections, newest first, in one transaction, as the application role with
// the same ledger handoff MigrateSealed uses. Rows written after those migrations ran
// stay. It returns db.ErrNotReversible, having changed nothing, when any of them has no
// down section or isn't one of this release's migrations. committed, when set, runs
// the moment the undo has committed, before the ledgers are sealed and checked, so
// a later error can't make a finished undo look like a failed one.
func RevertSealed(ctx context.Context, dsn, adminDSN string, versions []int, committed func()) error {
	return withSealedAdmin(ctx, dsn, adminDSN, func(admin, plain *sql.DB, app string, ms []db.Migration) error {
		rerr := db.RevertSealed(ctx, admin, app, db.ApplySpec{Owner: db.CoreOwner, Schema: "core", Dialect: "postgres", Migrations: ms}, versions)
		if rerr == nil && committed != nil {
			committed()
		}
		if errors.Is(rerr, db.ErrNotSuperuser) || errors.Is(rerr, db.ErrNotReversible) {
			return rerr
		}
		// The undo may have dropped an append-only table its migration created, so
		// only the ones still there are checked.
		return resealAndVerifyWith(ctx, admin, plain, app, rerr, "migrate-down", db.VerifySealedPresent)
	})
}

// withSealedAdmin opens the application-role pool behind dsn and a superuser pool on
// the same database, and hands run both with the application role's name and this
// release's core migrations.
func withSealedAdmin(ctx context.Context, dsn, adminDSN string, run func(admin, plain *sql.DB, app string, ms []db.Migration) error) error {
	if strings.TrimSpace(adminDSN) == "" {
		return ErrNoAdminDatabaseURL
	}
	plain, err := db.OpenPostgres(dsn, "")
	if err != nil {
		return err
	}
	defer plain.Close()
	var app string
	if err := plain.QueryRowContext(ctx, `SELECT current_user`).Scan(&app); err != nil {
		return err
	}
	target, err := url.Parse(dsn)
	if err != nil {
		return errors.New("core: database url does not parse")
	}
	au, err := url.Parse(adminDSN)
	if err != nil {
		return errors.New("core: admin database url does not parse")
	}
	au.Path = target.Path
	admin, err := db.OpenPostgres(au.String(), "")
	if err != nil {
		return err
	}
	defer admin.Close()
	ms, err := migrations()
	if err != nil {
		return err
	}
	return run(admin, plain, app, ms)
}

// resealAndVerify runs the seal again after a migrate or revert, whatever its outcome
// (runErr), and checks it from the application role's own connection when it worked.
func resealAndVerify(ctx context.Context, admin, plain *sql.DB, app string, runErr error, what string) error {
	return resealAndVerifyWith(ctx, admin, plain, app, runErr, what, db.VerifySealed)
}

func resealAndVerifyWith(ctx context.Context, admin, plain *sql.DB, app string, runErr error, what string, verify func(context.Context, interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error) error {
	if serr := db.SealLedgers(ctx, admin, app); serr != nil {
		return errors.Join(runErr, fmt.Errorf("core: seal ledgers: %w", serr))
	}
	if runErr != nil {
		return runErr
	}
	if verr := verify(ctx, plain); verr != nil {
		return fmt.Errorf("core: after %s: %w", what, verr)
	}
	return nil
}

// Open migrates, seeds reference rows, and wires every service on one pool.
func Open(ctx context.Context, cfg Config) (*App, error) {
	if len(cfg.Key) != 32 {
		return nil, errors.New("core: encryption key must be 32 bytes")
	}
	if cfg.RequireSealed {
		if err := requireSealed(ctx, cfg.DatabaseURL); err != nil {
			return nil, err
		}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	if err := Migrate(ctx, cfg.DatabaseURL); err != nil {
		return nil, fmt.Errorf("core: migrate: %w", err)
	}
	pool, err := db.OpenPostgres(cfg.DatabaseURL, "core")
	if err != nil {
		return nil, err
	}
	pool.SetMaxIdleConns(domain.DatabaseIdleConns)
	pool.SetConnMaxIdleTime(domain.DatabaseIdleTime)
	fail := func(err error) (*App, error) {
		_ = pool.Close()
		return nil, err
	}
	if err := pool.PingContext(ctx); err != nil {
		return fail(fmt.Errorf("core: database: %w", err))
	}
	// A bring-back from a backup (the supervisor's carry-over) may still be writing: a
	// transaction it prepared or a session it writes in is there. Startup waits until
	// neither is, before it loads practice records and rebuilds trust balances with
	// their below-zero check (openFinance), so those include every row it wrote.
	if err := waitForCarryover(ctx, pool, cfg); err != nil {
		return fail(fmt.Errorf("core: wait for a bring-back: %w", err))
	}
	// A firm restored from another computer keeps its own field key, sealed in the
	// database with this installation's key. Every seal below uses that key.
	// The installation's own key outlives a database restored from elsewhere, so
	// what must survive a restore is sealed with it.
	installKey := append([]byte(nil), cfg.Key...)
	key, err := fieldkey.Resolve(ctx, pool, cfg.Key)
	if err != nil {
		return fail(fmt.Errorf("core: field key: %w", err))
	}
	cfg.Key = key
	if err := audit.InstallPrivileges(ctx, pool); err != nil {
		return fail(fmt.Errorf("core: audit privileges: %w", err))
	}
	if err := db.ApplyReference(ctx, pool, "postgres"); err != nil {
		return fail(fmt.Errorf("core: reference seed: %w", err))
	}
	aud, err := audit.New(audit.NewPostgres(pool), now)
	if err != nil {
		return fail(err)
	}
	// Secret settings (provider keys, the SMTP password, the backup passphrase) are
	// sealed with AES-256-GCM under the installer key (PRD 6 security). A value stored
	// before sealing reads as it was and is sealed on its next change.
	secret := map[string]bool{}
	for _, d := range settings.Definitions() {
		secret[d.Key] = d.Secret
	}
	sealed, err := settings.NewSealingStore(db.SettingsStore{DB: pool, Dialect: "postgres"}, cfg.Key, func(k string) bool { return secret[k] })
	if err != nil {
		return fail(err)
	}
	reg, err := settings.NewWithClock(sealed, aud, now)
	if err != nil {
		return fail(err)
	}
	if err := ensureWebhookToken(ctx, sealed, reg); err != nil {
		return fail(fmt.Errorf("core: LawPay webhook address: %w", err))
	}
	sysMail := &systemMailer{Settings: reg, Now: now}
	recoveryMail := &recoveryMailStatus{}
	pg := identity.NewPG(pool)
	ids, err := identity.New(identity.Deps{
		Users: pg.Users(), Sessions: pg.Sessions(), Passwords: pg.Passwords(),
		TOTP: pg.TOTP(), Recovery: pg.Recovery(), Tokens: pg.Tokens(),
		Audit: aud, Settings: reg, Key: cfg.Key, Now: now, Mail: resetMailer{mail: sysMail, note: recoveryMail, setting: reg.Get, domain: cfg.Domain},
	})
	if err != nil {
		return fail(err)
	}
	users := pg.Users()
	store, err := practice.OpenDurable(ctx, pool, users.Get)
	if err != nil {
		return fail(fmt.Errorf("core: practice load: %w", err))
	}
	recoveryCtx, recoveryCancel := context.WithCancel(context.Background())
	app := &App{setupKey: append([]byte(nil), cfg.Key...), installKey: installKey, now: now, domainName: cfg.Domain,
		Pool: pool, Audit: aud, Settings: reg, Identity: ids, Users: users, pasuTLSRoots: cfg.PasuTLSRoots, pasuResolve: cfg.PasuResolve, pasuDial: cfg.PasuDial,
		pasuBots: newPasuBotRuntime(), recoveryMail: recoveryMail,
		recoveryCtx: recoveryCtx, recoveryCancel: recoveryCancel,
		Practice: practice.NewWithKey(store, reg, cfg.Key), Store: store,
	}
	app.connect = app.openPasuConnect(cfg)
	reg.OnChange = func(ctx context.Context, c settings.Change) {
		if c.Key == settingTimeZone {
			app.keepLogZone(ctx)
			if app.Trust != nil {
				if err := app.Trust.RefreshBalanceZone(ctx); err != nil {
					// The setting has committed. The next live read retries.
					log.Printf("core: refresh trust after time zone change: %v", err)
				}
			}
		}
		app.onSettingChanged(ctx, c.Key)
	}
	app.keepLogZone(ctx)
	if err := app.startSetupCode(ctx, cfg.SetupLog); err != nil {
		return fail(err)
	}
	app.sysMail = sysMail
	sysMail.admins = func(ctx context.Context) ([]string, error) {
		admins, err := usersWithRole(ctx, pool, domain.RoleAdmin)
		var to []string
		for _, u := range admins {
			if u.Email != "" {
				to = append(to, u.Email)
			}
		}
		return to, err
	}
	app.supervisorMailOutbox = cfg.SupervisorMailOutbox
	if app.supervisorMailOutbox == "" {
		app.supervisorMailOutbox = SupervisorMailOutboxPath
	}
	sub, err := fs.Sub(web.Practice, "templates/practice")
	if err != nil {
		return fail(err)
	}
	ph, err := practice.NewHandlerFS(app.Practice, sub, app.principal)
	if err != nil {
		return fail(err)
	}
	app.practice = ph.Routes()
	dataDir, cli, dist := cfg.DataDir, cfg.WordcraftCLI, cfg.EditorDist
	if dataDir == "" {
		dataDir = DataDir
	}
	app.harness = &harness.Manager{Dir: filepath.Join(dataDir, "harness"), Vault: harnessVault{app}, Confine: cfg.HarnessConfine, Network: cfg.HarnessNetwork, Programs: cfg.HarnessPrograms, Log: slog.Default(), Now: now}
	if len(cfg.HarnessConfine) > none {
		if err := harness.ConfineSupported(); err != nil {
			log.Printf("core: this kernel can't confine the AI sign-in programs to their own folder (%v); they still run without tools", err)
		}
	}
	if err := app.harness.Tidy(); err != nil {
		return fail(err)
	}
	docs, err := openFiles(ctx, pool, aud, reg, store, app.Practice.Policy.Matters, cfg.Key, dataDir, now, sysMail)
	if err != nil {
		return fail(err)
	}
	app.docs = docs
	fin, err := openFinance(ctx, pool, aud, reg, store, users, app.Practice.Policy.Matters, docs.Files, app.Practice, app.principal, app.scopes, now, sysMail)
	if err != nil {
		return fail(err)
	}
	app.Trust, app.Billing = fin.Trust, fin.Billing
	// The billing and trust screens draw practice's matter pickers.
	fin.bill.Matters, fin.trustPages.Matters = app.Practice, app.Practice
	app.Practice.SetPaymentReadable(app.moneyEventReadable)
	// Autopay audit rows carry their matter, so the matter's audit log lists them.
	app.Practice.SetAuditMatter(app.Billing.AutopayAuditMatter)
	// CORE-05: absolute links and delivery through the system mail router.
	app.Trust.FirmDomain = cfg.Domain
	app.Billing.PortalLink = app.invoicePortalLink
	app.Trust.MailSender = sysMail.AsSender()
	if cli == "" {
		cli = WordcraftCLI
	}
	if dist == "" {
		if _, err := os.Stat(EditorDist); err == nil {
			dist = EditorDist
		}
	}
	host, _ := os.Hostname()
	if err := openDocuments(ctx, docs, pool, aud, reg, store, app.Practice, users, cfg.Domain,
		documentsConfig{DocTenderAdapters: cfg.DocTenderAdapters, DocumentConverter: cfg.DocumentConverter, DataDir: dataDir, WordcraftCLI: cli, EditorDist: dist, ProviderURLs: cfg.ProviderURLs, Connections: aiConnections{app}, Worker: "core-" + host,
			CalendarProviders: cfg.CalendarProviders},
		app.principal, now); err != nil {
		return fail(err)
	}
	app.Calendar, app.Files, app.Editor, app.DocTender = docs.Calendar, docs.Files, docs.Editor, docs.DocTender
	// A reactivated user's old iCal feed links stay off, with their old sessions and tokens.
	app.Identity.AlsoEndAccess(app.Calendar.RevokeUserFeeds)
	app.openPasuTasks()
	app.openPasuAssistant()
	app.Trust.NoticeWanted = noticeWants(pool, reg)
	app.Trust.PasuNoticesVisible = app.pasuNoticesVisible
	app.Trust.NoticeMatterViews = app.noticeMatterViews
	app.Trust.NoticeRecipientRoles = app.noticeRecipientRoles
	fin.trustPages.ReadAllIdem = app.pasuNotificationReadAllIdem
	app.Trust.PasuNoticeDeletionRecord = pasuNoticeDeletionRecord
	ph.SetSource(app.DocTender.ContactSource())
	app.CalSync = docs.CalSync
	docs.calSyncH.Idem = app.calSyncIdem
	docs.editorH.Idem = app.editorIdem
	docs.filesH.Idem = fileIdem{app}
	// First match wins: trust and billing own their reports ahead of practice's mirrored
	// ones, the editor's pages go before files', and practice answers the rest.
	handlers := []http.Handler{fin.trustH, fin.billH}
	handlers = append(handlers, docs.handlers...)
	for _, h := range append(handlers, app.practice) {
		mux, ok := h.(*http.ServeMux)
		if !ok {
			return fail(errors.New("core: a service handler is not a ServeMux"))
		}
		app.domains = append(app.domains, mux)
	}
	// The module runtime and the marketplace serve beside the other domains, ahead of
	// practice, which answers the rest.
	ext, err := app.openMarketplace(now, cfg.MarketplaceHTTP)
	if err != nil {
		return fail(err)
	}
	app.ext, app.Market = ext, ext.Market
	// A module's own token writes files only while the module is installed and enabled
	// (PRD 8.19, 9.3); the files service asks the module runtime, which is opened after
	// the ui, so until then every module principal is refused.
	docs.Files.SetModuleCheck(app.moduleEnabled)
	docs.Files.SetFeeSignatureFile(app.Billing.IsSignatureFile)
	docs.Files.SetPasuFileAccess(app.pasuChatFileAccess)
	app.Practice.SetModuleCheck(app.moduleEnabled)
	app.Practice.SetFileEventCheck(app.pasuChatEventAllows)
	if app.tools, err = loadTools(api.MCPTools); err != nil {
		return fail(err)
	}
	app.providerURLs = cfg.ProviderURLs
	app.backups = newBackups(app, cfg, dataDir, now)
	if app.moveIn, err = newMoveIn(app, cfg, dataDir, installKey); err != nil {
		return fail(err)
	}
	app.routes()
	files := cfg.HelpFiles
	if files == nil {
		files = FileVersions{Svc: docs.Files}
	}
	ui, err := MountUI(ctx, app, UIOptions{Now: now, Files: files, DocTender: docs.DocTender,
		Sources: map[string]dashboard.Source{"module-alerts": ext.Market.WidgetSource()}})
	if err != nil {
		return fail(err)
	}
	app.UI = ui
	if err := wirePasuPage(ui); err != nil {
		return fail(err)
	}
	if err := ext.openModules(app, cfg, ui, now); err != nil {
		return fail(err)
	}
	app.Modules = ext.Modules
	ui.WireStaffBanners(ext.Modules)
	docs.Files.SetMailFilingCheck(app.optionalMailFilingFromContext)
	app.Practice.SetMailFilingCheck(app.requireMailFilingFromContext)
	ext.Modules.SetMailMatchingCheck(app.verifyMailMatchingGrant)
	if app.sysMail != nil {
		app.sysMail.Modules = ext.Modules
	}
	// CORE-03: createNotification kind checks, preference grid groups, and email wants.
	if ext.Modules != nil && app.Trust != nil {
		mods := ext.Modules
		app.Trust.DeclaredKind = mods.DeclaresNotificationKind
		if ui.Dashboard != nil {
			ui.Dashboard.SetModuleNotifyKinds(func(ctx context.Context) ([]dashboard.ModuleNotifyGroup, error) {
				groups, err := mods.NotificationKindGroups(ctx)
				if err != nil {
					return nil, err
				}
				out := make([]dashboard.ModuleNotifyGroup, 0, len(groups))
				for _, g := range groups {
					row := dashboard.ModuleNotifyGroup{ModuleID: g.ModuleID, ModuleName: g.ModuleName}
					for _, k := range g.Kinds {
						row.Kinds = append(row.Kinds, dashboard.ModuleNotifyKind{
							Kind: k.Kind, Label: k.Label, DefaultInApp: k.DefaultInApp, DefaultEmail: k.DefaultEmail,
						})
					}
					out = append(out, row)
				}
				return out, nil
			})
			dash := ui.Dashboard
			app.Trust.EmailWanted = func(ctx context.Context, user domain.ID, kind string) (bool, error) {
				return dash.Wants(ctx, user, kind, "email")
			}
		}
	}
	// Payment processor grants go out through the module runtime (initiateProcessorPayment).
	if ext.Modules != nil {
		app.Billing.SetProcessors(ext.Modules)
	}
	app.openLawPay(cfg.LawPayGateway, cfg.Key)
	app.openPlans()
	app.Practice.SetTrustRefresh(app.Trust.RefreshBalances, app.Trust.RefreshMatterBalances)
	app.Practice.SetEvergreenStore(app.Trust)
	app.Practice.SetMatterTime(func(ctx context.Context, p domain.Principal, matter domain.ID) (string, int, error) {
		minutes, entries, err := app.Billing.MatterTime(ctx, p, matter)
		return billing.Hours(minutes), entries, err
	})
	app.Practice.SetPartyHolds(func(ctx context.Context, matter, contact domain.ID) ([]string, error) {
		trust, err := app.Trust.PartyHolds(ctx, matter, contact)
		if err != nil {
			return nil, err
		}
		billing, err := app.Billing.PartyHolds(ctx, matter, contact)
		return append(trust, billing...), err
	}, app.Billing.HoldMoney)
	ph.Panels = app.matterPanels
	ph.PhoneItems = app.contactPhoneRows
	// The matter page keeps each user's arrangement and named setups in the dashboard's
	// layout store (internal/pagelayout), and shows other areas' rows read as the viewer.
	ph.Extras, ph.Staff = app.matterExtras, app.matterStaff
	if ui.Dashboard != nil && ui.dashH != nil {
		if err := ui.Dashboard.RegisterPage(practice.MatterLayout()); err != nil {
			return fail(err)
		}
		ph.Layouts = ui.dashH
		if err := wireContactLayouts(ui); err != nil {
			return fail(err)
		}
		if err := wireCalendarLayouts(ui, docs.calH); err != nil {
			return fail(err)
		}
		if err := wireCalendarMoreLayouts(ui, docs.courtH, docs.calSyncH); err != nil {
			return fail(err)
		}
		// The trust screens keep setups the same way (pagelayout.TrustPages).
		for _, pg := range pagelayout.TrustPages() {
			if err := ui.Dashboard.RegisterPage(pg); err != nil {
				return fail(err)
			}
		}
		fin.trustPages.Layouts = ui.dashH
	}
	if err := wireBillingLayouts(ui, fin); err != nil {
		return fail(err)
	}
	if err := wirePracticeLayouts(ui); err != nil {
		return fail(err)
	}
	if err := docs.wireLayouts(ui); err != nil {
		return fail(err)
	}
	if err := docs.wireDocTenderLayouts(ui); err != nil {
		return fail(err)
	}
	if err := wireScreenLayouts(ui); err != nil {
		return fail(err)
	}
	ph.Relink = ModuleRelinker(ext.Modules.Schemas(), pool)
	app.Files.PurgeHolders = func(ctx context.Context, id domain.ID) ([]string, error) {
		return ext.Modules.Schemas().Holders(ctx, "files", id)
	}
	app.Billing.SetTimeHolders(func(ctx context.Context, id domain.ID) ([]string, error) {
		return ext.Modules.Schemas().Holders(ctx, "time_entries", id)
	})
	app.Calendar.DeadlineHolders = func(ctx context.Context, id domain.ID) ([]string, error) {
		ids, err := ext.Modules.Schemas().Holders(ctx, "deadlines", id)
		if err != nil || len(ids) == 0 {
			return nil, err
		}
		names, err := ext.Modules.Names(ctx)
		if err != nil {
			return nil, err
		}
		for i, id := range ids {
			if names[id] != "" {
				ids[i] = names[id]
			}
		}
		return ids, nil
	}
	modMux, ok := ext.modH.Routes().(*http.ServeMux)
	if !ok {
		return fail(errors.New("core: the module handler is not a ServeMux"))
	}
	contractMux, ok := ext.modH.ContractRoutes().(*http.ServeMux)
	if !ok {
		return fail(errors.New("core: the module contract handler is not a ServeMux"))
	}
	mkMux, ok := (&marketplace.Handler{Svc: ext.Market, Principal: app.principal}).Routes().(*http.ServeMux)
	if !ok {
		return fail(errors.New("core: the marketplace handler is not a ServeMux"))
	}
	last := len(app.domains) - 1
	// contractMux ahead of modMux so CORE-31 paths win without ServeMux pattern conflicts.
	app.domains = append(app.domains[:last:last], contractMux, modMux, mkMux, app.domains[last])
	app.uiMuxes = []*http.ServeMux{ui.helpMux, ui.dash}
	// Each request reads a setting or an identity user once however many rows ask
	// (AC-017); the memo ends with the request, so changes apply from the next one.
	inner := ui.Handler()
	app.handler = app.holdGate(app.mergeGate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if app.localTestInstall(w, r) {
			return
		}
		r = memoCaller(app.passiveMCP(r))
		inner.ServeHTTP(w, r.WithContext(practice.WithRequestMemo(r.Context())))
	})))
	app.handler = saveNavigation(app.answerOwner, app.demoSurface(app.handler))
	app.recoverPasuInterruptedInference(ctx)
	if err := ext.start(ctx); err != nil {
		return fail(err)
	}
	// Background work writes to the database, so it starts only once no restore
	// hold keeps users out (restorehold.go): a write made before the restore's
	// file bytes are back would be lost if those bytes then failed and the
	// database were rolled back.
	app.hold = newRestoreHold(app.backups)
	app.hold.watch(time.Second, func() {
		app.startBackground(func() {
			// A restore swapped the database for a backup's: the restore audit rows
			// written after that backup go back in before anything else runs.
			initial, cancelInitial := context.WithTimeout(context.Background(), domain.RestoreAuditStartupLimit)
			n, err := app.backups.recoverRestoreAudit(initial)
			cancelInitial()
			if err != nil {
				log.Printf("core: retrying incomplete restore audit recovery: %v", err)
				retryCtx, stop := context.WithCancel(context.Background())
				app.stopAuditRecovery, app.auditRecoveryDone = stop, make(chan struct{})
				go func() {
					defer close(app.auditRecoveryDone)
					app.backups.retryRestoreAudit(retryCtx, 5*time.Second)
				}()
			} else if n > 0 {
				log.Printf("core: put back %d restore audit rows a restore dropped", n)
			}
			// Module events are pumped and their webhooks sent every five seconds.
			if !cfg.NoBackground {
				ext.run(5 * time.Second)
				docCtx, stop := context.WithCancel(context.Background())
				app.stopDocs, app.docsDone = stop, make(chan struct{})
				go func() {
					defer close(app.docsDone)
					app.runDocuments(docCtx, 10*time.Second, time.Minute, time.Hour)
				}()
			}
			if cfg.MailEvery >= 0 {
				every := cfg.MailEvery
				if every == 0 {
					every = 30 * time.Second
				}
				mailCtx, stop := context.WithCancel(context.Background())
				app.stopMail, app.mailDone = stop, make(chan struct{})
				go func() {
					defer close(app.mailDone)
					app.deliverTrustMail(mailCtx, every)
				}()
			}
		})
	})
	return app, nil
}

// Close stops mail delivery and releases the pool. Cancelling the worker's context
// closes any SMTP connection it has open (internal/smtpsend), so a stalled server cannot
// hold shutdown or an update.
// StopRestores drops a restore waiting on its countdown and refuses new ones, without
// waiting. The core calls it as shutdown begins, before the HTTP server drains, so a
// countdown that runs out while a request finishes never starts a restore.
func (a *App) StopRestores() {
	if a.backups != nil {
		a.backups.sched.disarm()
	}
}

// WaitRestores waits, until ctx ends, for a countdown's restore that was already
// asking the supervisor when shutdown began.
func (a *App) WaitRestores(ctx context.Context) {
	if a.backups != nil {
		a.backups.sched.wait(ctx)
		// HTTP writers have drained. Catch writes committed during admission.
		if a.backups.copyOnDrain.Load() {
			if err := a.backups.reconcileRestoreAudit(ctx, true); err != nil {
				log.Printf("core: final audit capture failed: %v", err)
			}
		}
	}
}

func (a *App) Close() error {
	// Cancel in-flight password-reset work first so a relay that accepts TCP and
	// never greets cannot hold Close for mail.smtp_timeout_seconds.
	if a.recoveryCancel != nil {
		a.recoveryCancel()
	}
	if a.moveIn != nil {
		a.moveIn.close()
	}
	// A restore waiting on its countdown is dropped, not started: nothing resumes it.
	if a.backups != nil {
		a.backups.sched.close()
	}
	a.hold.close()
	a.bgMu.Lock()
	a.bgClosed = true
	a.bgMu.Unlock()
	if a.stopAuditRecovery != nil {
		a.stopAuditRecovery()
		<-a.auditRecoveryDone
	}
	if a.stopDocs != nil {
		a.stopDocs()
		<-a.docsDone
	}
	a.ext.close()
	if a.docs != nil {
		a.docs.close()
	}
	if a.stopMail != nil {
		a.stopMail()
		<-a.mailDone
	}
	if a.pasuBots != nil {
		a.pasuBots.close()
	}
	a.recoveryWG.Wait()
	cancelPasuChatRuns()
	// After the workers, so no call that is still ending starts a program again.
	if a.harness != nil {
		a.harness.Close()
	}
	return a.Pool.Close()
}

// startBackground runs start, which starts the background workers, unless Close
// has begun; Close waits for it, so every worker start sees the stop that follows.
func (a *App) startBackground(start func()) {
	a.bgMu.Lock()
	defer a.bgMu.Unlock()
	if !a.bgClosed {
		start()
	}
}

// Handler is the whole HTTP surface: the module runtime's domain router and include=
// reader around the ui, which serves its own routes and hands the rest to the core.
func (a *App) Handler() http.Handler { return a.handler }

// Ready reports first-run completion. Once true it stays true for this process.
func (a *App) Ready(ctx context.Context) (bool, error) {
	if a.ready.Load() {
		return true, nil
	}
	ok, err := a.Identity.Ready(ctx)
	if err != nil {
		return false, err
	}
	if ok {
		a.ready.Store(true)
		// The supervisor reads the passphrase setup stored from a file; a failure
		// here is retried before each backup and restore the core asks for.
		if err := a.backups.syncPassphrase(ctx); err != nil {
			log.Printf("core: backup passphrase file: %v", err)
		}
	}
	return ok, nil
}

// requireSealed is Config.RequireSealed.
func requireSealed(ctx context.Context, dsn string) error {
	plain, err := db.OpenPostgres(dsn, "")
	if err != nil {
		return err
	}
	defer plain.Close()
	if err := db.VerifySealed(ctx, plain); err != nil {
		return fmt.Errorf("core: refusing to serve: %w; run core migrate (the Compose migrate service) first", err)
	}
	return nil
}
