package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/db"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Pasu chat persistence uses native sealed settings rows, the PASU-05
// inference precedent: one index row of conversation stubs for list and
// oversight, one sealed row per full conversation, and one small row per
// message mapping the message id to its conversation for cancel and retry.
// No chat tables exist and none may be added here; migration numbering
// belongs to the integration lead.

const (
	pasuChatKeyPrefix     = "pasu.private.chat."
	pasuChatIndexKey      = "pasu.private.chat.index"
	pasuChatConvKeyPrefix = "pasu.private.chat.conversation."
	pasuChatMsgKeyPrefix  = "pasu.private.chat.msg."
	pasuChatFileKeyPrefix = "pasu.private.chat.file."
)

// errPasuChatSkip tells mutate the record needs no write: the transaction
// still commits, but nothing is persisted.
var errPasuChatSkip = errors.New("pasu chat: skip persist")

func pasuChatConvKey(id domain.ID) string { return pasuChatConvKeyPrefix + string(id) }
func pasuChatMsgKey(id domain.ID) string  { return pasuChatMsgKeyPrefix + string(id) }
func pasuChatFileKey(id domain.ID) string { return pasuChatFileKeyPrefix + string(id) }

// pasuChatRecord is one full conversation, sealed in its own settings row.
type pasuChatRecord struct {
	ID domain.ID `json:"id"`
	// Title is what the owner reads in the list: the start of the first message until the
	// owner renames it.
	Title string `json:"title,omitempty"`
	// TrashedAt is set while the conversation is in its owner's trash. It reads as absent
	// everywhere but there; its filed transcripts stay where they were filed.
	TrashedAt int64 `json:"trashed_at,omitempty"`
	// Pinned and Folder are where the owner keeps it in their own list.
	Pinned    bool      `json:"pinned,omitempty"`
	Folder    string    `json:"folder,omitempty"`
	OwnerID   domain.ID `json:"owner_id"`
	MatterID  string    `json:"matter_id,omitempty"`
	ProjectID domain.ID `json:"project_id,omitempty"`
	// BotID is the bot that answers. SeenAt is when its owner last had the conversation open.
	BotID                   domain.ID               `json:"bot_id,omitempty"`
	SeenAt                  int64                   `json:"seen_at,omitempty"`
	ProjectSourceIDs        []domain.ID             `json:"project_source_ids,omitempty"`
	EverProtected           bool                    `json:"ever_protected,omitempty"`
	ConnectionsOff          []string                `json:"connections_off,omitempty"` // what Pasu may not use in this chat
	Visibility              string                  `json:"visibility"`
	DraftText               string                  `json:"draft_text,omitempty"`
	DraftConnectionID       string                  `json:"draft_connection_id,omitempty"`
	DraftModel              string                  `json:"draft_model,omitempty"`
	DraftEffort             string                  `json:"draft_effort,omitempty"`
	DraftConnectionRevision int64                   `json:"draft_connection_revision,omitempty"`
	SystemPrompt            string                  `json:"system_prompt,omitempty"`
	Settings                harness.Settings        `json:"settings"`
	Version                 int64                   `json:"version"`
	CreatedBy               domain.ID               `json:"created_by"`
	CreatedAt               int64                   `json:"created_at"`
	UpdatedAt               int64                   `json:"updated_at"`
	Messages                []pasuChatMessageRecord `json:"messages,omitempty"`
	Shares                  []pasuChatShareRecord   `json:"shares,omitempty"`
	Filings                 []pasuChatFilingRecord  `json:"filings,omitempty"`
	TaskLinks               []pasuChatTaskLink      `json:"task_links,omitempty"`
}

type pasuChatMessageRecord struct {
	ID                 domain.ID                   `json:"id"`
	Seq                int64                       `json:"seq"`
	Role               string                      `json:"role"`
	Body               string                      `json:"body"`
	State              string                      `json:"state"`
	RetryOf            domain.ID                   `json:"retry_of,omitempty"`
	ConnectionID       string                      `json:"connection_id,omitempty"`
	ConnectionRevision int64                       `json:"connection_revision,omitempty"`
	Model              string                      `json:"model,omitempty"`
	Effort             string                      `json:"effort,omitempty"`
	Provider           string                      `json:"provider,omitempty"`
	Marker             string                      `json:"marker,omitempty"`
	Attachments        []pasuChatAttachmentRef     `json:"attachments,omitempty"`
	Offers             []pasuChatOffer             `json:"offers,omitempty"`  // what a bot offered to do
	Steps              []pasuChatStep              `json:"steps,omitempty"`   // what it looked up with the firm's connections
	Follows            domain.ID                   `json:"follows,omitempty"` // the message whose look-ups the person approved
	ProjectManifest    *pasuProjectContextManifest `json:"project_manifest,omitempty"`
	DataClass          string                      `json:"data_class,omitempty"`
	// ReplacedAt is set once the owner edited the message, or asked again, from here on. The
	// words stay on record, and no model is given them again.
	ReplacedAt int64 `json:"replaced_at,omitempty"`
	// Make and Media belong to a picture or video (pasu_chat_make.go); Problem says why there
	// is none.
	Make         *pasuChatMake  `json:"make,omitempty"`
	Media        *pasuChatMedia `json:"media,omitempty"`
	Problem      string         `json:"problem,omitempty"`
	InputTokens  int            `json:"input_tokens,omitempty"`
	OutputTokens int            `json:"output_tokens,omitempty"`
	CreatedAt    int64          `json:"created_at"`
	UpdatedAt    int64          `json:"updated_at"`
}

type pasuChatShareRecord struct {
	ID        domain.ID `json:"id"`
	UserID    domain.ID `json:"user_id"`
	CreatedAt int64     `json:"created_at"`
}

type pasuChatFilingRecord struct {
	FileID      domain.ID `json:"file_id"`
	VersionID   domain.ID `json:"version_id"`
	Destination string    `json:"destination"`
	MatterID    string    `json:"matter_id,omitempty"`
	CreatedAt   int64     `json:"created_at"`
	FolderID    domain.ID `json:"folder_id,omitempty"`
}

type pasuChatTaskLink struct {
	TaskID    domain.ID `json:"task_id"`
	CreatedAt int64     `json:"created_at"`
}

// pasuChatIndexEntry is the list and oversight stub kept in the index row.
// It mirrors the record fields a list never needs to load the full document
// for, plus the share ids a revoke scan searches and the message count an
// oversight row reports.
type pasuChatIndexEntry struct {
	ID                      domain.ID             `json:"id"`
	Title                   string                `json:"title,omitempty"`
	TrashedAt               int64                 `json:"trashed_at,omitempty"`
	Pinned                  bool                  `json:"pinned,omitempty"`
	Folder                  string                `json:"folder,omitempty"`
	OwnerID                 domain.ID             `json:"owner_id"`
	MatterID                string                `json:"matter_id,omitempty"`
	Visibility              string                `json:"visibility"`
	Shares                  []pasuChatShareRecord `json:"shares,omitempty"`
	DraftText               string                `json:"draft_text,omitempty"`
	DraftConnectionID       string                `json:"draft_connection_id,omitempty"`
	DraftModel              string                `json:"draft_model,omitempty"`
	DraftEffort             string                `json:"draft_effort,omitempty"`
	DraftConnectionRevision int64                 `json:"draft_connection_revision,omitempty"`
	Version                 int64                 `json:"version"`
	CreatedAt               int64                 `json:"created_at"`
	UpdatedAt               int64                 `json:"updated_at"`
	Messages                int                   `json:"messages"`
	// These are kept for conversations with a bot only, for the list of bots.
	BotID   domain.ID `json:"bot_id,omitempty"`
	Snippet string    `json:"snippet,omitempty"`
	Unread  int       `json:"unread,omitempty"`
	Writing bool      `json:"writing,omitempty"`
}

func (rec pasuChatRecord) trashed() bool { return rec.TrashedAt > int64(none) }

func (m pasuChatMessageRecord) replaced() bool { return m.ReplacedAt > int64(none) }

func (e pasuChatIndexEntry) trashed() bool { return e.TrashedAt > int64(none) }

func pasuChatIndexEntryOf(rec *pasuChatRecord) pasuChatIndexEntry {
	e := pasuChatIndexEntry{
		ID: rec.ID, Title: rec.Title, TrashedAt: rec.TrashedAt, Pinned: rec.Pinned, Folder: rec.Folder, OwnerID: rec.OwnerID, MatterID: rec.MatterID, Visibility: rec.Visibility,
		Shares: rec.Shares, DraftText: rec.DraftText, DraftConnectionID: rec.DraftConnectionID,
		DraftModel: rec.DraftModel, DraftEffort: rec.DraftEffort,
		DraftConnectionRevision: rec.DraftConnectionRevision,
		Version:                 rec.Version, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt,
		Messages: len(rec.Messages), BotID: rec.BotID,
	}
	if rec.BotID != "" {
		e.Snippet, e.Unread, e.Writing = rec.news()
	}
	return e
}

// pasuChatStore writes chat records through sealed settings rows. The index
// row is locked before any conversation row so concurrent mutations
// serialize in one order and the stub never diverges from its document.
type pasuChatStore struct {
	rows *settings.SealingStore
	now  func() time.Time
}

func newPasuChatStore(rows settings.Store, key []byte, now func() time.Time) (*pasuChatStore, error) {
	if now == nil {
		return nil, errors.New("pasu chat: a clock is required")
	}
	sealed, err := settings.NewSealingStore(rows, key, func(k string) bool {
		return strings.HasPrefix(k, pasuChatKeyPrefix)
	})
	if err != nil {
		return nil, err
	}
	return &pasuChatStore{rows: sealed, now: now}, nil
}

func (a *App) pasuChatRows() (*pasuChatStore, error) {
	return newPasuChatStore(db.SettingsStore{DB: a.Pool, Dialect: "postgres"}, a.setupKey, a.now)
}

func (a *App) pasuChatRowsForContext(ctx context.Context) (*pasuChatStore, error) {
	if tx := audit.Tx(ctx, a.Pool); tx != nil {
		return newPasuChatStore(db.SettingsInTx(tx, "postgres"), a.setupKey, a.now)
	}
	return a.pasuChatRows()
}

// pasuChatReadRows reads chat state without taking settings advisory locks,
// using SettingsReadInTx when inside an existing transaction so file-access
// checks never invert lock order with file row locks.
func (a *App) pasuChatReadRows(ctx context.Context) (context.Context, *pasuChatStore, error) {
	if tx := audit.Tx(ctx, a.Pool); tx != nil {
		ctx = db.SettingsReadInTx(ctx, a.Pool, tx)
	}
	rows, err := a.pasuChatRows()
	return ctx, rows, err
}

// getConv reads one conversation record. found is false when it does not exist.
func (s *pasuChatStore) getConv(ctx context.Context, id domain.ID) (pasuChatRecord, bool, error) {
	raw, found, err := s.rows.Get(ctx, pasuChatConvKey(id))
	if err != nil || !found {
		return pasuChatRecord{}, false, err
	}
	var rec pasuChatRecord
	if err := json.Unmarshal([]byte(raw), &rec); err != nil {
		return pasuChatRecord{}, false, err
	}
	return rec, true, nil
}

// getIndex reads the conversation stubs, newest first.
func (s *pasuChatStore) getIndex(ctx context.Context) ([]pasuChatIndexEntry, error) {
	raw, found, err := s.rows.Get(ctx, pasuChatIndexKey)
	if err != nil || !found {
		return nil, err
	}
	var entries []pasuChatIndexEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		return nil, err
	}
	pasuChatSortEntries(entries)
	return entries, nil
}

// conversationIDFor maps a message id to its conversation, for cancel/retry.
func (s *pasuChatStore) conversationIDFor(ctx context.Context, messageID domain.ID) (domain.ID, bool, error) {
	raw, found, err := s.rows.Get(ctx, pasuChatMsgKey(messageID))
	if err != nil || !found {
		return "", false, err
	}
	return domain.ID(raw), true, nil
}

// conversationIDForFile maps a filed office transcript's file id to its conversation.
func (s *pasuChatStore) conversationIDForFile(ctx context.Context, fileID domain.ID) (domain.ID, bool, error) {
	raw, found, err := s.rows.Get(ctx, pasuChatFileKey(fileID))
	if err != nil || !found {
		return "", false, err
	}
	return domain.ID(raw), true, nil
}

// bindFile maps an office transcript file id to its owning conversation inside
// the active transaction so file-store reads enforce conversation audience.
func (s *pasuChatStore) bindFile(ctx context.Context, actor, fileID, convID domain.ID) error {
	return s.rows.Put(ctx, pasuChatFileKey(fileID), string(convID), s.now(), actor)
}

func pasuChatSortEntries(entries []pasuChatIndexEntry) {
	slices.SortFunc(entries, func(x, y pasuChatIndexEntry) int {
		if x.UpdatedAt != y.UpdatedAt {
			if x.UpdatedAt > y.UpdatedAt {
				return -oneTask
			}
			return oneTask
		}
		return strings.Compare(string(y.ID), string(x.ID))
	})
}

// create seals a new conversation record and appends its index stub.
func (s *pasuChatStore) create(ctx context.Context, actor domain.ID, rec pasuChatRecord) error {
	return s.rows.Transact(ctx, func(tx settings.Store) error {
		if _, _, err := tx.Get(ctx, pasuChatIndexKey); err != nil {
			return err
		}
		doc, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuChatConvKey(rec.ID), string(doc), s.now(), actor); err != nil {
			return err
		}
		return pasuChatPutEntry(ctx, tx, s, pasuChatIndexEntryOf(&rec), actor)
	})
}

// mutate runs fn against one locked conversation record, then persists the
// document, refreshes its index stub, and seals a message-ref row for every
// id fn reports. fn returns errPasuChatSkip to commit without writing. A
// conversation in the trash reads as absent.
func (s *pasuChatStore) mutate(ctx context.Context, actor domain.ID, id domain.ID,
	fn func(rec *pasuChatRecord) ([]domain.ID, error),
) (*pasuChatRecord, error) {
	return s.mutateAny(ctx, actor, id, func(rec *pasuChatRecord) ([]domain.ID, error) {
		if rec.trashed() {
			return nil, domain.NotFound("conversation")
		}
		return fn(rec)
	})
}

// mutateAny is mutate for the trash itself: it reaches a trashed conversation too.
func (s *pasuChatStore) mutateAny(ctx context.Context, actor domain.ID, id domain.ID,
	fn func(rec *pasuChatRecord) ([]domain.ID, error),
) (*pasuChatRecord, error) {
	var out *pasuChatRecord
	err := s.rows.Transact(ctx, func(tx settings.Store) error {
		if _, _, err := tx.Get(ctx, pasuChatIndexKey); err != nil {
			return err
		}
		raw, found, err := tx.Get(ctx, pasuChatConvKey(id))
		if err != nil {
			return err
		}
		if !found {
			return domain.NotFound("conversation")
		}
		var rec pasuChatRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return err
		}
		refs, err := fn(&rec)
		if errors.Is(err, errPasuChatSkip) {
			out = &rec
			return nil
		}
		if err != nil {
			return err
		}
		if rec.Title == "" {
			rec.Title = pasuChatTitleOf(rec.Messages)
		}
		doc, err := json.Marshal(&rec)
		if err != nil {
			return err
		}
		if err := tx.Put(ctx, pasuChatConvKey(id), string(doc), s.now(), actor); err != nil {
			return err
		}
		if err := pasuChatPutEntry(ctx, tx, s, pasuChatIndexEntryOf(&rec), actor); err != nil {
			return err
		}
		for _, ref := range refs {
			if err := tx.Put(ctx, pasuChatMsgKey(ref), string(id), s.now(), actor); err != nil {
				return err
			}
		}
		out = &rec
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func pasuChatPutEntry(ctx context.Context, tx settings.Store, s *pasuChatStore, entry pasuChatIndexEntry, actor domain.ID) error {
	raw, found, err := tx.Get(ctx, pasuChatIndexKey)
	if err != nil {
		return err
	}
	var entries []pasuChatIndexEntry
	if found {
		if err := json.Unmarshal([]byte(raw), &entries); err != nil {
			return err
		}
	}
	replaced := false
	for i := range entries {
		if entries[i].ID == entry.ID {
			entries[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		entries = append(entries, entry)
	}
	doc, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	return tx.Put(ctx, pasuChatIndexKey, string(doc), s.now(), actor)
}
