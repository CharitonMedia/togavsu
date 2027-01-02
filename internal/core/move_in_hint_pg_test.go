package core

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/movein/madefirm"
)

// The AI is asked only about what the code couldn't settle, sees kinds of values and no
// value, and its answer is picked out for a person, who still has to choose it.
func TestMoveInAsksTheAI(t *testing.T) {
	var asked atomic.Value
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fmt.Fprint(w, `{"data":[{"id":"plain-writer"}]}`)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		asked.Store(string(raw))
		fmt.Fprint(w, `{"model":"plain-writer","choices":[{"message":{"content":"{\"q1\":\"ledger\",\"q2\":\"nonsense\"}"}}]}`)
	}))
	defer server.Close()
	f := newFin(t, pasuTestTrust(server))
	id := f.admin.must(http.StatusOK, "POST", aiPath+"/keys", map[string]any{"card": "local", "address": server.URL, "key": "synthetic-good-key"}).json["connection_id"].(string)
	f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"chat": map[string]any{"connection_id": id, "model": "plain-writer", "effort": ""}}})

	files := madefirm.Make().Export("bare")
	c := moveTester{f.admin, f.app}
	c.hand(files)
	v := c.do1("ready", nil)
	for range 200 {
		if v = c.state(); !v.Thinking {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(v.Questions) < 2 || v.Questions[0].Pick != "ledger" || v.Questions[0].By != "bot" || v.Questions[1].By == "bot" {
		t.Fatalf("suggestions: %+v", v.Questions)
	}
	if v.Practice != nil || v.Job != nil {
		t.Fatal("it went on without a person")
	}
	sent, _ := asked.Load().(string)
	for _, told := range v.Told {
		quoted, _ := json.Marshal(told)
		twice, _ := json.Marshal(string(quoted))
		if !strings.Contains(sent, strings.Trim(string(twice), `"\`)) {
			t.Errorf("the page doesn't show what was sent: %q", told)
		}
	}
	for name, raw := range files {
		if strings.Contains(sent, name) {
			t.Errorf("the AI got the file name %s", name)
		}
		if !strings.HasSuffix(name, ".csv") {
			continue
		}
		for _, cell := range strings.FieldsFunc(string(raw), func(r rune) bool { return strings.ContainsRune(",\r\n\"", r) }) {
			if len(cell) > 6 && strings.Contains(sent, cell) {
				t.Errorf("the AI got %q out of %s", cell, name)
				break
			}
		}
	}
}
