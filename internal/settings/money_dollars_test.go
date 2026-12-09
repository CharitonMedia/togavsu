package settings_test

import (
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/settings"
)

// TestEveryMoneySettingTakesDollarsOnTheAdminPage: each money setting shows and takes
// dollars on the admin form, whatever unit it stores.
func TestEveryMoneySettingTakesDollarsOnTheAdminPage(t *testing.T) {
	var prices settings.Definition
	for _, d := range settings.Definitions() {
		if d.Key == "ai.model_prices" {
			prices = d
		}
		if d.Kind != settings.KindCents {
			continue
		}
		stored, err := settings.ParsePlainForm(d, url.Values{"value": {"$175.00"}})
		if err != nil {
			t.Fatalf("%s: %v", d.Key, err)
		}
		if got := settings.MoneyInput(d, stored); got != "175.00" {
			t.Errorf("%s: $175.00 comes back as %q (stored %q)", d.Key, got, stored)
		}
	}
	// Model prices store cents per million tokens; the form shows and takes dollars.
	stored := `{"gpt":{"input":300,"output":1500},"mini":{"input":0.3,"output":1.25}}`
	shown := settings.ModelPricesDollars(stored)
	if shown != `{"gpt":{"input":3,"output":15},"mini":{"input":0.003,"output":0.0125}}` {
		t.Fatalf("shown = %s", shown)
	}
	back, err := settings.ParsePlainForm(prices, url.Values{"value": {shown}})
	if err != nil || !settings.SameValue(prices, back, stored) {
		t.Fatalf("round trip = %s %v", back, err)
	}
	if got := settings.DisplayPlain(prices, stored); !strings.Contains(got, "gpt: $3 in, $15 out per million tokens") {
		t.Fatalf("plain = %q", got)
	}
	for _, bad := range []string{`{"gpt":{"input":-1,"output":2}}`, `{"gpt":{"input":1}}`, `[1]`, `{"gpt":{"input":"x","output":1}}`} {
		if _, err := settings.ParsePlainForm(prices, url.Values{"value": {bad}}); err == nil || !strings.Contains(err.Error(), "dollars") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}
