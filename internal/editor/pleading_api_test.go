package editor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/api"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// pleadingMatters is a Matters with one open matter that has no parties yet and one
// walled matter no test principal is on.
type pleadingMatters struct{ open, walled domain.ID }

func (m pleadingMatters) Matter(_ context.Context, _ domain.Principal, id domain.ID) (MatterInfo, error) {
	if id == m.open {
		return MatterInfo{ID: id, Number: "2026-0001", Name: "Synthetic", Court: "Circuit Court", County: "Adair", CaseNumber: "26AR-CV00001"}, nil
	}
	return MatterInfo{}, domain.NotFound("matter")
}

// pleadingAPI serves the editor's routes over a Service with no database or
// wordcraft-cli: every case here is refused before either is reached.
func pleadingAPI(t *testing.T, idem Idem) (*httptest.Server, pleadingMatters) {
	t.Helper()
	m := pleadingMatters{open: "01a1c38b-0000-7000-8000-000000000001", walled: "01a1c38b-0000-7000-8000-000000000002"}
	who := map[string]domain.Principal{
		"staff":      {UserID: "01a1c38b-0000-7000-8000-00000000000a", Roles: []domain.Role{domain.RoleStaff}},
		"client":     {UserID: "01a1c38b-0000-7000-8000-00000000000b", Roles: []domain.Role{domain.RoleClient}},
		"accountant": {UserID: "01a1c38b-0000-7000-8000-00000000000c", Roles: []domain.Role{domain.RoleAccountant}},
	}
	h, err := NewHandler(&Service{matters: m}, nil, nil, func(r *http.Request) (domain.Principal, error) {
		p, ok := who[r.Header.Get("X-Test-User")]
		if !ok {
			return domain.Principal{}, domain.Unauthenticated("sign in is required")
		}
		return p, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	h.Idem = idem
	srv := httptest.NewServer(h.Routes())
	t.Cleanup(srv.Close)
	return srv, m
}

// createPleading refuses the same callers, matters and input as the New pleading form,
// with the form's messages.
func TestCreatePleadingRefusals(t *testing.T) {
	srv, m := pleadingAPI(t, nil)
	path := func(id domain.ID) string { return "/api/v1/matters/" + string(id) + "/pleadings" }
	for _, c := range []struct {
		name, user string
		matter     domain.ID
		body       string
		code       int
		want       string
	}{
		{"signed out", "nobody", m.open, `{"type":"motion","title":"Motion to Continue"}`, 401, `"code":"unauthenticated"`},
		{"client user", "client", m.open, `{"type":"motion","title":"Motion to Continue"}`, 403, "client users get no editor"},
		{"accountant", "accountant", m.open, `{"type":"motion","title":"Motion to Continue"}`, 403, "the editor needs the admin, attorney, or staff role"},
		{"walled matter", "staff", m.walled, `{"type":"motion","title":"Motion to Continue"}`, 404, `"code":"not_found"`},
		{"missing matter", "staff", "01a1c38b-0000-7000-8000-0000000000ff", `{"type":"motion","title":"Motion to Continue"}`, 404, `"code":"not_found"`},
		{"unknown type", "staff", m.open, `{"type":"brief","title":"Brief"}`, 400, "type is motion, notice, answer, or petition"},
		{"empty title", "staff", m.open, `{"type":"motion","title":"  "}`, 400, "title is required"},
		{"empty body", "staff", m.open, ``, 400, "type is motion, notice, answer, or petition"},
		{"unknown field", "staff", m.open, `{"type":"motion","title":"Motion","court":"x"}`, 400, "request body must match the operation's JSON schema"},
		{"no parties", "staff", m.open, `{"type":"motion","title":"Motion to Continue"}`, 400, "add the client to the matter's parties first"},
	} {
		req, err := http.NewRequest("POST", srv.URL+path(c.matter), strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Test-User", c.user)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != c.code || !strings.Contains(string(b), c.want) || res.Header.Get("Content-Type") != "application/problem+json" {
			t.Errorf("%s: %d %s, want %d with %q", c.name, res.StatusCode, b, c.code, c.want)
		}
	}
}

// The core's Idempotency-Key handling gets the matter in the operation, the key and the
// raw body, and its stored answer is what the caller gets; the render (prepare) and the
// filing (fn) run only when it calls them.
func TestCreatePleadingRunsInTheIdempotencyHook(t *testing.T) {
	var gotOp, gotKey, gotBody string
	ran := false
	srv, m := pleadingAPI(t, func(ctx context.Context, p domain.Principal, op, key string, body []byte, prepare func(ctx context.Context) error, fn func(ctx context.Context) (int, any, error)) (int, any, error) {
		gotOp, gotKey, gotBody = op, key, string(body)
		if key == "replay" {
			return http.StatusCreated, json.RawMessage(`{"id":"stored"}`), nil
		}
		ran = true
		if err := prepare(ctx); err != nil {
			return 0, nil, err
		}
		return fn(ctx)
	})
	body := `{"type":"motion","title":"Motion to Continue"}`
	send := func(key string) (*http.Response, string) {
		req, _ := http.NewRequest("POST", srv.URL+"/api/v1/matters/"+string(m.open)+"/pleadings", strings.NewReader(body))
		req.Header.Set("X-Test-User", "staff")
		req.Header.Set("Idempotency-Key", key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res, string(b)
	}
	res, b := send("replay")
	if res.StatusCode != 201 || strings.TrimSpace(b) != `{"id":"stored"}` || ran {
		t.Fatalf("replayed answer: %d %s (ran %v)", res.StatusCode, b, ran)
	}
	if gotOp != "createPleading/"+string(m.open) || gotKey != "replay" || gotBody != body {
		t.Fatalf("hook got op %q key %q body %q", gotOp, gotKey, gotBody)
	}
	// A stored answer is not replayed once the matter is behind a wall the caller is not on.
	gotOp = ""
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/matters/"+string(m.walled)+"/pleadings", strings.NewReader(body))
	req.Header.Set("X-Test-User", "staff")
	req.Header.Set("Idempotency-Key", "replay")
	walledRes, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	walledRes.Body.Close()
	if walledRes.StatusCode != 404 || gotOp != "" {
		t.Fatalf("replay on a walled matter: %d (hook ran for %q)", walledRes.StatusCode, gotOp)
	}
	// A fresh key runs the service; its refusal comes back as the caller's error.
	res, b = send("fresh")
	if !ran || res.StatusCode != 400 || !strings.Contains(b, "add the client to the matter's parties first") {
		t.Fatalf("fresh key: %d %s (ran %v)", res.StatusCode, b, ran)
	}
}

// The contract's createPleading tool reaches this mux, so /mcp can call it.
func TestCreatePleadingIsServedForItsTool(t *testing.T) {
	var doc struct {
		Tools []struct {
			Name   string   `json:"name"`
			Method string   `json:"method"`
			Path   string   `json:"path"`
			Scopes []string `json:"scopes"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(api.MCPTools, &doc); err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(&Service{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := h.Routes()
	for _, tool := range doc.Tools {
		if tool.Name != "createPleading" {
			continue
		}
		path := strings.Replace(tool.Path, "{matter_id}", "01a1c38b-0000-7000-8000-000000000001", 1)
		r, _ := http.NewRequest(tool.Method, path, nil)
		if _, pattern := mux.Handler(r); pattern != "POST /api/v1/matters/{matter_id}/pleadings" {
			t.Fatalf("createPleading %s %s is served by %q", tool.Method, tool.Path, pattern)
		}
		if len(tool.Scopes) != 1 || tool.Scopes[0] != "editor:run" {
			t.Fatalf("createPleading scopes %v, want editor:run like runEditor", tool.Scopes)
		}
		return
	}
	t.Fatal("the MCP tool list has no createPleading")
}
