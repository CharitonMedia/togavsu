package static

import (
	"os/exec"
	"strings"
	"testing"
)

// restore-notice.js runs in node against a small DOM stand-in (restore-notice_test.js):
// countdown, urgent line, overlay, blocked saves, back state, closed notices.
func TestRestoreNoticeBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.Command(node, "restore-notice_test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("restore-notice behavioural: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "restore-notice behavioural ok") {
		t.Fatalf("restore-notice behavioural: no pass line\n%s", out)
	}
}

// The script is served from the embedded static files, and its CSS keeps a closed or
// empty notice hidden and the overlay over the whole page.
func TestRestoreNoticeServedAndStyled(t *testing.T) {
	js, err := FS.ReadFile("restore-notice.js")
	if err != nil {
		t.Fatalf("restore-notice.js is not embedded: %v", err)
	}
	if strings.Contains(string(js), "innerHTML") {
		t.Error("restore-notice.js must set server text with textContent")
	}
	css, err := FS.ReadFile("app.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		".restore-notice[hidden]{display:none}",
		".restore-notice.urgent{",
		"#restore-overlay{position:fixed;inset:0;",
		".restore-blocked[hidden]{display:none}",
	} {
		if !strings.Contains(string(css), want) {
			t.Errorf("app.css: missing %s", want)
		}
	}
}
