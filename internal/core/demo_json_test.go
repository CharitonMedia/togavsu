package core

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDemoBannerKeepsJSON(t *testing.T) {
	for _, api := range []bool{false, true} {
		out := httptest.NewRecorder()
		w := &demoHTMLWriter{ResponseWriter: out, browser: true, api: api}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(422)
		_, _ = w.Write([]byte(`{"code":"validation_failed"}`))
		w.finish([]byte("<aside>Banner</aside>"))
		if out.Code != 422 || out.Body.String() != `{"code":"validation_failed"}` || !strings.HasPrefix(out.Header().Get("Content-Type"), "application/json") {
			t.Fatal(out)
		}
	}
	out := httptest.NewRecorder()
	w := &demoHTMLWriter{ResponseWriter: out, browser: true, api: true}
	w.Header().Set("Content-Type", "text/html")
	w.WriteHeader(403)
	_, _ = w.Write([]byte("API error"))
	w.finish([]byte("Banner"))
	if out.Body.String() != "API error" {
		t.Fatal(out.Body.String())
	}
}
