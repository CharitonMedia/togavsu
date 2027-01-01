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
	return "Togavsu couldn't save that value. Check it, then save again."
}

// settingsSavePost saves one admin tab's settings form. Only fields whose value changed
// are saved. Every changed value is checked before any is written; if one is refused,
// the tab is drawn again with the typed values and a message next to each refused field,
// and only the keys and passwords are saved, because their boxes come back empty. Each
// saved change is audited with its old and new value.
func (h *Handler) settingsSavePost(w http.ResponseWriter, r *http.Request, p domain.Principal) (string, string, any, error) {
	if err := admin(p); err != nil {
		return "", "", nil, err
	}
	if err := r.ParseForm(); err != nil {
		return "", "", nil, domain.Invalid("form", "Togavsu couldn't read the settings form. Reload the page and try again.")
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
	typed := map[string]string{}      // stored form of each changed value, to draw again on a refusal
	posted := map[string]url.Values{} // fields as typed, for editors drawn from them on a refusal
	baseline := map[string]string{}   // stored value a refused field's form is drawn against next time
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
			if !e.Secret {
				posted[key] = fields
			}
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
		// The form posts every field on the tab. A field still holding the value the
		// page was drawn with was not touched, so it keeps whatever is stored now,
		// even if someone else changed it since. A field the admin did change, whose
		// stored value also moved since the page was drawn, is refused so the newer
		// value is not overwritten unseen.
		if shown, ok := fields["shown"]; ok && !e.Secret {
			if settings.SameValue(e.Definition, value, shown[0]) {
				continue
			}
			if !settings.SameValue(e.Definition, shown[0], current) {
				fieldErrs[key] = "Someone else changed this setting after you opened the page. It now reads " + settings.DisplayPlain(e.Definition, current) + ". Check it, then save again."
				posted[key] = fields
				baseline[key] = current
				continue
			}
		}
		updates = append(updates, settings.Update{Key: key, Value: value})
		if !e.Secret {
			typed[key] = value
			posted[key] = fields
		}
	}
	var changes []settings.Change
	switch {
	case len(updates) == 0:
	case len(fieldErrs) > 0:
		// Some fields could not be read, so nothing is written; the rest are still
		// checked so every refused field carries its reason in one pass.
		err = h.Svc.d.Settings.Check(ctx, updates)
	default:
		changes, err = h.Svc.d.Settings.SetMany(ctx, updates, p)
	}
	if err != nil {
		var refused settings.FieldErrors
		if !errors.As(err, &refused) {
			http.Redirect(w, r, withParam(back, "error", settingMessage("", err)), http.StatusSeeOther)
			return "", "", nil, nil
		}
		for key, ferr := range refused {
			fieldErrs[key] = settingMessage(key, ferr)
		}
	}
	if len(fieldErrs) > 0 {
		for key, fields := range posted {
			if _, ok := baseline[key]; !ok {
				if shown, ok := fields["shown"]; ok {
					baseline[key] = shown[0]
				}
			}
		}
		notice, err := h.refusedNotice(r, p, seen, updates, fieldErrs, byKey)
		if err != nil {
			return "", "", nil, err
		}
		return h.settingsRefused(w, r, p, tab, notice, fieldErrs, typed, posted, baseline, byKey)
	}
	http.Redirect(w, r, withParam(back, "notice", savedNotice(changes)), http.StatusSeeOther)
	return "", "", nil, nil
}

// savedNotice names what one Save changed, with each old and new value written the
// way the page shows it ("$175.00 → $200.00", "12 hours"). A secret is only named, and a
// JSON setting is named without its values, which can be long.
func savedNotice(changes []settings.Change) string {
	if len(changes) == 0 {
		return "No changes to save."
	}
	parts := make([]string, len(changes))
	for i, c := range changes {
		label := settings.MessageLabel(c.Key)
		def, ok := definitionOf(c.Key)
		switch {
		case !ok || def.Kind == settings.KindJSON:
			parts[i] = label + " changed"
		case c.Redacted:
			parts[i] = label
		default:
			parts[i] = fmt.Sprintf("%s: %s → %s", label, settings.DisplayPlain(def, c.Old), settings.DisplayPlain(def, c.New))
		}
	}
	return "Saved " + strings.Join(parts, "; ") + "."
}

// refusedNotice says what happened to a Save with a refused field: which boxes to fix, and
// what became of the keys and passwords typed beside them. Those are saved on their own,
// because the page never shows one again and the admin would have to fetch it once more.
func (h *Handler) refusedNotice(r *http.Request, p domain.Principal, seen map[string]bool, updates []settings.Update, fieldErrs map[string]string, byKey map[string]settings.Entry) (string, error) {
	var fix, secrets []string
	var keep []settings.Update
	for _, key := range r.PostForm["keys"] {
		if seen[key] && fieldErrs[key] != "" {
			fix = append(fix, settings.MessageLabel(key))
		}
		seen[key] = false
	}
	for _, u := range updates {
		if byKey[u.Key].Secret && fieldErrs[u.Key] == "" {
			keep, secrets = append(keep, u), append(secrets, settings.MessageLabel(u.Key))
		}
	}
	box := "the box"
	if len(fix) != oneBox {
		box = "the boxes"
	}
	again := "Fix " + andList(fix) + ", " + box + " marked below, then save again."
	if len(keep) == 0 {
		return "Nothing was saved. " + again, nil
	}
	if _, err := h.Svc.d.Settings.SetMany(r.Context(), keep, p); err != nil {
		return "", err
	}
	return "Saved " + andList(secrets) + ". Nothing else was saved. " + again, nil
}

const oneBox = int(0) + 1

// keepTyped puts back what the admin typed after a refused Save. The color and
// notification editors are drawn again from their posted fields, since their stored
// form is rebuilt from presets and kinds the form does not carry. Any other field is
// put back only when its value could not be read ("$12.345", "abc"), so the refused
// text stays in front of them next to the reason; a readable one is already drawn
// from its parsed value.
func keepTyped(row *settingRow, fields url.Values, readable bool) {
	switch row.Plain {
	case settings.PlainColors:
		for i := range row.Colors {
			c := &row.Colors[i]
			if mode := fields.Get("color_" + c.Key + "_mode"); mode != "" {
				c.Custom = mode == "custom"
			}
			if v := fields.Get("color_" + c.Key); v != "" {
				c.Value = v
			}
		}
		return
	case settings.PlainNotifications:
		for i := range row.Notify {
			n := &row.Notify[i]
			n.Email = n.EmailRequired || fields.Get(n.Kind+".email") != ""
			n.InApp = fields.Get(n.Kind+".in_app") != ""
		}
		return
	}
	if readable {
		return
	}
	switch row.Plain {
	case settings.PlainDuration, settings.PlainBytes:
		row.Amount, row.Unit = fields.Get("amount"), fields.Get("unit")
	case settings.PlainMoney:
		row.Money = fields.Get("value")
	case settings.PlainLines, settings.PlainCaseExamples, settings.PlainRetry:
		row.Lines = fields.Get("value")
	default:
		row.Value = fields.Get("value")
	}
}

// settingsRefused draws the tab again after a refused Save: the values the admin typed
// stay in their fields, and each refused field carries its reason.
func (h *Handler) settingsRefused(w http.ResponseWriter, r *http.Request, p domain.Principal, tab, notice string, fieldErrs, typed map[string]string, posted map[string]url.Values, baseline map[string]string, byKey map[string]settings.Entry) (string, string, any, error) {
	q := url.Values{"tab": {tab}, "error": {notice}}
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
			base := row.Shown
			if b, ok := baseline[row.Key]; ok {
				base = b
			}
			if value, ok := typed[row.Key]; ok && row.Plain != settings.PlainColors {
				shown := buildSettingRow(settings.Entry{Definition: row.Definition, Value: value, Overridden: row.Overridden, SecretSet: row.SecretSet}, byKey, nil)
				shown.ProcessorChoices, shown.ReadOnlyPlain, shown.AdvancedHelp = row.ProcessorChoices, row.ReadOnlyPlain, row.AdvancedHelp
				shown.Changed, shown.DefaultPlain = row.Changed, row.DefaultPlain
				*row = shown
			}
			if fields, ok := posted[row.Key]; ok {
				_, readable := typed[row.Key]
				keepTyped(row, fields, readable)
			}
			row.Error = fieldErrs[row.Key]
			if !row.Secret {
				row.Shown = base
			}
		}
	}
	mark(v.Settings)
	mark(v.Advanced)
	return name, title, v, nil
}
