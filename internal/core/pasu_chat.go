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
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/pasutasks"
	"github.com/CharitonMedia/togavsu/internal/practice"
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
	m.HandleFunc("DELETE /api/v1/pasu/chat/conversations/{conversation_id}", a.pasuChatConversationTrash)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/restore", a.pasuChatConversationRestore)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/seen", a.pasuChatSeen)
	m.HandleFunc("POST /api/v1/pasu/chat/messages/{message_id}/offers/{offer_id}", a.pasuChatOfferDecide)
	m.HandleFunc("GET /api/v1/pasu/chat/start", a.pasuChatStart)
	m.HandleFunc("GET /api/v1/pasu/chat/defaults", a.pasuChatDefaultsGet)
	m.HandleFunc("PUT /api/v1/pasu/chat/defaults", a.pasuChatDefaultsPut)
	m.HandleFunc("PUT /api/v1/pasu/chat/defaults/firm", a.pasuChatFirmDefaultsPut)
	m.HandleFunc("GET /api/v1/pasu/chat/prompts", a.pasuChatPromptsGet)
	m.HandleFunc("PUT /api/v1/pasu/chat/prompts", a.pasuChatPromptsPut)
	m.HandleFunc("PUT /api/v1/pasu/chat/prompts/firm", a.pasuChatFirmPromptsPut)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/files", a.pasuChatFileAdd)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/messages", a.pasuChatMessageSend)
	m.HandleFunc("GET /api/v1/pasu/chat/models", a.pasuChatModels)
	m.HandleFunc("GET /api/v1/pasu/chat/voice", a.pasuChatVoiceGet)
	m.HandleFunc("POST /api/v1/pasu/chat/voice", a.pasuChatVoiceType)
	m.HandleFunc("GET /api/v1/pasu/chat/oversight", a.pasuChatOversight)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/shares", a.pasuChatShare)
	m.HandleFunc("DELETE /api/v1/pasu/chat/shares/{share_id}", a.pasuChatShareRevoke)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/filing", a.pasuChatFiling)
	m.HandleFunc("GET /api/v1/pasu/chat/conversations/{conversation_id}/task-candidates", a.pasuChatTaskCandidates)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/task-links", a.pasuChatTaskLink)
	m.HandleFunc("GET /api/v1/pasu/chat/messages/{message_id}/stream", a.pasuChatStream)
	m.HandleFunc("POST /api/v1/pasu/chat/messages/{message_id}/cancel", a.pasuChatCancel)
	m.HandleFunc("POST /api/v1/pasu/chat/messages/{message_id}/retry", a.pasuChatRetry)
	m.HandleFunc("GET /api/v1/pasu/chat/making", a.pasuChatMakingStart)
	m.HandleFunc("GET /api/v1/pasu/chat/conversations/{conversation_id}/making", a.pasuChatMakingGet)
	m.HandleFunc("POST /api/v1/pasu/chat/conversations/{conversation_id}/making", a.pasuChatMakingPost)
	m.HandleFunc("GET /api/v1/pasu/chat/messages/{message_id}/media", a.pasuChatMediaGet)
	m.HandleFunc("POST /api/v1/pasu/chat/messages/{message_id}/media/filing", a.pasuChatMediaFile)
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
	rows, err := a.pasuChatRowsForContext(ctx)
	if err != nil {
		return pasuChatRecord{}, 0, err
	}
	rec, kind, err := a.pasuChatLoadRecordFrom(ctx, rows, p, id)
	if err == nil && rec.trashed() {
		return pasuChatRecord{}, 0, domain.NotFound("conversation")
	}
	return rec, kind, err
}

// pasuChatLoadRecordFrom also reads a conversation in the trash: the transcripts filed from it
// keep their audience.
func (a *App) pasuChatLoadRecordFrom(ctx context.Context, rows *pasuChatStore, p domain.Principal, id domain.ID) (pasuChatRecord, pasuChatAccess, error) {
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

// pasuChatFileAccess enforces the conversation's participant and oversight
// rules on Pasu office-library transcripts across every files service path
// (Get, List, Search, Version, OpenVersion, UpdateMetadata, SaveVersion, Trash).
func (a *App) pasuChatFileAccess(ctx context.Context, p domain.Principal, fileID domain.ID, action domain.Action) (bool, error) {
	if pasutasks.RequireStaff(p) != nil {
		return false, nil
	}
	readCtx, rows, err := a.pasuChatReadRows(ctx)
	if err != nil {
		return false, err
	}
	convID, found, err := rows.conversationIDForFile(readCtx, fileID)
	if err != nil {
		return false, err
	}
	if !found {
		// Fail closed if a Pasu library file has no owning conversation mapping.
		return false, nil
	}
	_, kind, err := a.pasuChatLoadRecordFrom(readCtx, rows, p, convID)
	if err != nil {
		var apiErr *domain.APIError
		if errors.As(err, &apiErr) && (apiErr.Code == domain.CodeNotFound || apiErr.Code == domain.CodeForbidden) {
			return false, nil
		}
		return false, err
	}
	if action == domain.ActionRead {
		return true, nil
	}
	return kind == pasuChatOwner, nil
}

// pasuChatEventAllows enforces the conversation audience on activity-feed and
// timeline events for Pasu office-library transcripts. Non-Pasu files pass
// through to the existing file event rules unchanged.
func (a *App) pasuChatEventAllows(ctx context.Context, p domain.Principal, fileID domain.ID) (bool, error) {
	readCtx, rows, err := a.pasuChatReadRows(ctx)
	if err != nil {
		return false, err
	}
	convID, found, err := rows.conversationIDForFile(readCtx, fileID)
	if err != nil {
		return false, err
	}
	if !found {
		return true, nil
	}
	if pasutasks.RequireStaff(p) != nil {
		return false, nil
	}
	_, _, err = a.pasuChatLoadRecordFrom(readCtx, rows, p, convID)
	if err != nil {
		var apiErr *domain.APIError
		if errors.As(err, &apiErr) && (apiErr.Code == domain.CodeNotFound || apiErr.Code == domain.CodeForbidden) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

type pasuChatAttachmentRef struct {
	FileID    domain.ID `json:"file_id"`
	VersionID domain.ID `json:"version_id"`
}

// pasuChatAttachmentView is an attached file as the page shows it.
type pasuChatAttachmentView struct {
	pasuChatAttachmentRef
	Name      string `json:"name,omitempty"`
	MediaType string `json:"media_type,omitempty"`
}

func pasuChatAttachmentViewsOf(refs []pasuChatAttachmentRef) []pasuChatAttachmentView {
	var out []pasuChatAttachmentView
	for _, ref := range refs {
		out = append(out, pasuChatAttachmentView{pasuChatAttachmentRef: ref})
	}
	return out
}

type pasuChatMessageView struct {
	ID                 domain.ID                       `json:"id"`
	Seq                int64                           `json:"seq"`
	Role               string                          `json:"role"`
	Body               string                          `json:"body"`
	State              string                          `json:"state"`
	RetryOf            domain.ID                       `json:"retry_of,omitempty"`
	ConnectionID       string                          `json:"connection_id,omitempty"`
	ConnectionRevision int64                           `json:"connection_revision,omitempty"`
	Model              string                          `json:"model,omitempty"`
	Effort             string                          `json:"effort,omitempty"`
	Provider           string                          `json:"provider,omitempty"`
	Marker             string                          `json:"marker,omitempty"`
	ConnectionName     string                          `json:"connection_name,omitempty"`
	ModelName          string                          `json:"model_name,omitempty"`
	Attachments        []pasuChatAttachmentView        `json:"attachments,omitempty"`
	Offers             []pasuChatOfferView             `json:"offers,omitempty"`
	Steps              []pasuChatStep                  `json:"steps,omitempty"`
	Replaced           bool                            `json:"replaced,omitempty"`
	InputTokens        int                             `json:"input_tokens,omitempty"`
	OutputTokens       int                             `json:"output_tokens,omitempty"`
	ProjectManifest    *pasuProjectContextManifestView `json:"project_manifest,omitempty"`
	Make               *pasuChatMake                   `json:"make,omitempty"`
	Media              *pasuChatMedia                  `json:"media,omitempty"`
	Problem            string                          `json:"problem,omitempty"`
	CreatedAt          string                          `json:"created_at"`
	UpdatedAt          string                          `json:"updated_at"`
}

func pasuChatMessageViewOf(m pasuChatMessageRecord) pasuChatMessageView {
	var manifestView *pasuProjectContextManifestView
	if m.ProjectManifest != nil {
		mv := pasuProjectManifestViewOf(*m.ProjectManifest)
		manifestView = &mv
	}
	return pasuChatMessageView{
		ID: m.ID, Seq: m.Seq, Role: m.Role, Body: m.Body, State: m.State, RetryOf: m.RetryOf,
		ConnectionID: m.ConnectionID, ConnectionRevision: m.ConnectionRevision, Model: m.Model, Effort: m.Effort,
		Provider: m.Provider, Marker: m.Marker, Attachments: pasuChatAttachmentViewsOf(m.Attachments), Offers: pasuChatOfferViewsOf(m.Offers), Steps: m.Steps, ProjectManifest: manifestView,
		Replaced: m.replaced(), InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
		Make: m.Make, Media: m.Media, Problem: m.Problem,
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
	ConnectionName     string `json:"connection_name,omitempty"`
	ModelName          string `json:"model_name,omitempty"`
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
	FolderID    domain.ID `json:"folder_id,omitempty"`
	CreatedAt   string    `json:"created_at"`
}

type pasuChatConversationView struct {
	ID         domain.ID          `json:"id"`
	OwnerID    domain.ID          `json:"owner_id"`
	Title      string             `json:"title"`
	MatterID   string             `json:"matter_id,omitempty"`
	MatterName string             `json:"matter_name,omitempty"`
	ProjectID  domain.ID          `json:"project_id,omitempty"`
	BotID      domain.ID          `json:"bot_id,omitempty"`
	Bot        *pasuChatBotView   `json:"bot,omitempty"`
	Visibility string             `json:"visibility"`
	Count      int                `json:"message_count"`
	TrashedAt  string             `json:"trashed_at,omitempty"`
	Version    int64              `json:"version"`
	CreatedAt  string             `json:"created_at"`
	UpdatedAt  string             `json:"updated_at"`
	Draft      *pasuChatDraftView `json:"draft,omitempty"`
	// Pinned and Folder are the owner's own arrangement, for the owner alone.
	Pinned bool   `json:"pinned,omitempty"`
	Folder string `json:"folder,omitempty"`
	// SystemPrompt and Settings are the chat's own, for its owner alone.
	SystemPrompt string                `json:"system_prompt,omitempty"`
	Settings     *harness.Settings     `json:"settings,omitempty"`
	Messages     []pasuChatMessageView `json:"messages,omitempty"`
	Shares       []pasuChatShareView   `json:"shares,omitempty"`
	Filing       *pasuChatFilingView   `json:"filing,omitempty"`
	TaskLinks    []domain.ID           `json:"task_links,omitempty"`
}

func (a *App) pasuChatVisibleMessages(ctx context.Context, p domain.Principal, records []pasuChatMessageRecord) []pasuChatMessageView {
	messages := pasuChatMessageViewsOf(records)
	type route struct{ connection, model string }
	type label struct{ connection, model string }
	names := map[route]label{}
	for i := range messages {
		m := &messages[i]
		at := route{m.ConnectionID, m.Model}
		name, known := names[at]
		if !known {
			name.connection, name.model = a.aiNames(ctx, m.ConnectionID, m.Model)
			names[at] = name
		}
		m.ConnectionName, m.ModelName = name.connection, name.model
		if records[i].ProjectManifest != nil {
			filtered := a.pasuProjectAuthorizeManifest(ctx, p, nil, *records[i].ProjectManifest)
			messages[i].ProjectManifest = &filtered
		}
		refs := messages[i].Attachments
		messages[i].Attachments = nil
		if a.Files == nil || (p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "files:read")) {
			messages[i].Media = nil
			continue
		}
		for _, ref := range refs {
			f, err := a.Files.Get(ctx, p, ref.FileID)
			if err != nil {
				continue
			}
			if v, err := a.Files.Version(ctx, p, ref.FileID, ref.VersionID); err == nil {
				ref.Name, ref.MediaType = f.Name, v.MediaType
				messages[i].Attachments = append(messages[i].Attachments, ref)
			}
		}
	}
	return messages
}

func (a *App) pasuChatView(ctx context.Context, p domain.Principal, rec pasuChatRecord, kind pasuChatAccess) (pasuChatConversationView, error) {
	view := pasuChatConversationView{
		ID: rec.ID, OwnerID: rec.OwnerID, Title: pasuChatTitle(rec), MatterID: rec.MatterID, MatterName: a.pasuChatMatterName(ctx, rec.MatterID),
		ProjectID: rec.ProjectID, BotID: rec.BotID, Bot: a.pasuChatBotViewOf(ctx, p, rec), Visibility: rec.Visibility, Count: len(rec.Messages), Version: rec.Version,
		CreatedAt: domain.FormatUTC(time.UnixMicro(rec.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(rec.UpdatedAt)),
		Messages: a.pasuChatVisibleMessages(ctx, p, rec.Messages),
	}
	if kind != pasuChatOwner {
		return view, nil
	}
	draft := a.pasuChatDraftViewOf(ctx, p, rec)
	view.Draft = &draft
	view.SystemPrompt, view.Settings = rec.SystemPrompt, &rec.Settings
	view.Pinned, view.Folder = rec.Pinned, rec.Folder
	shares := make([]pasuChatShareView, 0, len(rec.Shares))
	for _, s := range rec.Shares {
		shares = append(shares, pasuChatShareViewOf(s, rec.ID))
	}
	view.Shares = shares
	if a.Files != nil && (p.Source != domain.SourceAPIToken || slices.Contains(p.Scopes, "files:read")) {
		for i := len(rec.Filings) - 1; i >= 0; i-- {
			f := rec.Filings[i]
			if _, err := a.Files.Version(ctx, p, f.FileID, f.VersionID); err != nil {
				continue
			}
			view.Filing = &pasuChatFilingView{FileID: f.FileID, VersionID: f.VersionID, Destination: f.Destination, MatterID: f.MatterID, FolderID: f.FolderID, CreatedAt: domain.FormatUTC(time.UnixMicro(f.CreatedAt))}
			break
		}
	}
	links := make([]domain.ID, 0, len(rec.TaskLinks))
	if a.PasuTasks != nil && pasu.Require(ctx, a.Settings, pasu.KanbanInbox) == nil {
		for _, l := range rec.TaskLinks {
			if _, err := a.PasuTasks.Get(ctx, p, l.TaskID); err == nil {
				links = append(links, l.TaskID)
			}
		}
	}
	view.TaskLinks = links
	return view, nil
}

// pasuChatDraftViewOf is the message being written: its text, and the model it would go to. A
// conversation with no choice of its own gets the one the administrator set.
func (a *App) pasuChatDraftViewOf(ctx context.Context, p domain.Principal, rec pasuChatRecord) pasuChatDraftView {
	pick := a.pasuChatPick(ctx, p, rec)
	rec.DraftConnectionID, rec.DraftConnectionRevision, rec.DraftModel, rec.DraftEffort = pick.ConnectionID, pick.ConnectionRevision, pick.Model, pick.Effort
	draft := pasuChatDraftView{Text: rec.DraftText, ConnectionID: rec.DraftConnectionID, ConnectionRevision: rec.DraftConnectionRevision, Model: rec.DraftModel, Effort: rec.DraftEffort}
	draft.Blocked = a.pasuChatDraftBlocked(ctx, p, rec)
	draft.ConnectionName, draft.ModelName = a.aiNames(ctx, rec.DraftConnectionID, rec.DraftModel)
	return draft
}

// pasuChatDraftBlocked reports whether the saved draft selection no longer
// matches any approved catalog key. The catalog call fails closed: an error
// means blocked, never a silent pass.
func (a *App) pasuChatDraftBlocked(ctx context.Context, p domain.Principal, rec pasuChatRecord) bool {
	if rec.DraftConnectionID == "" || rec.DraftModel == "" {
		return false
	}
	class := inference.General
	if rec.MatterID != "" || a.pasuChatHistoryProtected(ctx, p, rec, int64(none)) {
		class = inference.Protected
	} else if rec.ProjectID != "" {
		if ctxBundle, bErr := a.pasuProjectBuildContext(ctx, p, rec.ProjectID, rec.ProjectSourceIDs); bErr == nil && ctxBundle.class == inference.Protected {
			class = inference.Protected
		}
	}
	if rec.BotID != "" {
		_, noted, err := a.pasuChatBotNotes(ctx, p, rec)
		if err != nil {
			return true
		}
		if noted == inference.Protected {
			class = inference.Protected
		}
	}
	approved, err := a.pasuApprovedModels(ctx, p, inference.Chat, class, pasuChatCatalogAllow)
	if err != nil {
		return true
	}
	// The saved revision, availability, and advertised effort must all still
	// match: a changed, revoked, or unavailable route keeps the draft blocked
	// until the picker is used again. An unset revision (0) never matches,
	// since approvals carry revision >= 1.
	for _, m := range approved {
		if m.ConnectionID == rec.DraftConnectionID && m.Model == rec.DraftModel && m.ConnectionRevision == uint64(rec.DraftConnectionRevision) {
			if m.Availability == inference.ModelUnavailable {
				return true
			}
			if rec.DraftEffort != "" && !slices.Contains(m.Efforts, rec.DraftEffort) {
				return true
			}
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
		if before, err = strconv.ParseInt(raw, 10, 64); err != nil || before < int64(none) {
			writeErr(w, domain.Invalid("before", "expected a numeric cursor"))
			return
		}
	}
	cursorID := domain.ID(q.Get("cursor"))
	matterFilter := q.Get("matter_id")
	find, err := pasuChatSearchOf(q.Get("q"))
	if err != nil {
		writeErr(w, err)
		return
	}
	trash := q.Get("trashed") == "true"
	place, err := pasuChatPlaceOf(q)
	if err != nil {
		writeErr(w, err)
		return
	}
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
	if entries, err = a.pasuChatListed(r.Context(), p, entries, q.Get("bot_id")); err != nil {
		writeErr(w, err)
		return
	}
	var next any
	var nextBefore any
	var last pasuChatIndexEntry
	gate := access.Gate{Policy: a.Practice.Policy}
	matters := map[string]string{}
	out := make([]pasuChatConversationView, 0, len(entries))
	for _, e := range entries {
		if before > int64(none) && !(e.UpdatedAt < before || (e.UpdatedAt == before && e.ID < cursorID)) {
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
		// The trash is its owner's alone.
		if trash != e.trashed() || trash && e.OwnerID != p.UserID {
			continue
		}
		if matterFilter != "" && e.MatterID != matterFilter || !place.holds(e, p.UserID) {
			continue
		}
		if e.MatterID != "" {
			if err := gate.VisibleMatter(r.Context(), p, domain.ID(e.MatterID)); err != nil {
				continue
			}
		}
		matter, known := matters[e.MatterID]
		if !known {
			matter = a.pasuChatMatterName(r.Context(), e.MatterID)
			matters[e.MatterID] = matter
		}
		if e.Title == "" && e.Messages > none || !find.found(e.Title, matter) {
			// Named before titles were kept, or the words may be in what was said.
			rec, ok, err := rows.getConv(r.Context(), e.ID)
			if err != nil {
				writeErr(w, err)
				return
			}
			if !ok {
				continue
			}
			e.Title = pasuChatTitle(rec)
			if !find.found(append(pasuChatBodies(rec), e.Title, matter)...) {
				continue
			}
		}
		if len(out) == size {
			next, nextBefore = last.ID, last.UpdatedAt
			break
		}
		last = e
		view := pasuChatConversationView{
			ID: e.ID, OwnerID: e.OwnerID, Title: e.Title, MatterID: e.MatterID, MatterName: matter, BotID: e.BotID, Visibility: e.Visibility, Count: e.Messages, Version: e.Version,
			CreatedAt: domain.FormatUTC(time.UnixMicro(e.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(e.UpdatedAt)),
		}
		if trash {
			view.TrashedAt = domain.FormatUTC(time.UnixMicro(e.TrashedAt))
		}
		if e.OwnerID == p.UserID {
			view.Pinned, view.Folder = e.Pinned, e.Folder
			view.Draft = &pasuChatDraftView{
				Text: e.DraftText, ConnectionID: e.DraftConnectionID, ConnectionRevision: e.DraftConnectionRevision,
				Model: e.DraftModel, Effort: e.DraftEffort,
			}
		}
		out = append(out, view)
	}
	pasuResult(w, map[string]any{"conversations": out, "folders": pasuChatFolders(entries, p.UserID), "page": map[string]any{"limit": size, "next_cursor": next, "next_before": nextBefore}}, nil)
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
		MatterID     json.RawMessage  `json:"matter_id"`
		BotID        domain.ID        `json:"bot_id"`
		SystemPrompt string           `json:"system_prompt"`
		Settings     harness.Settings `json:"settings"`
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
	if in.SystemPrompt, err = pasuChatCleanPrompt(in.SystemPrompt); err != nil {
		writeErr(w, err)
		return
	}
	if err := checkPasuChatSettings(in.Settings); err != nil {
		writeErr(w, err)
		return
	}
	id, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	at := domain.UnixMicroUTC(a.now())
	rec := pasuChatRecord{ID: id, OwnerID: p.UserID, MatterID: string(matterID), BotID: in.BotID, SystemPrompt: in.SystemPrompt, Settings: in.Settings, Visibility: "private", Version: int64(oneTask), CreatedBy: p.UserID, CreatedAt: at, UpdatedAt: at}
	if rec.BotID != "" {
		if _, _, err := a.pasuChatBot(r.Context(), p, rec, true); err != nil {
			writeErr(w, err)
			return
		}
	}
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
		Version            int64            `json:"version"`
		Title              json.RawMessage  `json:"title"`
		Visibility         json.RawMessage  `json:"visibility"`
		DraftText          json.RawMessage  `json:"draft_text"`
		DraftConnectionID  json.RawMessage  `json:"draft_connection_id"`
		DraftConnectionRev json.RawMessage  `json:"draft_connection_revision"`
		DraftModel         json.RawMessage  `json:"draft_model"`
		DraftEffort        json.RawMessage  `json:"draft_effort"`
		SystemPrompt       string           `json:"system_prompt"`
		Settings           harness.Settings `json:"settings"`
		Pinned             bool             `json:"pinned"`
		Folder             string           `json:"folder"`
	}
	fields, err := decodePasu(r, &in, "title", "visibility", "draft_text", "draft_connection_id", "draft_connection_revision", "draft_model", "draft_effort")
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.SystemPrompt, err = pasuChatCleanPrompt(in.SystemPrompt); err != nil {
		writeErr(w, err)
		return
	}
	if err := checkPasuChatSettings(in.Settings); err != nil {
		writeErr(w, err)
		return
	}
	if in.Folder, err = pasuChatFolderName(in.Folder); err != nil {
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
		title := c.Title
		if len(in.Title) > 0 && !bytesEqual(in.Title, []byte("null")) {
			if json.Unmarshal(in.Title, &title) != nil {
				return nil, domain.Invalid("title", "supply a name")
			}
			title = strings.Join(strings.Fields(title), " ")
			if title == "" || len([]rune(title)) > domain.PasuChatTitleMaxChars {
				return nil, domain.Invalid("title", "supply a shorter name")
			}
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
			if json.Unmarshal(in.DraftConnectionRev, &rev) != nil || rev < int64(oneTask) {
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
		if _, given := fields["system_prompt"]; given {
			c.SystemPrompt = in.SystemPrompt
		}
		if _, given := fields["settings"]; given {
			c.Settings = in.Settings
		}
		if _, given := fields["pinned"]; given {
			c.Pinned = in.Pinned
		}
		if _, given := fields["folder"]; given {
			c.Folder = in.Folder
		}
		c.Title = title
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
		// Tidying up is not new activity: the conversation keeps its place in the list.
		for name := range fields {
			if !slices.Contains(pasuChatQuietFields, name) {
				c.UpdatedAt = domain.UnixMicroUTC(a.now())
			}
		}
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
			ID: rec.ID, OwnerID: rec.OwnerID, MatterID: rec.MatterID, Visibility: rec.Visibility, Count: len(rec.Messages), Version: rec.Version,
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
	query := r.URL.Query()
	matterFilter := query.Get("matter_id")
	cursorID := domain.ID(query.Get("cursor"))
	var before int64
	if raw := query.Get("before"); raw != "" {
		before, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || before < int64(none) {
			writeErr(w, domain.Invalid("before", "expected a numeric cursor"))
			return
		}
	}
	var next any
	var nextBefore any
	var last pasuChatIndexEntry
	gate := access.Gate{Policy: a.Practice.Policy}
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
		if e.Visibility != "shared" || e.trashed() {
			continue
		}
		if matterFilter != "" && e.MatterID != matterFilter {
			continue
		}
		if before > int64(none) && !(e.UpdatedAt < before || (e.UpdatedAt == before && e.ID < cursorID)) {
			continue
		}
		if e.MatterID != "" && gate.VisibleMatter(r.Context(), p, domain.ID(e.MatterID)) != nil {
			continue
		}
		if len(out) == size {
			next, nextBefore = last.ID, last.UpdatedAt
			break
		}
		last = e
		out = append(out, pasuChatOversightView{
			ID: e.ID, OwnerID: e.OwnerID, MatterID: e.MatterID, Visibility: e.Visibility, Messages: e.Messages,
			CreatedAt: domain.FormatUTC(time.UnixMicro(e.CreatedAt)), UpdatedAt: domain.FormatUTC(time.UnixMicro(e.UpdatedAt)),
		})
	}
	pasuResult(w, map[string]any{"conversations": out, "page": map[string]any{"limit": size, "next_cursor": next, "next_before": nextBefore}}, nil)
}

func pasuChatFilingScopes(p domain.Principal) error {
	if p.Source == domain.SourceAPIToken {
		for _, scope := range []string{"pasu_chat:read", "files:write"} {
			if !slices.Contains(p.Scopes, scope) {
				return domain.Forbidden("missing Pasu operation scope: " + scope)
			}
		}
	}
	return nil
}

func pasuChatDestinationID(actual *domain.ID, requested domain.ID) bool {
	if actual == nil {
		return requested.IsZero()
	}
	return *actual == requested
}

func (a *App) pasuChatRequireOpenMatter(ctx context.Context, p domain.Principal, matterID domain.ID) error {
	view, err := a.Practice.GetMatter(ctx, p, matterID)
	if err != nil {
		return domain.NotFound("matter")
	}
	if view.Matter.Archived || view.Matter.Status != practice.StatusOpen {
		return domain.Invalid("matter_id", "this matter is closed or archived and cannot receive a transcript filing")
	}
	return nil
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
	if err := pasuChatFilingScopes(p); err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Destination string          `json:"destination"`
		MatterID    json.RawMessage `json:"matter_id"`
		FolderID    domain.ID       `json:"folder_id"`
	}
	fields, err := decodePasu(r, &in, "matter_id")
	if err != nil {
		writeErr(w, err)
		return
	}
	if in.Destination != "matter" && in.Destination != "office" {
		writeErr(w, domain.Invalid("destination", "choose matter or office"))
		return
	}
	if in.Destination == "office" {
		if _, ok := fields["matter_id"]; ok {
			writeErr(w, domain.Invalid("matter_id", "an office filing takes no matter"))
			return
		}
		if _, ok := fields["folder_id"]; ok {
			writeErr(w, domain.Invalid("folder_id", "an office filing has no matter folder"))
			return
		}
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
	if in.Destination == "matter" && in.FolderID == "" {
		writeErr(w, domain.Invalid("folder_id", "choose a matter folder before filing"))
		return
	}
	if in.FolderID != "" {
		if matterID == "" {
			writeErr(w, domain.Invalid("folder_id", "an office filing has no matter folder"))
			return
		}
		folder, err := a.Files.GetFolder(r.Context(), p, in.FolderID)
		if err != nil || folder.MatterID != matterID {
			writeErr(w, domain.NotFound("folder"))
			return
		}
	}
	if matterID != "" {
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(r.Context(), p, matterID); err != nil {
			writeErr(w, domain.NotFound("matter"))
			return
		}
		if err := a.pasuChatRequireOpenMatter(r.Context(), p, matterID); err != nil {
			writeErr(w, err)
			return
		}
	}
	id := pasuID(r, "conversation_id")
	pasuChatFilingMu.Lock()
	defer pasuChatFilingMu.Unlock()
	var result any
	txCtx, finishFiles := files.AfterCommit(r.Context())
	err = audit.WithTx(txCtx, a.Pool, func(ctx context.Context) error {
		rows, err := a.pasuChatRowsForContext(ctx)
		if err != nil {
			return err
		}
		// Use the same lock order as chat mutations. Both the file rows and
		// the filing identity now commit together, including on server retry.
		if _, _, err := rows.rows.Get(ctx, pasuChatIndexKey); err != nil {
			return err
		}
		rec, kind, err := a.pasuChatLoadRecord(ctx, p, id)
		if err != nil {
			return err
		}
		if kind != pasuChatOwner {
			return domain.Forbidden("only the conversation owner can file it")
		}
		if matterID != "" && rec.MatterID != string(matterID) {
			return domain.Invalid("matter_id", "choose a folder in the conversation's matter")
		}
		if matterID != "" {
			if err := a.pasuChatRequireOpenMatter(ctx, p, matterID); err != nil {
				return err
			}
		}
		transcript := pasuChatTranscript(rec, a.pasuChatVisibleMessages(ctx, p, rec.Messages))
		result, err = a.pasuChatSaveFiling(r.WithContext(ctx), p, rec, in.Destination, matterID, in.FolderID, transcript, pasuChatSHA256(transcript))
		return err
	})
	finishFiles(err)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func (a *App) pasuChatSaveFiling(r *http.Request, p domain.Principal, c pasuChatRecord, destination string, matterID, folderID domain.ID, transcript, sum string) (any, error) {
	rows, err := a.pasuChatRowsForContext(r.Context())
	if err != nil {
		return nil, err
	}
	existing := -oneTask
	for i := len(c.Filings) - 1; i >= 0; i-- {
		f := c.Filings[i]
		if f.Destination == destination && f.MatterID == string(matterID) && f.FolderID == folderID {
			existing = i
			break
		}
	}
	if existing >= none {
		f := c.Filings[existing]
		checkDestination := func(live files.FileView) error {
			if live.TrashedAt != nil || live.SharedWithClient || live.Library != (destination == "office") ||
				!pasuChatDestinationID(live.MatterID, matterID) || !pasuChatDestinationID(live.FolderID, folderID) {
				return domain.NotFound("filing")
			}
			return nil
		}
		// Hold the file row lock across destination/sharing validation,
		// idempotency comparison, and version append inside this transaction so
		// concurrent metadata changes cannot move or share the target file.
		live, err := a.Files.LockFile(r.Context(), p, f.FileID)
		if err != nil {
			return nil, err
		}
		if err := checkDestination(live); err != nil {
			return nil, err
		}
		// Idempotent save: an unchanged transcript adds no version.
		if v, err := a.Files.Version(r.Context(), p, f.FileID, f.VersionID); err == nil && v.SHA256 == sum {
			return map[string]any{"created": false, "filing": pasuChatFilingView{FileID: f.FileID, VersionID: f.VersionID, Destination: destination, MatterID: string(matterID), FolderID: folderID, CreatedAt: v.CreatedAt}}, nil
		}
		v, err := a.Files.SaveVersion(r.Context(), p, f.FileID, strings.NewReader(transcript), int64(len(transcript)),
			files.SaveOptions{How: "module", MediaType: "text/markdown", CheckLocked: checkDestination})
		if err != nil {
			return nil, err
		}
		_, err = rows.mutate(r.Context(), p.UserID, c.ID, func(rec *pasuChatRecord) ([]domain.ID, error) {
			if rec.OwnerID != p.UserID {
				return nil, domain.Forbidden("only the conversation owner can file it")
			}
			for i := range rec.Filings {
				if rec.Filings[i].FileID == f.FileID && rec.Filings[i].Destination == destination && rec.Filings[i].MatterID == string(matterID) && rec.Filings[i].FolderID == folderID {
					rec.Filings[i].VersionID = v.ID
					return nil, nil
				}
			}
			return nil, domain.NotFound("filing")
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"created": true, "filing": pasuChatFilingView{FileID: f.FileID, VersionID: v.ID, Destination: destination, MatterID: string(matterID), FolderID: folderID, CreatedAt: v.CreatedAt}}, nil
	}
	nf := files.NewFile{
		Name:      fmt.Sprintf("pasu-chat-%s.md", string(c.ID)),
		MediaType: "text/markdown",
		Source:    "pasu",
		How:       "module",
	}
	if destination == "matter" {
		nf.MatterID = matterID
		nf.FolderID = folderID
	} else {
		nf.Library = true
	}
	f, err := a.Files.Create(r.Context(), p, nf, strings.NewReader(transcript), int64(len(transcript)))
	if err != nil {
		return nil, err
	}
	if destination == "office" {
		if err := rows.bindFile(r.Context(), p.UserID, f.ID, c.ID); err != nil {
			return nil, err
		}
	}
	at := domain.UnixMicroUTC(a.now())
	_, err = rows.mutate(r.Context(), p.UserID, c.ID, func(rec *pasuChatRecord) ([]domain.ID, error) {
		if rec.OwnerID != p.UserID {
			return nil, domain.Forbidden("only the conversation owner can file it")
		}
		rec.Filings = append(rec.Filings, pasuChatFilingRecord{FileID: f.ID, VersionID: *f.CurrentVersionID, Destination: destination, MatterID: string(matterID), FolderID: folderID, CreatedAt: at})
		return nil, nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"created": true, "filing": pasuChatFilingView{FileID: f.ID, VersionID: *f.CurrentVersionID, Destination: destination, MatterID: string(matterID), FolderID: folderID, CreatedAt: f.CreatedAt}}, nil
}

func pasuChatTranscript(c pasuChatRecord, messages []pasuChatMessageView) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# Pasu conversation %s\n\n", string(c.ID))
	if c.MatterID != "" {
		fmt.Fprintf(&sb, "- Matter: %s\n", c.MatterID)
	}
	fmt.Fprintf(&sb, "- Started: %s\n", domain.FormatUTC(time.UnixMicro(c.CreatedAt)))
	for _, m := range messages {
		fmt.Fprintf(&sb, "\n## %s (%s)\n\n", pasuChatRoleLabel(m.Role), m.CreatedAt)
		if m.Replaced {
			sb.WriteString("_A later version took the place of this message._\n\n")
		}
		if m.State != "complete" {
			fmt.Fprintf(&sb, "_This reply ended as %s._\n\n", m.State)
		}
		if (m.State == "complete" || m.Provider != "" || m.Marker != "") && m.ConnectionID != "" {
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
		for _, s := range m.Steps {
			fmt.Fprintf(&sb, "\n- %s\n", s.words())
		}
		for _, o := range m.Offers {
			fmt.Fprintf(&sb, "\n- %s\n", o.words())
		}
		for _, ref := range m.Attachments {
			fmt.Fprintf(&sb, "\n- attachment: file %s version %s\n", string(ref.FileID), string(ref.VersionID))
		}
		if m.Media != nil {
			fmt.Fprintf(&sb, "\n- %s made by AI: file %s version %s\n", m.Media.Kind, string(m.Media.FileID), string(m.Media.VersionID))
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

type pasuChatTaskCandidate struct {
	ID         domain.ID `json:"id"`
	Title      string    `json:"title"`
	OwnerID    domain.ID `json:"owner_id,omitempty"`
	OwnerName  string    `json:"owner_name"`
	MatterID   string    `json:"matter_id,omitempty"`
	MatterName string    `json:"matter_name"`
}

func (a *App) pasuChatTaskCandidates(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "pasu_tasks:read") {
		writeErr(w, domain.Forbidden("missing Pasu operation scope: pasu_tasks:read"))
		return
	}
	if err := pasu.Require(r.Context(), a.Settings, pasu.KanbanInbox); err != nil {
		writeErr(w, err)
		return
	}
	rec, kind, err := a.pasuChatLoadRecord(r.Context(), p, pasuID(r, "conversation_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != pasuChatOwner {
		writeErr(w, domain.Forbidden("only the conversation owner can search board cards"))
		return
	}
	if a.PasuTasks == nil {
		writeErr(w, domain.NotFound("task"))
		return
	}
	limit, err := a.pasuLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	tasks, next, err := a.PasuTasks.SearchCards(r.Context(), p, r.URL.Query().Get("q"), limit, domain.ID(r.URL.Query().Get("cursor")))
	if err != nil {
		writeErr(w, err)
		return
	}
	names := map[domain.ID]string{}
	if staff, staffErr := a.matterStaff(r.Context()); staffErr == nil {
		for _, member := range staff {
			names[member.ID] = member.Name
		}
	}
	cards := make([]pasuChatTaskCandidate, 0, len(tasks))
	for _, task := range tasks {
		card := pasuChatTaskCandidate{ID: task.ID, Title: task.Title, OwnerName: "Unassigned", MatterName: "General office"}
		owner := task.CreatedBy
		if task.AssigneeID != nil {
			owner = *task.AssigneeID
		}
		card.OwnerID = owner
		if name := names[owner]; name != "" {
			card.OwnerName = name
		} else if task.AssigneeID != nil {
			card.OwnerName = "Firm staff"
		}
		if task.MatterID != nil {
			card.MatterID = string(*task.MatterID)
			card.MatterName = "Linked matter"
			if m, matterErr := a.Practice.GetMatter(r.Context(), p, *task.MatterID); matterErr == nil {
				card.MatterName = m.Matter.Name
			}
		}
		cards = append(cards, card)
	}
	_ = rec
	var nextCursor any
	if next != "" {
		nextCursor = string(next)
	}
	writeJSON(w, http.StatusOK, map[string]any{"cards": cards, "next_cursor": nextCursor})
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
		if a.PasuTasks == nil {
			return nil, domain.NotFound("task")
		}
		if _, err := a.PasuTasks.Get(r.Context(), p, taskID); err != nil {
			return nil, err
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
