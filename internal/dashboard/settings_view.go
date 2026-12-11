package dashboard

import (
	"fmt"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// templateDict builds a map for nested admin templates (settings-fields).
func templateDict(values ...any) (map[string]any, error) {
	if len(values)%2 != 0 {
		return nil, fmt.Errorf("dict needs even args")
	}
	out := make(map[string]any, len(values)/2)
	for i := 0; i < len(values); i += 2 {
		key, ok := values[i].(string)
		if !ok {
			return nil, fmt.Errorf("dict keys must be strings")
		}
		out[key] = values[i+1]
	}
	return out, nil
}

func buildSettingRow(e settings.Entry, byKey map[string]settings.Entry, presetColors map[string]string) settingRow {
	row := settingRow{
		Entry:         e,
		Changed:       e.Overridden && e.Value != e.Default,
		Plain:         settings.PlainOf(e.Definition),
		DefaultPlain:  settings.DisplayPlain(e.Definition, e.Default),
		ValuePlain:    settings.DisplayPlain(e.Definition, e.Value),
		ReadOnlyPlain: settings.HasAdvancedJSON(e.Definition),
	}
	if !e.Secret {
		row.Shown = e.Value
	}
	row.OffChoice = offChoiceLabel(e)
	switch row.Plain {
	case settings.PlainDuration:
		var n int64
		n, row.Unit, _ = settings.DurationParts(e.Value)
		row.Amount = fmt.Sprint(n)
	case settings.PlainBytes:
		var n int64
		n, row.Unit, _ = settings.BytesParts(e.Value)
		row.Amount = fmt.Sprint(n)
	case settings.PlainMoney:
		row.Money = settings.MoneyInput(e.Definition, e.Value)
	case settings.PlainModelPrices:
		// The setting stores cents; the admin page shows and takes dollars.
		row.Value = settings.ModelPricesDollars(e.Value)
	case settings.PlainLines, settings.PlainCaseExamples, settings.PlainRetry:
		row.Lines, _ = settings.FormatLinesPlain(e.Value)
		if row.Plain == settings.PlainRetry {
			row.Lines, _ = settings.FormatRetryPlain(e.Value)
		}
	case settings.PlainNotifications:
		row.Notify = settings.NotifyRows(e.Value)
	case settings.PlainColors:
		row.Colors = settings.ColorRows(e.Value, presetColors)
	case settings.PlainNaming:
		row.NamingSample = settings.NamingSample(e.Value)
	}
	if e.Key == "practice.case_number_examples" {
		pat := byKey["practice.case_number_patterns"]
		row.CustomPatterns = !settings.PatternsMatchExamples(e.Value, pat.Value)
	}
	return row
}

// offChoiceLabel is the label for a choice list's stored value that is none of its
// choices, or "" when the value is one of them (or the list's None, when it has one).
func offChoiceLabel(e settings.Entry) string {
	if len(e.Allowed) == 0 || e.Secret || (e.Optional && e.Value == "") || slices.Contains(e.Allowed, e.Value) {
		return ""
	}
	if strings.TrimSpace(e.Value) == "" {
		return "Not set, pick one"
	}
	return e.Value + " isn't a choice, pick one"
}

func advancedHelp(key string) string {
	switch key {
	case "ai.model_prices":
		return `JSON object of model name to {"input": dollars, "output": dollars} per million tokens, such as {"gpt-6.1-sol": {"input": 3, "output": 15}}.`
	case "ai.task_overrides":
		return `JSON object of task name to provider and model fields.`
	default:
		return ""
	}
}
