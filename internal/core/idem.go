package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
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
}

// idempotentTx runs fn in one transaction on the core pool, once per caller, operation
// and Idempotency-Key (contract idempotencyKey), the way trust's idem does for the
// ledger. The same key and body inside api.idempotency_retention_hours replays the
// stored answer and runs nothing, so it writes and emits nothing; the same key with a
// different body is idempotency_conflict. A transaction-scoped advisory lock on the
// triple makes a concurrent repeat wait for the first to commit and then replay it. An
// empty key runs fn in a transaction with nothing stored. A replay first checks the
// stored answer's matter walls again (replayWall). fn's writes use audit.Tx on
// ctx, so they commit with the stored answer or not at all.
func (a *App) idempotentTx(ctx context.Context, p domain.Principal, op, key string, body []byte, fn func(ctx context.Context) (idemResult, error)) (res idemResult, replay bool, err error) {
	if len(key) > domain.IdempotencyKeyMaxChars {
		return idemResult{}, false, domain.Invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters")
	}
	err = audit.WithTx(ctx, a.Pool, func(ctx context.Context) error {
		if key == "" {
			res, err = fn(ctx)
			return err
		}
		tx := audit.Tx(ctx, a.Pool)
		sum := sha256.Sum256(body)
		hash := hex.EncodeToString(sum[:])
		actor := idempotencyActor(p)
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text, 0))`,
			"togavsu.core_idempotency/"+actor+"/"+op+"/"+key); err != nil {
			return err
		}
		hours, err := a.intSetting(ctx, "api.idempotency_retention_hours")
		if err != nil {
			return err
		}
		keep, err := time.ParseDuration(strconv.Itoa(hours) + "h")
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		var stored, response string
		var status int
		var at int64
		err = tx.QueryRowContext(ctx, `SELECT request_hash, status, response, created_at FROM core_idempotency WHERE actor = $1 AND operation = $2 AND idem_key = $3`,
			actor, op, key).Scan(&stored, &status, &response, &at)
		switch {
		case err == nil && domain.FromUnixMicro(at).Add(keep).After(now):
			if stored != hash {
				return &domain.APIError{Code: domain.CodeIdempotencyConflict, Message: "this Idempotency-Key was used with a different body"}
			}
			if err := a.replayWall(ctx, p, body, response); err != nil {
				return err
			}
			res, replay = idemResult{Status: status, Body: json.RawMessage(response)}, true
			return nil
		case err == nil:
			// Past retention: the key is free again.
			if _, err := tx.ExecContext(ctx, `DELETE FROM core_idempotency WHERE actor = $1 AND operation = $2 AND idem_key = $3`, actor, op, key); err != nil {
				return err
			}
		case !errors.Is(err, sql.ErrNoRows):
			return err
		}
		if res, err = fn(ctx); err != nil {
			return err
		}
		out, err := json.Marshal(res.Body)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO core_idempotency (actor, operation, idem_key, request_hash, status, response, created_at) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			actor, op, key, hash, res.Status, string(out), domain.UnixMicroUTC(now))
		return err
	})
	return res, replay, err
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
	if key == "" {
		return idemResult{}, false, nil
	}
	if len(key) > domain.IdempotencyKeyMaxChars {
		return idemResult{}, false, domain.Invalid("Idempotency-Key", "an Idempotency-Key is at most 200 characters")
	}
	var stored, response string
	var status int
	var at int64
	err := a.Pool.QueryRowContext(ctx, `SELECT request_hash, status, response, created_at FROM core_idempotency WHERE actor = $1 AND operation = $2 AND idem_key = $3`,
		idempotencyActor(p), op, key).Scan(&stored, &status, &response, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return idemResult{}, false, nil
	}
	if err != nil {
		return idemResult{}, false, err
	}
	hours, err := a.intSetting(ctx, "api.idempotency_retention_hours")
	if err != nil {
		return idemResult{}, false, err
	}
	keep, err := time.ParseDuration(strconv.Itoa(hours) + "h")
	if err != nil {
		return idemResult{}, false, err
	}
	if !domain.FromUnixMicro(at).Add(keep).After(time.Now().UTC()) {
		return idemResult{}, false, nil
	}
	sum := sha256.Sum256(body)
	if stored != hex.EncodeToString(sum[:]) {
		return idemResult{}, false, &domain.APIError{Code: domain.CodeIdempotencyConflict, Message: "this Idempotency-Key was used with a different body"}
	}
	if err := a.replayWall(ctx, p, body, response); err != nil {
		return idemResult{}, false, err
	}
	return idemResult{Status: status, Body: json.RawMessage(response)}, true, nil
}

// replayWall checks a stored answer's matters again before it is replayed
// (domain.Policy.ReplayBlocked): someone walled out of a matter after the first request
// gets not_found, as a read of that matter would, and an admin passes.
func (a *App) replayWall(ctx context.Context, p domain.Principal, body []byte, response string) error {
	blocked, err := a.Practice.Policy.ReplayBlocked(ctx, p, body, []byte(response))
	if err != nil {
		return err
	}
	if blocked {
		return domain.NotFound("matter")
	}
	return nil
}

// intSetting reads an integer setting through the registry.
func (a *App) intSetting(ctx context.Context, key string) (int, error) {
	raw, err := a.Settings.Get(ctx, key)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(raw)
}

func idempotencyActor(p domain.Principal) string {
	return string(p.UserID) + "|" + p.ModuleID + "|" + string(p.TokenID)
}
