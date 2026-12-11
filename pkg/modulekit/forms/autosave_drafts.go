package forms

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const (
	autosaveDraftHeader      = "X-Togavsu-Autosave-Draft"
	autosaveFormHeader       = "X-Togavsu-Autosave-Form"
	autosaveCheckHeader      = "X-Togavsu-Autosave-Check"
	autosavePrepareHeader    = "X-Togavsu-Autosave-Prepare"
	autosaveRevisionHeader   = "X-Togavsu-Autosave-Revision"
	autosaveReservationLimit = 1 << 5
)

var errAutosaveStale = errors.New("this draft no longer has a current save reservation")
var errAutosaveDuplicate = errors.New("draft already saved")
var errAutosaveCommitUnknown = errors.New("save commit outcome is unknown")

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
	scope    string
	id       string
	revision string
}

var autosaveDraftID = regexp.MustCompile(`^[0-9A-Za-z._-]{1,128}$`)

type autosaveDrafts struct {
	check func(*http.Request, autosaveDraft, bool) (autosaveReceipt, error)
	apply func(*http.Request, autosaveDraft, AutosavePatch) (Answers, error)
}

type autosaveReceipt struct {
	revision int64
	saved    bool
}

func (r autosaveReceipt) matches(draft autosaveDraft) bool {
	return draft.revision == fmt.Sprint(r.revision)
}

type autosaveFormDrafts struct {
	write    sync.Mutex
	mu       sync.Mutex // Status and reservation never wait for the save callback.
	next     int64
	last     int64
	receipts map[string]autosaveReceipt
	active   string
}

func memoryAutosaveDrafts(save AutosaveFunc) autosaveDrafts {
	var forms sync.Map
	return autosaveDrafts{
		check: func(_ *http.Request, draft autosaveDraft, prepare bool) (autosaveReceipt, error) {
			var v any
			if prepare {
				v, _ = forms.LoadOrStore(draft.scope, &autosaveFormDrafts{})
			} else {
				var ok bool
				v, ok = forms.Load(draft.scope)
				if !ok {
					return autosaveReceipt{}, nil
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
				receipt = autosaveReceipt{revision: state.next}
				state.receipts[draft.id] = receipt
				state.trimReservations()
			}
			return receipt, nil
		},
		apply: func(r *http.Request, draft autosaveDraft, patch AutosavePatch) (Answers, error) {
			if draft.scope == "" {
				return save(r, patch)
			}
			v, _ := forms.LoadOrStore(draft.scope, &autosaveFormDrafts{})
			state := v.(*autosaveFormDrafts)
			state.write.Lock()
			defer func() {
				state.mu.Lock()
				state.active = ""
				state.mu.Unlock()
				state.write.Unlock()
			}()
			if err := r.Context().Err(); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrAutosaveTransient, err)
			}
			var receipt autosaveReceipt
			if draft.id != "" {
				state.mu.Lock()
				receipt = state.receipts[draft.id]
				stale := receipt.revision <= state.last
				matches := receipt.matches(draft)
				if !stale && matches {
					state.active = draft.id
				}
				state.mu.Unlock()
				if !matches {
					return nil, errAutosaveStale
				}
				if receipt.saved {
					return nil, errAutosaveDuplicate
				}
				if stale {
					return nil, errAutosaveStale
				}
			}
			answers, err := save(r, patch)
			state.mu.Lock()
			defer state.mu.Unlock()
			if err == nil {
				if draft.id == "" {
					state.next++
					receipt.revision = state.next
				} else {
					receipt.saved = true
					state.receipts[draft.id] = receipt
				}
				state.last = receipt.revision
				for id, earlier := range state.receipts {
					if earlier.revision < state.last {
						delete(state.receipts, id)
					}
				}
			}
			return answers, err
		},
	}
}

// trimReservations runs with mu held, and leaves the active save's receipt in place.
func (s *autosaveFormDrafts) trimReservations() {
	var oldest string
	var revision int64
	var pending int
	for id, receipt := range s.receipts {
		if receipt.saved {
			continue
		}
		pending++
		if id != s.active && (oldest == "" || receipt.revision < revision) {
			oldest, revision = id, receipt.revision
		}
	}
	if pending > autosaveReservationLimit {
		delete(s.receipts, oldest)
	}
}

// PostgresAutosaveHandlerForm records draft receipts in the same transaction as
// the answers. Install the autosave_drafts table in the module schema and use tx
// for all reads and writes from save. Supply authorize to use draft receipts.
func PostgresAutosaveHandlerForm(form Form, db *sql.DB, save func(*http.Request, *sql.Tx, AutosavePatch) (Answers, error), authorize ...AutosaveAuthorize) http.Handler {
	const receiptQuery = `SELECT sequence, saved FROM autosave_drafts WHERE scope = $1 AND draft_id = $2`
	return autosaveHandler(form, autosaveDrafts{
		check: func(r *http.Request, draft autosaveDraft, prepare bool) (autosaveReceipt, error) {
			ctx := r.Context()
			var receipt autosaveReceipt
			if prepare {
				// A separate lock lets a receipt check complete while a save is open.
				tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
				if err != nil {
					return receipt, err
				}
				defer tx.Rollback()
				if err := lockAutosavePreparation(ctx, tx, draft.scope); err != nil {
					return receipt, err
				}
				err = tx.QueryRowContext(ctx, receiptQuery, draft.scope, draft.id).Scan(&receipt.revision, &receipt.saved)
				if errors.Is(err, sql.ErrNoRows) {
					err = tx.QueryRowContext(ctx, `INSERT INTO autosave_drafts (scope, draft_id, sequence, saved)
						SELECT $1, $2, COALESCE(MAX(sequence), 0) + 1, false FROM autosave_drafts WHERE scope = $1
						RETURNING sequence`, draft.scope, draft.id).Scan(&receipt.revision)
					if err == nil {
						_, err = tx.ExecContext(ctx, `DELETE FROM autosave_drafts WHERE scope = $1 AND draft_id IN (
							SELECT draft_id FROM autosave_drafts WHERE scope = $1 AND NOT saved ORDER BY sequence
							LIMIT (SELECT GREATEST(COUNT(*) - $2, 0) FROM autosave_drafts WHERE scope = $1 AND NOT saved)
							FOR UPDATE SKIP LOCKED)`, draft.scope, autosaveReservationLimit)
					}
				}
				if err != nil {
					return receipt, err
				}
				return receipt, tx.Commit()
			}
			err := db.QueryRowContext(ctx, receiptQuery, draft.scope, draft.id).Scan(&receipt.revision, &receipt.saved)
			if errors.Is(err, sql.ErrNoRows) {
				err = nil
			}
			return receipt, err
		},
		apply: func(r *http.Request, draft autosaveDraft, patch AutosavePatch) (Answers, error) {
			ctx := r.Context()
			transient := func(err error) (Answers, error) { return nil, fmt.Errorf("%w: %w", ErrAutosaveTransient, err) }
			tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
			if err != nil {
				return transient(err)
			}
			defer tx.Rollback()
			if draft.scope != "" {
				if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "autosave:"+draft.scope); err != nil {
					return transient(err)
				}
			}
			var revision int64
			if draft.id != "" {
				var receipt autosaveReceipt
				err := tx.QueryRowContext(ctx, receiptQuery+` FOR UPDATE`, draft.scope, draft.id).Scan(&receipt.revision, &receipt.saved)
				if errors.Is(err, sql.ErrNoRows) {
					return nil, errAutosaveStale
				}
				if err != nil {
					return transient(err)
				}
				if !receipt.matches(draft) {
					return nil, errAutosaveStale
				}
				if receipt.saved {
					return nil, errAutosaveDuplicate
				}
				revision = receipt.revision
				var newer bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM autosave_drafts
					WHERE scope = $1 AND saved AND sequence > $2)`, draft.scope, revision).Scan(&newer); err != nil {
					return transient(err)
				}
				if newer {
					return nil, errAutosaveStale
				}
			}
			answers, err := save(r, tx, patch)
			if err != nil {
				return nil, err
			}
			if draft.scope != "" {
				if err := lockAutosavePreparation(ctx, tx, draft.scope); err != nil {
					return transient(err)
				}
				if draft.id == "" {
					// The empty ID records an ordinary write's revision and cannot be used by a draft.
					err = tx.QueryRowContext(ctx, `INSERT INTO autosave_drafts (scope, draft_id, sequence, saved)
						SELECT $1, '', COALESCE(MAX(sequence), 0) + 1, true FROM autosave_drafts WHERE scope = $1
						ON CONFLICT (scope, draft_id) DO UPDATE SET sequence = EXCLUDED.sequence
						RETURNING sequence`, draft.scope).Scan(&revision)
				} else {
					_, err = tx.ExecContext(ctx, `UPDATE autosave_drafts SET saved = true WHERE scope = $1 AND draft_id = $2`, draft.scope, draft.id)
				}
				if err != nil {
					return transient(err)
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM autosave_drafts WHERE scope = $1 AND sequence < $2`, draft.scope, revision); err != nil {
					return transient(err)
				}
			}
			if err := tx.Commit(); err != nil {
				if autosaveCommitRolledBack(err) {
					return transient(err)
				}
				return nil, fmt.Errorf("%w: %w", errAutosaveCommitUnknown, err)
			}
			return answers, nil
		},
	}, authorize...)
}

func autosaveCommitRolledBack(err error) bool {
	if errors.Is(err, pgx.ErrTxCommitRollback) || pgconn.SafeToRetry(err) {
		return true
	}
	var pg *pgconn.PgError
	// An integrity or transaction rollback error from COMMIT confirms the
	// rollback. Connection and transaction completion errors can lose the reply.
	return errors.As(err, &pg) && (pg.SeverityUnlocalized == "ERROR" || pg.Severity == "ERROR") &&
		(strings.HasPrefix(pg.Code, "23") || (strings.HasPrefix(pg.Code, "40") && pg.Code != "40003"))
}

func lockAutosavePreparation(ctx context.Context, tx *sql.Tx, scope string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "autosave-prepare:"+scope)
	return err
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
