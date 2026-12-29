package core

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Saved prompts are messages worth keeping: a person's own, and the firm's, which an
// administrator writes and everyone can use.

const pasuChatPromptsKey = pasuChatKeyPrefix + "prompts"

type pasuChatSavedPrompt struct {
	Title string `json:"title"`
	Text  string `json:"text"`
}

func pasuChatPersonPromptsKey(id domain.ID) string { return pasuChatPromptsKey + "." + string(id) }

func checkPasuChatPrompts(prompts []pasuChatSavedPrompt) error {
	if len(prompts) > domain.PasuChatPromptsMax {
		return domain.Invalid("prompts", "delete one that isn't used before you add another")
	}
	for i := range prompts {
		at := &prompts[i]
		at.Title, at.Text = strings.Join(strings.Fields(at.Title), " "), strings.TrimSpace(at.Text)
		if at.Title == "" || len([]rune(at.Title)) > domain.PasuChatPromptTitleMaxChars {
			return domain.Invalid("prompts", "give each prompt a short name")
		}
		if at.Text == "" || len([]rune(at.Text)) > domain.PasuChatTextMaxChars {
			return domain.Invalid("prompts", "write the words of each prompt, no longer than one message")
		}
	}
	return nil
}

func (s *pasuChatStore) getPrompts(ctx context.Context, key string) ([]pasuChatSavedPrompt, error) {
	out := []pasuChatSavedPrompt{}
	raw, found, err := s.rows.Get(ctx, key)
	if err != nil || !found {
		return out, err
	}
	return out, json.Unmarshal([]byte(raw), &out)
}

func (a *App) pasuChatPromptsGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	mine, err := rows.getPrompts(r.Context(), pasuChatPersonPromptsKey(p.UserID))
	if err != nil {
		writeErr(w, err)
		return
	}
	firm, err := rows.getPrompts(r.Context(), pasuChatPromptsKey)
	pasuResult(w, map[string]any{"prompts": mine, "firm": firm, "can_edit_firm": pasuChatIsAdmin(p)}, err)
}

// pasuChatPromptsPut takes the place of all of the caller's own prompts.
func (a *App) pasuChatPromptsPut(w http.ResponseWriter, r *http.Request) {
	a.pasuChatPromptsSave(w, r, func(p domain.Principal) (string, error) { return pasuChatPersonPromptsKey(p.UserID), nil })
}

// pasuChatFirmPromptsPut takes the place of all of the firm's prompts.
func (a *App) pasuChatFirmPromptsPut(w http.ResponseWriter, r *http.Request) {
	a.pasuChatPromptsSave(w, r, func(p domain.Principal) (string, error) {
		if !pasuChatIsAdmin(p) {
			return "", domain.Forbidden("only an administrator can change the firm's prompts")
		}
		return pasuChatPromptsKey, nil
	})
}

func (a *App) pasuChatPromptsSave(w http.ResponseWriter, r *http.Request, keyOf func(domain.Principal) (string, error)) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, true); err != nil {
		writeErr(w, err)
		return
	}
	key, err := keyOf(p)
	if err != nil {
		writeErr(w, err)
		return
	}
	var in struct {
		Prompts []pasuChatSavedPrompt `json:"prompts"`
	}
	fields, err := decodePasu(r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, given := fields["prompts"]; !given {
		writeErr(w, domain.Invalid("prompts", "supply the whole list"))
		return
	}
	if err := checkPasuChatPrompts(in.Prompts); err != nil {
		writeErr(w, err)
		return
	}
	raw, err := json.Marshal(in.Prompts)
	if err != nil {
		writeErr(w, err)
		return
	}
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	pasuResult(w, map[string]any{"saved": true}, rows.rows.Transact(r.Context(), func(tx settings.Store) error {
		return tx.Put(r.Context(), key, string(raw), rows.now(), p.UserID)
	}))
}
