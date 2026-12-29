package core

import (
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
)

func TestPasuChatFinishedPrompt(t *testing.T) {
	for _, c := range []struct{ firm, person, chat, want string }{
		{"", "", "", pasuChatSystemPrompt},
		{"Firm.", "", "", "Firm."},
		{"", "Mine.", "", "Mine."},
		{"", "Mine.", "This chat.", "This chat."},
		{"Firm.", "Mine.", "", "Firm.\n\nMine."},
		{"Firm.", "Mine.", "This chat.", "Firm.\n\nThis chat."},
	} {
		if got := pasuChatFinishedPrompt(c.firm, c.person, c.chat); got != c.want {
			t.Errorf("%+v gives %q", c, got)
		}
	}
}

func TestPasuChatSettingsBoundsAndOrder(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	n := func(v int) *int { return &v }
	good := harness.Settings{Temperature: f(0), TopP: f(1), TopK: n(1), MaxTokens: n(domain.PasuChatMaxTokensMax), Stop: []string{"END"}, Seed: n(-4), FrequencyPenalty: f(-2), PresencePenalty: f(2)}
	if err := checkPasuChatSettings(good); err != nil {
		t.Fatal(err)
	}
	for i, bad := range []harness.Settings{
		{Temperature: f(2.1)}, {Temperature: f(-0.1)}, {TopP: f(1.1)}, {TopK: n(0)}, {MaxTokens: n(0)}, {FrequencyPenalty: f(3)},
		{Stop: []string{""}}, {Stop: []string{"a", "b", "c", "d", "e"}},
	} {
		if checkPasuChatSettings(bad) == nil {
			t.Errorf("case %d passes: %+v", i, bad)
		}
	}
	// A chat's own zero is a choice, and what it leaves alone comes from the person's defaults.
	got := pasuChatSettingsOver(harness.Settings{Temperature: f(0)}, harness.Settings{Temperature: f(1), Seed: n(7), Stop: []string{"END"}})
	if *got.Temperature != 0 || *got.Seed != 7 || len(got.Stop) != 1 || got.TopP != nil {
		t.Fatalf("got %+v", got)
	}
}
