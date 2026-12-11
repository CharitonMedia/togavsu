package core

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A save the shell sends by fetch gets a redirect to another site back as 204 with
// the address, so the page can go there; a native submit still gets the 303.
func TestSaveNavigationHandsBackTheRedirect(t *testing.T) {
	h := saveNavigation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "https://pay.example.test/authorize?plan=9", http.StatusSeeOther)
	}))
	post := func(save bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/practice/plans/9/card", strings.NewReader("token_id=t"))
		if save {
			r.Header.Set(saveHeader, "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	got := post(true)
	if got.Code != http.StatusNoContent || got.Header().Get(saveLocation) != "https://pay.example.test/authorize?plan=9" || got.Header().Get("Location") != "" || got.Body.Len() != 0 {
		t.Fatalf("fetch save: %d %v %q", got.Code, got.Header(), got.Body.String())
	}
	native := post(false)
	if native.Code != http.StatusSeeOther || native.Header().Get("Location") != "https://pay.example.test/authorize?plan=9" || native.Header().Get(saveLocation) != "" {
		t.Fatalf("native submit: %d %v", native.Code, native.Header())
	}
	// Any other answer goes through as it is.
	ok := saveNavigation(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte("<p>fix the form</p>"))
	}))
	r := httptest.NewRequest(http.MethodPost, "/x", nil)
	r.Header.Set(saveHeader, "1")
	w := httptest.NewRecorder()
	ok.ServeHTTP(w, r)
	if w.Code != http.StatusUnprocessableEntity || w.Body.String() != "<p>fix the form</p>" {
		t.Fatalf("form error: %d %q", w.Code, w.Body.String())
	}
}
