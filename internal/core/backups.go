package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/settings"
	"github.com/CharitonMedia/togavsu/internal/supervisor"
)

// PassphraseFile is where the supervisor reads the backup passphrase
// (compose.yaml BACKUP_PASSPHRASE_FILE). Bootstrap creates it empty and owned
// by the core; the core fills it from the backups.passphrase setting. It has
// its own volume, the only secret volume the core mounts read-write.
const PassphraseFile = "/backupkey/backup_passphrase"

// fileBytesPath is the supervisor's route into the files service
// (supervisor.CoreFilesPath). It is not a product API: only the supervisor
// token opens it.
const fileBytesPath = "/internal/v1/file-bytes"

// ModuleQuiescePath is the supervisor's call to quiesce modules before a backup
// copies their data folders, and to resume them after. It pairs with the
// supervisor's client constant CoreQuiescePath = "/internal/v1/module-quiesce". It
// is not a product API: only the supervisor token opens it.
const ModuleQuiescePath = "/internal/v1/module-quiesce"

// exportTrailer is supervisor.ExportStatusTrailer.
const exportTrailer = "X-Togavsu-Export"

// maxBackupUpload bounds an uploaded archive. The supervisor applies its own
// import bound when the restore starts.
const maxBackupUpload = 64 << 30

// backups fronts the supervisor's backup, destination and restore API with
// the core's admin check, scopes and audit log, and serves the supervisor the
// file bytes it puts in each archive.
type backups struct {
	// Portable approvals may recover a missing outcome from staging, so they
	// must wait until the journal has classified outgoing audit rows.
	portableAuditReady atomic.Bool
	initPortable       func(context.Context) error

	copyOnDrain atomic.Bool
	app         *App
	url         string
	secret      string
	passFile    string
	uploads     string
	client      *http.Client
	now         func() time.Time
	sched       *restoreSched
	keys        *restoreKeys // Idempotency-Key answers for the restore writes
	// readCopy, when a test sets it, gets the count of each read from a kept copy.
	readCopy func(n int)
}

func newBackups(app *App, cfg Config, dataDir string, now func() time.Time) *backups {
	url := cfg.SupervisorURL
	if url == "" {
		url = SupervisorURL
	}
	pass := cfg.BackupPassphraseFile
	if pass == "" {
		if _, err := os.Stat(PassphraseFile); err == nil {
			pass = PassphraseFile
		}
	}
	b := &backups{app: app, url: strings.TrimRight(url, "/"), secret: cfg.SupervisorSecret, passFile: pass,
		uploads: filepath.Join(dataDir, "backup-uploads"), client: &http.Client{}, now: now}
	b.sched = newRestoreSched(b)
	b.keys = &restoreKeys{file: filepath.Join(b.uploads, restoreKeysFile)}
	b.sweepFormUploads()
	return b
}

// formUploadKey marks the dashboard form's own POST /api/v1/restores: its upload
// token stays private to the form, so nothing else can reuse or remove the archive.
type formUploadKey struct{}

// formUploadMark is the file beside an archive the dashboard form uploaded for a
// waiting restore. It holds the time after which no core can still start that
// restore: its countdown's end plus restoreStartTimeout.
const formUploadMark = ".form"

// formUploadDeadline is what a mark written now holds for a countdown of warning
// minutes. arm times the countdown a moment later, so a minute covers the gap.
func (b *backups) formUploadDeadline(warning int) time.Time {
	return b.now().Add(time.Duration(warning)*time.Minute + restoreStartTimeout() + time.Minute)
}

// sweepFormUploads removes the archives the form uploaded for restores that can no
// longer start. A waiting restore lives in its own process, and during an update the
// core it waits in may still be serving, so an archive whose mark is not yet due stays.
// A mark that holds no time is from a core that kept none, and its restore is gone.
func (b *backups) sweepFormUploads() {
	marks, _ := filepath.Glob(filepath.Join(b.uploads, "*"+formUploadMark))
	now := b.now()
	for _, m := range marks {
		token := strings.TrimSuffix(filepath.Base(m), formUploadMark)
		if !uploadToken.MatchString(token) {
			continue
		}
		raw, err := os.ReadFile(m)
		if err != nil {
			continue
		}
		if due, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(raw))); err == nil && due.After(now) {
			continue
		}
		b.removeUpload(token)
	}
}

// removeUpload removes an uploaded archive and the files beside it.
func (b *backups) removeUpload(token string) {
	base := filepath.Join(b.uploads, token)
	if err := removeUploadFiles(base); err != nil {
		log.Printf("backups: could not remove upload %s: %v", token, err)
		return
	}
	for _, ext := range []string{".tgbk", formUploadMark, formUploadMark + ".tmp"} {
		_ = os.Remove(base + ext)
	}
}

func (b *backups) reserveSource(ctx context.Context, p *pendingRestore, until time.Time) error {
	return b.call(ctx, http.MethodPost, "/v1/backups/"+p.pinned+"/reservation", "application/json", jsonBody(map[string]any{"request": p.reqID, "until": until}), nil)
}

func (b *backups) releaseSource(p *pendingRestore) {
	b.releaseSourceContext(context.Background(), p)
}

func (b *backups) releaseSourceContext(parent context.Context, p *pendingRestore) {
	if p == nil || p.pinned == "" {
		return
	}
	ctx, cancel := context.WithTimeout(parent, domain.RestoreReservationCleanupTimeout)
	defer cancel()
	if err := b.reserveSource(ctx, p, time.Time{}); err != nil {
		log.Printf("backups: reservation will expire automatically: %v", err)
	}
}

// dropFormUpload removes the archive the dashboard form uploaded for p, once p will
// never start. An API upload token stays, so its caller can use it again.
func (b *backups) dropFormUpload(p *pendingRestore) {
	if p == nil || !p.formOwned || p.src.upload == "" {
		return
	}
	b.removeUpload(p.src.upload)
}

func (b *backups) mount(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/backups", b.list)
	m.HandleFunc("POST /api/v1/backups", b.create)
	m.HandleFunc("GET /api/v1/backups/{backup_id}", b.get)
	m.HandleFunc("DELETE /api/v1/backups/{backup_id}", b.remove)
	m.HandleFunc("GET /api/v1/backups/{backup_id}/download", b.download)
	m.HandleFunc("GET /api/v1/backup-destinations", b.listDestinations)
	m.HandleFunc("POST /api/v1/backup-destinations", b.createDestination)
	m.HandleFunc("GET /api/v1/backup-destinations/{destination_id}", b.getDestination)
	m.HandleFunc("PATCH /api/v1/backup-destinations/{destination_id}", b.updateDestination)
	m.HandleFunc("DELETE /api/v1/backup-destinations/{destination_id}", b.removeDestination)
	m.HandleFunc("POST /api/v1/backup-destinations/{destination_id}/test", b.testDestination)
	m.HandleFunc("POST /api/v1/backup-uploads", b.upload)
	m.HandleFunc("GET /api/v1/restores", b.listRestores)
	m.HandleFunc("POST /api/v1/restores", b.createRestore)
	// The literal path wins over {restore_id} (Go 1.22 mux); getRestore keeps its id check.
	m.HandleFunc("GET /api/v1/restores/scheduled", b.getScheduled)
	m.HandleFunc("DELETE /api/v1/restores/scheduled", b.cancelScheduled)
	m.HandleFunc("GET /api/v1/restores/{restore_id}", b.getRestore)
	m.HandleFunc("GET /api/v1/restore-notice", b.restoreNotice)
	m.HandleFunc("GET "+fileBytesPath, b.exportFiles)
	m.HandleFunc("PUT "+fileBytesPath, b.importFiles)
	m.HandleFunc("POST "+carryObjectsPath+"/check", b.checkCarryObjects)
	m.HandleFunc("PUT "+carryObjectsPath+"/{object_id}", b.putCarryObject)
	m.HandleFunc("POST "+ModuleQuiescePath, b.quiesceModules)
}

// --- supervisor wire ---

// supBackup is supervisor.BackupMeta; supDestination is supervisor.DestinationSpec;
// supRestore is supervisor.RestoreRecord.
type supBackup struct {
	ID                string    `json:"id"`
	CreatedAt         time.Time `json:"created_at"`
	Reason            string    `json:"reason"`
	SHA256            string    `json:"sha256"`
	Bytes             int64     `json:"bytes"`
	DestinationErrors []string  `json:"destination_errors,omitempty"`
	Deleting          bool      `json:"deleting,omitempty"`
	Source            string    `json:"source,omitempty"`
	CreatedBy         string    `json:"created_by,omitempty"`
	Files             bool      `json:"files,omitempty"`
}

type supDestination struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	RetentionDays int    `json:"retention_days"`
	Name          string `json:"name,omitempty"`
	Label         string `json:"label,omitempty"`
	CreatedBy     string `json:"created_by,omitempty"`
	CreatedAt     string `json:"created_at,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
	Path          string `json:"path,omitempty"`
	Endpoint      string `json:"endpoint,omitempty"`
	Region        string `json:"region,omitempty"`
	Bucket        string `json:"bucket,omitempty"`
	Prefix        string `json:"prefix,omitempty"`
	AccessKey     string `json:"access_key,omitempty"`
	SecretKey     string `json:"secret_key,omitempty"`
	Host          string `json:"host,omitempty"`
	Port          int    `json:"port,omitempty"`
	User          string `json:"user,omitempty"`
	IdentityFile  string `json:"identity_file,omitempty"`
	KnownHosts    string `json:"known_hosts,omitempty"`
	RemotePath    string `json:"remote_path,omitempty"`
}

type supRestore struct {
	ID       string `json:"id"`
	BackupID string `json:"backup_id"`
	Source   string `json:"source,omitempty"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
	// Recovery is set on a running record the supervisor's restore left for its
	// recovery to finish, as when it could not write the ending to its journal.
	Recovery string    `json:"recovery,omitempty"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitempty"`
	Reenter  []string  `json:"reenter,omitempty"`
	// ModuleData is the supervisor's line per module data volume.
	ModuleData []string `json:"module_data,omitempty"`
	// ModulesStopped names the modules the restore left stopped until an admin
	// starts them.
	ModulesStopped []string `json:"modules_stopped,omitempty"`
	Request        string   `json:"request,omitempty"`
	// RequestedBy is the user who asked for the restore, kept by the supervisor
	// because the restore replaces the audit rows that named them.
	RequestedBy string `json:"requested_by,omitempty"`
}

// supError is a supervisor error answer, passed to the caller with its status.
type supError struct {
	Status  int
	Code    string `json:"error"`
	Message string `json:"message"`
	// Items are the carry-over keys a 422 carryover_not_ready names.
	Items []string `json:"items,omitempty"`
	// ContentRange is the supervisor's Content-Range on a 416, which
	// carries the archive's size.
	ContentRange string `json:"-"`
}

func (e *supError) Error() string {
	return fmt.Sprintf("supervisor %d %s: %s", e.Status, e.Code, e.Message)
}

var errNoSupervisor = errors.New("backups: the supervisor is not configured")

func (b *backups) call(ctx context.Context, method, path, ctype string, body io.Reader, out any) error {
	res, err := b.send(ctx, method, path, ctype, body, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(out)
}

// callAll is call with no cap on the answer. The carry-over routes use it: a list's
// detail grows with the work saved after the backup, and the core reads all of it to
// label each item and name its matter.
func (b *backups) callAll(ctx context.Context, method, path, ctype string, body io.Reader, out any, headers ...http.Header) error {
	var hdr http.Header
	if len(headers) > 0 {
		hdr = headers[0]
	}
	res, err := b.send(ctx, method, path, ctype, body, hdr)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if out == nil {
		_, _ = io.Copy(io.Discard, res.Body)
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

// send makes one supervisor request and turns an error status into supError.
// hdr adds request headers, such as a download's Range; nil adds none.
func (b *backups) send(ctx context.Context, method, path, ctype string, body io.Reader, hdr http.Header) (*http.Response, error) {
	if demo.Enabled {
		return nil, domain.Forbidden(demo.Unavailable)
	}
	if b.secret == "" {
		return nil, errNoSupervisor
	}
	req, err := http.NewRequestWithContext(ctx, method, b.url+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+b.secret)
	if id := restoreRequestOf(ctx); id != "" && method == http.MethodPost {
		req.Header.Set("Togavsu-Request-Id", id)
		// The supervisor keeps who asked, and when a countdown was set, in its restore
		// record: the audit rows written here are replaced by the restore.
		if a, ok := ctx.Value(restoreActorKey{}).(restoreActor); ok {
			req.Header.Set("Togavsu-Restore-By", a.by)
			if !a.scheduledAt.IsZero() {
				req.Header.Set("Togavsu-Restore-Scheduled-At", a.scheduledAt.UTC().Format(time.RFC3339Nano))
			}
		}
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for name, values := range hdr {
		req.Header[name] = values
	}
	res, err := b.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("backups: supervisor: %w", err)
	}
	if res.StatusCode >= http.StatusMultipleChoices {
		defer res.Body.Close()
		e := &supError{Status: res.StatusCode, ContentRange: res.Header.Get("Content-Range")}
		_ = json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(e)
		return nil, e
	}
	return res, nil
}

func jsonBody(v any) io.Reader {
	raw, _ := json.Marshal(v)
	return bytes.NewReader(raw)
}

// fail answers a supervisor or validation error. A supervisor 4xx keeps its
// status and code; a 5xx or an unreachable supervisor is 502.
func fail(w http.ResponseWriter, err error) {
	var se *supError
	switch {
	case errors.As(err, &se):
		status, code := se.Status, se.Code
		if status == http.StatusUnauthorized || status >= http.StatusInternalServerError {
			status = http.StatusBadGateway
		}
		if status == http.StatusUnprocessableEntity || status == http.StatusBadRequest {
			code = "validation_failed"
		}
		if code == "" {
			code = "supervisor_error"
		}
		problem(w, status, code, se.Message)
	case errors.Is(err, errNoSupervisor):
		problem(w, http.StatusServiceUnavailable, "not_configured", "backups need the supervisor")
	default:
		var api *domain.APIError
		if errors.As(err, &api) {
			writeErr(w, err)
			return
		}
		if errors.Is(err, context.Canceled) {
			return
		}
		problem(w, http.StatusBadGateway, "supervisor_unavailable", "the supervisor did not answer")
	}
}

func problem(w http.ResponseWriter, status int, code, msg string) {
	writeProblem(w, status, &domain.APIError{Code: code, Message: msg})
}

// admin is the caller for every route here: an admin session, or a token with
// backups:admin (authenticate checks the contract's scope).
func (b *backups) admin(w http.ResponseWriter, r *http.Request) (domain.Principal, bool) {
	p, err := b.app.admin(r)
	if err != nil {
		writeErr(w, err)
		return p, false
	}
	return p, true
}

// record writes one audit row; a write the ledger refuses fails the request.
func (b *backups) record(ctx context.Context, p domain.Principal, entity, id, field, value string) error {
	_, err := b.recordRow(ctx, p, entity, id, field, value)
	return err
}

// recordRow is record, and gives back the row it wrote.
func (b *backups) recordRow(ctx context.Context, p domain.Principal, entity, id, field, value string) (domain.AuditEntry, error) {
	return b.app.Audit.Record(ctx, p, audit.Change{Entity: entity, EntityID: domain.ID(id), Field: field, New: value})
}

// --- passphrase ---

// syncPassphrase writes the backups.passphrase setting to the file the
// supervisor reads, when it differs. No file configured is a no-op.
// audited makes one supervisor write behind an intent row, as create does for a backup:
// the request is audited under its own id (entity backup_operation) before do runs, so a
// write the audit log cannot record is never made. A refused write appends failed with
// the cause. After a write succeeds, completed and outcome's rows go in one transaction;
// if those cannot be written the change is already made, so it is logged, not returned.
func (b *backups) audited(ctx context.Context, p domain.Principal, what string, do func() error, outcome func(context.Context) error) error {
	req, err := domain.NewID()
	if err != nil {
		return err
	}
	if err := b.record(ctx, p, "backup_operation", string(req), "requested", what); err != nil {
		return err
	}
	if err := do(); err != nil {
		if aerr := b.record(ctx, p, "backup_operation", string(req), "failed", err.Error()); aerr != nil {
			log.Printf("backups: %s (request %s) failed (%v) and its outcome was not audited: %v", what, req, err, aerr)
		}
		return err
	}
	if err := b.app.Audit.Atomic(ctx, func(ctx context.Context) error {
		if err := b.record(ctx, p, "backup_operation", string(req), "completed", what); err != nil {
			return err
		}
		if outcome != nil {
			return outcome(ctx)
		}
		return nil
	}); err != nil {
		log.Printf("backups: %s (request %s) was made but its outcome was not audited: %v", what, req, err)
	}
	return nil
}

func (b *backups) syncPassphrase(ctx context.Context) error {
	if b == nil || b.passFile == "" {
		return nil
	}
	pass, err := b.app.Settings.Get(ctx, "backups.passphrase")
	if err != nil || pass == "" {
		return err
	}
	if cur, err := os.ReadFile(b.passFile); err == nil && strings.TrimSpace(string(cur)) == pass {
		return nil
	}
	f, err := os.OpenFile(b.passFile, os.O_WRONLY|os.O_TRUNC|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("backups: passphrase file: %w", err)
	}
	if _, err := f.WriteString(pass + "\n"); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// --- backups ---

func reasonKind(m supBackup) string {
	switch {
	case m.Source != "":
		return "imported"
	case m.Reason == "pre-update":
		return "pre_update"
	case m.Reason == "nightly" || m.Reason == "manual" || m.Reason == "safety":
		return m.Reason
	}
	return "manual"
}

func backupJSON(m supBackup) map[string]any {
	by := m.CreatedBy
	if by == "" {
		by = string(domain.SystemUserID)
	}
	// The supervisor writes a backup's record only once it's finished, so a listed
	// backup is completed unless a delete started and stopped partway.
	status := "completed"
	if m.Deleting {
		status = "deleting"
	}
	out := map[string]any{"id": m.ID, "created_at": m.CreatedAt.UTC(), "created_by": by, "status": status,
		"checksum": m.SHA256, "bytes": m.Bytes, "kind": reasonKind(m), "files": m.Files,
		"destination_errors": m.DestinationErrors}
	if m.DestinationErrors == nil {
		out["destination_errors"] = []string{}
	}
	return out
}

// page is the one page every list here returns.
// ponytail: one page per list, ceiling: the supervisor lists its whole backup volume, destination file and restore ledger on each call, upgrade: cursor pages in the supervisor's list routes, trigger: a list passes 500 rows or takes over 200ms.
func page(n int) map[string]any {
	if n < 1 {
		n = 1
	}
	return map[string]any{"limit": n, "next_cursor": nil}
}

func (b *backups) list(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	var got struct {
		Backups []supBackup `json:"backups"`
	}
	if err := b.call(r.Context(), http.MethodGet, "/v1/backups", "", nil, &got); err != nil {
		fail(w, err)
		return
	}
	data := make([]map[string]any, 0, len(got.Backups))
	for _, m := range got.Backups {
		data = append(data, backupJSON(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": page(len(data))})
}

func (b *backups) create(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	if err := b.syncPassphrase(r.Context()); err != nil {
		fail(w, err)
		return
	}
	// The request is audited before the supervisor makes anything: when that row cannot
	// be written no backup is made. The outcome is appended after, under the same
	// request id, and a failed outcome write does not hide a backup that now exists.
	req, err := domain.NewID()
	if err != nil {
		fail(w, err)
		return
	}
	if err := b.record(r.Context(), p, "backup_request", string(req), "requested", "manual"); err != nil {
		fail(w, err)
		return
	}
	var meta supBackup
	body := jsonBody(map[string]string{"reason": "manual", "created_by": string(p.UserID)})
	if err := b.call(r.Context(), http.MethodPost, "/v1/backups", "application/json", body, &meta); err != nil {
		if aerr := b.record(r.Context(), p, "backup_request", string(req), "failed", err.Error()); aerr != nil {
			log.Printf("backups: request %s failed (%v) and its outcome was not audited: %v", req, err, aerr)
		}
		fail(w, err)
		return
	}
	if err := b.app.Audit.Atomic(r.Context(), func(ctx context.Context) error {
		if err := b.record(ctx, p, "backup_request", string(req), "created", meta.ID); err != nil {
			return err
		}
		return b.record(ctx, p, "backup", meta.ID, "created", meta.SHA256)
	}); err != nil {
		log.Printf("backups: backup %s (sha256 %s) was created but its outcome was not audited: %v", meta.ID, meta.SHA256, err)
	}
	writeJSON(w, http.StatusAccepted, backupJSON(meta))
}

var backupID = regexp.MustCompile(`^[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$`)

func (b *backups) id(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("backup_id")
	if !backupID.MatchString(id) {
		writeErr(w, domain.NotFound("backup"))
		return "", false
	}
	return id, true
}

func (b *backups) get(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	id, ok := b.id(w, r)
	if !ok {
		return
	}
	var meta supBackup
	if err := b.call(r.Context(), http.MethodGet, "/v1/backups/"+id, "", nil, &meta); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, backupJSON(meta))
}

func (b *backups) remove(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	id, ok := b.id(w, r)
	if !ok {
		return
	}
	// Deleting removes the remote copies and the local archive, so it is audited first.
	if err := b.audited(r.Context(), p, "delete backup "+id, func() error {
		return b.call(r.Context(), http.MethodDelete, "/v1/backups/"+id, "", nil, nil)
	}, func(ctx context.Context) error {
		return b.record(ctx, p, "backup", id, "deleted", "true")
	}); err != nil {
		fail(w, err)
		return
	}
	// A copy kept for an older supervisor goes with its backup.
	dropKeptCopy(b.legacyCopyPath(id))
	w.WriteHeader(http.StatusNoContent)
}

// download streams the encrypted archive or one range. Each download is audited.
func (b *backups) download(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	id, ok := b.id(w, r)
	if !ok {
		return
	}
	rawRange := r.Header.Get("Range")
	var hdr http.Header
	var requested byteRange
	if rawRange != "" {
		var err error
		requested, err = parseByteRange(rawRange)
		if err != nil {
			writeErr(w, err)
			return
		}
		hdr = http.Header{"Range": {rawRange}}
		if b.serveKeptCopy(w, r, p, id, requested) {
			return
		}
	}
	res, err := b.send(r.Context(), http.MethodGet, "/v1/backups/"+id+"/archive", "", nil, hdr)
	var se *supError
	if errors.As(err, &se) && se.Status == http.StatusRequestedRangeNotSatisfiable {
		if se.ContentRange != "" {
			w.Header().Set("Content-Range", se.ContentRange)
		}
		message := se.Message
		if message == "" {
			message = "the range starts past the end of the archive"
		}
		problem(w, http.StatusRequestedRangeNotSatisfiable, "range_not_satisfiable", message)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	defer res.Body.Close()

	var body io.Reader = res.Body
	length, status := res.ContentLength, res.StatusCode
	got := "true"
	switch {
	case rawRange == "" && status == http.StatusOK:
		if length < 0 {
			// An older supervisor may send no length. The backup's recorded
			// size is the length, so an archive that ends short is cut off
			// instead of passing as a whole backup.
			var meta supBackup
			if err := b.call(r.Context(), http.MethodGet, "/v1/backups/"+id, "", nil, &meta); err != nil {
				fail(w, err)
				return
			}
			length = meta.Bytes
		}
	case rawRange != "" && status == http.StatusPartialContent:
		got = res.Header.Get("Content-Range")
		actual, total, ok := parseContentRange(got)
		want, fits := requested.within(total)
		if !ok || !fits || actual != want || (length >= 0 && length != actual.length()) {
			problem(w, http.StatusBadGateway, "supervisor_error", "the supervisor sent an invalid Content-Range or Content-Length")
			return
		}
		length = actual.length()
	case rawRange != "" && status == http.StatusOK:
		// An older supervisor ignores Range and sends the whole archive. Keep
		// one copy and answer this range and later ones from it. A range past
		// the end is refused first, so it saves no copy.
		var meta supBackup
		if err := b.call(r.Context(), http.MethodGet, "/v1/backups/"+id, "", nil, &meta); err != nil {
			fail(w, err)
			return
		}
		if _, fits := requested.within(meta.Bytes); !fits {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", meta.Bytes))
			problem(w, http.StatusRequestedRangeNotSatisfiable, "range_not_satisfiable", fmt.Sprintf("the archive has %d bytes", meta.Bytes))
			return
		}
		copied, sums, err := b.keepLegacyCopy(r.Context(), id, meta, body, requested.fromStart())
		if errors.Is(err, errLegacyCopyShort) {
			problem(w, http.StatusBadGateway, "response_incomplete", "the supervisor sent less of the archive than its record says")
			return
		}
		if err != nil {
			fail(w, err)
			return
		}
		defer copied.Close()
		if !b.serveCopyRange(w, r, p, id, copied, b.legacyCopyPath(id), requested, sums) {
			fail(w, errKeptCopyChanged)
		}
		return
	default:
		problem(w, http.StatusBadGateway, "supervisor_error", fmt.Sprintf("the supervisor answered the download with HTTP %d", status))
		return
	}
	if err := b.record(r.Context(), p, "backup", id, "downloaded", got); err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+id+`.tgbk"`)
	w.Header().Set("Accept-Ranges", "bytes")
	if length >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	}
	if status == http.StatusPartialContent {
		w.Header().Set("Content-Range", got)
	}
	w.WriteHeader(status)
	n, err := io.Copy(w, body)
	if err != nil || length >= 0 && n != length {
		panic(http.ErrAbortHandler)
	}
}

// --- destinations ---

var destinationKinds = map[string]string{"local_path": "path", "network_path": "path", "s3": "s3", "sftp": "sftp"}

func destinationJSON(d supDestination) map[string]any {
	kind := d.Label
	if kind == "" {
		kind = map[string]string{"path": "network_path"}[d.Kind]
		if kind == "" {
			kind = d.Kind
		}
	}
	by := d.CreatedBy
	if by == "" {
		by = string(domain.SystemUserID)
	}
	name := d.Name
	if name == "" {
		name = d.ID
	}
	return map[string]any{"id": d.ID, "created_at": d.CreatedAt, "created_by": by, "updated_at": d.UpdatedAt,
		"kind": kind, "name": name, "retention_days": d.RetentionDays}
}

type destinationWrite struct {
	Kind          *string        `json:"kind"`
	Name          *string        `json:"name"`
	RetentionDays *int           `json:"retention_days"`
	Settings      map[string]any `json:"settings"`
}

// apply validates a write and lays it over d. A create needs kind, name and
// retention_days; an edit may leave any of them out.
func (in destinationWrite) apply(d *supDestination, create bool) error {
	if create && (in.Kind == nil || in.Name == nil || in.RetentionDays == nil) {
		return domain.Invalid("body", "kind, name, and retention_days are required")
	}
	if in.Kind != nil {
		k, ok := destinationKinds[*in.Kind]
		if !ok {
			return domain.Invalid("kind", "kind is local_path, network_path, s3, or sftp")
		}
		if !create && k != d.Kind {
			return domain.Invalid("kind", "a destination's kind cannot change; add a new destination")
		}
		d.Kind, d.Label = k, *in.Kind
	}
	if in.Name != nil {
		if strings.TrimSpace(*in.Name) == "" {
			return domain.Invalid("name", "name is required")
		}
		d.Name = strings.TrimSpace(*in.Name)
	}
	if in.RetentionDays != nil {
		if *in.RetentionDays < 1 {
			return domain.Invalid("retention_days", "retention_days is at least 1")
		}
		d.RetentionDays = *in.RetentionDays
	}
	str := func(k string, v any) (string, error) {
		s, ok := v.(string)
		if !ok {
			return "", domain.Invalid("settings."+k, "must be a string")
		}
		return s, nil
	}
	for k, v := range in.Settings {
		var err error
		switch k {
		case "path":
			d.Path, err = str(k, v)
		case "endpoint":
			d.Endpoint, err = str(k, v)
		case "region":
			d.Region, err = str(k, v)
		case "bucket":
			d.Bucket, err = str(k, v)
		case "prefix":
			d.Prefix, err = str(k, v)
		case "access_key":
			d.AccessKey, err = str(k, v)
		case "secret_key":
			d.SecretKey, err = str(k, v)
		case "host":
			d.Host, err = str(k, v)
		case "user":
			d.User, err = str(k, v)
		case "identity_file":
			d.IdentityFile, err = str(k, v)
		case "known_hosts":
			d.KnownHosts, err = str(k, v)
		case "remote_path":
			d.RemotePath, err = str(k, v)
		case "port":
			n, ok := v.(float64)
			if !ok || n != float64(int(n)) || n < 1 || n > 65535 {
				return domain.Invalid("settings.port", "port is a whole number from 1 to 65535")
			}
			d.Port = int(n)
		default:
			return domain.Invalid("settings."+k, "unknown setting")
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (b *backups) destinations(ctx context.Context) ([]supDestination, error) {
	var got struct {
		Destinations []supDestination `json:"destinations"`
	}
	if err := b.call(ctx, http.MethodGet, "/v1/backup-destinations", "", nil, &got); err != nil {
		return nil, err
	}
	return got.Destinations, nil
}

func (b *backups) destination(ctx context.Context, id string) (supDestination, error) {
	all, err := b.destinations(ctx)
	if err != nil {
		return supDestination{}, err
	}
	for _, d := range all {
		if d.ID == id {
			return d, nil
		}
	}
	return supDestination{}, domain.NotFound("backup destination")
}

func (b *backups) listDestinations(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	all, err := b.destinations(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	data := make([]map[string]any, 0, len(all))
	for _, d := range all {
		data = append(data, destinationJSON(d))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": page(len(data))})
}

func (b *backups) getDestination(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	d, err := b.destination(r.Context(), r.PathValue("destination_id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, destinationJSON(d))
}

func decodeStrict(r *http.Request, dst any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return domain.Invalid("body", "request body must be a JSON object with the documented fields")
	}
	return nil
}

func (b *backups) createDestination(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	var in destinationWrite
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.NewID()
	if err != nil {
		fail(w, err)
		return
	}
	now := b.now().UTC().Format(time.RFC3339Nano)
	d := supDestination{ID: string(id), CreatedBy: string(p.UserID), CreatedAt: now, UpdatedAt: now}
	if err := in.apply(&d, true); err != nil {
		writeErr(w, err)
		return
	}
	var saved supDestination
	if err := b.audited(r.Context(), p, "create backup destination "+d.ID, func() error {
		return b.call(r.Context(), http.MethodPost, "/v1/backup-destinations", "application/json", jsonBody(d), &saved)
	}, func(ctx context.Context) error {
		return b.record(ctx, p, "backup_destination", saved.ID, "created", d.Label+" "+d.Name)
	}); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, destinationJSON(saved))
}

func (b *backups) updateDestination(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	var in destinationWrite
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	d, err := b.destination(r.Context(), r.PathValue("destination_id"))
	if err != nil {
		fail(w, err)
		return
	}
	before := destinationJSON(d)
	if err := in.apply(&d, false); err != nil {
		writeErr(w, err)
		return
	}
	d.UpdatedAt = b.now().UTC().Format(time.RFC3339Nano)
	var saved supDestination
	if err := b.audited(r.Context(), p, "update backup destination "+d.ID, func() error {
		return b.call(r.Context(), http.MethodPost, "/v1/backup-destinations", "application/json", jsonBody(d), &saved)
	}, func(ctx context.Context) error {
		after := destinationJSON(saved)
		for _, f := range []string{"name", "retention_days"} {
			if fmt.Sprint(before[f]) != fmt.Sprint(after[f]) {
				if _, err := b.app.Audit.Record(ctx, p, audit.Change{Entity: "backup_destination", EntityID: domain.ID(saved.ID),
					Field: f, Old: fmt.Sprint(before[f]), New: fmt.Sprint(after[f])}); err != nil {
					return err
				}
			}
		}
		if len(in.Settings) > 0 {
			// Settings can hold credentials; the row names the change, not the values.
			return b.record(ctx, p, "backup_destination", saved.ID, "settings", "changed")
		}
		return nil
	}); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, destinationJSON(saved))
}

func (b *backups) removeDestination(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	id := r.PathValue("destination_id")
	if strings.ContainsAny(id, "/?#") || id == "" {
		writeErr(w, domain.NotFound("backup destination"))
		return
	}
	if err := b.audited(r.Context(), p, "delete backup destination "+id, func() error {
		return b.call(r.Context(), http.MethodDelete, "/v1/backup-destinations/"+id, "", nil, nil)
	}, func(ctx context.Context) error {
		return b.record(ctx, p, "backup_destination", id, "deleted", "true")
	}); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// testDestination writes and reads a probe on the destination. The result,
// either way, is recorded.
func (b *backups) testDestination(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	d, err := b.destination(r.Context(), r.PathValue("destination_id"))
	if err != nil {
		fail(w, err)
		return
	}
	// The test writes and removes a probe on the destination. A failed probe is the
	// test's result, recorded as such, not a refused request.
	var terr error
	if err := b.audited(r.Context(), p, "test backup destination "+d.ID, func() error {
		terr = b.call(r.Context(), http.MethodPost, "/v1/backup-destinations/"+d.ID+"/test", "", nil, nil)
		return nil
	}, func(ctx context.Context) error {
		result := "ok"
		if terr != nil {
			result = "failed"
		}
		return b.record(ctx, p, "backup_destination", d.ID, "tested", result)
	}); err != nil {
		fail(w, err)
		return
	}
	if terr != nil {
		var se *supError
		if errors.As(terr, &se) {
			problem(w, http.StatusUnprocessableEntity, "validation_failed", "the destination test failed: "+se.Message)
			return
		}
		fail(w, terr)
		return
	}
	writeJSON(w, http.StatusOK, destinationJSON(d))
}

// --- uploads and restores ---

func restoreJSON(rec supRestore, by string) map[string]any {
	status := rec.Status
	switch status {
	case "completed", "failed":
	default:
		status = "running"
	}
	if by == "" {
		by = rec.RequestedBy
	}
	if by == "" {
		by = string(domain.SystemUserID)
	}
	var backup any
	if rec.BackupID != "" {
		backup = rec.BackupID
	}
	out := map[string]any{"id": rec.ID, "created_at": rec.Started.UTC(), "created_by": by, "backup_id": backup,
		"status": status, "error": rec.Error, "interrupts_users": true}
	if len(rec.Reenter) > 0 {
		out["reenter"] = labelReenter(rec.Reenter)
	}
	if len(rec.ModuleData) > 0 {
		out["module_data"] = rec.ModuleData
	}
	if len(rec.ModulesStopped) > 0 {
		out["modules_stopped"] = rec.ModulesStopped
	}
	return out
}

// labelReenter shows the supervisor's "Setting: <key>" lines with the setting's label.
func labelReenter(lines []string) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = line
		if key, ok := strings.CutPrefix(line, "Setting: "); ok {
			if label := settings.LabelOf(key); label != key {
				out[i] = "Setting: " + label + " (" + key + ")"
			}
		}
	}
	return out
}

// restoreWarning is the backups.restore_warning_minutes definition, whose range
// bounds a request's warning_minutes too.
func restoreWarning() settings.Definition {
	for _, d := range settings.Definitions() {
		if d.Key == "backups.restore_warning_minutes" {
			return d
		}
	}
	return settings.Definition{}
}

// fieldError is a 422 validation_failed that names its field, as the restore
// checks answer.
type fieldError struct{ api *domain.APIError }

func (e fieldError) Error() string { return e.api.Error() }

func fieldInvalid(field, msg string) error {
	return fieldError{&domain.APIError{Code: "validation_failed", Message: msg, Field: field}}
}

// restoreRequest is a checked POST /api/v1/restores body.
type restoreRequest struct {
	src     restoreSource
	warning int
	reason  string
	held    bool // an upload the supervisor already holds as a stored backup
}

// restoreRequest reads and checks a restore request. Every check runs here, before
// anything is scheduled or started, so a bad request never interrupts users.
func (b *backups) restoreRequest(r *http.Request) (restoreRequest, error) {
	var in struct {
		BackupID       *string `json:"backup_id"`
		UploadToken    string  `json:"upload_token"`
		Passphrase     string  `json:"passphrase"`
		WarningMinutes *int    `json:"warning_minutes"`
		Reason         *string `json:"reason"`
	}
	if err := decodeStrict(r, &in); err != nil {
		return restoreRequest{}, err
	}
	invalid := func(msg string) error {
		return &supError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: msg}
	}
	backup := ""
	if in.BackupID != nil {
		backup = *in.BackupID
	}
	if (backup == "") == (in.UploadToken == "") {
		return restoreRequest{}, invalid("give one source: backup_id or upload_token")
	}
	if in.Passphrase == "" {
		return restoreRequest{}, invalid("passphrase is required")
	}
	out := restoreRequest{}
	if in.WarningMinutes != nil {
		def := restoreWarning()
		if n := int64(*in.WarningMinutes); n < def.Min || n > def.Max {
			return restoreRequest{}, fieldInvalid("warning_minutes", "warning_minutes is a whole number from 0 to 240")
		}
		out.warning = *in.WarningMinutes
	} else {
		n, err := b.app.intSetting(r.Context(), "backups.restore_warning_minutes")
		if err != nil {
			return restoreRequest{}, err
		}
		out.warning = n
	}
	if in.Reason != nil {
		out.reason = strings.TrimSpace(*in.Reason)
		// The reason users see with the countdown is a line, not a letter.
		if len([]rune(out.reason)) > 300 {
			return restoreRequest{}, fieldInvalid("reason", "reason is at most 300 characters")
		}
	}
	// The supervisor decrypts with this installation's passphrase; the admin
	// proves they hold it before users are interrupted.
	want, err := b.app.Settings.Get(r.Context(), "backups.passphrase")
	if err != nil {
		return restoreRequest{}, err
	}
	if want == "" || subtle.ConstantTimeCompare([]byte(in.Passphrase), []byte(want)) != 1 {
		return restoreRequest{}, invalid("the passphrase does not match this installation's backup passphrase")
	}
	if backup != "" {
		if !backupID.MatchString(backup) {
			return restoreRequest{}, invalid("backup_id is not a backup")
		}
		out.src = restoreSource{backup: backup, madeOf: backup}
	} else {
		if !uploadToken.MatchString(in.UploadToken) {
			return restoreRequest{}, invalid("upload_token is not an upload")
		}
		if _, err := b.restoreUploadPath(r.Context(), in.UploadToken); err != nil {
			return restoreRequest{}, err
		}
		out.src = restoreSource{upload: in.UploadToken}
		// The warning names the backup the restore will run as, by the same rule the
		// start uses: a stored backup with the same bytes first, then the upload's name.
		id, held, err := b.uploadIdentity(r.Context(), in.UploadToken)
		if err != nil {
			return restoreRequest{}, err
		}
		out.src.madeOf, out.held = id, held
	}
	if demo.Enabled {
		return restoreRequest{}, domain.Forbidden(demo.Unavailable)
	}
	if b.secret == "" {
		return restoreRequest{}, errNoSupervisor
	}
	return out, nil
}

// restoreUploadPath admits only a finished upload with committed receipt evidence.
func (b *backups) restoreUploadPath(ctx context.Context, token string) (string, error) {
	if !uploadToken.MatchString(token) {
		return "", &supError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "upload_token is not an upload"}
	}
	base := filepath.Join(b.uploads, token)
	if err := b.settleUpload(ctx, base); err != nil {
		return "", err
	}
	path := base + uploadedArchiveSuffix
	st, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		legacy := base + ".tgbk"
		if info, legacyErr := os.Stat(legacy); legacyErr == nil && info.Mode().IsRegular() {
			return legacy, nil
		}
	}
	ready, readyErr := b.uploadReady(ctx, base)
	if readyErr != nil {
		return "", readyErr
	}
	if !ready {
		return "", &supError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "the upload is not finished; send its remaining chunks first"}
	}
	if err != nil || !st.Mode().IsRegular() {
		return "", &supError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "upload_token is not an upload"}
	}
	return path, nil
}

// checkUpload reads an uploaded archive through with this installation's passphrase
// and holds it to the supervisor's own restore checks (format, backup id, dump and
// file checksums, field key) and its admission refusal, so a file the restore would
// refuse is refused before a countdown is set. Nothing is written.
func (b *backups) checkUpload(ctx context.Context, token, id string) error {
	pass, err := b.app.Settings.Get(ctx, "backups.passphrase")
	if err != nil {
		return err
	}
	path, err := b.restoreUploadPath(ctx, token)
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var caps struct {
		MaxImportBytes *int64 `json:"max_import_bytes"`
	}
	if err := b.call(ctx, http.MethodGet, "/v1/restores/hold", "", nil, &caps); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if caps.MaxImportBytes == nil {
		return domain.Conflict("Update the supervisor before scheduling an upload so its restore size limit can be verified.")
	}
	if info.Size() > *caps.MaxImportBytes {
		return domain.Invalid("upload_token", "this archive exceeds the supervisor's restore size limit")
	}
	man, err := supervisor.CheckArchive(ctxReader{ctx, f}, id, pass)
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	switch {
	case err == nil:
		if supervisor.AdmitManifest(man, true) != nil {
			return domain.Invalid("upload_token", "this backup holds files in an older layout that Togavsu can't restore; upload a backup made since")
		}
		return nil
	case man.ID != "" && man.ID != id:
		return domain.Invalid("upload_token", "this file holds a different backup than its name says; upload it again under the name it was made with")
	default:
		// The supervisor reports a file it can't read as a damaged archive too.
		return domain.Invalid("upload_token", "this file is damaged or isn't a backup of this installation; upload the backup file again")
	}
}

// checkStored reads a stored backup's archive from the supervisor and holds it to
// the same restore checks as checkUpload, so a missing or damaged archive is refused
// before a countdown is set. Nothing is written.
func (b *backups) checkStored(ctx context.Context, id string) error {
	pass, err := b.app.Settings.Get(ctx, "backups.passphrase")
	if err != nil {
		return err
	}
	res, err := b.send(ctx, http.MethodGet, "/v1/backups/"+id+"/archive", "", nil, nil)
	if err != nil {
		var se *supError
		switch {
		case errors.As(err, &se) && se.Status == http.StatusNotFound:
			return domain.Invalid("backup_id", "this backup's file is missing; choose another backup")
		case errors.As(err, &se) && se.Status == http.StatusUnprocessableEntity:
			// The supervisor found the stored file doesn't match its checksum.
			return domain.Invalid("backup_id", "this backup is damaged or won't open with this installation's passphrase; choose another backup")
		}
		return err
	}
	defer res.Body.Close()
	man, err := supervisor.CheckArchive(ctxReader{ctx, res.Body}, id, pass)
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	if err != nil {
		return domain.Invalid("backup_id", "this backup is damaged or won't open with this installation's passphrase; choose another backup")
	}
	if supervisor.AdmitManifest(man, true) != nil {
		return domain.Invalid("backup_id", "this backup holds files in an older layout that Togavsu can't restore; choose another backup")
	}
	return nil
}

// uploadIdentity is the backup an upload restores as: the backup the supervisor
// holds byte for byte as the upload (held true), else the name the upload was given.
// With neither, the error names what the admin must do. Scheduling and starting both
// use it, so the countdown names the backup the supervisor restores.
func (b *backups) uploadIdentity(ctx context.Context, token string) (id string, held bool, err error) {
	path, err := b.restoreUploadPath(ctx, token)
	if err != nil {
		return "", false, err
	}
	sum, err := fileSHA(ctx, path)
	if err != nil {
		return "", false, err
	}
	var list struct {
		Backups []supBackup `json:"backups"`
	}
	if err := b.call(ctx, http.MethodGet, "/v1/backups", "", nil, &list); err != nil {
		return "", false, err
	}
	for _, m := range list.Backups {
		if m.SHA256 == sum && !m.Deleting {
			return m.ID, true, nil
		}
	}
	raw, rerr := os.ReadFile(filepath.Join(b.uploads, token+".id"))
	if name := strings.TrimSpace(string(raw)); rerr == nil && backupID.MatchString(name) {
		for _, m := range list.Backups {
			if m.ID == name {
				return "", false, domain.Conflict("A different archive already occupies this backup ID. Check the stored backup before scheduling a restore.")
			}
		}
		return name, false, nil
	}
	return "", false, domain.Invalid("backup_id", "this installation does not hold the archive; upload it again with backup_id set to its file name")
}

// createRestore starts a restore at once (warning_minutes 0, 201) or sets it to
// start after every signed-in user gets a countdown (202). One restore may wait
// or be starting at a time. A repeated Idempotency-Key with the same body gets the
// first answer and sets or starts nothing (restoreKeys).
func (b *backups) createRestore(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	raw, err := keyedBody(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	did := func(req string) (int, any, bool, error) {
		// The earlier run's answer was lost: its process stopped, maybe because the
		// restore it started restarted it, or the supervisor's reply never came. Only
		// a restore the supervisor took under that run's own request id is its answer.
		rec, ok, err := b.restoreByRequest(r.Context(), req)
		if err != nil || !ok {
			// Not taken: a countdown it set went with that process. Run it again.
			return 0, nil, false, err
		}
		// The durable key already verified this exact request body. Consume
		// its upload even if a restart lost the in-memory pendingRestore.
		var source struct {
			Token string `json:"upload_token"`
		}
		if json.Unmarshal(raw, &source) == nil && uploadToken.MatchString(source.Token) {
			b.removeUpload(source.Token)
		}
		b.sched.adopt(p, rec)
		return http.StatusCreated, restoreJSON(rec, string(p.UserID)), true, nil
	}
	var pre *sourceCheck
	if key != "" {
		// Check durable responses, conflicts and interrupted starts before
		// touching the archive. Release both locks during validation so that
		// a call-off can proceed. The committing pass rechecks under lock.
		status, out, err := b.keys.do(r.Context(), b, p, "createRestore", key, raw, nil, did)
		if !errors.Is(err, errRestoreNeedsCheck) {
			if err != nil {
				restoreFail(w, err)
			} else {
				writeJSON(w, status, out)
			}
			return
		}
		pre = b.precheck(r, raw)
	}
	status, out, err := b.keys.do(r.Context(), b, p, "createRestore", key, raw, func(req string) (int, any, error) {
		r.Body = io.NopCloser(bytes.NewReader(raw))
		return b.makeRestore(r, p, req, pre)
	}, did)
	if err != nil {
		restoreFail(w, err)
		return
	}
	writeJSON(w, status, out)
}

// sourceCheck is a keyed restore's archive check, made before it waits its turn.
type sourceCheck struct {
	src  restoreSource
	held bool
	err  error
}

// of tells whether c checked the archive req restores.
func (c *sourceCheck) of(req restoreRequest) bool {
	return c.src == req.src && c.held == req.held
}

// precheck reads raw as createRestore's body and checks the archive a countdown
// would use. nil means nothing was checked: the body is refused later, or the
// restore starts at once and the supervisor checks it.
func (b *backups) precheck(r *http.Request, raw []byte) *sourceCheck {
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(raw))
	req, err := b.restoreRequest(r2)
	var immediate int // zero warning means the restore starts immediately
	if err != nil || req.warning == immediate {
		return nil
	}
	return &sourceCheck{src: req.src, held: req.held, err: b.checkSource(r.Context(), req)}
}

// checkSource checks that the archive req restores passes the supervisor's restore
// checks now, so users are never warned about a restore that can't run.
func (b *backups) checkSource(ctx context.Context, req restoreRequest) error {
	if req.src.backup != "" {
		if err := b.heldBackup(ctx, req.src.backup); err != nil {
			return err
		}
		if err := b.checkStored(ctx, req.src.backup); err != nil {
			return err
		}
	}
	if req.src.upload != "" && req.held {
		// The upload has a stored backup's bytes: that backup's check is its check.
		return b.checkStored(ctx, req.src.madeOf)
	}
	if req.src.upload != "" {
		return b.checkUpload(ctx, req.src.upload, req.src.madeOf)
	}
	return nil
}

const unknownRestoreMessage = "The restore may have started. Check restore history before submitting another restore. Do not repeat it while the outcome is unknown."

// restoreFail writes a restore write's error: a field the body got wrong, or fail's.
func restoreFail(w http.ResponseWriter, err error) {
	var un errUnsettled
	if errors.As(err, &un) {
		problem(w, http.StatusBadGateway, "restore_outcome_unknown", "The restore may already be underway. Check restore history. To reconcile, repeat the same request with the original Idempotency-Key (idempotency_key in MCP). Do not use another key.")
		return
	}
	var fe fieldError
	if errors.As(err, &fe) {
		writeProblem(w, http.StatusUnprocessableEntity, fe.api)
		return
	}
	fail(w, err)
}

// makeRestore is createRestore's one run: it sets the restore waiting or starts it.
// reqID is the request id the supervisor gets with the restore, so a retry can ask
// what it did.
func (b *backups) makeRestore(r *http.Request, p domain.Principal, reqID string, pre *sourceCheck) (int, any, error) {
	// A restore that can't take the slot is refused before the body's slow checks,
	// like hashing or decrypting an upload, hold up a call-off behind it.
	b.sched.settle(r.Context())
	if err := b.sched.vacant(); err != nil {
		return 0, nil, err
	}
	// Archives left by a core that stopped during its countdown go once their
	// restore can no longer start, not only when this core starts.
	b.sweepFormUploads()
	req, err := b.restoreRequest(r)
	if err != nil {
		return 0, nil, err
	}
	b.sched.settle(r.Context())
	if err := b.sched.supervisorBusy(r.Context()); err != nil {
		return 0, nil, err
	}
	// A core-only update leaves the previous supervisor in place. Preserve its
	// immediate, unkeyed restore path. Never replay an uncertain submission.
	if req.warning > 0 || r.Header.Get("Idempotency-Key") != "" {
		if err := b.requireRestoreLookup(r.Context()); err != nil {
			return 0, nil, err
		}
	}
	now := b.now()
	owned, _ := r.Context().Value(formUploadKey{}).(bool)
	pend := &pendingRestore{src: req.src, formOwned: owned && req.src.upload != "", by: p, createdAt: now,
		startsAt: now.Add(time.Duration(req.warning) * time.Minute), warning: req.warning, reason: req.reason, reqID: reqID}
	if req.warning > 0 {
		// The archive the restore will use must pass the supervisor's restore checks
		// now, so users are never warned about a restore that can't run. The
		// supervisor checks it again when the countdown ends.
		if pre != nil && pre.of(req) {
			if pre.err != nil {
				return 0, nil, pre.err
			}
		} else if err := b.checkSource(r.Context(), req); err != nil {
			return 0, nil, err
		}
		// The slot is held, not shown or armed, until the audit row commits: a
		// restore the audit log can't record never waits and never starts.
		if err := b.sched.reserve(pend); err != nil {
			return 0, nil, err
		}
		// Nobody is warned about a restore that couldn't start for want of its copy.
		if err := b.restoreAuditReady(r.Context()); err != nil {
			b.sched.release(pend)
			return 0, nil, err
		}
		if err := b.recordRestore(r.Context(), p, req.src.entity(), "schedule_requested", req.src.desc()); err != nil {
			b.sched.release(pend)
			return 0, nil, err
		}
		outcome := "schedule_failed"
		defer func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), domain.RestoreAuditRetryLimit)
			defer cancel()
			if err := b.recordRestore(ctx, p, req.src.entity(), outcome, req.src.desc()); err != nil {
				log.Printf("backups: could not record restore schedule outcome %s: %v", outcome, err)
			}
		}()
		if pend.formOwned {
			due := b.formUploadDeadline(req.warning).UTC().Format(time.RFC3339Nano)
			// Written whole and renamed into place, so a sweep running beside this never
			// reads a mark that has no time yet and takes the archive.
			mark := filepath.Join(b.uploads, req.src.upload+formUploadMark)
			if err := os.WriteFile(mark+".tmp", []byte(due), 0o600); err != nil {
				b.sched.release(pend)
				return 0, nil, err
			}
			if err := os.Rename(mark+".tmp", mark); err != nil {
				b.sched.release(pend)
				return 0, nil, err
			}
		}
		if req.src.backup != "" || req.held {
			pend.pinned = req.src.madeOf
			if pend.reqID == "" {
				pend.reqID = newRequestID()
			}
			until := b.now().Add(time.Duration(req.warning)*time.Minute + restoreStartTimeout())
			if err := b.reserveSource(r.Context(), pend, until); err != nil {
				b.sched.release(pend)
				return 0, nil, err
			}
		}
		if err := b.sched.arm(pend, func() error {
			return b.keys.prepareCountdown(reqID)
		}); err != nil {
			b.releaseSource(pend)
			b.dropFormUpload(pend)
			return 0, nil, err
		}
		outcome = "scheduled"
		return http.StatusAccepted, pend.json(), nil
	}
	if err := b.sched.claim(); err != nil {
		return 0, nil, err
	}
	if reqID == "" {
		reqID = newRequestID()
	}
	pend.reqID = reqID
	rec, err := b.startRestore(withRestoreRequest(r.Context(), reqID), p, req.src)
	var un errUnsettled
	if errors.As(err, &un) {
		// An unkeyed request has a fresh ID, so the gate refusal cannot
		// belong to a replay racing a previously accepted submission.
		if r.Header.Get("Idempotency-Key") == "" && codedRestoreRefusal(un.err) {
			b.sched.started(nil, "")
			return 0, nil, un.err
		}
		// The supervisor may be restoring: hold the slot as running until it says.
		pend.unkeyed = r.Header.Get("Idempotency-Key") == ""
		b.sched.unsureStart(pend)
		if r.Header.Get("Idempotency-Key") == "" {
			return 0, nil, &supError{Status: http.StatusBadGateway, Code: "restore_outcome_unknown",
				Message: unknownRestoreMessage}
		}
		return 0, nil, err
	}
	if err != nil {
		b.sched.started(nil, "")
		return 0, nil, err
	}
	b.sched.started(pend, rec.ID)
	return http.StatusCreated, restoreJSON(rec, string(p.UserID)), nil
}

// startRestore asks the supervisor to restore src now, as p: the path an immediate
// restore takes, and the one a countdown takes when it ends. The restore replaces
// this database, so the audit row is written first.
func (b *backups) startRestore(ctx context.Context, p domain.Principal, src restoreSource) (supRestore, error) {
	// The supervisor may have changed since a countdown was admitted.
	actor, _ := ctx.Value(restoreActorKey{}).(restoreActor)
	if !actor.scheduledAt.IsZero() {
		if err := b.requireRestoreLookup(ctx); err != nil {
			return supRestore{}, err
		}
	}
	if err := b.syncPassphrase(ctx); err != nil {
		return supRestore{}, err
	}
	if err := b.recordRestoreStart(ctx, p, src.entity(), src.desc()); err != nil {
		return supRestore{}, err
	}
	req := restoreRequestOf(ctx)
	if req == "" {
		req = newRequestID()
		ctx = withRestoreRequest(ctx, req)
	}
	a, _ := ctx.Value(restoreActorKey{}).(restoreActor)
	a.by = string(p.UserID)
	ctx = context.WithValue(ctx, restoreActorKey{}, a)
	recordRefusal := func() {
		// Countdown restores record their refusal in the scheduler.
		if actor.scheduledAt.IsZero() {
			actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), domain.RestoreAuditRetryLimit)
			defer cancel()
			if err := b.recordRestore(actx, p, src.entity(), "did_not_start", "Supervisor declined the restore."); err != nil {
				log.Printf("backups: could not record immediate restore refusal: %v", err)
			}
		}
	}
	var rec supRestore
	var err error
	if src.backup != "" {
		err = b.call(ctx, http.MethodPost, "/v1/restores", "application/json", jsonBody(map[string]string{"backup_id": src.backup}), &rec)
	} else {
		rec, err = b.restoreUpload(ctx, src.upload)
	}
	if err != nil && admitUnsure(err) {
		// The answer was lost or the supervisor was busy, maybe with this same
		// request: ask what this request id did before calling it failed. The ask
		// keeps the caller's deadline; one that runs out leaves the key to ask again.
		got, ok, lerr := b.restoreByRequest(ctx, req)
		switch {
		case lerr == nil && ok:
			rec, err = got, nil
		case lerr == nil && codedRestoreRefusal(err):
			// The supervisor has confirmed that this request was never admitted.
			recordRefusal()
			return rec, err
		default:
			return rec, errUnsettled{err}
		}
	}
	if err != nil {
		recordRefusal()
	}
	if err == nil && src.backup == "" {
		b.removeUpload(src.upload)
	}
	return rec, err
}

func codedRestoreRefusal(err error) bool {
	var refusal *supError
	return errors.As(err, &refusal) && refusal.Code != "" && (refusal.Status == http.StatusConflict || refusal.Status == http.StatusRequestEntityTooLarge)
}

// admitUnsure tells whether a failed restore POST may still have started a restore:
// anything but the supervisor's own refusal of the request as written.
func admitUnsure(err error) bool {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		// No connection was established, so the supervisor never saw the POST.
		return false
	}
	var se *supError
	if errors.As(err, &se) {
		switch se.Status {
		case http.StatusBadRequest, http.StatusNotFound, http.StatusUnprocessableEntity, http.StatusForbidden, http.StatusUnauthorized:
			return false
		}
	}
	var fe fieldError
	var ae *domain.APIError
	return !errors.As(err, &fe) && !errors.As(err, &ae)
}

// requireRestoreLookup verifies the running supervisor before admitting a new
// restore. An old supervisor can ignore the request ID and cannot safely
// reconcile an uncertain POST. Merely having a new core is not sufficient.
func (b *backups) requireRestoreLookup(ctx context.Context) error {
	var caps struct {
		RequestLookup bool `json:"request_lookup"`
	}
	if err := b.call(ctx, http.MethodGet, "/v1/restores/hold", "", nil, &caps); err != nil {
		return err
	}
	if !caps.RequestLookup {
		return domain.Conflict("Update the supervisor for scheduled or keyed restores. For a new emergency restore, set the warning to 0 and omit Idempotency-Key. Never repeat a request with an unknown outcome.")
	}
	return nil
}

// restoreByRequest finds the restore the supervisor took under request id req. The
// supervisor looks it up in memory and its journal as well as its ledger, so a
// restore still running whose ledger line was never written is found. A negative
// answer is authoritative only when the supervisor explicitly echoes the lookup.
func (b *backups) restoreByRequest(ctx context.Context, req string) (supRestore, bool, error) {
	return b.lookupSubmission(ctx, req, nil)
}

func (b *backups) lookupSubmission(ctx context.Context, req string, pending *pendingRestore) (supRestore, bool, error) {
	if req == "" {
		return supRestore{}, false, nil
	}
	var got struct {
		Restores      []supRestore `json:"restores"`
		RequestLookup string       `json:"request_lookup"`
	}
	if err := b.call(ctx, http.MethodGet, "/v1/restores?request="+url.QueryEscape(req), "", nil, &got); err != nil {
		return supRestore{}, false, err
	}
	for _, rec := range got.Restores {
		if rec.Request == req {
			return rec, true, nil
		}
	}
	if got.RequestLookup != req {
		// An older supervisor has no request IDs. Only reconcile an unkeyed
		// immediate start with a matching, newly completed restore. Never
		// infer non-admission from an empty legacy history or replay a POST.
		if pending != nil && pending.unkeyed {
			id := pending.src.backup
			if id == "" {
				id = pending.src.madeOf
			}
			for _, item := range got.Restores {
				if id != "" && item.BackupID == id && item.ID != "" && item.Request == "" &&
					item.Started.After(pending.createdAt) && !item.Finished.Before(item.Started) &&
					(item.Status == "completed" || item.Status == "failed") {
					return item, true, nil
				}
			}
		}
		return supRestore{}, false, domain.Conflict("The supervisor could not confirm the outcome of this restore request. Update the supervisor before reconciling the restore; do not start it again while its outcome is unknown.")
	}
	return supRestore{}, false, nil
}

// restoreRequestKey carries a restore's request id to the supervisor calls that
// start it, which send it as the Togavsu-Request-Id header.
type restoreRequestKey struct{}

func withRestoreRequest(ctx context.Context, req string) context.Context {
	return context.WithValue(ctx, restoreRequestKey{}, req)
}

// restoreActor is who asked for a restore and, for a countdown, when it was set.
// startRestore sends both with the restore's request id.
type restoreActor struct {
	by          string
	scheduledAt time.Time
}

type restoreActorKey struct{}

// withRestoreScheduled marks a restore as the end of a countdown set at.
func withRestoreScheduled(ctx context.Context, at time.Time) context.Context {
	return context.WithValue(ctx, restoreActorKey{}, restoreActor{scheduledAt: at})
}

func restoreRequestOf(ctx context.Context) string {
	req, _ := ctx.Value(restoreRequestKey{}).(string)
	return req
}

// heldBackup checks that the supervisor holds stored backup id and isn't deleting it.
func (b *backups) heldBackup(ctx context.Context, id string) error {
	var meta supBackup
	err := b.call(ctx, http.MethodGet, "/v1/backups/"+id, "", nil, &meta)
	var se *supError
	if errors.As(err, &se) && se.Status == http.StatusNotFound {
		return &supError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "backup_id names no backup this installation holds"}
	}
	if err != nil {
		return err
	}
	if meta.Deleting {
		return &supError{Status: http.StatusUnprocessableEntity, Code: "validation_failed", Message: "that backup is being deleted"}
	}
	return nil
}

// restoreUpload restores an uploaded archive. One the supervisor already
// holds byte for byte (the admin downloaded it from this installation) is
// restored by its id. Any other is sent with its checksum sidecar, under the
// backup id it was uploaded with, to the supervisor's restore upload, which
// checks, decrypts and admits it.
func (b *backups) restoreUpload(ctx context.Context, token string) (supRestore, error) {
	path, err := b.restoreUploadPath(ctx, token)
	if err != nil {
		return supRestore{}, err
	}
	id, held, err := b.uploadIdentity(ctx, token)
	if err != nil {
		return supRestore{}, err
	}
	var rec supRestore
	if held {
		err := b.call(ctx, http.MethodPost, "/v1/restores", "application/json", jsonBody(map[string]string{"backup_id": id}), &rec)
		return rec, err
	}
	sum, err := fileSHA(ctx, path)
	if err != nil {
		return supRestore{}, err
	}
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		err := func() error {
			part, err := mw.CreateFormFile("checksum", id+".sha256")
			if err != nil {
				return err
			}
			if _, err := io.WriteString(part, sum+"\n"); err != nil {
				return err
			}
			part, err = mw.CreateFormFile("archive", id+".tgbk")
			if err != nil {
				return err
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			if _, err := io.Copy(part, f); err != nil {
				return err
			}
			return mw.Close()
		}()
		pw.CloseWithError(err)
	}()
	err = b.call(ctx, http.MethodPost, "/v1/restores/upload", mw.FormDataContentType(), pr, &rec)
	_ = pr.Close()
	return rec, err
}

func fileSHA(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	// Reading a large archive stops between chunks once ctx ends, as at shutdown.
	if _, err := io.Copy(h, ctxReader{ctx, f}); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ctxReader stops a read once ctx ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

var restoreID = regexp.MustCompile(`^restore-[0-9]{8}T[0-9]{6}Z-[0-9a-f]{16}$`)

func (b *backups) getRestore(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	id := r.PathValue("restore_id")
	if !restoreID.MatchString(id) {
		writeErr(w, domain.NotFound("restore"))
		return
	}
	var rec supRestore
	if err := b.call(r.Context(), http.MethodGet, "/v1/restores/"+id, "", nil, &rec); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, restoreJSON(rec, ""))
}

func (b *backups) listRestores(w http.ResponseWriter, r *http.Request) {
	if _, ok := b.admin(w, r); !ok {
		return
	}
	var got struct {
		Restores []supRestore `json:"restores"`
	}
	if err := b.call(r.Context(), http.MethodGet, "/v1/restores", "", nil, &got); err != nil {
		fail(w, err)
		return
	}
	data := make([]map[string]any, 0, len(got.Restores))
	for _, rec := range got.Restores {
		data = append(data, restoreJSON(rec, ""))
	}
	writeJSON(w, http.StatusOK, map[string]any{"data": data, "page": page(len(data))})
}

// --- the supervisor's file bytes ---

func (b *backups) supervisor(r *http.Request) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && b.secret != "" && subtle.ConstantTimeCompare([]byte(token), []byte(b.secret)) == 1
}

// exportFiles streams every file version and rendition, Markdown copies
// included, from every backend the backup covers (files.ExportBytes). The
// trailer says the stream is whole; a failure part way cannot change the
// status already sent, so the supervisor refuses a stream without it.
func (b *backups) exportFiles(w http.ResponseWriter, r *http.Request) {
	if !b.supervisor(r) {
		writeErr(w, domain.Unauthenticated("the supervisor token is required"))
		return
	}
	w.Header().Set("Trailer", exportTrailer)
	w.Header().Set("Content-Type", "application/x-tar")
	w.WriteHeader(http.StatusOK)
	_, err := b.app.Files.ExportBytes(r.Context(), domain.SystemPrincipal(), w, nil)
	if err != nil {
		w.Header().Set(exportTrailer, "failed")
		return
	}
	w.Header().Set(exportTrailer, "complete")
}

// importFiles takes an export back after a restore: each object goes where
// the restored database says it lives and is checked there (files.RestoreBytes).
func (b *backups) importFiles(w http.ResponseWriter, r *http.Request) {
	if !b.supervisor(r) {
		writeErr(w, domain.Unauthenticated("the supervisor token is required"))
		return
	}
	rep, err := b.app.Files.RestoreBytes(r.Context(), domain.SystemPrincipal(), r.Body)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, "files_not_restored", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// --- module quiesce for the supervisor's backups ---

// quiesceRequest is the supervisor's quiesce or resume call.
type quiesceRequest struct {
	Action  string   `json:"action"`
	Backup  string   `json:"backup"`
	Modules []string `json:"modules"`
}

// quiesceModules asks the listed modules to finish their writes and report quiet,
// or tells them to resume (modules.Service.Quiesce). It answers once every module
// has answered, with no time limit: a module that is still writing a file holds the
// call until the file is done.
func (b *backups) quiesceModules(w http.ResponseWriter, r *http.Request) {
	if !b.supervisor(r) {
		writeErr(w, domain.Unauthenticated("the supervisor token is required"))
		return
	}
	var in quiesceRequest
	if err := decode(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := modules.ValidateQuiesce(in.Action, in.Backup, in.Modules); err != nil {
		writeErr(w, err)
		return
	}
	out := []modules.QuiesceResult{}
	if b.app != nil && b.app.Modules != nil {
		got, err := b.app.Modules.Quiesce(r.Context(), in.Action, in.Backup, in.Modules)
		if err != nil {
			writeErr(w, err)
			return
		}
		out = append(out, got...)
	} else {
		// No module runtime: no module runs, so none has writes to finish.
		for _, id := range in.Modules {
			out = append(out, modules.QuiesceResult{Module: id, State: modules.QuiesceSkipped})
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"modules": out})
}
