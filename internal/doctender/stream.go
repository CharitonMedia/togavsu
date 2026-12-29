package doctender

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// errCut means that an answer stopped partway.
var errCut = errors.New("doctender: the answer stopped partway")

// guarded passes on an answer piece by piece without ever passing on the connection's key.
// It holds back an end that could be the start of the key until the next piece decides it.
func guarded(key string, say func(string)) (piece func(string), rest func()) {
	held, stopped := "", false
	piece = func(s string) {
		if stopped {
			return
		}
		held += s
		if key != "" && strings.Contains(held, key) {
			stopped = true
			return
		}
		keep := zero
		for n := min(len(held), len(key)-one); n > zero; n-- {
			if strings.HasSuffix(held, key[:n]) {
				keep = n
				break
			}
		}
		if out := held[:len(held)-keep]; out != "" {
			held = held[len(out):]
			say(out)
		}
	}
	return piece, func() {
		if !stopped && held != "" {
			say(held)
			held = ""
		}
	}
}

func streams(resp *http.Response) bool {
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return resp.StatusCode < http.StatusMultipleChoices && kind == "text/event-stream"
}

// gather reads a streamed answer, passes each piece on, and returns the whole as the reply
// that the provider gives when it is not asked to stream. It knows the events of OpenAI's
// and Anthropic's APIs.
func gather(body io.Reader, say func(string)) ([]byte, error) {
	var text strings.Builder
	var model *string
	var failed json.RawMessage
	in, out, over := zero, zero, false
	add := func(s string) error {
		if text.Len()+len(s) > domain.PasuInferenceReplyMaxBytes {
			return inference.ErrProvider
		}
		if s != "" {
			text.WriteString(s)
			say(s)
		}
		return nil
	}
	type usage struct {
		Prompt     int `json:"prompt_tokens"`
		Completion int `json:"completion_tokens"`
		Input      int `json:"input_tokens"`
		Output     int `json:"output_tokens"`
	}
	err := harness.Events(body, func(data []byte) error {
		if string(data) == "[DONE]" {
			over = true
			return nil
		}
		var e struct {
			Type    string          `json:"type"`
			Error   json.RawMessage `json:"error"`
			Model   *string         `json:"model"`
			Usage   usage           `json:"usage"`
			Choices []struct {
				Index int `json:"index"`
				Delta struct {
					Content json.RawMessage `json:"content"`
				} `json:"delta"`
				Finish string `json:"finish_reason"`
			} `json:"choices"`
			Message struct {
				Model *string `json:"model"`
				Usage usage   `json:"usage"`
			} `json:"message"`
			Delta struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"delta"`
		}
		if err := json.Unmarshal(data, &e); err != nil {
			return err
		}
		if pasuProviderError(e.Error) {
			failed = e.Error
			return errCut
		}
		for _, m := range []*string{e.Model, e.Message.Model} {
			if m != nil && *m != "" {
				model = m
			}
		}
		in = max(in, e.Usage.Prompt, e.Usage.Input, e.Message.Usage.Input)
		out = max(out, e.Usage.Completion, e.Usage.Output, e.Message.Usage.Output)
		over = over || e.Type == "message_stop"
		if e.Type == "content_block_delta" && e.Delta.Type == "text_delta" {
			return add(e.Delta.Text)
		}
		for _, c := range e.Choices {
			if c.Index != zero {
				continue
			}
			over = over || c.Finish != ""
			if len(c.Delta.Content) > zero {
				piece, err := chatContentText(c.Delta.Content)
				if err != nil {
					return err
				}
				if err := add(piece); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil && failed == nil {
		return nil, err
	}
	if !over && failed == nil {
		return nil, errCut
	}
	whole := map[string]any{
		"choices": []any{map[string]any{"message": map[string]any{"content": text.String()}}},
		"content": []any{map[string]any{"type": "text", "text": text.String()}},
		"usage":   usage{Prompt: in, Completion: out, Input: in, Output: out},
	}
	if model != nil {
		whole["model"] = *model
	}
	if failed != nil {
		whole["error"] = failed
	}
	return json.Marshal(whole)
}

// Controls names the settings that a connection takes for one of its models. The names are
// harness.Temperature and its neighbours.
func Controls(c inference.Connection, model string) []string {
	if c.Provider == inference.Harness {
		return harness.Controls(c.EndpointID, model)
	}
	sampled := harness.Samples(model)
	pick := func(always, free []string) []string {
		if sampled {
			return append(always, free...)
		}
		return always
	}
	free := []string{harness.Temperature, harness.TopP, harness.Stop, harness.Seed, harness.FrequencyPenalty, harness.PresencePenalty}
	host := ""
	if at, err := url.Parse(c.BaseURL); err == nil {
		host = at.Hostname()
	}
	switch {
	case c.Provider == inference.Anthropic:
		return pick([]string{harness.MaxTokens, harness.Stop}, []string{harness.Temperature, harness.TopP, harness.TopK})
	case c.Provider == inference.OpenAI, host == "api.openai.com", host == "integrate.api.nvidia.com":
		return pick([]string{harness.MaxTokens}, free)
	case host == "generativelanguage.googleapis.com":
		return pick([]string{harness.MaxTokens, harness.Stop}, []string{harness.Temperature, harness.TopP})
	case host == "api.x.ai":
		return pick([]string{harness.MaxTokens}, []string{harness.Temperature, harness.TopP, harness.Seed})
	}
	return pick([]string{harness.MaxTokens}, append(free, harness.TopK))
}

// within keeps the settings that a model takes, and asks for words only where an answer is text.
func (r Request) within(controls []string) Request {
	r.Settings = r.Settings.Only(controls)
	if limit := r.Settings.MaxTokens; limit != nil {
		r.MaxTokens = *limit
	}
	if r.JSON {
		r.Words = nil
	}
	return r
}

// tune puts the settings into a request for OpenAI's API, or for Anthropic's.
func tune(body map[string]any, s harness.Settings, anthropic bool) {
	raw, err := json.Marshal(s)
	if err != nil {
		return
	}
	named := map[string]any{}
	if json.Unmarshal(raw, &named) != nil {
		return
	}
	delete(named, harness.MaxTokens) // Request.MaxTokens has it
	if anthropic {
		if stop, ok := named[harness.Stop]; ok {
			delete(named, harness.Stop)
			named["stop_sequences"] = stop
		}
		if named[harness.Temperature] != nil {
			delete(named, harness.TopP) // Anthropic's models take one of the two
		}
	}
	for k, v := range named {
		body[k] = v
	}
}
