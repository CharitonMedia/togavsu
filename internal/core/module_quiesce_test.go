package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The supervisor's quiesce route opens only with the supervisor token, refuses a bad
// request with 400, and answers {"modules": [...]}.
func TestModuleQuiesceRoute(t *testing.T) {
	m := http.NewServeMux()
	(&backups{secret: "supervisor-secret"}).mount(m)
	call := func(method, token, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, ModuleQuiescePath, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		m.ServeHTTP(w, r)
		return w
	}
	ok := `{"action":"quiesce","backup":"bk-1","modules":["docs","matter-clock"]}`
	for name, token := range map[string]string{"no token": "", "wrong token": "not-the-secret"} {
		if w := call(http.MethodPost, token, ok); w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	for _, body := range []string{
		`{"action":"pause","backup":"bk-1"}`,
		`{"action":"quiesce"}`,
		`{"action":"quiesce","backup":"bk 1"}`,
		`{"action":"resume","modules":["Docs"]}`,
		`not json`,
	} {
		if w := call(http.MethodPost, "supervisor-secret", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	w := call(http.MethodPost, "supervisor-secret", ok)
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("quiesce: %d %s", w.Code, w.Body)
	}
	var got struct {
		Modules []map[string]string `json:"modules"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Modules) != 2 ||
		got.Modules[0]["module"] != "docs" || got.Modules[0]["state"] != "skipped" || got.Modules[1]["module"] != "matter-clock" {
		t.Fatalf("answer: %s %v", w.Body, err)
	}
	if _, has := got.Modules[0]["error"]; has {
		t.Fatalf("an empty error is left out: %s", w.Body)
	}
	w = call(http.MethodPost, "supervisor-secret", `{"action":"resume","backup":""}`)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"modules":[]}` {
		t.Fatalf("resume all: %d %s", w.Code, w.Body)
	}
	if w := call(http.MethodGet, "supervisor-secret", ""); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", w.Code)
	}
	if !openBeforeSetup(ModuleQuiescePath) {
		t.Fatal("the supervisor's quiesce call is held by first-run setup")
	}
}
