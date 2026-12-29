package core

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/files"
	"github.com/CharitonMedia/togavsu/internal/pasu"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// Pictures and videos in a chat. A person asks in words, the administrator's model for that
// job makes one, and it shows in the chat as the reply. It stays a draft of that chat, which
// only the chat's readers can open, until the owner saves a copy to the firm's files.

// Where the AI call log puts them.
const (
	aiTaskPicture = "pasu_picture"
	aiTaskVideo   = "pasu_video"
)

func aiMakeTask(kind string) string {
	if kind == doctender.MakeVideo {
		return aiTaskVideo
	}
	return aiTaskPicture
}

// pasuChatMake is what a message asked for. The reply carries it too, so that a retry needs
// nothing else.
type pasuChatMake struct {
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	Shape   string `json:"shape"`
	Seconds int    `json:"seconds,omitempty"`
	// From is the message whose picture or video this one starts from.
	From domain.ID `json:"from,omitempty"`
}

// pasuChatMedia is a finished picture or video.
type pasuChatMedia struct {
	Kind      string    `json:"kind"`
	FileID    domain.ID `json:"file_id"`
	VersionID domain.ID `json:"version_id"`
	MediaType string    `json:"media_type"`
	Size      int64     `json:"size"`
	Seconds   int       `json:"seconds,omitempty"`
	// CostCents is what the provider's own count comes to; absent when no price is known.
	CostCents *float64 `json:"cost_cents,omitempty"`
}

const pasuMakeInterrupted = "Togavsu restarted before this was finished. Nothing was saved, but the provider may still charge for it."

// pasuMaker is the model that makes one kind of thing in one chat.
type pasuMaker struct {
	key         inference.Key
	connection  string
	model       string
	clientFiles bool
}

func pasuMakeWord(kind string) string {
	if kind == doctender.MakeVideo {
		return "videos"
	}
	return "pictures"
}

// pasuMakerFor finds the administrator's model for a kind and checks that a chat of this
// class may use it. saved is an earlier choice to use again; its connection may have had a
// new key since.
func (a *App) pasuMakerFor(ctx context.Context, kind string, class inference.DataClass, saved inference.Job) (pasuMaker, error) {
	store, err := a.inferenceStoreForContext(ctx)
	if err != nil {
		return pasuMaker{}, err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return pasuMaker{}, err
	}
	pick := saved
	if pick.ConnectionID == "" {
		pick = r.Jobs[kind]
	}
	at, err := aiConnection(r, pick.ConnectionID)
	if err != nil {
		return pasuMaker{}, domain.Conflict("No model is chosen for " + pasuMakeWord(kind) + " yet. An administrator chooses one on the AI and inference page. It takes a Gemini API key.")
	}
	c := r.Connections[at]
	catalog, err := store.Catalog(ctx, c)
	if err != nil {
		return pasuMaker{}, err
	}
	meta := catalog[pick.Model]
	m := pasuMaker{key: inference.Key{ConnectionID: c.ID, ConnectionRevision: c.Revision, Model: pick.Model, Operation: inference.Chat},
		connection: r.Name(c.ID), model: cmp.Or(meta.Name, pick.Model), clientFiles: r.ClientFiles(c)}
	if !aiMakes(kind, meta) {
		return m, domain.Conflict(m.connection + " no longer offers " + m.model + ". An administrator chooses another model for " + pasuMakeWord(kind) + " on the AI and inference page.")
	}
	if _, _, err := r.Evaluate(m.key, class, a.now()); err != nil {
		if _, _, general := r.Evaluate(m.key, inference.General, a.now()); general == nil {
			return m, domain.Conflict("This chat can hold client information, and " + m.connection + " may not read client files. Use an office chat without client details, or ask an administrator to allow it on the AI and inference page.")
		}
		return m, domain.Conflict(m.connection + " is not open for AI Chat. An administrator can change that on the AI and inference page.")
	}
	return m, nil
}

// aiMakes reports whether a model makes this kind.
func aiMakes(kind string, m inference.CatalogModelMeta) bool {
	return kind == doctender.MakePicture && m.Picture || kind == doctender.MakeVideo && m.Video
}

type pasuMakerView struct {
	Ready bool `json:"ready"`
	// Why says what is missing when it isn't ready.
	Why         string `json:"why"`
	Connection  string `json:"connection_name"`
	Model       string `json:"model_name"`
	ClientFiles bool   `json:"client_files"`
	// Cents is about what one picture costs, or one second of video; zero when not known.
	Cents float64 `json:"cents"`
}

func (a *App) pasuChatMakingGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	rec, _, err := a.pasuChatLoadRecord(r.Context(), p, pasuID(r, "conversation_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	a.writePasuMakers(w, r, p, rec)
}

// pasuChatMakingStart answers the same for a chat that doesn't exist yet.
func (a *App) pasuChatMakingStart(w http.ResponseWriter, r *http.Request) {
	p, rec, err := a.pasuChatStartFor(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	a.writePasuMakers(w, r, p, rec)
}

func (a *App) writePasuMakers(w http.ResponseWriter, r *http.Request, p domain.Principal, rec pasuChatRecord) {
	class, err := a.pasuChatEffectiveClass(r.Context(), p, rec, int64(none))
	if err != nil {
		writeErr(w, err)
		return
	}
	out := map[string]any{"lengths": domain.MakeVideoLengths(), "manage": ""}
	if p.HasRole(domain.RoleAdmin) {
		out["manage"] = aiPage
	}
	for _, kind := range []string{doctender.MakePicture, doctender.MakeVideo} {
		m, err := a.pasuMakerFor(r.Context(), kind, class, inference.Job{})
		view := pasuMakerView{Ready: err == nil, Connection: m.connection, Model: m.model, ClientFiles: m.clientFiles}
		var known *domain.APIError
		switch {
		case errors.As(err, &known):
			view.Why = known.Message
		case err != nil:
			writeErr(w, err)
			return
		}
		if price, ok := domain.MakePriceOf(m.key.Model); ok {
			view.Cents = price.Cents()
		}
		out[kind] = view
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}

// pasuChatMakeCheck cleans one request against the conversation it is for.
func pasuChatMakeCheck(rec pasuChatRecord, in pasuChatMake) (pasuChatMake, error) {
	if in.Kind != doctender.MakePicture && in.Kind != doctender.MakeVideo {
		return in, domain.Invalid("kind", "choose picture or video")
	}
	in.Text = strings.TrimSpace(in.Text)
	if in.Text == "" {
		return in, domain.Invalid("text", "Say what it should show.")
	}
	if len([]rune(in.Text)) > domain.PasuChatTextMaxChars {
		return in, domain.Invalid("text", "the message is too long")
	}
	shapes := domain.MakeShapes(in.Kind == doctender.MakeVideo)
	in.Shape = cmp.Or(in.Shape, shapes[none])
	if !slices.Contains(shapes, in.Shape) {
		return in, domain.Invalid("shape", "choose one of "+strings.Join(shapes, ", "))
	}
	var from *pasuChatMedia
	if in.From != "" {
		for _, m := range rec.Messages {
			if m.ID == in.From {
				from = m.Media
			}
		}
		if from == nil {
			return in, domain.Invalid("from", "choose a picture or video of this conversation")
		}
		if from.Kind == doctender.MakeVideo && in.Kind == doctender.MakePicture {
			return in, domain.Invalid("from", "a picture can't start from a video")
		}
	}
	switch {
	case in.Kind == doctender.MakePicture:
		in.Seconds = none
	case from != nil && from.Kind == doctender.MakeVideo:
		in.Seconds = from.Seconds // a changed video keeps its length
	case in.Seconds < domain.MakeVideoMinSeconds || in.Seconds > domain.MakeVideoMaxSeconds:
		return in, domain.Invalid("seconds", "a video is 3 to 15 seconds long")
	}
	return in, nil
}

func (a *App) pasuChatMakingPost(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	var in pasuChatMake
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	rec, kind, err := a.pasuChatLoadRecord(r.Context(), p, pasuID(r, "conversation_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != pasuChatOwner {
		writeErr(w, domain.Forbidden("only the conversation owner can post"))
		return
	}
	if in, err = pasuChatMakeCheck(rec, in); err != nil {
		writeErr(w, err)
		return
	}
	user, reply, err := a.startPasuChatMake(r.Context(), p, rec, in, inference.Job{}, "")
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user": pasuChatMessageViewOf(user), "assistant": pasuChatMessageViewOf(reply)})
}

// retryPasuChatMake asks the recorded model again for what a reply was to be.
func (a *App) retryPasuChatMake(w http.ResponseWriter, r *http.Request, p domain.Principal, rec pasuChatRecord, msg pasuChatMessageRecord) {
	picked, err := pasuChatRetryPick(r)
	if err == nil && picked != nil {
		err = domain.Invalid("model", "the administrator chooses the model for pictures and videos")
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	_, reply, err := a.startPasuChatMake(r.Context(), p, rec, *msg.Make, inference.Job{ConnectionID: msg.ConnectionID, Model: msg.Model}, msg.ID)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, pasuChatMessageViewOf(reply))
}

// startPasuChatMake records the ask and its pending reply, and starts the work. A retry
// adds only the reply.
func (a *App) startPasuChatMake(ctx context.Context, p domain.Principal, rec pasuChatRecord, in pasuChatMake, saved inference.Job, retryOf domain.ID) (user, reply pasuChatMessageRecord, err error) {
	class, err := a.pasuChatEffectiveClass(ctx, p, rec, int64(none))
	if err != nil {
		return user, reply, err
	}
	maker, err := a.pasuMakerFor(ctx, in.Kind, class, saved)
	if err != nil {
		return user, reply, err
	}
	rows, err := a.pasuChatRows()
	if err != nil {
		return user, reply, err
	}
	at := domain.UnixMicroUTC(a.now())
	base := pasuChatMessageRecord{ConnectionID: maker.key.ConnectionID, ConnectionRevision: int64(maker.key.ConnectionRevision), Model: maker.key.Model,
		DataClass: string(class), Make: &in, CreatedAt: at, UpdatedAt: at}
	user, reply = base, base
	user.Role, user.Body, user.State = "user", in.Text, "complete"
	reply.Role, reply.State, reply.RetryOf = "assistant", "pending", retryOf
	if user.ID, err = domain.NewID(); err != nil {
		return user, reply, err
	}
	if reply.ID, err = domain.NewID(); err != nil {
		return user, reply, err
	}
	_, err = rows.mutate(ctx, p.UserID, rec.ID, func(c *pasuChatRecord) ([]domain.ID, error) {
		if c.OwnerID != p.UserID {
			return nil, domain.Forbidden("only the conversation owner can post")
		}
		var last int64
		for _, m := range c.Messages {
			last = max(last, m.Seq)
			if m.Make != nil && m.State == "pending" {
				// Each one costs money, so a second click never buys a second one.
				return nil, domain.Conflict("Pasu is still making something in this chat. Wait for it, or cancel it first.")
			}
		}
		add := []pasuChatMessageRecord{user, reply}
		if retryOf != "" {
			add = add[oneTask:]
			at := slices.IndexFunc(c.Messages, func(m pasuChatMessageRecord) bool { return m.ID == retryOf })
			var err error
			if at >= none && c.Messages[at].State == "complete" {
				err = c.replaceFrom(retryOf, "assistant", base.CreatedAt)
			} else {
				err = c.stepAside(retryOf, base.CreatedAt)
			}
			if err != nil {
				return nil, err
			}
		}
		ids := []domain.ID{}
		for _, m := range add {
			last++
			m.Seq = last
			if m.Role == "user" {
				user.Seq = last
			} else {
				reply.Seq = last
			}
			c.Messages, ids = append(c.Messages, m), append(ids, m.ID)
		}
		c.EverProtected = c.EverProtected || class == inference.Protected
		c.UpdatedAt = at
		return ids, nil
	})
	if err != nil {
		return user, reply, err
	}
	a.runPasuChatMake(ctx, p, rec, maker, class, reply)
	return user, reply, nil
}

// runPasuChatMake works on after the person has left the page, and settles the reply
// whatever happens.
func (a *App) runPasuChatMake(ctx context.Context, p domain.Principal, rec pasuChatRecord, maker pasuMaker, class inference.DataClass, reply pasuChatMessageRecord) {
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	pasuChatRuns.Store(string(reply.ID), cancel)
	watched := newPasuChatReply(reply.ID, time.Now()) // an open page hears at once that it is done
	go func() {
		defer func() {
			watched.settle(reply.ID)
			pasuChatRuns.Delete(string(reply.ID))
			cancel()
		}()
		resp, attempts, err := a.askPasuMaker(runCtx, p, rec, maker, class, *reply.Make)
		var receipt inference.Receipt
		if len(attempts) > none {
			receipt = attempts[len(attempts)-oneTask].Receipt
		}
		if err == nil {
			keep, stop := context.WithTimeout(context.WithoutCancel(runCtx), domain.MakeSave)
			defer stop()
			// It was paid for, so it counts even when nobody wants it any more.
			if logErr := a.DocTender.CallLog()(domain.WithAIActor(keep, p), aiMakeTask(reply.Make.Kind), resp, doctender.Route{}, "", domain.ID(rec.MatterID)); logErr != nil {
				log.Printf("core: a made %s is missing from the AI call log: %v", reply.Make.Kind, logErr)
			}
			if err = a.keepPasuMade(keep, p, rec.ID, reply, resp, maker, receipt); err == nil {
				return
			}
			log.Printf("core: a made %s was not saved: %v", reply.Make.Kind, err)
			err = errPasuMadeUnsaved
		}
		fin, stop := context.WithTimeout(context.WithoutCancel(runCtx), domain.PasuInferenceAuditGrace)
		defer stop()
		state := "failed"
		if errors.Is(err, context.Canceled) || pasu.Require(fin, a.Settings, pasu.Chat) != nil {
			state = "cancelled"
		}
		rows, rowsErr := a.pasuChatRows()
		if rowsErr != nil {
			return
		}
		settle := func() error {
			_, err := rows.mutate(fin, p.UserID, rec.ID, func(c *pasuChatRecord) ([]domain.ID, error) {
				at := slices.IndexFunc(c.Messages, func(m pasuChatMessageRecord) bool { return m.ID == reply.ID })
				if at < none || c.Messages[at].State != "pending" {
					return nil, errPasuChatSkip
				}
				m := &c.Messages[at]
				m.State, m.Problem = state, a.pasuMakeProblem(maker, err)
				m.Provider, m.Marker = string(receipt.Provider), string(receipt.Marker)
				m.UpdatedAt = domain.UnixMicroUTC(a.now())
				return nil, nil
			})
			return err
		}
		if settle() != nil {
			_ = settle()
		}
	}()
}

var errPasuMadeUnsaved = errors.New("what the model made was not saved")

// pasuMakeProblem says in plain words why there is no picture or video.
func (a *App) pasuMakeProblem(maker pasuMaker, err error) string {
	switch {
	case errors.Is(err, inference.ErrDeclined):
		return "Google declined to make this. Say it another way: it turns down some requests, such as ones about real people."
	case errors.Is(err, inference.ErrNoCredit):
		return "The Google account behind " + maker.connection + " has no credit or quota left for " + maker.model + ". Google's free plan doesn't include every model. An administrator can turn on billing in Google AI Studio."
	case errors.Is(err, errPasuMadeUnsaved):
		return "It was made, but Togavsu could not save it. Check the storage, then try again. Trying again costs the same again."
	case errors.Is(err, inference.ErrDenied):
		return maker.connection + " may not be used for this chat any more."
	case errors.Is(err, context.Canceled):
		return "Stopped. Google may still charge for it."
	}
	if known := a.aiProblem(maker.key.ConnectionID); known != "" {
		return known
	}
	return "Google did not send it. Nothing was saved, but Google may still charge for it."
}

// askPasuMaker sends one request, with the picture or video it starts from.
func (a *App) askPasuMaker(ctx context.Context, p domain.Principal, rec pasuChatRecord, maker pasuMaker, class inference.DataClass, in pasuChatMake) (doctender.Response, []inference.Attempt, error) {
	actor, err := a.pasuChatRunActor(ctx, p, rec.ID, class, nil)
	if err != nil {
		return doctender.Response{}, nil, err
	}
	ask := doctender.Making{Kind: in.Kind, Text: in.Text, Shape: in.Shape, Seconds: in.Seconds}
	for _, m := range rec.Messages {
		if in.From != "" && m.ID == in.From && m.Media != nil {
			data, err := a.pasuMadeBytes(ctx, *m.Media)
			if err != nil {
				return doctender.Response{}, nil, err
			}
			ask.From = &doctender.Part{MediaType: m.Media.MediaType, Data: data}
		}
	}
	return a.callPasuInference(ctx, actor, inference.Request{Primary: maker.key, Class: class}, doctender.Request{Task: aiMakeTask(in.Kind), Make: &ask},
		func(ctx context.Context, k inference.Key, c inference.DataClass) error {
			if k != maker.key || c != class {
				return inference.ErrDenied
			}
			_, err := a.pasuChatRunActor(ctx, p, rec.ID, class, nil)
			return err
		})
}

// pasuMadeBytes reads a made file for someone whose right to its chat was checked already.
// It is no download, so it isn't logged as one.
func (a *App) pasuMadeBytes(ctx context.Context, m pasuChatMedia) ([]byte, error) {
	d, err := a.Files.OpenForProcessing(ctx, systemPrincipal(), m.FileID, m.VersionID)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	return io.ReadAll(d.Body)
}

// keepPasuMade saves the bytes and completes the reply in one transaction. When the reply
// was cancelled meanwhile, neither happens.
func (a *App) keepPasuMade(ctx context.Context, p domain.Principal, convID domain.ID, reply pasuChatMessageRecord, resp doctender.Response, maker pasuMaker, receipt inference.Receipt) error {
	kind := reply.Make.Kind
	txCtx, finish := files.AfterCommit(ctx)
	err := audit.WithTx(txCtx, a.Pool, func(ctx context.Context) error {
		rows, err := a.pasuChatRowsForContext(ctx)
		if err != nil {
			return err
		}
		// The same lock order as every other change to a chat.
		if _, _, err := rows.rows.Get(ctx, pasuChatIndexKey); err != nil {
			return err
		}
		rec, found, err := rows.getConv(ctx, convID)
		if err != nil {
			return err
		}
		waits := func(m pasuChatMessageRecord) bool { return m.ID == reply.ID && m.State == "pending" }
		if !found || !slices.ContainsFunc(rec.Messages, waits) {
			return errPasuChatSkip
		}
		size := int64(len(resp.Made.Data))
		f, err := a.Files.Create(ctx, p, files.NewFile{Name: pasuMadeName(kind, reply.Make.Text, resp.Made.MediaType), MediaType: resp.Made.MediaType,
			Library: true, Source: files.SourceChatDraft, How: "module", Note: "Made by AI: " + maker.model}, bytes.NewReader(resp.Made.Data), size)
		if err != nil {
			return err
		}
		if err := rows.bindFile(ctx, p.UserID, f.ID, convID); err != nil {
			return err
		}
		_, err = rows.mutate(ctx, p.UserID, convID, func(c *pasuChatRecord) ([]domain.ID, error) {
			at := slices.IndexFunc(c.Messages, waits)
			if at < none {
				return nil, domain.NotFound("message")
			}
			m := &c.Messages[at]
			m.State, m.Body = "complete", "Here's the "+kind+"."
			if slices.ContainsFunc(c.Messages, func(o pasuChatMessageRecord) bool {
				return o.ID == reply.Make.From && o.Media != nil && o.Media.Kind == kind
			}) {
				m.Body = "Here's the new " + kind + "."
			}
			m.Media = &pasuChatMedia{Kind: kind, FileID: f.ID, VersionID: *f.CurrentVersionID, MediaType: resp.Made.MediaType, Size: size,
				Seconds: reply.Make.Seconds, CostCents: resp.CostCents}
			m.Provider, m.Marker = string(receipt.Provider), string(receipt.Marker)
			m.UpdatedAt = domain.UnixMicroUTC(a.now())
			c.UpdatedAt = m.UpdatedAt
			return nil, nil
		})
		return err
	})
	finish(err)
	if errors.Is(err, errPasuChatSkip) {
		return nil
	}
	return err
}

// pasuMadeName names a file after the first words of the request.
func pasuMadeName(kind, text, media string) string {
	clean := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '\'' {
			return r
		}
		return ' '
	}, text)
	words := strings.Fields(clean)
	words = words[:min(len(words), domain.MakeNameWords)]
	short := []rune(strings.Join(words, " "))
	short = short[:min(len(short), domain.MakeNameMaxChars)]
	name := "AI " + kind
	if len(short) > none {
		name += " - " + strings.TrimSpace(string(short))
	}
	_, ext, _ := strings.Cut(media, "/")
	if ext == "jpeg" {
		ext = "jpg"
	}
	return name + "." + ext
}

// pasuChatMadeMessage finds a finished picture or video that the caller may see.
func (a *App) pasuChatMadeMessage(ctx context.Context, p domain.Principal, id domain.ID) (pasuChatRecord, pasuChatAccess, pasuChatMessageRecord, error) {
	missing := domain.NotFound("message")
	rows, err := a.pasuChatRows()
	if err != nil {
		return pasuChatRecord{}, 0, pasuChatMessageRecord{}, err
	}
	convID, found, err := rows.conversationIDFor(ctx, id)
	if err != nil {
		return pasuChatRecord{}, 0, pasuChatMessageRecord{}, err
	}
	if !found {
		return pasuChatRecord{}, 0, pasuChatMessageRecord{}, missing
	}
	rec, kind, err := a.pasuChatLoadRecord(ctx, p, convID)
	if err != nil {
		return pasuChatRecord{}, 0, pasuChatMessageRecord{}, missing
	}
	at := slices.IndexFunc(rec.Messages, func(m pasuChatMessageRecord) bool { return m.ID == id && m.Media != nil })
	if at < none {
		return pasuChatRecord{}, 0, pasuChatMessageRecord{}, missing
	}
	return rec, kind, rec.Messages[at], nil
}

func pasuFileScope(p domain.Principal, scope string) error {
	if p.Source == domain.SourceAPIToken && !slices.Contains(p.Scopes, scope) {
		return domain.Forbidden("missing Pasu operation scope: " + scope)
	}
	return nil
}

// pasuChatMediaGet shows a picture or video in the chat, or downloads it.
func (a *App) pasuChatMediaGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err == nil {
		err = a.pasuChatGuard(r.Context(), p, false)
	}
	if err == nil {
		err = pasuFileScope(p, "files:read")
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	_, _, msg, err := a.pasuChatMadeMessage(r.Context(), p, pasuID(r, "message_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	m := *msg.Media
	var data []byte
	if r.URL.Query().Get("download") == "true" {
		// A download is logged, like that of any other file.
		var d *files.Download
		if d, err = a.Files.OpenVersion(r.Context(), p, m.FileID, m.VersionID, false); err == nil {
			data, err = io.ReadAll(d.Body)
			_ = d.Close()
			w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": d.Name}))
		}
	} else {
		data, err = a.pasuMadeBytes(r.Context(), m)
	}
	if err != nil {
		w.Header().Del("Content-Disposition")
		writeErr(w, err)
		return
	}
	w.Header().Set("Content-Type", m.MediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	// A player asks for a video in parts, and Safari plays none that can't be had that way.
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}

// pasuChatMediaFile saves a copy of a picture or video to the firm's files.
func (a *App) pasuChatMediaFile(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err == nil {
		err = a.pasuChatGuard(r.Context(), p, true)
	}
	if err == nil {
		err = pasuChatFilingScopes(p)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Destination string    `json:"destination"`
		MatterID    domain.ID `json:"matter_id"`
		FolderID    domain.ID `json:"folder_id"`
	}
	if _, err := decodePasu(r, &in); err != nil {
		writeErr(w, err)
		return
	}
	if in.Destination != "matter" && in.Destination != "office" {
		writeErr(w, domain.Invalid("destination", "choose matter or office"))
		return
	}
	if (in.Destination == "matter") != (in.MatterID != "") || in.FolderID != "" && in.MatterID == "" {
		writeErr(w, domain.Invalid("matter_id", "a matter needs its ID; the office files take no matter and no folder"))
		return
	}
	rec, kind, msg, err := a.pasuChatMadeMessage(r.Context(), p, pasuID(r, "message_id"))
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != pasuChatOwner {
		writeErr(w, domain.Forbidden("only the conversation owner can save it"))
		return
	}
	if in.MatterID != "" {
		if err := a.pasuMadeMatter(r.Context(), p, rec, in.MatterID, in.FolderID); err != nil {
			writeErr(w, err)
			return
		}
	}
	data, err := a.pasuMadeBytes(r.Context(), *msg.Media)
	if err != nil {
		writeErr(w, err)
		return
	}
	f, err := a.Files.Create(r.Context(), p, files.NewFile{Name: pasuMadeName(msg.Media.Kind, msg.Make.Text, msg.Media.MediaType), MediaType: msg.Media.MediaType,
		MatterID: in.MatterID, FolderID: in.FolderID, Library: in.Destination == "office", Source: files.SourceMade, How: "module",
		Note: "Made by AI: " + msg.Model}, bytes.NewReader(data), int64(len(data)))
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"file_id": f.ID, "name": f.Name, "destination": in.Destination})
}

// pasuMadeMatter checks where a copy is to go: an open matter that the person can see and,
// for a matter's own chat, that matter alone.
func (a *App) pasuMadeMatter(ctx context.Context, p domain.Principal, rec pasuChatRecord, matter, folder domain.ID) error {
	gate := access.Gate{Policy: a.Practice.Policy}
	if err := gate.VisibleMatter(ctx, p, matter); err != nil {
		return domain.NotFound("matter")
	}
	if rec.MatterID != "" && rec.MatterID != string(matter) {
		return domain.Invalid("matter_id", "this chat belongs to another matter")
	}
	if a.pasuChatRequireOpenMatter(ctx, p, matter) != nil {
		return domain.Invalid("matter_id", "That matter is closed or archived. Choose another one.")
	}
	if folder != "" {
		if f, err := a.Files.GetFolder(ctx, p, folder); err != nil || f.MatterID != matter {
			return domain.NotFound("folder")
		}
	}
	return nil
}
