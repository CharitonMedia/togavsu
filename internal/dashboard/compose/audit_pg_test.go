package compose

import (
	"context"
	"html"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/audit"
	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/identity"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

func (e *env) principal(c *client) domain.Principal {
	e.t.Helper()
	caller, err := e.app.Identity.Authenticate(context.Background(), identity.Presented{SessionToken: e.session(c)})
	if err != nil {
		e.t.Fatal(err)
	}
	return caller.Principal
}

// auditPanel is the System tab's audit table as text.
func auditPanel(t *testing.T, c *client) string {
	t.Helper()
	page := c.must(http.StatusOK, "GET", "/admin?tab=system", nil).body
	panel := between(page, "<h2>Audit log</h2>", "</section>")
	if panel == "" {
		t.Fatalf("no audit panel on the System tab: %s", page)
	}
	return html.UnescapeString(panel)
}

// TestUISystemTabAuditScope: the System tab's audit rows keep the practice read scope
// of GET /api/v1/audit-log (attorney-only redaction; docs/build/AGENTS.md access rules).
// Every firm user sees every matter's rows; a principal without attorney-only access gets
// a conflict reason redacted; an admin with attorney-only access sees both.
func TestUISystemTabAuditScope(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	second := e.enroll("Olive Second", "olive@firm.example", domain.RoleAdmin)
	attorneyAdmin := e.enroll("Alex Attorney Admin", "alex@firm.example", domain.RoleAdmin, domain.RoleAttorney)

	renamed, _, _ := e.matter("Estate of Quist", nil)
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/matters/"+renamed, map[string]any{"name": "Quist Sealed Rename"})

	open, _, client := e.matter("Open Matter of Pell", nil)
	pAttorney := e.principal(e.atty)
	if _, err := e.app.Practice.CreateConflict(ctx, pAttorney, practice.ConflictInput{Name: "Client Pell", Relationship: "prior client", Reason: "synthetic prior representation"}); err != nil {
		t.Fatal(err)
	}
	run, err := e.app.Practice.RunConflictCheck(ctx, pAttorney, domain.ID(open))
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Hits) == 0 {
		t.Fatalf("conflict check on %s (client %s) found no hit", open, client)
	}
	const secret = "Attorney-only conflict reason Zephyr"
	if _, err := e.app.Practice.DecideConflict(ctx, pAttorney, run.Hits[0].ID, practice.DecisionClear, secret); err != nil {
		t.Fatal(err)
	}

	// The admin who also holds Attorney sees both rows in full.
	in := auditPanel(t, attorneyAdmin)
	for _, want := range []string{"Quist Sealed Rename", secret} {
		if !strings.Contains(in, want) {
			t.Fatalf("attorney admin lost audit value %q:\n%s", want, in)
		}
	}

	// Admin alone sees the matter rows and firm-only conflict reason.
	admin := auditPanel(t, e.admin)
	if !strings.Contains(admin, "Quist Sealed Rename") || !strings.Contains(admin, secret) {
		t.Fatalf("admin-only audit scope is wrong:\n%s", admin)
	}
	if api := e.admin.must(http.StatusOK, "GET", "/api/v1/audit-log", nil).body; !strings.Contains(api, secret) {
		t.Fatalf("core audit-log omits the firm-only conflict reason for Admin alone: %s", api)
	}

	// A second admin sees the renamed matter's rows, through the page and through the
	// core API alike, with the firm-only conflict reason.
	out := auditPanel(t, second)
	if !strings.Contains(out, "Quist Sealed Rename") {
		t.Fatalf("second admin lost the renamed matter on the System tab:\n%s", out)
	}
	if api := second.must(http.StatusOK, "GET", "/api/v1/audit-log", nil).body; !strings.Contains(api, "Quist") || !strings.Contains(api, secret) {
		t.Fatalf("core audit-log hides the matter or firm-only conflict reason from an admin: %s", api)
	}
	if !strings.Contains(out, secret) {
		t.Fatalf("second admin must see the open matter's firm-only conflict row:\n%s", out)
	}

	// The System hook for staff: the firm-only conflict reason and renamed matter are shown.
	page, err := e.app.AuditPage(ctx, e.principal(e.staff), audit.PageQuery{Limit: 500})
	if err != nil {
		t.Fatal(err)
	}
	found, quist := false, false
	for _, row := range page.Rows {
		if strings.Contains(row.Old+row.New, "Quist") {
			quist = true
		}
		if row.Field == "conflict_reason" {
			if row.Redacted || row.New != secret {
				t.Fatalf("firm-only conflict reason unavailable to staff: %+v", row)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("staff lost the open matter's conflict row entirely: %+v", page.Rows)
	}
	if !quist {
		t.Fatalf("staff lost the renamed matter's rows: %+v", page.Rows)
	}

	// The limit counts only rows the viewer may read.
	few, err := e.app.AuditPage(ctx, e.principal(second), audit.PageQuery{Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if len(few.Rows) != 3 || !few.More {
		t.Fatalf("limit 3 returned %d visible rows, more %v", len(few.Rows), few.More)
	}
}
