package harness

import (
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// heardBy answers as xAI's transcription does and checks the form it gets.
func heardBy(t *testing.T, m *Manager, status int, answer_ string) *[]string {
	t.Helper()
	var tokens []string
	m.HTTP = &http.Client{Transport: answer(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != GrokSpeechBase+"/stt" {
			return nil, errors.New("no test goes to " + r.URL.Host)
		}
		tokens = append(tokens, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		parts, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return nil, err
		}
		var order []string
		got := url.Values{}
		for {
			var p *multipart.Part
			if p, err = parts.NextPart(); err != nil {
				break
			}
			raw, _ := io.ReadAll(p)
			order = append(order, p.FormName())
			got.Set(p.FormName(), string(raw))
		}
		if !errors.Is(err, io.EOF) || len(order) == 0 || order[len(order)-1] != "file" {
			t.Errorf("fields %v (%v): the file has to be the last one", order, err)
		}
		if got.Get("model") != GrokSpeechModel || got.Get("diarize") != "true" || !strings.HasPrefix(got.Get("file"), "RIFF") {
			t.Errorf("asked for %q, speakers %q", got.Get("model"), got.Get("diarize"))
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer_)), Request: r}, nil
	})}
	return &tokens
}

// A Grok sign-in offers transcription only when xAI lets it transcribe.
func TestGrokSignInOffersTranscriptionWhenAllowed(t *testing.T) {
	m := manager(t)
	fakeOpenCode(t, m)
	tokens := heardBy(t, m, http.StatusForbidden, `{"error":"no"}`)
	at := signedIn(t, m, Grok, 1, "")
	models, err := m.Models(t.Context(), at)
	if err != nil || len(models) != 1 || len(*tokens) == 0 || (*tokens)[0] != "token-account-1" {
		t.Fatalf("%+v %v, tokens %v", models, err, *tokens)
	}
	heardBy(t, m, http.StatusOK, `{"text":"","words":[]}`)
	if models, err = m.Models(t.Context(), at); err != nil || len(models) != 2 || !models[1].Speech || models[1].ID != GrokSpeechModel {
		t.Fatalf("%+v %v", models, err)
	}
	// No answer says nothing about the account, so what was known stays.
	m.HTTP = &http.Client{Transport: answer(func(*http.Request) (*http.Response, error) { return nil, errors.New("no network") })}
	if models, _ = m.Models(t.Context(), at); len(models) != 2 {
		t.Fatalf("%+v", models)
	}
	heardBy(t, m, http.StatusForbidden, "")
	if models, _ = m.Models(t.Context(), at); len(models) != 1 {
		t.Fatalf("%+v", models)
	}
}

// OpenCode renews a token only when it asks something, so an old one asks first.
func TestTranscribeRenewsAnOldToken(t *testing.T) {
	m := manager(t)
	expires, asked := time.Now().Add(time.Minute), 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/credential", func(w http.ResponseWriter, _ *http.Request) {
		access := "old"
		if asked > 0 {
			access = "new"
		}
		value, _ := json.Marshal(map[string]any{"access": access, "expires": expires.UnixMilli()})
		_ = json.NewEncoder(w).Encode(map[string]any{"data": []openCodeCredential{{ID: "a", Integration: "xai", Active: true, Value: value}}})
	})
	mux.HandleFunc("GET /api/model", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"grok-test","providerID":"xai","name":"Grok Test","enabled":true}]}`)
	})
	mux.HandleFunc("POST /api/session", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"id":"s"}}`)
	})
	mux.HandleFunc("POST /api/session/s/prompt", func(http.ResponseWriter, *http.Request) {
		asked, expires = asked+1, time.Now().Add(6*time.Hour)
	})
	mux.HandleFunc("GET /api/session/s/message", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"type":"assistant","content":[{"type":"text","text":"Yes"}]}]}`)
	})
	mux.HandleFunc("/", func(http.ResponseWriter, *http.Request) {})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(m.serverFor("").stop)
	m.Programs[programOpenCode] = script(t, `echo "listening on `+srv.URL+`"; sleep 60`)
	tokens := heardBy(t, m, http.StatusOK, `{"text":"hello"}`)
	for range 2 {
		raw, err := m.Transcribe(t.Context(), openCodeEndpoint+"xai", Recording{Model: GrokSpeechModel, Audio: Part{Name: "a.wav", Data: silence}})
		if err != nil || !strings.Contains(string(raw), "hello") {
			t.Fatalf("%s %v", raw, err)
		}
	}
	if asked != 1 || strings.Join(*tokens, " ") != "new new" {
		t.Fatalf("asked %d times, sent %v", asked, *tokens)
	}
	if _, err := m.Transcribe(t.Context(), GeminiEndpoint, Recording{}); err == nil {
		t.Fatal("a sign-in with no transcription took a recording")
	}
}
