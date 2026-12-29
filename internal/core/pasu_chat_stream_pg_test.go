package core

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
)

// watched is one event of a reply that is being followed.
type watched struct {
	name string
	data map[string]any
}

func follow(t *testing.T, c *client, id string) <-chan watched {
	t.Helper()
	resp, err := c.http.Get(c.base + "/api/v1/pasu/chat/messages/" + id + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") || resp.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("%d %v", resp.StatusCode, resp.Header)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	out := make(chan watched, 16)
	go func() {
		defer close(out)
		lines := bufio.NewScanner(resp.Body)
		var e watched
		for lines.Scan() {
			if name, ok := strings.CutPrefix(lines.Text(), "event: "); ok {
				e = watched{name: name}
			} else if data, ok := strings.CutPrefix(lines.Text(), "data: "); ok {
				_ = json.Unmarshal([]byte(data), &e.data)
				out <- e
			}
		}
	}()
	return out
}

func next(t *testing.T, from <-chan watched) watched {
	t.Helper()
	select {
	case e := <-from:
		return e
	case <-time.After(8 * time.Second):
		t.Fatal("no event came")
		return watched{}
	}
}

func TestPGPasuChatReplyIsFollowedAsItIsWritten(t *testing.T) {
	const model = "words-model"
	step := make(chan string)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			_, _ = fmt.Fprintf(w, `{"data":[{"id":%q}]}`, model)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		for {
			select {
			case words := <-step:
				finish := ""
				if words == "" {
					finish = `,"finish_reason":"stop"`
				}
				_, _ = fmt.Fprintf(w, "data: {\"model\":%q,\"choices\":[{\"index\":0,\"delta\":{\"content\":%q}%s}]}\n\n", model, words, finish)
				w.(http.Flusher).Flush()
				if words == "" {
					return
				}
			case <-r.Context().Done():
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	d := newDocs(t, func(c *Config) { c.NoBackground = true }, pasuTestTrust(server))
	d.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.chat_enabled", map[string]any{"value": true})
	d.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2,
		"connections": []pasuConnectionView{{ID: "words", Revision: 1, Provider: inference.Local, EndpointID: "words", BaseURL: server.URL + "/v1", AccountID: "words", Mode: "local", Enabled: true}},
		"approvals":   []inference.Approval{{Revision: 1, Route: inference.Key{ConnectionID: "words", ConnectionRevision: 1, Model: model, Operation: inference.Chat}, Approved: true, AllowGeneral: true}}})
	models := d.staff.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil).json["models"].([]any)
	if got := fmt.Sprint(models[0].(map[string]any)["controls"]); !strings.Contains(got, harness.Temperature) || !strings.Contains(got, harness.TopK) {
		t.Errorf("controls %s", got)
	}
	conv := str(t, d.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/chat/conversations", map[string]any{}).json, "id")
	thread := "/api/v1/pasu/chat/conversations/" + conv
	send := func() string {
		return str(t, d.staff.must(http.StatusCreated, "POST", thread+"/messages", map[string]any{"text": "Say good morning.", "connection_id": "words", "connection_revision": 1, "model": model}).json["assistant"].(map[string]any), "id")
	}

	// The words come as they are written, and whoever joins late gets the start too.
	id := send()
	first := follow(t, d.staff, id)
	step <- "Good "
	if e := next(t, first); e.name != "delta" || e.data["text"] != "Good " {
		t.Fatalf("%+v", e)
	}
	step <- "morning"
	if e := next(t, first); e.name != "delta" || e.data["text"] != "morning" {
		t.Fatalf("%+v", e)
	}
	late := follow(t, d.staff, id)
	if e := next(t, late); e.name != "delta" || e.data["text"] != "Good morning" {
		t.Fatalf("%+v", e)
	}
	// Someone who can't read the conversation can't follow it either.
	if got := d.admin.do("GET", "/api/v1/pasu/chat/messages/"+id+"/stream", nil); got.code != http.StatusNotFound {
		t.Errorf("another person followed a private reply: %d", got.code)
	}
	step <- ""
	for _, from := range []<-chan watched{first, late} {
		if e := next(t, from); e.name != "done" || e.data["state"] != "complete" || e.data["body"] != "Good morning" {
			t.Fatalf("%+v", e)
		}
	}
	settled := follow(t, d.staff, id)
	if e := next(t, settled); e.name != "delta" || e.data["text"] != "Good morning" {
		t.Fatalf("%+v", e)
	}
	if e := next(t, settled); e.name != "done" || e.data["body"] != "Good morning" {
		t.Fatalf("%+v", e)
	}

	// Stopping keeps the words that had arrived.
	id = send()
	stopped := follow(t, d.staff, id)
	step <- "Half of"
	next(t, stopped)
	d.staff.must(http.StatusOK, "POST", "/api/v1/pasu/chat/messages/"+id+"/cancel", nil)
	if e := next(t, stopped); e.name != "done" || e.data["state"] != "cancelled" || e.data["body"] != "Half of" {
		t.Fatalf("%+v", e)
	}
}
