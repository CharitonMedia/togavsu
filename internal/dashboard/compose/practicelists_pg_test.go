package compose

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
)

// drawnBefore reports whether panel a is drawn before panel b on the page.
func drawnBefore(body, a, b string) bool {
	i, j := strings.Index(body, `data-panel="`+a+`"`), strings.Index(body, `data-panel="`+b+`"`)
	return i >= 0 && j >= 0 && i < j
}

// The matters list, new matter, close matter, missing case numbers, notes, activity and
// search screens keep each user's arrangement in the dashboard's layout store. Each is
// listed for agents, draws its panels in the old order with the setup bar, and a PUT of
// a new arrangement by a staff user changes that user's screen only.
func TestPracticeListScreensArrangement(t *testing.T) {
	e := newEnv(t)
	id, _, _ := e.matter("Estate of Wren", nil)
	e.atty.must(http.StatusCreated, "POST", "/api/v1/notes", map[string]any{"matter_id": id, "title": "Synthetic note", "body": "Synthetic body"})

	screens := []struct {
		path, page string
		panels     []string
	}{
		{"/practice/matters", "practice-matters", []string{"list", "case-numbers"}},
		{"/practice/matters/new", "practice-matter-new", []string{"details", "billing"}},
		{"/practice/matters/" + id + "/close", "practice-matter-close", []string{"money", "close"}},
		{"/practice/matters/needs-case-number", "practice-needs-case-number", []string{"about", "matters"}},
		{"/practice/notes", "practice-notes", []string{"filters", "notes"}},
		{"/practice/activity", "practice-activity", []string{"tabs", "feed"}},
		{"/practice/search?q=Wren", "practice-search", []string{"matters", "people"}},
	}

	pages := e.staff.must(http.StatusOK, "GET", "/api/v1/layout-pages", nil).body
	for _, s := range screens {
		has(t, pages, `"id":"`+s.page+`"`)
	}

	for _, s := range screens {
		first, last := s.panels[0], s.panels[len(s.panels)-1]
		// The standard setup: the old order, with the setup bar, for both users.
		for _, c := range []*client{e.staff, e.atty} {
			body := c.must(http.StatusOK, "GET", s.path, nil).body
			has(t, body, `id="page-setups" data-page="`+s.page+`"`, `id="edit-layout"`)
			if !drawnBefore(body, first, last) {
				t.Fatalf("%s: default order changed:\n%.4000s", s.path, body)
			}
		}
		sep := "?"
		if strings.Contains(s.path, "?") {
			sep = "&"
		}
		edit := e.staff.must(http.StatusOK, "GET", s.path+sep+"edit=1", nil).body
		has(t, edit, `id="customize-hint"`, `action="/pages/`+s.page+`/panels/`+first+`/hide"`, `action="/pages/`+s.page+`/panels/`+last+`/up"`)

		// A staff user puts the last panel first through the agent API.
		var ws []dashboard.LayoutWidget
		for i, p := range s.panels {
			ws = append(ws, dashboard.LayoutWidget{WidgetID: p, X: domain.PanelMainX, Y: len(s.panels) - 1 - i, W: domain.PanelMainW, H: domain.PanelHeight})
		}
		e.staff.must(http.StatusOK, "PUT", "/api/v1/me/layout?page="+s.page, map[string]any{"widgets": ws})
		if body := e.staff.must(http.StatusOK, "GET", s.path, nil).body; !drawnBefore(body, last, first) {
			t.Fatalf("%s: staff arrangement not drawn:\n%.4000s", s.path, body)
		}
		if body := e.atty.must(http.StatusOK, "GET", s.path, nil).body; !drawnBefore(body, first, last) {
			t.Fatalf("%s: another user's screen changed", s.path)
		}
		working := e.staff.must(http.StatusOK, "GET", "/api/v1/me/layout?page="+s.page, nil).body
		has(t, working, `"widget_id":"`+last+`"`)
	}

	// Customize buttons: staff hide the notes filters; the panel is gone for them only and
	// is offered under Hidden panels.
	r := e.staff.form("/pages/practice-notes/panels/filters/hide", url.Values{"back": {"/practice/notes"}})
	if !strings.HasPrefix(r.loc, "/practice/notes") || strings.Contains(r.loc, "error=") {
		t.Fatalf("hide went to %s", r.loc)
	}
	lacks(t, e.staff.must(http.StatusOK, "GET", "/practice/notes", nil).body, `data-panel="filters"`)
	has(t, e.staff.must(http.StatusOK, "GET", "/practice/notes?edit=1", nil).body, `id="hidden-panels"`, `action="/pages/practice-notes/panels/filters/show"`)
	has(t, e.atty.must(http.StatusOK, "GET", "/practice/notes", nil).body, `data-panel="filters"`, "Synthetic note")

	// New matter: the fields sit in panels tied to one form. With the Matter panel hidden
	// the screen says so instead of offering a Create button that can't work.
	has(t, e.atty.must(http.StatusOK, "GET", "/practice/matters/new", nil).body, `id="new-matter-form"`, `name="name" form="new-matter-form"`, `form="new-matter-form">Create matter`)
	e.staff.form("/pages/practice-matter-new/panels/details/hide", url.Values{"back": {"/practice/matters/new"}})
	page := e.staff.must(http.StatusOK, "GET", "/practice/matters/new", nil).body
	has(t, page, "The Matter panel is hidden.")
	lacks(t, page, ">Create matter</button>")
}
