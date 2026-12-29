package help

import (
	"strings"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// Setting is one firm setting as the guide explains it. The words are the settings
// registry's own, so the guide can't fall behind the Administrative page.
type Setting struct {
	Key   string
	Label string
	Group string
	// Text says what the setting does, its choices and its default.
	Text string
}

// settingsHeading heads the list of settings at the end of an admin tab's topic.
const settingsHeading = "Every setting on this tab"

func settingOf(d settings.Definition) Setting {
	text := []string{sentence(d.Help), sentence(d.More)}
	switch {
	case d.Kind == settings.KindBool:
		text = append(text, "It's on or off.")
	case len(d.Allowed) > 0:
		text = append(text, sentence("Choices: "+strings.Join(d.Allowed, ", ")))
	}
	switch {
	case d.Locked:
		text = append(text, "It's read only.")
	case strings.Contains(d.Help+d.More, "Default "): // the setting's own words say it
	case d.Default != "" && !d.Secret && !settings.AdvancedOnly(d) && !settings.HasAdvancedJSON(d) && settings.PlainOf(d) != settings.PlainNotifications:
		plain := strings.Join(strings.Fields(settings.DisplayPlain(d, d.Default)), " ")
		if d.Suffix != "" && !strings.HasSuffix(plain, d.Suffix) {
			if d.Suffix != "%" {
				plain += " "
			}
			plain += d.Suffix
		}
		text = append(text, sentence("Default: "+plain))
	}
	return Setting{Key: d.Key, Label: d.Label, Group: d.Group, Text: strings.Join(strings.Fields(strings.Join(text, " ")), " ")}
}

func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || strings.ContainsAny(s[len(s)-1:], ".!?") {
		return s
	}
	return s + "."
}

// addSettings puts each admin tab's settings on its topic, as a list at the end.
func (g *Guide) addSettings(defs []settings.Definition) {
	byTab := map[string][]Setting{}
	for _, d := range defs {
		byTab[d.Tab] = append(byTab[d.Tab], settingOf(d))
	}
	for c := range g.Chapters {
		for i := range g.Chapters[c].Topics {
			t := &g.Chapters[c].Topics[i]
			if t.Tab == "" || len(byTab[t.Tab]) == 0 {
				continue
			}
			t.Settings = byTab[t.Tab]
			var b strings.Builder
			b.WriteString(t.Markdown + "\n\n### " + settingsHeading + "\n")
			for _, s := range t.Settings {
				b.WriteString("- **" + s.Label + ":** " + s.Text + "\n")
			}
			t.Markdown = strings.TrimSpace(b.String())
			g.byID[t.ID] = *t
		}
	}
}
