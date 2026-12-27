package testkit

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// Module is what a deployed module's server is built from: the secrets the core handed
// the supervisor for it, the core's address and the module's own database login.
type Module struct {
	ID string
	// CoreURL is the running core's base URL.
	CoreURL string
	// Token is the module's scoped API token (togavsu_api_token).
	Token string
	// WebhookSecret signs the core's event webhooks (togavsu_webhook_secret).
	WebhookSecret string
	// DB is the module's own login on its own schema; nil when the deployment carries no
	// database role.
	DB         *sql.DB
	Deployment modules.Deployment
}

// Runtime stands in for the supervisor (modules.Runtime): Deploy starts the module's
// server in this process with the secrets the core handed over, so the module really
// calls the core with its token, verifies its webhooks with its secret and uses its own
// database login. A module id is routed to the handler registered for it (Handle or
// Serve), else to Default; with neither, the module answers 404.
type Runtime struct {
	// Default builds the server of a module with no handler of its own.
	Default func(Module) http.Handler
	// StopFail, when set, is the error of Stop and Remove, which then leave the
	// module running. Set it only while no module call is running.
	StopFail error
	// RemoveDataFail, when set, is RemoveData's error, which then keeps the volume.
	RemoveDataFail error
	// CheckDataFail, when set, is CheckData's error: the backup's copy of the
	// module's files can't be read back.
	CheckDataFail error
	// DataCapabilityFail simulates an older or unavailable supervisor.
	DataCapabilityFail error
	// RegistryLoginFail simulates a supervisor that takes no registry login.
	RegistryLoginFail error
	// DeployBusy is how many coming Deploy calls answer modules.ErrSupervisorBusy, as
	// the supervisor does while a backup or restore holds the modules. Set it only
	// while no module call is running.
	DeployBusy int
	// DeployFail, when set, is Deploy's error, which then starts nothing.
	// Tests that may overlap a Deploy call must use SetDeployFail.
	DeployFail error
	// DeployHold, when set, is closed by the test to let Deploy continue, so a
	// delayed pull stays visible as starting. Tests that may overlap a Deploy
	// call must use SetDeployHold.
	DeployHold <-chan struct{}
	// HealthFail, when set for a module, is the health state Health reports
	// after Deploy (exited, unhealthy, missing, starting). Empty means running.
	// Tests that may overlap a Health call must use SetHealthFail.
	HealthFail map[string]string
	// HealthHold, when set, is closed by the test to let Health return the
	// snapshot it already read, so a stale GET can overlap a later deploy.
	// Tests that may overlap a Health call must use SetHealthHold.
	HealthHold <-chan struct{}
	// HealthEntered, when set, is closed the first time Health has snapshotted
	// a module and is waiting on HealthHold. Tests that may overlap a Health
	// call must use SetHealthEntered.
	HealthEntered chan struct{}
	// HealthOmitVersion, when set for a module, makes Health report an empty
	// version, as an unlabeled container does. Tests that may overlap a Health
	// call must use SetHealthOmitVersion.
	HealthOmitVersion map[string]bool
	// LeaseBusy and StopBusy are how many coming Lease and Stop calls answer
	// modules.ErrSupervisorBusy. Set them only while no module call is running.
	LeaseBusy int
	StopBusy  int
	// WhileBusy, when set, runs each time Lease answers busy, as if a backup held
	// the modules then. It runs with the runtime's lock held, so it must not call it.
	WhileBusy func()

	coreURL func() string
	dsn     string

	mu          sync.Mutex
	servers     map[string]*httptest.Server
	handlers    map[string]func(Module) http.Handler
	deployments []modules.Deployment
	requests    map[string][]*http.Request
	stopped     []string
	dataRemoved []string
	dataChecked []string
	leases      int
	held        string
	// underLease is each lifecycle call, as "step module", made while a lease was
	// held, marked "!" when the call didn't carry it.
	underLease []string
	dbs        []*sql.DB
}

// NewRuntime is a runtime for the core at coreURL() on the database at dsn (the URL the
// core connects with; module logins replace its user). Close it at cleanup.
func NewRuntime(coreURL func() string, dsn string) *Runtime {
	return &Runtime{coreURL: coreURL, dsn: dsn, servers: map[string]*httptest.Server{},
		handlers: map[string]func(Module) http.Handler{}, requests: map[string][]*http.Request{}}
}

// Handle routes module to h from its next deployment on.
func (f *Runtime) Handle(module string, h http.Handler) {
	f.Serve(module, func(Module) http.Handler { return h })
}

// Serve routes module to the server build makes from the deployment, from the next
// deployment on.
func (f *Runtime) Serve(module string, build func(Module) http.Handler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[module] = build
}

// OpenDB opens the core's database as role; Close closes it.
func (f *Runtime) OpenDB(role, password string) (*sql.DB, error) {
	d, err := OpenAs(f.dsn, role, password)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.dbs = append(f.dbs, d)
	f.mu.Unlock()
	return d, nil
}

func (f *Runtime) CheckDataCapability(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.DataCapabilityFail
}

func (f *Runtime) CheckRegistryLoginCapability(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.RegistryLoginFail
}

// SetDeployFail sets DeployFail under the runtime lock so a concurrent Deploy
// cannot race with the test write.
func (f *Runtime) SetDeployFail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.DeployFail = err
}

// SetDeployHold sets DeployHold under the runtime lock so a concurrent Deploy
// cannot race with the test write.
func (f *Runtime) SetDeployHold(hold <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.DeployHold = hold
}

// SetHealthFail sets HealthFail under the runtime lock so a concurrent Health
// cannot race with the test write.
func (f *Runtime) SetHealthFail(fail map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HealthFail = fail
}

// SetHealthHold sets HealthHold under the runtime lock so a concurrent Health
// cannot race with the test write. Health copies the channel under the same
// lock and waits on it after unlocking.
func (f *Runtime) SetHealthHold(hold <-chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HealthHold = hold
}

// SetHealthEntered sets HealthEntered under the runtime lock so a concurrent
// Health cannot race with the test write.
func (f *Runtime) SetHealthEntered(entered chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HealthEntered = entered
}

// SetHealthOmitVersion sets HealthOmitVersion under the runtime lock so a
// concurrent Health cannot race with the test write.
func (f *Runtime) SetHealthOmitVersion(omit map[string]bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.HealthOmitVersion = omit
}

// Deploy implements modules.Runtime.
func (f *Runtime) Deploy(ctx context.Context, d modules.Deployment) error {
	f.mu.Lock()
	if f.DeployBusy > zero {
		f.DeployBusy--
		f.mu.Unlock()
		return modules.ErrSupervisorBusy
	}
	f.noteLease(ctx, "deploy", d.Module)
	hold := f.DeployHold
	fail := f.DeployFail
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	if fail != nil {
		f.mu.Unlock()
		return fail
	}
	build, ok := f.handlers[d.Module]
	if !ok {
		build = f.Default
	}
	f.mu.Unlock()
	h := http.NotFoundHandler()
	if build != nil {
		m := Module{ID: d.Module, CoreURL: f.coreURL(), Token: d.Secrets["togavsu_api_token"],
			WebhookSecret: d.Secrets["togavsu_webhook_secret"], Deployment: d}
		if role := d.Secrets["togavsu_db_role"]; role != "" {
			mdb, err := f.OpenDB(role, d.Secrets["togavsu_db_password"])
			if err != nil {
				return err
			}
			m.DB = mdb
		}
		h = build(m)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deployments = append(f.deployments, d)
	if old := f.servers[d.Module]; old != nil {
		old.Close()
	}
	module := d.Module
	f.servers[d.Module] = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.requests[module] = append(f.requests[module], r.Clone(context.Background()))
		f.mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	return nil
}

// RecoverPrepared recreates the in-process server, the fake equivalent of starting
// the existing stopped Docker container again.
func (f *Runtime) RecoverPrepared(ctx context.Context, d modules.Deployment) error {
	return f.Deploy(ctx, d)
}

// Health implements modules.HealthReporter from the in-process servers.
func (f *Runtime) Health(ctx context.Context, module string) (modules.ModuleHealth, error) {
	f.mu.Lock()
	version := ""
	for i := len(f.deployments) - 1; i >= 0; i-- {
		if f.deployments[i].Module == module {
			version = f.deployments[i].Version
			break
		}
	}
	if f.HealthOmitVersion[module] {
		version = ""
	}
	var h modules.ModuleHealth
	if state := f.HealthFail[module]; state != "" {
		h = modules.ModuleHealth{Module: module, State: state, Error: "container is " + state, Version: version}
	} else if f.servers[module] != nil {
		h = modules.ModuleHealth{Module: module, State: "running", Version: version}
	} else {
		h = modules.ModuleHealth{Module: module, State: "missing", Error: "no container", Version: version}
	}
	hold := f.HealthHold
	if hold != nil {
		// Hold only the first Health call so a later deploy can still read health.
		f.HealthHold = nil
		if f.HealthEntered != nil {
			select {
			case <-f.HealthEntered:
			default:
				close(f.HealthEntered)
			}
		}
	}
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return modules.ModuleHealth{}, ctx.Err()
		}
	}
	return h, nil
}

// Lease implements modules.Leaser: one lease at a time, as the supervisor's lock.
func (f *Runtime) Lease(ctx context.Context) (context.Context, func(), error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.LeaseBusy > zero {
		f.LeaseBusy--
		if f.WhileBusy != nil {
			f.WhileBusy()
		}
		return nil, nil, modules.ErrSupervisorBusy
	}
	if f.held != "" {
		return nil, nil, modules.ErrSupervisorBusy
	}
	f.leases++
	id := "lease-" + strconv.Itoa(f.leases)
	f.held = id
	var once sync.Once
	return modules.WithLease(ctx, id), func() {
		once.Do(func() {
			f.mu.Lock()
			defer f.mu.Unlock()
			if f.held == id {
				f.held = ""
			}
		})
	}, nil
}

// noteLease records a lifecycle call made while a lease is held. Callers hold mu.
func (f *Runtime) noteLease(ctx context.Context, step, module string) {
	if f.held == "" {
		return
	}
	mark := ""
	if modules.LeaseID(ctx) != f.held {
		mark = "!"
	}
	f.underLease = append(f.underLease, mark+step+" "+module)
}

// Leases is how many leases were taken so far.
func (f *Runtime) Leases() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.leases
}

// UnderLease is each lifecycle call made while a lease was held, as "step module",
// starting with "!" when the call didn't carry the lease.
func (f *Runtime) UnderLease() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.underLease...)
}

// Stop implements modules.Runtime.
func (f *Runtime) Stop(ctx context.Context, module string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.StopBusy > zero {
		f.StopBusy--
		return modules.ErrSupervisorBusy
	}
	f.noteLease(ctx, "stop", module)
	if f.StopFail != nil {
		return f.StopFail
	}
	f.stopped = append(f.stopped, module)
	if s := f.servers[module]; s != nil {
		s.Close()
		delete(f.servers, module)
	}
	return nil
}

// Remove implements modules.Runtime.
func (f *Runtime) Remove(ctx context.Context, module string) error { return f.Stop(ctx, module) }

// RemoveData implements modules.DataRemover: it records the module whose data
// volume an uninstall deleted.
func (f *Runtime) RemoveData(ctx context.Context, module, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.noteLease(ctx, "remove-data", module)
	if f.RemoveDataFail != nil {
		return f.RemoveDataFail
	}
	f.dataRemoved = append(f.dataRemoved, module)
	return nil
}

// CheckData implements modules.DataChecker: CheckDataFail, when set, is the
// supervisor finding the backup's copy unreadable.
func (f *Runtime) CheckData(ctx context.Context, module, backup string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dataChecked = append(f.dataChecked, module+"@"+backup)
	return f.CheckDataFail
}

// DataChecked is every module@backup check so far, in order.
func (f *Runtime) DataChecked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.dataChecked...)
}

// DataRemoved is every module whose data volume was deleted so far, in order.
func (f *Runtime) DataRemoved() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.dataRemoved...)
}

// BaseURL implements modules.Runtime: the running server's URL, or an address that
// refuses connections when the module is not running.
func (f *Runtime) BaseURL(module string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s := f.servers[module]; s != nil {
		return s.URL
	}
	return "http://127.0.0.1:1"
}

// Last is module's latest deployment (its version and secrets), or the zero value.
func (f *Runtime) Last(module string) modules.Deployment {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.deployments) - 1; i >= 0; i-- {
		if f.deployments[i].Module == module {
			return f.deployments[i]
		}
	}
	return modules.Deployment{}
}

// Deployments is every deployment so far, oldest first.
func (f *Runtime) Deployments() []modules.Deployment {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]modules.Deployment(nil), f.deployments...)
}

// Stopped is every module id stopped or removed so far, in order.
func (f *Runtime) Stopped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.stopped...)
}

// Requests is every request module's servers got, oldest first (bodies not kept).
func (f *Runtime) Requests(module string) []*http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*http.Request(nil), f.requests[module]...)
}

// Paths is the URL path of every request module's servers got.
func (f *Runtime) Paths(module string) []string {
	var out []string
	for _, r := range f.Requests(module) {
		out = append(out, r.URL.Path)
	}
	return out
}

// Headers is the headers of every request module's servers got.
func (f *Runtime) Headers(module string) []http.Header {
	var out []http.Header
	for _, r := range f.Requests(module) {
		out = append(out, r.Header)
	}
	return out
}

// Close stops every server and closes the module logins it opened.
func (f *Runtime) Close() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, s := range f.servers {
		s.Close()
		delete(f.servers, id)
	}
	for _, d := range f.dbs {
		_ = d.Close()
	}
	f.dbs = nil
}

// Backups stands in for the supervisor's backups (modules.Backups): Create records a
// synthetic archive. Fail and During are fault hooks; set them only while no module call
// is running.
type Backups struct {
	// Fail, when set, is Create's error.
	Fail error
	// During runs inside Create, before the archive is recorded.
	During func()
	// ModuleData, when set, names the modules whose data volumes each new archive
	// holds a copy of.
	ModuleData []string
	// CheckFail, when set, makes Check report every backup unreadable.
	CheckFail error

	mu      sync.Mutex
	made    []modules.Backup
	checked []string
}

// Add records an archive as if the supervisor held it (an upload, say).
func (b *Backups) Add(bk modules.Backup) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.made = append(b.made, bk)
}

// Made is every archive recorded so far, oldest first.
func (b *Backups) Made() []modules.Backup {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]modules.Backup(nil), b.made...)
}

// Create implements modules.Backups.
func (b *Backups) Create(_ context.Context, _ string) (modules.Backup, error) {
	if b.During != nil {
		b.During()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.Fail != nil {
		return modules.Backup{}, b.Fail
	}
	id, err := domain.NewID()
	if err != nil {
		return modules.Backup{}, err
	}
	bk := modules.Backup{ID: string(id), CreatedAt: time.Now().UTC(), SHA256: "synthetic-sha", Bytes: int64(one),
		ModuleData: append([]string(nil), b.ModuleData...)}
	b.made = append(b.made, bk)
	return bk, nil
}

// Get implements modules.Backups.
func (b *Backups) Get(_ context.Context, id string) (modules.Backup, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, bk := range b.made {
		if bk.ID == id {
			return bk, nil
		}
	}
	return modules.Backup{}, domain.NotFound("backup")
}

// Pin implements modules.BackupKeeper.
func (b *Backups) Pin(_ context.Context, id, holder string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, bk := range b.made {
		if bk.ID != id {
			continue
		}
		for _, h := range bk.Pins {
			if h == holder {
				return nil
			}
		}
		b.made[i].Pins = append(append([]string(nil), bk.Pins...), holder)
		return nil
	}
	return domain.NotFound("backup")
}

// Unpin implements modules.BackupKeeper.
func (b *Backups) Unpin(_ context.Context, id, holder string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i, bk := range b.made {
		if bk.ID != id {
			continue
		}
		var kept []string
		for _, h := range bk.Pins {
			if h != holder {
				kept = append(kept, h)
			}
		}
		b.made[i].Pins = kept
	}
	return nil
}

// Check implements modules.BackupKeeper.
func (b *Backups) Check(_ context.Context, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.checked = append(b.checked, id)
	if b.CheckFail != nil {
		return fmt.Errorf("%w: %w", modules.ErrBackupUnreadable, b.CheckFail)
	}
	for _, bk := range b.made {
		if bk.ID == id {
			return nil
		}
	}
	return fmt.Errorf("%w: backup %s not found", modules.ErrBackupUnreadable, id)
}

// Checked lists every backup Check read back, in order.
func (b *Backups) Checked() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.checked...)
}

// List implements modules.BackupKeeper.
func (b *Backups) List(_ context.Context) ([]modules.Backup, error) {
	return b.Made(), nil
}
