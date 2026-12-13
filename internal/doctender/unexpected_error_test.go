package doctender

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// An unexpected error tells the person what failed and what to do, not "internal error".
func TestUnexpectedErrorMessageIsPlain(t *testing.T) {
	w := httptest.NewRecorder()
	writeErr(w, errors.New("boom"))
	body := w.Body.String()
	if w.Code != http.StatusInternalServerError || strings.Contains(body, "internal error") || strings.Contains(body, "boom") ||
		!strings.Contains(body, "couldn't finish") || !strings.Contains(body, "Report a problem") {
		t.Fatalf("%d %s", w.Code, body)
	}
}
