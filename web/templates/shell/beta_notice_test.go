package shell

import (
	"os"
	"strings"
	"testing"
)

// Patrick approved this wording on Dec 5, 2026. The staff shell shows it on every page
// until the browser closes it, and the release notes open with the longer notice.
const betaBanner = "Beta: expect some bugs and changes. Back up before every update."

func TestShellCarriesBetaNotice(t *testing.T) {
	b, err := FS.ReadFile("shell.html")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	main := strings.Index(s, `<main id="main"`)
	notice := strings.Index(s, `id="beta-notice"`)
	if main < 0 || notice < main {
		t.Fatal("shell.html: the beta notice must sit inside <main>")
	}
	if !strings.Contains(s, "<p>"+betaBanner+"</p>") {
		t.Errorf("shell.html: beta notice wording changed; want %q", betaBanner)
	}
	if !strings.Contains(s, `class="beta-close"`) {
		t.Error("shell.html: the beta notice has no close button")
	}
}

func TestBetaNoticeCloseIsRemembered(t *testing.T) {
	js, err := os.ReadFile("../../static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(js)
	for _, want := range []string{`getElementById("beta-notice")`, `localStorage.setItem(betaKey, "1")`, `beta.removeAttribute("hidden")`} {
		if !strings.Contains(s, want) {
			t.Errorf("app.js: missing %s", want)
		}
	}
	css, err := os.ReadFile("../../static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), ".beta-notice[hidden]{display:none}") {
		t.Error("app.css: a closed beta notice must stay hidden")
	}
}

func TestReleaseNotesOpenWithBetaNotice(t *testing.T) {
	notice, err := os.ReadFile("../../../docs/release/beta-notice.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(notice), "Togavsu is in beta.") {
		t.Error("docs/release/beta-notice.md: notice wording changed")
	}
	wf, err := os.ReadFile("../../../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wf), "cat docs/release/beta-notice.md") {
		t.Error("release.yml: the draft release notes no longer open with the beta notice")
	}
}
