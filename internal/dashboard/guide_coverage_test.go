package dashboard

import (
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/help"
	"github.com/CharitonMedia/togavsu/internal/pagelayout"
)

// notScreen names the template files that are not screens: an area's partials (its
// sub-navigation and shared blocks) and its error page. Every other template under
// web/templates/<area> is a screen drawn inside the shell.
var notScreen = map[string]bool{"partials.html": true, "error.html": true, "admin_panels.html": true, "token_form.html": true}

// TestEveryScreenAndAdminTabHasAGuideTopic is the AC-032 CI check. It runs in the Core
// tests job (scripts/ci/test-core.sh runs every Go package), so a new screen template
// under web/templates or a new admin tab without a guide topic fails the build.
func TestEveryScreenAndAdminTabHasAGuideTopic(t *testing.T) {
	g, err := help.LoadGuide()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join("..", "..", "web", "templates")
	files, err := filepath.Glob(filepath.Join(root, "*", "*.html"))
	if err != nil {
		t.Fatal(err)
	}
	var screens []string
	for _, f := range files {
		base := filepath.Base(f)
		// shell/ holds the shell itself and its partials, not screens.
		if notScreen[base] || filepath.Base(filepath.Dir(f)) == "shell" {
			continue
		}
		name := filepath.Base(filepath.Dir(f)) + "/" + base
		screens = append(screens, name)
		topic, ok := g.ForTemplate(name)
		if !ok {
			t.Errorf("screen %s has no guide topic: add one to internal/help/guide with template: %s", name, name)
			continue
		}
		checkTopic(t, topic)
	}
	if len(screens) < 40 {
		t.Fatalf("found only %d screens under %s; the scan is broken: %v", len(screens), root, screens)
	}
	for _, tab := range AdminTabIDs() {
		topic, ok := g.ForTab(tab)
		if !ok {
			t.Errorf("admin tab %s has no guide topic (tab: %s)", tab, tab)
			continue
		}
		checkTopic(t, topic)
		if !strings.Contains(topic.Where, "Administrative > ") {
			t.Errorf("admin tab topic %s does not give its menu path: %q", topic.ID, topic.Where)
		}
	}
	// The core's own screens without templates: sign-in and first-run setup.
	for _, path := range []string{"/login", "/setup"} {
		if _, ok := g.ForPath(path); !ok {
			t.Errorf("%s has no guide topic", path)
		}
	}
	// Arranged screens whose templates are shared with a parent page still need
	// their own path, because the ? icon matches path segments.
	for path, want := range map[string]string{
		"/calendar/connected": "calendar", "/calendar/connected/deleted": "calendar",
		"/calendar/connected/events/0190/link": "calendar",
		"/calendar/court-proposals":            "calendar", "/calendar/court-proposals/0190": "calendar",
		"/billing/plans/0190/edit": "billing-plans", "/billing/plans/0190/phone": "billing-plans",
		"/billing/plans/0190/take": "billing-plans", "/billing/take-payment": "billing-consult-payment",
		"/billing/autopay/0190": "billing-autopay",
	} {
		got, ok := g.ForPath(path)
		if !ok || got.ID != want {
			t.Errorf("? on %s opens %q, want %q", path, got.ID, want)
		}
	}
	roles := map[string]bool{}
	for _, tut := range g.Tutorials() {
		roles[tut.Tutorial] = true
		checkTopic(t, tut)
	}
	for _, r := range []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant} {
		if !roles[string(r)] {
			t.Errorf("no getting-started tutorial for %s", r)
		}
	}
	sort.Strings(screens)
	t.Logf("%d screens and %d admin tabs covered", len(screens), len(AdminTabIDs()))
}

func checkTopic(t *testing.T, topic help.Topic) {
	t.Helper()
	if strings.TrimSpace(topic.Where) == "" {
		t.Errorf("topic %s does not say where it lives", topic.ID)
	}
	if len(strings.Fields(help.PlainText(topic.Markdown))) < 12 {
		t.Errorf("topic %s does not say what the screen does", topic.ID)
	}
}

// The ? icon opens the topic for the screen the user is on.
func TestHelpIconTopicForEachScreenPath(t *testing.T) {
	g, err := help.LoadGuide()
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/": "home", "/billing/invoices": "billing-invoices", "/billing/invoices/0190": "billing-invoice",
		"/practice/matters/needs-case-number": "practice-needs-case-number", "/practice/matters/0190": "practice-matter",
		"/practice/matters/0190/files": "files-matter", "/calendar/deadlines": "calendar-deadlines", "/help": "help-center",
		"/trust/flags/1": "trust-flag", "/me/settings": "my-settings", "/practice/matters/new": "practice-matter-new",
		"/practice/contacts/new": "practice-contact-new",
	} {
		got, ok := g.ForPath(path)
		if !ok || got.ID != want {
			t.Errorf("? on %s opens %q, want %q", path, got.ID, want)
		}
	}
}

// The Time, billing, and trust chapter names every panel on the Migration import tab.
func TestBillingAdminTopicNamesMigrationPanels(t *testing.T) {
	g, err := help.LoadGuide()
	if err != nil {
		t.Fatal(err)
	}
	topic, ok := g.Topic("billing-admin")
	if !ok {
		t.Fatal("no billing-admin topic")
	}
	text := help.PlainText(topic.Markdown)
	n := 0
	for _, p := range pagelayout.AdminLayout().Panels {
		if p.Tab != pagelayout.AdminTabMigration {
			continue
		}
		n++
		if !strings.Contains(text, p.Title) {
			t.Errorf("billing-admin topic does not name the %s panel", p.Title)
		}
	}
	if n == 0 {
		t.Fatal("no Migration import panels found")
	}
}
