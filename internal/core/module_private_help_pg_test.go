package core

import (
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// The install screen and the Trusted signing keys panel both lead to the topic on
// installing a module the firm built itself.
func TestPrivateModuleHelpOpensFromBothPanels(t *testing.T) {
	x := newExt(t)
	tab := x.admin.must(http.StatusOK, "GET", "/admin?tab=modules&view=advanced", nil).body
	link := regexp.MustCompile(`<a href="(/help/topics/admin-module-private)">([^<]+)</a>`)
	for _, panel := range []struct{ name, from, to string }{
		{"install screen", `id="install-module"`, `</form>`},
		{"trusted signing keys", "Chariton Media (built in) is trusted by default", `id="key-name"`},
	} {
		_, rest, ok := strings.Cut(tab, panel.from)
		if !ok {
			t.Fatalf("no %s on the tab", panel.name)
		}
		part, _, _ := strings.Cut(rest, panel.to)
		m := link.FindStringSubmatch(part)
		if m == nil {
			t.Fatalf("the %s doesn't link to the topic: %s", panel.name, part)
		}
		page := html.UnescapeString(x.admin.must(http.StatusOK, "GET", m[1], nil).body)
		for _, want := range []string{"Install a private module", "Private registry address", "togavsu-module package", "togavsu-module key",
			"Trusted signing keys", "Install from a file", "/docs/modules/MODULE-KIT.md", "/examples/matter-clock"} {
			if !strings.Contains(page, want) {
				t.Errorf("from the %s, the topic lacks %q", panel.name, want)
			}
		}
	}
	if !strings.Contains(html.UnescapeString(tab), "Built your own module? See") {
		t.Error("the install screen doesn't ask about a module of the firm's own")
	}
}
