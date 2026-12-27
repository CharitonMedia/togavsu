package supervisor

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// NewMux is the authenticated local API. /health is open so the container
// health check does not need the bearer token in process arguments.
func NewMux(token string, ops *Operations, log *slog.Logger) http.Handler {
	if log == nil {
		log = slog.New(ScrubHandler{Next: slog.NewTextHandler(io.Discard, nil)})
	}
	mux := http.NewServeMux()
	h := &handlers{ops: ops, log: log}
	mux.HandleFunc("GET /health", h.health)
	mux.HandleFunc("GET /v1/modules/capabilities", h.moduleCapabilities)
	mux.HandleFunc("POST /v1/updates", h.postUpdate)
	mux.HandleFunc("GET /v1/updates", h.listUpdates)
	mux.HandleFunc("POST /v1/modules/lease", h.postLease)
	mux.HandleFunc("PUT /v1/modules/{name}", h.putModule)
	mux.HandleFunc("DELETE /v1/modules/{name}", h.deleteModule)
	mux.HandleFunc("GET /v1/modules/{name}", h.getModule)
	mux.HandleFunc("GET /v1/modules/{name}/data", h.getModuleData)
	mux.HandleFunc("DELETE /v1/modules/{name}/data", h.deleteModuleData)
	mux.HandleFunc("POST /v1/modules/{name}/start", h.module("start"))
	mux.HandleFunc("POST /v1/modules/{name}/stop", h.module("stop"))
	mux.HandleFunc("POST /v1/modules/{name}/recover-prepared", h.recoverPreparedModule)
	mux.HandleFunc("POST /v1/backups", h.postBackup)
	mux.HandleFunc("GET /v1/backups", h.listBackups)
	mux.HandleFunc("GET /v1/backups/{id}/archive", h.downloadBackup)
	mux.HandleFunc("GET /v1/backups/{id}", h.getBackup)
	mux.HandleFunc("DELETE /v1/backups/{id}", h.deleteBackup)
	mux.HandleFunc("GET /v1/backups/{id}/check", h.checkBackup)
	mux.HandleFunc("PUT /v1/backups/{id}/pins/{holder}", h.pinBackup)
	mux.HandleFunc("DELETE /v1/backups/{id}/pins/{holder}", h.unpinBackup)
	mux.HandleFunc("POST /v1/backups/{id}/reservation", h.reserveRestore)
	mux.HandleFunc("POST /v1/backup-destinations", h.postDestination)
	mux.HandleFunc("GET /v1/backup-destinations", h.listDestinations)
	mux.HandleFunc("POST /v1/backup-destinations/{id}/test", h.testDestination)
	mux.HandleFunc("GET /v1/backup-destinations/{id}/backups", h.listDestinationBackups)
	mux.HandleFunc("DELETE /v1/backup-destinations/{id}", h.deleteDestination)
	mux.HandleFunc("POST /v1/restores", h.postRestore)
	mux.HandleFunc("POST /v1/restores/upload", h.postRestoreUpload)
	mux.HandleFunc("GET /v1/restores", h.listRestores)
	mux.HandleFunc("GET /v1/restores/hold", h.restoreHold)
	mux.HandleFunc("GET /v1/restores/{id}", h.getRestore)
	mux.HandleFunc("POST /v1/test-restores", h.postTestRestore)
	mux.HandleFunc("GET /v1/carryover-write-status", h.carryoverWriteStatus)
	mux.HandleFunc("GET /v1/carryovers", h.listCarryovers)
	mux.HandleFunc("GET /v1/carryovers/{id}", h.getCarryover)
	mux.HandleFunc("POST /v1/carryovers/{id}/bring-back", h.postCarryBringBack)
	mux.HandleFunc("GET /v1/carryovers/{id}/jobs/{job_id}", h.getCarryJob)
	mux.HandleFunc("POST /v1/carryovers/{id}/leave-out", h.postCarryLeaveOut)
	mux.HandleFunc("DELETE /v1/carryovers/{id}", h.deleteCarryover)
	return logging(log, authenticate(token, mux))
}

type handlers struct {
	ops *Operations
	log *slog.Logger

	leaseMu sync.Mutex
	leases  map[string]bool
}

func (h *handlers) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// moduleCapabilities advertises support before a core-only update applies a module migration.
func (h *handlers) moduleCapabilities(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]bool{"data_dir": true, "registry_login": true, "module_health": true})
}

// getModule reports one module container's health so the core can show starting,
// running, or failed after a start or a reconnect.
func (h *handlers) getModule(w http.ResponseWriter, r *http.Request) {
	rt, ok := h.ops.Runtime.(interface {
		ModuleHealth(context.Context, string) (ModuleHealth, error)
	})
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	health, err := rt.ModuleHealth(r.Context(), r.PathValue("name"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, health)
}

func (h *handlers) postUpdate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Force bool `json:"force"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	result, err := h.ops.Update(r.Context(), body.Force)
	if err != nil {
		status := 0
		writeAPI(w, err, result, &status)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (h *handlers) listUpdates(w http.ResponseWriter, _ *http.Request) {
	events, err := h.events("update")
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"updates": events})
}

// leaseHeader names the lease a lifecycle call runs under (postLease).
const leaseHeader = "X-Togavsu-Lease"

// changeModules takes the module lifecycle lock for one install, removal, start
// or stop, refusing as busy while a backup or restore works on module volumes. A
// call that carries a lease the core holds (postLease) runs under that lease.
func (h *handlers) changeModules(w http.ResponseWriter, r *http.Request) (func(), bool) {
	if id := r.Header.Get(leaseHeader); id != "" {
		h.leaseMu.Lock()
		held := h.leases[id]
		h.leaseMu.Unlock()
		if held {
			return func() {}, true
		}
	}
	c, ok := h.ops.Runtime.(interface{ TryChangeModules() (func(), bool) })
	if !ok {
		return func() {}, true
	}
	// A backup waiting on a module to finish its work holds the lock; the change
	// doesn't wait behind it (the core asks again while it is busy).
	h.ops.Store.StopPauseWaits("an admin changed a module")
	held, err := takeLocks(modulesAlone(c.TryChangeModules))
	if err != nil {
		writeErr(w, err)
		return nil, false
	}
	return held.release, true
}

// postLease takes the module lifecycle lock for a run of module steps the core
// makes together (an update's migration, version switch and new container; an
// uninstall's removals). It answers with the lease, then holds the lock until the
// core closes the request, so a core that goes away lets go of it too. Calls that
// carry the lease go ahead under it; no backup or restore starts meanwhile.
func (h *handlers) postLease(w http.ResponseWriter, r *http.Request) {
	// A lease is never taken under another one.
	r.Header.Del(leaseHeader)
	done, ok := h.changeModules(w, r)
	if !ok {
		return
	}
	defer done()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		writeErr(w, err)
		return
	}
	id := hex.EncodeToString(b)
	h.leaseMu.Lock()
	if h.leases == nil {
		h.leases = map[string]bool{}
	}
	h.leases[id] = true
	h.leaseMu.Unlock()
	defer func() {
		h.leaseMu.Lock()
		delete(h.leases, id)
		h.leaseMu.Unlock()
	}()
	writeJSON(w, http.StatusOK, map[string]string{"lease": id})
	_ = http.NewResponseController(w).Flush()
	<-r.Context().Done()
}

func (h *handlers) module(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if h.ops.Runtime == nil {
			writeErr(w, ErrNotFound)
			return
		}
		done, ok := h.changeModules(w, r)
		if !ok {
			return
		}
		defer done()
		var err error
		if action == "start" {
			err = h.ops.Runtime.StartModule(r.Context(), name)
		} else {
			err = h.ops.Runtime.StopModule(r.Context(), name)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"module": name, "status": action})
	}
}

// recoverPreparedModule starts only the exact existing deployment, without overriding
// a supervisor restore hold. The lifecycle lock covers the validation and start.
func (h *handlers) recoverPreparedModule(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rt, ok := h.ops.Runtime.(interface {
		RecoverPreparedModule(context.Context, ModuleDeployment) error
	})
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	var dep ModuleDeployment
	if err := decode(r, &dep); err != nil {
		writeErr(w, err)
		return
	}
	if err := dep.Validate(name); err != nil {
		writeErr(w, err)
		return
	}
	done, ok := h.changeModules(w, r)
	if !ok {
		return
	}
	defer done()
	if err := rt.RecoverPreparedModule(r.Context(), dep); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) moduleRuntime() (ModuleRuntime, bool) {
	rt, ok := h.ops.Runtime.(ModuleRuntime)
	return rt, ok
}

// putModule creates (or replaces) the module container from the manifest image and
// digest with the secrets mounted as files. Secrets never reach the log or response.
func (h *handlers) putModule(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	rt, ok := h.moduleRuntime()
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	var dep ModuleDeployment
	if err := decode(r, &dep); err != nil {
		writeErr(w, err)
		return
	}
	if err := dep.Validate(name); err != nil {
		writeErr(w, err)
		return
	}
	done, ok := h.changeModules(w, r)
	if !ok {
		return
	}
	defer done()
	if err := rt.DeployModule(r.Context(), dep); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"module": name, "version": dep.Version, "status": "created"})
}

func (h *handlers) deleteModule(w http.ResponseWriter, r *http.Request) {
	rt, ok := h.moduleRuntime()
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	done, ok := h.changeModules(w, r)
	if !ok {
		return
	}
	defer done()
	if err := rt.RemoveModule(r.Context(), r.PathValue("name")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// deleteModuleData removes the module's data volume. The core calls it only when an
// uninstall deletes the module's data, naming the backup the delete relies on
// (?backup=); a volume that backup holds no copy of is kept.
// getModuleData checks, without changing anything, that the named backup holds a
// copy of the module's files a restore can put back, so the core can check before
// it removes the module's container.
func (h *handlers) getModuleData(w http.ResponseWriter, r *http.Request) {
	md, ok := h.ops.Runtime.(ModuleData)
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	backup := r.URL.Query().Get("backup")
	if backup == "" {
		writeErr(w, fmt.Errorf("%w: name the backup that holds the module's files (backup)", ErrBadRequest))
		return
	}
	if err := h.ops.backupCoversModuleData(r.Context(), md, r.PathValue("name"), backup); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) deleteModuleData(w http.ResponseWriter, r *http.Request) {
	md, ok := h.ops.Runtime.(ModuleData)
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	backup := r.URL.Query().Get("backup")
	if backup == "" {
		writeErr(w, fmt.Errorf("%w: name the backup that holds the module's files (backup)", ErrBadRequest))
		return
	}
	done, ok := h.changeModules(w, r)
	if !ok {
		return
	}
	defer done()
	module := r.PathValue("name")
	if err := h.ops.backupCoversModuleData(r.Context(), md, module, backup); err != nil {
		writeErr(w, err)
		return
	}
	if err := md.RemoveModuleVolume(r.Context(), module); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) postBackup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason    string `json:"reason"`
		CreatedBy string `json:"created_by"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	if body.Reason == "" {
		body.Reason = reasonManual
	}
	meta, err := h.ops.CreateBackup(WithActor(r.Context(), body.CreatedBy), body.Reason)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, meta)
}

func (h *handlers) listBackups(w http.ResponseWriter, _ *http.Request) {
	all, err := h.ops.Store.List()
	if err != nil {
		writeErr(w, err)
		return
	}
	if all == nil {
		all = []BackupMeta{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": all})
}

func (h *handlers) getBackup(w http.ResponseWriter, r *http.Request) {
	meta, err := h.ops.Store.lookup(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, meta)
}

// archiveRange is the one Range form GET /v1/backups/{id}/archive reads:
// bytes=start-end or bytes=start-, a single range.
var archiveRange = regexp.MustCompile(`^bytes=([0-9]{1,19})-([0-9]{0,19})$`)

func (h *handlers) downloadBackup(w http.ResponseWriter, r *http.Request) {
	rg := r.Header.Get("Range")
	var m []string
	var start, end int64
	if rg != "" {
		m = archiveRange.FindStringSubmatch(rg)
		var err1, err2 error
		if m != nil {
			start, err1 = strconv.ParseInt(m[1], 10, 64)
			end = -1
			if m[2] != "" {
				end, err2 = strconv.ParseInt(m[2], 10, 64)
			}
		}
		if m == nil || err1 != nil || err2 != nil || (m[2] != "" && end < start) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid_range", "message": "Range must be bytes=start-end or bytes=start-"})
			return
		}
	}
	// Verify the complete archive for every request, including a nonzero range.
	f, meta, err := h.ops.Store.OpenArchive(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		writeErr(w, err)
		return
	}
	size := st.Size()
	if size != meta.Bytes {
		writeErr(w, ErrChecksum)
		return
	}
	status, length := http.StatusOK, size
	if m != nil {
		if start >= size {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
			writeJSON(w, http.StatusRequestedRangeNotSatisfiable, map[string]any{"error": "range_not_satisfiable",
				"message": fmt.Sprintf("the archive has %d bytes", size)})
			return
		}
		if end < 0 || end >= size {
			end = size - 1
		}
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			writeErr(w, err)
			return
		}
		status, length = http.StatusPartialContent, end-start+1
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=\""+meta.ID+".tgbk\"")
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(status)
	if _, err := io.CopyN(w, f, length); err != nil {
		panic(http.ErrAbortHandler)
	}
}

func (h *handlers) reserveRestore(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Request string    `json:"request"`
		Until   time.Time `json:"until"`
	}
	if err := decode(r, &in); err != nil || !restoreRequestID.MatchString(in.Request) {
		writeErr(w, fmtBad("reservation"))
		return
	}
	if err := h.ops.Store.reserveRestore(r.PathValue("id"), in.Request, in.Until); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) deleteBackup(w http.ResponseWriter, r *http.Request) {
	if err := h.ops.DeleteBackup(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkBackup opens the backup and checks every checksum without changing anything:
// 204 when a restore could use it, 409 backup_unreadable otherwise.
func (h *handlers) checkBackup(w http.ResponseWriter, r *http.Request) {
	if err := h.ops.CheckBackup(r.Context(), r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// pinBackup and unpinBackup add and drop a holder's pin. They run under the module
// lifecycle lock, the core's lease when it sends one, so a pin never changes while a
// backup delete or retention run reads it.
func (h *handlers) pinBackup(w http.ResponseWriter, r *http.Request) {
	h.changePin(w, r, h.ops.PinBackup)
}

func (h *handlers) unpinBackup(w http.ResponseWriter, r *http.Request) {
	h.changePin(w, r, h.ops.UnpinBackup)
}

func (h *handlers) changePin(w http.ResponseWriter, r *http.Request, change func(id, holder string) error) {
	done, ok := h.changeModules(w, r)
	if !ok {
		return
	}
	defer done()
	if err := change(r.PathValue("id"), r.PathValue("holder")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *handlers) postDestination(w http.ResponseWriter, r *http.Request) {
	var spec DestinationSpec
	if err := decode(r, &spec); err != nil {
		writeErr(w, err)
		return
	}
	if h.ops.Store.Book == nil {
		writeErr(w, errors.New("destinations are not configured"))
		return
	}
	saved, err := h.ops.Store.PutDestination(spec)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, saved.Public())
}

func (h *handlers) listDestinations(w http.ResponseWriter, _ *http.Request) {
	if h.ops.Store.Book == nil {
		writeJSON(w, http.StatusOK, map[string]any{"destinations": []DestinationSpec{}})
		return
	}
	specs, err := h.ops.Store.Book.Specs()
	if err != nil {
		writeErr(w, err)
		return
	}
	pub := make([]DestinationSpec, 0, len(specs))
	for _, spec := range specs {
		pub = append(pub, spec.Public())
	}
	writeJSON(w, http.StatusOK, map[string]any{"destinations": pub})
}

func (h *handlers) testDestination(w http.ResponseWriter, r *http.Request) {
	if h.ops.Store.Book == nil {
		writeErr(w, ErrNotFound)
		return
	}
	dest, err := h.ops.Store.Book.Get(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := dest.Test(r.Context()); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *handlers) deleteDestination(w http.ResponseWriter, r *http.Request) {
	if h.ops.Store.Book == nil {
		writeErr(w, ErrNotFound)
		return
	}
	if err := h.ops.Store.DeleteDestination(r.PathValue("id")); err != nil {
		writeErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// postRestore is the only asynchronous supervisor operation. Backup, update,
// and test-restore finish under the gate before their response is written.
// Admission reserves the gate and a unique operation id before the accepted
// record is published. A busy request does not write over that record.
//
// With destination_id, the archive and its sidecar are first fetched from
// that destination into the local volume under the gate, and validated
// there before the accepted id is published.
func (h *handlers) postRestore(w http.ResponseWriter, r *http.Request) {
	defer h.ops.beginAdmission(r.Header.Get(restoreRequestHeader))()
	var body struct {
		BackupID      string `json:"backup_id"`
		DestinationID string `json:"destination_id"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	if body.BackupID == "" {
		writeErr(w, fmtBad("backup_id"))
		return
	}
	var src *restoreSource
	if body.DestinationID != "" {
		destID, id := body.DestinationID, body.BackupID
		src = &restoreSource{
			Origin: "destination:" + destID,
			Stage: func(ctx context.Context, pass string) (string, Manifest, error) {
				_, man, err := h.ops.Store.ImportFromDestination(ctx, destID, id, pass)
				return id, man, err
			},
		}
	}
	h.startRestore(w, r, body.BackupID, src)
}

// postRestoreUpload takes a multipart upload of an encrypted archive and its
// checksum sidecar (see Store.ImportUpload). The body is bounded by the
// import size limit plus room for the multipart framing. Nothing is read
// from the body until the gate is held.
func (h *handlers) postRestoreUpload(w http.ResponseWriter, r *http.Request) {
	defer h.ops.beginAdmission(r.Header.Get(restoreRequestHeader))()
	r.Body = http.MaxBytesReader(w, r.Body, h.ops.Store.maxImport()+uploadFraming)
	mr, err := r.MultipartReader()
	if err != nil {
		writeErr(w, fmtBad("multipart/form-data body"))
		return
	}
	src := &restoreSource{
		Origin: "upload",
		Stage: func(ctx context.Context, pass string) (string, Manifest, error) {
			id, _, man, err := h.ops.Store.ImportUpload(ctx, mr, pass)
			return id, man, err
		},
	}
	h.startRestore(w, r, "", src)
}

// restoreRequestHeader carries the caller's id for one restore request. The
// core sends it so it can ask again after losing an answer, or after its own
// restart, without starting a second restore.
const restoreRequestHeader = "Togavsu-Request-Id"

// restoreByHeader names the core user who asked for the restore, and
// restoreScheduledHeader when that user set its countdown. The supervisor keeps
// both in the restore record, since the restore replaces the core's audit rows.
const (
	restoreByHeader        = "Togavsu-Restore-By"
	restoreScheduledHeader = "Togavsu-Restore-Scheduled-At"
)

var restoreRequestID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// uploadFraming is the body allowance above the archive bound for part
// headers, boundaries, and the checksum part.
const uploadFraming = 64 << 10

func (h *handlers) startRestore(w http.ResponseWriter, r *http.Request, backupID string, src *restoreSource) {
	request := r.Header.Get(restoreRequestHeader)
	if request != "" && !restoreRequestID.MatchString(request) {
		writeErr(w, fmtBad(restoreRequestHeader))
		return
	}
	ask := RestoreAsk{ID: request, By: r.Header.Get(restoreByHeader)}
	if ask.By != "" && !restoreRequestID.MatchString(ask.By) {
		writeErr(w, fmtBad(restoreByHeader))
		return
	}
	if at := r.Header.Get(restoreScheduledHeader); at != "" {
		t, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			writeErr(w, fmtBad(restoreScheduledHeader))
			return
		}
		ask.ScheduledAt = t
	}
	rec, release, err := h.ops.admitRequested(r.Context(), backupID, src, ask)
	if err == nil && release == nil {
		// A repeat of a request that already admitted this restore.
		writeJSON(w, http.StatusAccepted, rec)
		return
	}
	if err != nil {
		if rec.ID != "" {
			writeAPI(w, err, rec, nil)
			return
		}
		writeErr(w, err)
		return
	}
	go func() {
		_, _ = h.ops.runRestore(rec, release)
	}()
	writeJSON(w, http.StatusAccepted, rec)
}

func (h *handlers) listDestinationBackups(w http.ResponseWriter, r *http.Request) {
	list, err := h.ops.Store.DestinationBackups(r.Context(), r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"backups": list})
}

// restoreHold tells the core whether to keep users out while a restore's file
// bytes are written back (Operations.FileHold). An unreadable journal answers
// hold: true with the error logged, so the core stays closed.
func (h *handlers) restoreHold(w http.ResponseWriter, _ *http.Request) {
	hold, err := h.ops.FileHold()
	if err != nil {
		h.log.Warn("restore hold: journal unreadable", "error", Scrub(err.Error()))
	}
	limit := DefaultMaxImportBytes
	if h.ops.Store != nil {
		limit = h.ops.Store.maxImport()
	}
	writeJSON(w, http.StatusOK, map[string]any{"hold": hold, "request_lookup": true, "max_import_bytes": limit})
}

func (h *handlers) getRestore(w http.ResponseWriter, r *http.Request) {
	rec, ok, err := h.ops.LookupRestore(r.PathValue("id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if !ok {
		writeErr(w, ErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

// listRestores is the latest record of every restore in the ledger, memory or
// journal, newest first. With ?request=<id> it is the one restore that request id admitted, found
// in memory, the journal, or the ledger, so a restore still running whose ledger
// line was never written is found too; none answers an empty list.
func (h *handlers) listRestores(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("request") {
		request := r.URL.Query().Get("request")
		if !restoreRequestID.MatchString(request) {
			writeErr(w, fmtBad("request"))
			return
		}
		rec, ok, err := h.ops.settledRequest(request)
		if err != nil {
			writeErr(w, err)
			return
		}
		out := []RestoreRecord{}
		if ok {
			out = append(out, rec)
		}
		writeJSON(w, http.StatusOK, map[string]any{"restores": out, "request_lookup": request})
		return
	}
	events, err := h.events("restore")
	if err != nil {
		writeErr(w, err)
		return
	}
	seen := map[string]bool{}
	out := []RestoreRecord{}
	for i := len(events) - 1; i >= 0; i-- {
		id := events[i].Fields["id"]
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		rec, ok, err := h.ops.LookupRestore(id)
		if err != nil {
			writeErr(w, err)
			return
		}
		if !ok {
			rec = recordFromEvent(events[i])
		}
		out = append(out, rec)
	}
	// A restore whose ledger line was never written is still listed, from memory or
	// the journal, so a core that restarted sees it running or finished.
	more, err := h.ops.UnledgeredRestores(seen)
	if err != nil {
		writeErr(w, err)
		return
	}
	if len(more) > 0 {
		out = append(out, more...)
		sort.SliceStable(out, func(i, j int) bool { return out[i].Started.After(out[j].Started) })
	}
	writeJSON(w, http.StatusOK, map[string]any{"restores": out})
}

func (h *handlers) postTestRestore(w http.ResponseWriter, r *http.Request) {
	var body struct {
		BackupID string `json:"backup_id"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	if err := h.ops.TestRestore(r.Context(), body.BackupID); err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *handlers) events(kind string) ([]Event, error) {
	if h.ops.Ledger == nil {
		return []Event{}, nil
	}
	return h.ops.Ledger.List(kind)
}

func fmtBad(field string) error {
	return errors.Join(ErrBadRequest, errors.New(field))
}

func decode(r *http.Request, dest any) error {
	if r.Body == nil {
		return nil
	}
	return decodeFrom(io.LimitReader(r.Body, 1<<20), dest)
}

// decodeAll reads a request body with no size cap. The carry-over routes use it: the
// core sends them every key it skips, which grows with the list, and only the core,
// holding the supervisor token, can call them.
func decodeAll(r *http.Request, dest any) error {
	if r.Body == nil {
		return nil
	}
	return decodeFrom(r.Body, dest)
}

func decodeFrom(body io.Reader, dest any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dest); err != nil && !errors.Is(err, io.EOF) {
		return ErrBadRequest
	}
	return nil
}

func authenticate(token string, next http.Handler) http.Handler {
	want := []byte(token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			next.ServeHTTP(w, r)
			return
		}
		got := bearer(r.Header.Get("Authorization"))
		if len(want) == 0 || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			writeErr(w, ErrUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func bearer(header string) string {
	const prefix = "Bearer "
	if len(header) < len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return header
	}
	return header[len(prefix):]
}

func logging(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		log.Info("request", "method", r.Method, "path", r.URL.Path, "status", rw.status, "ms", time.Since(start).Milliseconds())
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

// Unwrap lets a long-held answer, such as a lease, flush through the logger.
func (s *statusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusWriter) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

func writeErr(w http.ResponseWriter, err error) {
	writeAPI(w, err, nil, nil)
}

func writeAPI(w http.ResponseWriter, err error, extra any, _ *int) {
	code, status := PublicCode(err)
	body := map[string]any{"error": code, "message": publicMessage(err)}
	if extra != nil {
		body["result"] = extra
	}
	writeJSON(w, status, body)
}

func publicMessage(err error) string {
	code, status := PublicCode(err)
	if status >= 500 && code == "internal" {
		return "The supervisor couldn't finish that. Try again. If it keeps failing, check the supervisor's log on the server."
	}
	return Scrub(err.Error())
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		http.Error(w, "The supervisor couldn't finish that. Try again. If it keeps failing, check the supervisor's log on the server.", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}
