package core

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/doctender"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/harness"
	"github.com/CharitonMedia/togavsu/internal/pasu/inference"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

func aiRow(t *testing.T, body map[string]any, list, id string) map[string]any {
	t.Helper()
	rows, _ := body[list].([]any)
	for _, r := range rows {
		if row, _ := r.(map[string]any); row["id"] == id {
			return row
		}
	}
	t.Fatalf("no %s in %s: %v", id, list, body[list])
	return nil
}

const aiPath = "/api/v1/ai/setup"

func TestPGAISetupIsForAdministrators(t *testing.T) {
	f := newFin(t)
	f.staff.must(http.StatusForbidden, "GET", aiPath, nil)
	for _, c := range [][2]string{{"PUT", "/jobs"}, {"POST", "/keys"}, {"POST", "/opencode"}, {"POST", "/sign-ins"}, {"GET", "/sign-ins/x"}, {"POST", "/sign-ins/x/code"},
		{"DELETE", "/sign-ins/x"}, {"PATCH", "/connections/x"}, {"POST", "/connections/x/refresh"}, {"DELETE", "/connections/x"}} {
		f.staff.must(http.StatusForbidden, c[0], aiPath+c[1], map[string]any{})
	}
	got := f.admin.must(http.StatusOK, "GET", aiPath, nil)
	names := []string{}
	for _, c := range got.json["cards"].([]any) {
		names = append(names, c.(map[string]any)["name"].(string))
	}
	want := "Gemini, Claude, ChatGPT, Grok, OpenCode, OpenRouter, NVIDIA, GitHub Copilot, Your own server, Another provider"
	if strings.Join(names, ", ") != want {
		t.Fatalf("cards: %v", names)
	}
}

// TestPGAIGeminiSignIn is Gemini's own acceptance test: sign in with Google, see the
// models, use one in a chat and in Doc Tender, and sign out.
func TestPGAIGeminiSignIn(t *testing.T) {
	f := newFin(t, func(c *Config) {
		c.HarnessPrograms = map[string]string{"antigravity": testkit.HarnessProgram(t, testkit.GeminiProgram)}
	})
	flow := f.admin.must(http.StatusAccepted, "POST", aiPath+"/sign-ins", map[string]any{"service": "gemini"})
	at := aiPath + "/sign-ins/" + flow.json["id"].(string)
	wait := func(phase string) map[string]any {
		t.Helper()
		for range 250 {
			got := f.admin.must(http.StatusOK, "GET", at, nil).json
			if got["phase"] == phase {
				return got
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("sign-in never reached %s: %v", phase, f.admin.must(http.StatusOK, "GET", at, nil).body)
		return nil
	}
	if got := wait("waiting"); got["url"] != testkit.GoogleSignInPage || got["paste"] != true {
		t.Fatalf("%v", got)
	}
	if early := f.admin.must(http.StatusOK, "GET", aiPath, nil); len(early.json["connections"].([]any)) != 0 {
		t.Fatal("a connection was saved before the sign-in finished")
	}
	f.admin.must(http.StatusOK, "POST", at+"/code", map[string]any{"code": "4/0Abcdef"})
	wait("succeeded")
	state := f.admin.must(http.StatusOK, "GET", aiPath, nil)
	row := aiRow(t, state.json, "connections", "gemini")
	if row["name"] != "Gemini" || row["card"] != "gemini" || row["client_files"] != false || !strings.Contains(state.body, `"Gemini Test"`) || !strings.Contains(state.body, `"efforts":["low","high"]`) {
		t.Fatalf("%v", row)
	}

	// Client files need the administrator's word, which can come with the choice of a job.
	pick := map[string]any{"connection_id": "gemini", "model": "gemini-test", "effort": "high"}
	refused := f.admin.must(http.StatusConflict, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"everyday": pick}})
	if !strings.Contains(refused.body, "Allow Gemini to read them first") {
		t.Fatal(refused.body)
	}
	f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"everyday": pick, "chat": pick}, "allow_client_files": []string{"gemini"}})
	if row = aiRow(t, f.admin.must(http.StatusOK, "GET", aiPath, nil).json, "connections", "gemini"); row["client_files"] != true {
		t.Fatal("the choice about client files was not kept")
	}

	models := f.admin.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil)
	if !strings.Contains(models.body, `"gemini-test"`) || !strings.Contains(models.body, `"connection_name":"Gemini"`) || !strings.Contains(models.body, `"default":true`) {
		t.Fatalf("the chat picker does not offer Gemini: %s", models.body)
	}

	router := f.app.aiRouter()
	rt, err := router.Route(t.Context(), doctender.TaskLabeling, false)
	if err != nil || rt != (doctender.Route{Provider: "connection:gemini", Model: "gemini-test"}) {
		t.Fatalf("%v %v", rt, err)
	}
	resp, err := router.Call(t.Context(), doctender.Request{Task: doctender.TaskLabeling, System: "s", Parts: []doctender.Part{{Text: "q"}}})
	if err != nil || resp.Text != "GEMINI-SAYS-HI" || resp.PromptTokens != 5 {
		t.Fatalf("%+v %v", resp, err)
	}
	var attempts int
	if err := f.app.Pool.QueryRow("SELECT count(*) FROM audit_log WHERE entity='pasu_ai_attempt' AND field='outcome' AND new_value LIKE '%\"success\":true%'").Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("recorded calls: %d %v", attempts, err)
	}

	// A connection in use cannot leave a job without a model.
	if busy := f.admin.must(http.StatusConflict, "DELETE", aiPath+"/connections/gemini", nil); !strings.Contains(busy.body, "Everyday work, AI Chat") {
		t.Fatal(busy.body)
	}
	f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"everyday": nil, "chat": nil}})
	f.admin.must(http.StatusOK, "DELETE", aiPath+"/connections/gemini", nil)
	if left, _ := os.ReadDir(filepath.Join(f.app.harness.Dir, "gemini")); len(left) != 0 {
		t.Fatal("the Google sign-in is still on the server")
	}
	if gone := f.admin.must(http.StatusOK, "GET", aiPath, nil); len(gone.json["connections"].([]any)) != 0 {
		t.Fatal("the connection is still listed")
	}
}

// aiSignInTo goes through one Google sign-in; the code is the account's name.
func aiSignInTo(t *testing.T, f *fin, connection, account string) string {
	t.Helper()
	flow := f.admin.must(http.StatusAccepted, "POST", aiPath+"/sign-ins", map[string]any{"service": "gemini", "connection_id": connection})
	at := aiPath + "/sign-ins/" + flow.json["id"].(string)
	for range 500 {
		got := f.admin.must(http.StatusOK, "GET", at, nil).json
		switch got["phase"] {
		case "waiting":
			f.admin.do("POST", at+"/code", map[string]any{"code": account})
		case "succeeded":
			return got["connection_id"].(string)
		case "failed", "expired", "cancelled":
			t.Fatalf("%v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the sign-in did not finish")
	return ""
}

// The wrong account can be switched or removed, a second one can sit beside it, and no job
// moves to another provider on its own.
func TestPGAISwitchAndRemoveAccounts(t *testing.T) {
	office, _ := testkit.ModelServer(t, "office-model")
	f := newFin(t, func(c *Config) {
		c.HarnessPrograms = map[string]string{"antigravity": testkit.HarnessProgram(t, testkit.GeminiProgram)}
	})
	// An older key that must never take over.
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.openai_api_key", map[string]any{"value": "synthetic-old-key"})
	row := func(id string) map[string]any {
		t.Helper()
		return aiRow(t, f.admin.must(http.StatusOK, "GET", aiPath, nil).json, "connections", id)
	}
	if id := aiSignInTo(t, f, "", "wrong-person"); id != "gemini" || row(id)["account"] != "wrong-person@example.com" {
		t.Fatalf("%s: %v", id, row("gemini"))
	}
	if ways := fmt.Sprint(row("gemini")["replace"]); ways != "[sign_in]" {
		t.Fatal(ways)
	}
	pick := func(id, model string) map[string]any {
		return map[string]any{"connection_id": id, "model": model, "effort": ""}
	}
	f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"everyday": pick("gemini", "gemini-test")}, "allow_client_files": []string{"gemini"}})
	f.admin.must(http.StatusOK, "PATCH", aiPath+"/connections/gemini", map[string]any{"name": "Office Gemini"})

	// Switching keeps the connection, its name and its job.
	if id := aiSignInTo(t, f, "gemini", "right-person"); id != "gemini" {
		t.Fatal(id)
	}
	if got := row("gemini"); got["account"] != "right-person@example.com" || got["name"] != "Office Gemini" || fmt.Sprint(got["jobs"]) != "[Everyday work]" {
		t.Fatalf("%v", got)
	}
	// Another sign-in without a connection adds the account beside it.
	if id := aiSignInTo(t, f, "", "second-person"); id != "gemini-2" {
		t.Fatal(id)
	}
	if one, two := row("gemini"), row("gemini-2"); one["account"] != "right-person@example.com" || two["account"] != "second-person@example.com" {
		t.Fatalf("%v %v", one, two)
	}
	f.admin.must(http.StatusBadRequest, "POST", aiPath+"/sign-ins", map[string]any{"service": "claude", "connection_id": "gemini"})
	f.admin.must(http.StatusNotFound, "POST", aiPath+"/sign-ins", map[string]any{"service": "gemini", "connection_id": "gemini-9"})

	server := f.admin.must(http.StatusOK, "POST", aiPath+"/keys", map[string]any{"card": "local", "address": office + "/v1", "name": "Office"}).json["connection_id"].(string)
	f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{
		"check": pick("gemini-2", "gemini-test"), "ocr": pick("gemini-2", "gemini-test"), "photo_description": nil, "labeling": pick(server, "office-model"),
	}, "allow_client_files": []string{"gemini-2"}})

	// Removing asks about the jobs it would leave without a model; the answer covers only those.
	path := aiPath + "/connections/gemini-2"
	if got := f.admin.must(http.StatusConflict, "DELETE", path+"?leave_jobs=check", nil); !strings.Contains(got.body, "Reading scans") || strings.Contains(got.body, "Second opinion") {
		t.Fatal(got.body)
	}
	if row("gemini-2")["account"] != "second-person@example.com" {
		t.Fatal("a refused removal signed the account out")
	}
	f.admin.must(http.StatusOK, "DELETE", path+"?leave_jobs=check,ocr", nil)
	if _, err := os.Stat(filepath.Join(f.app.harness.Dir, "gemini_2")); !os.IsNotExist(err) {
		t.Fatalf("the removed sign-in is still on the server: %v", err)
	}
	if row("gemini")["account"] != "right-person@example.com" {
		t.Fatal("removing one account touched the other")
	}
	route := func(task string, check bool, want string) {
		t.Helper()
		rt, err := f.app.aiRouter().Route(t.Context(), task, check)
		if want == "" && err == nil || want != "" && (err != nil || rt.Provider != "connection:"+want) {
			t.Errorf("%s (check %v) goes to %v %v, want %q", task, check, rt, err, want)
		}
	}
	// Those two jobs wait. They follow Everyday work only when someone says so.
	route(doctender.TaskOCR, false, "")
	route(doctender.TaskPhoto, true, "")
	route(doctender.TaskPhoto, false, "gemini")
	route(doctender.TaskLabeling, false, server)
	state := f.admin.must(http.StatusOK, "GET", aiPath, nil).json
	if got := fmt.Sprint(state["waiting"]); got != "[check ocr]" {
		t.Fatal(got)
	}
	f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"ocr": nil}})
	route(doctender.TaskOCR, false, "gemini")

	// Without Everyday work's connection the rest waits too, and the older key stays unused.
	f.admin.must(http.StatusOK, "DELETE", aiPath+"/connections/gemini?leave_jobs=everyday", nil)
	route(doctender.TaskOCR, false, "")
	route("summaries", false, "")
	route(doctender.TaskLabeling, false, server)
	if ready, err := f.app.aiRouter().Ready(t.Context()); ready || err != nil {
		t.Errorf("work starts without a model: %v %v", ready, err)
	}
	state = f.admin.must(http.StatusOK, "GET", aiPath, nil).json
	if state["older"] != "" || fmt.Sprint(state["waiting"]) != "[everyday check]" {
		t.Fatalf("%v %v", state["older"], state["waiting"])
	}
	// The place that is free again takes the next account, and nothing old comes with it.
	if id := aiSignInTo(t, f, "", "new-person"); id != "gemini" {
		t.Fatal(id)
	}
	if got := row("gemini"); got["account"] != "new-person@example.com" || got["client_files"] != false || fmt.Sprint(got["jobs"]) != "[]" {
		t.Fatalf("%v", got)
	}
}

// A new OpenCode file can move a server from the older one to its new address.
func TestPGAIReplaceOpenCodeFile(t *testing.T) {
	one, _ := testkit.ModelServer(t, "office-model")
	two, _ := testkit.ModelServer(t, "newer-model")
	f := newFin(t)
	file := func(address, model string) string {
		return `{"providers":{"office":{"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":"` + address + `/v1"},"models":{"` + model + `":{}}}}}`
	}
	bring := func(settings, replace string) {
		t.Helper()
		f.admin.must(http.StatusOK, "POST", aiPath+"/opencode", map[string]any{"settings": settings, "connection_id": replace})
	}
	bring(file(one, "office-model"), "")
	row := aiRow(t, f.admin.must(http.StatusOK, "GET", aiPath, nil).json, "connections", "office")
	if fmt.Sprint(row["replace"]) != "[file]" {
		t.Fatalf("%v", row)
	}
	bring(file(two, "newer-model"), "office")
	state := f.admin.must(http.StatusOK, "GET", aiPath, nil)
	row = aiRow(t, state.json, "connections", "office")
	if len(state.json["connections"].([]any)) != 1 || !strings.Contains(row["how"].(string), strings.TrimPrefix(two, "http://")) || !strings.Contains(state.body, `"newer-model"`) || strings.Contains(state.body, `"office-model"`) {
		t.Fatal(state.body)
	}
	// Without that, a file from another computer adds its server beside the first.
	bring(file(one, "office-model"), "")
	if both := f.admin.must(http.StatusOK, "GET", aiPath, nil); len(both.json["connections"].([]any)) != 2 {
		t.Fatal(both.body)
	}
}

func TestPGAIOpenCodeImport(t *testing.T) {
	one, asked := testkit.ModelServer(t, "office-model")
	f := newFin(t)
	settings := `{
  // my servers
  "providers": {
    "office-one": {"name": "Office one", "package": "@opencode/ai/providers/openai-compatible", "settings": {"baseURL": "` + one + `/v1"}, "models": {"office-model": {"name": "Office model"}},},
    "office-off": {"package": "@opencode/ai/providers/openai-compatible", "settings": {"baseURL": "http://10.255.255.1:9/v1"}, "models": {"sleeping-model": {}}},
    "here": {"package": "@opencode/ai/providers/openai-compatible", "settings": {"baseURL": "http://localhost:1234/v1"}, "models": {"m": {}}},
  },
}`
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.timeout", map[string]any{"value": "1s"})
	got := f.admin.must(http.StatusOK, "POST", aiPath+"/opencode", map[string]any{"settings": settings})
	raw, _ := json.Marshal(got.json["results"])
	for _, want := range []string{`"connection_id":"office-one"`, `"connection_id":"office-off"`, "is off or can't be reached right now", "only works on the computer the file came from"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %s in %s", want, raw)
		}
	}
	state := f.admin.must(http.StatusOK, "GET", aiPath, nil)
	row := aiRow(t, state.json, "connections", "office-one")
	if row["name"] != "Office one" || row["client_files"] != true || row["card"] != "local" || !strings.Contains(state.body, `"Office model"`) || !strings.Contains(state.body, `"sleeping-model"`) {
		t.Fatalf("%s", state.body)
	}
	if off := aiRow(t, state.json, "connections", "office-off"); off["problem"] != aiServerOff {
		t.Fatalf("a server that is off doesn't say so: %v", off["problem"])
	}
	f.admin.must(http.StatusOK, "POST", aiPath+"/opencode", map[string]any{"settings": settings})
	if again := f.admin.must(http.StatusOK, "GET", aiPath, nil); len(again.json["connections"].([]any)) != 2 {
		t.Fatalf("a second import made copies: %s", again.body)
	}
	// Asking the server for its models again keeps the names from the file.
	f.admin.must(http.StatusOK, "POST", aiPath+"/connections/office-one/refresh", nil)
	if picker := f.admin.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil); !strings.Contains(picker.body, `"Office model"`) {
		t.Fatalf("a refresh lost the model's name: %s", picker.body)
	}
	pick := map[string]any{"connection_id": "office-one", "model": "office-model", "effort": ""}
	f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"everyday": pick}})

	// Nothing goes anywhere else, even with an old OpenAI key still in the settings.
	f.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/ai.openai_api_key", map[string]any{"value": "synthetic-old-key"})
	for _, task := range append(doctender.Tasks(), "summaries") {
		rt, err := f.app.aiRouter().Route(t.Context(), task, false)
		if task == doctender.TaskTranscription {
			if err == nil {
				t.Errorf("recordings went to %v with no speech model chosen", rt)
			}
			continue
		}
		if err != nil || rt.Provider != "connection:office-one" {
			t.Errorf("%s goes to %v %v", task, rt, err)
		}
	}
	resp, err := f.app.aiRouter().Call(t.Context(), doctender.Request{Task: doctender.TaskOCR, System: "s", JSON: true,
		Parts: []doctender.Part{{Text: "q"}, {MediaType: "image/png", Name: "a.png", Data: []byte("x")}}})
	if err != nil || resp.Text != "OFFICE-SAYS-HI" || !strings.Contains(asked(), `"model":"office-model"`) || !strings.Contains(asked(), "image_url") {
		t.Fatalf("%+v %v %s", resp, err, asked())
	}
	// Taking client files away while a job needs them is refused.
	f.admin.must(http.StatusConflict, "PATCH", aiPath+"/connections/office-one", map[string]any{"client_files": false})
	f.admin.must(http.StatusOK, "PATCH", aiPath+"/connections/office-one", map[string]any{"name": "Front desk"})
	f.admin.must(http.StatusOK, "POST", aiPath+"/opencode", map[string]any{"settings": settings})
	if again := f.admin.must(http.StatusOK, "GET", aiPath, nil); len(again.json["connections"].([]any)) != 2 {
		t.Fatalf("an import after a rename made copies: %s", again.body)
	}
	if row = aiRow(t, f.admin.must(http.StatusOK, "GET", aiPath, nil).json, "connections", "office-one"); row["name"] != "Front desk" {
		t.Fatalf("%v", row)
	}
}

func TestPGAIKeyIsTestedBeforeItIsSaved(t *testing.T) {
	var revoked atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-good-key" || revoked.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"models/m-1"},{"id":"text-embed-1"},{"id":"office-image-reader"}]}`)
	}))
	defer server.Close()
	f := newFin(t, pasuTestTrust(server))
	add := func(key, replace string) resp {
		return f.admin.do("POST", aiPath+"/keys", map[string]any{"card": "local", "address": server.URL, "key": key, "connection_id": replace})
	}
	if bad := add("synthetic-bad-key", ""); bad.code != http.StatusBadRequest || !strings.Contains(bad.body, "refused that key") {
		t.Fatalf("%d %s", bad.code, bad.body)
	}
	if none := f.admin.must(http.StatusOK, "GET", aiPath, nil); len(none.json["connections"].([]any)) != 0 {
		t.Fatal("a refused key was saved")
	}
	good := add("synthetic-good-key", "")
	if good.code != http.StatusOK {
		t.Fatal(good.body)
	}
	id := good.json["connection_id"].(string)
	state := f.admin.must(http.StatusOK, "GET", aiPath, nil)
	if !strings.Contains(state.body, `"m-1"`) || strings.Contains(state.body, "synthetic-good-key") {
		t.Fatal(state.body)
	}
	// A new key keeps the connection, its name, its choice and its jobs.
	f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"everyday": map[string]any{"connection_id": id, "model": "m-1", "effort": ""}}})
	if again := f.admin.do("POST", aiPath+"/keys", map[string]any{"card": "local", "key": "synthetic-good-key", "connection_id": id}); again.code != http.StatusOK || again.json["connection_id"] != id {
		t.Fatal(again.body)
	}
	if rt, err := f.app.aiRouter().Route(t.Context(), doctender.TaskOCR, false); err != nil || rt.Model != "m-1" {
		t.Fatalf("%v %v", rt, err)
	}
	if picker := f.admin.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil); strings.Contains(picker.body, "text-embed-1") || !strings.Contains(picker.body, `"m-1"`) || !strings.Contains(picker.body, "office-image-reader") {
		t.Fatal(picker.body)
	}
	// A model that the administrator gives a job is offered whatever its name.
	f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{"chat": map[string]any{"connection_id": id, "model": "text-embed-1", "effort": ""}}})
	if picker := f.admin.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil); !strings.Contains(picker.body, "text-embed-1") {
		t.Fatal(picker.body)
	}
	// A key that stops working is named on the screen as soon as a call hits it.
	revoked.Store(true)
	if _, err := f.app.aiRouter().Call(t.Context(), doctender.Request{Task: doctender.TaskOCR, System: "s", Parts: []doctender.Part{{Text: "q"}}}); err == nil {
		t.Fatal("a refused key answered")
	}
	if row := aiRow(t, f.admin.must(http.StatusOK, "GET", aiPath, nil).json, "connections", id); !strings.Contains(row["problem"].(string), "refused the saved key") {
		t.Fatalf("%v", row)
	}
	// The older form can't switch off a connection that still does a job.
	old := f.admin.must(http.StatusOK, "GET", "/api/v1/ai/connections", nil).json
	for _, c := range old["connections"].([]any) {
		row := c.(map[string]any)
		row["enabled"], row["has_credential"], row["revision"] = false, false, row["revision"].(float64)+1
	}
	was := old["revision"].(float64)
	if got := f.admin.do("PUT", "/api/v1/ai/connections", map[string]any{"expected_revision": was, "revision": was + 1, "connections": old["connections"], "approvals": []any{}}); got.code != http.StatusConflict || !strings.Contains(got.body, "Everyday work") {
		t.Fatalf("%d %s", got.code, got.body)
	}
	for _, in := range []map[string]any{
		{"card": "gemini", "key": ""}, {"card": "copilot", "key": "x"}, {"card": "gemini", "key": "two words"},
		{"card": "local", "address": "http://example.com"}, {"card": "other", "address": "http://example.com", "key": "x"},
	} {
		if got := f.admin.do("POST", aiPath+"/keys", in); got.code != http.StatusBadRequest {
			t.Errorf("%v: %d %s", in, got.code, got.body)
		}
	}
	var leaked int
	if err := f.app.Pool.QueryRow(`SELECT (SELECT count(*) FROM settings WHERE value LIKE '%synthetic-good-key%') + (SELECT count(*) FROM audit_log WHERE new_value LIKE '%synthetic-good-key%') +
		(SELECT count(*) FROM core_idempotency WHERE request_hash LIKE '%synthetic%' OR response LIKE '%synthetic-good-key%')`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("the key is readable in %d places: %v", leaked, err)
	}
}

func TestWholeConnectionApproval(t *testing.T) {
	c := inference.Connection{ID: "g", Revision: 1, Provider: inference.Harness, EndpointID: "antigravity", AccountID: "g", Mode: "sign_in", Enabled: true}
	r := inference.Registry{Revision: 1, Connections: []inference.Connection{c}}
	allowWhole(&r, c, false)
	key := inference.Key{ConnectionID: "g", ConnectionRevision: 1, Model: "any-model", Operation: inference.Automation}
	now := time.Now()
	if _, _, err := r.Evaluate(key, inference.Protected, now); err == nil {
		t.Error("client files went out without the administrator's word")
	}
	if _, _, err := r.Evaluate(key, inference.General, now); err != nil {
		t.Error(err)
	}
	allowWhole(&r, c, true)
	if _, _, err := r.Evaluate(key, inference.Protected, now); err != nil {
		t.Error(err)
	}
	key.Model = inference.AnyModel
	if _, _, err := r.Evaluate(key, inference.General, now); err == nil {
		t.Error("a request named every model at once")
	}
}

// One checkbox has to be the truth for approvals of single models from before, too.
func TestClientFilesChoiceCoversOlderApprovals(t *testing.T) {
	now := time.Now().UTC()
	c := inference.Connection{ID: "old", Revision: 1, Provider: inference.OpenAI, BaseURL: "https://api.openai.com/v1", EndpointID: "openai", AccountID: "firm", Mode: "api_key", Enabled: true}
	c.CredentialRef = inference.CredentialReference(c)
	key := inference.Key{ConnectionID: "old", ConnectionRevision: 1, Model: "exact", Operation: inference.Chat}
	r := inference.Registry{Revision: 1, Connections: []inference.Connection{c}, Approvals: []inference.Approval{{Route: key, Revision: 1, Approved: true, AllowGeneral: true, AllowProtected: true,
		Evidence: &inference.Evidence{Route: key, EndpointID: "openai", AccountID: "firm", Revision: 1, Source: "admin", Verifier: domain.ID("00000000-0000-7000-8000-000000000001"), ReferenceID: "terms",
			CheckedAt: now.Add(-time.Hour), EffectiveAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour), Conditions: inference.Conditions{Training: "not_allowed", Retention: "zero"}}}}}
	if _, _, err := r.Evaluate(key, inference.Protected, now); err != nil || !r.ClientFiles(c) {
		t.Fatalf("%v, shown as %v", err, r.ClientFiles(c))
	}
	// Terms that ran out don't close a connection that the administrator opened as a whole.
	allowWhole(&r, c, true)
	if _, _, err := r.Evaluate(key, inference.Protected, now.Add(2*time.Hour)); err != nil {
		t.Error(err)
	}
	keepClientFiles(&r, c)
	if _, _, err := r.Evaluate(key, inference.Protected, now); err == nil || r.ClientFiles(c) {
		t.Error("client files still go out after the choice was taken back")
	}
	if _, _, err := r.Evaluate(key, inference.General, now); err != nil {
		t.Error(err)
	}
}

// Gemini was connected and allowed, and still could not be picked. A model
// picker offers every connected provider's models at once, however slow or silent any of
// them is, and says why when one has nothing to offer.
func TestPGAIEveryConnectedProviderIsInThePicker(t *testing.T) {
	hang := testkit.HarnessProgram(t, "exec sleep 60")
	f := newFin(t, func(c *Config) {
		c.HarnessPrograms = map[string]string{"antigravity": hang, "claude": hang, "opencode": hang}
	})
	actor := domain.Principal{UserID: domain.ID(f.admin.must(http.StatusOK, "GET", "/api/v1/me", nil).json["id"].(string)), Roles: []domain.Role{domain.RoleAdmin}}
	connect := func(id, name string, conn inference.Connection, files bool, models ...string) {
		t.Helper()
		if _, err := f.app.saveAIConnection(t.Context(), actor, aiNew{id: id, name: name, conn: conn, files: files, list: inference.Listing{IDs: models, Complete: true}}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	var names []string
	for _, info := range harness.Services() {
		if info.Endpoint == "" {
			continue
		}
		names = append(names, info.Name)
		connect(string(info.Service), info.Name, inference.Connection{Provider: inference.Harness, Mode: "sign_in", EndpointID: info.Endpoint}, info.Service == harness.Gemini, "model-"+string(info.Service))
	}
	silent := inference.Connection{Provider: inference.Harness, Mode: "sign_in", EndpointID: harness.GeminiEndpoint + "_2"}
	connect("silent", "Silent", silent, true)
	many := make([]string, 0, 300)
	for i := range 300 {
		many = append(many, fmt.Sprintf("many/model-%d", i))
	}
	connect("many", "Many", inference.Connection{Provider: inference.Harness, Mode: "sign_in", EndpointID: harness.GeminiEndpoint + "_3"}, false, many...)

	offered := func(path string) (map[string]int, map[string]string, map[string]any) {
		t.Helper()
		start, count, why := time.Now(), map[string]int{}, map[string]string{}
		first := f.admin.must(http.StatusOK, "GET", path, nil).json
		// The silent providers sleep for a minute. The list has to come long before that, with room
		// for a busy machine: a tight limit here measured the test runner, not the picker.
		if took := time.Since(start); took > domain.PickerRefreshWait+20*time.Second {
			t.Fatalf("the list waited %v for providers that don't answer", took)
		}
		for page := first; ; {
			for _, m := range page["models"].([]any) {
				count[m.(map[string]any)["connection_name"].(string)]++
			}
			next, _ := page["page"].(map[string]any)["next_cursor"].(string)
			if next == "" {
				break
			}
			page = f.admin.must(http.StatusOK, "GET", path+"&cursor="+next, nil).json
		}
		for _, m := range first["missing"].([]any) {
			row := m.(map[string]any)
			why[row["connection_name"].(string)] = row["reason"].(string)
		}
		return count, why, first
	}
	matter, _ := f.matter("Estate of Quill", "", nil)
	for _, surface := range []string{"chat", "bots"} {
		count, why, first := offered("/api/v1/pasu/" + surface + "/models?limit=200")
		for _, name := range names {
			if count[name] != 1 || why[name] != "" {
				t.Errorf("%s: %s is connected and offers %d models (%s)", surface, name, count[name], why[name])
			}
		}
		if count["Many"] != 300 || why["Silent"] != "no_models" || first["refreshing"] != true || first["manage"] != "/admin?tab=ai" {
			t.Errorf("%s: %v %v %v %v", surface, count, why, first["refreshing"], first["manage"])
		}
		// On a matter only Gemini may read client files here; the picker says so for the rest.
		count, why, _ = offered("/api/v1/pasu/" + surface + "/models?limit=200&matter_id=" + matter)
		if count["Gemini"] != 1 || count["Grok"] != 0 || why["Grok"] != "no_client_files" || why["Gemini"] != "" {
			t.Errorf("%s on a matter: %v %v", surface, count, why)
		}
		if staff := f.staff.must(http.StatusOK, "GET", "/api/v1/pasu/"+surface+"/models", nil); staff.json["manage"] != "" {
			t.Error("a page that only an administrator can open is offered to staff")
		}
	}
}

// Any text model can make the decisions. One made for them gets the provider's own question
// with choices, and every other one gets it in words.
func TestPGAIAnyModelDecides(t *testing.T) {
	answer := `{"category":"correspondence","confidence":0.7}`
	var asked atomic.Value
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodGet:
			fmt.Fprint(w, `{"data":[{"id":"plain-writer"},{"id":"small-decider","type":"decision"}]}`)
			return
		case strings.HasSuffix(r.URL.Path, "/decisions"):
			fmt.Fprint(w, `{"answers":{"category":{"type":"choice","choice":"financial_record","confidence":0.97}}}`)
		default:
			text, _ := json.Marshal(answer)
			fmt.Fprintf(w, `{"model":"plain-writer","choices":[{"message":{"content":%s}}]}`, text)
		}
		asked.Store(r.URL.Path + " " + string(raw))
	}))
	defer server.Close()
	f := newFin(t, pasuTestTrust(server))
	id := f.admin.must(http.StatusOK, "POST", aiPath+"/keys", map[string]any{"card": "local", "address": server.URL, "key": "synthetic-good-key"}).json["connection_id"].(string)
	choose := func(job, model string) {
		t.Helper()
		f.admin.must(http.StatusOK, "PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{job: map[string]any{"connection_id": id, "model": model, "effort": ""}}, "allow_client_files": []string{id}})
	}
	choose("everyday", "plain-writer")
	try := func() resp { return f.admin.do("POST", aiPath+"/decision/try", map[string]any{}) }

	choose("decision", "small-decider")
	if got := try(); got.code != http.StatusOK || got.json["category"] != "financial_record" || !strings.Contains(asked.Load().(string), `"questions"`) {
		t.Fatalf("%d %s %v", got.code, got.body, asked.Load())
	}
	choose("decision", "plain-writer")
	got, sent := try(), asked.Load().(string)
	if got.code != http.StatusOK || got.json["category"] != "correspondence" || got.json["confidence"] != 0.7 {
		t.Fatalf("%d %s", got.code, got.body)
	}
	if !strings.Contains(sent, "/chat/completions") || !strings.Contains(sent, "- financial_record: Bank statements") || !strings.Contains(sent, "made-up letter") {
		t.Fatal(sent)
	}
	for _, answer = range []string{"It looks like a letter.", `{"category":"correspondence","confidence":95}`} {
		if got := try(); got.code != http.StatusConflict || !strings.Contains(got.body, "how sure it is") {
			t.Errorf("%s: %d %s", answer, got.code, got.body)
		}
	}
}

// The decision model and every job of the older settings page can be chosen on the AI page.
func TestPGAIDecisionModelAndRecordings(t *testing.T) {
	hang := testkit.HarnessProgram(t, "exec sleep 60")
	f := newFin(t, func(c *Config) {
		c.HarnessPrograms = map[string]string{"antigravity": hang, "claude": hang, "opencode": testkit.HarnessProgram(t, "exit 1")}
	})
	actor := domain.Principal{UserID: domain.ID(f.admin.must(http.StatusOK, "GET", "/api/v1/me", nil).json["id"].(string)), Roles: []domain.Role{domain.RoleAdmin}}
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"office-sorter"}],"model":"office-sorter","status":"ok"}`)
	}))
	defer model.Close()
	decision := func() map[string]any {
		t.Helper()
		return f.admin.must(http.StatusOK, "GET", aiPath, nil).json["decision"].(map[string]any)
	}
	was := decision()
	if was["address"] != "" || was["answers"] != false || was["confidence"] == "" || was["own"] != ownDecisionModel {
		t.Fatalf("%v", was)
	}
	f.admin.must(http.StatusOK, "PUT", aiPath+"/decision", map[string]any{"address": model.URL})
	if got := decision(); got["address"] != model.URL || got["answers"] != true || got["confidence"] != was["confidence"] {
		t.Fatalf("%v", got)
	}
	f.admin.must(http.StatusOK, "PUT", aiPath+"/decision", map[string]any{"confidence": "0.9"})
	if got := decision(); got["address"] != model.URL || got["confidence"] != "0.9" {
		t.Fatalf("%v", got)
	}
	for _, bad := range []map[string]any{{"address": "https://example.com"}, {"confidence": "2"}, {"model": "x"}} {
		if got := f.admin.do("PUT", aiPath+"/decision", bad); got.code < 400 || got.code >= 500 {
			t.Errorf("%v: %d %s", bad, got.code, got.body)
		}
	}
	if got := f.staff.do("PUT", aiPath+"/decision", map[string]any{"address": ""}); got.code != http.StatusForbidden {
		t.Errorf("staff: %d", got.code)
	}
	f.admin.must(http.StatusOK, "PUT", aiPath+"/decision", map[string]any{"address": ""})
	if got := decision(); got["address"] != "" || got["answers"] != false {
		t.Fatalf("%v", got)
	}

	sign := func(id, name, endpoint string, list inference.Listing) {
		t.Helper()
		list.Complete = true
		if _, err := f.app.saveAIConnection(t.Context(), actor, aiNew{id: id, name: name, files: true, list: list, conn: inference.Connection{Provider: inference.Harness, Mode: "sign_in", EndpointID: endpoint}}); err != nil {
			t.Fatal(err)
		}
	}
	sign("grok", "Grok", "opencode.xai", inference.Listing{IDs: []string{"grok-4.7", harness.GrokSpeechModel}, Speech: map[string]bool{harness.GrokSpeechModel: true}})
	sign("opencode", "OpenCode", "opencode.opencode", inference.Listing{IDs: []string{"gemini-decision-2", "glm-5"}, Decision: map[string]bool{"gemini-decision-2": true}})
	sign("grok-2", "Grok 2", "opencode.xai_2", inference.Listing{IDs: []string{"grok-4.7"}})
	state := f.admin.must(http.StatusOK, "GET", aiPath, nil).json
	if one, two := aiRow(t, state, "connections", "grok"), aiRow(t, state, "connections", "grok-2"); one["no_speech"] != "" || !strings.Contains(two["no_speech"].(string), "An xAI key does") {
		t.Fatalf("%v / %v", one["no_speech"], two["no_speech"])
	}
	for _, job := range []string{"speech_again", "check_ocr", "check_categorizing"} {
		aiRow(t, state, "jobs", job)
	}
	choose := func(job, connection, model string) resp {
		return f.admin.do("PUT", aiPath+"/jobs", map[string]any{"choices": map[string]any{job: map[string]any{"connection_id": connection, "model": model, "effort": ""}}})
	}
	for _, tc := range []struct {
		job, connection, model string
		code                   int
	}{
		{"speech", "grok-2", "grok-4.7", http.StatusConflict},
		{"everyday", "grok", harness.GrokSpeechModel, http.StatusConflict},
		{"everyday", "grok", "grok-4.7", http.StatusOK},
		{"speech", "grok", harness.GrokSpeechModel, http.StatusOK},
		{"check_ocr", "grok-2", "grok-4.7", http.StatusOK},
		{"decision", "grok", harness.GrokSpeechModel, http.StatusConflict},
		{"decision", "opencode", "glm-5", http.StatusOK},
		{"chat", "opencode", "gemini-decision-2", http.StatusConflict},
		{"decision", "opencode", "gemini-decision-2", http.StatusOK},
	} {
		if got := choose(tc.job, tc.connection, tc.model); got.code != tc.code {
			t.Errorf("%s with %s: %d %s", tc.job, tc.model, got.code, got.body)
		}
	}
	for task, want := range map[string]string{doctender.TaskTranscription: harness.GrokSpeechModel, doctender.TaskOCR: "grok-4.7"} {
		if rt, err := f.app.aiRouter().Route(t.Context(), task, false); err != nil || rt.Model != want {
			t.Errorf("%s: %v %v", task, rt, err)
		}
	}
	if got := f.staff.do("POST", aiPath+"/decision/try", map[string]any{}); got.code != http.StatusForbidden {
		t.Errorf("staff: %d", got.code)
	}
	if got := f.admin.do("POST", aiPath+"/decision/try", map[string]any{}); got.code != http.StatusConflict || !strings.Contains(got.body, "didn't answer") {
		t.Errorf("an account that does not answer: %d %s", got.code, got.body)
	}
	// A model that only transcribes or decides is no choice in chat.
	if picker := f.admin.must(http.StatusOK, "GET", "/api/v1/pasu/chat/models", nil); strings.Contains(picker.body, harness.GrokSpeechModel) || strings.Contains(picker.body, "gemini-decision-2") || !strings.Contains(picker.body, "grok-4.7") || !strings.Contains(picker.body, "glm-5") {
		t.Fatal(picker.body)
	}
}
