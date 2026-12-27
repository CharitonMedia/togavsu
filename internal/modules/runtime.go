package modules

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/marketplace"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Deployment is what the supervisor needs to run one module container. Secrets are
// mounted as Docker secrets; the core never touches the Docker socket (PRD 6).
type Deployment struct {
	Egress  string            `json:"egress"`
	Module  string            `json:"module"`
	Version string            `json:"version"`
	Image   string            `json:"image"`
	Digest  string            `json:"digest"`
	Port    int               `json:"port"`
	Secrets map[string]string `json:"secrets"`
	// DataDir is the manifest's container.data_dir; the supervisor mounts the
	// module's data volume there.
	DataDir string `json:"data_dir,omitempty"`
	// RegistryLogin signs the image pull in to the firm's private registry; nil for an
	// image kept anywhere else. It isn't one of Secrets, so the module never gets it.
	RegistryLogin *domain.RegistryLogin `json:"registry_login,omitempty"`
}

// Runtime starts and stops module containers through the supervisor.
type Runtime interface {
	Deploy(ctx context.Context, d Deployment) error
	Stop(ctx context.Context, module string) error
	Remove(ctx context.Context, module string) error
	// BaseURL is where the core reaches the module's HTTP server inside the stack.
	BaseURL(module string) string
}

// Health is the supervisor's current view of one module container (GET /v1/modules/{name}).
func (s *Supervisor) Health(ctx context.Context, module string) (ModuleHealth, error) {
	var h ModuleHealth
	err := s.call(ctx, http.MethodGet, "/v1/modules/"+url.PathEscape(module), nil, &h)
	if err != nil {
		// call distinguishes the old router's plain 404/405 from a current
		// supervisor's JSON error. Only the former permits the legacy fallback.
		return ModuleHealth{}, err
	}
	if h.Module == "" {
		h.Module = module
	} else if h.Module != module {
		return ModuleHealth{}, fmt.Errorf("supervisor returned health for %s instead of %s", h.Module, module)
	}
	return h, nil
}

// Leaser holds the supervisor's module lifecycle lock for a run of steps. The
// supervisor client implements it: while the lease holds, no backup or restore
// starts, so a backup never catches a module halfway through a change (the new
// schema with the old container, say). The returned context carries the lease;
// lifecycle calls made with it go ahead under the lease. release ends it. Lease
// answers ErrSupervisorBusy while a backup or restore runs.
type Leaser interface {
	Lease(ctx context.Context) (leased context.Context, release func(), err error)
}

type leaseKey struct{}

// WithLease marks ctx as holding the supervisor lease id.
func WithLease(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, leaseKey{}, id)
}

// LeaseID is the supervisor lease ctx holds, or "".
func LeaseID(ctx context.Context) string {
	id, _ := ctx.Value(leaseKey{}).(string)
	return id
}

// DataCapability checks the running supervisor, not the version of the core client.
// A core-only update must not migrate a module to a data mount the supervisor cannot deploy.
type DataCapability interface {
	CheckDataCapability(ctx context.Context) error
}

// RegistryLoginCapability checks that the running supervisor takes a registry login with
// a deployment. An older one refuses the whole deployment.
type RegistryLoginCapability interface {
	CheckRegistryLoginCapability(ctx context.Context) error
}

// PreparedRecoverer starts the same existing container after an interrupted uninstall.
// The supervisor checks the restored deployment and its hold markers first.
type PreparedRecoverer interface {
	RecoverPrepared(ctx context.Context, d Deployment) error
}

// DataRemover deletes a module's data volume. The supervisor client implements it;
// Uninstall with data=delete calls it with the backup that holds that data, and
// the supervisor keeps a volume that backup has no copy of.
type DataRemover interface {
	RemoveData(ctx context.Context, module, backupID string) error
}

// DataChecker reads a backup's copy of a module's data volume back without changing
// anything. Uninstall with data=delete calls it before it stops, drops or removes
// anything, so a backup the supervisor would refuse at the delete is refused while
// the module is still whole.
type DataChecker interface {
	CheckData(ctx context.Context, module, backupID string) error
}

// Backup is one supervisor backup.
type Backup struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	SHA256    string    `json:"sha256"`
	Bytes     int64     `json:"bytes"`
	// Deleting and Source mirror the supervisor's BackupMeta: Source is empty for an
	// archive this installation wrote and "upload" or "destination:<id>" otherwise.
	Deleting bool   `json:"deleting,omitempty"`
	Source   string `json:"source,omitempty"`
	// ModuleData names each module whose data volume the archive holds a copy of.
	ModuleData []string `json:"module_data,omitempty"`
	// Pins names each unfinished uninstall that relies on the backup.
	Pins []string `json:"pins,omitempty"`
}

// BackupKeeper pins the backup an unfinished uninstall relies on, so retention and
// backup delete leave it, and reads a backup's archive back. *Supervisor implements
// it; a supervisor from before pins answers ErrSupervisorTooOld.
type BackupKeeper interface {
	Pin(ctx context.Context, id, holder string) error
	Unpin(ctx context.Context, id, holder string) error
	Check(ctx context.Context, id string) error
	List(ctx context.Context) ([]Backup, error)
}

// UninstallPin is the pin holder for module's unfinished uninstall.
func UninstallPin(module string) string { return uninstallPinPrefix + module }

const uninstallPinPrefix = "uninstall:"

// Backups makes and finds full backups (database with every module schema).
type Backups interface {
	Create(ctx context.Context, reason string) (Backup, error)
	Get(ctx context.Context, id string) (Backup, error)
}

// Tokens issues and revokes the module's scoped API token (PRD 9.3). Identity
// implements it through IssueToken with ModuleID and the approved list.
type Tokens interface {
	IssueModuleToken(ctx context.Context, admin domain.Principal, module string, scopes []string) (id, secret string, err error)
	RevokeModuleToken(ctx context.Context, admin domain.Principal, id string) error
}

// Help is the help center's module guide registry (internal/help).
type Help interface {
	ReplacePages(ctx context.Context, p domain.Principal, module string, in []help.PageInput) ([]help.Page, error)
	SetModuleEnabled(ctx context.Context, module string, enabled bool) error
	RemoveModule(ctx context.Context, module string) error
}

// Widgets is the home-screen widget catalog (internal/dashboard.Catalog).
type Widgets interface {
	AddModule(module string, ws []dashboard.ManifestWidget, src func(widgetID string) dashboard.Source) error
	RemoveModule(module string)
}

// Settings reads and writes registry settings (internal/settings.Registry). Set
// requires an admin and writes the audit row with old and new values.
type Settings interface {
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, value string, who domain.Principal) (settings.Change, error)
}

// Verifier checks a module package against the firm's trust root before the runtime uses
// anything in it (PRD 9.3): keys published through the marketplace and the firm's trusted
// local keys. The marketplace component owns that store, the package signing format and
// the contract's trusted-signing-keys routes; *marketplace.Service satisfies this.
type Verifier interface {
	// VerifyLocalFile checks an uploaded signed package file (the marketplace's
	// SignedPackage JSON) and returns the verified package bytes.
	VerifyLocalFile(ctx context.Context, p domain.Principal, file []byte) (marketplace.Verified, error)
	// FetchForInstall downloads and checks a listing's version. A pulled module fails:
	// it can't be installed from the marketplace (PRD 10.4).
	FetchForInstall(ctx context.Context, p domain.Principal, listingID, version string) (marketplace.Verified, error)
}

// Users loads a user for the context token check.
type Users interface {
	Get(ctx context.Context, id domain.ID) (domain.User, error)
}

// Supervisor is the core's client for the supervisor's local API (internal/supervisor),
// authenticated with the supervisor secret from bootstrap.
type Supervisor struct {
	URL    string
	Secret string
	HTTP   *http.Client
	// ModuleURL formats the in-stack address of a module from its id and port, for
	// example "http://togavsu-mod-%s:%d"; the stack network alias names it.
	ModuleURL string
	Ports     func(module string) int
}

func (s *Supervisor) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return http.DefaultClient
}

func (s *Supervisor) call(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(s.URL, "/")+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+s.Secret)
	if id := LeaseID(ctx); id != "" {
		req.Header.Set(leaseHeader, id)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, limits().ProxyBodyBytes))
		err := fmt.Errorf("modules: supervisor %s %s: %s: %s", method, path, resp.Status, strings.TrimSpace(string(msg)))
		if resp.StatusCode == http.StatusNotFound {
			err = fmt.Errorf("%w: %w", errSupervisorNotFound, err)
		}
		if routeMissing(resp.StatusCode, msg) {
			err = fmt.Errorf("%w: %w", ErrSupervisorTooOld, err)
		}
		var code struct {
			Error string `json:"error"`
		}
		if resp.StatusCode == http.StatusBadGateway && json.Unmarshal(msg, &code) == nil && code.Error == "module_image_unavailable" {
			err = fmt.Errorf("%w: %w", errModuleImage, err)
		}
		if resp.StatusCode == http.StatusConflict && json.Unmarshal(msg, &code) == nil {
			switch code.Error {
			case "operation_in_progress":
				err = fmt.Errorf("%w: %w", ErrSupervisorBusy, err)
			case "module_volume_mismatch":
				err = fmt.Errorf("%w: %w", ErrModuleVolumeMismatch, err)
			case "backup_lacks_module_data":
				err = fmt.Errorf("%w: %w", ErrBackupLacksModuleData, err)
			case "backup_unreadable":
				err = fmt.Errorf("%w: %w", ErrBackupUnreadable, err)
			}
		}
		return err
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// leaseHeader carries the supervisor lease a lifecycle call runs under.
const leaseHeader = "X-Togavsu-Lease"

// Lease takes the supervisor's module lifecycle lock (POST /v1/modules/lease).
// The supervisor holds it while the request stays open, so it lets go when
// release closes the request or when the core goes away.
func (s *Supervisor) Lease(ctx context.Context) (context.Context, func(), error) {
	hold, cancel := context.WithCancel(context.WithoutCancel(ctx))
	// Honor cancellation while acquiring the lease. Once acquired, the caller
	// releases it after its steps finish, even if the original request ends.
	stopAcquiring := context.AfterFunc(ctx, cancel)
	defer stopAcquiring()
	req, err := http.NewRequestWithContext(hold, http.MethodPost, strings.TrimRight(s.URL, "/")+"/v1/modules/lease", nil)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Secret)
	// The lease lasts as long as the steps it covers; a client time limit would end
	// it partway.
	c := *s.client()
	c.Timeout = time.Duration(zero)
	resp, err := c.Do(req)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	fail := func(err error) (context.Context, func(), error) {
		resp.Body.Close()
		cancel()
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, limits().ProxyBodyBytes))
		if routeMissing(resp.StatusCode, msg) {
			// A supervisor from before leases has no module lock for a backup to
			// take either, so the steps go ahead as they did with it.
			resp.Body.Close()
			cancel()
			return ctx, func() {}, nil
		}
		err := fmt.Errorf("modules: supervisor lease: %s: %s", resp.Status, strings.TrimSpace(string(msg)))
		var code struct {
			Error string `json:"error"`
		}
		if resp.StatusCode == http.StatusConflict && json.Unmarshal(msg, &code) == nil && code.Error == "operation_in_progress" {
			err = fmt.Errorf("%w: %w", ErrSupervisorBusy, err)
		}
		return fail(err)
	}
	var got struct {
		Lease string `json:"lease"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || got.Lease == "" {
		return fail(fmt.Errorf("modules: supervisor lease: no lease in the answer: %v", err))
	}
	if !stopAcquiring() || ctx.Err() != nil {
		return fail(ctx.Err())
	}
	release := func() {
		cancel()
		resp.Body.Close()
	}
	return WithLease(ctx, got.Lease), release, nil
}

// Deploy hands the supervisor the image, digest and secrets (PUT /v1/modules/{name}
// creates the container from image@digest with the secrets as files under /run/secrets
// and the alias togavsu-mod-{id}), then starts the container.
func (s *Supervisor) Deploy(ctx context.Context, d Deployment) error {
	if err := s.call(ctx, http.MethodPut, "/v1/modules/"+url.PathEscape(d.Module), d, nil); err != nil {
		if errors.Is(err, errModuleImage) {
			return &ImageDownloadError{Host: domain.ImageRegistryHost(d.Image)}
		}
		return err
	}
	return s.call(ctx, http.MethodPost, "/v1/modules/"+url.PathEscape(d.Module)+"/start", nil, nil)
}

// errModuleImage marks the supervisor's answer that it couldn't download an image.
var errModuleImage = errors.New("the module's image couldn't be downloaded")

// ImageDownloadError is a module's image its registry wouldn't give the supervisor. Its
// text is what the admin reads on the module's card.
type ImageDownloadError struct{ Host string }

func (e *ImageDownloadError) Error() string {
	return "Togavsu couldn't download this module's program from " + e.Host + ". Check the private registry settings on this tab."
}

// errSupervisorNotFound marks a supervisor answer of 404.
var errSupervisorNotFound = errors.New("not found")

// ErrSupervisorBusy marks a supervisor answer of 409 operation_in_progress: a
// backup or restore holds the modules, so installs, updates, starts, stops and
// removals wait.
var ErrSupervisorBusy = errors.New("a backup or restore is running")

// ErrModuleVolumeMismatch marks a supervisor answer of 409 module_volume_mismatch:
// an owned module container still mounts a data volume this installation would
// replace. Retrying will not settle it; the recovery message names the prefix.
var ErrModuleVolumeMismatch = errors.New("module data volume does not match this installation")

// ErrSupervisorTooOld is a call to a route the running supervisor doesn't have yet:
// the core was updated and the supervisor wasn't.
var ErrSupervisorTooOld = errors.New("the supervisor needs an update for this step")

// routeMissing reports an answer from a supervisor without the route: its router's
// plain 404 or 405, not one of the supervisor's JSON errors.
func routeMissing(status int, body []byte) bool {
	if status != http.StatusNotFound && status != http.StatusMethodNotAllowed {
		return false
	}
	var code struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(body, &code) != nil || code.Error == ""
}

// ErrBackupLacksModuleData marks the supervisor's refusal to delete a module's
// data volume against a backup with no copy of it.
var ErrBackupLacksModuleData = errors.New("the backup has no copy of the module's files")

// ErrBackupUnreadable marks a backup the supervisor couldn't open and check.
var ErrBackupUnreadable = errors.New("the backup can't be read back")

// RecoverPrepared does not override a restore hold or replace a different container.
func (s *Supervisor) RecoverPrepared(ctx context.Context, d Deployment) error {
	return s.call(ctx, http.MethodPost, "/v1/modules/"+url.PathEscape(d.Module)+"/recover-prepared", d, nil)
}

// Stop stops the module container. A module with no container is stopped.
func (s *Supervisor) Stop(ctx context.Context, module string) error {
	err := s.call(ctx, http.MethodPost, "/v1/modules/"+url.PathEscape(module)+"/stop", nil, nil)
	if errors.Is(err, errSupervisorNotFound) {
		return nil
	}
	return err
}

// Remove deletes the module container (DELETE /v1/modules/{name}).
func (s *Supervisor) Remove(ctx context.Context, module string) error {
	return s.call(ctx, http.MethodDelete, "/v1/modules/"+url.PathEscape(module), nil, nil)
}

// RemoveData deletes the module's data volume (DELETE /v1/modules/{name}/data);
// a module that never had one has nothing to remove.
func (s *Supervisor) RemoveData(ctx context.Context, module, backupID string) error {
	return s.call(ctx, http.MethodDelete, "/v1/modules/"+url.PathEscape(module)+"/data?backup="+url.QueryEscape(backupID), nil, nil)
}

// CheckDataCapability fails closed if the older supervisor lacks the route or capability.
func (s *Supervisor) CheckDataCapability(ctx context.Context) error {
	return s.checkCapability(ctx, "data_dir")
}

// CheckRegistryLoginCapability fails closed the same way for a registry login.
func (s *Supervisor) CheckRegistryLoginCapability(ctx context.Context) error {
	return s.checkCapability(ctx, "registry_login")
}

func (s *Supervisor) checkCapability(ctx context.Context, name string) error {
	caps := map[string]any{}
	if err := s.call(ctx, http.MethodGet, "/v1/modules/capabilities", nil, &caps); err != nil {
		return err
	}
	if has, _ := caps[name].(bool); !has {
		return ErrSupervisorTooOld
	}
	return nil
}

// CheckData reads the backup's copy of the module's data volume back (GET
// /v1/modules/{name}/data); a backup with no readable copy is ErrBackupLacksModuleData.
func (s *Supervisor) CheckData(ctx context.Context, module, backupID string) error {
	return s.call(ctx, http.MethodGet, "/v1/modules/"+url.PathEscape(module)+"/data?backup="+url.QueryEscape(backupID), nil, nil)
}

// BaseURL is the module's address on the stack network.
func (s *Supervisor) BaseURL(module string) string {
	var port int
	if s.Ports != nil {
		port = s.Ports(module)
	}
	return fmt.Sprintf(s.ModuleURL, module, port)
}

// Create takes a full backup (POST /v1/backups).
func (s *Supervisor) Create(ctx context.Context, reason string) (Backup, error) {
	var b Backup
	err := s.call(ctx, http.MethodPost, "/v1/backups", map[string]string{"reason": reason}, &b)
	return b, err
}

// Get reads one backup (GET /v1/backups/{id}).
func (s *Supervisor) Get(ctx context.Context, id string) (Backup, error) {
	var b Backup
	err := s.call(ctx, http.MethodGet, "/v1/backups/"+url.PathEscape(id), nil, &b)
	return b, err
}

// Pin keeps the backup out of retention and refuses its delete until holder unpins
// it (PUT /v1/backups/{id}/pins/{holder}).
func (s *Supervisor) Pin(ctx context.Context, id, holder string) error {
	return s.call(ctx, http.MethodPut, "/v1/backups/"+url.PathEscape(id)+"/pins/"+url.PathEscape(holder), nil, nil)
}

// Unpin drops holder's pin (DELETE /v1/backups/{id}/pins/{holder}).
func (s *Supervisor) Unpin(ctx context.Context, id, holder string) error {
	return s.call(ctx, http.MethodDelete, "/v1/backups/"+url.PathEscape(id)+"/pins/"+url.PathEscape(holder), nil, nil)
}

// Check opens the backup and checks every checksum (GET /v1/backups/{id}/check); a
// backup a restore couldn't use is ErrBackupUnreadable.
func (s *Supervisor) Check(ctx context.Context, id string) error {
	return s.call(ctx, http.MethodGet, "/v1/backups/"+url.PathEscape(id)+"/check", nil, nil)
}

// List reads every backup on the supervisor's volume (GET /v1/backups).
func (s *Supervisor) List(ctx context.Context) ([]Backup, error) {
	var out struct {
		Backups []Backup `json:"backups"`
	}
	err := s.call(ctx, http.MethodGet, "/v1/backups", nil, &out)
	return out.Backups, err
}
