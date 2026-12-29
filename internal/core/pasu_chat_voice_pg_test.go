package core

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

func TestWhichJobsAVoiceModelDoes(t *testing.T) {
	openAI := inference.Connection{Provider: inference.OpenAI, BaseURL: "https://api.openai.com/v1"}
	other := inference.Connection{Provider: inference.Compatible, BaseURL: "https://models.example/v1"}
	for _, tc := range []struct {
		job, model string
		c          inference.Connection
		speech     bool
		refused    string
	}{
		{doctender.JobVoice, "gpt-transcribe", openAI, false, ""},
		{doctender.JobVoice, "gpt-4o-mini-transcribe-2025-12-15", openAI, false, ""},
		{doctender.JobVoice, "whisper-1", openAI, true, ""},
		{doctender.JobVoice, "gpt-live-transcribe", openAI, false, "doesn't turn speech into words"},
		{doctender.JobVoice, "gpt-6-sol", openAI, false, "doesn't turn speech into words"},
		{doctender.JobVoice, "gpt-transcribe", other, false, "doesn't turn speech into words"},
		{doctender.JobVoice, "whisper-large", other, true, ""},
		{doctender.JobSpeech, "gpt-transcribe", openAI, false, "when each thing was said"},
		{doctender.JobEveryday, "gpt-4o-transcribe", openAI, false, "only transcribes"},
		{doctender.JobEveryday, "gpt-6-sol", openAI, false, ""},
	} {
		got := aiMisfit(tc.job, tc.c, tc.model, inference.CatalogModelMeta{Speech: tc.speech})
		if (got == "") != (tc.refused == "") || !strings.Contains(got, tc.refused) {
			t.Errorf("%s with %s: %q", tc.job, tc.model, got)
		}
	}
}

// TestPGPasuVoiceTyping follows a recording from the chat box to its words, and holds that
// nothing said in a client's chat reaches a connection that may not read client files.
func TestPGPasuVoiceTyping(t *testing.T) {
	const voice, sound = "/api/v1/pasu/chat/voice", "\x1aE\xdf\xa3 made-up sound"
	heard, says, code := 0, ` Call the PLUM clerk. `, http.StatusOK
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"whisper-office"},{"id":"office-writer"}]}`)
			return
		}
		heard++
		file, head, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			return
		}
		got, _ := io.ReadAll(file)
		if r.URL.Path != "/v1/audio/transcriptions" || string(got) != sound || head.Filename != "voice.webm" || r.FormValue("model") != "whisper-office" || r.FormValue("response_format") != "json" || r.FormValue("timestamp_granularities[]") != "" {
			t.Errorf("%s got %s of %q: %v", r.URL.Path, head.Filename, got, r.Form)
		}
		w.WriteHeader(code)
		fmt.Fprintf(w, `{"text":%q}`, says)
	}))
	t.Cleanup(model.Close)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(model))
	place := func(c *client, query string) map[string]any {
		t.Helper()
		return c.must(http.StatusOK, "GET", voice+query, nil).json
	}
	talk := func(c *client, query string, hdr ...string) resp {
		return c.raw("POST", voice+query, []byte(sound), append([]string{"Content-Type", "audio/webm;codecs=opus"}, hdr...)...)
	}

	// Without a model the page says so, in words for the person who reads them.
	if got := place(d.admin, ""); got["ready"] != false || !strings.Contains(got["why"].(string), "Choose one on the AI page") {
		t.Fatalf("%v", got)
	}
	if got := place(d.staff, ""); got["ready"] != false || !strings.Contains(got["why"].(string), "Ask an administrator") {
		t.Fatalf("%v", got)
	}
	if got := talk(d.staff, ""); got.code != http.StatusConflict {
		t.Fatalf("%d %s", got.code, got.body)
	}

	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2, "approvals": []any{},
		"connections": []pasuConnectionView{{ID: "ears", Revision: 1, Provider: inference.Local, EndpointID: "ears", BaseURL: model.URL + "/v1", AccountID: "ears", Mode: "local", Enabled: true}}})
	d.admin.must(http.StatusOK, "POST", aiPath+"/connections/ears/refresh", map[string]any{})
	d.admin.must(http.StatusOK, "PATCH", aiPath+"/connections/ears", map[string]any{"name": "Office speech"})
	// Voice typing needs no model for everyday work first, and doesn't open client files by itself.
	view := d.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"voice": map[string]any{"connection_id": "ears", "model": "whisper-office", "effort": ""}}})
	if strings.Contains(view.body, sound) {
		t.Fatal("the AI page holds a recording")
	}
	row := aiRow(t, d.admin.must(http.StatusOK, "GET", aiPath, nil).json, "connections", "ears")
	if row["client_files"] != false {
		t.Fatalf("choosing a model for voice typing opened client files: %v", row)
	}
	for _, m := range row["models"].([]any) {
		if m := m.(map[string]any); m["voice"] != (m["id"] == "whisper-office") {
			t.Fatalf("%v", m)
		}
	}

	if got := place(d.staff, ""); got["ready"] != true || got["name"] != "Office speech" || got["why"] != "" || got["max_seconds"] != float64(domain.PasuVoiceMaxSeconds) {
		t.Fatalf("%v", got)
	}
	if got := talk(d.staff, ""); got.code != http.StatusOK || got.json["text"] != "Call the PLUM clerk." || heard != 1 {
		t.Fatalf("%d %s, heard %d", got.code, got.body, heard)
	}
	// Nothing of it stays: no chat was made, and neither the audit log nor the settings hold it.
	if n := len(items(t, map[string]any{"data": d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/conversations", nil).json["conversations"]})); n != 0 {
		t.Fatalf("%d chats", n)
	}
	if n := d.count("SELECT count(*) FROM audit_log WHERE new_value LIKE '%PLUM%'"); n != 0 {
		t.Fatalf("the audit log holds what was said %d times", n)
	}

	// A client's chat, new or open, and one with a file.
	matter, _ := d.matter("Synthetic voice matter", "", nil)
	chat := str(t, d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{"matter_id": matter}).json, "id")
	client := []string{"?matter_id=" + matter, "?conversation_id=" + chat, "?files=true"}
	for _, query := range client {
		if got := place(d.staff, query); got["ready"] != false || !strings.HasPrefix(got["why"].(string), "Office speech may not read client files, so voice typing is off in this chat.") {
			t.Fatalf("%s: %v", query, got)
		}
		if got := talk(d.staff, query); got.code != http.StatusConflict || !strings.Contains(got.body, "may not read client files") {
			t.Fatalf("%s: %d %s", query, got.code, got.body)
		}
	}
	if heard != 1 {
		t.Fatal("a recording from a client's chat was sent")
	}
	d.admin.must(http.StatusOK, "PATCH", aiPath+"/connections/ears", map[string]any{"client_files": true})
	for _, query := range client {
		if got := talk(d.staff, query); got.code != http.StatusOK {
			t.Fatalf("%s: %d %s", query, got.code, got.body)
		}
	}

	// Silence is no words. A provider that fails says so and nothing else.
	says = " "
	if got := talk(d.staff, ""); got.code != http.StatusOK || got.json["text"] != "" {
		t.Fatalf("%d %s", got.code, got.body)
	}
	code = http.StatusInternalServerError
	if got := talk(d.staff, ""); got.code != http.StatusConflict || !strings.Contains(got.body, "Office speech could not type that. The provider has a problem of its own right now.") {
		t.Fatalf("%d %s", got.code, got.body)
	}
	was := heard
	for name, got := range map[string]resp{
		"text":          d.staff.raw("POST", voice, []byte("words"), "Content-Type", "text/plain"),
		"nothing":       d.staff.raw("POST", voice, nil, "Content-Type", "audio/webm"),
		"too long":      d.staff.raw("POST", voice, make([]byte, domain.PasuVoiceMaxBytes+1), "Content-Type", "audio/mp4"),
		"another chat":  talk(d.admin, "?conversation_id="+chat),
		"no such place": talk(d.staff, "?matter_id=019a0000-0000-7000-8000-000000000000"),
	} {
		if got.code != http.StatusUnprocessableEntity && got.code != http.StatusBadRequest && got.code != http.StatusNotFound {
			t.Errorf("%s: %d %s", name, got.code, got.body)
		}
	}
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.chat_enabled", map[string]any{"value": false})
	if got := talk(d.staff, ""); got.code < http.StatusBadRequest {
		t.Errorf("chat is off: %d", got.code)
	}
	if heard != was {
		t.Fatal("a refused recording was sent")
	}
}
