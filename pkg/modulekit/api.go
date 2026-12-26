package modulekit

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
)

// API is a module's HTTP route table. Handler serves those routes and
// /api/openapi.json from the same list, so MCP discovery and invocation stay aligned.
type API struct {
	module string
	mux    *http.ServeMux
	routes []apiRoute
}

type apiRoute struct {
	method, path, operationID, summary string
}

// NewAPI starts an empty route table for module.
func NewAPI(module string) *API {
	return &API{module: module, mux: http.NewServeMux()}
}

// Handle registers one context-token operation on method and path.
func (a *API) Handle(method, path, operationID, summary string, h http.HandlerFunc) {
	if a.mux == nil {
		a.mux = http.NewServeMux()
	}
	method = strings.ToUpper(method)
	a.routes = append(a.routes, apiRoute{method: method, path: path, operationID: operationID, summary: summary})
	a.mux.HandleFunc(method+" "+path, h)
}

// Handler serves the registered routes, the OpenAPI document built from them,
// and a structured unsupported_operation answer for any other path.
func (a *API) Handler() http.Handler {
	if a.mux == nil {
		a.mux = http.NewServeMux()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/openapi.json" && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(a.openAPI())
			return
		}
		rec := httptest.NewRecorder()
		a.mux.ServeHTTP(rec, r)
		if rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed {
			trim := strings.TrimSpace(rec.Body.String())
			if trim == "404 page not found" || trim == "Method Not Allowed" || trim == "Not Found" {
				code := rec.Code
				msg := "The module listed this operation but did not serve its route."
				if code == http.StatusMethodNotAllowed {
					msg = "The module did not serve that method on its route."
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(code)
				_ = json.NewEncoder(w).Encode(map[string]any{"code": "unsupported_operation", "status": code, "message": msg})
				return
			}
		}
		for k, vs := range rec.Header() {
			w.Header()[k] = vs
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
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
		item[strings.ToLower(rt.method)] = op
	}
	doc := map[string]any{
		"openapi":  "3.1.0",
		"servers":  []map[string]any{{"url": "/m/" + a.module}},
		"security": []map[string][]string{{"contextToken": {}}},
		"components": map[string]any{"securitySchemes": map[string]any{
			"contextToken": map[string]any{"type": "apiKey", "in": "header", "name": "X-Togavsu-Context-Token"},
		}},
		"paths": paths,
	}
	if paths["/api/openapi.json"] == nil {
		paths["/api/openapi.json"] = map[string]any{
			"get": map[string]any{"operationId": "getOpenAPI", "security": []any{}},
		}
	}
	b, _ := json.Marshal(doc)
	return b
}
