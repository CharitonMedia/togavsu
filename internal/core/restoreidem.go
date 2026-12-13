package core

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// restoreKeys is the Idempotency-Key replay for POST /api/v1/restores and DELETE
// /api/v1/restores/scheduled, with idempotentTx's rules: the same caller, operation, key
// and body inside api.idempotency_retention_hours gets the first answer again and runs
// nothing; the same key with another body is idempotency_conflict; a repeat that comes
// while the first still runs waits for it; a write that fails keeps nothing, so a retry
// runs again, unless the supervisor may have taken it (errUnsettled): then the key
// stays, and a retry first asks the supervisor what its request id did. The answers are kept in the uploads folder, not in core_idempotency: a
// restore replaces the database and restarts the core, and a retry that comes after
// either must still get the first answer, not a second countdown or call-off.
type restoreKeys struct {
	mu     sync.Mutex
	file   string // where the answers outlast a restart
	loaded bool
	seen   map[string]*restoreKeyed
	run    chan struct{} // one keyed request at a time in this process
	// unsaved holds the keys whose last change the file may not have, nil for one
	// taken out. Each load lays them over what the file holds, so a retry in this
	// process gets the first answer even when writing it down failed.
	unsaved map[string]deferredRestore
}

// Only the durable pending intent that preceded this failed write may be replaced.
type deferredRestore struct {
	req, hash string
	at        time.Time
	result    *restoreKeyed
}

// runSlot is the one place a keyed request runs in this process.
func (k *restoreKeys) runSlot() chan struct{} {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.run == nil {
		k.run = make(chan struct{}, 1)
	}
	return k.run
}

// lockFile holds the keys file for one keyed request across every core process that
// shares the uploads folder, as an old and a new core do during an update. The
// holder reads the file fresh and writes it back before letting go, so neither
// process writes over a key the other kept, and a key still pending under the lock's
// holder is never taken for an orphan. The lock goes when its process does.
func (k *restoreKeys) lockFile(ctx context.Context) (func(), error) {
	if k.file == "" {
		return func() {}, nil
	}
	if err := os.MkdirAll(filepath.Dir(k.file), fs.ModePerm&0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(k.file+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := restoreFileLock(ctx, f, syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

// restoreKeysFile is the answers' file in the uploads folder. It is no upload token,
// so nothing that sweeps uploads touches it.
const restoreKeysFile = ".restore-keys.json"

// savedKey is one key as the file holds it: its answer, or Pending while its write
// runs. A key still pending when its process stopped may or may not have done its
// write; the next process asks before it does anything again.
type savedKey struct {
	ID      string          `json:"id"`
	Hash    string          `json:"hash"`
	Req     string          `json:"req,omitempty"`
	Pending bool            `json:"pending,omitempty"`
	Status  int             `json:"status,omitempty"`
	Body    json.RawMessage `json:"body,omitempty"`
	At      time.Time       `json:"at"`
}

// load reads the keys an earlier process kept. A file that is there but can't be
// read is an error: writing over it would lose the request ids a retry needs to ask
// about, so keyed restores wait until it reads. Callers hold mu.
func (k *restoreKeys) load() error {
	if k.seen == nil {
		k.seen = map[string]*restoreKeyed{}
	}
	if k.file == "" {
		k.loaded = true
		return nil
	}
	raw, err := os.ReadFile(k.file)
	if errors.Is(err, os.ErrNotExist) {
		k.loaded = true
		k.overlay()
		return nil
	}
	if err != nil {
		return fmt.Errorf("the restore Idempotency-Key answers could not be read: %w", err)
	}
	var saved []savedKey
	if err := json.Unmarshal(raw, &saved); err != nil {
		return fmt.Errorf("the restore Idempotency-Key answers could not be read: %w", err)
	}
	k.loaded = true
	for _, s := range saved {
		done := make(chan struct{})
		close(done)
		e := &restoreKeyed{hash: s.Hash, req: s.Req, done: done, at: s.At}
		if s.Pending {
			e.orphan = true
		} else {
			e.ok, e.status, e.body = true, s.Status, s.Body
		}
		k.seen[s.ID] = e
	}
	k.overlay()
	return nil
}

// overlay lays the changes the file missed over the keys just read, and tries once
// more to write them down. Callers hold mu.
func (k *restoreKeys) overlay() {
	if len(k.unsaved) == 0 {
		return
	}
	for id, change := range k.unsaved {
		current := k.seen[id]
		if current == nil || current.ok || current.req != change.req || current.hash != change.hash || !current.at.Equal(change.at) {
			delete(k.unsaved, id)
			continue
		}
		e := change.result
		if e == nil {
			delete(k.seen, id)
		} else {
			k.seen[id] = e
		}
	}
	if err := k.save(); err != nil {
		log.Printf("backups: restore Idempotency-Key answers still not kept past a restart: %v", err)
	}
}

// save writes every key to the file, whole, through a temporary file so a crash
// mid-write leaves the last full set. Callers hold mu.
func (k *restoreKeys) save() error { return k.saveChecked(nil) }

func (k *restoreKeys) saveChecked(beforeRename func() error) error {
	if k.file == "" {
		return nil
	}
	saved := []savedKey{}
	for id, e := range k.seen {
		s := savedKey{ID: id, Hash: e.hash, Req: e.req, At: e.at, Pending: !e.ok}
		if e.ok {
			body, err := json.Marshal(e.body)
			if err != nil {
				return err
			}
			s.Status, s.Body = e.status, body
		}
		saved = append(saved, s)
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(k.file), fs.ModePerm&0o700); err != nil {
		return err
	}
	if err := writeDurable(k.file, raw, beforeRename); err != nil {
		return err
	}
	k.unsaved = nil
	return nil
}

// writeDurable replaces path with raw so that it survives a host crash: the new file
// is synced before it is renamed into place, and the folder after. A pending key must
// be on disk before its restore goes to the supervisor, or a crash could lose the
// request id and a retry could send the restore again under a new one.
func writeDurable(path string, raw []byte, beforeRename func() error) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, fs.ModePerm&0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(raw); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if beforeRename != nil {
		if err := beforeRename(); err != nil {
			_ = os.Remove(tmp)
			return err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

type restoreKeyed struct {
	hash   string
	req    string        // the request id every run under this key sends the supervisor
	done   chan struct{} // closed once the first request has its answer
	ok     bool          // the first request succeeded; status and body are its answer
	orphan bool          // an earlier process took the key and stopped before it had an answer
	status int
	body   any
	at     time.Time // when the write began, or when its answer came
}

// restoreDid tells what a key's earlier run did when no answer was kept: its process
// stopped first, or the supervisor's answer was lost (errUnsettled). req is the
// request id that run sent. known is false when it did nothing that lasts, so the
// request runs again under the same id; an error leaves the key unsettled for the
// next try.
var errRestoreNeedsCheck = errors.New("restore needs archive validation")

type restoreDid func(req string) (status int, out any, known bool, err error)

// errUnsettled marks a write whose outcome isn't known: the supervisor may have
// taken it. The key keeps its request id, so a retry asks before it runs again.
type errUnsettled struct{ err error }

func (e errUnsettled) Error() string { return e.err.Error() }
func (e errUnsettled) Unwrap() error { return e.err }

// restoreKeysMACKey is the key the request digests in the keys file are made with,
// drawn from the installation's key so the file alone verifies nothing.
func restoreKeysMACKey(key []byte) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("togavsu restore Idempotency-Key digests"))
	return mac.Sum(nil)
}

// newRequestID is a fresh supervisor request id.
func newRequestID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(raw[:])
}

// do runs fn once for p's op and key, giving it the request id to send the
// supervisor. An empty key just runs fn with a fresh id. The key is written down as
// pending before fn runs, so a restart in the middle can't let a retry run fn a second
// time without first asking did what the first run did.
func (k *restoreKeys) do(ctx context.Context, b *backups, p domain.Principal, op, key string, body []byte, fn func(req string) (int, any, error), did restoreDid) (int, any, error) {
	if key == "" {
		status, out, err := fn(newRequestID())
		var un errUnsettled
		if errors.As(err, &un) {
			err = un.err
		}
		return status, out, err
	}
	if len(key) > domain.IdempotencyKeyMaxChars {
		return 0, nil, domain.Invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters")
	}
	hours, err := b.app.intSetting(ctx, "api.idempotency_retention_hours")
	if err != nil {
		return 0, nil, err
	}
	keep, err := time.ParseDuration(strconv.Itoa(hours) + "h")
	if err != nil {
		return 0, nil, err
	}
	// The body holds the backup passphrase, so the file keeps a keyed digest: without
	// this installation's key, a copy of the file can't be used to test passphrases.
	mac := hmac.New(sha256.New, restoreKeysMACKey(b.app.installKey))
	mac.Write(body)
	hash := hex.EncodeToString(mac.Sum(nil))
	id := idempotencyActor(p) + "\x00" + op + "\x00" + key
	// One keyed request at a time, here and in any other core on the same folder; each
	// reads the file fresh, so the keys are the ones every process kept.
	run := k.runSlot()
	select {
	case run <- struct{}{}:
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	}
	defer func() { <-run }()
	unlock, err := k.lockFile(ctx)
	if err != nil {
		log.Printf("backups: keyed restore refused: the Idempotency-Key answers could not be locked: %v", err)
		return 0, nil, err
	}
	defer unlock()
	k.mu.Lock()
	k.loaded, k.seen = false, nil
	k.mu.Unlock()
	// finish records fn's outcome for e and gives it to every waiter. Callers hold mu.
	finish := func(e *restoreKeyed, status int, out any, err error) error {
		if err == nil && e.ok && e.status == http.StatusAccepted {
			// commitCountdown already synced the exact answer before publication.
			close(e.done)
			return nil
		}
		change := deferredRestore{req: e.req, hash: e.hash, at: e.at}
		var un errUnsettled
		switch {
		case errors.As(err, &un):
			// The supervisor may have taken it: keep the key and its request id.
			e.orphan, e.at = true, b.now()
		case err != nil:
			delete(k.seen, id)
		default:
			e.ok, e.status, e.body, e.at = true, status, out, b.now()
		}
		// The write is made or refused either way; a file that can't be written can't
		// undo it. This process keeps the outcome and lays it over the file on each
		// later request, so a retry here gets the first answer and never runs it again;
		// a pending key the file keeps is asked about after a restart.
		if serr := k.save(); serr != nil {
			log.Printf("backups: restore Idempotency-Key %q was not kept past a restart: %v", key, serr)
			if k.unsaved == nil {
				k.unsaved = map[string]deferredRestore{}
			}
			if _, kept := k.seen[id]; kept {
				change.result = e
			}
			k.unsaved[id] = change
		}
		close(e.done)
		return err
	}
	for {
		k.mu.Lock()
		now := b.now()
		if !k.loaded {
			if err := k.load(); err != nil {
				k.mu.Unlock()
				log.Printf("backups: keyed restore refused: %v", err)
				return 0, nil, err
			}
		}
		for at, e := range k.seen {
			// Unresolved requests still need their original supervisor ID, even after response expiry.
			if e.ok && !e.at.Add(keep).After(now) {
				delete(k.seen, at)
				delete(k.unsaved, at)
			}
		}
		e, found := k.seen[id]
		if found && e.hash != hash {
			k.mu.Unlock()
			return 0, nil, &domain.APIError{Code: domain.CodeIdempotencyConflict, Message: "this Idempotency-Key was used with a different body"}
		}
		if found && e.orphan {
			// This process asks; a repeat that comes meanwhile waits for the answer.
			e.orphan, e.done = false, make(chan struct{})
			k.mu.Unlock()
			status, out, known, derr := did(e.req)
			k.mu.Lock()
			if derr != nil {
				e.orphan = true
				close(e.done)
				k.mu.Unlock()
				return 0, nil, derr
			}
			if known {
				finish(e, status, out, nil)
				k.mu.Unlock()
				return status, out, nil
			}
			if fn == nil {
				e.orphan = true
				close(e.done)
				k.mu.Unlock()
				return 0, nil, errRestoreNeedsCheck
			}
			if e.req == "" {
				e.req = newRequestID()
			}
			// The first request did nothing that lasts: run it now, under the same key.
			e.at = b.now()
			if serr := k.save(); serr != nil {
				log.Printf("backups: restore Idempotency-Key %q was not kept past a restart: %v", key, serr)
			}
			req := e.req
			k.mu.Unlock()
			status, out, err = fn(req)
			k.mu.Lock()
			err = finish(e, status, out, err)
			k.mu.Unlock()
			return status, out, err
		}
		if !found {
			if fn == nil {
				k.mu.Unlock()
				return 0, nil, errRestoreNeedsCheck
			}
			e = &restoreKeyed{hash: hash, req: newRequestID(), done: make(chan struct{}), at: now}
			k.seen[id] = e
			if serr := k.save(); serr != nil {
				// Without the pending mark a restart could run the write twice: refuse it.
				delete(k.seen, id)
				close(e.done)
				k.mu.Unlock()
				return 0, nil, serr
			}
			req := e.req
			k.mu.Unlock()
			status, out, err := fn(req)
			k.mu.Lock()
			err = finish(e, status, out, err)
			k.mu.Unlock()
			return status, out, err
		}
		done := e.done
		k.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
		k.mu.Lock()
		ok, status, out := e.ok, e.status, e.body
		k.mu.Unlock()
		if ok {
			return status, out, nil
		}
		// The first request failed and kept nothing, or its outcome still waits to be
		// asked about: go round again.
	}
}

// prepareCountdown syncs the pending request before arming. Only commitCountdown
// records the 202 after the timer exists. A crash here therefore takes the orphan
// reconciliation path, never replaying a countdown that was not published.
func (k *restoreKeys) prepareCountdown(req string) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, e := range k.seen {
		if e.req == req && !e.ok {
			return k.save()
		}
	}
	return nil // unkeyed
}

// commitCountdown runs with the timer installed but inhibited. A failed
// write leaves only an intent, never an acknowledged or runnable countdown.
func (k *restoreKeys) commitCountdown(p *pendingRestore, beforeRename func() error) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, e := range k.seen {
		if e.req != p.reqID || e.ok {
			continue
		}
		before := *e
		// Start the replay lifetime only after the last possible admission,
		// even when the countdown exceeds the normal key lifetime.
		e.ok, e.status, e.body, e.at = true, http.StatusAccepted, p.json(), p.startsAt.Add(restoreStartTimeout())
		if err := k.saveChecked(beforeRename); err != nil {
			*e = before
			return err
		}
		return nil
	}
	return nil // no idempotency key
}

// keyedBody is r's whole body, read once and put back for the handler.
func keyedBody(r *http.Request) ([]byte, error) {
	if r.Body == nil || r.Body == http.NoBody {
		return nil, nil
	}
	// decodeStrict's own limit, so a body it would take is never cut here.
	raw, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 1<<20))
	if err != nil {
		return nil, domain.Invalid("body", "request body must be a JSON object with the documented fields")
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	return raw, nil
}
