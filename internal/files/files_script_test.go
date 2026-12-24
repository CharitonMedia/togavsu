package files

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// files.js sends the file and folder forms to the files API and shows a refusal beside
// the control, never in an alert box. files_test.js checks the behaviour on a fake page
// when node is here: one request a file for Move to folder, and the refused file named.
func TestFilesScriptForms(t *testing.T) {
	src, err := os.ReadFile("../../web/templates/files/files.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	forms := s[strings.Index(s, "// The file and folder forms"):strings.Index(s, `var move = document.getElementById("move-form")`)]
	for _, want := range []string{`form[data-api], form[data-bulk-move]`, `.act-error`, `data-empty-null`, `data-pick-file`, `data-ask`, `data-after`} {
		if !strings.Contains(forms, want) {
			t.Errorf("files.js lacks %s", want)
		}
	}
	if strings.Contains(forms, "window.alert") {
		t.Error("the file and folder forms show an error in an alert box")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available for the behavioural files.js check")
	}
	cmd := exec.Command(node, "files_test.js")
	cmd.Dir = "../../web/templates/files"
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("files.js behaviour: %v\n%s", err, out)
	}
}
