package doctender

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

type wireFunc func(*http.Request) (*http.Response, error)

func (f wireFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func answers(status int, body string) *http.Response {
	return &http.Response{Status: fmt.Sprint(status, " ", http.StatusText(status)), StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func TestSpeechThroughAGrokKey(t *testing.T) {
	var fields []string
	r := &Router{HTTP: &http.Client{Transport: wireFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != "https://api.x.ai/v1/stt" || req.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("sent to %s as %q", req.URL, req.Header.Get("Authorization"))
		}
		raw, _ := io.ReadAll(req.Body)
		if int64(len(raw)) != req.ContentLength {
			t.Errorf("said %d bytes, sent %d", req.ContentLength, len(raw))
		}
		for _, line := range strings.Split(string(raw), "\r\n") {
			if _, name, ok := strings.Cut(line, `form-data; name="`); ok {
				fields = append(fields, name[:strings.Index(name, `"`)])
			}
		}
		return answers(200, `{"text":"Good morning. Morning.","duration":9.5,"words":[
			{"text":"Good","start":0.1,"end":0.3,"speaker":0},{"text":"morning.","start":0.3,"end":0.8,"speaker":0},
			{"text":"Morning.","start":1.0,"end":1.4,"speaker":1},
			{"text":"Now","start":8.0,"end":8.2,"speaker":1},{"text":",","start":8.2,"end":8.2,"speaker":1}]}`), nil
	})}}
	got, err := r.transcribe(t.Context(), harness.GrokSpeechBase, "k", Route{Provider: ProviderCompatible, Model: harness.GrokSpeechModel},
		Request{Task: TaskTranscription, Terms: []string{"Dana Reyes", "", strings.Repeat("x", 51)}, Parts: []Part{{Name: "call.m4a", MediaType: "audio/mp4", Data: []byte("sound")}}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fields, []string{"model", "language", "format", "diarize", "keyterm", "file"}) {
		t.Errorf("fields %v", fields)
	}
	want := []Segment{{Start: 0.1, End: 0.8, Speaker: "Speaker 1", Text: "Good morning."}, {Start: 1, End: 1.4, Speaker: "Speaker 2", Text: "Morning."}, {Start: 8, End: 8.2, Speaker: "Speaker 2", Text: "Now,"}}
	if !slices.Equal(got.Segments, want) || got.Duration != 9.5 {
		t.Errorf("%+v", got)
	}
}

// A voice in the chat box needs its words alone, in the one form that every model gives.
func TestWordsOnly(t *testing.T) {
	for _, tc := range []struct {
		model string
		words bool
		want  string
	}{
		{"gpt-transcribe", true, "model=gpt-transcribe response_format=json"},
		{"whisper-1", true, "model=whisper-1 response_format=json"},
		{openAIDiarize, true, "chunking_strategy=auto model=" + openAIDiarize + " response_format=json"},
		{"whisper-1", false, "model=whisper-1 response_format=verbose_json timestamp_granularities[]=segment"},
		{openAIDiarize, false, "chunking_strategy=auto model=" + openAIDiarize + " response_format=diarized_json"},
	} {
		r := &Router{HTTP: &http.Client{Transport: wireFunc(func(req *http.Request) (*http.Response, error) {
			if err := req.ParseMultipartForm(1 << 20); err != nil {
				t.Error(err)
			}
			var got []string
			for name, values := range req.MultipartForm.Value {
				got = append(got, name+"="+values[0])
			}
			slices.Sort(got)
			if strings.Join(got, " ") != tc.want {
				t.Errorf("sent %v, want %s", got, tc.want)
			}
			return answers(200, `{"text":"Call the clerk."}`), nil
		})}}
		got, err := r.transcribe(t.Context(), wire().OpenAIBaseURL, "k", Route{Provider: ProviderOpenAI, Model: tc.model},
			Request{Task: TaskTranscription, WordsOnly: tc.words, Parts: []Part{{Name: "voice.webm", MediaType: "audio/webm", Data: []byte("sound")}}})
		if err != nil || got.Text != "Call the clerk." {
			t.Errorf("%s: %+v %v", tc.model, got, err)
		}
	}
}

func TestSpeechThroughOpenRouter(t *testing.T) {
	var asked []map[string]any
	r := &Router{HTTP: &http.Client{Transport: wireFunc(func(req *http.Request) (*http.Response, error) {
		var body map[string]any
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		asked = append(asked, body)
		if body["diarize"] != nil {
			return answers(400, `{"error":{"message":"diarize is not supported"}}`), nil
		}
		return answers(200, `{"text":"Hello.","segments":[{"start":0,"end":1,"text":"Hello."}]}`), nil
	})}}
	for range 2 {
		got, err := r.transcribe(t.Context(), openRouterBase, "k", Route{Provider: ProviderCompatible, Model: "test/one-voice"},
			Request{Task: TaskTranscription, noLogging: true, Parts: []Part{{Name: "a.WAV", Data: []byte("sound")}}})
		if err != nil || len(got.Segments) != 1 || got.Segments[0].Text != "Hello." {
			t.Fatalf("%+v %v", got, err)
		}
	}
	if len(asked) != 3 {
		t.Fatalf("asked %d times: a model that can't tell speakers apart is asked for them once", len(asked))
	}
	for _, body := range asked {
		audio, _ := body["input_audio"].(map[string]any)
		keeps, _ := body["provider"].(map[string]any)
		if audio["format"] != "wav" || audio["data"] != base64.StdEncoding.EncodeToString([]byte("sound")) || keeps["data_collection"] != "deny" {
			t.Errorf("%v", body)
		}
	}
}

func TestWhichModelsTranscribe(t *testing.T) {
	broker := &http.Client{Transport: wireFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != openRouterBase+"/audio/transcriptions/models" {
			t.Errorf("asked %s", req.URL)
		}
		times := `"output_modalities":[{"type":"transcription","supported_parameters":{"response_format":{"values":["json","verbose_json"]},"timestamp_granularities":{"items":{"values":["segment"]}}}}]`
		return answers(200, `{"data":[{"id":"x-ai/grok-stt","name":"Grok STT",`+times+`},{"id":"some/plain-text","name":"Plain","output_modalities":[{"type":"transcription","supported_parameters":{}}]}]}`), nil
	})}
	for _, tc := range []struct {
		name, base string
		listed     []string
		want       string
	}{
		{"Grok", harness.GrokSpeechBase, []string{"grok-4.7"}, harness.GrokSpeechModel},
		{"OpenRouter", openRouterBase, []string{"openai/whisper-chat"}, "x-ai/grok-stt"},
		{"OpenAI", wire().OpenAIBaseURL, []string{"gpt-6-sol", "whisper-1", "gpt-4o-transcribe", openAIDiarize}, openAIDiarize + " whisper-1"},
		{"NVIDIA", nvidiaBase, []string{"nvidia/parakeet-tdt"}, ""},
		{"own server", "https://speech.office.example/v1", []string{"qwen", "Systran/faster-whisper-large-v3"}, "Systran/faster-whisper-large-v3"},
	} {
		var got []string
		list := withSpeech(t.Context(), broker, tc.base, inference.Listing{IDs: tc.listed})
		for id := range list.Speech {
			got = append(got, id)
			if !slices.Contains(list.IDs, id) {
				t.Errorf("%s: %s is not listed", tc.name, id)
			}
		}
		slices.Sort(got)
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%s: %v, want %s", tc.name, got, tc.want)
		}
	}
}

// Grok hears a whole recording at once, so a voice keeps its name; others get pieces.
func TestARecordingGoesToGrokWhole(t *testing.T) {
	f := wavFormat{AudioFormat: 1, Channels: 1, SampleRate: 16000, ByteRate: 32000, BlockAlign: 2, BitsPerSample: 16}
	wav := wavBytes(f, make([]byte, 32000*60*20)) // 20 minutes, 38 MB
	s := &Service{}
	for base, pieces := range map[string]int{harness.GrokSpeechBase: 1, "https://api.openai.com/v1": 4} {
		takes := speechFactsFor(base)
		window := 5 * time.Minute
		if takes.whole {
			var err error
			if window, err = s.speechWindow(t.Context(), takes); err != nil {
				t.Fatal(err)
			}
		}
		audio, err := wavChunks("a.wav", wav, window, takes)
		if err != nil {
			t.Fatal(err)
		}
		heard := &hearing{}
		s.d.Models = heard
		got, err := s.transcribe(t.Context(), &work{job: &Job{}}, audio, false, false)
		if err != nil || heard.calls != pieces {
			t.Fatalf("%s: %d calls, want %d (%v)", base, heard.calls, pieces, err)
		}
		if named := got.segments[0].Speaker; (named == "Speaker 1") != (pieces == 1) {
			t.Errorf("%s: %q", base, named)
		}
	}
	if !speechFactsFor(harness.GrokSpeechBase).reads("Visit.MP4", 90_000_000) || speechFactsFor(harness.GrokSpeechBase).reads("a.wma", 1) || speechFactsFor(openRouterBase).reads("a.wav", 20_000_000) {
		t.Error("the files a provider reads are wrong")
	}
}

type hearing struct {
	Models
	calls int
}

func (h *hearing) Call(context.Context, Request) (Response, error) {
	h.calls++
	return Response{Segments: []Segment{{Speaker: "Speaker 1", Text: "hi", End: 1}}}, nil
}

// signedInGrok stands in for a Grok sign-in.
type signedInGrok struct {
	Harness
	fail error
	sent harness.Recording
}

func (g *signedInGrok) Transcribe(ctx context.Context, _ string, r harness.Recording) ([]byte, error) {
	if err := r.Sending(ctx); err != nil {
		return nil, err
	}
	g.sent = r
	return []byte(`{"text":"Hello","words":[{"text":"Hello","start":0,"end":1,"speaker":0}]}`), g.fail
}

func TestSpeechThroughAGrokSignIn(t *testing.T) {
	grok := &signedInGrok{}
	tr := PasuTransport{Timeout: time.Second, Harness: grok}
	to := inference.Dispatch{Connection: inference.Connection{Provider: inference.Harness, EndpointID: "opencode.xai"}, Model: harness.GrokSpeechModel, Operation: inference.Automation}
	req := Request{Task: TaskTranscription, Parts: []Part{{Name: "a.wav", MediaType: "audio/wav", Data: []byte("RIFF")}}}
	yes := func(context.Context) (string, error) { return "", nil }
	got, facts, err := tr.Call(t.Context(), to, yes, nil, req)
	if err != nil || !facts.Sent || len(got.Segments) != 1 || got.Segments[0].Speaker != "Speaker 1" || grok.sent.Audio.Name != "a.wav" || grok.sent.Model != harness.GrokSpeechModel {
		t.Fatalf("%+v %+v %v", got, facts, err)
	}
	// A record that can't be made stops the recording before it leaves.
	grok.sent = harness.Recording{}
	stop := errors.New("no record")
	if _, facts, err = tr.Call(t.Context(), to, yes, func(context.Context) error { return stop }, req); !errors.Is(err, stop) || facts.Sent || grok.sent.Model != "" {
		t.Fatalf("%+v %v", facts, err)
	}
	grok.fail = errors.New("401")
	if _, _, err = tr.Call(t.Context(), to, yes, nil, req); !errors.Is(err, inference.ErrProvider) {
		t.Fatal(err)
	}
}

func TestJobsForSecondOpinions(t *testing.T) {
	jobs := map[string]Assigned{JobEveryday: {Model: "day"}, JobCheck: {Model: "check"}, CheckJob(TaskOCR): {Model: "check-ocr"}, JobSpeech: {Model: "hear"}}
	for _, tc := range []struct {
		task  string
		check bool
		want  string
	}{{TaskOCR, false, "day"}, {TaskOCR, true, "check-ocr"}, {TaskLabeling, true, "check"}, {TaskTranscription, false, "hear"}} {
		if got, err := assigned(jobs, tc.task, tc.check); err != nil || got.Model != tc.want {
			t.Errorf("%s %v: %v %v", tc.task, tc.check, got, err)
		}
	}
	if _, err := assigned(jobs, TaskTranscription, true); !errors.Is(err, ErrNoCheckModel) {
		t.Error(err)
	}
	jobs[JobSpeechAgain] = Assigned{Model: "again"}
	if got, err := assigned(jobs, TaskTranscription, true); err != nil || got.Model != "again" {
		t.Errorf("%v %v", got, err)
	}
}
