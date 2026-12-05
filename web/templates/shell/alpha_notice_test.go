package shell

import (
	"os"
	"strings"
	"testing"
)

// Patrick approved this wording on Dec 5, 2026. The staff shell shows it on every page
// until the browser closes it, and the release notes open with the longer notice.
const alphaBanner = "Early alpha: expect bugs and breaking changes. Back up before every update."

func TestShellCarriesAlphaNotice(t *testing.T) {
	b, err := FS.ReadFile("shell.html")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	main := strings.Index(s, `<main id="main"`)
	notice := strings.Index(s, `id="alpha-notice"`)
	if main < 0 || notice < main {
		t.Fatal("shell.html: the alpha notice must sit inside <main>")
	}
	if !strings.Contains(s, "<p>"+alphaBanner+"</p>") {
		t.Errorf("shell.html: alpha notice wording changed; want %q", alphaBanner)
	}
	if !strings.Contains(s, `class="alpha-close"`) {
		t.Error("shell.html: the alpha notice has no close button")
	}
}

func TestAlphaNoticeCloseIsRemembered(t *testing.T) {
	js, err := os.ReadFile("../../static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(js)
	for _, want := range []string{`getElementById("alpha-notice")`, `localStorage.setItem(alphaKey, "1")`, `alpha.removeAttribute("hidden")`} {
		if !strings.Contains(s, want) {
			t.Errorf("app.js: missing %s", want)
		}
	}
	css, err := os.ReadFile("../../static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), ".alpha-notice[hidden]{display:none}") {
		t.Error("app.css: a closed alpha notice must stay hidden")
	}
}

func TestReleaseNotesOpenWithAlphaNotice(t *testing.T) {
	notice, err := os.ReadFile("../../../docs/release/alpha-notice.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(notice), "Togavsu is early alpha software.") {
		t.Error("docs/release/alpha-notice.md: notice wording changed")
	}
	wf, err := os.ReadFile("../../../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wf), "cat docs/release/alpha-notice.md") {
		t.Error("release.yml: the draft release notes no longer open with the alpha notice")
	}
}
