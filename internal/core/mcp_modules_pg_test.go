package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
	"github.com/CharitonMedia/togavsu/internal/testkit"
)

// moduleToolsSpec is a module's /api/openapi.json: two context-token routes, a form
// route, a route whose path value is a number and that needs an idempotency key, a
// file-upload-only route, a route whose query value is plain text by media type, a
// webhook and a device route.
const moduleToolsSpec = `{
  "openapi": "3.1.0",
  "servers": [{"url": "/m/matter-clock"}],
  "security": [{"contextToken": []}],
  "components": {"securitySchemes": {
    "contextToken": {"type": "apiKey", "in": "header", "name": "X-Togavsu-Context-Token"},
    "signature": {"type": "apiKey", "in": "header", "name": "X-Togavsu-Signature"},
    "deviceGrant": {"type": "apiKey", "in": "header", "name": "X-Togavsu-Device-Grant"}},
    "responses": {"Receipt": {"description": "The pinned note's receipt", "content": {"application/pdf": {}, "application/json": {"schema": {"type": "object"}}}}},
    "parameters": {"Limit": {"name": "limit", "in": "query", "description": "Most notes to return", "schema": {"type": "integer"}},
      "NoteNumber": {"name": "id", "in": "path", "required": true, "description": "The note's number", "schema": {"type": "integer"}}},
    "schemas": {
      "Note": {"type": "object", "required": ["text"], "properties": {"text": {"type": "string"}, "tags": {"type": "array", "items": {"$ref": "#/components/schemas/Tag"}}}},
      "Tag": {"type": "string"},
      "Unused": {"type": "string"}}},
  "paths": {
    "/api/openapi.json": {"get": {"operationId": "getOpenAPI", "security": []}},
    "/api/notes": {
      "get": {"operationId": "listNotes", "summary": "List the viewer's notes",
        "parameters": [{"$ref": "#/components/parameters/Limit"}, {"name": "folder", "in": "query", "required": true, "schema": {"type": "string"}},
          {"name": "tag", "in": "query", "schema": {"type": "array", "items": {"$ref": "#/components/schemas/Tag"}}},
          {"name": "ids", "in": "query", "explode": false, "schema": {"type": "array", "items": {"type": "string"}}},
          {"name": "filter", "in": "query", "style": "deepObject", "schema": {"type": "object"}},
          {"name": "where", "in": "query", "schema": {"type": "object"}},
          {"name": "match", "in": "query", "description": "Notes that match", "content": {"application/json": {"schema": {"type": "object", "properties": {"color": {"type": "string"}}}}}}]},
      "post": {"operationId": "createNote", "summary": "Add a note",
        "parameters": [{"name": "Idempotency-Key", "in": "header", "schema": {"type": "string"}}],
        "requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Note"}}}}}},
    "/api/notes/{id}/pin": {"post": {"operationId": "pinNote", "summary": "Pin a note",
      "parameters": [{"name": "id", "in": "path", "required": true}],
      "requestBody": {"content": {"application/x-www-form-urlencoded": {"schema": {"type": "object"}}}},
      "responses": {"200": {"$ref": "#/components/responses/Receipt"}, "404": {"content": {"text/plain": {}}}}}},
    "/api/notes/{id}/file": {"parameters": [{"$ref": "#/components/parameters/NoteNumber"}],
      "put": {"operationId": "fileNote", "summary": "File a note",
        "parameters": [{"name": "Idempotency-Key", "in": "header", "required": true, "schema": {"type": "string"}}]}},
    "/api/notes/count": {"get": {"operationId": "countNotes",
      "parameters": [{"name": "since", "in": "query", "required": true, "content": {"application/json": {"schema": {"type": ["object", "null"]}}}}]}},
    "/api/notes/search": {"get": {"operationId": "searchNotes",
      "parameters": [{"name": "q", "in": "query", "content": {"text/plain": {"schema": {"type": "string"}}}}]}},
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
		method, path, query, ctype, body, viewer, idem string
		matter                                         any
		accept                                         string
	}
	var mu sync.Mutex
	var calls []seen
	var stall, stallBody, stallCall, stallCallBody, dropCall, hugeCall, skipVerify atomic.Bool
	// signIn holds any viewer sign-in a request to the module carried besides the
	// context token the core issued for a call.
	var signIn atomic.Value
	signIn.Store("")
	noteSignIn := func(r *http.Request, discovery bool) {
		for _, h := range []string{modules.FrameSessionCSRFHeader, "Cookie", "Authorization", "X-Csrf-Token"} {
			if v := r.Header.Get(h); v != "" {
				signIn.Store(r.URL.Path + " carried " + h)
			}
		}
		if discovery && r.Header.Get(modules.ContextHeader) != "" {
			signIn.Store(r.URL.Path + " carried a viewer context token")
		}
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/openapi.json" {
			noteSignIn(r, true)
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
		if hugeCall.Load() {
			// The module took the request and answers with more than /mcp returns.
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"text":"`+strings.Repeat("x", moduleToolLimit)+`"}`)
			return
		}
		if dropCall.Load() {
			// The module took the request, maybe did the work, and hung up before
			// any answer.
			_, _ = io.Copy(io.Discard, r.Body)
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
			return
		}
		if stallCall.Load() || stallCallBody.Load() {
			// Read the body first: the server sees the core hang up only after that.
			_, _ = io.Copy(io.Discard, r.Body)
			if stallCallBody.Load() {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, `{"viewer":`)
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
		noteSignIn(r, false)
		if skipVerify.Load() {
			// The rate test below counts the bot's requests alone; the module's
			// checks with its token would count against that token's own limit.
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"viewer":"unchecked"}`)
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
		calls = append(calls, seen{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Content-Type"), string(body), viewer, r.Header.Get("Idempotency-Key"), who["matter_id"], r.Header.Get("Accept")})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"viewer": viewer, "path": r.URL.Path, "big": json.Number("12345678901234567890")})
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
	inbox := map[string]any{"query": map[string]any{"folder": "inbox"}}

	list := x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	for _, want := range []string{"matter-clock__listNotes", "matter-clock__createNote", "matter-clock__pinNote"} {
		if !strings.Contains(list.body, `"name":"`+want+`"`) {
			t.Fatalf("tools/list lacks %s", want)
		}
	}
	for _, not := range []string{"getOpenAPI", "importNotes", "searchNotes", "receiveEvent", "addinPing"} {
		if strings.Contains(list.body, "matter-clock__"+not) {
			t.Fatalf("tools/list lists %s, which takes no context token, only a file upload, or a query value as plain text", not)
		}
	}
	if !strings.Contains(list.body, `"name":"`+toolName(t, "GET", "/api/v1/matters")+`"`) {
		t.Fatal("tools/list dropped the core tools")
	}

	// The listing carries what the module's document says a call needs: query
	// parameters, the body's shape with its shared schemas, a required path, and an
	// idempotency key where the operation takes one.
	schemas := map[string]map[string]any{}
	for _, tool := range list.json["result"].(map[string]any)["tools"].([]any) {
		tool := tool.(map[string]any)
		schemas[tool["name"].(string)] = tool["inputSchema"].(map[string]any)
	}
	props := func(name string) map[string]any { return schemas[name]["properties"].(map[string]any) }
	listQuery := props("matter-clock__listNotes")["query"].(map[string]any)
	if q := listQuery["properties"].(map[string]any); q["limit"].(map[string]any)["type"] != "integer" || q["limit"].(map[string]any)["description"] != "Most notes to return" || q["folder"] == nil {
		t.Fatalf("listNotes query schema: %v", listQuery)
	}
	if req, _ := json.Marshal(listQuery["required"]); string(req) != `["folder"]` {
		t.Fatalf("listNotes required query: %s", req)
	}
	if req, _ := json.Marshal(schemas["matter-clock__listNotes"]["required"]); string(req) != `["query","tool_revision"]` {
		t.Fatalf("listNotes required arguments: %s", req)
	}
	body := props("matter-clock__createNote")["body"].(map[string]any)
	defs, _ := schemas["matter-clock__createNote"]["$defs"].(map[string]any)
	if body["$ref"] != "#/$defs/Note" || body["$defs"] != nil || defs["Note"] == nil || defs["Tag"] == nil || defs["Unused"] != nil {
		t.Fatalf("createNote input schema: %v", schemas["matter-clock__createNote"])
	}
	// Every reference resolves from the root of its inputSchema, where clients look.
	for name, schema := range schemas {
		if !strings.HasPrefix(name, "matter-clock__") {
			continue
		}
		rootDefs, _ := schema["$defs"].(map[string]any)
		var walk func(v any)
		walk = func(v any) {
			switch x := v.(type) {
			case map[string]any:
				for k, val := range x {
					if ref, ok := val.(string); k == "$ref" && ok {
						def, found := strings.CutPrefix(ref, "#/$defs/")
						if !found || rootDefs[def] == nil {
							t.Fatalf("%s: %s doesn't resolve from the input schema's root", name, ref)
						}
					}
					walk(val)
				}
			case []any:
				for _, val := range x {
					walk(val)
				}
			}
		}
		walk(schema)
	}
	if tag := props("matter-clock__listNotes")["query"].(map[string]any)["properties"].(map[string]any)["tag"].(map[string]any); tag["items"].(map[string]any)["$ref"] != "#/$defs/Tag" {
		t.Fatalf("listNotes tag schema: %v", tag)
	}
	if raw, _ := json.Marshal(defs["Note"]); !strings.Contains(string(raw), `"#/$defs/Tag"`) {
		t.Fatalf("createNote nested schema: %s", raw)
	}
	if props("matter-clock__createNote")["idempotency_key"] == nil || props("matter-clock__listNotes")["idempotency_key"] != nil {
		t.Fatal("idempotency_key should be offered only where the operation takes one")
	}
	if req, _ := json.Marshal(schemas["matter-clock__createNote"]["required"]); string(req) != `["body","tool_revision"]` {
		t.Fatalf("createNote required arguments: %s", req)
	}
	if r := modCall(x.app, x.staff, "matter-clock__listNotes", map[string]any{"query": map[string]any{"limit": 5}}); !strings.Contains(r.body, "missing query argument folder") {
		t.Fatalf("listNotes without its required folder: %s", r.body)
	}
	if r := modCall(x.app, x.staff, "matter-clock__createNote", nil); !strings.Contains(r.body, "missing body") {
		t.Fatalf("createNote without its required body: %s", r.body)
	}
	// A call sends back the tool_revision its list gave, so it is bound to the tool
	// as listed.
	rev, _ := props("matter-clock__createNote")["tool_revision"].(map[string]any)
	if rev["const"] == nil || rev["const"] != toolRevision(x.app, "matter-clock__createNote") {
		t.Fatalf("createNote tool_revision: %v", rev)
	}
	if r := mcpCall(x.staff, "matter-clock__createNote", map[string]any{"body": map[string]any{"text": "x"}}); !strings.Contains(r.body, "missing tool_revision") {
		t.Fatalf("createNote without tool_revision: %s", r.body)
	}
	if isErr, out := moduleToolOut(t, mcpCall(x.staff, "matter-clock__createNote", map[string]any{"tool_revision": "0", "body": map[string]any{"text": "x"}})); !isErr || out["code"] != "module_updated" {
		t.Fatalf("createNote with another tool_revision: %v", out)
	}
	if req, _ := json.Marshal(schemas["matter-clock__pinNote"]["required"]); string(req) != `["path","tool_revision"]` {
		t.Fatalf("pinNote required arguments: %s", req)
	}

	// A read runs as the viewer.
	isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__listNotes", map[string]any{"query": map[string]any{"folder": "inbox", "limit": 5}}))
	if isErr || out["viewer"] != x.staffID {
		t.Fatalf("listNotes: %v %v", isErr, out)
	}
	if c := last(); c.method != "GET" || c.path != "/api/notes" || c.query != "folder=inbox&limit=5" {
		t.Fatalf("listNotes reached the module as %+v", c)
	}
	// Arrays and objects go the way the document's style and explode say.
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__listNotes", map[string]any{"query": map[string]any{
		"folder": "inbox", "tag": []any{"court", "billing"}, "ids": []any{"a", "b"}, "filter": map[string]any{"color": "red", "size": 2}}})); isErr {
		t.Fatalf("listNotes with arrays: %v", out)
	}
	if c := last(); c.query != "filter%5Bcolor%5D=red&filter%5Bsize%5D=2&folder=inbox&ids=a,b&tag=court&tag=billing" {
		t.Fatalf("listNotes arrays reached the module as %q", c.query)
	}
	// A number too big for a float64 reaches the module, and comes back, digit for digit.
	r := x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 9, "method": "tools/call",
		"params": map[string]any{"name": "matter-clock__listNotes", "arguments": json.RawMessage(`{"tool_revision":"` + toolRevision(x.app, "matter-clock__listNotes") + `","query":{"folder":"inbox","limit":9007199254740993,"filter":{"id":9007199254740995}}}`)}})
	if c := last(); c.query != "filter=id%2C9007199254740995&folder=inbox&limit=9007199254740993" && c.query != "filter%5Bid%5D=9007199254740995&folder=inbox&limit=9007199254740993" {
		t.Fatalf("big numbers reached the module as %q", c.query)
	}
	if !strings.Contains(r.body, `"big":12345678901234567890`) {
		t.Fatalf("a big number in the module's answer changed: %s", r.body)
	}
	// A number past a float64's range isn't refused before the module's decoder reads it.
	x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 10, "method": "tools/call",
		"params": map[string]any{"name": "matter-clock__listNotes", "arguments": json.RawMessage(`{"tool_revision":"` + toolRevision(x.app, "matter-clock__listNotes") + `","query":{"folder":"inbox","limit":1e400}}`)}})
	if c := last(); c.query != "folder=inbox&limit=1e400" {
		t.Fatalf("1e400 reached the module as %q", c.query)
	}
	// An item that holds its style's separator can't be told from two items, so the
	// call is refused before the module.
	sepCalls := count()
	if bad := modCall(x.app, x.staff, "matter-clock__listNotes", map[string]any{"query": map[string]any{"folder": "inbox", "ids": []any{"a,b", "c"}}}); bad.json["error"] == nil || count() != sepCalls {
		t.Fatalf("an ids item holding a comma: %s, module calls %d to %d", bad.body, sepCalls, count())
	}
	// Two arguments that would send the same key (an exploded object's field and a
	// parameter of that name) are refused before the module, which would read them
	// as one value. One argument's repeated items still go.
	clashCalls := count()
	if bad := modCall(x.app, x.staff, "matter-clock__listNotes", map[string]any{"query": map[string]any{"folder": "inbox", "where": map[string]any{"folder": "archive"}}}); bad.json["error"] == nil || !strings.Contains(bad.body, `folder and where would both send`) || count() != clashCalls {
		t.Fatalf("where.folder beside folder: %s, module calls %d to %d", bad.body, clashCalls, count())
	}
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__listNotes", map[string]any{"query": map[string]any{"folder": "inbox", "where": map[string]any{"color": "red"}}})); isErr {
		t.Fatalf("where.color: %v", out)
	}
	if c := last(); c.query != "color=red&folder=inbox" || c.accept != "application/json" {
		t.Fatalf("where.color reached the module as %q with Accept %q", c.query, c.accept)
	}
	// A query value the document declares as JSON content is listed with its schema
	// and goes as one value holding the object's JSON, numbers as written.
	if match := listQuery["properties"].(map[string]any)["match"].(map[string]any); match["type"] != "object" || match["description"] != "Notes that match" {
		t.Fatalf("listNotes match schema: %v", match)
	}
	x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 12, "method": "tools/call",
		"params": map[string]any{"name": "matter-clock__listNotes", "arguments": json.RawMessage(`{"tool_revision":"` + toolRevision(x.app, "matter-clock__listNotes") + `","query":{"folder":"inbox","match":{"color":"red & blue","size":9007199254740993}}}`)}})
	if c, want := last(), strings.ReplaceAll((url.Values{"folder": {"inbox"}, "match": {`{"color":"red & blue","size":9007199254740993}`}}).Encode(), "+", "%20"); c.query != want {
		t.Fatalf("match reached the module as %q, want %q", c.query, want)
	}
	// A required JSON content value may be null, which goes as JSON null; leaving
	// it out is refused before the module.
	x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 13, "method": "tools/call",
		"params": map[string]any{"name": "matter-clock__countNotes", "arguments": json.RawMessage(`{"tool_revision":"` + toolRevision(x.app, "matter-clock__countNotes") + `","query":{"since":null}}`)}})
	if c := last(); c.path != "/api/notes/count" || c.query != "since=null" {
		t.Fatalf("a null since reached the module as %s?%s", c.path, c.query)
	}
	countCalls := count()
	if bad := modCall(x.app, x.staff, "matter-clock__countNotes", map[string]any{"query": map[string]any{}}); bad.json["error"] == nil || !strings.Contains(bad.body, "missing query argument since") || count() != countCalls {
		t.Fatalf("countNotes without since: %s, module calls %d to %d", bad.body, countCalls, count())
	}
	// A call asks for the media types the operation's success responses declare,
	// through a shared response too, so a module that answers with a PDF can.
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__pinNote", map[string]any{"path": map[string]any{"id": "n1"}})); isErr {
		t.Fatalf("pinNote: %v", out)
	}
	if c := last(); c.accept != "application/json, application/pdf" {
		t.Fatalf("pinNote asked for %q", c.accept)
	}
	// A client sees no module tools and can't run one, signed in or not: they reach
	// staff routes.
	cli, _ := enrollUser(t, x.app, x.srv.URL, x.admin, "Module Client", "module.client@example.com", domain.RoleClient)
	if got := cli.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 11, "method": "tools/list"}); strings.Contains(got.body, "matter-clock__") {
		t.Fatalf("a client lists module tools: %s", got.body)
	}
	clientCalls := count()
	if got := mcpCall(cli, "matter-clock__listNotes", withRevision(x.app, "matter-clock__listNotes", inbox)); got.json["error"] == nil || count() != clientCalls {
		t.Fatalf("a client ran a module tool: %s, module calls %d to %d", got.body, clientCalls, count())
	}
	// Many lists at once share the cached schemas without changing them.
	var lists sync.WaitGroup
	for range 8 {
		lists.Go(func() {
			if _, err := json.Marshal(x.app.listModuleTools(context.Background(), nil, nil)); err != nil {
				t.Error(err)
			}
		})
	}
	lists.Wait()

	// A JSON write and a form write reach the module with their bodies.
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__createNote", map[string]any{"body": map[string]any{"text": "call the clerk"}})); isErr {
		t.Fatalf("createNote: %v", out)
	}
	if c := last(); c.method != "POST" || c.ctype != "application/json" || c.body != `{"text":"call the clerk"}` {
		t.Fatalf("createNote reached the module as %+v", c)
	}
	// A JSON body of null is sent as null, not dropped.
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__createNote", map[string]any{"body": nil})); isErr {
		t.Fatalf("createNote with a null body: %v", out)
	}
	if c := last(); c.ctype != "application/json" || c.body != "null" {
		t.Fatalf("a null body reached the module as %+v", c)
	}
	// An idempotency key goes to the module, so a repeated write is done once.
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__createNote", map[string]any{"body": map[string]any{"text": "file it"}, "idempotency_key": "note-7"})); isErr {
		t.Fatalf("createNote with a key: %v", out)
	}
	if c := last(); c.idem != "note-7" {
		t.Fatalf("the module saw Idempotency-Key %q", c.idem)
	}
	if r := modCall(x.app, x.staff, "matter-clock__listNotes", map[string]any{"idempotency_key": "k"}); !strings.Contains(r.body, "idempotency_key is not allowed") {
		t.Fatalf("idempotency_key on an operation that takes none: %s", r.body)
	}
	// The /mcp request's own Idempotency-Key header reaches only an operation that
	// takes a key.
	call := func(name string, args map[string]any) resp {
		return x.staff.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": name, "arguments": withRevision(x.app, name, args)}}, "Idempotency-Key", "header-key")
	}
	if isErr, out := moduleToolOut(t, call("matter-clock__listNotes", map[string]any{"query": map[string]any{"folder": "inbox"}})); isErr {
		t.Fatalf("listNotes with a header key: %v", out)
	}
	if c := last(); c.idem != "" {
		t.Fatalf("listNotes passed the header key %q to the module", c.idem)
	}
	if isErr, out := moduleToolOut(t, call("matter-clock__createNote", map[string]any{"body": map[string]any{"text": "header"}})); isErr {
		t.Fatalf("createNote with a header key: %v", out)
	}
	if c := last(); c.idem != "header-key" {
		t.Fatalf("createNote passed Idempotency-Key %q to the module", c.idem)
	}
	// A path value's schema is listed, here from a path-level parameter by
	// reference, and a number goes into the route as written.
	filePath := props("matter-clock__fileNote")["path"].(map[string]any)
	if id := filePath["properties"].(map[string]any)["id"].(map[string]any); id["type"] != "integer" || id["description"] != "The note's number" {
		t.Fatalf("fileNote path schema: %v", filePath)
	}
	// An operation whose document marks Idempotency-Key required lists
	// idempotency_key as required, and a call with no key, as an argument or a
	// header, is refused before the module.
	if req, _ := json.Marshal(schemas["matter-clock__fileNote"]["required"]); string(req) != `["path","tool_revision","idempotency_key"]` {
		t.Fatalf("fileNote required arguments: %s", req)
	}
	fileCalls := count()
	if bad := modCall(x.app, x.staff, "matter-clock__fileNote", map[string]any{"path": map[string]any{"id": 7}}); bad.json["error"] == nil || !strings.Contains(bad.body, "missing idempotency_key") || count() != fileCalls {
		t.Fatalf("fileNote without a key: %s, module calls %d to %d", bad.body, fileCalls, count())
	}
	// A blank key, as the argument or the header, counts as no key.
	for _, blank := range []string{"", "   ", "\t"} {
		if bad := modCall(x.app, x.staff, "matter-clock__fileNote", map[string]any{"path": map[string]any{"id": 7}, "idempotency_key": blank}); bad.json["error"] == nil || !strings.Contains(bad.body, "missing idempotency_key") || count() != fileCalls {
			t.Fatalf("fileNote with key %q: %s, module calls %d to %d", blank, bad.body, fileCalls, count())
		}
		bad := x.staff.do("POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{"name": "matter-clock__fileNote", "arguments": withRevision(x.app, "matter-clock__fileNote", map[string]any{"path": map[string]any{"id": 7}})}}, "Idempotency-Key", blank)
		if bad.json["error"] == nil || !strings.Contains(bad.body, "missing idempotency_key") || count() != fileCalls {
			t.Fatalf("fileNote with header key %q: %s, module calls %d to %d", blank, bad.body, fileCalls, count())
		}
	}
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__fileNote", map[string]any{"path": map[string]any{"id": 7}, "idempotency_key": "file-7"})); isErr {
		t.Fatalf("fileNote with a key: %v", out)
	}
	if c := last(); c.method != "PUT" || c.path != "/api/notes/7/file" || c.idem != "file-7" {
		t.Fatalf("fileNote with a key reached the module as %+v", c)
	}
	if isErr, out := moduleToolOut(t, call("matter-clock__fileNote", map[string]any{"path": map[string]any{"id": 8}})); isErr {
		t.Fatalf("fileNote with a header key: %v", out)
	}
	if c := last(); c.path != "/api/notes/8/file" || c.idem != "header-key" {
		t.Fatalf("fileNote with a header key reached the module as %+v", c)
	}
	if bad := modCall(x.app, x.staff, "matter-clock__fileNote", map[string]any{"path": map[string]any{"id": []any{7}}, "idempotency_key": "file-9"}); bad.json["error"] == nil || count() != fileCalls+len("ab") {
		t.Fatalf("fileNote with an array path value: %s", bad.body)
	}
	// With the firm's call limit on, a module that doesn't answer in time, or stops
	// partway, gives the bot an answer that says the work may or may not be done.
	ctx := context.Background()
	for key, value := range map[string]string{"modules.tool_call_limit": "true", "modules.tool_call_seconds": "1"} {
		if _, err := x.app.Settings.Set(ctx, key, value, x.adminP()); err != nil {
			t.Fatal(err)
		}
	}
	for _, flag := range []*atomic.Bool{&stallCall, &stallCallBody} {
		flag.Store(true)
		start := time.Now()
		isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__createNote", map[string]any{"body": map[string]any{"text": "slow"}}))
		flag.Store(false)
		if !isErr || out["code"] != "module_answer_cut_off" || out["outcome"] != "unknown" {
			t.Fatalf("a call past the firm's limit: %v %v", isErr, out)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Fatalf("a call past a one-second limit took %v", took)
		}
	}
	// A module that hangs up after taking the request, before any answer, may have
	// done the work too.
	dropCall.Store(true)
	isErr, out = moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__createNote", map[string]any{"body": map[string]any{"text": "dropped"}}))
	dropCall.Store(false)
	if !isErr || out["code"] != "module_answer_cut_off" || out["outcome"] != "unknown" {
		t.Fatalf("a module that hangs up before answering: %v %v", isErr, out)
	}
	if _, err := x.app.Settings.Set(ctx, "modules.tool_call_limit", "false", x.adminP()); err != nil {
		t.Fatal(err)
	}
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__listNotes", inbox)); isErr {
		t.Fatalf("listNotes after the limit: %v", out)
	}
	// A write whose answer is too big may still have done its work; a read's may not.
	hugeCall.Store(true)
	isErr, out = moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__createNote", map[string]any{"body": map[string]any{"text": "huge"}}))
	if !isErr || out["code"] != "response_too_large" || out["outcome"] != "unknown" {
		t.Fatalf("a write with an oversized answer: %v %v", isErr, out)
	}
	isErr, out = moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__listNotes", inbox))
	hugeCall.Store(false)
	if !isErr || out["code"] != "response_too_large" || out["outcome"] != nil {
		t.Fatalf("a read with an oversized answer: %v %v", isErr, out)
	}
	// A path argument that would change the route stops before the module.
	before := count()
	for _, bad := range []string{"a/b", "a%2Fb", "..", `a\b`} {
		if r := modCall(x.app, x.staff, "matter-clock__pinNote", map[string]any{"path": map[string]any{"id": bad}}); bad != "a%2Fb" && !strings.Contains(r.body, "can't hold a slash") {
			t.Fatalf("path argument %q: %s", bad, r.body)
		}
	}
	if c := last(); count() != before+1 || c.path != "/api/notes/a%2Fb/pin" {
		t.Fatalf("path arguments reached the module as %+v (%d calls)", c, count()-before)
	}
	pin := x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 10, "method": "tools/call",
		"params": map[string]any{"name": "matter-clock__pinNote", "arguments": json.RawMessage(`{"tool_revision":"` + toolRevision(x.app, "matter-clock__pinNote") + `","path":{"id":"n 1"},"body":{"pinned":true,"rank":9007199254740993}}`)}})
	if isErr, out := moduleToolOut(t, pin); isErr {
		t.Fatalf("pinNote: %v", out)
	}
	if c := last(); c.path != "/api/notes/n 1/pin" || c.ctype != "application/x-www-form-urlencoded" || c.body != "pinned=true&rank=9007199254740993" {
		t.Fatalf("pinNote reached the module as %+v", c)
	}

	// A matter the viewer can see goes on the token; a walled matter stops the call
	// before the module.
	open, _ := x.matter("Open Clock Matter", "", nil)
	walled, _ := x.matter("Walled Clock Matter", "", nil)
	if err := x.app.Practice.SetWall(ctx, x.adminP(), domain.ID(walled), []domain.ID{domain.ID(x.attyID)}); err != nil {
		t.Fatal(err)
	}
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__listNotes", map[string]any{"matter_id": open, "query": map[string]any{"folder": "inbox"}})); isErr {
		t.Fatalf("listNotes on an open matter: %v", out)
	}
	if c := last(); c.matter != open {
		t.Fatalf("module saw matter %v, want %s", c.matter, open)
	}
	before = count()
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__listNotes", map[string]any{"matter_id": walled, "query": map[string]any{"folder": "inbox"}})); !isErr || out["code"] != "not_found" {
		t.Fatalf("walled matter over MCP: %v %v", isErr, out)
	}
	if count() != before {
		t.Fatal("a walled matter's call reached the module")
	}

	// A bearer token needs modules:read, as the context-token route does.
	reader := newClient(t, x.srv.URL)
	reader.bearer = str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "module bot", "scopes": []string{"modules:read"}}).json, "secret")
	adminID := str(t, x.admin.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	if isErr, out := moduleToolOut(t, modCall(x.app, reader, "matter-clock__listNotes", map[string]any{"query": map[string]any{"folder": "inbox"}})); isErr || out["viewer"] != adminID {
		t.Fatalf("bearer with modules:read: %v %v", isErr, out)
	}
	narrow := newClient(t, x.srv.URL)
	narrow.bearer = str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "matters only", "scopes": []string{"matters:read"}}).json, "secret")
	// A caller who can't run module tools can't tell an installed module's tool
	// from a made-up name.
	before = count()
	known := modCall(x.app, narrow, "matter-clock__listNotes", map[string]any{"query": map[string]any{"folder": "inbox"}})
	unknown := modCall(x.app, narrow, "matter-clock__noSuchTool", map[string]any{"query": map[string]any{"folder": "inbox"}})
	if !strings.Contains(known.body, `"unknown tool"`) || known.body != unknown.body {
		t.Fatalf("bearer without modules:read: %s / %s", known.body, unknown.body)
	}
	if count() != before {
		t.Fatal("a token without modules:read reached the module")
	}
	// Only a caller who can run module tools sees them: a token without modules:read
	// and a module's own token list none, so neither learns what else is installed.
	listOf := func(c *client) string {
		return c.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}).body
	}
	if !strings.Contains(listOf(reader), "matter-clock__listNotes") {
		t.Fatal("a token with modules:read doesn't see the module's tools")
	}
	if strings.Contains(listOf(narrow), "matter-clock__") {
		t.Fatal("a token without modules:read sees the module's tools")
	}
	moduleBot := newClient(t, x.srv.URL)
	moduleBot.bearer = x.rt.Last("matter-clock").Secrets["togavsu_api_token"]
	if strings.Contains(listOf(moduleBot), "matter-clock__") {
		t.Fatal("a module's own token sees module tools")
	}
	if r := modCall(x.app, moduleBot, "matter-clock__listNotes", inbox); !strings.Contains(r.body, `"unknown tool"`) {
		t.Fatalf("a module's own token called a module tool: %s", r.body)
	}

	// Neither the read of a module's document nor a call carries the signed-in
	// viewer's session, its frame CSRF token or a bearer token to the module.
	x.app.modTools.mu.Lock()
	x.app.modTools.byModule = nil
	x.app.modTools.mu.Unlock()
	x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"})
	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__listNotes", inbox)); isErr {
		t.Fatalf("staff call: %v", out)
	}
	if isErr, out := moduleToolOut(t, modCall(x.app, reader, "matter-clock__listNotes", inbox)); isErr {
		t.Fatalf("token call: %v", out)
	}
	if got := signIn.Load().(string); got != "" {
		t.Fatalf("a module request %s", got)
	}

	// A module call counts once against api_rate_per_minute, like any other request.
	skipVerify.Store(true)
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/security.api_rate_per_minute", map[string]any{"value": 2})
	thrifty := newClient(t, x.srv.URL)
	thrifty.bearer = str(t, x.admin.must(http.StatusCreated, "POST", "/api/v1/api-tokens", map[string]any{"name": "rate bot", "scopes": []string{"modules:read"}}).json, "secret")
	if isErr, out := moduleToolOut(t, modCall(x.app, thrifty, "matter-clock__listNotes", inbox)); isErr {
		t.Fatalf("first module call under a limit of two a minute: %v", out)
	}
	if isErr, out := moduleToolOut(t, modCall(x.app, thrifty, "matter-clock__listNotes", inbox)); isErr {
		t.Fatalf("second module call under a limit of two a minute: %v", out)
	}
	x.admin.must(http.StatusOK, "PATCH", "/api/v1/settings/security.api_rate_per_minute", map[string]any{"value": 600})
	skipVerify.Store(false)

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
	// A call that has to read the stalled module's document gives up the same way.
	start = time.Now()
	if r := modCall(x.app, x.staff, "matter-clock__listNotes", nil); !strings.Contains(r.body, "unknown tool") {
		t.Fatalf("call on a stalled module: %s", r.body)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("tools/call waited %v on a stalled module", took)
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
	if r := modCall(x.app, x.staff, "matter-clock__listNotes", nil); !strings.Contains(r.body, "unknown tool") {
		t.Fatalf("disabled module tool: %s", r.body)
	}
}

// moduleToolOut is a tools/call result: isError and structuredContent.
// toolRevision is the tool_revision tools/list gives the named module tool.
func toolRevision(a *App, name string) string {
	tool, _, ok := a.findModuleTool(context.Background(), name)
	if !ok {
		return ""
	}
	return tool.Revision
}

// withRevision adds the tool's tool_revision to args when they have none.
func withRevision(a *App, name string, args map[string]any) map[string]any {
	if _, has := args["tool_revision"]; has {
		return args
	}
	rev := toolRevision(a, name)
	if rev == "" {
		return args
	}
	with := map[string]any{"tool_revision": rev}
	for k, v := range args {
		with[k] = v
	}
	return with
}

// modCall is mcpCall for a module tool, sent with the tool_revision of its list.
func modCall(a *App, c *client, name string, args map[string]any) resp {
	return mcpCall(c, name, withRevision(a, name, args))
}

func moduleToolOut(t *testing.T, call resp) (bool, map[string]any) {
	t.Helper()
	result, ok := call.json["result"].(map[string]any)
	if call.code != http.StatusOK || !ok {
		t.Fatalf("tools/call answered %d %s", call.code, call.body)
	}
	structured, _ := result["structuredContent"].(map[string]any)
	return result["isError"] == true, structured
}

// A document that isn't OpenAPI is not a module with no tools: it isn't cached, so a
// module that answers with something broken is read again later.
func TestParseModuleToolsTellsBrokenFromEmpty(t *testing.T) {
	for _, raw := range []string{"", "[]", `{"paths":{}}`, `{"openapi":`} {
		if _, ok := parseModuleTools("m", "M", []byte(raw)); ok {
			t.Fatalf("%q parsed as a document", raw)
		}
	}
	if tools, ok := parseModuleTools("m", "M", []byte(`{"openapi":"3.1.0","paths":{}}`)); !ok || len(tools) != 0 {
		t.Fatalf("an empty document: %v %v", tools, ok)
	}
}

// A request body may be a reference into components.requestBodies; a module's shared
// schemas are copied once for all its tools; and a module whose listing would pass
// the document limit lists no tools.
func TestParseModuleToolsReferencesAndLimits(t *testing.T) {
	doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],
	  "components":{"schemas":{"Note":{"type":"object","properties":{"tag":{"$ref":"#/components/schemas/Tag"}}},"Tag":{"type":"string"}},
	    "requestBodies":{"NoteBody":{"required":true,"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Note"}}}}}},
	  "paths":{"/a":{"post":{"operationId":"addNote","requestBody":{"$ref":"#/components/requestBodies/NoteBody"}}},
	    "/b":{"post":{"operationId":"editNote","requestBody":{"$ref":"#/components/requestBodies/NoteBody"}}},
	    "/c":{"post":{"operationId":"missingBody","requestBody":{"$ref":"#/components/requestBodies/Nope"}}}}}`
	tools, ok := parseModuleTools("m", "M", []byte(doc))
	if !ok || len(tools) != 2 {
		t.Fatalf("tools: %+v %v", tools, ok)
	}
	add, edit := tools[0], tools[1]
	if add.Name != "m__addNote" || add.Body != "json" || !add.BodyRequired || add.BodySchema["$ref"] != "#/$defs/Note" {
		t.Fatalf("referenced body: %+v", add)
	}
	if add.Defs["Note"] == nil || add.Defs["Tag"] == nil {
		t.Fatalf("referenced body's shared schemas: %v", add.Defs)
	}
	a, _ := add.Defs["Note"].(map[string]any)
	b, _ := edit.Defs["Note"].(map[string]any)
	a["probe"] = true
	if b["probe"] != true {
		t.Fatal("each tool keeps its own copy of a shared schema")
	}
	delete(a, "probe")

	// One big schema used by many operations: small as a document, too big as a list.
	var paths []string
	for i := 0; i < 200; i++ {
		paths = append(paths, `"/p`+strconv.Itoa(i)+`":{"post":{"operationId":"op`+strconv.Itoa(i)+`","requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Big"}}}}}}`)
	}
	big := `{"openapi":"3.1.0","security":[{"contextToken":[]}],"components":{"schemas":{"Big":{"type":"string","description":"` +
		strings.Repeat("y", 100<<10) + `"}}},"paths":{` + strings.Join(paths, ",") + `}}`
	if len(big) > moduleToolLimit {
		t.Fatal("the test document is over the limit itself")
	}
	if tools, ok := parseModuleTools("m", "M", []byte(big)); !ok || tools != nil {
		t.Fatalf("an oversized listing: %d tools, ok %v", len(tools), ok)
	}
}

// An update saves the new version before the new container is up. A tools/list in
// that window reads the old container's document; once the new container is up, the
// list shows the new version's tools instead of keeping the old ones.
func TestModuleToolsFollowTheDeployedContainer(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	building, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(proceed) }) })
	x.rt.Serve("matter-clock", func(m testkit.Module) http.Handler {
		spec := moduleToolsSpec
		if m.Deployment.Version == "1.0.1" {
			close(building)
			<-proceed
			spec = strings.Replace(spec, `"pinNote"`, `"pinNoteAgain"`, 1)
			// createNote keeps its name but takes a different body.
			spec = strings.Replace(spec, `"required": ["text"]`, `"required": ["text", "tags"]`, 1)
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, spec)
		})
	})
	x.installSample()
	list := func() string {
		return x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}).body
	}
	if !strings.Contains(list(), `"matter-clock__pinNote"`) {
		t.Fatal("the installed module's tools are not listed")
	}
	listed := toolRevision(x.app, "matter-clock__createNote")
	unchanged := toolRevision(x.app, "matter-clock__listNotes")
	newer := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = bytes.Replace(f[modules.ManifestFile], []byte(`version: "1.0.0"`), []byte(`version: "1.0.1"`), 1)
	})
	done := make(chan string, 1)
	go func() {
		_, problem := x.tabForm(x.admin, "update", url.Values{"module_id": {"matter-clock"}}, newer)
		done <- problem
	}()
	select {
	case <-building:
	case problem := <-done:
		t.Fatalf("the update ended before its container was deployed: %s", problem)
	case <-time.After(time.Minute):
		t.Fatal("the update never deployed its container")
	}
	if in, err := x.app.Modules.Installed(context.Background(), "matter-clock"); err != nil || in.Version != "1.0.1" {
		t.Fatalf("while the new container comes up the stored version is %v %v", in, err)
	}
	if body := list(); !strings.Contains(body, `"matter-clock__pinNote"`) {
		t.Fatalf("the old container's tools during the update: %s", body)
	}
	once.Do(func() { close(proceed) })
	if problem := <-done; problem != "" {
		t.Fatalf("update: %s", problem)
	}
	body := list()
	if !strings.Contains(body, `"matter-clock__pinNoteAgain"`) || strings.Contains(body, `"matter-clock__pinNote"`) {
		t.Fatalf("after the update the list kept the old container's tools: %s", body)
	}
	// A write made from the list read before the update is refused, though the
	// update kept its name; one made from the new list runs.
	write := map[string]any{"tool_revision": listed, "body": map[string]any{"text": "from the old list"}}
	if isErr, out := moduleToolOut(t, mcpCall(x.staff, "matter-clock__createNote", write)); !isErr || out["code"] != "module_updated" {
		t.Fatalf("a write from the list before the update: %v", out)
	}
	fresh := toolRevision(x.app, "matter-clock__createNote")
	if fresh == listed || !strings.Contains(body, fresh) {
		t.Fatalf("createNote's tool_revision after the update: %q, before %q", fresh, listed)
	}
	write["tool_revision"] = fresh
	if isErr, out := moduleToolOut(t, mcpCall(x.staff, "matter-clock__createNote", write)); isErr {
		t.Fatalf("a write from the new list: %v", out)
	}
	// A tool the update didn't change keeps its tool_revision, so a call made from
	// the list read before the update goes to the new container.
	if now := toolRevision(x.app, "matter-clock__listNotes"); now != unchanged {
		t.Fatalf("listNotes' tool_revision changed with an update that kept it: %q, before %q", now, unchanged)
	}
	read := map[string]any{"tool_revision": unchanged, "query": map[string]any{"folder": "inbox"}}
	if isErr, out := moduleToolOut(t, mcpCall(x.staff, "matter-clock__listNotes", read)); isErr || out["openapi"] != "3.1.0" {
		t.Fatalf("a read from the list before the update, of a tool it kept: %v", out)
	}
}

// A reference inside a shared schema keeps its pointer, and a tool's revision
// changes with its route or input, not with its summary.
func TestModuleToolNestedReferencesAndRevisions(t *testing.T) {
	doc := func(summary, path, bodyRef string) []byte {
		return []byte(`{"openapi":"3.1.0","security":[{"contextToken":[]}],
		  "components":{"schemas":{"Note":{"type":"object","properties":{"tag":{"$ref":"#/components/schemas/Tag"}}},"Tag":{"type":"string"}}},
		  "paths":{"` + path + `":{"post":{"operationId":"addTag","summary":"` + summary + `",
		    "requestBody":{"content":{"application/json":{"schema":{"$ref":"` + bodyRef + `"}}}}}}}}`)
	}
	tools, ok := parseModuleTools("m", "M", doc("Add a tag", "/a", "#/components/schemas/Note/properties/tag"))
	if !ok || len(tools) != 1 {
		t.Fatalf("tools: %+v %v", tools, ok)
	}
	tool := tools[0]
	if tool.BodySchema["$ref"] != "#/$defs/Note/properties/tag" || tool.Defs["Note"] == nil || tool.Defs["Tag"] == nil {
		t.Fatalf("nested reference: %v, defs %v", tool.BodySchema, tool.Defs)
	}
	revision := func(summary, path, bodyRef string) string {
		t.Helper()
		tools, ok := parseModuleTools("m", "M", doc(summary, path, bodyRef))
		if !ok || len(tools) != 1 || tools[0].Revision == "" {
			t.Fatalf("tools: %+v %v", tools, ok)
		}
		return tools[0].Revision
	}
	if revision("Tag a note", "/a", "#/components/schemas/Note/properties/tag") != tool.Revision {
		t.Fatal("a new summary changed the revision")
	}
	if revision("Add a tag", "/b", "#/components/schemas/Note/properties/tag") == tool.Revision {
		t.Fatal("a new route kept the revision")
	}
	if revision("Add a tag", "/a", "#/components/schemas/Note") == tool.Revision {
		t.Fatal("a new body kept the revision")
	}
}

// Two operation IDs that come out as the same tool name list neither, so a name
// never calls whichever route happened to be read first.
func TestParseModuleToolsDropsClashingNames(t *testing.T) {
	doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{
	  "/a":{"get":{"operationId":"get note"}},
	  "/b":{"get":{"operationId":"get_note"}},
	  "/c":{"get":{"operationId":"get.note"}},
	  "/d":{"get":{"operationId":"listNotes"}}}}`
	for range [8]struct{}{} {
		tools, ok := parseModuleTools("m", "M", []byte(doc))
		if !ok || len(tools) != len("x") || tools[0].Name != "m__listNotes" {
			t.Fatalf("clashing names: %+v %v", tools, ok)
		}
	}
}

// The context token may be declared under any name, and the name contextToken
// counts only when it is declared as the context token or not declared at all.
func TestParseModuleToolsReadsDeclaredContextScheme(t *testing.T) {
	doc := `{"openapi":"3.1.0",
	  "components":{"securitySchemes":{
	    "viewer":{"type":"apiKey","in":"header","name":"x-togavsu-context-token"},
	    "contextToken":{"type":"apiKey","in":"header","name":"X-Other-Token"}}},
	  "paths":{
	    "/a":{"get":{"operationId":"byViewer","security":[{"viewer":[]}]}},
	    "/b":{"get":{"operationId":"byOtherHeader","security":[{"contextToken":[]}]}},
	    "/c":{"get":{"operationId":"undeclared","security":[{"session":[]}]}}}}`
	tools, ok := parseModuleTools("m", "M", []byte(doc))
	if !ok || len(tools) != len("x") || tools[0].Name != "m__byViewer" {
		t.Fatalf("declared schemes: %+v %v", tools, ok)
	}
	plain := `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{"/a":{"get":{"operationId":"plain"}}}}`
	if tools, ok := parseModuleTools("m", "M", []byte(plain)); !ok || len(tools) != len("x") {
		t.Fatalf("an undeclared contextToken: %+v %v", tools, ok)
	}
}

// A module's redirect is never a success: a write that lands on a sign-in page may
// not have run, so the tool says where it was sent and that the outcome is unknown.
// Other replies keep their HTTP status.
func TestModuleResultKeepsStatusAndRedirects(t *testing.T) {
	h := http.Header{"Location": {"/m/matter-clock/login"}}
	post := moduleResult(http.MethodPost, http.StatusFound, h, []byte("<html>"))
	sc, _ := post["structuredContent"].(map[string]any)
	if post["isError"] != true || sc["code"] != "module_redirect" || sc["location"] != "/m/matter-clock/login" ||
		sc["status"] != http.StatusFound || sc["outcome"] != "unknown" {
		t.Fatalf("a redirected write: %v", post)
	}
	get := moduleResult(http.MethodGet, http.StatusSeeOther, h, nil)
	sc, _ = get["structuredContent"].(map[string]any)
	if get["isError"] != true || sc["code"] != "module_redirect" || sc["outcome"] != nil {
		t.Fatalf("a redirected read: %v", get)
	}
	text := moduleResult(http.MethodPost, http.StatusCreated, http.Header{"Content-Type": {"text/plain"}}, []byte("saved"))
	sc, _ = text["structuredContent"].(map[string]any)
	meta, _ := text["_meta"].(map[string]any)
	if text["isError"] != false || sc["status"] != http.StatusCreated || sc["text"] != "saved" || meta["http_status"] != http.StatusCreated {
		t.Fatalf("a text reply: %v", text)
	}
	js := moduleResult(http.MethodGet, http.StatusOK, http.Header{"Content-Type": {"application/json"}}, []byte(`{"n":1}`))
	if meta, _ := js["_meta"].(map[string]any); meta["http_status"] != http.StatusOK {
		t.Fatalf("a JSON reply: %v", js)
	}
}

// Lists that start while a module's document is being read wait for that read
// instead of each reading it again.
func TestModuleToolListsShareOneRead(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	var reads atomic.Int64
	gate := make(chan struct{})
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/openapi.json" {
			reads.Add(1)
			<-gate
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, moduleToolsSpec)
	}))
	x.installSample()
	x.app.modTools.mu.Lock()
	x.app.modTools.byModule = nil
	x.app.modTools.mu.Unlock()
	reads.Store(0)
	var lists sync.WaitGroup
	got := make([]int, 8)
	for i := range got {
		lists.Go(func() { got[i] = len(x.app.moduleTools(context.Background())) })
	}
	time.Sleep(time.Second)
	close(gate)
	lists.Wait()
	if n := reads.Load(); n != 1 {
		t.Fatalf("eight lists read the document %d times", n)
	}
	for _, n := range got {
		if n != got[0] || n == 0 {
			t.Fatalf("lists that shared a read: %v", got)
		}
	}
}

// The joined list keeps under the limit: a module whose tools would pass it is left
// out, and the modules after it still come back.
func TestJoinModuleToolsKeepsUnderTheLimit(t *testing.T) {
	tool := func(name string) []moduleTool { return []moduleTool{{Name: name}} }
	lists := []moduleToolEntry{{tools: tool("a__x"), size: 60}, {tools: tool("b__x"), size: 50}, {tools: tool("c__x"), size: 40}}
	out := joinModuleTools([]string{"a", "b", "c"}, lists, 100)
	if len(out) != len("ac") || out[0].Name != "a__x" || out[1].Name != "c__x" {
		t.Fatalf("joined: %+v", out)
	}
}

// The tools/list answer, core tools, envelope and commas included, keeps within the
// limit: a module that fits to the byte goes on, and one that would pass the limit
// by one byte is left out, while a smaller one after it still fits.
func TestAppendModuleToolsKeepsTheAnswerUnderTheLimit(t *testing.T) {
	id := json.RawMessage(`7`)
	core := []map[string]any{{"name": "listMatters", "description": "List matters <a&b>"}, {"name": "getMatter", "description": "Get a matter"}}
	module := func(name string, tools, summary int) moduleToolEntry {
		var list []moduleTool
		for i := range tools {
			list = append(list, moduleTool{Module: name, ModuleName: name, Name: name + "__op" + strconv.Itoa(i), Method: "GET", Path: "/x", Summary: strings.Repeat("s", summary)})
		}
		return moduleToolEntry{tools: list, size: listingSize(list)}
	}
	a, b, c := module("a", 3, 400), module("b", 2, 900), module("c", 2, 100)
	ids, lists := []string{"a", "b", "c"}, []moduleToolEntry{a, b, c}
	answer := func(tools []map[string]any) int {
		rec := httptest.NewRecorder()
		rpcReply(rec, id, map[string]any{"tools": tools}, nil)
		return rec.Body.Len()
	}
	names := func(tools []map[string]any) string {
		var out []string
		for _, tool := range tools {
			out = append(out, tool["name"].(string))
		}
		return strings.Join(out, " ")
	}
	limit := answer(core) + a.size + c.size
	out := appendModuleTools(id, core, ids, lists, limit)
	if got := names(out); got != "listMatters getMatter a__op0 a__op1 a__op2 c__op0 c__op1" {
		t.Fatalf("at the limit the list is %s", got)
	}
	if n := answer(out); n != limit {
		t.Fatalf("the answer is %d bytes, the limit %d", n, limit)
	}
	// One byte less and c would pass it: c is left out, and a still fits.
	out = appendModuleTools(id, core, ids, lists, limit-len("x"))
	if got := names(out); got != "listMatters getMatter a__op0 a__op1 a__op2" {
		t.Fatalf("one byte under the limit the list is %s", got)
	}
	if n := answer(out); n > limit-len("x") {
		t.Fatalf("the answer is %d bytes, over the limit %d", n, limit-len("x"))
	}
	// With no core tools the answer still keeps within the limit.
	if out := appendModuleTools(id, nil, ids, lists, limit); answer(out) > limit || len(out) == 0 {
		t.Fatalf("with no core tools the answer is %d bytes for %d tools, the limit %d", answer(out), len(out), limit)
	}
}

// A query parameter declared with content is read only when its one media type is
// JSON. Its schema is listed, and its value goes as one query value holding the
// value's compact JSON, whatever style the document gives.
func TestParseModuleToolsReadsJSONContentQuery(t *testing.T) {
	doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],
	  "components":{"parameters":{"Shared":{"name":"where","in":"query","content":{"application/vnd.notes+json; charset=utf-8":{}}}}},
	  "paths":{
	    "/a":{"get":{"operationId":"search","parameters":[
	      {"name":"filter","in":"query","style":"deepObject","description":"Which notes","content":{"application/json":{"schema":{"type":"object","properties":{"color":{"type":"string"}}}}}},
	      {"$ref":"#/components/parameters/Shared"}]}},
	    "/b":{"get":{"operationId":"plainText","parameters":[{"name":"q","in":"query","content":{"text/plain":{"schema":{"type":"string"}}}}]}},
	    "/c":{"get":{"operationId":"twoTypes","parameters":[{"name":"q","in":"query","content":{"application/json":{},"application/xml":{}}}]}},
	    "/d":{"get":{"operationId":"schemaAndContent","parameters":[{"name":"q","in":"query","schema":{"type":"object"},"content":{"application/json":{}}}]}},
	    "/e":{"get":{"operationId":"noTypes","parameters":[{"name":"q","in":"query","content":{}}]}}}}`
	tools, ok := parseModuleTools("m", "M", []byte(doc))
	if !ok || len(tools) != len("x") || tools[0].Name != "m__search" {
		t.Fatalf("tools: %+v %v", tools, ok)
	}
	search := tools[0]
	filter, where := search.queryParam("filter"), search.queryParam("where")
	if filter.Content != "application/json" || filter.Style != "" || where.Content != "application/vnd.notes+json" {
		t.Fatalf("query parameters: %+v", search.Query)
	}
	props := search.listEntry()["inputSchema"].(map[string]any)["properties"].(map[string]any)["query"].(map[string]any)["properties"].(map[string]any)
	if f := props["filter"].(map[string]any); f["type"] != "object" || f["description"] != "Which notes" || f["properties"] == nil {
		t.Fatalf("filter schema: %v", f)
	}
	if w := props["where"].(map[string]any); len(w) != 0 {
		t.Fatalf("where schema, which the document leaves open: %v", w)
	}
	var arg any
	if err := decodeNumbers([]byte(`{"size":9007199254740993,"color":"<red & blue>","tags":["a,b"]}`), &arg); err != nil {
		t.Fatal(err)
	}
	q := url.Values{}
	if err := addQuery(q, filter, arg); err != nil {
		t.Fatal(err)
	}
	if want := (url.Values{"filter": {`{"color":"<red & blue>","size":9007199254740993,"tags":["a,b"]}`}}); q.Encode() != want.Encode() {
		t.Fatalf("filter went as %q, want %q", q.Encode(), want.Encode())
	}
	q = url.Values{}
	if err := addQuery(q, where, "inbox"); err != nil || q.Get("where") != `"inbox"` {
		t.Fatalf("a string where went as %q: %v", q.Encode(), err)
	}
}

// A query parameter that moves between a schema and JSON content changes the tool's
// revision, though its query schema stays the same.
func TestModuleToolRevisionFollowsQueryContent(t *testing.T) {
	revision := func(param string) moduleTool {
		t.Helper()
		doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{"/notes":{"get":{"operationId":"listNotes",
		  "parameters":[{"name":"filter","in":"query",` + param + `}]}}}}`
		tools, ok := parseModuleTools("m", "M", []byte(doc))
		if !ok || len(tools) != len("x") || tools[0].Revision == "" {
			t.Fatalf("tools: %+v %v", tools, ok)
		}
		return tools[0]
	}
	bySchema := revision(`"schema":{"type":"object"}`)
	byContent := revision(`"content":{"application/json":{"schema":{"type":"object"}}}`)
	query := func(tool moduleTool) string {
		b, _ := json.Marshal(tool.listEntry()["inputSchema"].(map[string]any)["properties"].(map[string]any)["query"])
		return string(b)
	}
	if query(bySchema) != query(byContent) {
		t.Fatalf("the query schemas differ: %s and %s", query(bySchema), query(byContent))
	}
	if bySchema.Revision == byContent.Revision {
		t.Fatal("moving filter from a schema to JSON content kept the revision")
	}
	if revision(`"content":{"application/json; charset=utf-8":{"schema":{"type":"object"}}}`).Revision != byContent.Revision {
		t.Fatal("a charset on the media type changed the revision")
	}
	if revision(`"content":{"application/vnd.notes+json":{"schema":{"type":"object"}}}`).Revision == byContent.Revision {
		t.Fatal("a new media type kept the revision")
	}
}

// sideModuleManifest is a second module with no screens of its own, for tests that
// change one module while another is busy.
const sideModuleManifest = `id: side-module
name: Side Module
version: "1.0.0"
author: Synthetic author
container:
  image: ghcr.io/example/side-module
  digest: sha256:3333333333333333333333333333333333333333333333333333333333333333
  port: 8080
permissions:
  - scope: matters:read
`

// An admin can update or turn off a module whose bot call never returns. Neither
// waits for the call, which ends with an error, and another module's update goes
// through while the call hangs.
func TestModuleChangesDontWaitForAStuckCall(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	arrived := make(chan struct{}, 4)
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/openapi.json" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, moduleToolsSpec)
			return
		}
		// The module takes the request and never answers.
		_, _ = io.Copy(io.Discard, r.Body)
		arrived <- struct{}{}
		<-r.Context().Done()
	}))
	x.rt.Handle("side-module", http.NotFoundHandler())
	x.installSample()
	if _, problem := x.tabForm(x.admin, "install", nil, x.build(onlyManifest(sideModuleManifest))); problem != "" {
		t.Fatalf("install side-module: %s", problem)
	}
	x.approveOnTab("side-module")

	stuck := func() <-chan resp {
		t.Helper()
		args := withRevision(x.app, "matter-clock__createNote", map[string]any{"body": map[string]any{"text": "stuck"}})
		if args["tool_revision"] == nil {
			t.Fatal("createNote isn't listed")
		}
		out := make(chan resp, 1)
		go func() { out <- mcpCall(x.staff, "matter-clock__createNote", args) }()
		select {
		case <-arrived:
		case <-time.After(time.Minute):
			t.Fatal("the call never reached the module")
		}
		return out
	}
	// Each change runs on its own, so one that waits on the stuck call shows up as a
	// change that never ends.
	change := func(action, module string, pkg []byte) <-chan string {
		done := make(chan string, 1)
		go func() {
			_, problem := x.tabForm(x.admin, action, url.Values{"module_id": {module}}, pkg)
			done <- problem
		}()
		return done
	}
	finish := func(what string, done <-chan string) {
		t.Helper()
		select {
		case problem := <-done:
			if problem != "" {
				t.Fatalf("%s: %s", what, problem)
			}
		case <-time.After(time.Minute):
			t.Fatalf("%s waited for a module call that never returns", what)
		}
	}
	cutOff := func(what string, call <-chan resp) {
		t.Helper()
		select {
		case r := <-call:
			if isErr, out := moduleToolOut(t, r); !isErr || out["code"] != "module_answer_cut_off" || out["outcome"] != "unknown" {
				t.Fatalf("%s: the stuck call answered %v %v", what, isErr, out)
			}
		case <-time.After(time.Minute):
			t.Fatalf("%s left the stuck call running", what)
		}
	}
	bump := func(manifest string) func(map[string][]byte) {
		return func(f map[string][]byte) {
			f[modules.ManifestFile] = bytes.Replace(f[modules.ManifestFile], []byte(`version: "1.0.0"`), []byte(`version: "1.0.1"`), 1)
			if manifest != "" {
				onlyManifest(strings.Replace(manifest, `version: "1.0.0"`, `version: "1.0.1"`, 1))(f)
			}
		}
	}

	// Another module's update doesn't wait behind the stuck call, and leaves it be.
	call := stuck()
	finish("another module's update", change("update", "side-module", x.build(bump(sideModuleManifest))))
	select {
	case r := <-call:
		t.Fatalf("another module's update ended this module's call: %s", r.body)
	default:
	}
	// The stuck module's own update, with another module's update beside it.
	mine := change("update", "matter-clock", x.build(bump("")))
	other := change("update", "side-module", x.build(func(f map[string][]byte) {
		onlyManifest(strings.Replace(sideModuleManifest, `version: "1.0.0"`, `version: "1.0.2"`, 1))(f)
	}))
	finish("the stuck module's update", mine)
	finish("another module's update beside it", other)
	cutOff("the update", call)

	// Turning the module off doesn't wait either.
	call = stuck()
	finish("disable", change("disable", "matter-clock", nil))
	cutOff("disable", call)
	if r := x.staff.must(http.StatusOK, "POST", "/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); strings.Contains(r.body, "matter-clock__") {
		t.Fatal("a disabled module's tools are still listed")
	}
}

// A query parameter's style and explode are part of a tool's revision, with
// OpenAPI's defaults filled in: leaving one out and writing its default agree.
func TestModuleToolRevisionFollowsQueryStyle(t *testing.T) {
	revision := func(param string) string {
		t.Helper()
		doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{"/notes":{"get":{"operationId":"listNotes",
		  "parameters":[{"name":"ids","in":"query",` + param + `"schema":{"type":"array","items":{"type":"string"}}}]}}}}`
		tools, ok := parseModuleTools("m", "M", []byte(doc))
		if !ok || len(tools) != 1 || tools[0].Revision == "" {
			t.Fatalf("tools: %+v %v", tools, ok)
		}
		return tools[0].Revision
	}
	plain := revision("")
	if revision(`"style":"form","explode":true,`) != plain {
		t.Fatal("writing out the default style and explode changed the revision")
	}
	if revision(`"explode":false,`) == plain {
		t.Fatal("turning explode off kept the revision")
	}
	if revision(`"style":"pipeDelimited",`) == plain {
		t.Fatal("a new style kept the revision")
	}
	if revision(`"style":"pipeDelimited","explode":false,`) != revision(`"style":"pipeDelimited",`) {
		t.Fatal("pipeDelimited's default explode counted apart from leaving it out")
	}
}

// A path parameter's schema is listed and, with its style and explode, is part of a
// tool's revision, with OpenAPI's defaults filled in: leaving one out and writing its
// default agree. A path value sent some other way than style simple, or one that may
// be an array or an object, isn't listed.
func TestModuleToolRevisionFollowsPathParams(t *testing.T) {
	parse := func(param string) []moduleTool {
		t.Helper()
		doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],
		  "components":{"schemas":{"NoteID":{"type":"string","pattern":"^n"},"Pair":{"type":"object"},"Either":{"anyOf":[{"$ref":"#/components/schemas/NoteID"},{"$ref":"#/components/schemas/Pair"}]}},
		    "parameters":{"Shared":{"name":"id","in":"path","required":true,"description":"The note","schema":{"$ref":"#/components/schemas/NoteID"}}}},
		  "paths":{"/notes/{id}":{"get":{"operationId":"getNote","parameters":[` + param + `]}}}}`
		tools, ok := parseModuleTools("m", "M", []byte(doc))
		if !ok {
			t.Fatalf("the document didn't parse: %s", param)
		}
		return tools
	}
	revision := func(param string) string {
		t.Helper()
		tools := parse(param)
		if len(tools) != len("a") || tools[0].Revision == "" {
			t.Fatalf("tools for %s: %+v", param, tools)
		}
		return tools[0].Revision
	}
	plain := revision(`{"name":"id","in":"path","required":true,"schema":{"type":"string"}}`)
	if revision(`{"name":"id","in":"path","required":true,"style":"simple","explode":false,"schema":{"type":"string"}}`) != plain {
		t.Fatal("writing out the default style and explode changed the revision")
	}
	if revision(`{"name":"id","in":"path","required":true,"explode":true,"schema":{"type":"string"}}`) == plain {
		t.Fatal("turning explode on kept the revision")
	}
	if revision(`{"name":"id","in":"path","required":true,"schema":{"type":"integer"}}`) == plain {
		t.Fatal("a new path schema kept the revision")
	}
	// A path value the document doesn't declare is a string, as one declared that way.
	if revision(``) != plain {
		t.Fatal("an undeclared path value counted apart from a declared string")
	}
	// A shared parameter's schema, through its references, goes into inputSchema
	// with the parameter's description.
	tools := parse(`{"$ref":"#/components/parameters/Shared"}`)
	if len(tools) != len("a") {
		t.Fatalf("tools for a shared path parameter: %+v", tools)
	}
	schema := tools[0].listEntry()["inputSchema"].(map[string]any)
	id := schema["properties"].(map[string]any)["path"].(map[string]any)["properties"].(map[string]any)["id"].(map[string]any)
	if id["$ref"] != "#/$defs/NoteID" || id["description"] != "The note" || schema["$defs"].(map[string]any)["NoteID"] == nil {
		t.Fatalf("a shared path parameter's schema: %v", schema)
	}
	for _, unsendable := range []string{
		`{"name":"id","in":"path","required":true,"style":"label","schema":{"type":"string"}}`,
		`{"name":"id","in":"path","required":true,"style":"matrix","schema":{"type":"string"}}`,
		`{"name":"id","in":"path","required":true,"schema":{"type":"array","items":{"type":"string"}}}`,
		`{"name":"id","in":"path","required":true,"schema":{"type":["string","object"]}}`,
		`{"name":"id","in":"path","required":true,"schema":{"$ref":"#/components/schemas/Pair"}}`,
		`{"name":"id","in":"path","required":true,"schema":{"$ref":"#/components/schemas/Either"}}`,
		`{"name":"id","in":"path","required":true,"content":{"application/json":{}}}`,
	} {
		if tools := parse(unsendable); len(tools) != 0 {
			t.Fatalf("an operation with path parameter %s was listed: %+v", unsendable, tools)
		}
	}
}

// An Idempotency-Key header the document marks required lists idempotency_key as
// required and is part of the tool's revision; an optional one stays optional.
func TestModuleToolRevisionFollowsRequiredIdempotencyKey(t *testing.T) {
	parse := func(required bool) moduleTool {
		t.Helper()
		doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{"/notes":{"post":{"operationId":"addNote",
		  "parameters":[{"name":"Idempotency-Key","in":"header","required":` + strconv.FormatBool(required) + `,"schema":{"type":"string"}}]}}}}`
		tools, ok := parseModuleTools("m", "M", []byte(doc))
		if !ok || len(tools) != len("a") || !tools[0].Idempotent {
			t.Fatalf("tools: %+v %v", tools, ok)
		}
		return tools[0]
	}
	optional, required := parse(false), parse(true)
	if optional.IdempotencyRequired || !required.IdempotencyRequired {
		t.Fatalf("required flags: optional %v, required %v", optional.IdempotencyRequired, required.IdempotencyRequired)
	}
	if optional.Revision == required.Revision {
		t.Fatal("marking Idempotency-Key required kept the revision")
	}
	for tool, want := range map[*moduleTool]string{&optional: `["tool_revision"]`, &required: `["tool_revision","idempotency_key"]`} {
		if req, _ := json.Marshal(tool.listEntry()["inputSchema"].(map[string]any)["required"]); string(req) != want {
			t.Fatalf("required arguments: %s, want %s", req, want)
		}
	}
}

// A number in a module's schema is listed, and counts toward the tool's revision, as
// written: two enum values a float64 can't tell apart give two revisions.
func TestModuleToolRevisionKeepsBigNumbers(t *testing.T) {
	parse := func(value string) moduleTool {
		t.Helper()
		doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],
		  "components":{"schemas":{"Amount":{"type":"integer","maximum":` + value + `}}},
		  "paths":{"/notes":{"post":{"operationId":"addNote",
		    "parameters":[{"name":"kind","in":"query","schema":{"type":"integer","enum":[` + value + `]}}],
		    "requestBody":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Amount"}}}}}}}}`
		tools, ok := parseModuleTools("m", "M", []byte(doc))
		if !ok || len(tools) != 1 || tools[0].Revision == "" {
			t.Fatalf("tools: %+v %v", tools, ok)
		}
		return tools[0]
	}
	low, high := parse("9007199254740992"), parse("9007199254740993")
	if low.Revision == high.Revision {
		t.Fatal("enum values 9007199254740992 and 9007199254740993 gave the same revision")
	}
	listed, _ := json.Marshal(high.listEntry())
	if strings.Count(string(listed), "9007199254740993") != len("ab") {
		t.Fatalf("the listing changed a big number: %s", listed)
	}
}

// A conditional header the operation declares is a tool argument that reaches the
// module; an operation that needs a header no call can send isn't listed.
func TestParseModuleToolsReadsHeaders(t *testing.T) {
	doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{
	  "/a/{id}":{"put":{"operationId":"save","parameters":[{"name":"id","in":"path","required":true},
	    {"name":"if-match","in":"header","required":true,"description":"The version you read"},
	    {"name":"If-None-Match","in":"header"},{"name":"Authorization","in":"header","required":true},
	    {"name":"Idempotency-Key","in":"header"}]}},
	  "/b":{"get":{"operationId":"read","parameters":[{"name":"If-None-Match","in":"header"},{"name":"If-Match","in":"header"}]}},
	  "/c":{"post":{"operationId":"custom","parameters":[{"name":"X-Signature","in":"header","required":true}]}},
	  "/d":{"post":{"operationId":"optionalCustom","parameters":[{"name":"X-Trace","in":"header"}]}}}}`
	tools, ok := parseModuleTools("m", "M", []byte(doc))
	if !ok {
		t.Fatal("the document didn't parse")
	}
	byName := map[string]moduleTool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	if _, listed := byName["m__custom"]; listed || len(tools) != len("abc") {
		t.Fatalf("tools: %+v", tools)
	}
	save := byName["m__save"]
	if len(save.Headers) != len("ab") || save.Headers[0].Name != "If-Match" || !save.Headers[0].Required ||
		save.Headers[1].Name != "If-None-Match" || save.Headers[1].Required || !save.Idempotent {
		t.Fatalf("save headers: %+v", save.Headers)
	}
	schema := save.listEntry()["inputSchema"].(map[string]any)
	if req, _ := json.Marshal(schema["required"]); string(req) != `["path","tool_revision","headers"]` {
		t.Fatalf("save required arguments: %s", req)
	}
	headers := schema["properties"].(map[string]any)["headers"].(map[string]any)
	if headers["additionalProperties"] != false || headers["properties"].(map[string]any)["If-Match"].(map[string]any)["description"] != "The version you read" {
		t.Fatalf("save headers schema: %v", headers)
	}
	// The module proxy drops If-None-Match on a GET, so a GET doesn't offer it.
	if read := byName["m__read"]; len(read.Headers) != len("a") || read.Headers[0].Name != "If-Match" {
		t.Fatalf("read headers: %+v", read.Headers)
	}
	if opt := byName["m__optionalCustom"]; len(opt.Headers) != 0 || opt.listEntry()["inputSchema"].(map[string]any)["properties"].(map[string]any)["headers"] != nil {
		t.Fatalf("an optional header outside the list: %+v", opt)
	}
}

// A call sends the conditional headers it is given; a module's 1xx informational
// answer doesn't stand in for its final status; and a call that reached the module
// on a kept-open connection keeps an unknown outcome when the transport's retry of
// it can't connect.
func TestModuleToolHeadersStatusAndRetries(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	const spec = `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{
	  "/api/notes/{id}":{"put":{"operationId":"saveNote","parameters":[{"name":"id","in":"path","required":true},
	    {"name":"If-Match","in":"header","required":true}],
	    "requestBody":{"content":{"application/json":{"schema":{"type":"object"}}}}}},
	  "/api/hints":{"get":{"operationId":"hinted"}},
	  "/api/drop":{"post":{"operationId":"dropOnce","parameters":[{"name":"Idempotency-Key","in":"header"}],
	    "requestBody":{"content":{"application/json":{"schema":{"type":"object"}}}}}},
	  "/api/resend/{id}":{"put":{"operationId":"resendPut","parameters":[{"name":"id","in":"path","required":true},
	    {"name":"If-Match","in":"header","required":true},{"name":"Idempotency-Key","in":"header"}],
	    "requestBody":{"content":{"application/json":{"schema":{"type":"object"}}}}}}}}`
	var drops, resends atomic.Int64
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/openapi.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, spec)
		case "/api/hints":
			w.Header().Set("Link", "</hint.css>; rel=preload")
			w.WriteHeader(http.StatusEarlyHints)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"code":"broken"}`)
		case "/api/resend/n1":
			// The first try reaches the module, which reads it whole and hangs up
			// before it answers, as if the write was done and its answer lost. The
			// transport's second try on a new connection gets a 412, as a write whose
			// first try changed the ETag would.
			_, _ = io.Copy(io.Discard, r.Body)
			if resends.Add(1) == 1 {
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusPreconditionFailed)
			_, _ = io.WriteString(w, `{"code":"precondition_failed"}`)
		case "/api/drop":
			// The module reads the whole request, goes away, and hangs up before it
			// answers, so the transport's second try finds nothing to connect to.
			_, _ = io.Copy(io.Discard, r.Body)
			drops.Add(1)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			_ = x.rt.Stop(context.Background(), "matter-clock")
			conn.Close()
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"if_match": r.Header.Get("If-Match"), "authorization": r.Header.Get("Authorization")})
		}
	}))
	x.installSample()

	save := func(headers map[string]any) resp {
		return modCall(x.app, x.staff, "matter-clock__saveNote", map[string]any{"path": map[string]any{"id": "n1"}, "body": map[string]any{}, "headers": headers})
	}
	if isErr, out := moduleToolOut(t, save(map[string]any{"if-match": `"v3"`})); isErr || out["if_match"] != `"v3"` {
		t.Fatalf("saveNote with If-Match: %v %v", isErr, out)
	}
	if isErr, out := moduleToolOut(t, save(map[string]any{"If-Match": `  "v4"  `})); isErr || out["if_match"] != `"v4"` {
		t.Fatalf("saveNote with a padded If-Match: %v %v", isErr, out)
	}
	for _, bad := range []struct {
		headers map[string]any
		want    string
	}{
		{nil, "missing header If-Match"},
		// A blank value is trimmed to nothing, as HTTP trims it for the module, so
		// it counts as no header and the write's precondition is missing.
		{map[string]any{"If-Match": ""}, "missing header If-Match"},
		{map[string]any{"If-Match": "  "}, "missing header If-Match"},
		{map[string]any{"If-Match": `"v3"`, "Authorization": "Bearer x"}, "header Authorization is not allowed"},
		{map[string]any{"If-Match": `"v3"`, "X-Togavsu-Context-Token": "x"}, "is not allowed"},
		{map[string]any{"If-Match": "a\r\nX-Evil: 1"}, "control character"},
	} {
		if r := save(bad.headers); !strings.Contains(r.body, bad.want) {
			t.Fatalf("saveNote with headers %v: %s", bad.headers, r.body)
		}
	}

	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__hinted", nil)); !isErr || out["code"] != "broken" {
		t.Fatalf("a module that sent 103 and then 500: %v %v", isErr, out)
	}
	hinted := modCall(x.app, x.staff, "matter-clock__hinted", nil)
	if meta, _ := hinted.json["result"].(map[string]any)["_meta"].(map[string]any); meta["http_status"] != float64(http.StatusInternalServerError) {
		t.Fatalf("a module that sent 103 and then 500 reported %v", meta)
	}

	// The call before this one leaves a connection to the module open, so the
	// transport sends this write on it and, since it carries an Idempotency-Key, sends
	// it again on a new connection when the module hangs up. The module refuses the
	// second try, which says nothing of what the first did.
	isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__resendPut", map[string]any{
		"path": map[string]any{"id": "n1"}, "body": map[string]any{}, "headers": map[string]any{"If-Match": `"v1"`}, "idempotency_key": "resend-1"}))
	if resends.Load() != 2 {
		t.Fatalf("the module got the call %d times, want a first try and a resend", resends.Load())
	}
	if !isErr || out["code"] != "module_answer_cut_off" || out["outcome"] != "unknown" || out["status"] != float64(http.StatusBadGateway) {
		t.Fatalf("a resent write the module refused with 412: %v %v", isErr, out)
	}
	if msg, _ := out["message"].(string); !strings.Contains(msg, "same key") {
		t.Fatalf("a resent write with a key: message %q", msg)
	}

	// The call before this one leaves a connection to the module open, so the
	// transport sends this one on it and, since it carries an Idempotency-Key, tries
	// again on a new connection when the module hangs up.
	isErr, out = moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__dropOnce", map[string]any{"body": map[string]any{}, "idempotency_key": "drop-1"}))
	if drops.Load() != 1 {
		t.Fatalf("the module got the call %d times", drops.Load())
	}
	if !isErr || out["code"] != "module_answer_cut_off" || out["outcome"] != "unknown" {
		t.Fatalf("a call the module took before its retry couldn't connect: %v %v", isErr, out)
	}
}

// A bot reads a note's ETag and Last-Modified from the tool result and sends the
// ETag back as If-Match on the write. The screen proxy still strips both.
func TestModuleToolReturnsValidatorsForConditionalWrites(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	const spec = `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{
	  "/api/notes/{id}":{"get":{"operationId":"getNote","parameters":[{"name":"id","in":"path","required":true}]},
	    "put":{"operationId":"saveNote","parameters":[{"name":"id","in":"path","required":true},
	    {"name":"If-Match","in":"header","required":true}],
	    "requestBody":{"content":{"application/json":{"schema":{"type":"object"}}}}}}}}`
	const etag, modified = `"note-v7"`, "Wed, 09 Dec 2026 15:04:05 GMT"
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/openapi.json":
			_, _ = io.WriteString(w, spec)
		case r.Method == http.MethodGet:
			w.Header().Set("ETag", etag)
			w.Header().Set("Last-Modified", modified)
			_, _ = io.WriteString(w, `{"text":"hello"}`)
		default:
			if r.Header.Get("If-Match") != etag {
				w.WriteHeader(http.StatusPreconditionFailed)
				_, _ = io.WriteString(w, `{"code":"stale"}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"if_match": r.Header.Get("If-Match")})
		}
	}))
	x.installSample()

	read := modCall(x.app, x.staff, "matter-clock__getNote", map[string]any{"path": map[string]any{"id": "n1"}})
	if isErr, out := moduleToolOut(t, read); isErr || out["text"] != "hello" {
		t.Fatalf("getNote: %v %v", isErr, out)
	}
	meta, _ := read.json["result"].(map[string]any)["_meta"].(map[string]any)
	headers, _ := meta["headers"].(map[string]any)
	if headers["ETag"] != etag || headers["Last-Modified"] != modified {
		t.Fatalf("getNote's validators: %v", meta)
	}
	// The validators are also in a text item, for a client that hides _meta.
	content, _ := read.json["result"].(map[string]any)["content"].([]any)
	var carried struct{ Headers map[string]string }
	if len(content) < 2 || json.Unmarshal([]byte(content[len(content)-1].(map[string]any)["text"].(string)), &carried) != nil || carried.Headers["ETag"] != etag {
		t.Fatalf("getNote's content doesn't carry the validators: %v", content)
	}
	write := modCall(x.app, x.staff, "matter-clock__saveNote", map[string]any{"path": map[string]any{"id": "n1"},
		"body": map[string]any{"text": "bye"}, "headers": map[string]any{"If-Match": headers["ETag"]}})
	if isErr, out := moduleToolOut(t, write); isErr || out["if_match"] != etag {
		t.Fatalf("saveNote with the ETag getNote returned: %v %v", isErr, out)
	}

	res, err := x.staff.http.Get(x.srv.URL + "/m/matter-clock/api/notes/n1")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if res.Header.Get("ETag") != "" || res.Header.Get("Last-Modified") != "" {
		t.Fatalf("the screen proxy passed on the module's validators: %v", res.Header)
	}
}

// A disabled module's cached tools are dropped, and so are a module's tools from
// before it was deployed again, even when its new container can't be read yet.
func TestModuleToolCacheDropsStaleModules(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	var broken atomic.Bool
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken.Load() {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, moduleToolsSpec)
	}))
	x.installSample()
	ctx := context.Background()
	cached := func() (moduleToolEntry, bool) {
		x.app.modTools.mu.Lock()
		defer x.app.modTools.mu.Unlock()
		e, ok := x.app.modTools.byModule["matter-clock"]
		return e, ok
	}
	if len(x.app.moduleTools(ctx)) == 0 {
		t.Fatal("the installed module listed no tools")
	}
	if _, ok := cached(); !ok {
		t.Fatal("the module's tools were not cached")
	}

	// Disabled: the next list drops it, and so does a call to one of its tools.
	if _, err := x.app.Modules.Disable(ctx, x.adminP(), "matter-clock"); err != nil {
		t.Fatal(err)
	}
	x.app.moduleTools(ctx)
	if e, ok := cached(); ok {
		t.Fatalf("a disabled module's tools stayed cached after a list: %d tools", len(e.tools))
	}
	if _, err := x.app.Modules.Enable(ctx, x.adminP(), "matter-clock"); err != nil {
		t.Fatal(err)
	}
	x.app.moduleTools(ctx)
	if _, err := x.app.Modules.Disable(ctx, x.adminP(), "matter-clock"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := x.app.findModuleTool(ctx, "matter-clock__createNote"); ok {
		t.Fatal("a disabled module's tool was found")
	}
	if _, ok := cached(); ok {
		t.Fatal("a disabled module's tools stayed cached after a call")
	}

	// Deployed again: the old container's tools go, though the new one isn't read yet.
	if _, err := x.app.Modules.Enable(ctx, x.adminP(), "matter-clock"); err != nil {
		t.Fatal(err)
	}
	x.app.moduleTools(ctx)
	before, ok := cached()
	if !ok {
		t.Fatal("the enabled module's tools were not cached")
	}
	broken.Store(true)
	newer := x.build(func(f map[string][]byte) {
		f[modules.ManifestFile] = bytes.Replace(f[modules.ManifestFile], []byte(`version: "1.0.0"`), []byte(`version: "1.0.1"`), 1)
	})
	if _, err := x.app.Modules.Update(ctx, x.adminP(), "matter-clock", newer); err != nil {
		t.Fatal(err)
	}
	if x.app.ext.Modules.Deploys("matter-clock") == before.deploys {
		t.Fatal("the update didn't deploy the module again")
	}
	x.app.moduleTools(ctx)
	if e, ok := cached(); ok {
		t.Fatalf("the module's tools from before its update stayed cached: version %s deploy %d", e.version, e.deploys)
	}
}

// A form body's per-field encoding is part of a tool's revision, with OpenAPI's
// defaults filled in: leaving it out and writing the default agree. An operation
// whose form encoding a call couldn't send the way the module reads it isn't listed.
func TestModuleToolRevisionFollowsFormEncoding(t *testing.T) {
	parse := func(encoding string) []moduleTool {
		t.Helper()
		doc := `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{"/notes":{"post":{"operationId":"tagNotes",
		  "requestBody":{"content":{"application/x-www-form-urlencoded":{` + encoding + `"schema":{"type":"object",
		    "properties":{"tags":{"type":"array","items":{"type":"string"}},"note":{"type":"string"}}}}}}}}}}`
		tools, ok := parseModuleTools("m", "M", []byte(doc))
		if !ok {
			t.Fatalf("document with encoding %s wasn't read", encoding)
		}
		return tools
	}
	revision := func(encoding string) string {
		t.Helper()
		tools := parse(encoding)
		if len(tools) != len("x") || tools[0].Revision == "" {
			t.Fatalf("encoding %s: tools %+v", encoding, tools)
		}
		return tools[0].Revision
	}
	plain := revision("")
	if revision(`"encoding":{"tags":{"style":"form","explode":true}},`) != plain {
		t.Fatal("writing out the default form encoding changed the revision")
	}
	if revision(`"encoding":{"tags":{"allowReserved":false,"headers":{}}},`) != plain {
		t.Fatal("writing out allowReserved false and no headers changed the revision")
	}
	joined := revision(`"encoding":{"tags":{"explode":false}},`)
	if joined == plain {
		t.Fatal("turning a form field's explode off kept the revision")
	}
	if revision(`"encoding":{"tags":{"style":"form","explode":false}},`) != joined {
		t.Fatal("style form written out counted apart from leaving it out")
	}
	if got := parse(`"encoding":{"tags":{"explode":false}},`)[0].FormJoined; !slices.Equal(got, []string{"tags"}) {
		t.Fatalf("joined form fields: %v", got)
	}
	for _, encoding := range []string{
		`"encoding":{"tags":{"style":"deepObject"}},`,
		`"encoding":{"tags":{"style":"spaceDelimited","explode":false}},`,
		`"encoding":{"note":{"contentType":"text/plain"}},`,
		`"encoding":{"note":{"headers":{"X-Rate":{"schema":{"type":"string"}}}}},`,
		`"encoding":{"tags":{"allowReserved":true}},`,
	} {
		if tools := parse(encoding); len(tools) != len("") {
			t.Fatalf("a form operation with encoding %s was listed: %+v", encoding, tools)
		}
	}
}

// A form field the module's document reads as one value (style form, explode false)
// goes as one comma-joined value; other array fields go as one name=value per item,
// and other object fields as one property=value per property. An item that holds a
// comma, or a property that would send the same name as another field, is refused
// before the module hears anything.
func TestModuleToolSendsFormFieldEncoding(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	const spec = `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{
	  "/api/tags":{"post":{"operationId":"tagNotes",
	    "requestBody":{"content":{"application/x-www-form-urlencoded":{
	      "encoding":{"tags":{"style":"form","explode":false},"ids":{"explode":true},"pair":{"explode":false},"where":{"style":"form","explode":true}},
	      "schema":{"type":"object","properties":{"tags":{"type":"array","items":{"type":"string"}},
	        "ids":{"type":"array","items":{"type":"string"}},"note":{"type":"string"},
	        "where":{"type":"object"},"pair":{"type":"object"},"filter":{"type":"object"}}}}}}}}}}`
	var (
		mu     sync.Mutex
		bodies []string
	)
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/openapi.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, spec)
		default:
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(b))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	x.installSample()

	call := func(body map[string]any) resp {
		return modCall(x.app, x.staff, "matter-clock__tagNotes", map[string]any{"body": body})
	}
	if isErr, out := moduleToolOut(t, call(map[string]any{"tags": []any{"red", "blue"}, "ids": []any{"n1", "n2"}, "note": "a,b"})); isErr || out["ok"] != true {
		t.Fatalf("tagNotes: %v %v", isErr, out)
	}
	mu.Lock()
	got := append([]string(nil), bodies...)
	mu.Unlock()
	if len(got) != len("x") {
		t.Fatalf("the module got %d calls", len(got))
	}
	form, err := url.ParseQuery(got[0])
	if err != nil {
		t.Fatalf("form body %q: %v", got[0], err)
	}
	if !slices.Equal(form["tags"], []string{"red,blue"}) || !slices.Equal(form["ids"], []string{"n1", "n2"}) || !slices.Equal(form["note"], []string{"a,b"}) {
		t.Fatalf("form body %q", got[0])
	}
	// An object field with the default encoding, or style form and explode true
	// written out, goes as one field per property; with explode off it goes as
	// one comma-joined value of its properties and values.
	if isErr, out := moduleToolOut(t, call(map[string]any{
		"where":  map[string]any{"status": "open", "owner": "pat"},
		"filter": map[string]any{"color": "red"},
		"pair":   map[string]any{"b": "2", "a": "1"}})); isErr || out["ok"] != true {
		t.Fatalf("tagNotes with objects: %v %v", isErr, out)
	}
	mu.Lock()
	objects := bodies[len(bodies)-len("x")]
	mu.Unlock()
	if objects != "color=red&owner=pat&pair=a%2C1%2Cb%2C2&status=open" {
		t.Fatalf("object form fields reached the module as %q", objects)
	}
	if r := call(map[string]any{"tags": []any{"red,blue", "green"}}); !strings.Contains(r.body, "body field tags can't hold") {
		t.Fatalf("a joined item holding a comma: %s", r.body)
	}
	if r := call(map[string]any{"note": "x", "where": map[string]any{"note": "y"}}); !strings.Contains(r.body, `body fields note and where would both send \"note\"`) {
		t.Fatalf("an object property beside a field of its name: %s", r.body)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != len("xy") {
		t.Fatalf("a refused call reached the module: %v", bodies)
	}
}

// A JSON body the module's document declares only as another JSON type, such as
// application/merge-patch+json, is listed and goes to the module as that type.
func TestModuleToolSendsDeclaredJSONType(t *testing.T) {
	x := newExt(t)
	x.trustKey("Sample module key", x.priv.Public().(ed25519.PublicKey))
	const spec = `{"openapi":"3.1.0","security":[{"contextToken":[]}],"paths":{
	  "/api/notes/{id}":{"patch":{"operationId":"patchNote","parameters":[{"name":"id","in":"path","required":true}],
	    "requestBody":{"required":true,"content":{"application/merge-patch+json; profile=fixture":{"schema":{"type":"object","properties":{"text":{"type":["string","null"]}}}}}}}}}}`
	var (
		mu    sync.Mutex
		types []string
		sent  []string
	)
	x.rt.Handle("matter-clock", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/openapi.json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, spec)
		default:
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			types, sent = append(types, r.Header.Get("Content-Type")), append(sent, string(b))
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
		}
	}))
	x.installSample()

	if isErr, out := moduleToolOut(t, modCall(x.app, x.staff, "matter-clock__patchNote", map[string]any{
		"path": map[string]any{"id": "n1"}, "body": map[string]any{"text": nil}})); isErr || out["ok"] != true {
		t.Fatalf("patchNote: %v %v", isErr, out)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(types, []string{"application/merge-patch+json; profile=fixture"}) || !slices.Equal(sent, []string{`{"text":null}`}) {
		t.Fatalf("patchNote reached the module as %v %v", types, sent)
	}
}
