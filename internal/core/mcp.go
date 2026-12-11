package core

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

// tool is one entry of api/openapi/v1/mcp-tools.json: an API operation and its scopes.
type tool struct {
	Transfer struct {
		Headers   []string `json:"headers"`
		Arguments []string `json:"arguments"`
	} `json:"transfer"`
	Name        string              `json:"name"`
	Description string              `json:"description,omitempty"`
	Method      string              `json:"method"`
	Path        string              `json:"path"`
	Scopes      []string            `json:"scopes"`
	ViewScopes  map[string][]string `json:"view_scopes,omitempty"`
	Roles       []string            `json:"roles"`
	Delegation  string              `json:"module_delegation,omitempty"`
	segs        []string
}

// requiredScopes uses the trusted contract's scope for a specialized list view.
func (t tool) requiredScopes(r *http.Request) []string {
	if scopes, ok := t.ViewScopes[r.URL.Query().Get("view")]; ok {
		return scopes
	}
	return t.Scopes
}

func loadTools(raw []byte) ([]tool, error) {
	var doc struct {
		Tools []tool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	for i := range doc.Tools {
		doc.Tools[i].segs = strings.Split(strings.Trim(doc.Tools[i].Path, "/"), "/")
	}
	return doc.Tools, nil
}

func (t tool) match(method, path string) (int, bool) {
	if !strings.EqualFold(t.Method, method) {
		return 0, false
	}
	segs := strings.Split(strings.Trim(path, "/"), "/")
	if len(segs) != len(t.segs) {
		return 0, false
	}
	var wild int
	for i, s := range t.segs {
		if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
			if segs[i] == "" {
				return 0, false
			}
			wild++
			continue
		}
		if s != segs[i] {
			return 0, false
		}
	}
	return wild, true
}

// toolFor finds the contract operation for a request, preferring literal segments.
func (a *App) toolFor(method, path string) (tool, bool) {
	if method == http.MethodHead {
		method = http.MethodGet
	}
	var best tool
	var found bool
	var fewest int
	for _, t := range a.tools {
		if wild, ok := t.match(method, path); ok && (!found || wild < fewest) {
			best, found, fewest = t, true, wild
		}
	}
	return best, found
}

// mounted reports whether this core serves the operation, without running it.
func (a *App) mounted(t tool) bool {
	if t.Path == "/mcp" {
		return false
	}
	path := t.Path
	for _, s := range t.segs {
		if strings.HasPrefix(s, "{") {
			path = strings.ReplaceAll(path, s, "x")
		}
	}
	r, err := http.NewRequest(t.Method, path, nil)
	if err != nil {
		return false
	}
	_, pattern := a.mux.Handler(r)
	if pattern == "" {
		return false
	}
	if pattern != "/" {
		return true
	}
	for _, mux := range a.domains {
		if _, pattern = mux.Handler(r); pattern != "" {
			return true
		}
	}
	for _, mux := range a.uiMuxes {
		if _, pattern = mux.Handler(r); pattern != "" && pattern != "/" {
			return true
		}
	}
	return false
}

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func rpcReply(w http.ResponseWriter, id json.RawMessage, result any, e *rpcErr) {
	writeJSON(w, http.StatusOK, rpcEnvelope(id, result, e))
}

// rpcEnvelope is the JSON-RPC answer rpcReply writes.
func rpcEnvelope(id json.RawMessage, result any, e *rpcErr) map[string]any {
	out := map[string]any{"jsonrpc": "2.0", "id": id}
	if len(id) == 0 {
		out["id"] = nil
	}
	if e != nil {
		out["error"] = e
	} else {
		out["result"] = result
	}
	return out
}

// rpcAnswerSize is how many bytes rpcReply writes for result, encoded as writeJSON
// encodes it.
func rpcAnswerSize(id json.RawMessage, result any) int {
	var b bytes.Buffer
	_ = json.NewEncoder(&b).Encode(rpcEnvelope(id, result, nil))
	return b.Len()
}

// mcp serves JSON-RPC 2.0 over HTTP POST. Every tools/call is dispatched through the
// same /api/v1 handler with the caller's credentials, so roles, scopes, walls and
// redaction apply exactly as they do to the API.
func (a *App) mcp(w http.ResponseWriter, r *http.Request) {
	var req rpcReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
		rpcReply(w, nil, nil, &rpcErr{Code: -32600, Message: "invalid JSON-RPC request"})
		return
	}
	if req.Method == "notifications/initialized" {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	caller, err := a.mcpCaller(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	switch req.Method {
	case "initialize":
		rpcReply(w, req.ID, map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "togavsu", "version": Version},
		}, nil)
	case "ping":
		rpcReply(w, req.ID, map[string]any{}, nil)
	case "tools/list":
		tools := a.listTools()
		if seesModuleTools(caller) {
			tools = a.listModuleTools(r.Context(), req.ID, tools)
		}
		rpcReply(w, req.ID, map[string]any{"tools": tools}, nil)
	case "tools/call":
		a.callTool(w, r, req, caller)
	default:
		rpcReply(w, req.ID, nil, &rpcErr{Code: -32601, Message: "method not found"})
	}
}

// mcpCaller authenticates the /mcp request. A cookie session is a POST and needs its
// CSRF token. A bearer token needs no route scope here: each tools/call is checked
// against its own operation's scopes when it is dispatched.
func (a *App) mcpCaller(r *http.Request) (domain.Principal, error) {
	if h := r.Header.Get("Authorization"); h != "" {
		token, ok := strings.CutPrefix(h, "Bearer ")
		if !ok || strings.TrimSpace(token) == "" {
			return domain.Principal{}, domain.Unauthenticated("authorization must be a bearer token")
		}
		bearer := strings.TrimSpace(token)
		if modules.LooksLikePublicStep(bearer) && a.ext != nil && a.ext.Modules != nil {
			moduleID, _, err := a.ext.Modules.AuthenticatePublicStep(r.Context(), bearer)
			if err != nil {
				return domain.Principal{}, err
			}
			if r.Header.Get(modules.PublicStepHeader) == "" {
				r.Header.Set(modules.PublicStepHeader, bearer)
			}
			workflow, err := a.ext.Modules.PublicWorkflow(bearer, moduleID)
			if err != nil {
				return domain.Principal{}, err
			}
			return domain.Principal{Source: domain.SourceModule, ModuleID: moduleID, PublicWorkflowID: workflow}, nil
		}
		// The sign-in gates in front of /mcp may already have checked this token and
		// counted it toward api_rate_per_minute; it is checked again only if not.
		c, ok := verifiedCaller(r)
		if _, cookie := r.Cookie(sessionCookie); cookie == nil {
			ok = false // the gates' sign-in is the session's; this branch reads the token alone
		}
		var err error
		if !ok {
			c, err = a.Identity.Authenticate(r.Context(), identity.Presented{Bearer: bearer})
		}
		p := c.Principal
		if p.Scopes == nil {
			p.Scopes = c.Scopes // the token's grants, so tools/list knows what it may run
		}
		return p, err
	}
	return a.principal(r)
}

func (a *App) listTools() []map[string]any {
	var out []map[string]any
	for _, t := range a.tools {
		if !a.mounted(t) {
			continue
		}
		var params []string
		for _, s := range t.segs {
			if strings.HasPrefix(s, "{") {
				params = append(params, strings.Trim(s, "{}"))
			}
		}
		sort.Strings(params)
		pathProps := map[string]any{}
		for _, p := range params {
			pathProps[p] = map[string]any{"type": "string"}
		}
		properties := map[string]any{
			"path":  map[string]any{"type": "object", "properties": pathProps, "required": params},
			"query": map[string]any{"type": "object"}, "body": map[string]any{},
			"context_token": map[string]any{"type": "string"},
		}
		if slices.Contains(t.Transfer.Arguments, "idempotency_key") {
			properties["idempotency_key"] = map[string]any{"type": "string", "maxLength": domain.IdempotencyKeyMaxChars}
		}
		if len(t.Transfer.Headers) > 0 {
			headers := map[string]any{}
			for _, name := range t.Transfer.Headers {
				headers[name] = map[string]any{"type": "string"}
			}
			properties["headers"] = map[string]any{"type": "object", "properties": headers, "additionalProperties": false}
		}
		description := t.Description
		if description == "" {
			description = t.Method + " " + t.Path
		}
		out = append(out, map[string]any{
			"name":        t.Name,
			"description": description,
			"inputSchema": map[string]any{
				"type":       "object",
				"properties": properties,
			},
		})
	}
	return out
}

func (a *App) callTool(w http.ResponseWriter, r *http.Request, req rpcReq, caller domain.Principal) {
	// A caller who can't run module tools gets the same answer for any module tool
	// name, and its call reads no module's document. The name is read first, so a
	// module tool's arguments reach its own decoder as
	// written; a number too big for a float64 isn't refused here.
	var named struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &named); err != nil {
		rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "invalid tool arguments"})
		return
	}
	if !slices.ContainsFunc(a.tools, func(c tool) bool { return c.Name == named.Name }) && seesModuleTools(caller) {
		if mt, deploys, ok := a.findModuleTool(r.Context(), named.Name); ok {
			a.callModuleTool(w, r, req, mt, deploys, named.Arguments)
			return
		}
	}
	var params struct {
		Name      string `json:"name"`
		Arguments struct {
			Path           map[string]string `json:"path"`
			Query          map[string]any    `json:"query"`
			Headers        map[string]string `json:"headers"`
			ContextToken   string            `json:"context_token"`
			IdempotencyKey string            `json:"idempotency_key"`
			Body           json.RawMessage   `json:"body"`
		} `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "invalid tool arguments"})
		return
	}
	var t tool
	found := false
	for _, c := range a.tools {
		if c.Name == params.Name {
			t, found = c, true
			break
		}
	}
	if !found || !a.mounted(t) {
		rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "unknown tool"})
		return
	}
	path := t.Path
	for _, s := range t.segs {
		if strings.HasPrefix(s, "{") {
			v := params.Arguments.Path[strings.Trim(s, "{}")]
			if v == "" {
				rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "missing path argument " + s})
				return
			}
			path = strings.ReplaceAll(path, s, url.PathEscape(v))
		}
	}
	q := url.Values{}
	for k, v := range params.Arguments.Query {
		switch x := v.(type) {
		case string:
			q.Set(k, x)
		default:
			b, _ := json.Marshal(x)
			q.Set(k, string(b))
		}
	}
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var body []byte
	if len(params.Arguments.Body) > 0 && string(params.Arguments.Body) != "null" {
		body = params.Arguments.Body
	}
	// Fresh caller memo: the /mcp POST may already have a memo poisoned by the
	// password-change gate's authenticate of path /mcp (not a contract route).
	inner, err := http.NewRequestWithContext(context.WithValue(r.Context(), callerKey{}, &callerMemo{}), t.Method, path, bytes.NewReader(body))
	if err != nil {
		rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "invalid tool arguments"})
		return
	}
	for _, h := range []string{"Authorization", "Cookie", "X-CSRF-Token", "Idempotency-Key", modules.TaskAuthorizationHeader, modules.ContextHeader, modules.PublicStepHeader} {
		if v := r.Header.Get(h); v != "" {
			inner.Header.Set(h, v)
		}
	}
	if params.Arguments.IdempotencyKey != "" {
		if !slices.Contains(t.Transfer.Arguments, "idempotency_key") {
			rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "idempotency_key is not allowed for this operation"})
			return
		}
		inner.Header.Set("Idempotency-Key", params.Arguments.IdempotencyKey)
	}
	for key, value := range params.Arguments.Headers {
		allowed := false
		for _, name := range t.Transfer.Headers {
			if strings.EqualFold(key, name) {
				allowed = true
			}
		}
		if !allowed || strings.EqualFold(key, "Authorization") || strings.EqualFold(key, "Host") {
			rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "header is not allowed for this operation"})
			return
		}
		inner.Header.Set(key, value)
	}
	if params.Arguments.ContextToken != "" {
		inner.Header.Set(modules.ContextHeader, params.Arguments.ContextToken)
	}
	if body != nil {
		inner.Header.Set("Content-Type", "application/json")
	}
	if t.Name == "getInvoicePdf" {
		inner.Header.Set("Accept", "application/pdf")
	}
	rec := httptest.NewRecorder()
	a.Handler().ServeHTTP(rec, inner)
	text := rec.Body.String()
	result := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": rec.Code >= http.StatusBadRequest,
	}
	var structured any
	if json.Unmarshal(rec.Body.Bytes(), &structured) == nil {
		if obj, ok := structured.(map[string]any); ok {
			result["structuredContent"] = obj
		} else {
			result["structuredContent"] = map[string]any{"result": structured}
		}
	}
	rpcReply(w, req.ID, result, nil)
}
