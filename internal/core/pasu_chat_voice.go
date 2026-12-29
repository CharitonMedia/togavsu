package core

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// Voice typing: a person talks into the chat box, the model that the administrator picked for
// it turns the sound into words, and the words go back into the box to be read and fixed. The
// sound is kept nowhere, and nothing is sent to a chat from here.

// pasuVoiceFiles are the kinds of sound that browsers record, with the file ending by which a
// provider knows them.
var pasuVoiceFiles = map[string]string{
	"audio/webm": ".webm", "audio/mp4": ".mp4", "audio/x-m4a": ".m4a", "audio/ogg": ".ogg", "audio/mpeg": ".mp3", "audio/wav": ".wav",
}

// pasuVoice is what types in one chat. why says in plain words that nothing does.
type pasuVoice struct {
	key   inference.Key
	class inference.DataClass
	name  string
	why   string
}

func (a *App) pasuVoiceIn(ctx context.Context, p domain.Principal, q url.Values) (pasuVoice, error) {
	_, class, err := a.pasuChatPlace(ctx, p, q)
	if err != nil {
		return pasuVoice{}, err
	}
	out := pasuVoice{class: class}
	if demo.Enabled {
		out.why = demo.Unavailable
		return out, nil
	}
	store, err := a.inferenceStoreForContext(ctx)
	if err != nil {
		return out, err
	}
	r, err := store.Current(ctx)
	if err != nil {
		return out, err
	}
	admin := p.HasRole(domain.RoleAdmin)
	pick := r.Jobs[doctender.JobVoice]
	at, err := aiConnection(r, pick.ConnectionID)
	if pick.Model == "" || err != nil {
		out.why = "Voice typing has no model yet. Ask an administrator to choose one on the AI page."
		if admin {
			out.why = "Voice typing has no model yet. Choose one on the AI page, under Which model does what."
		}
		return out, nil
	}
	c := r.Connections[at]
	out.key = inference.Key{ConnectionID: c.ID, ConnectionRevision: c.Revision, Model: pick.Model, Operation: inference.Automation}
	out.name = r.Name(c.ID)
	if class == inference.Protected && !r.ClientFiles(c) {
		out.why = out.name + " may not read client files, so voice typing is off in this chat. Type here instead, or ask an administrator to allow it on the AI page."
		if admin {
			out.why = out.name + " may not read client files, so voice typing is off in this chat. Type here instead, or allow it on the AI page."
		}
	}
	return out, nil
}

// pasuChatVoiceGet tells the page, before anybody talks, whether the microphone works here.
func (a *App) pasuChatVoiceGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err == nil {
		err = a.pasuChatGuard(r.Context(), p, false)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.pasuVoiceIn(r.Context(), p, r.URL.Query())
	if err != nil {
		writeErr(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"ready": v.why == "", "why": v.why, "name": v.name, "max_seconds": domain.PasuVoiceMaxSeconds})
}

// pasuChatVoiceType turns one recording from the chat box into words.
func (a *App) pasuChatVoiceType(w http.ResponseWriter, r *http.Request) {
	ctx, q := r.Context(), r.URL.Query()
	p, err := a.principal(r)
	if err == nil {
		err = a.pasuChatGuard(ctx, p, true)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	v, err := a.pasuVoiceIn(ctx, p, q)
	if err != nil {
		writeErr(w, err)
		return
	}
	if v.why != "" {
		writeErr(w, domain.Conflict(v.why))
		return
	}
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	ending, known := pasuVoiceFiles[kind]
	if !known {
		writeErr(w, domain.Invalid("audio", "Send a recording as audio/webm, audio/mp4, audio/ogg, audio/mpeg or audio/wav."))
		return
	}
	sound, err := io.ReadAll(http.MaxBytesReader(w, r.Body, domain.PasuVoiceMaxBytes))
	var tooLong *http.MaxBytesError
	switch {
	case errors.As(err, &tooLong):
		writeErr(w, domain.Invalid("audio", "That recording is too long. Talk in shorter pieces."))
		return
	case err != nil:
		writeErr(w, domain.Invalid("audio", "The recording did not arrive whole. Try again."))
		return
	case len(sound) == none:
		writeErr(w, domain.Invalid("audio", "The recording is empty."))
		return
	}
	answer, _, err := a.callPasuInference(ctx, p, inference.Request{Primary: v.key, Class: v.class},
		doctender.Request{Task: doctender.TaskTranscription, WordsOnly: true, Parts: []doctender.Part{{MediaType: kind, Name: "voice" + ending, Data: sound}}},
		func(ctx context.Context, k inference.Key, class inference.DataClass) error {
			if k != v.key || class != v.class || a.pasuChatGuard(ctx, p, true) != nil {
				return inference.ErrDenied
			}
			// The chat may have become a client's while the sound was on its way.
			if now, err := a.pasuVoiceIn(ctx, p, q); err != nil || now != v {
				return inference.ErrDenied
			}
			return nil
		})
	if ctx.Err() != nil {
		return // the person stopped it
	}
	if err != nil {
		writeErr(w, a.pasuVoiceErr(v, err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"text": strings.TrimSpace(answer.Text)})
}

func (a *App) pasuVoiceErr(v pasuVoice, err error) error {
	var why doctender.Refusal
	switch {
	case errors.Is(err, inference.ErrDenied):
		return domain.Conflict("Voice typing has just changed for this chat. Reload the page, then try again.")
	case errors.Is(err, inference.ErrProvider):
		log.Printf("core: %s did not type with %s: %s", v.name, v.key.Model, strings.ReplaceAll(err.Error(), "\n", "; "))
		if errors.As(err, &why) {
			return domain.Conflict(v.name + " could not type that. " + why.Error())
		}
		return domain.Conflict(cmp.Or(a.aiProblem(v.key.ConnectionID), v.name+" did not answer. Try again in a moment."))
	}
	return pasuInferenceErr(err)
}
