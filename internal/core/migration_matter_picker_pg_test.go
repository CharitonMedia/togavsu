package core

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/CharitonMedia/togavsu/internal/domain"
	"github.com/CharitonMedia/togavsu/internal/practice"
)

// The Opening invoices form picks its matter by name and posts the matter id. Every
// matter is in the list, for admins and staff alike; a closed matter stays in, since an old
// balance can sit on one. Doc Tender's Assign matter picker draws on the same readable
// list, and the calendar's create pickers leave closed matters out.
func TestMigrationOpeningInvoiceMatterPicker(t *testing.T) {
	f := newFin(t)
	ctx := context.Background()
	open, _ := f.matter("Estate of Picker", "", nil)
	other, _ := f.matter("Estate of Other", "", nil)
	closed, _ := f.matter("Estate of Done", "", nil)
	f.admin.must(http.StatusOK, "POST", "/api/v1/matters/"+closed+"/close", map[string]any{"reason": "done", "acknowledge": true})
	admin := domain.Principal{UserID: domain.ID(f.adminID), Roles: []domain.Role{domain.RoleAdmin, domain.RoleAttorney}, Source: domain.SourceUI}
	page := f.admin.must(http.StatusOK, "GET", "/admin?tab=migration", nil).body
	if !strings.Contains(page, `<select id="oi-matter" name="matter_id" required><option value="">Select matter</option>`) {
		t.Fatalf("no matter picker on the Opening invoices form")
	}
	if !strings.Contains(page, `<option value="`+open+`">`) || !strings.Contains(page, "Estate of Picker</option>") {
		t.Fatal("the open matter isn't in the picker")
	}
	if !strings.Contains(page, other) || !strings.Contains(page, "Estate of Other") || !strings.Contains(page, "Estate of Done") {
		t.Fatal("the other or the closed matter is missing from the admin's picker")
	}
	has := func(l practice.MatterList, id string) bool {
		for _, c := range l.Choices {
			if string(c.ID) == id {
				return true
			}
		}
		return false
	}
	dt, ok := f.app.DocTender.PickableMatters(ctx, admin)
	if !ok || !has(dt, open) || !has(dt, other) || !has(dt, closed) {
		t.Fatalf("Doc Tender picker: %v %+v", ok, dt)
	}
	cal, ok, err := f.app.Calendar.MatterChoices(ctx, admin)
	if err != nil || !ok || !has(cal.Pickable, open) || has(cal.Pickable, closed) || !has(cal.Readable, closed) || !has(cal.Readable, other) {
		t.Fatalf("calendar pickers: %v %v %+v", ok, err, cal)
	}
	staffID := str(t, f.staff.must(http.StatusOK, "GET", "/api/v1/me", nil).json, "id")
	staff := domain.Principal{UserID: domain.ID(staffID), Roles: []domain.Role{domain.RoleStaff}, Source: domain.SourceUI}
	if sc, ok, err := f.app.Calendar.MatterChoices(ctx, staff); err != nil || !ok || !has(sc.Readable, other) || !has(sc.Pickable, other) {
		t.Fatalf("staff calendar pickers: %v %v %+v", ok, err, sc)
	}
}
