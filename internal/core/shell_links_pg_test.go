package core

import (
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

var shellHref = regexp.MustCompile(`href="(/[^"#]*)`)

// pageLinks are the same-site page links on body: no stylesheets or static assets.
func pageLinks(body string) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range shellHref.FindAllStringSubmatch(body, -1) {
		link := html.UnescapeString(m[1])
		if strings.HasPrefix(link, "//") || strings.HasPrefix(link, "/ui/static/") || strings.HasSuffix(link, ".css") || seen[link] {
			continue
		}
		seen[link] = true
		out = append(out, link)
	}
	return out
}

// The shell shows a role only the links it can open: on the accountant's landing page
// (Invoices) and on the New menu's own page, every same-site link opens for the
// accountant without a 403, and the Calendar tab and the New matter and New person
// links are gone. Roles that can open those screens still see them.
func TestPGShellLinksOpenForTheRole(t *testing.T) {
	app, srv := start(t, testDSN(t))
	admin := firstRun(t, srv.URL)
	acct, _ := enrollUser(t, app, srv.URL, admin, "Abe", "abe@firm.example", domain.RoleAccountant)
	atty, _ := enrollUser(t, app, srv.URL, admin, "Ann", "ann@firm.example", domain.RoleAttorney)
	staff, _ := enrollUser(t, app, srv.URL, admin, "Sam", "sam@firm.example", domain.RoleStaff)

	for _, page := range []string{"/billing/invoices", "/quick-create"} {
		body := acct.must(http.StatusOK, "GET", page, nil).body
		for _, hidden := range []string{`href="/calendar"`, `href="/practice/matters/new"`, `href="/practice/contacts/new"`, `aria-label="Quick create"`} {
			if strings.Contains(body, hidden) {
				t.Errorf("accountant %s shows %s", page, hidden)
			}
		}
		links := pageLinks(body)
		if len(links) < 3 {
			t.Fatalf("accountant %s: only %d links found", page, len(links))
		}
		for _, link := range links {
			if r := acct.do("GET", link, nil); r.code == http.StatusForbidden {
				t.Errorf("accountant %s links to %s, which answers 403", page, link)
			}
		}
	}

	for name, c := range map[string]*client{"attorney": atty, "staff": staff} {
		body := c.must(http.StatusOK, "GET", "/billing/invoices", nil).body
		for _, shown := range []string{`href="/calendar"`, `href="/practice/matters/new"`, `href="/practice/contacts/new"`, `href="/billing/time"`} {
			if !strings.Contains(body, shown) {
				t.Errorf("%s lost %s", name, shown)
			}
		}
		for _, link := range []string{"/calendar", "/practice/matters/new", "/practice/contacts/new", "/billing/time"} {
			c.must(http.StatusOK, "GET", link, nil)
		}
	}
}
