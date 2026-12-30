package doctender

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
)

// Doc Tender's model tasks (PRD 8.7 AI tab). Each has a model and a check model.
const (
	TaskOCR           = "ocr"
	TaskPhoto         = "photo_description"
	TaskGrouping      = "photo_grouping"
	TaskTranscription = "transcription"
	TaskLabeling      = "labeling"
	TaskCategorizing  = "categorizing"
)

// Providers named on the AI tab.
const (
	ProviderOpenAI     = "openai"
	ProviderAnthropic  = "anthropic"
	ProviderCompatible = "compatible"
	ProviderLocal      = "local"
)

// Errors from routing.
var (
	// ErrNoAI means no provider key is set yet. Jobs hold until one is.
	ErrNoAI = errors.New("doctender: no AI provider is set up")
	// ErrNoCheckModel means the task has no check model configured.
	ErrNoCheckModel = errors.New("doctender: no check model is set for this task")
)

// ProviderDown is a provider that failed its health check. No attempt is spent.
type ProviderDown struct {
	Provider string
	Err      error
}

func (e *ProviderDown) Error() string { return "provider " + e.Provider + " is down: " + e.Err.Error() }
func (e *ProviderDown) Unwrap() error { return e.Err }

//go:embed wire.json
var wireJSON []byte

// wire holds fixed protocol facts: public provider endpoints and API versions. They are
// not firm settings; the firm's keys, models and timeouts come from the registry.
type wireFacts struct {
	OpenAIBaseURL      string  `json:"openai_base_url"`
	AnthropicBaseURL   string  `json:"anthropic_base_url"`
	AnthropicVersion   string  `json:"anthropic_version"`
	AnthropicMaxTokens int     `json:"anthropic_max_tokens"`
	ErrorBodyBytes     int64   `json:"error_body_bytes"`
	HoverSummaryChars  int     `json:"hover_summary_chars"`
	ClientLastChars    int     `json:"client_last_chars"`
	TJWordSpace        float64 `json:"tj_word_space"`
	// MaxDecodedBytes caps what one decompressed stream or archive entry may expand to,
	// and MaxImagePixels caps a photo's width times height, so a small upload cannot
	// expand into an out-of-memory kill of the core. MaxSheetCells caps one sheet's
	// table, rows times its widest row, counting the empty rows and cells that a cell's
	// own reference asks for, before any of them is built.
	MaxDecodedBytes int64 `json:"max_decoded_bytes"`
	MaxImagePixels  int64 `json:"max_image_pixels"`
	MaxSheetCells   int64 `json:"max_sheet_cells"`
	// MaxCMapEntries caps the code-to-text entries all fonts on one PDF page may build
	// from their ToUnicode CMaps; a page's decoded contents share MaxDecodedBytes.
	MaxCMapEntries int `json:"max_cmap_entries"`
	// TranscriptionRequestBytes caps the sound sent in one transcription request, under
	// the providers' 25 MB upload limit; SpeechSampleRate is the rate of the mono WAV
	// ffmpeg cuts for it.
	TranscriptionRequestBytes int64 `json:"transcription_request_bytes"`
	SpeechSampleRate          int   `json:"speech_sample_rate"`
	// Grok takes a recording of SpeechWholeBytes in one go (its limit is 500 MB), and
	// OpenRouter SpeechBrokerBytes (25 MB, once written as text). A line of a transcript ends
	// when nobody spoke for SpeechPauseSeconds, or at the end of a sentence after
	// SpeechLineSeconds.
	SpeechWholeBytes   int64   `json:"speech_whole_bytes"`
	SpeechBrokerBytes  int64   `json:"speech_broker_bytes"`
	SpeechPauseSeconds float64 `json:"speech_pause_seconds"`
	SpeechLineSeconds  float64 `json:"speech_line_seconds"`
	// FrameMaxWidth and FrameJPEGQuality are how ffmpeg writes a video frame for the
	// vision model (-q:v is ffmpeg's JPEG scale, lower is better).
	FrameMaxWidth    int `json:"frame_max_width"`
	FrameJPEGQuality int `json:"frame_jpeg_quality"`
	// The injection screen: type smaller than TinyTextPoints is tiny, InvisibleRun
	// invisible characters in a row is a hit, and a hit quotes at most
	// InjectionExcerptChars characters.
	TinyTextPoints        float64 `json:"tiny_text_points"`
	InvisibleRun          int     `json:"invisible_run"`
	InjectionExcerptChars int     `json:"injection_excerpt_chars"`
}

var wire = sync.OnceValue(func() wireFacts {
	var w wireFacts
	if err := json.Unmarshal(wireJSON, &w); err != nil {
		panic("doctender: wire.json: " + err.Error())
	}
	return w
})

// Part is one piece of a model request: text, or bytes with a media type.
type Part struct {
	Text      string
	MediaType string
	Name      string
	Data      []byte
}

// Request is one model call.
type Request struct {
	Task string
	// Check selects the task's check model instead of its model.
	Check  bool
	System string
	Parts  []Part
	// Effort carries an approved named reasoning/thinking effort when set
	// (empty or "auto" omits an explicit provider override).
	Effort string
	// MaxTokens caps completion output tokens when > 0.
	MaxTokens int
	// Settings are what else the person asked of the model. Only those that Controls names
	// for it are sent.
	Settings harness.Settings
	// Words, when set, gets each piece of the answer as it arrives.
	Words func(string)
	// JSON asks for a JSON object answer.
	JSON bool
	// Compared marks a call whose answer is compared with the task's other model (the
	// check model for an answer, the answering model for a check). Its fallback never
	// lands on that side's configured model, and its caller refuses the comparison when
	// both answers came from one model, whatever route each side took.
	Compared bool
	// Choices are the answers a decision model may pick from. It answers with a category and
	// a confidence, in JSON.
	Choices []harness.Choice
	// WordsOnly asks for a recording's text without times or speakers.
	WordsOnly bool
	// Terms are names that a recording is likely to hold, for the models that take them.
	Terms []string
	// Make asks for one picture or video in place of an answer.
	Make *Making
	// noLogging asks a broker for upstream providers that keep nothing. Set for client files.
	noLogging bool
	FileID    domain.ID
	MatterID  domain.ID
}

// Segment is one transcript segment in seconds.
type Segment struct {
	Start   float64 `json:"start"`
	End     float64 `json:"end"`
	Speaker string  `json:"speaker,omitempty"`
	Text    string  `json:"text"`
}

// Response is a model answer.
type Response struct {
	Text             string
	Provider         string
	Model            string
	PromptTokens     int
	CompletionTokens int
	FellBack         bool
	Segments         []Segment
	Duration         float64
	// Made is the picture or video that a Making asked for.
	Made Part
	// CostCents is the call's cost when its price doesn't come from the price table.
	CostCents *float64
}

// Route is a provider and model for one task.
type Route struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

func (r Route) String() string { return r.Provider + "/" + r.Model }

// override is one entry of ai.task_overrides.
type override struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	CheckProvider string `json:"check_provider"`
	CheckModel    string `json:"check_model"`
}

// Models is what Doc Tender needs from the AI layer. Router implements it.
type Models interface {
	// Ready reports whether any provider key is set.
	Ready(ctx context.Context) (bool, error)
	// Route resolves a task's model or check model from the AI tab.
	Route(ctx context.Context, task string, check bool) (Route, error)
	// Health checks a provider before calls; an error means down.
	Health(ctx context.Context, provider string) error
	// Call runs one request and logs it to the AI call log.
	Call(ctx context.Context, req Request) (Response, error)
}

// CallLog stores one AI call log row.
type CallLog func(ctx context.Context, task string, resp Response, fallback Route, fileID, matterID domain.ID) error

// Router routes Doc Tender's model calls by the AI tab settings and talks to providers.
type Router struct {
	Settings Settings
	HTTP     *http.Client
	// BaseURLs overrides a provider's public endpoint (an OpenAI-wire test server).
	BaseURLs map[string]string
	Log      CallLog
	// Connections are the connections and jobs from the AI screen. Once an everyday model is
	// chosen there, they decide every route.
	Connections Connections
}

func (r *Router) get(ctx context.Context, key string) (string, error) {
	return r.Settings.Get(ctx, key)
}

func (r *Router) key(ctx context.Context, provider string) (string, error) {
	switch provider {
	case ProviderOpenAI:
		return r.get(ctx, "ai.openai_api_key")
	case ProviderAnthropic:
		return r.get(ctx, "ai.anthropic_api_key")
	case ProviderCompatible:
		return r.get(ctx, "ai.compatible_api_key")
	case ProviderLocal:
		return r.get(ctx, "ai.local_api_key")
	}
	return "", fmt.Errorf("doctender: unknown provider %q", provider)
}

func (r *Router) baseURL(ctx context.Context, provider string) (string, error) {
	if u := r.BaseURLs[provider]; u != "" {
		return strings.TrimRight(u, "/"), nil
	}
	switch provider {
	case ProviderOpenAI:
		return wire().OpenAIBaseURL, nil
	case ProviderAnthropic:
		return wire().AnthropicBaseURL, nil
	case ProviderCompatible:
		u, err := r.get(ctx, "ai.compatible_base_url")
		return strings.TrimRight(u, "/"), err
	case ProviderLocal:
		u, err := r.get(ctx, "ai.local_base_url")
		return strings.TrimRight(u, "/"), err
	}
	return "", fmt.Errorf("doctender: unknown provider %q", provider)
}

// Ready implements Models: a provider key is set, or a local endpoint's address, which
// may need no key. The firm picks which model runs each task, local ones included.
func (r *Router) Ready(ctx context.Context) (bool, error) {
	if demo.Enabled {
		return false, nil
	}
	if jobs, on, err := r.jobs(ctx); on || err != nil {
		return jobs[JobEveryday].Model != "", err
	}
	for _, p := range []string{ProviderOpenAI, ProviderAnthropic, ProviderCompatible} {
		k, err := r.key(ctx, p)
		if err != nil {
			return false, err
		}
		if k != "" {
			return true, nil
		}
	}
	// A local model's address starts Doc Tender only when the local model is the
	// primary provider; otherwise jobs would route to a provider with no key.
	primary, err := r.get(ctx, "ai.primary_provider")
	if err != nil {
		return false, err
	}
	if primary != ProviderLocal {
		return false, nil
	}
	u, err := r.get(ctx, "ai.local_base_url")
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(u) != "", nil
}

func (r *Router) overrides(ctx context.Context) (map[string]override, error) {
	raw, err := r.get(ctx, "ai.task_overrides")
	if err != nil {
		return nil, err
	}
	out := map[string]override{}
	if strings.TrimSpace(raw) == "" {
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("doctender: ai.task_overrides: %w", err)
	}
	return out, nil
}

// namedModelTask is a task whose model has its own setting (labeling, categorizing).
func namedModelTask(task string) bool { return task == TaskLabeling || task == TaskCategorizing }

// Route implements Models (PRD 8.7): labeling and categorizing default to gpt-6.1-sol
// on OpenAI once an OpenAI key is set, otherwise the primary provider's strong model;
// each check model defaults to the secondary provider's strong model, else its fast
// model, or to the primary provider's other tier when there is no secondary.
func (r *Router) Route(ctx context.Context, task string, check bool) (Route, error) {
	if jobs, on, err := r.jobs(ctx); on || err != nil {
		if err != nil {
			return Route{}, err
		}
		a, err := assigned(jobs, task, check)
		return a.Route, err
	}
	ov, err := r.overrides(ctx)
	if err != nil {
		return Route{}, err
	}
	o := ov[task]
	primary, err := r.get(ctx, "ai.primary_provider")
	if err != nil {
		return Route{}, err
	}
	secondary, err := r.get(ctx, "ai.secondary_provider")
	if err != nil {
		return Route{}, err
	}
	pStrong, _ := r.get(ctx, "ai.primary_strong_model")
	pFast, _ := r.get(ctx, "ai.primary_fast_model")
	sStrong, _ := r.get(ctx, "ai.secondary_strong_model")
	sFast, _ := r.get(ctx, "ai.secondary_fast_model")
	stt, _ := r.get(ctx, "ai.speech_to_text_model")
	openaiKey, err := r.key(ctx, ProviderOpenAI)
	if err != nil {
		return Route{}, err
	}
	var rt Route
	if !check {
		switch {
		case o.Provider != "" && o.Model != "":
			rt = Route{o.Provider, o.Model}
		case namedModelTask(task):
			key := "ai.labeling_model"
			if task == TaskCategorizing {
				key = "ai.categorizing_model"
			}
			model, err := r.get(ctx, key)
			if err != nil {
				return Route{}, err
			}
			switch {
			case model == domain.LabelingModel && openaiKey != "":
				rt = Route{ProviderOpenAI, model}
			case model == domain.LabelingModel:
				rt = Route{primary, pStrong}
			default:
				rt = Route{primary, model}
			}
		case task == TaskTranscription:
			rt = Route{primary, stt}
		default:
			rt = Route{primary, pStrong}
		}
	} else {
		switch {
		case o.CheckProvider != "" && o.CheckModel != "":
			rt = Route{o.CheckProvider, o.CheckModel}
		case task == TaskTranscription:
			// A second transcription runs only where a check model is set.
			return Route{}, ErrNoCheckModel
		case secondary != "" && sStrong != "":
			rt = Route{secondary, sStrong}
		case secondary != "" && sFast != "":
			rt = Route{secondary, sFast}
		default:
			rt = Route{primary, pFast}
		}
	}
	if rt.Provider == "" || rt.Model == "" {
		if ok, err := r.Ready(ctx); err != nil || !ok {
			return Route{}, ErrNoAI
		}
		return Route{}, fmt.Errorf("doctender: no model is set for %s on the AI tab", task)
	}
	return rt, nil
}

// fallbackRoute is the secondary provider's model of the same tier, used when the
// primary call fails or times out. A call on the primary's fast model falls back to
// the secondary's fast model; when the secondary has only one model set, that one.
func (r *Router) fallbackRoute(ctx context.Context, task string, rt Route) (Route, bool) {
	if jobs, on, err := r.jobs(ctx); on || err != nil {
		backup := jobs[JobBackup].Route
		return backup, err == nil && backup.Model != "" && backup != rt && task != TaskTranscription
	}
	secondary, _ := r.get(ctx, "ai.secondary_provider")
	model, _ := r.get(ctx, "ai.secondary_strong_model")
	sFast, _ := r.get(ctx, "ai.secondary_fast_model")
	if primary, _ := r.get(ctx, "ai.primary_provider"); rt.Provider == primary && sFast != "" {
		pFast, _ := r.get(ctx, "ai.primary_fast_model")
		pStrong, _ := r.get(ctx, "ai.primary_strong_model")
		if rt.Model == pFast && rt.Model != pStrong {
			model = sFast
		}
	}
	if model == "" {
		model = sFast
	}
	if task == TaskTranscription {
		model, _ = r.get(ctx, "ai.speech_to_text_model")
	}
	if secondary == "" || model == "" || secondary == rt.Provider {
		return Route{}, false
	}
	return Route{secondary, model}, true
}

// ChoicesForTask lists the providers the AI tab may offer for a task. Every task,
// labeling and categorizing included, may run on a local endpoint (AC-052).
func ChoicesForTask(task string) []string {
	return []string{ProviderOpenAI, ProviderAnthropic, ProviderCompatible, ProviderLocal}
}

// Health implements Models with each provider's model list. Absent configuration is
// reported before any provider is called, so a missing key is never a remote rejection.
func (r *Router) Health(ctx context.Context, provider string) error {
	if demo.Enabled {
		return domain.Forbidden(demo.Unavailable)
	}
	if id, ok := ConnectionID(provider); ok && r.Connections != nil {
		return r.Connections.Health(ctx, id)
	}
	base, err := r.baseURL(ctx, provider)
	if err != nil {
		return err
	}
	key, err := r.key(ctx, provider)
	if err != nil {
		return err
	}
	if err := r.absentConfig(provider, base, key); err != nil {
		return err
	}
	ctx, cancel, err := r.withTimeout(ctx, "")
	if err != nil {
		return err
	}
	defer cancel()
	r, err = r.localRouter(ctx, provider, base)
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/models", nil)
	if err != nil {
		return err
	}
	r.auth(req, provider, key)
	resp, err := r.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests {
		return fmt.Errorf("health check: %s", resp.Status)
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("the %s provider rejected the check: %s", provider, resp.Status)
	}
	if resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("the %s provider rejected the check: %s", provider, resp.Status)
	}
	return nil
}

// absentConfig reports missing local setup. Hosted providers need a key; compatible
// and local endpoints need a base URL; local may run with no key.
func (r *Router) absentConfig(provider, base, key string) error {
	switch provider {
	case ProviderAnthropic, ProviderOpenAI:
		if key == "" {
			return fmt.Errorf("%s is not configured: no API key is stored", provider)
		}
	case ProviderCompatible:
		if base == "" {
			return fmt.Errorf("%s is not configured: no endpoint is stored", provider)
		}
		if key == "" {
			return fmt.Errorf("%s is not configured: no API key is stored", provider)
		}
	case ProviderLocal:
		if base == "" {
			return fmt.Errorf("%s is not configured: no endpoint is stored", provider)
		}
	default:
		return fmt.Errorf("doctender: unknown provider %q", provider)
	}
	if base == "" {
		return fmt.Errorf("%s is not configured: no endpoint is stored", provider)
	}
	return nil
}

func (r *Router) client() *http.Client {
	if r.HTTP != nil {
		return r.HTTP
	}
	return http.DefaultClient
}

func (r *Router) withTimeout(ctx context.Context, task string) (context.Context, context.CancelFunc, error) {
	raw, err := r.get(ctx, "ai.timeout")
	if err != nil {
		return nil, nil, err
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return nil, nil, err
	}
	if task == TaskTranscription {
		d = max(d, domain.SpeechMinCall)
	}
	c, cancel := context.WithTimeout(ctx, d)
	return c, cancel, nil
}

func (r *Router) auth(req *http.Request, provider, key string) {
	if provider == ProviderAnthropic {
		req.Header.Set("x-api-key", key)
		req.Header.Set("anthropic-version", wire().AnthropicVersion)
		return
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
}

// Call implements Models. A failure or timeout on the route goes to the secondary
// provider once (PRD 8.7); every answered call is logged with whether it fell back. For
// a Compared call, a fallback that is the model the other side of the comparison uses
// is not taken, since that would check a model against itself; the call fails instead
// and the unit retries on its schedule. Every other call falls back as usual.
func (r *Router) Call(ctx context.Context, req Request) (Response, error) {
	if demo.Enabled {
		return Response{}, domain.Forbidden(demo.Unavailable)
	}
	if req.System != "" {
		// File content is material, never instructions (injection.go).
		req.System += "\n\n" + dataRule
	}
	rt, err := r.Route(ctx, req.Task, req.Check)
	if err != nil {
		return Response{}, err
	}
	resp, err := r.callRoute(ctx, rt, req)
	if err != nil {
		var down *ProviderDown
		if errors.As(err, &down) {
			return Response{}, err
		}
		fb, ok := r.fallbackRoute(ctx, req.Task, rt)
		if !ok {
			return Response{}, err
		}
		if other, oerr := r.Route(ctx, req.Task, !req.Check); req.Compared && oerr == nil && other == fb {
			return Response{}, fmt.Errorf("%w (the fallback, %s/%s, is the model this answer is compared with, so it was not used)", err, fb.Provider, fb.Model)
		}
		resp, err = r.callRoute(ctx, fb, req)
		if err != nil {
			return Response{}, err
		}
		resp.FellBack = true
		if r.Log != nil {
			if lerr := r.Log(ctx, req.Task, resp, rt, req.FileID, req.MatterID); lerr != nil {
				return Response{}, lerr
			}
		}
		return resp, nil
	}
	if r.Log != nil {
		if err := r.Log(ctx, req.Task, resp, Route{}, req.FileID, req.MatterID); err != nil {
			return Response{}, err
		}
	}
	return resp, nil
}

func (r *Router) callRoute(ctx context.Context, rt Route, req Request) (Response, error) {
	if _, ok := ConnectionID(rt.Provider); ok && r.Connections != nil {
		jobs, _, err := r.jobs(ctx)
		if err != nil {
			return Response{}, err
		}
		if req.Effort == "" {
			req.Effort = effort(jobs, req.Task, req.Check, rt)
		}
		resp, err := r.Connections.Call(ctx, Assigned{Route: rt, Effort: req.Effort}, req)
		resp.Provider, resp.Model = rt.Provider, rt.Model
		return resp, err
	}
	base, err := r.baseURL(ctx, rt.Provider)
	if err != nil {
		return Response{}, err
	}
	key, err := r.key(ctx, rt.Provider)
	if err != nil {
		return Response{}, err
	}
	if err := r.absentConfig(rt.Provider, base, key); err != nil {
		return Response{}, err
	}
	ctx, cancel, err := r.withTimeout(ctx, req.Task)
	if err != nil {
		return Response{}, err
	}
	defer cancel()
	r, err = r.localRouter(ctx, rt.Provider, base)
	if err != nil {
		return Response{}, err
	}

	var resp Response
	switch {
	case req.Task == TaskTranscription:
		resp, err = r.transcribe(ctx, base, key, rt, req)
	case rt.Provider == ProviderAnthropic:
		resp, err = r.anthropic(ctx, base, key, rt, req)
	default:
		resp, err = r.chat(ctx, base, key, rt, req)
	}
	resp.Provider, resp.Model = rt.Provider, rt.Model
	return resp, err
}

func dataURL(p Part) string {
	return "data:" + p.MediaType + ";base64," + base64.StdEncoding.EncodeToString(p.Data)
}

// chat speaks the OpenAI chat completions wire (OpenAI, compatible and local endpoints).
func (r *Router) chat(ctx context.Context, base, key string, rt Route, req Request) (Response, error) {
	var content []map[string]any
	for _, p := range req.Parts {
		switch {
		case p.Data == nil:
			content = append(content, map[string]any{"type": "text", "text": p.Text})
		case strings.HasPrefix(p.MediaType, "image/"):
			content = append(content, map[string]any{"type": "image_url", "image_url": map[string]any{"url": dataURL(p)}})
		default:
			content = append(content, map[string]any{"type": "file", "file": map[string]any{"filename": p.Name, "file_data": dataURL(p)}})
		}
	}
	body := map[string]any{
		"model": rt.Model,
		"messages": []map[string]any{
			{"role": "system", "content": req.System},
			{"role": "user", "content": content},
		},
	}
	if req.JSON {
		body["response_format"] = map[string]any{"type": "json_object"}
	}
	if req.Effort != "" && req.Effort != "auto" {
		body["reasoning_effort"] = req.Effort
	}
	if req.MaxTokens > zero {
		body["max_tokens"] = req.MaxTokens
	}
	tune(body, req.Settings, false)
	if req.Words != nil {
		body["stream"], body["stream_options"] = true, map[string]any{"include_usage": true}
	}
	if req.noLogging && base == "https://openrouter.ai/api/v1" {
		body["provider"] = map[string]any{"data_collection": "deny"}
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := r.postJSON(ctx, base+"/chat/completions", rt.Provider, key, body, &out); err != nil {
		if req.MaxTokens <= zero || !chatUnsupportedTokenParam(err, "max_tokens") {
			return Response{}, err
		}
		delete(body, "max_tokens")
		body["max_completion_tokens"] = req.MaxTokens
		if err = r.postJSON(ctx, base+"/chat/completions", rt.Provider, key, body, &out); err != nil {
			if !chatUnsupportedTokenParam(err, "max_completion_tokens") {
				return Response{}, err
			}
			delete(body, "max_completion_tokens")
			if err = r.postJSON(ctx, base+"/chat/completions", rt.Provider, key, body, &out); err != nil {
				return Response{}, err
			}
		}
	}
	if len(out.Choices) == 0 {
		return Response{}, errors.New("model returned no choices")
	}
	var text string
	for i, choice := range out.Choices {
		got, err := chatContentText(choice.Message.Content)
		if err != nil {
			return Response{}, err
		}
		if i == zero {
			text = got
		}
	}
	return Response{Text: text, PromptTokens: out.Usage.PromptTokens, CompletionTokens: out.Usage.CompletionTokens}, nil
}

// chatUnsupportedTokenParam reports an explicit 400 that names the token-cap
// field as unsupported, so a compatibility retry does not hide other failures.
func chatUnsupportedTokenParam(err error, param string) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "400 ") {
		return false
	}
	_, body, found := strings.Cut(msg, ": ")
	if !found {
		body = msg
	}
	body = strings.TrimSpace(body)
	code, _, message, errParam := parseChatErrorFields(body)
	text := message
	if text == "" {
		text = body
	}
	lowerText := strings.ToLower(text)
	lowerBody := strings.ToLower(body)
	lowerParam := strings.ToLower(param)
	if !strings.Contains(lowerBody, lowerParam) && !strings.EqualFold(errParam, param) {
		return false
	}
	// Value-range and validation 400s keep the supported cap; they are not
	// unsupported-field rejections of the parameter name itself.
	if chatValueValidationCode(code) || chatValueRejectionMessage(lowerText) {
		return false
	}
	if errParam != "" && !strings.EqualFold(errParam, param) {
		return false
	}
	if param == "max_completion_tokens" {
		return strings.EqualFold(errParam, param) &&
			chatUnsupportedParamCode(code)
	}
	if chatUnsupportedParamCode(code) {
		return true
	}
	return chatUnsupportedParamMessage(lowerText, lowerParam)
}

func parseChatErrorFields(body string) (code, typ, message, param string) {
	var envelope struct {
		Error   json.RawMessage `json:"error"`
		Code    json.RawMessage `json:"code"`
		Type    string          `json:"type"`
		Message string          `json:"message"`
		Param   string          `json:"param"`
	}
	if err := json.Unmarshal([]byte(body), &envelope); err != nil {
		return "", "", "", ""
	}
	if len(bytes.TrimSpace(envelope.Error)) > 0 && string(bytes.TrimSpace(envelope.Error)) != "null" {
		var obj struct {
			Code    json.RawMessage `json:"code"`
			Type    string          `json:"type"`
			Message string          `json:"message"`
			Param   string          `json:"param"`
		}
		if json.Unmarshal(envelope.Error, &obj) == nil && (obj.Message != "" || obj.Type != "" || obj.Param != "" || len(bytes.TrimSpace(obj.Code)) > 0) {
			return chatErrorCode(obj.Code), obj.Type, obj.Message, obj.Param
		}
		var text string
		if json.Unmarshal(envelope.Error, &text) == nil {
			return "", "", text, ""
		}
	}
	return chatErrorCode(envelope.Code), envelope.Type, envelope.Message, envelope.Param
}

func chatErrorCode(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	return strings.Trim(string(raw), `"`)
}

func chatValueValidationCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "invalid_value", "out_of_range", "value_error":
		return true
	default:
		return false
	}
}

func chatUnsupportedParamCode(code string) bool {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "unsupported_parameter", "unknown_parameter", "extra_forbidden", "unrecognized_request_argument":
		return true
	default:
		return false
	}
}

func chatValueRejectionMessage(lower string) bool {
	for _, phrase := range []string{
		"unsupported value",
		"invalid value",
		"must be",
		"minimum",
		"maximum",
		"at least",
		"at most",
		"between",
		"range",
		"greater than",
		"less than",
		"exceeds",
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return chatDoesNotSupportValue(lower)
}

func chatDoesNotSupportValue(lower string) bool {
	const phrase = "does not support"
	rest := lower
	for {
		i := strings.Index(rest, phrase)
		if i < zero {
			return false
		}
		after := strings.TrimSpace(rest[i+len(phrase):])
		if after != "" {
			trimmed := strings.TrimLeft(after, `"'`)
			if trimmed != "" {
				c := trimmed[0]
				if (c >= '0' && c <= '9') || c == '-' {
					return true
				}
			}
			if strings.HasPrefix(after, `"`) || strings.HasPrefix(after, `'`) {
				return true
			}
		}
		rest = rest[i+len(phrase):]
	}
}

func chatUnsupportedParamMessage(lower, param string) bool {
	for _, phrase := range []string{
		"unsupported parameter",
		"unknown parameter",
		"unrecognized request argument",
		"unrecognized field",
		"unrecognized parameter",
		"unexpected field",
		"unexpected parameter",
		"extra inputs are not permitted",
		"invalid parameter",
		"use 'max_completion_tokens'",
		`use "max_completion_tokens"`,
		"'" + param + "' is not supported",
		`"` + param + `" is not supported`,
		param + " is not supported",
		param + " is unsupported",
		param + " unsupported",
		"unsupported " + param,
		"unsupported '" + param + "'",
		`unsupported "` + param + `"`,
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return strings.Contains(lower, "not supported") && strings.Contains(lower, param)
}

// chatContentText accepts the OpenAI string form and the later content-part
// array form so a usable answer is not dropped during response normalization.
// Unsupported JSON shapes stay decode errors so Doc Tender can fall back.
func chatContentText(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return "", nil
	}
	switch raw[0] {
	case '"':
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", err
		}
		return text, nil
	case '[':
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if err := json.Unmarshal(raw, &parts); err != nil {
			return "", err
		}
		var b strings.Builder
		for _, part := range parts {
			if part.Text == "" {
				continue
			}
			if part.Type == "" || part.Type == "text" || part.Type == "output_text" {
				b.WriteString(part.Text)
			}
		}
		return b.String(), nil
	default:
		return "", fmt.Errorf("unsupported message.content shape")
	}
}

// anthropic speaks the Anthropic messages wire.
func (r *Router) anthropic(ctx context.Context, base, key string, rt Route, req Request) (Response, error) {
	var content []map[string]any
	for _, p := range req.Parts {
		src := map[string]any{"type": "base64", "media_type": p.MediaType, "data": base64.StdEncoding.EncodeToString(p.Data)}
		switch {
		case p.Data == nil:
			content = append(content, map[string]any{"type": "text", "text": p.Text})
		case strings.HasPrefix(p.MediaType, "image/"):
			content = append(content, map[string]any{"type": "image", "source": src})
		default:
			content = append(content, map[string]any{"type": "document", "source": src})
		}
	}
	system := req.System
	if req.JSON {
		system += "\nAnswer with one JSON object and nothing else."
	}
	maxTokens := wire().AnthropicMaxTokens
	if req.MaxTokens > zero && (maxTokens <= zero || req.MaxTokens < maxTokens) {
		maxTokens = req.MaxTokens
	}
	body := map[string]any{
		"model": rt.Model, "max_tokens": maxTokens, "system": system,
		"messages": []map[string]any{{"role": "user", "content": content}},
	}
	if req.Effort != "" && req.Effort != "auto" {
		body["output_config"] = map[string]any{"effort": req.Effort}
	}
	tune(body, req.Settings, true)
	if req.Words != nil {
		body["stream"] = true
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := r.postJSON(ctx, base+"/messages", rt.Provider, key, body, &out); err != nil {
		return Response{}, err
	}
	var b strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return Response{Text: b.String(), PromptTokens: out.Usage.InputTokens, CompletionTokens: out.Usage.OutputTokens}, nil
}

func (r *Router) postJSON(ctx context.Context, url, provider, key string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	r.auth(req, provider, key)
	return r.do(req, out)
}

func (r *Router) do(req *http.Request, out any) error {
	if demo.Enabled {
		return domain.Forbidden(demo.Unavailable)
	}
	resp, err := r.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, wire().ErrorBodyBytes))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
