package static

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

// Steps that can't be undone ask first.
func TestFormsThatCannotBeUndoneAsk(t *testing.T) {
	for _, c := range []struct{ file, want string }{
		{"practice/matter.html", `<option value="no_go" data-confirm-choice="[^"]*emails the client[^"]*can't undo this\.">`},
		{"calendar/event.html", `/calendar/events/\{\{\.ID\}\}/delete" data-confirm="[^"]+">`},
		{"admin/admin_panels.html", `/admin/help/sections/\{\{\.ID\}\}/delete" class="inline" data-confirm="[^"]+">`},
		{"admin/admin_panels.html", `/admin/help/items/\{\{\.ID\}\}/delete" class="inline" data-confirm="[^"]+">`},
	} {
		page, err := os.ReadFile(filepath.Join("..", "templates", filepath.FromSlash(c.file)))
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(c.want).Match(page) {
			t.Errorf("%s lacks %s", c.file, c.want)
		}
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not available for the behavioural check")
	}
	if out, err := exec.Command(node, "confirm_test.js").CombinedOutput(); err != nil {
		t.Fatalf("app.js asks first: %v\n%s", err, out)
	}
}
