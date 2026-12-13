package static

import (
	"regexp"
	"strings"
	"testing"
)

// phoneBlocks returns the bodies of every @media (max-width:700px) block in app.css,
// comments removed.
func phoneBlocks(t *testing.T) string {
	t.Helper()
	css, err := FS.ReadFile("app.css")
	if err != nil {
		t.Fatal(err)
	}
	src := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(css), "")
	open := regexp.MustCompile(`@media\s*\(\s*max-width\s*:\s*700px\s*\)\s*\{`)
	var out strings.Builder
	for _, loc := range open.FindAllStringIndex(src, -1) {
		depth := 1
	scan:
		for i := loc[1]; i < len(src); i++ {
			switch src[i] {
			case '{':
				depth++
			case '}':
				depth--
			}
			if depth == 0 {
				out.WriteString(src[loc[1]:i])
				out.WriteString("\n")
				break scan
			}
		}
	}
	if out.Len() == 0 {
		t.Fatal("app.css: missing @media (max-width:700px) phone rules")
	}
	return out.String()
}

// TestTimeEntriesStackOnPhone guards the phone QC of /billing/time (width 390): the
// ui-qc check fails on any link or button right of the screen, even inside a sideways
// scroll box, and on page overflow. The entries table therefore stacks each row into a
// card on a phone, its header leaves the flow, and the scroll box contains anything
// positioned inside it.
func TestTimeEntriesStackOnPhone(t *testing.T) {
	phone := phoneBlocks(t)
	for _, want := range []string{
		".time-table,.time-table tbody,.time-table tfoot{display:block;width:100%;max-width:100%}",
		".time-table thead{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0)}",
		".time-table tr{display:grid;grid-template-columns:repeat(2,minmax(0,1fr))",
		".time-table th,.time-table td{display:block;min-width:0;max-width:100%;border:0;padding:0;white-space:normal",
		".time-table td.desc,.time-table td.actions,.time-table tfoot th{grid-column:1/-1;min-width:0}",
		`.time-table tbody td:nth-child(3)::before{content:"Matter"}`,
	} {
		if !strings.Contains(phone, want) {
			t.Errorf("app.css phone rules missing %q", want)
		}
	}
	css, _ := FS.ReadFile("app.css")
	if !strings.Contains(string(css), ".time-panel .scroll{position:relative;") {
		t.Error("the entries scroll box must be positioned so hidden labels inside it cannot widen the page")
	}
}
