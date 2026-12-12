package supervisor

import (
	"context"
	"crypto/subtle"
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
	mux.HandleFunc("POST /v1/updates", h.postUpdate)
	mux.HandleFunc("GET /v1/updates", h.listUpdates)
	mux.HandleFunc("PUT /v1/modules/{name}", h.putModule)
	mux.HandleFunc("DELETE /v1/modules/{name}", h.deleteModule)
	mux.HandleFunc("POST /v1/modules/{name}/start", h.module("start"))
	mux.HandleFunc("POST /v1/modules/{name}/stop", h.module("stop"))
	mux.HandleFunc("POST /v1/backups", h.postBackup)
	mux.HandleFunc("GET /v1/backups", h.listBackups)
	mux.HandleFunc("GET /v1/backups/{id}/archive", h.downloadBackup)
	mux.HandleFunc("GET /v1/backups/{id}", h.getBackup)
	mux.HandleFunc("DELETE /v1/backups/{id}", h.deleteBackup)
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
	return logging(log, authenticate(token, mux))
}

type handlers struct {
	ops *Operations
	log *slog.Logger
}

func (h *handlers) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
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

func (h *handlers) module(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		if h.ops.Runtime == nil {
			writeErr(w, ErrNotFound)
			return
		}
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
	if err := rt.RemoveModule(r.Context(), r.PathValue("name")); err != nil {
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
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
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
