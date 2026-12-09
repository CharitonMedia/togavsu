package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
)

// The Opening invoices form picks its matter by name and posts the matter id. A walled
// matter the admin isn't on stays out of the list.
func TestMigrationOpeningInvoiceMatterPicker(t *testing.T) {
	f := newFin(t)
	open, _ := f.matter("Estate of Picker", "", nil)
	walled, _ := f.matter("Estate of Hidden", "", nil)
	admin := domain.Principal{UserID: domain.ID(f.adminID), Roles: []domain.Role{domain.RoleAdmin, domain.RoleAttorney}, Source: domain.SourceUI}
	if err := f.app.Practice.SetWall(context.Background(), admin, domain.ID(walled), []domain.ID{domain.ID(f.attyID)}); err != nil {
		t.Fatal(err)
	}
	page := f.admin.must(http.StatusOK, "GET", "/admin?tab=migration", nil).body
	if !strings.Contains(page, `<select id="oi-matter" name="matter_id" required><option value="">Select matter</option>`) {
		t.Fatalf("no matter picker on the Opening invoices form")
	}
	if !strings.Contains(page, `<option value="`+open+`">`) || !strings.Contains(page, "Estate of Picker</option>") {
		t.Fatal("the open matter isn't in the picker")
	}
	if strings.Contains(page, walled) || strings.Contains(page, "Estate of Hidden") {
		t.Fatal("the walled matter is in the admin's picker")
	}
}
