package core

import (
	"crypto/ed25519"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/api"
)

// Synthetic module document: served reads, one listed-but-unserved read, a write,
// and routes that take no context token.
const d01ModuleOpenAPI = `{
  "openapi": "3.1.0",
  "servers": [{"url": "/m/matter-clock"}],
  "security": [{"contextToken": []}],
  "components": {"securitySchemes": {
    "contextToken": {"type": "apiKey", "in": "header", "name": "X-Togavsu-Context-Token"}}},
  "paths": {
    "/api/openapi.json": {"get": {"operationId": "getOpenAPI", "security": []}},
    "/api/notes": {"get": {"operationId": "listNotes", "summary": "List notes"}},
    "/api/notes/{id}": {"get": {"operationId": "getNote", "summary": "Read a note",
      "parameters": [{"name": "id", "in": "path", "required": true, "schema": {"type": "string"}}]}},
    "/api/missing-a": {"get": {"operationId": "getMissingA", "summary": "Listed, not served"}},
    "/api/missing-b": {"get": {"operationId": "getMissingB", "summary": "Listed, not served"}},
    "/api/needs-scope": {"get": {"operationId": "getNeedsScope", "summary": "Needs a prerequisite"}},
    "/events": {"post": {"operationId": "receiveEvent", "security": []}}
  }
}`

func TestD01MatchedCatalogAndCallOutcomes(t *testing.T) {
	x := newExt(t)
	tools, err := loadTools(api.MCPTools)
	if err != nil {
		t.Fatal(err)
	}

	admin := toolNames(t, x.admin)
	staff := toolNames(t, x.staff)
	if len(admin) != len(staff) {
		t.Fatalf("matched session catalogs differed: admin %d staff %d", len(admin), len(staff))
	}
	for name := range admin {
		if !staff[name] {
			t.Fatalf("staff catalog lacked %s, which admin listed", name)
		}
	}

	mounted := 0
	for _, tl := range tools {
		if tl.Path != "/mcp" && x.app.mounted(tl) {
			mounted++
		}
	}
	if len(admin) != mounted {
		t.Fatalf("admin tools/list has %d tools, %d contract operations are mounted", len(admin), mounted)
	}

	miss := x.admin.do("GET", "/api/v1/no-such-d01-operation", nil)
	if miss.code != http.StatusNotFound || !strings.Contains(miss.body, `"code":"not_found"`) {
		t.Fatalf("unmatched API route: %d %s", miss.code, miss.body)
	}

	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/openapi.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(d01ModuleOpenAPI))
		case r.URL.Path == "/api/notes":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"n1"}]}`))
		case strings.HasPrefix(r.URL.Path, "/api/notes/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/notes/")
			if id == "missing" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"not_found","message":"note not found"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%q}`, id)
		case r.URL.Path == "/api/needs-scope":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"code":"forbidden","message":"notes:read approval required"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	x.installSample()

	listed := toolNames(t, x.admin)
	for _, want := range []string{"matter-clock__listNotes", "matter-clock__getNote", "matter-clock__getMissingA", "matter-clock__getMissingB", "matter-clock__getNeedsScope"} {
		if !listed[want] {
			t.Fatalf("tools/list lacked %s", want)
		}
	}
	if listed["matter-clock__getOpenAPI"] || listed["matter-clock__receiveEvent"] {
		t.Fatal("tools/list included an operation that takes no context token")
	}

	staffListed := toolNames(t, x.staff)
	for _, name := range []string{"matter-clock__listNotes", "matter-clock__getNote"} {
		if !staffListed[name] {
			t.Fatalf("staff catalog lacked working module tool %s", name)
		}
	}

	success := []struct {
		name string
		args map[string]any
	}{
		{"matter-clock__listNotes", map[string]any{}},
		{"matter-clock__getNote", map[string]any{"path": map[string]any{"id": "n1"}}},
	}
	for _, c := range success {
		call := mcpCall(x.admin, c.name, withRevision(x.app, c.name, c.args))
		if strings.Contains(call.body, `"isError":true`) {
			t.Fatalf("successful read %s: %s", c.name, call.body)
		}
	}

	missingRecord := mcpCall(x.admin, "matter-clock__getNote", withRevision(x.app, "matter-clock__getNote", map[string]any{"path": map[string]any{"id": "missing"}}))
	if !strings.Contains(missingRecord.body, `"not_found"`) || strings.Contains(missingRecord.body, "404 page not found") {
		t.Fatalf("missing record was not a structured not_found: %s", missingRecord.body)
	}

	prereq := mcpCall(x.admin, "matter-clock__getNeedsScope", withRevision(x.app, "matter-clock__getNeedsScope", map[string]any{}))
	if !strings.Contains(prereq.body, `"forbidden"`) {
		t.Fatalf("prerequisite refusal: %s", prereq.body)
	}
	if strings.Contains(prereq.body, "unsupported_operation") {
		t.Fatalf("prerequisite refusal was classified as unsupported: %s", prereq.body)
	}

	for _, name := range []string{"matter-clock__getMissingA", "matter-clock__getMissingB"} {
		call := mcpCall(x.admin, name, withRevision(x.app, name, map[string]any{}))
		if strings.Contains(call.body, "404 page not found") {
			t.Fatalf("%s returned a bare 404: %s", name, call.body)
		}
		if !strings.Contains(call.body, "unsupported_operation") {
			t.Fatalf("%s was not classified as unsupported: %s", name, call.body)
		}
	}

	unknown := mcpCall(x.admin, "matter-clock__noSuchTool", map[string]any{})
	if !strings.Contains(unknown.body, `"unknown tool"`) {
		t.Fatalf("unsupported name: %s", unknown.body)
	}

	working := mcpCall(x.staff, "matter-clock__listNotes", withRevision(x.app, "matter-clock__listNotes", map[string]any{}))
	if strings.Contains(working.body, `"isError":true`) {
		t.Fatalf("working module tool broke: %s", working.body)
	}

	narrow := newClient(t, x.srv.URL)
	narrow.bearer = str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "matters only", "scopes": []string{"matters:read"}}).json, "secret")
	denied := mcpCall(narrow, "matter-clock__listNotes", map[string]any{})
	if !strings.Contains(denied.body, `"unknown tool"`) {
		t.Fatalf("token without modules:read: %s", denied.body)
	}
	narrowListed := toolNames(t, narrow)
	if narrowListed["matter-clock__listNotes"] {
		t.Fatal("token without modules:read listed a module tool")
	}
	if len(narrowListed) == len(admin) {
		t.Fatalf("token catalog matched the session catalog (%d); credential kind should change visibility", len(admin))
	}

	modToken := newClient(t, x.srv.URL)
	modToken.bearer = str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "modules read", "scopes": []string{"modules:read", "matters:read"}}).json, "secret")
	modListed := toolNames(t, modToken)
	if !modListed["matter-clock__listNotes"] {
		t.Fatal("token with modules:read lacked a working module tool")
	}
	modCall := mcpCall(modToken, "matter-clock__listNotes", withRevision(x.app, "matter-clock__listNotes", map[string]any{}))
	if strings.Contains(modCall.body, `"isError":true`) {
		t.Fatalf("token with modules:read could not run a working module tool: %s", modCall.body)
	}
}

func toolNames(t *testing.T, c *client) map[string]bool {
	t.Helper()
	r := c.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	result, _ := r.json["result"].(map[string]any)
	raw, _ := result["tools"].([]any)
	out := map[string]bool{}
	for _, item := range raw {
		m, _ := item.(map[string]any)
		name, _ := m["name"].(string)
		if name != "" {
			out[name] = true
		}
	}
	if len(out) == 0 {
		t.Fatal("tools/list returned no tools")
	}
	return out
}
