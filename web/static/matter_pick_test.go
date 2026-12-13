package static

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The shell loads the matter picker search on every staff page, and its words are short
// plain English. matter-pick_test.js checks the behaviour on a fake DOM when node is here.
func TestMatterPickScript(t *testing.T) {
	src, err := FS.ReadFile("matter-pick.js")
	if err != nil {
		t.Fatal(err)
	}
	s := string(src)
	for _, want := range []string{`data-matter-lookup`, `credentials: "same-origin"`, `"Search by matter number, name or client"`,
		`"Search matters"`, `"No matters match."`, `"ArrowDown"`, `"Enter"`, `"Escape"`, `htmx:afterSettle`} {
		if !strings.Contains(s, want) {
			t.Errorf("matter-pick.js lacks %s", want)
		}
	}
	for _, words := range regexp.MustCompile(`"[^"\n]*[A-Z][^"\n]* [^"\n]*"`).FindAllString(s, -1) {
		if strings.Contains(words, "—") || strings.Contains(words, "--") || strings.Contains(strings.ToLower(words), "actually") {
			t.Errorf("user-facing words break the plain English rules: %s", words)
		}
	}
	shell, err := os.ReadFile(filepath.Join("..", "templates", "shell", "shell.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(shell), `<script src="/ui/static/matter-pick.js" defer></script>`) {
		t.Error("the shell doesn't load matter-pick.js")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available for the behavioural matter picker check")
	}
	out, err := exec.Command(node, "matter-pick_test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("matter-pick.js behaviour: %v\n%s", err, out)
	}
}
