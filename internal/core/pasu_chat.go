package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
)

// Pasu native chat (PASU-06). Conversations are private by default; an owner
// may share one explicitly with named colleagues, and admins see shared
// conversations read-only for oversight. Private conversations are owner-only:
// not even an admin reads them. Every route sits behind the pasu.chat_enabled
// switch, so turning chat off removes the whole surface while records survive.

// pasuChatFilingMu serializes transcript filings firm-wide: one conversation
// files to one destination at a time, so two saves can't race into two files.
var pasuChatFilingMu sync.Mutex

func (a *App) pasuChatRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/v1/pasu/chat/conversations", a.pasuChatConversationList)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations", a.pasuChatConversationCreate)
	m.HandleFunc("GET /api/v1/pasu/chat/conversations/{conversation_id}", a.pasuChatConversationGet)
	m.HandleFunc("PATCH /api/v1/pasu/chat/conversations/{conversation_id}", a.pasuChatConversationEdit)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/messages", a.pasuChatMessageSend)
	m.HandleFunc("GET /api/v1/pasu/chat/models", a.pasuChatModels)
	m.HandleFunc("GET /api/v1/pasu/chat/oversight", a.pasuChatOversight)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/shares", a.pasuChatShare)
	m.HandleFunc("DELETE /api/v1/pasu/chat/shares/{share_id}", a.pasuChatShareRevoke)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/filing", a.pasuChatFiling)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/task-links", a.pasuChatTaskLink)
	m.HandleFunc("POST /api/v1/pasu/chat/messages/{message_id}/cancel", a.pasuChatCancel)
	m.HandleFunc("POST /api/v1/pasu/chat/messages/{message_id}/retry", a.pasuChatRetry)
}

// pasuChatGuard is the shared admission for every chat route: an authorized
// staff user, the chat switch, and (for API tokens) the chat scope.
func (a *App) pasuChatGuard(ctx context.Context, p domain.Principal, write bool) error {
	if err := pasutasks.RequireStaff(p); err != nil {
		return err
	}
	if p.Source == domain.SourceAPIToken {
		scope := "pasu_chat:read"
		if write {
			scope = "pasu_chat:write"
		}
		if !slices.Contains(p.Scopes, scope) {
			return domain.Forbidden("missing Pasu operation scope: " + scope)
		}
	}
	return pasu.Require(ctx, a.Settings, pasu.Chat)
}

func pasuChatIsAdmin(p domain.Principal) bool {
	return slices.Contains(p.Roles, domain.RoleAdmin)
}

type pasuChatAccess int

const (
	pasuChatOwner pasuChatAccess = iota
	pasuChatShared
	pasuChatOversight
)

type pasuChatConversation struct {
	ID                domain.ID
	OwnerID           domain.ID
	MatterID          string
	Visibility        string
	DraftText         string
	DraftConnectionID string
	DraftModel        string
	DraftEffort       string
	Version           int64
	CreatedBy         domain.ID
	CreatedAt         int64
	UpdatedAt         int64
}

const pasuChatConversationColumns = `c.id, c.owner_id, COALESCE(c.matter_id,''), c.visibility, c.draft_text,
	COALESCE(c.draft_connection_id,''), COALESCE(c.draft_model,''), COALESCE(c.draft_effort,''),
	c.version, c.created_by, c.created_at, c.updated_at`

func pasuChatScanConversation(row audit.RowScanner) (pasuChatConversation, error) {
	var c pasuChatConversation
	err := row.Scan(&c.ID, &c.OwnerID, &c.MatterID, &c.Visibility, &c.DraftText,
		&c.DraftConnectionID, &c.DraftModel, &c.DraftEffort,
		&c.Version, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt)
	return c, err
}

func (a *App) pasuChatConversationLoad(ctx context.Context, q audit.Querier, p domain.Principal, id domain.ID) (pasuChatConversation, pasuChatAccess, error) {
	var c pasuChatConversation
	err := q.QueryRowContext(ctx, `SELECT `+pasuChatConversationColumns+` FROM pasu_chat_conversations c WHERE c.id=$1`, string(id)).Scan(
		&c.ID, &c.OwnerID, &c.MatterID, &c.Visibility, &c.DraftText,
		&c.DraftConnectionID, &c.DraftModel, &c.DraftEffort,
		&c.Version, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, 0, domain.NotFound("conversation")
	}
	if err != nil {
		return c, 0, err
	}
	kind := pasuChatOversight
	switch {
	case c.OwnerID == p.UserID:
		kind = pasuChatOwner
	default:
		var shared int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM pasu_chat_shares WHERE conversation_id=$1 AND user_id=$2`,
			string(c.ID), string(p.UserID)).Scan(&shared); err != nil {
			return c, 0, err
		}
		if shared > 0 {
			kind = pasuChatShared
		} else if pasuChatIsAdmin(p) && c.Visibility == "shared" {
			// Oversight sees shared conversations read-only; private stays
			// owner-only, so an admin asking for a private one learns nothing.
			kind = pasuChatOversight
		} else {
			return pasuChatConversation{}, 0, domain.NotFound("conversation")
		}
	}
	if c.MatterID != "" {
		// A reader outside the matter's scope must not learn it exists.
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(ctx, p, domain.ID(c.MatterID)); err != nil {
			return pasuChatConversation{}, 0, domain.NotFound("conversation")
		}
	}
	return c, kind, nil
}

type pasuChatAttachmentRef struct {
	FileID    domain.ID `json:"file_id"`
	VersionID domain.ID `json:"version_id"`
}

type pasuChatMessageView struct {
	ID                 domain.ID              `json:"id"`
	Seq                int64                  `json:"seq"`
	Role               string                 `json:"role"`
	Body               string                 `json:"body"`
	State              string                 `json:"state"`
	RetryOf            domain.ID              `json:"retry_of,omitempty"`
	ConnectionID       string                 `json:"connection_id,omitempty"`
	ConnectionRevision int64                  `json:"connection_revision,omitempty"`
	Model              string                 `json:"model,omitempty"`
	Effort             string                 `json:"effort,omitempty"`
	Provider           string                 `json:"provider,omitempty"`
	Marker             string                 `json:"marker,omitempty"`
	Attachments        []pasuChatAttachmentRef `json:"attachments,omitempty"`
	CreatedAt          string                 `json:"created_at"`
	UpdatedAt          string                 `json:"updated_at"`
}

const pasuChatMessageColumns = `m.id, m.seq, m.role, m.body, m.state, COALESCE(m.retry_of,''),
	COALESCE(m.connection_id,''), COALESCE(m.connection_revision,0), COALESCE(m.model,''), COALESCE(m.effort,''),
	COALESCE(m.provider,''), COALESCE(m.marker,''), m.created_at, m.updated_at`

func (a *App) pasuChatMessages(ctx context.Context, q audit.Querier, conversationID domain.ID) ([]pasuChatMessageView, error) {
	messages, err := audit.QueryRows(ctx, q, func(row audit.RowScanner) (pasuChatMessageView, error) {
		var v pasuChatMessageView
		var createdAt, updatedAt int64
		if err := row.Scan(&v.ID, &v.Seq, &v.Role, &v.Body, &v.State, &v.RetryOf,
			&v.ConnectionID, &v.ConnectionRevision, &v.Model, &v.Effort,
			&v.Provider, &v.Marker, &createdAt, &updatedAt); err != nil {
			return v, err
		}
		v.CreatedAt = domain.FormatUTC(time.UnixMicro(createdAt))
		v.UpdatedAt = domain.FormatUTC(time.UnixMicro(updatedAt))
		return v, nil
	}, `SELECT `+pasuChatMessageColumns+` FROM pasu_chat_messages m WHERE m.conversation_id=$1 ORDER BY m.seq`,
		string(conversationID))
	if err != nil {
		return nil, err
	}
	if len(messages) == 0 {
		return nil, nil
	}
	ids := make([]string, len(messages))
	for i := range messages {
		ids[i] = string(messages[i].ID)
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i := range ids {
		placeholders[i] = fmt.Sprintf("$%d", i+1)
		args[i] = ids[i]
	}
	type attachmentRow struct {
		MessageID domain.ID
		Ref       pasuChatAttachmentRef
	}
	rows, err := audit.QueryRows(ctx, q, func(row audit.RowScanner) (attachmentRow, error) {
		var ref attachmentRow
		err := row.Scan(&ref.MessageID, &ref.Ref.FileID, &ref.Ref.VersionID)
		return ref, err
	}, `SELECT message_id, file_id, version_id FROM pasu_chat_attachments WHERE message_id IN (`+
		strings.Join(placeholders, ",")+") ORDER BY id", args...)
	if err != nil {
		return nil, err
	}
	byMessage := make(map[domain.ID][]pasuChatAttachmentRef, len(messages))
	for _, row := range rows {
		byMessage[row.MessageID] = append(byMessage[row.MessageID], row.Ref)
	}
	for i := range messages {
		messages[i].Attachments = byMessage[messages[i].ID]
	}
	return messages, nil
}

type pasuChatDraftView struct {
	Text         string `json:"text"`
	ConnectionID string `json:"connection_id,omitempty"`
	Model        string `json:"model,omitempty"`
	Effort       string `json:"effort,omitempty"`
	Blocked      bool   `json:"blocked"`
}

type pasuChatShareView struct {
	ID             domain.ID `json:"id"`
	ConversationID domain.ID `json:"conversation_id"`
	UserID         domain.ID `json:"user_id"`
	CreatedAt      string    `json:"created_at"`
}

type pasuChatFilingView struct {
	FileID      domain.ID `json:"file_id"`
	VersionID   domain.ID `json:"version_id"`
	Destination string    `json:"destination"`
	MatterID    string    `json:"matter_id,omitempty"`
	CreatedAt   string    `json:"created_at"`
}

type pasuChatConversationView struct {
	ID           domain.ID               `json:"id"`
	OwnerID      domain.ID               `json:"owner_id"`
	MatterID     string                  `json:"matter_id,omitempty"`
	Visibility   string                  `json:"visibility"`
	Version      int64                   `json:"version"`
	CreatedAt    string                  `json:"created_at"`
	UpdatedAt    string                  `json:"updated_at"`
	Draft        *pasuChatDraftView      `json:"draft,omitempty"`
	Messages     []pasuChatMessageView   `json:"messages,omitempty"`
	Shares       []pasuChatShareView     `json:"shares,omitempty"`
	Filing       *pasuChatFilingView     `json:"filing,omitempty"`
	TaskLinks    []domain.ID             `json:"task_links,omitempty"`
}

func (a *App) pasuChatView(ctx context.Context, p domain.Principal, c pasuChatConversation, kind pasuChatAccess) (pasuChatConversationView, error) {
	q := audit.Conn(ctx, a.Pool)
	view := pasuChatConversationView{
		ID: c.ID, OwnerID: c.OwnerID, MatterID: c.MatterID, Visibility: c.Visibility, Version: c.Version,
		CreatedAt: domain.FormatUTC(time.UnixMicro(c.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(c.UpdatedAt)),
	}
	messages, err := a.pasuChatMessages(ctx, q, c.ID)
	if err != nil {
		return view, err
	}
	view.Messages = messages
	if kind != pasuChatOwner {
		return view, nil
	}
	draft := pasuChatDraftView{Text: c.DraftText, ConnectionID: c.DraftConnectionID, Model: c.DraftModel, Effort: c.DraftEffort}
	draft.Blocked = a.pasuChatDraftBlocked(ctx, p, c)
	view.Draft = &draft
	shares, err := audit.QueryRows(ctx, q, func(row audit.RowScanner) (pasuChatShareView, error) {
		var s pasuChatShareView
		var createdAt int64
		if err := row.Scan(&s.ID, &s.ConversationID, &s.UserID, &createdAt); err != nil {
			return s, err
		}
		s.CreatedAt = domain.FormatUTC(time.UnixMicro(createdAt))
		return s, nil
	}, `SELECT s.id, s.conversation_id, s.user_id, s.created_at FROM pasu_chat_shares s WHERE s.conversation_id=$1 ORDER BY s.id`, string(c.ID))
	if err != nil {
		return view, err
	}
	view.Shares = shares
	var filing struct {
		FileID      domain.ID
		VersionID   domain.ID
		Destination string
		MatterID    string
		CreatedAt   int64
	}
	err = q.QueryRowContext(ctx, `SELECT file_id, version_id, destination, COALESCE(matter_id,''), created_at FROM pasu_chat_filings WHERE conversation_id=$1 ORDER BY created_at DESC, id DESC LIMIT 1`,
		string(c.ID)).Scan(&filing.FileID, &filing.VersionID, &filing.Destination, &filing.MatterID, &filing.CreatedAt)
	if err == nil {
		view.Filing = &pasuChatFilingView{FileID: filing.FileID, VersionID: filing.VersionID, Destination: filing.Destination, MatterID: filing.MatterID, CreatedAt: domain.FormatUTC(time.UnixMicro(filing.CreatedAt))}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return view, err
	}
	links, err := audit.QueryRows(ctx, q, func(row audit.RowScanner) (domain.ID, error) {
		var id domain.ID
		return id, row.Scan(&id)
	}, `SELECT task_id FROM pasu_chat_task_links WHERE conversation_id=$1 ORDER BY id`, string(c.ID))
	if err != nil {
		return view, err
	}
	view.TaskLinks = links
	return view, nil
}

// pasuChatDraftBlocked reports whether the saved draft selection no longer
// matches any approved catalog key. The catalog call fails closed: an error
// means blocked, never a silent pass.
func (a *App) pasuChatDraftBlocked(ctx context.Context, p domain.Principal, c pasuChatConversation) bool {
	if c.DraftConnectionID == "" || c.DraftModel == "" {
		return false
	}
	class := inference.General
	if c.MatterID != "" {
		class = inference.Protected
	}
	approved, err := a.pasuApprovedModels(ctx, p, inference.Chat, class, pasuChatCatalogAllow)
	if err != nil {
		return true
	}
	for _, m := range approved {
		if m.ConnectionID == c.DraftConnectionID && m.Model == c.DraftModel {
			return false
		}
	}
	return true
}

func (a *App) pasuChatConversationList(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	size, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	q := r.URL.Query()
	var before int64
	if raw := q.Get("before"); raw != "" {
		var err error
		if before, err = strconv.ParseInt(raw, 10, 64); err != nil || before < 0 {
			writeErr(w, domain.Invalid("before", "expected a numeric cursor"))
			return
		}
	}
	cursorID := domain.ID(q.Get("cursor"))
	matterFilter := q.Get("matter_id")
	oversight := pasuChatIsAdmin(p)
	rows, err := audit.QueryRows(r.Context(), audit.Conn(r.Context(), a.Pool), pasuChatScanConversation, `
SELECT `+pasuChatConversationColumns+` FROM pasu_chat_conversations c
WHERE (c.owner_id=$1
	OR EXISTS (SELECT 1 FROM pasu_chat_shares s WHERE s.conversation_id=c.id AND s.user_id=$1)
	OR ($4 AND c.visibility='shared'))
AND ($3='' OR c.matter_id=$3)
AND ($5=0 OR (c.updated_at < $5) OR (c.updated_at=$5 AND c.id < $6))
ORDER BY c.updated_at DESC, c.id DESC
LIMIT $2`, string(p.UserID), size, matterFilter, oversight, before, string(cursorID))
	if err != nil {
		writeErr(w, err)
		return
	}
	gate := access.Gate{Policy: a.Practice.Policy}
	out := make([]pasuChatConversationView, 0, len(rows))
	for _, c := range rows {
		if c.MatterID != "" {
			if err := gate.VisibleMatter(r.Context(), p, domain.ID(c.MatterID)); err != nil {
				continue
			}
		}
		view := pasuChatConversationView{
			ID: c.ID, OwnerID: c.OwnerID, MatterID: c.MatterID, Visibility: c.Visibility, Version: c.Version,
			CreatedAt: domain.FormatUTC(time.UnixMicro(c.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(c.UpdatedAt)),
		}
		if c.OwnerID == p.UserID {
			view.Draft = &pasuChatDraftView{Text: c.DraftText, ConnectionID: c.DraftConnectionID, Model: c.DraftModel, Effort: c.DraftEffort}
		}
		out = append(out, view)
	}
	pasuResult(w, map[string]any{"conversations": out}, nil)
}

func (a *App) pasuChatConversationCreate(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		MatterID json.RawMessage `json:"matter_id"`
	}
	if _, err := decodePasu(r, &in, "matter_id"); err != nil {
		writeErr(w, err)
		return
	}
	var matterID domain.ID
	if len(in.MatterID) > 0 && !bytesEqual(in.MatterID, []byte("null")) {
		if json.Unmarshal(in.MatterID, &matterID) != nil {
			writeErr(w, domain.Invalid("matter_id", "supply a matter ID or null"))
			return
		}
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(r.Context(), p, matterID); err != nil {
			writeErr(w, domain.NotFound("matter"))
			return
		}
	}
	id, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	at := domain.UnixMicroUTC(a.now())
	_, err = audit.Conn(r.Context(), a.Pool).ExecContext(r.Context(), `
INSERT INTO pasu_chat_conversations (id, owner_id, matter_id, visibility, created_by, created_at, updated_at)
VALUES ($1, $2, $3, 'private', $2, $4, $4)`, string(id), string(p.UserID), nullString(string(matterID)), at)
	if err != nil {
		writeErr(w, err)
		return
	}
	c := pasuChatConversation{ID: id, OwnerID: p.UserID, MatterID: string(matterID), Visibility: "private", Version: 1, CreatedBy: p.UserID, CreatedAt: at, UpdatedAt: at}
	view, err := a.pasuChatView(r.Context(), p, c, pasuChatOwner)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (a *App) pasuChatConversationGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	c, kind, err := a.pasuChatConversationLoad(r.Context(), audit.Conn(r.Context(), a.Pool), p, pasuID(r, "conversation_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := a.pasuChatView(r.Context(), p, c, kind)
	if err != nil {
		writeErr(w, err)
		return
	}
	pasuResult(w, view, nil)
}

func (a *App) pasuChatConversationEdit(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Version           int64           `json:"version"`
		Visibility        json.RawMessage `json:"visibility"`
		DraftText         json.RawMessage `json:"draft_text"`
		DraftConnectionID json.RawMessage `json:"draft_connection_id"`
		DraftModel        json.RawMessage `json:"draft_model"`
		DraftEffort       json.RawMessage `json:"draft_effort"`
	}
	if _, err := decodePasu(r, &in, "visibility", "draft_text", "draft_connection_id", "draft_model", "draft_effort"); err != nil {
		writeErr(w, err)
		return
	}
	id := pasuID(r, "conversation_id")
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		q := audit.Conn(ctx, a.Pool)
		var c pasuChatConversation
		err := q.QueryRowContext(ctx, `SELECT `+pasuChatConversationColumns+` FROM pasu_chat_conversations c WHERE c.id=$1 FOR UPDATE`, string(id)).Scan(
			&c.ID, &c.OwnerID, &c.MatterID, &c.Visibility, &c.DraftText,
			&c.DraftConnectionID, &c.DraftModel, &c.DraftEffort,
			&c.Version, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("conversation")
		}
		if err != nil {
			return err
		}
		if c.OwnerID != p.UserID {
			// Shared and oversight readers are read-only; only the owner edits.
			return domain.Forbidden("only the conversation owner can edit it")
		}
		if in.Version != c.Version {
			return domain.Conflict("conversation changed; read the current version and retry")
		}
		visibility := c.Visibility
		if len(in.Visibility) > 0 && !bytesEqual(in.Visibility, []byte("null")) {
			if json.Unmarshal(in.Visibility, &visibility) != nil || (visibility != "private" && visibility != "shared") {
				return domain.Invalid("visibility", "choose private or shared")
			}
		}
		draftText := c.DraftText
		if len(in.DraftText) > 0 && !bytesEqual(in.DraftText, []byte("null")) {
			if json.Unmarshal(in.DraftText, &draftText) != nil {
				return domain.Invalid("draft_text", "supply text or null")
			}
			if len([]rune(draftText)) > domain.PasuChatTextMaxChars {
				return domain.Invalid("draft_text", "the draft is too long")
			}
		}
		draftConn, draftModel, draftEffort := c.DraftConnectionID, c.DraftModel, c.DraftEffort
		for _, field := range []struct {
			raw json.RawMessage
			dst *string
		}{{in.DraftConnectionID, &draftConn}, {in.DraftModel, &draftModel}, {in.DraftEffort, &draftEffort}} {
			if len(field.raw) == 0 || bytesEqual(field.raw, []byte("null")) {
				continue
			}
			var value string
			if json.Unmarshal(field.raw, &value) != nil {
				return domain.Invalid("draft selection", "supply a string or null")
			}
			*field.dst = value
		}
		at := domain.UnixMicroUTC(a.now())
		if _, err := q.ExecContext(ctx, `
UPDATE pasu_chat_conversations SET visibility=$2, draft_text=$3, draft_connection_id=$4, draft_model=$5, draft_effort=$6,
	version=version+1, updated_at=$7
WHERE id=$1`, string(id), visibility, draftText, nullString(draftConn), nullString(draftModel), nullString(draftEffort), at); err != nil {
			return err
		}
		// Going private revokes every share at once: denial is immediate.
		if visibility == "private" {
			if _, err := q.ExecContext(ctx, `DELETE FROM pasu_chat_shares WHERE conversation_id=$1`, string(id)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	c, _, err := a.pasuChatConversationLoad(r.Context(), audit.Conn(r.Context(), a.Pool), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := a.pasuChatView(r.Context(), p, c, pasuChatOwner)
	if err != nil {
		writeErr(w, err)
		return
	}
	pasuResult(w, view, nil)
}

func (a *App) pasuChatShare(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		UserID json.RawMessage `json:"user_id"`
	}
	if _, err := decodePasu(r, &in, "user_id"); err != nil {
		writeErr(w, err)
		return
	}
	var target domain.ID
	if len(in.UserID) == 0 || json.Unmarshal(in.UserID, &target) != nil {
		writeErr(w, domain.Invalid("user_id", "supply a user ID"))
		return
	}
	id := pasuID(r, "conversation_id")
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		q := audit.Conn(ctx, a.Pool)
		var owner domain.ID
		var visibility string
		err := q.QueryRowContext(ctx, `SELECT owner_id, visibility FROM pasu_chat_conversations WHERE id=$1 FOR UPDATE`, string(id)).Scan(&owner, &visibility)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("conversation")
		}
		if err != nil {
			return err
		}
		if owner != p.UserID {
			return domain.Forbidden("only the conversation owner can share it")
		}
		if visibility != "shared" {
			return domain.Conflict("mark the conversation shared before adding readers")
		}
		if target == p.UserID {
			return domain.Invalid("user_id", "the owner already reads the conversation")
		}
		// The target must be an active staff user; the share grants read access
		// to firm work, not to clients or inactive accounts.
		var raw string
		if err := q.QueryRowContext(ctx, `SELECT roles FROM users WHERE id=$1 AND active=1 FOR SHARE`, string(target)).Scan(&raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.Invalid("user_id", "select an active staff user")
			}
			return err
		}
		roles, err := domain.ParseRoles(raw)
		if err != nil {
			return err
		}
		if !pasuChatStaffRoles(roles) {
			return domain.Invalid("user_id", "select an active staff user")
		}
		shareID, err := domain.NewID()
		if err != nil {
			return err
		}
		at := domain.UnixMicroUTC(a.now())
		_, err = q.ExecContext(ctx, `
INSERT INTO pasu_chat_shares (id, conversation_id, user_id, created_by, created_at, updated_at)
VALUES ($1, $2, $3, $2, $4, $4) ON CONFLICT (conversation_id, user_id) DO NOTHING`,
			string(shareID), string(id), string(target), at)
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	var view pasuChatShareView
	var createdAt int64
	err = audit.Conn(r.Context(), a.Pool).QueryRowContext(r.Context(), `
SELECT id, conversation_id, user_id, created_at FROM pasu_chat_shares WHERE conversation_id=$1 AND user_id=$2`,
		string(id), string(target)).Scan(&view.ID, &view.ConversationID, &view.UserID, &createdAt)
	if err != nil {
		writeErr(w, err)
		return
	}
	view.CreatedAt = domain.FormatUTC(time.UnixMicro(createdAt))
	writeJSON(w, http.StatusCreated, view)
}

func (a *App) pasuChatShareRevoke(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	shareID := pasuID(r, "share_id")
	res, err := audit.Conn(r.Context(), a.Pool).ExecContext(r.Context(), `
DELETE FROM pasu_chat_shares s USING pasu_chat_conversations c
WHERE s.id=$1 AND s.conversation_id=c.id AND c.owner_id=$2`, string(shareID), string(p.UserID))
	if err != nil {
		writeErr(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeErr(w, domain.NotFound("share"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": true})
}

type pasuChatOversightView struct {
	ID         domain.ID `json:"id"`
	OwnerID    domain.ID `json:"owner_id"`
	MatterID   string    `json:"matter_id,omitempty"`
	Visibility string    `json:"visibility"`
	Messages   int       `json:"messages"`
	CreatedAt  string    `json:"created_at"`
	UpdatedAt  string    `json:"updated_at"`
}

// pasuChatOversight lists shared conversations for admins: metadata and
// message counts only. Message bodies, drafts and shares stay with the owner;
// an admin reads one shared conversation's content through the detail route.
func (a *App) pasuChatOversight(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	if !pasuChatIsAdmin(p) {
		writeErr(w, domain.Forbidden("oversight is for administrators"))
		return
	}
	size, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := audit.QueryRows(r.Context(), audit.Conn(r.Context(), a.Pool), func(row audit.RowScanner) (pasuChatOversightView, error) {
		var v pasuChatOversightView
		var createdAt, updatedAt int64
		if err := row.Scan(&v.ID, &v.OwnerID, &v.MatterID, &v.Visibility, &v.Messages, &createdAt, &updatedAt); err != nil {
			return v, err
		}
		v.CreatedAt = domain.FormatUTC(time.UnixMicro(createdAt))
		v.UpdatedAt = domain.FormatUTC(time.UnixMicro(updatedAt))
		return v, nil
	}, `
SELECT c.id, c.owner_id, COALESCE(c.matter_id,''), c.visibility,
	(SELECT count(*) FROM pasu_chat_messages m WHERE m.conversation_id=c.id),
	c.created_at, c.updated_at
FROM pasu_chat_conversations c
WHERE c.visibility='shared' AND ($1='' OR c.matter_id=$1)
ORDER BY c.updated_at DESC, c.id DESC
LIMIT $2`, r.URL.Query().Get("matter_id"), size)
	if err != nil {
		writeErr(w, err)
		return
	}
	pasuResult(w, map[string]any{"conversations": rows}, nil)
}

func (a *App) pasuChatFiling(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Destination string          `json:"destination"`
		MatterID    json.RawMessage `json:"matter_id"`
	}
	if _, err := decodePasu(r, &in, "matter_id"); err != nil {
		writeErr(w, err)
		return
	}
	if in.Destination != "matter" && in.Destination != "office" {
		writeErr(w, domain.Invalid("destination", "choose matter or office"))
		return
	}
	var matterID domain.ID
	if len(in.MatterID) > 0 && !bytesEqual(in.MatterID, []byte("null")) {
		if json.Unmarshal(in.MatterID, &matterID) != nil {
			writeErr(w, domain.Invalid("matter_id", "supply a matter ID or null"))
			return
		}
	}
	if (in.Destination == "matter") != (matterID != "") {
		writeErr(w, domain.Invalid("matter_id", "a matter filing needs a matter; an office filing takes none"))
		return
	}
	if matterID != "" {
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(r.Context(), p, matterID); err != nil {
			writeErr(w, domain.NotFound("matter"))
			return
		}
	}
	id := pasuID(r, "conversation_id")
	pasuChatFilingMu.Lock()
	defer pasuChatFilingMu.Unlock()
	c, kind, err := a.pasuChatConversationLoad(r.Context(), audit.Conn(r.Context(), a.Pool), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != pasuChatOwner {
		writeErr(w, domain.Forbidden("only the conversation owner can file it"))
		return
	}
	messages, err := a.pasuChatMessages(r.Context(), audit.Conn(r.Context(), a.Pool), c.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	transcript := pasuChatTranscript(c, messages)
	sum := pasuChatSHA256(transcript)
	result, err := a.pasuChatSaveFiling(r, p, c, in.Destination, matterID, transcript, sum)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *App) pasuChatSaveFiling(r *http.Request, p domain.Principal, c pasuChatConversation, destination string, matterID domain.ID, transcript, sum string) (any, error) {
	q := audit.Conn(r.Context(), a.Pool)
	var existing struct {
		FilingID  domain.ID
		FileID    domain.ID
		VersionID domain.ID
	}
	err := q.QueryRowContext(r.Context(), `
SELECT id, file_id, version_id FROM pasu_chat_filings
WHERE conversation_id=$1 AND destination=$2 AND matter_id IS NOT DISTINCT FROM $3
ORDER BY created_at DESC, id DESC LIMIT 1`, string(c.ID), destination, nullString(string(matterID))).Scan(
		&existing.FilingID, &existing.FileID, &existing.VersionID)
	hasExisting := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if hasExisting {
		// Idempotent save: an unchanged transcript adds no version.
		if v, err := a.Files.Version(r.Context(), p, existing.FileID, existing.VersionID); err == nil && v.SHA256 == sum {
			return map[string]any{"created": false, "filing": pasuChatFilingView{FileID: existing.FileID, VersionID: existing.VersionID, Destination: destination, MatterID: string(matterID), CreatedAt: v.CreatedAt}}, nil
		}
		v, err := a.Files.SaveVersion(r.Context(), p, existing.FileID, strings.NewReader(transcript), int64(len(transcript)),
			files.SaveOptions{How: "module", MediaType: "text/markdown"})
		if err != nil {
			return nil, err
		}
		if _, err := q.ExecContext(r.Context(), `UPDATE pasu_chat_filings SET version_id=$2, updated_at=$3 WHERE id=$1`,
			string(existing.FilingID), string(v.ID), domain.UnixMicroUTC(a.now())); err != nil {
			return nil, err
		}
		return map[string]any{"created": true, "filing": pasuChatFilingView{FileID: existing.FileID, VersionID: v.ID, Destination: destination, MatterID: string(matterID), CreatedAt: v.CreatedAt}}, nil
	}
	nf := files.NewFile{
		Name:      fmt.Sprintf("pasu-chat-%s.md", string(c.ID)),
		MediaType: "text/markdown",
		Source:    "pasu",
		How:       "module",
	}
	if destination == "matter" {
		nf.MatterID = matterID
	} else {
		nf.Library = true
	}
	f, err := a.Files.Create(r.Context(), p, nf, strings.NewReader(transcript), int64(len(transcript)))
	if err != nil {
		return nil, err
	}
	filingID, err := domain.NewID()
	if err != nil {
		return nil, err
	}
	at := domain.UnixMicroUTC(a.now())
	if _, err := q.ExecContext(r.Context(), `
INSERT INTO pasu_chat_filings (id, conversation_id, file_id, version_id, destination, matter_id, created_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $8)`,
		string(filingID), string(c.ID), string(f.ID), string(*f.CurrentVersionID), destination, nullString(string(matterID)), string(p.UserID), at); err != nil {
		return nil, err
	}
	return map[string]any{"created": true, "filing": pasuChatFilingView{FileID: f.ID, VersionID: *f.CurrentVersionID, Destination: destination, MatterID: string(matterID), CreatedAt: f.CreatedAt}}, nil
}

func pasuChatTranscript(c pasuChatConversation, messages []pasuChatMessageView) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Pasu conversation %s\n\n", string(c.ID))
	if c.MatterID != "" {
		fmt.Fprintf(&sb, "- Matter: %s\n", c.MatterID)
	}
	fmt.Fprintf(&sb, "- Exported: %s\n", domain.FormatUTC(time.UnixMicro(c.UpdatedAt)))
	for _, m := range messages {
		fmt.Fprintf(&sb, "\n## %s (%s)\n\n", pasuChatRoleLabel(m.Role), m.CreatedAt)
		if m.State != "complete" {
			fmt.Fprintf(&sb, "_This reply ended as %s._\n\n", m.State)
		}
		if m.State == "complete" && m.ConnectionID != "" {
			route := "route: " + m.ConnectionID + " / " + m.Model
			if m.Effort != "" {
				route += " / effort " + m.Effort
			}
			if m.Provider != "" {
				route += " / provider " + m.Provider
			}
			if m.Marker != "" {
				route += " / marker " + m.Marker
			}
			fmt.Fprintf(&sb, "_%s_\n\n", route)
		}
		sb.WriteString(m.Body)
		sb.WriteString("\n")
		for _, ref := range m.Attachments {
			fmt.Fprintf(&sb, "\n- attachment: file %s version %s\n", string(ref.FileID), string(ref.VersionID))
		}
	}
	return sb.String()
}

func pasuChatRoleLabel(role string) string {
	if role == "user" {
		return "User"
	}
	return "Assistant"
}

func (a *App) pasuChatTaskLink(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	if err := pasu.Require(r.Context(), a.Settings, pasu.KanbanInbox); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		TaskID json.RawMessage `json:"task_id"`
	}
	if _, err := decodePasu(r, &in, "task_id"); err != nil {
		writeErr(w, err)
		return
	}
	var taskID domain.ID
	if len(in.TaskID) == 0 || json.Unmarshal(in.TaskID, &taskID) != nil {
		writeErr(w, domain.Invalid("task_id", "supply a task ID"))
		return
	}
	id := pasuID(r, "conversation_id")
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		q := audit.Conn(ctx, a.Pool)
		var owner domain.ID
		err := q.QueryRowContext(ctx, `SELECT owner_id FROM pasu_chat_conversations WHERE id=$1 FOR UPDATE`, string(id)).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("conversation")
		}
		if err != nil {
			return err
		}
		if owner != p.UserID {
			return domain.Forbidden("only the conversation owner can link a task")
		}
		var matterID string
		err = q.QueryRowContext(ctx, `SELECT COALESCE(matter_id,'') FROM pasu_tasks WHERE id=$1`, string(taskID)).Scan(&matterID)
		if errors.Is(err, sql.ErrNoRows) {
			return domain.NotFound("task")
		}
		if err != nil {
			return err
		}
		if matterID != "" {
			gate := access.Gate{Policy: a.Practice.Policy}
			if err := gate.VisibleMatter(ctx, p, domain.ID(matterID)); err != nil {
				return domain.NotFound("task")
			}
		}
		linkID, err := domain.NewID()
		if err != nil {
			return err
		}
		at := domain.UnixMicroUTC(a.now())
		_, err = q.ExecContext(ctx, `
INSERT INTO pasu_chat_task_links (id, conversation_id, task_id, created_by, created_at, updated_at)
VALUES ($1, $2, $3, $2, $4, $4) ON CONFLICT (conversation_id, task_id) DO NOTHING`,
			string(linkID), string(id), string(taskID), at)
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	var createdAt int64
	err = audit.Conn(r.Context(), a.Pool).QueryRowContext(r.Context(), `
SELECT created_at FROM pasu_chat_task_links WHERE conversation_id=$1 AND task_id=$2`, string(id), string(taskID)).Scan(&createdAt)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"task_id": taskID, "created_at": domain.FormatUTC(time.UnixMicro(createdAt))})
}

// pasuChatStaffRoles mirrors the staff role test used across Pasu.
func pasuChatStaffRoles(roles []domain.Role) bool {
	for _, role := range roles {
		if role == domain.RoleAdmin || role == domain.RoleAttorney || role == domain.RoleStaff {
			return true
		}
	}
	return false
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func bytesEqual(a, b []byte) bool { return string(a) == string(b) }