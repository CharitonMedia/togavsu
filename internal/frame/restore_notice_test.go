package frame

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// A plain document carries the restore countdown only when asked: a signed-in
// client's payment page does, a signed-out error page doesn't.
func TestBareRestoreNotice(t *testing.T) {
	w := httptest.NewRecorder()
	Bare(w, Page{Title: "Your payment plan", RestoreNotice: true})
	body := w.Body.String()
	if !strings.Contains(body, `<div class="restore-notice" id="restore-notice" role="status" aria-live="polite" hidden></div>`) || !strings.Contains(body, `<script src="/ui/static/restore-notice.js" defer></script>`) {
		t.Fatalf("no countdown: %s", body)
	}
	w = httptest.NewRecorder()
	Bare(w, Page{Title: "Form not submitted"})
	if strings.Contains(w.Body.String(), "restore-notice") {
		t.Fatalf("a countdown nobody asked for: %s", w.Body.String())
	}
}
