package core

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// How the model is asked: what it is told before every message, and settings such as its
// temperature. The firm's words always go first and come from an administrator. After them
// go the chat's own, or the person's default when the chat has none.

const pasuChatDefaultsKey = pasuChatKeyPrefix + "defaults"

func pasuChatPersonDefaultsKey(id domain.ID) string { return pasuChatDefaultsKey + "." + string(id) }

// checkPasuChatSettings keeps out what no provider takes. A setting left alone is not sent,
// so the provider uses its own.
func checkPasuChatSettings(s harness.Settings) error {
	for _, f := range []struct {
		name     string
		value    *float64
		from, to float64
	}{
		{"temperature", s.Temperature, float64(none), domain.PasuChatTemperatureMax},
		{"top_p", s.TopP, float64(none), domain.PasuChatTopPMax},
		{"frequency_penalty", s.FrequencyPenalty, -domain.PasuChatPenaltyMax, domain.PasuChatPenaltyMax},
		{"presence_penalty", s.PresencePenalty, -domain.PasuChatPenaltyMax, domain.PasuChatPenaltyMax},
	} {
		if f.value != nil && !(*f.value >= f.from && *f.value <= f.to) {
			return domain.Invalid("settings."+f.name, "supply a number in this setting's range")
		}
	}
	for _, f := range []struct {
		name  string
		value *int
		to    int
	}{{"top_k", s.TopK, domain.PasuChatTopKMax}, {"max_tokens", s.MaxTokens, domain.PasuChatMaxTokensMax}} {
		if f.value != nil && (*f.value < oneTask || *f.value > f.to) {
			return domain.Invalid("settings."+f.name, "supply a whole number in this setting's range")
		}
	}
	if len(s.Stop) > domain.PasuChatStopMax {
		return domain.Invalid("settings.stop", "supply fewer stop words")
	}
	for _, word := range s.Stop {
		if word == "" || len([]rune(word)) > domain.PasuChatStopMaxChars {
			return domain.Invalid("settings.stop", "supply shorter stop words, and none that is empty")
		}
	}
	return nil
}

// pasuChatSettingsOver puts a chat's settings over the person's defaults, one by one.
func pasuChatSettingsOver(s, out harness.Settings) harness.Settings {
	if s.Temperature != nil {
		out.Temperature = s.Temperature
	}
	if s.TopP != nil {
		out.TopP = s.TopP
	}
	if s.TopK != nil {
		out.TopK = s.TopK
	}
	if s.MaxTokens != nil {
		out.MaxTokens = s.MaxTokens
	}
	if len(s.Stop) > none {
		out.Stop = s.Stop
	}
	if s.Seed != nil {
		out.Seed = s.Seed
	}
	if s.FrequencyPenalty != nil {
		out.FrequencyPenalty = s.FrequencyPenalty
	}
	if s.PresencePenalty != nil {
		out.PresencePenalty = s.PresencePenalty
	}
	return out
}

// pasuChatDefaults is what one person, or the firm, has set for every chat.
type pasuChatDefaults struct {
	SystemPrompt string           `json:"system_prompt"`
	Settings     harness.Settings `json:"settings"`
}

func pasuChatCleanPrompt(raw string) (string, error) {
	if len([]rune(raw)) > domain.PasuChatSystemPromptMaxChars {
		return "", domain.Invalid("system_prompt", "supply a shorter system prompt")
	}
	return strings.TrimSpace(raw), nil
}

func (s *pasuChatStore) getDefaults(ctx context.Context, key string) (pasuChatDefaults, error) {
	var out pasuChatDefaults
	raw, found, err := s.rows.Get(ctx, key)
	if err != nil || !found {
		return out, err
	}
	return out, json.Unmarshal([]byte(raw), &out)
}

func (s *pasuChatStore) putDefaults(ctx context.Context, actor domain.ID, key string, value pasuChatDefaults) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.rows.Transact(ctx, func(tx settings.Store) error {
		return tx.Put(ctx, key, string(raw), s.now(), actor)
	})
}

// pasuChatTuning is what one conversation asks of the model besides its question: the
// finished system prompt and the settings. Those that the model doesn't take are left out
// when it is asked.
func (a *App) pasuChatTuning(ctx context.Context, rec pasuChatRecord) (string, harness.Settings, error) {
	rows, err := a.pasuChatRows()
	if err != nil {
		return "", harness.Settings{}, err
	}
	firm, err := rows.getDefaults(ctx, pasuChatDefaultsKey)
	if err != nil {
		return "", harness.Settings{}, err
	}
	person, err := rows.getDefaults(ctx, pasuChatPersonDefaultsKey(rec.OwnerID))
	if err != nil {
		return "", harness.Settings{}, err
	}
	if rec.BotID != "" {
		// A bot is told who it is, in place of the person's default.
		readCtx, bots, err := a.pasuBotReadRows(ctx)
		if err != nil {
			return "", harness.Settings{}, err
		}
		bot, found, err := bots.getBot(readCtx, rec.BotID)
		if err != nil {
			return "", harness.Settings{}, err
		}
		if !found {
			return "", harness.Settings{}, domain.NotFound("bot")
		}
		return pasuChatFinishedPrompt(firm.SystemPrompt, "", pasuChatFinishedPrompt(pasuBotChatPrompt(bot), "", rec.SystemPrompt)), pasuChatSettingsOver(rec.Settings, person.Settings), nil
	}
	return pasuChatFinishedPrompt(firm.SystemPrompt, person.SystemPrompt, rec.SystemPrompt), pasuChatSettingsOver(rec.Settings, person.Settings), nil
}

// pasuChatFinishedPrompt joins the words that apply. Togavsu's own are for when nobody wrote any.
func pasuChatFinishedPrompt(firm, person, chat string) string {
	own := chat
	if own == "" {
		own = person
	}
	switch {
	case firm == "" && own == "":
		return pasuChatSystemPrompt
	case firm == "":
		return own
	case own == "":
		return firm
	}
	return firm + "\n\n" + own
}

type pasuChatDefaultsView struct {
	FirmPrompt   string           `json:"firm_system_prompt"`
	SystemPrompt string           `json:"system_prompt"`
	Settings     harness.Settings `json:"settings"`
	BuiltIn      string           `json:"built_in_system_prompt"`
	CanEditFirm  bool             `json:"can_edit_firm"`
}

func (a *App) pasuChatDefaultsView(ctx context.Context, p domain.Principal) (pasuChatDefaultsView, error) {
	rows, err := a.pasuChatRows()
	if err != nil {
		return pasuChatDefaultsView{}, err
	}
	firm, err := rows.getDefaults(ctx, pasuChatDefaultsKey)
	if err != nil {
		return pasuChatDefaultsView{}, err
	}
	person, err := rows.getDefaults(ctx, pasuChatPersonDefaultsKey(p.UserID))
	if err != nil {
		return pasuChatDefaultsView{}, err
	}
	return pasuChatDefaultsView{FirmPrompt: firm.SystemPrompt, SystemPrompt: person.SystemPrompt, Settings: person.Settings,
		BuiltIn: pasuChatSystemPrompt, CanEditFirm: pasuChatIsAdmin(p)}, nil
}

func (a *App) pasuChatDefaultsGet(w http.ResponseWriter, r *http.Request) {
	p, err := a.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if err := a.pasuChatGuard(r.Context(), p, false); err != nil {
		writeErr(w, err)
		return
	}
	view, err := a.pasuChatDefaultsView(r.Context(), p)
	pasuResult(w, view, err)
}

// pasuChatDefaultsPut sets what the caller's own chats begin with.
func (a *App) pasuChatDefaultsPut(w http.ResponseWriter, r *http.Request) {
	a.pasuChatDefaultsSave(w, r, func(p domain.Principal) (string, error) { return pasuChatPersonDefaultsKey(p.UserID), nil }, true)
}

// pasuChatFirmDefaultsPut sets what the model is told first in everyone's chats.
func (a *App) pasuChatFirmDefaultsPut(w http.ResponseWriter, r *http.Request) {
	a.pasuChatDefaultsSave(w, r, func(p domain.Principal) (string, error) {
		if !pasuChatIsAdmin(p) {
			return "", domain.Forbidden("only an administrator can set the firm's system prompt")
		}
		return pasuChatDefaultsKey, nil
	}, false)
}

func (a *App) pasuChatDefaultsSave(w http.ResponseWriter, r *http.Request, keyOf func(domain.Principal) (string, error), withSettings bool) {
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
	var in pasuChatDefaults
	fields, err := decodePasu(r, &in)
	if err != nil {
		writeErr(w, err)
		return
	}
	if _, given := fields["settings"]; given && !withSettings {
		writeErr(w, domain.Invalid("settings", "the firm sets a system prompt only"))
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
	rows, err := a.pasuChatRows()
	if err != nil {
		writeErr(w, err)
		return
	}
	pasuResult(w, map[string]any{"saved": true}, rows.putDefaults(r.Context(), p.UserID, key, in))
}
