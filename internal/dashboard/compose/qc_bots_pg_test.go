package compose

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// TestBotsInBrowser runs qc/bots-page.mjs in headless Chrome: the bots at the left of the
// board, a chat with one, making and changing one, a job for one, on a desktop and on a phone. A stand-in
// plays the model. It runs only with TOGAVSU_UI_QC_NODE_MODULES set (tests/ui/run.sh).
func TestBotsInBrowser(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES is not set")
	}
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"office-model"}]}`)
			return
		}
		asked, _ := io.ReadAll(r.Body)
		if !bytes.Contains(asked, []byte(`"stream":true`)) { // a job, which waits for all of the answer
			_, _ = io.WriteString(w, `{"model":"office-model","choices":[{"message":{"content":"# Before a hearing\n\n1. Call the clerk\n2. Send the client the time"}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		say := func(words, finish string) {
			raw, _ := json.Marshal(map[string]any{"model": "office-model", "choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": words}, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", raw)
			_ = http.NewResponseController(w).Flush()
		}
		if bytes.Contains(asked, []byte("Put the call on my list.")) {
			say("I can put that on your list.\n\n```offer\n{\"do\": \"add_task\", \"title\": \"Call the client", "")
			say(" about Tuesday\", \"due\": \"2027-01-15\"}\n```", "stop")
			return
		}
		if bytes.Contains(asked, []byte("Everything on my mind")) {
			said := "That makes five things. I put each on a card, so you can say yes or no.\n\n```offer\n"
			for _, title := range []string{"Call the clerk about the Miller hearing", "Order two certified copies of the deed", "Send Mrs. Avery her engagement letter", "Book the conference room", "Ask about the thing with the roof"} {
				said += `{"do": "add_task", "title": "` + title + "\"}\n"
			}
			say(said+"```", "stop")
			return
		}
		say("Here is a **short letter** about the hearing.\n\n", "")
		time.Sleep(2 * time.Second) // long enough for the page to show the bot at work
		say("Dear Ms. Example,\n\nThe hearing is on Tuesday at 9:00 in Courtroom B. Please bring the two forms we talked about.", "stop")
	}))
	defer model.Close()
	e := newEnvConfig(t, Options{}, func(c *core.Config) {
		c.PasuTLSRoots = x509.NewCertPool()
		c.PasuTLSRoots.AddCert(model.Certificate())
	})
	approve := func(operation string) map[string]any {
		return map[string]any{"route": map[string]any{"connection_id": "office", "connection_revision": 1, "model": "office-model", "operation": operation}, "revision": 1, "approved": true, "allow_general": true, "allow_protected": false}
	}
	e.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2,
		"connections": []any{map[string]any{"id": "office", "revision": 1, "provider": "local", "endpoint_id": "office", "base_url": model.URL + "/v1", "account_id": "office", "mode": "local", "enabled": true, "has_credential": false}},
		"approvals":   []any{approve("chat"), approve("bot_stage")}})
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	policy := e.admin.must(http.StatusOK, "GET", "/api/v1/pasu/bots/runtime", nil).json["policy"].(map[string]any)
	policy["expected_version"], policy["allow_background"] = policy["version"], true
	delete(policy, "version")
	delete(policy, "updated_at")
	e.admin.must(http.StatusOK, "PUT", "/api/v1/pasu/bots/policy", policy)
	for _, b := range []struct{ name, role, shape, color string }{
		{"Scout", "Deadlines and dates", "bell", "orange"},
		{"Ledger", "Billing questions", "book", "green"},
	} {
		e.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/bots", map[string]any{"kind": "firm", "published": true, "name": b.name, "role": b.role, "face": map[string]any{"shape": b.shape, "color": b.color}})
	}
	me := e.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json["id"]
	for _, title := range []string{"Order the certified copies", "Call the clerk about the hearing", "Scan the signed deed"} {
		e.staff.must(http.StatusCreated, "POST", "/api/v1/pasu/tasks", map[string]any{"title": title, "assignee_id": me})
	}
	target, _ := url.Parse(e.srv.URL)
	var cookies []map[string]string
	for _, ck := range e.staff.http.Jar.Cookies(target) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	raw, _ := json.Marshal(map[string]any{"base": e.srv.URL, "cookies": cookies})
	planFile := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/bots-page.mjs", planFile, os.Getenv("TOGAVSU_UI_QC_OUT"))
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("bots browser case failed: %v", err)
	}
	if note := e.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots/icm?namespace=user", nil).body; !strings.Contains(note, "outputs/hearing-steps.md") || !strings.Contains(note, "Call the clerk") {
		t.Fatalf("what the bot wrote wasn't saved after the yes: %s", note)
	}
	made := e.staff.must(http.StatusOK, "GET", "/api/v1/pasu/bots", nil).body
	if !strings.Contains(made, `"name":"Quill"`) || !strings.Contains(made, `"role":"Letters and memos"`) || !strings.Contains(made, "/pictures/") {
		t.Fatalf("the bot made on the page wasn't kept as it was made: %s", made)
	}
}
