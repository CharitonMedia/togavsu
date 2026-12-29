package core

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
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
		Body      struct {
			Encoding  string `json:"encoding"`
			MediaType string `json:"media_type"`
			Multipart map[string]struct {
				Encoding  string `json:"encoding"`
				MediaType string `json:"media_type"`
				Argument  string `json:"argument"`
			} `json:"multipart"`
		} `json:"body"`
		Result struct {
			Encoding   string            `json:"encoding"`
			MediaType  string            `json:"media_type"`
			MediaTypes map[string]string `json:"media_types"`
		} `json:"result"`
	} `json:"transfer"`
	Name             string              `json:"name"`
	Description      string              `json:"description,omitempty"`
	Method           string              `json:"method"`
	Path             string              `json:"path"`
	Scopes           []string            `json:"scopes"`
	ViewScopes       map[string][]string `json:"view_scopes,omitempty"`
	RecordTypeScopes map[string][]string `json:"record_type_scopes,omitempty"`
	Roles            []string            `json:"roles"`
	Delegation       string              `json:"module_delegation,omitempty"`
	segs             []string
}

// requiredScopes uses the trusted contract's scope for a specialized list view.
func (t tool) requiredScopes(r *http.Request) []string {
	if scopes, ok := t.ViewScopes[r.URL.Query().Get("view")]; ok {
		return scopes
	}
	return t.Scopes
}

// binaryResult reports whether the contract sends a successful answer with
// this media type as base64. A download is bytes whatever media type its file
// was stored with, a file labeled application/json too. Only an operation whose
// contract allows any media type (an inbound webhook's reply) sends a JSON or
// text answer as it came. The caller sends every error as JSON.
func (t tool) binaryResult(contentType string) bool {
	media, _, _ := strings.Cut(contentType, ";")
	media = strings.ToLower(strings.TrimSpace(media))
	switch t.Transfer.Result.Encoding {
	case "base64":
		if strings.Contains(t.Transfer.Result.MediaType, "*") {
			return media != "application/json" && media != "application/problem+json" && !strings.HasPrefix(media, "text/")
		}
		return true
	case "per_media_type":
		return t.Transfer.Result.MediaTypes[media] == "base64"
	}
	return false
}

// toolProblem answers a tool call with a problem the handler didn't write.
func toolProblem(w http.ResponseWriter, id json.RawMessage, status int, code, msg string) {
	text, _ := json.Marshal(map[string]any{"code": code, "status": status, "message": msg})
	var problem map[string]any
	_ = json.Unmarshal(text, &problem)
	rpcReply(w, id, map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(text)}},
		"isError":           true,
		"structuredContent": problem,
	}, nil)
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

func (req *rpcReq) invalidParams(w http.ResponseWriter, message string) {
	rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: message})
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

// mcpBodyMax caps a JSON-RPC request.
const mcpBodyMax = 4 << 20

// mcp serves JSON-RPC 2.0 over HTTP POST. Every tools/call is dispatched through the
// same /api/v1 handler with the caller's credentials, so roles, scopes, client scope
// and redaction apply exactly as they do to the API.
func (a *App) mcp(w http.ResponseWriter, r *http.Request) {
	var req rpcReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, mcpBodyMax)).Decode(&req); err != nil || req.JSONRPC != "2.0" || req.Method == "" {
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
		r, release := a.mcpRelinkRead(w, r, req.ID)
		if r == nil {
			return
		}
		defer release()
		tools := a.listTools(caller)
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

// mcpRelinkRead holds the shared gate for discovery and calls that need it.
// It writes a problem and returns a nil request when the gate refuses entry.
func (a *App) mcpRelinkRead(w http.ResponseWriter, r *http.Request, id json.RawMessage) (*http.Request, func()) {
	if a.ext == nil {
		return r, func() {}
	}
	ctx, release, err := a.ext.Modules.Schemas().EnterRelinkGate(r.Context(), false)
	if err != nil {
		toolProblem(w, id, http.StatusServiceUnavailable, domain.CodeMergePending, err.Error())
		return nil, nil
	}
	return r.WithContext(ctx), release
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
		if err == nil && c.Principal.MustChangePassword {
			err = errPasswordChange()
		}
		p := c.Principal
		if p.Scopes == nil {
			p.Scopes = c.Scopes // the token's grants, so tools/list knows what it may run
		}
		return p, err
	}
	return a.principal(r)
}

// toolVisible keeps explicitly nondelegable operations out of module
// discovery and omits scoped per-record tools from unqualified discovery.
func toolVisible(t tool, p domain.Principal) bool {
	if t.Delegation != "none" {
		return true
	}
	if p.UserID.IsZero() || (p.Source != domain.SourceUI && p.Source != domain.SourceAPIToken) ||
		!slices.ContainsFunc(t.Roles, func(role string) bool { return p.HasRole(domain.Role(role)) }) {
		return false
	}
	if p.Source == domain.SourceUI {
		return true
	}
	for _, scope := range t.Scopes {
		if !slices.Contains(p.Scopes, scope) {
			return false
		}
	}
	for _, scopes := range t.RecordTypeScopes {
		missing := slices.ContainsFunc(scopes, func(scope string) bool { return !slices.Contains(p.Scopes, scope) })
		if !missing {
			return true
		}
	}
	return len(t.RecordTypeScopes) == 0
}

func (a *App) listTools(p domain.Principal) []map[string]any {
	var out []map[string]any
	for _, t := range a.tools {
		if !toolVisible(t, p) || !a.mounted(t) {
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
		}
		if t.Delegation != "none" {
			properties["context_token"] = map[string]any{"type": "string"}
		}
		if slices.Contains(t.Transfer.Arguments, "idempotency_key") {
			properties["idempotency_key"] = map[string]any{"type": "string", "maxLength": domain.IdempotencyKeyMaxChars}
		}
		if slices.Contains(t.Transfer.Arguments, "body_base64") {
			properties["body_base64"] = map[string]any{"type": "string", "contentEncoding": "base64"}
		}
		if slices.Contains(t.Transfer.Arguments, "file_base64") {
			properties["file_base64"] = map[string]any{"type": "string", "contentEncoding": "base64"}
			properties["file_name"] = map[string]any{"type": "string"}
			properties["media_type"] = map[string]any{"type": "string"}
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
		req.invalidParams(w, "invalid tool arguments")
		return
	}
	if !slices.ContainsFunc(a.tools, func(c tool) bool { return c.Name == named.Name }) {
		r, release := a.mcpRelinkRead(w, r, req.ID)
		if r == nil {
			return
		}
		defer release()
		if seesModuleTools(caller) {
			if mt, deploys, ok := a.findModuleTool(r.Context(), named.Name); ok {
				a.callModuleTool(w, r, req, mt, deploys, named.Arguments)
				return
			}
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
			BodyBase64     *string           `json:"body_base64"`
			FileBase64     *string           `json:"file_base64"`
			FileName       string            `json:"file_name"`
			MediaType      string            `json:"media_type"`
		} `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		req.invalidParams(w, "invalid tool arguments")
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
		req.invalidParams(w, "unknown tool")
		return
	}
	path := t.Path
	for _, s := range t.segs {
		if strings.HasPrefix(s, "{") {
			v := params.Arguments.Path[strings.Trim(s, "{}")]
			if v == "" {
				req.invalidParams(w, "missing path argument "+s)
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
	ctype := "application/json"
	if len(params.Arguments.Body) > 0 && string(params.Arguments.Body) != "null" {
		body = params.Arguments.Body
	}
	if params.Arguments.BodyBase64 != nil {
		if !slices.Contains(t.Transfer.Arguments, "body_base64") {
			req.invalidParams(w, "body_base64 is not allowed for this operation")
			return
		}
		if body != nil {
			req.invalidParams(w, "send body or body_base64, not both")
			return
		}
		raw, err := base64.StdEncoding.DecodeString(*params.Arguments.BodyBase64)
		if err != nil {
			req.invalidParams(w, "body_base64 is not valid base64")
			return
		}
		body = raw
		ctype = t.Transfer.Body.MediaType
		if ctype == "" || strings.Contains(ctype, "*") {
			ctype = "application/octet-stream"
		}
	}
	if params.Arguments.FileBase64 != nil {
		if !slices.Contains(t.Transfer.Arguments, "file_base64") {
			rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "file_base64 is not allowed for this operation"})
			return
		}
		raw, err := base64.StdEncoding.DecodeString(*params.Arguments.FileBase64)
		if err != nil {
			rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "file_base64 is not valid base64"})
			return
		}
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		var fields struct {
			Text   string `json:"text"`
			FileID string `json:"file_id"`
		}
		if len(body) > 0 {
			_ = json.Unmarshal(body, &fields)
		}
		if fields.Text != "" {
			_ = mw.WriteField("text", fields.Text)
		}
		if fields.FileID != "" {
			_ = mw.WriteField("file_id", fields.FileID)
		}
		name, media := captureUploadName(raw)
		if params.Arguments.FileName != "" {
			name = params.Arguments.FileName
		}
		if params.Arguments.MediaType != "" {
			media = params.Arguments.MediaType
		}
		hdr := textproto.MIMEHeader{}
		hdr.Set("Content-Disposition", `form-data; name="file"; filename="`+name+`"`)
		hdr.Set("Content-Type", media)
		part, err := mw.CreatePart(hdr)
		if err != nil {
			rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "invalid tool arguments"})
			return
		}
		if _, err := part.Write(raw); err != nil {
			rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "invalid tool arguments"})
			return
		}
		if err := mw.Close(); err != nil {
			rpcReply(w, req.ID, nil, &rpcErr{Code: -32602, Message: "invalid tool arguments"})
			return
		}
		body = buf.Bytes()
		ctype = mw.FormDataContentType()
	}
	// Fresh caller memo: the /mcp POST may already have a memo poisoned by the
	// password-change gate's authenticate of path /mcp (not a contract route).
	inner, err := http.NewRequestWithContext(context.WithValue(r.Context(), callerKey{}, &callerMemo{}), t.Method, path, bytes.NewReader(body))
	if err != nil {
		req.invalidParams(w, "invalid tool arguments")
		return
	}
	// Recovery uses the same allowlist as REST. Merge writes acquire the exclusive
	// gate inside the REST handler, and other tools enter the shared gate here.
	if !mergeRecoveryRoute(inner) && !a.relinkWriteRoute(inner) {
		var release func()
		inner, release = a.mcpRelinkRead(w, inner, req.ID)
		if inner == nil {
			return
		}
		defer release()
	}
	for _, h := range []string{"Authorization", "Cookie", "X-CSRF-Token", "Idempotency-Key", modules.TaskAuthorizationHeader, modules.ContextHeader, modules.PublicStepHeader} {
		if v := r.Header.Get(h); v != "" {
			inner.Header.Set(h, v)
		}
	}
	if params.Arguments.IdempotencyKey != "" {
		if !slices.Contains(t.Transfer.Arguments, "idempotency_key") {
			req.invalidParams(w, "idempotency_key is not allowed for this operation")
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
			req.invalidParams(w, "header is not allowed for this operation")
			return
		}
		inner.Header.Set(key, value)
	}
	if params.Arguments.ContextToken != "" {
		inner.Header.Set(modules.ContextHeader, params.Arguments.ContextToken)
	}
	if body != nil {
		inner.Header.Set("Content-Type", ctype)
	}
	if t.Name == "getInvoicePdf" {
		inner.Header.Set("Accept", "application/pdf")
	}
	var share *shareLimit
	if t.Name == "downloadFileShareLink" {
		// Opening a share link uses it up. A file too big for /mcp is refused
		// in the same transaction that would take the link, so the link still
		// works outside /mcp.
		share = &shareLimit{max: mcpBinaryLimit}
		inner = inner.WithContext(context.WithValue(inner.Context(), shareLimitKey{}, share))
	}
	rec := newToolRecorder(t)
	var requested *byteRange
	if t.takesRange() && inner.Header.Get("Range") != "" {
		part, err := parseByteRange(inner.Header.Get("Range"))
		if err != nil {
			toolProblem(w, req.ID, http.StatusBadRequest, "validation_failed", err.Error())
			return
		}
		requested = &part
	}
	if t.Name != "downloadBackup" {
		rec.requested = requested
	}

	if t.Name == "createFileArchive" {
		rec.digest = sha256.New()
	}
	aborted := serveCapped(a.Handler(), rec, inner)
	if share != nil && share.refused {
		toolProblem(w, req.ID, http.StatusRequestEntityTooLarge, "response_too_large",
			"This file is over the 16 MiB limit for /mcp. The link was not used, so it still works outside /mcp.")
		return
	}
	if rec.over {
		message := "This answer is over the 16 MiB limit for /mcp."
		if t.takesRange() {
			message += " Fetch it in parts using a Range header, such as bytes=0-8388607."
		}
		toolProblem(w, req.ID, http.StatusRequestEntityTooLarge, "response_too_large", message)
		return
	}
	binary := rec.Code < http.StatusBadRequest && t.binaryResult(rec.Header().Get("Content-Type"))
	if aborted || binary && rec.incomplete() {
		toolProblem(w, req.ID, http.StatusBadGateway, "response_incomplete",
			"The answer ended before all of its bytes arrived. Call again.")
		return
	}
	if binary {
		meta := map[string]any{"media_type": rec.Header().Get("Content-Type"), "bytes": len(rec.data)}
		contentRange := rec.Header().Get("Content-Range")
		if contentRange != "" {
			meta["content_range"] = contentRange
		}
		switch {
		case rec.requested != nil:
			part, ok := rec.requested.within(rec.written)
			if !ok {
				toolProblem(w, req.ID, http.StatusRequestedRangeNotSatisfiable, "range_not_satisfiable",
					fmt.Sprintf("The file has %d bytes. Start the range before the end of the file.", rec.written))
				return
			}
			meta["content_range"], meta["total_bytes"] = part.contentRange(rec.written), rec.written
		case t.takesRange():
			total := rec.written
			if contentRange != "" {
				_, total, _ = parseContentRange(contentRange)
			}
			meta["total_bytes"] = total
		}
		if rec.digest != nil {
			meta["checksum"] = hex.EncodeToString(rec.digest.Sum(nil))
		}
		rpcBinaryReply(w, req.ID, rec.data, meta)
		return
	}
	text := string(rec.data)
	result := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": rec.Code >= http.StatusBadRequest,
	}
	var structured any
	if json.Unmarshal(rec.data, &structured) == nil {
		if obj, ok := structured.(map[string]any); ok {
			result["structuredContent"] = obj
		} else {
			result["structuredContent"] = map[string]any{"result": structured}
		}
	}
	rpcReply(w, req.ID, result, nil)
}

// captureUploadName gives a capture upload a name and media type the reader can route.
// The bytes are not named upload and are not left as application/octet-stream.
func captureUploadName(data []byte) (string, string) {
	switch {
	case bytes.HasPrefix(data, []byte("%PDF")):
		return "upload.pdf", "application/pdf"
	case bytes.HasPrefix(data, []byte("\x89PNG")):
		return "upload.png", "image/png"
	case bytes.HasPrefix(data, []byte("\xff\xd8\xff")):
		return "upload.jpg", "image/jpeg"
	case bytes.HasPrefix(data, []byte("PK")):
		return zipUploadName(data)
	case bytes.HasPrefix(data, []byte("GIF8")):
		return "upload.gif", "image/gif"
	case bytes.HasPrefix(data, []byte("II*\x00")), bytes.HasPrefix(data, []byte("MM\x00*")):
		return "upload.tiff", "image/tiff"
	case bytes.HasPrefix(data, []byte("RIFF")) && bytes.Contains(data, []byte("WEBP")):
		return "upload.webp", "image/webp"
	case bytes.Contains(data, []byte("BEGIN:VCARD")):
		return "upload.vcf", "text/vcard"
	default:
		return "upload.bin", "application/octet-stream"
	}
}

func zipUploadName(data []byte) (string, string) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "upload.bin", "application/octet-stream"
	}
	for _, f := range zr.File {
		switch f.Name {
		case "word/document.xml":
			return "upload.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
		case "content.xml":
			return "upload.odt", "application/vnd.oasis.opendocument.text"
		}
		if strings.HasPrefix(f.Name, "xl/") {
			return "upload.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
		}
	}
	return "upload.bin", "application/octet-stream"
}
