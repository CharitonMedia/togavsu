package web

import (
	"io/fs"
	"os"
	"strings"
	"testing"
)

// Admin tabs live at /admin?tab=...; /admin/settings only takes form posts.
func TestTemplatesLinkAdminTabsDirectly(t *testing.T) {
	err := fs.WalkDir(os.DirFS("templates"), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".html") {
			return err
		}
		raw, err := os.ReadFile("templates/" + path)
		if err != nil {
			return err
		}
		if strings.Contains(string(raw), `href="/admin/settings?tab=`) {
			t.Errorf("%s links to /admin/settings?tab=; use /admin?tab=", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
