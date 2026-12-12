package shell

import (
	"strings"
	"testing"
)

// Every shell page carries the restore notice container (filled by restore-notice.js)
// inside <main>, after the early alpha notice and before module banners.
func TestShellCarriesRestoreNotice(t *testing.T) {
	b, err := FS.ReadFile("shell.html")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	const container = `<div class="restore-notice" id="restore-notice" role="status" aria-live="polite" hidden></div>`
	if strings.Count(s, container) != 1 {
		t.Fatalf("shell.html: want exactly one %s", container)
	}
	main := strings.Index(s, `<main id="main"`)
	alpha := strings.Index(s, `id="alpha-notice"`)
	notice := strings.Index(s, container)
	banners := strings.Index(s, `{{if .Banners}}`)
	if main < 0 || alpha < main || notice < alpha || banners < notice {
		t.Errorf("shell.html: the restore notice must sit inside <main>, after the alpha notice and before the banners (main %d, alpha %d, notice %d, banners %d)", main, alpha, notice, banners)
	}
	if end := strings.Index(s, "</main>"); end >= 0 && end < notice {
		t.Error("shell.html: the restore notice is outside <main>")
	}
	head := s[:strings.Index(s, "</head>")]
	if !strings.Contains(head, `<script src="/ui/static/restore-notice.js" defer></script>`) {
		t.Error("shell.html: the head must load restore-notice.js with defer")
	}
}
