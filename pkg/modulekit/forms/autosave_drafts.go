package forms

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
)

const (
	autosaveDraftHeader   = "X-Togavsu-Autosave-Draft"
	autosaveFormHeader    = "X-Togavsu-Autosave-Form"
	autosaveCheckHeader   = "X-Togavsu-Autosave-Check"
	autosavePrepareHeader = "X-Togavsu-Autosave-Prepare"
)

var errAutosaveStale = errors.New("a newer draft was saved")
var errAutosaveDuplicate = errors.New("draft already saved")

// AutosaveAuthorize resolves the request to a stable key for the form record and
// checks permission to edit it. Return the same key on GET and POST, across URLs
// and viewers that edit the same answers. A form header is only a lookup hint.
// Return or wrap ErrAutosaveTransient if authorization cannot be checked.
type AutosaveAuthorize func(*http.Request) (string, error)

type autosaveFormKey struct{}

// AuthorizedAutosaveForm returns the key supplied by AutosaveAuthorize. A save
// callback can use it to write to the authorized record.
func AuthorizedAutosaveForm(r *http.Request) string {
	key, _ := r.Context().Value(autosaveFormKey{}).(string)
	return key
}

type autosaveDraft struct {
	scope string
	id    string
}

func validAutosaveDraftID(id string) bool {
	return id != "" && len(id) <= 128 && strings.Trim(id, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-._") == ""
}

type autosaveDrafts struct {
	check func(*http.Request, autosaveDraft, bool) (bool, error)
	apply func(*http.Request, autosaveDraft, AutosavePatch) (Answers, error)
}

type autosaveReceipt struct {
	revision int64
	saved    bool
}

type autosaveFormDrafts struct {
	write    sync.Mutex
	mu       sync.Mutex // Status and reservation never wait for the save callback.
	next     int64
	last     int64
	receipts map[string]autosaveReceipt
}

func memoryAutosaveDrafts(save AutosaveFunc) autosaveDrafts {
	var forms sync.Map
	return autosaveDrafts{
		check: func(_ *http.Request, draft autosaveDraft, prepare bool) (bool, error) {
			var v any
			if prepare {
				v, _ = forms.LoadOrStore(draft.scope, &autosaveFormDrafts{})
			} else {
				var ok bool
				v, ok = forms.Load(draft.scope)
				if !ok {
					return false, nil
				}
			}
			state := v.(*autosaveFormDrafts)
			state.mu.Lock()
			defer state.mu.Unlock()
			receipt, exists := state.receipts[draft.id]
			if prepare && !exists {
				state.next++
				if state.receipts == nil {
					state.receipts = make(map[string]autosaveReceipt)
				}
				state.receipts[draft.id] = autosaveReceipt{revision: state.next}
			}
			return receipt.saved, nil
		},
		apply: func(r *http.Request, draft autosaveDraft, patch AutosavePatch) (Answers, error) {
			if draft.id == "" {
				return save(r, patch)
			}
			v, ok := forms.Load(draft.scope)
			if !ok {
				return nil, ErrAutosaveTransient
			}
			state := v.(*autosaveFormDrafts)
			state.write.Lock()
			defer state.write.Unlock()
			state.mu.Lock()
			receipt, exists := state.receipts[draft.id]
			state.mu.Unlock()
			switch {
			case !exists:
				return nil, ErrAutosaveTransient
			case receipt.saved:
				return nil, errAutosaveDuplicate
			case receipt.revision < state.last:
				return nil, errAutosaveStale
			}
			if err := r.Context().Err(); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrAutosaveTransient, err)
			}
			answers, err := save(r, patch)
			if err == nil {
				state.mu.Lock()
				receipt.saved = true
				state.receipts[draft.id] = receipt
				state.last = receipt.revision
				state.mu.Unlock()
			}
			return answers, err
		},
	}
}

// PostgresAutosaveHandlerForm records draft receipts in the same transaction as
// the answers. Install the autosave_drafts table in the module schema and use tx
// for all reads and writes from save. Supply authorize to use draft receipts.
func PostgresAutosaveHandlerForm(form Form, db *sql.DB, save func(*http.Request, *sql.Tx, AutosavePatch) (Answers, error), authorize ...AutosaveAuthorize) http.Handler {
	const receiptQuery = `SELECT sequence, saved FROM autosave_drafts WHERE scope = $1 AND draft_id = $2`
	return autosaveHandler(form, autosaveDrafts{
		check: func(r *http.Request, draft autosaveDraft, prepare bool) (bool, error) {
			ctx := r.Context()
			if prepare {
				// A separate lock lets a receipt check complete while a save is open.
				tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
				if err != nil {
					return false, err
				}
				defer tx.Rollback()
				if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "autosave-prepare:"+draft.scope); err != nil {
					return false, err
				}
				var saved bool
				err = tx.QueryRowContext(ctx, `SELECT saved FROM autosave_drafts WHERE scope = $1 AND draft_id = $2`, draft.scope, draft.id).Scan(&saved)
				if errors.Is(err, sql.ErrNoRows) {
					_, err = tx.ExecContext(ctx, `INSERT INTO autosave_drafts (scope, draft_id, sequence, saved)
						SELECT $1, $2, COALESCE(MAX(sequence), 0) + 1, false FROM autosave_drafts WHERE scope = $1`, draft.scope, draft.id)
				}
				if err != nil {
					return false, err
				}
				return saved, tx.Commit()
			}
			var revision int64
			var saved bool
			err := db.QueryRowContext(ctx, receiptQuery, draft.scope, draft.id).Scan(&revision, &saved)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return saved, err
		},
		apply: func(r *http.Request, draft autosaveDraft, patch AutosavePatch) (Answers, error) {
			ctx := r.Context()
			transient := func(err error) (Answers, error) { return nil, fmt.Errorf("%w: %w", ErrAutosaveTransient, err) }
			tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
			if err != nil {
				return transient(err)
			}
			defer tx.Rollback()
			if draft.id != "" {
				if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "autosave:"+draft.scope); err != nil {
					return transient(err)
				}
				var revision int64
				var saved bool
				if err := tx.QueryRowContext(ctx, receiptQuery, draft.scope, draft.id).Scan(&revision, &saved); err != nil {
					return transient(err)
				}
				if saved {
					return nil, errAutosaveDuplicate
				}
				var newer bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM autosave_drafts
					WHERE scope = $1 AND saved AND sequence > $2)`, draft.scope, revision).Scan(&newer); err != nil {
					return transient(err)
				}
				if newer {
					return nil, errAutosaveStale
				}
				if _, err := tx.ExecContext(ctx, `UPDATE autosave_drafts SET saved = true WHERE scope = $1 AND draft_id = $2`, draft.scope, draft.id); err != nil {
					return transient(err)
				}
			}
			answers, err := save(r, tx, patch)
			if err != nil {
				return nil, err
			}
			if err := tx.Commit(); err != nil {
				return transient(err)
			}
			return answers, nil
		},
	}, authorize...)
}

func authorizeAutosave(r *http.Request, authorizers []AutosaveAuthorize) (*http.Request, string, error) {
	if len(authorizers) == 0 || authorizers[0] == nil {
		return r, "", nil
	}
	key, err := authorizers[0](r)
	if err != nil || key == "" {
		return r, "", err
	}
	hash := sha256.Sum256([]byte(key))
	return r.WithContext(context.WithValue(r.Context(), autosaveFormKey{}, key)), hex.EncodeToString(hash[:]), nil
}
