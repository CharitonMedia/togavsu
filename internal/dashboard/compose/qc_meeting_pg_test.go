package compose

import (
	"bytes"
	"context"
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
	"sync"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// meetingTape stands in for ffmpeg: every piece that the page records is ten seconds long.
type meetingTape struct{ doctender.FFmpeg }

func (meetingTape) Audio(context.Context, string, time.Duration, time.Duration) ([]byte, error) {
	return append([]byte("RIFF\xff\xff\xff\xffWAVEdata\xff\xff\xff\xff"), make([]byte, 10*16000*2)...), nil
}

// TestMeetingInBrowser runs qc/meeting-page.mjs in headless Chrome: a bot is told that a staff
// meeting starts, listens to it through the page, loses its connection on the way, and shows
// who has what. A stand-in plays the models and speaks for the people around the table. It runs
// only with TOGAVSU_UI_QC_NODE_MODULES set (tests/ui/run.sh).
func TestMeetingInBrowser(t *testing.T) {
	mods := os.Getenv("TOGAVSU_UI_QC_NODE_MODULES")
	if mods == "" {
		t.Skip("TOGAVSU_UI_QC_NODE_MODULES is not set")
	}
	var mu sync.Mutex
	heard := 0
	var sam, ada string
	const round = `{"start":0,"end":2,"speaker":0,"text":"I'm %[2]s."},{"start":3,"end":5,"speaker":1,"text":"I'm %[1]s."},{"start":6,"end":8,"speaker":2,"text":"Good morning, everybody."}`
	script := []string{ // what follows the round, which is in front of every piece
		``,
		`{"start":13,"end":16,"speaker":0,"text":"%[1]s, please call the clerk about the Miller hearing by Friday."},{"start":17,"end":20,"speaker":1,"text":"Will do. And I'll order two certified copies of the deed."}`,
		`{"start":13,"end":16,"speaker":2,"text":"I can scan the old Harlow files next week."},{"start":17,"end":20,"speaker":0,"text":"Good. And somebody should look at the copier lease before it renews."}`,
	}
	reads := map[string]string{
		"Miller hearing": `{"tasks":[{"title":"Call the clerk about the Miller hearing","who":"%[1]s","how":"named","due":"%[3]s","quote":"please call the clerk about the Miller hearing by Friday","sure":true},{"title":"Order two certified copies of the deed","who":"%[1]s","how":"speaker","quote":"I'll order two certified copies of the deed","sure":true}]}`,
		"Harlow files":   `{"tasks":[{"title":"Scan the old Harlow files","who":"","how":"speaker","quote":"I can scan the old Harlow files next week","sure":true},{"title":"Review the copier lease before it renews","who":"","how":"","quote":"somebody should look at the copier lease before it renews","sure":true}]}`,
	}
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"data":[{"id":"office-model"},{"id":"whisper-office"}]}`)
			return
		}
		asked, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/audio/transcriptions") {
			says := round // from the fourth piece on, nobody says anything
			if heard > 0 && heard < len(script) {
				says += "," + script[heard]
			}
			says = strings.Split(fmt.Sprintf(says, sam, ada), "%!(EXTRA")[0]
			heard++
			_, _ = io.WriteString(w, `{"text":"x","segments":[`+says+`]}`)
			return
		}
		if !bytes.Contains(asked, []byte(`"stream":true`)) {
			question, answer := string(asked), `{}`
			fresh := question[max(strings.LastIndex(question, "NEW LINES"), 0):]
			if strings.Contains(question, "The meeting is over.") {
				answer = `{"summary":["The Miller hearing is on Friday.","The Harlow files stay until spring."]}`
			} else {
				friday := time.Now()
				for friday.Weekday() != time.Friday {
					friday = friday.AddDate(0, 0, 1)
				}
				for key, text := range reads {
					if strings.Contains(fresh, key) {
						answer = strings.Split(fmt.Sprintf(text, sam, ada, friday.Format(time.DateOnly)), "%!(EXTRA")[0]
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"model": "office-model", "choices": []any{map[string]any{"message": map[string]any{"content": answer}}}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		raw, _ := json.Marshal(map[string]any{"model": "office-model", "choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
			"delta": map[string]any{"content": "I'm ready. Put the phone or computer in the middle of the table.\n\n```offer\n{\"do\": \"start_meeting\", \"title\": \"Tuesday staff meeting\"}\n```"}}}})
		fmt.Fprintf(w, "data: %s\n\n", raw)
	}))
	defer model.Close()
	e := newEnvConfig(t, Options{}, func(c *core.Config) {
		c.PasuTLSRoots = x509.NewCertPool()
		c.PasuTLSRoots.AddCert(model.Certificate())
		c.DocTenderAdapters = func(d *doctender.Deps) { d.Media = meetingTape{} }
	})
	mu.Lock()
	sam = e.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json["name"].(string)
	ada = e.atty.must(http.StatusOK, "GET", "/api/v1/me", nil).json["name"].(string)
	mu.Unlock()
	const setup = "/api/v1/ai/setup"
	e.admin.must(http.StatusOK, "PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": 1, "revision": 2, "approvals": []any{},
		"connections": []any{map[string]any{"id": "office", "revision": 1, "provider": "local", "endpoint_id": "office", "base_url": model.URL + "/v1", "account_id": "office", "mode": "local", "enabled": true, "has_credential": false}}})
	e.admin.must(http.StatusOK, "POST", setup+"/connections/office/refresh", map[string]any{})
	e.admin.must(http.StatusOK, "PATCH", setup+"/connections/office", map[string]any{"name": "Office", "client_files": true})
	e.admin.must(http.StatusOK, "PUT", setup+"/jobs", map[string]any{"choices": map[string]any{
		"everyday":  map[string]any{"connection_id": "office", "model": "office-model", "effort": ""},
		"chat":      map[string]any{"connection_id": "office", "model": "office-model", "effort": ""},
		"assistant": map[string]any{"connection_id": "office", "model": "office-model", "effort": ""},
		"speech":    map[string]any{"connection_id": "office", "model": "whisper-office", "effort": ""}}})
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/pasu.bots_enabled", map[string]any{"value": true})
	e.admin.must(http.StatusCreated, "POST", "/api/v1/pasu/bots", map[string]any{"kind": "firm", "published": true, "name": "Scout", "role": "Meetings", "face": map[string]any{"shape": "bell", "color": "orange"}})
	target, _ := url.Parse(e.srv.URL)
	var cookies []map[string]string
	for _, ck := range e.staff.http.Jar.Cookies(target) {
		if ck.Name == identity.SessionCookie("").Name || ck.Name == practice.CSRFCookie {
			cookies = append(cookies, map[string]string{"name": ck.Name, "value": ck.Value})
		}
	}
	raw, _ := json.Marshal(map[string]any{"base": e.srv.URL, "cookies": cookies, "sam": sam, "ada": ada})
	planFile := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(planFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("node", "qc/meeting-page.mjs", planFile, os.Getenv("TOGAVSU_UI_QC_OUT"))
	cmd.Env = append(os.Environ(), "QC_NODE_MODULES="+mods)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("meeting browser case failed: %v", err)
	}
}
