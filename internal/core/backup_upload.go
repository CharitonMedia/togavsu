package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Keep uploads with a pending outcome away from the path used by older cores.
// Only an upload whose uploaded audit row has committed carries
// uploadedArchiveSuffix. Publishing renames the part to publishingArchiveSuffix
// inside the transaction, and the file takes its finished name only after the
// commit, so a commit that fails leaves no file an admin could rename for an
// older core.
const (
	uploadedArchiveSuffix   = ".uploaded.tgbk"
	publishingArchiveSuffix = ".publishing.tgbk"
)

// incomingPrefix names a request body staged in the uploads folder before its
// transaction.
const incomingPrefix = ".incoming-"

// uploadStaged, when a test sets it, gets the path of each staged body.
var uploadStaged func(path string)

var uploadToken = regexp.MustCompile(`^[0-9a-f]{64}$`)
var contentRange = regexp.MustCompile(`^bytes ([0-9]{1,19})-([0-9]{1,19})/([0-9]{1,19})$`)

type uploadChunk struct {
	Start, End, Total int64
	Token, BackupID   string
	SHA256            string
}

func (c *uploadChunk) parseRange(header string) error {
	m := contentRange.FindStringSubmatch(header)
	if m != nil {
		for i, dst := range []*int64{&c.Start, &c.End, &c.Total} {
			if n, err := strconv.ParseInt(m[i+1], 10, 64); err == nil {
				*dst = n
			} else {
				m = nil
				break
			}
		}
	}
	if m == nil || c.End < c.Start || c.End >= c.Total || c.Total > maxBackupUpload {
		return domain.Invalid("Content-Range", "Content-Range must be bytes start-end/total, such as bytes 0-2097151/9000000")
	}
	return nil
}

// chunkMeta commits the offset after the part is synced. AuditID also gates
// restore after the rename and before the uploaded audit row commits.
type chunkMeta struct {
	Total    int64  `json:"total"`
	BackupID string `json:"backup_id,omitempty"`
	Offset   int64  `json:"offset"`
	AuditID  string `json:"audit_id"`
	LastSHA  string `json:"last_sha256,omitempty"`
	LastFrom int64  `json:"last_from,omitempty"`
	Checksum string `json:"checksum,omitempty"`
	// Pending lists received parts whose audit rows may not have committed,
	// each with who sent it. It is saved with the offset, so a part is never
	// counted on disk without a way to write its row, under its sender, later.
	Pending []pendingPart `json:"pending_parts,omitempty"`
}

// pendingPart is a received part whose audit row may not have committed yet.
// Row is the id its audit row is written under, every time it is written, so a
// later request finds that row by its id without reading the upload's other rows.
type pendingPart struct {
	Note string     `json:"note"`
	By   partSender `json:"by"`
	Row  domain.ID  `json:"row_id"`
}

// partSender keeps the parts of a principal that its audit row records, so a
// row written by a later request or by cleanup still names the part's sender.
type partSender struct {
	UserID   domain.ID          `json:"user_id,omitempty"`
	Roles    []domain.Role      `json:"roles,omitempty"`
	Source   domain.ActorSource `json:"source,omitempty"`
	TokenID  domain.ID          `json:"token_id,omitempty"`
	ModuleID string             `json:"module_id,omitempty"`
}

func senderOf(p domain.Principal) partSender {
	return partSender{UserID: p.UserID, Roles: p.Roles, Source: p.Source, TokenID: p.TokenID, ModuleID: p.ModuleID}
}

func (s partSender) principal() domain.Principal {
	return domain.Principal{UserID: s.UserID, Roles: s.Roles, Source: s.Source, TokenID: s.TokenID, ModuleID: s.ModuleID}
}

func (b *backups) upload(w http.ResponseWriter, r *http.Request) {
	p, ok := b.admin(w, r)
	if !ok {
		return
	}
	chunk := uploadChunk{
		Token:    r.URL.Query().Get("upload_token"),
		BackupID: strings.TrimSuffix(r.URL.Query().Get("backup_id"), ".tgbk"),
	}
	if chunk.BackupID != "" && !backupID.MatchString(chunk.BackupID) {
		writeErr(w, domain.Invalid("backup_id", "backup_id is the archive's file name, such as 20261112T090000Z-0123456789abcdef"))
		return
	}
	if chunk.Token != "" && !uploadToken.MatchString(chunk.Token) {
		writeErr(w, domain.NotFound("backup upload"))
		return
	}
	ranged := r.Header.Get("Content-Range") != "" || chunk.Token != ""
	limit := int64(maxBackupUpload)
	if ranged {
		if err := chunk.parseRange(r.Header.Get("Content-Range")); err != nil {
			writeErr(w, err)
			return
		}
		if chunk.Token == "" && chunk.Start != 0 {
			writeErr(w, domain.Invalid("upload_token", "a chunk after the first needs the upload_token the first chunk returned"))
			return
		}
		limit = chunk.End - chunk.Start + 1
	}
	if err := os.MkdirAll(b.uploads, 0o700); err != nil {
		writeErr(w, err)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if !ranged && key == "" {
		b.uploadWhole(w, r, p, chunk.BackupID)
		return
	}
	if key != "" {
		// A retry of a request that already has its answer is checked as it
		// streams and never saved, so it needs no room on disk.
		hash, res, found, err := b.app.idemLookup(r.Context(), p, "createBackupUpload", key)
		if err != nil {
			writeErr(w, err)
			return
		}
		if found {
			b.replayUpload(w, r, chunk, ranged, limit, hash, res)
			return
		}
	}
	// Hash the body without holding a transaction or keeping a large chunk in
	// memory. The body is staged in the uploads folder, so a part that starts
	// at byte 0, such as a whole upload, becomes the upload's part by a rename
	// and is never copied a second time. The file lock tells cleanup the
	// staged body is still in use; cleanup removes one a stopped core left.
	in, err := os.CreateTemp(b.uploads, incomingPrefix+"*")
	if err != nil {
		writeErr(w, err)
		return
	}
	defer func() {
		_ = in.Close()
		// Gone already when the body became the upload's part.
		_ = os.Remove(in.Name())
	}()
	if err := syscall.Flock(int(in.Fd()), syscall.LOCK_EX); err != nil {
		writeErr(w, err)
		return
	}
	if uploadStaged != nil {
		uploadStaged(in.Name())
	}
	bodyErr := readUploadBody(w, r, in, &chunk, ranged, limit)
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		writeErr(w, err)
		return
	}
	ctx := r.Context()
	fingerprint := uploadFingerprint(chunk, ranged, bodyErr != nil)
	// Cleanup takes its own connections, so it runs before this request
	// holds one for its transaction.
	if chunk.Token == "" && ranged && bodyErr == nil {
		b.sweepChunks(ctx)
	}
	if err := ctx.Err(); err != nil {
		return
	}
	// Let the write finish if the caller disconnects. Canceling the SQL
	// transaction during a file write would release its advisory lock early.
	var finished, touched string
	pending := &uploadNotes{}
	work := func(ctx context.Context) (idemResult, error) {
		if bodyErr != nil {
			return idemResult{}, bodyErr
		}
		reply, status, err := b.writeUploadChunk(ctx, p, chunk, in)
		touched = reply.Token
		if err == nil && reply.Complete {
			finished = reply.Token
		}
		return idemResult{Status: status, Body: reply}, err
	}
	txCtx := context.WithoutCancel(withUploadNotes(ctx, pending))
	var res idemResult
	mayPublish := bodyErr == nil && chunk.End+1 == chunk.Total
	switch {
	case mayPublish && key != "":
		// The key's lock decides whether this request does the work, and
		// only then is the intent saved.
		res, err = b.keyedPublish(txCtx, p, chunk, key, fingerprint, work)
	case mayPublish:
		// A request that may publish the upload saves that intent first,
		// before its transaction holds a connection.
		var planned string
		if planned, err = b.recordUploadIntent(txCtx, p, chunk); err != nil {
			writeErr(w, err)
			return
		}
		res, _, err = b.app.idempotentTx(context.WithValue(txCtx, plannedAuditKey{}, planned), p, "createBackupUpload", key, fingerprint, work)
	default:
		res, _, err = b.app.idempotentTx(txCtx, p, "createBackupUpload", key, fingerprint, work)
	}
	if err != nil {
		b.saveUploadNotes(context.WithoutCancel(ctx), p, pending)
		// A part saved before the rollback gets its row now, under the lock.
		b.recoverReceived(context.WithoutCancel(ctx), touched)
		if key != "" && chunk.Token == "" && touched != "" {
			// This request made the upload's token, and the caller never
			// got it, so a retry with the key starts a new upload. Its bytes
			// go now, so the retry has room for its own copy. Closing the
			// staged body first frees the space as the names are removed.
			_ = in.Close()
			if uploadRolledBack != nil {
				uploadRolledBack(touched)
			}
			b.discardStranded(context.WithoutCancel(ctx), p, key, touched)
		}
		writeErr(w, err)
		return
	}
	if finished != "" {
		// With the outcome committed, the archive takes its finished name and
		// the marker is no longer needed. If a core stops here, restore and
		// cleanup check the audit row and finish the rename.
		_ = settlePublished(filepath.Join(b.uploads, finished))
	}
	writeJSON(w, res.Status, res.Body)
}

// readUploadBody copies the request body to dst and hashes it as it streams. It
// fills in the chunk's SHA-256, and for a whole upload its size, and returns
// what is wrong with the body, if anything.
func readUploadBody(w http.ResponseWriter, r *http.Request, dst io.Writer, chunk *uploadChunk, ranged bool, limit int64) error {
	h := sha256.New()
	n, readErr := io.Copy(io.MultiWriter(dst, h), http.MaxBytesReader(w, r.Body, limit))
	chunk.SHA256 = hex.EncodeToString(h.Sum(nil))
	if !ranged {
		chunk.Total, chunk.End = n, n-1
	}
	switch {
	case readErr != nil:
		var tooLong *http.MaxBytesError
		if errors.As(readErr, &tooLong) {
			return domain.Invalid("body", fmt.Sprintf("the upload exceeds the allowed size of %d bytes", limit))
		}
		return domain.Invalid("body", "the archive upload did not finish")
	case ranged && n != limit:
		return domain.Invalid("body", fmt.Sprintf("the chunk has %d bytes but Content-Range says %d", n, limit))
	case n == int64(len("")):
		return domain.Invalid("body", "the archive is empty")
	}
	return nil
}

// uploadFingerprint is the request an Idempotency-Key answers. It includes the
// range, token, and archive name so a key cannot replay a write to a different
// offset or upload, even if its bytes are identical.
func uploadFingerprint(chunk uploadChunk, ranged, invalid bool) []byte {
	fingerprint, _ := json.Marshal(struct {
		uploadChunk
		Ranged, Invalid bool
	}{chunk, ranged, invalid})
	return fingerprint
}

// replayUpload answers a keyed request whose key already has a stored answer.
// It hashes the body as it streams and keeps none of it, so a retry of a whole
// archive needs no room for a second copy while the first is still on disk.
// The same request gets the stored answer; any other gets idempotency_conflict.
// The answer was found before the body was read, and a stored answer never
// changes while it is kept, so one that expires meanwhile still replays.
func (b *backups) replayUpload(w http.ResponseWriter, r *http.Request, chunk uploadChunk, ranged bool, limit int64, hash string, res idemResult) {
	if uploadReplaying != nil {
		uploadReplaying(r.Context())
	}
	bodyErr := readUploadBody(w, r, io.Discard, &chunk, ranged, limit)
	if idemHash(uploadFingerprint(chunk, ranged, bodyErr != nil)) != hash {
		writeErr(w, idemConflict())
		return
	}
	writeJSON(w, res.Status, res.Body)
}

// uploadReplaying, when a test sets it, runs when a keyed request will replay a
// stored answer, before it reads the body.
var uploadReplaying func(ctx context.Context)

// uploadRolledBack, when a test sets it, gets the token a keyed request made
// for a new upload whose transaction failed, before its files are removed.
var uploadRolledBack func(token string)

// discardStranded removes the files of a new upload that a keyed request made
// when the transaction that would store the request's answer failed. Nobody
// else holds the token, since only that answer would have named it.
//
// The removal waits for the key's lock. The transaction that would store the
// answer holds that lock until it ends on the server, even when its commit
// reply was lost, so once the lock is taken the stored answer is final. If an
// answer names the token, it committed and the files stay. Under the upload's
// lock, rows for parts on disk are written first, as cleanup does, and the
// files go once those rows have committed. The sidecar goes last.
//
// If any step fails, the rest is logged and left: the hourly cleanup
// (sweepIdleUpload, and sweepIncoming for a staged body) finds the upload by
// its sidecar and removes it once idle.
func (b *backups) discardStranded(ctx context.Context, p domain.Principal, key, token string) {
	const op = "createBackupUpload"
	base := filepath.Join(b.uploads, token)
	// A pass that writes a part's row keeps the files until that row has
	// committed, so a second pass removes them.
	for range []struct{}{{}, {}} {
		wrote := false
		err := audit.WithTx(ctx, b.app.Pool, func(ctx context.Context) error {
			tx := audit.Tx(ctx, b.app.Pool)
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, idemLockName(p, op, key)); err != nil {
				return err
			}
			var stored string
			err := tx.QueryRowContext(ctx, `SELECT response FROM core_idempotency WHERE actor = $1 AND operation = $2 AND idem_key = $3`,
				idempotencyActor(p), op, key).Scan(&stored)
			switch {
			case errors.Is(err, sql.ErrNoRows):
			case err != nil:
				return err
			default:
				var answer backupUploadReply
				if err := json.Unmarshal([]byte(stored), &answer); err != nil {
					return err
				}
				if answer.Token == token {
					return nil // The answer committed after all; its upload stays.
				}
			}
			locked, err := b.tryUploadLock(ctx, token)
			if err != nil {
				return err
			}
			if !locked {
				return errors.New("the upload is busy")
			}
			meta, err := readChunkMeta(base + ".part.json")
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if wrote, err = b.auditReceived(ctx, &meta); err != nil || wrote {
				return err
			}
			return removeUploadFiles(base)
		})
		if err != nil {
			var path *os.PathError
			if errors.As(err, &path) {
				err = path.Err // Keep the upload token out of the log.
			}
			log.Printf("backups: a keyed upload whose answer was not stored kept its bytes; cleanup removes them once idle: %v", err)
			return
		}
		if !wrote {
			return
		}
	}
}

// removeUploadFiles removes every file an upload can have under base, the
// sidecar last. It stops at the first file it cannot remove, so the sidecar
// stays for cleanup to find.
func removeUploadFiles(base string) error {
	names := []string{base + publishingArchiveSuffix, base + uploadedArchiveSuffix, base + ".id", base + ".id.tmp", base + ".part", base + ".part.json.tmp"}
	for _, name := range names {
		if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := syncUploadDir(filepath.Dir(base)); err != nil {
		return err
	}
	if err := os.Remove(base + ".part.json"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncUploadDir(filepath.Dir(base))
}

// A whole upload without a key can stream directly to its part, as the
// restore form does. The only copy on disk becomes the published archive.
func (b *backups) uploadWhole(w http.ResponseWriter, r *http.Request, p domain.Principal, backupID string) {
	ctx := r.Context()
	b.sweepChunks(ctx)
	if ctx.Err() != nil {
		return
	}
	token, err := newUploadToken()
	if err != nil {
		writeErr(w, err)
		return
	}
	base := filepath.Join(b.uploads, token)
	// The token is new and secret, so no other request can write this part.
	// Reading the body holds no database connection. Cleanup skips the part
	// while this request holds its file lock, even if the bytes pause past
	// the cleanup time.
	meta, err := b.receiveWhole(w, r, base, backupID)
	if err != nil {
		writeErr(w, err)
		return
	}
	size := meta.Total
	// The intent is saved before the transaction, so it holds even if the
	// core stops between the rename and its commit.
	if err := b.record(context.WithoutCancel(ctx), p, "backup_upload", meta.AuditID, "requested", fmt.Sprintf("%d bytes", size)); err != nil {
		// Nothing was published, and nobody holds the token, so the bytes go.
		_ = os.Remove(base + ".part")
		_ = os.Remove(base + ".part.json")
		writeErr(w, err)
		return
	}
	var sum string
	pending := &uploadNotes{}
	err = audit.WithTx(context.WithoutCancel(withUploadNotes(ctx, pending)), b.app.Pool, func(ctx context.Context) error {
		locked, err := b.tryUploadLock(ctx, token)
		if err != nil {
			return err
		}
		if !locked {
			return domain.Conflict("the upload is busy; send it again")
		}
		sum, err = b.publishUpload(ctx, p, base, meta)
		return err
	})
	if err != nil {
		b.saveUploadNotes(context.WithoutCancel(ctx), p, pending)
		writeErr(w, err)
		return
	}
	_ = settlePublished(base)
	writeJSON(w, http.StatusCreated, backupUploadReply{Token: token, Checksum: &sum, Bytes: size, NextOffset: size, Complete: true})
}

// receiveWhole saves a whole upload's bytes and its finished sidecar.
func (b *backups) receiveWhole(w http.ResponseWriter, r *http.Request, base, backupID string) (chunkMeta, error) {
	id, err := domain.NewID()
	if err != nil {
		return chunkMeta{}, err
	}
	meta := chunkMeta{BackupID: backupID, AuditID: string(id)}
	state, part := base+".part.json", base+".part"
	if err := saveChunkMeta(state, meta); err != nil {
		return meta, err
	}
	f, err := os.OpenFile(part, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return meta, err
	}
	// The file lock tells cleanup the part is still being written. It is held
	// until the finished sidecar is saved, and closing the file releases it.
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = os.Remove(part)
		_ = os.Remove(state)
		return meta, err
	}
	digest := sha256.New()
	size, err := io.Copy(io.MultiWriter(f, digest), http.MaxBytesReader(w, r.Body, maxBackupUpload))
	if err != nil || size == 0 {
		_ = os.Remove(part)
		_ = os.Remove(state)
		if err != nil {
			return meta, domain.Invalid("body", "the archive upload did not finish")
		}
		return meta, domain.Invalid("body", "the archive is empty")
	}
	if err := f.Sync(); err != nil {
		return meta, err
	}
	meta.Total, meta.Offset, meta.Checksum = size, size, hex.EncodeToString(digest.Sum(nil))
	if err := saveChunkMeta(state, meta); err != nil {
		return meta, err
	}
	return meta, f.Close()
}

// lockIdlePart takes the file lock on an idle upload's part without waiting.
// It reports busy when a request still holds the lock while it writes the
// part. A part that is not there needs no lock.
func lockIdlePart(part string) (release func(), busy bool, err error) {
	f, err := os.Open(part)
	if errors.Is(err, os.ErrNotExist) {
		return func() {}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		_ = f.Close()
		return nil, true, nil
	}
	if err != nil {
		_ = f.Close()
		return nil, false, err
	}
	return func() { _ = f.Close() }, false, nil
}

type plannedAuditKey struct{}

// recordUploadIntent saves that an upload is about to be published, in its own
// committed write before the publishing transaction, so the record holds even if
// the core stops between the rename and its commit. It returns the audit id the
// upload uses. The caller has already decided that this request does the work: for
// a keyed request, under the key's lock (keyedPublish). An upload that is gone or
// already published records nothing.
func (b *backups) recordUploadIntent(ctx context.Context, p domain.Principal, chunk uploadChunk) (string, error) {
	var id string
	if chunk.Token != "" {
		meta, err := readChunkMeta(filepath.Join(b.uploads, chunk.Token+".part.json"))
		if err != nil {
			return "", nil // the transaction answers for an upload it can't find
		}
		if meta.AuditID != "" {
			done, err := b.uploadAudited(ctx, meta.AuditID)
			if err != nil || done {
				return "", err
			}
			id = meta.AuditID
		}
	}
	if id == "" {
		fresh, err := domain.NewID()
		if err != nil {
			return "", err
		}
		id = string(fresh)
	}
	return id, b.record(ctx, p, "backup_upload", id, "requested", fmt.Sprintf("%d bytes", chunk.Total))
}

// uploadIdemLocked, when a test sets it, runs once keyedPublish holds the key's
// lock and before it looks for a stored answer.
var uploadIdemLocked func(ctx context.Context)

// keyedPublish runs a keyed request that may publish the upload. One connection
// holds the key's lock, a session lock, across two transactions. The first decides
// under that lock whether a stored answer replays; only when this request will do
// the work does it save the upload's intent, and it commits before anything is
// published. The second does the work and stores the answer, as idempotentTx does;
// its own lock on the key is the one this session already holds. A repeat of the
// key waits for the lock, then replays the stored answer and saves no intent. The
// retention is read once, before the connection is taken, so an answer that
// expires during the request is decided once, under the lock, and the request
// never takes a second connection while it holds this one.
func (b *backups) keyedPublish(ctx context.Context, p domain.Principal, chunk uploadChunk, key string, fingerprint []byte, work func(ctx context.Context) (idemResult, error)) (res idemResult, err error) {
	const op = "createBackupUpload"
	if len(key) > domain.IdempotencyKeyMaxChars {
		return res, domain.Invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters")
	}
	keep, err := b.app.idemKeep(ctx)
	if err != nil {
		return res, err
	}
	conn, err := b.app.Pool.Conn(ctx)
	if err != nil {
		return res, err
	}
	lock := idemLockName(p, op, key)
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtextextended($1::text, 0))`, lock); err != nil {
		_ = conn.Close()
		return res, err
	}
	defer func() {
		if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_unlock(hashtextextended($1::text, 0))`, lock); err != nil {
			// A lock that can't be released leaves with its connection.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
		_ = conn.Close()
	}()
	if uploadIdemLocked != nil {
		uploadIdemLocked(ctx)
	}
	var replay bool
	var planned string
	err = audit.WithConnTx(ctx, b.app.Pool, conn, func(ctx context.Context) error {
		var err error
		res, replay, err = idemCheck(ctx, audit.Tx(ctx, b.app.Pool), p, op, key, fingerprint, keep)
		if err != nil || replay {
			return err
		}
		planned, err = b.recordUploadIntent(ctx, p, chunk)
		return err
	})
	if err != nil || replay {
		return res, err
	}
	err = audit.WithConnTx(context.WithValue(ctx, plannedAuditKey{}, planned), b.app.Pool, conn, func(ctx context.Context) error {
		var err error
		res, _, err = b.app.idempotentTxKeep(ctx, p, op, key, fingerprint, keep, work)
		return err
	})
	return res, err
}

// uploadNotes holds audit rows that must outlast a rolled-back upload
// transaction. They are written after it ends, so a request never waits for
// a second database connection while it holds one.
type uploadNotes struct{ rows []uploadNote }

type uploadNote struct{ id, field, value string }

type uploadNotesKey struct{}

func withUploadNotes(ctx context.Context, n *uploadNotes) context.Context {
	return context.WithValue(ctx, uploadNotesKey{}, n)
}

func (b *backups) noteUpload(ctx context.Context, p domain.Principal, id, field, value string) error {
	if n, ok := ctx.Value(uploadNotesKey{}).(*uploadNotes); ok {
		n.rows = append(n.rows, uploadNote{id, field, value})
		return nil
	}
	return b.record(audit.Detach(ctx), p, "backup_upload", id, field, value)
}

func (b *backups) saveUploadNotes(ctx context.Context, p domain.Principal, n *uploadNotes) {
	for _, row := range n.rows {
		_ = b.record(audit.Detach(ctx), p, "backup_upload", row.id, row.field, row.value)
	}
	n.rows = nil
}

func newUploadToken() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

type backupUploadReply struct {
	Token      string  `json:"upload_token"`
	Checksum   *string `json:"checksum"`
	Bytes      int64   `json:"bytes"`
	NextOffset int64   `json:"next_offset"`
	Complete   bool    `json:"complete"`
}

func (b *backups) tryUploadLock(ctx context.Context, token string) (bool, error) {
	var locked bool
	err := audit.Tx(ctx, b.app.Pool).QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1::text, 0))`,
		"togavsu.backup_upload/"+token).Scan(&locked)
	return locked, err
}

func (b *backups) writeUploadChunk(ctx context.Context, p domain.Principal, c uploadChunk, in *os.File) (reply backupUploadReply, status int, err error) {
	first := c.Token == ""
	status = http.StatusOK
	if first {
		c.Token, err = newUploadToken()
		if err != nil {
			return reply, 0, err
		}
		status = http.StatusCreated
	}
	locked, err := b.tryUploadLock(ctx, c.Token)
	if err != nil {
		return reply, 0, err
	}
	if !locked {
		return reply, 0, domain.Conflict("another chunk of this upload is being written; send this one again when it finishes")
	}
	// From here, a failed request still names its upload, so its saved parts
	// can be audited once the transaction ends.
	reply.Token = c.Token

	base := filepath.Join(b.uploads, c.Token)
	part, state := base+".part", base+".part.json"
	meta := chunkMeta{Total: c.Total, BackupID: c.BackupID}
	if !first {
		meta, err = readChunkMeta(state)
		if errors.Is(err, os.ErrNotExist) {
			return reply, 0, domain.NotFound("backup upload")
		}
		if err != nil {
			return reply, 0, err
		}
		if c.BackupID != "" && c.BackupID != meta.BackupID {
			return reply, 0, domain.Invalid("backup_id", "send backup_id with the first chunk only, or the same one again")
		}
		if c.Total != meta.Total {
			return reply, 0, domain.Invalid("Content-Range", fmt.Sprintf("the total must stay %d, as the first chunk said", meta.Total))
		}
		if _, err := b.auditReceived(ctx, &meta); err != nil {
			return reply, 0, err
		}
	}
	if meta.AuditID == "" {
		// Older sidecars have no committed offset. The part size was their
		// offset, including when the last append finished before a restart.
		if !first {
			st, err := os.Stat(part)
			if err != nil {
				return reply, 0, err
			}
			meta.Offset = st.Size()
		}
		// A request that may publish saved its intent under this id first.
		id, _ := ctx.Value(plannedAuditKey{}).(string)
		if id == "" {
			fresh, err := domain.NewID()
			if err != nil {
				return reply, 0, err
			}
			id = string(fresh)
		}
		meta.AuditID = id
		if err := saveChunkMeta(state, meta); err != nil {
			return reply, 0, err
		}
	}
	switch {
	case c.Start == meta.Offset:
		// Each accepted part moves the saved offset, so each one is audited.
		// The offset and the part's pending row, with its sender, are saved
		// together. The row commits with the answer. If the transaction rolls
		// back, or the core stops first, a later transaction that holds this
		// upload's lock writes it: the failed request's own recovery, the next
		// request on this upload, or cleanup. A replayed part writes no row.
		if err := writeChunk(part, c, in); err != nil {
			return reply, 0, err
		}
		row, err := domain.NewID()
		if err != nil {
			return reply, 0, err
		}
		part := pendingPart{Note: fmt.Sprintf("bytes %d to %d of %d", c.Start, c.End, c.Total), By: senderOf(p), Row: row}
		meta.Offset, meta.LastFrom, meta.LastSHA = c.End+1, c.Start, c.SHA256
		meta.Pending = append(meta.Pending, part)
		if err := saveChunkMeta(state, meta); err != nil {
			return reply, 0, err
		}
		if err := b.recordReceived(ctx, meta.AuditID, part); err != nil {
			return reply, 0, err
		}
	case c.End+1 == meta.Offset && c.Start == meta.LastFrom && c.SHA256 == meta.LastSHA:
		// The offset survived, but the reply or its database commit may not
		// have. In particular, the last chunk can retry publication.
	case meta.Offset == meta.Total && c.End+1 == meta.Total && meta.LastSHA == "":
		// A full part from the older format can finish with its last chunk.
		f, err := os.Open(part)
		if err != nil {
			return reply, 0, err
		}
		h := sha256.New()
		_, err = io.CopyN(h, io.NewSectionReader(f, c.Start, c.End-c.Start+1), c.End-c.Start+1)
		_ = f.Close()
		if err != nil {
			return reply, 0, err
		}
		if hex.EncodeToString(h.Sum(nil)) != c.SHA256 {
			return reply, 0, uploadOffsetConflict(meta.Offset)
		}
		meta.LastFrom, meta.LastSHA = c.Start, c.SHA256
		if err := saveChunkMeta(state, meta); err != nil {
			return reply, 0, err
		}
	default:
		return reply, 0, uploadOffsetConflict(meta.Offset)
	}
	reply = backupUploadReply{Token: c.Token, Bytes: meta.Offset, NextOffset: meta.Offset, Complete: meta.Offset == meta.Total}
	if reply.Complete {
		sum, err := b.publishUpload(ctx, p, base, meta)
		if err != nil {
			return reply, 0, err
		}
		reply.Checksum = &sum
	}
	return reply, status, nil
}

// auditReceived writes, under each part's sender, the rows of received parts
// that an earlier request saved on disk but whose rows never committed. The
// caller holds the upload's lock, so no other request writes these rows at the
// same time. A row this transaction can see before it writes any has committed,
// so that part leaves the list. A part whose row it writes stays listed until a
// later transaction sees the row: if this one rolls back, nothing is lost. Only
// the listed parts' rows are looked up, by their ids, so the work grows with the
// parts still listed and not with every part the upload has had. It reports
// whether it wrote any.
func (b *backups) auditReceived(ctx context.Context, meta *chunkMeta) (bool, error) {
	if len(meta.Pending) == 0 {
		return false, nil
	}
	ids := make([]domain.ID, len(meta.Pending))
	for i, part := range meta.Pending {
		ids[i] = part.Row
	}
	rows, err := b.app.Audit.Rows(ctx, audit.RowQuery{Entity: "backup_upload", EntityID: domain.ID(meta.AuditID), Field: "received", IDs: ids})
	if err != nil {
		return false, err
	}
	seen := make(map[domain.ID]bool, len(rows))
	for _, row := range rows {
		seen[row.ID] = true
	}
	wrote := false
	waiting := meta.Pending[:0]
	for _, part := range meta.Pending {
		if seen[part.Row] {
			continue
		}
		if err := b.recordReceived(ctx, meta.AuditID, part); err != nil {
			return wrote, err
		}
		wrote = true
		waiting = append(waiting, part)
	}
	meta.Pending = waiting
	return wrote, nil
}

// recordReceived writes a part's received row under its sender and its row id.
func (b *backups) recordReceived(ctx context.Context, auditID string, part pendingPart) error {
	if part.Row.IsZero() {
		return errors.New("backup upload: a received part has no audit row id")
	}
	_, err := b.app.Audit.Record(ctx, part.By.principal(), audit.Change{Entity: "backup_upload", EntityID: domain.ID(auditID), Field: "received", New: part.Note, ID: part.Row})
	return err
}

// recoverReceived writes the rows of parts that a failed request saved before
// its transaction rolled back. It takes the upload's lock in a new transaction;
// if another request holds it, that request writes them.
func (b *backups) recoverReceived(ctx context.Context, token string) {
	if token == "" {
		return
	}
	state := filepath.Join(b.uploads, token+".part.json")
	_ = audit.WithTx(ctx, b.app.Pool, func(ctx context.Context) error {
		locked, err := b.tryUploadLock(ctx, token)
		if err != nil || !locked {
			return err
		}
		meta, err := readChunkMeta(state)
		if err != nil {
			return nil
		}
		_, err = b.auditReceived(ctx, &meta)
		return err
	})
}

func uploadOffsetConflict(offset int64) error {
	return domain.Conflict(fmt.Sprintf("the upload has %d bytes; send the chunk that starts at byte %d", offset, offset))
}

// writeChunk puts a staged part into the upload. A part that starts at byte 0
// is the whole of the upload so far, so the staged file is renamed into place,
// replacing any bytes an earlier append left, and is never copied. A later
// part is appended at its start.
func writeChunk(part string, c uploadChunk, in *os.File) error {
	if c.Start == int64(len("")) {
		if err := in.Sync(); err != nil {
			return err
		}
		if err := os.Rename(in.Name(), part); err != nil {
			return err
		}
		return syncUploadDir(filepath.Dir(part))
	}
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() < c.Start {
		return io.ErrUnexpectedEOF
	}
	// Discard bytes from any append that stopped before saving the offset.
	if err := f.Truncate(c.Start); err != nil {
		return err
	}
	if _, err := f.Seek(c.Start, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.CopyN(f, in, c.End-c.Start+1); err != nil {
		return err
	}
	return f.Sync()
}

func readChunkMeta(path string) (chunkMeta, error) {
	var meta chunkMeta
	raw, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(raw, &meta)
	}
	return meta, err
}

func saveChunkMeta(path string, meta chunkMeta) error {
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	return saveUploadFile(path, raw)
}

func saveUploadFile(path string, raw []byte) error {
	f, err := os.OpenFile(path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	return syncUploadDir(filepath.Dir(path))
}

func syncUploadDir(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// publishUpload moves a complete part to its interim name and records the
// uploaded row in the caller's transaction. The caller gives the archive its
// finished name with settlePublished once that transaction has committed.
func (b *backups) publishUpload(ctx context.Context, p domain.Principal, base string, meta chunkMeta) (string, error) {
	part, archive := base+".part", base+publishingArchiveSuffix
	done, err := b.uploadAudited(ctx, meta.AuditID)
	if err != nil {
		return "", err
	}
	if done {
		return meta.Checksum, nil
	}
	st, err := os.Stat(part)
	switch {
	case err == nil:
		if !st.Mode().IsRegular() || st.Size() != meta.Total {
			return "", io.ErrUnexpectedEOF
		}
		if meta.Checksum == "" {
			meta.Checksum, err = fileSHA(ctx, part)
			if err != nil {
				return "", err
			}
			if err := saveChunkMeta(base+".part.json", meta); err != nil {
				return "", err
			}
		}
		if meta.BackupID != "" {
			if err := saveUploadFile(base+".id", []byte(meta.BackupID)); err != nil {
				return "", err
			}
		}
		// The request saved the intent before its transaction began. A failed
		// rename is saved after the transaction rolls back. The success row
		// commits with the replayable answer.
		if err := os.Rename(part, archive); err != nil {
			var link *os.LinkError
			cause := err
			if errors.As(err, &link) {
				cause = link.Err // Keep the upload token out of the audit log.
			}
			auditErr := b.noteUpload(ctx, p, meta.AuditID, "failed", "rename archive: "+cause.Error())
			return "", errors.Join(err, auditErr)
		}
	case errors.Is(err, os.ErrNotExist) && meta.Checksum != "":
		// The rename may have succeeded before the database transaction
		// committed. Restore still checks the outcome row.
		st, err := os.Stat(archive)
		if err != nil {
			return "", err
		}
		if !st.Mode().IsRegular() || st.Size() != meta.Total {
			return "", io.ErrUnexpectedEOF
		}
	default:
		return "", err
	}
	if err := syncUploadDir(filepath.Dir(base)); err != nil {
		return "", err
	}
	if err := b.record(ctx, p, "backup_upload", meta.AuditID, "uploaded", meta.Checksum); err != nil {
		return "", err
	}
	return meta.Checksum, nil
}

// settlePublished gives a published upload, whose uploaded row has committed,
// its finished name, then removes its sidecar. An archive that is already
// renamed, or gone after a restore, needs no rename. The sidecar stays if the
// rename fails, so a reader can still check the audit row and try again.
func settlePublished(base string) error {
	err := os.Rename(base+publishingArchiveSuffix, base+uploadedArchiveSuffix)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := syncUploadDir(filepath.Dir(base)); err != nil {
		return err
	}
	_ = os.Remove(base + ".part.json")
	return nil
}

// settleUpload finishes a publish whose core stopped after the commit and
// before the rename. An archive under its interim name takes its finished
// name only when the upload's uploaded row has committed. Without a sidecar
// or a committed row, it stays unfinished, and cleanup removes it once idle.
func (b *backups) settleUpload(ctx context.Context, base string) error {
	if _, err := os.Stat(base + publishingArchiveSuffix); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	meta, err := readChunkMeta(base + ".part.json")
	if err != nil || meta.AuditID == "" {
		return nil
	}
	done, err := b.uploadAudited(ctx, meta.AuditID)
	if err != nil || !done {
		return err
	}
	return settlePublished(base)
}

func (b *backups) uploadAudited(ctx context.Context, id string) (bool, error) {
	rows, err := b.app.Audit.Rows(ctx, audit.RowQuery{Entity: "backup_upload", EntityID: domain.ID(id), Field: "uploaded"})
	return len(rows) > 0, err
}

func (b *backups) uploadReady(ctx context.Context, base string) (bool, error) {
	meta, err := readChunkMeta(base + ".part.json")
	if errors.Is(err, os.ErrNotExist) {
		return true, nil // Published upload, including those from older cores.
	}
	if err != nil || meta.AuditID == "" || meta.Offset != meta.Total {
		return false, err
	}
	return b.uploadAudited(ctx, meta.AuditID)
}

// sweepChunks leaves busy uploads alone. The offset and age are read under the
// same database lock the writer takes, even when two cores share the folder.
// sweepHourly clears unfinished uploads and kept copies past their time,
// even when no new upload starts.
func (b *backups) sweepHourly(ctx context.Context) {
	b.sweepChunks(ctx)
	b.sweepLegacyCopies(ctx)
	b.sweepFormUploads()
}

func (b *backups) sweepChunks(ctx context.Context) {
	hours, err := b.app.intSetting(ctx, "backups.unfinished_upload_hours")
	if err != nil {
		return
	}
	keep, err := time.ParseDuration(strconv.Itoa(hours) + "h")
	if err == nil {
		b.sweepIdleChunks(ctx, time.Now().Add(-keep))
	}
}

func (b *backups) sweepIdleChunks(ctx context.Context, cutoff time.Time) {
	sweepIncoming(b.uploads, cutoff)
	metas, _ := filepath.Glob(filepath.Join(b.uploads, "*.part.json"))
	for _, state := range metas {
		token := strings.TrimSuffix(filepath.Base(state), ".part.json")
		if !uploadToken.MatchString(token) {
			continue
		}
		if ctx.Err() != nil {
			return
		}
		// A pass that writes a part's row keeps the upload's files until that
		// row has committed, so a second pass deletes them.
		for range []struct{}{{}, {}} {
			wrote := false
			err := audit.WithTx(context.WithoutCancel(ctx), b.app.Pool, func(ctx context.Context) error {
				locked, err := b.tryUploadLock(ctx, token)
				if err != nil || !locked {
					return err
				}
				wrote, err = b.sweepIdleUpload(ctx, state, cutoff)
				return err
			})
			if err != nil || !wrote {
				break
			}
		}
	}
}

// sweepIdleUpload removes an idle upload's files. If it has to write rows for
// parts on disk first, it writes them, keeps the files and reports true; the
// files go in a later transaction, once those rows have committed.
func (b *backups) sweepIdleUpload(ctx context.Context, state string, cutoff time.Time) (bool, error) {
	base := strings.TrimSuffix(state, ".part.json")
	// A committed upload whose rename was cut short gets its finished name,
	// whatever its age.
	if err := b.settleUpload(ctx, base); err != nil {
		return false, err
	}
	info, err := os.Stat(state)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || info.ModTime().After(cutoff) {
		return false, err
	}
	if info, err := os.Stat(base + ".part"); err == nil && info.ModTime().After(cutoff) {
		return false, nil
	}
	// A request that still writes the part holds its file lock, even when its
	// bytes pause past the cutoff.
	release, busy, err := lockIdlePart(base + ".part")
	if err != nil || busy {
		return false, err
	}
	defer release()
	meta, err := readChunkMeta(state)
	if err != nil {
		return false, err
	}
	// Rows for parts already on disk outlast the part itself, under the
	// sender each part was saved with.
	wrote, err := b.auditReceived(ctx, &meta)
	if err != nil || wrote {
		return wrote, err
	}
	if meta.AuditID != "" && meta.Offset == meta.Total {
		done, err := b.uploadAudited(ctx, meta.AuditID)
		if err != nil {
			return false, err
		}
		if done {
			return false, settlePublished(base)
		}
		// Keep the restore gate if cleanup cannot remove a pending archive.
		// The finished name is checked too, for a pending archive an earlier
		// build of this core left there.
		for _, name := range []string{base + publishingArchiveSuffix, base + uploadedArchiveSuffix} {
			if err := os.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
		}
		if err := syncUploadDir(filepath.Dir(base)); err != nil {
			return false, err
		}
		_ = os.Remove(base + ".id")
		_ = os.Remove(base + ".id.tmp")
	}
	_ = os.Remove(base + ".part")
	_ = os.Remove(state + ".tmp")
	return false, os.Remove(state)
}

// sweepIncoming removes request bodies a stopped core left staged in the
// uploads folder. A body whose request still holds its file lock stays, even
// past the cutoff.
func sweepIncoming(dir string, cutoff time.Time) {
	names, _ := filepath.Glob(filepath.Join(dir, incomingPrefix+"*"))
	for _, name := range names {
		if info, err := os.Stat(name); err != nil || info.ModTime().After(cutoff) {
			continue
		}
		release, busy, err := lockIdlePart(name)
		if err != nil || busy {
			continue
		}
		_ = os.Remove(name)
		release()
	}
}
