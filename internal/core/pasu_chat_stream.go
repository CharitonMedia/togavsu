package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// pasuChatReplies holds the words of every reply that is being written, so a page can show
// them as they arrive. Nothing here is saved: the settled message is the record.
var pasuChatReplies sync.Map // assistant message ID (string) -> *pasuChatReply

type pasuChatReply struct {
	started time.Time
	mu      sync.Mutex
	text    strings.Builder
	first   time.Duration // how long the first words took
	settled bool
	doing   string        // what the reply waits for, such as a look-up
	news    chan struct{} // closed when there is something new
}

func newPasuChatReply(id domain.ID, now time.Time) *pasuChatReply {
	r := &pasuChatReply{started: now, news: make(chan struct{})}
	pasuChatReplies.Store(string(id), r)
	return r
}

func (r *pasuChatReply) change(what func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	what()
	close(r.news)
	r.news = make(chan struct{})
}

func (r *pasuChatReply) add(piece string) {
	r.change(func() {
		if r.text.Len() == none {
			r.first = time.Since(r.started)
		}
		if r.text.Len()+len(piece) <= domain.PasuInferenceReplyMaxBytes {
			r.text.WriteString(piece)
		}
	})
}

// settle says that the message in the store is now final.
func (r *pasuChatReply) settle(id domain.ID) {
	pasuChatReplies.Delete(string(id))
	r.change(func() { r.settled = true })
}

// now says what the reply waits for, or with nothing that it goes on.
func (r *pasuChatReply) now(doing string) { r.change(func() { r.doing = doing }) }

func (r *pasuChatReply) busy() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.doing
}

func (r *pasuChatReply) written() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.String()
}

func (r *pasuChatReply) since(seen int) (piece string, settled bool, news <-chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.text.String()[seen:], r.settled, r.news
}

// notePasuChatReply logs how long a reply took and why one failed, without a word of it.
func (a *App) notePasuChatReply(k inference.Key, r *pasuChatReply, err error) {
	a.noteConnection(k.ConnectionID, err)
	r.mu.Lock()
	first := r.first
	if r.text.Len() == none { // it came all at once
		first = time.Since(r.started)
	}
	r.mu.Unlock()
	if err != nil {
		log.Printf("core: a chat reply from %s failed after %.1f s: %v", k.Model, time.Since(r.started).Seconds(), err)
		return
	}
	log.Printf("core: a chat reply from %s: first words after %.1f s, all of it after %.1f s", k.Model, first.Seconds(), time.Since(r.started).Seconds())
}

// pasuChatStream sends one reply as it is written: "delta" events with the words, starting
// with everything written so far, then one "done" event with the settled message.
func (a *App) pasuChatStream(w http.ResponseWriter, r *http.Request) {
	id := pasuID(r, "message_id")
	message := func(ctx context.Context) (pasuChatMessageView, error) {
		var nothing pasuChatMessageView
		p, err := a.principal(r)
		if err != nil {
			return nothing, err
		}
		if err := a.pasuChatGuard(ctx, p, false); err != nil {
			return nothing, err
		}
		rows, err := a.pasuChatRowsForContext(ctx)
		if err != nil {
			return nothing, err
		}
		conv, found, err := rows.conversationIDFor(ctx, id)
		if err != nil {
			return nothing, err
		}
		if !found {
			return nothing, domain.NotFound("message")
		}
		rec, _, err := a.pasuChatLoadRecord(ctx, p, conv)
		if err != nil {
			return nothing, err
		}
		for _, m := range rec.Messages {
			if m.ID == id && m.Role == "assistant" {
				return a.pasuChatVisibleMessages(ctx, p, []pasuChatMessageRecord{m})[0], nil
			}
		}
		return nothing, domain.NotFound("message")
	}
	// The reply is looked up first: one that settles in between is then read as settled.
	held, _ := pasuChatReplies.Load(string(id))
	reply, _ := held.(*pasuChatReply)
	view, err := message(r.Context())
	if err != nil {
		writeErr(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no") // the proxy in front must pass each piece on at once
	w.WriteHeader(http.StatusOK)
	out := http.NewResponseController(w)
	if out.Flush() != nil { // the page learns at once that it is connected
		return
	}
	send := func(event string, data any) bool {
		raw, err := json.Marshal(data)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw); err != nil {
			return false
		}
		return out.Flush() == nil
	}
	seen, doing := none, ""
	beat := time.NewTicker(domain.PasuChatStreamBeat)
	defer beat.Stop()
	for view.State == "pending" {
		var news <-chan struct{}
		settled := false
		if reply != nil {
			var piece string
			if piece, settled, news = reply.since(seen); piece != "" {
				if !send("delta", map[string]string{"text": piece}) {
					return
				}
				seen += len(piece)
			}
			if at := reply.busy(); at != doing {
				if doing = at; !send("doing", map[string]string{"text": at}) {
					return
				}
			}
		}
		if !settled {
			select {
			case <-news:
				continue
			case <-beat.C: // access can end while a long reply is written
			case <-r.Context().Done():
				return
			}
			if _, err := fmt.Fprint(w, ": still writing\n\n"); err != nil || out.Flush() != nil {
				return
			}
		}
		if view, err = message(r.Context()); err != nil {
			return
		}
		if settled {
			break
		}
	}
	if seen == none && view.Body != "" && !send("delta", map[string]string{"text": view.Body}) {
		return
	}
	send("done", view)
}

// pasuChatControls names the settings that a model takes on its connection.
func pasuChatControls(c inference.Connection, model string) []string {
	return append([]string{}, doctender.Controls(c, model)...)
}

// warmPasuChat gets the program behind a connection going while the person is still
// typing. It asks the provider nothing.
func (a *App) warmPasuChat(ctx context.Context, connectionID, system string) {
	if connectionID == "" || a.harness == nil {
		return
	}
	registry, err := a.pickerRegistry(ctx)
	if err != nil {
		return
	}
	for _, c := range registry.Connections {
		if c.ID != connectionID || !c.Enabled || c.Provider != inference.Harness {
			continue
		}
		a.bgMu.Lock()
		if !a.bgClosed {
			late, cancel := context.WithTimeout(context.WithoutCancel(ctx), domain.HarnessStart)
			stop := context.AfterFunc(a.recoveryCtx, cancel)
			spawn(&a.recoveryWG, func() {
				defer cancel()
				defer stop()
				if err := a.harness.Warm(late, c.EndpointID, doctender.SystemText(system)); err != nil && !errors.Is(err, harness.ErrSignedOut) {
					log.Printf("core: the program for an AI connection did not start ahead of time: %v", err)
				}
			})
		}
		a.bgMu.Unlock()
	}
}
