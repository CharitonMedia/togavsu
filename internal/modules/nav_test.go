package modules_test

import (
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/dashboard"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

func TestNavEntriesCORE08Fields(t *testing.T) {
	order := 3
	m := modules.Manifest{
		ID: "msg",
		Tabs: []modules.Tab{
			{ID: "inbox", Title: "Inbox", Placement: "home", Path: "/inbox"},
			{ID: "other", Title: "Other", Placement: "home", Path: "/other"},
		},
		Sidebar: []modules.Link{
			{
				ID: "inbox", Title: "Messages", Path: "/inbox", Section: "communications",
				Subgroup: "mail", Icon: "mail", Order: &order,
				Badge: &modules.Badge{Path: "/badge", Tone: "warning"},
			},
		},
	}
	got := modules.NavEntries(m)
	if len(got) != 2 {
		t.Fatalf("entries: %+v", got)
	}
	first := got[0]
	if first.ID != "inbox" || first.Section != dashboard.SectionCommunications || first.Subgroup != "mail" ||
		first.Icon != "mail" || first.Order != 3 || first.Tone != "warning" ||
		first.Path != "/modules/msg/tabs/inbox" || first.Label != "Messages" {
		t.Fatalf("sidebar entry: %+v", first)
	}
	if got[1].ID != "other" || got[1].Section != dashboard.SectionActivity || got[1].Icon != "puzzle" {
		t.Fatalf("home fallback: %+v", got[1])
	}
}

func TestManifestRefusesUnknownSidebarIconAndSection(t *testing.T) {
	base := string(sampleManifest(t))
	withSidebar := func(extra string) string {
		return strings.Replace(base, "widgets:\n",
			"sidebar:\n  - id: clock\n    title: Clock\n    path: /tab\n"+extra+"widgets:\n", 1)
	}
	if _, err := modules.ParseManifest([]byte(withSidebar("    icon: not-an-icon\n"))); err == nil {
		t.Fatal("unknown icon accepted")
	} else if !strings.Contains(err.Error(), "icon") {
		t.Fatalf("icon error: %v", err)
	}
	if _, err := modules.ParseManifest([]byte(withSidebar("    section: nowhere\n"))); err == nil {
		t.Fatal("unknown section accepted")
	} else if !strings.Contains(err.Error(), "section") {
		t.Fatalf("section error: %v", err)
	}
	order := "    section: money\n    icon: mail\n    order: 2\n    badge:\n      path: /count\n      tone: normal\n"
	if _, err := modules.ParseManifest([]byte(withSidebar(order))); err != nil {
		t.Fatalf("valid sidebar: %v", err)
	}
	_ = domain.SidebarDefaultOrder // keep domain import for shared constant sanity
}

// F01: a module sidebar entry carries the roles its home tab is really open to: the
// roles the firm's policy lets work the manifest's required scopes, limited by the
// roles the tab's widgets declare. The tab page refuses the same roles (http.go).
func TestNavEntriesEffectiveRoles(t *testing.T) {
	home := []modules.Tab{{ID: "hours", Title: "Hours", Placement: "home", Path: "/tab"}}
	scopes := func(ss ...string) []modules.Permission {
		out := make([]modules.Permission, 0, len(ss))
		for _, s := range ss {
			out = append(out, modules.Permission{Scope: s})
		}
		return out
	}
	widget := func(roles ...domain.Role) []modules.Widget {
		return []modules.Widget{{ID: "w", Title: "W", Path: "/widget", Target: &modules.Target{Tab: "hours"}, Roles: roles}}
	}
	same := func(a, b []domain.Role) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}
	entries := func(m modules.Manifest) []dashboard.ModuleNavEntry {
		t.Helper()
		es := modules.NavEntries(m)
		if len(es) != 1 {
			t.Fatalf("entries: %+v", es)
		}
		return es
	}

	// Case work: the policy lets admin, attorney and staff read matters and time;
	// the accountant reads neither, so the entry hides from the accountant.
	if es := entries(modules.Manifest{ID: "clock", Tabs: home, Permissions: scopes("matters:read", "time:read", "events:read")}); !same(es[0].Roles, []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff}) {
		t.Fatalf("case-work roles: %+v", es[0].Roles)
	}
	// The books reader is the accountant's ledger, not the firm people's.
	if es := entries(modules.Manifest{ID: "books", Tabs: home, Permissions: scopes("books:read")}); !same(es[0].Roles, []domain.Role{domain.RoleAdmin, domain.RoleAccountant}) {
		t.Fatalf("books roles: %+v", es[0].Roles)
	}
	// Settings and marketplace work are the admin's.
	if es := entries(modules.Manifest{ID: "admin-only", Tabs: home, Permissions: scopes("settings:write", "modules:read")}); !same(es[0].Roles, []domain.Role{domain.RoleAdmin}) {
		t.Fatalf("admin-only roles: %+v", es[0].Roles)
	}
	// Document tender is the firm people's work, the accountant's not.
	if es := entries(modules.Manifest{ID: "tender", Tabs: home, Permissions: scopes("doc_tender:read")}); !same(es[0].Roles, []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff}) {
		t.Fatalf("doc tender roles: %+v", es[0].Roles)
	}
	// Conflicts are sensitive: the accountant never decides or reads them.
	if es := entries(modules.Manifest{ID: "conflict", Tabs: home, Permissions: scopes("conflicts:read")}); !same(es[0].Roles, []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff}) {
		t.Fatalf("conflict roles: %+v", es[0].Roles)
	}
	// Infrastructure scopes say nothing about roles: every staff role sees the entry.
	if es := entries(modules.Manifest{ID: "infra", Tabs: home, Permissions: scopes("events:read", "notifications:write")}); len(es[0].Roles) != 0 {
		t.Fatalf("infra roles: %+v", es[0].Roles)
	}
	// A manifest with no scopes at all is open to every staff role.
	if es := entries(modules.Manifest{ID: "plain", Tabs: home}); len(es[0].Roles) != 0 {
		t.Fatalf("plain roles: %+v", es[0].Roles)
	}
	// A widget that names roles narrows the tab to them — an administrator who is
	// not an attorney is out, the same way the dashboard hides the widget.
	if es := entries(modules.Manifest{ID: "clock", Tabs: home, Permissions: scopes("matters:read"), Widgets: widget(domain.RoleAttorney)}); !same(es[0].Roles, []domain.Role{domain.RoleAttorney}) {
		t.Fatalf("widget-narrowed roles: %+v", es[0].Roles)
	}
	// A widget role the policy never lets through still speaks for the tab.
	if es := entries(modules.Manifest{ID: "clock", Tabs: home, Permissions: scopes("matters:read"), Widgets: widget(domain.RoleAccountant)}); !same(es[0].Roles, []domain.Role{domain.RoleAccountant}) {
		t.Fatalf("widget-over-policy roles: %+v", es[0].Roles)
	}
	// A widget naming every firm role on a case-work module still hides the
	// accountant the policy keeps out.
	if es := entries(modules.Manifest{ID: "clock", Tabs: home, Permissions: scopes("matters:read"), Widgets: widget(domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant)}); !same(es[0].Roles, []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff}) {
		t.Fatalf("widget-all roles: %+v", es[0].Roles)
	}
	// Non-staff widget roles (such as client) are ignored: a client-only widget
	// cannot dead-end a staff tab, and three staff roles plus client does not
	// expand to include the omitted accountant.
	if es := entries(modules.Manifest{ID: "client-only-widget", Tabs: home, Widgets: widget(domain.RoleClient)}); len(es[0].Roles) != 0 {
		t.Fatalf("client-only widget roles: %+v", es[0].Roles)
	}
	if es := entries(modules.Manifest{ID: "mixed-client-widget", Tabs: home, Widgets: widget(domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleClient)}); !same(es[0].Roles, []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff}) {
		t.Fatalf("mixed client widget roles: %+v", es[0].Roles)
	}
	// A sidebar link carries its home tab's roles, like the tab fallback does.
	m := modules.Manifest{ID: "ledger", Tabs: home, Permissions: scopes("books:read"),
		Sidebar: []modules.Link{{ID: "books", Title: "Books", Path: "/tab", Section: "money"}}}
	if es := entries(m); !same(es[0].Roles, []domain.Role{domain.RoleAdmin, domain.RoleAccountant}) || es[0].Section != dashboard.SectionMoney {
		t.Fatalf("sidebar link roles: %+v", es[0])
	}
	// Dashboard widgets targeting a home tab inherit its effective capability roles
	// so the dashboard never offers a click-through widget whose target tab 403s.
	wBase := modules.Widget{ID: "hours", Title: "Hours", Path: "/widget", Size: modules.Size{W: 4, H: 2}, Target: &modules.Target{Tab: "hours"}}
	ws, err := (modules.Manifest{ID: "clock", Tabs: home, Permissions: scopes("matters:read", "time:read"), Widgets: []modules.Widget{wBase}}).DashboardWidgets()
	if err != nil || len(ws) != 1 || !same(ws[0].Roles, []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff}) {
		t.Fatalf("unrestricted widget on case-work tab: %+v %v", ws, err)
	}
	wBroad := wBase
	wBroad.Roles = []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff, domain.RoleAccountant}
	ws, err = (modules.Manifest{ID: "clock", Tabs: home, Permissions: scopes("matters:read"), Widgets: []modules.Widget{wBroad}}).DashboardWidgets()
	if err != nil || len(ws) != 1 || !same(ws[0].Roles, []domain.Role{domain.RoleAdmin, domain.RoleAttorney, domain.RoleStaff}) {
		t.Fatalf("broad widget on case-work tab: %+v %v", ws, err)
	}
}
