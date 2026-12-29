package core

import (
	"context"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/access"
	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// What a person needs to find a conversation again: its name, a search over what was said,
// and a trash that gives back what was deleted.

// pasuChatTitle is a conversation's name. One from before names were kept takes it from its
// first message, as a new one does.
func pasuChatTitle(rec pasuChatRecord) string {
	if rec.Title != "" {
		return rec.Title
	}
	return pasuChatTitleOf(rec.Messages)
}

// pasuChatTitleOf names a conversation after the start of its first message, cut between words.
func pasuChatTitleOf(messages []pasuChatMessageRecord) string {
	for _, m := range messages {
		if m.Role != "user" {
			continue
		}
		title := ""
		for _, word := range strings.Fields(m.Body) {
			next := strings.TrimSpace(title + " " + word)
			if len([]rune(next)) > domain.PasuChatAutoTitleChars {
				if title == "" {
					title = string([]rune(word)[:domain.PasuChatAutoTitleChars])
				}
				return title + "…"
			}
			title = next
		}
		if title != "" {
			return title
		}
	}
	return ""
}

// pasuChatMatterName reads the name of a matter that the caller has already been let into. It
// is empty for office conversations.
func (a *App) pasuChatMatterName(ctx context.Context, matterID string) string {
	if matterID == "" {
		return ""
	}
	var name string
	if err := audit.Conn(ctx, a.Pool).QueryRowContext(ctx, `SELECT name FROM matters WHERE id=$1`, matterID).Scan(&name); err != nil {
		return "Linked matter"
	}
	return name
}

// pasuChatSearch is the words of a search. All of them must be found, in any order.
type pasuChatSearch []string

func pasuChatSearchOf(raw string) (pasuChatSearch, error) {
	if len([]rune(raw)) > domain.PasuChatSearchMaxChars {
		return nil, domain.Invalid("q", "search for fewer words")
	}
	return strings.Fields(strings.ToLower(raw)), nil
}

func (s pasuChatSearch) found(in ...string) bool {
	if len(s) == 0 {
		return true
	}
	text := strings.ToLower(strings.Join(in, "\n"))
	for _, word := range s {
		if !strings.Contains(text, word) {
			return false
		}
	}
	return true
}

func pasuChatBodies(rec pasuChatRecord) []string {
	out := make([]string, 0, len(rec.Messages))
	for _, m := range rec.Messages {
		out = append(out, m.Body)
	}
	return out
}

// pasuChatConversationTrash moves a conversation to its owner's trash. A reply still being
// written is stopped. Transcripts already filed stay in the files.
func (a *App) pasuChatConversationTrash(w http.ResponseWriter, r *http.Request) {
	a.pasuChatSetTrashed(w, r, true)
}

func (a *App) pasuChatConversationRestore(w http.ResponseWriter, r *http.Request) {
	a.pasuChatSetTrashed(w, r, false)
}

func (a *App) pasuChatSetTrashed(w http.ResponseWriter, r *http.Request, trash bool) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	id := pasuID(r, "conversation_id")
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	// The same check as opening it: who may not see a conversation learns nothing here.
	rec, kind, err := a.pasuChatLoadRecordFrom(r.Context(), rows, p, id)
	if err != nil {
		writeErr(w, err)
		return
	}
	if kind != pasuChatOwner {
		if rec.TrashedAt != 0 {
			writeErr(w, domain.NotFound("conversation"))
			return
		}
		writeErr(w, domain.Forbidden("only the conversation owner can delete it"))
		return
	}
	var stopped []domain.ID
	_, err = rows.mutateAny(r.Context(), p.UserID, id, func(c *pasuChatRecord) ([]domain.ID, error) {
		stopped = nil
		if c.OwnerID != p.UserID {
			return nil, domain.Forbidden("only the conversation owner can delete it")
		}
		if trash == (c.TrashedAt != 0) {
			return nil, errPasuChatSkip
		}
		at := domain.UnixMicroUTC(a.now())
		if !trash {
			c.TrashedAt = 0
			c.Version++
			return nil, nil
		}
		for i := range c.Messages {
			if c.Messages[i].State == "pending" {
				c.Messages[i].State = "cancelled"
				c.Messages[i].UpdatedAt = at
				stopped = append(stopped, c.Messages[i].ID)
			}
		}
		c.TrashedAt = at
		c.Version++
		return nil, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	for _, msg := range stopped {
		if fn, ok := pasuChatRuns.Load(string(msg)); ok {
			fn.(context.CancelFunc)()
		}
	}
	pasuResult(w, map[string]any{"id": id, "trashed": trash}, nil)
}

// pasuChatStart answers what a new conversation begins with, before one exists: the model the
// administrator chose for chat, and whether this work may use it.
func (a *App) pasuChatStart(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	matter := r.URL.Query().Get("matter_id")
	if matter != "" {
		gate := access.Gate{Policy: a.Practice.Policy}
		if err := gate.VisibleMatter(r.Context(), p, domain.ID(matter)); err != nil {
			writeErr(w, domain.NotFound("matter"))
			return
		}
	}
	pasuResult(w, a.pasuChatDraftViewOf(r.Context(), p, pasuChatRecord{OwnerID: p.UserID, MatterID: matter}), nil)
}
