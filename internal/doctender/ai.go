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
	"math"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/CharitonMedia/togavsu/internal/demo"
	"github.com/CharitonMedia/togavsu/internal/domain"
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
	// JSON asks for a JSON object answer.
	JSON bool
	// Compared marks a call whose answer is compared with the task's other model (the
	// check model for an answer, the answering model for a check). Its fallback never
	// lands on that side's configured model, and its caller refuses the comparison when
	// both answers came from one model, whatever route each side took.
	Compared bool
	// validAnswer affects only the logged result, never provider or retry selection.
	validAnswer func(string) bool
	FileID      domain.ID
	MatterID    domain.ID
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
	Failed           bool // An attempted call did not produce a usable response.
	usageReported    bool
	auditUsage       bool
	previousUsage    *Response
	Segments         []Segment
	Duration         float64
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

// Health implements Models with each provider's model list.
func (r *Router) Health(ctx context.Context, provider string) error {
	if demo.Enabled {
		return domain.Forbidden(demo.Unavailable)
	}
	base, err := r.baseURL(ctx, provider)
	if err != nil {
		return err
	}
	if base == "" {
		return fmt.Errorf("no endpoint for %s", provider)
	}
	key, err := r.key(ctx, provider)
	if err != nil {
		return err
	}
	ctx, cancel, err := r.withTimeout(ctx)
	if err != nil {
		return err
	}
	defer cancel()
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
	if resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("health check refused: %s", resp.Status)
	}
	return nil
}

func (r *Router) client() *http.Client {
	if r.HTTP != nil {
		return r.HTTP
	}
	return http.DefaultClient
}

func (r *Router) withTimeout(ctx context.Context) (context.Context, context.CancelFunc, error) {
	raw, err := r.get(ctx, "ai.timeout")
	if err != nil {
		return nil, nil, err
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return nil, nil, err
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
			return r.rejectCategoryCall(ctx, req, resp, Route{}, err)
		}
		fb, ok := r.fallbackRoute(ctx, req.Task, rt)
		if !ok {
			return r.rejectCategoryCall(ctx, req, resp, Route{}, err)
		}
		if other, oerr := r.Route(ctx, req.Task, !req.Check); req.Compared && oerr == nil && other == fb {
			return r.rejectCategoryCall(ctx, req, resp, Route{}, fmt.Errorf("%w (the fallback, %s/%s, is the model this answer is compared with, so it was not used)", err, fb.Provider, fb.Model))
		}
		primary := resp
		resp, err = r.callRoute(ctx, fb, req)
		if err != nil {
			if resp.Provider == "" {
				return r.rejectCategoryCall(ctx, req, primary, Route{}, err)
			}
			resp.FellBack = true
			previous := Route{}
			if primary.Provider != "" {
				previous = rt
				resp.previousUsage = &primary
			}
			return r.rejectCategoryCall(ctx, req, resp, previous, err)
		}
		resp.FellBack = true
		if req.validAnswer != nil {
			if primary.Provider == "" {
				return r.finishCall(ctx, req, resp, Route{})
			}
			resp.previousUsage = &primary
		}
		return r.finishCall(ctx, req, resp, rt)
	}
	return r.finishCall(ctx, req, resp, Route{})
}

// Only the categorizing request asks the router to audit terminal failures.
// callRoute names the provider only after it enters the provider call, so a
// missing route or key does not invent an attempt.
func (r *Router) rejectCategoryCall(ctx context.Context, req Request, resp Response, fallback Route, cause error) (Response, error) {
	if req.validAnswer == nil || resp.Provider == "" {
		return Response{}, cause
	}
	resp.Failed = true
	if _, err := r.finishCall(ctx, req, resp, fallback); err != nil {
		return Response{}, errors.Join(cause, err)
	}
	return Response{}, cause
}

func (r *Router) finishCall(ctx context.Context, req Request, resp Response, fallback Route) (Response, error) {
	if req.validAnswer != nil {
		resp.auditUsage = true
		if !resp.Failed {
			resp.Failed = !req.validAnswer(resp.Text)
		}
	}
	if r.Log != nil {
		if err := r.Log(ctx, req.Task, resp, fallback, req.FileID, req.MatterID); err != nil {
			return Response{}, err
		}
	}
	return resp, nil
}

func (r *Router) callRoute(ctx context.Context, rt Route, req Request) (Response, error) {
	base, err := r.baseURL(ctx, rt.Provider)
	if err != nil {
		return Response{}, err
	}
	key, err := r.key(ctx, rt.Provider)
	if err != nil {
		return Response{}, err
	}
	ctx, cancel, err := r.withTimeout(ctx)
	if err != nil {
		return Response{}, err
	}
	defer cancel()
	var capture *categoryWireCapture
	if req.validAnswer != nil {
		capture = &categoryWireCapture{}
		ctx = context.WithValue(ctx, categoryWireKey{}, capture)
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
	if capture != nil {
		if !capture.attempted {
			return Response{}, err
		}
		resp.PromptTokens, resp.CompletionTokens = capture.usage.PromptTokens, capture.usage.CompletionTokens
		resp.usageReported = capture.usage.usageReported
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
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     *int `json:"prompt_tokens"`
			CompletionTokens *int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := r.postJSON(ctx, base+"/chat/completions", rt.Provider, key, body, &out); err != nil {
		return Response{}, err
	}
	resp := responseUsage(out.Usage.PromptTokens, out.Usage.CompletionTokens)
	if len(out.Choices) == 0 {
		return resp, errors.New("model returned no choices")
	}
	resp.Text = out.Choices[0].Message.Content
	return resp, nil
}

// A missing counter is not a provider's report of zero tokens.
func responseUsage(input, output *int) Response {
	var resp Response
	if input != nil {
		resp.PromptTokens = *input
	}
	if output != nil {
		resp.CompletionTokens = *output
	}
	resp.usageReported = input != nil && output != nil
	return resp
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
	body := map[string]any{
		"model": rt.Model, "max_tokens": wire().AnthropicMaxTokens, "system": system,
		"messages": []map[string]any{{"role": "user", "content": content}},
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			InputTokens  *int `json:"input_tokens"`
			OutputTokens *int `json:"output_tokens"`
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
	resp := responseUsage(out.Usage.InputTokens, out.Usage.OutputTokens)
	resp.Text = b.String()
	return resp, nil
}

// transcribe speaks the OpenAI audio transcription wire with segment timestamps.
func (r *Router) transcribe(ctx context.Context, base, key string, rt Route, req Request) (Response, error) {
	var audio Part
	for _, p := range req.Parts {
		if p.Data != nil {
			audio = p
		}
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile("file", audio.Name)
	if err != nil {
		return Response{}, err
	}
	if _, err := fw.Write(audio.Data); err != nil {
		return Response{}, err
	}
	for k, v := range map[string]string{"model": rt.Model, "response_format": "verbose_json", "timestamp_granularities[]": "segment"} {
		if err := mw.WriteField(k, v); err != nil {
			return Response{}, err
		}
	}
	if err := mw.Close(); err != nil {
		return Response{}, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/audio/transcriptions", &buf)
	if err != nil {
		return Response{}, err
	}
	hreq.Header.Set("Content-Type", mw.FormDataContentType())
	r.auth(hreq, rt.Provider, key)
	var out struct {
		Text     string    `json:"text"`
		Duration float64   `json:"duration"`
		Segments []Segment `json:"segments"`
		Usage    struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := r.do(hreq, &out); err != nil {
		return Response{}, err
	}
	return Response{Text: out.Text, Segments: out.Segments, Duration: out.Duration, PromptTokens: out.Usage.InputTokens, CompletionTokens: out.Usage.OutputTokens}, nil
}

func (r *Router) postJSON(ctx context.Context, url, provider, key string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		if ctx.Value(categoryWireKey{}) != nil {
			return errors.New("categorizing provider request could not be prepared")
		}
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
	capture, _ := req.Context().Value(categoryWireKey{}).(*categoryWireCapture)
	if capture != nil {
		if err := req.Context().Err(); err != nil {
			return err
		}
		capture.attempted = true
	}
	resp, err := r.client().Do(req)
	if err != nil {
		if capture != nil {
			if cause := req.Context().Err(); cause != nil {
				return cause
			}
			return errors.New("categorizing provider request failed")
		}
		return err
	}
	defer resp.Body.Close()
	if capture != nil {
		return decodeCategoryWire(resp, out, capture)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, wire().ErrorBodyBytes))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(msg)))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Categorizing responses are short JSON objects. Bound the wire read and
// capture only numeric billing counters, separately from the answer schema.
const categoryReplyLimit = 1 << 20

// The sealed call log stores token totals as PostgreSQL INTEGER.
const maxCategoryTokens = math.MaxInt32

type categoryWireKey struct{}

type categoryWireCapture struct {
	attempted bool
	usage     Response
}

func decodeCategoryWire(resp *http.Response, out any, capture *categoryWireCapture) error {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(categoryReplyLimit+one)))
	complete := err == nil && len(raw) <= categoryReplyLimit
	if complete {
		capture.usage = categoryWireUsage(raw)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("categorizing provider answered HTTP %d", resp.StatusCode)
	}
	if !complete || json.Unmarshal(raw, out) != nil {
		return errors.New("categorizing provider response could not be read")
	}
	return nil
}

func categoryWireUsage(raw []byte) Response {
	var envelope struct {
		Usage map[string]json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return Response{}
	}
	token := func(primary, alternate string) *int {
		value := envelope.Usage[primary]
		if len(value) == zero {
			value = envelope.Usage[alternate]
		}
		var count *int
		if json.Unmarshal(value, &count) != nil || count == nil || (*count < zero || *count > maxCategoryTokens) {
			return nil
		}
		return count
	}
	return responseUsage(token("prompt_tokens", "input_tokens"), token("completion_tokens", "output_tokens"))
}
