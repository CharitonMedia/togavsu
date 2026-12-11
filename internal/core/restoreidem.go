package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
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
// runs again. The answers live in this process, not in core_idempotency: a restore
// replaces the database, so a stored answer would vanish with the rows it guards, and
// the waiting restore these keys protect lives in this process too.
type restoreKeys struct {
	mu   sync.Mutex
	seen map[string]*restoreKeyed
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
		if k.seen == nil {
			k.seen = map[string]*restoreKeyed{}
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
