package forms

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

const (
	autosaveDraftHeader = "X-Togavsu-Autosave-Draft"
	autosaveFormHeader  = "X-Togavsu-Autosave-Form"
	autosaveCheckHeader = "X-Togavsu-Autosave-Check"
)

var errAutosaveStale = errors.New("a newer draft was saved")
var errAutosaveDuplicate = errors.New("draft already saved")

type autosaveDraft struct {
	scope string
	autosavePosition
}

type autosavePosition struct {
	id       string
	sequence int64
}

func (p autosavePosition) before(other autosavePosition) bool {
	return p.sequence < other.sequence || p.sequence == other.sequence && p.id < other.id
}

func requestAutosaveDraft(r *http.Request, header string) (autosaveDraft, error) {
	id := r.Header.Get(header)
	if id == "" {
		return autosaveDraft{}, nil
	}
	number, suffix, found := strings.Cut(id, ".")
	sequence, err := strconv.ParseInt(number, 10, 64)
	if err != nil || sequence < 0 || strconv.FormatInt(sequence, 10) != number || !found || suffix == "" || len(id) > 128 ||
		strings.Trim(suffix, "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ-._") != "" {
		return autosaveDraft{}, errors.New("invalid autosave draft")
	}
	form := r.Header.Get(autosaveFormHeader)
	var query string
	if form == "" {
		// An endpoint can identify a form through the URL when there is no form ID.
		values := r.URL.Query()
		values.Del("echo")
		query = values.Encode()
	}
	key, _ := json.Marshal([3]string{r.URL.Path, query, form})
	hash := sha256.Sum256(key)
	return autosaveDraft{hex.EncodeToString(hash[:]), autosavePosition{id, sequence}}, nil
}

type autosaveDrafts struct {
	check func(*http.Request, autosaveDraft) (bool, error)
	apply func(*http.Request, autosaveDraft, AutosavePatch) (Answers, error)
}

type autosaveFormDrafts struct {
	write sync.Mutex
	mu    sync.RWMutex // Status reads never wait for the save callback.
	last  autosavePosition
	saved map[string]bool
}

func memoryAutosaveDrafts(save AutosaveFunc) autosaveDrafts {
	var forms sync.Map
	return autosaveDrafts{
		check: func(_ *http.Request, draft autosaveDraft) (bool, error) {
			v, ok := forms.Load(draft.scope)
			if !ok {
				return false, nil
			}
			state := v.(*autosaveFormDrafts)
			state.mu.RLock()
			defer state.mu.RUnlock()
			return state.saved[draft.id], nil
		},
		apply: func(r *http.Request, draft autosaveDraft, patch AutosavePatch) (Answers, error) {
			if draft.id == "" {
				return save(r, patch)
			}
			v, _ := forms.LoadOrStore(draft.scope, &autosaveFormDrafts{})
			state := v.(*autosaveFormDrafts)
			state.write.Lock()
			defer state.write.Unlock()
			if state.saved[draft.id] {
				return nil, errAutosaveDuplicate
			}
			if draft.before(state.last) {
				return nil, errAutosaveStale
			}
			if err := r.Context().Err(); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrAutosaveTransient, err)
			}
			answers, err := save(r, patch)
			if err == nil {
				state.mu.Lock()
				if state.saved == nil {
					state.saved = make(map[string]bool)
				}
				state.saved[draft.id] = true
				state.last = draft.autosavePosition
				state.mu.Unlock()
			}
			return answers, err
		},
	}
}

// PostgresAutosaveHandlerForm records draft receipts in the same transaction as
// the answers. The module must install the autosave_drafts table in its schema
// and use tx for all reads and writes from save. Mount the handler behind the
// module's authorization checks for both saves and status checks.
func PostgresAutosaveHandlerForm(form Form, db *sql.DB, save func(*http.Request, *sql.Tx, AutosavePatch) (Answers, error)) http.Handler {
	const saved = `SELECT EXISTS (SELECT 1 FROM autosave_drafts WHERE scope = $1 AND draft_id = $2)`
	return autosaveHandler(form, autosaveDrafts{
		check: func(r *http.Request, draft autosaveDraft) (bool, error) {
			var ok bool
			err := db.QueryRowContext(r.Context(), saved, draft.scope, draft.id).Scan(&ok)
			return ok, err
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
				var ok bool
				if err := tx.QueryRowContext(ctx, saved, draft.scope, draft.id).Scan(&ok); err != nil {
					return transient(err)
				}
				if ok {
					return nil, errAutosaveDuplicate
				}
				var last autosavePosition
				err := tx.QueryRowContext(ctx, `SELECT sequence, draft_id FROM autosave_drafts WHERE scope = $1
					ORDER BY sequence DESC, draft_id COLLATE "C" DESC LIMIT 1`, draft.scope).Scan(&last.sequence, &last.id)
				switch {
				case err != nil && !errors.Is(err, sql.ErrNoRows):
					return transient(err)
				case err == nil && draft.before(last):
					return nil, errAutosaveStale
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO autosave_drafts (scope, draft_id, sequence) VALUES ($1, $2, $3)`, draft.scope, draft.id, draft.sequence); err != nil {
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
	})
}
