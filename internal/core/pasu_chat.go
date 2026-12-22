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
// Records live in sealed settings rows (pasu_chat_store.go), never in tables.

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

// pasuChatLoadRecord reads one conversation and classifies the caller against
// it. A record the caller may not read, or that sits outside the caller's
// matters, reads as absent.
func (a *App) pasuChatLoadRecord(ctx context.Context, p domain.Principal, id domain.ID) (pasuChatRecord, pasuChatAccess, error) {
	rows, err := a.pasuChatRows()
	if err != nil {
		return pasuChatRecord{}, 0, err
	}
	rec, found, err := rows.getConv(ctx, id)
	if err != nil {
		return pasuChatRecord{}, 0, err
	}
	if !found {
		return pasuChatRecord{}, 0, domain.NotFound("conversation")
	}
	kind := pasuChatOversight
	if rec.OwnerID == p.UserID {
		kind = pasuChatOwner
	} else {
		shared := false
		for _, s := range rec.Shares {
			if s.UserID == p.UserID {
				shared = true
				break
			}
		}
		if shared {
			kind = pasuChatShared
		} else if pasuChatIsAdmin(p) && rec.Visibility == "shared" {
			// Oversight sees shared conversations read-only; private stays
			// owner-only, so an admin asking for a private one learns nothing.
			kind = pasuChatOversight
		} else {
			return pasuChatRecord{}, 0, domain.NotFound("conversation")
		}
	}
	if rec.MatterID != "" {
		// A reader outside the matter's scope must not learn it exists.
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(ctx, p, domain.ID(rec.MatterID)); err != nil {
			return pasuChatRecord{}, 0, domain.NotFound("conversation")
		}
	}
	return rec, kind, nil
}

type pasuChatAttachmentRef struct {
	FileID    domain.ID `json:"file_id"`
	VersionID domain.ID `json:"version_id"`
}

type pasuChatMessageView struct {
	ID                 domain.ID               `json:"id"`
	Seq                int64                   `json:"seq"`
	Role               string                  `json:"role"`
	Body               string                  `json:"body"`
	State              string                  `json:"state"`
	RetryOf            domain.ID               `json:"retry_of,omitempty"`
	ConnectionID       string                  `json:"connection_id,omitempty"`
	ConnectionRevision int64                   `json:"connection_revision,omitempty"`
	Model              string                  `json:"model,omitempty"`
	Effort             string                  `json:"effort,omitempty"`
	Provider           string                  `json:"provider,omitempty"`
	Marker             string                  `json:"marker,omitempty"`
	Attachments        []pasuChatAttachmentRef `json:"attachments,omitempty"`
	CreatedAt          string                  `json:"created_at"`
	UpdatedAt          string                  `json:"updated_at"`
}

func pasuChatMessageViewOf(m pasuChatMessageRecord) pasuChatMessageView {
	return pasuChatMessageView{
		ID: m.ID, Seq: m.Seq, Role: m.Role, Body: m.Body, State: m.State, RetryOf: m.RetryOf,
		ConnectionID: m.ConnectionID, ConnectionRevision: m.ConnectionRevision, Model: m.Model, Effort: m.Effort,
		Provider: m.Provider, Marker: m.Marker, Attachments: m.Attachments,
		CreatedAt: domain.FormatUTC(time.UnixMicro(m.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(m.UpdatedAt)),
	}
}

func pasuChatMessageViewsOf(msgs []pasuChatMessageRecord) []pasuChatMessageView {
	if len(msgs) == 0 {
		return nil
	}
	out := make([]pasuChatMessageView, 0, len(msgs))
	for _, m := range msgs {
		out = append(out, pasuChatMessageViewOf(m))
	}
	return out
}

type pasuChatDraftView struct {
	Text               string `json:"text"`
	ConnectionID       string `json:"connection_id,omitempty"`
	ConnectionRevision int64  `json:"connection_revision,omitempty"`
	Model              string `json:"model,omitempty"`
	Effort             string `json:"effort,omitempty"`
	Blocked            bool   `json:"blocked"`
}

type pasuChatShareView struct {
	ID             domain.ID `json:"id"`
	ConversationID domain.ID `json:"conversation_id"`
	UserID         domain.ID `json:"user_id"`
	CreatedAt      string    `json:"created_at"`
}

func pasuChatShareViewOf(s pasuChatShareRecord, conversationID domain.ID) pasuChatShareView {
	return pasuChatShareView{
		ID: s.ID, ConversationID: conversationID, UserID: s.UserID,
		CreatedAt: domain.FormatUTC(time.UnixMicro(s.CreatedAt)),
	}
}

type pasuChatFilingView struct {
	FileID      domain.ID `json:"file_id"`
	VersionID   domain.ID `json:"version_id"`
	Destination string    `json:"destination"`
	MatterID    string    `json:"matter_id,omitempty"`
	CreatedAt   string    `json:"created_at"`
}

type pasuChatConversationView struct {
	ID         domain.ID             `json:"id"`
	OwnerID    domain.ID             `json:"owner_id"`
	MatterID   string                `json:"matter_id,omitempty"`
	Visibility string                `json:"visibility"`
	Version    int64                 `json:"version"`
	CreatedAt  string                `json:"created_at"`
	UpdatedAt  string                `json:"updated_at"`
	Draft      *pasuChatDraftView    `json:"draft,omitempty"`
	Messages   []pasuChatMessageView `json:"messages,omitempty"`
	Shares     []pasuChatShareView   `json:"shares,omitempty"`
	Filing     *pasuChatFilingView   `json:"filing,omitempty"`
	TaskLinks  []domain.ID           `json:"task_links,omitempty"`
}

func (a *App) pasuChatView(ctx context.Context, p domain.Principal, rec pasuChatRecord, kind pasuChatAccess) (pasuChatConversationView, error) {
	view := pasuChatConversationView{
		ID: rec.ID, OwnerID: rec.OwnerID, MatterID: rec.MatterID, Visibility: rec.Visibility, Version: rec.Version,
		CreatedAt: domain.FormatUTC(time.UnixMicro(rec.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(rec.UpdatedAt)),
		Messages: pasuChatMessageViewsOf(rec.Messages),
	}
	if kind != pasuChatOwner {
		return view, nil
	}
	draft := pasuChatDraftView{Text: rec.DraftText, ConnectionID: rec.DraftConnectionID, ConnectionRevision: rec.DraftConnectionRevision, Model: rec.DraftModel, Effort: rec.DraftEffort}
	draft.Blocked = a.pasuChatDraftBlocked(ctx, p, rec)
	view.Draft = &draft
	shares := make([]pasuChatShareView, 0, len(rec.Shares))
	for _, s := range rec.Shares {
		shares = append(shares, pasuChatShareViewOf(s, rec.ID))
	}
	view.Shares = shares
	if len(rec.Filings) > 0 {
		// Filings append in creation order, so the last is the latest.
		f := rec.Filings[len(rec.Filings)-1]
		view.Filing = &pasuChatFilingView{FileID: f.FileID, VersionID: f.VersionID, Destination: f.Destination, MatterID: f.MatterID, CreatedAt: domain.FormatUTC(time.UnixMicro(f.CreatedAt))}
	}
	links := make([]domain.ID, 0, len(rec.TaskLinks))
	for _, l := range rec.TaskLinks {
		links = append(links, l.TaskID)
	}
	view.TaskLinks = links
	return view, nil
}

// pasuChatDraftBlocked reports whether the saved draft selection no longer
// matches any approved catalog key. The catalog call fails closed: an error
// means blocked, never a silent pass.
func (a *App) pasuChatDraftBlocked(ctx context.Context, p domain.Principal, rec pasuChatRecord) bool {
	if rec.DraftConnectionID == "" || rec.DraftModel == "" {
		return false
	}
	class := inference.General
	if rec.MatterID != "" {
		class = inference.Protected
	}
	approved, err := a.pasuApprovedModels(ctx, p, inference.Chat, class, pasuChatCatalogAllow)
	if err != nil {
		return true
	}
	// The saved revision must match too: a changed or revoked connection
	// revision keeps the draft blocked until the picker is used again. An
	// unset revision (0) never matches, since approvals carry revision >= 1.
	for _, m := range approved {
		if m.ConnectionID == rec.DraftConnectionID && m.Model == rec.DraftModel && m.ConnectionRevision == uint64(rec.DraftConnectionRevision) {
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
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	entries, err := rows.getIndex(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	gate := access.Gate{Policy: a.Practice.Policy}
	out := make([]pasuChatConversationView, 0, len(entries))
	for _, e := range entries {
		if before > 0 && !(e.UpdatedAt < before || (e.UpdatedAt == before && e.ID < cursorID)) {
			continue
		}
		visible := e.OwnerID == p.UserID
		if !visible {
			for _, s := range e.Shares {
				if s.UserID == p.UserID {
					visible = true
					break
				}
			}
		}
		if !visible && oversight && e.Visibility == "shared" {
			visible = true
		}
		if !visible {
			continue
		}
		if matterFilter != "" && e.MatterID != matterFilter {
			continue
		}
		if e.MatterID != "" {
			if err := gate.VisibleMatter(r.Context(), p, domain.ID(e.MatterID)); err != nil {
				continue
			}
		}
		view := pasuChatConversationView{
			ID: e.ID, OwnerID: e.OwnerID, MatterID: e.MatterID, Visibility: e.Visibility, Version: e.Version,
			CreatedAt: domain.FormatUTC(time.UnixMicro(e.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(e.UpdatedAt)),
		}
		if e.OwnerID == p.UserID {
			view.Draft = &pasuChatDraftView{Text: e.DraftText, ConnectionID: e.DraftConnectionID, Model: e.DraftModel, Effort: e.DraftEffort}
		}
		out = append(out, view)
		if len(out) == size {
			break
		}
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
	rec := pasuChatRecord{ID: id, OwnerID: p.UserID, MatterID: string(matterID), Visibility: "private", Version: 1, CreatedBy: p.UserID, CreatedAt: at, UpdatedAt: at}
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := rows.create(r.Context(), p.UserID, rec); err != nil {
		writeErr(w, err)
		return
	}
	view, err := a.pasuChatView(r.Context(), p, rec, pasuChatOwner)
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
	rec, kind, err := a.pasuChatLoadRecord(r.Context(), p, pasuID(r, "conversation_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	view, err := a.pasuChatView(r.Context(), p, rec, kind)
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
		Version            int64           `json:"version"`
		Visibility         json.RawMessage `json:"visibility"`
		DraftText          json.RawMessage `json:"draft_text"`
		DraftConnectionID  json.RawMessage `json:"draft_connection_id"`
		DraftConnectionRev json.RawMessage `json:"draft_connection_revision"`
		DraftModel         json.RawMessage `json:"draft_model"`
		DraftEffort        json.RawMessage `json:"draft_effort"`
	}
	if _, err := decodePasu(r, &in, "visibility", "draft_text", "draft_connection_id", "draft_connection_revision", "draft_model", "draft_effort"); err != nil {
		writeErr(w, err)
		return
	}
	id := pasuID(r, "conversation_id")
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	rec, err := rows.mutate(r.Context(), p.UserID, id, func(c *pasuChatRecord) ([]domain.ID, error) {
		if c.OwnerID != p.UserID {
			// Shared and oversight readers are read-only; only the owner edits.
			return nil, domain.Forbidden("only the conversation owner can edit it")
		}
		if in.Version != c.Version {
			return nil, domain.Conflict("conversation changed; read the current version and retry")
		}
		visibility := c.Visibility
		if len(in.Visibility) > 0 && !bytesEqual(in.Visibility, []byte("null")) {
			if json.Unmarshal(in.Visibility, &visibility) != nil || (visibility != "private" && visibility != "shared") {
				return nil, domain.Invalid("visibility", "choose private or shared")
			}
		}
		draftText := c.DraftText
		if len(in.DraftText) > 0 && !bytesEqual(in.DraftText, []byte("null")) {
			if json.Unmarshal(in.DraftText, &draftText) != nil {
				return nil, domain.Invalid("draft_text", "supply text or null")
			}
			if len([]rune(draftText)) > domain.PasuChatTextMaxChars {
				return nil, domain.Invalid("draft_text", "the draft is too long")
			}
		}
		draftConnRev := c.DraftConnectionRevision
		if len(in.DraftConnectionRev) > 0 && !bytesEqual(in.DraftConnectionRev, []byte("null")) {
			var rev int64
			if json.Unmarshal(in.DraftConnectionRev, &rev) != nil || rev < 1 {
				return nil, domain.Invalid("draft_connection_revision", "supply the connection revision the picker showed")
			}
			draftConnRev = rev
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
				return nil, domain.Invalid("draft selection", "supply a string or null")
			}
			*field.dst = value
		}
		c.Visibility = visibility
		c.DraftText = draftText
		c.DraftConnectionID = draftConn
		c.DraftConnectionRevision = draftConnRev
		c.DraftModel = draftModel
		c.DraftEffort = draftEffort
		// Going private revokes every share at once: denial is immediate.
		if visibility == "private" {
			c.Shares = nil
		}
		c.Version++
		c.UpdatedAt = domain.UnixMicroUTC(a.now())
		return nil, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	// The owner may have lost the matter between writing and responding; the
	// record reads as absent rather than leaking a conversation they cannot see.
	if rec.MatterID != "" {
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(r.Context(), p, domain.ID(rec.MatterID)); err != nil {
			writeErr(w, domain.NotFound("conversation"))
			return
		}
	}
	// A write-only token holds no chat read scope, so its response carries
	// only the conversation envelope: no draft, messages, shares, filing or
	// task links come back through a write route.
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "pasu_chat:read") {
		pasuResult(w, pasuChatConversationView{
			ID: rec.ID, OwnerID: rec.OwnerID, MatterID: rec.MatterID, Visibility: rec.Visibility, Version: rec.Version,
			CreatedAt: domain.FormatUTC(time.UnixMicro(rec.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(rec.UpdatedAt)),
		}, nil)
		return
	}
	view, err := a.pasuChatView(r.Context(), p, *rec, pasuChatOwner)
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
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	var view pasuChatShareView
	_, err = rows.mutate(r.Context(), p.UserID, id, func(c *pasuChatRecord) ([]domain.ID, error) {
		if c.OwnerID != p.UserID {
			return nil, domain.Forbidden("only the conversation owner can share it")
		}
		if c.Visibility != "shared" {
			return nil, domain.Conflict("mark the conversation shared before adding readers")
		}
		if target == p.UserID {
			return nil, domain.Invalid("user_id", "the owner already reads the conversation")
		}
		// The target must be an active staff user; the share grants read access
		// to firm work, not to clients or inactive accounts.
		var raw string
		if err := audit.Conn(r.Context(), a.Pool).QueryRowContext(r.Context(), `SELECT roles FROM users WHERE id=$1 AND active=1`, string(target)).Scan(&raw); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, domain.Invalid("user_id", "select an active staff user")
			}
			return nil, err
		}
		roles, err := domain.ParseRoles(raw)
		if err != nil {
			return nil, err
		}
		if !pasuChatStaffRoles(roles) {
			return nil, domain.Invalid("user_id", "select an active staff user")
		}
		for _, s := range c.Shares {
			if s.UserID == target {
				view = pasuChatShareViewOf(s, id)
				return nil, nil
			}
		}
		shareID, err := domain.NewID()
		if err != nil {
			return nil, err
		}
		share := pasuChatShareRecord{ID: shareID, UserID: target, CreatedAt: domain.UnixMicroUTC(a.now())}
		c.Shares = append(c.Shares, share)
		view = pasuChatShareViewOf(share, id)
		return nil, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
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
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	entries, err := rows.getIndex(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	convID := domain.ID("")
	for _, e := range entries {
		for _, s := range e.Shares {
			if s.ID == shareID {
				convID = e.ID
				break
			}
		}
		if convID != "" {
			break
		}
	}
	if convID == "" {
		writeErr(w, domain.NotFound("share"))
		return
	}
	_, err = rows.mutate(r.Context(), p.UserID, convID, func(c *pasuChatRecord) ([]domain.ID, error) {
		// A share the caller does not own reads as absent, exactly like the
		// delete that joins on the owner.
		if c.OwnerID != p.UserID {
			return nil, domain.NotFound("share")
		}
		for i, s := range c.Shares {
			if s.ID == shareID {
				c.Shares = append(c.Shares[:i], c.Shares[i+1:]...)
				return nil, nil
			}
		}
		return nil, domain.NotFound("share")
	})
	if err != nil {
		writeErr(w, err)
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
	matterFilter := r.URL.Query().Get("matter_id")
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	entries, err := rows.getIndex(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	out := make([]pasuChatOversightView, 0, len(entries))
	for _, e := range entries {
		if e.Visibility != "shared" {
			continue
		}
		if matterFilter != "" && e.MatterID != matterFilter {
			continue
		}
		out = append(out, pasuChatOversightView{
			ID: e.ID, OwnerID: e.OwnerID, MatterID: e.MatterID, Visibility: e.Visibility, Messages: e.Messages,
			CreatedAt: domain.FormatUTC(time.UnixMicro(e.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(e.UpdatedAt)),
		})
		if len(out) == size {
			break
		}
	}
	pasuResult(w, map[string]any{"conversations": out}, nil)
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
	// Filing writes file-store records, so it also demands the file-write
	// scope on top of the chat write scope.
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "files:write") {
		writeErr(w, domain.Forbidden("missing Pasu operation scope: files:write"))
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
	rec, kind, err := a.pasuChatLoadRecord(r.Context(), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != pasuChatOwner {
		writeErr(w, domain.Forbidden("only the conversation owner can file it"))
		return
	}
	transcript := pasuChatTranscript(rec, pasuChatMessageViewsOf(rec.Messages))
	sum := pasuChatSHA256(transcript)
	result, err := a.pasuChatSaveFiling(r, p, rec, in.Destination, matterID, transcript, sum)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *App) pasuChatSaveFiling(r *http.Request, p domain.Principal, c pasuChatRecord, destination string, matterID domain.ID, transcript, sum string) (any, error) {
	rows, err := a.pasuChatRows()
	if err != nil {
		return nil, err
	}
	existing := -1
	for i := len(c.Filings) - 1; i >= 0; i-- {
		f := c.Filings[i]
		if f.Destination == destination && f.MatterID == string(matterID) {
			existing = i
			break
		}
	}
	if existing >= 0 {
		f := c.Filings[existing]
		// Idempotent save: an unchanged transcript adds no version.
		if v, err := a.Files.Version(r.Context(), p, f.FileID, f.VersionID); err == nil && v.SHA256 == sum {
			return map[string]any{"created": false, "filing": pasuChatFilingView{FileID: f.FileID, VersionID: f.VersionID, Destination: destination, MatterID: string(matterID), CreatedAt: v.CreatedAt}}, nil
		}
		v, err := a.Files.SaveVersion(r.Context(), p, f.FileID, strings.NewReader(transcript), int64(len(transcript)),
			files.SaveOptions{How: "module", MediaType: "text/markdown"})
		if err != nil {
			return nil, err
		}
		_, err = rows.mutate(r.Context(), p.UserID, c.ID, func(rec *pasuChatRecord) ([]domain.ID, error) {
			if rec.OwnerID != p.UserID {
				return nil, domain.Forbidden("only the conversation owner can file it")
			}
			for i := range rec.Filings {
				if rec.Filings[i].FileID == f.FileID && rec.Filings[i].Destination == destination && rec.Filings[i].MatterID == string(matterID) {
					rec.Filings[i].VersionID = v.ID
					return nil, nil
				}
			}
			return nil, domain.NotFound("filing")
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"created": true, "filing": pasuChatFilingView{FileID: f.FileID, VersionID: v.ID, Destination: destination, MatterID: string(matterID), CreatedAt: v.CreatedAt}}, nil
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
	at := domain.UnixMicroUTC(a.now())
	_, err = rows.mutate(r.Context(), p.UserID, c.ID, func(rec *pasuChatRecord) ([]domain.ID, error) {
		if rec.OwnerID != p.UserID {
			return nil, domain.Forbidden("only the conversation owner can file it")
		}
		rec.Filings = append(rec.Filings, pasuChatFilingRecord{FileID: f.ID, VersionID: *f.CurrentVersionID, Destination: destination, MatterID: string(matterID), CreatedAt: at})
		return nil, nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"created": true, "filing": pasuChatFilingView{FileID: f.ID, VersionID: *f.CurrentVersionID, Destination: destination, MatterID: string(matterID), CreatedAt: f.CreatedAt}}, nil
}

func pasuChatTranscript(c pasuChatRecord, messages []pasuChatMessageView) string {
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
	// Task links read and reference board tasks, so they also demand the
	// task read scope on top of the chat write scope.
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "pasu_tasks:read") {
		writeErr(w, domain.Forbidden("missing Pasu operation scope: pasu_tasks:read"))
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
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	var created string
	_, err = rows.mutate(r.Context(), p.UserID, id, func(c *pasuChatRecord) ([]domain.ID, error) {
		if c.OwnerID != p.UserID {
			return nil, domain.Forbidden("only the conversation owner can link a task")
		}
		var matterID string
		err := audit.Conn(r.Context(), a.Pool).QueryRowContext(r.Context(), `SELECT COALESCE(matter_id,'') FROM pasu_tasks WHERE id=$1`, string(taskID)).Scan(&matterID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, domain.NotFound("task")
		}
		if err != nil {
			return nil, err
		}
		if matterID != "" {
			gate := access.Gate{Policy: a.Practice.Policy}
			if err := gate.VisibleMatter(r.Context(), p, domain.ID(matterID)); err != nil {
				return nil, domain.NotFound("task")
			}
		}
		for _, l := range c.TaskLinks {
			if l.TaskID == taskID {
				created = domain.FormatUTC(time.UnixMicro(l.CreatedAt))
				return nil, nil
			}
		}
		link := pasuChatTaskLink{TaskID: taskID, CreatedAt: domain.UnixMicroUTC(a.now())}
		c.TaskLinks = append(c.TaskLinks, link)
		created = domain.FormatUTC(time.UnixMicro(link.CreatedAt))
		return nil, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"task_id": taskID, "created_at": created})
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

func bytesEqual(a, b []byte) bool { return string(a) == string(b) }
