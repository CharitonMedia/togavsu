package modules

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// Choice is one option of a picker.
type Choice struct {
	Value string `json:"value"`
	Label string `json:"label"`
	On    bool   `json:"-"`
}

// Kinds of field on a module's settings page, beside the manifest's own types.
const (
	fieldBool     = "bool"
	fieldSelect   = "select"
	fieldChecks   = "checks"
	fieldUser     = "user"
	fieldUsers    = "users"
	fieldAreas    = "area_billing"
	fieldText     = "text"
	fieldHour     = "hour"
	fieldWeekdays = "weekdays"
	fieldJSONList = "lines_json"
	fieldCommas   = "lines_comma"
	fieldSemis    = "lines_semi"
)

// SettingField is one setting as the module's page draws it.
type SettingField struct {
	SettingValue
	Label, Help, Kind, Suffix string
	Choices                   []Choice
	// Rows are the practice areas of an area_billing field; On means flat fee.
	Rows []Choice
	// Saved is true when a secret has a value. The value itself is never here.
	Saved bool
	// Missing is true when the module can't be used until this is filled in.
	Missing bool
}

// SettingGroup is a titled set of fields.
type SettingGroup struct {
	Title, Hint string
	Fields      []SettingField
}

// SettingsForm is a module's settings laid out for its page. Fine is the part few firms
// change, drawn closed.
type SettingsForm struct {
	Groups []SettingGroup
	Fine   []SettingField
	// Missing counts the fields still to fill in.
	Missing int
}

// NewSettingsForm lays out values with the catalog's words. people are the active staff
// and areas the firm's practice areas, for the pickers.
func NewSettingsForm(module string, values []SettingValue, people, areas []Choice) SettingsForm {
	entry := CatalogFor(module)
	left := map[string]SettingValue{}
	for _, v := range values {
		left[v.Key] = v
	}
	var form SettingsForm
	lay := func(fields []catalogField) []SettingField {
		var out []SettingField
		for _, c := range fields {
			v, ok := left[c.Key]
			if !ok {
				continue // another version of the module
			}
			delete(left, c.Key)
			f := newField(c, v, people, areas)
			if f.Missing {
				form.Missing++
			}
			out = append(out, f)
		}
		return out
	}
	for _, g := range entry.Settings {
		if fields := lay(g.Fields); len(fields) > 0 {
			form.Groups = append(form.Groups, SettingGroup{Title: g.Title, Hint: g.Hint, Fields: fields})
		}
	}
	form.Fine = lay(entry.FineTuning)
	// What the catalog doesn't know keeps its manifest label, in the manifest's order.
	var rest []catalogField
	for _, v := range values {
		if _, ok := left[v.Key]; ok {
			rest = append(rest, catalogField{Key: v.Key, Label: v.SettingSpec.Label})
		}
	}
	if fields := lay(rest); len(fields) > 0 {
		title := "Settings"
		if len(form.Groups) > 0 {
			title = "More settings"
		}
		form.Groups = append(form.Groups, SettingGroup{Title: title, Fields: fields})
	}
	return form
}

func newField(c catalogField, v SettingValue, people, areas []Choice) SettingField {
	f := SettingField{SettingValue: v, Label: c.Label, Help: c.Help, Kind: c.Kind, Suffix: c.Suffix}
	if v.Secret {
		f.Saved, f.Value = v.Value != "", ""
	}
	f.Missing = v.Required && v.Value == ""
	pick := func(from []Choice, chosen ...string) []Choice {
		out := []Choice{}
		for _, ch := range from {
			ch.On = slices.Contains(chosen, ch.Value)
			out = append(out, ch)
		}
		// A stored value no longer on the list stays, so saving the page can't drop it.
		for _, val := range chosen {
			if val != "" && !slices.ContainsFunc(from, func(ch Choice) bool { return ch.Value == val }) {
				label := val
				if c.Kind == fieldUser || c.Kind == fieldUsers {
					label = "Someone no longer active"
				}
				out = append(out, Choice{Value: val, Label: label, On: true})
			}
		}
		return out
	}
	switch {
	case f.Kind == fieldUser:
		f.Choices = append([]Choice{{Label: "Choose a person", On: f.Value == ""}}, pick(people, f.Value)...)
	case f.Kind == fieldUsers:
		f.Choices = pick(people, splitList(f.Value, ",")...)
	case f.Kind == fieldChecks:
		f.Choices = pick(c.Options, splitList(f.Value, ",")...)
	case f.Kind == fieldWeekdays:
		var days []Choice
		for i, name := range strings.Fields("Monday Tuesday Wednesday Thursday Friday Saturday Sunday") {
			days = append(days, Choice{Value: strconv.Itoa(i + one), Label: name})
		}
		f.Choices = pick(days, splitList(f.Value, ",")...)
	case f.Kind == fieldHour:
		var hours []Choice
		half := two * (two + two + two)
		for h := range half + half {
			label := strconv.Itoa((h+half-one)%half+one) + " AM"
			if h >= half {
				label = strings.TrimSuffix(label, "AM") + "PM"
			}
			hours = append(hours, Choice{Value: strconv.Itoa(h), Label: label})
		}
		f.Choices = pick(hours, f.Value)
	case f.Kind == fieldAreas:
		stored := map[string]string{}
		if json.Unmarshal([]byte(f.Value), &stored) != nil {
			f.Kind = fieldText // not a map any more: show what is there
			break
		}
		for _, area := range areas {
			area.On = stored[area.Value] == "flat"
			f.Rows = append(f.Rows, area)
		}
	case f.Kind == fieldJSONList:
		var list []string
		if json.Unmarshal([]byte(f.Value), &list) != nil && f.Value != "" {
			f.Kind = fieldText
			break
		}
		f.Value = strings.Join(list, "\n")
	case f.Kind == fieldCommas:
		f.Value = strings.Join(splitList(f.Value, ","), "\n")
	case f.Kind == fieldSemis:
		f.Value = strings.Join(splitList(f.Value, ";"), "\n")
	case f.Kind != "":
	case v.Type == "bool":
		on, _ := strconv.ParseBool(f.Value)
		f.Kind, f.Value = fieldBool, strconv.FormatBool(on)
	case v.Type == "enum":
		f.Kind = fieldSelect
		options := c.Options
		if len(options) != len(v.Options) {
			options = nil
			for _, o := range v.Options {
				options = append(options, Choice{Value: o, Label: o})
			}
		}
		f.Choices = pick(options, f.Value)
	}
	return f
}

// DecodeSettings turns the page's form back into stored values. A field is read only when
// the form sent it or its marker, and a secret left empty keeps what is stored.
func DecodeSettings(module string, values []SettingValue, people, areas []Choice, form url.Values) map[string]string {
	out := map[string]string{}
	laid := NewSettingsForm(module, values, people, areas)
	fields := slices.Clone(laid.Fine)
	for _, g := range laid.Groups {
		fields = append(fields, g.Fields...)
	}
	for _, f := range fields {
		name := "setting:" + f.Key
		if !form.Has(name) && !slices.Contains(form["field"], f.Key) {
			continue
		}
		v := strings.ReplaceAll(form.Get(name), "\r\n", "\n")
		switch f.Kind {
		case fieldUsers, fieldChecks, fieldWeekdays:
			v = strings.Join(form[name], ",")
		case fieldCommas:
			v = strings.Join(splitList(v, "\n"), ",")
		case fieldSemis:
			v = strings.Join(splitList(v, "\n"), ";")
		case fieldJSONList:
			raw, _ := json.Marshal(append([]string{}, splitList(v, "\n")...))
			v = string(raw)
		case fieldAreas:
			stored := map[string]string{}
			_ = json.Unmarshal([]byte(f.Value), &stored)
			for _, row := range f.Rows {
				delete(stored, row.Value)
				if form.Get(name+":"+row.Value) == "flat" {
					stored[row.Value] = "flat"
				}
			}
			raw, _ := json.Marshal(stored)
			v = string(raw)
		case fieldBool:
			// A browser sends nothing at all for a switch that is off.
			v = strconv.FormatBool(v == "true")
		case fieldText:
		default:
			v = strings.TrimSpace(v)
		}
		if f.Secret && v == "" {
			continue
		}
		// Only what changed is saved, so the audit log holds only real changes.
		if stored := values[slices.IndexFunc(values, func(s SettingValue) bool { return s.Key == f.Key })]; !f.Secret && sameSetting(f, stored.Value, v) {
			continue
		}
		out[f.Key] = v
	}
	return out
}

// sameSetting compares a stored value with the page's, past spacing the form can't keep.
func sameSetting(f SettingField, stored, sent string) bool {
	switch f.Kind {
	case fieldCommas, fieldUsers, fieldChecks, fieldWeekdays:
		return slices.Equal(splitList(stored, ","), splitList(sent, ","))
	case fieldSemis:
		return slices.Equal(splitList(stored, ";"), splitList(sent, ";"))
	case fieldJSONList, fieldAreas:
		var a, b any
		if json.Unmarshal([]byte(stored), &a) != nil || json.Unmarshal([]byte(sent), &b) != nil {
			return stored == sent
		}
		x, _ := json.Marshal(a)
		y, _ := json.Marshal(b)
		return string(x) == string(y)
	case fieldBool:
		a, _ := strconv.ParseBool(stored)
		b, _ := strconv.ParseBool(sent)
		return a == b
	}
	return stored == sent
}

func splitList(v, sep string) []string {
	var out []string
	for _, part := range strings.Split(v, sep) {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
