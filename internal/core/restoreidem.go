package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// restoreKeys is the Idempotency-Key replay for POST /api/v1/restores and DELETE
// /api/v1/restores/scheduled, with idempotentTx's rules: the same caller, operation, key
// and body inside api.idempotency_retention_hours gets the first answer again and runs
// nothing; the same key with another body is idempotency_conflict; a repeat that comes
// while the first still runs waits for it; a write that fails keeps nothing, so a retry
// runs again. The answers are kept in the uploads folder, not in core_idempotency: a
// restore replaces the database and restarts the core, and a retry that comes after
// either must still get the first answer, not a second countdown or call-off.
type restoreKeys struct {
	mu     sync.Mutex
	file   string // where the answers outlast a restart
	loaded bool
	seen   map[string]*restoreKeyed
}

// restoreKeysFile is the answers' file in the uploads folder. It is no upload token,
// so nothing that sweeps uploads touches it.
const restoreKeysFile = ".restore-keys.json"

// savedKey is one answer as the file holds it.
type savedKey struct {
	ID     string          `json:"id"`
	Hash   string          `json:"hash"`
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
	At     time.Time       `json:"at"`
}

// load reads the answers an earlier process kept. Callers hold mu.
func (k *restoreKeys) load() {
	k.loaded = true
	if k.seen == nil {
		k.seen = map[string]*restoreKeyed{}
	}
	if k.file == "" {
		return
	}
	raw, err := os.ReadFile(k.file)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("backups: the restore Idempotency-Key answers could not be read: %v", err)
		}
		return
	}
	var saved []savedKey
	if err := json.Unmarshal(raw, &saved); err != nil {
		log.Printf("backups: the restore Idempotency-Key answers could not be read: %v", err)
		return
	}
	for _, s := range saved {
		done := make(chan struct{})
		close(done)
		k.seen[s.ID] = &restoreKeyed{hash: s.Hash, done: done, ok: true, status: s.Status, body: s.Body, at: s.At}
	}
}

// save writes every answer to the file, whole, through a temporary file so a crash
// mid-write leaves the last full set. Callers hold mu.
func (k *restoreKeys) save() error {
	if k.file == "" {
		return nil
	}
	saved := []savedKey{}
	for id, e := range k.seen {
		if !e.ok {
			continue
		}
		body, err := json.Marshal(e.body)
		if err != nil {
			return err
		}
		saved = append(saved, savedKey{ID: id, Hash: e.hash, Status: e.status, Body: body, At: e.at})
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(k.file), 0o700); err != nil {
		return err
	}
	tmp := k.file + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, k.file)
}

type restoreKeyed struct {
	hash   string
	done   chan struct{} // closed once the first request has its answer
	ok     bool          // the first request succeeded; status and body are its answer
	status int
	body   any
	at     time.Time
}

// do runs fn once for p's op and key. An empty key just runs fn.
func (k *restoreKeys) do(ctx context.Context, b *backups, p domain.Principal, op, key string, body []byte, fn func() (int, any, error)) (int, any, error) {
	if key == "" {
		return fn()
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
	sum := sha256.Sum256(body)
	hash := hex.EncodeToString(sum[:])
	id := idempotencyActor(p) + "\x00" + op + "\x00" + key
	for {
		k.mu.Lock()
		now := b.now()
		if !k.loaded {
			k.load()
		}
		for at, e := range k.seen {
			if e.ok && !e.at.Add(keep).After(now) {
				delete(k.seen, at)
			}
		}
		e, found := k.seen[id]
		if !found {
			e = &restoreKeyed{hash: hash, done: make(chan struct{})}
			k.seen[id] = e
			k.mu.Unlock()
			status, out, err := fn()
			k.mu.Lock()
			if err != nil {
				delete(k.seen, id)
			} else {
				e.ok, e.status, e.body, e.at = true, status, out, b.now()
				// The write is made, so a file that can't be written can't undo it.
				if serr := k.save(); serr != nil {
					log.Printf("backups: the answer for restore Idempotency-Key %q was not kept past a restart: %v", key, serr)
				}
			}
			close(e.done)
			k.mu.Unlock()
			return status, out, err
		}
		k.mu.Unlock()
		if e.hash != hash {
			return 0, nil, &domain.APIError{Code: domain.CodeIdempotencyConflict, Message: "this Idempotency-Key was used with a different body"}
		}
		select {
		case <-e.done:
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		}
		if e.ok {
			return e.status, e.body, nil
		}
		// The first request failed and kept nothing: this one runs.
	}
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
