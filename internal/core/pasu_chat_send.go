package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// The send side of Pasu chat: the Model·Effort picker projection, message
// admission, the inference run, and cancel/retry. A send records the exact
// approved route it used at admission time; a historical send never changes
// when the connection catalog moves on.

// pasuChatRuns holds the cancel func of every in-flight assistant reply, so
// the cancel route can stop a provider call instead of only marking the row.
var pasuChatRuns sync.Map // assistant message ID (string) -> context.CancelFunc

// pasuChatCatalogAllow admits exactly the chat operation at the classification
// the conversation itself decided. The caller has already passed the staff,
// surface and scope checks; this closure adds the exact-key binding.
func pasuChatCatalogAllow(_ context.Context, k inference.Key, class inference.DataClass) error {
	if k.Operation != inference.Chat || (class != inference.General && class != inference.Protected) {
		return inference.ErrDenied
	}
	return nil
}

// pasuChatEffortAdverts maps a model ID to the effort levels the approved
// metadata advertises for it. Production metadata carries no effort
// advertisement yet, so the map stays empty: only Auto (empty effort) passes.
// A non-empty effort must appear here to pass send validation and to show in
// the picker. PONYTAIL: when #362/#364 metadata carries effort ads, populate
// this from the catalog instead of the seam below. See PONYTAIL-DEBT.md.
var pasuChatEffortAdverts struct {
	sync.RWMutex
	byModel map[string][]string
}

func pasuChatEffortFor(model string) []string {
	pasuChatEffortAdverts.RLock()
	defer pasuChatEffortAdverts.RUnlock()
	// The picker contract publishes an array, so an unadvertised model reports
	// an empty list rather than null.
	out := slices.Clone(pasuChatEffortAdverts.byModel[model])
	if out == nil {
		return []string{}
	}
	return out
}

// pasuChatSetEffortAdverts is the test seam for synthetic effort metadata.
func pasuChatSetEffortAdverts(byModel map[string][]string) {
	pasuChatEffortAdverts.Lock()
	defer pasuChatEffortAdverts.Unlock()
	pasuChatEffortAdverts.byModel = byModel
}

type pasuChatModelOption struct {
	ConnectionID       string   `json:"connection_id"`
	Provider           string   `json:"provider"`
	Model              string   `json:"model"`
	ConnectionRevision int64    `json:"connection_revision"`
	Availability       string   `json:"availability"`
	Efforts            []string `json:"efforts"`
}

// pasuChatModels is the picker projection: the current approved catalog for
// this actor and classification, with provider labels only. Opening the picker
// reads this endpoint — no provider call, no polling, no send-time health
// check, and no base URL, account ID or credential anywhere.
func (a *App) pasuChatModels(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	class := inference.General
	if raw := r.URL.Query().Get("matter_id"); raw != "" {
		matterID := domain.ID(raw)
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(r.Context(), p, matterID); err != nil {
			writeErr(w, domain.NotFound("matter"))
			return
		}
		class = inference.Protected
	}
	approved, err := a.pasuApprovedModels(r.Context(), p, inference.Chat, class, pasuChatCatalogAllow)
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	store, err := a.inferenceStore()
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	registry, err := store.Current(r.Context())
	if err != nil {
		writeErr(w, pasuInferenceErr(err))
		return
	}
	providers := make(map[string]string, len(registry.Connections))
	for _, c := range registry.Connections {
		providers[c.ID] = string(c.Provider)
	}
	out := make([]pasuChatModelOption, 0, len(approved))
	for _, m := range approved {
		out = append(out, pasuChatModelOption{
			ConnectionID:       m.ConnectionID,
			Provider:           providers[m.ConnectionID],
			Model:              m.Model,
			ConnectionRevision: int64(m.ConnectionRevision),
			Availability:       string(m.Availability),
			Efforts:            pasuChatEffortFor(m.Model),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": out})
}

type pasuChatSendInput struct {
	Text               string                 `json:"text"`
	ConnectionID       string                 `json:"connection_id"`
	ConnectionRevision int64                  `json:"connection_revision"`
	Model              string                 `json:"model"`
	Effort             string                 `json:"effort"`
	Attachments        []pasuChatAttachmentRef `json:"attachments"`
}

func pasuChatValidateSend(in pasuChatSendInput) error {
	if len([]rune(in.Text)) > domain.PasuChatTextMaxChars {
		return domain.Invalid("text", "the message is too long")
	}
	if strings.TrimSpace(in.Text) == "" && len(in.Attachments) == 0 {
		return domain.Invalid("text", "supply a message or an attachment")
	}
	if in.ConnectionID == "" || in.Model == "" {
		return domain.Invalid("model", "choose an approved model")
	}
	if in.ConnectionRevision <= 0 {
		return domain.Invalid("connection_revision", "supply the connection revision the picker showed")
	}
	if len(in.Attachments) > domain.PasuChatAttachmentsMax {
		return domain.Invalid("attachments", "too many attachments in one message")
	}
	for _, ref := range in.Attachments {
		if ref.FileID == "" || ref.VersionID == "" {
			return domain.Invalid("attachments", "each attachment needs a file and version ID")
		}
	}
	return nil
}

// pasuChatCheckEffort accepts Auto (empty) always; a named effort must be
// advertised for the exact model.
func pasuChatCheckEffort(model, effort string) error {
	if effort == "" {
		return nil
	}
	if !slices.Contains(pasuChatEffortFor(model), effort) {
		return domain.Conflict("the selected model does not advertise that effort; choose Auto or another model")
	}
	return nil
}

// pasuChatCheckSelection validates the exact selection against the current
// approved projection before anything is persisted. A blocked choice is a
// 409 with the draft untouched and no fallback attempt.
func (a *App) pasuChatCheckSelection(ctx context.Context, p domain.Principal, class inference.DataClass, in pasuChatSendInput) error {
	selected := inference.Key{ConnectionID: in.ConnectionID, ConnectionRevision: uint64(in.ConnectionRevision), Model: in.Model, Operation: inference.Chat}
	approved, err := a.pasuApprovedModels(ctx, p, inference.Chat, class, pasuChatCatalogAllow)
	if err != nil {
		return pasuInferenceErr(err)
	}
	for _, m := range approved {
		if m.Key == selected {
			if m.Availability == inference.ModelUnavailable {
				return domain.Conflict("the selected model is reported unavailable; choose another model")
			}
			return nil
		}
	}
	return domain.Conflict("the selected model is no longer approved at that revision; open the picker and choose a current model")
}

// pasuChatValidateAttachments checks every reference under the actor's own
// access before the message is persisted: a reference can never drag content
// into a conversation the actor could not otherwise read.
func (a *App) pasuChatValidateAttachments(ctx context.Context, p domain.Principal, conv pasuChatConversation, refs []pasuChatAttachmentRef) error {
	for _, ref := range refs {
		if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, "files:read") {
			return domain.NotFound("version")
		}
		f, err := a.Files.Get(ctx, p, ref.FileID)
		if err != nil {
			return err
		}
		if f.TrashedAt != nil {
			return domain.NotFound("version")
		}
		if conv.MatterID != "" && (f.MatterID == nil || string(*f.MatterID) != conv.MatterID) {
			return domain.NotFound("version")
		}
		v, err := a.Files.Version(ctx, p, ref.FileID, ref.VersionID)
		if err != nil {
			return err
		}
		if v.Quarantined {
			return domain.NotFound("version")
		}
		if !strings.HasPrefix(v.MediaType, "image/") {
			// PONYTAIL: the wire carries more part kinds, but sending non-image
			// content to a chat model is refused here rather than silently
			// dropped. Extend deliberately if the product needs it.
			return domain.Invalid("attachments", "only image attachments can be sent to the model")
		}
	}
	return nil
}

func (a *App) pasuChatMessageSend(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in pasuChatSendInput
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if err := pasuChatValidateSend(in); err != nil {
		writeErr(w, err)
		return
	}
	id := pasuID(r, "conversation_id")
	c, kind, err := a.pasuChatConversationLoad(r.Context(), audit.Conn(r.Context(), a.Pool), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != pasuChatOwner {
		// Shared readers and oversight are read-only.
		writeErr(w, domain.Forbidden("only the conversation owner can post"))
		return
	}
	if err := a.pasuChatValidateAttachments(r.Context(), p, c, in.Attachments); err != nil {
		writeErr(w, err)
		return
	}
	class := inference.General
	if c.MatterID != "" {
		class = inference.Protected
	}
	if err := a.pasuChatCheckSelection(r.Context(), p, class, in); err != nil {
		writeErr(w, err)
		return
	}
	if err := pasuChatCheckEffort(in.Model, in.Effort); err != nil {
		writeErr(w, err)
		return
	}
	selected := inference.Key{ConnectionID: in.ConnectionID, ConnectionRevision: uint64(in.ConnectionRevision), Model: in.Model, Operation: inference.Chat}
	userID, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	assistantID, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	attachmentIDs := make([]domain.ID, len(in.Attachments))
	for i := range attachmentIDs {
		if attachmentIDs[i], err = domain.NewID(); err != nil {
			writeErr(w, err)
			return
		}
	}
	var userSeq int64
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		q := audit.Conn(ctx, a.Pool)
		var ownerID domain.ID
		if err := q.QueryRowContext(ctx, `SELECT owner_id FROM pasu_chat_conversations WHERE id=$1 FOR UPDATE`, string(id)).Scan(&ownerID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.NotFound("conversation")
			}
			return err
		}
		if ownerID != p.UserID {
			return domain.Forbidden("only the conversation owner can post")
		}
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(max(seq),0) FROM pasu_chat_messages WHERE conversation_id=$1`, string(id)).Scan(&userSeq); err != nil {
			return err
		}
		at := domain.UnixMicroUTC(a.now())
		if _, err := q.ExecContext(ctx, `
INSERT INTO pasu_chat_messages (id, conversation_id, seq, role, body, state, connection_id, connection_revision, model, effort, created_by, created_at, updated_at)
VALUES ($1, $2, $3, 'user', $4, 'complete', $5, $6, $7, $8, $9, $10, $10)`,
			string(userID), string(id), userSeq+1, in.Text, in.ConnectionID, int64(in.ConnectionRevision), in.Model, in.Effort, string(p.UserID), at); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `
INSERT INTO pasu_chat_messages (id, conversation_id, seq, role, body, state, connection_id, connection_revision, model, effort, created_by, created_at, updated_at)
VALUES ($1, $2, $3, 'assistant', '', 'pending', $4, $5, $6, $7, $8, $9, $9)`,
			string(assistantID), string(id), userSeq+2, in.ConnectionID, int64(in.ConnectionRevision), in.Model, in.Effort, string(p.UserID), at); err != nil {
			return err
		}
		for i, ref := range in.Attachments {
			if _, err := q.ExecContext(ctx, `
INSERT INTO pasu_chat_attachments (id, message_id, file_id, version_id, created_by, created_at, updated_at)
VALUES ($1, $2, $3, $4, $5, $6, $6) ON CONFLICT (message_id, file_id, version_id) DO NOTHING`,
				string(attachmentIDs[i]), string(userID), string(ref.FileID), string(ref.VersionID), string(p.UserID), at); err != nil {
				return err
			}
		}
		_, err := q.ExecContext(ctx, `UPDATE pasu_chat_conversations SET updated_at=$2 WHERE id=$1`, string(id), at)
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	history, err := a.pasuChatHistory(r.Context(), id, userSeq)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.startPasuChatRun(r.Context(), p, selected, class, assistantID, in.Text, history, in.Attachments)
	at := domain.UnixMicroUTC(a.now())
	writeJSON(w, http.StatusCreated, map[string]any{
		"user": pasuChatMessageView{
			ID: userID, Seq: userSeq + 1, Role: "user", Body: in.Text, State: "complete",
			ConnectionID: in.ConnectionID, ConnectionRevision: in.ConnectionRevision, Model: in.Model, Effort: in.Effort,
			Attachments: in.Attachments, CreatedAt: domain.FormatUTC(time.UnixMicro(at)), UpdatedAt: domain.FormatUTC(time.UnixMicro(at)),
		},
		"assistant": pasuChatMessageView{
			ID: assistantID, Seq: userSeq + 2, Role: "assistant", State: "pending",
			ConnectionID: in.ConnectionID, ConnectionRevision: in.ConnectionRevision, Model: in.Model, Effort: in.Effort,
			CreatedAt: domain.FormatUTC(time.UnixMicro(at)), UpdatedAt: domain.FormatUTC(time.UnixMicro(at)),
		},
	})
}

// pasuChatHistory returns the complete messages before beforeSeq, oldest first.
func (a *App) pasuChatHistory(ctx context.Context, conversationID domain.ID, beforeSeq int64) ([]pasuChatMessageView, error) {
	messages, err := audit.QueryRows(ctx, audit.Conn(ctx, a.Pool), func(row audit.RowScanner) (pasuChatMessageView, error) {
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
	}, `SELECT `+pasuChatMessageColumns+` FROM pasu_chat_messages m
WHERE m.conversation_id=$1 AND m.seq<$2 AND m.state='complete' ORDER BY m.seq`,
		string(conversationID), beforeSeq)
	if err != nil {
		return nil, err
	}
	return messages, nil
}

func (a *App) pasuChatCancel(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	msgID := pasuID(r, "message_id")
	var convID domain.ID
	var state string
	var ownerID domain.ID
	err = audit.Conn(r.Context(), a.Pool).QueryRowContext(r.Context(), `
SELECT m.conversation_id, m.state, c.owner_id FROM pasu_chat_messages m
JOIN pasu_chat_conversations c ON c.id=m.conversation_id WHERE m.id=$1`, string(msgID)).Scan(&convID, &state, &ownerID)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, domain.NotFound("message"))
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if ownerID != p.UserID {
		writeErr(w, domain.Forbidden("only the conversation owner can cancel a reply"))
		return
	}
	if state != "pending" {
		writeErr(w, domain.Conflict("only a pending reply can be cancelled"))
		return
	}
	res, err := audit.Conn(r.Context(), a.Pool).ExecContext(r.Context(), `
UPDATE pasu_chat_messages SET state='cancelled', updated_at=$2 WHERE id=$1 AND state='pending'`,
		string(msgID), domain.UnixMicroUTC(a.now()))
	if err != nil {
		writeErr(w, err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// The run settled between the read and the update: it finished first.
		writeErr(w, domain.Conflict("the reply finished before the cancel landed"))
		return
	}
	if fn, ok := pasuChatRuns.Load(string(msgID)); ok {
		fn.(context.CancelFunc)()
	}
	view, err := a.pasuChatMessageLoad(r.Context(), audit.Conn(r.Context(), a.Pool), msgID)
	if err != nil {
		writeErr(w, err)
		return
	}
	pasuResult(w, view, nil)
}

func (a *App) pasuChatRetry(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	msgID := pasuID(r, "message_id")
	var msg struct {
		ConvID             domain.ID
		Seq                int64
		Role               string
		State              string
		ConnectionID       string
		ConnectionRevision int64
		Model              string
		Effort             string
		OwnerID            domain.ID
	}
	err = audit.Conn(r.Context(), a.Pool).QueryRowContext(r.Context(), `
SELECT m.conversation_id, m.seq, m.role, m.state, COALESCE(m.connection_id,''), COALESCE(m.connection_revision,0),
	COALESCE(m.model,''), COALESCE(m.effort,''), c.owner_id
FROM pasu_chat_messages m JOIN pasu_chat_conversations c ON c.id=m.conversation_id WHERE m.id=$1`,
		string(msgID)).Scan(&msg.ConvID, &msg.Seq, &msg.Role, &msg.State, &msg.ConnectionID,
		&msg.ConnectionRevision, &msg.Model, &msg.Effort, &msg.OwnerID)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, domain.NotFound("message"))
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if msg.OwnerID != p.UserID {
		writeErr(w, domain.Forbidden("only the conversation owner can retry a reply"))
		return
	}
	if msg.Role != "assistant" {
		writeErr(w, domain.Invalid("message_id", "retry a reply, not a question"))
		return
	}
	if msg.State != "failed" && msg.State != "cancelled" {
		writeErr(w, domain.Conflict("only a failed or cancelled reply can be retried"))
		return
	}
	c, _, err := a.pasuChatConversationLoad(r.Context(), audit.Conn(r.Context(), a.Pool), p, msg.ConvID)
	if err != nil {
		writeErr(w, err)
		return
	}
	// A retry re-runs the recorded selection exactly. A stale revision is a
	// conflict, never a silent re-route.
	in := pasuChatSendInput{ConnectionID: msg.ConnectionID, ConnectionRevision: msg.ConnectionRevision, Model: msg.Model, Effort: msg.Effort}
	if in.ConnectionID == "" || in.Model == "" || in.ConnectionRevision <= 0 {
		writeErr(w, domain.Conflict("the recorded reply has no usable route; send a new message"))
		return
	}
	class := inference.General
	if c.MatterID != "" {
		class = inference.Protected
	}
	if err := a.pasuChatCheckSelection(r.Context(), p, class, in); err != nil {
		writeErr(w, err)
		return
	}
	if err := pasuChatCheckEffort(in.Model, in.Effort); err != nil {
		writeErr(w, err)
		return
	}
	// The preceding user message carries the text and attachments being re-run.
	var userText string
	var userSeq int64
	err = audit.Conn(r.Context(), a.Pool).QueryRowContext(r.Context(), `
SELECT seq, body FROM pasu_chat_messages WHERE conversation_id=$1 AND seq<$2 AND role='user' ORDER BY seq DESC LIMIT 1`,
		string(msg.ConvID), msg.Seq).Scan(&userSeq, &userText)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeErr(w, err)
		return
	}
	var refs []pasuChatAttachmentRef
	if userSeq > 0 {
		refs, err = a.pasuChatMessageAttachments(r.Context(), audit.Conn(r.Context(), a.Pool),
			`SELECT m.id FROM pasu_chat_messages m WHERE m.conversation_id=$1 AND m.seq=$2 AND m.role='user'`, msg.ConvID, userSeq)
		if err != nil {
			writeErr(w, err)
			return
		}
		if err := a.pasuChatValidateAttachments(r.Context(), p, c, refs); err != nil {
			writeErr(w, err)
			return
		}
	}
	selected := inference.Key{ConnectionID: in.ConnectionID, ConnectionRevision: uint64(in.ConnectionRevision), Model: in.Model, Operation: inference.Chat}
	assistantID, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	var newSeq int64
	err = audit.WithTx(r.Context(), a.Pool, func(ctx context.Context) error {
		q := audit.Conn(ctx, a.Pool)
		var ownerID domain.ID
		if err := q.QueryRowContext(ctx, `SELECT owner_id FROM pasu_chat_conversations WHERE id=$1 FOR UPDATE`, string(msg.ConvID)).Scan(&ownerID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return domain.NotFound("conversation")
			}
			return err
		}
		if ownerID != p.UserID {
			return domain.Forbidden("only the conversation owner can retry a reply")
		}
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(max(seq),0) FROM pasu_chat_messages WHERE conversation_id=$1`, string(msg.ConvID)).Scan(&newSeq); err != nil {
			return err
		}
		at := domain.UnixMicroUTC(a.now())
		_, err := q.ExecContext(ctx, `
INSERT INTO pasu_chat_messages (id, conversation_id, seq, role, body, state, retry_of, connection_id, connection_revision, model, effort, created_by, created_at, updated_at)
VALUES ($1, $2, $3, 'assistant', '', 'pending', $4, $5, $6, $7, $8, $9, $10, $10)`,
			string(assistantID), string(msg.ConvID), newSeq+1, string(msgID), in.ConnectionID, int64(in.ConnectionRevision), in.Model, in.Effort, string(p.UserID), at)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, `UPDATE pasu_chat_conversations SET updated_at=$2 WHERE id=$1`, string(msg.ConvID), at)
		return err
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	history, err := a.pasuChatHistory(r.Context(), msg.ConvID, msg.Seq)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.startPasuChatRun(r.Context(), p, selected, class, assistantID, "", history, refs)
	at := domain.UnixMicroUTC(a.now())
	writeJSON(w, http.StatusCreated, pasuChatMessageView{
		ID: assistantID, Seq: newSeq + 1, Role: "assistant", State: "pending", RetryOf: msgID,
		ConnectionID: in.ConnectionID, ConnectionRevision: in.ConnectionRevision, Model: in.Model, Effort: in.Effort,
		CreatedAt: domain.FormatUTC(time.UnixMicro(at)), UpdatedAt: domain.FormatUTC(time.UnixMicro(at)),
	})
}

// startPasuChatRun runs the inference outside any request transaction and
// settles the assistant row on a detached context, so a cancelled run still
// records its outcome. The final update is guarded on state='pending': the
// cancel route and the run cannot overwrite each other.
func (a *App) startPasuChatRun(ctx context.Context, p domain.Principal, selected inference.Key, class inference.DataClass, assistantID domain.ID, text string, history []pasuChatMessageView, refs []pasuChatAttachmentRef) {
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	pasuChatRuns.Store(string(assistantID), cancel)
	go func() {
		defer func() {
			pasuChatRuns.Delete(string(assistantID))
			cancel()
		}()
		var resp doctender.Response
		var attempts []inference.Attempt
		err := error(nil)
		prompt, promptErr := a.pasuChatPrompt(runCtx, p, history, text, refs)
		if promptErr != nil {
			err = promptErr
		} else {
			resp, attempts, err = a.callPasuInference(runCtx, p, inference.Request{Primary: selected, Class: class}, prompt,
				func(_ context.Context, k inference.Key, c inference.DataClass) error {
					if k != selected || c != class {
						return inference.ErrDenied
					}
					return nil
				})
		}
		state, body := "failed", ""
		switch {
		case err == nil:
			state, body = "complete", resp.Text
		case errors.Is(err, context.Canceled):
			state = "cancelled"
		}
		provider, marker := "", ""
		if len(attempts) > 0 {
			receipt := attempts[len(attempts)-1].Receipt
			provider, marker = string(receipt.Provider), string(receipt.Marker)
		}
		fin, stop := context.WithTimeout(context.WithoutCancel(runCtx), domain.PasuInferenceAuditGrace)
		defer stop()
		_, _ = audit.Conn(fin, a.Pool).ExecContext(fin, `
UPDATE pasu_chat_messages SET state=$2, body=$3, provider=$4, marker=$5, updated_at=$6
WHERE id=$1 AND state='pending'`,
			string(assistantID), state, body, provider, marker, domain.UnixMicroUTC(a.now()))
	}()
}

const pasuChatSystemPrompt = "You are the firm's Pasu assistant. Answer the user, using the conversation history when it is present. Be concise, and say so when you cannot help."

func (a *App) pasuChatPrompt(ctx context.Context, p domain.Principal, history []pasuChatMessageView, text string, refs []pasuChatAttachmentRef) (doctender.Request, error) {
	var parts []doctender.Part
	// The most recent messages fit the budget; the oldest drop first.
	lines := make([]string, 0, len(history))
	used := 0
	for i := len(history) - 1; i >= 0; i-- {
		line := pasuChatRoleLabel(history[i].Role) + ": " + history[i].Body
		if used+len([]rune(line)) > domain.PasuChatContextMaxChars || len(lines) >= domain.PasuChatHistoryMessages {
			break
		}
		used += len([]rune(line))
		lines = append(lines, line)
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	if len(lines) > 0 {
		parts = append(parts, doctender.Part{Text: strings.Join(lines, "\n")})
	}
	if text != "" {
		parts = append(parts, doctender.Part{Text: text})
	}
	for _, ref := range refs {
		// The actor's access was verified at admission; the bytes are read by
		// the system processor, the same pattern Doc Tender uses.
		dl, err := a.Files.OpenForProcessing(ctx, systemPrincipal(), ref.FileID, ref.VersionID)
		if err != nil {
			return doctender.Request{}, err
		}
		data, readErr := io.ReadAll(dl.Body)
		closeErr := dl.Body.Close()
		if readErr != nil {
			return doctender.Request{}, readErr
		}
		if closeErr != nil {
			return doctender.Request{}, closeErr
		}
		parts = append(parts, doctender.Part{MediaType: dl.MediaType, Name: dl.Name, Data: data})
	}
	return doctender.Request{Task: "pasu_chat", System: pasuChatSystemPrompt, Parts: parts}, nil
}

func (a *App) pasuChatMessageLoad(ctx context.Context, q audit.Querier, id domain.ID) (pasuChatMessageView, error) {
	var v pasuChatMessageView
	var createdAt, updatedAt int64
	err := q.QueryRowContext(ctx, `SELECT `+pasuChatMessageColumns+` FROM pasu_chat_messages m WHERE m.id=$1`, string(id)).Scan(
		&v.ID, &v.Seq, &v.Role, &v.Body, &v.State, &v.RetryOf,
		&v.ConnectionID, &v.ConnectionRevision, &v.Model, &v.Effort,
		&v.Provider, &v.Marker, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return v, domain.NotFound("message")
	}
	if err != nil {
		return v, err
	}
	v.CreatedAt = domain.FormatUTC(time.UnixMicro(createdAt))
	v.UpdatedAt = domain.FormatUTC(time.UnixMicro(updatedAt))
	refs, err := a.pasuChatMessageAttachments(ctx, q, `SELECT id FROM pasu_chat_messages WHERE id=$1`, id)
	if err != nil {
		return v, err
	}
	v.Attachments = refs
	return v, nil
}

// pasuChatMessageAttachments reads the attachment rows for the messages a
// query returns; query must select message ids as its first column.
func (a *App) pasuChatMessageAttachments(ctx context.Context, q audit.Querier, query string, args ...any) ([]pasuChatAttachmentRef, error) {
	rows, err := audit.QueryRows(ctx, q, func(row audit.RowScanner) (pasuChatAttachmentRef, error) {
		var ref pasuChatAttachmentRef
		return ref, row.Scan(&ref.FileID, &ref.VersionID)
	}, `SELECT at.file_id, at.version_id FROM pasu_chat_attachments at
JOIN (`+query+`) msg ON msg.id=at.message_id ORDER BY at.id`, args...)
	return rows, err
}

func pasuChatSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}