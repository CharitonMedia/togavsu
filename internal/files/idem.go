package files

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/repository"
)

// Idem is the core's Idempotency-Key store (core_idempotency, the core's idempotentTx),
// which files cannot import. The core sets it on the Handler. Nil ignores the header.
type Idem interface {
	// Once runs fn in one transaction, once per caller, op and key. The same key and
	// request inside api.idempotency_retention_hours runs nothing and returns the stored
	// status and body with replay true; the same key with another request is
	// idempotency_conflict. A second identical request that arrives while the first
	// runs waits for it and replays its answer. fn's error stores nothing and undoes
	// fn's writes.
	Once(ctx context.Context, p domain.Principal, op, key string, request []byte, fn func(ctx context.Context) (int, any, error)) (status int, body any, replay bool, err error)
	// Stored reads the answer kept for the caller, op and key, with no transaction.
	Stored(ctx context.Context, p domain.Principal, op, key string) (StoredAnswer, bool, error)
	// Forget drops every answer kept for the caller and op, so its keys are free again.
	Forget(ctx context.Context, p domain.Principal, op string) error
}

// StoredAnswer is one kept answer. Same reports whether request is the one it answered.
type StoredAnswer struct {
	Status int
	Body   any
	Same   func(request []byte) bool
}

// idemBodyMax is the largest JSON request body a keyed write reads, the same limit
// decode puts on every JSON body.
const idemBodyMax = 1 << 20

// keyed is how one write honors its Idempotency-Key. op is the contract's operationId.
// target lists the path values that name what the request changes, so one key sent for
// two files is two requests. again is the access check a repeat must pass before it
// gets the stored answer: it sees the request as the first call did, and the caller as
// they are now.
type keyed struct {
	op     string
	target []string
	again  func(r *http.Request, p domain.Principal) error
}

func (k keyed) name(r *http.Request) string {
	name := k.op
	for _, t := range k.target {
		name += "/" + r.PathValue(t)
	}
	return name
}

// write is op for a write the contract lists with Idempotency-Key. A request with no
// key runs exactly as op runs it. With a key the write and its stored answer commit
// together (Idem.Once), work that must follow the commit waits for it (AfterCommit),
// and a repeat passes k.again before it gets the stored answer.
func write[T any](h *Handler, k keyed, code int, run func(r *http.Request, p domain.Principal) (T, error)) http.HandlerFunc {
	plain := op(h, code, run)
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" || h.Idem == nil {
			plain(w, r)
			return
		}
		p, ok := h.who(w, r)
		if !ok {
			return
		}
		raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, idemBodyMax))
		if err != nil {
			writeErr(w, domain.Invalid("body", "request body must match the operation's JSON schema: "+err.Error()))
			return
		}
		with := func(ctx context.Context) *http.Request {
			again := r.WithContext(ctx)
			again.Body = io.NopCloser(bytes.NewReader(raw))
			return again
		}
		ctx, finish := AfterCommit(r.Context())
		status, out, replay, err := h.Idem.Once(ctx, p, k.name(r), key, raw, func(ctx context.Context) (int, any, error) {
			v, err := run(with(ctx), p)
			return code, v, err
		})
		finish(err)
		if err == nil && replay {
			err = k.again(with(r.Context()), p)
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		if status == http.StatusNoContent {
			w.WriteHeader(status)
			return
		}
		writeJSON(w, status, out)
	}
}

// writeBody is write with a JSON request body decoded into In first.
func writeBody[In, T any](h *Handler, k keyed, code int, run func(r *http.Request, p domain.Principal, in In) (T, error)) http.HandlerFunc {
	return write(h, k, code, func(r *http.Request, p domain.Principal) (T, error) {
		var in In
		if err := decode(r, &in); err != nil {
			var zero T
			return zero, err
		}
		return run(r, p, in)
	})
}

// sent decodes the request a repeat sent, for its access check.
func sent[In any](r *http.Request) (In, error) {
	var in In
	err := decode(r, &in)
	return in, err
}

// The access checks a repeat passes before it gets a stored answer. Each is the check
// the write itself makes on the caller, with nothing changed.

func (h *Handler) againFile(r *http.Request, p domain.Principal) error {
	return h.Svc.changeAccess(r.Context(), p, pathID(r, "file_id"))
}

func (h *Handler) againStatus(r *http.Request, p domain.Principal) error {
	return h.Svc.statusAccess(r.Context(), p, pathID(r, "file_id"))
}

func (h *Handler) againPurge(r *http.Request, p domain.Principal) error {
	return h.Svc.purgeAccess(r.Context(), p, pathID(r, "file_id"))
}

func (h *Handler) againVersion(r *http.Request, p domain.Principal) error {
	in, err := sent[AddVersion](r)
	if err != nil {
		return err
	}
	if _, err := h.Svc.GetUpload(r.Context(), p, in.UploadID); err != nil {
		return err
	}
	return h.againFile(r, p)
}

func (h *Handler) againLink(r *http.Request, p domain.Principal) error {
	in, err := sent[struct {
		ToFileID     domain.ID `json:"to_file_id"`
		Relationship string    `json:"relationship"`
	}](r)
	if err != nil {
		return err
	}
	if err := h.againFile(r, p); err != nil {
		return err
	}
	_, err = h.Svc.Get(r.Context(), p, in.ToFileID)
	return err
}

func (h *Handler) againPublish(r *http.Request, p domain.Principal) error {
	in, err := sent[Publish](r)
	if err != nil {
		return err
	}
	return h.Svc.publishedAccess(r.Context(), p, in.UploadID)
}

func (h *Handler) againBulk(r *http.Request, p domain.Principal) error {
	in, err := sent[struct {
		Items []BulkItem `json:"items"`
	}](r)
	if err != nil {
		return err
	}
	for _, it := range in.Items {
		if err := h.Svc.publishedAccess(r.Context(), p, it.UploadID); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) againNewUpload(r *http.Request, p domain.Principal) error {
	in, err := sent[UploadRequest](r)
	if err != nil {
		return err
	}
	_, err = h.Svc.uploadGrant(r.Context(), p, &in)
	return err
}

func (h *Handler) againUpload(r *http.Request, p domain.Principal) error {
	_, err := h.Svc.GetUpload(r.Context(), p, pathID(r, "upload_id"))
	return err
}

func (h *Handler) againNewFolder(r *http.Request, p domain.Principal) error {
	in, err := sent[struct {
		MatterID  domain.ID `json:"matter_id"`
		Name      string    `json:"name"`
		SortOrder int       `json:"sort_order"`
	}](r)
	if err != nil {
		return err
	}
	return h.Svc.canWriteTo(r.Context(), p, in.MatterID, "", false)
}

func (h *Handler) againFolder(r *http.Request, p domain.Principal) error {
	_, err := h.Svc.writableFolder(r.Context(), p, pathID(r, "folder_id"))
	return err
}

// againDeletedFolder is deleteFolder's check. The deleted folder's row is gone, and
// with it the matter the first call was checked against, so a repeat by the same
// signed-in caller gets the empty answer; a folder that is back is checked as usual.
func (h *Handler) againDeletedFolder(r *http.Request, p domain.Principal) error {
	id := pathID(r, "folder_id")
	if _, err := h.Svc.st.getFolder(r.Context(), id); errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	return h.againFolder(r, p)
}

func (h *Handler) againAdmin(_ *http.Request, p domain.Principal) error { return admin(p) }

func (h *Handler) againBackend(r *http.Request, p domain.Principal) error {
	_, err := h.Svc.GetBackend(r.Context(), p, pathID(r, "storage_backend_id"))
	return err
}

func (h *Handler) againMove(r *http.Request, p domain.Principal) error {
	_, err := h.Svc.GetMove(r.Context(), p, pathID(r, "storage_move_id"))
	return err
}

// changeAccess is the check every change to a file starts with: p reads it and may
// change it.
func (s *Service) changeAccess(ctx context.Context, p domain.Principal, id domain.ID) error {
	f, err := s.loadFile(ctx, id)
	if err != nil {
		return err
	}
	return s.writable(ctx, p, f)
}

// statusAccess is markFileStatus's check: the signature module's service call is
// allowed on its signed copy only (signatureMarkExecuted), everyone else as for any
// change.
func (s *Service) statusAccess(ctx context.Context, p domain.Principal, id domain.ID) error {
	if p.Source != domain.SourceService || p.ModuleID == "" || !p.UserID.IsZero() {
		return s.changeAccess(ctx, p, id)
	}
	own, err := s.st.moduleOwnsFile(ctx, p.ModuleID, id)
	if err != nil {
		return err
	}
	if own {
		return s.changeAccess(ctx, p, id)
	}
	denied := &domain.APIError{Code: "scope_denied", Message: "operation does not allow a module service call"}
	if s.feeSignedFile == nil {
		return denied
	}
	ok, err := s.feeSignedFile(ctx, p.ModuleID, id)
	if err != nil {
		return err
	}
	if !ok {
		return denied
	}
	f, err := s.loadFile(ctx, id)
	if err != nil {
		return err
	}
	if f.PurgedAt != zero || f.AttorneyOnly {
		return domain.NotFound("file")
	}
	return nil
}

// purgeAccess is purgeFile's check on a file that may already be purged: an admin who
// could read it.
func (s *Service) purgeAccess(ctx context.Context, p domain.Principal, id domain.ID) error {
	if err := admin(p); err != nil {
		return err
	}
	f, err := s.loadFile(ctx, id)
	if err != nil {
		return err
	}
	d, err := s.decide(ctx, p, f, domain.ActionRead, nil)
	if err != nil {
		return err
	}
	if !d.Allow {
		return domain.NotFound("file")
	}
	return nil
}

// publishedAccess is the check a repeated publish passes: p still owns the upload and
// still reads the file it made.
func (s *Service) publishedAccess(ctx context.Context, p domain.Principal, upload domain.ID) error {
	u, err := s.ownUpload(ctx, p, upload, false)
	if err != nil {
		return err
	}
	if u.FileID == "" {
		return nil
	}
	_, err = s.Get(ctx, p, u.FileID)
	return err
}

// holdUpload makes the caller the only one writing an upload's staged bytes until it
// calls the returned release. It holds no database connection.
// ponytail: ceiling: the hold is inside this process, so two core processes on one
// staging volume could write the same chunk at once; the row lock that advances the
// offset still lets only one of them count. Upgrade path: a file lock on the staged
// file. trigger: the core runs as more than one process on a shared volume.
func (s *Service) holdUpload(id domain.ID) (release func()) {
	s.mu.Lock()
	if s.uploads == nil {
		s.uploads = map[domain.ID]*uploadHold{}
	}
	h := s.uploads[id]
	if h == nil {
		h = &uploadHold{}
		s.uploads[id] = h
	}
	h.waiting++
	s.mu.Unlock()
	h.mu.Lock()
	return func() {
		h.mu.Unlock()
		s.mu.Lock()
		if h.waiting--; h.waiting == zero {
			delete(s.uploads, id)
		}
		s.mu.Unlock()
	}
}

// chunkRequest is the stored request of one keyed chunk: its range and the SHA-256 of
// its bytes, never the bytes.
func chunkRequest(start, end, total int64, sum string) []byte {
	return []byte(fmt.Sprintf("bytes %d-%d/%d sha256 %s", start, end, total, sum))
}

// hashChunk reads a chunk of n bytes to w, or nowhere, and returns the SHA-256 of what
// arrived. A body that is not n bytes is refused.
func hashChunk(body io.Reader, w io.Writer, start, n int64) (string, error) {
	sum := sha256.New()
	if w == nil {
		w = io.Discard
	}
	got, err := io.Copy(io.MultiWriter(w, sum), io.LimitReader(body, n+1))
	if err != nil {
		return "", domain.Invalid("body", fmt.Sprintf("the chunk did not arrive whole; send it again from byte %d", start))
	}
	if got != n {
		return "", domain.Invalid("body", fmt.Sprintf("Content-Range says %d bytes, the body has %d", n, got))
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// checkChunk is PutChunk's check of a chunk's range against the upload.
func checkChunk(u uploadRow, start, end, total int64) error {
	n := end - start + 1
	switch {
	case total != u.SizeBytes:
		return domain.Invalid("Content-Range", fmt.Sprintf("total must be %d", u.SizeBytes))
	case start != u.ReceivedBytes:
		return &domain.APIError{Code: domain.CodeConflict, Field: "Content-Range",
			Message: fmt.Sprintf("the next chunk starts at byte %d", u.ReceivedBytes)}
	case n > u.ChunkBytes:
		return domain.Invalid("Content-Range", fmt.Sprintf("a chunk is at most %d bytes", u.ChunkBytes))
	case end >= u.SizeBytes:
		return domain.Invalid("Content-Range", "range runs past the declared size")
	}
	return nil
}

// receiveChunk writes one chunk's bytes to the upload's staged file with no
// transaction open, and returns their SHA-256. The caller holds the upload
// (holdUpload) and then counts the chunk with advanceUpload. Bytes written past the
// counted offset are not part of the upload until that happens. done is true for an
// upload that already has every byte: nothing is read, and the upload is returned as
// it stands, so the later steps of a save that already finished can still run.
func (s *Service) receiveChunk(ctx context.Context, p domain.Principal, id domain.ID, start, end, total int64, body io.Reader) (sum string, u uploadRow, done bool, err error) {
	if u, err = s.ownUpload(ctx, p, id, false); err != nil {
		return "", u, false, err
	}
	if u.Status == "staged" || u.Status == "published" {
		if total != u.SizeBytes || end >= u.SizeBytes {
			return "", u, false, domain.Invalid("Content-Range", fmt.Sprintf("this upload already has all %d of its bytes", u.SizeBytes))
		}
		return "", u, true, nil
	}
	if u.Status != "receiving" {
		return "", u, false, domain.Conflict("this upload is " + u.Status)
	}
	if err := checkChunk(u, start, end, total); err != nil {
		return "", u, false, err
	}
	f, err := os.OpenFile(s.stagingPath(u.ID), os.O_WRONLY, fs.ModePerm&0o600)
	if err != nil {
		return "", u, false, err
	}
	defer f.Close()
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", u, false, err
	}
	if sum, err = hashChunk(body, f, start, end-start+1); err != nil {
		return "", u, false, err
	}
	return sum, u, false, f.Sync()
}

// advanceUpload counts a chunk receiveChunk wrote: in one short transaction it checks
// the range again under the upload's row lock and moves the offset past it.
func (s *Service) advanceUpload(ctx context.Context, p domain.Principal, id domain.ID, start, end, total int64) (Upload, error) {
	var out Upload
	err := s.tx(ctx, func(ctx context.Context) error {
		u, err := s.ownUpload(ctx, p, id, true)
		if err != nil {
			return err
		}
		if u.Status != "receiving" {
			return domain.Conflict("this upload is " + u.Status)
		}
		if err := checkChunk(u, start, end, total); err != nil {
			return err
		}
		u.ReceivedBytes = end + 1
		u.UpdatedAt = s.now().UTC()
		if err := s.st.updateUpload(ctx, u); err != nil {
			return err
		}
		out = uploadView(u, nil)
		return nil
	})
	return out, err
}

// putChunkOnce is putFileChunk with an Idempotency-Key. The chunk streams to the
// staged file while its SHA-256 is taken, with no transaction open and nothing kept
// for the key but the range and that hash. One short transaction then counts the chunk
// and stores the answer together. A repeat is checked against the stored hash as it
// streams and is written nowhere.
func (h *Handler) putChunkOnce(r *http.Request, p domain.Principal, key string) (int, any, error) {
	ctx := r.Context()
	id := pathID(r, "upload_id")
	start, end, total, err := ParseContentRange(r.Header.Get("Content-Range"))
	if err != nil {
		return 0, nil, err
	}
	opName := keyed{op: "putFileChunk", target: []string{"upload_id"}}.name(r)
	// Held before the stored answer is read, so the second of two identical requests
	// finds the first one's answer instead of an offset that has moved on.
	release := h.Svc.holdUpload(id)
	defer release()
	kept, found, err := h.Idem.Stored(ctx, p, opName, key)
	if err != nil {
		return 0, nil, err
	}
	if found {
		if err := h.againUpload(r, p); err != nil {
			return 0, nil, err
		}
		sum, err := hashChunk(r.Body, nil, start, end-start+1)
		if err != nil {
			return 0, nil, err
		}
		if !kept.Same(chunkRequest(start, end, total, sum)) {
			return 0, nil, &domain.APIError{Code: domain.CodeIdempotencyConflict, Message: "this Idempotency-Key was used with a different body"}
		}
		return kept.Status, kept.Body, nil
	}
	sum, u, done, err := h.Svc.receiveChunk(ctx, p, id, start, end, total, r.Body)
	if err != nil {
		return 0, nil, err
	}
	if done {
		return http.StatusOK, uploadView(u, nil), nil
	}
	status, out, replay, err := h.Idem.Once(ctx, p, opName, key, chunkRequest(start, end, total, sum), func(ctx context.Context) (int, any, error) {
		v, err := h.Svc.advanceUpload(ctx, p, id, start, end, total)
		return http.StatusOK, v, err
	})
	if err == nil && replay {
		err = h.againUpload(r, p)
	}
	return status, out, err
}

// errSHAMismatch is completeUpload's answer when the staged bytes do not hash to the
// declared SHA-256 and it was told to leave them.
var errSHAMismatch = errors.New("files: staged bytes do not match the declared sha256")

// completeOnce is completeFileUpload with an Idempotency-Key. A declared SHA-256 that
// does not match is not an answer to keep: the bytes are discarded as they are without
// a key, nothing is stored for this key, and the answers kept for the upload's chunks
// are dropped, because the bytes they counted are gone and must be sent again.
func (h *Handler) completeOnce(r *http.Request, p domain.Principal, key string) (int, any, error) {
	ctx := r.Context()
	id := pathID(r, "upload_id")
	k := keyed{op: "completeFileUpload", target: []string{"upload_id"}}
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, idemBodyMax))
	if err != nil {
		return 0, nil, domain.Invalid("body", "request body must match the operation's JSON schema: "+err.Error())
	}
	status, out, replay, err := h.Idem.Once(ctx, p, k.name(r), key, raw, func(ctx context.Context) (int, any, error) {
		v, err := h.Svc.completeUpload(ctx, p, id, false)
		return http.StatusOK, v, err
	})
	if errors.Is(err, errSHAMismatch) {
		if _, err = h.completeDiscarding(r, p); err == nil {
			// The bytes changed in between and now match.
			return h.completeOnce(retried(r, raw), p, key)
		}
		return 0, nil, err
	}
	if err == nil && replay {
		err = h.againUpload(r, p)
	}
	return status, out, err
}

// completeDiscarding is completeFileUpload with no Idempotency-Key, and the step of the
// keyed one that discards bytes that do not match the declared SHA-256. Whenever it
// fails, the answers kept for that upload's keyed chunks are dropped: after a mismatch
// their bytes are gone, and the same chunk keys must be able to send them again.
func (h *Handler) completeDiscarding(r *http.Request, p domain.Principal) (Upload, error) {
	v, err := h.Svc.CompleteUpload(r.Context(), p, pathID(r, "upload_id"))
	if err != nil && h.Idem != nil {
		if forget := h.Idem.Forget(r.Context(), p, keyed{op: "putFileChunk", target: []string{"upload_id"}}.name(r)); forget != nil {
			return v, forget
		}
	}
	return v, err
}

// retried is r with its body, already read, to read again.
func retried(r *http.Request, raw []byte) *http.Request {
	again := r.WithContext(r.Context())
	again.Body = io.NopCloser(bytes.NewReader(raw))
	return again
}

// answered writes the status and body a keyed upload step produced.
func (h *Handler) answered(run func(r *http.Request, p domain.Principal, key string) (int, any, error), plain http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if key == "" || h.Idem == nil {
			plain(w, r)
			return
		}
		p, ok := h.who(w, r)
		if !ok {
			return
		}
		status, out, err := run(r, p, key)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, status, out)
	}
}
