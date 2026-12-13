package settings_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/settings"
)

func TestDeriveCasePattern(t *testing.T) {
	cases := []struct {
		example string
		want    string
	}{
		{"23AR-CV00825", domain.DefaultCasePattern},
		{" 23AR-CV00825 ", domain.DefaultCasePattern},
		{"24JE-DR01234", `^\d{2}[A-Z]{2}-[A-Z]{2}\d+$`},
		{"2026-CV-1", `^\d{4}-[A-Z]{2}-\d+$`},
		{"AB12", `^[A-Z]{2}\d+$`},
		{"12", `^\d+$`},
	}
	for _, tc := range cases {
		got, err := settings.DeriveCasePattern(tc.example)
		if err != nil {
			t.Fatalf("%q: %v", tc.example, err)
		}
		if got != tc.want {
			t.Fatalf("%q: got %q want %q", tc.example, got, tc.want)
		}
	}
}

func TestDeriveCasePatternRefuses(t *testing.T) {
	cases := []struct {
		example string
		substr  string
	}{
		{"", "empty"},
		{"   ", "empty"},
		{"ABCDEF", "no digit"},
		{strings.Repeat("1", 41), "longer than 40"},
	}
	for _, tc := range cases {
		_, err := settings.DeriveCasePattern(tc.example)
		if err == nil || !strings.Contains(err.Error(), tc.substr) {
			t.Fatalf("%q: want error containing %q, got %v", tc.example, tc.substr, err)
		}
	}
}

// Lengths count characters, not bytes: an example of 40 characters or fewer with
// non-ASCII separators is accepted, and one of 41 is refused.
func TestDeriveCasePatternCountsCharacters(t *testing.T) {
	cases := []struct {
		example string
		want    string
	}{
		{"2026–CV–12", "^\\d{4}–[A-Z]{2}–\\d+$"},
		{strings.Repeat("§", 38) + "-1", "^" + strings.Repeat("§", 38) + "-\\d+$"},
	}
	for _, tc := range cases {
		got, err := settings.DeriveCasePattern(tc.example)
		if err != nil {
			t.Fatalf("%q: %v", tc.example, err)
		}
		if got != tc.want {
			t.Fatalf("%q: got %q want %q", tc.example, got, tc.want)
		}
	}
	tooLong := strings.Repeat("§", 40) + "1"
	if _, err := settings.DeriveCasePattern(tooLong); err == nil || !strings.Contains(err.Error(), "longer than 40") {
		t.Fatalf("41 characters: want length error, got %v", err)
	}
}

// \d and [A-Z] match ASCII only, so an example with any other letter or digit is
// refused rather than saved with a pattern that never matches it.
func TestDeriveCasePatternRefusesNonASCIILettersAndDigits(t *testing.T) {
	for _, ex := range []string{"2026-ÑÉ-12", "١٢٣-4", "23AR-CV0082٥"} {
		_, err := settings.DeriveCasePattern(ex)
		if err == nil || !strings.Contains(err.Error(), "other than A to Z and 0 to 9") || !strings.Contains(err.Error(), ex) {
			t.Fatalf("%q: want refusal naming the example, got %v", ex, err)
		}
	}
}

// Every derived pattern matches the example it came from.
func TestDeriveCasePatternMatchesItsExample(t *testing.T) {
	for _, ex := range []string{
		"23AR-CV00825", " 23AR-CV00825 ", "24JE-DR01234", "2026-CV-1", "AB12", "12",
		"2026–CV–12", "CV.2026(1)+[2]", strings.Repeat("§", 38) + "-1",
	} {
		pattern, err := settings.DeriveCasePattern(ex)
		if err != nil {
			t.Fatalf("%q: %v", ex, err)
		}
		ok, err := domain.MatchCasePattern(pattern, strings.TrimSpace(ex))
		if err != nil || !ok {
			t.Fatalf("%q: pattern %q does not match its example: %v", ex, pattern, err)
		}
	}
}

func TestDefaultExamplesDeriveDefaultPatterns(t *testing.T) {
	var examplesDefault, patternsDefault string
	for _, d := range settings.Definitions() {
		switch d.Key {
		case "practice.case_number_examples":
			examplesDefault = d.Default
		case "practice.case_number_patterns":
			patternsDefault = d.Default
		}
	}
	if examplesDefault == "" || patternsDefault == "" {
		t.Fatal("missing case number settings in catalog")
	}
	got, err := settings.DeriveCasePatterns(examplesDefault)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal([]string{domain.DefaultCasePattern})
	if string(want) != patternsDefault {
		t.Fatalf("patterns default %s, want %s", patternsDefault, want)
	}
	if len(got) != 1 || got[0] != domain.DefaultCasePattern {
		t.Fatalf("derived %#v", got)
	}
	if !settings.PatternsMatchExamples(examplesDefault, patternsDefault) {
		t.Fatal("default examples and patterns should match")
	}
}
