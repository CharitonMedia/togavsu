package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Pasu shared project workspace persistence (PASU-10) uses Togavsu's sealed
// settings store under deterministic lock ordering (project index before
// individual project records) inside the caller's Postgres transaction so
// workspace state and audit_log rows commit atomically with zero extra tables.

const (
	pasuProjectsKeyPrefix           = "pasu.private.projects."
	pasuProjectsIndexKey            = "pasu.private.projects.index"
	pasuProjectsItemPrefix          = "pasu.private.projects.project."
	pasuProjectsProtectedFilePrefix = "pasu.private.projects.protected_file."
)

func pasuProjectKey(id domain.ID) string { return pasuProjectsItemPrefix + string(id) }

func pasuProjectProtectedFileKey(fileID domain.ID) string {
	return pasuProjectsProtectedFilePrefix + string(fileID)
}

func pasuProjectSHA256(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// pasuProjectNormalizeRecord fills ContentRevision on records written before
// run bookkeeping was separated from the assistant-context revision. Version
// remains the settings CAS token and still advances on run and draft writes.
func pasuProjectNormalizeRecord(rec *pasuProjectRecord) {
	if rec == nil || rec.ContentRevision >= int64(domain.PasuProjectVersionInitial) {
		return
	}
	if rec.Version >= int64(domain.PasuProjectVersionInitial) {
		rec.ContentRevision = rec.Version
		return
	}
	rec.ContentRevision = int64(domain.PasuProjectVersionInitial)
}

type pasuProjectEntityGroup struct {
	ID        domain.ID `json:"id"`
	Name      string    `json:"name"`
	FolderID  domain.ID `json:"folder_id,omitempty"`
	Notes     string    `json:"notes,omitempty"`
	CreatedBy domain.ID `json:"created_by"`
	CreatedAt int64     `json:"created_at"`
}

type pasuProjectInstructionVersion struct {
	Revision  int64     `json:"revision"`
	SHA256    string    `json:"sha256"`
	Content   string    `json:"content"`
	Note      string    `json:"note,omitempty"`
	UpdatedBy domain.ID `json:"updated_by"`
	UpdatedAt int64     `json:"updated_at"`
}

type pasuProjectRelatedMatter struct {
	MatterID domain.ID `json:"matter_id"`
	Reason   string    `json:"reason,omitempty"`
	LinkedBy domain.ID `json:"linked_by"`
	LinkedAt int64     `json:"linked_at"`
}

type pasuProjectSourceVersionRef struct {
	VersionID domain.ID `json:"version_id"`
	UpdatedBy domain.ID `json:"updated_by"`
	UpdatedAt int64     `json:"updated_at"`
	Note      string    `json:"note,omitempty"`
}

type pasuProjectSourceRef struct {
	ID            domain.ID                     `json:"id"`
	FileID        domain.ID                     `json:"file_id"`
	VersionID     domain.ID                     `json:"version_id"`
	MatterID      string                        `json:"matter_id,omitempty"`
	FolderID      domain.ID                     `json:"folder_id,omitempty"`
	EntityGroupID domain.ID                     `json:"entity_group_id,omitempty"`
	FileName      string                        `json:"file_name"`
	MediaType     string                        `json:"media_type"`
	Note          string                        `json:"note,omitempty"`
	SelectedBy    domain.ID                     `json:"selected_by"`
	SelectedAt    int64                         `json:"selected_at"`
	UpdatedBy     domain.ID                     `json:"updated_by"`
	UpdatedAt     int64                         `json:"updated_at"`
	History       []pasuProjectSourceVersionRef `json:"history,omitempty"`
}

type pasuProjectTaskLink struct {
	TaskID        domain.ID `json:"task_id"`
	EntityGroupID domain.ID `json:"entity_group_id,omitempty"`
	LinkedBy      domain.ID `json:"linked_by"`
	LinkedAt      int64     `json:"linked_at"`
}

type pasuProjectMessage struct {
	ID                  domain.ID   `json:"id"`
	AuthorID            domain.ID   `json:"author_id"`
	Body                string      `json:"body"`
	EntityGroupID       domain.ID   `json:"entity_group_id,omitempty"`
	SourceIDs           []domain.ID `json:"source_ids,omitempty"`
	TaskID              domain.ID   `json:"task_id,omitempty"`
	InstructionRevision int64       `json:"instruction_revision"`
	CreatedAt           int64       `json:"created_at"`
}

type pasuProjectManifestSource struct {
	SourceID  domain.ID `json:"source_id"`
	FileID    domain.ID `json:"file_id"`
	VersionID domain.ID `json:"version_id"`
	FileName  string    `json:"file_name"`
	SHA256    string    `json:"sha256"`
}

type pasuProjectContextManifest struct {
	ProjectID           domain.ID                   `json:"project_id"`
	ProjectVersion      int64                       `json:"project_version"`
	ContentRevision     int64                       `json:"content_revision,omitempty"`
	InstructionRevision int64                       `json:"instruction_revision"`
	InstructionSHA256   string                      `json:"instruction_sha256,omitempty"`
	Sources             []pasuProjectManifestSource `json:"sources"`
	CapturedAt          int64                       `json:"captured_at"`
}

type pasuProjectDraftVersion struct {
	Version            int64                      `json:"version"`
	Content            string                     `json:"content"`
	SHA256             string                     `json:"sha256"`
	AuthorID           domain.ID                  `json:"author_id"`
	BotID              domain.ID                  `json:"bot_id,omitempty"`
	ConnectionID       string                     `json:"connection_id"`
	ConnectionRevision int64                      `json:"connection_revision"`
	Model              string                     `json:"model"`
	Effort             string                     `json:"effort,omitempty"`
	Provider           string                     `json:"provider,omitempty"`
	Marker             string                     `json:"marker,omitempty"`
	DataClass          string                     `json:"data_class,omitempty"`
	Manifest           pasuProjectContextManifest `json:"manifest"`
	CreatedAt          int64                      `json:"created_at"`
}

type pasuProjectRunRecord struct {
	ID             domain.ID `json:"id"`
	State          string    `json:"state"`
	ActorID        domain.ID `json:"actor_id"`
	IdempotencyKey string    `json:"idempotency_key,omitempty"`
	Fingerprint    string    `json:"fingerprint,omitempty"`
	DraftID        domain.ID `json:"draft_id,omitempty"`
	Error          string    `json:"error,omitempty"`
	Title          string    `json:"title"`
	OutputName     string    `json:"output_name"`
	CreatedAt      int64     `json:"created_at"`
	UpdatedAt      int64     `json:"updated_at"`
}

type pasuProjectDraftRecord struct {
	ID                domain.ID                 `json:"id"`
	Title             string                    `json:"title"`
	OutputName        string                    `json:"output_name"`
	EntityGroupID     domain.ID                 `json:"entity_group_id,omitempty"`
	TaskID            domain.ID                 `json:"task_id,omitempty"`
	State             string                    `json:"state"`
	CurrentVersion    int64                     `json:"current_version"`
	Versions          []pasuProjectDraftVersion `json:"versions"`
	PromotedFileID    domain.ID                 `json:"promoted_file_id,omitempty"`
	PromotedVersionID domain.ID                 `json:"promoted_version_id,omitempty"`
	PromotedBy        domain.ID                 `json:"promoted_by,omitempty"`
	PromotedAt        int64                     `json:"promoted_at,omitempty"`
	CreatedBy         domain.ID                 `json:"created_by"`
	CreatedAt         int64                     `json:"created_at"`
	UpdatedAt         int64                     `json:"updated_at"`
}

type pasuProjectRecord struct {
	ID                   domain.ID                       `json:"id"`
	Version              int64                           `json:"version"`
	ContentRevision      int64                           `json:"content_revision,omitempty"`
	ScopeKind            string                          `json:"scope_kind"`
	MatterID             string                          `json:"matter_id,omitempty"`
	Title                string                          `json:"title"`
	Description          string                          `json:"description,omitempty"`
	EntityGroups         []pasuProjectEntityGroup        `json:"entity_groups,omitempty"`
	Instructions         string                          `json:"instructions,omitempty"`
	InstructionRevision  int64                           `json:"instruction_revision"`
	InstructionSHA256    string                          `json:"instruction_sha256,omitempty"`
	InstructionUpdatedBy domain.ID                       `json:"instruction_updated_by,omitempty"`
	InstructionUpdatedAt int64                           `json:"instruction_updated_at,omitempty"`
	InstructionHistory   []pasuProjectInstructionVersion `json:"instruction_history,omitempty"`
	RelatedMatters       []pasuProjectRelatedMatter      `json:"related_matters,omitempty"`
	Sources              []pasuProjectSourceRef          `json:"sources,omitempty"`
	Tasks                []pasuProjectTaskLink           `json:"tasks,omitempty"`
	Messages             []pasuProjectMessage            `json:"messages,omitempty"`
	Drafts               []pasuProjectDraftRecord        `json:"drafts,omitempty"`
	Runs                 []pasuProjectRunRecord          `json:"runs,omitempty"`
	Archived             bool                            `json:"archived"`
	CreatedBy            domain.ID                       `json:"created_by"`
	UpdatedBy            domain.ID                       `json:"updated_by"`
	CreatedAt            int64                           `json:"created_at"`
	UpdatedAt            int64                           `json:"updated_at"`
}

type pasuProjectIndexEntry struct {
	ID                  domain.ID `json:"id"`
	Version             int64     `json:"version"`
	ScopeKind           string    `json:"scope_kind"`
	MatterID            string    `json:"matter_id,omitempty"`
	Title               string    `json:"title"`
	InstructionRevision int64     `json:"instruction_revision"`
	Archived            bool      `json:"archived"`
	CreatedBy           domain.ID `json:"created_by"`
	UpdatedBy           domain.ID `json:"updated_by"`
	CreatedAt           int64     `json:"created_at"`
	UpdatedAt           int64     `json:"updated_at"`
}

func pasuProjectIndexEntryOf(r *pasuProjectRecord) pasuProjectIndexEntry {
	return pasuProjectIndexEntry{
		ID:                  r.ID,
		Version:             r.Version,
		ScopeKind:           r.ScopeKind,
		MatterID:            r.MatterID,
		Title:               r.Title,
		InstructionRevision: r.InstructionRevision,
		Archived:            r.Archived,
		CreatedBy:           r.CreatedBy,
		UpdatedBy:           r.UpdatedBy,
		CreatedAt:           r.CreatedAt,
		UpdatedAt:           r.UpdatedAt,
	}
}

type pasuProjectStore struct {
	rows *settings.SealingStore
	now  func() time.Time
}

func newPasuProjectStore(rows settings.Store, key []byte, now func() time.Time) (*pasuProjectStore, error) {
	if now == nil {
		return nil, errors.New("pasu projects: a clock is required")
	}
	sealed, err := settings.NewSealingStore(rows, key, func(k string) bool {
		return strings.HasPrefix(k, pasuProjectsKeyPrefix)
	})
	if err != nil {
		return nil, err
	}
	return &pasuProjectStore{rows: sealed, now: now}, nil
}

func (a *App) pasuProjectRowsForContext(ctx context.Context) (*pasuProjectStore, error) {
	if tx := audit.Tx(ctx, a.Pool); tx != nil {
		return newPasuProjectStore(db.SettingsInTx(tx, "postgres"), a.setupKey, a.now)
	}
	return newPasuProjectStore(db.SettingsStore{DB: a.Pool, Dialect: "postgres"}, a.setupKey, a.now)
}

func (a *App) pasuProjectReadRows(ctx context.Context) (context.Context, *pasuProjectStore, error) {
	if tx := audit.Tx(ctx, a.Pool); tx != nil {
		ctx = db.SettingsReadInTx(ctx, a.Pool, tx)
	}
	rows, err := newPasuProjectStore(db.SettingsStore{DB: a.Pool, Dialect: "postgres"}, a.setupKey, a.now)
	return ctx, rows, err
}

func (s *pasuProjectStore) markProtectedFile(ctx context.Context, actor, fileID domain.ID) error {
	return s.rows.Put(ctx, pasuProjectProtectedFileKey(fileID), string(inference.Protected), s.now(), actor)
}

func (s *pasuProjectStore) isProtectedFile(ctx context.Context, fileID domain.ID) (bool, error) {
	raw, found, err := s.rows.Get(ctx, pasuProjectProtectedFileKey(fileID))
	if err != nil || !found {
		return false, err
	}
	return raw == string(inference.Protected), nil
}

func pasuProjectReadIndexTx(ctx context.Context, tx settings.Store) ([]pasuProjectIndexEntry, error) {
	raw, found, err := tx.Get(ctx, pasuProjectsIndexKey)
	if err != nil || !found {
		return nil, err
	}
	var entries []pasuProjectIndexEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, err
	}
	return entries, nil
}

func pasuProjectSortEntries(entries []pasuProjectIndexEntry) {
	slices.SortFunc(entries, func(x, y pasuProjectIndexEntry) int {
		if x.UpdatedAt != y.UpdatedAt {
			if x.UpdatedAt > y.UpdatedAt {
				return -oneTask
			}
			return oneTask
		}
		return strings.Compare(string(y.ID), string(x.ID))
	})
}

func (s *pasuProjectStore) getIndex(ctx context.Context) ([]pasuProjectIndexEntry, error) {
	raw, found, err := s.rows.Get(ctx, pasuProjectsIndexKey)
	if err != nil || !found {
		return nil, err
	}
	var entries []pasuProjectIndexEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, err
	}
	pasuProjectSortEntries(entries)
	return entries, nil
}

func (s *pasuProjectStore) getProject(ctx context.Context, id domain.ID) (pasuProjectRecord, bool, error) {
	raw, found, err := s.rows.Get(ctx, pasuProjectKey(id))
	if err != nil || !found {
		return pasuProjectRecord{}, false, err
	}
	var rec pasuProjectRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return pasuProjectRecord{}, false, err
	}
	pasuProjectNormalizeRecord(&rec)
	return rec, true, nil
}

func (s *pasuProjectStore) createProject(ctx context.Context, actor domain.ID, rec pasuProjectRecord) (pasuProjectRecord, error) {
	var saved pasuProjectRecord
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		entries, err := pasuProjectReadIndexTx(ctx, tx)
		if err != nil {
			return err
		}
		if rec.ScopeKind == "matter" {
			for _, e := range entries {
				if e.ScopeKind == "matter" && e.MatterID == rec.MatterID && !e.Archived {
					return domain.Conflict("an active shared workspace already exists for this matter")
				}
			}
		}
		doc, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		entries = append(entries, pasuProjectIndexEntryOf(&rec))
		idxDoc, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		now := s.now()
		if err := tx.Put(ctx, pasuProjectsIndexKey, string(idxDoc), now, actor); err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuProjectKey(rec.ID), string(doc), now, actor); err != nil {
			return err
		}
		saved = rec
		return nil
	})
	return saved, err
}

func (s *pasuProjectStore) modifyProject(ctx context.Context, actor, id domain.ID, expectedVersion int64, checkVersion bool, fn func(*pasuProjectRecord) error) (pasuProjectRecord, error) {
	var saved pasuProjectRecord
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		entries, err := pasuProjectReadIndexTx(ctx, tx)
		if err != nil {
			return err
		}
		raw, found, err := tx.Get(ctx, pasuProjectKey(id))
		if err != nil {
			return err
		}
		if !found {
			return domain.NotFound("project")
		}
		var rec pasuProjectRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return err
		}
		pasuProjectNormalizeRecord(&rec)
		if checkVersion && rec.Version != expectedVersion {
			return domain.Conflict("project changed; read the current version and retry")
		}
		if err := fn(&rec); err != nil {
			return err
		}
		if rec.ScopeKind == "matter" && !rec.Archived {
			for _, e := range entries {
				if e.ID != rec.ID && e.ScopeKind == "matter" && e.MatterID == rec.MatterID && !e.Archived {
					return domain.Conflict("an active shared workspace already exists for this matter")
				}
			}
		}
		now := s.now()
		rec.UpdatedBy = actor
		rec.UpdatedAt = domain.UnixMicroUTC(now)
		if checkVersion {
			rec.Version += int64(oneTask)
			rec.ContentRevision += int64(oneTask)
		}
		doc, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		updated := false
		for i := range entries {
			if entries[i].ID == rec.ID {
				entries[i] = pasuProjectIndexEntryOf(&rec)
				updated = true
				break
			}
		}
		if !updated {
			entries = append(entries, pasuProjectIndexEntryOf(&rec))
		}
		idxDoc, err := json.Marshal(entries)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuProjectsIndexKey, string(idxDoc), now, actor); err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuProjectKey(rec.ID), string(doc), now, actor); err != nil {
			return err
		}
		saved = rec
		return nil
	})
	return saved, err
}
