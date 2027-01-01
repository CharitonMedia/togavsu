package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// The send side of Pasu chat: the Model·Effort picker projection, message
// admission, the inference run, and cancel/retry. A send records the exact
// approved route it used at admission time; a historical send never changes
// when the connection catalog moves on. Messages live inside the sealed
// conversation record; one small sealed row per message maps the message id
// to its conversation so cancel and retry find it without a scan.

// pasuChatRuns holds the cancel func of every in-flight assistant reply, so
// the cancel route can stop a provider call instead of only marking the row.
var pasuChatRuns sync.Map // assistant message ID (string) -> context.CancelFunc

func cancelPasuChatRuns() {
	pasuChatRuns.Range(func(_, v any) bool {
		if fn, ok := v.(context.CancelFunc); ok {
			fn()
		}
		return true
	})
}

func (a *App) onSettingChanged(ctx context.Context, key string) {
	if key == string(pasu.Chat) && pasu.Require(ctx, a.Settings, pasu.Chat) != nil {
		cancelPasuChatRuns()
	}
}

// pasuChatCatalogAllow admits exactly the chat operation at the classification
// the conversation itself decided. The caller has already passed the staff,
// surface and scope checks; this closure adds the exact-key binding.
func pasuChatCatalogAllow(_ context.Context, k inference.Key, class inference.DataClass) error {
	if k.Operation != inference.Chat || (class != inference.General && class != inference.Protected) {
		return inference.ErrDenied
	}
	return nil
}

// pasuChatPlace reads from an address which chat the page shows, open or new, and whether
// what is said there counts as a client's.
func (a *App) pasuChatPlace(ctx context.Context, p domain.Principal, q url.Values) (pasuChatRecord, inference.DataClass, error) {
	class, rec := inference.General, pasuChatRecord{OwnerID: p.UserID, BotID: domain.ID(q.Get("bot_id"))}
	if raw := q.Get("conversation_id"); raw != "" {
		convID, err := domain.ParseID(raw)
		if err != nil {
			return rec, "", domain.NotFound("conversation")
		}
		if rec, _, err = a.pasuChatLoadRecord(ctx, p, convID); err != nil {
			return rec, "", err
		}
		if class, err = a.pasuChatEffectiveClass(ctx, p, rec, int64(none)); err != nil {
			return rec, "", err
		}
	}
	if raw := q.Get("matter_id"); raw != "" {
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(ctx, p, domain.ID(raw)); err != nil {
			return rec, "", domain.NotFound("matter")
		}
		class = inference.Protected
	}
	if rec.BotID != "" && rec.ID == "" {
		_, noted, err := a.pasuChatBotNotes(ctx, p, rec)
		if err != nil {
			return rec, "", err
		}
		if noted == inference.Protected {
			class = inference.Protected
		}
	}
	if q.Get("files") == "true" {
		class = inference.Protected
	}
	return rec, class, nil
}

// pasuChatModels is the picker projection: the current approved catalog for
// this actor and classification, with provider labels only: no send-time health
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
	size, err := a.pickerLimit(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	cursor := r.URL.Query().Get("cursor")
	if cursor != "" {
		if len(cursor) > domain.PasuChatCursorMaxBytes {
			writeErr(w, domain.Invalid("cursor", "invalid model cursor"))
			return
		}
		if _, err := base64.RawURLEncoding.DecodeString(cursor); err != nil {
			writeErr(w, domain.Invalid("cursor", "invalid model cursor"))
			return
		}
	}
	tuned, class, err := a.pasuChatPlace(r.Context(), p, r.URL.Query())
	if err != nil {
		writeErr(w, err)
		return
	}
	last := tuned.DraftConnectionID
	for _, m := range tuned.Messages {
		last = cmp.Or(m.ConnectionID, last)
	}
	job := aiJobChat
	if tuned.BotID != "" {
		job = aiJobAssistant
	}
	if cursor == "" {
		if last == "" {
			if registry, err := a.pickerRegistry(r.Context()); err == nil {
				last = registry.Jobs[job].ConnectionID
			}
		}
		if system, _, err := a.pasuChatTuning(r.Context(), tuned); err == nil {
			a.warmPasuChat(r.Context(), last, system)
		}
	}
	a.writePickerModels(w, r, p, pickerAsk{operation: inference.Chat, class: class, job: job, cursor: cursor, size: size, allow: pasuChatCatalogAllow})
}

type pasuChatSendInput struct {
	Text               string                  `json:"text"`
	ConnectionID       string                  `json:"connection_id"`
	ConnectionRevision int64                   `json:"connection_revision"`
	Model              string                  `json:"model"`
	Effort             string                  `json:"effort"`
	Attachments        []pasuChatAttachmentRef `json:"attachments"`
	// Replaces is the caller's own earlier message that this one is an edit of.
	Replaces domain.ID `json:"replaces"`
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
	if in.ConnectionRevision <= int64(none) {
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

// pasuChatCheckSelection validates the exact selection — connection, revision,
// model, availability, and advertised effort — against the current approved
// projection before anything is persisted. A blocked choice is a 409 with the
// draft untouched and no fallback attempt.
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
			if in.Effort != "" && !slices.Contains(m.Efforts, in.Effort) {
				return domain.Conflict("the selected model does not advertise that effort; choose an advertised effort or another model")
			}
			return nil
		}
	}
	if class == inference.Protected {
		open, err := a.pasuApprovedModels(ctx, p, inference.Chat, inference.General, pasuChatCatalogAllow)
		if err != nil {
			return pasuInferenceErr(err)
		}
		if slices.ContainsFunc(open, func(m pasuApprovedModel) bool { return m.Key == selected }) {
			return domain.Conflict("this model isn't allowed to read client files, and every file and matter counts as one; choose another model")
		}
	}
	return domain.Conflict("the selected model is no longer approved at that revision; open the picker and choose a current model")
}

// pasuChatValidateAttachments checks every reference under the actor's own
// access before the message is persisted: a reference can never drag content
// into a conversation the actor could not otherwise read.
func (a *App) pasuChatValidateAttachments(ctx context.Context, p domain.Principal, conv pasuChatRecord, refs []pasuChatAttachmentRef) error {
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
		// The match is bidirectional: a matter-bound file must never enter a
		// personal conversation, and a personal file must never enter a
		// matter-bound one. Only an exact matter relationship is accepted.
		fileMatter := ""
		if f.MatterID != nil {
			fileMatter = string(*f.MatterID)
		}
		if fileMatter != conv.MatterID {
			return domain.NotFound("version")
		}
		v, err := a.Files.Version(ctx, p, ref.FileID, ref.VersionID)
		if err != nil {
			return err
		}
		if v.Quarantined {
			return domain.NotFound("version")
		}
		if !pasuChatReadable(f.Name, v.MediaType) {
			return domain.Invalid("attachments", f.Name+" can't be read in chat. Attach a picture, a PDF, a Word file, a spreadsheet or text")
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
	rec, kind, err := a.pasuChatLoadRecord(r.Context(), p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != pasuChatOwner {
		// Shared readers and oversight are read-only.
		writeErr(w, domain.Forbidden("only the conversation owner can post"))
		return
	}
	if rec.BotID != "" {
		if _, _, err := a.pasuChatBot(r.Context(), p, rec, true); err != nil {
			writeErr(w, err)
			return
		}
	}
	if err := a.pasuChatValidateAttachments(r.Context(), p, rec, in.Attachments); err != nil {
		writeErr(w, err)
		return
	}
	// A document that has no words to read is refused before the message is stored.
	if _, err := a.pasuChatAttachmentParts(r.Context(), p, in.Attachments, len(in.Attachments)); err != nil {
		writeErr(w, err)
		return
	}
	class, err := a.pasuChatEffectiveClass(r.Context(), p, rec, int64(none))
	if err != nil {
		writeErr(w, err)
		return
	}
	if len(in.Attachments) > none {
		class = inference.Protected // a file counts as a client's, whatever the conversation is about
	}
	if err := a.pasuChatCheckSelection(r.Context(), p, class, in); err != nil {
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
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	micros := domain.UnixMicroUTC(a.now())
	var lastSeq int64
	saved, err := rows.mutate(r.Context(), p.UserID, id, func(c *pasuChatRecord) ([]domain.ID, error) {
		if c.OwnerID != p.UserID {
			return nil, domain.Forbidden("only the conversation owner can post")
		}
		if in.Replaces != "" {
			if err := c.replaceFrom(in.Replaces, "user", micros); err != nil {
				return nil, err
			}
		}
		for i := range c.Messages {
			if c.Messages[i].Seq > lastSeq {
				lastSeq = c.Messages[i].Seq
			}
		}
		c.Messages = append(c.Messages,
			pasuChatMessageRecord{ID: userID, Seq: lastSeq + 1, Role: "user", Body: in.Text, State: "complete",
				ConnectionID: in.ConnectionID, ConnectionRevision: int64(in.ConnectionRevision), Model: in.Model, Effort: in.Effort,
				Attachments: in.Attachments, DataClass: string(class), CreatedAt: micros, UpdatedAt: micros},
			pasuChatMessageRecord{ID: assistantID, Seq: lastSeq + 2, Role: "assistant", State: "pending",
				ConnectionID: in.ConnectionID, ConnectionRevision: int64(in.ConnectionRevision), Model: in.Model, Effort: in.Effort,
				DataClass: string(class), CreatedAt: micros, UpdatedAt: micros})
		if class == inference.Protected {
			c.EverProtected = true
		}
		c.UpdatedAt = micros
		return []domain.ID{userID, assistantID}, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	userSeq := lastSeq + 1
	// The exclusive boundary is lastSeq+1: history must include every complete
	// message up to and including the immediately preceding one. The current
	// user text travels separately into startPasuChatRun, so only the pending
	// assistant placeholder is omitted (by its state).
	history := pasuChatHistory(*saved, lastSeq+1)
	refs := a.pasuChatWithEarlierFiles(r.Context(), p, *saved, userSeq, in.Attachments)
	a.startPasuChatRun(r.Context(), p, id, selected, in.Effort, class, assistantID, in.Text, history, refs)
	writeJSON(w, http.StatusCreated, map[string]any{
		"user": pasuChatMessageView{
			ID: userID, Seq: userSeq, Role: "user", Body: in.Text, State: "complete",
			ConnectionID: in.ConnectionID, ConnectionRevision: in.ConnectionRevision, Model: in.Model, Effort: in.Effort,
			Attachments: pasuChatAttachmentViewsOf(in.Attachments), CreatedAt: domain.FormatUTC(time.UnixMicro(micros)), UpdatedAt: domain.FormatUTC(time.UnixMicro(micros)),
		},
		"assistant": pasuChatMessageView{
			ID: assistantID, Seq: userSeq + 1, Role: "assistant", State: "pending",
			ConnectionID: in.ConnectionID, ConnectionRevision: in.ConnectionRevision, Model: in.Model, Effort: in.Effort,
			CreatedAt: domain.FormatUTC(time.UnixMicro(micros)), UpdatedAt: domain.FormatUTC(time.UnixMicro(micros)),
		},
	})
}

// pasuChatHistory returns the complete messages before beforeSeq, oldest first, without those
// that an edit or a new answer replaced.
func pasuChatHistory(rec pasuChatRecord, beforeSeq int64) []pasuChatMessageView {
	out := make([]pasuChatMessageView, 0, len(rec.Messages))
	for _, m := range rec.Messages {
		if m.Seq >= beforeSeq || m.State != "complete" || m.replaced() {
			continue
		}
		v := pasuChatMessageViewOf(m)
		for _, s := range v.Steps {
			v.Body += "\n\n[" + s.words() + "]"
		}
		for _, o := range v.Offers {
			v.Body += "\n\n[" + o.words() + "]" // so that a bot knows what became of its offers
		}
		out = append(out, v)
	}
	return out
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
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	convID, found, err := rows.conversationIDFor(r.Context(), msgID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		writeErr(w, domain.NotFound("message"))
		return
	}
	rec, found, err := rows.getConv(r.Context(), convID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		writeErr(w, domain.NotFound("message"))
		return
	}
	if rec.OwnerID != p.UserID {
		writeErr(w, domain.Forbidden("only the conversation owner can cancel a reply"))
		return
	}
	var state string
	for _, m := range rec.Messages {
		if m.ID == msgID {
			state = m.State
			break
		}
	}
	if state != "pending" {
		writeErr(w, domain.Conflict("only a pending reply can be cancelled"))
		return
	}
	saved, err := rows.mutate(r.Context(), p.UserID, convID, func(c *pasuChatRecord) ([]domain.ID, error) {
		for i := range c.Messages {
			if c.Messages[i].ID == msgID {
				if c.Messages[i].State != "pending" {
					// The run settled between the read and the lock: it finished first.
					return nil, domain.Conflict("the reply finished before the cancel landed")
				}
				c.Messages[i].State = "cancelled"
				if c.Messages[i].Make != nil {
					c.Messages[i].Problem = a.pasuMakeProblem(pasuMaker{}, context.Canceled)
				}
				c.Messages[i].UpdatedAt = domain.UnixMicroUTC(a.now())
				return nil, nil
			}
		}
		return nil, domain.NotFound("message")
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	if fn, ok := pasuChatRuns.Load(string(msgID)); ok {
		fn.(context.CancelFunc)()
		// The run saves the words that had arrived. The page reads the chat right after this
		// answer, so it waits for them, but not long.
		for stop := time.Now().Add(domain.PasuChatStopWait); time.Now().Before(stop); time.Sleep(domain.PasuChatStopLook) {
			if _, running := pasuChatRuns.Load(string(msgID)); !running {
				break
			}
		}
	}
	var view pasuChatMessageView
	for _, m := range saved.Messages {
		if m.ID == msgID {
			view = pasuChatMessageViewOf(m)
			if m.ProjectManifest != nil {
				filtered := a.pasuProjectAuthorizeManifest(r.Context(), p, nil, *m.ProjectManifest)
				view.ProjectManifest = &filtered
			}
			break
		}
	}
	pasuResult(w, view, nil)
}

func pasuChatPriorRetry(messages []pasuChatMessageRecord, reply pasuChatMessageRecord) (pasuChatMessageRecord, bool) {
	for _, prior := range messages {
		if prior.ID == reply.RetryOf && prior.Role == "assistant" && prior.Seq < reply.Seq {
			return prior, true
		}
	}
	return pasuChatMessageRecord{}, false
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
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	convID, found, err := rows.conversationIDFor(r.Context(), msgID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		writeErr(w, domain.NotFound("message"))
		return
	}
	rec, found, err := rows.getConv(r.Context(), convID)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !found {
		writeErr(w, domain.NotFound("message"))
		return
	}
	if rec.OwnerID != p.UserID {
		writeErr(w, domain.Forbidden("only the conversation owner can retry a reply"))
		return
	}
	if rec.MatterID != "" {
		// A reader outside the matter's scope must not learn it exists.
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(r.Context(), p, domain.ID(rec.MatterID)); err != nil {
			writeErr(w, domain.NotFound("conversation"))
			return
		}
	}
	var msg pasuChatMessageRecord
	var ok bool
	for _, m := range rec.Messages {
		if m.ID == msgID {
			msg = m
			ok = true
			break
		}
	}
	if !ok {
		writeErr(w, domain.NotFound("message"))
		return
	}
	if msg.Role != "assistant" {
		writeErr(w, domain.Invalid("message_id", "retry a reply, not a question"))
		return
	}
	if msg.State == "pending" {
		writeErr(w, domain.Conflict("wait for the reply, or stop it first"))
		return
	}
	if msg.replaced() {
		writeErr(w, domain.Conflict("a later version took the place of this reply"))
		return
	}
	if msg.Make != nil {
		a.retryPasuChatMake(w, r, p, rec, msg)
		return
	}
	// A retry re-runs the recorded selection exactly: the same model on the same
	// connection. Only a new key for that connection moves its revision on. Anything
	// else that changed is a conflict, never a silent re-route. Another model answers
	// only when the owner picked it for this retry.
	in := pasuChatSendInput{ConnectionID: msg.ConnectionID, ConnectionRevision: msg.ConnectionRevision, Model: msg.Model, Effort: msg.Effort}
	picked, err := pasuChatRetryPick(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if picked != nil {
		in = *picked
	} else if in.ConnectionID != "" {
		in.ConnectionRevision = a.aiSelection(r.Context(), aiJobChat, pasuBotPickerSelection{ConnectionID: in.ConnectionID, ConnectionRevision: in.ConnectionRevision, Model: in.Model}).ConnectionRevision
	}
	if in.ConnectionID == "" || in.Model == "" || in.ConnectionRevision <= int64(none) {
		writeErr(w, domain.Conflict("the recorded reply has no usable route; send a new message"))
		return
	}
	original := msg
	for !original.RetryOf.IsZero() {
		prior, found := pasuChatPriorRetry(rec.Messages, original)
		if !found {
			writeErr(w, domain.Conflict("the original turn is unavailable; send a new message"))
			return
		}
		original = prior
	}
	if rec.BotID != "" {
		if _, _, err := a.pasuChatBot(r.Context(), p, rec, true); err != nil {
			writeErr(w, err)
			return
		}
	}
	class, err := a.pasuChatEffectiveClass(r.Context(), p, rec, original.Seq)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatCheckSelection(r.Context(), p, class, in); err != nil {
		writeErr(w, err)
		return
	}
	var refs []pasuChatAttachmentRef
	for i := len(rec.Messages) - 1; i >= 0; i-- {
		if rec.Messages[i].Role == "user" && rec.Messages[i].Seq < original.Seq && !rec.Messages[i].replaced() {
			refs = rec.Messages[i].Attachments
			if err := a.pasuChatValidateAttachments(r.Context(), p, rec, refs); err != nil {
				writeErr(w, err)
				return
			}
			break
		}
	}
	selected := inference.Key{ConnectionID: in.ConnectionID, ConnectionRevision: uint64(in.ConnectionRevision), Model: in.Model, Operation: inference.Chat}
	assistantID, err := domain.NewID()
	if err != nil {
		writeErr(w, err)
		return
	}
	micros := domain.UnixMicroUTC(a.now())
	var newSeq int64
	saved, err := rows.mutate(r.Context(), p.UserID, convID, func(c *pasuChatRecord) ([]domain.ID, error) {
		if c.OwnerID != p.UserID {
			return nil, domain.Forbidden("only the conversation owner can retry a reply")
		}
		// A new answer in place of a good one starts the conversation over from there. One
		// that failed only steps aside for the next try.
		if msg.State == "complete" || picked != nil {
			if err := c.replaceFrom(msgID, "assistant", micros); err != nil {
				return nil, err
			}
		} else if err := c.stepAside(msgID, micros); err != nil {
			return nil, err
		}
		for i := range c.Messages {
			if c.Messages[i].Seq > newSeq {
				newSeq = c.Messages[i].Seq
			}
		}
		c.Messages = append(c.Messages, pasuChatMessageRecord{
			ID: assistantID, Seq: newSeq + 1, Role: "assistant", State: "pending", RetryOf: msgID, Follows: msg.Follows,
			ConnectionID: in.ConnectionID, ConnectionRevision: int64(in.ConnectionRevision), Model: in.Model, Effort: in.Effort,
			DataClass: string(class), CreatedAt: micros, UpdatedAt: micros})
		if class == inference.Protected {
			c.EverProtected = true
		}
		c.UpdatedAt = micros
		return []domain.ID{assistantID}, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	history := pasuChatHistory(*saved, original.Seq)
	refs = a.pasuChatWithEarlierFiles(r.Context(), p, *saved, original.Seq, refs)
	a.startPasuChatRun(r.Context(), p, convID, selected, in.Effort, class, assistantID, "", history, refs)
	writeJSON(w, http.StatusCreated, pasuChatMessageView{
		ID: assistantID, Seq: newSeq + 1, Role: "assistant", State: "pending", RetryOf: msgID,
		ConnectionID: in.ConnectionID, ConnectionRevision: in.ConnectionRevision, Model: in.Model, Effort: in.Effort,
		CreatedAt: domain.FormatUTC(time.UnixMicro(micros)), UpdatedAt: domain.FormatUTC(time.UnixMicro(micros)),
	})
}

// startPasuChatRun runs the inference outside any request transaction and
// settles the assistant message on a detached context, so a cancelled run
// still records its outcome. The settle is guarded on state 'pending' inside
// the conversation lock: the cancel route and the run cannot overwrite each
// other.
// Recheck the current actor and exact attachment versions both before opening
// any bytes and at the final inference gate. Changes never expand the role
// set captured at admission.
func (a *App) pasuChatRunActor(ctx context.Context, p domain.Principal, id domain.ID, class inference.DataClass, refs []pasuChatAttachmentRef) (domain.Principal, error) {
	user, err := a.Users.Get(ctx, p.UserID)
	if err != nil || !user.Active || user.MustChangePassword {
		return domain.Principal{}, inference.ErrDenied
	}
	roles, err := domain.ParseRoles(user.Roles)
	if err != nil {
		return domain.Principal{}, inference.ErrDenied
	}
	current := p
	current.Roles = nil
	for _, role := range p.Roles {
		if slices.Contains(roles, role) {
			current.Roles = append(current.Roles, role)
		}
	}
	need := []string{"pasu_chat:write"}
	if len(refs) != 0 {
		need = append(need, "files:read")
	}
	allowed := domain.Role("")
	for _, role := range []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff} {
		if current.HasRole(role) && a.Identity.StillHolds(ctx, current, role, need...) == nil {
			allowed = role
			break
		}
	}
	if allowed == "" || a.pasuChatGuard(ctx, current, true) != nil {
		return domain.Principal{}, inference.ErrDenied
	}
	rec, kind, err := a.pasuChatLoadRecord(ctx, current, id)
	if err != nil || kind != pasuChatOwner || a.pasuChatValidateAttachments(ctx, current, rec, refs) != nil {
		return domain.Principal{}, inference.ErrDenied
	}
	if rec.BotID != "" {
		if _, _, err := a.pasuChatBot(ctx, current, rec, true); err != nil || a.Identity.StillHolds(ctx, current, allowed, "pasu_bots:write") != nil {
			return domain.Principal{}, inference.ErrDenied
		}
	}
	if effective, err := a.pasuChatEffectiveClass(ctx, current, rec, int64(none)); err != nil || effective != class {
		return domain.Principal{}, inference.ErrDenied
	}
	return current, nil
}

// pasuChatEffectiveClass computes the authorized inference classification for
// rec using the same matter, inherited project source, bot notes, and history checks
// across model selection, send, and retry.
func (a *App) pasuChatEffectiveClass(ctx context.Context, p domain.Principal, rec pasuChatRecord, beforeSeq int64) (inference.DataClass, error) {
	class := inference.General
	if rec.MatterID != "" {
		class = inference.Protected
	}
	if rec.ProjectID != "" {
		ctxBundle, err := a.pasuProjectBuildContext(ctx, p, rec.ProjectID, rec.ProjectSourceIDs)
		if err != nil {
			return "", err
		}
		if ctxBundle.class == inference.Protected {
			class = inference.Protected
		}
	}
	if rec.BotID != "" {
		_, noted, err := a.pasuChatBotNotes(ctx, p, rec)
		if err != nil {
			return "", err
		}
		if noted == inference.Protected {
			class = inference.Protected
		}
	}
	if a.pasuChatHistoryProtected(ctx, p, rec, beforeSeq) {
		class = inference.Protected
	}
	return class, nil
}

// pasuChatHistoryProtected reports whether any complete historical turn included
// in the outgoing conversation prompt carried protected/matter-derived context.
func (a *App) pasuChatHistoryProtected(ctx context.Context, p domain.Principal, rec pasuChatRecord, beforeSeq int64) bool {
	return a.pasuChatHistoryProtectedVisited(ctx, p, rec, beforeSeq, make(map[domain.ID]bool))
}

func (a *App) pasuChatHistoryProtectedVisited(ctx context.Context, p domain.Principal, rec pasuChatRecord, beforeSeq int64, visited map[domain.ID]bool) bool {
	if rec.MatterID != "" || rec.EverProtected {
		return true
	}
	for _, m := range rec.Messages {
		if m.State != "complete" || (beforeSeq > int64(none) && m.Seq >= beforeSeq) {
			continue
		}
		if m.DataClass == string(inference.Protected) {
			return true
		}
		if m.ProjectManifest != nil && len(m.ProjectManifest.Sources) > none {
			for _, src := range m.ProjectManifest.Sources {
				if a.Files == nil {
					return true
				}
				f, err := a.Files.Get(ctx, p, src.FileID)
				if err != nil || f.MatterID != nil {
					return true
				}
				protected, tErr := a.pasuFileIsProtectedVisited(ctx, p, src.FileID, visited)
				if tErr != nil || protected {
					return true
				}
			}
		}
		// Nobody can tell from outside whether a file is a client's, so every one counts as
		// one, and so does all that was said after it.
		if len(m.Attachments) > none {
			return true
		}
	}
	return false
}

func (a *App) startPasuChatRun(ctx context.Context, p domain.Principal, convID domain.ID, selected inference.Key, effort string, class inference.DataClass, assistantID domain.ID, text string, history []pasuChatMessageView, refs []pasuChatAttachmentRef) {
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	pasuChatRuns.Store(string(assistantID), cancel)
	reply := newPasuChatReply(assistantID, time.Now())
	go func() {
		defer func() {
			reply.settle(assistantID)
			pasuChatRuns.Delete(string(assistantID))
			cancel()
		}()
		var resp doctender.Response
		var attempts []inference.Attempt
		var projectManifest *pasuProjectContextManifest
		var projectBundle *pasuProjectContextBundle
		var system string
		var settings harness.Settings
		var guide help.Briefing
		var looks *pasuLookups
		actor, err := a.pasuChatRunActor(runCtx, p, convID, class, refs)
		if err == nil {
			var projectPrompt string
			rec, _, loadErr := a.pasuChatLoadRecord(runCtx, actor, convID)
			if loadErr == nil {
				system, settings, loadErr = a.pasuChatTuning(runCtx, rec)
			}
			err = loadErr // a message never goes out without the firm's words in front of it
			if loadErr == nil && rec.ProjectID != "" {
				ctxBundle, bErr := a.pasuProjectBuildContext(runCtx, actor, rec.ProjectID, rec.ProjectSourceIDs)
				if bErr != nil {
					err = bErr
				} else {
					projectPrompt = ctxBundle.prompt
					mCopy := ctxBundle.manifest
					projectManifest = &mCopy
					bCopy := ctxBundle
					projectBundle = &bCopy
				}
			}
			var notes string
			if err == nil && rec.BotID != "" {
				var noted inference.DataClass
				if notes, noted, err = a.pasuChatBotNotes(runCtx, actor, rec); noted == inference.Protected && class != inference.Protected {
					err = inference.ErrDenied // a note became a client's since the message was let through
				}
				if err == nil {
					notes, err = a.pasuChatMayOffer(runCtx, actor, rec, pasuChatRoute{selected, class}, notes)
				}
			}
			if err == nil {
				looks, err = a.pasuLookupsFor(runCtx, actor, rec, assistantID, reply)
			}
			var prompt doctender.Request
			if err == nil {
				prompt, err = a.pasuChatPrompt(runCtx, actor, history, text, effort, refs)
			}
			if err == nil && projectPrompt != "" {
				prompt.Parts = append([]doctender.Part{{Text: projectPrompt}}, prompt.Parts...)
			}
			if err == nil {
				if guide = a.pasuHelpDesk(runCtx, actor, help.Question{Text: text, Before: pasuLastQuestion(history), Offers: rec.BotID != ""},
					pasuChatRoute{selected, class}, pasuChatCatalogAllow); guide.Prompt != "" {
					prompt.Parts = append([]doctender.Part{{Text: guide.Prompt}}, prompt.Parts...)
				}
			}
			if err == nil && notes != "" {
				prompt.Parts = append([]doctender.Part{{Text: notes}}, prompt.Parts...)
			}
			prompt.System, prompt.Settings, prompt.Words = system, settings, reply.add
			if err == nil {
				protect := func() error { // what the firm wrote can name a client, and so can the answer
					err := a.protectPasuChat(runCtx, p, convID, assistantID)
					if err == nil {
						class = inference.Protected
					}
					return err
				}
				authorize := func(ctx context.Context, k inference.Key, c inference.DataClass) error {
					if k != selected || c != class {
						return inference.ErrDenied
					}
					if effort != "" {
						store, storeErr := a.inferenceStoreForContext(ctx)
						if storeErr != nil {
							return inference.ErrDenied
						}
						meta, metaErr := store.CatalogMetadata(ctx, []inference.Key{k})
						if metaErr != nil || !slices.Contains(meta[k].Efforts, effort) {
							return inference.ErrDenied
						}
					}
					recheckActor, err := a.pasuChatRunActor(ctx, p, convID, class, refs)
					if err != nil {
						return err
					}
					if projectBundle != nil {
						if err := a.pasuProjectRevalidateBundle(ctx, recheckActor, *projectBundle); err != nil {
							return inference.ErrDenied
						}
					}
					return nil
				}
				resp, attempts, err = looks.answer(runCtx, prompt, func() bool { return class == inference.Protected },
					func(ctx context.Context, prompt doctender.Request) (doctender.Response, []inference.Attempt, error) {
						return a.callPasuWithGuide(ctx, actor, inference.Request{Primary: selected, Class: class}, prompt, &guide, protect, authorize)
					})
			}
		}
		state, body := "failed", ""
		var offers []pasuChatOffer
		switch {
		case err == nil:
			state, body = "complete", resp.Text
			if rec, _, err := a.pasuChatLoadRecord(runCtx, actor, convID); err == nil && rec.BotID != "" {
				body, offers = a.pasuChatOffered(runCtx, actor, rec, pasuChatRoute{selected, class}, resp.Text)
			}
			body = guide.Clean(body)
			if len(looks.offers) > none {
				offers = looks.offers // first what the answer waits for
			}
		case errors.Is(err, context.Canceled):
			state = "cancelled"
			body, _, _ = strings.Cut(reply.written(), pasuOfferFence)
		}
		a.notePasuChatReply(selected, reply, err)
		provider, marker := "", ""
		if len(attempts) > 0 {
			receipt := attempts[len(attempts)-1].Receipt
			provider, marker = string(receipt.Provider), string(receipt.Marker)
		}
		fin, stop := context.WithTimeout(context.WithoutCancel(runCtx), domain.PasuInferenceAuditGrace)
		defer stop()
		if pasu.Require(fin, a.Settings, pasu.Chat) != nil {
			state, body = "cancelled", ""
		}
		rows, rowsErr := a.pasuChatRows()
		if rowsErr != nil {
			return
		}
		var steps []pasuChatStep
		if looks != nil {
			steps = looks.steps
		}
		settle := func() error {
			_, settleErr := rows.mutate(fin, p.UserID, convID, func(c *pasuChatRecord) ([]domain.ID, error) {
				for i := range c.Messages {
					if c.Messages[i].ID == assistantID {
						if c.Messages[i].State == "cancelled" {
							// Cancel already settled the state; attach the attempted
							// provider and privacy marker, and the words that had arrived,
							// without altering cancelled state.
							if provider == "" && marker == "" && body == "" && len(steps) == none {
								return nil, errPasuChatSkip
							}
							c.Messages[i].Body, c.Messages[i].Steps = body, steps
							if c.Messages[i].Provider == "" {
								c.Messages[i].Provider = provider
							}
							if c.Messages[i].Marker == "" {
								c.Messages[i].Marker = marker
							}
							return nil, nil
						}
						if c.Messages[i].State != "pending" {
							return nil, errPasuChatSkip
						}
						c.Messages[i].State = state
						c.Messages[i].Body, c.Messages[i].Offers, c.Messages[i].Steps = body, offers, steps
						c.Messages[i].Provider = provider
						c.Messages[i].Marker = marker
						c.Messages[i].ProjectManifest = projectManifest
						c.Messages[i].InputTokens, c.Messages[i].OutputTokens = resp.PromptTokens, resp.CompletionTokens
						c.Messages[i].UpdatedAt = domain.UnixMicroUTC(a.now())
						return nil, nil
					}
				}
				return nil, errPasuChatSkip
			})
			return settleErr
		}
		if settle() != nil {
			_ = settle()
		}
		a.warmPasuChat(context.WithoutCancel(runCtx), selected.ConnectionID, system) // for the next question
	}()
}

// protectPasuChat makes a chat one that only connections that may read client files get, from
// this answer on.
func (a *App) protectPasuChat(ctx context.Context, p domain.Principal, convID, assistantID domain.ID) error {
	rows, err := a.pasuChatRows()
	if err != nil {
		return err
	}
	_, err = rows.mutate(ctx, p.UserID, convID, func(c *pasuChatRecord) ([]domain.ID, error) {
		c.EverProtected = true
		for i := range c.Messages {
			if c.Messages[i].ID == assistantID {
				c.Messages[i].DataClass = string(inference.Protected)
			}
		}
		return nil, nil
	})
	return err
}

const pasuChatSystemPrompt = "You are the firm's Pasu assistant. Answer the user, using the conversation history when it is present. Be concise, and say so when you cannot help."

func (a *App) pasuChatPrompt(ctx context.Context, p domain.Principal, history []pasuChatMessageView, text, effort string, refs []pasuChatAttachmentRef) (doctender.Request, error) {
	var parts []doctender.Part
	// The most recent messages fit the budget; the oldest drop first.
	lines := make([]string, 0, len(history))
	used := none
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
	attached, err := a.pasuChatAttachmentParts(ctx, p, refs, none)
	if err != nil {
		return doctender.Request{}, err
	}
	parts = append(parts, attached...)
	return doctender.Request{Task: "pasu_chat", Parts: parts, Effort: effort}, nil
}

func pasuChatSHA256(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
