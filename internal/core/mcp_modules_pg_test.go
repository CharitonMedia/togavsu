package core

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// moduleToolsSpec is a module's /api/openapi.json: two context-token routes, a form
// route, a file-upload-only route, a webhook and a device route.
const moduleToolsSpec = `{
  "openapi": "3.1.0",
  "servers": [{"url": "/m/matter-clock"}],
  "security": [{"contextToken": []}],
  "components": {"securitySchemes": {
    "contextToken": {"type": "apiKey", "in": "header", "name": "X-Togavsu-Context-Token"},
    "signature": {"type": "apiKey", "in": "header", "name": "X-Togavsu-Signature"},
    "deviceGrant": {"type": "apiKey", "in": "header", "name": "X-Togavsu-Device-Grant"}}},
  "paths": {
    "/api/openapi.json": {"get": {"operationId": "getOpenAPI", "security": []}},
    "/api/notes": {
      "get": {"operationId": "listNotes", "summary": "List the viewer's notes"},
      "post": {"operationId": "createNote", "summary": "Add a note",
        "requestBody": {"content": {"application/json": {"schema": {"type": "object"}}}}}},
    "/api/notes/{id}/pin": {"post": {"operationId": "pinNote", "summary": "Pin a note",
      "parameters": [{"name": "id", "in": "path", "required": true}],
      "requestBody": {"content": {"application/x-www-form-urlencoded": {"schema": {"type": "object"}}}}}},
    "/api/notes/import": {"post": {"operationId": "importNotes",
      "requestBody": {"content": {"multipart/form-data": {"schema": {"type": "object"}}}}}},
    "/events": {"post": {"operationId": "receiveEvent", "security": [{"signature": []}]}},
    "/addin/api/ping": {"get": {"operationId": "addinPing", "security": [{"deviceGrant": []}]}}
  }
}`

// An installed module's screen actions are /mcp tools of the core: a bot connected
// only to /mcp lists them and runs them as the viewer, and the core's role, scope and
// matter-wall checks on the context token apply exactly as they do on the screen.
func TestMCPListsAndRunsModuleTools(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	type seen struct {
		method, path, query, ctype, body, viewer string
		matter                                   any
	}
	var mu sync.Mutex
	var calls []seen
	var stall, stallBody atomic.Bool
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/openapi.json" {
			if stall.Load() || stallBody.Load() {
				if stallBody.Load() {
					// Headers and part of the body, then nothing: the proxy aborts
					// partway, which must not take the core down.
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, `{"openapi":`)
					if f, ok := w.(http.Flusher); ok {
						f.Flush()
					}
				}
				select {
				case <-r.Context().Done():
				case <-release:
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, moduleToolsSpec)
			return
		}
		// The module checks the context token with the core, as a real module does.
		verify, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, x.srv.URL+"/api/v1/modules/matter-clock/context-tokens/verify", nil)
		verify.Header.Set("Authorization", "Bearer "+x.rt.Last("matter-clock").Secrets["togavsu_api_token"])
		verify.Header.Set(modules.ContextHeader, r.Header.Get(modules.ContextHeader))
		res, err := http.DefaultClient.Do(verify)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		var who map[string]any
		_ = json.NewDecoder(res.Body).Decode(&who)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			http.Error(w, `{"code":"unauthenticated"}`, http.StatusUnauthorized)
			return
		}
		body, _ := io.ReadAll(r.Body)
		viewer, _ := who["viewer_user_id"].(string)
		mu.Lock()
		calls = append(calls, seen{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Content-Type"), string(body), viewer, who["matter_id"]})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"viewer": viewer, "path": r.URL.Path})
	}))
	x.installSample()
	last := func() seen {
		mu.Lock()
		defer mu.Unlock()
		if len(calls) == 0 {
			t.Fatal("the module was not called")
		}
		return calls[len(calls)-1]
	}
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(calls)
	}

	list := x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	for _, want := range []string{"matter-clock__listNotes", "matter-clock__createNote", "matter-clock__pinNote"} {
		if !strings.Contains(list.body, `"name":"`+want+`"`) {
			t.Fatalf("tools/list lacks %s", want)
		}
	}
	for _, not := range []string{"getOpenAPI", "importNotes", "receiveEvent", "addinPing"} {
		if strings.Contains(list.body, "matter-clock__"+not) {
			t.Fatalf("tools/list lists %s, which takes no context token or only a file upload", not)
		}
	}
	if !strings.Contains(list.body, `"name":"`+toolName(t, "GET", "/api/v1/matters")+`"`) {
		t.Fatal("tools/list dropped the core tools")
	}

	// A read runs as the viewer.
	isErr, out := moduleToolOut(t, mcpCall(x.staff, "matter-clock__listNotes", map[string]any{"query": map[string]any{"limit": 5}}))
	if isErr || out["viewer"] != x.staffID {
		t.Fatalf("listNotes: %v %v", isErr, out)
	}
	if c := last(); c.method != "GET" || c.path != "/api/notes" || c.query != "limit=5" {
		t.Fatalf("listNotes reached the module as %+v", c)
	}

	// A JSON write and a form write reach the module with their bodies.
	if isErr, out := moduleToolOut(t, mcpCall(x.staff, "matter-clock__createNote", map[string]any{"body": map[string]any{"text": "call the clerk"}})); isErr {
		t.Fatalf("createNote: %v", out)
	}
	if c := last(); c.method != "POST" || c.ctype != "application/json" || c.body != `{"text":"call the clerk"}` {
		t.Fatalf("createNote reached the module as %+v", c)
	}
	if isErr, out := moduleToolOut(t, mcpCall(x.staff, "matter-clock__pinNote", map[string]any{"path": map[string]any{"id": "n 1"}, "body": map[string]any{"pinned": true}})); isErr {
		t.Fatalf("pinNote: %v", out)
	}
	if c := last(); c.path != "/api/notes/n 1/pin" || c.ctype != "application/x-www-form-urlencoded" || c.body != "pinned=true" {
		t.Fatalf("pinNote reached the module as %+v", c)
	}

	// A matter the viewer can see goes on the token; a walled matter stops the call
	// before the module.
	ctx := context.Background()
	open, _ := x.matter("Open Clock Matter", "", nil)
	walled, _ := x.matter("Walled Clock Matter", "", nil)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	if isErr, out := moduleToolOut(t, mcpCall(x.staff, "matter-clock__listNotes", map[string]any{"matter_id": open})); isErr {
		t.Fatalf("listNotes on an open matter: %v", out)
	}
	if c := last(); c.matter != open {
		t.Fatalf("module saw matter %v, want %s", c.matter, open)
	}
	before := count()
	if isErr, out := moduleToolOut(t, mcpCall(x.staff, "matter-clock__listNotes", map[string]any{"matter_id": walled})); !isErr || out["code"] != "not_found" {
		t.Fatalf("walled matter over MCP: %v %v", isErr, out)
	}
	if count() != before {
		t.Fatal("a walled matter's call reached the module")
	}

	// A bearer token needs modules:read, as the context-token route does.
	reader := newClient(t, x.srv.URL)
	reader.bearer = str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "module bot", "scopes": []string{"modules:read"}}).json, "secret")
	adminID := str(t, x.admin.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	if isErr, out := moduleToolOut(t, mcpCall(reader, "matter-clock__listNotes", nil)); isErr || out["viewer"] != adminID {
		t.Fatalf("bearer with modules:read: %v %v", isErr, out)
	}
	narrow := newClient(t, x.srv.URL)
	narrow.bearer = str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "matters only", "scopes": []string{"matters:read"}}).json, "secret")
	before = count()
	isErr, out = moduleToolOut(t, mcpCall(narrow, "matter-clock__listNotes", nil))
	if msg, _ := out["message"].(string); !isErr || !strings.Contains(msg, "modules:read") {
		t.Fatalf("bearer without modules:read: %v %v", isErr, out)
	}
	if count() != before {
		t.Fatal("a token without modules:read reached the module")
	}

	// A module that stalls on its openapi.json is left out after modules.tool_list_seconds;
	// the rest of the list still comes back, and the module is read again next time.
	if _, err := x.app.Settings.Set(ctx, "modules.tool_list_seconds", "1", x.adminP()); err != nil {
		t.Fatal(err)
	}
	stall.Store(true)
	x.app.modTools.mu.Lock()
	x.app.modTools.byModule = nil
	x.app.modTools.mu.Unlock()
	start := time.Now()
	list = x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
	if strings.Contains(list.body, "matter-clock__") || !strings.Contains(list.body, `"listMatter"`) {
		t.Fatalf("stalled module: %s", list.body)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("tools/list waited %v on a stalled module", took)
	}
	stall.Store(false)
	stallBody.Store(true)
	list = x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 5, "method": "tools/list"})
	if strings.Contains(list.body, "matter-clock__") || !strings.Contains(list.body, `"listMatter"`) {
		t.Fatalf("module that stalls mid-answer: %s", list.body)
	}
	stallBody.Store(false)
	list = x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 4, "method": "tools/list"})
	if !strings.Contains(list.body, "matter-clock__listNotes") {
		t.Fatal("the module's tools didn't come back once it answered")
	}

	// A disabled module's tools are gone.
	if _, problem := x.tabForm(x.admin, "disable", url.Values{"module_id": {"matter-clock"}}, nil); problem != "" {
		t.Fatalf("disable: %s", problem)
	}
	list = x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	if strings.Contains(list.body, "matter-clock__") {
		t.Fatal("a disabled module's tools are still listed")
	}
	if r := mcpCall(x.staff, "matter-clock__listNotes", nil); !strings.Contains(r.body, "unknown tool") {
		t.Fatalf("disabled module tool: %s", r.body)
	}
}

// moduleToolOut is a tools/call result: isError and structuredContent.
func moduleToolOut(t *testing.T, call resp) (bool, map[string]any) {
	t.Helper()
	result, ok := call.json["result"].(map[string]any)
	if call.code != http.StatusOK || !ok {
		t.Fatalf("tools/call answered %d %s", call.code, call.body)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	return result["isError"] == true, structured
}
