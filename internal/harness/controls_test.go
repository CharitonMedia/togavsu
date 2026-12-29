package harness

import (
	"slices"
	"testing"
)

func TestControls(t *testing.T) {
	for model, want := range map[string]bool{
		"gpt-4.1": true, "gpt-oss-120b": true, "gpt-5.6-sol": false, "gpt-6.2-sol": false, "o4-mini": false, "openai/gpt-6-luna": false,
		"claude-opus-4-6": true, "claude-haiku-4-5-20251001": true, "claude-3-5-sonnet-latest": true, "claude-opus-4.7": false, "claude-sonnet-5": false,
		"gemini-2.5-flash": true, "gemini-3-pro": true, "gemini-4-argon": false, "kimi-k3": false, "grok-4.5": true, "qwen4": true, "deepseek/deepseek-v4": true,
	} {
		if got := Samples(model); got != want {
			t.Errorf("%s: %v", model, got)
		}
	}
	for at, want := range map[string]int{openCodeEndpoint + "openai": 0, GeminiEndpoint: 0, ClaudeEndpoint: 0, openCodeEndpoint + "xai": 3, openCodeEndpoint + "opencode": 3} {
		if got := Controls(at, "grok-4.5"); len(got) != want {
			t.Errorf("%s: %v", at, got)
		}
	}
	warmth, seed := 0.5, 3
	kept := Settings{Temperature: &warmth, Seed: &seed, Stop: []string{"x"}}.Only([]string{Seed})
	if kept.Temperature != nil || kept.Stop != nil || kept.Seed == nil {
		t.Errorf("%+v", kept)
	}
	if !slices.Equal(Controls(openCodeEndpoint+"opencode", "gpt-6"), []string{MaxTokens}) {
		t.Error("a model that sets its own temperature must not offer one")
	}
}
