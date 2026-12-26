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
