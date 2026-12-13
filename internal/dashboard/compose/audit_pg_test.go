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
// of GET /api/v1/audit-log (PRD 4 walls, attorney-only redaction; docs/build/AGENTS.md access
// rules). No wall keeps out a signed-in admin, so an admin not named on a wall still
// sees that matter's rows; staff off the wall see none of them; a principal without
// attorney-only access gets a conflict reason redacted; an admin with attorney-only
// access sees both.
func TestUISystemTabAuditScope(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	outsider := e.enroll("Olive Outsider", "olive@firm.example", domain.RoleAdmin)
	attorneyAdmin := e.enroll("Alex Attorney Admin", "alex@firm.example", domain.RoleAdmin, domain.RoleAttorney)

	walled, _, _ := e.matter("Walled Estate of Quist", nil)
	e.admin.must(http.StatusOK, "PATCH", "/api/v1/matters/"+walled, map[string]any{"name": "Quist Sealed Rename"})
	e.wall(walled, e.admin.id, e.atty.id, attorneyAdmin.id)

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

	// The admin who also holds Attorney and is on the wall sees both rows in full.
	in := auditPanel(t, attorneyAdmin)
	for _, want := range []string{"Quist Sealed Rename", secret} {
		if !strings.Contains(in, want) {
			t.Fatalf("admin on the wall lost audit value %q:\n%s", want, in)
		}
	}

	// Admin alone retains wall access but cannot read the conflict reason.
	admin := auditPanel(t, e.admin)
	if !strings.Contains(admin, "Quist Sealed Rename") || strings.Contains(admin, secret) || !strings.Contains(admin, practice.Redacted) {
		t.Fatalf("admin-only audit scope is wrong:\n%s", admin)
	}
	if api := e.admin.must(http.StatusOK, "GET", "/api/v1/audit-log", nil).body; strings.Contains(api, secret) || !strings.Contains(api, practice.Redacted) {
		t.Fatalf("core audit-log does not redact the conflict reason for Admin alone: %s", api)
	}

	// The admin outside the wall still sees the walled matter's rows, through the page
	// and through the core API alike, with the conflict reason redacted.
	out := auditPanel(t, outsider)
	if !strings.Contains(out, "Quist Sealed Rename") {
		t.Fatalf("admin outside the wall lost the walled matter on the System tab:\n%s", out)
	}
	if api := outsider.must(http.StatusOK, "GET", "/api/v1/audit-log", nil).body; !strings.Contains(api, "Quist") || strings.Contains(api, secret) || !strings.Contains(api, practice.Redacted) {
		t.Fatalf("core audit-log hides the walled matter from an admin or fails to redact the conflict reason: %s", api)
	}
	if strings.Contains(out, secret) || !strings.Contains(out, practice.Redacted) {
		t.Fatalf("admin outside the wall must see the open matter's conflict row redacted:\n%s", out)
	}

	// The System hook as a principal without attorney-only access (staff assigned to the
	// open matter): the conflict reason is redacted, the walled matter is absent.
	ledger := audit.NewPostgres(e.app.Pool)
	rows, err := auditRows(ctx, e.principal(e.staff), ledger, e.app, 500)
	if err != nil {
		t.Fatal(err)
	}
	redacted := false
	for _, row := range rows {
		if strings.Contains(row.Old+row.New, "Quist") {
			t.Fatalf("staff off the wall sees the walled matter: %+v", row)
		}
		if strings.Contains(row.Old+row.New, "Zephyr") {
			t.Fatalf("attorney-only reason unredacted for staff: %+v", row)
		}
		if row.Field == "conflict_reason" {
			if !row.Redacted || row.New != practice.Redacted {
				t.Fatalf("conflict reason row not redacted: %+v", row)
			}
			redacted = true
		}
	}
	if !redacted {
		t.Fatalf("staff lost the open matter's conflict row entirely: %+v", rows)
	}

	// The limit counts only rows the viewer may read.
	few, err := auditRows(ctx, e.principal(outsider), ledger, e.app, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(few) != 3 {
		t.Fatalf("limit 3 returned %d visible rows", len(few))
	}
}
