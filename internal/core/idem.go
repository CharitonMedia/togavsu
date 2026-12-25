package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
)

// idemResult is one write's answer: its status and JSON body.
type idemResult struct {
	Status int
	Body   any
	// Refused marks a layout write whose mutation was rolled back inside the
	// idempotent key's transaction, but the refusal itself was persisted so that
	// a retry replays the refusal instead of re-running the change.
	Refused bool
}

// layoutIdem is the dashboard's stored-response hook: movePanel replays the stored
// answer and does not move, audit, or publish again. A reused key with a different
// body is idempotency_conflict.
func (a *App) layoutIdem(ctx context.Context, p domain.Principal, op, key string, body []byte, fn func(context.Context) (int, any, error)) (int, any, bool, error) {
	res, replay, err := a.idempotentTx(ctx, p, op, key, body, func(ctx context.Context) (idemResult, error) {
		status, out, err := fn(ctx)
		if err != nil {
			if ref, ok := err.(*domain.IdemRefusal); ok {
				return idemResult{Status: ref.Status, Body: json.RawMessage(ref.Body), Refused: true}, nil
			}
			return idemResult{}, err
		}
		return idemResult{Status: status, Body: out}, nil
	})
	if err != nil {
		return 0, nil, false, err
	}
	return res.Status, res.Body, replay, nil
}

// idempotentTx runs fn in one transaction on the core pool, once per caller, operation
// and Idempotency-Key (contract idempotencyKey), the way trust's idem does for the
// ledger. The same key and body inside api.idempotency_retention_hours replays the
// stored answer and runs nothing, so it writes and emits nothing; the same key with a
// different body is idempotency_conflict. A transaction-scoped advisory lock on the
// triple makes a concurrent repeat wait for the first to commit and then replay it. An
// empty key runs fn in a transaction with nothing stored. fn's writes use audit.Tx on
// ctx, so they commit with the stored answer or not at all.
func (a *App) idempotentTx(ctx context.Context, p domain.Principal, op, key string, body []byte, fn func(ctx context.Context) (idemResult, error)) (res idemResult, replay bool, err error) {
	if len(key) > domain.IdempotencyKeyMaxChars {
		return idemResult{}, false, domain.Invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters")
	}
	// Settings read through the pool, so read this one before the
	// transaction holds a connection. A full pool cannot then hang a request.
	var keep time.Duration
	if key != "" {
		if keep, err = a.idemKeep(ctx); err != nil {
			return idemResult{}, false, err
		}
	}
	return a.idempotentTxKeep(ctx, p, op, key, body, keep, fn)
}

// idempotentTxKeep is idempotentTx with the retention already read. Inside a
// transaction the caller opened, it runs in that transaction.
func (a *App) idempotentTxKeep(ctx context.Context, p domain.Principal, op, key string, body []byte, keep time.Duration, fn func(ctx context.Context) (idemResult, error)) (res idemResult, replay bool, err error) {
	err = audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
		if key == "" {
			res, err = fn(ctx)
			return err
		}
		tx := audit.Tx(ctx, a.Pool)
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`, idemLockName(p, op, key)); err != nil {
			return err
		}
		if res, replay, err = idemCheck(ctx, tx, p, op, key, body, keep); err != nil || replay {
			return err
		}
		// A savepoint before the work lets a refused layout write roll its change
		// back while the key's lock is still held, so the refusal is recorded and a
		// concurrent same-key request cannot race between the two. idemCheck ran
		// first, so its stale-record delete is outside the savepoint.
		if _, err := tx.ExecContext(ctx, `SAVEPOINT idem_work`); err != nil {
			return err
		}
		if res, err = fn(ctx); err != nil {
			return err
		}
		if res.Refused {
			// The layout change was refused: undo the mutation but keep the
			// transaction, and persist the refusal under this key while its
			// advisory lock is still held.
			if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT idem_work`); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT idem_work`); err != nil {
			return err
		}
		out, err := json.Marshal(res.Body)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO core_idempotency (actor, operation, idem_key, request_hash, status, response, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			idempotencyActor(p), op, key, idemHash(body), res.Status, string(out), domain.UnixMicroUTC(time.Now().UTC()))
		return err
	})
	return res, replay, err
}

// idemKeep reads api.idempotency_retention_hours through the pool.
func (a *App) idemKeep(ctx context.Context) (time.Duration, error) {
	hours, err := a.intSetting(ctx, "api.idempotency_retention_hours")
	if err != nil {
		return 0, err
	}
	return time.ParseDuration(strconv.Itoa(hours) + "h")
}

// idemLockName names the advisory lock on the caller, op and key. A
// transaction's lock and a session's lock on it are the same lock.
func idemLockName(p domain.Principal, op, key string) string {
	return "togavsu.core_idempotency/" + idempotencyActor(p) + "/" + op + "/" + key
}

func idemHash(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// idemCheck decides, for a caller that holds the key's lock, whether a stored answer
// replays: found and inside keep, it replays, or is idempotency_conflict for a
// different body. A stored answer past keep is deleted, so the key is free again.
func idemCheck(ctx context.Context, tx audit.Querier, p domain.Principal, op, key string, body []byte, keep time.Duration) (idemResult, bool, error) {
	actor := idempotencyActor(p)
	var stored, response string
	var status int
	var at int64
	err := tx.QueryRowContext(ctx, `SELECT request_hash, status, response, created_at FROM core_idempotency WHERE actor = $1 AND operation = $2 AND idem_key = $3`,
		actor, op, key).Scan(&stored, &status, &response, &at)
	switch {
	case err == nil && domain.FromUnixMicro(at).Add(keep).After(time.Now().UTC()):
		if stored != idemHash(body) {
			return idemResult{}, false, idemConflict()
		}
		return idemResult{Status: status, Body: json.RawMessage(response)}, true, nil
	case err == nil:
		// Past retention: the key is free again.
		_, err = tx.ExecContext(ctx, `DELETE FROM core_idempotency WHERE actor = $1 AND operation = $2 AND idem_key = $3`, actor, op, key)
		return idemResult{}, false, err
	case errors.Is(err, sql.ErrNoRows):
		return idemResult{}, false, nil
	default:
		return idemResult{}, false, err
	}
}

// editorIdem is the Idempotency-Key handling for createPleading (editor.Handler.Idem).
// A stored answer for the key and body is returned first and nothing runs. Otherwise
// prepare renders the pleading with no transaction or pool connection held, and fn
// files it inside idempotentTx, which stores the answer. Files that fn creates hold
// their after-commit work until that transaction commits, and a rollback drops the
// bytes they stored (files.AfterCommit).
func (a *App) editorIdem(ctx context.Context, p domain.Principal, op, key string, body []byte, prepare func(ctx context.Context) error, fn func(ctx context.Context) (int, any, error)) (int, any, error) {
	if res, ok, err := a.idemStored(ctx, p, op, key, body); err != nil || ok {
		return res.Status, res.Body, err
	}
	if err := prepare(ctx); err != nil {
		return 0, nil, err
	}
	ctx, finish := files.AfterCommit(ctx)
	res, _, err := a.idempotentTx(ctx, p, op, key, body, func(ctx context.Context) (idemResult, error) {
		status, out, err := fn(ctx)
		return idemResult{Status: status, Body: out}, err
	})
	finish(err)
	return res.Status, res.Body, err
}

// idemStored reads idempotentTx's stored answer for the caller, op and key without a
// transaction or lock: found when one is inside api.idempotency_retention_hours, and
// idempotency_conflict when it was stored for a different body. idempotentTx still
// decides under its lock; this only spares a repeat the work before it.
func (a *App) idemStored(ctx context.Context, p domain.Principal, op, key string, body []byte) (idemResult, bool, error) {
	hash, res, found, err := a.idemLookup(ctx, p, op, key)
	if err != nil || !found {
		return idemResult{}, false, err
	}
	if hash != idemHash(body) {
		return idemResult{}, false, idemConflict()
	}
	return res, true, nil
}

// idemLookup reads the stored answer for the caller, op and key, and the hash of
// the request it answered, without a transaction or lock. found is false when no
// answer is inside api.idempotency_retention_hours. A stored answer never changes
// while it is kept, so a caller may hash a large body as it streams and compare it
// with hash afterward, without keeping the body.
func (a *App) idemLookup(ctx context.Context, p domain.Principal, op, key string) (hash string, res idemResult, found bool, err error) {
	if key == "" {
		return "", idemResult{}, false, nil
	}
	if len(key) > domain.IdempotencyKeyMaxChars {
		return "", idemResult{}, false, domain.Invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters")
	}
	var response string
	var status int
	var at int64
	err = a.Pool.QueryRowContext(ctx, `SELECT request_hash, status, response, created_at FROM core_idempotency WHERE actor = $1 AND operation = $2 AND idem_key = $3`,
		idempotencyActor(p), op, key).Scan(&hash, &status, &response, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", idemResult{}, false, nil
	}
	if err != nil {
		return "", idemResult{}, false, err
	}
	keep, err := a.idemKeep(ctx)
	if err != nil {
		return "", idemResult{}, false, err
	}
	if !domain.FromUnixMicro(at).Add(keep).After(time.Now().UTC()) {
		return "", idemResult{}, false, nil
	}
	return hash, idemResult{Status: status, Body: json.RawMessage(response)}, true, nil
}

// rememberLayoutIdem stores a refused layout answer after the mutation's
// transaction rolled back. A retry inside the retention window replays it.
func (a *App) rememberLayoutIdem(ctx context.Context, p domain.Principal, op, key string, body []byte, status int, response []byte) error {
	if key == "" || status < http.StatusBadRequest || status >= http.StatusInternalServerError {
		return nil
	}
	keep, err := a.idemKeep(ctx)
	if err != nil {
		return err
	}
	_, _, err = a.idempotentTxKeep(ctx, p, op, key, body, keep, func(context.Context) (idemResult, error) {
		return idemResult{Status: status, Body: json.RawMessage(response)}, nil
	})
	return err
}

// idemConflict is the refusal for a key reused with a different body.
func idemConflict() error {
	return &domain.APIError{Code: domain.CodeIdempotencyConflict, Message: "this Idempotency-Key was used with a different body"}
}

// intSetting reads an integer setting through the registry.
func (a *App) intSetting(ctx context.Context, key string) (int, error) {
	raw, err := a.Settings.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(raw)
}

// idempotencyActor names the caller a saved answer belongs to: the person, the module and
// the token. A module gets a new token when it is updated or enabled again, so a caller
// acting through a module is named by the person and the module, with the token left
// empty, and its repeat after either still finds the first answer.
func idempotencyActor(p domain.Principal) string {
	if p.ModuleID != "" {
		return string(p.UserID) + "|" + p.ModuleID + "|"
	}
	return string(p.UserID) + "|" + p.ModuleID + "|" + string(p.TokenID)
}

// fileIdem is the files handler's Idempotency-Key store (files.Idem): this store, for
// every file, upload, folder and storage write the contract lists with the header.
type fileIdem struct{ a *App }

// Once is idempotentTx.
func (f fileIdem) Once(ctx context.Context, p domain.Principal, op, key string, request []byte, fn func(ctx context.Context) (int, any, error)) (int, any, bool, error) {
	res, replay, err := f.a.idempotentTx(ctx, p, op, key, request, func(ctx context.Context) (idemResult, error) {
		status, out, err := fn(ctx)
		return idemResult{Status: status, Body: out}, err
	})
	return res.Status, res.Body, replay, err
}

// Stored is idemLookup. An upload chunk compares the hash of the bytes it streams with
// the stored one, so the chunk is never kept.
func (f fileIdem) Stored(ctx context.Context, p domain.Principal, op, key string) (files.StoredAnswer, bool, error) {
	hash, res, found, err := f.a.idemLookup(ctx, p, op, key)
	if err != nil || !found {
		return files.StoredAnswer{}, false, err
	}
	return files.StoredAnswer{Status: res.Status, Body: res.Body, Same: func(request []byte) bool { return idemHash(request) == hash }}, true, nil
}

// Forget deletes the caller's stored answers for op.
func (f fileIdem) Forget(ctx context.Context, p domain.Principal, op string) error {
	_, err := audit.Conn(ctx, f.a.Pool).ExecContext(ctx, `DELETE FROM core_idempotency WHERE actor = $1 AND operation = $2`, idempotencyActor(p), op)
	return err
}
