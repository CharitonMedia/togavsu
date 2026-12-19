package modules_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

const layoutBase = `id: layout-shape
name: Layout Shape
version: "1.0.0"
author: Synthetic author
container:
  image: example/mod
  digest: sha256:0000000000000000000000000000000000000000000000000000000000000000
  port: 8080
`

// A module's layout_pages become pages the core keeps per-user layouts of, under
// m.<module>.<page>; a panel with no tab on a tabbed page goes on the first tab.
func TestManifestLayoutPagesAccepted(t *testing.T) {
	m, err := modules.ParseManifest([]byte(layoutBase + `layout_pages:
  - id: review
    title: Review queue
    tabs:
      - id: open
        title: Open
      - id: done
        title: Done
    panels:
      - id: filters
        title: Filters
      - id: queue
        title: Queue
        tab: open
      - id: finished
        title: Finished
        tab: done
      - id: help
        title: Help
        side: true
        hidden: true
  - id: plain
    title: Plain page
    panels:
      - id: list
        title: List
`))
	if err != nil {
		t.Fatal(err)
	}
	pages := m.PageLayouts()
	if len(pages) != 2 || pages[0].ID != "m.layout-shape.review" || pages[1].ID != "m.layout-shape.plain" {
		t.Fatalf("pages: %+v", pages)
	}
	if p := pages[0].Panels[0]; p.Tab != "open" {
		t.Fatalf("a panel with no tab goes on the first tab: %+v", p)
	}
	if p := pages[0].Panels[3]; !p.Side || !p.Hidden || p.Tab != "open" {
		t.Fatalf("side and hidden carry over: %+v", p)
	}
	if p := pages[1].Panels[0]; p.Tab != "" {
		t.Fatalf("a page without tabs has panels on no tab: %+v", p)
	}
	if _, ok := m.LayoutPage("plain"); !ok {
		t.Fatal("LayoutPage finds a declared page")
	}
}

func TestManifestLayoutPagesRefused(t *testing.T) {
	long := strings.Repeat("a", domain.ModuleLayoutIDMaxLen+1)
	var many strings.Builder
	for i := 0; i <= domain.ModuleLayoutPanelsMax; i++ {
		many.WriteString("      - id: p" + strings.Repeat("x", i%5) + string(rune('a'+i%26)) + string(rune('a'+i/26)) + "\n        title: P\n")
	}
	cases := map[string]struct{ yaml, field string }{
		"bad page id":     {"  - id: Review\n    title: R\n    panels:\n      - id: a\n        title: A\n", "layout_pages[0].id"},
		"dotted page id":  {"  - id: re.view\n    title: R\n    panels:\n      - id: a\n        title: A\n", "layout_pages[0].id"},
		"long page id":    {"  - id: " + long + "\n    title: R\n    panels:\n      - id: a\n        title: A\n", "layout_pages[0].id"},
		"duplicate page":  {"  - id: r\n    title: R\n    panels:\n      - id: a\n        title: A\n  - id: r\n    title: S\n    panels:\n      - id: a\n        title: A\n", "layout_pages[1].id"},
		"blank title":     {"  - id: r\n    title: \" \"\n    panels:\n      - id: a\n        title: A\n", "layout_pages[0].title"},
		"long title":      {"  - id: r\n    title: " + strings.Repeat("t", domain.ModuleLayoutTitleMax+1) + "\n    panels:\n      - id: a\n        title: A\n", "layout_pages[0].title"},
		"no panels":       {"  - id: r\n    title: R\n    panels: []\n", "layout_pages[0].panels"},
		"too many panels": {"  - id: r\n    title: R\n    panels:\n" + many.String(), "layout_pages[0].panels"},
		"duplicate panel": {"  - id: r\n    title: R\n    panels:\n      - id: a\n        title: A\n      - id: a\n        title: B\n", "layout_pages[0].panels[1].id"},
		"panel no title":  {"  - id: r\n    title: R\n    panels:\n      - id: a\n        title: \"\"\n", "layout_pages[0].panels[0].title"},
		"unknown tab":     {"  - id: r\n    title: R\n    tabs:\n      - id: t\n        title: T\n    panels:\n      - id: a\n        title: A\n        tab: u\n", "layout_pages[0].panels[0].tab"},
		"tab, no tabs":    {"  - id: r\n    title: R\n    panels:\n      - id: a\n        title: A\n        tab: t\n", "layout_pages[0].panels[0].tab"},
		"duplicate tab":   {"  - id: r\n    title: R\n    tabs:\n      - id: t\n        title: T\n      - id: t\n        title: U\n    panels:\n      - id: a\n        title: A\n", "layout_pages[0].tabs[1].id"},
		"unknown field":   {"  - id: r\n    title: R\n    order: 3\n    panels:\n      - id: a\n        title: A\n", ""},
	}
	for name, c := range cases {
		_, err := modules.ParseManifest([]byte(layoutBase + "layout_pages:\n" + c.yaml))
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		var api *domain.APIError
		if c.field != "" && (!errors.As(err, &api) || api.Field != c.field) {
			t.Fatalf("%s: want field %s, got %v", name, c.field, err)
		}
	}
	var pages strings.Builder
	for i := 0; i <= domain.ModuleLayoutPagesMax; i++ {
		pages.WriteString("  - id: p" + string(rune('a'+i%26)) + string(rune('a'+i/26)) + "\n    title: P\n    panels:\n      - id: a\n        title: A\n")
	}
	if _, err := modules.ParseManifest([]byte(layoutBase + "layout_pages:\n" + pages.String())); err == nil {
		t.Fatal("too many layout pages accepted")
	}
}
