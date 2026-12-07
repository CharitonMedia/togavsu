package dashboard

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

// definitionOf returns the registry entry for key.
func definitionOf(key string) (settings.Definition, bool) {
	for _, d := range settings.Definitions() {
		if d.Key == key {
			return d, true
		}
	}
	return settings.Definition{}, false
}

// formSettingValue turns one setting's admin form fields (value, or amount and unit,
// or a checkbox grid) into its stored value. plain names the editor the page drew.
func formSettingValue(def settings.Definition, form url.Values) (string, error) {
	if plain := form.Get("plain"); plain != "" && plain != settings.PlainRaw && plain != settings.PlainAdvancedOnly {
		return settings.ParsePlainForm(def, form)
	}
	value := form.Get("value")
	if form.Get("kind") == settings.KindBool && value == "" {
		value = "false"
	}
	return value, nil
}

// settingFields picks one setting's fields out of the tab form, where each field
// name starts with the setting key and a colon ("billing.payment_terms_days:value").
func settingFields(form url.Values, key string) url.Values {
	prefix := key + ":"
	out := url.Values{}
	for name, vals := range form {
		if rest, ok := strings.CutPrefix(name, prefix); ok {
			out[rest] = vals
		}
	}
	return out
}

// settingMessage is the plain sentence shown next to a refused field.
func settingMessage(key string, err error) string {
	var api *domain.APIError
	if errors.As(settingErr(key, err), &api) {
		return api.Message
	}
	return "That value could not be saved."
}

// settingsSavePost saves one admin tab's settings form. Only fields whose value changed
// are saved. Every changed value is checked before any is written; if one is refused,
// nothing is saved and the tab is drawn again with the typed values and a message next
// to each refused field. Each saved change is audited with its old and new value.
func (h *Handler) settingsSavePost(w http.ResponseWriter, r *http.Request, p domain.Principal) (string, string, any, error) {
	if err := admin(p); err != nil {
		return "", "", nil, err
	}
	if err := r.ParseForm(); err != nil {
		return "", "", nil, domain.Invalid("form", "The settings form could not be read.")
	}
	ctx := r.Context()
	back := adminBack(r)
	tab := r.PostForm.Get("tab")
	entries, err := h.Svc.d.Settings.List(ctx)
	if err != nil {
		return "", "", nil, err
	}
	byKey := map[string]settings.Entry{}
	for _, e := range entries {
		byKey[e.Key] = e
	}
	fieldErrs := map[string]string{}
	typed := map[string]string{} // stored form of each changed value, to draw again on a refusal
	var updates []settings.Update
	seen := map[string]bool{}
	for _, key := range r.PostForm["keys"] {
		e, ok := byKey[key]
		if !ok || e.Tab != tab || seen[key] {
			continue
		}
		seen[key] = true
		if e.Locked {
			continue
		}
		fields := settingFields(r.PostForm, key)
		// A secret, or examples hidden behind custom patterns, shows an empty box; left
		// empty it keeps what is stored.
		if fields.Get("keep_blank") != "" && strings.TrimSpace(fields.Get("value")) == "" {
			continue
		}
		value, err := formSettingValue(e.Definition, fields)
		if err != nil {
			fieldErrs[key] = settingMessage(key, err)
			continue
		}
		current := e.Value
		if e.Secret {
			if current, err = h.Svc.d.Settings.Get(ctx, key); err != nil {
				return "", "", nil, err
			}
		}
		if settings.SameValue(e.Definition, value, current) {
			continue
		}
		updates = append(updates, settings.Update{Key: key, Value: value})
		if !e.Secret {
			typed[key] = value
		}
	}
	var changes []settings.Change
	if len(fieldErrs) == 0 && len(updates) > 0 {
		changes, err = h.Svc.d.Settings.SetMany(ctx, updates, p)
		var refused settings.FieldErrors
		switch {
		case errors.As(err, &refused):
			for key, ferr := range refused {
				fieldErrs[key] = settingMessage(key, ferr)
			}
		case err != nil:
			http.Redirect(w, r, withParam(back, "error", settingMessage("", err)), http.StatusSeeOther)
			return "", "", nil, nil
		}
	}
	if len(fieldErrs) > 0 {
		return h.settingsRefused(w, r, p, tab, fieldErrs, typed, byKey)
	}
	http.Redirect(w, r, withParam(back, "notice", savedNotice(changes)), http.StatusSeeOther)
	return "", "", nil, nil
}

// savedNotice names what one Save changed, with each old and new value.
func savedNotice(changes []settings.Change) string {
	if len(changes) == 0 {
		return "No changes to save."
	}
	parts := make([]string, len(changes))
	for i, c := range changes {
		parts[i] = fmt.Sprintf("%s: %s → %s", settings.LabelOf(c.Key), c.Old, c.New)
	}
	return "Saved " + strings.Join(parts, "; ") + "."
}

// settingsRefused draws the tab again after a refused Save: the values the admin typed
// stay in their fields, and each refused field carries its reason.
func (h *Handler) settingsRefused(w http.ResponseWriter, r *http.Request, p domain.Principal, tab string, fieldErrs, typed map[string]string, byKey map[string]settings.Entry) (string, string, any, error) {
	q := url.Values{"tab": {tab}, "error": {"Nothing was saved. Fix the settings marked below, then save again."}}
	for key := range fieldErrs {
		if e, ok := byKey[key]; ok && (settings.AdvancedOnly(e.Definition) || settings.HasAdvancedJSON(e.Definition)) {
			q.Set("advanced", "1")
		}
	}
	r.URL.RawQuery = q.Encode()
	name, title, page, err := h.adminPage(w, r, p)
	if err != nil {
		return "", "", nil, err
	}
	v, ok := page.(adminView)
	if !ok {
		return name, title, page, nil
	}
	mark := func(rows []settingRow) {
		for i := range rows {
			row := &rows[i]
			if value, ok := typed[row.Key]; ok && row.Plain != settings.PlainColors {
				shown := buildSettingRow(settings.Entry{Definition: row.Definition, Value: value, Overridden: row.Overridden, SecretSet: row.SecretSet}, byKey, nil)
				shown.ProcessorChoices, shown.ReadOnlyPlain, shown.AdvancedHelp = row.ProcessorChoices, row.ReadOnlyPlain, row.AdvancedHelp
				shown.Changed, shown.DefaultPlain = row.Changed, row.DefaultPlain
				*row = shown
			}
			row.Error = fieldErrs[row.Key]
		}
	}
	mark(v.Settings)
	mark(v.Advanced)
	return name, title, v, nil
}
