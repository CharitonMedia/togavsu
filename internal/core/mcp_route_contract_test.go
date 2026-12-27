package core

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestBareMuxAnswerDetectsPlain404And405(t *testing.T) {
	if !bareMuxAnswer(http.StatusNotFound, []byte("404 page not found\n")) {
		t.Fatal("plain mux 404 was not treated as a bare answer")
	}
	if !bareMuxAnswer(http.StatusMethodNotAllowed, []byte("Method Not Allowed\n")) {
		t.Fatal("plain mux 405 was not treated as a bare answer")
	}
	if bareMuxAnswer(http.StatusNotFound, []byte(`{"code":"not_found","message":"note not found"}`)) {
		t.Fatal("a JSON not_found was treated as a bare mux answer")
	}
	if bareMuxAnswer(http.StatusForbidden, []byte("forbidden")) {
		t.Fatal("a 403 was treated as a bare mux answer")
	}
	if bareMuxAnswer(http.StatusNotFound, []byte("note not found")) {
		t.Fatal("a module's own text 404 was treated as a bare mux answer")
	}
}

func TestModuleResultRewritesBare404ToUnsupportedOperation(t *testing.T) {
	res := moduleResult(http.MethodGet, http.StatusNotFound, http.Header{"Content-Type": []string{"application/json"}}, []byte(`{"code":"unsupported_operation","status":404,"message":"The module listed this operation but did not serve its route."}`))
	if res["isError"] != true {
		t.Fatalf("routing miss was not an error: %#v", res)
	}
	raw, _ := json.Marshal(res["structuredContent"])
	if !strings.Contains(string(raw), `"code":"unsupported_operation"`) {
		t.Fatalf("routing miss lost unsupported_operation: %s", raw)
	}
	if strings.Contains(string(raw), "404 page not found") {
		t.Fatalf("routing miss leaked mux text: %s", raw)
	}
}

func TestModuleResultKeepsUnsupportedOperationSignal(t *testing.T) {
	res := moduleResult(http.MethodGet, http.StatusNotFound, http.Header{"Content-Type": []string{"application/json"}}, []byte(`{"code":"unsupported_operation","status":404,"message":"The module listed this operation but did not serve its route."}`))
	if res["isError"] != true {
		t.Fatalf("routing miss was not an error: %#v", res)
	}
	raw, _ := json.Marshal(res["structuredContent"])
	if !strings.Contains(string(raw), `"code":"unsupported_operation"`) {
		t.Fatalf("routing miss lost unsupported_operation: %s", raw)
	}
}

func TestModuleResultKeepsMountedHandlerNotFound(t *testing.T) {
	res := moduleResult(http.MethodGet, http.StatusNotFound, http.Header{"Content-Type": []string{"text/plain; charset=utf-8"}}, []byte("404 page not found\n"))
	if res["isError"] != true {
		t.Fatalf("handler NotFound was not an error: %#v", res)
	}
	raw, _ := json.Marshal(res["structuredContent"])
	if strings.Contains(string(raw), "unsupported_operation") {
		t.Fatalf("mounted handler NotFound was classified as a routing miss: %s", raw)
	}
	if !strings.Contains(string(raw), `"code":"not_found"`) {
		t.Fatalf("mounted handler NotFound was not not_found: %s", raw)
	}
}

func TestModuleResultKeepsJSONNotFoundAndPrerequisite(t *testing.T) {
	missing := moduleResult(http.MethodGet, http.StatusNotFound, http.Header{"Content-Type": []string{"application/json"}}, []byte(`{"code":"not_found","message":"note not found"}`))
	raw, _ := json.Marshal(missing["structuredContent"])
	if !strings.Contains(string(raw), `"code":"not_found"`) {
		t.Fatalf("JSON not_found was rewritten: %s", raw)
	}
	prereq := moduleResult(http.MethodGet, http.StatusForbidden, http.Header{"Content-Type": []string{"application/json"}}, []byte(`{"code":"forbidden","message":"modules:read required"}`))
	raw, _ = json.Marshal(prereq["structuredContent"])
	if !strings.Contains(string(raw), `"code":"forbidden"`) {
		t.Fatalf("prerequisite refusal was rewritten: %s", raw)
	}
	plain := moduleResult(http.MethodGet, http.StatusNotFound, http.Header{"Content-Type": []string{"text/plain; charset=utf-8"}}, []byte("note not found\n"))
	raw, _ = json.Marshal(plain)
	if strings.Contains(string(raw), "unsupported_operation") {
		t.Fatalf("a module's own text 404 was rewritten: %s", raw)
	}
	if !strings.Contains(string(raw), "note not found") {
		t.Fatalf("a module's own text 404 was lost: %s", raw)
	}
}

func TestModuleResultKeepsMountedHandler405(t *testing.T) {
	h := http.Header{"Allow": []string{"GET"}, "Content-Type": []string{"text/plain; charset=utf-8"}}
	res := moduleResult(http.MethodGet, http.StatusMethodNotAllowed, h, []byte("Method Not Allowed\n"))
	if res["isError"] != true {
		t.Fatalf("handler 405 was not an error: %#v", res)
	}
	raw, _ := json.Marshal(res)
	if strings.Contains(string(raw), "unsupported_operation") {
		t.Fatalf("mounted handler 405 was classified as a routing miss: %s", raw)
	}
	if !strings.Contains(string(raw), "Method Not Allowed") {
		t.Fatalf("mounted handler 405 lost the upstream answer: %s", raw)
	}
}
