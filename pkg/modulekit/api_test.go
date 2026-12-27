package modulekit_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/pkg/modulekit"
)

func TestModuleAPIRegistryServesOpenAPIFromTheSameRoutes(t *testing.T) {
	api := modulekit.NewAPI("notes")
	api.Handle("GET", "/api/notes", "listNotes", "List notes", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[]}`))
	})
	api.Handle("GET", "/api/notes/{id}", "getNote", "Read a note", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"` + r.PathValue("id") + `"}`))
	})
	h := api.Handler()

	oa := httptest.NewRecorder()
	h.ServeHTTP(oa, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if oa.Code != http.StatusOK {
		t.Fatalf("openapi: %d %s", oa.Code, oa.Body.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(oa.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	paths, _ := doc["paths"].(map[string]any)
	if _, ok := paths["/api/notes"]; !ok {
		t.Fatalf("openapi omitted a registered route: %s", oa.Body.String())
	}

	ok := httptest.NewRecorder()
	h.ServeHTTP(ok, httptest.NewRequest(http.MethodGet, "/api/notes", nil))
	if ok.Code != http.StatusOK || !strings.Contains(ok.Body.String(), `"data"`) {
		t.Fatalf("listed route: %d %s", ok.Code, ok.Body.String())
	}

	missing := httptest.NewRecorder()
	h.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/api/missing", nil))
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"unsupported_operation"`) {
		t.Fatalf("unregistered route: %d %s", missing.Code, missing.Body.String())
	}
}

func TestModuleAPIHandlerNotFoundIsNotARoutingMiss(t *testing.T) {
	api := modulekit.NewAPI("notes")
	api.Handle("GET", "/api/notes/{id}", "getNote", "Read a note", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	h := api.Handler()

	missing := httptest.NewRecorder()
	h.ServeHTTP(missing, httptest.NewRequest(http.MethodGet, "/api/notes/missing", nil))
	if missing.Code != http.StatusNotFound {
		t.Fatalf("mounted handler NotFound status: %d %s", missing.Code, missing.Body.String())
	}
	if strings.Contains(missing.Body.String(), "unsupported_operation") {
		t.Fatalf("mounted handler NotFound was classified as a routing miss: %s", missing.Body.String())
	}
	if strings.TrimSpace(missing.Body.String()) != "404 page not found" {
		t.Fatalf("mounted handler NotFound body was rewritten: %q", missing.Body.String())
	}

	unserved := httptest.NewRecorder()
	h.ServeHTTP(unserved, httptest.NewRequest(http.MethodGet, "/api/missing", nil))
	if unserved.Code != http.StatusNotFound || !strings.Contains(unserved.Body.String(), `"code":"unsupported_operation"`) {
		t.Fatalf("unserved route: %d %s", unserved.Code, unserved.Body.String())
	}
}

func TestModuleAPIWriteDeclaresJSONRequestBody(t *testing.T) {
	api := modulekit.NewAPI("notes")
	api.HandleJSON("POST", "/api/notes", "createNote", "Add a note", map[string]any{
		"type": "object", "required": []any{"text"},
		"properties": map[string]any{"text": map[string]any{"type": "string"}},
	}, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Text == "" {
			http.Error(w, "missing text", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"n1","text":"` + in.Text + `"}`))
	})
	h := api.Handler()

	oa := httptest.NewRecorder()
	h.ServeHTTP(oa, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	var doc map[string]any
	if err := json.Unmarshal(oa.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	paths, _ := doc["paths"].(map[string]any)
	notes, _ := paths["/api/notes"].(map[string]any)
	post, _ := notes["post"].(map[string]any)
	body, _ := post["requestBody"].(map[string]any)
	if body == nil {
		t.Fatalf("write operation omitted requestBody: %s", oa.Body.String())
	}
	content, _ := body["content"].(map[string]any)
	jsonBody, _ := content["application/json"].(map[string]any)
	if jsonBody == nil || jsonBody["schema"] == nil {
		t.Fatalf("write operation omitted a JSON body schema: %s", oa.Body.String())
	}

	created := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/notes", strings.NewReader(`{"text":"call the clerk"}`))
	req.Header.Set("Content-Type", "application/json")
	h.ServeHTTP(created, req)
	if created.Code != http.StatusCreated || !strings.Contains(created.Body.String(), `"text":"call the clerk"`) {
		t.Fatalf("direct HTTP createNote: %d %s", created.Code, created.Body.String())
	}
}

func TestModuleAPIOpenAPIHasInfoAndReservesDiscoveryPath(t *testing.T) {
	api := modulekit.NewAPI("notes")
	api.SetInfo("Notes module", "2.0.0")
	api.Handle("GET", "/api/notes", "listNotes", "List notes", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := api.Handler()

	oa := httptest.NewRecorder()
	h.ServeHTTP(oa, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	var doc map[string]any
	if err := json.Unmarshal(oa.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["openapi"] != "3.1.0" {
		t.Fatalf("openapi version: %v", doc["openapi"])
	}
	info, _ := doc["info"].(map[string]any)
	if info["title"] != "Notes module" || info["version"] != "2.0.0" {
		t.Fatalf("openapi info: %#v", info)
	}

	defer func() {
		if recover() == nil {
			t.Fatal("registering GET /api/openapi.json was allowed")
		}
	}()
	api.Handle("GET", "/api/openapi.json", "getOpenAPI", "Shadow discovery", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"shadow":true}`))
	})
}

func TestModuleAPIWrongMethodKeepsAllow(t *testing.T) {
	api := modulekit.NewAPI("notes")
	api.Handle("GET", "/api/notes", "listNotes", "List notes", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := api.Handler()

	wrong := httptest.NewRecorder()
	h.ServeHTTP(wrong, httptest.NewRequest(http.MethodDelete, "/api/notes", nil))
	if wrong.Code != http.StatusMethodNotAllowed {
		t.Fatalf("wrong method: %d %s", wrong.Code, wrong.Body.String())
	}
	if allow := wrong.Header().Get("Allow"); !strings.Contains(allow, "GET") {
		t.Fatalf("wrong method dropped Allow: %q", allow)
	}
	if strings.Contains(wrong.Body.String(), "unsupported_operation") {
		t.Fatalf("mounted path wrong method was classified as a routing miss: %s", wrong.Body.String())
	}
}

func TestModuleAPIDiscoveryWrongMethodKeepsAllow(t *testing.T) {
	api := modulekit.NewAPI("notes")
	api.Handle("GET", "/api/notes", "listNotes", "List notes", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := api.Handler()

	wrong := httptest.NewRecorder()
	h.ServeHTTP(wrong, httptest.NewRequest(http.MethodDelete, "/api/openapi.json", nil))
	if wrong.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /api/openapi.json: %d %s", wrong.Code, wrong.Body.String())
	}
	allow := wrong.Header().Get("Allow")
	if !strings.Contains(allow, "GET") || !strings.Contains(allow, "HEAD") {
		t.Fatalf("DELETE /api/openapi.json dropped Allow: %q body %s", allow, wrong.Body.String())
	}
	if strings.Contains(wrong.Body.String(), "unsupported_operation") {
		t.Fatalf("discovery wrong method was classified as a routing miss: %s", wrong.Body.String())
	}
}

func TestModuleAPIRejectsEquivalentDiscoveryPath(t *testing.T) {
	for _, path := range []string{"/api/%6fpenapi.json", "/api//openapi.json", "/api/./openapi.json"} {
		t.Run(path, func(t *testing.T) {
			api := modulekit.NewAPI("notes")
			defer func() {
				if recover() == nil {
					t.Fatalf("registering GET %s was allowed", path)
				}
			}()
			api.Handle("GET", path, "getOpenAPI", "Shadow discovery", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"shadow":true}`))
			})
		})
	}
}

func TestModuleAPIDiscoveryPathDoesNotDoubleDecodeIDs(t *testing.T) {
	api := modulekit.NewAPI("notes")
	api.Handle("GET", "/api/{id}", "getByID", "Read by id", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"` + r.PathValue("id") + `"}`))
	})
	h := api.Handler()

	plain := httptest.NewRecorder()
	h.ServeHTTP(plain, httptest.NewRequest(http.MethodGet, "/api/openapi.json", nil))
	if plain.Code != http.StatusOK || !strings.Contains(plain.Body.String(), `"openapi"`) {
		t.Fatalf("GET /api/openapi.json: %d %s", plain.Code, plain.Body.String())
	}

	wrong := httptest.NewRecorder()
	h.ServeHTTP(wrong, httptest.NewRequest(http.MethodDelete, "/api/openapi.json", nil))
	if wrong.Code != http.StatusMethodNotAllowed {
		t.Fatalf("DELETE /api/openapi.json: %d %s", wrong.Code, wrong.Body.String())
	}
	allow := wrong.Header().Get("Allow")
	if !strings.Contains(allow, "GET") || !strings.Contains(allow, "HEAD") {
		t.Fatalf("DELETE /api/openapi.json dropped Allow: %q body %s", allow, wrong.Body.String())
	}

	encoded := httptest.NewRecorder()
	h.ServeHTTP(encoded, httptest.NewRequest(http.MethodGet, "/api/%6fpenapi.json", nil))
	if encoded.Code != http.StatusOK || !strings.Contains(encoded.Body.String(), `"openapi"`) {
		t.Fatalf("GET /api/%%6fpenapi.json: %d %s", encoded.Code, encoded.Body.String())
	}

	doubleEncoded := httptest.NewRecorder()
	h.ServeHTTP(doubleEncoded, httptest.NewRequest(http.MethodGet, "/api/%256fpenapi.json", nil))
	if doubleEncoded.Code != http.StatusOK || !strings.Contains(doubleEncoded.Body.String(), `"id":"%6fpenapi.json"`) {
		t.Fatalf("GET /api/%%256fpenapi.json: %d %s", doubleEncoded.Code, doubleEncoded.Body.String())
	}

	encodedSlash := httptest.NewRecorder()
	h.ServeHTTP(encodedSlash, httptest.NewRequest(http.MethodGet, "/api/draft%2F..%2Fopenapi.json", nil))
	if encodedSlash.Code != http.StatusOK || !strings.Contains(encodedSlash.Body.String(), `"id":"draft/../openapi.json"`) {
		t.Fatalf("GET /api/draft%%2F..%%2Fopenapi.json: %d %s", encodedSlash.Code, encodedSlash.Body.String())
	}
}
