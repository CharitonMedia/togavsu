package harness

import (
	"regexp"
	"slices"
	"strings"
)

// Settings are what a person can ask of a model besides its effort. What is unset stays at
// the provider's own value.
type Settings struct {
	Temperature      *float64 `json:"temperature,omitempty"`
	TopP             *float64 `json:"top_p,omitempty"`
	TopK             *int     `json:"top_k,omitempty"`
	MaxTokens        *int     `json:"max_tokens,omitempty"`
	Stop             []string `json:"stop,omitempty"`
	Seed             *int     `json:"seed,omitempty"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`
	PresencePenalty  *float64 `json:"presence_penalty,omitempty"`
}

// The names of the settings.
const (
	Temperature      = "temperature"
	TopP             = "top_p"
	TopK             = "top_k"
	MaxTokens        = "max_tokens"
	Stop             = "stop"
	Seed             = "seed"
	FrequencyPenalty = "frequency_penalty"
	PresencePenalty  = "presence_penalty"
)

// Only keeps the settings that a model takes. A conversation can move to a model that takes
// fewer, and a provider turns a request away over one it doesn't know.
func (s Settings) Only(controls []string) Settings {
	has := func(name string) bool { return slices.Contains(controls, name) }
	var out Settings
	if has(Temperature) {
		out.Temperature = s.Temperature
	}
	if has(TopP) {
		out.TopP = s.TopP
	}
	if has(TopK) {
		out.TopK = s.TopK
	}
	if has(MaxTokens) {
		out.MaxTokens = s.MaxTokens
	}
	if has(Stop) {
		out.Stop = s.Stop
	}
	if has(Seed) {
		out.Seed = s.Seed
	}
	if has(FrequencyPenalty) {
		out.FrequencyPenalty = s.FrequencyPenalty
	}
	if has(PresencePenalty) {
		out.PresencePenalty = s.PresencePenalty
	}
	return out
}

// These models set their own temperature, and most refuse a request that names one: OpenAI's
// since GPT-5, Anthropic's after 4.6, Google's since Gemini 4 and Kimi's since K2.5.
var (
	fixed         = regexp.MustCompile(`^(o\d|codex|gpt-([5-9]|\d\d|([a-z]+-)+latest)|gemini-([4-9]|[a-z])|kimi-k(2-5|[3-9]))`)
	claudeSamples = regexp.MustCompile(`^claude-(\d|instant|(opus|sonnet|haiku)-4(-[0-6])?(-\d{8}|$|@))`)
)

// Samples reports whether a model lets its caller set how freely it picks its words.
func Samples(model string) bool {
	name := strings.ToLower(model[strings.LastIndex(model, "/")+1:])
	name = strings.ReplaceAll(name, ".", "-")
	if strings.HasPrefix(name, "claude") {
		return claudeSamples.MatchString(name)
	}
	return !fixed.MatchString(name)
}

// Controls names the settings that the program behind an endpoint passes on for a model.
func Controls(endpoint, model string) []string {
	own, _ := cut(endpoint)
	switch {
	case own == ClaudeEndpoint, own == openCodeEndpoint+"openai", !strings.HasPrefix(own, openCodeEndpoint):
		return nil // these sign-ins take a question and an effort, nothing else
	case Samples(model):
		return []string{Temperature, TopP, MaxTokens}
	}
	return []string{MaxTokens}
}

// openCodeOptions are the settings under OpenCode's own names.
func (s Settings) openCodeOptions() map[string]any {
	out := map[string]any{}
	if s.Temperature != nil {
		out["temperature"] = *s.Temperature
	}
	if s.TopP != nil {
		out["topP"] = *s.TopP
	}
	if s.MaxTokens != nil {
		out["maxTokens"] = *s.MaxTokens
	}
	return out
}
