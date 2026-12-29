package doctender

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// A decision model takes a text and a question with a fixed set of answers. It returns one
// of them and how sure it is, and writes nothing. Providers take the question in two forms:
// System One's, with the answers as a map, and OpenAI's, with a list.

const (
	geminiBase      = "https://generativelanguage.googleapis.com/v1beta/openai"
	geminiDecisions = "https://generativelanguage.googleapis.com/v1beta/decisions"
	// openAIDecides is the one OpenAI model that decides. It writes too.
	openAIDecides = "gpt-6-luna"
)

// geminiDecides are the models of Google's decision service, which has no list of its own.
// Any Gemini key can ask for them, and Try it shows whether its account covers one.
var geminiDecides = map[string]string{"gemini-decision-2": "Gemini Decision 2", "gemini-decision-1": "Gemini Decision 1"}

// DecidesAndWrites reports whether a model that decides can also do a job that needs words.
func DecidesAndWrites(model string) bool { return model == openAIDecides }

// decides reports whether a provider's own list marks the model as one that decides.
func (m pasuDiscoveredModel) decides() bool {
	return m.Type == "decision" || slices.Contains(m.Endpoints, "/v1/systemone") || slices.Contains(m.Endpoints, "/v1/decisions")
}

// withDecisions adds the decision models that a provider marks in no list of its own, or
// keeps in another one.
func withDecisions(ctx context.Context, client *http.Client, base string, list inference.Listing) inference.Listing {
	if list.Decision == nil {
		list.Decision = map[string]bool{}
	}
	if list.Names == nil {
		list.Names = map[string]string{}
	}
	if base == geminiBase {
		for id, name := range geminiDecides {
			if !slices.Contains(list.IDs, id) {
				list.IDs = append(list.IDs, id)
			}
			list.Names[id] = name
		}
	}
	switch base {
	case geminiBase, wire().OpenAIBaseURL:
		for _, id := range list.IDs {
			if id == openAIDecides || strings.HasPrefix(id, "gemini-decision-") {
				list.Decision[id] = true
			}
		}
	case openRouterBase:
		for _, m := range openRouterDecisions(ctx, client) {
			if !slices.Contains(list.IDs, m.ID) {
				list.IDs = append(list.IDs, m.ID)
			}
			list.Names[m.ID], list.Decision[m.ID] = m.Name, true
		}
	}
	return list
}

// openRouterDecisions lists OpenRouter's decision models, which it leaves out of the list of
// an account's models. A name with ~ stands for whatever is newest, so it is left out: the
// model that files documents should not change by itself.
func openRouterDecisions(ctx context.Context, client *http.Client) []pasuDiscoveredModel {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openRouterBase+"/models?output_modalities=decisions", nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var out struct {
		Data []pasuDiscoveredModel `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, domain.PasuInferenceReplyMaxBytes)).Decode(&out) != nil {
		return nil
	}
	return slices.DeleteFunc(out.Data, func(m pasuDiscoveredModel) bool {
		return strings.HasPrefix(m.ID, "~") || !inference.ValidModelID(m.ID)
	})
}

// asked is the text in a request.
func asked(req Request) string {
	var b strings.Builder
	for _, p := range req.Parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

// decide puts the question to a provider's decision model. The answer comes back as a
// category and a confidence, as the language model's does.
func (r *Router) decide(ctx context.Context, base, key string, rt Route, req Request) (Response, error) {
	const name = "category"
	body := map[string]any{"model": rt.Model}
	if base == wire().OpenAIBaseURL {
		choices := make([]map[string]any, zero, len(req.Choices))
		for _, c := range req.Choices {
			choices = append(choices, map[string]any{"value": c.Key, "description": c.About})
		}
		body["input"] = asked(req)
		body["questions"] = []map[string]any{{"type": "choice", "name": name, "instructions": req.System, "choices": choices}}
	} else {
		about := make(map[string]string, len(req.Choices))
		for _, c := range req.Choices {
			about[c.Key] = c.About
		}
		body["questions"] = map[string]any{name: map[string]any{"type": "choice", "instructions": req.System, "criteria": about}}
		body["state"] = asked(req)
	}
	at := base + "/decisions"
	switch base {
	case nvidiaBase:
		at = base + "/systemone"
	case openCodeBase:
		at = "https://opencode.ai/inference/systemone/v1/systemone"
	case openRouterBase:
		if req.noLogging {
			body["provider"] = map[string]any{"data_collection": "deny"}
		}
	case geminiBase:
		at = geminiDecisions
		body["input"] = body["state"]
		delete(body, "state")
	}
	var out struct {
		Answers json.RawMessage `json:"answers"`
		Usage   struct {
			Input       int `json:"input_tokens"`
			Output      int `json:"output_tokens"`
			TotalInput  int `json:"total_input_tokens"`
			TotalOutput int `json:"total_output_tokens"`
		} `json:"usage"`
	}
	if err := r.postJSON(ctx, at, rt.Provider, key, body, &out); err != nil {
		return Response{}, err
	}
	a, err := decided(out.Answers, name)
	if err != nil {
		return Response{}, err
	}
	return Response{Text: jsonText(a), PromptTokens: out.Usage.Input + out.Usage.TotalInput, CompletionTokens: out.Usage.Output + out.Usage.TotalOutput}, nil
}

// InWords turns a question for a decision model into one that any text model can answer, in
// the same form. Its confidence is then the model's own estimate.
func (req Request) InWords() Request {
	var b strings.Builder
	b.WriteString("Choose exactly one answer from this list:\n")
	for _, c := range req.Choices {
		fmt.Fprintf(&b, "- %s: %s\n", c.Key, c.About)
	}
	b.WriteString(req.System)
	b.WriteString("\nAnswer with one JSON object: {\"category\": \"one key from the list\", \"confidence\": 0.0-1.0}. " +
		"The confidence is how likely your choice is to be right. Give a low one when two answers fit.")
	parts := slices.Clone(req.Parts)
	for i := range parts {
		parts[i].Text = quoted(parts[i].Text)
	}
	req.System, req.Parts, req.Choices, req.JSON = b.String(), parts, nil, true
	return req
}

// ReadPick reads the answer to a question with choices, whichever kind of model gave it.
func ReadPick(text string) (CategoryAnswer, error) {
	var a struct {
		Category   string   `json:"category"`
		Confidence *float64 `json:"confidence"`
	}
	if err := json.Unmarshal([]byte(jsonObject(text)), &a); err != nil {
		return CategoryAnswer{}, err
	}
	if a.Category = strings.TrimSpace(a.Category); a.Category == "" || a.Confidence == nil || *a.Confidence < float64(zero) || *a.Confidence > float64(one) {
		return CategoryAnswer{}, errors.New("the model did not pick one and say how sure it is")
	}
	return CategoryAnswer{Category: a.Category, Confidence: *a.Confidence}, nil
}

// decided reads the one answer, from a map or a list. A refusal has no choice.
func decided(raw json.RawMessage, name string) (CategoryAnswer, error) {
	type answer struct {
		Name       string   `json:"name"`
		Type       string   `json:"type"`
		Choice     string   `json:"choice"`
		Confidence *float64 `json:"confidence"`
	}
	byName := map[string]answer{}
	if json.Unmarshal(raw, &byName) != nil {
		var list []answer
		if err := json.Unmarshal(raw, &list); err != nil {
			return CategoryAnswer{}, errors.New("the decision model's answer is not one")
		}
		for _, a := range list {
			byName[a.Name] = a
		}
	}
	a := byName[name]
	if a.Type != "choice" || a.Choice == "" || a.Confidence == nil {
		return CategoryAnswer{}, errors.New("the decision model picked nothing")
	}
	return CategoryAnswer{Category: a.Choice, Confidence: *a.Confidence}, nil
}

// decision returns the administrator's decision model on the AI screen.
func (r *Router) decision(ctx context.Context) (Assigned, bool, error) {
	jobs, on, err := r.jobs(ctx)
	a := jobs[JobDecision]
	return a, on && a.Model != "", err
}

// Decide asks the decision model from the AI screen. It never falls back: when it can't
// answer, the language model decides.
func (r *Router) Decide(ctx context.Context, req Request) (Response, error) {
	a, on, err := r.decision(ctx)
	if err != nil {
		return Response{}, err
	}
	if !on {
		return Response{}, ErrNoAI
	}
	resp, err := r.Connections.Call(ctx, a, req)
	resp.Provider, resp.Model = a.Provider, a.Model
	if err == nil && r.Log != nil {
		err = r.Log(ctx, req.Task, resp, Route{}, req.FileID, req.MatterID)
	}
	return resp, err
}

// askDecision asks the category model: the one chosen on the AI screen, or else the service
// of the firm's own. The name says which it was.
func (s *Service) askDecision(ctx context.Context, w *work, cats []Category, text string) (CategoryAnswer, string, error) {
	r, _ := s.d.Models.(*Router)
	if r != nil {
		_, on, err := r.decision(ctx)
		if err != nil {
			return CategoryAnswer{}, "", errors.New("the decision model's choice could not be read")
		}
		if on {
			return s.askChosen(ctx, r, w, cats, text)
		}
	}
	a, err := s.askLaya(ctx, w.file.Name, text)
	if err != nil {
		return CategoryAnswer{}, "", err
	}
	name := layaModel(a)
	// Keep the existing zero-cost log for a returned category-model answer.
	if err := s.logCall(ctx, TaskCategorizing, Response{Provider: "laya", Model: name}, Route{}, w.file.ID, w.job.MatterID); err != nil {
		return CategoryAnswer{}, "", errLog{err}
	}
	if name != "laya" {
		name = "laya/" + name
	}
	return CategoryAnswer{Category: strings.TrimSpace(a.Category), Confidence: a.Confidence}, name, nil
}

// errLog is a call that could not be recorded, which stops the step.
type errLog struct{ error }

func (s *Service) askChosen(ctx context.Context, r *Router, w *work, cats []Category, text string) (CategoryAnswer, string, error) {
	if r := []rune(text); len(r) > layaTextChars {
		text = string(r[:layaTextChars])
	}
	req := Request{Task: TaskCategorizing, System: "Which category does this law firm document belong in? " + categoryRules,
		Parts: []Part{{Text: fmt.Sprintf("File name: %s\n\n%s", w.file.Name, text)}}, FileID: w.file.ID, MatterID: w.job.MatterID}
	for _, c := range cats {
		req.Choices = append(req.Choices, harness.Choice{Key: c.Key, About: c.Description})
	}
	resp, err := r.Decide(ctx, req)
	if err != nil {
		// The provider's own words never reach a published note.
		return CategoryAnswer{}, "", errors.New("the decision model did not answer")
	}
	a, err := ReadPick(resp.Text)
	if err != nil {
		return CategoryAnswer{}, "", errors.New("the decision model's answer could not be read")
	}
	return a, resp.Provider + "/" + resp.Model, nil
}
