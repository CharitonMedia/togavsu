package modulekit

import (
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"strings"
)

const openAPIDiscoveryPath = "/api/openapi.json"

// API is a module's HTTP route table. Handler serves those routes and
// /api/openapi.json from the same list, so MCP discovery and invocation stay aligned.
type API struct {
	module  string
	title   string
	version string
	mux     *http.ServeMux
	routes  []apiRoute
}

type apiRoute struct {
	method, path, operationID, summary string
	bodySchema                         map[string]any
}

// NewAPI starts an empty route table for module.
func NewAPI(module string) *API {
	return &API{module: module, title: module + " module API", version: "1.0.0", mux: http.NewServeMux()}
}

// SetInfo sets the OpenAPI info title and version. Empty values keep the defaults.
func (a *API) SetInfo(title, version string) {
	if title != "" {
		a.title = title
	}
	if version != "" {
		a.version = version
	}
}

// Handle registers one context-token operation on method and path.
// POST, PUT and PATCH operations advertise a JSON object requestBody so MCP
// sends the caller's body. Use HandleJSON to declare a schema.
func (a *API) Handle(method, path, operationID, summary string, h http.HandlerFunc) {
	a.handle(method, path, operationID, summary, nil, h)
}

// HandleJSON registers a write operation and the JSON schema of its request body.
func (a *API) HandleJSON(method, path, operationID, summary string, schema map[string]any, h http.HandlerFunc) {
	if schema == nil {
		schema = map[string]any{"type": "object"}
	}
	a.handle(method, path, operationID, summary, schema, h)
}

func (a *API) handle(method, path, operationID, summary string, schema map[string]any, h http.HandlerFunc) {
	if a.mux == nil {
		a.mux = http.NewServeMux()
	}
	method = strings.ToUpper(method)
	if reservedDiscoveryPath(path) {
		panic("modulekit: GET /api/openapi.json is reserved for discovery")
	}
	if schema == nil && writeMethod(method) {
		schema = map[string]any{"type": "object"}
	}
	a.routes = append(a.routes, apiRoute{method: method, path: path, operationID: operationID, summary: summary, bodySchema: schema})
	a.mux.HandleFunc(method+" "+path, h)
}

func writeMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		return true
	}
	return false
}

// reservedDiscoveryPath reports a path that resolves to GET /api/openapi.json
// after URL-unescaping and path.Clean, including encoded or dotted equivalents.
func reservedDiscoveryPath(p string) bool {
	return canonicalAPIPath(p) == openAPIDiscoveryPath
}

func canonicalAPIPath(p string) string {
	for {
		unescaped, err := url.PathUnescape(p)
		if err != nil || unescaped == p {
			break
		}
		p = unescaped
	}
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return path.Clean(p)
}

// Handler serves the registered routes, the OpenAPI document built from them,
// HTTP 405 with Allow on a mounted path, and a structured unsupported_operation
// answer only when no registered route matches the path.
func (a *API) Handler() http.Handler {
	if a.mux == nil {
		a.mux = http.NewServeMux()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// net/http already decoded r.URL.Path once. Match the reserved
		// discovery path on that decoded value so a second unescape or
		// path.Clean cannot intercept encoded {id} values such as
		// "%6fpenapi.json" or "draft/../openapi.json".
		if r.URL.Path == openAPIDiscoveryPath {
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write(a.openAPI())
				return
			}
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		if _, pattern := a.mux.Handler(r); pattern == "" && !a.pathMounted(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "unsupported_operation", "status": http.StatusNotFound,
				"message": "The module listed this operation but did not serve its route.",
			})
			return
		}
		a.mux.ServeHTTP(w, r)
	})
}

// pathMounted reports whether any method is registered for r's path, so a wrong
// method can keep the mux 405 and Allow header.
func (a *API) pathMounted(r *http.Request) bool {
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions} {
		if method == r.Method {
			continue
		}
		probe := r.Clone(r.Context())
		probe.Method = method
		if _, pattern := a.mux.Handler(probe); pattern != "" {
			return true
		}
	}
	return false
}

func (a *API) openAPI() []byte {
	paths := map[string]map[string]any{}
	for _, rt := range a.routes {
		item := paths[rt.path]
		if item == nil {
			item = map[string]any{}
			paths[rt.path] = item
		}
		op := map[string]any{"operationId": rt.operationID, "summary": rt.summary}
		var params []map[string]any
		for _, seg := range strings.Split(rt.path, "/") {
			if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
				params = append(params, map[string]any{
					"name": strings.Trim(seg, "{}"), "in": "path", "required": true,
					"schema": map[string]any{"type": "string"},
				})
			}
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		if rt.bodySchema != nil {
			op["requestBody"] = map[string]any{
				"required": true,
				"content": map[string]any{
					"application/json": map[string]any{"schema": rt.bodySchema},
				},
			}
		}
		item[strings.ToLower(rt.method)] = op
	}
	paths[openAPIDiscoveryPath] = map[string]any{
		"get": map[string]any{"operationId": "getOpenAPI", "security": []any{}},
	}
	doc := map[string]any{
		"openapi":  "3.1.0",
		"info":     map[string]any{"title": a.title, "version": a.version},
		"servers":  []map[string]any{{"url": "/m/" + a.module}},
		"security": []map[string][]string{{"contextToken": {}}},
		"components": map[string]any{"securitySchemes": map[string]any{
			"contextToken": map[string]any{"type": "apiKey", "in": "header", "name": "X-Togavsu-Context-Token"},
		}},
		"paths": paths,
	}
	b, _ := json.Marshal(doc)
	return b
}
