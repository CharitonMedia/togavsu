package harness

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// Grok's transcription, for a sign-in and for a key alike.
const (
	GrokSpeechBase  = "https://api.x.ai/v1"
	GrokSpeechModel = "grok-voice-transcribe-2.0"
	GrokSpeechName  = "Grok Voice Transcribe 2.0"
	grokProvider    = "xai"
)

// silence is one quiet second.
//
//go:embed silence.wav
var silence []byte

// Recording is one recording to transcribe.
type Recording struct {
	Model string
	Audio Part
	// Terms are names that the recording is likely to hold. Only Grok takes them.
	Terms []string
	// Sending runs right before the recording leaves; an error there stops it.
	Sending func(context.Context) error
}

// GrokSpeechRequest asks Grok to transcribe a whole recording: every speaker told apart,
// every word with its time, numbers written as people write them. The recording is sent as
// it is read, never copied. Grok listens for the terms.
func GrokSpeechRequest(ctx context.Context, base, model string, audio Part, terms ...string) (*http.Request, error) {
	var head bytes.Buffer
	form := multipart.NewWriter(&head)
	// The file has to come last: xAI may leave out any field after it.
	fields := []struct{ name, value string }{{"model", model}, {"language", "en"}, {"format", "true"}, {"diarize", "true"}}
	for _, term := range terms {
		if len(fields) < domain.GrokTermsMax && term != "" && len([]rune(term)) <= domain.GrokTermChars {
			fields = append(fields, struct{ name, value string }{"keyterm", term})
		}
	}
	for _, field := range fields {
		if err := form.WriteField(field.name, field.value); err != nil {
			return nil, err
		}
	}
	if _, err := form.CreateFormFile("file", audio.Name); err != nil {
		return nil, err
	}
	tail := "\r\n--" + form.Boundary() + "--\r\n"
	body := func() (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(bytes.NewReader(head.Bytes()), bytes.NewReader(audio.Data), strings.NewReader(tail))), nil
	}
	first, _ := body()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/stt", first)
	if err != nil {
		return nil, err
	}
	req.GetBody = body
	req.ContentLength = int64(head.Len() + len(audio.Data) + len(tail))
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req, nil
}

// Transcribe sends a recording with an account's own sign-in and returns the answer: the text
// with its words or lines and their times.
func (m *Manager) Transcribe(ctx context.Context, endpoint string, r Recording) ([]byte, error) {
	own, mark := cut(endpoint)
	switch own {
	case openCodeEndpoint + ownProvider:
		return m.openCodeSpeech(ctx, mark, r)
	case openCodeEndpoint + grokProvider:
	default:
		return nil, ErrPart
	}
	var out []byte
	err := m.openCode(ctx, mark, func(s openCodeAPI) error {
		token, err := m.grokToken(ctx, mark, s)
		if err != nil {
			return err
		}
		if r.Sending != nil {
			if err := r.Sending(ctx); err != nil {
				return err
			}
		}
		out, err = m.grokSpeech(ctx, token, r.Model, r.Audio, r.Terms...)
		return err
	})
	return out, err
}

func (m *Manager) openCodeSpeech(ctx context.Context, mark string, r Recording) ([]byte, error) {
	from, id := m.routed(ownProvider, r.Model)
	var got struct {
		Data struct {
			Text     string  `json:"text"`
			Duration float64 `json:"duration"`
			Segments []struct {
				Text  string  `json:"text"`
				Start float64 `json:"startSeconds"`
				End   float64 `json:"endSeconds"`
			} `json:"segments"`
		} `json:"data"`
	}
	err := m.openCode(ctx, mark, func(s openCodeAPI) error {
		if err := (Request{Sending: r.Sending}).sending(ctx); err != nil {
			return err
		}
		return s.api(ctx, http.MethodPost, "/api/experimental/generate/transcription", map[string]any{
			"model": map[string]any{"providerID": from, "id": id}, "timestamps": "segment", "language": "en",
			"audio": map[string]any{"data": r.Audio.Data, "mime": r.Audio.MediaType, "name": r.Audio.Name}}, &got)
	})
	if err != nil {
		return nil, m.refusedBy(err, r.Model)
	}
	lines := make([]map[string]any, 0, len(got.Data.Segments))
	for _, v := range got.Data.Segments {
		lines = append(lines, map[string]any{"text": v.Text, "start": v.Start, "end": v.End})
	}
	return json.Marshal(map[string]any{"text": got.Data.Text, "duration": got.Data.Duration, "segments": lines})
}

// refusedBy logs why OpenCode turned a call away, and keeps its words out of the error.
func (m *Manager) refusedBy(err error, model string) error {
	var refused *apiError
	if errors.As(err, &refused) {
		m.logger().Warn("opencode call failed", "provider", ownProvider, "model", model, "error", err)
		return ErrRefused
	}
	return err
}

// Question asks a model to pick one of some choices.
type Question struct {
	Model string
	// Ask says what to decide, and Text is what it is decided about.
	Ask, Text string
	Choices   []Choice
	// Sending runs right before the text leaves; an error there stops it.
	Sending func(context.Context) error
}

// Choice is one possible answer and what it stands for.
type Choice struct{ Key, About string }

// Decided is the choice a model picked, and how sure it is, from 0 to 1.
type Decided struct {
	Key                       string
	Confidence                float64
	InputTokens, OutputTokens int
}

// Decide puts a question to one of the decision models that an OpenCode account brings.
func (m *Manager) Decide(ctx context.Context, endpoint string, q Question) (Decided, error) {
	own, mark := cut(endpoint)
	if own != openCodeEndpoint+ownProvider {
		return Decided{}, ErrPart
	}
	from, id := m.routed(ownProvider, q.Model)
	choices := make([]map[string]any, 0, len(q.Choices))
	for _, c := range q.Choices {
		choices = append(choices, map[string]any{"value": c.Key, "description": c.About})
	}
	var got struct {
		Data struct {
			Answers []struct {
				Type       string  `json:"type"`
				Choice     string  `json:"choice"`
				Confidence float64 `json:"confidence"`
			} `json:"answers"`
			Tokens struct {
				Input  int `json:"input"`
				Output int `json:"output"`
			} `json:"tokens"`
		} `json:"data"`
	}
	err := m.openCode(ctx, mark, func(s openCodeAPI) error {
		if err := (Request{Sending: q.Sending}).sending(ctx); err != nil {
			return err
		}
		return s.api(ctx, http.MethodPost, "/api/experimental/generate/decisions", map[string]any{
			"model": map[string]any{"providerID": from, "id": id}, "input": []map[string]any{{"type": "text", "text": q.Text}},
			"questions": []map[string]any{{"type": "choice", "name": "category", "instructions": q.Ask, "choices": choices}}}, &got)
	})
	if err != nil {
		return Decided{}, m.refusedBy(err, q.Model)
	}
	for _, a := range got.Data.Answers {
		if a.Type == "choice" {
			return Decided{Key: a.Choice, Confidence: a.Confidence, InputTokens: got.Data.Tokens.Input, OutputTokens: got.Data.Tokens.Output}, nil
		}
	}
	return Decided{}, ErrRefused
}

// grokToken returns the account's current token. OpenCode renews it when it asks something,
// so an old one takes one word first.
func (m *Manager) grokToken(ctx context.Context, mark string, s openCodeAPI) (string, error) {
	for renewed := false; ; renewed = true {
		list, err := s.credentials(ctx)
		if err != nil {
			return "", err
		}
		list = slices.DeleteFunc(list, func(c openCodeCredential) bool { return c.Integration != grokProvider || !c.Active })
		var token struct {
			Access  string `json:"access"`
			Expires *int64 `json:"expires"`
		}
		for _, c := range list {
			_ = json.Unmarshal(c.Value, &token)
		}
		if token.Access == "" {
			return "", ErrSignedOut
		}
		if token.Expires == nil || time.UnixMilli(*token.Expires).After(m.now().Add(domain.HarnessTokenMargin)) {
			return token.Access, nil
		}
		if renewed {
			return "", ErrSignedOut
		}
		models, err := m.openCodeModels(ctx, mark, grokProvider)
		if err != nil {
			return "", err
		}
		if _, err := m.openCodeCall(ctx, mark, grokProvider, Request{Model: models[0].ID, System: "Answer with one word.", Parts: []Part{{Text: "Ready?"}}}); err != nil {
			return "", err
		}
	}
}

// speechError is a refusal, without the provider's own words in it.
type speechError struct{ status int }

func (e speechError) Error() string { return fmt.Sprintf("Grok's transcription answered %d", e.status) }

func (m *Manager) grokSpeech(ctx context.Context, token, model string, audio Part, terms ...string) ([]byte, error) {
	req, err := GrokSpeechRequest(ctx, GrokSpeechBase, model, audio, terms...)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := http.DefaultClient
	if m.HTTP != nil {
		client = m.HTTP
	}
	// The token and the recording go to this one address only.
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := direct.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, domain.SpeechReplyMaxBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, speechError{resp.StatusCode}
	}
	return raw, nil
}

// addSpeech lists Grok's transcription beside an account's models when this sign-in may use
// it. A second of silence tells, because nothing in the sign-in says so.
func (m *Manager) addSpeech(ctx context.Context, mark string, models []Model) []Model {
	_, err := m.Transcribe(ctx, openCodeEndpoint+grokProvider+mark, Recording{Model: GrokSpeechModel, Audio: Part{Name: "silence.wav", MediaType: "audio/wav", Data: silence}})
	var refused speechError
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case err == nil:
		if m.hears == nil {
			m.hears = map[string]bool{}
		}
		m.hears[mark] = true
	case errors.As(err, &refused):
		delete(m.hears, mark)
		m.logger().Info("this Grok sign-in may not transcribe", "status", refused.status)
	default: // no answer says nothing about the account
		m.logger().Warn("ask whether a Grok sign-in may transcribe", "error", err)
	}
	if !m.hears[mark] {
		return models
	}
	return append(models, Model{ID: GrokSpeechModel, Name: GrokSpeechName, Speech: true})
}
