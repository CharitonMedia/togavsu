package doctender

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// The providers whose transcription has a form of its own. Every other one speaks OpenAI's.
const (
	openRouterBase = "https://openrouter.ai/api/v1"
	nvidiaBase     = "https://integrate.api.nvidia.com/v1"
	openCodeBase   = "https://opencode.ai/inference/openai/v1"
	// openAIDiarize is OpenAI's one model that tells speakers apart.
	openAIDiarize = "gpt-4o-transcribe-diarize"
)

func grokBase(base string) bool {
	return base == harness.GrokSpeechBase || base == "https://api.grok.com/v1"
}

// speechFacts is what a provider takes as one recording.
type speechFacts struct {
	limit int64
	// whole means that one request can hold hours, so a recording isn't cut into pieces and
	// a speaker keeps one name from start to end.
	whole bool
	// files lists the endings it reads as they are; nil means any.
	files []string
}

var grokFiles = []string{".wav", ".mp3", ".ogg", ".opus", ".flac", ".aac", ".mp4", ".m4a", ".mkv", ".webm", ".avi", ".mov"}

func speechFactsFor(base string) speechFacts {
	switch {
	case grokBase(base):
		return speechFacts{limit: wire().SpeechWholeBytes, whole: true, files: grokFiles}
	case base == openRouterBase:
		return speechFacts{limit: wire().SpeechBrokerBytes, files: []string{".wav", ".mp3", ".flac", ".m4a", ".ogg", ".webm", ".aac"}}
	}
	return speechFacts{limit: wire().TranscriptionRequestBytes}
}

// reads reports whether a recording can go as the file it is.
func (f speechFacts) reads(name string, size int) bool {
	return int64(size) <= f.limit && (f.files == nil || slices.Contains(f.files, strings.ToLower(path.Ext(name))))
}

// speechFacts asks the live router which provider hears recordings, or hears them the second
// time.
func (s *Service) speechFacts(ctx context.Context, check bool) speechFacts {
	r, ok := s.d.Models.(*Router)
	if !ok {
		return speechFactsFor("")
	}
	rt, err := r.Route(ctx, TaskTranscription, check)
	if check && errors.Is(err, ErrNoCheckModel) {
		return s.speechFacts(ctx, false) // the same model hears it again
	}
	if err != nil {
		return speechFactsFor("")
	}
	if id, ok := ConnectionID(rt.Provider); ok && r.Connections != nil {
		return speechFactsFor(r.Connections.Address(ctx, id))
	}
	base, _ := r.baseURL(ctx, rt.Provider)
	return speechFactsFor(base)
}

// speechNames recognizes the speech models of a server that says nothing else about them.
var speechNames = regexp.MustCompile(`(?i)whisper|transcribe|speech-to-text|voxtral|parakeet|canary|-asr|-stt`)

// openAISpeech are OpenAI's models that say when each thing was said, which a transcript
// needs. The others return bare text.
var openAISpeech = []string{"whisper-1", openAIDiarize}

// openAIVoice are the ones that return bare text. They can type what a person says.
var openAIVoice = regexp.MustCompile(`^gpt-(4o-(mini-)?)?transcribe(-\d{4}-\d{2}-\d{2})?$`)

// HearsVoice reports whether a model can type what a person says: one that is marked for
// recordings, or one of OpenAI's that gives no times.
func HearsVoice(base, model string, speech bool) bool {
	return speech || OnlyHearsVoice(base, model)
}

// OnlyHearsVoice reports whether a model does that and nothing else.
func OnlyHearsVoice(base, model string) bool {
	return base == wire().OpenAIBaseURL && openAIVoice.MatchString(model)
}

// withSpeech marks the models that transcribe, and adds the ones that a provider keeps out
// of its model list.
func withSpeech(ctx context.Context, client *http.Client, base string, list inference.Listing) inference.Listing {
	list.Speech = map[string]bool{}
	add := func(id, name string) {
		if !slices.Contains(list.IDs, id) {
			list.IDs = append(list.IDs, id)
		}
		if list.Names == nil {
			list.Names = map[string]string{}
		}
		list.Names[id], list.Speech[id] = name, true
	}
	switch {
	case grokBase(base):
		add(harness.GrokSpeechModel, harness.GrokSpeechName)
	case base == openRouterBase:
		for _, m := range openRouterSpeech(ctx, client) {
			add(m.ID, m.Name)
		}
	case base == nvidiaBase: // its hosted service has no transcription
	default:
		for _, id := range list.IDs {
			if base == wire().OpenAIBaseURL && !slices.Contains(openAISpeech, id) || !speechNames.MatchString(id) ||
				base == openCodeBase && !strings.HasPrefix(id, "whisper-") {
				continue
			}
			list.Speech[id] = true
		}
	}
	return list
}

type openRouterModel struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Outputs []struct {
		Type       string `json:"type"`
		Parameters struct {
			Format struct {
				Values []string `json:"values"`
			} `json:"response_format"`
			Times struct {
				Items struct {
					Values []string `json:"values"`
				} `json:"items"`
			} `json:"timestamp_granularities"`
		} `json:"supported_parameters"`
	} `json:"output_modalities"`
}

// openRouterSpeech lists OpenRouter's transcription models that give times. OpenRouter
// leaves them out of the list of an account's models.
func openRouterSpeech(ctx context.Context, client *http.Client) []openRouterModel {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, openRouterBase+"/audio/transcriptions/models", nil)
	if err != nil {
		return nil
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	var out struct {
		Data []openRouterModel `json:"data"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, domain.PasuInferenceReplyMaxBytes)).Decode(&out) != nil {
		return nil
	}
	return slices.DeleteFunc(out.Data, func(m openRouterModel) bool {
		for _, o := range m.Outputs {
			if o.Type == "transcription" && slices.Contains(o.Parameters.Format.Values, "verbose_json") && slices.Contains(o.Parameters.Times.Items.Values, "segment") {
				return !inference.ValidModelID(m.ID)
			}
		}
		return true
	})
}

// recorded is the recording in a request.
func recorded(req Request) Part {
	for _, p := range req.Parts {
		if p.Data != nil {
			return p
		}
	}
	return Part{}
}

// transcribe turns one recording, or one piece of it, into timed lines, in the provider's
// own form.
func (r *Router) transcribe(ctx context.Context, base, key string, rt Route, req Request) (Response, error) {
	audio := recorded(req)
	if base == openRouterBase {
		return r.openRouterSpeech(ctx, key, rt, audio, req.noLogging)
	}
	var hreq *http.Request
	var err error
	if grokBase(base) {
		hreq, err = harness.GrokSpeechRequest(ctx, base, rt.Model, harness.Part{Name: audio.Name, MediaType: audio.MediaType, Data: audio.Data}, req.Terms...)
	} else {
		hreq, err = openAISpeechRequest(ctx, base, rt.Model, audio, req.WordsOnly)
	}
	if err != nil {
		return Response{}, err
	}
	r.auth(hreq, rt.Provider, key)
	var raw json.RawMessage
	if err := r.do(hreq, &raw); err != nil {
		return Response{}, err
	}
	return readSpeech(raw)
}

type formField struct{ name, value string }

func openAISpeechRequest(ctx context.Context, base, model string, audio Part, wordsOnly bool) (*http.Request, error) {
	fields := []formField{{"model", model}, {"response_format", "verbose_json"}, {"timestamp_granularities[]", "segment"}}
	form := "diarized_json"
	if wordsOnly {
		form = "json" // the one form that all of them know
		fields = []formField{{"model", model}, {"response_format", form}}
	}
	if model == openAIDiarize {
		fields = []formField{{"model", model}, {"response_format", form}, {"chunking_strategy", "auto"}}
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, f := range fields {
		if err := mw.WriteField(f.name, f.value); err != nil {
			return nil, err
		}
	}
	fw, err := mw.CreateFormFile("file", audio.Name)
	if err != nil {
		return nil, err
	}
	if _, err := fw.Write(audio.Data); err != nil {
		return nil, err
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/audio/transcriptions", &buf)
	if err != nil {
		return nil, err
	}
	hreq.Header.Set("Content-Type", mw.FormDataContentType())
	return hreq, nil
}

// oneVoice remembers the OpenRouter models that refuse to tell speakers apart.
var oneVoice sync.Map

// openRouterSpeech sends the recording as JSON, because only that form can ask for
// providers that keep nothing.
func (r *Router) openRouterSpeech(ctx context.Context, key string, rt Route, audio Part, noLogging bool) (Response, error) {
	body := map[string]any{"model": rt.Model, "response_format": "verbose_json", "timestamp_granularities": []string{"segment", "word"},
		"input_audio": map[string]any{"data": base64.StdEncoding.EncodeToString(audio.Data), "format": strings.TrimPrefix(strings.ToLower(path.Ext(audio.Name)), ".")}}
	if noLogging {
		body["provider"] = map[string]any{"data_collection": "deny"}
	}
	var raw json.RawMessage
	send := func() error {
		return r.postJSON(ctx, openRouterBase+"/audio/transcriptions", rt.Provider, key, body, &raw)
	}
	_, plain := oneVoice.Load(rt.Model)
	if !plain {
		body["diarize"] = true
	}
	err := send()
	if err != nil && !plain && strings.HasPrefix(err.Error(), "400 ") {
		delete(body, "diarize")
		if err = send(); err == nil {
			oneVoice.Store(rt.Model, true)
		}
	}
	if err != nil {
		return Response{}, err
	}
	return readSpeech(raw)
}

type spokenWord struct {
	Text    string          `json:"text"`
	Word    string          `json:"word"`
	Start   float64         `json:"start"`
	End     float64         `json:"end"`
	Speaker json.RawMessage `json:"speaker"`
}

// readSpeech reads every provider's answer: lines with times, or words with times that make
// the lines here.
func readSpeech(raw []byte) (Response, error) {
	var out struct {
		Text     string       `json:"text"`
		Duration float64      `json:"duration"`
		Segments []spokenWord `json:"segments"`
		Words    []spokenWord `json:"words"`
		Usage    struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return Response{}, err
	}
	resp := Response{Text: out.Text, Duration: out.Duration, PromptTokens: out.Usage.InputTokens, CompletionTokens: out.Usage.OutputTokens}
	voiced := func(list []spokenWord) bool {
		return slices.ContainsFunc(list, func(w spokenWord) bool { return speakerName(w.Speaker) != "" })
	}
	if len(out.Segments) > zero && (voiced(out.Segments) || !voiced(out.Words)) {
		for _, v := range out.Segments {
			resp.Segments = append(resp.Segments, Segment{Start: v.Start, End: v.End, Speaker: speakerName(v.Speaker), Text: v.Text})
		}
		return resp, nil
	}
	resp.Segments = spokenLines(out.Words)
	return resp, nil
}

// speakerName is how a transcript names a voice. Providers count voices from zero, or give
// them letters.
func speakerName(raw json.RawMessage) string {
	var n *int
	if json.Unmarshal(raw, &n) == nil && n != nil {
		return "Speaker " + strconv.Itoa(*n+one)
	}
	var name string
	_ = json.Unmarshal(raw, &name)
	return strings.TrimSpace(name)
}

// spokenLines puts words together into lines. A line ends when another person speaks, after
// a pause, or at the end of a sentence once it is long.
func spokenLines(words []spokenWord) []Segment {
	var out []Segment
	for _, w := range words {
		text, who := strings.TrimSpace(w.Text+w.Word), speakerName(w.Speaker)
		if text == "" {
			continue
		}
		if len(out) > zero {
			line := &out[len(out)-one]
			long := w.End-line.Start > wire().SpeechLineSeconds && strings.ContainsAny(line.Text[len(line.Text)-one:], ".?!")
			if who == line.Speaker && w.Start-line.End <= wire().SpeechPauseSeconds && !long {
				if !strings.ContainsAny(text[:one], ",.?!;:'") {
					line.Text += " "
				}
				line.Text, line.End = line.Text+text, max(line.End, w.End)
				continue
			}
		}
		out = append(out, Segment{Start: w.Start, End: w.End, Speaker: who, Text: text})
	}
	return out
}
